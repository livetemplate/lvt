package backup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/filesystem"
	"github.com/benbjohnson/litestream"
	"github.com/spf13/cobra"
	"github.com/superfly/ltx"
)

// RestoreOptions says what Restore restores, and where to.
type RestoreOptions struct {
	Storage core.S3Config
	// Prefix is Config.Prefix of the app. Default: "backup".
	Prefix string
	// To is the data folder to make. It must not exist, or be empty.
	To string
	// At is the time to go back to. Default: the newest state.
	At time.Time
	// From is the ID of a Place. Default: the one that was in use at that
	// time. When there were several, Restore returns an *AmbiguousError.
	From string
}

// Restored is what Restore did.
type Restored struct {
	Place Place
	// State is the time of the last change in it. It can be long before
	// RestoreOptions.At: nothing changed since, or the storage could not be
	// reached then, and what came later is in one piece with changes after At.
	// It is zero when At is.
	State time.Time
	// Files is how many files came back.
	Files int
	// Missing are files that a record names and the backup does not have, by
	// their path in the data folder.
	Missing []string
	// Skipped are files in the backup with a name that leads out of the folder.
	Skipped []string
	// Elsewhere is whether the app keeps its uploaded files in an S3 storage.
	// Then they are only there.
	Elsewhere bool
}

// AmbiguousError says that two servers had a backup at the same time, such as
// the real one and a trial. Only a person knows which one is meant.
type AmbiguousError struct{ Places []Place }

func (e *AmbiguousError) Error() string {
	var b strings.Builder
	b.WriteString("there are several backups from that time, so name one of them with --from:")
	for _, p := range e.Places {
		b.WriteString("\n  " + p.String())
	}
	return b.String()
}

func (p Place) String() string {
	s := p.ID + ", from " + p.From.UTC().Format(time.RFC3339) + " to " + p.To.UTC().Format(time.RFC3339)
	if p.Err != nil {
		return p.ID + ", to " + p.To.UTC().Format(time.RFC3339) + ": " + p.Err.Error()
	}
	return s + ", server last seen " + p.Seen.UTC().Format(time.RFC3339)
}

// ErrNoBackup says that the storage has no backup, or none from that time.
var ErrNoBackup = errors.New("the storage has no backup from that time")

// Restore makes a new data folder from a backup. Without an error the folder is
// whole: the database passed SQLite's own check. An app that starts with it
// begins a backup of its own, and leaves the one it came from alone.
func Restore(ctx context.Context, opt RestoreOptions) (res Restored, err error) {
	opt.Prefix = cleanPrefix(opt.Prefix)
	if opt.To == "" {
		return res, errors.New("name the folder to restore to")
	}
	// It gets its place at the end, so that half a restore cannot be started.
	part := filepath.Clean(opt.To) + ".part"
	entries, err := os.ReadDir(opt.To)
	if err == nil {
		// It can be the empty disk of a new server, which cannot be replaced.
		part = filepath.Join(opt.To, partFolder)
		if slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() != partFolder && e.Name() != "lost+found" }) {
			return res, fmt.Errorf("the folder %s is not empty", opt.To)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	exists := err == nil
	places, err := Places(ctx, opt.Storage, opt.Prefix)
	if err != nil {
		return res, err
	}
	if res.Place, err = choose(places, opt.From, opt.At); err != nil {
		return res, err
	}
	if err := os.RemoveAll(part); err != nil {
		return res, err
	}
	if err := os.MkdirAll(part, 0o700); err != nil {
		return res, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(part))
		}
	}()
	o := litestream.NewRestoreOptions()
	o.OutputPath, o.Timestamp, o.IntegrityCheck = filepath.Join(part, "data.db"), opt.At, litestream.IntegrityCheckFull
	client := newClient(opt.Storage, opt.Prefix, res.Place.ID)
	if err = client.Init(ctx); err == nil && !opt.At.IsZero() {
		var plan []*ltx.FileInfo
		plan, err = litestream.CalcRestorePlan(ctx, client, 0, opt.At, slog.New(slog.DiscardHandler))
		for _, f := range plan {
			if f.CreatedAt.After(res.State) {
				res.State = f.CreatedAt
			}
		}
	}
	if err == nil {
		err = litestream.NewReplicaWithClient(nil, client).Restore(ctx, o)
	}
	if errors.Is(err, litestream.ErrTxNotAvailable) || errors.Is(err, litestream.ErrNoSnapshots) {
		return res, ErrNoBackup
	}
	if err != nil {
		return res, fmt.Errorf("restore the database: %w", err)
	}
	if err := restoreFiles(ctx, opt, part, &res); err != nil {
		return res, err
	}
	if !exists {
		return res, os.Rename(part, opt.To)
	}
	entries, err = os.ReadDir(part)
	if err != nil {
		return res, err
	}
	// The database last: without it the folder is no data folder.
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return cmp.Compare(dbLast(a), dbLast(b)) })
	for _, e := range entries {
		if err := os.Rename(filepath.Join(part, e.Name()), filepath.Join(opt.To, e.Name())); err != nil {
			return res, err
		}
	}
	return res, os.Remove(part)
}

