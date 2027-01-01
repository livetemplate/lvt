// Package exporter writes a static snapshot of a LiveTemplate app's GET routes.
package exporter

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const appStartTimeout = 30 * time.Second

// Config controls a static export.
type Config struct {
	// Dir is the app directory containing go.mod and a main package.
	Dir string
	// Out is the output directory. Relative paths are resolved from Dir.
	Out string
	// BasePath is the URL prefix where the output will be hosted, such as /my-repo.
	BasePath string
	// Routes are the initial same-origin routes to export. The default is /.
	Routes []string
	// Force replaces an existing output directory.
	Force bool
}

// Result describes a completed export.
type Result struct {
	Dir   string
	Files int
	Bytes int64
}

type normalizedConfig struct {
	dir      string
	out      string
	basePath string
	routes   []string
	force    bool
}

// Run builds and briefly starts an app, then exports its same-origin GET responses.
func Run(ctx context.Context, cfg Config) (Result, error) {
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return Result{}, err
	}
	if err := checkOutputPath(normalized.dir, normalized.out, normalized.force); err != nil {
		return Result{}, err
	}

	buildDir, err := os.MkdirTemp("", "lvt-static-export-build-")
	if err != nil {
		return Result{}, fmt.Errorf("create build directory: %w", err)
	}
	defer os.RemoveAll(buildDir)

	binary, err := buildApp(ctx, normalized.dir, buildDir)
	if err != nil {
		return Result{}, err
	}

	if err := os.MkdirAll(filepath.Dir(normalized.out), 0o755); err != nil {
		return Result{}, fmt.Errorf("create output parent: %w", err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(normalized.out), ".lvt-static-export-")
	if err != nil {
		return Result{}, fmt.Errorf("create staging directory: %w", err)
	}
	defer func() {
		if staging != "" {
			_ = os.RemoveAll(staging)
		}
	}()

	app, err := startApp(ctx, normalized.dir, binary, normalized.routes[0])
	if err != nil {
		return Result{}, err
	}
	defer app.Stop()

	crawler := newCrawler(app.baseURL, normalized.basePath, staging)
	crawler.excludePaths = outputExclusionPaths(normalized.dir, staging, normalized.out)
	result, err := crawler.crawl(ctx, normalized.routes)
	if err != nil {
		return Result{}, err
	}
	if err := ensureNoJekyll(staging, &result); err != nil {
		return Result{}, err
	}
	if err := commitOutput(staging, normalized.out, normalized.force); err != nil {
		return Result{}, err
	}
	staging = ""
	result.Dir = normalized.out
	return result, nil
}

func normalizeConfig(cfg Config) (normalizedConfig, error) {
	dir := cfg.Dir
	if dir == "" {
		dir = "."
	}
	absoluteDir, err := filepath.Abs(dir)
	if err != nil {
		return normalizedConfig{}, fmt.Errorf("resolve app directory: %w", err)
	}
	info, err := os.Stat(absoluteDir)
	if err != nil {
		return normalizedConfig{}, fmt.Errorf("open app directory: %w", err)
	}
	if !info.IsDir() {
		return normalizedConfig{}, fmt.Errorf("app path is not a directory: %s", absoluteDir)
	}
	if _, err := os.Stat(filepath.Join(absoluteDir, "go.mod")); err != nil {
		if os.IsNotExist(err) {
			return normalizedConfig{}, fmt.Errorf("go.mod not found in %s", absoluteDir)
		}
		return normalizedConfig{}, fmt.Errorf("check go.mod: %w", err)
	}

	out := cfg.Out
	if out == "" {
		out = "dist"
	}
	if !filepath.IsAbs(out) {
		out = filepath.Join(absoluteDir, out)
	}
	out, err = filepath.Abs(out)
	if err != nil {
		return normalizedConfig{}, fmt.Errorf("resolve output directory: %w", err)
	}

	basePath, err := normalizeBasePath(cfg.BasePath)
	if err != nil {
		return normalizedConfig{}, err
	}
	routes := cfg.Routes
	if len(routes) == 0 {
		routes = []string{"/"}
	}
	normalizedRoutes := make([]string, len(routes))
	for i, route := range routes {
		normalizedRoutes[i], err = normalizeRoute(route)
		if err != nil {
			return normalizedConfig{}, fmt.Errorf("invalid route %q: %w", route, err)
		}
	}

	return normalizedConfig{
		dir:      absoluteDir,
		out:      filepath.Clean(out),
		basePath: basePath,
		routes:   normalizedRoutes,
		force:    cfg.Force,
	}, nil
}

