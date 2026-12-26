// Package backup keeps a continuous backup of a PocketBase app's data in an
// S3 storage: the database, as it changes, and the uploaded files.
//
// One line turns it on:
//
//	backup.Register(app, backup.Config{})
//
// The backup goes to the storage of the environment variables BACKUP_S3_BUCKET,
// BACKUP_S3_REGION, BACKUP_S3_ENDPOINT, BACKUP_S3_ACCESS_KEY, BACKUP_S3_SECRET
// and, where the storage needs it, BACKUP_S3_PATH_STYLE=true. Without them it
// goes to the one in PocketBase's settings, under Backups, and a change there
// takes effect at once. Without either there is no backup. In the storage it
// has the folder backup/.
//
// When the server is lost, at most the last seconds are lost with it. An
// orderly stop loses nothing. PocketBase's own backups are zip files, made at
// set times. They are a second way back, and they go on as before.
//
// The command "backup restore" makes a new data folder from it, with the data as it
// is now or as it was at a time in the last days. The storage's keys are in
// the lost database, so keep them in another place too, and the key of
// --encryptionEnv if the app uses one.
//
// Uploaded files that PocketBase keeps in an S3 storage, under Settings, Files
// storage, are only there, and not in the backup.
//
// Litestream backs up the database, inside this program. Do not run
// the litestream command for the same database. The app must use PocketBase's
// default SQLite driver.
package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"github.com/benbjohnson/litestream"
	"github.com/benbjohnson/litestream/s3"
	"github.com/spf13/cobra"
	"github.com/superfly/ltx"
)

const (
	// DefaultHistory is the default of Config.History.
	DefaultHistory = 7 * 24 * time.Hour
	// DefaultPrefix is the default of Config.Prefix.
	DefaultPrefix = "backup"

	// stateDir is the folder in the data folder with the state of the copy.
	stateDir = ".backup"
	storeKey = "lvtpb/backup"
	hookID   = "lvtpb/backup"
	// lateAfter is when a copy that does not reach the storage is late.
	// Litestream waits up to 5 minutes between two tries.
	lateAfter = 10 * time.Minute
	// stopTimeout is how long a stop waits for the last changes to arrive.
	stopTimeout = 20 * time.Second
	// optimizeJob is PocketBase's own job at midnight.
	optimizeJob = "__pbDBOptimize__"
	// restartTime is how long the start of the new process can take.
	restartTime = 3 * time.Second
)

// Config configures Register.
type Config struct {
	// Prefix is the folder in the storage. Two apps that share a storage
	// need different ones. Default: "backup".
	Prefix string

	// History is how far back a restore can go. What the app deletes is gone
	// from the backup at most two days after that. Default: 7 days.
	History time.Duration

	// Files are more files to back up, by their path in the data folder, such as
	// a key that the app keeps there. Uploaded files need no name here.
	Files []string
}

// check returns c without what cannot be copied, and says what that is.
func (c Config) check() (Config, error) {
	var errs []error
	c.Files = slices.DeleteFunc(slices.Clone(c.Files), func(name string) bool {
		bad := !filepath.IsLocal(filepath.FromSlash(name)) || path.Clean(name) != name || name == "data.db" || strings.HasPrefix(name, core.LocalStorageDirName+"/")
		if bad {
			errs = append(errs, fmt.Errorf("Config.Files has %q, which is not the path of another file in the data folder", name))
		}
		return bad
	})
	return c, errors.Join(errs...)
}

func (c Config) withDefaults() Config {
	c.Prefix = cleanPrefix(c.Prefix)
	if c.History <= 0 {
		c.History = DefaultHistory
	}
	return c
}

func cleanPrefix(prefix string) string {
	if prefix = strings.Trim(prefix, "/"); prefix == "" {
		return DefaultPrefix
	}
	return prefix
}

// Status says how the backup is.
type Status struct {
	// On is whether the app has a storage, so that there is a backup.
	On bool
	// Place is the folder of this backup in the storage.
	Place string
	// Synced is when the database was last the same in the storage. It is
	// zero until the first time.
	Synced time.Time
	// Late is whether the backup is older than 10 minutes.
	Late bool
	// Err is what stops the backup now, or a part of it. The app tries
	// again, so it is no reason for an alarm before Late.
	Err error
}

// StatusOf says how the backup of app is. It reads only what the app knows, so
// it is fast enough for a health check.
func StatusOf(app core.App) Status {
	c, _ := app.Store().Get(storeKey).(*copier)
	if c == nil {
		return Status{}
	}
	return c.status(time.Now())
}

