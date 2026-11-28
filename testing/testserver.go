package testing

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// ServerBinaryName is the file name every test server binary is built as, so
// `pgrep -f lvt-test-server` finds any server a test failed to stop.
const ServerBinaryName = "lvt-test-server"

// ServerOptions configures StartServer.
type ServerOptions struct {
	// Package is what `go build` compiles, relative to the test's working
	// directory: "./cmd", "main.go", "../../examples/counter".
	Package string
	// BinaryPath is a pre-built server binary. When set, Package is ignored.
	BinaryPath string
	// Port the server listens on, passed as PORT. 0 picks a free port.
	Port int
	// Env is appended after PORT and LVT_DEV_MODE=true.
	Env []string
	// ReadyPath is polled until the server answers. Default "/".
	ReadyPath string
	// ReadyStatus is the status that counts as ready. 0 accepts any response.
	ReadyStatus int
	// ReadyTimeout bounds the wait after the server starts. Default 10s.
	ReadyTimeout time.Duration
}

// Server is a running test server. StartServer registers Stop with t.Cleanup.
type Server struct {
	Port int
	URL  string // http://localhost:<Port>, without ReadyPath
	Cmd  *exec.Cmd
	// Logs holds the server's stdout and stderr. They are written to the test
	// log when the test fails.
	Logs *SafeBuffer

	stopOnce sync.Once
}

// StartServer builds the server (unless BinaryPath is set), starts the binary
// and waits until it answers on ReadyPath.
//
// It runs the binary directly instead of `go run`, because `go run` starts the
// compiled server as a child process that killing `go run` leaves running.
func StartServer(t *testing.T, opts ServerOptions) *Server {
	t.Helper()

	binary := opts.BinaryPath
	if binary == "" {
		if opts.Package == "" {
			t.Fatal("StartServer: Package or BinaryPath is required")
		}
		var err error
		if binary, err = buildServer(opts.Package); err != nil {
			t.Fatalf("StartServer: %v", err)
		}
	}

	port := opts.Port
	if port == 0 {
		var err error
		if port, err = GetFreePort(); err != nil {
			t.Fatalf("StartServer: free port: %v", err)
		}
	}
	readyPath := opts.ReadyPath
	if readyPath == "" {
		readyPath = "/"
	}
	timeout := opts.ReadyTimeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}

	s := &Server{
		Port: port,
		URL:  fmt.Sprintf("http://localhost:%d", port),
		Logs: NewSafeBuffer(),
	}
	s.Cmd = exec.Command(binary)
	s.Cmd.Env = append(os.Environ(), fmt.Sprintf("PORT=%d", port), "LVT_DEV_MODE=true")
	s.Cmd.Env = append(s.Cmd.Env, opts.Env...)
	s.Cmd.Stdout = s.Logs
	s.Cmd.Stderr = s.Logs
	setServerProcAttr(s.Cmd)

	t.Logf("Starting test server on port %d", port)
	if err := s.Cmd.Start(); err != nil {
		t.Fatalf("StartServer: start %s: %v", binary, err)
	}
	t.Cleanup(func() {
		s.Stop()
		if t.Failed() {
			t.Logf("--- server output ---\n%s--- end server output ---", s.Logs.String())
		}
	})

	if err := waitReady(s.URL+readyPath, opts.ReadyStatus, timeout); err != nil {
		s.Stop()
		t.Fatalf("StartServer: %v\n--- server output ---\n%s", err, s.Logs.String())
	}
	t.Logf("Test server ready at %s", s.URL)
	return s
}

// Stop kills the server and waits for it to exit. It is safe to call more than once.
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		if s.Cmd.Process == nil {
			return
		}
		_ = s.Cmd.Process.Kill()
		_ = s.Cmd.Wait()
	})
}

func waitReady(url string, status int, timeout time.Duration) error {
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if status == 0 || resp.StatusCode == status {
				return nil
			}
			last = fmt.Errorf("status %d, want %d", resp.StatusCode, status)
		} else {
			last = err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("server at %s not ready after %s: %v", url, timeout, last)
}

var (
	buildMu sync.Mutex
	builds  = map[string]string{} // absolute package path -> binary
)

// buildServer compiles pkg once per test process. The binary goes to a path
// derived from the package's absolute path, so repeated runs overwrite one
// file instead of filling the temp dir.
func buildServer(pkg string) (string, error) {
	abs, err := filepath.Abs(pkg)
	if err != nil {
		return "", err
	}
	buildMu.Lock()
	defer buildMu.Unlock()
	if bin, ok := builds[abs]; ok {
		return bin, nil
	}

	sum := sha256.Sum256([]byte(abs))
	dir := filepath.Join(os.TempDir(), "lvt-test-servers", hex.EncodeToString(sum[:8]))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// Build to a unique file, then rename: another test process may be
	// running or building the same package.
	tmp, err := os.CreateTemp(dir, ServerBinaryName+"-*")
	if err != nil {
		return "", err
	}
	tmp.Close()
	out, err := exec.Command("go", "build", "-o", tmp.Name(), pkg).CombinedOutput()
	if err != nil {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("go build %s: %v\n%s", pkg, err, out)
	}
	bin := filepath.Join(dir, ServerBinaryName)
	if err := os.Rename(tmp.Name(), bin); err != nil {
		bin = tmp.Name() // Windows can't replace a running binary; use the unique file.
	}
	builds[abs] = bin
	return bin, nil
}
