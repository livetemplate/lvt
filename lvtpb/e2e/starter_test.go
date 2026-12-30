package e2e_test

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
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
// from anywhere, with no pages/ folder beside it (S8). The binary is not
// in development mode, so it serves no dashboard and makes no first
// superuser, and it takes its app URL from the environment as the
// starter's AGENTS.md shows.
func TestStarter_BuildRuns(t *testing.T) {
	app := newStarter(t)
	mainGo := filepath.Join(app, "main.go")
	src, err := os.ReadFile(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	const register = "\tlvtpb.Register(app, lvtpb.Config{Pages: pages})"
	const logImport, pbImport = "\t\"log\"\n", "\t\"ganigeorgiev.com/pocketbase/pocketbase\"\n"
	for _, want := range []string{register, logImport, pbImport} {
		if !strings.Contains(string(src), want) {
			t.Fatalf("main.go has no %q", want)
		}
	}
	withSettings := strings.NewReplacer(
		register, agentsBlock(t, app, "go", `os.Getenv("APP_URL")`)+register,
		logImport, logImport+"\t\"os\"\n",
		pbImport, pbImport+"\t\"ganigeorgiev.com/pocketbase/pocketbase/core\"\n",
	).Replace(string(src))
	if err := os.WriteFile(mainGo, []byte(withSettings), 0o644); err != nil {
		t.Fatal(err)
	}

	elsewhere := t.TempDir()
	bin := filepath.Join(elsewhere, "todos")
	if out, err := goCmd(t, app, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	port, _ := e2etest.GetFreePort()
	// PocketBase takes a binary whose path starts with the temp folder for
	// one that go run built, and turns development mode on. A relative
	// path starts it as a server starts its binary.
	cmd := exec.Command("./todos", "serve", fmt.Sprintf("--http=0.0.0.0:%d", port), "--dir="+filepath.Join(elsewhere, "pb_data"))
	cmd.Dir = elsewhere
	cmd.Env = append(os.Environ(), "APP_URL=https://todos.example")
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

	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/_/")),
		chromedp.WaitVisible(`[data-testid="not-found"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("the built binary serves the dashboard: %v\n%s", err, bodyHTML(t, b.ctx))
	}
	if code, body := signInStatus(t, s, "_superusers", admin, adminPw); code != http.StatusNotFound {
		t.Errorf("superuser sign-in: %d %s, want 404", code, body)
	}
	log := s.log.String()
	if !strings.Contains(log, "Dashboard: off") {
		t.Errorf("the start message does not say that the dashboard is off:\n%s", log)
	}
	if strings.Contains(log, "pbinstall") {
		t.Errorf("the server made a first superuser and logged its link:\n%s", log)
	}

	// An https:// app URL gives the sign-in cookie the Secure flag.
	form := url.Values{"email": {"ann@example.com"}, "password": {"password-123"}, "passwordConfirm": {"password-123"}, "sign-up": {""}}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.PostForm(s.url("/signup"), form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var auth *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "pb_auth" {
			auth = c
		}
	}
	if auth == nil || !auth.Secure {
		t.Errorf("sign-up answered %d with the cookie %+v, want pb_auth with the Secure flag", resp.StatusCode, auth)
	}

	// A server that starts its binary from the temp folder turns
	// development mode off with --dev=false.
	tempPort, _ := e2etest.GetFreePort()
	inTemp := runApp(t, exec.Command(bin, "serve", "--dev=false", fmt.Sprintf("--http=0.0.0.0:%d", tempPort), "--dir="+filepath.Join(elsewhere, "pb_data_temp")), tempPort)
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(inTemp, "/_/")),
		chromedp.WaitVisible(`[data-testid="not-found"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("the binary in the temp folder serves the dashboard with --dev=false: %v\n%s", err, bodyHTML(t, b.ctx))
	}
	if log := inTemp.log.String(); !strings.Contains(log, "Dashboard: off") || strings.Contains(log, "pbinstall") {
		t.Errorf("the start message of the binary in the temp folder:\n%s", log)
	}
}

// agentsBlock returns the first code block of the starter's AGENTS.md in
// lang whose text contains want.
func agentsBlock(t *testing.T, app, lang, want string) string {
	t.Helper()
	guide, err := os.ReadFile(filepath.Join(app, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile("(?s)```"+lang+"\n(.*?)```").FindAllStringSubmatch(string(guide), -1) {
		if strings.Contains(m[1], want) {
			return m[1]
		}
	}
	t.Fatalf("AGENTS.md has no ```%s block with %q", lang, want)
	return ""
}

// addMigration writes the AGENTS.md migration whose file name ends in
// suffix into the app, at the path in its first line.
func addMigration(t *testing.T, app, suffix string) {
	t.Helper()
	block := agentsBlock(t, app, "go", suffix+"\n")
	path, _, _ := strings.Cut(strings.TrimPrefix(block, "// "), "\n")
	if !strings.HasPrefix(path, "pb_migrations/") {
		t.Fatalf("the block with %s starts with %q, want // pb_migrations/<file>.go", suffix, path)
	}
	if err := os.WriteFile(filepath.Join(app, path), []byte(block), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestStarter_AgentsFileAccounts follows the starter's AGENTS.md to make
// sign-in need a verified email and to show each task's owner: its two
// migrations, its Expand query in main.go and its page snippet (M3).
func TestStarter_AgentsFileAccounts(t *testing.T) {
	app := newStarter(t)
	addMigration(t, app, "_tasks.go")
	addMigration(t, app, "_users_verified.go")
	mainGo := filepath.Join(app, "main.go")
	src, err := os.ReadFile(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	const register = "lvtpb.Register(app, lvtpb.Config{Pages: pages})"
	if !strings.Contains(string(src), register) {
		t.Fatalf("main.go has no %q", register)
	}
	query := strings.TrimSpace(agentsBlock(t, app, "go", ".Expand("))
	if err := os.WriteFile(mainGo, []byte(strings.Replace(string(src), register, query, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	page := `{{define "title"}}Board{{end}}{{define "page"}}<ul id="board">` + agentsBlock(t, app, "html", ".expand") + `</ul>{{end}}`
	if err := os.WriteFile(filepath.Join(app, "pages", "board.tmpl"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := goCmd(t, app, "run", ".", "superuser", "upsert", admin, adminPw).CombinedOutput(); err != nil {
		t.Fatalf("superuser upsert: %v\n%s", err, out)
	}
	port, _ := e2etest.GetFreePort()
	s := runApp(t, goCmd(t, app, "run", ".", "serve", fmt.Sprintf("--http=0.0.0.0:%d", port)), port)
	b := newBrowser(t, startChrome(t))

	const ann, annPw = "ann@example.com", "password-123"
	if err := chromedp.Run(b.ctx, signUp(s, ann, annPw),
		e2etest.WaitForText(`body`, "Verify your email to sign in", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="auth-email"`) {
		t.Fatalf("signed in before the email is verified:\n%s", html)
	}

	// The starter sends no real email, so a superuser stands in for the
	// emailed link, and gives Ann a name.
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	annID := s.user(t, ann)["id"].(string)
	s.api(t, http.MethodPatch, "/api/collections/users/records/"+annID, adminTok, map[string]any{"verified": true, "name": "Ann Lee"})
	annTok, _ := s.signInAPI(t, "users", ann, annPw)
	s.api(t, http.MethodPost, "/api/collections/tasks/records", annTok, map[string]any{"title": "ann-task", "owner": annID})

	if err := signIn(b.ctx, s, ann, annPw); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/board")),
		e2etest.WaitForText(`#board`, "ann-task · Ann Lee", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}

	// A rename reaches the open page.
	s.api(t, http.MethodPatch, "/api/collections/users/records/"+annID, adminTok, map[string]any{"name": "Ann Park"})
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#board`, "Ann Park", 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if log := s.log.String(); strings.Contains(log, "lvtpb:") {
		t.Errorf("the server log has lvtpb warnings:\n%s", log)
	}
}

// TestStarter_AgentsFilePaging follows the starter's AGENTS.md to a list
// shown a page at a time: its tasks migration, its PageSize query in
// main.go and its page snippet (M4).
func TestStarter_AgentsFilePaging(t *testing.T) {
	app := newStarter(t)
	addMigration(t, app, "_tasks.go")
	mainGo := filepath.Join(app, "main.go")
	src, err := os.ReadFile(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	const register = "lvtpb.Register(app, lvtpb.Config{Pages: pages})"
	if !strings.Contains(string(src), register) {
		t.Fatalf("main.go has no %q", register)
	}
	query := strings.TrimSpace(agentsBlock(t, app, "go", ".PageSize("))
	if err := os.WriteFile(mainGo, []byte(strings.Replace(string(src), register, query, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	page := `{{define "title"}}Recent{{end}}{{define "page"}}` + agentsBlock(t, app, "html", ".MoreURL") + `{{end}}`
	if err := os.WriteFile(filepath.Join(app, "pages", "recent.tmpl"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	port, _ := e2etest.GetFreePort()
	s := runApp(t, goCmd(t, app, "run", ".", "serve", fmt.Sprintf("--http=0.0.0.0:%d", port)), port)
	b := newBrowser(t, startChrome(t))
	const ann, annPw = "ann@example.com", "password-123"
	if err := chromedp.Run(b.ctx, signUp(s, ann, annPw),
		chromedp.WaitVisible(`[data-testid="auth-email"]`, chromedp.ByQuery)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	tok, id := s.signInAPI(t, "users", ann, annPw)
	for i := 1; i <= 25; i++ {
		s.api(t, http.MethodPost, "/api/collections/tasks/records", tok, map[string]any{"title": fmt.Sprintf("task %02d", i), "owner": id})
	}
	count := func(n int) chromedp.Action {
		return e2etest.WaitFor(fmt.Sprintf(`document.querySelectorAll("#recent li").length === %d`, n), 10*time.Second)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/recent")),
		waitReady(),
		count(20), // tasks made in the same millisecond tie on created, so no order check
		chromedp.Click(`#more`, chromedp.ByQuery),
		count(25),
		e2etest.WaitFor(`!document.querySelector("#more") && location.search === "?shown.recent=40"`, 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if log := s.log.String(); strings.Contains(log, "lvtpb:") {
		t.Errorf("the server log has lvtpb warnings:\n%s", log)
	}
}

// TestStarter_AgentsFile follows the starter's AGENTS.md as an agent would:
// its migration makes tasks, `lvt gen page tasks` writes the page, two users
// sign up and each sees only their own tasks, and a REST edit reaches the
// open page (S9).
func TestStarter_AgentsFile(t *testing.T) {
	app := newStarter(t)
	addMigration(t, app, "_tasks.go")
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

// TestStarter_AgentsFileGuests follows the starter's AGENTS.md to let
// visitors in without an account: its guests migration, its tickets
// controller, its main.go config and its page. Two visitors take numbers
// and each sees only their own.
func TestStarter_AgentsFileGuests(t *testing.T) {
	app := newStarter(t)
	addMigration(t, app, "_guests.go")
	controller := agentsBlock(t, app, "go", "SignInGuest(ctx)")
	if err := os.WriteFile(filepath.Join(app, "tickets.go"), []byte(strings.TrimPrefix(controller, "// tickets.go\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	mainGo := filepath.Join(app, "main.go")
	src, err := os.ReadFile(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	const register = "lvtpb.Register(app, lvtpb.Config{Pages: pages})"
	if !strings.Contains(string(src), register) {
		t.Fatalf("main.go has no %q", register)
	}
	config := strings.TrimSpace(agentsBlock(t, app, "go", "GuestCollection:"))
	withConfig := strings.Replace(string(src), register, config, 1)
	// The imports the guide names for the clean-up job.
	withConfig = strings.Replace(withConfig, "import (\n", "import (\n\t\"time\"\n\n\t\"ganigeorgiev.com/pocketbase/dbx\"\n\t\"ganigeorgiev.com/pocketbase/pocketbase/tools/types\"\n", 1)
	if err := os.WriteFile(mainGo, []byte(withConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	page := strings.TrimPrefix(agentsBlock(t, app, "html", "take-number"), "<!-- pages/tickets.tmpl -->\n")
	if err := os.WriteFile(filepath.Join(app, "pages", "tickets.tmpl"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	port, _ := e2etest.GetFreePort()
	s := runApp(t, goCmd(t, app, "run", ".", "serve", fmt.Sprintf("--http=0.0.0.0:%d", port)), port)
	alloc := startChrome(t)
	ana, ben := newBrowser(t, alloc), newBrowser(t, alloc)
	take := func(b *browser, want string) {
		t.Helper()
		// The page's first update draws the button again, and a click that
		// lands during it is lost.
		if err := chromedp.Run(b.ctx,
			chromedp.Navigate(chromeURL(s, "/tickets")),
			waitReady(),
			chromedp.WaitEnabled(`button[name="take-number"]`, chromedp.ByQuery),
			chromedp.Click(`button[name="take-number"]`, chromedp.ByQuery),
			e2etest.WaitForText(`#tickets`, want, 10*time.Second),
		); err != nil {
			t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
		}
	}
	take(ana, "A-1")
	take(ana, "A-2")
	take(ben, "A-1")
	if html := bodyHTML(t, ben.ctx); strings.Contains(html, "A-2") {
		t.Errorf("a guest sees another guest's ticket:\n%s", html)
	}
	if log := s.log.String(); strings.Contains(log, "lvtpb:") {
		t.Errorf("the server log has lvtpb warnings:\n%s", log)
	}
}

// TestStarter_AgentsFileRecordPage follows the starter's AGENTS.md to give
// each task its own page at /tasks/{id}: its tasks migration, its Required
// query and its page file. The owner sees the task there; another user and
// a made-up id get a 404.
func TestStarter_AgentsFileRecordPage(t *testing.T) {
	app := newStarter(t)
	addMigration(t, app, "_tasks.go")
	mainGo := filepath.Join(app, "main.go")
	src, err := os.ReadFile(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	const register = "lvtpb.Register(app, lvtpb.Config{Pages: pages})"
	if !strings.Contains(string(src), register) {
		t.Fatalf("main.go has no %q", register)
	}
	query := strings.TrimSpace(agentsBlock(t, app, "go", ".Required()"))
	if err := os.WriteFile(mainGo, []byte(strings.Replace(string(src), register, query, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	page := strings.TrimPrefix(agentsBlock(t, app, "html", "{{.Params.id}}"), "<!-- pages/tasks/{id}.tmpl -->\n")
	if err := os.MkdirAll(filepath.Join(app, "pages", "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "pages", "tasks", "{id}.tmpl"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := goCmd(t, app, "run", ".", "superuser", "upsert", admin, adminPw).CombinedOutput(); err != nil {
		t.Fatalf("superuser upsert: %v\n%s", err, out)
	}
	port, _ := e2etest.GetFreePort()
	s := runApp(t, goCmd(t, app, "run", ".", "serve", fmt.Sprintf("--http=0.0.0.0:%d", port)), port)
	alloc := startChrome(t)
	ann, ben := newBrowser(t, alloc), newBrowser(t, alloc)

	const annEmail, benEmail, pw = "ann@example.com", "ben@example.com", "password-123"
	for _, u := range []struct {
		b     *browser
		email string
	}{{ann, annEmail}, {ben, benEmail}} {
		if err := chromedp.Run(u.b.ctx, signUp(s, u.email, pw), chromedp.WaitVisible(`[data-testid="auth-email"]`, chromedp.ByQuery)); err != nil {
			t.Fatalf("%v\n%s", err, bodyHTML(t, u.b.ctx))
		}
	}
	annTok, annID := s.signInAPI(t, "users", annEmail, pw)
	task := s.api(t, http.MethodPost, "/api/collections/tasks/records", annTok, map[string]any{"title": "ann's task", "owner": annID})
	id := task["id"].(string)

	if err := chromedp.Run(ann.ctx,
		chromedp.Navigate(chromeURL(s, "/tasks/"+id)),
		e2etest.WaitForText(`#task-title`, "ann's task", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, ann.ctx))
	}
	for _, c := range []struct {
		b    *browser
		path string
	}{{ben, "/tasks/" + id}, {ann, "/tasks/nosuchid"}} {
		var code int64
		if err := chromedp.Run(c.b.ctx, chromedp.Navigate(chromeURL(s, c.path)),
			chromedp.Evaluate(`performance.getEntriesByType("navigation")[0].responseStatus`, &code)); err != nil {
			t.Fatal(err)
		}
		if code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", c.path, code)
		}
	}
	if log := s.log.String(); strings.Contains(log, "lvtpb:") {
		t.Errorf("the server log has lvtpb warnings:\n%s", log)
	}
}

// TestStarter_AgentsFileLanguages follows the starter's AGENTS.md to a
// German and English app: its embed line, its Register call and its message
// file. A German browser sees the app's text and the sign-in page in German.
func TestStarter_AgentsFileLanguages(t *testing.T) {
	app := newStarter(t)
	mainGo := filepath.Join(app, "main.go")
	src, err := os.ReadFile(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	const embed = "//go:embed pages\nvar embedded embed.FS"
	const register = "lvtpb.Register(app, lvtpb.Config{Pages: pages})"
	if !strings.Contains(text, embed) || !strings.Contains(text, register) {
		t.Fatalf("main.go lacks %q or %q", embed, register)
	}
	text = strings.Replace(text, embed, strings.TrimSpace(agentsBlock(t, app, "go", "go:embed pages locales")), 1)
	text = strings.Replace(text, register, strings.TrimSpace(agentsBlock(t, app, "go", "Languages:")), 1)
	if err := os.WriteFile(mainGo, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(app, "locales"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"de.json": agentsBlock(t, app, "json", "Willkommen"),
		"en.json": `{"welcome": "Welcome"}`,
	} {
		if err := os.WriteFile(filepath.Join(app, "locales", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	page := `{{define "title"}}Hello{{end}}{{define "page"}}<p id="welcome">{{.Text.welcome}}</p>{{end}}`
	if err := os.WriteFile(filepath.Join(app, "pages", "hello.tmpl"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	port, _ := e2etest.GetFreePort()
	s := runApp(t, goCmd(t, app, "run", ".", "serve", fmt.Sprintf("--http=0.0.0.0:%d", port)), port)
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		network.SetExtraHTTPHeaders(network.Headers{"Accept-Language": "de-DE"}),
		chromedp.Navigate(chromeURL(s, "/signin")),
		e2etest.WaitForText(`h1`, "Anmelden", 10*time.Second),
		chromedp.Navigate(chromeURL(s, "/hello")),
		e2etest.WaitForText(`#welcome`, "Willkommen", 10*time.Second),
		waitReady(),
		chromedp.Click(`[data-testid="lang-en"]`, chromedp.ByQuery),
		e2etest.WaitForText(`[data-testid="lang-en"][aria-pressed="true"]`, "en", 10*time.Second),
		e2etest.WaitForText(`#welcome`, "Welcome", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if log := s.log.String(); strings.Contains(log, "lvtpb:") {
		t.Errorf("the server log has lvtpb warnings:\n%s", log)
	}
}
