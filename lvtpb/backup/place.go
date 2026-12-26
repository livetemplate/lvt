package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/filesystem"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
)

// Each data folder has its own place in the storage: <prefix>/<id>/. A copy of
// a data folder has the storage's keys too. In one common place it would
// destroy the copy of the real server as soon as somebody starts it.
//
//	<prefix>/<id>/place.json   who writes here; written again each hour
//	<prefix>/<id>/db/          Litestream's files
//	<prefix>/<id>/files/       the uploaded files, by their path in the data folder
const (
	dbFolder    = "db"
	filesFolder = "files"
	placeFile   = "place.json"
	paramKey    = "lvtpb/backup"
)

// placeState is in the data folder. Mark is in the database too, and new at
// each start: when the two differ, the database was replaced by another or an
// older one, and the place in the storage continues a history that is not its
// own. Next is the mark of a start that did not finish. File is the inode of
// the database, which differs in a copy of the whole folder.
type placeState struct {
	ID   string `json:"id"`
	Mark string `json:"mark"`
	Next string `json:"next,omitempty"`
	File uint64 `json:"file,omitempty"`
}

// placeInfo is place.json.
type placeInfo struct {
	Created time.Time `json:"created"`
	// Owner is the mark of the start that writes here. The clone of a whole
	// disk has the same state as the original. The one that starts later is
	// the owner, and the other one then goes to a new place.
	Owner string `json:"owner"`
	// After is the place that this one goes on from: the database was
	// replaced in the same folder, so nobody writes to that place anymore.
	After string `json:"after,omitempty"`
}

func openStorage(s core.S3Config) (*filesystem.System, error) {
	return filesystem.NewS3(s.Bucket, s.Region, s.Endpoint, s.AccessKey, s.Secret, s.ForcePathStyle)
}

