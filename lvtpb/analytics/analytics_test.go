package analytics

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/lvtpb"
)

const phone = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/22B83 Instagram 361.0.0.35.82 (iPhone15,2; iOS 18_1; de_DE)"

// ticket sends a visitor who has a number on to it, as a queue does.
type ticket struct{ lvtpb.Page }

func (*ticket) Mount(st lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	if ctx.GetString("keep") != "" {
		return st, ctx.Redirect("/bakery/menu?via=poster", http.StatusSeeOther)
	}
	if ctx.GetString("known") != "" || ctx.GetString("via") == "gone" {
		return st, ctx.Redirect("/bakery/orders/secret-code", http.StatusSeeOther)
	}
	return st, nil
}

type world struct {
	*tests.TestApp
	k    *counter
	shop *core.Record
	mux  http.Handler
	now  atomic.Pointer[time.Time]
}

func newWorld(t testing.TB, change ...func(*Config)) *world {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	w := &world{TestApp: app}
	w.set(time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC))
	shops := core.NewBaseCollection("shops")
	shops.ListRule = types.Pointer("")
	shops.Fields.Add(&core.TextField{Name: "slug"}, &core.BoolField{Name: "uncounted"})
	if err := app.Save(shops); err != nil {
		t.Fatal(err)
	}
	w.shop = w.addShop(t, "bakery")
	page := func(text string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(`{{define "title"}}T{{end}}{{define "page"}}<h1>` + text + `</h1>{{end}}`)}
	}
	ofShop := func(text string) *fstest.MapFile {
		return page(text + `{{range .Live.shop}}{{.slug}}{{end}}`)
	}
	pages := lvtpb.Config{
		Pages: fstest.MapFS{
			"index.tmpl": page("home"), "about.tmpl": page("about"), "hidden.tmpl": page("hidden"),
			"{shop}/index.tmpl": ofShop("shop"), "{shop}/menu.tmpl": ofShop("menu"), "{shop}/orders/{order}.tmpl": ofShop("order"),
			"{shop}/queue/index.tmpl": ofShop("queue"), "{shop}/open.tmpl": page("for any name"),
		},
		Live:        lvtpb.Queries{"shop": lvtpb.Query("shops").Filter("slug = {:shop}").Required()},
		Controllers: map[string]any{"{shop}/queue/index": &ticket{}},
	}
	c := Config{
		Pages:   []string{"index", "about", "{shop}/index", "{shop}/menu", "{shop}/orders/{order}", "{shop}/queue/index"},
		Results: []string{"order"}, Sources: []string{"poster"},
		Site: Site{Collection: "shops", Field: "slug", Param: "shop", Off: "uncounted"},
		Zone: berlin(t),
	}
	for _, f := range change {
		f(&c)
	}
	Register(app, &pages, c)
	w.k = of(app)
	w.k.now = func() time.Time { return *w.now.Load() }
	lvtpb.Register(app, pages)
	noTimer(app)
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: router, Server: &http.Server{}}); err != nil {
		t.Fatal(err)
	}
	if w.mux, err = router.BuildMux(); err != nil {
		t.Fatal(err)
	}
	return w
}

// noTimer stops PocketBase from starting its timed jobs. Its ticker has a data
// race with the end of an app at a full minute.
func noTimer(app core.App) { app.OnServe().Unbind("__pbCronStart__") }

func (w *world) set(now time.Time) { w.now.Store(&now) }

func berlin(t testing.TB) *time.Location {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return zone
}

func (w *world) addShop(t testing.TB, slug string) *core.Record {
	t.Helper()
	col, err := w.FindCollectionByNameOrId("shops")
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(col)
	r.Set("slug", slug)
	if err := w.Save(r); err != nil {
		t.Fatal(err)
	}
	return r
}

// open asks for a page as a phone does. headers are pairs, and a value ""
// takes the header out.
func (w *world) open(address string, headers ...string) int {
	return w.ask(http.MethodGet, address, headers...)
}

func (w *world) ask(method, address string, headers ...string) int {
	r := httptest.NewRequest(method, address, nil)
	r.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	r.Header.Set("User-Agent", phone)
	r.RemoteAddr = "203.0.113.77:4711"
	for i := 0; i+1 < len(headers); i += 2 {
		if r.Header.Set(headers[i], headers[i+1]); headers[i+1] == "" {
			r.Header.Del(headers[i])
		}
	}
	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, r)
	return rec.Code
}

