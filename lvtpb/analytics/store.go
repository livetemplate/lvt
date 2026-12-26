package analytics

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const dayFormat = "2006-01-02"

// counter counts for one app.
type counter struct {
	app    core.App
	cfg    Config
	users  string          // the auth collection of lvtpb
	guests string          // that of its guests, or ""
	cookie string          // the cookie that signs in
	pages  map[string]bool // by their route
	routes []string        // the same, in the order of Config.Pages
	fresh  atomic.Bool     // saved since the open dashboards were refreshed
	now    func() time.Time

	mu    sync.Mutex
	open  map[key]*counts   // since the last save
	sites map[string]string // the ID of a site by its name in the address, since then too

	pagesOf []*dashboard

	saving     sync.Mutex // one save at a time
	once       sync.Once
	stop, done chan struct{}
}

// key says whose counts they are: site is the ID of its record, or "" for the
// app itself.
type key struct{ day, site string }

type counts struct {
	views                   int
	pages, results, sources map[string]int
}

func newCounts() *counts {
	return &counts{pages: map[string]int{}, results: map[string]int{}, sources: map[string]int{}}
}

func (c *counts) join(o *counts) {
	c.views += o.views
	sum(c.pages, o.pages)
	sum(c.results, o.results)
	sum(c.sources, o.sources)
}

func sum(into, from map[string]int) {
	for name, n := range from {
		into[name] += n
	}
}

func (k *counter) today() string { return k.now().In(k.cfg.Zone).Format(dayFormat) }

func (k *counter) add(at key, do func(*counts)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	c := k.open[at]
	if c == nil {
		c = newCounts()
		k.open[at] = c
	}
	do(c)
}

// siteOf is the ID of the site with this name in the address, or "".
func (k *counter) siteOf(name string) string {
	k.mu.Lock()
	id := k.sites[name]
	k.mu.Unlock()
	if id != "" {
		return id
	}
	s := k.cfg.Site
	if err := k.app.DB().Select("id").From(s.Collection).Where(dbx.HashExp{s.Field: name}).Limit(1).Row(&id); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			k.app.Logger().Error("analytics: find the site of a page", slog.String("error", err.Error()))
		}
		return ""
	}
	k.mu.Lock()
	k.sites[name] = id
	k.mu.Unlock()
	return id
}

func (k *counter) loop() {
	defer close(k.done)
	k.deleteOld() // an app that sleeps at night never meets the job
	tick := time.NewTicker(saveEvery)
	defer tick.Stop()
	for {
		select {
		case <-k.stop:
			return
		case <-tick.C:
			if err := k.save(); err != nil {
				k.app.Logger().Error("analytics: save the counts", slog.String("error", err.Error()))
			}
			if k.fresh.Swap(false) {
				k.refresh()
			}
		}
	}
}

// end saves the last counts.
func (k *counter) end() {
	started := true
	k.once.Do(func() { started = false })
	if started {
		select {
		case <-k.stop:
			return // it ended before
		default:
			close(k.stop)
		}
		<-k.done
	}
	if err := k.save(); err != nil {
		k.app.Logger().Error("analytics: the last counts are lost", slog.String("error", err.Error()))
	}
}

// save adds the counts to the records of their days. After an error they stay
// in memory for the next time.
//
// It writes with SQL: a save through PocketBase would run the app's hooks and
// check the open pages each minute.
func (k *counter) save() error {
	k.saving.Lock()
	defer k.saving.Unlock()
	k.mu.Lock()
	open := k.open
	k.open = map[key]*counts{}
	clear(k.sites)
	k.mu.Unlock()
	if len(open) == 0 {
		return nil
	}
	err := k.app.RunInTransaction(func(tx core.App) error {
		// This changes nothing. A transaction that begins with a write waits
		// for another program that writes. One that begins with a read fails
		// at its first write when the other one was faster.
		if _, err := tx.NonconcurrentDB().NewQuery("UPDATE {{" + Collection + "}} SET [[views]] = [[views]] WHERE 0").Execute(); err != nil {
			return err
		}
		for at, c := range open {
			ok, err := k.wanted(tx, at.site)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			if err := k.saveDay(tx, at.site, at.day, c); err != nil {
				return fmt.Errorf("the counts of %s: %w", at.day, err)
			}
		}
		return nil
	})
	if err != nil {
		k.keep(open)
		return err
	}
	k.fresh.Store(true)
	return nil
}

// keep puts counts back that could not be saved, beside those since then.
func (k *counter) keep(open map[key]*counts) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for at, c := range open {
		if now := k.open[at]; now != nil {
			now.join(c)
		} else {
			k.open[at] = c
		}
	}
}

