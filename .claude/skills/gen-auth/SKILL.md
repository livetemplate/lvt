---
name: lvt-gen-auth
description: Add authentication to an existing LiveTemplate app - generates session management, password auth, magic links, email confirmation, CSRF protection, and E2E tests
keywords: ["lvt", "livetemplate", "lt"]
category: core
version: 1.0.0
---

# lvt-gen-auth

Adds a complete authentication system to an existing LiveTemplate application. Generates password authentication, magic link authentication, session management, email confirmation, password reset, CSRF protection, route protection middleware, and comprehensive E2E tests.

## 🎯 ACTIVATION RULES

### Context Detection

This skill typically runs in **existing LiveTemplate projects** (.lvtrc exists).

**✅ Context Established By:**
1. **Project context** - `.lvtrc` exists (most common scenario)
2. **Agent context** - User is working with `lvt-assistant` agent
3. **Keyword context** - User mentions "lvt", "livetemplate", or "lt"

**Keyword matching** (case-insensitive): `lvt`, `livetemplate`, `lt`

### Trigger Patterns

**With Context:**
✅ "add authentication"
✅ "I need user login"
✅ "generate auth system"

**Without Context (needs keywords):**
✅ "add authentication to my lvt app"
✅ "use livetemplate to add user login"
❌ "add authentication" (no context, no keywords)

---

## User Prompts

This skill should activate when the user requests to add authentication:

**Explicit prompts:**
- "Add authentication to my app"
- "Generate auth for my app"
- "I need user authentication"
- "Add login and registration"
- "Set up auth system"

**Implicit prompts:**
- "Add user accounts"
- "I want users to sign in"
- "Add password login"
- "Set up user sessions"
- "Protect routes with authentication"
- "Add magic link login"

**Examples:**
- "Add authentication with password and magic links"
- "Generate auth system for my blog app"
- "I need user login for my app"
- "Set up authentication with email confirmation"
- "Add auth but skip magic links"

## Context Awareness

Before executing this skill, verify:

