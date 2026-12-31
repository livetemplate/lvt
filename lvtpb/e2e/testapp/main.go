// Command testapp is the app that the lvtpb e2e tests run: lvtpb.Register
// plus test knobs, all read from the environment.
//
//	PORT            listen port
//	PB_DATA         data directory
//	PAGES           page templates directory (default ./pages next to the binary's source)
//	SEED_USERS      "email:password,..." users
//	SEED_VERIFIED   "true" marks the SEED_USERS as verified
//	SEED_SUPERUSER  "email:password"
//	PB_DASHBOARD    "true" sets Config.Dashboard: the app is not in
//	                development mode, so without it the dashboard and the
//	                superuser sign-in are not found
//	PB_DEV          "true" starts the app in development mode
//	PB_AUTH_RULE    the auth rule of the users collection
//	PB_USERS_LIST_RULE the list rule of the users collection
//	PB_USERS_CREATE_RULE the create rule of the users collection
//	PB_USERS_VIEW_RULE the view rule of the users collection
//	PB_TASKS_LIST_RULE the list rule of the tasks collection
//	PB_PATH_PAGES   "true" adds the live query of the pages in pathpages/
//	                (serve them with PAGES=pathpages)
//	PB_STORE_PAGES  "true" adds the controllers of the pages in storepages/
//	                (serve them with PAGES=storepages), and a shop with 2 cups
//	PB_LANGUAGES    the page languages, such as "de,en"
//	LOCALES         the app's message files (default ./locales)
//	PB_GUESTS       "true" adds the guests and tickets collections and sets
//	                Config.GuestCollection; /tickets takes a number as a guest
//	PB_GUEST_TOKEN_SECONDS how long a guest's sign-in lasts
//	PB_MFA          "true" turns MFA on for users
//	PB_OTP          "true" lets users sign in with an emailed code
//	PB_OAUTH2       "true" turns on OAuth2 with a dummy Google provider
//	PB_OIDC         "sub:email:name" turns on OAuth2 with a fake OpenID
//	                provider on a port of its own, which signs in as that
//	                account
//	APP_URL         the app URL in PocketBase's settings
//	PB_WRITE_HOOK   "true" prints each task create that OnRecordCreateRequest
//	                sees, with the client address and the X-Probe header
//	PB_MAIL_LOG     "true" prints each email instead of sending it
//	PB_AUTH_HOOK    "true" prints each sign-in that OnRecordAuthRequest sees
//	PB_REFUSE_HOOK  "true" refuses every password sign-in with 403 in
//	                OnRecordAuthWithPasswordRequest, before the password check
//	PB_TEST_ROUTES  "true" adds POST /test/mark-done/{id}, which saves a task
//	                with app.Save as a cron job would, GET
//	                /test/broker-clients, the number of realtime subscribers,
//	                and POST /test/remount/{page}, which counts one more
//	                remount and calls lvtpb.Remount; with PB_MOUNT_HOOK, each
//	                page also gets the row "remounts" with that count
package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/lvtpb"
	"github.com/livetemplate/lvt/lvtpb/internal/fakeoidc"
)

// remounts counts the calls of POST /test/remount/{page}.
var remounts atomic.Int64

