# Working on this app

This app is one PocketBase binary with live pages from lvtpb. The pages are HTML that the server renders. They update in the browser when any record changes, with no JavaScript to write.

PocketBase's collection rules decide what each user can see and change. A collection rule is a filter that PocketBase stores with the collection. The same rules guard the pages, the REST API and the dashboard, so you write them once. A page never shows a user a row that the REST API would refuse them.

## Commands

```sh
go run . serve                                     # the app at http://127.0.0.1:8090
go run . superuser upsert admin@example.com PASSWORD   # an account for the dashboard at /_/
lvt gen page tasks                                 # writes pages/tasks.tmpl for the tasks collection
go build && ./APP serve                            # one binary, named after this directory, that holds the pages too
```

The app needs Go 1.27. With `GOTOOLCHAIN=auto`, the default, Go downloads it. Restart `go run . serve` after you change a page or a migration, because the pages are embedded in the binary.

## Files

- `main.go`: starts PocketBase and calls `lvtpb.Register`. Edit it to add Go actions or named queries.
- `pages/<name>.tmpl`: a page at `/<name>`. `pages/index.tmpl` is `/`.
- `pb_migrations/`: the schema, as Go migrations. Commit them.
- `pb_data/`: the database and uploaded files. It is in `.gitignore`. Delete it to start again with an empty database.

## Add a data type

Add a collection with a Go migration. This file makes a `tasks` collection in which each user sees and changes only their own tasks:

```go
// pb_migrations/1765000000_tasks.go
package pb_migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func init() {
	m.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		tasks := core.NewBaseCollection("tasks")
		owner := types.Pointer("owner = @request.auth.id")
		tasks.ListRule, tasks.ViewRule, tasks.DeleteRule = owner, owner, owner
		tasks.CreateRule = types.Pointer("@request.auth.id != '' && owner = @request.auth.id")
		// The owner cannot give a task to someone else.
		tasks.UpdateRule = types.Pointer("owner = @request.auth.id && (@request.body.owner:isset = false || @request.body.owner = @request.auth.id)")
		tasks.Fields.Add(
			&core.TextField{Name: "title", Required: true},
			&core.BoolField{Name: "done"},
			&core.RelationField{Name: "owner", CollectionId: users.Id, MaxSelect: 1, Required: true, CascadeDelete: true},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		return app.Save(tasks)
	}, func(app core.App) error {
		tasks, err := app.FindCollectionByNameOrId("tasks")
		if err != nil {
			return err
		}
		return app.Delete(tasks)
	})
}
```

PocketBase runs migrations in file name order, once each, when the app starts. Name a new file after the current Unix time, for example `$(date +%s)_tasks.go`, so it runs after the ones before it. To change a collection later, add a new migration. Do not edit one that already ran.

A person can make the same collection in the dashboard at `/_/`. Under `go run`, each change there writes a migration into `pb_migrations/` by itself.

With no page file, `/tasks` already shows the collection as a live table.

## Make a page

Run this in the app directory after the migration is in `pb_migrations/` or the collection exists in the dashboard. The command applies the migrations first:

```sh
lvt gen page tasks
```

It writes `pages/tasks.tmpl` with these parts:

- A form that adds a task, with an input for each field of its type.
- A live list. Each row is a form with Save and Delete buttons, and `lvt-on:change="update"` saves each change as the user makes it.
- Read-only fields, such as `created`, as text in the row.

A relation to `users` is left out, because the create action fills it with the signed-in user. Change the file as you like. `--force` writes it again.

A page template has two blocks. The layout supplies the HTML head, the navigation and the sign-out button:

```html
{{define "title"}}Tasks{{end}}
{{define "page"}}
{{.lvt.ErrorTag "_general"}}
<form method="post">
  <label>Title <input name="title" required {{.lvt.AriaInvalid "title"}}></label>
  {{.lvt.ErrorTag "title"}}
  <button name="create">Add</button>
</form>
<ul>
  {{range .Live.tasks}}
  <li data-key="{{.id}}">
    <form method="post">
      <input type="hidden" name="id" value="{{.id}}">
      {{.title}}
      <button name="delete">Delete</button>
    </form>
  </li>
  {{end}}
</ul>
{{end}}
```

What a template can use:

