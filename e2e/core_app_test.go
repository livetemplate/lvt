//go:build browser

package e2e_test

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	e2etest "github.com/livetemplate/lvt/testing"
)

// openCoreApp serves handler with the client at /client.js, and opens it in a tab.
// mounts are for SetupDockerChrome. If the test fails, it prints the log of the
// server, and the tab prints the console, the WebSocket messages and the HTML. It
// must not run in parallel, because the default log is one for the process.
func openCoreApp(t *testing.T, handler http.Handler, mounts ...string) (tab *e2etest.Tab, url string) {
	t.Helper()
	serverLog := e2etest.NewSafeBuffer()
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(serverLog, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		if t.Failed() {
			t.Logf("server log:\n%s", serverLog)
		}
	})

	mux := http.NewServeMux()
	mux.Handle("/", handler)
	mux.HandleFunc("/client.js", e2etest.ServeClientLibrary)
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: mux}}
	server.Start()
	t.Cleanup(server.Close)

	port := listener.Addr().(*net.TCPAddr).Port
	if path := os.Getenv(chromeWithWindow); path != "" {
		url = fmt.Sprintf("http://localhost:%d/", port)
		return e2etest.OpenTab(t, openWindow(t, path), url), url
	}
	chrome, cleanup := e2etest.SetupDockerChrome(t, 90*time.Second, mounts...)
	t.Cleanup(cleanup)
	url = e2etest.GetChromeTestURL(port)
	return e2etest.OpenTab(t, chrome.Context, url), url
}

// chromeWithWindow is the environment variable with the path of a Chrome on this
// computer. It opens a window, so it needs a display such as Xvfb with a window manager.
const chromeWithWindow = "LVT_CHROME_WINDOW"

func openWindow(t *testing.T, path string) context.Context {
	t.Helper()
	ctx, cancel := chromedp.NewExecAllocator(context.Background(),
		chromedp.ExecPath(path), chromedp.NoFirstRun, chromedp.NoSandbox, chromedp.WindowSize(900, 700))
	t.Cleanup(cancel)
	ctx, cancel = context.WithTimeout(ctx, 90*time.Second)
	t.Cleanup(cancel)
	ctx, cancel = chromedp.NewContext(ctx)
	t.Cleanup(cancel)
	return ctx
}