func normalizeRoute(route string) (string, error) {
	route = strings.TrimSpace(route)
	if route == "" {
		return "", fmt.Errorf("route is empty")
	}
	parsed, err := url.Parse(route)
	if err != nil {
		return "", err
	}
	if parsed.IsAbs() || parsed.Host != "" {
		return "", fmt.Errorf("route must be a local path")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("route cannot contain a query or fragment")
	}
	if !strings.HasPrefix(parsed.Path, "/") {
		parsed.Path = "/" + parsed.Path
	}
	if err := validateURLPath(parsed.Path); err != nil {
		return "", err
	}
	lowerEscaped := strings.ToLower(parsed.EscapedPath())
	if strings.Contains(lowerEscaped, "%2f") || strings.Contains(lowerEscaped, "%5c") {
		return "", fmt.Errorf("route cannot contain encoded path separators")
	}
	return parsed.EscapedPath(), nil
}

func checkOutputPath(appDir, out string, force bool) error {
	canonicalApp, err := canonicalPath(appDir)
	if err != nil {
		return fmt.Errorf("resolve app directory symlinks: %w", err)
	}
	canonicalOut, err := canonicalPath(out)
	if err != nil {
		return fmt.Errorf("resolve output directory symlinks: %w", err)
	}
	rel, err := filepath.Rel(canonicalOut, canonicalApp)
	if err != nil {
		return fmt.Errorf("compare app and output paths: %w", err)
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return fmt.Errorf("output directory %s must not be the app directory or one of its parents", out)
	}
	info, err := os.Stat(out)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check output directory: %w", err)
	}
	if !force {
		return fmt.Errorf("output directory %s already exists (use --force to replace it)", out)
	}
	if !info.IsDir() {
		return fmt.Errorf("output path %s exists and is not a directory", out)
	}
	return nil
}

// canonicalPath resolves symlinks in the nearest existing ancestor. Missing
// output directories can then be compared without allowing an alias of the app.
func canonicalPath(name string) (string, error) {
	current := filepath.Clean(name)
	var suffix []string
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return resolved, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
}

func findAppPackage(dir string) (string, error) {
	candidates := []struct {
		mainFile string
		pkg      string
	}{
		{filepath.Join(dir, "main.go"), "."},
		{filepath.Join(dir, "cmd", "server", "main.go"), "./cmd/server"},
		{filepath.Join(dir, "cmd", "app", "main.go"), "./cmd/app"},
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate.mainFile); err == nil && !info.IsDir() {
			return candidate.pkg, nil
		}
	}

	cmdDir := filepath.Join(dir, "cmd")
	entries, err := os.ReadDir(cmdDir)
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			mainFile := filepath.Join(cmdDir, entry.Name(), "main.go")
			if info, statErr := os.Stat(mainFile); statErr == nil && !info.IsDir() {
				return "./cmd/" + entry.Name(), nil
			}
		}
	}
	return "", fmt.Errorf("main package not found in %s (expected main.go, cmd/server, cmd/app, or cmd/<name>)", dir)
}

func buildApp(ctx context.Context, dir, buildDir string) (string, error) {
	pkg, err := findAppPackage(dir)
	if err != nil {
		return "", err
	}
	binaryName := "app"
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}
	binary := filepath.Join(buildDir, binaryName)
	cmd := exec.CommandContext(ctx, "go", "build", "-o", binary, pkg)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("build app: %w", ctx.Err())
		}
		return "", fmt.Errorf("build app package %s: %w\n%s", pkg, err, bytes.TrimSpace(output))
	}
	return binary, nil
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type runningApp struct {
	cmd     *exec.Cmd
	baseURL *url.URL
	logs    *lockedBuffer
	done    chan struct{}
	err     error
	stop    sync.Once
}