func main() {
	app := pocketbase.NewWithConfig(pocketbase.Config{
		DefaultDataDir:  os.Getenv("PB_DATA"),
		DefaultDev:      os.Getenv("PB_DEV") == "true",
		HideStartBanner: true,
	})
	// PB_GUESTS adds the tickets page's controller and the guest collection;
	// a test that serves its own pages folder then needs no tickets.tmpl.
	controllers := map[string]any{}
	switch {
	case pathPagesOn: // pathpages/ has no tasks page
		controllers["{code}/index"] = &codeController{}
		controllers["{code}/about"] = &aboutController{}
	case os.Getenv("PB_STORE_PAGES") == "true":
		controllers["store"] = &storeController{}
		controllers["shop"] = &shopController{app: app}
	default:
		controllers["tasks"] = &tasksController{}
	}
	guestCollection := ""
	if guestsOn {
		controllers["tickets"] = &ticketsController{app: app}
		guestCollection = "guests"
	}
	var mount func(lvtpb.State, *http.Request) lvtpb.State
	if os.Getenv("PB_MOUNT_HOOK") == "true" {
		// Every page names the path of the request that opened it.
		mount = func(st lvtpb.State, r *http.Request) lvtpb.State {
			path := "no request"
			if r != nil {
				path = r.URL.Path
			}
			st.Live["mount"] = []lvtpb.Row{{"path": path}}
			st.Live["remounts"] = []lvtpb.Row{{"n": remounts.Load()}}
			return st
		}
	}
	lvtpb.Register(app, lvtpb.Config{
		Mount:           mount,
		Pages:           os.DirFS(envOr("PAGES", "pages")),
		Controllers:     controllers,
		GuestCollection: guestCollection,
		Languages:       languages(),
		Locales:         os.DirFS(envOr("LOCALES", "locales")),
		Live:            liveQueries(),
		Dashboard:       os.Getenv("PB_DASHBOARD") == "true",
	})

	// Seed on bootstrap, so the hidden page command sees the collections too.
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return seed(e.App)
	})
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if os.Getenv("PB_TEST_ROUTES") == "true" {
			// The number of realtime subscribers. A live list is one unless its
			// filter takes a path value.
			se.Router.GET("/test/broker-clients", func(e *core.RequestEvent) error {
				return e.String(http.StatusOK, strconv.Itoa(e.App.SubscriptionsBroker().TotalClients()))
			})
			se.Router.POST("/test/remount/{page}", func(e *core.RequestEvent) error {
				remounts.Add(1)
				if err := lvtpb.Remount(e.App, e.Request.PathValue("page")); err != nil {
					return err
				}
				return e.NoContent(http.StatusNoContent)
			})
			se.Router.POST("/test/mark-done/{id}", func(e *core.RequestEvent) error {
				rec, err := e.App.FindRecordById("tasks", e.Request.PathValue("id"))
				if err != nil {
					return e.NotFoundError("", err)
				}
				rec.Set("done", true)
				if err := e.App.Save(rec); err != nil {
					return err
				}
				return e.NoContent(http.StatusNoContent)
			})
		}
		return se.Next()
	})
	if os.Getenv("PB_AUTH_HOOK") == "true" {
		app.OnRecordAuthRequest().BindFunc(func(e *core.RecordAuthRequestEvent) error {
			fmt.Printf("AUTH_HOOK email=%s method=%s ip=%s\n", e.Record.Email(), e.AuthMethod, e.RealIP())
			return e.Next()
		})
	}
	if os.Getenv("PB_REFUSE_HOOK") == "true" {
		app.OnRecordAuthWithPasswordRequest().BindFunc(func(e *core.RecordAuthWithPasswordRequestEvent) error {
			return e.ForbiddenError("Sign-in is paused.", nil)
		})
	}
	if os.Getenv("PB_WRITE_HOOK") == "true" {
		app.OnRecordCreateRequest("tasks").BindFunc(func(e *core.RecordRequestEvent) error {
			fmt.Printf("WRITE_HOOK ip=%s probe=%s\n", e.RealIP(), e.Request.Header.Get("X-Probe"))
			return e.Next()
		})
	}
	if os.Getenv("PB_MAIL_LOG") == "true" {
		app.OnMailerSend().BindFunc(func(e *core.MailerEvent) error {
			fmt.Printf("MAIL to=%s subject=%q html=%s\n", e.Message.To[0].Address, e.Message.Subject, e.Message.HTML)
			return nil // printed instead of sent
		})
	}

	if len(os.Args) == 1 { // other commands, such as page, come from the command line
		app.RootCmd.SetArgs([]string{"serve", "--http=0.0.0.0:" + envOr("PORT", "8090")})
	}
	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}

