package serve

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTestApp(t *testing.T, dir, text string) {
	t.Helper()
	files := map[string]string{
		"go.mod": "module testapp\n\ngo 1.24\n",
		"main.go": `package main

import (
	"net/http"
	"os"
)

func main() {
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(text)) })
	panic(http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), nil))
}
`,
		"text.go": fmt.Sprintf("package main\n\nconst text = %q\n", text),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAppMode_RestartRunsTheNewCodeAndStopEndsIt(t *testing.T) {
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	writeTestApp(t, dir, "old")

	am, err := NewAppMode(&Server{config: &ServerConfig{Dir: dir}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(am.Stop)
	expectText(t, am, "old")

	writeTestApp(t, dir, "new")
	if err := am.Restart(); err != nil {
		t.Fatal(err)
	}
	expectText(t, am, "new")

	am.Stop()
	expectAppStopped(t, am)
}

func TestServer_StartWithTakenPortStopsTheApp(t *testing.T) {
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	writeTestApp(t, dir, "app")
	taken, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()

	config := DefaultConfig()
	config.Dir, config.Port, config.AutoDetect, config.Mode = dir, taken.Addr().(*net.TCPAddr).Port, false, ModeApp
	s, err := NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	expectText(t, s.appMode, "app")
	if err := s.Start(t.Context()); err == nil {
		t.Fatal("Start gave no error for a port that is in use")
	}
	expectAppStopped(t, s.appMode)
}

func expectAppStopped(t *testing.T, am *AppMode) {
	t.Helper()
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", am.appPort))
	if err != nil {
		t.Fatalf("the app still holds its port: %v", err)
	}
	listener.Close()
}

func expectText(t *testing.T, am *AppMode, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for ctx.Err() == nil && am.WaitForReady(ctx) != nil {
	}
	resp, err := http.Get(fmt.Sprintf("http://localhost:%d", am.appPort))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got, _ := io.ReadAll(resp.Body); string(got) != want {
		t.Fatalf("the app shows %q, want %q", got, want)
	}
}
