package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInjectRoute(t *testing.T) {
	// Create temp directory
	tmpDir := t.TempDir()

	// Create a sample main.go
	mainGoContent := `package main

import (
	"log"
	"net/http"
	"os"

	"testapp/database"
	e2etest "github.com/livetemplate/lvt/testing"
)

func main() {
	log.Println("testapp starting...")

	// Initialize database
	dbPath := getDBPath()
	queries, err := database.InitDB(dbPath)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer database.CloseDB()

	// Serve client library (development only - use CDN in production)
	http.HandleFunc("/livetemplate-client.js", e2etest.ServeClientLibrary)

	// TODO: Add routes here
	// Example: http.Handle("/users", users.Handler(queries))

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("Server starting on http://localhost:%s", port)

	err = http.ListenAndServe(":"+port, nil)
	if err != nil {
		log.Fatalf("Server failed to start: %v", err)
	}
}

func getDBPath() string {
	if os.Getenv("TEST_MODE") == "1" {
		return ":memory:"
	}
	return "app.db"
}
`

	mainGoPath := filepath.Join(tmpDir, "main.go")
	if err := os.WriteFile(mainGoPath, []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("Failed to write test main.go: %v", err)
	}

	// Test injecting a route
	route := RouteInfo{
		Path:        "/users",
		PackageName: "users",
		HandlerCall: "users.Handler(queries)",
		ImportPath:  "testapp/app/users",
	}

	if err := InjectRoute(mainGoPath, route); err != nil {
		t.Fatalf("InjectRoute failed: %v", err)
	}

	// Read result
	result, err := os.ReadFile(mainGoPath)
	if err != nil {
		t.Fatalf("Failed to read result: %v", err)
	}

	resultStr := string(result)

	// Debug: print result
	t.Logf("Result file contents:\n%s", resultStr)

	// Verify import was added
	if !strings.Contains(resultStr, `"testapp/app/users"`) {
		t.Error("Import was not added")
	}

	// Verify route was added
	if !strings.Contains(resultStr, `http.Handle("/users", users.Handler(queries))`) {
		t.Error("Route was not added")
	}

	// Verify route is in correct location (after TODO)
	lines := strings.Split(resultStr, "\n")
	todoIndex := -1
	routeIndex := -1
	for i, line := range lines {
		if strings.Contains(line, "TODO: Add routes here") {
			todoIndex = i
		}
		if strings.Contains(line, `http.Handle("/users"`) {
			routeIndex = i
		}
	}

	if todoIndex == -1 {
		t.Error("TODO comment not found")
	}
	if routeIndex == -1 {
		t.Error("Route not found")
	}
	if routeIndex <= todoIndex {
		t.Error("Route should be after TODO comment")
	}

	t.Log("✅ Route injection successful")
}

func TestInjectRoute_Idempotent(t *testing.T) {
	tmpDir := t.TempDir()

	mainGoContent := `package main

import (
	"log"
	"net/http"
	"os"

	"testapp/database"
	"testapp/app/users"
	e2etest "github.com/livetemplate/lvt/testing"
)

func main() {
	log.Println("testapp starting...")

	dbPath := getDBPath()
	queries, err := database.InitDB(dbPath)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer database.CloseDB()

	http.HandleFunc("/livetemplate-client.js", e2etest.ServeClientLibrary)

	// TODO: Add routes here
	// Example: http.Handle("/users", users.Handler(queries))
	http.Handle("/users", users.Handler(queries))

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("Server starting on http://localhost:%s", port)

	err = http.ListenAndServe(":"+port, nil)
	if err != nil {
		log.Fatalf("Server failed to start: %v", err)
	}
}

func getDBPath() string {
	if os.Getenv("TEST_MODE") == "1" {
		return ":memory:"
	}
	return "app.db"
}
`

	mainGoPath := filepath.Join(tmpDir, "main.go")
	if err := os.WriteFile(mainGoPath, []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("Failed to write test main.go: %v", err)
	}

	// Try to inject the same route again
	route := RouteInfo{
		Path:        "/users",
		PackageName: "users",
		HandlerCall: "users.Handler(queries)",
		ImportPath:  "testapp/app/users",
	}

	if err := InjectRoute(mainGoPath, route); err != nil {
		t.Fatalf("InjectRoute failed: %v", err)
	}

	// Read result
	result, err := os.ReadFile(mainGoPath)
	if err != nil {
		t.Fatalf("Failed to read result: %v", err)
	}

	t.Logf("Result after second injection:\n%s", string(result))

	// Count occurrences of the route (excluding comments)
	lines := strings.Split(string(result), "\n")
	count := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		if strings.Contains(line, `http.Handle("/users", users.Handler(queries))`) {
			count++
		}
	}
	if count != 1 {
		t.Errorf("Expected route to appear exactly once (excluding comments), got %d occurrences", count)
	}

	t.Log("✅ Route injection is idempotent")
}

