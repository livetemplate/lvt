package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

const (
	alice   = "alice@example.com"
	alicePw = "alice-password"
	bob     = "bob@example.com"
	bobPw   = "bob-password1"
	admin   = "admin@example.com"
	adminPw = "admin-password"
)

// appBinary is the test app, built once so each test starts in under a second.
var appBinary, pagesDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "lvtpb-e2e-bin-*")
	if err != nil {
		panic(err)
	}
	appBinary = filepath.Join(dir, "testapp")
	build := exec.Command("go", "build", "-o", appBinary, "./testapp")
	build.Env = append(os.Environ(), "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build testapp: %v\n%s", err, out)
		os.Exit(1)
	}
	pagesDir, _ = filepath.Abs("testapp/pages")
	e2etest.CleanupChromeContainers()
	code := m.Run()
	e2etest.CleanupChromeContainers()
	os.RemoveAll(dir)
	os.Exit(code)
}

type server struct {
	port int
	log  *e2etest.SafeBuffer
}

func (s *server) url(path string) string {
	return fmt.Sprintf("http://localhost:%d%s", s.port, path)
}

// startServer runs the test app against a fresh data dir, with alice, bob,
// a superuser and the tasks collection. A free port can be taken again
// before the app binds it, so a start that finds its port taken retries on
// a new one.
func startServer(t *testing.T, env ...string) *server {
	t.Helper()
	data := t.TempDir()
	for attempt := 0; attempt < 3; attempt++ {
		port, err := e2etest.GetFreePort()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(appBinary)
		cmd.Env = append(os.Environ(),
			fmt.Sprintf("PORT=%d", port),
			"APP_URL="+e2etest.GetChromeTestURL(port),
			"PB_DATA="+data,
			"PAGES="+pagesDir,
			"LVT_DEV_MODE=true",
			"SEED_USERS="+alice+":"+alicePw+","+bob+":"+bobPw,
			"SEED_SUPERUSER="+admin+":"+adminPw,
		)
		cmd.Env = append(cmd.Env, env...)
		if s := startApp(t, cmd, port); s != nil {
			return s
		}
		t.Logf("port %d was taken before the app bound it, retrying", port)
	}
	t.Fatal("the app found its port taken three times")
	return nil
}

// runApp starts cmd as a PocketBase app on port and waits until it serves.
func runApp(t *testing.T, cmd *exec.Cmd, port int) *server {
	t.Helper()
	s := startApp(t, cmd, port)
	if s == nil {
		t.Fatalf("port %d was taken before the app bound it", port)
	}
	return s
}

// startApp starts cmd and waits until it serves on port. It returns nil
// when the app exits because the port is taken, so the caller can retry.
func startApp(t *testing.T, cmd *exec.Cmd, port int) *server {
	t.Helper()
	s := &server{port: port, log: e2etest.NewSafeBuffer()}
	cmd.Stdout, cmd.Stderr = s.log, s.log
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait() // the exit shows in the log and in exited
		close(exited)
	}()
	stop := func() {
		_ = cmd.Process.Kill() // it may have exited already
		<-exited
	}
	client := &http.Client{Timeout: time.Second}
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		select {
		case <-exited:
			if strings.Contains(s.log.String(), "address already in use") {
				return nil
			}
			t.Fatalf("the app exited on start:\n%s", s.log.String())
		default:
		}
		if resp, err := client.Get(s.url("/signin")); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				t.Cleanup(func() {
					stop()
					if t.Failed() {
						t.Logf("--- server log ---\n%s\n--- end server log ---", s.log.String())
					}
				})
				return s
			}
		}
	}
	stop()
	t.Fatalf("server did not start on port %d\n%s", port, s.log.String())
	return nil
}

// api calls PocketBase's REST API, as the dashboard does.
func (s *server) api(t *testing.T, method, path, token string, body any) map[string]any {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		r = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, s.url(path), r)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, raw)
	}
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return out
}

// signInAPI returns a token for an account, from PocketBase's REST API.
func (s *server) signInAPI(t *testing.T, collection, email, password string) (token, id string) {
	t.Helper()
	res := s.api(t, http.MethodPost, "/api/collections/"+collection+"/auth-with-password", "",
		map[string]string{"identity": email, "password": password})
	rec, _ := res["record"].(map[string]any)
	return res["token"].(string), fmt.Sprint(rec["id"])
}

// browser is one isolated browser profile (its own cookies), with console
// output and WebSocket frames recorded for every tab opened from it.
type browser struct {
	t      *testing.T
	ctx    context.Context
	mu     sync.Mutex
	recv   map[string][]string
	closed map[string]int
	events []string
}