- `.Live.<collection>`: the rows of that collection that the list rule lets the signed-in user see, oldest first. It updates live. Each row is a map of PocketBase's JSON, so write `.id` and `.title`, not `.Id`.
- `.Auth`: the signed-in user as a row (`.Auth.email`, `.Auth.id`), or nil when nobody is signed in.
- `<button name="create">`, `name="update"`, `name="delete"`: the built-in actions on a page named after a collection. Update and delete need a hidden `id` input in the form. The form posts to its own page, so it also works with JavaScript off.
- `data-key="{{.id}}"` on each row: it says which record the row shows. Without it, the text that a user typed for one record can go into a different one. A form for one record outside a list needs it too, for example `<form method="post" data-key="edit-{{.id}}">`. If the page also has a list with this record, use a different value for each, such as `edit-` before the id.
- `{{.lvt.ErrorTag "field"}}`: the error for that field when PocketBase refuses a value. `{{.lvt.ErrorTag "_general"}}` shows any other refusal, such as a write rule that says no.
- A checkbox needs a hidden input with the same name and the value `false` in front of it, so an unticked box saves `false`. A ticked box sends both values, and it saves `true`.
- A file field needs `enctype="multipart/form-data"` on the form and `<input type="file" name="field">`. Link a saved file as `/files/<collection>/{{.id}}/{{.field}}`.

## Decide who sees what

The rules on a collection decide everything a user can read and write, on pages and everywhere else:

| Rule | Applies to | Example |
| --- | --- | --- |
| list and view | the rows a page shows | `owner = @request.auth.id` |
| create | the create action | `@request.auth.id != '' && owner = @request.auth.id` |
| update | the update action | the `UpdateRule` in the migration above |
| delete | the delete action | `owner = @request.auth.id` |

An empty rule (`types.Pointer("")`) lets anyone, signed in or not. A nil rule lets only superusers. An update rule sees the record as it is before the change, so `owner = @request.auth.id` alone lets the owner set `owner` to another user. To stop users from setting a field, say so in the rule with `@request.body.<field>`, as the update rule above does for `owner`.

A page has no HTTP request of its own. So lvtpb refuses to list a collection whose list rule reads `@request.headers`, `@request.query` or `@request.body`. It refuses a write when the create, update or delete rule reads `@request.headers` or `@request.query`. A write rule can read `@request.body`.

## Sign-up and sign-in

These pages come built in, for the `users` collection: `/signup`, `/signin`, `/signout` (a POST from the sign-out button), `/forgot-password` and `/account`, where a user verifies their email or changes it. To change one, add a file with the same name to `pages/`, for example `pages/signin.tmpl`. The same works for `layout.tmpl` and `index.tmpl`.

The links in PocketBase's emails open these pages. In the dashboard settings, set the mail server so that the emails go out, and the app URL so that their links point at your site. The built binary has no dashboard, so on the server these settings come from `main.go`: see [Ship it](#ship-it).

The sign-in page shows only the methods that the `users` collection turns on:

- A code sent by email: turn on OTP for `users` in the dashboard, or set `users.OTP.Enabled = true` in a migration.
- Another site, such as Google or GitHub: turn on its provider under OAuth2 for `users` in the dashboard. Register `<app URL>/signin/oauth2/return` with the provider as the redirect URL. The sign-in page then shows a "Continue with" button for it. Apple is not offered.
- MFA: with MFA on, a sign-in needs two of the methods above, for example the password and a code.

To let only users with a verified email sign in, set the auth rule of `users` to `verified = true` with this migration. The sign-up and sign-in pages then email an unverified user a link to verify their email. The user follows the link and presses its button, then signs in. The mail server must be set, or the link never arrives.

```go
// pb_migrations/1765000001_users_verified.go
package pb_migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func init() {
	m.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		users.AuthRule = types.Pointer("verified = true")
		return app.Save(users)
	}, func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		users.AuthRule = types.Pointer("")
		return app.Save(users)
	})
}
```

A user who signs in with another site gets a verified account. If an account with that email exists but is not verified, PocketBase links the site to it and gives it a new random password, because whoever made the account may not own the email.

## Let visitors in without an account

