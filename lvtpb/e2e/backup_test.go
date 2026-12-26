package e2e_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/livetemplate/lvt/lvtpb/backup/fakes3"
	e2etest "github.com/livetemplate/lvt/testing"
)

// TestStarter_Backup follows "Back up the data" of the starter's AGENTS.md:
// the line in main.go copies to the storage that the dashboard names, and the
// commands bring the page back on another machine.
func TestStarter_Backup(t *testing.T) {
	app := newStarter(t)
	guide, err := os.ReadFile(filepath.Join(app, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	const line = "backup.Register(app, backup.Config{})"
	if !strings.Contains(string(guide), "\n"+line+"\n") {
		t.Fatalf("AGENTS.md does not have the line %q", line)
	}
	main := filepath.Join(app, "main.go")
	code, err := os.ReadFile(main)
	if err != nil {
		t.Fatal(err)
	}
	const lvtpbImport = `"github.com/livetemplate/lvt/lvtpb"`
	edited := strings.Replace(string(code), lvtpbImport, lvtpbImport+"\n\t\"github.com/livetemplate/lvt/lvtpb/backup\"", 1)
	edited = strings.Replace(edited, "\tif err := app.Start()", "\t"+line+"\n\tif err := app.Start()", 1)
	if err := os.WriteFile(main, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	// Until the release that has it, the module is the one of this checkout.
	dir, _ := filepath.Abs("../backup")
	bin := filepath.Join(t.TempDir(), "todos")
	for _, args := range [][]string{
		{"mod", "edit", "-replace", "github.com/livetemplate/lvt/lvtpb/backup=" + dir, "-require", "github.com/livetemplate/lvt/lvtpb/backup@v0.0.0"},
		{"mod", "tidy"},
		{"build", "-o", bin, "."},
	} {
		if out, err := goCmd(t, app, args...).CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}

	storage := fakes3.New(t)
	first := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = first
		cmd.Env = append(os.Environ(), "BACKUP_S3_BUCKET="+storage.Config.Bucket, "BACKUP_S3_REGION="+storage.Config.Region, "BACKUP_S3_ENDPOINT="+storage.Config.Endpoint,
			"BACKUP_S3_ACCESS_KEY="+storage.Config.AccessKey, "BACKUP_S3_SECRET="+storage.Config.Secret, "BACKUP_S3_PATH_STYLE=true")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	data := filepath.Join(first, "pb_data")
	run("superuser", "upsert", admin, adminPw, "--dir="+data)
	port, _ := e2etest.GetFreePort()
	serve := exec.Command(bin, "serve", fmt.Sprintf("--http=0.0.0.0:%d", port), "--dir="+data)
	s := runApp(t, serve, port)
	token, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	s.api(t, http.MethodPatch, "/api/settings", token, map[string]any{"backups": map[string]any{"s3": storage.Config}})
	s.api(t, http.MethodPost, "/api/collections", token, map[string]any{
		"name": "tasks", "type": "base", "listRule": "", "viewRule": "",
		"fields": []map[string]any{{"name": "title", "type": "text"}},
	})
	for end := time.Now().Add(20 * time.Second); len(storage.Keys()) < 2; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no copy after 20 s: %v", storage.Keys())
		}
	}
	s.api(t, http.MethodPost, "/api/collections/tasks/records", token, map[string]any{"title": "the last task"})
	// A deploy or a restart: the last task came just before it.
	if err := serve.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	ended := time.AfterFunc(30*time.Second, func() { _ = serve.Process.Kill() })
	_ = serve.Wait()
	if !ended.Stop() {
		t.Fatal("the app does not end")
	}

	if out := run("backup", "list"); !strings.Contains(out, ", from 20") {
		t.Errorf("backup list: %s", out)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if out := run("backup", "restore", restored); !strings.Contains(out, "serve --dir="+restored) {
		t.Errorf("backup restore: %s", out)
	}
	port, _ = e2etest.GetFreePort()
	s = runApp(t, exec.Command(bin, "serve", fmt.Sprintf("--http=0.0.0.0:%d", port), "--dir="+restored), port)
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/tasks")),
		waitReady(),
		e2etest.WaitForText(`table`, "the last task", 10*time.Second),
	); err != nil {
		t.Fatal(err)
	}
}
