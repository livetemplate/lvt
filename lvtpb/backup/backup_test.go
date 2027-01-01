package backup

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/filesystem"
	"github.com/livetemplate/lvt/lvtpb/backup/fakes3"
	"github.com/spf13/cobra"
)

// open starts an app in dir with a collection "notes" and a running copy.
func open(t testing.TB, dir string, storage core.S3Config, cfg Config) core.App {
	t.Helper()
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: dir})
	Register(app, cfg)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.FindCollectionByNameOrId("notes"); err != nil {
		col := core.NewBaseCollection("notes")
		col.Fields.Add(&core.TextField{Name: "text"}, &core.FileField{Name: "photo", MaxSelect: 1}, &core.FileField{Name: "more", MaxSelect: 5})
		if err := app.Save(col); err != nil {
			t.Fatal(err)
		}
	}
	use(t, app, storage)
	serve(t, app)
	return app
}

func use(t testing.TB, app core.App, storage core.S3Config) {
	t.Helper()
	settings, err := app.Settings().Clone()
	if err != nil {
		t.Fatal(err)
	}
	settings.Backups.S3 = storage
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}
}

// serve does what "serve" does, without a port.
func serve(t testing.TB, app core.App) http.Handler {
	t.Helper()
	// Its ticker has a data race with its own stop, on the full minute.
	app.OnServe().Unbind("__pbCronStart__")
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	e := &core.ServeEvent{App: app, Router: r}
	var mux http.Handler
	// PocketBase builds the routes in the last step, and not after it.
	if err := app.OnServe().Trigger(e, func(e *core.ServeEvent) (err error) { mux, err = e.Router.BuildMux(); return err }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { end(t, app) })
	return mux
}

// end is an orderly end of the app.
func end(t testing.TB, app core.App) {
	t.Helper()
	if !app.IsBootstrapped() {
		return
	}
	if err := app.OnTerminate().Trigger(&core.TerminateEvent{App: app}, func(e *core.TerminateEvent) error { return e.App.ClearBootstrap() }); err != nil {
		t.Error(err)
	}
}

func note(t testing.TB, app core.App, text string, photos ...string) *core.Record {
	t.Helper()
	col, err := app.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(col)
	r.Set("text", text)
	for i, p := range photos {
		f, err := filesystem.NewFileFromBytes([]byte("picture "+p), p+".txt")
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			r.Set("photo", f)
		} else {
			r.Set("more+", f)
		}
	}
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	return r
}

func wait(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited 60 s for %s", what)
}

// copied waits until everything that app wrote is in the storage.
func copied(t testing.TB, app core.App) {
	t.Helper()
	asked := time.Now()
	wait(t, "the copy", func() bool {
		s := StatusOf(app)
		return s.Synced.After(asked.Add(1500*time.Millisecond)) && s.Err == nil
	})
}

