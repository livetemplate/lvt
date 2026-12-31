package generator

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/livetemplate/lvt/internal/kits"
)

func TestGenerateAuth_Handler(t *testing.T) {
	// Create temp directory
	tmpDir := t.TempDir()

	// Generate auth files
	err := GenerateAuth(tmpDir, &AuthConfig{
		EnablePassword:  true,
		EnableMagicLink: false,
	})
	if err != nil {
		t.Fatalf("GenerateAuth failed: %v", err)
	}

	// Check auth.go exists in app/auth/
	authPath := filepath.Join(tmpDir, "app", "auth", "auth.go")
	if _, err := os.Stat(authPath); os.IsNotExist(err) {
		t.Errorf("auth.go not generated at %s", authPath)
	}

	// Read and verify content imports from pkg/
	content, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatalf("failed to read auth.go: %v", err)
	}

	contentStr := string(content)

	// Verify imports from lvt/pkg/ packages (not shared/)
	if !strings.Contains(contentStr, "github.com/livetemplate/lvt/pkg/password") {
		t.Error("auth.go should import password from lvt/pkg/password")
	}
	if !strings.Contains(contentStr, "github.com/livetemplate/lvt/pkg/email") {
		t.Error("auth.go should import email from lvt/pkg/email")
	}

	// Verify does NOT import from shared/
	if strings.Contains(contentStr, "/shared/password") {
		t.Error("auth.go should NOT import from shared/password (use lvt/pkg/password instead)")
	}
	if strings.Contains(contentStr, "/shared/email") {
		t.Error("auth.go should NOT import from shared/email (use lvt/pkg/email instead)")
	}
}

func TestGenerateAuth_NoSharedDirectory(t *testing.T) {
	// Verify that shared/ directory is no longer generated
	tmpDir := t.TempDir()

	err := GenerateAuth(tmpDir, &AuthConfig{
		EnablePassword:      true,
		EnableEmailConfirm:  true,
		EnablePasswordReset: true,
	})
	if err != nil {
		t.Fatalf("GenerateAuth failed: %v", err)
	}

	// Verify shared/ directory does NOT exist
	sharedPath := filepath.Join(tmpDir, "shared")
	if _, err := os.Stat(sharedPath); err == nil {
		t.Error("shared/ directory should NOT be generated (utilities are now in lvt/pkg/)")
	}
}

func TestGenerateAuth_Migration(t *testing.T) {
	tmpDir := t.TempDir()

	// Create migrations directory
	migrationsDir := filepath.Join(tmpDir, "database", "migrations")
	if err := os.MkdirAll(migrationsDir, 0755); err != nil {
		t.Fatalf("failed to create migrations directory: %v", err)
	}

	err := GenerateAuth(tmpDir, &AuthConfig{
		EnablePassword: true,
	})
	if err != nil {
		t.Fatalf("GenerateAuth failed: %v", err)
	}

	// Find migration file (should be timestamped)
	files, err := os.ReadDir(migrationsDir)
	if err != nil {
		t.Fatalf("failed to read migrations directory: %v", err)
	}

	var migrationFile string
	for _, f := range files {
		if strings.Contains(f.Name(), "create_auth_tables") {
			migrationFile = filepath.Join(migrationsDir, f.Name())
			break
		}
	}

	if migrationFile == "" {
		t.Fatal("auth migration file not found")
	}

	content, err := os.ReadFile(migrationFile)
	if err != nil {
		t.Fatalf("failed to read migration file: %v", err)
	}

	contentStr := string(content)

	// Check for users table
	if !strings.Contains(contentStr, "CREATE TABLE IF NOT EXISTS users") {
		t.Error("migration missing users table")
	}

	// Check for users_tokens table
	if !strings.Contains(contentStr, "CREATE TABLE IF NOT EXISTS users_tokens") {
		t.Error("migration missing users_tokens table")
	}

	// Check for goose directives
	if !strings.Contains(contentStr, "-- +goose Up") {
		t.Error("migration missing goose Up directive")
	}

	if !strings.Contains(contentStr, "-- +goose Down") {
		t.Error("migration missing goose Down directive")
	}

	// Check for case-insensitive email (COLLATE NOCASE for SQLite)
	if !strings.Contains(contentStr, "COLLATE NOCASE") {
		t.Error("migration missing case-insensitive email")
	}
}

func TestGenerateAuth_Queries(t *testing.T) {
	tmpDir := t.TempDir()

	// Create database directory
	dbDir := filepath.Join(tmpDir, "database")
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatalf("failed to create directory: %v", err)
	}

	err := GenerateAuth(tmpDir, &AuthConfig{
		EnablePassword:      true,
		EnableEmailConfirm:  true,
		EnablePasswordReset: true,
	})
	if err != nil {
		t.Fatalf("GenerateAuth failed: %v", err)
	}

	queriesPath := filepath.Join(dbDir, "queries.sql")
	if _, err := os.Stat(queriesPath); os.IsNotExist(err) {
		t.Errorf("queries.sql not generated/updated at %s", queriesPath)
	}

	content, err := os.ReadFile(queriesPath)
	if err != nil {
		t.Fatalf("failed to read queries.sql: %v", err)
	}

	contentStr := string(content)

	requiredQueries := []string{
		"-- name: CreateUser :one",
		"-- name: GetUserByEmail :one",
		"-- name: GetUserByID :one",
		"-- name: CreateUserToken :one",
		"-- name: GetUserToken :one",
		"-- name: DeleteUserToken :exec",
	}

	for _, query := range requiredQueries {
		if !strings.Contains(contentStr, query) {
			t.Errorf("queries.sql missing: %s", query)
		}
	}
}