// openPlace returns the id of this data folder's place, and the mark of this
// start. The place is a new one when the folder has none, when its database is
// another one, or when the storage gave the place to another server.
func (c *copier) openPlace() (id, mark string, err error) {
	fs, err := openStorage(c.storage)
	if err != nil {
		return "", "", fmt.Errorf("open the storage: %w", err)
	}
	defer func() { _ = fs.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	fs.SetContext(ctx)

	dir := filepath.Join(c.app.DataDir(), stateDir)
	file := filepath.Join(dir, placeFile)
	var state placeState
	if data, err := os.ReadFile(file); err == nil {
		// A file that cannot be read is like none: the place is new.
		_ = json.Unmarshal(data, &state)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	if mark, err = c.mark(); err != nil {
		return "", "", err
	}
	inode := inodeOf(filepath.Join(c.app.DataDir(), "data.db"))
	var info placeInfo
	if state.ID != "" {
		if info, err = getInfo(fs, c.cfg.Prefix, state.ID); err != nil && !errors.Is(err, filesystem.ErrNotFound) {
			return "", "", fmt.Errorf("ask the storage: %w", err)
		}
	}
	ours := func(m string) bool { return m != "" && (m == state.Mark || m == state.Next) }
	if ours(mark) && ours(info.Owner) && inode != 0 && state.File == inode {
		state.Mark = mark
	} else {
		info = placeInfo{Created: time.Now().UTC(), After: past(state, mark, info.Owner)}
		// The local state belongs to the old place.
		if err := os.RemoveAll(dir); err != nil {
			return "", "", err
		}
		state = placeState{ID: strings.ToLower(security.RandomString(15)), File: inode}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	state.Next = security.RandomString(15)
	if err := writeState(file, state); err != nil {
		return "", "", err
	}
	info.Owner = state.Next
	if err := putInfo(fs, c.cfg.Prefix, state.ID, info); err != nil {
		return "", "", fmt.Errorf("write to the storage: %w", err)
	}
	if err := c.setMark(state.Next); err != nil {
		return "", "", err
	}
	state.Mark, state.Next = state.Next, ""
	return state.ID, state.Mark, writeState(file, state)
}

// past is the place that a new one goes on from: the last writer there was
// this folder, and then its database was replaced.
func past(state placeState, mark, owner string) string {
	if owner != "" && (owner == state.Mark || owner == state.Next) && mark != state.Mark && mark != state.Next {
		return state.ID
	}
	return ""
}

func writeState(file string, s placeState) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.WriteFile(file+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

func infoKey(prefix, id string) string { return prefix + "/" + id + "/" + placeFile }

func putInfo(fs *filesystem.System, prefix, id string, info placeInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	return fs.Upload(data, infoKey(prefix, id))
}

// getInfo returns filesystem.ErrNotFound when there is no such place.
func getInfo(fs *filesystem.System, prefix, id string) (info placeInfo, err error) {
	data, err := read(fs, infoKey(prefix, id))
	if err != nil {
		return info, err
	}
	return info, json.Unmarshal(data, &info)
}

// mark is the mark in the database, "" when it has none.
func (c *copier) mark() (string, error) {
	var marks []string
	err := c.app.DB().Select("value").From("_params").Where(dbx.HashExp{"id": paramKey}).Column(&marks)
	if err != nil || len(marks) == 0 {
		return "", err
	}
	var mark string
	_ = json.Unmarshal([]byte(marks[0]), &mark)
	return mark, nil
}

func (c *copier) setMark(mark string) error { return setMark(c.app, mark) }

func setMark(app core.App, mark string) error {
	value, err := json.Marshal(mark)
	if err != nil {
		return err
	}
	_, err = app.NonconcurrentDB().NewQuery("INSERT INTO {{_params}} ([[id]], [[value]]) VALUES ({:id}, {:v}) ON CONFLICT ([[id]]) DO UPDATE SET [[value]] = {:v}").
		Bind(dbx.Params{"id": paramKey, "v": string(value)}).Execute()
	return err
}

// Place is one backup in the storage: that of one data folder.
type Place struct {
	ID string
	// From and To are the times of the first and the last change in it.
	From, To time.Time
	// Seen is when its server last wrote there, also without a change. A
	// server that runs does it each hour.
	Seen time.Time
	// After is the ID of the backup that this one goes on from, if any: the
	// database was replaced in the same data folder.
	After string
	// Err is why the place cannot be used, unless it is named.
	Err error
}

// Places are the backups in the storage, the newest first.
func Places(ctx context.Context, storage core.S3Config, prefix string) ([]Place, error) {
	prefix = cleanPrefix(prefix)
	fs, err := openStorage(storage)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fs.Close() }()
	fs.SetContext(ctx)
	all, err := list(fs, prefix+"/")
	if err != nil {
		return nil, err
	}
	byID := map[string]*Place{}
	for key, o := range all {
		id, rest, ok := strings.Cut(strings.TrimPrefix(key, prefix+"/"), "/")
		if !ok {
			continue
		}
		p := byID[id]
		if p == nil {
			p = &Place{ID: id}
			byID[id] = p
		}
		if o.at.After(p.Seen) {
			p.Seen = o.at
		}
		if strings.HasPrefix(rest, dbFolder+"/") && o.at.After(p.To) {
			p.To = o.at
		}
	}
	var places []Place
	for id, p := range byID {
		if p.To.IsZero() {
			continue // it was made, and the database did not arrive
		}
		info, err := getInfo(fs, prefix, id)
		if _, bad := errors.AsType[*json.SyntaxError](err); bad || errors.Is(err, filesystem.ErrNotFound) {
			p.Err = fmt.Errorf("it has no good %s", placeFile)
		} else if err != nil {
			return nil, fmt.Errorf("read the place %s: %w", id, err)
		}
		p.From, p.After = info.Created, info.After
		places = append(places, *p)
	}
	slices.SortFunc(places, func(a, b Place) int { return b.To.Compare(a.To) })
	return places, nil
}

// ErrInUse says that a server still writes into a place.
var ErrInUse = errors.New("a server wrote there in the last two hours, so it is still in use")

// Delete deletes a backup, such as that of a server that was lost and restored.
// The app itself deletes only backups that the same data folder made.
func Delete(ctx context.Context, storage core.S3Config, prefix, id string) error {
	prefix = cleanPrefix(prefix)
	if id == "" || strings.Contains(id, "/") {
		return fmt.Errorf("%q is not the ID of a backup", id)
	}
	fs, err := openStorage(storage)
	if err != nil {
		return err
	}
	defer func() { _ = fs.Close() }()
	fs.SetContext(ctx)
	all, err := list(fs, prefix+"/"+id+"/")
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return fmt.Errorf("the storage has no backup %s", id)
	}
	for _, o := range all {
		if time.Since(o.at) < 2*time.Hour {
			return ErrInUse
		}
	}
	return errors.Join(fs.DeletePrefix(prefix + "/" + id + "/")...)
}

// object is a file in the storage.
type object struct {
	size int64
	at   time.Time
}

// list are the files in the storage under prefix, by their whole name.
// PocketBase can take an error for the end of an empty list. A question about
// one file has no such gap, so it comes first.
func list(fs *filesystem.System, prefix string) (map[string]object, error) {
	if _, err := fs.Exists(prefix + "is-the-storage-there"); err != nil {
		return nil, err
	}
	all, err := fs.List(prefix)
	if err != nil {
		return nil, err
	}
	objects := make(map[string]object, len(all))
	for _, o := range all {
		if !o.IsDir {
			objects[o.Key] = object{o.Size, o.ModTime}
		}
	}
	return objects, nil
}

func read(fs *filesystem.System, key string) ([]byte, error) {
	r, err := fs.GetReader(key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return io.ReadAll(r)
}
