//go:build browser

package e2e

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"

	e2etest "github.com/livetemplate/lvt/testing"
)

// TestDeleteAnswerNo: a generated app asks before it deletes a row. The answer No
// keeps the row at each place with a Delete button, and Yes deletes it.
func TestDeleteAnswerNo(t *testing.T) {
	type place struct{ name, table, id, path, edit, delete string }
	dialog := place{"edit dialog", "items", "a", "/items", `tr[data-key="a"] button[name="edit"]`, `form[name="update"] button[lvt-on\:click="delete"]`}
	for kit, places := range map[string][]place{
		"multi":  {dialog, {"detail page", "posts", "a", "/posts/a", "", `button[name="delete"]`}},
		"single": {dialog, {"table", "items", "b", "/items", "", `tr[data-key="b"] button[name="delete"]`}},
	} {
		t.Run(kit, func(t *testing.T) {
			appDir := createTestApp(t, t.TempDir(), "noapp", &AppOptions{Kit: kit})
			require.NoError(t, os.WriteFile(filepath.Join(appDir, ".lvtrc"), fmt.Appendf(nil, "kit=%q\ndev_mode=true\n", kit), 0o644))
			require.NoError(t, runLvtCommand(t, appDir, "gen", "resource", "items", "name:string"))
			require.NoError(t, runLvtCommand(t, appDir, "gen", "resource", "posts", "name:string", "--edit-mode", "page"))
			require.NoError(t, runLvtCommand(t, appDir, "migration", "up"))
			db, err := sql.Open("sqlite3", filepath.Join(appDir, "app.db"))
			require.NoError(t, err)
			t.Cleanup(func() { db.Close() })
			for _, table := range []string{"items", "posts"} {
				_, err := db.Exec("INSERT INTO " + table + " (id, name, created_at) VALUES ('a', 'a', datetime('now')), ('b', 'b', datetime('now'))")
				require.NoError(t, err)
			}
			port := allocateTestPort()
			_ = buildAndRunNative(t, appDir, port)

			for _, p := range places {
				t.Run(p.name, func(t *testing.T) {
					rows := func() (n int) {
						require.NoError(t, db.QueryRow("SELECT count(*) FROM "+p.table+" WHERE id = ?", p.id).Scan(&n))
						return n
					}
					tab := newRecordedTab(t, appDir)
					tab.run(t, "open the page", chromedp.Navigate(getTestURL(port)+p.path), waitForWebSocketReady(5*time.Second))
					requireTestClient(t, tab)
					if p.edit != "" {
						tab.run(t, "edit", chromedp.Click(p.edit, chromedp.ByQuery))
					}
					clickDelete := func(yes bool) {
						t.Helper()
						asked := 0
						tab.run(t, fmt.Sprintf("delete, answer %t", yes),
							chromedp.Evaluate(fmt.Sprintf(`sessionStorage.asked = 0; window.confirm = () => { sessionStorage.asked++; return %t; }`, yes), nil),
							chromedp.Click(p.delete, chromedp.ByQuery),
							chromedp.Sleep(shortDelay),
							chromedp.Evaluate(`Number(sessionStorage.asked)`, &asked))
						require.Equal(t, 1, asked, "questions%s", tab.dump())
					}

					clickDelete(false)
					require.False(t, tab.sentAction("delete"), "No sent the action%s", tab.dump())
					require.Equal(t, 1, rows(), "No deleted the row%s", tab.dump())
					clickDelete(true)
					require.Eventually(t, func() bool { return rows() == 0 }, 5*time.Second, 50*time.Millisecond, "Yes did not delete the row%s", tab.dump())
				})
			}
		})
	}
}

// requireTestClient checks that the page of a generated app loaded the client
// under test, and not one from the CDN.
func requireTestClient(t *testing.T, tab *browserDiag) {
	t.Helper()
	var client string
	tab.run(t, "read the client of the page", chromedp.Evaluate(
		`fetch(document.querySelector('script[src*="livetemplate-client"]').src).then(r => r.text())`, &client,
		func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }))
	require.True(t, client == string(e2etest.GetClientLibraryJS()), "the page did not load the client under test%s", tab.dump())
}
