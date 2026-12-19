package testing

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

const (
	// defaultClientCDNURL is the unpkg.com URL for the latest LiveTemplate client library.
	// Override with the LVT_CLIENT_CDN_URL environment variable to pin a specific version.
	defaultClientCDNURL = "https://unpkg.com/@livetemplate/client@latest/dist/livetemplate-client.browser.js"
	// defaultCSSCDNURL is the unpkg.com URL for the shared LiveTemplate CSS.
	defaultCSSCDNURL   = "https://unpkg.com/@livetemplate/client@latest/livetemplate.css"
	clientCacheTTL     = 1 * time.Hour
	clientCacheFile    = "livetemplate-client-latest.js"
	cssCacheFile       = "livetemplate-latest.css"
	clientFetchTimeout = 30 * time.Second
)

var (
	clientOnce     sync.Once
	clientBytes    []byte
	clientFetchErr error

	cssOnce     sync.Once
	cssBytes    []byte
	cssFetchErr error
)

func getClientCDNURL() string {
	if url := os.Getenv("LVT_CLIENT_CDN_URL"); url != "" {
		return url
	}
	return defaultClientCDNURL
}

// GetClientLibraryJS returns the LiveTemplate client library JS fetched from CDN.
// The result is cached in memory (per-process) and on disk (with TTL).
// On CDN failure, falls back to an expired disk cache if available.
//
// Set LVT_LOCAL_CLIENT_JS to the path of a locally built bundle to use that
// file instead, so the browser suite can exercise an unreleased client. It
// bypasses the CDN fetch and its disk cache, which is keyed by filename and
// would otherwise keep serving the published copy.
func GetClientLibraryJS() []byte {
	clientOnce.Do(func() {
		if p := os.Getenv("LVT_LOCAL_CLIENT_JS"); p != "" {
			// A relative path would resolve against each test package's own
			// directory; make it absolute so the log says which file was used.
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
			var err error
			if clientBytes, err = os.ReadFile(p); err != nil {
				clientFetchErr = fmt.Errorf("LVT_LOCAL_CLIENT_JS: %w", err)
				return
			}
			log.Printf("[lvt/testing] Using local client library %s (%d bytes)", p, len(clientBytes))
			return
		}
		clientBytes, clientFetchErr = fetchClientLibrary()
	})
	if clientFetchErr != nil {
		panic(fmt.Sprintf("failed to load client library: %v", clientFetchErr))
	}
	return clientBytes
}

func clientCacheDir() string {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		log.Printf("[lvt/testing] Could not determine cache directory: %v", err)
		return ""
	}
	return filepath.Join(cacheDir, "lvt")
}

// readCachedClientFrom reads the disk-cached client library from the given directory.
// Returns nil if no cache exists or the cache is unreadable.
func readCachedClientFrom(dir string) []byte {
	if dir == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(dir, clientCacheFile))
	if err != nil || len(data) == 0 {
		return nil
	}
	return data
}

func fetchClientLibrary() ([]byte, error) {
	cacheDir := clientCacheDir()

	// Check fresh disk cache
	if cacheDir != "" {
		cachePath := filepath.Join(cacheDir, clientCacheFile)
		info, err := os.Stat(cachePath)
		if err == nil && time.Since(info.ModTime()) < clientCacheTTL {
			if data, err := os.ReadFile(cachePath); err == nil && len(data) > 0 {
				log.Printf("[lvt/testing] Using cached client library (%d bytes, age: %v)", len(data), time.Since(info.ModTime()).Round(time.Second))
				return data, nil
			}
		}
	}

	// Fetch from CDN
	cdnURL := getClientCDNURL()
	log.Printf("[lvt/testing] Fetching client library from %s", cdnURL)

	httpClient := &http.Client{Timeout: clientFetchTimeout}
	resp, err := httpClient.Get(cdnURL)
	if err != nil {
		// Fall back to expired cache on network failure
		if cached := readCachedClientFrom(cacheDir); cached != nil {
			log.Printf("[lvt/testing] CDN fetch failed (%v), using expired cache (%d bytes)", err, len(cached))
			return cached, nil
		}
		return nil, fmt.Errorf("CDN fetch failed (no cache available): %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if cached := readCachedClientFrom(cacheDir); cached != nil {
			log.Printf("[lvt/testing] CDN returned status %d, using expired cache (%d bytes)", resp.StatusCode, len(cached))
			return cached, nil
		}
		return nil, fmt.Errorf("CDN returned status %d for %s (no cache available)", resp.StatusCode, cdnURL)
	}

	const maxSize = 10 << 20 // 10MB guard against unexpected responses
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSize))
	if err != nil {
		return nil, fmt.Errorf("failed to read CDN response: %w", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("CDN returned empty response for %s", cdnURL)
	}

	// Log the resolved URL (after redirects) to show the actual version fetched
	resolvedURL := resp.Request.URL.String()
	log.Printf("[lvt/testing] Fetched client library from CDN (%d bytes, resolved: %s)", len(data), resolvedURL)

	// Write to disk cache atomically (best-effort)
	if cacheDir != "" {
		_ = os.MkdirAll(cacheDir, 0755)
		_ = writeFileAtomic(filepath.Join(cacheDir, clientCacheFile), data)
	}

	return data, nil
}