func TestGenerateAuth_Queries_Append(t *testing.T) {
	tmpDir := t.TempDir()

	// Create database directory with existing queries.sql
	dbDir := filepath.Join(tmpDir, "database")
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatalf("failed to create directory: %v", err)
	}

	existingContent := "-- Existing queries\n-- name: GetSomething :one\nSELECT * FROM something WHERE id = ?;"
	queriesPath := filepath.Join(dbDir, "queries.sql")
	if err := os.WriteFile(queriesPath, []byte(existingContent), 0644); err != nil {
		t.Fatalf("failed to write queries.sql: %v", err)
	}

	err := GenerateAuth(tmpDir, &AuthConfig{
		EnablePassword:   true,
		EnableSessionsUI: true,
	})
	if err != nil {
		t.Fatalf("GenerateAuth failed: %v", err)
	}

	content, err := os.ReadFile(queriesPath)
	if err != nil {
		t.Fatalf("failed to read queries.sql: %v", err)
	}

	contentStr := string(content)

	// Verify existing content is preserved
	if !strings.Contains(contentStr, existingContent) {
		t.Error("queries.sql did not preserve existing content")
	}

	// Verify new content was appended
	if !strings.Contains(contentStr, "-- name: CreateUser :one") {
		t.Error("queries.sql missing new auth queries")
	}

	// Verify separator was added
	if !strings.Contains(contentStr, "\n\n-- Auth Queries") {
		t.Error("queries.sql missing separator between existing and new content")
	}
}

func TestGenerateAuth_UpdateDependencies(t *testing.T) {
	tmpDir := t.TempDir()

	// Derive LVT project root from this test file's location (internal/generator/)
	_, testFile, _, _ := runtime.Caller(0)
	lvtRoot := filepath.Dir(filepath.Dir(filepath.Dir(testFile)))

	// Create go.mod with replace directives so `go get github.com/livetemplate/lvt@latest`
	// can resolve lvt/components (a local-only sub-module not published to any proxy)
	goModContent := fmt.Sprintf(`module testapp

go 1.21

replace github.com/livetemplate/lvt => %s
replace github.com/livetemplate/lvt/components => %s/components
`, lvtRoot, lvtRoot)
	if err := os.WriteFile(filepath.Join(tmpDir, "go.mod"), []byte(goModContent), 0644); err != nil {
		t.Fatalf("failed to create go.mod: %v", err)
	}

	// Create go.sum to avoid issues
	if err := os.WriteFile(filepath.Join(tmpDir, "go.sum"), []byte(""), 0644); err != nil {
		t.Fatalf("failed to create go.sum: %v", err)
	}

	err := GenerateAuth(tmpDir, &AuthConfig{
		EnablePassword: true,
		EnableCSRF:     true,
	})
	if err != nil {
		t.Fatalf("GenerateAuth failed: %v", err)
	}

	// Read updated go.mod
	content, err := os.ReadFile(filepath.Join(tmpDir, "go.mod"))
	if err != nil {
		t.Fatalf("failed to read go.mod: %v", err)
	}

	contentStr := string(content)

	// Check for bcrypt
	if !strings.Contains(contentStr, "golang.org/x/crypto") {
		t.Error("go.mod missing golang.org/x/crypto dependency")
	}

	// Check for gorilla/csrf
	if !strings.Contains(contentStr, "github.com/gorilla/csrf") {
		t.Error("go.mod missing github.com/gorilla/csrf dependency")
	}
}