Some apps serve people who never sign up, such as someone taking a number in a waiting line. Sign them in as guests: records in an auth collection of their own, with no email and a random password. A guest gets the same sign-in cookie as a user, so collection rules scope their rows with `@request.auth.id`. Rules tell guests from users with `@request.auth.collectionName`.

This migration makes a `guests` collection and a `tickets` collection that each guest sees only their own rows of:

```go
// pb_migrations/1765000002_guests.go
package pb_migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func init() {
	m.Register(func(app core.App) error {
		guests := core.NewAuthCollection("guests")
		guests.Fields.GetByName(core.FieldNameEmail).(*core.EmailField).Required = false
		guests.AuthToken.Duration = 24 * 60 * 60 // a guest stays signed in for a day
		guests.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
		if err := app.Save(guests); err != nil {
			return err
		}
		tickets := core.NewBaseCollection("tickets")
		tickets.ListRule = types.Pointer("guest = @request.auth.id")
		tickets.CreateRule = types.Pointer("@request.auth.collectionName = 'guests' && guest = @request.auth.id")
		tickets.Fields.Add(
			&core.TextField{Name: "number"},
			&core.RelationField{Name: "guest", CollectionId: guests.Id, MaxSelect: 1, Required: true, CascadeDelete: true},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		return app.Save(tickets)
	}, func(app core.App) error {
		for _, name := range []string{"tickets", "guests"} {
			col, err := app.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			if err := app.Delete(col); err != nil {
				return err
			}
		}
		return nil
	})
}
```

`p.SignInGuest(ctx)` signs the visitor in as a guest and returns `Records` that act as them at once. A visitor who is already signed in stays as they are. It sets a cookie, so the form must post over HTTP: give it `lvt-form:no-intercept`. Over the WebSocket, it returns `lvtpb.ErrGuestNeedsHTTP`.

```go
// tickets.go
package main

import (
	"fmt"
	"net/http"

	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/lvtpb"
)

type ticketsController struct{ lvtpb.Page }

func (c *ticketsController) TakeNumber(s lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	recs, err := c.SignInGuest(ctx)
	if err != nil {
		return s, err
	}
	mine, err := recs.Find("tickets", "")
	if err != nil {
		return s, err
	}
	_, err = recs.Create("tickets", map[string]any{
		"guest":  recs.Me()["id"],
		"number": fmt.Sprintf("A-%d", len(mine)+1),
	})
	if err != nil {
		return s, err
	}
	return s, ctx.Redirect("/tickets", http.StatusSeeOther)
}
```

To take a number from a link with no tap, for example a QR code, call `TakeNumber` from `Mount` on a page load. It signs the visitor in and takes their ticket, and its redirect makes the next load carry the cookie. Check that the visitor is not signed in yet, or each load redirects again. Gate it on the link, here `?welcome=1`, so that a plain visit to `/tickets` takes no number:

```go
func (c *ticketsController) Mount(s lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	if ctx.IsInitialMount() && ctx.ConnectRequest().URL.Query().Get("welcome") != "" && c.As(ctx).Me() == nil {
		return c.TakeNumber(s, ctx)
	}
	return c.Page.Mount(s, ctx)
}
```

Crawlers, link previews and prefetches load links too, and keep no cookie, so each of their loads makes a guest and a ticket. Keep that work small, and delete old guests every night, as below.

To hand a record that exists already to whoever opens its address, such as an order behind the QR code on its slip, call `ClaimLink` from that page's `Mount`. Put a long random code in the address, because the address is the only key. Here the page is `pages/orders/{code}.tmpl`, and the controller has the app in a field:

```go
func (c *orderController) Mount(s lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	s, err := c.Page.Mount(s, ctx)
	if err != nil || !ctx.IsInitialMount() {
		return s, err
	}
	order, err := c.app.FindFirstRecordByData("orders", "code", s.Params["code"])
	if err != nil {
		return s, livetemplate.ErrNotFound
	}
	return s, c.ClaimLink(ctx, order.GetString("guest"), func(guest lvtpb.Records) error {
		order.Set("guest", guest.Me()["id"])
		return c.app.Save(order)
	})
}
```