// days are the saved numbers as text, by the site's ID and the day.
func (w *world) days(t testing.TB) map[string]string {
	t.Helper()
	if err := w.k.save(); err != nil {
		t.Fatal(err)
	}
	recs, err := w.FindAllRecords(Collection)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range recs {
		got[strings.TrimSpace(r.GetString("shop")+" "+r.GetString("day"))] = fmt.Sprintf("%d %s %s %s", r.GetInt("views"), r.GetString("pages"), r.GetString("results"), r.GetString("sources"))
	}
	return got
}

func (w *world) want(t testing.TB, want map[string]string) {
	t.Helper()
	if got := w.days(t); !maps.Equal(got, want) {
		t.Errorf("the numbers are\n%v, want\n%v", got, want)
	}
}

// TestCount_Requests: a page that a person asked for counts once, by the
// pattern of its address, and nothing else does.
func TestCount_Requests(t *testing.T) {
	none := map[string]string{}
	const session = "livetemplate-id=anon-1" // of the page with the link
	site := func(numbers string) map[string]string { return map[string]string{"SHOP 2027-01-15": numbers} }
	own := func(numbers string) map[string]string { return map[string]string{"2027-01-15": numbers} }
	for _, c := range []struct {
		name string
		do   func(*world) int
		code int
		want map[string]string
	}{
		{"a page", func(w *world) int { return w.open("/bakery/menu") }, 200, site(`1 {"/{shop}/menu":1} {} {}`)},
		{"the page of a folder", func(w *world) int { return w.open("/bakery") }, 200, site(`1 {"/{shop}":1} {} {}`)},
		{"the start page", func(w *world) int { return w.open("/") }, 200, own(`1 {"/":1} {} {}`)},
		{"a page of the app itself", func(w *world) int { return w.open("/about") }, 200, own(`1 {"/about":1} {} {}`)},
		{"a page with a secret", func(w *world) int { return w.open("/bakery/orders/k3jx81?token=abc") }, 200, site(`1 {"/{shop}/orders/{order}":1} {} {}`)},
		{"a click on a link in the live page", func(w *world) int {
			return w.open("/bakery/menu", "Accept", "text/html", "Sec-Fetch-Mode", "cors", "Sec-Fetch-Dest", "empty")
		}, 200, site(`1 {"/{shop}/menu":1} {} {}`)},
		{"a poster", func(w *world) int { return w.open("/bakery/menu?via=poster") }, 200, site(`1 {"/{shop}/menu":1} {} {"poster":1}`)},
		{"an unknown source", func(w *world) int { return w.open("/bakery/menu?via=mum") }, 200, site(`1 {"/{shop}/menu":1} {} {}`)},
		{"a poster that leads on to the order", func(w *world) int { return w.open("/bakery/queue?via=poster&known=1") }, 303, site(`0 {} {} {"poster":1}`)},
		{"a poster whose page sends on with the mark", func(w *world) int { return w.open("/bakery/queue?via=poster&keep=1") }, 303, none},
		{"the mark again, from this same site", func(w *world) int { return w.open("/bakery/menu?via=poster", "Sec-Fetch-Site", "same-origin") }, 200, site(`1 {"/{shop}/menu":1} {} {}`)},
		{"a redirect", func(w *world) int { return w.open("/bakery/queue?known=1") }, 303, none},
		{"a page that is not on the list", func(w *world) int { return w.open("/hidden") }, 200, none},
		{"a missing page", func(w *world) int { return w.open("/bakery/nothing/here/at/all") }, 404, none},
		{"a missing shop", func(w *world) int { return w.open("/butcher/menu") }, 404, none},
		{"HEAD", func(w *world) int { return w.ask(http.MethodHead, "/bakery/menu") }, 0, none},
		{"a file", func(w *world) int { return w.open("/bakery/menu", "Accept", "image/webp,*/*") }, 0, none},
		{"the API", func(w *world) int { return w.open("/api/health") }, 200, none},
		{"a press on a link of the page", func(w *world) int {
			return w.open("/bakery/menu?via=poster", "Sec-Purpose", "prefetch", "Sec-Speculation-Tags", `"lvt"`, "Sec-Fetch-Site", "none", "Cookie", session)
		}, 200, site(`1 {"/{shop}/menu":1} {} {}`)},
		{"a press that core refuses, and then the click", func(w *world) int {
			if code := w.open("/bakery/menu", "Sec-Purpose", "prefetch", "Sec-Speculation-Tags", `"lvt"`, "Cookie", session+"; lvt-flash=done%3DSaved"); code != 503 {
				return code
			}
			return w.open("/bakery/menu", "Cookie", session)
		}, 200, site(`1 {"/{shop}/menu":1} {} {}`)},
		{"a page that a rule of the app loads ahead of time", func(w *world) int {
			return w.open("/bakery/menu", "Sec-Purpose", "prefetch", "Sec-Speculation-Tags", "null", "Cookie", session)
		}, 200, none},
		{"a page loaded ahead of time", func(w *world) int {
			return w.open("/bakery/menu", "Sec-Purpose", "prefetch;prerender", "Cookie", session)
		}, 200, none},
		{"a link preview", func(w *world) int { return w.open("/bakery/menu", "User-Agent", "WhatsApp/2.23.20.0") }, 200, none},
		{"a search engine", func(w *world) int {
			return w.open("/bakery/menu", "User-Agent", "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)")
		}, 200, none},
		{"no browser name", func(w *world) int { return w.open("/bakery/menu", "User-Agent", "") }, 200, none},
		{"the live connection", func(w *world) int {
			return w.open("/bakery/menu", "Upgrade", "websocket", "Connection", "Upgrade", "Sec-WebSocket-Version", "13", "Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		}, 0, none},
		{"a result", func(w *world) int { Add(w, w.shop, "order"); Add(w, w.shop, "order"); return 0 }, 0, site(`0 {} {"order":2} {}`)},
		{"a result of the app itself", func(w *world) int { Add(w, nil, "order"); return 0 }, 0, own(`0 {} {"order":1} {}`)},
		{"an unknown result", func(w *world) int { Add(w, w.shop, "ordre"); return 0 }, 0, none},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			if code := c.do(w); c.code != 0 && code != c.code {
				t.Errorf("the answer is %d, want %d", code, c.code)
			}
			want := map[string]string{}
			for at, numbers := range c.want {
				want[strings.Replace(at, "SHOP", w.shop.Id, 1)] = numbers
			}
			w.want(t, want)
		})
	}
}

// TestCount_Skip: the app leaves out its own people by the cookie that signs
// them in, and sees the address as it was sent.
func TestCount_Skip(t *testing.T) {
	w := newWorld(t, func(c *Config) {
		c.Skip = func(e *core.RequestEvent, user *core.Record) bool {
			return e.Request.URL.Query().Has("token") || user != nil && user.Email() == e.Request.PathValue("shop")+"@example.com"
		}
	})
	w.open("/bakery/queue?token=12")
	w.open("/bakery/queue", "Cookie", w.user(t, "bakery"))
	w.open("/bakery/queue", "Cookie", "pb_auth=forged")
	w.open("/bakery/menu", "Cookie", w.user(t, "florist"))
	w.want(t, map[string]string{w.shop.Id + " 2027-01-15": `2 {"/{shop}/menu":1,"/{shop}/queue":1} {} {}`})
}

// TestCount_DefaultPages: without Config.Pages, all pages of the app count.
func TestCount_DefaultPages(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.Pages = nil })
	w.open("/hidden")
	w.open("/bakery")
	w.open("/signin")
	w.want(t, map[string]string{"2027-01-15": `1 {"/hidden":1} {} {}`, w.shop.Id + " 2027-01-15": `1 {"/{shop}":1} {} {}`})
}

