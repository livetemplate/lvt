package analytics

import (
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"github.com/gorilla/websocket"
	"github.com/livetemplate/lvt/lvtpb"
)

func withPages(c *Config) {
	c.Page, c.OwnPage = "{shop}/statistics", "statistics"
	c.Allow = func(user, site *core.Record) bool {
		return site == nil && user.Email() == "boss@example.com" || site != nil && user.Email() == site.GetString("slug")+"@example.com"
	}
}

// user adds a user and returns the cookie that signs them in.
func (w *world) user(t testing.TB, name string) string {
	t.Helper()
	col, err := w.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(col)
	r.SetEmail(name + "@example.com")
	r.SetPassword("1234567890")
	if err := w.Save(r); err != nil {
		t.Fatal(err)
	}
	token, err := r.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	return "pb_auth=" + token
}

var (
	style  = regexp.MustCompile(`(?s)<style>.*?</style>|<title>.*?</title>`)
	tags   = regexp.MustCompile(`<[^>]*>`)
	spaces = regexp.MustCompile(`\s+`)
)

// read returns the code and the plain text of a page.
func (w *world) read(t testing.TB, address, cookie string) (int, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, address, nil)
	r.Header.Set("Accept", "text/html")
	r.Header.Set("User-Agent", phone)
	r.Header.Set("Cookie", cookie)
	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, r)
	body, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	return rec.Code, strings.TrimSpace(html.UnescapeString(spaces.ReplaceAllString(tags.ReplaceAllString(style.ReplaceAllString(string(body), " "), " "), " ")))
}

// put writes the numbers of a day.
func (w *world) put(t testing.TB, site *core.Record, day string, c counts) {
	t.Helper()
	id := ""
	if site != nil {
		id = site.Id
	}
	if err := w.k.saveDay(w, id, day, &c); err != nil {
		t.Fatal(err)
	}
}

// TestRead: the sums of a period that ends today, those of the one before,
// and one entry for each day.
func TestRead(t *testing.T) {
	w := newWorld(t)
	w.put(t, w.shop, "2027-01-01", counts{views: 100})
	w.put(t, w.shop, "2027-01-02", counts{views: 3}) // the first day before
	w.put(t, w.shop, "2027-01-08", counts{views: 4}) // the last day before
	w.put(t, w.shop, "2027-01-09", counts{views: 10, pages: map[string]int{"/{shop}": 2, "/{shop}/menu": 8}, sources: map[string]int{"poster": 6}})
	w.put(t, nil, "2027-01-10", counts{views: 1000})
	w.open("/bakery/menu")
	Add(w, w.shop, "order")
	r, err := Read(w, w.shop, 7)
	if err != nil {
		t.Fatal(err)
	}
	if r.Views != 11 || r.Before != 7 || !r.HasBefore {
		t.Errorf("%d views, %d before (%v)", r.Views, r.Before, r.HasBefore)
	}
	if got, want := fmt.Sprint(r.Pages, r.Results, r.Sources), "[{/{shop}/menu 9} {/{shop} 2}] [{order 1}] [{poster 6}]"; got != want {
		t.Errorf("%s, want %s", got, want)
	}
	if len(r.Days) != 7 || r.Days[0].Views != 10 || r.Days[6].Views != 1 || r.Days[6].Date.Format(dayFormat) != "2027-01-15" {
		t.Errorf("the days: %v", r.Days)
	}
	if r, err = Read(w, w.shop, 28); err != nil || r.HasBefore || r.Views != 118 {
		t.Errorf("28 days: %d views, before %v, %v", r.Views, r.HasBefore, err)
	}
	if r, err = Read(w, nil, 7); err != nil || r.Views != 1000 {
		t.Errorf("the app itself: %d views, %v", r.Views, err)
	}
	// 12 months over the days on which the clock changes.
	if r, err = Read(w, w.shop, 365); err != nil || len(r.Days) != 365 || r.Days[0].Date.Format(dayFormat) != "2026-01-16" {
		t.Errorf("12 months: %d days from %v, %v", len(r.Days), r.Days[0].Date, err)
	}
}

