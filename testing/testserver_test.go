package testing

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStartServer(t *testing.T) {
	s := StartServer(t, ServerOptions{
		Package:     "./testdata/server",
		Env:         []string{"GREETING=hello"},
		ReadyPath:   "/private",
		ReadyStatus: http.StatusUnauthorized,
	})

	resp, err := http.Get(s.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "hello" {
		t.Errorf("body = %q, want the GREETING env value", body)
	}
	if filepath.Base(s.Cmd.Path) != ServerBinaryName {
		t.Errorf("binary = %s, want %s", s.Cmd.Path, ServerBinaryName)
	}
	if !strings.Contains(s.Logs.String(), "fixture listening") {
		t.Errorf("Logs = %q, want the server's stdout", s.Logs.String())
	}

	// The process StartServer holds must be the server itself: once it is
	// stopped, nothing answers on the port.
	s.Stop()
	s.Stop() // safe to call twice
	client := &http.Client{Timeout: 500 * time.Millisecond}
	if resp, err := client.Get(s.URL + "/"); err == nil {
		resp.Body.Close()
		t.Fatal("server still answering after Stop: a child process outlived it")
	}
}

func TestStartServerBuildsOnce(t *testing.T) {
	a := StartServer(t, ServerOptions{Package: "./testdata/server"})
	b := StartServer(t, ServerOptions{Package: "./testdata/server"})
	if a.Cmd.Path != b.Cmd.Path {
		t.Errorf("built twice: %s and %s", a.Cmd.Path, b.Cmd.Path)
	}
}
