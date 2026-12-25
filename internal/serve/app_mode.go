package serve

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

type AppMode struct {
	server     *Server
	appPort    int
	proxy      *httputil.ReverseProxy
	mainGoPath string

	mu      sync.Mutex
	cancel  context.CancelFunc // ends the current app; nil before the first start
	done    chan struct{}      // closed when the current app has exited
	stopped bool               // a file change that arrives after Stop starts nothing
}

func NewAppMode(s *Server) (*AppMode, error) {
	// Allocate a dynamic port for the app to avoid conflicts
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("failed to allocate port: %w", err)
	}
	appPort := listener.Addr().(*net.TCPAddr).Port
	listener.Close()

	am := &AppMode{
		server:  s,
		appPort: appPort,
	}

	if err := am.detectApp(); err != nil {
		return nil, err
	}

	targetURL, _ := url.Parse(fmt.Sprintf("http://localhost:%d", am.appPort))
	am.proxy = httputil.NewSingleHostReverseProxy(targetURL)

	am.proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("Proxy error: %v", err)
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprintf(w, `<!DOCTYPE html>
<html>
<head>
	<meta charset="utf-8">
	<title>App Starting...</title>
	<style>
		body {
			font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
			display: flex;
			align-items: center;
			justify-content: center;
			height: 100vh;
			margin: 0;
			background: #f5f5f5;
		}
		.container {
			text-align: center;
			background: white;
			padding: 3rem;
			border-radius: 8px;
			box-shadow: 0 2px 10px rgba(0,0,0,0.1);
		}
		.spinner {
			border: 4px solid #f3f3f3;
			border-top: 4px solid #3498db;
			border-radius: 50%%;
			width: 40px;
			height: 40px;
			animation: spin 1s linear infinite;
			margin: 0 auto 1rem;
		}
		@keyframes spin {
			0%% { transform: rotate(0deg); }
			100%% { transform: rotate(360deg); }
		}
		h1 { color: #2c3e50; margin: 0 0 0.5rem; }
		p { color: #7f8c8d; margin: 0; }
	</style>
	<script>
		setTimeout(() => window.location.reload(), 2000);
	</script>
</head>
<body>
	<div class="container">
		<div class="spinner"></div>
		<h1>Starting App...</h1>
		<p>Your Go application is building and starting up.</p>
		<p style="margin-top: 1rem; font-size: 0.9rem;">This page will refresh automatically.</p>
	</div>
</body>
</html>`)
	}

	if err := am.startApp(); err != nil {
		return nil, fmt.Errorf("failed to start app: %w", err)
	}

	return am, nil
}

func (am *AppMode) detectApp() error {
	goModPath := filepath.Join(am.server.config.Dir, "go.mod")
	if _, err := os.Stat(goModPath); os.IsNotExist(err) {
		return fmt.Errorf("go.mod not found in directory: %s", am.server.config.Dir)
	}

	mainGo := am.findMainGo()
	if mainGo == "" {
		return fmt.Errorf("main.go not found in project")
	}

	am.mainGoPath = mainGo

	log.Printf("App detected: %s", am.mainGoPath)
	return nil
}

func (am *AppMode) findMainGo() string {
	candidates := []string{
		filepath.Join(am.server.config.Dir, "main.go"),
		filepath.Join(am.server.config.Dir, "cmd", "server", "main.go"),
		filepath.Join(am.server.config.Dir, "cmd", "app", "main.go"),
	}

	for _, candidate := range candidates {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}

	cmdDir := filepath.Join(am.server.config.Dir, "cmd")
	if entries, err := os.ReadDir(cmdDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				mainPath := filepath.Join(cmdDir, entry.Name(), "main.go")
				if _, err := os.Stat(mainPath); err == nil {
					return mainPath
				}
			}
		}
	}

	return ""
}

// TestAppLogName is the file in the app directory that holds the app's output
// when lvt serve runs inside a Go test.
const TestAppLogName = ".lvt-serve-app.log"

func (am *AppMode) startApp() error {
	am.mu.Lock()
	defer am.mu.Unlock()

	if am.stopped {
		return nil
	}
	am.stopAppLocked()

	stdout, stderr := os.Stdout, os.Stderr
	// In a Go test, the output goes to a file: a pipe nobody reads could hang
	// the app, and a failing test prints the file.
	if testing.Testing() {
		logFile, err := os.OpenFile(filepath.Join(am.server.config.Dir, TestAppLogName), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return fmt.Errorf("open app log: %w", err)
		}
		fmt.Fprintf(logFile, "=== app start %s\n", time.Now().Format(time.RFC3339))
		stdout, stderr = logFile, logFile
	}

	log.Printf("Starting app from %s on port %d...", am.mainGoPath, am.appPort)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	am.cancel, am.done = cancel, done
	go func() {
		defer close(done)
		if stdout != os.Stdout {
			defer stdout.Close()
		}
		if err := am.buildAndRun(ctx, stdout, stderr); err != nil && ctx.Err() == nil {
			log.Printf("App process exited: %v", err)
		}
	}()
	return nil
}

// buildAndRun runs the app until it exits or ctx ends. It does not use
// `go run`, because that starts the app as a child process. Killing `go run`
// leaves the app running, and it keeps the port from the next one.
func (am *AppMode) buildAndRun(ctx context.Context, stdout, stderr *os.File) error {
	tmp, err := os.MkdirTemp("", "lvt-serve-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	bin := filepath.Join(tmp, "app")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", bin, filepath.Dir(am.mainGoPath))
	app := exec.CommandContext(ctx, bin)
	app.Env = append(os.Environ(),
		fmt.Sprintf("PORT=%d", am.appPort),
		"LVT_DEV_MODE=true",
		fmt.Sprintf("LVT_TEMPLATE_BASE_DIR=%s", am.server.config.Dir),
	)
	for _, cmd := range []*exec.Cmd{build, app} {
		cmd.Dir = am.server.config.Dir
		cmd.Stdout, cmd.Stderr = stdout, stderr
		if err := cmd.Run(); err != nil {
			return err
		}
	}
	return nil
}

func (am *AppMode) stopAppLocked() {
	if am.cancel == nil {
		return
	}
	am.cancel()
	<-am.done
	am.cancel = nil
	log.Println("App stopped")
}

func (am *AppMode) Stop() {
	am.mu.Lock()
	defer am.mu.Unlock()
	am.stopped = true
	am.stopAppLocked()
}

func (am *AppMode) Restart() error {
	log.Println("Restarting app due to file changes...")
	return am.startApp()
}

func (am *AppMode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	am.proxy.ServeHTTP(w, r)
}

func (am *AppMode) HandleFileChange(path string) {
	ext := filepath.Ext(path)
	if ext == ".go" || ext == ".tmpl" || ext == ".sql" {
		log.Printf("Detected change in %s, restarting app...", path)

		go func() {
			time.Sleep(100 * time.Millisecond)
			if err := am.Restart(); err != nil {
				log.Printf("Failed to restart app: %v", err)
			}
		}()
	}
}

func (am *AppMode) WaitForReady(ctx context.Context) error {
	client := &http.Client{
		Timeout: 1 * time.Second,
	}

	for i := 0; i < 30; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		resp, err := client.Get(fmt.Sprintf("http://localhost:%d", am.appPort))
		if err == nil {
			resp.Body.Close()
			return nil
		}

		time.Sleep(200 * time.Millisecond)
	}

	return fmt.Errorf("app did not become ready within timeout")
}