// TestDashboard: what the owner of a shop reads.
func TestDashboard(t *testing.T) {
	w := newWorld(t, withPages, func(c *Config) {
		c.Results = []string{"order", "closed", "feedback"}
		c.Groups = []Group{{Name: "orders", Pages: []string{"{shop}/menu"}, Results: []string{"order", "closed"}}}
	})
	owner := w.user(t, "bakery")
	if code, text := w.read(t, "/bakery/statistics", owner); code != 200 || !strings.Contains(text, "Nobody has opened a page in this time.") {
		t.Errorf("without numbers: %d %s", code, text)
	}
	w.put(t, w.shop, "2026-12-01", counts{views: 1})
	w.put(t, w.shop, "2027-01-08", counts{views: 1200})
	w.put(t, w.shop, "2027-01-14", counts{views: 1234, pages: map[string]int{"/{shop}/menu": 1230, "/{shop}": 4}, results: map[string]int{"order": 1, "feedback": 2}, sources: map[string]int{"poster": 1230}})
	_, text := w.read(t, "/bakery/statistics", owner)
	for _, want := range []string{
		"1,234 page views, 34 more than in the period before",
		"orders /{shop}/menu: opened 1,230 order 1",
		"What came of it feedback 2",
		"Pages /{shop}/menu 1,230 /{shop} under 5",
		"How they came poster 1,230 These",
		"Th Jan 14 1,234 Fr Jan 15 0",
		"Turn off statistics",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the page does not say %q:\n%s", want, text)
		}
	}
	if _, text = w.read(t, "/bakery/statistics?days=365", owner); !strings.Contains(text, "2,435 page views") || !strings.Contains(text, "table Feb 2026 0 Mar") || !strings.Contains(text, "Dec 2026 1 Jan 2027 2,434") {
		t.Errorf("12 months:\n%s", text)
	}
	if _, text = w.read(t, "/bakery/statistics?days=9999999", owner); !strings.Contains(text, "1,234 page views") {
		t.Errorf("an unknown period:\n%s", text)
	}
}

// TestDashboard_Access: for everybody but those that Allow names, the page
// does not exist. Looking at it counts nothing.
func TestDashboard_Access(t *testing.T) {
	w := newWorld(t, withPages, func(c *Config) { c.Pages = nil })
	w.addShop(t, "florist")
	bakery, florist, boss := w.user(t, "bakery"), w.user(t, "florist"), w.user(t, "boss")
	for _, c := range []struct {
		page, cookie string
		code         int
	}{
		{"/bakery/statistics", bakery, 200}, {"/bakery/statistics", florist, 404}, {"/bakery/statistics", boss, 404}, {"/bakery/statistics", "", 404},
		{"/statistics", boss, 200}, {"/statistics", bakery, 404}, {"/statistics", "", 404}, {"/butcher/statistics", bakery, 404},
	} {
		if code, _ := w.read(t, c.page, c.cookie); code != c.code {
			t.Errorf("%s as %.20q: %d, want %d", c.page, c.cookie, code, c.code)
		}
	}
	w.want(t, map[string]string{})
}

