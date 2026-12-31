package generator

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
	"time"

	"github.com/livetemplate/lvt/internal/config"
	"github.com/livetemplate/lvt/internal/kits"
)

type AuthConfig struct {
	ModuleName          string
	StructName          string // e.g., "User", "Account", "Admin"
	TableName           string // e.g., "users", "accounts", "admin_users"
	EnablePassword      bool
	EnableMagicLink     bool
	EnableEmailConfirm  bool
	EnablePasswordReset bool
	EnableSessionsUI    bool
	EnableCSRF          bool
}

// ModelName is the name that sqlc gives to the struct of one row of the table,
// such as AdminUser for admin_users.
func (c *AuthConfig) ModelName() string { return modelName(c.TableName) }

func GenerateAuth(projectRoot string, authConfig *AuthConfig) error {
	// Apply defaults if not set
	if authConfig.TableName == "" {
		authConfig.TableName = "users"
	}
	if authConfig.StructName == "" {
		authConfig.StructName = "User"
	}
	if !authConfig.EnablePassword {
		authConfig.EnablePasswordReset = false
	}

	// A second run would add the same tables and queries again
	if _, err := os.Stat(filepath.Join(projectRoot, "app", "auth", "auth.go")); err == nil {
		return fmt.Errorf("authentication is already set up (app/auth/auth.go exists)")
	}
	if err := checkLibraries(projectRoot, true); err != nil {
		return err
	}

	// Load project config to get the kit
	projectConfig, err := config.LoadProjectConfig(projectRoot)
	if err != nil {
		return fmt.Errorf("failed to load project config: %w", err)
	}
	kitName := projectConfig.GetKit()
	app := ReadApp(projectRoot) // without the new sign-in, which has no route yet

	// Load kit loader
	kitLoader := kits.DefaultLoader()

	// Note: password and email utilities are imported from github.com/livetemplate/lvt/pkg
	// No need to generate shared/ directory anymore

	// Generate migration
	migrationsDir := filepath.Join(projectRoot, "database", "migrations")
	if err := os.MkdirAll(migrationsDir, 0755); err != nil {
		return fmt.Errorf("failed to create migrations directory: %w", err)
	}

	// Generate unique timestamp for migration
	// Check if file exists and increment timestamp if needed to avoid conflicts
	const maxRetries = 3600 // Safety limit: 1 hour worth of seconds
	timestamp := time.Now()
	var migrationPath string
	for i := 0; i < maxRetries; i++ {
		timestampStr := timestamp.Format("20060102150405")
		migrationFile := fmt.Sprintf("%s_create_auth_tables.sql", timestampStr)
		migrationPath = filepath.Join(migrationsDir, migrationFile)

		// Check if any migration file exists with this timestamp prefix
		matches, err := filepath.Glob(filepath.Join(migrationsDir, timestampStr+"_*.sql"))
		if err != nil {
			return fmt.Errorf("failed to check for existing migrations: %w", err)
		}
		if len(matches) == 0 {
			break
		}

		// Increment by 1 second and try again
		timestamp = timestamp.Add(1 * time.Second)

		// Check if we've exhausted retries (should never happen in practice)
		if i == maxRetries-1 {
			return fmt.Errorf("failed to generate unique migration timestamp after %d attempts", maxRetries)
		}
	}

	templateContent, err := kitLoader.LoadKitTemplate(kitName, "auth/migration.sql.tmpl")
	if err != nil {
		return fmt.Errorf("failed to load migration template: %w", err)
	}

	funcMap := template.FuncMap{
		"singular": sqlcSingular, // the column gives the field that auth.go reads
	}

	tmpl, err := template.New("migration").Funcs(funcMap).Parse(string(templateContent))
	if err != nil {
		return fmt.Errorf("failed to parse migration template: %w", err)
	}

	file, err := os.Create(migrationPath)
	if err != nil {
		return fmt.Errorf("failed to create migration file: %w", err)
	}
	defer file.Close()

	if err := tmpl.Execute(file, authConfig); err != nil {
		return fmt.Errorf("failed to execute migration template: %w", err)
	}

	// Append to queries.sql (or create if doesn't exist)
	queriesPath := filepath.Join(projectRoot, "database", "queries.sql")

	templateContent, err = kitLoader.LoadKitTemplate(kitName, "auth/queries.sql.tmpl")
	if err != nil {
		return fmt.Errorf("failed to load queries template: %w", err)
	}

	tmpl, err = template.New("queries").Funcs(funcMap).Parse(string(templateContent))
	if err != nil {
		return fmt.Errorf("failed to parse queries template: %w", err)
	}

	// Open in append mode (create if doesn't exist)
	file, err = os.OpenFile(queriesPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("failed to open queries.sql: %w", err)
	}

	// Add separator if file already has content
	stat, err := file.Stat()
	if err != nil {
		file.Close()
		return fmt.Errorf("failed to stat queries.sql: %w", err)
	}
	if stat.Size() > 0 {
		if _, err := file.WriteString("\n\n"); err != nil {
			file.Close()
			return fmt.Errorf("failed to write separator: %w", err)
		}
	}

	if err := tmpl.Execute(file, authConfig); err != nil {
		file.Close()
		return fmt.Errorf("failed to execute queries template: %w", err)
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to close queries.sql: %w", err)
	}

	// Append to schema.sql for sqlc (separate from migration)
	schemaPath := filepath.Join(projectRoot, "database", "schema.sql")
	schemaTemplateContent, err := kitLoader.LoadKitTemplate(kitName, "auth/schema.sql.tmpl")
	if err != nil {
		return fmt.Errorf("failed to load schema template: %w", err)
	}

	schemaTmpl, err := template.New("schema").Delims("[[", "]]").Funcs(funcMap).Parse(string(schemaTemplateContent))
	if err != nil {
		return fmt.Errorf("failed to parse schema template: %w", err)
	}

	// Open in append mode (create if doesn't exist)
	schemaFile, err := os.OpenFile(schemaPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("failed to open schema.sql: %w", err)
	}

	// Add separator if file already has content
	schemaStat, err := schemaFile.Stat()
	if err != nil {
		schemaFile.Close()
		return fmt.Errorf("failed to stat schema.sql: %w", err)
	}
	if schemaStat.Size() > 0 {
		if _, err := schemaFile.WriteString("\n"); err != nil {
			schemaFile.Close()
			return fmt.Errorf("failed to write separator: %w", err)
		}
	}

	if err := schemaTmpl.Execute(schemaFile, authConfig); err != nil {
		schemaFile.Close()
		return fmt.Errorf("failed to execute schema template: %w", err)
	}

	if err := schemaFile.Close(); err != nil {
		return fmt.Errorf("failed to close schema.sql: %w", err)
	}

	// Generate auth handler
	authHandlerDir := filepath.Join(projectRoot, "app", "auth")
	if err := os.MkdirAll(authHandlerDir, 0755); err != nil {
		return fmt.Errorf("failed to create auth handler directory: %w", err)
	}

	// Generate handler.go
	templateContent, err = kitLoader.LoadKitTemplate(kitName, "auth/handler.go.tmpl")
	if err != nil {
		return fmt.Errorf("failed to load handler template: %w", err)
	}

	outputPath := filepath.Join(authHandlerDir, "auth.go")
	tmpl, err = template.New("handler").Parse(string(templateContent))
	if err != nil {
		return fmt.Errorf("failed to parse handler template: %w", err)
	}

	file, err = os.Create(outputPath)
	if err != nil {
		return fmt.Errorf("failed to create auth.go: %w", err)
	}

	if err := tmpl.Execute(file, authConfig); err != nil {
		file.Close()
		return fmt.Errorf("failed to execute handler template: %w", err)
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to close auth.go: %w", err)
	}

	// Generate template file
	templateContent, err = kitLoader.LoadKitTemplate(kitName, "auth/template.tmpl.tmpl")
	if err != nil {
		return fmt.Errorf("failed to load template template: %w", err)
	}

	outputPath = filepath.Join(authHandlerDir, "auth.tmpl")
	tmpl, err = template.New("template").Parse(string(templateContent))
	if err != nil {
		return fmt.Errorf("failed to parse template template: %w", err)
	}

	file, err = os.Create(outputPath)
	if err != nil {
		return fmt.Errorf("failed to create auth.tmpl: %w", err)
	}

	if err := tmpl.Execute(file, authConfig); err != nil {
		file.Close()
		return fmt.Errorf("failed to execute template template: %w", err)
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to close auth.tmpl: %w", err)
	}

	// Generate middleware file
	templateContent, err = kitLoader.LoadKitTemplate(kitName, "auth/middleware.go.tmpl")
	if err != nil {
		return fmt.Errorf("failed to load middleware template: %w", err)
	}

	outputPath = filepath.Join(authHandlerDir, "middleware.go")
	tmpl, err = template.New("middleware").Parse(string(templateContent))
	if err != nil {
		return fmt.Errorf("failed to parse middleware template: %w", err)
	}

	file, err = os.Create(outputPath)
	if err != nil {
		return fmt.Errorf("failed to create middleware.go: %w", err)
	}

	if err := tmpl.Execute(file, authConfig); err != nil {
		file.Close()
		return fmt.Errorf("failed to execute middleware template: %w", err)
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to close middleware.go: %w", err)
	}

	// Generate E2E test file
	templateContent, err = kitLoader.LoadKitTemplate(kitName, "auth/e2e_test.go.tmpl")
	if err != nil {
		return fmt.Errorf("failed to load e2e test template: %w", err)
	}

	outputPath = filepath.Join(authHandlerDir, "auth_e2e_test.go")
	tmpl, err = template.New("e2e_test").Parse(string(templateContent))
	if err != nil {
		return fmt.Errorf("failed to parse e2e test template: %w", err)
	}

	file, err = os.Create(outputPath)
	if err != nil {
		return fmt.Errorf("failed to create auth_e2e_test.go: %w", err)
	}

	if err := tmpl.Execute(file, authConfig); err != nil {
		file.Close()
		return fmt.Errorf("failed to execute e2e test template: %w", err)
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("failed to close auth_e2e_test.go: %w", err)
	}

	// Update go.mod dependencies if go.mod exists
	goModPath := filepath.Join(projectRoot, "go.mod")
	if _, err := os.Stat(goModPath); err == nil {
		dependencies := []string{
			"github.com/google/uuid@latest",
			// Auth utilities (password, email), and lvt/testing for the E2E
			// tests. chromedp is deliberately NOT fetched @latest: the
			// generated tests drive it through lvt/testing, so it must stay at
			// the version lvt itself requires, which this get already selects.
			// Newer chromedp releases made chromedp.Action generic, which
			// lvt/testing does not compile against.
			"github.com/livetemplate/lvt@" + LvtVersion(),
		}
		if authConfig.EnablePassword {
			dependencies = append(dependencies, "golang.org/x/crypto@latest")
		}
		if authConfig.EnableCSRF {
			dependencies = append(dependencies, "github.com/gorilla/csrf@latest")
		}

		if len(dependencies) > 0 {
			args := append([]string{"get"}, dependencies...)
			cmd := exec.Command("go", args...)
			cmd.Dir = projectRoot
			if output, err := cmd.CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: could not fetch some dependencies (run 'go mod tidy' in %s to resolve):\n%s\n", projectRoot, output)
			}
		}
	}

	// Add the routes of the sign-in to main.go
	importPath := authConfig.ModuleName + "/app/auth"
	routes := []RouteInfo{
		{Path: "/auth", HandlerCall: "auth.Handler(queries)", ImportPath: importPath},
		{Path: "/auth/logout", HandlerCall: "auth.LogoutHandler(queries)", ImportPath: importPath},
	}
	for _, optional := range []struct {
		enabled bool
		route   RouteInfo
	}{
		{authConfig.EnableMagicLink, RouteInfo{Path: "/auth/magic", HandlerCall: "auth.MagicLinkHandler(queries)", ImportPath: importPath}},
		{authConfig.EnablePasswordReset, RouteInfo{Path: "/auth/reset", HandlerCall: "auth.ResetPasswordHandler(queries)", ImportPath: importPath}},
		{authConfig.EnableEmailConfirm, RouteInfo{Path: "/auth/confirm", HandlerCall: "auth.ConfirmEmailHandler(queries)", ImportPath: importPath}},
		{authConfig.EnablePassword, RouteInfo{Path: "/auth/login", HandlerCall: "auth.PasswordLoginHandler(queries)", ImportPath: importPath}},
	} {
		if optional.enabled {
			routes = append(routes, optional.route)
		}
	}
	if app.unknown == nil {
		app.unknown = app.readNames()
	}
	const link = "   For a link to the login, write in its template:\n     <a href=\"/auth\">Login</a>\n"
	if app.addRoutes(routes...) {
		// Put RequireAuth around the resources that the app has
		if err := app.protectPages(); err != nil {
			fmt.Printf("⚠️  Could not put RequireAuth around the pages of the app: %v\n", err)
		}
		if err := app.updateHome(authConfig); err != nil {
			fmt.Printf("⚠️  lvt does not change the home page: %v.\n%s", err, link)
		}
		// Update existing resource tests to include authentication
		if err := UpdateResourceTestsForAuth(projectRoot, authConfig); err != nil {
			fmt.Printf("⚠️  Could not update resource tests for auth: %v\n", err)
			fmt.Println("   Resource tests may need to be updated manually to authenticate")
		}
	} else {
		if app.unknown == nil {
			fmt.Println("   " + NoGuardNote)
		}
		fmt.Println("   The login does not work before these lines are in main.go.")
		fmt.Println("   The pages that the app has stay as they are. To put RequireAuth around one, write around its handler:")
		fmt.Printf("     auth.New%sController(queries, nil, \"\").RequireAuth(…)\n", authConfig.StructName)
		fmt.Println("   The test of such a page then has to sign in first. lvt did not change it.")
		fmt.Print("   The home page stays as it is too.\n" + link)
	}

	if findMainGo(projectRoot) != "" {
		// Register auth in home page
		if err := RegisterResource(projectRoot, "Auth", "/auth", "auth"); err != nil {
			fmt.Printf("⚠️  Could not register auth in home page: %v\n", err)
		}
	}

	// Last, once every file above is written: go get records only the modules
	// it was named, not every module the generated code imports through them
	// (chromedp via the E2E tests, go-mail via lvt/pkg/email), so the app
	// would not build until a tidy, and `lvt gen auth` never asks for one.
	if _, err := os.Stat(filepath.Join(projectRoot, "go.mod")); err == nil {
		cmd := exec.Command("go", "mod", "tidy")
		cmd.Dir = projectRoot
		if output, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: go mod tidy failed in %s (run it after fixing the error):\n%s\n", projectRoot, output)
		}
	}

	return nil
}

