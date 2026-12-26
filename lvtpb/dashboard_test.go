package lvtpb

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
)

// The accounts in PocketBase's test data.
const (
	testEmail    = "test@example.com"
	testPassword = "1234567890"
	testSignIn   = `{"identity":"` + testEmail + `","password":"` + testPassword + `"}`
)

// dashboardApp is an app with lvtpb on it and a page in place of
// PocketBase's dashboard, which only apis.Serve adds.
type dashboardApp struct {
	app *tests.TestApp
	mux http.Handler
	se  *core.ServeEvent
	// installed and bannered say that PocketBase's own installer and start
	// message ran.
	installed, bannered bool
}

func newDashboardApp(t *testing.T, appCfg core.BaseAppConfig, cfg Config) *dashboardApp {
	t.Helper()
	app, err := tests.NewTestAppWithConfig(appCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	router.GET(dashboardPath+"{path...}", func(e *core.RequestEvent) error {
		return e.String(http.StatusOK, "the dashboard")
	})
	d := &dashboardApp{app: app}
	d.se = &core.ServeEvent{
		App:    app,
		Router: router,
		InstallerFunc: func(core.App, *core.Record, string) error {
			d.installed = true
			return nil
		},
		StartBannerFunc: func(string) { d.bannered = true },
	}
	s, err := newServer(app, cfg.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.bindRoutes(d.se); err != nil {
		t.Fatal(err)
	}
	s.bindDashboard(d.se)
	if d.mux, err = router.BuildMux(); err != nil {
		t.Fatal(err)
	}
	return d
}

// get asks for path as a browser loading a page does.
func (d *dashboardApp) get(path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	d.mux.ServeHTTP(w, r)
	return w
}

// post sends a JSON body to path.
func (d *dashboardApp) post(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	d.mux.ServeHTTP(w, r)
	return w
}

// signIn signs the test account in to collection through the REST API.
func (d *dashboardApp) signIn(collection string) *httptest.ResponseRecorder {
	return d.post(collectionsAPI+collection+"/auth-with-password", testSignIn)
}

// start runs what PocketBase runs once the server listens.
func (d *dashboardApp) start() {
	if d.se.InstallerFunc != nil {
		_ = d.se.InstallerFunc(d.app, nil, "")
	}
	if d.se.StartBannerFunc != nil {
		d.se.StartBannerFunc("http://127.0.0.1:8090")
	}
}

// TestDashboard_ClosedOutsideDevelopment: a server that is not in
// development mode has no dashboard, no superuser sign-in and no first
// superuser. Its users still sign in.
func TestDashboard_ClosedOutsideDevelopment(t *testing.T) {
	d := newDashboardApp(t, core.BaseAppConfig{}, Config{})

	for _, path := range []string{"/_", "/_/", "/_/index.html", "/_/images/favicon.png"} {
		w := d.get(path)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `data-testid="not-found"`) {
			t.Errorf("GET %s: %d %q, want lvtpb's not-found page", path, w.Code, w.Body)
		}
	}

	superusers, err := d.app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	for _, collection := range []string{core.CollectionNameSuperusers, "_SuperUsers", superusers.Id} {
		if w := d.signIn(collection); w.Code != http.StatusNotFound {
			t.Errorf("superuser sign-in as %q: %d %s, want 404", collection, w.Code, w.Body)
		}
	}
	for _, path := range []string{"auth-methods", "records", "request-otp", ""} {
		if w := d.get(collectionsAPI + core.CollectionNameSuperusers + "/" + path); w.Code != http.StatusNotFound {
			t.Errorf("GET superuser API %q: %d, want 404", path, w.Code)
		}
	}
	// Every route that signs someone in is under the collection's API.
	for _, path := range []string{"auth-with-oauth2", "auth-with-otp", "auth-refresh", "impersonate/" + superusers.Id} {
		if w := d.post(collectionsAPI+core.CollectionNameSuperusers+"/"+path, `{}`); w.Code != http.StatusNotFound {
			t.Errorf("POST superuser API %q: %d, want 404", path, w.Code)
		}
	}
	// The users of PocketBase's test data sign in with a second step, so
	// the right password gets a 401 that names the step.
	if w := d.signIn("users"); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "mfaId") {
		t.Errorf("user sign-in: %d %s, want PocketBase's answer for the right password", w.Code, w.Body)
	}

	d.start()
	if d.installed {
		t.Error("PocketBase's installer ran: it makes a first superuser and logs a link to the dashboard")
	}
	if d.bannered {
		t.Error("PocketBase's start message ran: it names the dashboard's address")
	}
}