func seed(app core.App) error {
	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		return err
	}
	if rule, ok := os.LookupEnv("PB_AUTH_RULE"); ok {
		users.AuthRule = types.Pointer(rule)
	}
	if rule, ok := os.LookupEnv("PB_USERS_LIST_RULE"); ok {
		users.ListRule = types.Pointer(rule)
	}
	if rule, ok := os.LookupEnv("PB_USERS_CREATE_RULE"); ok {
		users.CreateRule = types.Pointer(rule)
	}
	if rule, ok := os.LookupEnv("PB_USERS_VIEW_RULE"); ok {
		users.ViewRule = types.Pointer(rule)
	}
	users.MFA.Enabled = os.Getenv("PB_MFA") == "true"
	users.OTP.Enabled = os.Getenv("PB_OTP") == "true"
	if os.Getenv("PB_OAUTH2") == "true" {
		users.OAuth2.Enabled = true
		users.OAuth2.Providers = []core.OAuth2ProviderConfig{{Name: "google", ClientId: "test-client", ClientSecret: "test-secret"}}
	}
	if sub, rest, ok := strings.Cut(os.Getenv("PB_OIDC"), ":"); ok {
		port, err := serveFakeOIDC(sub, rest)
		if err != nil {
			return err
		}
		// The browser opens the authorize page, at the host it reaches the
		// app on; PocketBase calls the token and userinfo endpoints itself.
		appURL, err := url.Parse(os.Getenv("APP_URL"))
		if err != nil {
			return err
		}
		users.OAuth2.Enabled = true
		users.OAuth2.Providers = append(users.OAuth2.Providers, fakeoidc.Config(
			"http://"+net.JoinHostPort(appURL.Hostname(), port)+"/authorize", "http://127.0.0.1:"+port))
	}
	if appURL := os.Getenv("APP_URL"); appURL != "" {
		settings := app.Settings()
		settings.Meta.AppURL = appURL
		if err := app.Save(settings); err != nil {
			return err
		}
	}
	if err := app.Save(users); err != nil {
		return err
	}

	// tasks: each user sees and changes only their own.
	if _, err := app.FindCollectionByNameOrId("tasks"); err != nil {
		tasks := core.NewBaseCollection("tasks")
		owner := types.Pointer("owner = @request.auth.id")
		tasks.ListRule, tasks.ViewRule, tasks.UpdateRule, tasks.DeleteRule = owner, owner, owner, owner
		tasks.CreateRule = types.Pointer("@request.auth.id != '' && owner = @request.auth.id")
		tasks.Fields.Add(
			&core.TextField{Name: "title", Required: true},
			&core.TextField{Name: "code"},
			&core.BoolField{Name: "done"},
			&core.FileField{Name: "cover", MaxSelect: 1, MaxSize: 2048, Protected: true},
			&core.RelationField{Name: "owner", CollectionId: users.Id, MaxSelect: 1, Required: true},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		tasks.AddIndex("idx_tasks_code", true, "code", "code != ''")
		if rule, ok := os.LookupEnv("PB_TASKS_LIST_RULE"); ok {
			tasks.ListRule = types.Pointer(rule)
		}
		if err := app.Save(tasks); err != nil {
			return err
		}
	}

	if os.Getenv("PB_STORE_PAGES") == "true" {
		if err := seedShop(app); err != nil {
			return err
		}
	}
	if guestsOn {
		if err := seedGuests(app); err != nil {
			return err
		}
	}

	// task_titles: a view of each user's own task titles.
	if _, err := app.FindCollectionByNameOrId("task_titles"); err != nil {
		view := core.NewViewCollection("task_titles")
		view.ListRule = types.Pointer("owner = @request.auth.id")
		view.ViewQuery = "SELECT id, title, owner FROM tasks"
		if err := app.Save(view); err != nil {
			return err
		}
	}

	for _, cred := range strings.Split(os.Getenv("SEED_USERS"), ",") {
		if err := ensureAccount(app, "users", cred, os.Getenv("SEED_VERIFIED") == "true"); err != nil {
			return err
		}
	}
	return ensureAccount(app, core.CollectionNameSuperusers, os.Getenv("SEED_SUPERUSER"), false)
}

// tasksController adds a Go action to the tasks page. Its writes go
// through the collection rules as the signed-in user.
type tasksController struct{ lvtpb.Page }

func (c *tasksController) ClearDone(s lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	recs := c.As(ctx)
	done, err := recs.Find("tasks", "done = true")
	if err != nil {
		return s, err
	}
	for _, r := range done {
		if err := recs.Delete("tasks", r["id"].(string)); err != nil {
			return s, err
		}
	}
	ctx.SetFlash("success", fmt.Sprintf("Cleared %d tasks", len(done)))
	return s, nil
}