// updateHome shows the login on the home page. The controller in home.go gets the auth
// controller, home.tmpl gets the buttons, and home.Handler() in main.go gets queries. It
// changes all of them, or nothing if one of them does not fit.
func (a *App) updateHome(authConfig *AuthConfig) (err error) {
	homeGo, homeTmpl := filepath.Join(a.root, "app", "home", "home.go"), filepath.Join(a.root, "app", "home", "home.tmpl")
	handler, takesQueries, err := homeWithLogin(homeGo, authConfig)
	if err != nil || handler == "" {
		return err
	}
	tmpl, err := templateWithLogin(homeTmpl)
	if err != nil {
		return err
	}
	var edits []edit
	for _, page := range a.pages { // also a second one in a route
		call := page.call
		switch {
		case !strings.HasSuffix(page.pkg, "/app/home"):
		case takesQueries:
		case call == nil || len(call.Args) > 0:
			return errors.New("main.go does not call home.Handler()")
		case a.homeUser != "":
			return fmt.Errorf("%s uses home.Handler() too", a.homeUser)
		default:
			needs, err := a.needs(call.Pos(), "queries")
			if err != nil {
				return err
			}
			edits = append(edits, append(needs, edit{a.offset(call.Rparen), a.offset(call.Rparen), "queries"})...)
		}
	}

	var u undo
	defer u.onError(&err)
	if err := u.before(a.files[0].path); err != nil {
		return err
	}
	for path, src := range map[string]string{homeGo: handler, homeTmpl: tmpl} {
		if err := u.before(path); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			return err
		}
	}
	return a.write(edits)
}