// partFolder has a restore into an empty folder until it is whole.
const partFolder = ".backup-restore"

func dbLast(e os.DirEntry) int {
	if e.Name() == "data.db" {
		return 1
	}
	return 0
}

// choose finds the place that was in use at that time.
func choose(places []Place, from string, at time.Time) (Place, error) {
	if from != "" {
		if i := slices.IndexFunc(places, func(p Place) bool { return p.ID == from }); i >= 0 {
			return places[i], nil
		}
		return Place{}, fmt.Errorf("the storage has no backup %s", from)
	}
	places = slices.DeleteFunc(slices.Clone(places), func(p Place) bool { return p.Err != nil || !at.IsZero() && p.From.After(at) })
	if len(places) == 0 {
		return Place{}, ErrNoBackup
	}
	best := slices.MaxFunc(places, func(a, b Place) int { return a.From.Compare(b.From) })
	// A server that was last seen before the best one began is its past. Its
	// last change does not tell: it can be idle and alive. The clocks of the
	// server and of the storage can differ, so a small overlap is a
	// question, unless the best one is known to go on from the other.
	same := slices.DeleteFunc(slices.Clone(places), func(p Place) bool {
		end := best.From
		if p.ID == best.After {
			end = end.Add(10 * time.Minute)
		}
		return p.ID != best.ID && p.Seen.Before(end)
	})
	if len(same) > 1 {
		return Place{}, &AmbiguousError{Places: same}
	}
	return best, nil
}

// restoreFiles brings back the files that the restored database names, and all
// of Config.Files. The copy also has files that were deleted since: those stay
// away.
func restoreFiles(ctx context.Context, opt RestoreOptions, dir string, res *Restored) error {
	named, elsewhere, err := namedFiles(filepath.Join(dir, "data.db"))
	if err != nil {
		return fmt.Errorf("read the restored database: %w", err)
	}
	away, err := openStorage(opt.Storage)
	if err != nil {
		return err
	}
	defer func() { _ = away.Close() }()
	away.SetContext(ctx)
	prefix := opt.Prefix + "/" + res.Place.ID + "/" + filesFolder + "/"
	there, err := list(away, prefix)
	if err != nil {
		return fmt.Errorf("list the files in the backup: %w", err)
	}
	res.Elsewhere = elsewhere
	var names []string
	for key := range there {
		name := strings.TrimPrefix(key, prefix)
		if !filepath.IsLocal(filepath.FromSlash(name)) {
			res.Skipped = append(res.Skipped, name)
			continue
		}
		if !strings.HasPrefix(name, core.LocalStorageDirName+"/") || named[strings.TrimSuffix(name, ".attrs")] {
			names = append(names, name)
		}
	}
	for name := range named {
		if _, ok := there[prefix+name]; !ok && !elsewhere {
			res.Missing = append(res.Missing, name)
		}
	}
	slices.Sort(res.Missing)
	for _, name := range names {
		if err := download(away, prefix+name, filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			return fmt.Errorf("restore the file %s: %w", name, err)
		}
		if !strings.HasSuffix(name, ".attrs") {
			res.Files++
		}
	}
	return nil
}