func TestGenerateAuth_HomePageButtons(t *testing.T) {
	tmpDir := t.TempDir()

	// Create home directory with home.go and home.tmpl
	homeDir := filepath.Join(tmpDir, "app", "home")
	if err := os.MkdirAll(homeDir, 0755); err != nil {
		t.Fatalf("failed to create home directory: %v", err)
	}

	// Create minimal home.go
	homeGoContent := `package home

import (
	"net/http"

	"testapp/database/models"

	"github.com/livetemplate/livetemplate"
)

type HomeState struct {
	Title       string ` + "`json:\"title\"`" + `
	LastUpdated string ` + "`json:\"last_updated\"`" + `
}

type HomeController struct{}

func Handler() http.Handler {
	controller := &HomeController{}

	initialState := &HomeState{
		Title:       "Welcome",
		LastUpdated: "2024-01-01",
	}

	tmpl := livetemplate.Must(livetemplate.New("home",
		livetemplate.WithParseFiles("app/home/home.tmpl"),
	))
	return tmpl.Handle(controller, livetemplate.AsState(initialState))
}
`
	if err := os.WriteFile(filepath.Join(homeDir, "home.go"), []byte(homeGoContent), 0644); err != nil {
		t.Fatalf("failed to write home.go: %v", err)
	}

	// Create minimal home.tmpl
	homeTmplContent := `{{define "content"}}
<div class="container">
  <h1>{{.Title}}</h1>
  <p>Last updated: {{.LastUpdated}}</p>
</div>
{{end}}
`
	if err := os.WriteFile(filepath.Join(homeDir, "home.tmpl"), []byte(homeTmplContent), 0644); err != nil {
		t.Fatalf("failed to write home.tmpl: %v", err)
	}

	// Create cmd/app/main.go (findMainGo expects cmd/*/main.go)
	cmdDir := filepath.Join(tmpDir, "cmd", "app")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatalf("failed to create cmd directory: %v", err)
	}

	mainGoContent := `package main

import (
	"net/http"
	"testapp/app/home"
	"testapp/database/models"
)

func main() {
	queries := &models.Queries{}
	mux := http.NewServeMux()
	mux.Handle("/", home.Handler())
	http.ListenAndServe(":8080", mux)
}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("failed to write main.go: %v", err)
	}

	// Generate auth with home page buttons enabled
	err := GenerateAuth(tmpDir, &AuthConfig{
		ModuleName:     "testapp",
		EnablePassword: true,
	})
	if err != nil {
		t.Fatalf("GenerateAuth failed: %v", err)
	}

	// Verify home.go was updated
	homeGoPath := filepath.Join(homeDir, "home.go")
	content, err := os.ReadFile(homeGoPath)
	if err != nil {
		t.Fatalf("failed to read updated home.go: %v", err)
	}
	homeGoStr := string(content)

	// Check for auth import
	if !strings.Contains(homeGoStr, `"testapp/app/auth"`) {
		t.Error("home.go should import auth package")
	}

	// Check for IsLoggedIn field
	if !strings.Contains(homeGoStr, "IsLoggedIn") {
		t.Error("home.go should have IsLoggedIn field in HomeState")
	}

	// Check for UserEmail field
	if !strings.Contains(homeGoStr, "UserEmail") {
		t.Error("home.go should have UserEmail field in HomeState")
	}

	// Check for handler accepting queries parameter
	if !strings.Contains(homeGoStr, "Handler(queries *models.Queries)") {
		t.Error("home.go Handler should accept queries parameter")
	}

	// Check that the user is read in Mount, with one Handle call
	if !strings.Contains(homeGoStr, "func (c *HomeController) Mount(") {
		t.Error("home.go should read the user in Mount")
	}
	if !strings.Contains(homeGoStr, `controller := &HomeController{Auth: auth.NewUserController(queries, nil, "")}`) {
		t.Error("home.go should give the controller the auth controller")
	}
	if strings.Contains(homeGoStr, "http.HandlerFunc") {
		t.Error("home.go should not call Handle for each request")
	}

	// Verify home.tmpl was updated
	homeTmplPath := filepath.Join(homeDir, "home.tmpl")
	content, err = os.ReadFile(homeTmplPath)
	if err != nil {
		t.Fatalf("failed to read updated home.tmpl: %v", err)
	}
	homeTmplStr := string(content)

	// Check for auth buttons
	if !strings.Contains(homeTmplStr, "{{if .IsLoggedIn}}") {
		t.Error("home.tmpl should have IsLoggedIn conditional")
	}

	if !strings.Contains(homeTmplStr, "/auth/logout") {
		t.Error("home.tmpl should have logout link")
	}

	if !strings.Contains(homeTmplStr, "/auth") {
		t.Error("home.tmpl should have login link")
	}

	// Verify main.go was updated (cmdDir is tmpDir/cmd/app)
	content, err = os.ReadFile(filepath.Join(cmdDir, "main.go"))
	if err != nil {
		t.Fatalf("failed to read updated main.go: %v", err)
	}
	mainGoStr := string(content)

	// Check that home.Handler(queries) is called
	if !strings.Contains(mainGoStr, "home.Handler(queries)") {
		t.Error("main.go should call home.Handler(queries)")
	}
}

func TestGenerateAuth_HomePageButtons_Idempotent(t *testing.T) {
	tmpDir := t.TempDir()

	// Create home directory with home.go and home.tmpl already containing auth
	homeDir := filepath.Join(tmpDir, "app", "home")
	if err := os.MkdirAll(homeDir, 0755); err != nil {
		t.Fatalf("failed to create home directory: %v", err)
	}

	// Create home.go with existing auth integration
	homeGoContent := `package home

import (
	"net/http"

	"testapp/app/auth"
	"testapp/database/models"

	"github.com/livetemplate/livetemplate"
)

