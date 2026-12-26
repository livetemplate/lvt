package backup

import (
	"net/http"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/filesystem/blob"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// hideFromBackups keeps the files of the copy out of the dashboard's list of
// backups. PocketBase lists the whole storage there, so without this the list
// has thousands of files that are no backups, each with a button to delete it.
// The backups have no folder. Another app that shares the storage has one too.
func (c *copier) hideFromBackups(e *core.ServeEvent) {
	e.Router.BindFunc(func(r *core.RequestEvent) error {
		if r.Request.Method != http.MethodGet || r.Request.URL.Path != "/api/backups" || !r.HasSuperuserAuth() || !r.App.Settings().Backups.S3.Enabled {
			return r.Next()
		}
		fs, err := r.App.NewBackupsFilesystem()
		if err != nil {
			return r.BadRequestError("Failed to load backups filesystem.", err)
		}
		defer func() { _ = fs.Close() }()
		fs.SetContext(r.Request.Context())
		all, err := fs.List("")
		if err != nil {
			return r.BadRequestError("Failed to retrieve backup items. Raw error: \n"+err.Error(), nil)
		}
		all = slices.DeleteFunc(all, func(o *blob.ListObject) bool { return strings.Contains(o.Key, "/") })
		type backup struct {
			Modified types.DateTime `json:"modified"`
			Key      string         `json:"key"`
			Size     int64          `json:"size"`
		}
		list := make([]backup, len(all))
		for i, o := range all {
			modified, _ := types.ParseDateTime(o.ModTime)
			list[i] = backup{Modified: modified, Key: o.Key, Size: o.Size}
		}
		return r.JSON(http.StatusOK, list)
	})
}

// backupApp is the app during a backup. PocketBase ends one with a TRUNCATE
// checkpoint, which has the same effect as the one at midnight.
type backupApp struct{ core.App }

func (a backupApp) NonconcurrentDB() dbx.Builder { return passiveDB{a.App.NonconcurrentDB()} }

type passiveDB struct{ dbx.Builder }

func (p passiveDB) NewQuery(sql string) *dbx.Query {
	return p.Builder.NewQuery(strings.Replace(sql, "wal_checkpoint(TRUNCATE)", "wal_checkpoint(PASSIVE)", 1))
}