It signs the visitor in as a guest and redirects, so the next load shows them the order. A second phone that opens the address takes the order over, and a guest whose sign-in ran out gets it back. A signed-in user claims nothing. A browser that keeps no cookie claims nothing and gets the page signed out, so let the page say that it needs cookies. The link previews of messengers keep none either, so sending someone the address takes the order from nobody. If the order outlives its guest, leave `CascadeDelete` off the `guest` relation.

Name the guest collection and the controller in `main.go`, and delete guests older than a day every night. A ticket goes with its guest, because its relation has `CascadeDelete`:

```go
lvtpb.Register(app, lvtpb.Config{
	Pages:           pages,
	GuestCollection: "guests",
	Controllers:     map[string]any{"tickets": &ticketsController{}},
})
app.Cron().MustAdd("delete-old-guests", "0 4 * * *", func() {
	dayAgo := types.NowDateTime().Add(-24 * time.Hour)
	old, err := app.FindRecordsByFilter("guests", "created < {:t}", "", 0, 0, dbx.Params{"t": dayAgo})
	if err != nil {
		app.Logger().Error("find old guests", "error", err)
		return
	}
	for _, g := range old {
		if err := app.Delete(g); err != nil {
			app.Logger().Error("delete a guest", "error", err)
		}
	}
})
```

This needs the imports `time`, `ganigeorgiev.com/pocketbase/dbx` and `ganigeorgiev.com/pocketbase/pocketbase/tools/types` in `main.go`.

```html
<!-- pages/tickets.tmpl -->
{{define "title"}}Tickets{{end}}
{{define "page"}}
<form method="post" lvt-form:no-intercept>
  <button name="take-number">Take a number</button>
</form>
<ul id="tickets">
  {{range .Live.tickets}}<li data-key="{{.id}}">{{.number}}</li>{{end}}
</ul>
{{end}}
```

The app starts only if `guests` is an auth collection whose email field is not required. The default layout shows a guest as signed out; templates can read `.Guest`.

Every post without a sign-in cookie makes a new guest, so a script can make many. Pages refuse posts from other sites. Turn on PocketBase's rate limits too, and keep the nightly clean-up above. The dashboard has them in its settings, and [Ship it](#ship-it) says how to set them on the server.

## Speak more than one language

Name the languages in `main.go`, the default first, and put a file of messages for each in `locales/`:

```go
//go:embed pages locales
var embedded embed.FS
```

```go
locales, err := fs.Sub(embedded, "locales")
if err != nil {
	log.Fatal(err)
}
lvtpb.Register(app, lvtpb.Config{Pages: pages, Languages: []string{"de", "en"}, Locales: locales})
```

```json
{
  "welcome": "Willkommen"
}
```

Save that as `locales/de.json`, and `{"welcome": "Welcome"}` as `locales/en.json`. A page reads `{{.Text.welcome}}`, or `{{index .Text .status}}` for a key in a field. The sign-in pages and their messages come in English and German already; a file of yours can replace any of their texts by key.

A visitor gets the language they chose with the switch in the layout, else the one their browser wants most that you name (`de-CH` counts as `de`), else your first. Each language you name needs its file, or the app does not start. The switch is a plain form, so it works with JavaScript off. Its `lang` cookie is set only when the visitor presses the switch, and it holds only the language they picked. `.Lang` is the page's language.

## Add a Go action

A button whose name matches no built-in action calls a Go method on the page's controller. The name can be kebab-case, camelCase or snake_case: `clear-done`, `clearDone` and `clear_done` all call `ClearDone`. The method's reads and writes go through the collection rules as the signed-in user:

```go
import (
	"fmt"

	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/lvtpb"
)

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
```

Register it in `main.go`, by page name:

```go
lvtpb.Register(app, lvtpb.Config{
	Pages:       pages,
	Controllers: map[string]any{"tasks": &tasksController{}},
})
```

Run `go mod tidy` after you add the imports. The action does not change `s.Live`. The page updates by itself after a write. `recs.Create` and `recs.Update` take a `map[string]any` of fields. The layout shows the message of `ctx.SetFlash("success", ...)` or `ctx.SetFlash("error", ...)`, so a page does not show it again.

## Show a filtered list

A named query narrows a collection with a PocketBase filter and a sort. It never widens what the list rule allows:

```go
lvtpb.Register(app, lvtpb.Config{
	Pages: pages,
	Live:  lvtpb.Queries{"open": lvtpb.Query("tasks").Filter("done = false").Sort("-created")},
})
```

A page shows it as `{{range .Live.open}}`. The name must appear like that in the page's own file.

## Show a long list a page at a time

`PageSize` makes a named query show 20 rows at first, and 20 more each time the user presses "Show more":

```go
lvtpb.Register(app, lvtpb.Config{
	Pages: pages,
	Live:  lvtpb.Queries{"recent": lvtpb.Query("tasks").Sort("-created").PageSize(20)},
})
```

```html
<ul id="recent">{{range .Live.recent}}<li data-key="{{.id}}">{{.title}}</li>{{end}}</ul>
{{with .MoreURL.recent}}<a id="more" href="{{.}}">Show more</a>{{end}}
```

`.MoreURL.recent` is the page's address with 20 rows more, such as `?shown.recent=40`. It is empty when no rows are left to show. A reload and the Back button show the same number of rows, and the link also works with JavaScript off. The rows stay live: a new task appears at the top, and when a task leaves the page, the next one moves up.

## Show a related record

A named query can expand a relation field, as `?expand=` does in PocketBase's REST API. This query lists the tasks with their owner:

```go
lvtpb.Register(app, lvtpb.Config{
	Pages: pages,
	Live:  lvtpb.Queries{"board": lvtpb.Query("tasks").Expand("owner")},
})
```

A page shows the owner's name from `.expand`:

```html
{{range .Live.board}}<li data-key="{{.id}}">{{.title}} · {{with .expand}}{{with .owner}}{{.name}}{{end}}{{end}}</li>{{end}}
```

A related record shows only to users that its collection's view rule lets see it. The view rule of `users` lets each user view only themselves. So with the tasks above, which only their owner sees, each user sees their own name. If other users see a task, its owner shows to them only after you loosen that rule, for example to `@request.auth.id != ''` in a migration. Then every signed-in user can read every user's name and avatar, but not their email, unless the user sets `emailVisibility`. When a related record changes, the rows that point at it update.

## Give each record its own page

Pages can sit in folders, and a folder or file named `{name}` is a part of the path, as in Go's `ServeMux`. `pages/tasks/{id}.tmpl` serves `/tasks/abc123`. A query reads that part as `{:id}` in its filter. lvtpb passes it as a bound value, never as filter text. `Required()` makes the page a 404 when the query finds no row for the visitor, for a missing record and for one the list rule hides. It is a check at page load, not an access rule: the list rule still decides what each visitor sees:

```go
lvtpb.Register(app, lvtpb.Config{
	Pages: pages,
	Live:  lvtpb.Queries{"task": lvtpb.Query("tasks").Filter("id = {:id}").Required()},
})
```

```html
<!-- pages/tasks/{id}.tmpl -->
{{define "title"}}Task{{end}}
{{define "page"}}
{{range .Live.task}}<h1 id="task-title">{{.title}}</h1>{{end}}
<p><a href="/tasks">All tasks</a> · this page is /tasks/{{.Params.id}}</p>
{{end}}
```

The page also reads each part of its path as `.Params.<name>`, and each query parameter of its address as `.QueryParams.<name>`: at `/tasks?q=milk`, `.QueryParams.q` is `milk`. `index.tmpl` in a folder serves the folder itself: `pages/{shop}/index.tmpl` serves `/bakery`. A folder named `{name}` at the top takes every one-word path, so the generic pages at `/<collection>` are then off; a file named after a collection still gives it a page.

## Check your work

1. Run `go run . serve` and open `http://127.0.0.1:8090/signup`. Sign up as two users in two browsers.
2. Add a task as each user. Each user sees only their own tasks.
3. Change a record from outside the page, in the dashboard or through the REST API. Every open page that may see the row updates with no reload:

```sh
TOKEN=$(curl -s -X POST http://127.0.0.1:8090/api/collections/_superusers/auth-with-password \
  -H 'Content-Type: application/json' \
  -d '{"identity":"admin@example.com","password":"PASSWORD"}' | sed 's/.*"token":"\([^"]*\)".*/\1/')
curl -s http://127.0.0.1:8090/api/collections/tasks/records -H "Authorization: $TOKEN"
curl -s -X PATCH http://127.0.0.1:8090/api/collections/tasks/records/RECORD_ID \
  -H "Authorization: $TOKEN" -H 'Content-Type: application/json' -d '{"title":"changed"}'
```