// TestStore_NoVisitor: nothing about a visitor is in the database file.
func TestStore_NoVisitor(t *testing.T) {
	w := newWorld(t)
	for i := range 100 {
		w.open(fmt.Sprintf("/bakery/orders/secret-%d?token=hush-%d&via=poster", i, i), "Referer", "https://example.com/from-here", "Cookie", "pb_auth=cookie-value")
	}
	w.want(t, map[string]string{w.shop.Id + " 2027-01-15": `100 {"/{shop}/orders/{order}":100} {} {"poster":100}`})
	found := false
	for _, name := range []string{"data.db", "data.db-wal"} {
		data, err := os.ReadFile(filepath.Join(w.DataDir(), name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		found = found || bytes.Contains(data, []byte("/{shop}/orders/{order}"))
		for _, secret := range []string{"203.0.113.77", "iPhone15", "Instagram", "secret-", "hush-", "from-here", "cookie-value"} {
			if bytes.Contains(data, []byte(secret)) {
				t.Errorf("%s has %q", name, secret)
			}
		}
	}
	if !found {
		t.Error("the test does not look where the numbers are")
	}
}

// TestStore_Stop: a stop saves the last counts, before the handlers that end
// a backup and before the database closes. A second stop is harmless.
func TestStore_Stop(t *testing.T) {
	w := newWorld(t)
	w.open("/bakery/menu")
	views := -1
	w.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Priority: -999, Func: func(e *core.TerminateEvent) error {
		_ = w.DB().Select("views").From(Collection).Row(&views)
		return e.Next()
	}})
	for range 2 {
		if err := w.OnTerminate().Trigger(&core.TerminateEvent{App: w}, func(*core.TerminateEvent) error { return nil }); err != nil || views != 1 {
			t.Fatalf("after the stop: %d views, %v", views, err)
		}
	}
}