type HomeState struct {
	Title        string ` + "`json:\"title\"`" + `
	LastUpdated  string ` + "`json:\"last_updated\"`" + `
	IsLoggedIn   bool   ` + "`json:\"is_logged_in\"`" + `
	UserEmail    string ` + "`json:\"user_email\"`" + `
}

func Handler(queries *models.Queries) http.Handler {
	return nil
}
`
	if err := os.WriteFile(filepath.Join(homeDir, "home.go"), []byte(homeGoContent), 0644); err != nil {
		t.Fatalf("failed to write home.go: %v", err)
	}

	// Create home.tmpl with existing auth buttons
	homeTmplContent := `{{define "content"}}
  <!-- Auth buttons -->
  <div>
    {{if .IsLoggedIn}}
      <a href="/auth/logout">Logout</a>
    {{else}}
      <a href="/auth">Login</a>
    {{end}}
  </div>
{{end}}
`
	if err := os.WriteFile(filepath.Join(homeDir, "home.tmpl"), []byte(homeTmplContent), 0644); err != nil {
		t.Fatalf("failed to write home.tmpl: %v", err)
	}

	// Create main.go with existing queries call (findMainGo expects cmd/*/main.go)
	cmdDir := filepath.Join(tmpDir, "cmd", "app")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatalf("failed to create cmd directory: %v", err)
	}

	mainGoContent := `package main

import (
	"net/http"
	"testapp/app/home"
	"testapp/database/models"
)

func main() {
	queries := &models.Queries{}
	mux.Handle("/", home.Handler(queries))
}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("failed to write main.go: %v", err)
	}

	// Run GenerateAuth - should not duplicate auth additions
	err := GenerateAuth(tmpDir, &AuthConfig{
		ModuleName:     "testapp",
		EnablePassword: true,
	})
	if err != nil {
		t.Fatalf("GenerateAuth failed: %v", err)
	}

	// Verify home.go was not duplicated
	content, err := os.ReadFile(filepath.Join(homeDir, "home.go"))
	if err != nil {
		t.Fatalf("failed to read home.go: %v", err)
	}
	homeGoStr := string(content)

	// Count occurrences of IsLoggedIn field declaration - should not be duplicated
	count := strings.Count(homeGoStr, "IsLoggedIn   bool")
	if count > 1 {
		t.Errorf("home.go has duplicate IsLoggedIn field declarations (found %d)", count)
	}

	// Verify home.tmpl was not duplicated
	content, err = os.ReadFile(filepath.Join(homeDir, "home.tmpl"))
	if err != nil {
		t.Fatalf("failed to read home.tmpl: %v", err)
	}
	homeTmplStr := string(content)

	// Count occurrences of auth buttons section
	count = strings.Count(homeTmplStr, "{{if .IsLoggedIn}}")
	if count > 1 {
		t.Errorf("home.tmpl has duplicate auth buttons (found %d)", count)
	}
}

func TestGenerateAuth_HomePageButtons_EmptyModuleName(t *testing.T) {
	tmpDir := t.TempDir()

	// Create home directory with home.go and home.tmpl
	homeDir := filepath.Join(tmpDir, "app", "home")
	if err := os.MkdirAll(homeDir, 0755); err != nil {
		t.Fatalf("failed to create home directory: %v", err)
	}

	// Create minimal home.go
	homeGoContent := `package home

import (
	"net/http"

	"github.com/livetemplate/livetemplate"
)

type HomeState struct {
	Title       string ` + "`json:\"title\"`" + `
	LastUpdated string ` + "`json:\"last_updated\"`" + `
}

func Handler() http.Handler {
	tmpl := livetemplate.MustParse("home.tmpl")
	return tmpl.Handle(controller, livetemplate.AsState(initialState))
}
`
	if err := os.WriteFile(filepath.Join(homeDir, "home.go"), []byte(homeGoContent), 0644); err != nil {
		t.Fatalf("failed to write home.go: %v", err)
	}

	// Create cmd/app/main.go
	cmdDir := filepath.Join(tmpDir, "cmd", "app")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatalf("failed to create cmd directory: %v", err)
	}

	mainGoContent := `package main

func main() {}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("failed to write main.go: %v", err)
	}

	// Generate auth with empty ModuleName - should print warning but not fail overall
	// (the home page update fails gracefully with a warning)
	err := GenerateAuth(tmpDir, &AuthConfig{
		ModuleName:     "", // Empty module name
		EnablePassword: true,
	})

	// GenerateAuth should succeed overall (home page update failure is just a warning)
	if err != nil {
		t.Fatalf("GenerateAuth failed unexpectedly: %v", err)
	}

	// Verify the home.go was NOT modified with malformed imports
	// (since the validation rejects empty ModuleName)
	content, readErr := os.ReadFile(filepath.Join(homeDir, "home.go"))
	if readErr != nil {
		t.Fatalf("failed to read home.go: %v", readErr)
	}
	// Check that we don't have malformed imports like `"/app/auth"`
	if strings.Contains(string(content), `"/app/auth"`) {
		t.Error("home.go has malformed import with empty module name")
	}
	// Check that auth import was NOT added (due to validation failure)
	if strings.Contains(string(content), `app/auth`) {
		t.Error("home.go should not have auth import when ModuleName is empty")
	}
}

func TestProtectResources_WrapsHandlers(t *testing.T) {
	tmpDir := t.TempDir()

	// Create cmd/app/main.go with auth routes and resource routes
	cmdDir := filepath.Join(tmpDir, "cmd", "app")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatalf("failed to create cmd directory: %v", err)
	}

	mainGoContent := `package main

