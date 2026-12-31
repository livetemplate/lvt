# LiveTemplate CLI Generator (`lvt`)

A Phoenix-inspired code generator for LiveTemplate applications with CRUD functionality and interactive TUI wizards.

📚 **Framework documentation:** **<https://livetemplate.fly.dev>** — guides, recipes, patterns catalog. The `/cli` section covers `lvt` specifically.

## Installation

```bash
go install github.com/livetemplate/lvt@latest
```

Or download pre-built binaries from the [releases page](https://github.com/livetemplate/lvt/releases).

Or build from source:

```bash
git clone https://github.com/livetemplate/lvt
cd lvt
go build -o lvt .
```

## Related Projects

- **[LiveTemplate Core](https://github.com/livetemplate/livetemplate)** - Go library for server-side rendering
- **[Client Library](https://github.com/livetemplate/client)** - TypeScript client for browsers
- **[Examples](https://github.com/livetemplate/examples)** - Example applications

## Version Synchronization

LVT follows the LiveTemplate core library's major.minor version:
- Core: `v0.1.5` → LVT: `v0.1.x` (any patch version)
- Core: `v0.2.0` → LVT: `v0.2.0` (must match major.minor)

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for development guidelines.

All pull requests require passing CI checks including tests, linting, and code formatting.

## Support

- **Issues**: [GitHub Issues](https://github.com/livetemplate/lvt/issues)
- **Discussions**: [GitHub Discussions](https://github.com/livetemplate/lvt/discussions)

## AI-Assisted Development

`lvt` provides AI assistance through multiple approaches, supporting all major AI assistants:

### Quick Start

```bash
# List available AI agents
lvt install-agent --list

# Install agent for your AI assistant
lvt install-agent --llm <type>    # claude, copilot, cursor, aider, generic

```

### Supported AI Assistants

| AI Assistant | Installation | Best For |
|--------------|-------------|----------|
| **Claude Code** | `lvt install-agent --llm claude` | Full workflows with 20+ skills |
| **GitHub Copilot** | `lvt install-agent --llm copilot` | In-editor suggestions |
| **Cursor** | `lvt install-agent --llm cursor` | Rule-based development |
| **Aider** | `lvt install-agent --llm aider` | CLI-driven development |
| **Generic/Other** | `lvt install-agent --llm generic` | Custom LLMs via CLI |

### Claude Code (Recommended)

Full-featured agent with skills and workflows:

```bash
# Install
lvt install-agent --llm claude

# Upgrade
lvt install-agent --upgrade

# Start Claude Code
claude
```

**Features:**
- 20+ skills for lvt commands
- Project management agent
- Guided workflows
- Best practices enforcement

**Try asking:**
- "Add a posts resource with title and content"
- "Generate authentication system"
- "Create a quickstart blog app"

### GitHub Copilot

Instructions-based integration:

```bash
# Install
lvt install-agent --llm copilot

# Open in VS Code - Copilot automatically understands LiveTemplate
```

### Cursor

Rule-based development patterns:

```bash
# Install
lvt install-agent --llm cursor

# Open project in Cursor - rules apply to *.go files automatically
```

### Aider

CLI configuration:

```bash
# Install
lvt install-agent --llm aider

# Start Aider - configuration loads automatically
aider
```

### Upgrading Agents

```bash
# Upgrade any agent type
lvt install-agent --llm <type> --upgrade
```

This preserves your custom settings while updating the agent files.

### Complete Setup Guide

For detailed setup instructions for each AI assistant, see:

- **[docs/AGENT_SETUP.md](docs/AGENT_SETUP.md)** - Complete setup guide for all AI assistants
- **[docs/WORKFLOWS.md](docs/WORKFLOWS.md)** - Common development workflows
- **[docs/AGENT_USAGE_GUIDE.md](docs/AGENT_USAGE_GUIDE.md)** - Claude Code usage examples

## Quick Start

You can use `lvt` in two modes: **Interactive** (TUI wizards) or **Direct** (CLI arguments).

**Important:** Create apps **outside** of existing Go module directories. If you create an app inside another Go module (e.g., for testing), you'll need to use `GOWORK=off` when running commands:
```bash
GOWORK=off go run cmd/myapp/main.go
```

### Interactive Mode (Recommended for New Users)

```bash
# Launch interactive app creator
lvt new

# Launch interactive resource builder
lvt gen

# Launch interactive view creator
lvt gen view
```

### Direct Mode

### 1. Create a New App

```bash
lvt new myapp
cd myapp
```

This generates:
- Complete Go project structure
- Database layer with sqlc integration
- go.mod with Go 1.24+ tools directive
- README with next steps

### 2. Generate a CRUD Resource

```bash
# With explicit types
lvt gen users name:string email:string age:int

# With inferred types (NEW!)
lvt gen products name price quantity enabled created_at
# → Infers: name:string price:float quantity:int enabled:bool created_at:time
```

This generates:
- `app/users/users.go` - Full CRUD handler
- `app/users/users.tmpl` - Tailwind CSS UI
- `app/users/users_ws_test.go` - WebSocket tests
- `app/users/users_test.go` - Chromedp E2E tests
- Database schema and queries (appended)

### 3. Run Migrations

```bash
lvt migration up  # Runs pending migrations and auto-generates database code
```

This automatically:
- Applies pending database migrations
- Runs `sqlc generate` to create Go database code
- Updates your query interfaces

### 4. Wire Up Routes

Add to `cmd/myapp/main.go`:

```go
import "myapp/app/users"

// In main():
http.Handle("/users", users.Handler(queries))
```

### 5. Run the App

```bash
go run cmd/myapp/main.go
```

Open http://localhost:8080/users

## Tutorial: Building a Blog System

Let's build a complete blog system with posts, comments, and categories to demonstrate lvt's capabilities.

### Step 1: Create the Blog App

```bash
lvt new myblog
cd myblog
```

This creates your project structure with database setup, main.go, and configuration. Dependencies are automatically installed via `go get ./...`.

### Step 2: Generate Resources

```bash
lvt gen posts title content:string published:bool
lvt gen categories name description
lvt gen comments post_id:references:posts author text
```

This generates for each resource:
- ✅ `app/{resource}/{resource}.go` - CRUD handler with LiveTemplate integration
- ✅ `app/{resource}/{resource}.tmpl` - Component-based template with Tailwind CSS
- ✅ `app/{resource}/{resource}_test.go` - E2E tests with chromedp
- ✅ Database migration file with unique timestamps
- ✅ SQL queries appended to `database/queries.sql`

For the `comments` resource with `post_id:references:posts`:
- ✅ Creates `post_id` field as TEXT (matching posts.id type)
- ✅ Adds foreign key constraint: `FOREIGN KEY (post_id) REFERENCES posts(id) ON DELETE CASCADE`
- ✅ Creates index on `post_id` for query performance
- ✅ No manual migration needed!

### Step 3: Run Migrations

```bash
lvt migration up
```

This command:
- ✅ Runs all pending database migrations
- ✅ Automatically generates Go database code with sqlc
- ✅ Creates type-safe query interfaces

You'll see output like:
```
Running pending migrations...
OK   20240315120000_create_posts.sql
OK   20240315120001_create_categories.sql
OK   20240315120002_create_comments.sql
Generating database code with sqlc...
✅ Database code generated successfully!
✅ Migrations complete!
```

### Step 4: Resolve Dependencies

```bash
go mod tidy
```

This resolves all internal package imports created by the generated code. Required before running the app.

### Step 5: Wire Up Routes

The routes are auto-injected, but verify in `cmd/myblog/main.go`:

```go
import (
    "myblog/app/posts"
    "myblog/app/categories"
    "myblog/app/comments"
)

func main() {
    // ... database setup ...

    // Routes (auto-injected)
    http.Handle("/posts", posts.Handler(queries))
    http.Handle("/categories", categories.Handler(queries))
    http.Handle("/comments", comments.Handler(queries))

    // Start server
    http.ListenAndServe(":8080", nil)
}
```

### Step 6: Run the Blog

```bash
go run cmd/myblog/main.go
```

Visit:
- http://localhost:8080/posts - Create and manage blog posts
- http://localhost:8080/categories - Organize posts by category
- http://localhost:8080/comments - View all comments

**Note:** Visiting http://localhost:8080/ will show a 404 since no root handler exists. You can add a homepage next.

### Step 7: Add a Custom View for the Homepage (Optional)

```bash
lvt gen view home
go mod tidy
go run cmd/myblog/main.go
```

This creates a view-only handler (no database operations). Edit `app/home/home.tmpl` to create your landing page, then visit http://localhost:8080/home.

### Step 8: Test the Application

```bash
# Run all tests (E2E + WebSocket)
go test ./...

# Run specific resource tests
go test ./app/posts -v
```

### Customization Ideas

**1. Generate resources (CSS framework determined by kit):**
```bash
# Resources use the CSS framework from your chosen kit
# Multi and single kits use Tailwind CSS
# Simple kit uses no CSS framework (semantic HTML)

lvt gen tags name

# To use a different CSS framework, create your app with a different kit
lvt new myapp --kit simple  # Uses no CSS (semantic HTML)
cd myapp
lvt gen authors name bio    # Will use semantic HTML
```

**2. Use Type Inference:**
```bash
# Field types are inferred from names
lvt gen articles title content published_at author email price

# Infers: title=string, content=string, published_at=time,
#         author=string, email=string, price=float
```

**3. Create Custom Templates:**
```bash
# Copy templates to customize
lvt template copy all

# Edit templates in .lvt/templates/
# Your customizations apply to all new resources
```

**4. Define Relationships with `references`:**
```bash
# Basic reference (ON DELETE CASCADE - default)
lvt gen comments post_id:references:posts author text

# Custom ON DELETE behavior
lvt gen audit_logs user_id:references:users:set_null action:string
  # Makes user_id nullable, sets NULL when user deleted

# Multiple references
lvt gen likes user_id:references:users post_id:references:posts

# Restrict deletion (prevent deleting parent if children exist)
lvt gen invoices customer_id:references:customers:restrict amount:float
```

**5. Add More Features:**
```bash
# Tags for posts
lvt gen tags name color:string

# Post-tag relationship (many-to-many with references)
lvt gen post_tags post_id:references:posts tag_id:references:tags

# User accounts
lvt gen users username email password_hash:string

# Post reactions with proper relationships
lvt gen reactions post_id:references:posts user_id:references:users type:string
```

### Project Structure

After completing the tutorial, your project looks like:

```
myblog/
├── cmd/myblog/main.go
├── internal/
│   ├── app/
│   │   ├── posts/
│   │   │   ├── posts.go
│   │   │   ├── posts.tmpl
│   │   │   ├── posts_test.go
│   │   │   └── posts_ws_test.go
│   │   ├── categories/
│   │   ├── comments/
│   │   └── home/
│   └── database/
│       ├── db.go
│       ├── migrations/
│       │   ├── 20240315120000_create_posts.sql
│       │   ├── 20240315120001_create_categories.sql
│       │   └── ...
│       ├── queries.sql
│       └── models/          # Generated by sqlc
│           ├── db.go
│           ├── models.go
│           └── queries.sql.go
└── go.mod
```

### Next Steps

1. **Add Authentication** - Integrate session management
2. **Rich Text Editor** - Add markdown or WYSIWYG editor to post content
3. **Image Uploads** - Add image upload functionality
4. **Search** - Implement full-text search across posts
5. **RSS Feed** - Generate RSS feed from posts
6. **Admin Dashboard** - Create `lvt gen view admin`
7. **API Endpoints** - Add JSON API alongside HTML views

### Tips

- **Start simple** - Begin with core resources, add features incrementally
- **Use migrations** - Always use `lvt migration create` for schema changes
- **Test continuously** - Run `go test ./...` after each change
- **Customize templates** - Copy and modify templates to match your design
- **Component mode** - Use `--mode single` for SPA-style applications

## Commands

### `lvt new <app-name>`

Creates a new LiveTemplate application with:

```
myapp/
├── cmd/myapp/main.go           # Application entry point
├── go.mod                      # With //go:tool directive
├── internal/
│   ├── app/                    # Handlers and templates
│   ├── database/
│   │   ├── db.go              # Connection & migrations
│   │   ├── schema.sql         # Database schema
│   │   ├── queries.sql        # SQL queries (sqlc)
│   │   ├── sqlc.yaml          # sqlc configuration
│   │   └── models/            # Generated code
│   └── shared/                # Shared utilities
├── web/assets/                # Static assets
└── README.md
```

### `lvt gen <resource> <field:type>...`

Generates a full CRUD resource with database integration.

**Example:**
```bash
lvt gen posts title:string content:string published:bool views:int
```

**Generated Files:**
- Handler with State struct, Change() method, Init() method
- Bulma CSS template with:
  - Create form with validation
  - List view with search, sort, pagination
  - Delete functionality
  - Real-time WebSocket updates
- WebSocket unit tests
- Chromedp E2E tests
- Database schema and queries

**Features:**
- ✅ CRUD operations (Create, Read, Update, Delete)
- ✅ Search across string fields
- ✅ Sorting by fields
- ✅ Pagination
- ✅ Real-time updates via WebSocket
- ✅ Form validation
- ✅ Statistics/counts
- ✅ Bulma CSS styling
- ✅ Comprehensive tests
- ✅ **Auto-injected routes** - Automatically adds route and import to `main.go`

### `lvt gen view <name>`

Generates a view-only handler without database integration (like the counter example).

**Example:**
```bash
lvt gen view dashboard
```

**Generates:**
- `app/dashboard/dashboard.go` - View handler with state management
- `app/dashboard/dashboard.tmpl` - Bulma CSS template
- `app/dashboard/dashboard_ws_test.go` - WebSocket tests
- `app/dashboard/dashboard_test.go` - Chromedp E2E tests

**Features:**
- ✅ State management
- ✅ Real-time updates via WebSocket
- ✅ Bulma CSS styling
- ✅ Comprehensive tests
- ✅ No database dependencies
- ✅ **Auto-injected routes** - Automatically adds route and import to `main.go`

### `lvt gen auth`

Generates a complete authentication system similar to Phoenix's `mix phx.gen.auth`.

**Example:**
```bash
# Generate with default settings (password + magic-link auth)
lvt gen auth

# Generate with only password authentication
lvt gen auth --no-magic-link

# Generate with only magic-link authentication
lvt gen auth --no-password

# Disable email confirmation
lvt gen auth --no-email-confirm

# Disable CSRF protection
lvt gen auth --no-csrf
```

**Flags:**
- `--no-password` - Disable password authentication
- `--no-magic-link` - Disable magic-link authentication
- `--no-email-confirm` - Disable email confirmation flow
- `--no-password-reset` - Disable password reset functionality
- `--no-sessions-ui` - Disable session management UI
- `--no-csrf` - Disable CSRF protection middleware

**Note:** At least one authentication method (password or magic-link) must be enabled.

**Generates:**
- `shared/password/password.go` - Password hashing utilities (bcrypt)
- `shared/email/email.go` - Email sender interface with console logger
- `database/migrations/YYYYMMDDHHMMSS_create_auth_tables.sql` - Auth tables migration
- Auth queries appended to `database/queries.sql`

**Features:**
- ✅ Password authentication with bcrypt hashing
- ✅ Magic-link email authentication
- ✅ Email confirmation flow
- ✅ Password reset functionality
- ✅ Session management
- ✅ CSRF protection with gorilla/csrf
- ✅ Auto-updates `go.mod` dependencies
- ✅ EmailSender interface (console logger + SMTP/Mailgun examples)
- ✅ Case-insensitive email matching
- ✅ Configurable features via flags

**Database Tables:**
- `users` - User accounts with email and optional hashed password
- `user_tokens` - Tokens for magic links, email confirmation, password reset

**Next Steps After Generation:**
```bash
# 1. Run migrations
lvt migration up

# 2. Generate sqlc code
sqlc generate
```

lvt adds the routes of the login to `main.go`, if it [knows the routes of the app](#when-lvt-changes-maingo). It puts `RequireAuth` around the routes of all resources and of their files in `/uploads/`. Then it prints which lines of `main.go` have `RequireAuth`. The home page, a page from `lvt gen view` and an API do not get it. A handler of your own outside `app/` does not get it either, for example a payment webhook in `internal/webhook`. For such a page, lvt prints the line with `RequireAuth`. For a resource that you add later, see [Pages in an App with a Sign-in](#pages-in-an-app-with-a-sign-in).

The home page gets buttons for the login and the logout. If you changed `app/home/home.go` or the calls of `home.Handler()` too much for this, lvt leaves them as they are and prints a link to the login.

## Router Auto-Update

When you generate a resource or view, `lvt` automatically:

1. **Adds the import** to your `cmd/*/main.go`:
   ```go
   import (
       "yourapp/app/users"  // ← Auto-added
   )
   ```

2. **Injects the route** after the TODO comment, or after the last route if you removed the comment:
   ```go
   // TODO: Add routes here
   http.Handle("/users", users.Handler(queries))  // ← Auto-added
   ```

3. **Never writes over a page** - A second run with the same name stops, because `app/<name>` exists. Only `lvt gen view home` takes the place of the first home page

This eliminates the manual step of wiring up routes, making the development workflow smoother. Each new route goes to the top, right after the TODO marker.

lvt changes `main.go` only while it knows all routes of your app. If not, it changes nothing there and prints the lines for you to add. See [When lvt Changes main.go](#when-lvt-changes-maingo).

## When lvt Changes main.go

lvt adds routes as long as the routes of the app stand in `main.go` the way lvt writes them:

- **One mux and one server.** The mux is `http.DefaultServeMux` or one `http.NewServeMux()` in a variable of `main()`. You can put your own middleware around it.
- **Each route is a line of its own in `main()`.** Its path is a constant text, and it is not in a loop, a condition or a different function.
- **Only `main()` uses the mux.** You do not give it to a function or a package. `api.RegisterRoutes` is the exception.
- **No other package has routes.** A router such as chi or gorilla/mux, a second mux, or an import of `net/http/pprof` with the default mux is too much. `pprof` adds its own pages to that mux.
- **The sign-in is `app/auth`, and lvt can read all code of the app.** You can add checks to `RequireAuth` after its first lines.
- **`main()` is in `main.go`.** In an app with a sign-in, it has no variable with the name `http` or `auth`, because the lines with `RequireAuth` need these names.

You can change everything else: add routes for your own handlers, middleware, background jobs, functions and other packages.

In a different app, the commands still write all other files. They change nothing in `main.go` and on the home page. They print the lines to add, and the first place that lvt does not know:

```
⚠️  lvt added no route for /posts: it does not know all routes of this app, because cmd/myapp/main.go:85 is a second server.
   Import "myapp/app/posts" and write in main.go:
     http.Handle("/posts", auth.NewUserController(queries, nil, "").RequireAuth(posts.Handler(queries)))
```

lvt puts no sign-in around a line without `RequireAuth`. After `lvt gen auth`, the login works when its lines are in `main.go`, and your existing pages stay as they are.

## Pages in an App with a Sign-in

In an app with `lvt gen auth`, each route of a resource that you add has `RequireAuth` around its handler. It sends a visitor without a login to `/auth`:

```go
http.Handle("/posts", auth.NewUserController(queries, nil, "").RequireAuth(posts.Handler(queries)))
```

For a page without a sign-in, remove `RequireAuth`. `lvt gen resource` prints this line too:

```go
http.Handle("/posts", posts.Handler(queries))
```

A resource with `--edit-mode page` has two lines, for `/posts` and for `/posts/`. Change both.

| Command | `RequireAuth` in `main.go` |
|---------|----------------------------|
| `lvt gen resource` | around each route of the resource |
| `lvt gen resource` with a file or image | in the lines that lvt prints, also in the one for `/uploads/` |
| `lvt gen resource --parent posts` | no new route: the resource is on the page of the parent |
| `lvt gen view` | none. lvt prints the line with it |
| `lvt gen api` | none. Add your own check, because `RequireAuth` answers with the login page |

This is for an app whose routes lvt knows. For all others, see [When lvt Changes main.go](#when-lvt-changes-maingo).

Your own routes and middleware can still answer for a part of these addresses. For example, `GET /posts/export.csv` answers in place of `/posts/`. lvt names such a route if it finds one without `RequireAuth`:

```
⚠️  Your route GET /posts/export.csv (main.go:41) has no RequireAuth.
```

The list can miss a route, for example one in a different module. lvt also does not know what your own middleware does. So check these yourself.

## Restart of an App

A new app lets its running actions end when it gets SIGTERM or SIGINT, for example at a deploy. It first closes the pages, then its HTTP server, and then the database. Each open page gets the close code 1001 and connects again.

A running action has 30 seconds (10 in the kit `simple`). A form over HTTP can start until all pages are closed, so the HTTP server has 5 seconds more. Background jobs then get 30 seconds. The files of `lvt gen stack` tell Fly.io, Docker and Kubernetes to wait 70 seconds. On a different host, set its limit to 70 seconds too.

`main.go` does this with `livetemplate.Shutdown`, which closes all pages of the app. It also finds a page behind your own middleware, and a page that you add later.

An app from an older lvt needs [a new end of `main`](#the-end-of-main) for this.

## Apps from an Older lvt

An app keeps the code that lvt wrote for it. This section says how to update an app from lvt v0.18.1 or older. `lvt gen auth` needs this update, and stops in an older app before it writes a file. `lvt gen resource` stops too in an older app that has only views, because Go would load the newest lvt. Without the update, the app and the other commands work as before.

An app with PocketBase needs only the new version of lvtpb. An app from the kit `simple` needs only the libraries and [the end of `main`](#the-end-of-main).

### The Libraries

```bash
go get github.com/livetemplate/livetemplate@latest github.com/livetemplate/lvt@latest github.com/livetemplate/lvt/components@latest
go mod tidy
```

LiveTemplate has no `ParseFiles` and no `Clone` any more, so the app does not build before you make the next changes.

### The Handlers of the Pages

In each resource, `app/posts/posts.go` for example, replace these lines:

```go
	))
	if _, err := baseTmpl.ParseFiles("app/posts/posts.tmpl"); err != nil {
		log.Fatalf("Failed to parse template: %v", err)
	}
```

The template becomes an option of `livetemplate.New`:

```go
		livetemplate.WithParseFiles("app/posts/posts.tmpl"),
	))
```

A resource that already has `WithParseFiles` does not have the old lines.

Some resources and all views also have `baseTmpl.Clone()`. There, replace the lines from `return http.HandlerFunc(` to the end of the function `Handler`:

```go
	return baseTmpl.Handle(controller, livetemplate.AsState(initialState))
}
```

Then remove `"log"` from the imports of these files, because they do not use it any more.

In the template of each resource with `--parent`, `$` is now the page of the parent. Run this command for each of them, here for `comments`:

```bash
perl -pi -e 's/(\{\{define "\w+:list"\}\})/$1\n{{\$section := .}}/; s/\$\.Editing/\$section.Editing/g' app/comments/comments.tmpl
```

### The Sign-in

This is for an app with `app/auth`. The messages of the login page are now flash messages of LiveTemplate. Change them in the handler and in the template:

```bash
perl -pi -e 's/state\.FlashError = (.*)/ctx.SetFlash("error", $1)/; s/state\.FlashSuccess = (.*)/ctx.SetFlash("success", $1)/' app/auth/auth.go
perl -pi -e 's/\.FlashError/.lvt.Flash "error"/g; s/\.FlashSuccess/.lvt.Flash "success"/g' app/auth/auth.tmpl
```

Then replace the functions `Mount` and `Handler` in `app/auth/auth.go`:

```go
// Mount turns the message code of a redirect, such as /auth?error=login_failed, into a
// flash message and goes on to the clean URL.
func (c *UserController) Mount(state UserState, ctx *livetemplate.Context) (UserState, error) {
	errCode, successCode := ctx.GetString("error"), ctx.GetString("success")
	if !ctx.IsInitialMount() || (errCode == "" && successCode == "") {
		return state, nil
	}
	if msg, ok := errorMessages[errCode]; ok {
		ctx.SetFlash("error", msg)
	}
	if msg, ok := successMessages[successCode]; ok {
		ctx.SetFlash("success", msg)
	}
	return state, ctx.Redirect("/auth", http.StatusSeeOther)
}
```

```go
// Handler creates an http.Handler for the auth LiveTemplate view.
func Handler(queries *models.Queries, authRL func(http.Handler) http.Handler) http.Handler {
	tmpl := livetemplate.Must(livetemplate.New("auth",
		livetemplate.WithParseFiles("app/auth/auth.tmpl"),
		livetemplate.WithDevMode(false),
	))
	return withMiddleware(tmpl.Handle(newController(queries), livetemplate.AsState(NewUserState())), authRL)
}
```

If you used `lvt gen auth Admin`, write `Admin` in place of `User`. Remove `github.com/livetemplate/lvt/pkg/flash` from the imports.

lvt does not change the routes of an app that already has a sign-in. Look at `main.go`: put `RequireAuth` in the line of each route that needs a login.

### The File `.gitignore`

The last line is for the program that `go build` writes into the first folder. Write `/` before its name:

```
/myapp
```

Then look with `git status` if git has the folder `cmd/myapp`.

### The End of `main`

There, a restart cuts the open pages and the actions that run. To let them end, import `github.com/livetemplate/livetemplate` in `main.go`. Replace the lines from `ctx, cancel :=` up to `srv.Shutdown(ctx)` and its `os.Exit(1)` with these lines. In the kit `simple`, use 15 and 10 seconds:

```go
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	pagesCtx, pagesCancel := context.WithTimeout(ctx, 30*time.Second)
	defer pagesCancel()

	if err := livetemplate.Shutdown(pagesCtx); err != nil {
		slog.Error("Actions still ran at the end of the time", "error", err)
	}
	if err := srv.Shutdown(ctx); err != nil {
		slog.Error("Server forced to shutdown", "error", err)
		return
	}
```

It has `return` in place of `os.Exit(1)`, because `os.Exit` does not close the database.

Then give the host more time than the app needs:

| Host | File | Line |
|------|------|------|
| Fly.io | `fly.toml`, above the first `[...]` | `kill_timeout = 70` |
| Docker Compose | `docker-compose.yml`, in the service `app` | `stop_grace_period: 70s` |
| Kubernetes | `deployment.yaml`, beside `containers` | `terminationGracePeriodSeconds: 70` |

In the `Makefile` for Docker, add `docker stop -t 70 $(APP_NAME)` before each `docker rm -f`, because `rm -f` gives the app no time.

## Type Mappings

| CLI Type | Go Type      | SQL Type   |
|----------|--------------|------------|
| string   | string       | TEXT       |
| int      | int64        | INTEGER    |
| bool     | bool         | BOOLEAN    |
| float    | float64      | REAL       |
| time     | time.Time    | DATETIME   |

**Aliases:**
- `str`, `text` → `string`
- `integer` → `int`
- `boolean` → `bool`
- `float64`, `decimal` → `float`
- `datetime`, `timestamp` → `time`

## Smart Type Inference (🆕 Phase 1)

The CLI includes an intelligent type inference system that automatically suggests types based on field names:

### How It Works

When using the type inference system, you can omit explicit types and let the system infer them:

```go
// In ui.InferType("email") → returns "string"
// In ui.InferType("age") → returns "int"
// In ui.InferType("price") → returns "float"
// In ui.InferType("enabled") → returns "bool"
// In ui.InferType("created_at") → returns "time"
```

### Inference Rules

**String fields** (default for unknown):
- Exact: `name`, `title`, `description`, `email`, `username`, `url`, `slug`, `address`, etc.
- Contains: `*email*`, `*url*`

**Integer fields:**
- Exact: `age`, `count`, `quantity`, `views`, `likes`, `score`, `rank`, `year`
- Suffix: `*_count`, `*_number`, `*_index`

**Float fields:**
- Exact: `price`, `amount`, `rating`, `latitude`, `longitude`
- Suffix/Contains: `*_price`, `*_amount`, `*_rate`, `*price*`, `*amount*`

**Boolean fields:**
- Exact: `enabled`, `active`, `published`, `verified`, `approved`, `deleted`
- Prefix: `is_*`, `has_*`, `can_*`

**Time fields:**
- Exact: `created_at`, `updated_at`, `deleted_at`, `published_at`
- Suffix: `*_at`, `*_date`, `*_time`

### Usage

The inference system is available via the `ui` package:

```go
import "github.com/livetemplate/lvt/internal/ui"

// Infer type from field name
fieldType := ui.InferType("email")  // → "string"

// Parse field input (with or without type)
name, typ := ui.ParseFieldInput("email")      // → "email", "string" (inferred)
name, typ := ui.ParseFieldInput("age:float")  // → "age", "float" (explicit override)
```

### Future Enhancement

In upcoming phases, this will power:
- Interactive field builders that suggest types as you type
- Direct mode support: `lvt gen users name email age` (without explicit types)
- Smart defaults that reduce typing

## Project Layout

The generated app follows idiomatic Go conventions:

- **`cmd/`** - Application entry points
- **`app/`** - Handlers and templates (co-located!)
- **`database/`** - Database layer with sqlc
- **`shared/`** - Shared utilities
- **`web/assets/`** - Static assets

**Key Design Decision:** Templates live next to their handlers for easy discovery.

## Generated Handler Structure

```go
package users

type State struct {
    Queries        *models.Queries
    Users          []User
    SearchQuery    string
    SortBy         string
    CurrentPage    int
    PageSize       int
    TotalPages     int
    // ...
}

// Action methods - automatically dispatched based on action name
func (s *State) Add(ctx *livetemplate.ActionContext) error {
    // Create user
    return nil
}

func (s *State) Update(ctx *livetemplate.ActionContext) error {
    // Update user
    return nil
}

func (s *State) Delete(ctx *livetemplate.ActionContext) error {
    // Delete user
    return nil
}

func (s *State) Search(ctx *livetemplate.ActionContext) error {
    // Search users
    return nil
}

func (s *State) Init() error {
    // Load initial data
    return nil
}

func Handler(queries *models.Queries) http.Handler {
    tmpl := livetemplate.New("users")
    state := &State{Queries: queries, PageSize: 10}
    return tmpl.Handle(state)
}
```

## Testing

The project includes comprehensive testing infrastructure at multiple levels.

### Make Targets (Recommended)

Use these convenient make targets for different testing workflows:

```bash
make test-fast     # Unit tests only (~30s)
make test-commit   # Before committing (~3-4min)
make test-all      # Full suite (~5-6min)
make test-clean    # Clean Docker resources
```

See [Testing Guide](docs/testing.md) for detailed documentation on test optimization and architecture.

### Quick Start

```bash
# Run all tests (fast mode - skips deployment tests)
go test ./... -short

# Run all tests (including slower e2e tests)
go test ./...

# Run specific package tests
go test ./internal/generator -v

# Run tests with coverage
go test ./... -cover
```

### Test Types

#### 1. Unit Tests
Fast tests for individual packages and functions:

```bash
# Internal packages
go test ./internal/config ./internal/generator ./internal/parser -v

# Commands package
go test ./commands -v
```

**Duration**: <5 seconds

#### 2. WebSocket Tests (`*_ws_test.go`)

Fast unit tests for WebSocket protocol and state changes in generated resources:

```bash
go test ./app/users -run WebSocket
```

**Features**:
- Test server startup with dynamic ports
- WebSocket connection testing
- CRUD action testing
- Server log capture for debugging

**Duration**: 2-5 seconds per resource

#### 3. E2E Browser Tests (`*_test.go`)

Full browser testing with real user interactions for generated resources:

```bash
go test ./app/users -run E2E
```

**Features**:
- Docker Chrome container
- Real browser interactions (clicks, typing, forms)
- Visual verification
- Screenshot capture
- Console log access

**Duration**: 20-60 seconds per resource

#### 4. Deployment Tests (Advanced)

Comprehensive deployment testing infrastructure for testing real deployments:

```bash
# Mock deployment tests (fast, no credentials needed)
go test ./e2e -run TestDeploymentInfrastructure_Mock -v

# Docker deployment tests (requires Docker)
RUN_DOCKER_DEPLOYMENT_TESTS=true go test ./e2e -run TestDockerDeployment -v

# Fly.io deployment tests (requires credentials)
export FLY_API_TOKEN="your_token"
RUN_FLY_DEPLOYMENT_TESTS=true go test ./e2e -run TestRealFlyDeployment -v
```

**Features**:
- Mock, Docker, and Fly.io deployment testing
- Automatic cleanup and resource management
- Smoke tests (HTTP, health, WebSocket, templates)
- Credential-based access control

**Duration**: 2 minutes (mock) to 15 minutes (real deployments)

### Test Environment Variables

| Variable | Purpose | Default |
|----------|---------|---------|
| `RUN_DOCKER_DEPLOYMENT_TESTS` | Enable Docker deployment tests | `false` |
| `RUN_FLY_DEPLOYMENT_TESTS` | Enable Fly.io deployment tests | `false` |
| `FLY_API_TOKEN` | Fly.io API token for real deployments | - |

### Continuous Integration

Tests run automatically on every pull request via GitHub Actions:

- ✅ Code formatting validation
- ✅ Unit tests (all internal packages)
- ✅ Commands tests
- ✅ E2E tests (short mode)
- ✅ Mock deployment tests

**On-demand/scheduled deployment testing** available via manual workflow dispatch or weekly schedule.

For detailed CI/CD documentation, see:
- [CI Deployment Testing Guide](e2e/CI_DEPLOYMENT_TESTING.md)
- [Deployment Testing Documentation](e2e/DEPLOYMENT_TESTING.md)

### Skip Slow Tests

Use `-short` flag to skip slow tests (deployment tests, long-running e2e tests):

```bash
go test -short ./...
```

### Test Documentation

For comprehensive testing documentation, see:
- **[Deployment Testing](e2e/DEPLOYMENT_TESTING.md)** - Complete deployment testing guide
- **[CI/CD Testing](e2e/CI_DEPLOYMENT_TESTING.md)** - CI/CD workflows and setup
- **[Deployment Plan](e2e/DEPLOYMENT_TESTING_PLAN_UPDATE.md)** - Implementation progress and status

## Go 1.24+ Tools Support

Generated `go.mod` includes:

```go
//go:tool github.com/sqlc-dev/sqlc/cmd/sqlc
```

Run migrations (automatically runs sqlc):
```bash
lvt migration up
```

## CSS Framework

All generated templates use [Bulma CSS](https://bulma.io/) by default:

```html
<link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/bulma@1.0.4/css/bulma.min.css">
```

Components used:
- `.section`, `.container` - Layout
- `.box` - Content containers
- `.table` - Data tables
- `.button`, `.input`, `.select` - Form controls
- `.pagination` - Pagination controls

## Development Workflow

1. **Create app:** `lvt new myapp`
2. **Generate resources:** `lvt gen users name:string email:string`
3. **Run migrations:** `lvt migration up` (auto-generates DB code)
4. **Wire routes** in `main.go`
5. **Run tests:** `go test ./...`
6. **Run app:** `go run cmd/myapp/main.go`

## Examples

### Blog App

```bash
lvt new myblog
cd myblog

# Generate posts resource
lvt gen posts title:string content:string published:bool

# Generate comments resource
lvt gen comments post_id:string author:string text:string

# Run migrations (auto-generates DB code)
lvt migration up

# Run
go run cmd/myblog/main.go
```

### E-commerce

```bash
lvt new mystore
cd mystore

lvt gen products name:string price:float stock:int
lvt gen customers name:string email:string
lvt gen orders customer_id:string total:float

lvt migration up  # Runs migrations and generates DB code
go run cmd/mystore/main.go
```

## Architecture

### Template System

The generator uses custom delimiters (`[[`, `]]`) to avoid conflicts with Go template syntax:

- **Generator templates:** `[[.ResourceName]]` - Replaced during generation
- **Output templates:** `{{.Title}}` - Used at runtime by LiveTemplate

### Embedded Templates

All templates are embedded using `embed.FS` for easy distribution.

### Code Generation Strategy

1. Parse field definitions (`name:type`)
2. Map types to Go and SQL types
3. Render templates with resource data
4. Generate handler, template, tests
5. Append to database files

## Testing the Generator

### Run All Tests

```bash
go test ./cmd/lvt -v
```

### Test Layers

1. **Parser Tests** (`cmd/lvt/internal/parser/fields_test.go`)
   - Field parsing and validation
   - Type mapping correctness
   - 13 comprehensive tests

2. **Golden File Tests** (`cmd/lvt/golden_test.go`)
   - Regression testing for generated code
   - Validates handler and template output
   - Update with: `UPDATE_GOLDEN=1 go test ./cmd/lvt -run Golden`

3. **Integration Tests** (`cmd/lvt/integration_test.go`)
   - Go syntax validation
   - File structure validation
   - Generation pipeline testing

4. **Smoke Test** (`scripts/test_cli_smoke.sh`)
   - End-to-end CLI workflow
   - App creation and resource generation
   - File structure verification

## Roadmap

- [x] ~~`lvt gen view` - View-only handlers~~ ✅ Complete
- [x] ~~Router auto-update~~ ✅ Complete
- [x] ~~Bubbletea interactive UI~~ ✅ Complete (Phase 1-3)
  - [x] Dependencies & infrastructure
  - [x] Smart type inference system (50+ patterns)
  - [x] UI styling framework (Lipgloss)
  - [x] Interactive app creation wizard
  - [x] Interactive resource builder
  - [x] Interactive view builder
  - [x] Mode detection (auto-switch based on args)
  - [x] Type inference in direct mode
  - [x] ~~Enhanced validation & help system (Phase 4)~~ ✅ Complete
    - [x] Real-time Go identifier validation
    - [x] SQL reserved word warnings (25+ keywords)
    - [x] Help overlay with `?` key in all wizards
    - [x] Color-coded feedback (✓✗⚠)
    - [x] All 3 wizards enhanced
- [x] ~~Migration commands~~ ✅ Complete
  - [x] Goose integration with minimal wrapper (~410 lines)
  - [x] Auto-generate migrations from `lvt gen resource`
  - [x] Commands: `up`, `down`, `status`, `create <name>`
  - [x] Timestamped migration files with Up/Down sections
  - [x] Schema versioning and rollback support
- [x] ~~Custom template support~~ ✅ Complete
  - [x] Cascading template lookup (project → user → embedded)
  - [x] `lvt template copy` command for easy customization
  - [x] Project templates in `.lvt/templates/` (version-controlled)
  - [x] User-wide templates in `~/.config/lvt/templates/`
  - [x] Selective override (only customize what you need)
  - [x] Zero breaking changes (~250 lines total)
- [x] ~~Multiple CSS frameworks~~ ✅ Complete
  - [x] Tailwind CSS v4 (default)
  - [x] Bulma 1.0.4
  - [x] Pico CSS v2
  - [x] None (pure HTML)
  - [x] CSS framework determined by kit (multi/single use Tailwind, simple uses Pico)
  - [x] 57 CSS helper functions for framework abstraction
  - [x] Conditional template rendering (single source of truth)
  - [x] Semantic HTML support for Pico CSS (<main>, <article>)
  - [x] Zero breaking changes (~550 lines total)
- [x] ~~`lvt gen auth` - Authentication system~~ ✅ Phase 1 Complete
  - [x] Password authentication (bcrypt)
  - [x] Magic-link email authentication
  - [x] Email confirmation flow
  - [x] Password reset functionality
  - [x] Session management tables
  - [x] CSRF protection (gorilla/csrf)
  - [x] Auto-dependency updates (go.mod)
  - [x] EmailSender interface with examples
  - [x] Configurable via flags
  - [ ] Auth handlers (Phase 2)
  - [ ] Custom authenticator (Phase 3)
  - [ ] Middleware templates (Phase 4)
- [ ] GraphQL support

## Contributing

See the main [LiveTemplate CLAUDE.md](../../CLAUDE.md) for development guidelines.

## License

Same as LiveTemplate project.
