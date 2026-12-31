// Package analytics shows how often the pages of an lvtpb app are opened and
// what came of it, such as orders or sign-ups. It adds up numbers, and they
// say nothing about who opened a page: no cookie, no script, no IP address, no
// browser name, no full address. PocketBase's own request log is another
// matter. It keeps the address, the IP and the browser name of each request
// for some days, as its settings under Logs say.
//
//	cfg := lvtpb.Config{Pages: pages}
//	analytics.Register(app, &cfg, analytics.Config{
//		Page:    "statistics",
//		Allow:   func(user, _ *core.Record) bool { return user.Verified() && user.Email() == "me@example.com" },
//		Results: []string{"order"},
//	})
//	lvtpb.Register(app, cfg)
//
// A page view is a page that a browser asked for and got. One person who
// opens a page twice counts twice, and so does a reload. A step back counts
// only if the browser loads the page again. A click on a tab or a search link
// that the open page answers over its live connection is no new view. Programs
// that say what they are, such as search engines and link previews, do not
// count, and nor does a page that the browser loads ahead of time.
//
// Over https, Chrome and Edge ask for the page of a link when the user presses
// the button. This counts, also if the user then does not open the page.
//
// An action counts a result with one line, where it made something new:
//
//	analytics.Add(app, nil, "order")
//
// An address that the app prints or sends can carry a mark from
// Config.Sources, as in https://example.com/menu?via=poster. The numbers then
// say how many page views came that way.
//
// The numbers of a day are one record of the collection analytics_days. Its
// lists are separate: nothing says which page or source an order came from.
// The collection has no rules, so only the app's own code can read it.
// Counts are kept in memory and saved once a minute and when the app stops. A
// crash loses at most the last minute.
package analytics

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"github.com/livetemplate/lvt/lvtpb"
)

const (
	// Collection is the collection with one record for each day, and for
	// each site when Config.Site is set.
	Collection = "analytics_days"
	// DefaultMonths is the default of Config.Months.
	DefaultMonths = 25

	storeKey = "lvtpb/analytics"
	hookID   = "lvtpb/analytics"
	// sourceParam is the query parameter with the mark of a source.
	sourceParam = "via"
	saveEvery   = time.Minute
)

// Config configures Register.
type Config struct {
	// Pages are the pages to count, by their lvtpb name, such as "index",
	// "menu" or "{shop}/orders". A page that is not here does not count.
	// A collection's own page at /<collection> counts only once it has a
	// file. Default: every page in lvtpb's Config.Pages.
	Pages []string

	// Results are the names that Add takes, in the order to show them.
	Results []string

	// Groups put pages and results together on the dashboard, such as the
	// order page and the orders. Default: one list of pages and one of
	// results.
	Groups []Group

	// Sources are the marks to count in ?via=, such as "poster".
	Sources []string

	// Site is set by an app whose pages belong to many shops, teams or
	// other tenants. Each then has numbers of its own.
	Site Site

	// Page is the name of the dashboard page, such as "statistics" for
	// /statistics or "{shop}/statistics" for one at each site. A file with
	// this name in lvtpb's Config.Pages is the frame, and shows the numbers
	// where it has {{template "analytics" .}}. Default: "", no dashboard.
	Page string

	// OwnPage is the name of a second dashboard, for the pages that belong
	// to no site, such as "admin/statistics".
	OwnPage string

	// Allow says whether user may see the dashboard of site, and turn its
	// numbers off. site is nil for the numbers of the app itself. Everybody
	// else gets the not-found page. Needed with Page or OwnPage. Anybody can
	// sign up with any address, so an email counts only when it is verified,
	// and a field only when the collection's rules keep users from setting it.
	Allow func(user, site *core.Record) bool

	// Skip leaves a page view out, such as that of the owner. user is the
	// signed-in user or guest, or nil. It runs after the page, only for a
	// view that would count. The request has the address as it was sent, and
	// the page's path parameters: e.Request.PathValue("shop").
	Skip func(e *core.RequestEvent, user *core.Record) bool

	// Zone is the time zone of the days. Default: time.Local.
	Zone *time.Location

	// Months is how long the numbers are kept. Default: 25, so that a month
	// can be compared with that of the year before.
	Months int
}

// Group is one list on the dashboard. The names show as the app's messages
// "analytics:<name>" in Config.Locales, such as "analytics:order". The name
// of a page there is its route: "analytics:/{shop}/menu".
type Group struct {
	Name    string
	Pages   []string // names from Config.Pages
	Results []string // names from Config.Results
}

// Site says what the pages of one tenant have in common. With pages such as
// "{shop}/menu", it is Site{Collection: "shops", Field: "slug", Param: "shop"}.
type Site struct {
	// Collection has a record for each site. When it is deleted, its numbers
	// go with it.
	Collection string
	// Field is the field with the value in the address.
	Field string
	// Param is the path parameter, and the name of the relation field in
	// the collection analytics_days.
	Param string
	// Off is a bool field of Collection that turns counting off for a site.
	// The dashboard has a button for it. Default: "", always on.
	Off string
}