// startChrome starts a Chrome container. A free port can be taken again
// before docker binds it, so a failed start retries on a new port.
func startChrome(t *testing.T) context.Context {
	t.Helper()
	var debugPort int
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if debugPort, err = e2etest.GetFreePort(); err != nil {
			t.Fatal(err)
		}
		if err = e2etest.StartDockerChrome(t, debugPort); err == nil {
			break
		}
		e2etest.StopDockerChrome(t, debugPort)
		t.Logf("chrome start on port %d failed, retrying: %v", debugPort, err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e2etest.StopDockerChrome(t, debugPort) })
	alloc, cancel := chromedp.NewRemoteAllocator(context.Background(), fmt.Sprintf("http://localhost:%d", debugPort))
	t.Cleanup(cancel)
	return alloc
}

func newBrowser(t *testing.T, alloc context.Context) *browser {
	t.Helper()
	ctx, cancel := chromedp.NewContext(alloc, chromedp.WithNewBrowserContext())
	t.Cleanup(cancel)
	ctx, cancelT := context.WithTimeout(ctx, 90*time.Second)
	t.Cleanup(cancelT)
	b := &browser{t: t, ctx: ctx, recv: map[string][]string{}, closed: map[string]int{}}
	b.listen(ctx, "tab1")
	if err := chromedp.Run(ctx, network.Enable()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			b.mu.Lock()
			t.Logf("--- browser events ---\n%s\n--- end browser events ---", strings.Join(b.events, "\n"))
			b.mu.Unlock()
		}
	})
	return b
}

func (b *browser) listen(ctx context.Context, tab string) {
	chromedp.ListenTarget(ctx, func(ev interface{}) {
		b.mu.Lock()
		defer b.mu.Unlock()
		switch e := ev.(type) {
		case *runtime.EventConsoleAPICalled:
			var parts []string
			for _, a := range e.Args {
				parts = append(parts, string(a.Value))
			}
			b.events = append(b.events, fmt.Sprintf("[%s console.%s] %s", tab, e.Type, strings.Join(parts, " ")))
		case *network.EventWebSocketFrameReceived:
			b.recv[tab] = append(b.recv[tab], e.Response.PayloadData)
			b.events = append(b.events, fmt.Sprintf("[%s ws recv] %s", tab, e.Response.PayloadData))
		case *network.EventWebSocketFrameSent:
			b.events = append(b.events, fmt.Sprintf("[%s ws sent] %s", tab, e.Response.PayloadData))
		case *network.EventWebSocketClosed:
			b.closed[tab]++
			b.events = append(b.events, fmt.Sprintf("[%s ws closed]", tab))
		}
	})
}

// framesReceived returns every WebSocket frame that tab received so far.
func (b *browser) framesReceived(tab string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.recv[tab]...)
}

// waitClosed waits until a WebSocket of tab closes.
func (b *browser) waitClosed(tab string, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		b.mu.Lock()
		n := b.closed[tab]
		b.mu.Unlock()
		if n > 0 {
			return true
		}
	}
	return false
}

func waitReady() chromedp.Action {
	return e2etest.WaitForWebSocketReady(15 * time.Second)
}

func chromeURL(s *server, path string) string {
	return strings.TrimSuffix(e2etest.GetChromeTestURL(s.port), "/") + path
}

// chromeHost is the host name that Chrome reaches the app at, for a cookie
// that a test sets.
func chromeHost(s *server) string {
	u, _ := url.Parse(chromeURL(s, ""))
	return u.Hostname()
}

// fillSignIn opens the sign-in page and submits it.
func fillSignIn(s *server, email, password string) chromedp.Tasks {
	return chromedp.Tasks{
		chromedp.Navigate(chromeURL(s, "/signin")),
		chromedp.WaitVisible(`input[name="email"]`, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="email"]`, email, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="password"]`, password, chromedp.ByQuery),
		chromedp.Click(`button[name="sign-in"]`, chromedp.ByQuery),
	}
}

// signIn signs in and waits until the page shows the user.
func signIn(ctx context.Context, s *server, email, password string) error {
	return chromedp.Run(ctx, fillSignIn(s, email, password),
		chromedp.WaitVisible(`[data-testid="auth-email"]`, chromedp.ByQuery))
}

// assertNoFrame fails if any WebSocket frame tab received contains needle.
func (b *browser) assertNoFrame(t *testing.T, tab, needle string) {
	t.Helper()
	for _, f := range b.framesReceived(tab) {
		if strings.Contains(f, needle) {
			t.Errorf("a frame to %s carries %q: %s", tab, needle, f)
		}
	}
}

func bodyHTML(t *testing.T, ctx context.Context) string {
	t.Helper()
	var html string
	if err := chromedp.Run(ctx, chromedp.OuterHTML(`body`, &html, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	return html
}

// waitNoText waits until the element no longer contains text.
func waitNoText(selector, text string, timeout time.Duration) chromedp.Action {
	return e2etest.WaitFor(fmt.Sprintf(`(() => {
		const el = document.querySelector(%q);
		return el && !el.textContent.includes(%q);
	})()`, selector, text), timeout)
}
