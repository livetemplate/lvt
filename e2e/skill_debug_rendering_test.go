//go:build http

package e2e

import (
	"bytes"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

const debugRenderingSkill = "../commands/claude_resources/skills/debug-rendering/SKILL.md"

// skillApp is the app whose log the skill shows.
const skillApp = `package main

import (
	"log"
	"net"
	"net/http"

	"github.com/livetemplate/livetemplate"
)

type State struct{ Count int }

type Controller struct{}

func (*Controller) Increment(s State, _ *livetemplate.Context) (State, error) {
	s.Count++
	return s, nil
}

func main() {
	tmpl := livetemplate.Must(livetemplate.New("counter"))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on http://%s/", ln.Addr())
	log.Fatal(http.Serve(ln, tmpl.Handle(&Controller{}, livetemplate.AsState(&State{}))))
}
`

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestDebugRenderingSkill starts an app with the command of the skill, and
// finds the lines that the skill shows in its output. It has no browser, so the
// page is not compared: the tests of livetemplate do that.
func TestDebugRenderingSkill(t *testing.T) {
	content, err := os.ReadFile(debugRenderingSkill)
	require.NoError(t, err)
	skill := string(content)
	require.LessOrEqual(t, strings.Count(skill, "\n"), 200, "the skill is short, so an agent reads all of it")
	require.Contains(t, skill, "name: lvt-debug-rendering")
	require.Contains(t, skill, "category: maintenance")

	command := regexp.MustCompile("(?s)## 1\\. Start.*?```bash\n(.*?)\n```").FindStringSubmatch(skill)
	require.NotNil(t, command, "the skill has no command")
	require.Equal(t, "LVT_INSPECT=log go run .", command[1])
	shown := regexp.MustCompile("(?s)## 2\\. Read.*?```text\n(.*?)\n```").FindStringSubmatch(skill)
	require.NotNil(t, shown, "the skill shows no log")

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte(skillApp), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "counter.tmpl"), []byte(`<p>{{.Count}}</p><button name="increment">+</button>`), 0o644))
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	run("go", "mod", "init", "counter")
	require.NoError(t, useLocalCore(t, dir))
	run("go", "mod", "tidy")

	log := &logBuffer{}
	cmd := exec.Command("sh", "-c", "exec env "+command[1]) // as a person types it
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOWORK=off")
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // go run starts the app as a second process
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	waitForLog := func(re string) []string {
		t.Helper()
		var m []string
		require.Eventually(t, func() bool {
			m = regexp.MustCompile(re).FindStringSubmatch(log.String())
			return m != nil
		}, 60*time.Second, 20*time.Millisecond, "no %s in the log:\n%s", re, log)
		return m
	}
	addr := waitForLog(`listening on http://(\S+)/`)[1]
	require.Contains(t, log.String(), "LVT_INSPECT is on", "this version of livetemplate has no log")

	ws, resp, err := websocket.DefaultDialer.Dial("ws://"+addr+"/", http.Header{"Origin": {"http://" + addr}})
	require.NoError(t, err)
	_ = resp.Body.Close()
	_, _, err = ws.ReadMessage()
	require.NoError(t, err)
	require.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"action":"increment"}`)))
	_, _, err = ws.ReadMessage()
	require.NoError(t, err)
	_ = ws.Close()
	waitForLog(`update 2 of counter: increment(?s:.*)reply and number`)
	for _, line := range strings.Split(shown[1], "\n") {
		if strings.Contains(line, "The page is correct.") {
			line = "The page was not compared."
		}
		require.Contains(t, log.String(), line+"\n", "the skill shows a line that is not in the log")
	}
}
