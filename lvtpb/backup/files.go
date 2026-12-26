package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/filesystem"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
)

const (
	// lookAgain is how often all files are compared, for those that did not
	// come through a record.
	lookAgain = time.Hour
	// tryAgain is how long a failed look at all files waits.
	tryAgain = 30 * time.Second
	// ownerEvery is how often the copy asks whether the place is still its own.
	ownerEvery = time.Minute
	oldEvery   = 24 * time.Hour
	goneFile   = "gone.json"
	// stepTime is the limit for one question to the storage, and maxErrors is
	// how many files in a row can fail before the rest waits too.
	stepTime  = 10 * time.Minute
	maxErrors = 5
)

// files copies the uploaded files of a data folder, and Config.Files. It also
// keeps the place in the storage in order.
type files struct {
	app    core.App
	cfg    Config
	wanted *atomic.Pointer[wanted]
	store  core.S3Config
	place  string
	mark   string // of this start
	lost   func() // called once when the place belongs to another server
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{}

	mu    sync.Mutex
	dirs  map[string]bool // folders of records to look at
	err   error
	since time.Time // of err

	// Only the loop uses these.
	there map[string]object    // files in the storage, nil until they are listed
	gone  map[string]time.Time // files that are only in the storage, and since when
	oldAt time.Time            // when the work of each day was done last
}

// bindFiles tells the copy which records have new or deleted files.
func (c *copier) bindFiles() {
	changed := func(e *core.RecordEvent) error {
		if v := c.view.Load(); v != nil && v.run != nil && hasFiles(e.Record.Collection()) {
			v.run.files.look(path.Join(core.LocalStorageDirName, e.Record.BaseFilesPath()))
		}
		return e.Next()
	}
	for _, h := range []*hook.TaggedHook[*core.RecordEvent]{
		c.app.OnRecordAfterCreateSuccess(), c.app.OnRecordAfterUpdateSuccess(), c.app.OnRecordAfterDeleteSuccess(),
	} {
		// After the handlers of the app, which can change files too.
		h.Bind(&hook.Handler[*core.RecordEvent]{Id: hookID, Priority: 999, Func: changed})
	}
}

func hasFiles(col *core.Collection) bool {
	for _, f := range col.Fields {
		if f.Type() == core.FieldTypeFile {
			return true
		}
	}
	return false
}

func (c *copier) startFiles(place, mark string, lost func()) *files {
	ctx, cancel := context.WithCancel(context.Background())
	f := &files{app: c.app, cfg: c.cfg, wanted: &c.wanted, store: c.storage, place: place, mark: mark, lost: lost, cancel: cancel,
		done: make(chan struct{}), wake: make(chan struct{}, 1), dirs: map[string]bool{}, gone: map[string]time.Time{}}
	go f.loop(ctx)
	return f
}

// look makes the loop compare the folder of one record.
func (f *files) look(dir string) {
	f.mu.Lock()
	f.dirs[dir] = true
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// trouble is why the files are not copied, and since when.
func (f *files) trouble() (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.since, f.err
}

func (f *files) note(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil && f.err == nil {
		f.since = time.Now()
		f.app.Logger().Error("backup: files are not backed up", slog.String("error", err.Error()))
	}
	f.err = err
}

// stop ends the loop and copies what is left.
func (f *files) stop(ctx context.Context) {
	f.cancel()
	select {
	case <-f.done:
	case <-ctx.Done():
		return
	}
	all := f.there == nil
	if dirs := f.take(); len(dirs) > 0 || all {
		if err := f.pass(ctx, dirs, all); err != nil && !errors.Is(err, errLost) {
			f.app.Logger().Error("backup: the last files are not in the backup", slog.String("error", err.Error()))
		}
	}
}

func (f *files) take() map[string]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	dirs := f.dirs
	f.dirs = map[string]bool{}
	return dirs
}