// TestStore_Again: a later save adds to the day.
func TestStore_Again(t *testing.T) {
	w := newWorld(t)
	for range 2 {
		w.open("/bakery/menu?via=poster")
		w.open("/bakery")
		Add(w, w.shop, "order")
		if err := w.k.save(); err != nil {
			t.Fatal(err)
		}
	}
	w.want(t, map[string]string{w.shop.Id + " 2027-01-15": `4 {"/{shop}":2,"/{shop}/menu":2} {"order":2} {"poster":2}`})
}

// TestStore_Midnight: a view belongs to the day in the app's time zone, also
// when it is saved after midnight, and on the days with 23 and 25 hours.
func TestStore_Midnight(t *testing.T) {
	w := newWorld(t)
	for _, at := range []string{
		"2027-01-15T22:59:59Z", "2027-01-15T23:00:00Z", // midnight in winter
		"2027-03-28T21:59:59Z", "2027-03-28T22:00:00Z", // 23 hours
		"2027-10-30T22:00:00Z", "2027-10-31T22:59:59Z", "2027-10-31T23:00:00Z", // 25 hours
	} {
		now, _ := time.Parse(time.RFC3339, at)
		w.set(now)
		w.open("/about")
	}
	one, two := `1 {"/about":1} {} {}`, `2 {"/about":2} {} {}`
	w.want(t, map[string]string{"2027-01-15": one, "2027-01-16": one, "2027-03-28": one, "2027-03-29": one, "2027-10-31": two, "2027-11-01": one})
}