func TestInjectRoute_ViewHandler(t *testing.T) {
	tmpDir := t.TempDir()

	mainGoContent := `package main

import (
	"log"
	"net/http"
	"os"

	"testapp/database"
	e2etest "github.com/livetemplate/lvt/testing"
)

func main() {
	log.Println("testapp starting...")

	dbPath := getDBPath()
	queries, err := database.InitDB(dbPath)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer database.CloseDB()

	http.HandleFunc("/livetemplate-client.js", e2etest.ServeClientLibrary)

	// TODO: Add routes here

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("Server starting on http://localhost:%s", port)

	err = http.ListenAndServe(":"+port, nil)
	if err != nil {
		log.Fatalf("Server failed to start: %v", err)
	}
}

func getDBPath() string {
	if os.Getenv("TEST_MODE") == "1" {
		return ":memory:"
	}
	return "app.db"
}
`

	mainGoPath := filepath.Join(tmpDir, "main.go")
	if err := os.WriteFile(mainGoPath, []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("Failed to write test main.go: %v", err)
	}

	// Test injecting a view route (no queries parameter)
	route := RouteInfo{
		Path:        "/counter",
		PackageName: "counter",
		HandlerCall: "counter.Handler()",
		ImportPath:  "testapp/app/counter",
	}

	if err := InjectRoute(mainGoPath, route); err != nil {
		t.Fatalf("InjectRoute failed: %v", err)
	}

	result, err := os.ReadFile(mainGoPath)
	if err != nil {
		t.Fatalf("Failed to read result: %v", err)
	}

	resultStr := string(result)

	// Verify import was added
	if !strings.Contains(resultStr, `"testapp/app/counter"`) {
		t.Error("Import was not added")
	}

	// Verify route was added
	if !strings.Contains(resultStr, `http.Handle("/counter", counter.Handler())`) {
		t.Error("Route was not added")
	}

	t.Log("✅ View handler route injection successful")
}

// TestUpdateTestFileForAuth_OldTest updates a test that an older lvt wrote. It
// starts the server itself and has some of the imports already.
func TestUpdateTestFileForAuth_OldTest(t *testing.T) {
	const old = `package posts

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"

	"github.com/gorilla/websocket"
)

func TestPostsWebSocket(t *testing.T) {
	serverURL := fmt.Sprintf("http://localhost:%d", 1234)
	serverLogs := &bytes.Buffer{}
	if resp, err := http.Get(serverURL); err == nil {
		resp.Body.Close()
	}
	dialer := websocket.Dialer{}
	_, _, _ = dialer.Dial("ws://localhost:1234/posts", nil)
	t.Log(serverLogs.String())
}
`
	path := filepath.Join(t.TempDir(), "posts_test.go")
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	config := &AuthConfig{TableName: "users", EnablePassword: true}
	var first string
	for range 2 { // the second time changes nothing
		if err := updateTestFileForAuth(path, config); err != nil {
			t.Fatal(err)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if first == "" {
			first = string(content)
		} else if first != string(content) {
			t.Errorf("the second update changed the file:\n%s", content)
		}
	}
	for want, n := range map[string]int{
		"websocket.Dialer{Jar: signIn(t, serverURL, serverLogs)}": 1,
		`"fmt"`: 1, `"net/http"`: 1, `"net/http/cookiejar"`: 1, `"net/url"`: 1, `"regexp"`: 0,
		`"lvt-action": {"Register"}`: 1, `"users_token"`: 1, "openLink": 0,
	} {
		if got := strings.Count(first, want); got != n {
			t.Errorf("%s: %d times, want %d, in:\n%s", want, got, n, first)
		}
	}
}

// TestInjectRoute_LivePage puts a page into livePage, if main.go has it. The
// sign-in then goes around livePage, and a second run changes nothing.
func TestInjectRoute_LivePage(t *testing.T) {
	const before = `package main

import (
	"net/http"

	"testapp/database"
)

func main() {
	_, err := database.InitDB(dbPath)

	// TODO: Add routes here
}

func livePage(h http.Handler) http.Handler { return h }
`
	root := t.TempDir()
	mainGo := filepath.Join(root, "cmd", "testapp", "main.go")
	if err := os.MkdirAll(filepath.Dir(mainGo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainGo, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	inject := func() string {
		t.Helper()
		for path, call := range map[string]string{
			"/posts": "posts.Handler(queries)", "/items": "items.Handler(queries)", "/board": "board.Handler()",
			"/auth": "auth.Handler(queries)", "/auth/logout": "auth.LogoutHandler(queries)",
		} {
			if err := InjectRoute(mainGo, RouteInfo{Path: path, HandlerCall: call, ImportPath: "testapp/app/x"}); err != nil {
				t.Fatal(err)
			}
		}
		src, err := os.ReadFile(mainGo)
		if err != nil {
			t.Fatal(err)
		}
		return string(src)
	}
	protect := func(name string) {
		t.Helper()
		if err := ProtectResources(root, "User", []ResourceEntry{{Name: name, Path: "/" + strings.ToLower(name), Type: "resource"}}); err != nil {
			t.Fatal(err)
		}
	}
	inject()
	protect("Posts")
	once := inject()
	for _, want := range []string{
		`http.Handle("/posts", authController.RequireAuth(livePage(posts.Handler(queries))))`,
		`http.Handle("/items", livePage(items.Handler(queries)))`,
		`http.Handle("/board", livePage(board.Handler()))`,
		`http.Handle("/auth", livePage(auth.Handler(queries)))`,
		`http.Handle("/auth/logout", auth.LogoutHandler(queries))`,
	} {
		if n := strings.Count(once, want+"\n"); n != 1 {
			t.Errorf("main.go has %d times %s\n%s", n, want, once)
		}
	}
	protect("Posts")
	if again := inject(); again != once {
		t.Errorf("a second run changed main.go:\n%s", again)
	}

	if err := os.WriteFile(mainGo, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	inject()
	if err := WrapExistingRoutesWithAuth(mainGo, "User"); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"queries, err := database.InitDB",
		`http.Handle("/posts", authController.RequireAuth(livePage(posts.Handler(queries))))`,
		`http.Handle("/items", authController.RequireAuth(livePage(items.Handler(queries))))`,
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("main.go has no %s\n%s", want, src)
		}
	}
}
