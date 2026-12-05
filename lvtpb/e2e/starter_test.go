package e2e_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// newStarter runs `lvt new todos --pocketbase` in a temp dir, against this
// checkout of lvtpb, and returns the app dir.
func newStarter(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	lvt := filepath.Join(tmp, "lvt")
	if out, err := goCmd(t, "../..", "build", "-o", lvt, ".").CombinedOutput(); err != nil {
		t.Fatalf("build lvt: %v\n%s", err, out)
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
