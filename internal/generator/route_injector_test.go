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

// TestInjectRoute_InMiddleware: the sign-in goes around the middleware of the app, and a
// second run changes nothing.
func TestInjectRoute_InMiddleware(t *testing.T) {
	const before = `package main

import (
	"net/http"

	"testapp/database"
)

func main() {
	_, err := database.InitDB(dbPath)

	// TODO: Add routes here
}
`
	root := t.TempDir()
	mainGo := filepath.Join(root, "cmd", "testapp", "main.go")
	if err := os.MkdirAll(filepath.Dir(mainGo), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(src string) {
		t.Helper()
		if err := os.WriteFile(mainGo, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		src, err := os.ReadFile(mainGo)
		if err != nil {
			t.Fatal(err)
		}
		return string(src)
	}
	inject := func() {
		t.Helper()
		for path, call := range map[string]string{
			"/posts": "posts.Handler(queries)", "/items": "items.Handler(queries)", "/board": "board.Handler()",
			"/auth": "auth.Handler(queries)",
		} {
			if err := InjectRoute(mainGo, RouteInfo{Path: path, HandlerCall: call, ImportPath: "testapp/app/x"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	protect := func(name string) {
		t.Helper()
		if err := ProtectResources(root, "User", []ResourceEntry{{Name: name, Path: "/" + strings.ToLower(name), Type: "resource"}}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(lines ...string) {
		t.Helper()
		for _, line := range lines {
			if n := strings.Count(read(), "\t"+line+"\n"); n != 1 {
				t.Errorf("main.go has %d times %s\n%s", n, line, read())
			}
		}
	}
	write(before)
	inject()
	write(strings.Replace(read(), "posts.Handler(queries)", "slow(limit(posts.Handler(queries)))", 1))
	mine := read()

	protect("Posts")
	protect("Items")
	want(`http.Handle("/posts", authController.RequireAuth(slow(limit(posts.Handler(queries)))))`,
		`http.Handle("/items", authController.RequireAuth(items.Handler(queries)))`,
		`http.Handle("/board", board.Handler())`)
	once := read()
	inject()
	protect("Posts")
	protect("Items")
	if again := read(); again != once {
		t.Errorf("a second run changed main.go:\n%s", again)
	}

	// lvt cannot change this route, and must say so.
	write(strings.Replace(mine, "slow(limit(posts.Handler(queries)))", "postsPage", 1))
	err := ProtectResources(root, "User", []ResourceEntry{{Name: "Posts", Path: "/posts", Type: "resource"}, {Name: "Items", Path: "/items", Type: "resource"}})
	if err == nil || !strings.HasSuffix(err.Error(), " /posts") {
		t.Errorf("protect gave %v, want an error with /posts only", err)
	}
	want(`http.Handle("/items", authController.RequireAuth(items.Handler(queries)))`)

	wrapAll := func() {
		t.Helper()
		if err := WrapExistingRoutesWithAuth(mainGo, "User"); err != nil {
			t.Fatal(err)
		}
		want(`http.Handle("/posts", authController.RequireAuth(slow(limit(posts.Handler(queries)))))`,
			`http.Handle("/items", authController.RequireAuth(items.Handler(queries)))`)
	}
	write(mine)
	wrapAll()

	// A comment is not a route, and protects nothing.
	comment := func(line string) string { return strings.Replace(mine, "\t// TODO", "\t// "+line+"\n\t// TODO", 1) }
	open, protected := `http.Handle("/items", items.Handler(queries))`, `http.Handle("/items", authController.RequireAuth(items.Handler(queries)))`
	for _, line := range []string{open, protected} {
		write(comment(line))
		wrapAll()
		write(comment(line))
		protect("Items")
		want("// "+line, protected)

		write(strings.Replace(comment(line), "\t"+open, "\thttp.Handle(\"/items\", itemsPage)", 1))
		if err := ProtectResources(root, "User", []ResourceEntry{{Name: "Items", Path: "/items", Type: "resource"}}); err == nil {
			t.Errorf("no error, but only a comment has the route:\n%s", read())
		}
	}

	// A resource with detail pages has two routes. An older lvt protected only the first.
	for _, first := range []string{open, protected} {
		write(strings.Replace(comment("detail pages"), "\t"+open, "\t"+first+"\n\thttp.Handle(\"/items/\", items.Handler(queries))", 1))
		protect("Items")
		want(protected, `http.Handle("/items/", authController.RequireAuth(items.Handler(queries)))`)
	}
}