1. **In Project Directory:**
   - Check for `.lvtrc` file (confirms it's an lvt project)
   - Check for `go.mod` (confirms it's a Go project)
   - Check for `database/` directory

2. **Dependencies Available:**
   - `lvt` binary is installed and accessible
   - Project was created with `lvt new`
   - Database initialized

3. **Not Already Exists:**
   - Check if `app/auth/` already exists
   - Warn user if auth is already generated (will overwrite)

## ⚠️ CONFIRM BEFORE EXECUTING

**Authentication is a significant change. Show what will be created and ask for confirmation:**

```
I'll add authentication with these features:
- Password auth (email + password login)
- Magic link auth (passwordless email login)
- Email confirmation
- Password reset
- Session management UI
- CSRF protection

This will create:
- app/auth/auth.go (handler)
- app/auth/auth.tmpl (templates)
- app/auth/middleware.go (route protection)
- shared/password/password.go (bcrypt utilities)
- shared/email/email.go (email sender interface)
- database/migrations/..._create_auth_tables.sql

**Proceed?**
- **yes** - add authentication
- **change X** - modify features
- **advanced** - explore options (disable features, custom names)
- **no** - cancel
```

**If user says "advanced"**, show:
```
⚙️ **Advanced Auth Options**

| Feature | Default | Can Disable |
|---------|---------|-------------|
| Password auth | enabled | --no-password |
| Magic link auth | enabled | --no-magic-link |
| Email confirmation | enabled | --no-email-confirm |
| Password reset | enabled | --no-password-reset |
| Sessions UI | enabled | --no-sessions-ui |
| CSRF protection | enabled | --no-csrf |

**Custom names:**
- Struct name: User (default)
- Table name: users (default)

What would you like to change?
```

Then WAIT for user response before running commands.

---

## Checklist

**Confirmation Phase:**
- [ ] **Step 1:** Verify we're in an lvt project directory
  - Check for `.lvtrc` file
  - Check for `go.mod` file
  - Check for `database/` directory
  - If missing, inform user they need to create an app first (use lvt:new-app skill)

- [ ] **Step 2:** Check for existing auth
  - Check if `app/auth/` already exists
  - If exists, warn user it will be overwritten

- [ ] **Step 3:** Present what will be created
  - Show features that will be added
  - Show files that will be created
  - Ask for confirmation before proceeding

**Execution Phase (after approval):**
- [ ] **Step 4:** Validate prerequisites
  - Verify `lvt` command is available
  - Check current directory is project root
  - Verify database directory exists

- [ ] **Step 5:** Build and run the `lvt gen auth` command
  - Format: `lvt gen auth [StructName] [table_name] [flags...]`
  - Default (all features): `lvt gen auth`
  - With flags: `lvt gen auth User users --no-magic-link --no-email-confirm`
  - Available flags:
    - `--no-password` - Skip password authentication
    - `--no-magic-link` - Skip magic link authentication
    - `--no-email-confirm` - Skip email confirmation
    - `--no-password-reset` - Skip password reset
    - `--no-sessions-ui` - Skip sessions management UI
    - `--no-csrf` - Skip CSRF protection

- [ ] **Step 6:** Verify auth generation succeeded
  - Check for success message from lvt
  - Verify files created:
    - `app/auth/auth.go` (handler with all auth flows)
    - `app/auth/auth.tmpl` (LiveTemplate UI)
    - `app/auth/middleware.go` (route protection middleware)
    - `app/auth/auth_e2e_test.go` (E2E tests)
    - `shared/password/password.go` (bcrypt utilities)
    - `shared/email/email.go` (email sender interface)
  - Verify files updated:
    - `database/migrations/<timestamp>_create_auth_tables.sql`
    - `database/queries.sql` (auth queries appended)

- [ ] **Step 7:** Run database migration
  - Execute: `lvt migration up`
  - Verify migration succeeded
  - Handle errors if migration fails

- [ ] **Step 8:** Generate sqlc models
  - Navigate to `database/` directory
  - Run: `go run github.com/sqlc-dev/sqlc/cmd/sqlc generate`
  - Verify models generated successfully (User, Session types)
  - Return to project root

- [ ] **Step 9:** Run `go mod tidy`
  - Ensure all dependencies are up to date
  - Verify no errors

- [ ] **Step 10:** Verify app builds successfully
  - For multi/single kits: `go build ./cmd/<app>`
  - For simple kit: `go build`
  - If build fails, diagnose and fix issues

- [ ] **Step 11:** Show the user which routes have `RequireAuth`
  - Read what `lvt gen auth` printed. It names the routes with `RequireAuth` and the ones without it, or prints the lines that you must add to main.go
  - Name each page, each API and each route of the developer without `RequireAuth`
  - Show how to put `RequireAuth` around a page (see Routes and RequireAuth)

- [ ] **Step 12:** Guide user on configuring email sender
  - Explain that email interface needs implementation
  - Show example for console email (development)
  - Show example for SMTP email (production)
  - Point to shared/email/email.go for interface

- [ ] **Step 13:** Provide user with success summary
  - List files created
  - List files updated
  - Show next steps (configure email, run tests)
  - Explain how to put `RequireAuth` around a route

## Authentication Features

### Password Authentication

**What it generates:**
- Registration with email + password
- Login with email + password
- Password hashing with bcrypt (cost 12)
- Password validation (min 8 chars)
- Logout

**Database:**
- `users` table with email, password_hash columns
- Unique index on email

**Routes:**
- POST /auth/register - User registration
- POST /auth/login - User login
- POST /auth/logout - User logout

### Magic Link Authentication

**What it generates:**
- Passwordless login via email
- Secure token generation (32 bytes, crypto/rand)
- Token expiration (15 minutes default)
- One-time use tokens

**Database:**
- `magic_link_tokens` table
- Tokens expire after use or timeout

**Routes:**
- POST /auth/magic-link/request - Request magic link
- GET /auth/magic-link/verify - Verify and login

### Email Confirmation

**What it generates:**
- Email verification tokens
- Confirmation email sending
- User status tracking (verified/unverified)
- Resend confirmation option

**Database:**
- `email_verification_tokens` table
- `users.email_verified` boolean column

**Routes:**
- POST /auth/confirm/send - Send confirmation email
- GET /auth/confirm/verify - Verify email

### Password Reset

**What it generates:**
- Password reset token generation
- Reset email sending
- Secure token validation
- Password update after reset

**Database:**
- `password_reset_tokens` table
- Tokens expire after 1 hour

**Routes:**
- POST /auth/password/reset/request - Request password reset
- POST /auth/password/reset/verify - Verify token and reset password

### Session Management

**What it generates:**
- Secure session tokens (32 bytes)
- Session storage in database
- Session expiration (30 days default)
- Active session tracking
- Session revocation

**Database:**
- `sessions` table with user_id, token, expires_at
- Index on token for fast lookup

**Middleware:**
- RequireAuth(next http.Handler) - Sends a visitor without a login to /auth
- Session validation on each request
- Auto-cleanup of expired sessions

### CSRF Protection

**What it generates:**
- CSRF token generation per session
- Token validation middleware
- Form helper for templates
- Automatic token rotation

**How it works:**
- Token stored in session
- Must be included in forms
- Validated on state-changing requests

### Sessions UI (Optional)

**What it generates:**
- View active sessions
- Revoke individual sessions
- Revoke all sessions except current
- Session details (IP, user agent, last active)

**Routes:**
- GET /auth/sessions - List all sessions
- POST /auth/sessions/revoke - Revoke session

## Routes and RequireAuth

`lvt gen auth` adds the routes of the login to main.go, for example `/auth` and `/auth/logout`. It also puts `RequireAuth` around the routes of all resources and of their files in `/uploads/`. It asks nothing, and prints which lines have `RequireAuth`. A handler outside `app/`, such as a webhook, does not get it. Your own routes and middleware can still answer for a part of these addresses. lvt names a route of yours there if it finds one without `RequireAuth`, but it can miss one.

lvt does this only if it knows all routes of the app: one mux, one server, and each route a line of its own in `main()` with a constant path. In a different app, for example with chi or a route in a loop, it changes nothing in main.go and on the home page. It names the first place that it does not know and prints the lines to add. Then do this:

1. Add the printed lines to main.go. The login does not work before that.
2. Put `RequireAuth` around each page that needs a login, as in the example below. lvt does not do it.
3. Tell the user which lines have no `RequireAuth`. lvt puts no sign-in around them, and does not list them.

A resource that you add later with `lvt gen resource` gets `RequireAuth` too:

```go
http.Handle("/posts", auth.NewUserController(queries, nil, "").RequireAuth(posts.Handler(queries)))
```

For a page without a sign-in, remove `RequireAuth`. A resource with `--edit-mode page` has two lines, so change both:

```go
http.Handle("/posts", posts.Handler(queries))
```

A page from `lvt gen view` has no `RequireAuth`. To add it, write the line that the command prints:

```go
http.Handle("/dashboard", auth.NewUserController(queries, nil, "").RequireAuth(dashboard.Handler()))
```

The endpoints from `lvt gen api` have no sign-in. Do not use `RequireAuth` for them, because it answers with the login page. Ask the user how the callers identify themselves.

If the auth struct has a different name, the function has it too: `lvt gen auth Admin admin_users` gives `auth.NewAdminController`.

## Email Configuration

**Development (Console Sender):**

```go
import "myapp/shared/email"

emailSender := &email.ConsoleEmailSender{} // Prints to console
```

**Production (SMTP):**

```go
import "myapp/shared/email"

emailSender := email.NewSMTPSender(email.SMTPConfig{
    Host:     "smtp.gmail.com",
    Port:     587,
    Username: "your-email@gmail.com",
    Password: "your-app-password",
    From:     "noreply@yourapp.com",
})
```

**Custom Implementation:**

Implement the `email.Sender` interface:

```go
type Sender interface {
    Send(to, subject, body string) error
}
```

## LiveTemplate v0.5.1+ HTTP APIs

The generated authentication code uses LiveTemplate v0.5.1+ ActionContext HTTP methods for cookie and redirect operations. These APIs make it easy to handle authentication flows directly from your `Change()` handler.

### Available HTTP Methods

**Setting Cookies:**
```go
func (s *AuthState) handleLogin(ctx *livetemplate.ActionContext) error {
    // ... authenticate user ...

    // Set session cookie
    err := ctx.SetCookie(&http.Cookie{
        Name:     "session_token",
        Value:    token,
        Path:     "/",
        MaxAge:   30 * 24 * 60 * 60, // 30 days
        HttpOnly: true,
        Secure:   true, // Use true in production
        SameSite: http.SameSiteStrictMode,
    })
    if err != nil {
        return fmt.Errorf("failed to set cookie: %w", err)
    }

    return nil
}
```

**Reading Cookies:**
```go
func (s *AuthState) checkSession(ctx *livetemplate.ActionContext) error {
    cookie, err := ctx.GetCookie("session_token")
    if err != nil {
        // Cookie not found or error
        return err
    }

    // Verify token
    // ...
}
```

**Deleting Cookies:**
```go
func (s *AuthState) handleLogout(ctx *livetemplate.ActionContext) error {
    // Delete session cookie
    ctx.DeleteCookie("session_token")

    return ctx.Redirect("/", http.StatusSeeOther)
}
```

**Redirecting:**
```go
func (s *AuthState) handleLogin(ctx *livetemplate.ActionContext) error {
    // ... authenticate and set cookie ...

    // Redirect to dashboard
    return ctx.Redirect("/dashboard", http.StatusSeeOther)
}
```

**Headers:**
```go
// Set response header
ctx.SetHeader("X-Custom-Header", "value")

// Read request header
userAgent := ctx.GetHeader("User-Agent")
```

**Checking HTTP Context:**
```go
// Check if we're in an HTTP request context (vs WebSocket)
if ctx.IsHTTP() {
    // Can safely use SetCookie, Redirect, etc.
}
```

### Security Best Practices

**Cookie Security:**
- Always set `HttpOnly: true` to prevent JavaScript access
- Set `Secure: true` in production (requires HTTPS)
- Use `SameSite: http.SameSiteStrictMode` to prevent CSRF
- Set appropriate `MaxAge` for session duration

**Redirect Validation:**
- ActionContext validates redirects automatically
- Only relative paths starting with `/` are allowed
- Prevents open redirect vulnerabilities

**Error Handling:**
- `ctx.SetCookie()` returns `ErrNoHTTPContext` if called from WebSocket
- `ctx.Redirect()` returns `ErrInvalidRedirectCode` for invalid status codes
- `ctx.Redirect()` returns `ErrInvalidRedirectURL` for non-relative URLs

## Common Issues and Fixes

### Issue 1: "failed to load project config"

**Why it's wrong:** Not in an lvt project directory

**Fix:**
```bash
# Check if you're in the right directory
ls .lvtrc  # Should exist

# If missing, create a new app first
lvt new myapp
cd myapp
lvt gen auth
```

### Issue 2: "at least one authentication method must be enabled"

**Why it's wrong:** Used both --no-password and --no-magic-link

**Fix:**
```bash
# ❌ Wrong - disables both auth methods
lvt gen auth --no-password --no-magic-link

# ✅ Correct - keep at least one method
lvt gen auth --no-magic-link  # Password only
lvt gen auth --no-password    # Magic link only
lvt gen auth                  # Both (recommended)
```

### Issue 3: Build fails with "User undefined"

**Why it's wrong:** Forgot to run `sqlc generate` after migration

**Fix:**
```bash
# Run migration first
lvt migration up

# Generate sqlc models
cd database
go run github.com/sqlc-dev/sqlc/cmd/sqlc generate
cd ../..

# Run go mod tidy
go mod tidy

# Build should work now
go build ./cmd/myapp
```

### Issue 4: Auth routes return 404

**Why it's wrong:** main.go has no auth routes. lvt adds them only if it knows all routes of the app (see Routes and RequireAuth)

**Fix:** Write the lines that `lvt gen auth` printed, or the main one:
```go
http.Handle("/auth", auth.Handler(queries))
```

### Issue 5: "email sender not configured"

**Why it's wrong:** Passed `nil` for email sender when using email features

**Fix:**
```go
// ❌ Wrong - nil email sender with magic links enabled
authHandler := auth.New(queries, nil)

// ✅ Correct - provide email sender
emailSender := &email.ConsoleEmailSender{} // Development
authHandler := auth.New(queries, emailSender)
```

### Issue 6: CSRF token validation fails

**Why it's wrong:** Missing CSRF token in forms or using GET for state changes

**Fix:**
```html
<!-- In your templates, include CSRF token -->
<form method="POST" action="/auth/login">
    <input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
    <!-- other fields -->
</form>
```

```go
// In your handler, pass CSRF token to template
data := struct {
    CSRFToken string
}{
    CSRFToken: session.CSRFToken,
}
```

### Issue 7: Sessions expire too quickly/slowly

**Why it's wrong:** Using default expiration (30 days)

**Fix:**
```go
// Modify session expiration in app/auth/auth.go
// Change the constant:
const SessionDuration = 7 * 24 * time.Hour // 7 days instead of 30
```

## Running E2E Tests

**Prerequisites:**
- Docker installed and running (for headless Chrome)
- Auth system generated
- Migrations applied

**Run tests:**
```bash
# Run all auth E2E tests
go test ./app/auth -run TestAuthE2E -v

# Run specific test
go test ./app/auth -run TestAuthE2E/Registration -v
go test ./app/auth -run TestAuthE2E/Login -v
go test ./app/auth -run TestAuthE2E/MagicLink -v
```

**What the tests verify:**
- ✓ User registration flow
- ✓ Login with correct credentials
- ✓ Login rejection with wrong credentials
- ✓ Magic link request and verification
- ✓ Email confirmation flow
- ✓ Password reset flow
- ✓ Session management (active sessions, revocation)
- ✓ Route protection (middleware)
- ✓ CSRF protection

## Success Response

After successful auth generation, provide:

```
✅ Authentication system generated successfully!

📁 Generated files:
  - app/auth/auth.go
  - app/auth/auth.tmpl
  - app/auth/middleware.go
  - app/auth/auth_e2e_test.go
  - shared/password/password.go
  - shared/email/email.go
  - database/migrations/<timestamp>_create_auth_tables.sql

📝 Files updated:
  - database/queries.sql

🔒 RequireAuth is around the resources in main.go. A resource that you add later gets it too.
(If lvt printed lines for main.go, write this in place of the line above:)
⚠️ You must add these lines to main.go. The login does not work before that, and lvt puts no sign-in around a line without RequireAuth.

🚀 Next steps:
  1. Run migrations:
     lvt migration up

  2. Generate sqlc code:
     cd database && go run github.com/sqlc-dev/sqlc/cmd/sqlc generate && cd ../..

  3. Configure email sender (see shared/email/email.go)

  4. Run E2E tests:
     go test ./app/auth -run TestAuthE2E -v

💡 Tip: Check app/auth/auth.go for complete usage examples!
```

## Common User Scenarios

**Scenario 1: Full authentication with all features**
- User: "Add authentication to my app"
- Command: `lvt gen auth`
- Features: Password, magic links, email confirm, password reset, sessions UI, CSRF
- Next: Configure email sender

**Scenario 2: Simple password-only auth**
- User: "Add password login, skip magic links and email"
- Command: `lvt gen auth --no-magic-link --no-email-confirm --no-password-reset`
- Features: Password auth only, sessions, CSRF
- Next: Run the migration, no email needed

**Scenario 3: Passwordless (magic link only)**
- User: "I want magic link authentication only"
- Command: `lvt gen auth --no-password`
- Features: Magic links, email confirm, sessions, CSRF
- Next: Configure email sender

**Scenario 4: Custom struct/table names**
- User: "Add auth for admins instead of users"
- Command: `lvt gen auth Admin admin_users`
- Features: All features but with AdminController and admin_users table
- Next: Use Admin instead of User in code

**Scenario 5: Auth for multi-tenant app**
- User: "Add auth for accounts table"
- Command: `lvt gen auth Account accounts`
- Features: All features with Account struct
- Next: Potentially add tenant isolation logic

## Validation Criteria

Auth generation is successful if:
1. ✅ All files created without errors
2. ✅ Migration file created with correct tables
3. ✅ Queries appended to queries.sql
4. ✅ `lvt migration up` succeeds
5. ✅ `sqlc generate` succeeds
6. ✅ `go build` succeeds
7. ✅ No compilation errors
8. ✅ E2E tests can be run (docker required)

## Advanced Customization

After generation, users can customize:

**1. Session duration:**
```go
// In app/auth/auth.go
const SessionDuration = 7 * 24 * time.Hour // Change from 30 days
```

**2. Password requirements:**
```go
// In shared/password/password.go
const MinPasswordLength = 12 // Change from 8
```

**3. Token expiration:**
```go
// In app/auth/auth.go
const MagicLinkExpiration = 5 * time.Minute // Change from 15
const ResetTokenExpiration = 30 * time.Minute // Change from 1 hour
```

**4. Add custom user fields:**
```sql
-- In migration file before running lvt migration up
ALTER TABLE users ADD COLUMN display_name TEXT;
ALTER TABLE users ADD COLUMN avatar_url TEXT;
```

**5. Add OAuth providers:**
- Extend auth handler with OAuth endpoints
- Add OAuth provider tables
- Implement OAuth flow in auth.go

**6. Add 2FA/MFA:**
- Generate TOTP secrets
- Add verification step after login
- Store backup codes

**7. Add role-based access control (RBAC):**
- Add roles table
- Add user_roles junction table
- Create role-checking middleware
- Extend RequireAuth to check roles

## Notes

- lvt adds the auth routes to main.go, or prints them (see Routes and RequireAuth)
- Email sender must be configured for magic links, email confirm, and password reset
- CSRF protection is enabled by default - include token in all forms
- Sessions are stored in database (not cookies) for security
- Bcrypt cost is 12 by default (good balance of security and performance)
- E2E tests require Docker for headless Chrome
- Generated code includes extensive comments and examples
- Middleware can be applied to individual routes or route groups
- Sessions auto-expire after inactivity
- One user can have multiple active sessions (different devices)
