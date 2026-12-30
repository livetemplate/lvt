package lvtpb

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
)

//go:embed templates/*.tmpl
var defaultTemplates embed.FS

// Config configures Register.
type Config struct {
	// Pages holds the app's page templates. A file "tasks.tmpl" serves /tasks.
	// A page that has the name of a collection lists it as .Live.<name>. A
	// file with the name of a default template (index.tmpl, layout.tmpl,
	// signin.tmpl, signin-code.tmpl, signup.tmpl, collection.tmpl, forgot-password.tmpl,
	// reset-password.tmpl, account.tmpl, confirm-verification.tmpl,
	// confirm-email-change.tmpl, not-found.tmpl) replaces the default;
	// index.tmpl serves /. not-found.tmpl is the page a browser gets, in the
	// layout and with status 404, for a page that does not exist.
	Pages fs.FS

	// AuthCollection is the auth collection that users sign in to.
	// Default: "users".
	AuthCollection string

	// GuestCollection is an auth collection for visitors who use the app
	// without an account, such as someone taking a number in a waiting
	// line. Page.SignInGuest creates a guest and signs the visitor in with
	// the same cookie a user gets. Its email field must not be required.
	// Default: "", no guests.
	GuestCollection string

	// CookieName is the cookie that holds the PocketBase auth token.
	// Default: "pb_auth".
	CookieName string

	// SecureCookies gives the auth and reset cookies the Secure flag even
	// when the app URL in PocketBase's settings is not https://, for an app
	// behind a proxy that ends TLS.
	SecureCookies bool

	// Live holds named live queries. A page whose own template file uses
	// .Live.<name> shows the rows of the query with that name; any other
	// .Live.<name> shows the collection of that name. The name must appear
	// in that form in the page's file: a partial in another file or
	// index .Live "name" does not count.
	Live Queries

	// Controllers adds Go actions to pages, by page name. Each value is a
	// pointer to a struct that embeds Page.
	Controllers map[string]any

	// Languages are the languages pages can speak, the default first, such
	// as []string{"de", "en"}. With more than one, the layout shows a switch.
	// lvtpb's own pages speak English and German. Default: {"en"}.
	Languages []string

	// Locales holds a <lang>.json file of messages for each language, read
	// by pages as .Text.<key>. See the package documentation on languages.
	Locales fs.FS

	// MaxRows is the most rows that one live list holds. It keeps the
	// oldest rows: once a list is full, a new row is saved but does not
	// show on the page, and the server log warns. Default: 500.
	MaxRows int

	// Mount adds to the State of every page after lvtpb fills it: the
	// app's pages, lvtpb's own pages, such as /signin, and the not-found
	// page. A page whose Mount fails does not run it. r is the request
	// that opened the page: on a WebSocket connect it is the upgrade
	// request, and it can be nil. A layout or a page file then shows what
	// Mount adds, such as rows in State.Live. Mount gets a State for this
	// page only, so it must put new rows in State.Live, not rows that it
	// keeps and shares between pages. Mount runs on each page load and
	// WebSocket connect, so it must be fast. Default: nil.
	Mount func(st State, r *http.Request) State

	// Dashboard serves PocketBase's dashboard at /_/ and the superuser
	// sign-in behind it outside development mode too. Development mode is
	// what go run and the --dev flag turn on. The dashboard signs in to
	// the whole database, so by default a server outside development mode
	// answers "not found" for it and for the API of the superuser
	// collection, and makes no first superuser. Such a server changes its
	// collections and settings in migrations. Default: false.
	//
	// PocketBase puts two things for users under /_/ as well: the pages
	// that its account emails link to, and the last page of the popup
	// sign-in of its JavaScript SDK. lvtpb points the emails of
	// AuthCollection at its own pages. The email templates of any other
	// auth collection need links to pages of the app.
	Dashboard bool
}

// DefaultMaxRows is the default of Config.MaxRows.
const DefaultMaxRows = 500

func (c Config) withDefaults() Config {
	if c.AuthCollection == "" {
		c.AuthCollection = "users"
	}
	if c.CookieName == "" {
		c.CookieName = "pb_auth"
	}
	if c.MaxRows <= 0 {
		c.MaxRows = DefaultMaxRows
	}
	if len(c.Languages) == 0 {
		c.Languages = []string{"en"}
	}
	langs := make([]string, len(c.Languages))
	for i, l := range c.Languages {
		langs[i] = strings.ToLower(l)
	}
	c.Languages = langs
	return c
}

