//go:build http

package e2e

import (
	"bufio"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// probe adds routes to a generated app. They run behind all its middleware.
const probe = `package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

func init() {
	next := make(chan struct{})
	http.HandleFunc("/probe/next", func(http.ResponseWriter, *http.Request) { close(next) })
	http.HandleFunc("/probe/pieces", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "one")
		if err := http.NewResponseController(w).Flush(); err != nil {
			fmt.Fprintln(w, err)
		}
		<-next
		fmt.Fprintln(w, "two")
	})
	http.HandleFunc("/probe/early", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		fmt.Fprintln(w, "done")
	})
	http.HandleFunc("/probe/read", func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := io.ReadAll(r.Body); !errors.Is(err, os.ErrDeadlineExceeded) {
			http.Error(w, fmt.Sprint("the body ended with: ", err), http.StatusInternalServerError)
		}
	})
}
`

// TestGeneratedAppUnwrap reaches the connection of a request through all middleware of
// a generated app: for a read limit, an answer in pieces and a WebSocket.
func TestGeneratedAppUnwrap(t *testing.T) {
	for kit, mainDir := range map[string]string{"multi": "cmd/unwrapapp", "single": "cmd/unwrapapp", "simple": "."} {
		t.Run(kit, func(t *testing.T) {
			appDir := createTestApp(t, t.TempDir(), "unwrapapp", &AppOptions{Kit: kit})
			if kit != "simple" { // sqlc needs a query
				require.NoError(t, runLvtCommand(t, appDir, "gen", "resource", "items", "name:string"))
			}
			require.NoError(t, os.WriteFile(filepath.Join(appDir, mainDir, "probe.go"), []byte(probe), 0o644))
			server := startApp(t, appDir)
			client := &http.Client{Timeout: 5 * time.Second}

			t.Run("a read limit ends a body that stops", func(t *testing.T) {
				body, writer := io.Pipe()
				time.AfterFunc(2*time.Second, func() { writer.Close() }) // without the limit, the body ends here
				resp, err := client.Post(server.URL+"/probe/read", "text/plain", body)
				require.NoError(t, err)
				defer resp.Body.Close()
				text, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, resp.StatusCode, "%s", text)
			})

			t.Run("the first piece arrives before the second one", func(t *testing.T) {
				resp, err := client.Get(server.URL + "/probe/pieces")
				require.NoError(t, err)
				defer resp.Body.Close()
				lines := bufio.NewReader(resp.Body)
				line, err := lines.ReadString('\n')
				require.NoError(t, err)
				require.Equal(t, "one\n", line)
				next, err := client.Get(server.URL + "/probe/next")
				require.NoError(t, err)
				next.Body.Close()
				rest, err := io.ReadAll(lines)
				require.NoError(t, err)
				require.Equal(t, "two\n", string(rest))
			})

			t.Run("the status 103 is not the status of the answer", func(t *testing.T) {
				resp, err := client.Get(server.URL + "/probe/early")
				require.NoError(t, err)
				resp.Body.Close()
				require.Equal(t, http.StatusOK, resp.StatusCode)
				if kit == "simple" { // it does not log requests
					return
				}
				require.Eventually(t, func() bool {
					return regexp.MustCompile(`/probe/early.*status\W+200`).MatchString(server.Logs.String())
				}, 2*time.Second, 10*time.Millisecond)
			})

			t.Run("the page connects", func(t *testing.T) {
				conn, resp, err := websocket.DefaultDialer.Dial(strings.Replace(server.URL, "http", "ws", 1)+"/", nil)
				require.NoError(t, err, "%v", resp)
				defer conn.Close()
				require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
				_, _, err = conn.ReadMessage()
				require.NoError(t, err)
			})
		})
	}
}
