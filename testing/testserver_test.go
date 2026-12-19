package testing

import (
	"fmt"
	"io"
	"net/http"
	"os"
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

func TestStartServerCrashFailsFast(t *testing.T) {
	start := time.Now()
	s, err := startServer(t.Logf, ServerOptions{Package: "./testdata/server", Env: []string{"CRASH=1"}})
	if err == nil {
		s.Stop()
		t.Fatal("want an error for a server that exits at startup")
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %s; a crashed server should fail before the 10s ready timeout", time.Since(start))
	}
	if !strings.Contains(err.Error(), "exited before it was ready") || !strings.Contains(err.Error(), "fixture crashing") {
		t.Errorf("error = %v, want the exit and the server output", err)
	}
}

func TestStartServerWrongStatusTimesOut(t *testing.T) {
	s, err := startServer(t.Logf, ServerOptions{
		Package:      "./testdata/server",
		ReadyStatus:  http.StatusTeapot,
		ReadyTimeout: 500 * time.Millisecond,
	})
	if s != nil {
		defer s.Stop()
	}
	if err == nil || !strings.Contains(err.Error(), "status 200, want 418") {
		t.Errorf("error = %v, want a status mismatch", err)
	}
}

func TestStartServerWrappers(t *testing.T) {
	port, err := GetFreePort()
	if err != nil {
		t.Fatal(err)
	}
	cmd := StartTestServer(t, "./testdata/server", port)

	port2, err := GetFreePort()
	if err != nil {
		t.Fatal(err)
	}
	// BinaryPath runs the given file without building.
	cmd2 := StartTestServerBinary(t, cmd.Path, port2)
	if cmd2.Path != cmd.Path {
		t.Errorf("StartTestServerBinary ran %s, want %s", cmd2.Path, cmd.Path)
	}
	for _, p := range []int{port, port2} {
		resp, err := http.Get(fmt.Sprintf("http://localhost:%d/", p))
		if err != nil {
			t.Fatalf("port %d: %v", p, err)
		}
		resp.Body.Close()
	}
}

func TestClaimPortOncePerRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "40000")
	if !claimPort(path) {
		t.Fatal("the first claim of a port failed")
	}
	if claimPort(path) {
		t.Error("a second call claimed a port that is still claimed")
	}
	old := time.Now().Add(-2 * portClaimAge)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if !claimPort(path) {
		t.Error("a claim older than portClaimAge still holds the port")
	}
}

func TestGetFreePortGivesEachCallerItsOwnPort(t *testing.T) {
	seen := map[int]bool{}
	for range 50 {
		port, err := GetFreePort()
		if err != nil {
			t.Fatal(err)
		}
		if seen[port] {
			t.Fatalf("GetFreePort gave port %d twice", port)
		}
		seen[port] = true
	}
}
