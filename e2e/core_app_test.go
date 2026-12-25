//go:build browser

package e2e_test

import (
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

	chrome, cleanup := e2etest.SetupDockerChrome(t, 90*time.Second, mounts...)
	t.Cleanup(cleanup)
	url = e2etest.GetChromeTestURL(listener.Addr().(*net.TCPAddr).Port)
	return e2etest.OpenTab(t, chrome.Context, url), url
}