// builtinPages are the pages lvtpb serves itself. Pages marked auth sign
// users in and out, so their forms run over HTTP. layout.tmpl,
// collection.tmpl and not-found.tmpl are templates without a route of
// their own.
var builtinPages = []struct {
	name, route string
	auth        bool
}{
	{"index", "/{$}", false},
	{"signin", "/signin", true},
	{"signin-code", "/signin/code", true},
	{"signup", "/signup", true},
	{"forgot-password", "/forgot-password", true},
	{"reset-password", "/reset-password", true},
	{"account", "/account", true},
	{"confirm-verification", "/confirm-verification", true},
	{"confirm-email-change", "/confirm-email-change", true},
}

func isBuiltin(name string) bool {
	if name == "layout" || name == "collection" || name == "not-found" {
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
	// The page command needs the app's command line, which only a
	// *pocketbase.PocketBase has; lvt gen page needs that type in main.go.
	if pb, ok := app.(*pocketbase.PocketBase); ok {
		if cmd, _, err := pb.RootCmd.Find([]string{"page"}); err != nil || cmd == pb.RootCmd {
			pb.RootCmd.AddCommand(pageCommand(app, cfg))
		}
	}
	var bodyLimit *limitHandler
	app.OnServe().Bind(&hook.Handler[*core.ServeEvent]{
		Priority: math.MinInt, // before the app can set a limit of its own
		Func: func(se *core.ServeEvent) error {
			bodyLimit = limitOf(se.Router)
			return se.Next()
		},
	})
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		s, err := newServer(se.App, cfg)
		if err != nil {
			return fmt.Errorf("lvtpb: %w", err)
		}
		s.bodyLimit = bodyLimit
		if err := s.bindRoutes(se); err != nil {
			return fmt.Errorf("lvtpb: %w", err)
		}
		s.bindDashboard(se)
		s.bindHooks()
		s.bindAccountHooks()
		se.App.Store().Set(storeKey, s)
		// PocketBase builds its mux in the last handler of this event, and
		// starts serving only after the event returns. Page writes read
		// se.Server.Handler then, after every OnServe handler has run.
		s.srv = se.Server
		return se.Next()
	})
}

// server holds one LiveHandler for each page. bindRoutes makes them, so a
// broken page stops the app at start. The generic collection page gets a
// handler for each collection, on first use.
type server struct {
	app      core.App
	cfg      Config
	pages    fs.FS
	messages map[string]map[string]string // by language, then key
	auth     *livetemplate.CookieAuthenticator
	// origins are the LVT_ALLOWED_ORIGINS that crossSite accepts, as core
	// does for page actions.
	origins []string

	mu       sync.Mutex
	handlers map[string]livetemplate.LiveHandler
	// collectionPages holds the route handler of each generic page in use.
	collectionPages sync.Map
	// notFoundPage is not-found.tmpl in the layout.
	notFoundPage *livetemplate.Template

	// bodyLimit is PocketBase's own limit for all routes.
	bodyLimit *limitHandler

	// srv serves the app; page writes go through its handler.
	srv *http.Server

	// live holds the clients of the open lists, for the hooks.
	live liveClients
	// writes counts the committed changes of records.
	writes atomic.Int64
	// writing holds the write of a page by the record that it saves.
	writing sync.Map
	updates updates
	// userSet is the set of Reads for the users of this app.
	userSet string
	// lists holds the live lists that are open, each shared by its pages.
	lists liveLists
	// secrets holds, by the id of an auth collection, the token secret
	// that its open sign-ins were made under.
	secrets sync.Map
}

// recordRoutes is the handler that page writes go through: PocketBase's
// mux, with its record routes and middlewares.
func (s *server) recordRoutes() http.Handler {
	if s.srv == nil {
		return nil
	}
	return s.srv.Handler
}