// TestStore_Deleted: the numbers go with their shop, and counts that were
// still in memory do not bring them back, also when another program deleted it.
func TestStore_Deleted(t *testing.T) {
	w := newWorld(t)
	other := w.addShop(t, "florist")
	w.open("/bakery/menu")
	w.open("/florist/menu")
	if n := len(w.days(t)); n != 2 {
		t.Fatalf("%d records, want 2", n)
	}
	w.open("/bakery/menu")
	Add(w, w.shop, "order")
	if err := w.Delete(w.shop); err != nil {
		t.Fatal(err)
	}
	w.want(t, map[string]string{other.Id + " 2027-01-15": `1 {"/{shop}/menu":1} {} {}`})

	last := w.addShop(t, "chemist")
	w.open("/chemist/menu")
	Add(w, last, "order")
	if _, err := w.NonconcurrentDB().Delete("shops", dbx.HashExp{"id": last.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	w.want(t, map[string]string{other.Id + " 2027-01-15": `1 {"/{shop}/menu":1} {} {}`})
}

// TestStore_Off: a shop can turn the numbers off, and keeps those it had.
func TestStore_Off(t *testing.T) {
	w := newWorld(t)
	w.open("/bakery/menu")
	if err := w.k.save(); err != nil {
		t.Fatal(err)
	}
	w.shop.Set("uncounted", true)
	if err := w.Save(w.shop); err != nil {
		t.Fatal(err)
	}
	w.open("/bakery/menu")
	Add(w, w.shop, "order")
	w.want(t, map[string]string{w.shop.Id + " 2027-01-15": `1 {"/{shop}/menu":1} {} {}`})
}

// TestStore_Error: counts that could not be saved stay for the next time,
// each once.
func TestStore_Error(t *testing.T) {
	w := newWorld(t)
	w.open("/bakery/menu")
	w.open("/about")
	rename := func(from, to string) {
		t.Helper()
		if _, err := w.NonconcurrentDB().NewQuery("ALTER TABLE {{" + from + "}} RENAME TO {{" + to + "}}").Execute(); err != nil {
			t.Fatal(err)
		}
	}
	rename(Collection, "elsewhere")
	if err := w.k.save(); err == nil {
		t.Fatal("a save without the table says nothing")
	}
	w.open("/bakery/menu")
	// This one counted while the save failed.
	during := newCounts()
	during.views, during.pages["/about"] = 1, 1
	w.k.keep(map[key]*counts{{day: "2027-01-15"}: during})
	rename("elsewhere", Collection)
	w.want(t, map[string]string{"2027-01-15": `2 {"/about":2} {} {}`, w.shop.Id + " 2027-01-15": `2 {"/{shop}/menu":2} {} {}`})
}

// TestStore_Months: numbers older than Config.Months go.
func TestStore_Months(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.Months = 2 })
	for _, day := range []string{"2026-11-14", "2026-11-15", "2027-01-15"} {
		now, _ := time.Parse("2006-01-02 15", day+" 12")
		w.set(now)
		w.open("/about")
	}
	if n := len(w.days(t)); n != 3 {
		t.Fatalf("%d records, want 3", n)
	}
	w.k.deleteOld()
	one := `1 {"/about":1} {} {}`
	w.want(t, map[string]string{"2026-11-15": one, "2027-01-15": one})
}

// TestStore_Private: the numbers are not in the REST API.
func TestStore_Private(t *testing.T) {
	w := newWorld(t)
	w.open("/bakery/menu")
	w.days(t)
	if code := w.open("/api/collections/"+Collection+"/records", "Accept", "application/json"); code != http.StatusForbidden {
		t.Errorf("the API answers %d", code)
	}
}

// TestPrepare: a Config that cannot work stops the start and says why.
func TestPrepare(t *testing.T) {
	for _, c := range []struct {
		site Site
		want string
	}{
		{Site{Collection: "shops"}, "needs Collection, Field and Param"},
		{Site{Collection: "nothing", Field: "slug", Param: "shop"}, `Config.Site.Collection "nothing"`},
		{Site{Collection: "users", Field: "name", Param: "day"}, "name of another field"},
		{Site{Collection: "users", Field: "slugg", Param: "shop"}, `no field "slugg"`},
		{Site{Collection: "users", Field: "name", Param: "shop", Off: "nope"}, `no bool field "nope"`},
		{Site{Collection: "users", Field: "name", Param: "shop", Off: "name"}, `no bool field "name"`},
	} {
		app, err := tests.NewTestApp()
		if err != nil {
			t.Fatal(err)
		}
		k := &counter{app: app, cfg: Config{Site: c.site}}
		if err := k.prepare(nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.site, err, c.want)
		}
		app.Cleanup()
	}
}

// BenchmarkCount is what counting adds to a page: the same request with and
// without it.
func BenchmarkCount(b *testing.B) {
	for name, pages := range map[string][]string{"counted": {"about"}, "not-counted": {"hidden"}} {
		b.Run(name, func(b *testing.B) {
			w := newWorld(b, func(c *Config) { c.Pages = pages })
			b.ReportAllocs()
			for b.Loop() {
				w.open("/about")
			}
		})
	}
	b.Run("only-the-count", func(b *testing.B) {
		w := newWorld(b)
		r := httptest.NewRequest(http.MethodGet, "/bakery/menu", nil)
		r.Header.Set("Accept", "text/html")
		r.Header.Set("User-Agent", phone)
		b.ReportAllocs()
		for b.Loop() {
			if asksForPage(r) {
				w.k.add(key{day: w.k.today(), site: w.shop.Id}, func(c *counts) { c.views++; c.pages["/{shop}/menu"]++ })
			}
		}
	})
}