// wanted says whether the counts of the site are: not when it is deleted or
// turned off. Another program can delete a site too, so only the database
// knows.
func (k *counter) wanted(tx core.App, site string) (bool, error) {
	if site == "" {
		return true, nil
	}
	s := k.cfg.Site
	if s.Collection == "" {
		return false, nil
	}
	where := dbx.HashExp{"id": site}
	if s.Off != "" {
		where[s.Off] = false
	}
	var id string
	err := tx.DB().Select("id").From(s.Collection).Where(where).Limit(1).Row(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// row is a record of Collection.
type row struct {
	Day     string `db:"day"`
	Views   int    `db:"views"`
	Pages   list   `db:"pages"`
	Results list   `db:"results"`
	Sources list   `db:"sources"`
}

// list is a JSON field with a number for each name.
type list map[string]int

func (l *list) Scan(v any) error {
	*l = list{}
	switch v := v.(type) {
	case string:
		l.read([]byte(v))
	case []byte:
		l.read(v)
	}
	return nil
}

// read takes what is no list of counts for an empty one: somebody changed it
// by hand, and that must not stop the counting.
func (l *list) read(data []byte) {
	if json.Unmarshal(data, l) != nil {
		*l = list{}
	}
}

func (k *counter) saveDay(tx core.App, site, day string, c *counts) error {
	where := dbx.HashExp{"day": day}
	if p := k.cfg.Site.Param; p != "" {
		where[p] = site
	}
	old := row{}
	err := tx.DB().Select("day", "views", "pages", "results", "sources").From(Collection).Where(where).Limit(1).One(&old)
	is := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	all := newCounts()
	all.join(c)
	all.join(&counts{old.Views, old.Pages, old.Results, old.Sources})
	set := dbx.Params{"views": all.views}
	for name, l := range map[string]map[string]int{"pages": all.pages, "results": all.results, "sources": all.sources} {
		data, err := json.Marshal(l)
		if err != nil {
			return err
		}
		set[name] = string(data)
	}
	if is {
		_, err = tx.NonconcurrentDB().Update(Collection, set, where).Execute()
		return err
	}
	maps.Copy(set, dbx.Params(where))
	_, err = tx.NonconcurrentDB().Insert(Collection, set).Execute()
	return err
}

func (k *counter) deleteOld() {
	first := k.now().In(k.cfg.Zone).AddDate(0, -k.cfg.Months, 0).Format(dayFormat)
	_, err := k.app.NonconcurrentDB().Delete(Collection, dbx.NewExp("[[day]] < {:first}", dbx.Params{"first": first})).Execute()
	if err != nil {
		k.app.Logger().Error("analytics: delete the old numbers", slog.String("error", err.Error()))
	}
}

// makeCollection makes the collection at the first start. sites is that of
// Config.Site, or nil. An app that had no sites before keeps its numbers as
// those of the app itself.
func (k *counter) makeCollection(sites *core.Collection) error {
	param := k.cfg.Site.Param
	col, err := k.app.FindCollectionByNameOrId(Collection)
	isNew := errors.Is(err, sql.ErrNoRows)
	if isNew {
		col = core.NewBaseCollection(Collection)
		col.Fields.Add(
			&core.TextField{Name: "day", Required: true},
			&core.NumberField{Name: "views", OnlyInt: true},
			&core.JSONField{Name: "pages"},
			&core.JSONField{Name: "results"},
			&core.JSONField{Name: "sources"},
		)
	} else if err != nil {
		return err
	}
	// Without its field in the Config, the numbers of all sites would mix.
	for _, f := range col.Fields {
		if r, ok := f.(*core.RelationField); ok && r.Name != param {
			return fmt.Errorf("the collection %s has numbers for each %q, but Config.Site.Param is %q", Collection, r.Name, param)
		}
	}
	unique := "day"
	if param != "" {
		unique = param + "`, `day"
		if f := col.Fields.GetByName(param); f == nil {
			col.Fields.Add(&core.RelationField{Name: param, CollectionId: sites.Id, MaxSelect: 1, CascadeDelete: true})
		} else if _, ok := f.(*core.RelationField); !ok {
			return fmt.Errorf("Config.Site.Param %q is the name of another field of %s", param, Collection)
		} else {
			return nil
		}
	} else if !isNew {
		return nil
	}
	col.Indexes = []string{"CREATE UNIQUE INDEX `idx_" + Collection + "_day` ON `" + Collection + "` (`" + unique + "`)"}
	return k.app.Save(col)
}
