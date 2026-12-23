package testing

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
	// Dir is the folder that the server runs in. Default: the test's working
	// directory.
	Dir string
	// Port the server listens on, passed as PORT. 0 picks a free port.
	Port int
	// Env is appended after PORT and LVT_DEV_MODE=true.
	Env []string
	// PortEnv returns more variables that depend on the port, such as an
	// app URL. It is called with the port the server gets.
	PortEnv func(port int) []string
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
	done     chan struct{} // closed when the process exits
	waitErr  error         // set before done closes
}

// StartServer builds the server (unless BinaryPath is set), starts the binary
// and waits until it answers on ReadyPath.
//
// It runs the binary directly instead of `go run`, because `go run` starts the
// compiled server as a child process that killing `go run` leaves running.
//
// With Port 0, a free port can be taken by another process before the
// server binds it. A server that then exits saying "address already in use"
// is started again on a new port, up to three times.
func StartServer(t *testing.T, opts ServerOptions) *Server {
	t.Helper()
	s, err := startServer(t.Logf, opts)
	for attempt := 1; attempt < 3 && opts.Port == 0 && portTaken(s, err); attempt++ {
		t.Logf("port %d was taken before the server bound it, retrying (attempt %d of 3)", s.Port, attempt+1)
		s.Stop() // it has exited; Stop only waits for that
		s, err = startServer(t.Logf, opts)
	}
	if s != nil {
		t.Cleanup(func() {
			s.Stop()
			if t.Failed() {
				t.Logf("--- server output ---\n%s--- end server output ---", s.Logs.String())
			}
		})
	}
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	return s
}

// portTaken reports whether s exited at start because its port was taken.
// It reads Go's net error text on Linux and macOS, "bind: address already
// in use"; elsewhere a taken port fails the start as before.
func portTaken(s *Server, err error) bool {
	if err == nil || s == nil {
		return false
	}
	select {
	case <-s.done:
		return strings.Contains(s.Logs.String(), "address already in use")
	default:
		return false
	}
}

// startServer returns the server whenever its process started, even with an
// error, so the caller can register cleanup.
func startServer(logf func(string, ...any), opts ServerOptions) (*Server, error) {
	binary := opts.BinaryPath
	if binary == "" {
		if opts.Package == "" {
			return nil, fmt.Errorf("set Package or BinaryPath")
		}
		logf("Building test server %s", opts.Package)
		var err error
		if binary, err = buildServer(opts.Package); err != nil {
			return nil, err
		}
	}

	port := opts.Port
	if port == 0 {
		var err error
		if port, err = GetFreePort(); err != nil {
			return nil, fmt.Errorf("free port: %v", err)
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
		done: make(chan struct{}),
	}
	s.Cmd = exec.Command(binary)
	s.Cmd.Dir = opts.Dir
	s.Cmd.Env = append(os.Environ(), fmt.Sprintf("PORT=%d", port), "LVT_DEV_MODE=true")
	s.Cmd.Env = append(s.Cmd.Env, opts.Env...)
	if opts.PortEnv != nil {
		s.Cmd.Env = append(s.Cmd.Env, opts.PortEnv(port)...)
	}
	s.Cmd.Stdout = s.Logs
	s.Cmd.Stderr = s.Logs
	// If the server starts children that inherit its output, Wait would
	// block on them after Kill. WaitDelay bounds that.
	s.Cmd.WaitDelay = 2 * time.Second
	setServerProcAttr(s.Cmd)

	logf("Starting test server on port %d", port)
	started := make(chan error, 1)
	go func() {
		// Pdeathsig fires when the thread that started the process exits,
		// not the whole test process. Holding this thread until the server
		// exits keeps the signal for the case it is meant for. Without the
		// unlock, Go ends the thread with this goroutine, which kills any
		// other process that the thread started, such as a test's browser.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := s.Cmd.Start(); err != nil {
			started <- err
			close(s.done)
			return
		}
		started <- nil
		s.waitErr = s.Cmd.Wait()
		close(s.done)
	}()
	if err := <-started; err != nil {
		return nil, fmt.Errorf("start %s: %v", binary, err)
	}

	if err := s.waitReady(s.URL+readyPath, opts.ReadyStatus, timeout); err != nil {
		s.Stop()
		return s, fmt.Errorf("%v\n--- server output ---\n%s", err, s.Logs.String())
	}
	logf("Test server ready at %s", s.URL)
	return s, nil
}

// Stop kills the server and waits for it to exit. It is safe to call more than once.
func (s *Server) Stop() {
	s.stopOnce.Do(func() { _ = s.Cmd.Process.Kill() })
	<-s.done
}

func (s *Server) waitReady(url string, status int, timeout time.Duration) error {
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		select {
		case <-s.done:
			return fmt.Errorf("server exited before it was ready: %v", s.waitErr)
		default:
		}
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

// buildServer compiles pkg once per test process, so later calls in the same
// process run that build even if the source changes. The binary goes under the
// user's cache dir at a path derived from the package's absolute path, so
// repeated runs overwrite one file instead of filling the disk, and other
// users can't plant a binary there.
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
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "lvt", "test-servers", hex.EncodeToString(sum[:8]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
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
