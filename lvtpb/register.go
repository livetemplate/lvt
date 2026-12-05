package lvtpb

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

//go:embed templates/*.tmpl
var defaultTemplates embed.FS

// Config configures Register.
type Config struct {
	// Pages holds the app's page templates. A file "tasks.tmpl" serves /tasks.
	// A page that has the name of a collection lists it as .Live.<name>. A
	// file with the name of a default template (index.tmpl, layout.tmpl,
	// signin.tmpl, signup.tmpl, collection.tmpl, forgot-password.tmpl,
	// reset-password.tmpl) replaces the default; index.tmpl serves /.
	Pages fs.FS

	// AuthCollection is the auth collection that users sign in to.
	// Default: "users".
	AuthCollection string

	// CookieName is the cookie that holds the PocketBase auth token.
	// Default: "pb_auth".
	CookieName string

	// SecureCookies gives the auth and reset cookies the Secure flag even
	// when the app URL in PocketBase's settings is not https://, for an app
	// behind a proxy that ends TLS.
	SecureCookies bool
}

func (c Config) withDefaults() Config {
	if c.AuthCollection == "" {
		c.AuthCollection = "users"
	}
	if c.CookieName == "" {
		c.CookieName = "pb_auth"
	}
	return c
}

// builtinPages are the pages lvtpb serves itself. Pages marked auth sign
// users in and out, so their forms run over HTTP. layout.tmpl and
// collection.tmpl are templates without a route of their own.
var builtinPages = []struct {
	name, route string
	auth        bool
}{
	{"index", "/{$}", false},
	{"signin", "/signin", true},
	{"signup", "/signup", true},
	{"forgot-password", "/forgot-password", true},
	{"reset-password", "/reset-password", true},
}

func isBuiltin(name string) bool {
	if name == "layout" || name == "collection" {
		return true
	}
	for _, p := range builtinPages {
		if p.name == name {
			return true
		}
	}
	return false
}

// Register serves the app's pages and the sign-in pages from app. Call it
// before app.Start.
func Register(app core.App, cfg Config) {
	cfg = cfg.withDefaults()
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		s, err := newServer(se.App, cfg)
		if err != nil {
			return fmt.Errorf("lvtpb: %w", err)
		}
		s.bindRoutes(se)
		s.bindHooks()
		s.bindAccountHooks()
		return se.Next()
	})
}

// server holds one LiveHandler for each page. Handlers for the generic
// collection page are made on first use.
type server struct {
	app   core.App
	cfg   Config
	pages fs.FS
	auth  *livetemplate.CookieAuthenticator

	mu       sync.Mutex
	handlers map[string]livetemplate.LiveHandler

	decoyOnce sync.Once
	decoy     *core.Record
}

func newServer(app core.App, cfg Config) (*server, error) {
	pages, err := fs.Sub(defaultTemplates, "templates")
	if err != nil {
		return nil, err
	}
	if cfg.Pages != nil {
		pages = overlayFS{top: cfg.Pages, bottom: pages}
	}
	s := &server{app: app, cfg: cfg, pages: pages, handlers: map[string]livetemplate.LiveHandler{}}
	s.auth = livetemplate.NewCookieAuthenticator(cfg.CookieName, s.lookupToken)
	return s, nil
}

// appPages lists the page names in cfg.Pages, without the default pages.
func (s *server) appPages() ([]string, error) {
	if s.cfg.Pages == nil {
		return nil, nil
	}
	files, err := fs.Glob(s.cfg.Pages, "*.tmpl")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, f := range files {
		name := strings.TrimSuffix(path.Base(f), ".tmpl")
		if !isBuiltin(name) && !strings.HasPrefix(name, "_") {
			names = append(names, name)
		}
	}
	return names, nil
}

func (s *server) bindRoutes(se *core.ServeEvent) {
	names, err := s.appPages()
	if err != nil {
		se.App.Logger().Error("lvtpb: list pages", "error", err)
	}
	for _, name := range names {
		se.Router.Any("/"+name, s.serve(name, name, &pageController{s: s, collection: name}))
	}
	for _, p := range builtinPages {
		var ctrl any = &pageController{s: s}
		if p.auth {
			ctrl = &authController{s: s}
		}
		h := s.serve(p.name, p.name, ctrl)
		if p.name == "reset-password" {
			h = s.openResetLink(h)
		}
		se.Router.Any(p.route, h)
	}
	se.Router.POST("/signout", s.signOut)
	se.Router.Any("/{collection}", s.serveCollection)
}

// serve returns a route handler for the page template page, served by the
// handler stored under key.
func (s *server) serve(key, page string, ctrl any) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		h, err := s.handler(key, page, ctrl)
		if err != nil {
			return err
		}
		h.ServeHTTP(e.Response, e.Request)
		return nil
	}
}

// serveCollection lists any collection that has no page template, with the
// generic collection page. PocketBase's own collections are not listed.
func (s *server) serveCollection(e *core.RequestEvent) error {
	name := e.Request.PathValue("collection")
	col, err := s.app.FindCachedCollectionByNameOrId(name)
	// A nil list rule lets only superusers list, and superusers cannot sign
	// in to these pages, so a locked collection is a 404 like a missing one:
	// the page does not tell visitors that it exists.
	if err != nil || col.System || col.IsView() || col.Name != name || col.ListRule == nil {
		return e.NotFoundError("", nil)
	}
	return s.serve("collection:"+name, "collection", &pageController{s: s, collection: name})(e)
}

// handler returns the LiveHandler stored under key, building it from page
// and ctrl on first use.
func (s *server) handler(key, page string, ctrl any) (livetemplate.LiveHandler, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h, ok := s.handlers[key]; ok {
		return h, nil
	}
	tmpl, err := livetemplate.New(page,
		livetemplate.WithParseFS(s.pages, "layout.tmpl", page+".tmpl"),
		livetemplate.WithAuthenticator(s.auth),
	)
	if err != nil {
		return nil, fmt.Errorf("page %s: %w", page, err)
	}
	h := tmpl.Handle(ctrl, livetemplate.AsState(&State{}))
	s.handlers[key] = h
	return h, nil
}

// allHandlers returns every handler built so far.
func (s *server) allHandlers() []livetemplate.LiveHandler {
	s.mu.Lock()
	defer s.mu.Unlock()
	hs := make([]livetemplate.LiveHandler, 0, len(s.handlers))
	for _, h := range s.handlers {
		hs = append(hs, h)
	}
	return hs
}

// overlayFS serves a file from top when top has it, and from bottom otherwise.
type overlayFS struct{ top, bottom fs.FS }

func (o overlayFS) Open(name string) (fs.File, error) {
	f, err := o.top.Open(name)
	if err == nil {
		return f, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return o.bottom.Open(name)
}

// redirect writes a 303 to a path on this app.
func redirect(e *core.RequestEvent, to string) error {
	return e.Redirect(http.StatusSeeOther, to)
}
