package generator

import (
	"fmt"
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

	// Load project config to get the kit
	projectConfig, err := config.LoadProjectConfig(projectRoot)
	if err != nil {
		return fmt.Errorf("failed to load project config: %w", err)
	}
	kitName := projectConfig.GetKit()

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

	// Inject auth routes into main.go
	mainGoPath := findMainGo(projectRoot)
	if mainGoPath != "" {
		// Main auth route (LiveTemplate handler)
		routes := []RouteInfo{
			{
				Path:        "/auth",
				PackageName: "auth",
				HandlerCall: "auth.Handler(queries)",
				ImportPath:  authConfig.ModuleName + "/app/auth",
			},
			{
				Path:        "/auth/logout",
				PackageName: "auth",
				HandlerCall: "auth.LogoutHandler(queries)",
				ImportPath:  authConfig.ModuleName + "/app/auth",
			},
		}

		// Add magic link route if enabled
		if authConfig.EnableMagicLink {
			routes = append(routes, RouteInfo{
				Path:        "/auth/magic",
				PackageName: "auth",
				HandlerCall: "auth.MagicLinkHandler(queries)",
				ImportPath:  authConfig.ModuleName + "/app/auth",
			})
		}

		// Add password reset route if enabled
		if authConfig.EnablePasswordReset {
			routes = append(routes, RouteInfo{
				Path:        "/auth/reset",
				PackageName: "auth",
				HandlerCall: "auth.ResetPasswordHandler(queries)",
				ImportPath:  authConfig.ModuleName + "/app/auth",
			})
		}

		// Add email confirmation route if enabled
		if authConfig.EnableEmailConfirm {
			routes = append(routes, RouteInfo{
				Path:        "/auth/confirm",
				PackageName: "auth",
				HandlerCall: "auth.ConfirmEmailHandler(queries)",
				ImportPath:  authConfig.ModuleName + "/app/auth",
			})
		}

		// Add password login route if password auth is enabled
		// This enables HTTP form-based login (needed for tests)
		if authConfig.EnablePassword {
			routes = append(routes, RouteInfo{
				Path:        "/auth/login",
				PackageName: "auth",
				HandlerCall: "auth.PasswordLoginHandler(queries)",
				ImportPath:  authConfig.ModuleName + "/app/auth",
			})
		}

		for _, route := range routes {
			if err := InjectRoute(mainGoPath, route); err != nil {
				// Log warning but don't fail - user can add route manually
				fmt.Printf("⚠️  Could not auto-inject route %s: %v\n", route.Path, err)
				fmt.Printf("   Please add manually: %s\n", route.HandlerCall)
			}
		}

		// Wrap existing resource routes with RequireAuth middleware
		if err := WrapExistingRoutesWithAuth(mainGoPath, authConfig.StructName); err != nil {
			fmt.Printf("⚠️  Could not wrap existing routes with auth: %v\n", err)
			fmt.Println("   You may need to manually wrap protected routes with authController.RequireAuth()")
		}

		// Update existing resource tests to include authentication
		if err := UpdateResourceTestsForAuth(projectRoot, authConfig); err != nil {
			fmt.Printf("⚠️  Could not update resource tests for auth: %v\n", err)
			fmt.Println("   Resource tests may need to be updated manually to authenticate")
		}

		// Register auth in home page
		if err := RegisterResource(projectRoot, "Auth", "/auth", "auth"); err != nil {
			fmt.Printf("⚠️  Could not register auth in home page: %v\n", err)
		}

		// Update home page to show login/logout buttons
		if err := updateHomeForAuth(projectRoot, authConfig); err != nil {
			fmt.Printf("⚠️  Could not update home page for auth: %v\n", err)
			fmt.Println("   You may need to manually add login/logout buttons to your home page")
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

// updateHomeForAuth modifies the home page handler and template to show login/logout buttons.
//
// Expected home.go structure:
//
//	package home
//
//	import (
//	    "net/http"
//	    "github.com/livetemplate/livetemplate"
//	)
//
//	type HomeController struct{}  // <- Gets the auth controller, and a Mount that reads the user
//
//	type HomeState struct {
//	    Title       string `json:"title"`
//	    LastUpdated string `json:"last_updated"`  // <- Fields are added after this
//	}
//
//	func Handler() http.Handler {  // <- Signature is updated to accept queries
//	    controller := &HomeController{}  // <- Filled with the auth controller
//	    ...
//	}
//
// Expected home.tmpl structure:
//
//	{{define "content"}}  <- Auth buttons are inserted after this line
//	    ... existing content ...
//	{{end}}
//
// Expected main.go structure:
//
//	mux.Handle("/", home.Handler())  <- Updated to home.Handler(queries)
//
// This function is idempotent - it checks for existing auth integration before making changes.
func updateHomeForAuth(projectRoot string, authConfig *AuthConfig) error {
	// Validate ModuleName to prevent malformed imports
	if authConfig.ModuleName == "" {
		return fmt.Errorf("ModuleName is required for home page auth integration")
	}

	// Update home.go to accept queries and check auth state
	if err := updateHomeHandler(projectRoot, authConfig); err != nil {
		return fmt.Errorf("failed to update home handler: %w", err)
	}

	// Update home.tmpl to show login/logout buttons
	if err := updateHomeTemplate(projectRoot, authConfig); err != nil {
		return fmt.Errorf("failed to update home template: %w", err)
	}

	// Update main.go to pass queries to home.Handler
	if err := updateMainGoHomeHandler(projectRoot); err != nil {
		return fmt.Errorf("failed to update main.go home handler: %w", err)
	}

	return nil
}

// updateMainGoHomeHandler updates the home.Handler() call in main.go to pass queries
func updateMainGoHomeHandler(projectRoot string) error {
	mainGoPath := findMainGo(projectRoot)
	if mainGoPath == "" {
		return fmt.Errorf("could not find main.go")
	}

	content, err := os.ReadFile(mainGoPath)
	if err != nil {
		return fmt.Errorf("failed to read main.go: %w", err)
	}

	mainContent := string(content)

	// Check if already updated
	if strings.Contains(mainContent, "home.Handler(queries)") {
		return nil // Already updated
	}

	// Update home.Handler() to home.Handler(queries)
	mainContent = strings.Replace(mainContent, "home.Handler()", "home.Handler(queries)", 1)

	if err := os.WriteFile(mainGoPath, []byte(mainContent), 0644); err != nil {
		return fmt.Errorf("failed to write main.go: %w", err)
	}

	return nil
}

// updateHomeHandler modifies home.go to check auth state and pass it to the template
func updateHomeHandler(projectRoot string, authConfig *AuthConfig) error {
	homeGoPath := filepath.Join(projectRoot, "app", "home", "home.go")

	content, err := os.ReadFile(homeGoPath)
	if err != nil {
		return fmt.Errorf("failed to read home.go: %w", err)
	}

	homeContent := string(content)

	// Check if already updated
	if strings.Contains(homeContent, "IsLoggedIn") {
		return nil // Already updated
	}

	// Add auth and models imports if not present
	authImport := fmt.Sprintf("\t\"%s/app/auth\"", authConfig.ModuleName)
	modelsImport := fmt.Sprintf("\t\"%s/database/models\"", authConfig.ModuleName)

	var missingImports []string
	if !strings.Contains(homeContent, authImport) {
		missingImports = append(missingImports, authImport)
	}
	if !strings.Contains(homeContent, modelsImport) {
		missingImports = append(missingImports, modelsImport)
	}

	if len(missingImports) > 0 {
		// Find the import block start, then find its closing parenthesis
		importStart := strings.Index(homeContent, "import (")
		if importStart == -1 {
			return fmt.Errorf("could not find import block start")
		}
		importEndRel := strings.Index(homeContent[importStart:], "\n)")
		if importEndRel == -1 {
			return fmt.Errorf("could not find import block end")
		}
		insertPos := importStart + importEndRel
		toInsert := "\n" + strings.Join(missingImports, "\n")
		homeContent = homeContent[:insertPos] + toInsert + homeContent[insertPos:]
	}

	// Add IsLoggedIn and UserEmail fields to HomeState
	stateFields := `	IsLoggedIn   bool       ` + "`json:\"is_logged_in\"`" + `
	UserEmail    string     ` + "`json:\"user_email\"`"

	// Find the LastUpdated field and add after it (whitespace-tolerant)
	lastUpdatedRe := regexp.MustCompile(`LastUpdated\s+string\s+` + "`" + `json:"last_updated"` + "`")
	if loc := lastUpdatedRe.FindStringIndex(homeContent); loc != nil {
		// Find the end of that line
		lineEnd := strings.Index(homeContent[loc[1]:], "\n")
		if lineEnd != -1 {
			insertPos := loc[1] + lineEnd
			homeContent = homeContent[:insertPos] + "\n" + stateFields + homeContent[insertPos:]
		} else {
			// Field is at end of file, append after it
			homeContent = homeContent + "\n" + stateFields
		}
	}

	// Update Handler function signature to accept queries (whitespace-tolerant)
	handlerSigRe := regexp.MustCompile(`func\s+Handler\s*\(\s*\)\s*http\.Handler\s*\{`)
	homeContent = handlerSigRe.ReplaceAllString(homeContent, "func Handler(queries *models.Queries) http.Handler {")

	// Give the home controller the auth controller, and read the user in
	// Mount: it runs for each page load and each WebSocket connect.
	for old, updated := range map[string]string{
		"type HomeController struct{}":    "type HomeController struct {\n\tAuth *auth." + authConfig.StructName + "Controller\n}",
		"controller := &HomeController{}": "controller := &HomeController{Auth: auth.New" + authConfig.StructName + `Controller(queries, nil, "")}`,
	} {
		if !strings.Contains(homeContent, old) {
			return fmt.Errorf("could not find %q in home.go", old)
		}
		homeContent = strings.Replace(homeContent, old, updated, 1)
	}
	homeContent += `
// Mount shows who is logged in
func (c *HomeController) Mount(state HomeState, ctx *livetemplate.Context) (HomeState, error) {
	state.IsLoggedIn, state.UserEmail = false, ""
	if user, err := c.Auth.GetCurrentUser(ctx.ConnectRequest()); err == nil {
		state.IsLoggedIn, state.UserEmail = true, user.Email
	}
	return state, nil
}
`

	if err := os.WriteFile(homeGoPath, []byte(homeContent), 0644); err != nil {
		return fmt.Errorf("failed to write home.go: %w", err)
	}

	return nil
}

// updateHomeTemplate modifies home.tmpl to show login/logout buttons
func updateHomeTemplate(projectRoot string, authConfig *AuthConfig) error {
	homeTmplPath := filepath.Join(projectRoot, "app", "home", "home.tmpl")

	content, err := os.ReadFile(homeTmplPath)
	if err != nil {
		return fmt.Errorf("failed to read home.tmpl: %w", err)
	}

	tmplContent := string(content)

	// Check if already updated
	if strings.Contains(tmplContent, "IsLoggedIn") {
		return nil // Already updated
	}

	// Find {{define "content"}} and add auth buttons after it
	contentDefine := `{{define "content"}}`
	contentIdx := strings.Index(tmplContent, contentDefine)
	if contentIdx == -1 {
		return fmt.Errorf("could not find content template definition")
	}

	authButtons := `
  <!-- Auth buttons -->
  <div class="flex justify-end gap-4 items-center mb-4">
    {{if .IsLoggedIn}}
      <a href="/dashboard" class="px-4 py-2 bg-emerald-600 text-white rounded hover:bg-emerald-700">Dashboard</a>
      <span class="text-gray-600">{{.UserEmail}}</span>
      <form method="POST" action="/auth/logout" lvt-form:no-intercept>
        <button class="px-4 py-2 bg-red-600 text-white rounded hover:bg-red-700">Logout</button>
      </form>
    {{else}}
      <a href="/dashboard" class="px-4 py-2 bg-gray-500 text-white rounded hover:bg-gray-600">Dashboard (protected)</a>
      <a href="/auth" class="px-4 py-2 bg-indigo-600 text-white rounded hover:bg-indigo-700">Login</a>
    {{end}}
  </div>
`

	insertPos := contentIdx + len(contentDefine)
	tmplContent = tmplContent[:insertPos] + authButtons + tmplContent[insertPos:]

	if err := os.WriteFile(homeTmplPath, []byte(tmplContent), 0644); err != nil {
		return fmt.Errorf("failed to write home.tmpl: %w", err)
	}

	return nil
}

// ProtectResources wraps the specified resource handlers with RequireAuth middleware in main.go.
//
// This function modifies main.go to:
// 1. Add an auth controller if not present
// 2. Wrap selected resource handlers with authController.RequireAuth()
//
// Example transformation:
//
//	Before: http.Handle("/posts", posts.Handler(queries))
//	After:  http.Handle("/posts", authController.RequireAuth(posts.Handler(queries)))
func ProtectResources(projectRoot, structName string, resources []ResourceEntry) error {
	mainGoPath := findMainGo(projectRoot)
	if mainGoPath == "" {
		return fmt.Errorf("could not find main.go")
	}

	content, err := os.ReadFile(mainGoPath)
	if err != nil {
		return fmt.Errorf("failed to read main.go: %w", err)
	}

	mainContent := string(content)

	// Detect whether main.go uses explicit mux or default mux.
	// The identifier "mux" is used by all generated templates (main.go.tmpl),
	// so this detection is reliable for generated code. User-renamed variables
	// (e.g., "router") would need manual route wrapping.
	handleFunc := "http.Handle"
	muxPatterns := []string{"mux.Handle(", "mux := http.NewServeMux()"}
	for _, p := range muxPatterns {
		if strings.Contains(mainContent, p) {
			handleFunc = "mux.Handle"
			break
		}
	}

	// Add auth controller creation if not present
	// Check for both := and = declarations, and a constructor call
	authControllerDeclRe := regexp.MustCompile(`authController\s*(?::=|=)`)
	if code := withoutComments(mainContent); !authControllerDeclRe.MatchString(code) && !strings.Contains(code, "auth.New"+structName+"Controller") {
		// Add email import if not present
		emailImport := `"github.com/livetemplate/lvt/pkg/email"`
		if !strings.Contains(mainContent, emailImport) {
			// Find the import block end
			importStart := strings.Index(mainContent, "import (")
			if importStart == -1 {
				return fmt.Errorf("could not find import block in main.go - expected 'import (' format")
			}
			importEndRel := strings.Index(mainContent[importStart:], "\n)")
			if importEndRel == -1 {
				return fmt.Errorf("could not find end of import block in main.go")
			}
			insertPos := importStart + importEndRel
			mainContent = mainContent[:insertPos] + "\n\n\t" + emailImport + mainContent[insertPos:]
		}

		// Find where to insert the auth controller - after the auth routes
		// Look for the last auth route to insert after
		authRoutePatterns := []string{
			handleFunc + `("/auth"`,
			handleFunc + `("/auth/logout"`,
			handleFunc + `("/auth/magic"`,
			handleFunc + `("/auth/reset"`,
			handleFunc + `("/auth/confirm"`,
		}

		var lastAuthRouteEnd int
		for _, pattern := range authRoutePatterns {
			if idx := strings.LastIndex(mainContent, pattern); idx > lastAuthRouteEnd {
				// Find the end of this line
				lineEnd := strings.Index(mainContent[idx:], "\n")
				if lineEnd != -1 {
					lastAuthRouteEnd = idx + lineEnd
				}
			}
		}

		// Ensure we don't generate code that references a missing authController
		if lastAuthRouteEnd == 0 {
			return fmt.Errorf("no auth routes found in main.go - ensure auth was generated before protecting resources")
		}

		// Determine how to get the port - use getPort() if available, otherwise hardcode
		var baseURLCode string
		if strings.Contains(mainContent, "func getPort()") {
			baseURLCode = `baseURL := "http://localhost:" + getPort()`
		} else {
			baseURLCode = `baseURL := "http://localhost:8080" // Update port if using different value`
		}

		authControllerCode := fmt.Sprintf(`

	// Create auth controller for protecting routes
	// Console email sender prints magic links to server logs (for development)
	emailSender := email.NewConsoleEmailSender()
	%s
	authController := auth.New%sController(queries, emailSender, baseURL)
`, baseURLCode, structName)
		mainContent = mainContent[:lastAuthRouteEnd+1] + authControllerCode + mainContent[lastAuthRouteEnd+1:]
	}

	// Wrap each selected resource handler with RequireAuth
	var open []string
	for _, resource := range resources {
		handler := regexp.QuoteMeta(strings.ToLower(resource.Name)) + `\.Handler\(queries\)`

		// Pattern to match: http.Handle("/path", packagename.Handler(queries)) or mux.Handle(...)
		// The app can have its own middleware around the handler. A resource with
		// detail pages also has the route "/path/". A comment matches first, so that
		// a route in it does not count.
		found := false
		route := regexp.MustCompile(fmt.Sprintf(`//.*|(%s\("%s/?"\s*,\s*)(.*\b%s\)*)\)`, regexp.QuoteMeta(handleFunc), regexp.QuoteMeta(resource.Path), handler))
		mainContent = route.ReplaceAllStringFunc(mainContent, func(match string) string {
			if strings.HasPrefix(match, "//") {
				return match
			}
			found = found || strings.Contains(match, `"`+resource.Path+`"`)
			if strings.Contains(match, ".RequireAuth(") {
				return match
			}
			return route.ReplaceAllString(match, "${1}authController.RequireAuth($2))")
		})

		// The protected handler can also stand outside of the route.
		wrapped := regexp.MustCompile(`\w+\.RequireAuth\(.*\b` + handler)
		if !found && !wrapped.MatchString(withoutComments(mainContent)) {
			open = append(open, resource.Path)
		}
	}

	if err := os.WriteFile(mainGoPath, []byte(mainContent), 0644); err != nil {
		return fmt.Errorf("failed to write main.go: %w", err)
	}
	if len(open) > 0 {
		return fmt.Errorf("main.go has no route that lvt can protect for %s", strings.Join(open, ", "))
	}

	return nil
}

var commentLine = regexp.MustCompile(`(?m)^\s*//.*$`)

// withoutComments removes the lines of src that are a comment.
func withoutComments(src string) string { return commentLine.ReplaceAllString(src, "") }
