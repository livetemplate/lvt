//go:build browser

package e2e

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

// TestCancelEdit cancels the edit of a record in a generated app. On the edit page,
// "Cancel" opens the page of the record. In the edit window, it closes the window.
func TestCancelEdit(t *testing.T) {
	const cancel = `//form[@name="update"]//*[normalize-space()="Cancel"]`
	row := []struct {
		SQL  string
		Args []interface{}
	}{{SQL: "INSERT INTO items (id, name, created_at) VALUES ('a', 'Ann', datetime('now'))"}}

	open := func(t *testing.T, name, path string, genArgs ...string) *browserDiag {
		t.Helper()
		appDir, port := startItemsApp(t, name, row, genArgs...)
		tab := newRecordedTab(t, appDir)
		tab.run(t, "open "+path, chromedp.Navigate(getTestURL(port)+path), waitForWebSocketReady(5*time.Second))
		requireTestClient(t, tab)
		return tab
	}
	typeAndCancel := func(t *testing.T, tab *browserDiag) {
		t.Helper()
		tab.run(t, "type a name and cancel",
			chromedp.WaitVisible(`form[name="update"]`, chromedp.ByQuery),
			chromedp.SetValue(`form[name="update"] input[name="name"]`, "Bob", chromedp.ByQuery),
			chromedp.Click(cancel, chromedp.BySearch))
	}

	t.Run("page", func(t *testing.T) {
		tab := open(t, "cancelpage", "/items/a", "--edit-mode", "page")
		for _, how := range []string{"a click on Edit", "the address of the edit page"} {
			if how == "a click on Edit" {
				tab.run(t, how, chromedp.Click(`a[href="/items/a/edit"]`, chromedp.ByQuery))
			} else {
				tab.run(t, how, chromedp.Evaluate(`void location.assign("/items/a/edit")`, nil),
					waitFor(`location.pathname === "/items/a/edit"`, 5*time.Second), waitForWebSocketReady(5*time.Second))
			}
			typeAndCancel(t, tab)
			var page string
			tab.run(t, "wait for the page of the record",
				waitFor(`location.pathname === "/items/a" && !document.querySelector('form[name="update"]')`, 5*time.Second),
				chromedp.Text("body", &page, chromedp.ByQuery))
			require.Contains(t, page, "Ann", "after %s%s", how, tab.dump())
			require.NotContains(t, page, "Bob", "after %s", how)
			require.False(t, tab.sentAction("cancel_edit"), "after %s%s", how, tab.dump())
		}
	})

	t.Run("modal", func(t *testing.T) {
		tab := open(t, "cancelmodal", "/items")
		tab.run(t, "edit", chromedp.Click(`button[name="edit"]`, chromedp.ByQuery))
		typeAndCancel(t, tab)
		var rows, path string
		tab.run(t, "wait until the window is closed",
			chromedp.WaitNotPresent(`#edit-modal`, chromedp.ByQuery),
			chromedp.Text("table tbody", &rows, chromedp.ByQuery),
			chromedp.Location(&path))
		require.Contains(t, rows, "Ann")
		require.Contains(t, path, "/items")
		require.True(t, tab.sentAction("cancel_edit"), "%s", tab.dump())
	})
}