// TestDashboard_BatchReachesNoSuperuser: PocketBase's batch route runs its
// requests itself, so the guard does not see them. It takes record writes
// only, and a write to the superuser collection needs a superuser, so a
// visitor's batch neither signs in as a superuser nor makes one.
func TestDashboard_BatchReachesNoSuperuser(t *testing.T) {
	d := newDashboardApp(t, core.BaseAppConfig{}, Config{})
	settings := d.app.Settings()
	settings.Batch.Enabled = true
	settings.Batch.MaxRequests = 10
	settings.Batch.Timeout = 3
	if err := d.app.Save(settings); err != nil {
		t.Fatal(err)
	}
	before, err := d.app.CountRecords(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}

	superusersAPI := collectionsAPI + core.CollectionNameSuperusers
	for name, request := range map[string]string{
		"sign-in": `{"method":"POST","url":"` + superusersAPI + `/auth-with-password","body":` + testSignIn + `}`,
		"create":  `{"method":"POST","url":"` + superusersAPI + `/records","body":{"email":"new@example.com","password":"1234567890","passwordConfirm":"1234567890"}}`,
	} {
		w := d.post("/api/batch", `{"requests":[`+request+`]}`)
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), `"token"`) {
			t.Errorf("batch %s: %d %s, want a refusal", name, w.Code, w.Body)
		}
	}
	// The same batch route does write where a visitor may.
	if w := d.post("/api/batch", `{"requests":[{"method":"POST","url":"/api/collections/demo2/records","body":{"title":"from a batch"}}]}`); w.Code != http.StatusOK {
		t.Errorf("batch create in demo2: %d %s, want 200", w.Code, w.Body)
	}

	after, err := d.app.CountRecords(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("superusers: %d before the batches, %d after", before, after)
	}
}

// TestDashboard_NoStartMessageStaysNone: an app that turned the start
// message off gets none from lvtpb.
func TestDashboard_NoStartMessageStaysNone(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(app, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	se := &core.ServeEvent{App: app, Router: router}
	s.bindDashboard(se)
	if se.StartBannerFunc != nil {
		t.Error("lvtpb added a start message to an app that had none")
	}
}

// TestDashboard_Open: development mode and Config.Dashboard each leave
// the dashboard, the superuser sign-in and the installer as PocketBase
// has them.
func TestDashboard_Open(t *testing.T) {
	for name, tc := range map[string]struct {
		app core.BaseAppConfig
		cfg Config
	}{
		"development mode": {app: core.BaseAppConfig{IsDev: true}},
		"Config.Dashboard": {cfg: Config{Dashboard: true}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDashboardApp(t, tc.app, tc.cfg)
			if w := d.get("/_/"); w.Code != http.StatusOK || w.Body.String() != "the dashboard" {
				t.Errorf("GET /_/: %d %q, want the dashboard", w.Code, w.Body)
			}
			if w := d.signIn(core.CollectionNameSuperusers); w.Code != http.StatusOK {
				t.Errorf("superuser sign-in: %d %s, want 200", w.Code, w.Body)
			}
			d.start()
			if !d.installed || !d.bannered {
				t.Errorf("installer ran: %v, start message ran: %v, want both", d.installed, d.bannered)
			}
		})
	}
}

// TestLoopback: only an address on this machine counts, so a server in
// development mode is warned about every other one.
func TestLoopback(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8090": true,
		"localhost:8090": true,
		"[::1]:8090":     true,
		"0.0.0.0:8090":   false,
		":8090":          false,
		"[::]:8090":      false,
		"10.0.0.5:8090":  false,
		"example.com:80": false,
		"example.com":    false,
	} {
		if got := loopback(addr); got != want {
			t.Errorf("loopback(%q) = %v, want %v", addr, got, want)
		}
	}
}