func (f *files) loop(ctx context.Context) {
	defer close(f.done)
	var full, owner time.Time // when the next one is due
	for {
		all := !time.Now().Before(full)
		dirs := f.take()
		var err error
		if all || len(dirs) > 0 {
			err = f.pass(ctx, dirs, all)
			owner = time.Now().Add(ownerEvery)
		} else if !time.Now().Before(owner) {
			err = f.ask(ctx)
			owner = time.Now().Add(ownerEvery)
		}
		if ctx.Err() != nil {
			for d := range dirs {
				f.look(d) // for stop
			}
			return
		}
		if errors.Is(err, errLost) {
			f.lost()
			return
		}
		switch {
		case err != nil:
			// A look at all files makes up for it, after some time: with many
			// files it is expensive.
			f.note(err)
			if next := time.Now().Add(tryAgain); all || full.After(next) {
				full = next
			}
		case all:
			f.note(nil)
			full = time.Now().Add(lookAgain)
		}
		next := full
		if owner.Before(next) {
			next = owner
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-f.wake:
			timer.Stop()
			// The other changes of the same moment go along.
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
}

func (f *files) key(name string) string {
	return f.cfg.Prefix + "/" + f.place + "/" + filesFolder + "/" + name
}

// errLost says that the place belongs to another server, or is gone.
var errLost = errors.New("the place belongs to another server")

func (f *files) open(ctx context.Context) (*away, error) {
	fs, err := openStorage(f.store)
	if err != nil {
		return nil, err
	}
	return &away{System: fs, ctx: ctx}, nil
}

// away is the storage with a time limit for each step: PocketBase's client has
// none, and a storage that never answers would end the copy without a word.
type away struct {
	*filesystem.System
	ctx context.Context
}

func (a *away) step(limit time.Duration, do func() error) error {
	ctx, cancel := context.WithTimeout(a.ctx, limit)
	defer cancel()
	a.SetContext(ctx)
	return do()
}

// ask only makes sure that the place is still that of this start.
func (f *files) ask(ctx context.Context) error {
	a, err := f.open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = a.Close() }()
	return a.step(time.Minute, func() error { return f.own(a, false) })
}

// own returns errLost when the place is not that of this start. With beat, it
// writes place.json again, as a sign of life.
func (f *files) own(a *away, beat bool) error {
	info, err := getInfo(a.System, f.cfg.Prefix, f.place)
	if errors.Is(err, filesystem.ErrNotFound) || err == nil && info.Owner != f.mark {
		return errLost
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", placeFile, err)
	}
	if !beat {
		return nil
	}
	return putInfo(a.System, f.cfg.Prefix, f.place, info)
}

// pass brings the storage up to date: in the folders dirs, or everywhere. One
// bad file does not stop the others.
func (f *files) pass(ctx context.Context, dirs map[string]bool, all bool) error {
	a, err := f.open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = a.Close() }()
	if err := a.step(time.Minute, func() error { return f.own(a, all) }); err != nil {
		return err
	}
	if f.there == nil {
		if err := a.step(stepTime, func() error { return f.load(a) }); err != nil {
			return err
		}
	}
	now := time.Now()
	var errs []error
	row := 0 // errors in a row
	copied := func(name string) error {
		err := f.upload(a, name)
		if err == nil {
			row = 0
			return nil
		}
		errs = append(errs, fmt.Errorf("copy the file %s: %w", name, err))
		if row++; row >= maxErrors {
			return errTooMany
		}
		return ctx.Err()
	}
	for _, name := range f.cfg.Files {
		if err := copied(name); err != nil {
			return errors.Join(errs...)
		}
	}
	if !f.wanted.Load().uploads {
		here := map[string]bool{}
		if all {
			dirs = map[string]bool{core.LocalStorageDirName: true}
		}
		whole := map[string]bool{} // folders that could be read to the end
		for dir := range dirs {
			ok, err := f.walk(dir, here, copied, &errs)
			if err != nil {
				return errors.Join(errs...)
			}
			if ok {
				whole[dir] = true
			}
		}
		errs = append(errs, f.markGone(whole, here, now))
	}
	if all {
		errs = append(errs, a.step(stepTime, func() error { return f.deleteGone(a, now) }))
		if now.Sub(f.oldAt) >= oldEvery {
			// Also when it fails: the lists are long, and tomorrow is soon enough.
			f.oldAt = now
			// Litestream makes a snapshot only after a change, and needs a new
			// one to let go of an old one. So each day has a change.
			errs = append(errs, setMark(f.app, f.mark))
			errs = append(errs, a.step(stepTime, func() error { return f.deletePast(a, now) }))
		}
	}
	return errors.Join(errs...)
}

var errTooMany = errors.New("too many errors")

// walk copies the files of one folder. It returns false when a part of the
// folder could not be read, and an error when there is no use in going on.
func (f *files) walk(dir string, here map[string]bool, copied func(string) error, errs *[]error) (whole bool, err error) {
	whole = true
	// With the separator at the end, it also follows a link to another disk.
	root := filepath.Join(f.app.DataDir(), filepath.FromSlash(dir)) + string(filepath.Separator)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			*errs, whole = append(*errs, err), false
			return nil
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), "thumbs_") {
			return filepath.SkipDir // PocketBase makes them again
		}
		if !d.Type().IsRegular() {
			return nil
		}
		name, err := filepath.Rel(f.app.DataDir(), p)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		here[name] = true
		return copied(name)
	})
	return whole, err
}

