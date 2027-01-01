package exporter

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeBasePath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"/", "", false},
		{"repo", "/repo", false},
		{"/repo/", "/repo", false},
		{"/one/two", "/one/two", false},
		{"https://example.com/repo", "", true},
		{"//example.com/repo", "", true},
		{"/repo?x=1", "", true},
		{"/repo#readme", "", true},
		{"/../repo", "", true},
		{"/repo%2Fadmin", "", true},
	}
	for _, test := range tests {
		got, err := normalizeBasePath(test.input)
		if test.wantErr {
			if err == nil {
				t.Errorf("normalizeBasePath(%q) = %q, want error", test.input, got)
			}
			continue
		}
		if err != nil || got != test.want {
			t.Errorf("normalizeBasePath(%q) = %q, %v; want %q", test.input, got, err, test.want)
		}
	}
}

func TestNormalizeConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := normalizeConfig(Config{Dir: dir, Routes: []string{"about", "/team/"}})
	if err != nil {
		t.Fatalf("normalizeConfig failed: %v", err)
	}
	if cfg.dir != dir || cfg.out != filepath.Join(dir, "dist") || cfg.basePath != "" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
	if len(cfg.routes) != 2 || cfg.routes[0] != "/about" || cfg.routes[1] != "/team/" {
		t.Errorf("unexpected routes: %v", cfg.routes)
	}

	cfg, err = normalizeConfig(Config{Dir: dir, Out: "public", BasePath: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.out != filepath.Join(dir, "public") || cfg.basePath != "/repo" {
		t.Errorf("unexpected custom config: %+v", cfg)
	}
	if _, err := normalizeConfig(Config{Dir: dir, Routes: []string{"/search?q=go"}}); err == nil {
		t.Error("expected a query route to be rejected")
	}
	if _, err := normalizeConfig(Config{Dir: dir, Routes: []string{"/assets%2Fapp.css"}}); err == nil {
		t.Error("expected an encoded path separator to be rejected")
	}
	if _, err := normalizeConfig(Config{Dir: filepath.Join(dir, "missing")}); err == nil {
		t.Error("expected a missing app directory to be rejected")
	}
}

func TestCheckOutputPath(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	appDir := filepath.Join(parent, "app")
	out := filepath.Join(appDir, "dist")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkOutputPath(appDir, out, false); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("existing output error = %v, want --force guidance", err)
	}
	if err := checkOutputPath(appDir, out, true); err != nil {
		t.Errorf("forced output check failed: %v", err)
	}
	if err := checkOutputPath(appDir, appDir, true); err == nil {
		t.Error("expected the app directory itself to be rejected")
	}
	if err := checkOutputPath(appDir, parent, true); err == nil {
		t.Error("expected an app parent directory to be rejected")
	}
	if err := checkOutputPath(appDir, filepath.Join(appDir, "new"), false); err != nil {
		t.Errorf("new output check failed: %v", err)
	}

	alias := filepath.Join(parent, "alias")
	if err := os.Symlink(parent, alias); err != nil {
		t.Logf("symlink test unavailable: %v", err)
		return
	}
	if err := checkOutputPath(appDir, filepath.Join(alias, "app"), true); err == nil {
		t.Error("expected a symlink alias of the app directory to be rejected")
	}
	if err := checkOutputPath(appDir, filepath.Join(alias, "app", "new-dist"), false); err != nil {
		t.Errorf("safe output below a symlinked app path was rejected: %v", err)
	}
}

func TestOutputExclusionPaths(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	appDir := filepath.Join(parent, "app")
	staging := filepath.Join(appDir, "public", ".lvt-static-export-123")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(appDir, "dist")
	outside := filepath.Join(parent, "outside")
	got := outputExclusionPaths(appDir, staging, out, outside)
	want := []string{"/public/.lvt-static-export-123", "/dist"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("outputExclusionPaths = %v, want %v", got, want)
	}
}