// writeFileAtomic writes data to a temporary file and renames it to path,
// preventing other processes from observing a partially-written file.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpName) // no-op after successful rename
	}()

	if _, err := tmp.Write(data); err != nil {
		return err
	}
	_ = tmp.Sync()
	if err := tmp.Close(); err != nil {
		return err
	}
	closed = true
	return os.Rename(tmpName, path)
}

const (
	dockerImage           = "chromedp/headless-shell:latest"
	chromeContainerPrefix = "chrome-e2e-test-"
	// testContainerPrefix is used for app containers in integration tests.
	// These containers are created by runDockerContainer in e2e tests.
	// Unlike Chrome containers, they don't use --rm flag and can linger after crashes.
	// No grace period is applied because test containers should be ephemeral and
	// are only created/destroyed within a single test run.
	testContainerPrefix = "lvt-test-"
	staleContainerGrace = 1 * time.Minute // Reduced from 10 min for faster cleanup
)

func removeContainersByFilter(filter string, shouldRemove func(string) (bool, error)) ([]string, error) {
	listCmd := exec.Command("docker", "ps", "-aq", "-f", fmt.Sprintf("name=%s", filter))
	output, err := listCmd.Output()
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(strings.TrimSpace(string(output)))
	if shouldRemove != nil {
		filtered := make([]string, 0, len(ids))
		for _, id := range ids {
			ok, err := shouldRemove(id)
			if err != nil {
				return nil, err
			}
			if ok {
				filtered = append(filtered, id)
			}
		}
		ids = filtered
	}
	if len(ids) == 0 {
		return nil, nil
	}
	args := append([]string{"rm", "-f"}, ids...)
	rmCmd := exec.Command("docker", args...)
	if rmOutput, err := rmCmd.CombinedOutput(); err != nil {
		return ids, fmt.Errorf("docker rm failed: %w (%s)", err, strings.TrimSpace(string(rmOutput)))
	}
	return ids, nil
}

func cleanupContainerByName(tb testing.TB, name string) {
	if removed, err := removeContainersByFilter(name, nil); err != nil {
		if tb != nil {
			tb.Logf("warning: failed to clean Chrome container %s: %v", name, err)
		} else {
			fmt.Fprintf(os.Stderr, "warning: failed to clean Chrome container %s: %v\n", name, err)
		}
	} else if len(removed) > 0 {
		msg := fmt.Sprintf("Cleaned up leftover Chrome container(s): %s", strings.Join(removed, ", "))
		if tb != nil {
			tb.Log(msg)
		} else {
			fmt.Fprintln(os.Stderr, msg)
		}
	}
}

// CleanupChromeContainers removes any lingering Chrome containers created by the test helpers.
func CleanupChromeContainers() {
	shouldRemove := func(id string) (bool, error) {
		inspectCmd := exec.Command("docker", "inspect", "--format", "{{.State.Running}} {{.State.StartedAt}}", id)
		inspectOutput, err := inspectCmd.Output()
		if err != nil {
			return true, err
		}
		fields := strings.Fields(strings.TrimSpace(string(inspectOutput)))
		if len(fields) < 2 {
			return true, nil
		}
		running := fields[0] == "true"
		startedAt, err := time.Parse(time.RFC3339Nano, fields[1])
		if err != nil {
			startedAt, err = time.Parse(time.RFC3339, fields[1])
			if err != nil {
				return true, nil
			}
		}
		if !running {
			return true, nil
		}
		return time.Since(startedAt) > staleContainerGrace, nil
	}
	if removed, err := removeContainersByFilter(chromeContainerPrefix, shouldRemove); err != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to clean Chrome containers: %v\n", err)
	} else if len(removed) > 0 {
		fmt.Fprintf(os.Stderr, "Cleaned up %d lingering Chrome container(s): %s\n", len(removed), strings.Join(removed, ", "))
	}
}

// CleanupTestContainers removes any lingering test app containers (lvt-test-*).
// These containers are created by runDockerContainer in e2e tests for integration testing.
// Unlike Chrome containers which use --rm flag, these can linger if tests crash or are interrupted.
func CleanupTestContainers() {
	// Remove all containers matching the prefix, regardless of state
	// We don't apply grace period for test containers as they should be ephemeral
	if removed, err := removeContainersByFilter(testContainerPrefix, nil); err != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to clean test containers: %v\n", err)
	} else if len(removed) > 0 {
		fmt.Fprintf(os.Stderr, "Cleaned up %d stale test container(s): %s\n", len(removed), strings.Join(removed, ", "))
	}
}