// task and tasks are what lvt gen store writes for the collection tasks.
type task struct {
	ID    string `json:"id,omitempty"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
	Owner string `json:"owner"`
}

var tasks = struct {
	lvtpb.Table[task]
	Title lvtpb.Field[string]
	Done  lvtpb.Field[bool]
}{lvtpb.Table[task]{Collection: "tasks"}, "title", "done"}

type storeState struct {
	lvtpb.State
	Open, Finished, All []task
}

// storeController reads its lists in Mount, with Go types.
type storeController struct{ lvtpb.PageOf[storeState] }

func (c *storeController) Mount(s storeState, ctx *livetemplate.Context) (_ storeState, err error) {
	if s.Open, err = tasks.Find(ctx, tasks.Done.Is(false)); err != nil {
		return s, err
	}
	if s.Finished, err = tasks.Find(ctx, tasks.Done.Is(true)); err != nil {
		return s, err
	}
	s.All, err = tasks.Find(ctx, tasks.Title.Down())
	return s, err
}

func (c *storeController) Add(s storeState, ctx *livetemplate.Context) (storeState, error) {
	_, err := tasks.Create(ctx, task{Title: ctx.GetString("title")})
	return s, err
}

func (c *storeController) Finish(s storeState, ctx *livetemplate.Context) (storeState, error) {
	_, err := tasks.Update(ctx, ctx.GetString("id"), tasks.Done.To(true))
	return s, err
}

type product struct {
	ID    string `json:"id,omitempty"`
	Name  string `json:"name"`
	Stock int    `json:"stock"`
}

type order struct {
	ID      string `json:"id,omitempty"`
	Product string `json:"product"`
}

var products = struct {
	lvtpb.Table[product]
	Stock lvtpb.Number[int]
}{lvtpb.Table[product]{Collection: "products"}, lvtpb.Number[int]{Field: "stock"}}

var orders = lvtpb.Table[order]{Collection: "orders"}

type shopState struct {
	lvtpb.State
	Products []product
}

// shopController sells the products, as the example in the doc of lvtpb.
type shopController struct {
	lvtpb.PageOf[shopState]
	app core.App
}

func (c *shopController) Mount(s shopState, ctx *livetemplate.Context) (_ shopState, err error) {
	s.Products, err = products.Find(ctx)
	return s, err
}

func (c *shopController) Buy(s shopState, ctx *livetemplate.Context) (shopState, error) {
	id := ctx.GetString("product")
	err := c.app.RunInTransaction(func(tx core.App) error {
		ctx := lvtpb.InTransaction(ctx, tx)
		if _, err := products.Update(ctx, id, products.Stock.Add(-1), products.Stock.AtLeast(0)); err != nil {
			return err
		}
		_, err := orders.Create(ctx, order{Product: id})
		return err
	})
	if errors.Is(err, lvtpb.ErrTooSmall) {
		return s, errors.New("Sold out.")
	}
	return s, err
}

func seedShop(app core.App) error {
	if _, err := app.FindCollectionByNameOrId("products"); err == nil {
		return nil
	}
	all := types.Pointer("")
	stock := core.NewBaseCollection("products")
	stock.ListRule, stock.ViewRule, stock.UpdateRule = all, all, all
	stock.Fields.Add(&core.TextField{Name: "name"}, &core.NumberField{Name: "stock", OnlyInt: true})
	if err := app.Save(stock); err != nil {
		return err
	}
	sold := core.NewBaseCollection("orders")
	sold.CreateRule = all
	sold.Fields.Add(&core.RelationField{Name: "product", CollectionId: stock.Id, MaxSelect: 1, Required: true})
	if err := app.Save(sold); err != nil {
		return err
	}
	cup := core.NewRecord(stock)
	cup.Set("name", "Cup")
	cup.Set("stock", 2)
	return app.Save(cup)
}

// codeController adds an action to the {code} page: Touch adds a task
// titled "touched", so a test sees whether the action ran.
type codeController struct{ lvtpb.Page }

func (c *codeController) Touch(s lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	recs := c.As(ctx)
	me := recs.Me()
	if me == nil {
		return s, fmt.Errorf("sign in to touch")
	}
	_, err := recs.Create("tasks", map[string]any{"title": "touched", "owner": me["id"], "code": "touched-" + ctx.GetString("n")})
	return s, err
}

// aboutController answers ?gone=1 with ErrNotFound from Mount, so a test
// sees the not-found page a Go controller's 404 gets.
type aboutController struct{ lvtpb.Page }

func (c *aboutController) Mount(s lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	if ctx.ConnectRequest().URL.Query().Get("gone") == "1" {
		return s, livetemplate.ErrNotFound
	}
	return c.Page.Mount(s, ctx)
}

// serveFakeOIDC serves a fake OpenID provider that signs in as sub with
// "email:name", outside PocketBase's router, which refuses the provider's
// Authorization headers. It returns the port.
func serveFakeOIDC(sub, emailName string) (string, error) {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return "", err
	}
	p := fakeoidc.New()
	email, name, _ := strings.Cut(emailName, ":")
	p.SignInAs(sub, email, name)
	go func() { _ = http.Serve(ln, p) }()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port), nil
}

func ensureAccount(app core.App, collection, cred string, verified bool) error {
	email, password, ok := strings.Cut(cred, ":")
	if !ok {
		return nil
	}
	if _, err := app.FindAuthRecordByEmail(collection, email); err == nil {
		return nil
	}
	col, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return err
	}
	rec := core.NewRecord(col)
	rec.SetEmail(email)
	rec.SetPassword(password)
	if verified {
		rec.SetVerified(true)
	}
	if err := app.Save(rec); err != nil {
		return fmt.Errorf("seed %s %s: %w", collection, email, err)
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// liveQueries are the named live queries. PB_PATH_PAGES serves the pages in
// pathpages/, whose pages sit in a {code} folder, and adds their query.
func liveQueries() lvtpb.Queries {
	if pathPagesOn {
		return lvtpb.Queries{
			"coded": lvtpb.Query("tasks").Filter("code = {:code}").Required(),
			// A Required query on a collection that does not exist: its
			// page answers 404.
			"ghost": lvtpb.Query("no_such_collection").Required(),
		}
	}
	return lvtpb.Queries{
		"board": lvtpb.Query("tasks").Expand("owner"),
		"paged": lvtpb.Query("tasks").Sort("title").PageSize(20),
	}
}

// pathPagesOn is PB_PATH_PAGES.
var pathPagesOn = os.Getenv("PB_PATH_PAGES") == "true"

// languages is PB_LANGUAGES, such as "de,en", or nil for lvtpb's default.
func languages() []string {
	if l := os.Getenv("PB_LANGUAGES"); l != "" {
		return strings.Split(l, ",")
	}
	return nil
}

// guestsOn is PB_GUESTS: the guests and tickets collections and the tickets
// page are on.
var guestsOn = os.Getenv("PB_GUESTS") == "true"

// seedGuests adds guests, who have no email, and tickets, which each guest
// takes and sees only for themselves.
func seedGuests(app core.App) error {
	if _, err := app.FindCollectionByNameOrId("guests"); err == nil {
		return nil
	}
	guests := core.NewAuthCollection("guests")
	guests.Fields.GetByName(core.FieldNameEmail).(*core.EmailField).Required = false
	if secs, err := strconv.Atoi(os.Getenv("PB_GUEST_TOKEN_SECONDS")); err == nil {
		guests.AuthToken.Duration = int64(secs)
	}
	if err := app.Save(guests); err != nil {
		return err
	}
	tickets := core.NewBaseCollection("tickets")
	tickets.ListRule = types.Pointer("guest = @request.auth.id")
	tickets.CreateRule = types.Pointer("@request.auth.collectionName = 'guests' && guest = @request.auth.id")
	tickets.Fields.Add(
		&core.TextField{Name: "number"},
		&core.RelationField{Name: "guest", CollectionId: guests.Id, MaxSelect: 1, Required: true},
		&core.AutodateField{Name: "created", OnCreate: true},
	)
	return app.Save(tickets)
}

// ticketsController takes a number: it signs the visitor in as a guest and
// creates their ticket as that guest, in one post.
type ticketsController struct {
	lvtpb.Page
	app core.App
}

// Mount takes a number on a page load of /tickets?welcome=1 by a visitor
// who is not signed in, as a link on a printed slip would, and redirects to
// /tickets, which the cookie then shows signed in. /tickets?open=A-1 hands
// ticket A-1 to whoever opens it.
func (c *ticketsController) Mount(s lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	if ctx.IsInitialMount() && ctx.ConnectRequest().URL.Query().Get("welcome") != "" && c.As(ctx).Me() == nil {
		return c.TakeNumber(s, ctx)
	}
	s, err := c.Page.Mount(s, ctx)
	if err != nil || !ctx.IsInitialMount() {
		return s, err
	}
	number := ctx.ConnectRequest().URL.Query().Get("open")
	if number == "" {
		return s, nil
	}
	ticket, err := c.app.FindFirstRecordByData("tickets", "number", number)
	if err != nil {
		return s, livetemplate.ErrNotFound
	}
	return s, c.ClaimLink(ctx, ticket.GetString("guest"), func(guest lvtpb.Records) error {
		ticket.Set("guest", guest.Me()["id"])
		return c.app.Save(ticket)
	})
}

func (c *ticketsController) TakeNumber(s lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	recs, err := c.SignInGuest(ctx)
	if err != nil {
		return s, err
	}
	mine, err := recs.Find("tickets", "")
	if err != nil {
		return s, err
	}
	if _, err := recs.Create("tickets", map[string]any{
		"guest": recs.Me()["id"], "number": fmt.Sprintf("A-%d", len(mine)+1),
	}); err != nil {
		return s, err
	}
	return s, ctx.Redirect("/tickets", http.StatusSeeOther)
}