func TestCommitOutput(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	out := filepath.Join(parent, "dist")
	staging := filepath.Join(parent, "staging")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "old.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "new.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := commitOutput(staging, out, false); err == nil {
		t.Fatal("expected an existing output to require force")
	}
	if readExportedFile(t, out, "old.txt") != "old" {
		t.Fatal("existing output changed after a rejected commit")
	}
	if err := commitOutput(staging, out, true); err != nil {
		t.Fatalf("forced commit failed: %v", err)
	}
	if readExportedFile(t, out, "new.txt") != "new" {
		t.Fatal("new output was not published")
	}
	if _, err := os.Stat(filepath.Join(out, "old.txt")); !os.IsNotExist(err) {
		t.Fatal("stale output file remains")
	}
	backups, err := filepath.Glob(filepath.Join(parent, ".lvt-static-export-backup-*"))
	if err != nil || len(backups) != 0 {
		t.Errorf("backup directories remain: %v, %v", backups, err)
	}
}

func TestRunExportsMultiFileApp(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("Go compiler not available")
	}
	dir := t.TempDir()
	writeFixtureFile(t, dir, "go.mod", "module example.com/staticfixture\n\ngo 1.26.0\n")
	writeFixtureFile(t, dir, "main.go", `package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
)

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, page())
	})
	mux.HandleFunc("/assets/app.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		fmt.Fprint(w, "body { color: green }")
	})
	port := os.Getenv("PORT")
	log.Fatal(http.ListenAndServe("127.0.0.1:"+port, mux))
}
`)
	writeFixtureFile(t, dir, "page.go", `package main

import "os"

func page() string {
	return "<!doctype html><html><head>" +
		"<link rel=\"stylesheet\" href=\"/assets/app.css\">" +
		"<meta name=\"dev\" content=\"" + os.Getenv("LVT_DEV_MODE") + "\">" +
		"</head><body><h1>Static fixture</h1></body></html>"
}
`)

	// Duplicate environment keys must not select the caller's port or dev mode.
	t.Setenv("PORT", "1")
	t.Setenv("LVT_DEV_MODE", "true")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	result, err := Run(ctx, Config{Dir: dir, BasePath: "/fixture"})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if result.Files != 3 || result.Bytes == 0 || result.Dir != filepath.Join(dir, "dist") {
		t.Errorf("unexpected result: %+v", result)
	}
	index := readExportedFile(t, result.Dir, "index.html")
	if !strings.Contains(index, `href="/fixture/assets/app.css"`) {
		t.Errorf("base path was not rewritten:\n%s", index)
	}
	if !strings.Contains(index, `content="false"`) {
		t.Errorf("app did not run with development mode disabled:\n%s", index)
	}
	readExportedFile(t, result.Dir, "assets/app.css")
	readExportedFile(t, result.Dir, ".nojekyll")
	if _, err := Run(ctx, Config{Dir: dir}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("second export error = %v, want existing-output guidance", err)
	}
}

func TestStartAppStopAndCancellation(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("Go compiler not available")
	}
	dir := t.TempDir()
	writeFixtureFile(t, dir, "go.mod", "module example.com/lifecyclefixture\n\ngo 1.26.0\n")
	writeFixtureFile(t, dir, "main.go", `package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
)

func main() {
	http.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<!doctype html><title>Fixture</title>")
	})
	log.Fatal(http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), nil))
}
`)
	binary, err := buildApp(context.Background(), dir, t.TempDir())
	if err != nil {
		t.Fatalf("build fixture: %v", err)
	}

	t.Run("stop", func(t *testing.T) {
		app, err := startApp(context.Background(), dir, binary, "/")
		if err != nil {
			t.Fatalf("start app: %v", err)
		}
		host := app.baseURL.Host
		app.Stop()
		select {
		case <-app.done:
		default:
			t.Fatal("app did not exit after Stop")
		}
		connection, err := net.DialTimeout("tcp", host, 500*time.Millisecond)
		if err == nil {
			_ = connection.Close()
			t.Fatal("app port still accepts connections after Stop")
		}
	})

	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		app, err := startApp(ctx, dir, binary, "/")
		if err != nil {
			cancel()
			t.Fatalf("start app: %v", err)
		}
		cancel()
		select {
		case <-app.done:
		case <-time.After(5 * time.Second):
			app.Stop()
			t.Fatal("app did not exit after context cancellation")
		}
		app.Stop()
	})
}

func writeFixtureFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatalf("write fixture %s: %v", name, err)
	}
}