import (
	"net/http"
	"testapp/app/auth"
	"testapp/app/home"
	"testapp/app/posts"
	"testapp/app/comments"
	"testapp/database/models"
)

func main() {
	queries := &models.Queries{}
	http.Handle("/", home.Handler(queries))
	http.Handle("/auth/confirm", auth.ConfirmEmailHandler(queries))
	http.Handle("/auth/reset", auth.ResetPasswordHandler(queries))
	http.Handle("/auth/magic", auth.MagicLinkHandler(queries))
	http.Handle("/auth/logout", auth.LogoutHandler(queries))
	http.Handle("/auth", auth.Handler(queries))
	http.Handle("/posts", posts.Handler(queries))
	http.Handle("/comments", comments.Handler(queries))
}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("failed to write main.go: %v", err)
	}

	// Protect posts and comments resources
	resources := []ResourceEntry{
		{Name: "Posts", Path: "/posts", Type: "resource"},
		{Name: "Comments", Path: "/comments", Type: "resource"},
	}

	err := ProtectResources(tmpDir, "User", resources)
	if err != nil {
		t.Fatalf("ProtectResources failed: %v", err)
	}

	// Read updated main.go
	content, err := os.ReadFile(filepath.Join(cmdDir, "main.go"))
	if err != nil {
		t.Fatalf("failed to read main.go: %v", err)
	}
	mainGoStr := string(content)

	// Check that posts is wrapped with RequireAuth
	if !strings.Contains(mainGoStr, `http.Handle("/posts", authController.RequireAuth(posts.Handler(queries)))`) {
		t.Error("main.go should wrap posts handler with RequireAuth")
	}

	// Check that comments is wrapped with RequireAuth
	if !strings.Contains(mainGoStr, `http.Handle("/comments", authController.RequireAuth(comments.Handler(queries)))`) {
		t.Error("main.go should wrap comments handler with RequireAuth")
	}

	// Check that auth controller was added with email sender
	if !strings.Contains(mainGoStr, `authController := auth.NewUserController(queries, emailSender, baseURL)`) {
		t.Error("main.go should have authController creation with email sender")
	}

	// Check that email sender is configured
	if !strings.Contains(mainGoStr, `email.NewConsoleEmailSender()`) {
		t.Error("main.go should have console email sender")
	}

	// Check that auth routes are NOT wrapped (they should remain public)
	if strings.Contains(mainGoStr, `authController.RequireAuth(auth.Handler`) {
		t.Error("main.go should NOT wrap auth handler with RequireAuth")
	}
}

func TestProtectResources_Idempotent(t *testing.T) {
	tmpDir := t.TempDir()

	// Create cmd/app/main.go with already protected resources
	cmdDir := filepath.Join(tmpDir, "cmd", "app")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatalf("failed to create cmd directory: %v", err)
	}

	mainGoContent := `package main

import (
	"net/http"
	"testapp/app/auth"
	"testapp/app/posts"
	"testapp/database/models"

	"github.com/livetemplate/lvt/pkg/email"
)

func main() {
	queries := &models.Queries{}
	http.Handle("/auth", auth.Handler(queries))

	// Create auth controller for protecting routes
	// Console email sender prints magic links to server logs (for development)
	emailSender := email.NewConsoleEmailSender()
	baseURL := "http://localhost:" + getPort()
	authController := auth.NewUserController(queries, emailSender, baseURL)
	http.Handle("/posts", authController.RequireAuth(posts.Handler(queries)))
}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("failed to write main.go: %v", err)
	}

	// Try to protect posts again
	resources := []ResourceEntry{
		{Name: "Posts", Path: "/posts", Type: "resource"},
	}

	err := ProtectResources(tmpDir, "User", resources)
	if err != nil {
		t.Fatalf("ProtectResources failed: %v", err)
	}

	// Read updated main.go
	content, err := os.ReadFile(filepath.Join(cmdDir, "main.go"))
	if err != nil {
		t.Fatalf("failed to read main.go: %v", err)
	}
	mainGoStr := string(content)

	// Check that RequireAuth is not duplicated
	count := strings.Count(mainGoStr, "authController.RequireAuth(posts.Handler(queries))")
	if count != 1 {
		t.Errorf("Expected exactly 1 RequireAuth wrapper for posts, found %d", count)
	}

	// Check that authController is not duplicated
	count = strings.Count(mainGoStr, "authController :=")
	if count != 1 {
		t.Errorf("Expected exactly 1 authController creation, found %d", count)
	}
}

func TestProtectResources_AddsAuthController(t *testing.T) {
	tmpDir := t.TempDir()

	// Create cmd/app/main.go with auth routes but no authController
	cmdDir := filepath.Join(tmpDir, "cmd", "app")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatalf("failed to create cmd directory: %v", err)
	}

	mainGoContent := `package main

