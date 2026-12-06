package e2e_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// lvtBinary builds the lvt CLI of this checkout once, for the tests that
// need it, next to appBinary (set in TestMain).
var lvtBinary = sync.OnceValues(func() (string, error) {
	bin := filepath.Join(filepath.Dir(appBinary), "lvt")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build lvt: %v\n%s", err, out)
	}
	return bin, nil
})

// newStarter runs `lvt new todos --pocketbase` in a temp dir, against this
// checkout of lvtpb, and returns the app dir.
func newStarter(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	lvt, err := lvtBinary()
	if err != nil {
		t.Fatal(err)
	}
	lvtpbDir, _ := filepath.Abs("..")
	cmd := exec.Command(lvt, "new", "todos", "--pocketbase")
	cmd.Dir = tmp
	cmd.Env = append(os.Environ(), "GOWORK=off", "LVT_LVTPB_DIR="+lvtpbDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("lvt new: %v\n%s", err, out)
	}
	return filepath.Join(tmp, "todos")
}

func goCmd(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=auto")
	return cmd
}

// TestStarter_FirstRun: `lvt new todos --pocketbase` then `go run . serve`
// gives a live page. A collection made in the dashboard lists live at
// /<name>, and go run writes its migration into pb_migrations/ (S1, S2).
func TestStarter_FirstRun(t *testing.T) {
	app := newStarter(t)
	if out, err := goCmd(t, app, "run", ".", "superuser", "upsert", admin, adminPw).CombinedOutput(); err != nil {
		t.Fatalf("superuser upsert: %v\n%s", err, out)
	}
	port, _ := e2etest.GetFreePort()
	s := runApp(t, goCmd(t, app, "run", ".", "serve", fmt.Sprintf("--http=0.0.0.0:%d", port)), port)

	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/")),
		e2etest.WaitForText(`h1`, "todos", 10*time.Second),
		waitReady(),
	); err != nil {
		t.Fatal(err)
	}

	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	s.api(t, http.MethodPost, "/api/collections", adminTok, map[string]any{
		"name": "tasks", "type": "base", "listRule": "", "viewRule": "",
		"fields": []map[string]any{{"name": "title", "type": "text"}},
	})
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/tasks")),
		chromedp.WaitVisible(`table`, chromedp.ByQuery),
		waitReady(),
	); err != nil {
		t.Fatal(err)
	}
	s.api(t, http.MethodPost, "/api/collections/tasks/records", adminTok, map[string]any{"title": "first-task"})
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`table`, "first-task", 10*time.Second)); err != nil {
		t.Fatal(err)
	}

	migrations, _ := filepath.Glob(filepath.Join(app, "pb_migrations", "*_created_tasks.go"))
	if len(migrations) != 1 {
		entries, _ := os.ReadDir(filepath.Join(app, "pb_migrations"))
		t.Errorf("want one tasks migration in pb_migrations, got %v", entries)
	}
}

// TestStarter_BuildRuns: `go build` gives one binary that serves its pages
// from anywhere, with no pages/ folder beside it (S8).
func TestStarter_BuildRuns(t *testing.T) {
	app := newStarter(t)
	elsewhere := t.TempDir()
	bin := filepath.Join(elsewhere, "todos")
	if out, err := goCmd(t, app, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	port, _ := e2etest.GetFreePort()
	cmd := exec.Command(bin, "serve", fmt.Sprintf("--http=0.0.0.0:%d", port), "--dir="+filepath.Join(elsewhere, "pb_data"))
	cmd.Dir = elsewhere
	s := runApp(t, cmd, port)

	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/")),
		e2etest.WaitForText(`h1`, "todos", 10*time.Second),
		waitReady(),
	); err != nil {
		t.Fatal(err)
	}
	if html := bodyHTML(t, b.ctx); !strings.Contains(html, `href="/signup"`) {
		t.Errorf("index page:\n%s", html)
	}
}