// TestDashboard_Switch: the owner turns the numbers off and on, and nobody
// else does.
func TestDashboard_Switch(t *testing.T) {
	w := newWorld(t, withPages)
	bakery, florist, boss := w.user(t, "bakery"), w.user(t, "florist"), w.user(t, "boss")
	post := func(page, cookie, off string) {
		r := httptest.NewRequest(http.MethodPost, page, strings.NewReader(url.Values{"off": {off}, "analyticsSwitch": {""}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Accept", "text/html")
		r.Header.Set("Cookie", cookie)
		w.mux.ServeHTTP(httptest.NewRecorder(), r)
	}
	is := func(want bool, when string) {
		t.Helper()
		r, err := w.FindRecordById("shops", w.shop.Id)
		if err != nil || r.GetBool("uncounted") != want {
			t.Errorf("%s: off is %v, want %v (%v)", when, r.GetBool("uncounted"), want, err)
		}
	}
	post("/bakery/statistics", florist, "true")
	post("/statistics", boss, "true")
	post("/bakery/statistics", "", "true")
	is(false, "after the others tried")
	w.open("/bakery/menu")
	post("/bakery/statistics", bakery, "true")
	is(true, "after the owner turned it off")
	w.open("/bakery/menu")
	if _, text := w.read(t, "/bakery/statistics", bakery); !strings.Contains(text, "Statistics are turned off") || !strings.Contains(text, "Turn on statistics") || !strings.Contains(text, "1 page view ") {
		t.Errorf("while it is off:\n%s", text)
	}
	post("/bakery/statistics", bakery, "false")
	is(false, "after the owner turned it on")
}

// TestAddPages: an app's own file is the frame, its texts win, the names of
// its pages show in its language, and what cannot work is an error.
func TestAddPages(t *testing.T) {
	allow := func(user, site *core.Record) bool { return true }
	cfg := lvtpb.Config{
		Languages: []string{"de", "fr"},
		Pages:     fstest.MapFS{"stats.tmpl": {Data: []byte(`{{define "page"}}MINE {{template "analytics" .}}{{end}}`)}, "menu.tmpl": {Data: []byte("m")}, "a/b.tmpl": {Data: []byte("b")}},
		Locales:   fstest.MapFS{"de.json": {Data: []byte(`{"analytics_title":"Zahlen","analytics:order":"Bestellungen"}`)}, "fr.json": {Data: []byte(`{"x":"y"}`)}},
	}
	k := &counter{cfg: Config{Page: "stats", OwnPage: "a/stats", Allow: allow}}
	if err := k.addPages(&cfg); err != nil {
		t.Fatal(err)
	}
	var names []string
	if err := fs.WalkDir(cfg.Pages, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, p)
		}
		return err
	}); err != nil || !slices.Equal(names, []string{"a/b.tmpl", "a/stats.tmpl", "menu.tmpl", "stats.tmpl"}) {
		t.Errorf("the pages are %v, %v", names, err)
	}
	for file, want := range map[string]string{"stats.tmpl": "MINE", "a/stats.tmpl": "<h1>", "menu.tmpl": "m"} {
		if data, err := fs.ReadFile(cfg.Pages, file); err != nil || !strings.Contains(string(data), want) {
			t.Errorf("%s: %s, %v", file, data, err)
		}
	}
	for file, want := range map[string]string{"de.json": `"analytics_title":"Zahlen"`, "en.json": `"analytics_title":"Statistics"`, "fr.json": `"analytics_title":"Statistics"`} {
		if data, err := fs.ReadFile(cfg.Locales, file); err != nil || !strings.Contains(string(data), want) {
			t.Errorf("%s: %s, %v", file, data, err)
		}
	}
	if (words{map[string]string{"analytics:order": "Bestellungen"}}).name("order") != "Bestellungen" {
		t.Error("the app's name of a result does not show")
	}
	for name, want := range map[string]string{"/stats/": "", "a//b": "cannot be the name", "{shop}/stats": "path parameter"} {
		k := &counter{cfg: Config{Page: name, Allow: allow}}
		if err := k.addPages(&lvtpb.Config{}); want == "" && (err != nil || k.cfg.Page != "stats") || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("Page %q: %v", name, err)
		}
	}
	if err := (&counter{cfg: Config{Page: "stats"}}).addPages(&lvtpb.Config{}); err == nil || !strings.Contains(err.Error(), "Allow") {
		t.Errorf("without Allow: %v", err)
	}
	if err := (&counter{cfg: Config{Page: "stats", Allow: allow}}).addPages(&lvtpb.Config{Controllers: map[string]any{"stats": 1}}); err == nil {
		t.Error("two controllers for one page")
	}
}

// TestTexts: both languages have the same messages.
func TestTexts(t *testing.T) {
	cfg, err := texts(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string][]string{}
	for _, lang := range []string{"en", "de"} {
		data, err := fs.ReadFile(cfg, lang+".json")
		if err != nil {
			t.Fatal(err)
		}
		keys[lang] = regexp.MustCompile(`"analytics_\w+":`).FindAllString(string(data), -1)
	}
	if len(keys["en"]) == 0 || !slices.Equal(keys["en"], keys["de"]) {
		t.Errorf("%v\n%v", keys["en"], keys["de"])
	}
	page, err := own.ReadFile("page/analytics.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`Text\.(\w+)`).FindAllStringSubmatch(string(page), -1) {
		if !slices.Contains(keys["en"], `"`+m[1]+`":`) {
			t.Errorf("no message %s", m[1])
		}
	}
}