// load reads which files the storage has, and which of them are gone here.
func (f *files) load(a *away) error {
	all, err := list(a.System, f.key(""))
	if err != nil {
		return fmt.Errorf("list the files in the backup: %w", err)
	}
	data, err := os.ReadFile(f.gonePath())
	if err == nil {
		_ = json.Unmarshal(data, &f.gone) // without it the days count again
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f.there = make(map[string]object, len(all))
	for key, o := range all {
		f.there[strings.TrimPrefix(key, f.key(""))] = o
	}
	return nil
}

func (f *files) gonePath() string { return filepath.Join(f.app.DataDir(), stateDir, goneFile) }

// upload copies one file as it is, unless the storage has it: with the same
// size, and not from before the last change.
func (f *files) upload(a *away, name string) error {
	file := filepath.Join(f.app.DataDir(), filepath.FromSlash(name))
	info, err := os.Stat(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil // deleted since the folder was read
	}
	if err != nil {
		return err
	}
	if o, ok := f.there[name]; ok && o.size == info.Size() && !info.ModTime().After(o.at) {
		return nil
	}
	err = a.step(time.Minute+time.Duration(info.Size()/100_000)*time.Second, func() error {
		file, err := filesystem.NewFileFromPath(file)
		if err != nil {
			return err
		}
		return a.UploadFile(file, f.key(name))
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// The time from before the upload: a file that changed during it differs
	// at the next look.
	f.there[name] = object{info.Size(), info.ModTime()}
	return nil
}

// markGone writes down which files of the folders dirs are only in the
// storage. They stay there as long as the history, so that an older state has
// its files.
func (f *files) markGone(dirs, here map[string]bool, now time.Time) error {
	if len(dirs) == 0 {
		return nil
	}
	changed := false
	for name := range f.there {
		// storage/<collection>/<record>/<file>
		parts := strings.SplitN(name, "/", 4)
		if parts[0] != core.LocalStorageDirName || !dirs[parts[0]] && (len(parts) < 4 || !dirs[strings.Join(parts[:3], "/")]) {
			continue
		}
		_, was := f.gone[name]
		if here[name] && was {
			delete(f.gone, name)
			changed = true
		} else if !here[name] && !was {
			f.gone[name] = now.UTC().Round(0)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return f.saveGone()
}

func (f *files) saveGone() error {
	data, err := json.Marshal(f.gone)
	if err != nil {
		return err
	}
	return os.WriteFile(f.gonePath(), data, 0o600)
}

// deleteGone deletes the files that are gone for longer than the history.
func (f *files) deleteGone(a *away, now time.Time) error {
	var errs []error
	deleted := false
	for name, since := range f.gone {
		if now.Sub(since) < f.cfg.History {
			continue
		}
		if err := a.Delete(f.key(name)); err != nil && !errors.Is(err, filesystem.ErrNotFound) {
			if errs = append(errs, fmt.Errorf("delete the old file %s: %w", name, err)); len(errs) >= maxErrors {
				break
			}
			continue
		}
		delete(f.gone, name)
		delete(f.there, name)
		deleted = true
	}
	if deleted {
		errs = append(errs, f.saveGone())
	}
	return errors.Join(errs...)
}

// deletePast deletes the older places of this same data folder once they are
// past the history. Those of other servers stay: one of them can be the only
// copy of a server that is lost, and nobody noticed yet.
func (f *files) deletePast(a *away, now time.Time) error {
	info, err := getInfo(a.System, f.cfg.Prefix, f.place)
	if err != nil {
		return err
	}
	var past []string
	for id := info.After; id != "" && !slices.Contains(past, id); id = info.After {
		if info, err = getInfo(a.System, f.cfg.Prefix, id); errors.Is(err, filesystem.ErrNotFound) {
			break
		} else if err != nil {
			return err
		}
		past = append(past, id)
	}
	// The oldest first, so that the chain never breaks before its end.
	for _, id := range slices.Backward(past) {
		all, err := list(a.System, f.cfg.Prefix+"/"+id+"/")
		if err != nil {
			return err
		}
		for _, o := range all {
			if now.Sub(o.at) < f.cfg.History {
				return nil
			}
		}
		if err := errors.Join(a.DeletePrefix(f.cfg.Prefix + "/" + id + "/")...); err != nil {
			return fmt.Errorf("delete the old backup %s: %w", id, err)
		}
	}
	return nil
}
