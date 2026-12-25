//go:build http

package e2e

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestGeneratedQueueRuns builds and starts an app after "lvt gen queue". The
// queue has a SQLite database only, so there is one test for each kit that has
// a queue.
func TestGeneratedQueueRuns(t *testing.T) {
	const started = "Background job worker started"
	resource := []string{"gen", "resource", "blog_entries", "name:string"} // sqlc needs one query

	t.Run("a job in the multi kit", func(t *testing.T) {
		appDir := createTestApp(t, t.TempDir(), "queueapp", nil)
		for _, args := range [][]string{resource, {"gen", "queue"}, {"gen", "job", "send_email"}, {"migration", "up"}} {
			require.NoError(t, runLvtCommand(t, appDir, args...))
		}
		replaceInFile(t, filepath.Join(appDir, "cmd/queueapp/main.go"), "\tjobs.SetClient(riverClient)\n", `	jobs.SetClient(riverClient)
	if _, err := jobs.Client().Insert(appCtx, jobs.SendEmailArgs{}, nil); err != nil {
		slog.Error("Failed to insert the job", "error", err)
	}
`)
		server := startApp(t, appDir)
		require.Contains(t, server.Logs.String(), started)
		require.Eventually(t, func() bool {
			return strings.Contains(server.Logs.String(), "Processing send_email job")
		}, 15*time.Second, 100*time.Millisecond, "the job did not run")

		out, err := goTest(t, appDir, "./app/blog_entries")
		require.NoError(t, err, "the test of a resource, in an app with a queue:\n%s", out)
	})

	t.Run("no job yet in the single kit", func(t *testing.T) {
		appDir := createTestApp(t, t.TempDir(), "queueapp", &AppOptions{Kit: "single"})
		for _, args := range [][]string{resource, {"gen", "queue"}, {"migration", "up"}} {
			require.NoError(t, runLvtCommand(t, appDir, args...))
		}
		require.Contains(t, startApp(t, appDir).Logs.String(), started)
	})
}