// homeWithLogin is home.go with the auth controller and a Mount that reads the user. It is
// "" if home.go has a login already. takesQueries reports whether Handler had the parameter.
func homeWithLogin(path string, authConfig *AuthConfig) (home string, takesQueries bool, err error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	home = string(src)
	if strings.Contains(home, "IsLoggedIn") {
		return "", false, nil
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.go"))
	for _, name := range files {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return "", false, err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv != nil && fn.Name.Name == "Mount" && strings.TrimPrefix(typesOf(fn.Recv)[0], "*") == "HomeController" {
				return "", false, errors.New("HomeController has a method Mount")
			}
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		return "", false, err
	}
	imports, missing := &goFile{ast: file}, ""
	for _, pkg := range []string{"app/auth", "database/models"} {
		if name := filepath.Base(pkg); imports.importName(authConfig.ModuleName+"/"+pkg, name) != name {
			missing += fmt.Sprintf("\n\t%q", authConfig.ModuleName+"/"+pkg)
		}
	}
	takesQueries = regexp.MustCompile(`func\s+Handler\(queries \*models\.Queries\)`).MatchString(home)
	if !takesQueries && regexp.MustCompile(`\bqueries\b`).MatchString(home) {
		return "", false, errors.New("home.go has a different meaning for the name queries")
	}

	const fields = "\n\tIsLoggedIn   bool       `json:\"is_logged_in\"`\n\tUserEmail    string     `json:\"user_email\"`"
	for _, change := range []struct{ what, old, new string }{ // $ is the old text
		{"import of livetemplate", `"github\.com/livetemplate/livetemplate"`, "$"},
		{"import block", `import \((?s:.*?)\n\)`, ""},
		{"field LastUpdated", "LastUpdated\\s+string\\s+`json:\"last_updated\"`.*", "$" + fields},
		{"func Handler() http.Handler", `func\s+Handler\s*\((\s*|queries \*models\.Queries)\)\s*http\.Handler\s*\{`, "func Handler(queries *models.Queries) http.Handler {"},
		// The home controller reads the user in Mount: it runs for each page load and each
		// WebSocket connect.
		{"type HomeController struct{}", `type HomeController struct\{\}`, "type HomeController struct {\n\tAuth *auth." + authConfig.StructName + "Controller\n}"},
		{"controller := &HomeController{}", `controller := &HomeController\{\}`, "controller := &HomeController{Auth: auth.New" + authConfig.StructName + `Controller(queries, nil, "")}`},
	} {
		at := regexp.MustCompile(change.old).FindStringIndex(home)
		if at == nil {
			return "", false, fmt.Errorf("home.go has no %s", change.what)
		}
		old := home[at[0]:at[1]]
		if change.new == "" {
			change.new = strings.TrimSuffix(old, "\n)") + missing + "\n)"
		}
		home = home[:at[0]] + strings.Replace(change.new, "$", old, 1) + home[at[1]:]
	}
	home += `
// Mount shows who is logged in
func (c *HomeController) Mount(state HomeState, ctx *livetemplate.Context) (HomeState, error) {
	state.IsLoggedIn, state.UserEmail = false, ""
	if user, err := c.Auth.GetCurrentUser(ctx.ConnectRequest()); err == nil {
		state.IsLoggedIn, state.UserEmail = true, user.Email
	}
	return state, nil
}
`
	if _, err := parser.ParseFile(token.NewFileSet(), path, home, parser.SkipObjectResolution); err != nil {
		return "", false, err
	}
	return home, takesQueries, nil
}

// templateWithLogin is home.tmpl with the buttons for the login and the logout.
func templateWithLogin(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	tmplContent := string(content)
	if strings.Contains(tmplContent, "IsLoggedIn") {
		return tmplContent, nil
	}

	// Find {{define "content"}} and add auth buttons after it
	contentDefine := `{{define "content"}}`
	contentIdx := strings.Index(tmplContent, contentDefine)
	if contentIdx == -1 {
		return "", fmt.Errorf("home.tmpl has no %s", contentDefine)
	}

	authButtons := `
  <!-- Auth buttons -->
  <div class="flex justify-end gap-4 items-center mb-4">
    {{if .IsLoggedIn}}
      <a href="/dashboard" class="px-4 py-2 bg-emerald-600 text-white rounded hover:bg-emerald-700">Dashboard</a>
      <span class="text-gray-600">{{.UserEmail}}</span>
      <a href="/auth/logout" class="px-4 py-2 bg-red-600 text-white rounded hover:bg-red-700">Logout</a>
    {{else}}
      <a href="/dashboard" class="px-4 py-2 bg-gray-500 text-white rounded hover:bg-gray-600">Dashboard</a>
      <a href="/auth" class="px-4 py-2 bg-indigo-600 text-white rounded hover:bg-indigo-700">Login</a>
    {{end}}
  </div>
`

	insertPos := contentIdx + len(contentDefine)
	return tmplContent[:insertPos] + authButtons + tmplContent[insertPos:], nil
}