// checkQueries builds each named query against its collection, so a typo
// in a filter or sort stops the app at start instead of breaking a page
// later. A query for a collection that does not exist yet is skipped, as a
// page for one is. A query that no page uses gets a warning.
func (s *server) checkQueries(pageNames []string) error {
	used := map[string]bool{}
	for _, name := range append(pageNames, "index") {
		text, err := fs.ReadFile(s.pages, name+".tmpl")
		if err != nil {
			continue
		}
		for q := range pageQueries(text, s.cfg.Live, name) {
			used[q] = true
			if _, named := s.cfg.Live[q]; !named {
				if _, err := s.app.FindCachedCollectionByNameOrId(q); err != nil {
					s.app.Logger().Warn("lvtpb: a page uses .Live."+q+", but no live query or collection has that name", "page", name)
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.cfg.Live)) {
		q := s.cfg.Live[name]
		if !used[name] {
			s.app.Logger().Warn("lvtpb: no page uses this live query; use .Live."+name+" in a page file", "query", name)
		}
		col, err := s.app.FindCachedCollectionByNameOrId(q.collection)
		if err != nil {
			continue
		}
		probe := s.app.RecordQuery(col)
		src := source{col: col, filter: q.filter, sort: q.sort, params: []dbx.Params{placeholders(q.filter)}}
		if _, err := s.narrow(probe, src, requestInfo(nil), types.Pointer("")); err != nil {
			return fmt.Errorf("Config.Live %q: %w", name, err)
		}
		// A wrong expand path only logs a warning in PocketBase, and the
		// page would show no related records without saying why.
		if _, err := s.expandCollections(col, q.expand); err != nil {
			return fmt.Errorf("Config.Live %q: %w", name, err)
		}
	}
	return nil
}

// page returns the controller for a page template: the app's controller
// from Config.Controllers, or a plain Page. collection is "" for a page
// that is not named after a collection.
func (s *server) page(name, template, collection string) (any, error) {
	text, err := fs.ReadFile(s.pages, template+".tmpl")
	if err != nil {
		return nil, err
	}
	p := pageBase{s: s, name: name, collection: collection, queries: pageQueries(text, s.cfg.Live, collection), params: pageParams(name)}
	ctrl, ok := s.cfg.Controllers[name]
	if !ok {
		ctrl = &Page{}
	}
	pg, ok := ctrl.(pager)
	if !ok {
		return nil, fmt.Errorf("the controller of page %q must be a pointer to a struct that embeds lvtpb.Page", name)
	}
	if err := pg.checkState(ctrl); err != nil {
		return nil, fmt.Errorf("the controller of page %q: %w", name, err)
	}
	p.self = pg
	*pg.lvtpbPage() = p
	return ctrl, nil
}

func newServer(app core.App, cfg Config) (*server, error) {
	pages, err := fs.Sub(defaultTemplates, "templates")
	if err != nil {
		return nil, err
	}
	if cfg.Pages != nil {
		pages = overlayFS{top: cfg.Pages, bottom: pages}
	}
	messages, err := loadMessages(cfg.Languages, cfg.Locales)
	if err != nil {
		return nil, err
	}
	env, err := livetemplate.LoadEnvConfig()
	if err != nil {
		return nil, err
	}
	s := &server{app: app, cfg: cfg, pages: pages, messages: messages, origins: env.AllowedOrigins, userSet: fmt.Sprint("lvtpb/", listSets.Add(1)), handlers: map[string]livetemplate.LiveHandler{}}
	s.lists.reading = make(chan struct{}, core.DefaultDataMaxIdleConns)
	s.auth = livetemplate.NewCookieAuthenticator(cfg.CookieName, s.lookupToken)
	if s.notFoundPage, err = s.parse("not-found", livetemplate.WithStaticPage()); err != nil {
		return nil, err
	}
	return s, nil
}

// appPages lists the page names in cfg.Pages, without the default pages.
func (s *server) appPages() ([]string, error) {
	if s.cfg.Pages == nil {
		return nil, nil
	}
	return walkPages(s.cfg.Pages)
}

func (s *server) bindRoutes(se *core.ServeEvent) error {
	se.Router.BindFunc(hideSecrets)
	se.Router.Bind(useTransaction())
	names, err := s.appPages()
	if err != nil {
		se.App.Logger().Error("lvtpb: list pages", "error", err)
	}
	if err := s.checkQueries(names); err != nil {
		return err
	}
	if err := s.checkGuests(); err != nil {
		return err
	}
	for name := range s.cfg.Controllers {
		if name != "index" && !slices.Contains(names, name) {
			return fmt.Errorf("Config.Controllers has %q, but Pages has no %s.tmpl", name, name)
		}
	}
	if err := checkRoutes(names); err != nil {
		return err
	}
	collectionPages := true
	inner := newInnerRoutes(s.notFound)
	page := func(route string, serve func(*core.RequestEvent) error, collection func(*core.RequestEvent) *core.Collection) {
		se.Router.Any(route, serve).Bind(s.limitBody(se.Router, collection))
	}
	noCollection := func(*core.RequestEvent) *core.Collection { return nil }
	for _, name := range names {
		if err := checkPageName(name); err != nil {
			return err
		}
		ctrl, err := s.page(name, name, pageCollection(name))
		if err != nil {
			return err
		}
		if err := checkPagePlaceholders(name, ctrl); err != nil {
			return err
		}
		serve, err := s.serve(name, name, ctrl)
		if err != nil {
			return err
		}
		route := pageRoute(name)
		if takesEveryName(route) {
			collectionPages = false
		}
		if startsWithParam(route) {
			if err := inner.add(route, serve); err != nil {
				return err
			}
			continue
		}
		page(route, serve, func(*core.RequestEvent) *core.Collection {
			col, _ := s.app.FindCachedCollectionByNameOrId(pageCollection(name))
			return col
		})
	}
	for _, p := range builtinPages {
		var ctrl any
		if p.auth {
			ctrl = &authController{s: s}
		} else if ctrl, err = s.page(p.name, p.name, ""); err != nil {
			return err
		}
		serve, err := s.serve(p.name, p.name, ctrl)
		if err != nil {
			return err
		}
		page(p.route, s.opensLinks(p.name, serve), noCollection)
	}
	// A collection page is built for its collection on first use, because a
	// collection can be added while the app runs. Its template is checked here.
	if _, err := s.parse("collection"); err != nil {
		return err
	}
	se.Router.POST("/signout", s.signOut)
	se.Router.POST("/lang", s.switchLanguage)
	se.Router.POST(oauth2Path+"/{provider}", s.startOAuth2)
	se.Router.GET(oauth2ReturnPath, s.finishOAuth2)
	se.Router.GET("/files/{collection}/{record}/{filename}", s.serveFile)
	if inner.empty() {
		page("/{collection}", s.serveCollection, func(e *core.RequestEvent) *core.Collection {
			return s.listedCollection(e.Request.PathValue("collection"))
		})
		// PocketBase adds a "/" route of its own when nothing has one.
		if !se.Router.HasRoute("", "/") {
			se.Router.Any("/", s.notFound)
		}
	} else {
		collection := noCollection
		if collectionPages {
			if err := inner.add("/{collection}", s.serveCollection); err != nil {
				return err
			}
			collection = func(e *core.RequestEvent) *core.Collection {
				return s.listedCollection(e.Request.PathValue("lvtpbPath"))
			}
		}
		// One catch-all hands these routes to lvtpb's own mux. Registered
		// with PocketBase directly, a route such as /{shop}/orders would
		// clash with /_/{path...}: neither is more specific.
		page("/{lvtpbPath...}", inner.serve, collection)
	}
	return nil
}

// serve builds the page template page, stores its handler under key and
// returns a route handler for it.
func (s *server) serve(key, page string, ctrl any) (func(*core.RequestEvent) error, error) {
	h, err := s.handler(key, page, ctrl)
	if err != nil {
		return nil, err
	}
	return func(e *core.RequestEvent) error {
		if pg, ok := ctrl.(pager); ok {
			missing, err := s.missingRequired(pg.lvtpbPage(), e.Request)
			if err != nil {
				return e.InternalServerError("", err)
			}
			if missing {
				return s.notFound(e)
			}
			v := &visit{p: pg, r: e.Request}
			defer v.close()
			e.Request = e.Request.WithContext(context.WithValue(e.Request.Context(), visitKey{}, v))
		}
		s.answer(h, e)
		return nil
	}, nil
}

// listedCollection returns the collection that the generic collection page
// lists under name, or nil. PocketBase's own collections are not listed. A
// nil list rule lets only superusers list, and superusers cannot sign in to
// these pages, so a locked collection is a 404 like a missing one: the page
// does not tell visitors that it exists.
func (s *server) listedCollection(name string) *core.Collection {
	col, err := s.app.FindCachedCollectionByNameOrId(name)
	if err != nil || col.System || col.IsView() || col.Name != name || col.ListRule == nil {
		return nil
	}
	return col
}

// serveCollection lists any collection that has no page template, with the
// generic collection page.
func (s *server) serveCollection(e *core.RequestEvent) error {
	name := e.Request.PathValue("collection")
	if s.listedCollection(name) == nil {
		return s.notFound(e)
	}
	key := "collection:" + name
	if serve, ok := s.collectionPages.Load(key); ok {
		return serve.(func(*core.RequestEvent) error)(e)
	}
	ctrl, err := s.page(key, "collection", name)
	if err != nil {
		return err
	}
	serve, err := s.serve(key, "collection", ctrl)
	if err != nil {
		return err
	}
	s.collectionPages.Store(key, serve)
	return serve(e)
}

// handler returns the LiveHandler stored under key. The first call builds it
// from page and ctrl.
func (s *server) handler(key, page string, ctrl any) (livetemplate.LiveHandler, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h, ok := s.handlers[key]; ok {
		return h, nil
	}
	opts := []livetemplate.Option{
		livetemplate.WithAuthenticator(s.auth),
		livetemplate.WithTopicACL(allowOwnTopic),
	}
	if pg, ok := ctrl.(pager); ok {
		opts = append(opts, s.uploadOptions(pg.lvtpbPage().collection)...)
	}
	tmpl, err := s.parse(page, opts...)
	if err != nil {
		return nil, err
	}
	hopts := []livetemplate.HandleOption{livetemplate.WithNotFoundHandler(http.HandlerFunc(s.mountNotFound))}
	if pg, ok := ctrl.(pager); ok && pg.lvtpbPage().hasRequired() {
		hopts = append(hopts, livetemplate.WithActionGuard(s.actionGuard(pg.lvtpbPage())))
	}
	state := livetemplate.AsState(&State{})
	if pg, ok := ctrl.(pager); ok {
		state = pg.newState()
	}
	h := tmpl.Handle(ctrl, state, hopts...)
	s.handlers[key] = h
	return h, nil
}

// parse parses the template page in the layout.
func (s *server) parse(page string, opts ...livetemplate.Option) (*livetemplate.Template, error) {
	tmpl, err := livetemplate.New(page, append(opts, livetemplate.WithParseFS(s.pages, "layout.tmpl", page+".tmpl"))...)
	if err != nil {
		return nil, fmt.Errorf("page %s: %w", page, err)
	}
	return tmpl, nil
}

// uploadOptions declares one upload for each file field of collection,
// named like the field. The resolver reads the field's limits from
// PocketBase on each page load, so a change in the dashboard applies with
// no restart; a file field or a collection added later needs one, as core
// declares uploads when it builds the page.
func (s *server) uploadOptions(collection string) []livetemplate.Option {
	if collection == "" {
		return nil
	}
	col, err := s.app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return nil
	}
	var opts []livetemplate.Option
	for _, f := range col.Fields {
		if ff, ok := f.(*core.FileField); ok {
			opts = append(opts, livetemplate.WithUpload(ff.Name, uploadConfig(ff, livetemplate.UploadConfig{})))
		}
	}
	if len(opts) == 0 {
		return nil
	}
	return append(opts, livetemplate.WithUploadResolver(func(name string, c livetemplate.UploadConfig) livetemplate.UploadConfig {
		col, err := s.app.FindCachedCollectionByNameOrId(collection)
		if err != nil {
			return c
		}
		if ff, ok := col.Fields.GetByName(name).(*core.FileField); ok {
			return uploadConfig(ff, c)
		}
		return c
	}))
}

// uploadConfig sets the limits of c from a PocketBase file field. A field
// with no MaxSize gets PocketBase's default of 5 MB; the two defaults here
// mirror FileField's unexported maxSelect and maxSize.
func uploadConfig(ff *core.FileField, c livetemplate.UploadConfig) livetemplate.UploadConfig {
	c.MaxEntries = max(ff.MaxSelect, 1)
	c.MaxFileSize = core.DefaultFileFieldMaxSize
	if ff.MaxSize > 0 {
		c.MaxFileSize = ff.MaxSize
	}
	c.Accept = ff.MimeTypes
	return c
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
