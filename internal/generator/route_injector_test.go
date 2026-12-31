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

	mainGoPath := filepath.Join(tmpDir, "cmd", "testapp", "main.go")
	if err := os.MkdirAll(filepath.Dir(mainGoPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainGoPath, []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("Failed to write test main.go: %v", err)
	}

	// Test injecting a route
	route := RouteInfo{
		Path:        "/users",
		HandlerCall: "users.Handler(queries)",
		ImportPath:  "testapp/app/users",
	}

	if err := ReadApp(tmpDir).addRoute(route); err != nil {
		t.Fatalf("addRoute failed: %v", err)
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

	mainGoPath := filepath.Join(tmpDir, "cmd", "testapp", "main.go")
	if err := os.MkdirAll(filepath.Dir(mainGoPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainGoPath, []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("Failed to write test main.go: %v", err)
	}

	// Try to inject the same route again
	route := RouteInfo{
		Path:        "/users",
		HandlerCall: "users.Handler(queries)",
		ImportPath:  "testapp/app/users",
	}

	if err := ReadApp(tmpDir).addRoute(route); err != nil {
		t.Fatalf("addRoute failed: %v", err)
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

	mainGoPath := filepath.Join(tmpDir, "cmd", "testapp", "main.go")
	if err := os.MkdirAll(filepath.Dir(mainGoPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainGoPath, []byte(mainGoContent), 0644); err != nil {
		t.Fatalf("Failed to write test main.go: %v", err)
	}

	// Test injecting a view route (no queries parameter)
	route := RouteInfo{
		Path:        "/counter",
		HandlerCall: "counter.Handler()",
		ImportPath:  "testapp/app/counter",
	}

	if err := ReadApp(tmpDir).addRoute(route); err != nil {
		t.Fatalf("addRoute failed: %v", err)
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

// TestUpdateTestFileForAuth_TwoFiles: a package gets the function signIn one time. A test in a
// package with a different signIn stays as it is.
func TestUpdateTestFileForAuth_TwoFiles(t *testing.T) {
	const src = "package posts\n\nimport (\n\t\"testing\"\n\n\t\"github.com/gorilla/websocket\"\n)\n\nfunc TestX(t *testing.T) {\n\tserverURL, serverLogs := start(t)\n\tdialer := websocket.Dialer{}\n}\n"
	external := strings.Replace(src, "package posts", "package posts_test", 1)
	config := &AuthConfig{TableName: "users", EnablePassword: true}
	dir := t.TempDir()
	for _, file := range [][2]string{{"a_test.go", src}, {"b_test.go", strings.Replace(src, "TestX", "TestY", 1)}, {"c_test.go", external}} {
		writeFile(t, dir, file[0], file[1])
	}
	for _, name := range []string{"a_test.go", "b_test.go", "c_test.go"} {
		if err := updateTestFileForAuth(filepath.Join(dir, name), config); err != nil {
			t.Fatal(err)
		}
		got := readFile(t, dir, name)
		functions := strings.Count(got, "\nfunc signIn(")
		if !strings.Contains(got, "Jar: signIn(") || functions != strings.Count(got, "net/http/cookiejar") || functions == 1 != (name != "b_test.go") {
			t.Errorf("%s has the function %d times:\n%s", name, functions, got)
		}
	}

	writeFile(t, dir, "own/a_test.go", src)
	writeFile(t, dir, "own/help_test.go", "package posts\n\nfunc signIn() {}\n")
	err := updateTestFileForAuth(filepath.Join(dir, "own", "a_test.go"), config)
	if err == nil || !strings.Contains(err.Error(), "help_test.go has a signIn of its own") || readFile(t, dir, "own/a_test.go") != src {
		t.Errorf("lvt changed the test, error %v", err)
	}
}