// Register backs up the data of app while it serves. Call it before app.Start.
// An app that has a command "backup" of its own keeps it: add that command
// before the call, and use Command, or Restore, Places and Delete, in it.
func Register(app core.App, cfg Config) {
	c := &copier{app: app}
	var envErr error
	if os.Getenv("BACKUP_S3_BUCKET") != "" {
		c.env, envErr = storageFromEnv()
	}
	c.cfg, c.cfgErr = cfg.withDefaults().check()
	app.Store().Set(storeKey, c)
	if pb, ok := app.(*pocketbase.PocketBase); ok && !hasCommand(pb.RootCmd) {
		pb.RootCmd.AddCommand(Command(c.cfg))
	}
	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{Id: hookID, Priority: 999, Func: func(e *core.ServeEvent) error {
		if envErr != nil {
			return fmt.Errorf("backup: %w", envErr)
		}
		c.noteSettings()
		if c.cfgErr != nil {
			app.Logger().Error("backup: a file is not backed up", slog.String("error", c.cfgErr.Error()))
		}
		c.hideFromBackups(e) // before Next, which builds the routes
		if err := e.Next(); err != nil {
			return err
		}
		// In the background: a slow storage must not hold up the app.
		go c.serve()
		return nil
	}})
	app.OnSettingsReload().Bind(&hook.Handler[*core.SettingsReloadEvent]{Id: hookID, Func: func(e *core.SettingsReloadEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		c.noteSettings()
		go c.reload()
		return nil
	}})
	// Before PocketBase closes the database.
	app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Id: hookID, Priority: -999, Func: func(e *core.TerminateEvent) error {
		if !e.IsRestart {
			again := c.restarting.Load()
			c.stop(true)
			if again {
				// The server ended in the meantime, so this is the end of
				// main. The other handler is about to start the new process.
				time.Sleep(restartTime)
			}
			return e.Next()
		}
		c.restarting.Store(true)
		c.stop(true)
		err := e.Next()
		c.restarting.Store(false)
		return err
	}})
	app.OnBackupCreate().Bind(&hook.Handler[*core.BackupEvent]{Id: hookID, Priority: 999, Func: func(e *core.BackupEvent) error {
		e.Exclude = append(e.Exclude, stateDir)
		if c.wanted.Load() != nil {
			e.App = backupApp{e.App}
		}
		return e.Next()
	}})
	// The dashboard's restore replaces the database under the running app.
	app.OnBackupRestore().Bind(&hook.Handler[*core.BackupEvent]{Id: hookID, Priority: 999, Func: func(e *core.BackupEvent) error {
		c.stop(false)
		err := e.Next()
		if err != nil {
			go c.serve()
		}
		return err
	}})
	c.bindFiles()
	c.replaceOptimize()
}

func hasCommand(root *cobra.Command) bool {
	return slices.ContainsFunc(root.Commands(), func(c *cobra.Command) bool { return c.Name() == "backup" })
}

// replaceOptimize puts a job in the place of PocketBase's one at midnight,
// which empties the write-ahead log with a TRUNCATE checkpoint. Litestream
// always holds a read lock on the database, so that checkpoint waits 10
// seconds, and all writes with it. Litestream empties the log itself.
func (c *copier) replaceOptimize() {
	c.app.Cron().MustAdd(optimizeJob, "0 0 * * *", c.optimize)
}

func (c *copier) optimize() {
	mode := "TRUNCATE"
	if c.running() {
		mode = "PASSIVE"
	}
	var errs []error
	_, err := c.app.NonconcurrentDB().NewQuery("PRAGMA wal_checkpoint(" + mode + ")").Execute()
	errs = append(errs, err)
	_, err = c.app.AuxNonconcurrentDB().NewQuery("PRAGMA wal_checkpoint(TRUNCATE)").Execute()
	errs = append(errs, err)
	_, err = c.app.NonconcurrentDB().NewQuery("PRAGMA optimize").Execute()
	if err := errors.Join(append(errs, err)...); err != nil {
		c.app.Logger().Warn("backup: the work on the databases at midnight", slog.String("error", err.Error()))
	}
}