func download(away *filesystem.System, key, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	in, err := away.GetReader(key)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// namedFiles are the uploaded files that the records of a database name, by
// their path in the data folder, and whether they are in an S3 storage.
func namedFiles(file string) (names map[string]bool, elsewhere bool, err error) {
	db, err := core.DefaultDBConnect(file)
	if err != nil {
		return nil, false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var cols []struct{ ID, Name, Fields string }
	if err := db.Select("id", "name", "fields").From("_collections").Where(dbx.NewExp("[[type]] != 'view'")).All(&cols); err != nil {
		return nil, false, err
	}
	var params []string
	if err := db.Select("value").From("_params").Where(dbx.HashExp{"id": "settings"}).Column(&params); err != nil {
		return nil, false, err
	}
	var settings struct{ S3 core.S3Config }
	if len(params) > 0 {
		_ = json.Unmarshal([]byte(params[0]), &settings) // it can be encrypted
	}
	names = map[string]bool{}
	for _, c := range cols {
		var fields []struct{ Name, Type string }
		if err := json.Unmarshal([]byte(c.Fields), &fields); err != nil {
			return nil, false, fmt.Errorf("the collection %s: %w", c.Name, err)
		}
		for _, f := range fields {
			if f.Type != core.FieldTypeFile {
				continue
			}
			var rows []struct{ ID, File string }
			err := db.NewQuery(fmt.Sprintf("SELECT [[id]], [[%s]] AS [[file]] FROM {{%s}} WHERE [[%s]] NOT IN ('', '[]')", f.Name, c.Name, f.Name)).All(&rows)
			if err != nil {
				return nil, false, fmt.Errorf("the collection %s: %w", c.Name, err)
			}
			for _, r := range rows {
				// One name, or a JSON list of them.
				list := []string{r.File}
				if strings.HasPrefix(r.File, "[") {
					if err := json.Unmarshal([]byte(r.File), &list); err != nil {
						return nil, false, fmt.Errorf("the files of %s in %s: %w", r.ID, c.Name, err)
					}
				}
				for _, name := range list {
					names[path.Join(core.LocalStorageDirName, c.ID, r.ID, name)] = true
				}
			}
		}
	}
	return names, settings.S3.Enabled, nil
}

// Command is the command "backup" with "list", "restore" and "delete". Register
// adds it to a PocketBase app that has no command of that name.
func Command(cfg Config) *cobra.Command {
	cfg = cfg.withDefaults()
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "List, restore and delete the continuous backups in the storage",
		Long: `Lists, restores and deletes the continuous backups in the storage.

The storage is read from these variables, because the server that knew it can
be lost: BACKUP_S3_BUCKET, BACKUP_S3_REGION, BACKUP_S3_ENDPOINT,
BACKUP_S3_ACCESS_KEY, BACKUP_S3_SECRET, and BACKUP_S3_PATH_STYLE=true
where the storage needs it. They are the ones that the server has, or the
values of its settings under Backups.`,
	}
	list := &cobra.Command{
		Use: "list", Short: "List the backups, the newest first", Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			storage, err := storageFromEnv()
			if err != nil {
				return err
			}
			places, err := Places(cmd.Context(), storage, cfg.Prefix)
			if err != nil {
				return err
			}
			for _, p := range places {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), p)
			}
			if len(places) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "The storage has no backup.")
			}
			return nil
		},
	}
	var at, from string
	restore := &cobra.Command{
		Use: "restore <new folder>", Short: "Make a new data folder from a backup", Args: cobra.ExactArgs(1), SilenceUsage: true,
		Example: "  backup restore restored\n  backup restore restored --at 2027-01-31T14:30:00Z",
		RunE: func(cmd *cobra.Command, args []string) error {
			opt := RestoreOptions{Prefix: cfg.Prefix, To: args[0], From: from}
			var err error
			if opt.Storage, err = storageFromEnv(); err != nil {
				return err
			}
			if at != "" {
				if opt.At, err = time.Parse(time.RFC3339, at); err != nil {
					return fmt.Errorf("--at needs a time such as 2027-01-31T14:30:00Z: %w", err)
				}
			}
			res, err := Restore(cmd.Context(), opt)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "Restored into %s, with %d files, from the backup %s.\n", opt.To, res.Files, res.Place)
			if !res.State.IsZero() {
				_, _ = fmt.Fprintf(out, "The last change in it is from %s.\n", res.State.UTC().Format(time.RFC3339))
			}
			if res.Elsewhere {
				_, _ = fmt.Fprintln(out, "The app keeps its uploaded files in an S3 storage. They are only there, as they are now.")
			}
			for _, s := range res.Skipped {
				_, _ = fmt.Fprintf(out, "Left out a file with the bad name %q.\n", s)
			}
			for _, m := range res.Missing {
				_, _ = fmt.Fprintln(out, "The backup does not have the file", m)
			}
			_, _ = fmt.Fprintf(out, "Start the app with it: serve --dir=%s\n", opt.To)
			return nil
		},
	}
	restore.Flags().StringVar(&at, "at", "", "go back to this time, such as 2027-01-31T14:30:00Z")
	restore.Flags().StringVar(&from, "from", "", "the ID of the backup, when there are several")
	remove := &cobra.Command{
		Use: "delete <ID>", Short: "Delete a backup, such as that of a lost server once the new one runs", Args: cobra.ExactArgs(1), SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			storage, err := storageFromEnv()
			if err != nil {
				return err
			}
			if err := Delete(cmd.Context(), storage, cfg.Prefix, args[0]); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Deleted.")
			return nil
		},
	}
	cmd.AddCommand(list, restore, remove)
	return cmd
}

func storageFromEnv() (core.S3Config, error) {
	s := core.S3Config{
		Enabled: true, Bucket: os.Getenv("BACKUP_S3_BUCKET"), Region: os.Getenv("BACKUP_S3_REGION"), Endpoint: os.Getenv("BACKUP_S3_ENDPOINT"),
		AccessKey: os.Getenv("BACKUP_S3_ACCESS_KEY"), Secret: os.Getenv("BACKUP_S3_SECRET"), ForcePathStyle: os.Getenv("BACKUP_S3_PATH_STYLE") == "true",
	}
	if err := s.Validate(); err != nil {
		return s, fmt.Errorf("the variables BACKUP_S3_... of the storage: %w", err)
	}
	return s, nil
}
