//go:build browser

package e2e

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/stretchr/testify/require"
)

// TestRecordKey types for one record in a generated app and then opens a different one
// that has the same value in this field. The text must not go into the form of the
// second record, because the next save would store it there.
func TestRecordKey(t *testing.T) {
	type rows = []struct {
		SQL  string
		Args []interface{}
	}
	stored := func(t *testing.T, appDir, query string) (v string) {
		t.Helper()
		db, err := sql.Open("sqlite3", filepath.Join(appDir, "app.db"))
		require.NoError(t, err)
		defer db.Close()
		require.NoError(t, db.QueryRow(query).Scan(&v))
		return v
	}
	open := func(t *testing.T, appDir string, port int, path string) *browserDiag {
		t.Helper()
		tab := newRecordedTab(t, appDir)
		tab.run(t, "open "+path, chromedp.Navigate(getTestURL(port)+path), waitForWebSocketReady(5*time.Second))
		requireTestClient(t, tab)
		return tab
	}

	t.Run("edit window", func(t *testing.T) {
		appDir, port := startItemsApp(t, "keyedit", rows{{SQL: "INSERT INTO items (id, name, city, created_at) VALUES ('a', 'Ann', 'Berlin', datetime('now')), ('b', 'Bob', 'Berlin', datetime('now'))"}}, "city:string")
		const (
			form  = `form[name="update"]`
			city  = form + ` input[name="city"]`
			ofBob = `tr[data-key="b"] button[name="edit"]`
		)
		for _, how := range []struct {
			name string
			open chromedp.Tasks
		}{
			// The window covers the table, but not for the keyboard.
			{"with the keyboard", chromedp.Tasks{chromedp.Focus(ofBob, chromedp.ByQuery), chromedp.KeyEvent(kb.Enter)}},
			{"after the X of the window", chromedp.Tasks{
				chromedp.Click(`#edit-modal button[aria-label="Close"]`, chromedp.ByQuery),
				chromedp.WaitNotPresent(`#edit-modal`, chromedp.ByQuery),
				chromedp.Click(ofBob, chromedp.ByQuery),
			}},
		} {
			t.Run(how.name, func(t *testing.T) {
				tab := open(t, appDir, port, "/items")
				tab.run(t, "type for Ann",
					chromedp.Click(`tr[data-key="a"] button[name="edit"]`, chromedp.ByQuery),
					chromedp.WaitVisible(city, chromedp.ByQuery),
					chromedp.SendKeys(city, "of Ann", chromedp.ByQuery))
				var shown string
				tab.run(t, "open Bob", how.open,
					waitFor(`document.querySelector('`+form+` input[name="id"]')?.value === "b"`, 5*time.Second),
					chromedp.WaitVisible(city, chromedp.ByQuery),
					chromedp.Value(city, &shown, chromedp.ByQuery),
					chromedp.Click(form+` button[type="submit"]`, chromedp.ByQuery),
					chromedp.WaitNotPresent(form, chromedp.ByQuery))
				require.Equal(t, "Berlin", shown, "the form of Bob%s", tab.dump())
				require.Equal(t, "Berlin", stored(t, appDir, "SELECT city FROM items WHERE id = 'b'"), "the record of Bob%s", tab.dump())
			})
		}
	})

	t.Run("form in the page of a parent", func(t *testing.T) {
		appDir := createTestApp(t, t.TempDir(), "keyparent", &AppOptions{Kit: "multi"})
		setupLocalClientLibrary(t, appDir)
		for _, args := range [][]string{
			{"gen", "resource", "posts", "title:string", "--edit-mode", "page"},
			{"gen", "resource", "comments", "post_id:references:posts", "text:string", "--parent", "posts"},
			{"migration", "up"},
		} {
			require.NoError(t, runLvtCommand(t, appDir, args...))
		}
		require.NoError(t, seedTestData(filepath.Join(appDir, "app.db"), rows{{SQL: "INSERT INTO posts (id, title, created_at) VALUES ('a', 'Alpha', datetime('now')), ('b', 'Beta', datetime('now'))"}}))
		_ = injectFrameworkForTest(t, appDir)
		port := allocateTestPort()
		_ = buildAndRunNative(t, appDir, port)

		const text = `form[name="comment_add"] input[name="text"]`
		tab := open(t, appDir, port, "/posts/a")
		var shown string
		tab.run(t, "type for Alpha, and show Beta in the same page",
			chromedp.SendKeys(text, "of Alpha", chromedp.ByQuery),
			// A button of the developer for the generated action View.
			chromedp.Evaluate(`{
				const button = Object.assign(document.createElement("button"), {name: "view"});
				button.dataset.id = "b";
				document.querySelector("#comments-section").after(button);
				button.click();
			}`, nil),
			waitFor(`document.body.textContent.includes("Beta")`, 5*time.Second),
			chromedp.Value(text, &shown, chromedp.ByQuery))

		require.Empty(t, shown, "the form of Beta%s", tab.dump())
	})
}