// copier makes the copy of one app.
type copier struct {
	app core.App
	cfg Config
	// cfgErr says what is wrong with the Config.
	cfgErr     error
	restarting atomic.Bool

	// mu is held during a start or a stop, which can take seconds.
	mu      sync.Mutex
	serving bool
	stopped bool
	storage core.S3Config // of run, or of the start that failed
	run     *run
	retry   *time.Timer

	// wanted are the settings now. The app's own ones can change while a
	// background job reads them.
	wanted atomic.Pointer[wanted]
	// env is the storage of the environment, if it names one.
	env core.S3Config

	// view is what a status shows. It never waits for a start or a stop.
	view atomic.Pointer[view]
}

type wanted struct {
	copies  core.S3Config // where the copy goes
	uploads bool          // whether the uploaded files are in a storage already
}

type view struct {
	run   *run
	err   error // why run is nil though there is a storage
	since time.Time
}

// run is the copy from a start to a stop.
type run struct {
	place  string
	client *client
	db     *litestream.DB
	store  *litestream.Store
	files  *files
	done   chan struct{} // closed by halt

	mu     sync.Mutex
	staged time.Time // when the changes were last read from the database
	err    error     // why they are not read now
}

// watch looks at the first half of Litestream's work: it reads the changes
// from the database into files of its own, which need space on the disk. Its
// time of the last sync is only that of the second half, the upload, and stays
// good when there is nothing to upload because the first half fails.
func (r *run) watch() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.done:
			return
		case <-tick.C:
		}
		d := r.db.SyncDiagnostic()
		if d.Active || d.UpdatedAt == nil {
			continue
		}
		r.mu.Lock()
		if d.Error == "" {
			r.staged, r.err = *d.UpdatedAt, nil
		} else {
			r.err = errors.New(d.Error)
		}
		r.mu.Unlock()
	}
}

// synced is when all changes were last in the storage, zero before that.
func (r *run) synced() (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	uploaded := r.db.LastSuccessfulSyncAt()
	if r.staged.Before(uploaded) {
		return r.staged, r.err
	}
	return uploaded, r.err
}

func (c *copier) running() bool {
	v := c.view.Load()
	return v != nil && v.run != nil
}

func (c *copier) status(now time.Time) Status {
	v := c.view.Load()
	if v == nil {
		return Status{}
	}
	if v.run == nil {
		return Status{On: true, Late: now.Sub(v.since) > lateAfter, Err: v.err}
	}
	s := Status{On: true, Place: v.run.place}
	var dbErr error
	s.Synced, dbErr = v.run.synced()
	since := s.Synced
	if since.IsZero() {
		since = v.since
	}
	filesSince, err := v.run.files.trouble()
	s.Err = errors.Join(dbErr, err, c.cfgErr)
	s.Late = now.Sub(since) > lateAfter || err != nil && now.Sub(filesSince) > lateAfter
	return s
}

func (c *copier) noteSettings() {
	s := c.app.Settings()
	copies := s.Backups.S3
	if c.env.Enabled {
		copies = c.env
	}
	c.wanted.Store(&wanted{copies: copies, uploads: s.S3.Enabled})
}

func (c *copier) serve() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return // the app ended before it served
	}
	c.serving = true
	c.start()
}

// reload starts the copy again when the storage is another one.
func (c *copier) reload() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.serving || c.wanted.Load().copies == c.storage {
		return
	}
	c.halt()
	c.start()
}

// stop ends the copy, for good when the app ends.
func (c *copier) stop(end bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.serving, c.stopped = false, end
	c.halt()
}

// start starts the copy, with c.mu held. An app must serve without its
// storage too, so an error is kept for the status, and a timer tries again.
func (c *copier) start() {
	c.storage = c.wanted.Load().copies
	if !c.storage.Enabled || c.run != nil {
		return
	}
	since := time.Now()
	if v := c.view.Load(); v != nil {
		since = v.since // of the first try
	}
	var err error
	if c.run, err = c.newRun(); err != nil {
		c.app.Logger().Error("backup: the continuous backup did not start", slog.String("error", err.Error()))
		c.retry = time.AfterFunc(time.Minute, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.serving && c.run == nil {
				c.start()
			}
		})
	}
	c.view.Store(&view{run: c.run, err: err, since: since})
}

// halt stops the copy, with c.mu held, once the last changes are there.
func (c *copier) halt() {
	if c.retry != nil {
		c.retry.Stop()
		c.retry = nil
	}
	if c.run != nil {
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		close(c.run.done)
		// The database first: it needs little time, and a file can need a lot.
		if err := c.run.store.Close(ctx); err != nil {
			c.app.Logger().Error("backup: the last changes are not in the backup", slog.String("error", err.Error()))
		}
		c.run.files.stop(ctx)
		c.run = nil
	}
	c.view.Store(nil)
}