func startApp(ctx context.Context, dir, binary, readyRoute string) (*runningApp, error) {
	port, err := availablePort()
	if err != nil {
		return nil, err
	}
	logs := &lockedBuffer{}
	cmd := exec.CommandContext(ctx, binary)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"PORT="+strconv.Itoa(port),
		"HOST=127.0.0.1",
		"LVT_DEV_MODE=false",
		"LVT_TEMPLATE_BASE_DIR="+dir,
	)
	cmd.Stdout = logs
	cmd.Stderr = logs
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start app: %w", err)
	}

	app := &runningApp{
		cmd:     cmd,
		baseURL: &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))},
		logs:    logs,
		done:    make(chan struct{}),
	}
	go func() {
		app.err = cmd.Wait()
		close(app.done)
	}()

	readyCtx, cancel := context.WithTimeout(ctx, appStartTimeout)
	defer cancel()
	if err := app.waitReady(readyCtx, readyRoute); err != nil {
		app.Stop()
		return nil, fmt.Errorf("%w\napp output:\n%s", err, strings.TrimSpace(logs.String()))
	}
	return app, nil
}

func availablePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("allocate app port: %w", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func (a *runningApp) waitReady(ctx context.Context, route string) error {
	reference, err := url.Parse(route)
	if err != nil {
		return fmt.Errorf("parse readiness route: %w", err)
	}
	readyURL := a.baseURL.ResolveReference(reference).String()
	client := &http.Client{
		Timeout: 500 * time.Millisecond,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, readyURL, nil)
		if err != nil {
			return err
		}
		resp, requestErr := client.Do(req)
		if requestErr == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			select {
			case <-a.done:
				return fmt.Errorf("app exited after its readiness response: %v", a.err)
			default:
				return nil
			}
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("app did not become ready: %w", ctx.Err())
		case <-a.done:
			return fmt.Errorf("app exited before becoming ready: %v", a.err)
		case <-ticker.C:
		}
	}
}

func (a *runningApp) Stop() {
	a.stop.Do(func() {
		if a.cmd.Process != nil {
			_ = a.cmd.Process.Kill()
		}
		select {
		case <-a.done:
		case <-time.After(5 * time.Second):
		}
	})
}

func ensureNoJekyll(staging string, result *Result) error {
	path := filepath.Join(staging, ".nojekyll")
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("check .nojekyll: %w", err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		return fmt.Errorf("write .nojekyll: %w", err)
	}
	result.Files++
	return nil
}

func commitOutput(staging, out string, force bool) error {
	if _, err := os.Stat(out); os.IsNotExist(err) {
		if err := os.Rename(staging, out); err != nil {
			return fmt.Errorf("publish output directory: %w", err)
		}
		return nil
	} else if err != nil {
		return fmt.Errorf("check output directory: %w", err)
	}
	if !force {
		return fmt.Errorf("output directory %s already exists (use --force to replace it)", out)
	}

	backup, err := os.MkdirTemp(filepath.Dir(out), ".lvt-static-export-backup-")
	if err != nil {
		return fmt.Errorf("create backup path: %w", err)
	}
	if err := os.Remove(backup); err != nil {
		return fmt.Errorf("prepare backup path: %w", err)
	}
	if err := os.Rename(out, backup); err != nil {
		return fmt.Errorf("back up existing output: %w", err)
	}
	if err := os.Rename(staging, out); err != nil {
		if restoreErr := os.Rename(backup, out); restoreErr != nil {
			return fmt.Errorf("publish output directory: %w (original output remains at %s; restore failed: %v)", err, backup, restoreErr)
		}
		return fmt.Errorf("publish output directory: %w", err)
	}
	if err := os.RemoveAll(backup); err != nil {
		return fmt.Errorf("output was published at %s, but backup cleanup at %s failed: %w", out, backup, err)
	}
	return nil
}