// texts are the notes in the data folder dir.
func texts(t testing.TB, dir string) []string {
	t.Helper()
	db, err := core.DefaultDBConnect(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var all []string
	if err := db.Select("text").From("notes").OrderBy("text").Column(&all); err != nil {
		t.Fatal(err)
	}
	return all
}

func restore(t testing.TB, opt RestoreOptions) (string, Restored) {
	t.Helper()
	opt.To = filepath.Join(t.TempDir(), "restored")
	res, err := Restore(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	return opt.To, res
}

func want(t testing.TB, dir string, texts2 ...string) {
	t.Helper()
	if got := texts(t, dir); !slices.Equal(got, texts2) {
		t.Errorf("the notes are %v, want %v", got, texts2)
	}
}

// TestBackup_LostServer: a process that ends at once loses the last seconds and
// nothing else, and the files come back with the records.
func TestBackup_LostServer(t *testing.T) {
	if dir := os.Getenv("BACKUP_TEST_DIR"); dir != "" { // the server
		storage, err := storageFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		app := open(t, dir, storage, Config{Files: []string{"key.json"}})
		note(t, app, "early", "one", "two", "three")
		copied(t, app)
		for i := range 2000 {
			note(t, app, fmt.Sprintf("late %04d %d", i, time.Now().UnixMilli()))
			time.Sleep(2 * time.Millisecond)
		}
		return
	}
	s, dir := fakes3.New(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "key.json"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestBackup_LostServer$")
	cmd.Env = append(os.Environ(), "BACKUP_TEST_DIR="+dir, "BACKUP_S3_BUCKET="+s.Config.Bucket, "BACKUP_S3_REGION=eu", "BACKUP_S3_ENDPOINT="+s.Config.Endpoint,
		"BACKUP_S3_ACCESS_KEY=a", "BACKUP_S3_SECRET=b", "BACKUP_S3_PATH_STYLE=true")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	wait(t, "writes on the server", func() bool {
		if _, err := os.Stat(filepath.Join(dir, "data.db")); err != nil || !slices.ContainsFunc(s.Keys(), func(k string) bool { return strings.HasSuffix(k, "key.json") }) {
			return false
		}
		db, err := core.DefaultDBConnect(filepath.Join(dir, "data.db"))
		if err != nil {
			return false
		}
		defer func() { _ = db.Close() }()
		var n int
		return db.NewQuery("SELECT count(*) FROM notes").Row(&n) == nil && n > 700
	})
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	before := texts(t, dir)

	to, res := restore(t, RestoreOptions{Storage: s.Config})
	after := texts(t, to)
	if len(after) < 2 || !slices.Equal(after, before[:len(after)]) {
		t.Fatalf("the restored notes are not the first ones of the server: %d of %d", len(after), len(before))
	}
	at := func(text string) (ms int64) {
		var i int
		if _, err := fmt.Sscanf(text, "late %d %d", &i, &ms); err != nil {
			t.Fatal(text, err)
		}
		return ms
	}
	lost := time.Duration(at(before[len(before)-1])-at(after[len(after)-1])) * time.Millisecond
	t.Logf("lost %d of %d notes, the last %v", len(before)-len(after), len(before), lost)
	if lost > 5*time.Second {
		t.Errorf("lost the last %v", lost)
	}
	if res.Files != 4 || len(res.Missing) != 0 {
		t.Errorf("restored %d files, missing %v", res.Files, res.Missing)
	}
	if key, err := os.ReadFile(filepath.Join(to, "key.json")); err != nil || string(key) != "key" {
		t.Errorf("key.json: %q, %v", key, err)
	}
	app := open(t, to, core.S3Config{}, Config{})
	r, err := app.FindFirstRecordByData("notes", "text", "early")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := app.NewFilesystem()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fs.Close() }()
	if data, err := read(fs, r.BaseFilesPath()+"/"+r.GetString("photo")); err != nil || string(data) != "picture one" {
		t.Errorf("the photo: %q, %v", data, err)
	}
}

// TestBackup_Stop: an orderly end loses nothing, also when the last write and
// file came just before it. The next start goes on in the same place.
func TestBackup_Stop(t *testing.T) {
	s, dir := fakes3.New(t), t.TempDir()
	app := open(t, dir, s.Config, Config{})
	wait(t, "the start", func() bool { return StatusOf(app).Place != "" })
	place := StatusOf(app).Place
	note(t, app, "last", "photo")
	end(t, app)
	to, res := restore(t, RestoreOptions{Storage: s.Config})
	want(t, to, "last")
	if res.Files != 1 || len(res.Missing) != 0 {
		t.Errorf("restored %d files, missing %v", res.Files, res.Missing)
	}
	app = open(t, dir, s.Config, Config{})
	note(t, app, "next")
	copied(t, app)
	if got := StatusOf(app).Place; got != place {
		t.Errorf("the place is %s after a restart, want %s", got, place)
	}
	to, _ = restore(t, RestoreOptions{Storage: s.Config})
	want(t, to, "last", "next")
}

// TestBackup_At: a restore to a time has the state of that time, with a file
// that was deleted since, and without one that came since.
func TestBackup_At(t *testing.T) {
	s := fakes3.New(t)
	app := open(t, t.TempDir(), s.Config, Config{})
	a := note(t, app, "a", "old")
	copied(t, app)
	at := time.Now()
	time.Sleep(1100 * time.Millisecond) // the storage can count in seconds
	if err := app.Delete(a); err != nil {
		t.Fatal(err)
	}
	note(t, app, "b", "new")
	copied(t, app)
	to, res := restore(t, RestoreOptions{Storage: s.Config, At: at})
	want(t, to, "a")
	if res.Files != 1 || len(res.Missing) != 0 {
		t.Errorf("then: restored %d files, missing %v", res.Files, res.Missing)
	}
	to, res = restore(t, RestoreOptions{Storage: s.Config})
	want(t, to, "b")
	if res.Files != 1 || len(res.Missing) != 0 {
		t.Errorf("now: restored %d files, missing %v", res.Files, res.Missing)
	}
	if _, err := Restore(context.Background(), RestoreOptions{Storage: s.Config, At: at.Add(-time.Hour), To: filepath.Join(t.TempDir(), "x")}); !errors.Is(err, ErrNoBackup) {
		t.Errorf("before the first copy: %v", err)
	}
}

// TestBackup_RestoredApp: an app that starts from a restore, or from a copy of
// the whole data folder, has the keys of the storage. It must not write into
// the place of the real one, and a restore then asks which one is meant.
func TestBackup_RestoredApp(t *testing.T) {
	s, dir := fakes3.New(t), t.TempDir()
	app := open(t, dir, s.Config, Config{})
	note(t, app, "real")
	copied(t, app)
	place := StatusOf(app).Place
	to, _ := restore(t, RestoreOptions{Storage: s.Config})
	cloned := filepath.Join(t.TempDir(), "clone")
	if err := os.CopyFS(cloned, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{to, cloned} {
		trial := open(t, dir, s.Config, Config{})
		note(t, trial, "trial")
		copied(t, trial)
		if got := StatusOf(trial).Place; got == place {
			t.Fatalf("the trial in %s writes into the place of the real app", dir)
		}
		end(t, trial)
	}
	note(t, app, "real 2")
	copied(t, app)
	var several *AmbiguousError
	if _, err := Restore(context.Background(), RestoreOptions{Storage: s.Config, To: filepath.Join(t.TempDir(), "x")}); !errors.As(err, &several) || !slices.ContainsFunc(several.Places, func(p Place) bool { return p.ID == place }) {
		t.Errorf("a restore while a trial had a copy too: %v", err)
	}
	to, _ = restore(t, RestoreOptions{Storage: s.Config, From: place})
	want(t, to, "real", "real 2")
}

// TestBackup_ReplacedDatabase: an older database that is put back, as after a
// bad update, gets a place of its own. The restore of it is that database.
func TestBackup_ReplacedDatabase(t *testing.T) {
	s, dir := fakes3.New(t), t.TempDir()
	app := open(t, dir, s.Config, Config{})
	wait(t, "the start", func() bool { return StatusOf(app).Place != "" })
	note(t, app, "good")
	end(t, app)
	db := filepath.Join(dir, "data.db")
	old, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	app = open(t, dir, s.Config, Config{})
	note(t, app, "bad")
	copied(t, app)
	place := StatusOf(app).Place
	end(t, app)
	// The same inode, so that only the mark in the database tells.
	if err := os.WriteFile(db, old, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(db + "-wal")
	_ = os.Remove(db + "-shm")
	app = open(t, dir, s.Config, Config{})
	note(t, app, "good 2")
	copied(t, app)
	now := StatusOf(app).Place
	if now == place {
		t.Fatal("the older database goes on in the place of the newer one")
	}
	// Without a question: the newer place goes on from the older one.
	to, _ := restore(t, RestoreOptions{Storage: s.Config})
	want(t, to, "good", "good 2")
	to, _ = restore(t, RestoreOptions{Storage: s.Config, From: place})
	want(t, to, "bad", "good")
}

// TestBackup_Midnight: PocketBase's job at midnight does not hold up a write.
func TestBackup_Midnight(t *testing.T) {
	s := fakes3.New(t)
	app := open(t, t.TempDir(), s.Config, Config{})
	note(t, app, "before")
	copied(t, app)
	var found bool
	for _, j := range app.Cron().Jobs() {
		if j.Id() != optimizeJob {
			continue
		}
		found = true
		done := make(chan struct{})
		go func() { j.Run(); close(done) }()
		start := time.Now()
		note(t, app, "during")
		<-done
		if took := time.Since(start); took > 3*time.Second {
			t.Errorf("the job and a write took %v", took)
		}
	}
	if !found {
		t.Error("PocketBase has no job " + optimizeJob + " anymore")
	}
	end(t, app)
	to, _ := restore(t, RestoreOptions{Storage: s.Config})
	want(t, to, "before", "during")
}

// TestBackup_StorageDown: without the storage the app works, the status says
// so, and then the copy catches up.
func TestBackup_StorageDown(t *testing.T) {
	s := fakes3.New(t)
	app := open(t, t.TempDir(), s.Config, Config{})
	note(t, app, "a")
	copied(t, app)
	s.Down(true)
	synced := time.Now()
	start := synced
	note(t, app, "b", "photo")
	if took := time.Since(start); took > time.Second {
		t.Errorf("a write took %v", took)
	}
	wait(t, "the error", func() bool { return StatusOf(app).Err != nil })
	c := app.Store().Get(storeKey).(*copier)
	if s := c.status(time.Now()); s.Late {
		t.Error("the copy is late at once")
	}
	if s := c.status(synced.Add(lateAfter + time.Minute)); !s.Late || !s.On {
		t.Errorf("the copy is not late after %v: %+v", lateAfter, s)
	}
	s.Down(false)
	copied(t, app)
	to, res := restore(t, RestoreOptions{Storage: s.Config})
	want(t, to, "a", "b")
	if res.Files != 1 || len(res.Missing) != 0 {
		t.Errorf("restored %d files, missing %v", res.Files, res.Missing)
	}
}

// TestBackup_Settings: the storage of the dashboard counts at once.
func TestBackup_Settings(t *testing.T) {
	one, two := fakes3.New(t), fakes3.New(t)
	app := open(t, t.TempDir(), core.S3Config{}, Config{})
	note(t, app, "a")
	if s := StatusOf(app); s.On || s.Late {
		t.Errorf("without a storage: %+v", s)
	}
	use(t, app, one.Config)
	copied(t, app)
	use(t, app, two.Config)
	wait(t, "the second storage", func() bool { return len(two.Keys()) > 0 })
	note(t, app, "b")
	copied(t, app)
	to, _ := restore(t, RestoreOptions{Storage: two.Config})
	want(t, to, "a", "b")
	to, _ = restore(t, RestoreOptions{Storage: one.Config})
	want(t, to, "a")
	use(t, app, core.S3Config{})
	wait(t, "the stop", func() bool { return !StatusOf(app).On })
}

// loopless is the file part of a copy without its loop, for a test that moves
// the clock. The app must be ended.
func loopless(t *testing.T, app core.App) (*files, *away) {
	t.Helper()
	c := app.Store().Get(storeKey).(*copier)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	id, mark, err := c.openPlace()
	if err != nil {
		t.Fatal(err)
	}
	f := &files{app: app, cfg: c.cfg, wanted: &c.wanted, store: c.storage, place: id, mark: mark, dirs: map[string]bool{}, gone: map[string]time.Time{}}
	a, err := f.open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return f, a
}

// TestBackup_Old: what is older than the history goes: files, and the places
// that this folder left. The place in use stays, and those of other servers
// stay too, however old: they can be the only copy of a lost server.
func TestBackup_Old(t *testing.T) {
	s, dir := fakes3.New(t), t.TempDir()
	app := open(t, dir, s.Config, Config{})
	wait(t, "the start", func() bool { return StatusOf(app).Place != "" })
	note(t, app, "good")
	end(t, app)
	db := filepath.Join(dir, "data.db")
	old, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	app = open(t, dir, s.Config, Config{})
	copied(t, app)
	past := StatusOf(app).Place
	end(t, app)
	if err := errors.Join(os.WriteFile(db, old, 0o600), os.RemoveAll(db+"-wal"), os.RemoveAll(db+"-shm")); err != nil {
		t.Fatal(err)
	}
	app = open(t, dir, s.Config, Config{})
	r := note(t, app, "a", "photo")
	copied(t, app)
	photo := core.LocalStorageDirName + "/" + r.BaseFilesPath() + "/" + r.GetString("photo")
	if err := app.Delete(r); err != nil {
		t.Fatal(err)
	}
	wait(t, "the list of deleted files", func() bool {
		data, _ := os.ReadFile(filepath.Join(dir, stateDir, goneFile))
		return strings.Contains(string(data), photo)
	})
	end(t, app)
	has := func(part string) bool {
		return slices.ContainsFunc(s.Keys(), func(k string) bool { return strings.Contains(k, part) })
	}
	f, a := loopless(t, app)
	if f.place == past || !has("backup/"+past+"/") {
		t.Fatalf("the place is %s, after %s", f.place, past)
	}
	if err := errors.Join(putInfo(a.System, "backup", "lost-server", placeInfo{}), a.Upload([]byte("x"), "backup/lost-server/db/x"), a.Upload([]byte("x"), "backup.zip")); err != nil {
		t.Fatal(err)
	}
	s.Age("backup/lost-server/", 100*DefaultHistory)
	s.Age("backup.zip", 100*DefaultHistory)
	s.Age("backup/"+f.place+"/", 2*DefaultHistory)
	look := func(at time.Time) {
		t.Helper()
		if err := errors.Join(f.load(a), f.deleteGone(a, at), f.deletePast(a, at)); err != nil {
			t.Fatal(err)
		}
	}
	look(time.Now().Add(DefaultHistory - time.Minute))
	if !has(photo) || !has("backup/"+past+"/") {
		t.Errorf("before the end of the history: %v", s.Keys())
	}
	look(time.Now().Add(DefaultHistory + time.Minute))
	if has(photo) || has("backup/"+past+"/") || !has(f.place+"/db/") || !has("backup/lost-server/db/x") || !has("backup.zip") {
		t.Errorf("after the history: %v", s.Keys())
	}
}

// TestBackup_QuietApp: after a time without a change, the first one makes a new
// snapshot. The one before is older than the history then, but the way back to
// yesterday starts from it.
func TestBackup_QuietApp(t *testing.T) {
	s, dir := fakes3.New(t), t.TempDir()
	app := open(t, dir, s.Config, Config{})
	note(t, app, "good")
	copied(t, app)
	c := app.Store().Get(storeKey).(*copier)
	db := c.view.Load().run.db
	snapshots := func() (n int) {
		for _, k := range s.Keys() {
			if strings.Contains(k, "/db/0009/") {
				n++
			}
		}
		return n
	}
	wait(t, "the first snapshot", func() bool { return snapshots() == 1 })
	s.Age("backup/", DefaultHistory+72*time.Hour)
	yesterday := time.Now()
	time.Sleep(1100 * time.Millisecond)
	note(t, app, "worse")
	copied(t, app)
	ctx := context.Background()
	if _, err := db.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if n := snapshots(); n != 2 {
		t.Fatalf("%d snapshots, want 2", n)
	}
	if _, err := db.EnforceSnapshotRetention(ctx, time.Now().Add(-DefaultHistory)); err != nil {
		t.Fatal(err)
	}
	to, _ := restore(t, RestoreOptions{Storage: s.Config, At: yesterday})
	want(t, to, "good")
	// Once a newer one is past the history too, the old one goes.
	s.Age("backup/", DefaultHistory+72*time.Hour)
	note(t, app, "worst")
	copied(t, app)
	if _, err := db.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.EnforceSnapshotRetention(ctx, time.Now().Add(-DefaultHistory)); err != nil {
		t.Fatal(err)
	}
	if n := snapshots(); n != 2 {
		t.Errorf("%d snapshots, want the newest one and one from before the history", n)
	}
}

// TestBackup_ClonedDisk: the clone of a whole disk has the same files and
// inodes. The one that starts later has the place, and the other one goes to a
// new place within a minute.
func TestBackup_ClonedDisk(t *testing.T) {
	s := fakes3.New(t)
	app := open(t, t.TempDir(), s.Config, Config{})
	note(t, app, "real")
	copied(t, app)
	place := StatusOf(app).Place
	fs, err := openStorage(s.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fs.Close() }()
	info, err := getInfo(fs, DefaultPrefix, place)
	if err != nil {
		t.Fatal(err)
	}
	info.Owner = "the clone"
	if err := putInfo(fs, DefaultPrefix, place, info); err != nil {
		t.Fatal(err)
	}
	before := len(s.Keys())
	note(t, app, "real 2", "photo") // it asks before it copies a file
	wait(t, "another place", func() bool { p := StatusOf(app).Place; return p != "" && p != place })
	copied(t, app)
	if info, err = getInfo(fs, DefaultPrefix, place); err != nil || info.Owner != "the clone" {
		t.Errorf("the place of the clone: %+v, %v", info, err)
	}
	if len(s.Keys()) <= before {
		t.Error("the new place is empty")
	}
	now, _ := getInfo(fs, DefaultPrefix, StatusOf(app).Place)
	if now.After != "" {
		t.Error("the place of the clone counts as the past of this server, which would delete it")
	}
	to, res := restore(t, RestoreOptions{Storage: s.Config, From: StatusOf(app).Place})
	want(t, to, "real", "real 2")
	if len(res.Missing) != 0 {
		t.Errorf("missing %v", res.Missing)
	}
}

// TestBackup_FullDisk: when Litestream cannot read the changes from the
// database, its last upload still looks good. The status must not.
func TestBackup_FullDisk(t *testing.T) {
	if os.Getuid() == 0 {
		t.Log("root writes into every folder, so only the time counts here")
	}
	s := fakes3.New(t)
	app := open(t, t.TempDir(), s.Config, Config{})
	note(t, app, "a")
	copied(t, app)
	c := app.Store().Get(storeKey).(*copier)
	dir := c.view.Load().run.db.LTXDir()
	// A file in the place of the folder, so that it also fails for root.
	if err := errors.Join(os.Rename(dir, dir+"-away"), os.WriteFile(dir, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	broken := time.Now()
	note(t, app, "b")
	wait(t, "the error", func() bool { return StatusOf(app).Err != nil })
	time.Sleep(3 * time.Second)
	st := c.status(broken.Add(lateAfter + time.Minute))
	if !st.Late || st.Synced.After(broken.Add(2*time.Second)) {
		t.Errorf("the copy looks good: %+v", st)
	}
}

// TestBackup_BadFile: a file that cannot be read stops only itself, and a
// folder that cannot be read does not count as empty.
func TestBackup_BadFile(t *testing.T) {
	s, dir := fakes3.New(t), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a.json"), 0o700); err != nil { // a folder is no file
		t.Fatal(err)
	}
	app := open(t, dir, s.Config, Config{Files: []string{"a.json", "../secret", "data.db"}})
	note(t, app, "a", "one")
	wait(t, "the error", func() bool {
		err := StatusOf(app).Err
		return err != nil && strings.Contains(err.Error(), "a.json") && strings.Contains(err.Error(), "../secret")
	})
	wait(t, "the photo", func() bool {
		return slices.ContainsFunc(s.Keys(), func(k string) bool { return strings.Contains(k, "/one_") })
	})
	if slices.ContainsFunc(s.Keys(), func(k string) bool { return strings.Contains(k, "secret") }) {
		t.Errorf("a file from outside is in the copy: %v", s.Keys())
	}
	end(t, app)
	to, res := restore(t, RestoreOptions{Storage: s.Config})
	want(t, to, "a")
	if res.Files != 1 {
		t.Errorf("restored %d files", res.Files)
	}
}

// TestBackup_ChangedFile: a file that changed under the same name is copied
// again. The folder of the uploads can be a link to another disk.
func TestBackup_ChangedFile(t *testing.T) {
	s, dir, disk := fakes3.New(t), t.TempDir(), t.TempDir()
	if err := os.Symlink(disk, filepath.Join(dir, core.LocalStorageDirName)); err != nil {
		t.Skip("no links here:", err)
	}
	app := open(t, dir, core.S3Config{}, Config{})
	r := note(t, app, "a", "one")
	use(t, app, s.Config) // the first look finds the file through the link
	copied(t, app)
	wait(t, "the photo", func() bool {
		return slices.ContainsFunc(s.Keys(), func(k string) bool { return strings.Contains(k, "/one_") })
	})
	photo := filepath.Join(dir, core.LocalStorageDirName, r.BaseFilesPath(), r.GetString("photo"))
	if err := os.WriteFile(photo, []byte("another picture"), 0o600); err != nil {
		t.Fatal(err)
	}
	app.Store().Get(storeKey).(*copier).view.Load().run.files.look(core.LocalStorageDirName + "/" + r.BaseFilesPath())
	end(t, app)
	to, _ := restore(t, RestoreOptions{Storage: s.Config})
	if data, err := os.ReadFile(filepath.Join(to, core.LocalStorageDirName, r.BaseFilesPath(), r.GetString("photo"))); err != nil || string(data) != "another picture" {
		t.Errorf("the photo: %q, %v", data, err)
	}
}

// TestBackup_Restart: the app starts again after Restart, also when the storage
// does not answer and the stop takes longer than PocketBase waits.
func TestBackup_Restart(t *testing.T) {
	if dir := os.Getenv("BACKUP_TEST_RESTART"); dir != "" { // the server
		starts, _ := os.ReadFile(filepath.Join(dir, "starts"))
		if err := os.WriteFile(filepath.Join(dir, "starts"), append(starts, 'x'), 0o600); err != nil {
			t.Fatal(err)
		}
		if len(starts) > 0 {
			return
		}
		app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: filepath.Join(dir, "data"), HideStartBanner: true})
		Register(app, Config{})
		app.RootCmd.SetArgs([]string{"serve", "--http=127.0.0.1:0"})
		app.OnServe().BindFunc(func(e *core.ServeEvent) error {
			storage, err := storageFromEnv()
			if err != nil {
				return err
			}
			use(t, app, storage)
			go func() {
				copied(t, app)
				if _, err := http.Get(storage.Endpoint + "/down"); err != nil {
					t.Error(err)
				}
				if err := setMark(app, "a change"); err != nil {
					t.Error(err)
				}
				if err := app.Restart(); err != nil {
					t.Error(err)
				}
			}()
			return e.Next()
		})
		if err := app.Start(); err != nil {
			t.Error(err)
		}
		return
	}
	s, dir := fakes3.New(t), t.TempDir()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/down" {
			s.Down(true)
			return
		}
		s.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestBackup_Restart$")
	cmd.Env = append(os.Environ(), "BACKUP_TEST_RESTART="+dir, "BACKUP_S3_BUCKET="+s.Config.Bucket, "BACKUP_S3_REGION=eu", "BACKUP_S3_ENDPOINT="+proxy.URL,
		"BACKUP_S3_ACCESS_KEY=a", "BACKUP_S3_SECRET=b", "BACKUP_S3_PATH_STYLE=true")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if starts, err := os.ReadFile(filepath.Join(dir, "starts")); err != nil || string(starts) != "xx" {
		t.Errorf("the app started %d times, %v\n%s", len(starts), err, out)
	}
}

// TestBackup_Zip: PocketBase's own backup does not have the state of the copy.
func TestBackup_Zip(t *testing.T) {
	s := fakes3.New(t)
	app := open(t, t.TempDir(), core.S3Config{}, Config{})
	use(t, app, s.Config)
	note(t, app, "a")
	copied(t, app)
	done := make(chan error)
	go func() { done <- app.CreateBackup(context.Background(), "during.zip") }()
	var slow time.Duration
	for running := true; running; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			running = false
		case <-time.After(5 * time.Millisecond):
			start := time.Now()
			note(t, app, "during")
			slow = max(slow, time.Since(start))
		}
	}
	if slow > 3*time.Second {
		t.Errorf("a write waited %v for the backup", slow)
	}
	use(t, app, core.S3Config{}) // so that the zip stays here
	wait(t, "the stop", func() bool { return !StatusOf(app).On })
	if err := app.CreateBackup(context.Background(), "a.zip"); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(filepath.Join(app.DataDir(), core.LocalBackupsDirName, "a.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = z.Close() }()
	var db bool
	for _, f := range z.File {
		db = db || f.Name == "data.db"
		if strings.Contains(f.Name, stateDir) {
			t.Errorf("the backup has %s", f.Name)
		}
	}
	if !db {
		t.Error("the backup has no database")
	}
}

// TestBackup_BackupList: the dashboard lists the backups, and not the thousands
// of files of the copy. It lists them for a superuser only.
func TestBackup_BackupList(t *testing.T) {
	s := fakes3.New(t)
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	Register(app, Config{})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	use(t, app, s.Config)
	mux := serve(t, app)
	copied(t, app)
	if err := app.CreateBackup(context.Background(), "a.zip"); err != nil {
		t.Fatal(err)
	}
	col, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	admin := core.NewRecord(col)
	admin.SetEmail("admin@example.com")
	admin.SetPassword("1234567890")
	if err := app.Save(admin); err != nil {
		t.Fatal(err)
	}
	token, err := admin.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	get := func(token string) *httptest.ResponseRecorder {
		w, r := httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/backups", nil)
		r.Header.Set("Authorization", token)
		mux.ServeHTTP(w, r)
		return w
	}
	if w := get(token); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"key":"a.zip"`) || strings.Contains(w.Body.String(), "backup/") {
		t.Errorf("the list for a superuser: %d %s", w.Code, w.Body)
	}
	if w := get(""); w.Code != http.StatusUnauthorized {
		t.Errorf("the list for everybody: %d %s", w.Code, w.Body)
	}
}

// TestRegister_OwnCommand: an app keeps its own command "backup".
func TestRegister_OwnCommand(t *testing.T) {
	for _, own := range []bool{false, true} {
		app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
		if own {
			app.RootCmd.AddCommand(&cobra.Command{Use: "backup now", Short: "own"})
		}
		Register(app, Config{})
		var found []string
		for _, c := range app.RootCmd.Commands() {
			if c.Name() == "backup" {
				found = append(found, c.Short)
			}
		}
		if len(found) != 1 || (found[0] == "own") != own {
			t.Errorf("own command %v: the app has %q", own, found)
		}
	}
}

// TestBackup_Env: a server without a dashboard takes its storage from the
// environment, and the settings do not change that. Half of the variables is
// an error at the start.
func TestBackup_Env(t *testing.T) {
	env, settings := fakes3.New(t), fakes3.New(t)
	t.Setenv("BACKUP_S3_BUCKET", env.Config.Bucket)
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	Register(app, Config{})
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app}); err == nil || !strings.Contains(err.Error(), "BACKUP_S3_") {
		t.Errorf("with the bucket alone: %v", err)
	}
	t.Setenv("BACKUP_S3_REGION", env.Config.Region)
	t.Setenv("BACKUP_S3_ENDPOINT", env.Config.Endpoint)
	t.Setenv("BACKUP_S3_ACCESS_KEY", env.Config.AccessKey)
	t.Setenv("BACKUP_S3_SECRET", env.Config.Secret)
	t.Setenv("BACKUP_S3_PATH_STYLE", "true")
	served := open(t, t.TempDir(), settings.Config, Config{})
	note(t, served, "a")
	copied(t, served)
	use(t, served, core.S3Config{})
	note(t, served, "b")
	copied(t, served)
	to, _ := restore(t, RestoreOptions{Storage: env.Config})
	want(t, to, "a", "b")
	if keys := settings.Keys(); len(keys) != 0 {
		t.Errorf("the storage of the settings has %v", keys)
	}
}

// TestCommand: the storage comes from the environment, and a folder with data
// is left alone.
func TestCommand(t *testing.T) {
	s := fakes3.New(t)
	app := open(t, t.TempDir(), s.Config, Config{Prefix: "app-one"})
	wait(t, "the start", func() bool { return StatusOf(app).Place != "" })
	note(t, app, "a")
	end(t, app)
	run := func(args ...string) (string, error) {
		var out strings.Builder
		cmd := Command(Config{Prefix: "app-one"})
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		cmd.SilenceErrors = true
		err := cmd.ExecuteContext(context.Background())
		return out.String(), err
	}
	if _, err := run("list"); err == nil {
		t.Error("list works without a storage")
	}
	t.Setenv("BACKUP_S3_BUCKET", s.Config.Bucket)
	t.Setenv("BACKUP_S3_REGION", "eu")
	t.Setenv("BACKUP_S3_ENDPOINT", s.Config.Endpoint)
	t.Setenv("BACKUP_S3_ACCESS_KEY", "a")
	t.Setenv("BACKUP_S3_SECRET", "b")
	t.Setenv("BACKUP_S3_PATH_STYLE", "true")
	if out, err := run("delete", "nothing"); err == nil {
		t.Errorf("delete of nothing: %q", out)
	}
	places, err := Places(context.Background(), s.Config, "/app-one/")
	if err != nil || len(places) != 1 {
		t.Fatal(places, err)
	}
	if out, err := run("delete", places[0].ID); !errors.Is(err, ErrInUse) {
		t.Errorf("delete of a copy in use: %q, %v", out, err)
	}
	if out, err := run("list"); err != nil || !strings.Contains(out, ", from 20") {
		t.Errorf("list: %q, %v", out, err)
	}
	to := filepath.Join(t.TempDir(), "restored")
	if out, err := run("restore", to); err != nil || !strings.Contains(out, "Restored into "+to) {
		t.Errorf("restore: %q, %v", out, err)
	}
	want(t, to, "a")
	if _, err := run("restore", to); err == nil || !strings.Contains(err.Error(), "is not empty") {
		t.Errorf("restore into a folder with data: %v", err)
	}
	if _, err := run("restore", to+"2", "--at", "yesterday"); err == nil || !strings.Contains(err.Error(), "--at needs a time") {
		t.Errorf("--at yesterday: %v", err)
	}
	if _, err := os.Stat(to + "2"); err == nil {
		t.Error("a restore that failed left a folder")
	}
	// The empty disk of a new server, after a restore that was cut off.
	disk := t.TempDir()
	if err := errors.Join(os.Mkdir(filepath.Join(disk, "lost+found"), 0o700), os.Mkdir(filepath.Join(disk, partFolder), 0o700)); err != nil {
		t.Fatal(err)
	}
	if out, err := run("restore", disk, "--at", time.Now().Add(time.Second).UTC().Format(time.RFC3339)); err != nil || !strings.Contains(out, "The last change in it is from 20") {
		t.Errorf("restore into an empty disk: %q, %v", out, err)
	}
	want(t, disk, "a")
	if _, err := os.Stat(filepath.Join(disk, partFolder)); err == nil {
		t.Error("the restore left its folder")
	}
	s.Age("app-one/", 3*time.Hour)
	if out, err := run("delete", places[0].ID); err != nil || len(s.Keys()) != 0 {
		t.Errorf("delete: %q, %v, left %v", out, err, s.Keys())
	}
}

func TestNewClient(t *testing.T) {
	for in, want := range map[string]string{"192.168.1.5:9000": "https://192.168.1.5:9000", "http://minio.local": "http://minio.local", "s3.example.com": "https://s3.example.com"} {
		if got := newClient(core.S3Config{Endpoint: in}, "backup", "x").Endpoint; got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if c := newClient(core.S3Config{Endpoint: "https://x.r2.cloudflarestorage.com"}, "backup", "x"); c.Concurrency != 2 {
		t.Errorf("%d uploads at once for R2", c.Concurrency)
	}
}