// TestBars: a long period has one bar for each month, and the days with 23
// and 25 hours are days like others.
func TestBars(t *testing.T) {
	w := newWorld(t)
	w.set(time.Date(2027, 11, 1, 12, 0, 0, 0, time.UTC))
	r, err := Read(w, nil, 365)
	if err != nil {
		t.Fatal(err)
	}
	text := map[string]string{"analytics_months": "Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec"}
	if bars := (words{text}).bars(r.Days); len(bars) != 13 || bars[0]["name"] != "Nov 2026" || bars[12]["name"] != "Nov 2027" || bars[0]["h"] != "0.0" {
		t.Errorf("%d bars: %v", len(bars), bars)
	}
}

// TestDashboard_Off: while nothing is counted, the page does not claim that
// nobody came.
func TestDashboard_Off(t *testing.T) {
	w := newWorld(t, withPages)
	w.shop.Set("uncounted", true)
	if err := w.Save(w.shop); err != nil {
		t.Fatal(err)
	}
	if _, text := w.read(t, "/bakery/statistics", w.user(t, "bakery")); !strings.Contains(text, "No page is counted") || strings.Contains(text, "Nobody") || strings.Contains(text, "These numbers") {
		t.Errorf("%s", text)
	}
}

// TestRegister_Order: a dashboard that lost its controller would be an empty
// page for everybody, so the app does not start.
func TestRegister_Order(t *testing.T) {
	serve := func(register func(core.App)) error {
		app, err := tests.NewTestApp()
		if err != nil {
			t.Fatal(err)
		}
		defer app.Cleanup()
		noTimer(app)
		register(app)
		router, err := apis.NewRouter(app)
		if err != nil {
			t.Fatal(err)
		}
		return app.OnServe().Trigger(&core.ServeEvent{App: app, Router: router, Server: &http.Server{}})
	}
	c := Config{Page: "stats", Allow: func(_, _ *core.Record) bool { return true }}
	pages := fstest.MapFS{"menu.tmpl": {Data: []byte(`{{define "page"}}m{{end}}`)}}
	if err := serve(func(app core.App) {
		cfg := lvtpb.Config{Pages: pages}
		Register(app, &cfg, c)
		lvtpb.Register(app, cfg)
	}); err != nil {
		t.Errorf("in the right order: %v", err)
	}
	for name, register := range map[string]func(core.App){
		"after lvtpb": func(app core.App) {
			cfg := lvtpb.Config{Pages: pages}
			lvtpb.Register(app, cfg)
			Register(app, &cfg, c)
		},
		"controllers later": func(app core.App) {
			cfg := lvtpb.Config{Pages: pages}
			Register(app, &cfg, c)
			cfg.Controllers = map[string]any{"menu": &ticket{}}
			lvtpb.Register(app, cfg)
		},
	} {
		if err := serve(register); err == nil || !strings.Contains(err.Error(), "call Register before") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestDashboard_SwitchLive: the button works over the live connection too,
// where the client sends the value as a bool and not as text.
func TestDashboard_SwitchLive(t *testing.T) {
	w := newWorld(t, withPages)
	srv := httptest.NewServer(w.mux)
	defer srv.Close()
	cookie := w.user(t, "bakery")
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/bakery/statistics", http.Header{"Cookie": {cookie}, "Origin": {srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	for _, off := range []bool{true, false} {
		if err := conn.WriteJSON(map[string]any{"action": "analyticsSwitch", "data": map[string]any{"off": off}, "submitter": "analyticsSwitch"}); err != nil {
			t.Fatal(err)
		}
		_, answer, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		r, err := w.FindRecordById("shops", w.shop.Id)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.GetBool("uncounted"); got != off {
			t.Errorf("the button sent off=%v, and the shop has %v: %s", off, got, answer)
		}
	}
}