import (
	"net/http"
	"testapp/app/auth"
	"testapp/app/posts"
	"testapp/database/models"
)

func main() {
	queries := &models.Queries{}
	http.Handle("/auth", auth.Handler(queries))
	http.Handle("/posts", posts.Handler(queries))
}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("failed to write main.go: %v", err)
	}

	resources := []ResourceEntry{
		{Name: "Posts", Path: "/posts", Type: "resource"},
	}

	err := ProtectResources(tmpDir, "User", resources)
	if err != nil {
		t.Fatalf("ProtectResources failed: %v", err)
	}

	// Read updated main.go
	content, err := os.ReadFile(filepath.Join(cmdDir, "main.go"))
	if err != nil {
		t.Fatalf("failed to read main.go: %v", err)
	}
	mainGoStr := string(content)

	// Check that authController was added after auth routes
	authControllerIdx := strings.Index(mainGoStr, "authController :=")
	authRouteIdx := strings.Index(mainGoStr, `http.Handle("/auth"`)

	if authControllerIdx == -1 {
		t.Fatal("authController creation not found in main.go")
	}
	if authControllerIdx < authRouteIdx {
		t.Error("authController should be created after auth routes")
	}

	// Check for comment
	if !strings.Contains(mainGoStr, "// Create auth controller for protecting routes") {
		t.Error("authController creation should have a comment")
	}
}

func TestProtectResources_NoMainGo(t *testing.T) {
	tmpDir := t.TempDir()

	// Don't create main.go

	resources := []ResourceEntry{
		{Name: "Posts", Path: "/posts", Type: "resource"},
	}

	err := ProtectResources(tmpDir, "User", resources)
	if err == nil {
		t.Error("ProtectResources should fail when main.go doesn't exist")
	}

	if !strings.Contains(err.Error(), "could not find main.go") {
		t.Errorf("Expected 'could not find main.go' error, got: %v", err)
	}
}

func TestProtectResources_NoAuthRoutes(t *testing.T) {
	tmpDir := t.TempDir()

	// Create cmd/app/main.go WITHOUT auth routes
	cmdDir := filepath.Join(tmpDir, "cmd", "app")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatalf("failed to create cmd directory: %v", err)
	}

	// main.go without any auth routes
	mainGoContent := `package main

import (
	"net/http"
	"testapp/app/posts"
	"testapp/database/models"
)

func main() {
	queries := &models.Queries{}
	http.Handle("/posts", posts.Handler(queries))
}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("failed to write main.go: %v", err)
	}

	resources := []ResourceEntry{
		{Name: "Posts", Path: "/posts", Type: "resource"},
	}

	err := ProtectResources(tmpDir, "User", resources)
	if err == nil {
		t.Error("ProtectResources should fail when no auth routes exist in main.go")
	}

	if !strings.Contains(err.Error(), "no auth routes found") {
		t.Errorf("Expected 'no auth routes found' error, got: %v", err)
	}
}

func TestProtectResources_MissingImportBlock(t *testing.T) {
	tmpDir := t.TempDir()

	// Create cmd/app/main.go with single-line import (not block format)
	cmdDir := filepath.Join(tmpDir, "cmd", "app")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatalf("failed to create cmd directory: %v", err)
	}

	// main.go without import block format
	mainGoContent := `package main

import "net/http"

func main() {
	http.Handle("/auth", nil)
	http.Handle("/posts", nil)
}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("failed to write main.go: %v", err)
	}

	resources := []ResourceEntry{
		{Name: "Posts", Path: "/posts", Type: "resource"},
	}

	err := ProtectResources(tmpDir, "User", resources)
	if err == nil {
		t.Error("ProtectResources should fail when import block is missing")
	}

	if !strings.Contains(err.Error(), "could not find import block") {
		t.Errorf("Expected 'could not find import block' error, got: %v", err)
	}
}

func TestProtectResources_FallbackPortWithoutGetPort(t *testing.T) {
	tmpDir := t.TempDir()

	// Create cmd/app/main.go with auth routes but WITHOUT getPort() function
	cmdDir := filepath.Join(tmpDir, "cmd", "app")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatalf("failed to create cmd directory: %v", err)
	}

	mainGoContent := `package main

import (
	"net/http"
	"testapp/app/auth"
	"testapp/app/posts"
	"testapp/database/models"
)

func main() {
	queries := &models.Queries{}
	http.Handle("/auth", auth.Handler(queries))
	http.Handle("/posts", posts.Handler(queries))
}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("failed to write main.go: %v", err)
	}

	resources := []ResourceEntry{
		{Name: "Posts", Path: "/posts", Type: "resource"},
	}

	err := ProtectResources(tmpDir, "User", resources)
	if err != nil {
		t.Fatalf("ProtectResources failed: %v", err)
	}

	// Read updated main.go
	content, err := os.ReadFile(filepath.Join(cmdDir, "main.go"))
	if err != nil {
		t.Fatalf("failed to read main.go: %v", err)
	}
	mainGoStr := string(content)

	// Should use hardcoded port since getPort() doesn't exist
	if !strings.Contains(mainGoStr, `baseURL := "http://localhost:8080"`) {
		t.Error("main.go should use hardcoded port 8080 when getPort() doesn't exist")
	}

	// Should have comment about updating port
	if !strings.Contains(mainGoStr, "Update port if using different value") {
		t.Error("main.go should have comment about updating port")
	}
}

func TestProtectResources_UsesGetPortWhenAvailable(t *testing.T) {
	tmpDir := t.TempDir()

	// Create cmd/app/main.go with auth routes AND getPort() function
	cmdDir := filepath.Join(tmpDir, "cmd", "app")
	if err := os.MkdirAll(cmdDir, 0755); err != nil {
		t.Fatalf("failed to create cmd directory: %v", err)
	}

	mainGoContent := `package main