// TestAsksForPage has the requests that the pages themselves refuse today.
func TestAsksForPage(t *testing.T) {
	for _, c := range []struct {
		method, header, value string
		want                  bool
	}{
		{http.MethodGet, "", "", true},
		{http.MethodHead, "", "", false},
		{http.MethodPost, "", "", false},
		{http.MethodGet, "Upgrade", "websocket", false},
		{http.MethodGet, "Purpose", "prefetch", false},
		{http.MethodGet, "X-Moz", "prefetch", false},
	} {
		r := httptest.NewRequest(c.method, "/", nil)
		r.Header.Set("Accept", "text/html")
		r.Header.Set("User-Agent", phone)
		if c.header != "" {
			r.Header.Set(c.header, c.value)
		}
		if got := asksForPage(r); got != c.want {
			t.Errorf("%s %s %s: %v", c.method, c.header, c.value, got)
		}
	}
}

// TestPrepare_Pages: a name that no page has is an error, not a silent zero.
func TestPrepare_Pages(t *testing.T) {
	pages := fstest.MapFS{"menu.tmpl": {}, "{shop}/index.tmpl": {}}
	for name, good := range map[string]bool{"menu": true, "/menu": true, "{shop}": true, "{shop}/index": true, "index": true, "signin-code": true, "menu.tmpl": false, "abuot": false} {
		app, err := tests.NewTestApp()
		if err != nil {
			t.Fatal(err)
		}
		k := &counter{app: app, cfg: Config{Pages: []string{name}}}
		if err := k.prepare(pages); (err == nil) != good {
			t.Errorf("%s: %v", name, err)
		}
		app.Cleanup()
	}
	if route("signin-code") != "/signin/code" {
		t.Error("the code page has another route")
	}
}

// TestPrepare_SiteLater: an app that gets sites keeps its numbers as its own.
// One that loses them does not start, because the numbers would mix.
func TestPrepare_SiteLater(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.Site, c.Pages = Site{}, []string{"about"} })
	w.open("/about")
	if err := w.k.save(); err != nil {
		t.Fatal(err)
	}
	site := Site{Collection: "shops", Field: "slug", Param: "shop"}
	w.k.cfg.Site, w.k.cfg.Pages = site, nil
	for range 2 {
		if err := w.k.prepare(nil); err != nil {
			t.Fatal(err)
		}
	}
	w.k.pages = map[string]bool{"/about": true, "/{shop}/menu": true}
	w.open("/about")
	w.open("/bakery/menu")
	w.want(t, map[string]string{"2027-01-15": `2 {"/about":2} {} {}`, w.shop.Id + " 2027-01-15": `1 {"/{shop}/menu":1} {} {}`})
	for _, param := range []string{"", "store"} {
		w.k.cfg.Site = site
		if w.k.cfg.Site.Param = param; param == "" {
			w.k.cfg.Site = Site{}
		}
		if err := w.k.prepare(nil); err == nil || !strings.Contains(err.Error(), `numbers for each "shop"`) {
			t.Errorf("Param %q: %v", param, err)
		}
	}
}

// TestCount_InventedSites: names that somebody makes up keep nothing in
// memory, also when the app answers them with a page.
func TestCount_InventedSites(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.Pages = append(c.Pages, "{shop}/open") })
	for i := range 50 {
		w.open(fmt.Sprintf("/invented-%d/open", i))
	}
	if len(w.k.open)+len(w.k.sites) != 0 {
		t.Errorf("%d counts and %d names in memory", len(w.k.open), len(w.k.sites))
	}
	w.open("/bakery/open")
	w.want(t, map[string]string{w.shop.Id + " 2027-01-15": `1 {"/{shop}/open":1} {} {}`})
}