// CleanupAllTestContainers removes both Chrome containers and test app containers.
// This is a convenience function to run all cleanup operations before tests start.
func CleanupAllTestContainers() {
	CleanupChromeContainers()
	CleanupTestContainers()
}

// portClaimAge is how long a port stays claimed: longer than a caller takes
// to build its server and bind the port.
const portClaimAge = 10 * time.Minute

// GetFreePort asks the kernel for a port that is free on every address, not
// only on localhost, because a test server can listen on all of them. The
// port is not bound when it returns, so the kernel can hand it out again.
// Test packages run at the same time, so each port is also claimed with a
// file, and no other call gets it while the caller builds its server.
func GetFreePort() (int, error) {
	dir := filepath.Join(os.TempDir(), "lvt-test-ports")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	for range 100 {
		l, err := net.Listen("tcp", ":0")
		if err != nil {
			return 0, err
		}
		port := l.Addr().(*net.TCPAddr).Port
		l.Close()
		if claimPort(filepath.Join(dir, strconv.Itoa(port))) {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free port that another test has not claimed in %s", dir)
}

func claimPort(path string) bool {
	if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) > portClaimAge {
		_ = os.Remove(path)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return false
	}
	return f.Close() == nil
}

// GetChromeTestURL returns the URL for Chrome (in Docker) to access the test server
// Chrome container uses host.docker.internal to reach the host on all platforms
func GetChromeTestURL(port int) string {
	portStr := fmt.Sprintf("%d", port)
	return "http://host.docker.internal:" + portStr
}

// StartDockerChrome starts the chromedp headless-shell Docker container on
// debugPort. It returns an error if the container fails to start or Chrome
// fails to become ready.
//
// The caller picks debugPort, usually with GetFreePort. Another process can
// take that port before Docker binds it, so prefer StartDockerChromeOnFreePort,
// which has no such gap.
func StartDockerChrome(t *testing.T, debugPort int) error {
	t.Helper()
	ensureChromeImage(t)

	containerName := chromeContainerName(debugPort)
	cleanupContainerByName(t, containerName)

	t.Log("Starting Chrome headless Docker container...")
	if err := runChromeContainer(containerName, fmt.Sprintf("%d:9222", debugPort)); err != nil {
		return err
	}
	return waitForChrome(t, containerName, debugPort)
}

// StartDockerChromeOnFreePort starts the chromedp headless-shell Docker
// container on a host port that Docker picks, and returns that port. Docker
// picks and binds the port in one step, so no other process can take it in
// between. Stop the container with StopDockerChrome(t, port).
//
// It can skip or fail the test (no Docker, or a failed image pull), so call it
// from the test goroutine. To start several containers from other goroutines,
// start one from the test goroutine first: the image is then present and the
// later calls only log.
func StartDockerChromeOnFreePort(t *testing.T) (int, error) {
	t.Helper()
	ensureChromeImage(t)

	// The container name carries the port, and the port is not known until
	// the container runs. Start under a temporary name, then rename.
	// The temporary name keeps the prefix, so CleanupChromeContainers
	// removes the container if this process dies before the rename.
	pendingName := fmt.Sprintf("%spending-%d-%d", chromeContainerPrefix, os.Getpid(), time.Now().UnixNano())

	t.Log("Starting Chrome headless Docker container...")
	if err := runChromeContainer(pendingName, "9222"); err != nil {
		return 0, err
	}
	remove := func(name string) {
		_, _ = exec.Command("docker", "rm", "-f", name).CombinedOutput()
	}

	out, err := exec.Command("docker", "port", pendingName, "9222/tcp").CombinedOutput()
	if err != nil {
		remove(pendingName)
		return 0, fmt.Errorf("failed to read the Chrome container's host port: %w (output: %s)", err, out)
	}
	port, err := parseDockerPort(string(out))
	if err != nil {
		remove(pendingName)
		return 0, err
	}

	containerName := chromeContainerName(port)
	// A running container with this name would hold the port, so only a
	// stopped leftover can be in the way.
	cleanupContainerByName(t, containerName)
	if out, err := exec.Command("docker", "rename", pendingName, containerName).CombinedOutput(); err != nil {
		remove(pendingName)
		return 0, fmt.Errorf("failed to rename the Chrome container: %w (output: %s)", err, out)
	}

	if err := waitForChrome(t, containerName, port); err != nil {
		return 0, err
	}
	return port, nil
}

// chromeContainerName is the name of the Chrome container that serves
// debugPort. StopDockerChrome finds the container by this name.
func chromeContainerName(debugPort int) string {
	return fmt.Sprintf("%s%d", chromeContainerPrefix, debugPort)
}

// parseDockerPort reads the host port from the output of `docker port`, which
// has one "address:port" line for each address family, for example
// "0.0.0.0:32768" and "[::]:32768". It prefers the IPv4 line.
func parseDockerPort(output string) (int, error) {
	var fallback int
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		_, portStr, err := net.SplitHostPort(line)
		if err != nil {
			continue
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port <= 0 {
			continue
		}
		if !strings.HasPrefix(line, "[") {
			return port, nil
		}
		if fallback == 0 {
			fallback = port
		}
	}
	if fallback != 0 {
		return fallback, nil
	}
	return 0, fmt.Errorf("no host port in `docker port` output: %q", output)
}

// ensureChromeImage skips the test when Docker is not available, and pulls
// the Chrome image when it is not present.
func ensureChromeImage(t *testing.T) {
	t.Helper()

	if _, err := exec.Command("docker", "version").CombinedOutput(); err != nil {
		t.Skip("Docker not available, skipping E2E test")
	}

	checkCmd := exec.Command("docker", "image", "inspect", dockerImage)
	if _, err := checkCmd.CombinedOutput(); err == nil {
		t.Log("✅ Docker image already exists, skipping pull")
		return
	}

	t.Log("Pulling chromedp/headless-shell Docker image...")
	pullCtx, pullCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer pullCancel()

	pullCmd := exec.CommandContext(pullCtx, "docker", "pull", dockerImage)
	// CombinedOutput closes the pipes, which avoids an I/O wait.
	if output, err := pullCmd.CombinedOutput(); err != nil {
		if pullCtx.Err() == context.DeadlineExceeded {
			t.Fatal("Docker pull timed out after 60 seconds")
		}
		t.Fatalf("Failed to pull Docker image: %v\nOutput: %s", err, output)
	}
	t.Log("✅ Docker image pulled successfully")
}

// runChromeContainer starts a detached Chrome container. portMapping is the
// value of docker's -p flag: "<host>:9222" for a fixed host port, or "9222"
// to let Docker pick the host port.
func runChromeContainer(containerName, portMapping string) error {
	// Run in detached mode (-d) to avoid I/O wait, --rm for auto-cleanup.
	//
	// Resource limits: --memory 512m guards runaway containers; --shm-size
	// 256m bumps the default 64m /dev/shm so renderers don't crash under
	// high-frequency DOM updates. CPU is intentionally uncapped — the
	// previous --cpus 0.5 caused server-pushed renders (TriggerAction-
	// driven) to queue for ~7s and then burst, and even --cpus 2 leaves a
	// narrower flake window for animation-cleanup-timing-sensitive tests
	// like TestHighlightOnChange. Chrome rarely exceeds 1 CPU on these
	// test pages in practice, so the unbounded ceiling is a near no-op
	// for typical runs while eliminating the flake. See livetemplate/lvt#314
	// for reproducer traces and tradeoff discussion.
	//
	// Trailing flags (passed to headless-shell's run.sh as $@) disable
	// Chrome's tab backgrounding heuristics — in headless mode the renderer
	// is never visible, so default Chrome treats every tab as backgrounded
	// and applies aggressive WS/timer throttling.
	//
	// --disable-gpu: the container has no GPU, and Chrome's software one can
	// freeze a page for about 4.5s, longer than many waits.
	cmd := exec.Command("docker", "run", "-d",
		"--rm",
		"--memory", "512m",
		"--shm-size", "256m",
		"-p", portMapping,
		"--name", containerName,
		"--add-host", "host.docker.internal:host-gateway",
		dockerImage,
		"--disable-gpu",
		"--disable-background-timer-throttling",
		"--disable-renderer-backgrounding",
		"--disable-backgrounding-occluded-windows",
		"--disable-features=IntensiveWakeUpThrottling",
	)

	// CombinedOutput closes the pipes, which avoids an I/O wait. Docker
	// writes the reason for a failed start (for example a port that is
	// already allocated) to stderr, so the error carries the output.
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to start Chrome Docker container: %w (output: %s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// waitForChrome waits up to 60 seconds for Chrome in containerName to answer
// on debugPort. On a timeout it logs the container's output and removes the
// container.
func waitForChrome(t *testing.T, containerName string, debugPort int) error {
	t.Helper()

	t.Log("Waiting for Chrome to be ready...")
	chromeURL := fmt.Sprintf("http://localhost:%d/json/version", debugPort)
	// A request that hangs must not use up the 60 seconds.
	client := &http.Client{Timeout: 2 * time.Second}
	var lastErr error
	for i := 0; i < 120; i++ { // 120 iterations × 500ms = 60 seconds
		resp, err := client.Get(chromeURL)
		if err == nil {
			resp.Body.Close()
			t.Logf("✅ Chrome ready after %d attempts (%.1fs)", i+1, float64(i+1)*0.5)
			t.Log("✅ Chrome headless Docker container ready")
			return nil
		}
		lastErr = err
		time.Sleep(500 * time.Millisecond)
	}

	t.Logf("Chrome failed to start within 60 seconds. Last error: %v", lastErr)
	logsCmd := exec.Command("docker", "logs", "--tail", "50", containerName)
	if output, err := logsCmd.CombinedOutput(); err == nil && len(output) > 0 {
		t.Logf("Chrome container logs:\n%s", string(output))
	}
	_, _ = exec.Command("docker", "rm", "-f", containerName).CombinedOutput()
	return fmt.Errorf("chrome failed to start within 60 seconds: %w", lastErr)
}

// StopDockerChrome stops and removes the Chrome Docker container
// t can be nil for cleanup scenarios (e.g., TestMain cleanup)
func StopDockerChrome(t *testing.T, debugPort int) {
	if t != nil {
		t.Helper()
		t.Log("Stopping Chrome Docker container...")
	} else {
		log.Println("Stopping Chrome Docker container...")
	}

	containerName := chromeContainerName(debugPort)

	// docker rm -f will stop and remove the container in one command
	// The -f flag forces removal even if the container is running
	rmCmd := exec.Command("docker", "rm", "-f", containerName)
	// Use Output() to properly close pipes and avoid I/O wait
	if output, err := rmCmd.CombinedOutput(); err != nil {
		// Only log if it's not a "no such container" error (which is fine)
		errMsg := string(output)
		if !strings.Contains(errMsg, "No such container") && !strings.Contains(err.Error(), "No such container") {
			if t != nil {
				t.Logf("Warning: Failed to remove Docker container: %v (output: %s)", err, errMsg)
			} else {
				log.Printf("Warning: Failed to remove Docker container: %v (output: %s)", err, errMsg)
			}
		}
	}
}

// StartTestServer builds the Go server at mainPath ("main.go", "./cmd") and
// starts it on port. The server stops when the test ends. For more control
// (extra env, a ready path, logs), use StartServer.
func StartTestServer(t *testing.T, mainPath string, port int) *exec.Cmd {
	t.Helper()
	return StartServer(t, ServerOptions{Package: mainPath, Port: port}).Cmd
}

// StartTestServerBinary starts a pre-built binary as the test server on port.
// The server stops when the test ends.
func StartTestServerBinary(t *testing.T, binaryPath string, port int) *exec.Cmd {
	t.Helper()
	return StartServer(t, ServerOptions{BinaryPath: binaryPath, Port: port}).Cmd
}

// ServeClientLibrary serves the LiveTemplate client browser bundle fetched from CDN.
// This is for development/testing purposes only. In production, serve from CDN directly.
func ServeClientLibrary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(GetClientLibraryJS())
}

func getCSSCDNURL() string {
	if url := os.Getenv("LVT_CSS_CDN_URL"); url != "" {
		return url
	}
	return defaultCSSCDNURL
}

// GetClientCSS returns the shared LiveTemplate CSS fetched from CDN.
// The result is cached in memory (per-process) and on disk (with TTL).
// On CDN failure, falls back to an expired disk cache if available.
func GetClientCSS() []byte {
	cssOnce.Do(func() {
		cssBytes, cssFetchErr = fetchCSS()
	})
	if cssFetchErr != nil {
		log.Printf("[lvt/testing] Warning: CSS not available: %v", cssFetchErr)
		return nil
	}
	return cssBytes
}

func readCachedCSSFrom(dir string) []byte {
	if dir == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(dir, cssCacheFile))
	if err != nil || len(data) == 0 {
		return nil
	}
	return data
}

// findLocalCSS walks up from the working directory looking for client/livetemplate.css.
// This is a fallback for development when the CSS hasn't been published to npm yet.
func findLocalCSS() []byte {
	dir, err := os.Getwd()
	if err != nil {
		return nil
	}
	for {
		candidate := filepath.Join(dir, "client", "livetemplate.css")
		if data, err := os.ReadFile(candidate); err == nil && len(data) > 0 {
			log.Printf("[lvt/testing] Using local CSS from %s (%d bytes)", candidate, len(data))
			return data
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

func fetchCSS() ([]byte, error) {
	// Try local file first (instant, no network latency)
	if data := findLocalCSS(); data != nil {
		return data, nil
	}

	cacheDir := clientCacheDir()

	// Check fresh disk cache
	if cacheDir != "" {
		cachePath := filepath.Join(cacheDir, cssCacheFile)
		info, err := os.Stat(cachePath)
		if err == nil && time.Since(info.ModTime()) < clientCacheTTL {
			if data, err := os.ReadFile(cachePath); err == nil && len(data) > 0 {
				log.Printf("[lvt/testing] Using cached CSS (%d bytes, age: %v)", len(data), time.Since(info.ModTime()).Round(time.Second))
				return data, nil
			}
		}
	}

	// Fetch from CDN
	cdnURL := getCSSCDNURL()
	log.Printf("[lvt/testing] Fetching CSS from %s", cdnURL)

	httpClient := &http.Client{Timeout: clientFetchTimeout}
	resp, err := httpClient.Get(cdnURL)
	if err != nil {
		if cached := readCachedCSSFrom(cacheDir); cached != nil {
			log.Printf("[lvt/testing] CSS CDN fetch failed (%v), using expired cache", err)
			return cached, nil
		}
		// Fall back to local file (for pre-publish development)
		if data := findLocalCSS(); data != nil {
			return data, nil
		}
		return nil, fmt.Errorf("CSS CDN fetch failed (no cache or local file available): %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if cached := readCachedCSSFrom(cacheDir); cached != nil {
			log.Printf("[lvt/testing] CSS CDN returned status %d, using expired cache", resp.StatusCode)
			return cached, nil
		}
		// Fall back to local file (for pre-publish development)
		if data := findLocalCSS(); data != nil {
			return data, nil
		}
		return nil, fmt.Errorf("CSS CDN returned status %d for %s (no cache or local file available)", resp.StatusCode, cdnURL)
	}

	const maxSize = 1 << 20 // 1MB guard
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSize))
	if err != nil {
		return nil, fmt.Errorf("failed to read CSS CDN response: %w", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("CSS CDN returned empty response for %s", cdnURL)
	}

	resolvedURL := resp.Request.URL.String()
	log.Printf("[lvt/testing] Fetched CSS from CDN (%d bytes, resolved: %s)", len(data), resolvedURL)

	// Write to disk cache atomically (best-effort)
	if cacheDir != "" {
		_ = os.MkdirAll(cacheDir, 0755)
		_ = writeFileAtomic(filepath.Join(cacheDir, cssCacheFile), data)
	}

	return data, nil
}

// ServeCSS serves the shared LiveTemplate CSS fetched from CDN.
// This is for development/testing purposes only. In production, serve from CDN directly.
func ServeCSS(w http.ResponseWriter, r *http.Request) {
	css := GetClientCSS()
	if css == nil {
		http.Error(w, "CSS not available", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/css")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(css)
}

// WaitForServer polls an HTTP server until it responds or timeout is reached.
// This is useful when starting a custom server in tests.
func WaitForServer(t *testing.T, serverURL string, timeout time.Duration) {
	t.Helper()

	// Use a client with per-request timeout to prevent indefinite blocking
	client := &http.Client{Timeout: 2 * time.Second}

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := client.Get(serverURL)
		if err == nil {
			resp.Body.Close()
			t.Logf("✅ Server ready at %s", serverURL)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("Server at %s failed to become ready within %v", serverURL, timeout)
}

// WaitFor polls a JavaScript condition until it returns true or timeout is reached.
// This is a generic condition-based wait utility that eliminates arbitrary sleeps.
//
// The condition must be a JavaScript expression that evaluates to a boolean.
//
// Examples:
//   - WaitFor("document.getElementById('modal').style.display === 'flex'", 5*time.Second)
//   - WaitFor("document.querySelector('.item').textContent === 'Hello'", 3*time.Second)
//   - WaitFor("document.querySelectorAll('.item').length === 5", 5*time.Second)
//   - WaitFor("!document.getElementById('modal').hasAttribute('hidden')", 2*time.Second)
func WaitFor(condition string, timeout time.Duration) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		startTime := time.Now()

		for {
			// Check context first to fail fast if parent canceled
			select {
			case <-ctx.Done():
				return fmt.Errorf("context canceled while waiting for condition '%s': %w", condition, ctx.Err())
			default:
			}

			var result bool
			err := chromedp.Evaluate(condition, &result).Do(ctx)

			if err != nil {
				// Don't fail immediately on evaluation errors - the DOM might not be ready yet
				// Just log and continue polling
				if time.Since(startTime) > timeout {
					return fmt.Errorf("timeout waiting for condition '%s' (last error: %v)", condition, err)
				}
			} else if result {
				// Condition met
				return nil
			}

			if time.Since(startTime) > timeout {
				// Capture diagnostic info to help debug timeout issues
				var readyState, clientState, wrapperExists, scriptInfo, wrapperLoading, wsInfo string
				_ = chromedp.Evaluate(`document.readyState`, &readyState).Do(ctx)
				_ = chromedp.Evaluate(`window.liveTemplateClient ? 'exists' : 'missing'`, &clientState).Do(ctx)
				_ = chromedp.Evaluate(`document.querySelector('[data-lvt-id]') ? 'exists' : 'missing'`, &wrapperExists).Do(ctx)

				// Check if wrapper has data-lvt-loading attribute (this blocks client initialization!)
				_ = chromedp.Evaluate(`(() => {
					const wrapper = document.querySelector('[data-lvt-id]');
					if (!wrapper) return 'no-wrapper';
					return wrapper.getAttribute('data-lvt-loading') || 'not-set';
				})()`, &wrapperLoading).Do(ctx)

				// Check if the client script tag exists and its status
				_ = chromedp.Evaluate(`(() => {
					const scripts = Array.from(document.querySelectorAll('script'));
					const clientScript = scripts.find(s => s.src && (s.src.includes('livetemplate-client') || s.src.includes('unpkg.com')));
					if (!clientScript) return 'no-script-tag';
					return clientScript.src + ' (loaded:' + (clientScript.complete || 'unknown') + ')';
				})()`, &scriptInfo).Do(ctx)

				// Check WebSocket connection state
				_ = chromedp.Evaluate(`(() => {
				const client = window.liveTemplateClient;
				if (!client) return 'no-client';
				if (!client.ws) return 'no-websocket';
				const states = ['CONNECTING', 'OPEN', 'CLOSING', 'CLOSED'];
				const state = states[client.ws.readyState] || 'UNKNOWN';
				const url = client.ws.url || 'no-url';
				return state + '|' + url;
			})()`, &wsInfo).Do(ctx)

				// Check detailed client.isReady() state
				var isReadyInfo string
				_ = chromedp.Evaluate(`(() => {
					const client = window.liveTemplateClient;
					if (!client) return 'no-client';
					const wrapper = client.wrapperElement;
					const hasLoadingAttr = wrapper && wrapper.hasAttribute('data-lvt-loading');
					const wsManagerState = client.webSocketManager?.getReadyState?.();
					const isReady = typeof client.isReady === 'function' ? client.isReady() : 'not-a-function';
					return 'isReady=' + isReady + ',hasLoadingAttr=' + hasLoadingAttr + ',wsManagerState=' + wsManagerState + ',useHTTP=' + client.useHTTP;
				})()`, &isReadyInfo).Do(ctx)

				return fmt.Errorf("timeout waiting for condition '%s' after %v (readyState: %s, client: %s, wrapper: %s, data-lvt-loading: %s, ws: %s, script: %s, isReadyDetails: %s)",
					condition, timeout, readyState, clientState, wrapperExists, wrapperLoading, wsInfo, scriptInfo, isReadyInfo)
			}

			// Poll every 100ms (increased from 10ms for stability)
			// This reduces CPU thrashing and makes checks more reliable
			time.Sleep(100 * time.Millisecond)
		}
	})
}

// WaitForText waits for an element's text content to include the specified text.
// This is a convenience wrapper around WaitFor for common text-matching scenarios.
//
// The selector is a CSS selector, and text is the substring to match.
// Returns an error if the condition is not met within the timeout.
//
// Examples:
//
//	WaitForText("section", "No results found", 5*time.Second)
//	WaitForText("tbody", "First Todo Item", 10*time.Second)
//	WaitForText(".status", "Connected", 3*time.Second)
func WaitForText(selector, text string, timeout time.Duration) chromedp.Action {
	condition := fmt.Sprintf(`
		(() => {
			const el = document.querySelector('%s');
			return el && el.textContent && el.textContent.includes(%q);
		})()
	`, selector, text)
	return WaitFor(condition, timeout)
}

// WaitForCount waits for a specific number of elements to match the selector.
// This is a convenience wrapper around WaitFor for counting elements.
//
// The selector is a CSS selector, and expectedCount is the exact number of elements expected.
// Returns an error if the condition is not met within the timeout.
//
// Examples:
//
//	WaitForCount("tbody tr", 3, 5*time.Second)
//	WaitForCount(".todo-item", 10, 10*time.Second)
//	WaitForCount("button[disabled]", 0, 3*time.Second)
func WaitForCount(selector string, expectedCount int, timeout time.Duration) chromedp.Action {
	condition := fmt.Sprintf(`document.querySelectorAll('%s').length === %d`, selector, expectedCount)
	return WaitFor(condition, timeout)
}

// WaitForWebSocketReady waits until the wrapper element exists and the client
// reports ready, which it does once the first WebSocket update is applied.
// It polls with JavaScript inside timeout and reports the page's state when
// it gives up. It does not use chromedp.WaitVisible: that waits on chromedp's
// own DOM tracking with no timeout, and a page whose tracking stalled after a
// navigation hung until the test's deadline with no clue why.
func WaitForWebSocketReady(timeout time.Duration) chromedp.Action {
	return WaitFor(`
		(() => {
			const wrapper = document.querySelector('[data-lvt-id]');
			const client = window.liveTemplateClient;
			const clientReady = typeof client?.isReady === 'function' ? client.isReady() : false;
			return !!wrapper && clientReady;
		})()
	`, timeout)
}

// ValidateNoTemplateExpressions checks that the specified element does not contain
// raw Go template expressions like {{if}}, {{range}}, {{define}}, etc.
// This catches the bug where unflattened templates are used in WebSocket tree generation.
func ValidateNoTemplateExpressions(selector string) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		var innerHTML string
		if err := chromedp.InnerHTML(selector, &innerHTML, chromedp.ByQuery).Do(ctx); err != nil {
			return fmt.Errorf("failed to get innerHTML of %s: %w", selector, err)
		}

		// Check for common template expressions
		templateExpressions := []string{
			"{{if",
			"{{range",
			"{{define",
			"{{template",
			"{{with",
			"{{block",
			"{{else",
			"{{end}}",
		}

		for _, expr := range templateExpressions {
			if strings.Contains(innerHTML, expr) {
				// Find context around the expression for better error messages
				idx := strings.Index(innerHTML, expr)
				start := idx - 50
				if start < 0 {
					start = 0
				}
				end := idx + 100
				if end > len(innerHTML) {
					end = len(innerHTML)
				}
				context := innerHTML[start:end]

				return fmt.Errorf("raw template expression %q found in HTML (context: ...%s...)", expr, context)
			}
		}

		return nil
	})
}

