package e2e_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"os/exec"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// person is a browser's name. A headless Chrome can say that it is a program,
// and then its views do not count.
const person = "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Mobile Safari/537.36"

// TestStarter_Analytics follows "See how the app is used" of the starter's
// AGENTS.md. A visitor opens pages in each way that a browser has, and the
// owner's page shows the numbers that the guide promises, without a reload.
func TestStarter_Analytics(t *testing.T) {
	app := newStarter(t)
	guide, err := os.ReadFile(filepath.Join(app, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(guide), "## See how the app is used\n")
	code := regexp.MustCompile("(?s)```go\n(cfg := .*?)```").FindStringSubmatch(section)
	if code == nil {
		t.Fatal("AGENTS.md does not have the code")
	}
	main := filepath.Join(app, "main.go")
	source, err := os.ReadFile(main)
	if err != nil {
		t.Fatal(err)
	}
	const lvtpbImport, register = `"github.com/livetemplate/lvt/lvtpb"`, "\tlvtpb.Register(app, lvtpb.Config{Pages: pages})\n"
	if !strings.Contains(string(source), register) {
		t.Fatal("main.go does not have the line that the guide replaces")
	}
	edited := strings.Replace(string(source), lvtpbImport, lvtpbImport+"\n\t\"github.com/livetemplate/lvt/lvtpb/analytics\"\n\t\"ganigeorgiev.com/pocketbase/pocketbase/core\"", 1)
	edited = strings.Replace(edited, register, code[1], 1)
	pages := map[string]string{
		"home":  `<a href="/about" id="about">About</a>`,
		"about": `<a href="/home" id="home">Home</a> <a href="/about?tab=two" id="tab">Tab</a> <p id="shown">{{.QueryParams.tab}}</p>`,
	}
	for name, body := range pages {
		if err := os.WriteFile(filepath.Join(app, "pages", name+".tmpl"), []byte(`{{define "title"}}`+name+`{{end}}{{define "page"}}<h1>`+name+`</h1>`+body+`{{end}}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(main, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "todos")
	for _, args := range [][]string{{"mod", "tidy"}, {"build", "-o", bin, "."}} {
		if out, err := goCmd(t, app, args...).CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	data := filepath.Join(t.TempDir(), "pb_data")
	if out, err := exec.Command(bin, "superuser", "upsert", admin, adminPw, "--dir="+data).CombinedOutput(); err != nil {
		t.Fatalf("superuser: %v\n%s", err, out)
	}
	port, err := e2etest.GetFreePort()
	if err != nil {
		t.Fatal(err)
	}
	s := runApp(t, exec.Command(bin, "serve", fmt.Sprintf("--http=0.0.0.0:%d", port), "--dir="+data), port)
	token, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	const password = "1234567890"
	s.api(t, http.MethodPost, "/api/collections/users/records", token, map[string]any{"email": "me@example.com", "password": password, "passwordConfirm": password, "verified": true})

	alloc := startChrome(t)
	visitor := newBrowser(t, alloc)
	heading := func(name string) chromedp.Action { return e2etest.WaitForText("h1", name, 10*time.Second) }
	open := func(path string) chromedp.Tasks {
		return chromedp.Tasks{chromedp.Navigate(chromeURL(s, path)), waitReady()}
	}
	if err := chromedp.Run(visitor.ctx,
		emulation.SetUserAgentOverride(person),
		open("/home?via=poster"),                                                  // home 1
		chromedp.Click("#about", chromedp.ByQuery), heading("about"), waitReady(), // about 1
		chromedp.Click("#tab", chromedp.ByQuery), e2etest.WaitForText("#shown", "two", 10*time.Second), // no view
		chromedp.NavigateBack(), e2etest.WaitFor(`document.querySelector("#shown").textContent === ""`, 10*time.Second), waitReady(), // about 2
		chromedp.Click("#home", chromedp.ByQuery), heading("home"), waitReady(), // home 2
		chromedp.Reload(), heading("home"), waitReady(), // home 3
	); err != nil {
		t.Fatal(err)
	}

	owner := newBrowser(t, alloc)
	if err := chromedp.Run(owner.ctx, emulation.SetUserAgentOverride(person), emulation.SetDeviceMetricsOverride(390, 1100, 2, true)); err != nil {
		t.Fatal(err)
	}
	if err := signIn(owner.ctx, s, "me@example.com", password); err != nil {
		t.Fatal(err)
	}
	var list, table string
	if err := chromedp.Run(owner.ctx,
		open("/statistics"),
		e2etest.WaitForText(`[data-testid="stats-views"]`, "6", 10*time.Second),
		chromedp.Text(`[data-testid="stats-pages"]`, &list, chromedp.ByQuery),
		chromedp.TextContent(`[data-testid="stats-table"] dl`, &table, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, owner.ctx))
	}
	// The sixth view is the start page, where the owner landed after signing in.
	if !strings.Contains(list, "/home") || !strings.Contains(list, "/about") || !strings.Contains(list, "under 5") {
		t.Errorf("the pages: %q", list)
	}
	drawn := func() (bars int, height float64) {
		t.Helper()
		var got []float64
		if err := chromedp.Run(owner.ctx, chromedp.Evaluate(`(() => { const r = [...document.querySelectorAll('.stats svg rect')]; return [r.length, Math.max(...r.map(e => e.getBoundingClientRect().height))]; })()`, &got)); err != nil {
			t.Fatal(err)
		}
		return int(got[0]), got[1]
	}
	if bars, height := drawn(); bars != 7 || height < 50 {
		t.Errorf("%d bars, the highest with %.0f pixels", bars, height)
	}
	// On a computer the chart does not grow with the window.
	var wide float64
	if err := chromedp.Run(owner.ctx, emulation.SetDeviceMetricsOverride(1280, 900, 1, false), chromedp.Evaluate(`document.querySelector('.stats svg').getBoundingClientRect().width`, &wide)); err != nil || wide < 300 || wide > 560 {
		t.Errorf("on a computer the chart is %.0f pixels wide, %v", wide, err)
	}
	if dir := os.Getenv("ANALYTICS_SHOTS"); dir != "" {
		var png []byte
		if err := chromedp.Run(owner.ctx, chromedp.FullScreenshot(&png, 90)); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "statistics.jpg"), png, 0o644)
		}
	}

	// Another period, over the live connection: the new bars are drawn too.
	if err := chromedp.Run(owner.ctx, chromedp.Click(`[data-testid="stats-28"]`, chromedp.ByQuery), chromedp.WaitVisible(`[data-testid="stats-28"][aria-current]`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if bars, height := drawn(); bars != 28 || height < 50 {
		t.Errorf("28 days: %d bars, the highest with %.0f pixels", bars, height)
	}
	if err := chromedp.Run(owner.ctx, chromedp.Click(`[data-testid="stats-365"]`, chromedp.ByQuery), chromedp.WaitVisible(`[data-testid="stats-365"][aria-current]`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if bars, height := drawn(); bars != 12 || height < 50 {
		t.Errorf("12 months: %d bars, the highest with %.0f pixels", bars, height)
	}

	// The open page follows, at the latest with the next save.
	var before string
	if err := chromedp.Run(owner.ctx, chromedp.Text(`[data-testid="stats-views"]`, &before, chromedp.ByQuery), chromedp.Evaluate(`window.same = true`, nil)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(visitor.ctx, network.SetCacheDisabled(true), open("/about")); err != nil {
		t.Fatal(err)
	}
	var same bool
	if err := chromedp.Run(owner.ctx,
		e2etest.WaitFor(fmt.Sprintf(`document.querySelector('[data-testid="stats-views"]').textContent !== %q`, before), 70*time.Second),
		chromedp.Evaluate(`window.same === true`, &same),
	); err != nil || !same {
		t.Errorf("the open page did not follow (the same page: %v): %v", same, err)
	}

	// For a visitor the page does not exist.
	if err := chromedp.Run(visitor.ctx, chromedp.Navigate(chromeURL(s, "/statistics")), chromedp.WaitVisible("h1", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if body := bodyHTML(t, visitor.ctx); strings.Contains(body, "stats-views") {
		t.Errorf("a visitor sees the numbers:\n%s", body)
	}
}