// TestCount_Compressed: a middleware that holds the answer back changes no
// number.
func TestCount_Compressed(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.Months = -1 })
	router, err := apis.NewRouter(w)
	if err != nil {
		t.Fatal(err)
	}
	router.Bind(apis.GzipWithConfig(apis.GzipConfig{MinLength: 100_000}))
	if err := w.OnServe().Trigger(&core.ServeEvent{App: w, Router: router, Server: &http.Server{}}); err != nil {
		t.Fatal(err)
	}
	if w.mux, err = router.BuildMux(); err != nil {
		t.Fatal(err)
	}
	w.open("/bakery/menu", "Accept-Encoding", "gzip")
	w.open("/bakery/queue?via=poster&known=1", "Accept-Encoding", "gzip")
	w.want(t, map[string]string{w.shop.Id + " 2027-01-15": `1 {"/{shop}/menu":1} {} {"poster":1}`})
}

// TestAdd_BeforeServe: a command of the app can add a result.
func TestAdd_BeforeServe(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	Register(app, &lvtpb.Config{}, Config{Results: []string{"order"}})
	Add(app, nil, "order")
	if n := len(of(app).open); n != 1 {
		t.Errorf("%d counts", n)
	}
}

// TestStore_Damaged: a list that somebody changed by hand does not stop the
// counting.
func TestStore_Damaged(t *testing.T) {
	w := newWorld(t)
	w.open("/about")
	if err := w.k.save(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`[]`, `"text"`, `null`, `{"/about":"many"}`} {
		if _, err := w.NonconcurrentDB().Update(Collection, dbx.Params{"pages": bad, "views": 1}, dbx.HashExp{"day": "2027-01-15"}).Execute(); err != nil {
			t.Fatal(err)
		}
		w.open("/about")
		w.want(t, map[string]string{"2027-01-15": `2 {"/about":1} {} {}`})
	}
}

// TestRead_Transaction: a read in a transaction of the app does not wait for
// itself.
func TestRead_Transaction(t *testing.T) {
	w := newWorld(t)
	w.open("/about")
	done := make(chan error, 1)
	go func() {
		done <- w.RunInTransaction(func(tx core.App) error {
			_, err := Read(tx, nil, 7)
			return err
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it waits for ever")
	}
	if r, err := Read(w, nil, 7); err != nil || r.Views != 1 {
		t.Errorf("after it: %d views, %v", r.Views, err)
	}
}

// TestStore_OtherWriter: another program that writes at the same time does
// not make a save fail.
func TestStore_OtherWriter(t *testing.T) {
	w := newWorld(t)
	db, err := core.DefaultDBConnect(filepath.Join(w.DataDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = db.NewQuery("UPDATE shops SET uncounted = uncounted").Execute()
			}
		}
	}()
	for i := range 100 {
		w.open("/about")
		if err := w.k.save(); err != nil {
			t.Errorf("save %d: %v", i, err)
			break
		}
	}
	close(stop)
	<-stopped
	_ = db.Close()
}

// TestStore_NameMoves: after the next save, a name in the address belongs to
// the shop that has it now.
func TestStore_NameMoves(t *testing.T) {
	w := newWorld(t)
	one := `1 {"/{shop}/menu":1} {} {}`
	w.open("/bakery/menu")
	w.want(t, map[string]string{w.shop.Id + " 2027-01-15": one})
	w.shop.Set("slug", "old-bakery")
	if err := w.Save(w.shop); err != nil {
		t.Fatal(err)
	}
	other := w.addShop(t, "bakery")
	w.open("/bakery/menu")
	w.want(t, map[string]string{w.shop.Id + " 2027-01-15": one, other.Id + " 2027-01-15": one})
}

// TestCount_SkipUser: only a sign-in of the app's own users reaches Skip.
func TestCount_SkipUser(t *testing.T) {
	var got []string
	w := newWorld(t, func(c *Config) {
		c.Skip = func(_ *core.RequestEvent, user *core.Record) bool {
			if got = append(got, "nobody"); user != nil {
				got[len(got)-1] = user.Collection().Name
			}
			return false
		}
	})
	superuser, err := w.FindFirstRecordByFilter(core.CollectionNameSuperusers, "")
	if err != nil {
		t.Fatal(err)
	}
	token, err := superuser.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	w.open("/about", "Cookie", "pb_auth="+token)
	w.open("/about", "Cookie", w.user(t, "bakery"))
	w.open("/about")
	if want := []string{"nobody", "users", "nobody"}; !slices.Equal(got, want) {
		t.Errorf("Skip got %v, want %v", got, want)
	}
}