// Register counts the pages of app while it serves. Call it before
// lvtpb.Register, with the whole Config that goes there: the dashboard adds
// its page, its controller and its texts to it.
func Register(app core.App, cfg *lvtpb.Config, c Config) {
	c.Zone = cmp.Or(c.Zone, time.Local)
	if c.Months <= 0 {
		c.Months = DefaultMonths
	}
	k := &counter{app: app, cfg: c, now: time.Now, open: map[key]*counts{}, sites: map[string]string{}, stop: make(chan struct{}), done: make(chan struct{})}
	k.users, k.guests, k.cookie = cmp.Or(cfg.AuthCollection, "users"), cfg.GuestCollection, cmp.Or(cfg.CookieName, "pb_auth")
	app.Store().Set(storeKey, k)
	pages, pagesErr := cfg.Pages, k.addPages(cfg)
	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{Id: hookID, Func: func(e *core.ServeEvent) error {
		if err := cmp.Or(pagesErr, k.prepare(pages)); err != nil {
			return fmt.Errorf("analytics: %w", err)
		}
		// Outside the other middlewares: one that compresses can hold the
		// status back until it ends.
		e.Router.Bind(&hook.Handler[*core.RequestEvent]{Id: hookID, Priority: -1, Func: k.count})
		if err := e.Next(); err != nil {
			return err
		}
		if !k.connected() {
			return errors.New("analytics: call Register before lvtpb.Register, and after the last change to its Config")
		}
		k.once.Do(func() { go k.loop() })
		return nil
	}})
	// After the server ended, and before the database closes. The number is
	// also before that of lvtpb/backup, so that a backup has the last counts.
	app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Id: hookID, Priority: -1000, Func: func(e *core.TerminateEvent) error {
		k.end()
		return e.Next()
	}})
	app.Cron().MustAdd("__lvtpbAnalytics__", "17 3 * * *", func() {
		k.deleteOld()
	})
}

// Add counts one result, such as an order. site is the record of
// Config.Site.Collection that it belongs to, or nil for the app itself. Call
// it where the action made something new, not where a second tap finds the
// same order again. It logs a name that Config.Results does not have.
func Add(app core.App, site *core.Record, result string) {
	k := of(app)
	if k == nil {
		return
	}
	if !slices.Contains(k.cfg.Results, result) {
		app.Logger().Error("analytics: Config.Results does not have this name", slog.String("result", result))
		return
	}
	at := key{day: k.today()}
	if site != nil {
		at.site = site.Id
	}
	k.add(at, func(c *counts) { c.results[result]++ })
}

func of(app core.App) *counter {
	k, _ := app.Store().Get(storeKey).(*counter)
	return k
}

// ownPages are the pages that lvtpb serves without a file of the app.
var ownPages = []string{"index", "signin", "signin-code", "signup", "forgot-password", "account"}

// prepare checks the Config and makes the collection.
func (k *counter) prepare(pages fs.FS) error {
	c := &k.cfg
	var all []string
	if pages != nil {
		var err error
		if all, err = pageNames(pages); err != nil {
			return fmt.Errorf("list the pages: %w", err)
		}
	}
	names := c.Pages
	if names == nil {
		names = all
	}
	k.pages, k.routes = map[string]bool{}, nil
	for _, name := range names {
		if !slices.ContainsFunc(slices.Concat(all, ownPages), func(is string) bool { return route(is) == route(name) }) {
			return fmt.Errorf("Config.Pages has %q, but lvtpb's Config.Pages has no file for it", name)
		}
		if r := route(name); !k.pages[r] && !slices.Contains(k.dashboards(), name) {
			k.pages[r], k.routes = true, append(k.routes, r)
		}
	}
	for _, g := range c.Groups {
		for _, name := range g.Pages {
			if !k.pages[route(name)] {
				return fmt.Errorf("Config.Groups has the page %q, which is not counted", name)
			}
		}
		for _, name := range g.Results {
			if !slices.Contains(c.Results, name) {
				return fmt.Errorf("Config.Groups has the result %q, which Config.Results does not have", name)
			}
		}
	}
	if c.Site == (Site{}) {
		return k.makeCollection(nil)
	}
	s := c.Site
	if s.Collection == "" || s.Field == "" || s.Param == "" {
		return errors.New("Config.Site needs Collection, Field and Param")
	}
	sites, err := k.app.FindCollectionByNameOrId(s.Collection)
	if err != nil {
		return fmt.Errorf("Config.Site.Collection %q: %w", s.Collection, err)
	}
	if sites.Fields.GetByName(s.Field) == nil {
		return fmt.Errorf("Config.Site.Field: the collection %s has no field %q", s.Collection, s.Field)
	}
	if _, ok := sites.Fields.GetByName(s.Off).(*core.BoolField); s.Off != "" && !ok {
		return fmt.Errorf("Config.Site.Off: the collection %s has no bool field %q", s.Collection, s.Off)
	}
	return k.makeCollection(sites)
}

// pageNames are the pages under fsys, without the parts that are no page of
// their own.
func pageNames(fsys fs.FS) (names []string, err error) {
	err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), "_") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if name, ok := strings.CutSuffix(p, ".tmpl"); ok && !d.IsDir() && name != "layout" && name != "not-found" {
			names = append(names, name)
		}
		return nil
	})
	return names, err
}

// route is the address of a page, such as "/" for "index" and "/{shop}" for
// "{shop}/index".
func route(name string) string {
	name = strings.Trim(name, "/")
	if dir, last := path.Split(name); last == "index" {
		name = strings.TrimSuffix(dir, "/")
	} else if name == "signin-code" {
		name = "signin/code"
	}
	return "/" + name
}