// TestStarter_AgentsFile follows the starter's AGENTS.md as an agent would:
// its migration makes tasks, `lvt gen page tasks` writes the page, two users
// sign up and each sees only their own tasks, and a REST edit reaches the
// open page (S9).
func TestStarter_AgentsFile(t *testing.T) {
	app := newStarter(t)
	guide, err := os.ReadFile(filepath.Join(app, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile("(?s)```go\n// (pb_migrations/[^\n]+\\.go)\n(.*?)```").FindAllSubmatch(guide, -1)
	if len(blocks) != 1 {
		t.Fatalf("AGENTS.md has %d ```go blocks that start with // pb_migrations/<file>.go, want 1", len(blocks))
	}
	m := blocks[0]
	if err := os.WriteFile(filepath.Join(app, string(m[1])), m[2], 0o644); err != nil {
		t.Fatal(err)
	}
	lvt, err := lvtBinary()
	if err != nil {
		t.Fatal(err)
	}
	gen := exec.Command(lvt, "gen", "page", "tasks")
	gen.Dir = app
	gen.Env = append(os.Environ(), "GOTOOLCHAIN=auto")
	if out, err := gen.CombinedOutput(); err != nil || !strings.Contains(string(out), "wrote pages/tasks.tmpl") {
		t.Fatalf("lvt gen page tasks: %v\n%s", err, out)
	}
	if out, err := goCmd(t, app, "run", ".", "superuser", "upsert", admin, adminPw).CombinedOutput(); err != nil {
		t.Fatalf("superuser upsert: %v\n%s", err, out)
	}
	port, _ := e2etest.GetFreePort()
	s := runApp(t, goCmd(t, app, "run", ".", "serve", fmt.Sprintf("--http=0.0.0.0:%d", port)), port)

	alloc := startChrome(t)
	ab, bb := newBrowser(t, alloc), newBrowser(t, alloc)
	for _, u := range []struct {
		b            *browser
		email, title string
	}{{ab, "ann@example.com", "ann-task"}, {bb, "ben@example.com", "ben-task"}} {
		if err := chromedp.Run(u.b.ctx,
			signUp(s, u.email, "password-123"),
			chromedp.WaitVisible(`[data-testid="auth-email"]`, chromedp.ByQuery),
			chromedp.Navigate(chromeURL(s, "/tasks")),
			chromedp.WaitVisible(`#tasks`, chromedp.ByQuery),
			waitReady(),
			chromedp.SendKeys(`#add input[name="title"]`, u.title, chromedp.ByQuery),
			chromedp.Click(`#add button[name="create"]`, chromedp.ByQuery),
			chromedp.WaitVisible(fmt.Sprintf(`#tasks input[value=%q]`, u.title), chromedp.ByQuery),
		); err != nil {
			t.Fatalf("%s: %v", u.email, err)
		}
	}
	if html := bodyHTML(t, ab.ctx); strings.Contains(html, "ben-task") {
		t.Errorf("ann's page shows ben's task:\n%s", html)
	}
	if html := bodyHTML(t, bb.ctx); strings.Contains(html, "ann-task") {
		t.Errorf("ben's page shows ann's task:\n%s", html)
	}
	bb.assertNoFrame(t, "tab1", "ann-task")

	// The update rule keeps a task with its owner.
	annTok, _ := s.signInAPI(t, "users", "ann@example.com", "password-123")
	_, benID := s.signInAPI(t, "users", "ben@example.com", "password-123")
	ann := s.api(t, http.MethodGet, "/api/collections/tasks/records", annTok, nil)["items"].([]any)
	if len(ann) != 1 {
		t.Fatalf("ann's tasks over REST: %v", ann)
	}
	annTask := ann[0].(map[string]any)["id"].(string)
	req, _ := http.NewRequest(http.MethodPatch, s.url("/api/collections/tasks/records/"+annTask),
		strings.NewReader(fmt.Sprintf(`{"owner":%q}`, benID)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", annTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusNotFound {
		t.Errorf("ann's PATCH of owner: status %d, want a refusal (400 or 404)", resp.StatusCode)
	}
	if got := s.api(t, http.MethodGet, "/api/collections/tasks/records/"+annTask, annTok, nil)["owner"]; got == benID {
		t.Errorf("ann gave her task to ben")
	}

	// "Check your work", step 3: a REST edit reaches the open page.
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	s.api(t, http.MethodPatch, "/api/collections/tasks/records/"+annTask, adminTok, map[string]any{"title": "ann-changed"})
	if err := chromedp.Run(ab.ctx,
		chromedp.WaitVisible(`#tasks input[value="ann-changed"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if log := s.log.String(); strings.Contains(log, "lvtpb:") {
		t.Errorf("the server log has lvtpb warnings:\n%s", log)
	}
}