import (
	"net/http"
	"os"
	"testapp/app/auth"
	"testapp/app/posts"
	"testapp/database/models"
)

func main() {
	queries := &models.Queries{}
	http.Handle("/auth", auth.Handler(queries))
	http.Handle("/posts", posts.Handler(queries))
}

func getPort() string {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	return port
}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("failed to write main.go: %v", err)
	}

	resources := []ResourceEntry{
		{Name: "Posts", Path: "/posts", Type: "resource"},
	}

	err := ProtectResources(tmpDir, "User", resources)
	if err != nil {
		t.Fatalf("ProtectResources failed: %v", err)
	}

	// Read updated main.go
	content, err := os.ReadFile(filepath.Join(cmdDir, "main.go"))
	if err != nil {
		t.Fatalf("failed to read main.go: %v", err)
	}
	mainGoStr := string(content)

	// Should use getPort() since it exists
	if !strings.Contains(mainGoStr, `baseURL := "http://localhost:" + getPort()`) {
		t.Error("main.go should use getPort() when it's available")
	}
}

// TestGenerateAuth_LimitIsInTheActions: main.go has only the routes, and each
// function that logs in, registers or sends a mail asks the limiter. This is so
// also for an older main.go that has no rate limiter.
func TestGenerateAuth_LimitIsInTheActions(t *testing.T) {
	dir := t.TempDir()
	mainGo := filepath.Join(dir, "cmd", "app", "main.go")
	if err := os.MkdirAll(filepath.Dir(mainGo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainGo, []byte(`package main

import (
	"net/http"
	"testapp/database"
)

func main() {
	_, err := database.InitDB("app.db")
	if err != nil {
		panic(err)
	}
	// TODO: Add routes here
	http.ListenAndServe(":8080", nil)
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := GenerateAuth(dir, &AuthConfig{ModuleName: "testapp", EnablePassword: true, EnableMagicLink: true, EnablePasswordReset: true}); err != nil {
		t.Fatal(err)
	}

	src, err := os.ReadFile(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"auth.Handler(queries)", "auth.PasswordLoginHandler(queries)", "auth.MagicLinkHandler(queries)", "auth.ResetPasswordHandler(queries)"} {
		if !strings.Contains(string(src), route+")") {
			t.Errorf("main.go has no %s:\n%s", route, src)
		}
	}

	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, "app", "auth", "auth.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]string{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if call, ok := sel.X.(*ast.CallExpr); ok {
					if x, ok := call.Fun.(*ast.Ident); ok && x.Name == "authLimiter" {
						calls[fn.Name.Name] += sel.Sel.Name + " "
					}
				}
			}
			return true
		})
	}
	want := map[string]string{
		"Login": "AllowPassword ", "HandlePasswordLogin": "AllowPassword ",
		"Register": "AllowMail ", "MagicLink": "AllowMail ", "ForgotPassword": "AllowMail ",
		"userOfMailToken": "AllowToken ",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("functions that ask the limiter:\n got %v\nwant %v", calls, want)
	}
}

// TestAuthTemplate_EachCodeHasAMessage: a redirect to /auth with a code that has
// no message shows the visitor nothing.
func TestAuthTemplate_EachCodeHasAMessage(t *testing.T) {
	src, err := kits.DefaultLoader().LoadKitTemplate("multi", "auth/handler.go.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	codes := regexp.MustCompile(`/auth\?(?:error|success)=(\w+)`).FindAllStringSubmatch(string(src), -1)
	if len(codes) == 0 {
		t.Fatal("no code found")
	}
	for _, code := range codes {
		if !regexp.MustCompile(`"` + code[1] + `": +"`).Match(src) {
			t.Errorf("the code %s has no message", code[1])
		}
	}
}

// TestAuthTemplate_LogoutEndsTheSession: a login and a logout end the session of
// the browser after they change the login. A tab that loads again before that
// still has the old login.
func TestAuthTemplate_LogoutEndsTheSession(t *testing.T) {
	src, err := kits.DefaultLoader().LoadKitTemplate("multi", "auth/handler.go.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]string{"startSession": "cookie.SetSession(", "HandleLogout": "cookie.ClearSecure("} {
		_, body, _ := strings.Cut(string(src), "Controller) "+name+"(")
		body, _, _ = strings.Cut(body, "\n}\n")
		if login, end := strings.Index(body, change), strings.Index(body, "livetemplate.EndSession(w, r)"); login < 0 || end < login {
			t.Errorf("%s changes the login at %d and ends the session at %d", name, login, end)
		}
	}
}

// TestAuthTemplate_EachTokenHasAKind: the query for a token finds all kinds, so
// all code that reads a token must check its kind.
func TestAuthTemplate_EachTokenHasAKind(t *testing.T) {
	load := func(kit, name string) string {
		src, err := kits.DefaultLoader().LoadKitTemplate(kit, name)
		if err != nil {
			t.Fatal(err)
		}
		return string(src)
	}
	auth := load("multi", "auth/handler.go.tmpl")
	if n := strings.Count(auth, "queries.Get{{.StructName}}Token("); n != 1 {
		t.Errorf("%d places read a token, want only tokenOwner", n)
	}
	if !strings.Contains(auth, "if row.Context != kind {") {
		t.Error("tokenOwner does not check the kind")
	}
	var kinds []string
	for _, m := range regexp.MustCompile(`c\.(?:tokenOwner\(|userOfMailToken\(r, )\w+, "(\w+)"\)`).FindAllStringSubmatch(auth, -1) {
		kinds = append(kinds, m[1])
	}
	if want := []string{"magic", "reset", "reset", "confirm", "session"}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("kinds of tokens: got %v, want %v", kinds, want)
	}
	for _, kit := range []string{"multi", "single"} {
		resource := load(kit, "resource/handler.go.tmpl")
		if reads, checks := strings.Count(resource, ".GetUserToken("), strings.Count(resource, `if row.Context != "session" {`); reads != 1 || checks != 1 {
			t.Errorf("%s: %d places read a token and %d check its kind, want 1 and 1", kit, reads, checks)
		}
	}
}

// TestAuthTemplate_TokenQueryOfTheRelease: an app that exists keeps its query
// for a token. New code for this app compiles only with the same query.
func TestAuthTemplate_TokenQueryOfTheRelease(t *testing.T) {
	src, err := kits.DefaultLoader().LoadKitTemplate("multi", "auth/queries.sql.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `-- name: Get{{.StructName}}Token :one
SELECT * FROM {{.TableName}}_tokens
WHERE token = ? AND (expires_at IS NULL OR expires_at > ?)
LIMIT 1;
`) {
		t.Error("the query for a token is not the one of lvt v0.15.7")
	}
}

// TestGenerateAuth_Twice: a second run would add the tables and queries again,
// and sqlc then stops.
func TestGenerateAuth_Twice(t *testing.T) {
	dir := t.TempDir()
	config := &AuthConfig{ModuleName: "testapp", EnablePassword: true}
	if err := GenerateAuth(dir, config); err != nil {
		t.Fatal(err)
	}
	queries := filepath.Join(dir, "database", "queries.sql")
	before, err := os.ReadFile(queries)
	if err != nil {
		t.Fatal(err)
	}
	if err := GenerateAuth(dir, config); err == nil {
		t.Error("the second run gave no error")
	}
	after, err := os.ReadFile(queries)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("the second run changed queries.sql")
	}
}

// TestGenerateAuth_NoPassword: without passwords there are no password queries,
// so no code may use them.
func TestGenerateAuth_NoPassword(t *testing.T) {
	dir := t.TempDir()
	if err := GenerateAuth(dir, &AuthConfig{ModuleName: "testapp", EnableMagicLink: true, EnablePasswordReset: true}); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join(dir, "app", "auth", "auth.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"lvt/pkg/password", "HashedPassword", "UpdateUserPassword", "security."} {
		if strings.Contains(string(src), gone) {
			t.Errorf("auth.go uses %s", gone)
		}
	}
	if !strings.Contains(string(src), `return row.UserID, nil`) {
		t.Error("a magic link has no user")
	}
}

// TestGenerateAuth_TokenColumn: sqlc makes the field HeroID from the column
// hero_id, and auth.go reads this field.
func TestGenerateAuth_TokenColumn(t *testing.T) {
	dir := t.TempDir()
	if err := GenerateAuth(dir, &AuthConfig{ModuleName: "testapp", StructName: "Hero", TableName: "heroes", EnablePassword: true, EnableMagicLink: true}); err != nil {
		t.Fatal(err)
	}
	migrations, err := filepath.Glob(filepath.Join(dir, "database", "migrations", "*.sql"))
	if err != nil || len(migrations) != 1 {
		t.Fatalf("migrations %v: %v", migrations, err)
	}
	for path, want := range map[string]string{
		filepath.Join(dir, "database", "schema.sql"):  "    hero_id TEXT",
		filepath.Join(dir, "database", "queries.sql"): "    hero_id,",
		migrations[0]:                          "    hero_id TEXT",
		filepath.Join(dir, "app/auth/auth.go"): "row.HeroID",
	} {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), want) {
			t.Errorf("%s has no %q", filepath.Base(path), want)
		}
	}
}