// move ends the run in a place that this folder lost, and starts another one.
func (c *copier) move(from *run) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.run != from {
		return
	}
	from.client.lost.Store(true)
	c.app.Logger().Warn("backup: another server writes into the place of this one, or deleted it, so the backup goes on in a new one", slog.String("place", from.place))
	c.halt()
	c.start()
}

func (c *copier) newRun() (*run, error) {
	place, mark, err := c.openPlace()
	if err != nil {
		return nil, err
	}
	logger := slog.New(quiet{c.app.Logger().Handler()})
	db := litestream.NewDB(filepath.Join(c.app.DataDir(), "data.db"))
	db.SetMetaPath(filepath.Join(c.app.DataDir(), stateDir, place))
	client := &client{ReplicaClient: newClient(c.storage, c.cfg.Prefix, place)}
	client.SetLogger(logger)
	db.Replica = litestream.NewReplicaWithClient(db, client)
	store := litestream.NewStore([]*litestream.DB{db}, litestream.CompactionLevels{
		{Level: 0},
		{Level: 1, Interval: 30 * time.Second},
		{Level: 2, Interval: 5 * time.Minute},
		{Level: 3, Interval: time.Hour},
	})
	store.Logger = logger
	db.SetLogger(logger)
	store.SnapshotRetention = c.cfg.History
	store.SetShutdownSyncTimeout(stopTimeout / 2)
	if err := store.Open(context.Background()); err != nil {
		return nil, fmt.Errorf("start the backup of the database: %w", err)
	}
	r := &run{place: place, client: client, db: db, store: store, done: make(chan struct{})}
	r.files = c.startFiles(place, mark, func() { go c.move(r) })
	go r.watch()
	return r, nil
}

// client changes two things in Litestream's client for the storage.
type client struct {
	*s3.ReplicaClient
	// lost is set when the place belongs to another server.
	lost atomic.Bool
}

func (c *client) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if c.lost.Load() {
		return nil, errors.New("this place belongs to another server")
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

// DeleteLTXFiles keeps the newest one of the snapshots that are older than the
// history. Litestream deletes them all, but the first days of the history
// start from that one, and in an app with few changes all of it can.
func (c *client) DeleteLTXFiles(ctx context.Context, files []*ltx.FileInfo) error {
	base := -1
	for i, f := range files {
		if f.Level == litestream.SnapshotLevel && (base < 0 || f.MaxTXID > files[base].MaxTXID) {
			base = i
		}
	}
	if base >= 0 {
		files = slices.Delete(slices.Clone(files), base, base+1)
	}
	if len(files) == 0 || c.lost.Load() {
		return nil
	}
	return c.ReplicaClient.DeleteLTXFiles(ctx, files)
}

// newClient is Litestream's client for the database of one place.
func newClient(storage core.S3Config, prefix, place string) *s3.ReplicaClient {
	c := s3.NewReplicaClient()
	c.Bucket, c.Region, c.ForcePathStyle = storage.Bucket, storage.Region, storage.ForcePathStyle
	// As PocketBase does it. Litestream would take http for a local address.
	c.Endpoint = storage.Endpoint
	if !strings.HasPrefix(c.Endpoint, "http://") && !strings.HasPrefix(c.Endpoint, "https://") {
		c.Endpoint = "https://" + c.Endpoint
	}
	// The limits that Litestream sets when it reads its own settings.
	if litestream.IsCloudflareR2Endpoint(c.Endpoint) {
		c.Concurrency = s3.DefaultR2Concurrency
	}
	if litestream.IsTigrisEndpoint(c.Endpoint) {
		c.Concurrency, c.PartSize, c.RequireContentMD5 = s3.DefaultTigrisConcurrency, s3.DefaultTigrisPartSize, false
	}
	c.AccessKeyID, c.SecretAccessKey = storage.AccessKey, storage.Secret
	c.Path = prefix + "/" + place + "/" + dbFolder
	return c
}

// quiet lets only warnings and errors of Litestream into the app's log.
type quiet struct{ slog.Handler }

func (q quiet) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelWarn && q.Handler.Enabled(ctx, l)
}
func (q quiet) WithAttrs(a []slog.Attr) slog.Handler { return quiet{q.Handler.WithAttrs(a)} }
func (q quiet) WithGroup(n string) slog.Handler      { return quiet{q.Handler.WithGroup(n)} }