When a page shows nothing or a write fails, search the output of `go run . serve` for `lvtpb:`. Under `go run`, lvtpb's warnings print there, among PocketBase's SQL and DEBUG lines. A DEBUG line is not an error. The dashboard shows the warnings too, under Logs.

## See how the app is used

`lvtpb/analytics` counts how often each page is opened and what came of it, and brings a page with the numbers. They say nothing about who opened a page, and it needs no cookie and no script. In `main.go`, import `github.com/livetemplate/lvt/lvtpb/analytics` and `ganigeorgiev.com/pocketbase/pocketbase/core`, and put this in the place of the `lvtpb.Register` line:

```go
cfg := lvtpb.Config{Pages: pages}
analytics.Register(app, &cfg, analytics.Config{
	Page:    "statistics",
	Allow:   func(user, _ *core.Record) bool { return user.Verified() && user.Email() == "me@example.com" },
	Results: []string{"order"},
	Sources: []string{"poster"},
})
lvtpb.Register(app, cfg)
```

Then run `go mod tidy`. Your own `Controllers`, `Live` and `Locales` go into the `lvtpb.Config` line, before `analytics.Register`.

The page is `/statistics`. Everybody that `Allow` refuses gets the not-found page. Anybody can sign up with any address, so ask for a verified one: verify yours at `/account`, which needs the mail server. Under `go run` you can also tick `verified` for the user in the dashboard.

Count a result in the Go action that makes something new. For a page `orders` with a form that creates a record:

```go
type ordersController struct {
	lvtpb.Page
	app core.App
}

func (c *ordersController) Create(s lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	s, err := c.Page.Create(s, ctx)
	if err == nil {
		analytics.Add(c.app, nil, "order")
	}
	return s, err
}
```

An address with `?via=poster`, for example in a QR code, shows how often it was opened. Give a page or a result a readable name with a message such as `"analytics:order": "Orders"` in `Config.Locales`. The name of a page there is its address: `"analytics:/tasks"`.

- **What counts:** a person's browser asks for a page and gets it. A person who opens a page twice counts twice, and so does a reload or a step back. A collection's own page counts only once it has a file in `pages/`.
- **What does not:** a click on a tab or a search link that the open page answers over its live connection. Search engines, link previews and other programs that say what they are do not count either, and nor do pages that the browser loads ahead of time. `Config.Skip` leaves out more, such as your own views.
- **Stylesheets:** put them in `layout.tmpl`. A click to a page with a stylesheet link of its own loads that page twice, and counts twice.
- **Many shops or teams in one app:** set `Config.Site`, and each one gets numbers and a page of its own.
- **How long:** 25 months. Change it with `Config.Months`.

Say in your privacy page what you count. PocketBase's own request log is another matter: it keeps the address, the IP and the browser name of each request for 5 days. Change that with `settings.Logs` in `main.go`, as in [Ship it](#ship-it). The numbers are saved once a minute and when the app stops.

## Ship it

```sh
go build
./APP serve --http=0.0.0.0:8090
```

`go build` names the binary after this directory, which `.gitignore` already leaves out. Replace `APP` with that name.

Stop the app with SIGTERM or Ctrl+C. It then gives running actions up to 30 seconds to end, and forms over HTTP 5 seconds more. The last copy of the backup can need 20 seconds. Set the limit of your host higher, for example `kill_timeout = 70` at the top of `fly.toml`.

Copy only the binary. It makes `pb_data/` beside itself and runs the migrations at start.

The binary serves no dashboard. The dashboard signs in to the whole database, so lvtpb serves it only in development mode, which `go run` and `serve --dev` turn on. Anywhere else, `/_/` and the superuser sign-in answer "not found", and the server makes no first superuser. PocketBase also turns development mode on for a binary whose path starts with the system's temp folder, so a server that keeps the binary there starts it with `serve --dev=false`. A server in development mode that listens beyond its own machine logs a warning that names this flag. To serve the dashboard from the binary too, set `Dashboard: true` in `lvtpb.Config`.