// SetupUpdateEventListener sets up a non-blocking event listener that captures
// 'lvt:updated' events in window.__capturedEvents array.
// This must be called BEFORE the action that triggers the event.
// Then use WaitForUpdateEvent to poll for the captured event.
//
// Example:
//
//	chromedp.Run(ctx,
//	    SetupUpdateEventListener(),           // Setup listener (non-blocking)
//	    chromedp.SendKeys(...),                // Trigger action
//	    WaitForUpdateEvent("search", 5*time.Second),  // Poll for captured event
//	)
func SetupUpdateEventListener() chromedp.Action {
	return chromedp.Evaluate(`
		(() => {
			window.__capturedEvents = [];
			const wrapper = document.querySelector('[data-lvt-id]');
			if (wrapper) {
				// Remove existing listener if any
				if (window.__capturedEventsHandler) {
					wrapper.removeEventListener('lvt:updated', window.__capturedEventsHandler);
				}
				// Create and store new handler
				window.__capturedEventsHandler = (e) => {
					window.__capturedEvents.push({
						action: e.detail.action,
						messageCount: e.detail.messageCount,
						success: e.detail.success,
						timestamp: Date.now()
					});
				};
				wrapper.addEventListener('lvt:updated', window.__capturedEventsHandler);
			}
		})();
	`, nil)
}

// WaitForUpdateEvent polls for a captured 'lvt:updated' event.
// Must be used after SetupUpdateEventListener().
// Optionally filters by action name if provided.
//
// This is deterministic - it waits for the actual event to fire, not arbitrary timeouts.
func WaitForUpdateEvent(actionName string, timeout time.Duration) chromedp.Action {
	condition := `
		(() => {
			const events = window.__capturedEvents || [];
			return events.length > 0;
		})()
	`

	if actionName != "" {
		condition = fmt.Sprintf(`
			(() => {
				const events = window.__capturedEvents || [];
				return events.some(e => e.action === %q);
			})()
		`, actionName)
	}

	return WaitFor(condition, timeout)
}

// ValidatePicoCSS returns a chromedp.Action that checks the rendered DOM against
// Pico CSS conventions. Returns an error listing all violations found.
// Rules checked:
//  1. Forms with text input + button should use <fieldset role="group">
//  2. No unstyled <output data-flash> — use <ins>/<del> instead of FlashTag
//  3. No inline styles except <ins>/<del> block pattern and component internals
//  4. No style="display:none" — use hidden attribute instead
func ValidatePicoCSS() chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		var violations string
		if err := chromedp.Evaluate(`(() => {
			const v = [];

			// Rule 1: Forms with text input + button should use fieldset[role="group"]
			document.querySelectorAll('form').forEach(form => {
				const textInput = form.querySelector('input[type="text"], input[type="search"], input:not([type])');
				const button = form.querySelector('button');
				if (textInput && button) {
					const fieldset = form.querySelector('fieldset[role="group"]');
					if (!fieldset || !fieldset.contains(textInput) || !fieldset.contains(button)) {
						v.push('form "' + (form.name || 'unnamed') + '": input + button should be inside <fieldset role="group">');
					}
				}
			});

			// Rule 2: No unstyled <output data-flash>
			document.querySelectorAll('output[data-flash]').forEach(el => {
				v.push('<output data-flash="' + el.dataset.flash + '"> should use <ins>/<del> instead of FlashTag');
			});

			// Rule 3: No inline styles (except <ins>/<del> block pattern and component internals)
			document.querySelectorAll('[style]').forEach(el => {
				if (el.tagName === 'INS' || el.tagName === 'DEL') return;
				if (el.closest('[data-modal]') || el.closest('[data-lvt-toast-stack]')) return;
				v.push('inline style on <' + el.tagName.toLowerCase() + '>');
			});

			// Rule 4: No style="display:none" — use hidden attribute
			document.querySelectorAll('[style]').forEach(el => {
				const s = el.getAttribute('style') || '';
				if (s.includes('display') && s.includes('none') && !el.closest('[data-modal]') && !el.closest('[data-lvt-toast-stack]')) {
					v.push('<' + el.tagName.toLowerCase() + '> uses style="display:none" — use hidden attribute');
				}
			});

			return v.join('; ');
		})()`, &violations).Do(ctx); err != nil {
			return fmt.Errorf("ValidatePicoCSS failed: %w", err)
		}

		if violations != "" {
			return fmt.Errorf("pico CSS violations: %s", violations)
		}
		return nil
	})
}