The emails of `users` link to the app's own pages, so they work without the dashboard. If you add a second auth collection, PocketBase's default emails for it link to pages under `/_/`, which the binary does not serve. Give that collection's `VerificationTemplate`, `ResetPasswordTemplate` and `ConfirmEmailChangeTemplate` links to pages of your own in its migration.

Collections reach the server as the migrations in `pb_migrations/`. Settings are not in migrations, so set the ones the server needs in `main.go`. The app URL is one: when it starts with `https://`, the sign-in cookie gets the Secure flag. The mail server is `settings.SMTP`, and the rate limits are `settings.RateLimits`.

```go
// main.go, before app.Start(): the server takes its app URL from APP_URL,
// in place of one that the dashboard saved.
// It needs the imports "os" and "ganigeorgiev.com/pocketbase/pocketbase/core".
app.OnServe().BindFunc(func(se *core.ServeEvent) error {
	if appURL := os.Getenv("APP_URL"); appURL != "" {
		settings := se.App.Settings()
		settings.Meta.AppURL = appURL
		if err := se.App.Save(settings); err != nil {
			return err
		}
	}
	return se.Next()
})
```

## Back up the data

`pb_data/` is all that the app knows. The package `backup` backs it up continuously: it copies each change of the database to an S3 storage within seconds, and the uploaded files with it. Add it with `go get github.com/livetemplate/lvt/lvtpb/backup`, and one line in `main.go` before `app.Start()`:

```go
backup.Register(app, backup.Config{})
```

Give the server the storage. Keep the same lines in a safe place too, because a restore needs them when the server is lost. Keep the key of `--encryptionEnv` there as well, if you use one:

```sh
export BACKUP_S3_BUCKET=my-bucket BACKUP_S3_REGION=eu-central-1 BACKUP_S3_ENDPOINT=https://s3.example.com
export BACKUP_S3_ACCESS_KEY=KEY BACKUP_S3_SECRET=SECRET
./APP serve --http=0.0.0.0:8090
```

If the storage needs addresses of the form `https://s3.example.com/my-bucket`, also set `BACKUP_S3_PATH_STYLE=true`. Without these variables, the backup goes to the S3 storage in PocketBase's settings under **Backups**. Without either, there is no backup.

When the server is lost, make a new data folder from the backup on any machine that has the app's binary and the variables:

```sh
./APP backup list                                          # what the storage has
./APP backup restore restored                              # the newest state, into the new folder restored/
./APP backup restore then --at 2027-01-31T14:30:00Z        # or as it was, up to 7 days back
./APP serve --dir=restored
```

Try a restore before you need one. The restored app has the real mail server in its settings, so change that before you try things in it. Its own backup goes to a new place in the storage and never overwrites the one it came from. Once the new server runs, `./APP backup delete ID` deletes the backup of the lost one. Nothing else does.

PocketBase can also make a zip file of `pb_data/` on a schedule, as a second way back: `settings.Backups.Cron` and `settings.Backups.S3`, set in `main.go` as in [Ship it](#ship-it).

If the app keeps its uploaded files in an S3 storage, with `settings.S3`, they are only there, and not in this backup.

`backup.StatusOf(app)` says whether the backup is late, for a health check. Do not run the `litestream` command for the same database.

## Things that are easy to get wrong

- A page called `tasks.tmpl` gets the create, update and delete actions for the `tasks` collection. A page with another name can show `.Live.tasks` but has no built-in actions.
- An `app.Save` in your own Go code skips the collection rules. Use `c.As(ctx)` in an action instead.
- `Expand` takes relation fields only. A back-relation such as `tasks_via_owner` stops the app at start, with an error that says so.
- A view collection updates when a record changes in a collection that its query reads. A view over a virtual table, such as a full-text index, does not update, and the server log says so.
- A live list holds at most 500 rows, even with `PageSize`. Change it with `Config.MaxRows`.
- PocketBase's module path is `ganigeorgiev.com/pocketbase/pocketbase`, not a GitHub path.

The full reference is `go doc -all github.com/livetemplate/lvt/lvtpb`. For one type, name it after a dot: `go doc github.com/livetemplate/lvt/lvtpb.Records`. PocketBase's own docs are at https://pocketbase.io/docs/.
