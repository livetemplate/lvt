//go:build browser

package e2e

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

// TestToastShowsOnce counts each toast that the browser adds. The server sends
// the text of the last toast in each render, and the browser must show it one
// time only.
func TestToastShowsOnce(t *testing.T) {
	appDir, port := startItemsApp(t, "toastonce", nil)
	tab := newRecordedTab(t, appDir)
	toasts := func(what string, want int) {
		t.Helper()
		var got []string
		tab.run(t, what, chromedp.Evaluate(`window.toasts`, &got))
		if len(got) != want {
			t.Errorf("%s: the browser showed %d toasts, want %d: %q%s", what, len(got), want, got, tab.dump())
		}
	}
	add := func(want string) {
		t.Helper()
		tab.run(t, "add an item",
			chromedp.Click(`[command="show-modal"][commandfor="add-modal"]`, chromedp.ByQuery),
			chromedp.WaitVisible(`form[name="add"]`, chromedp.ByQuery),
			chromedp.SetValue(`form[name="add"] input[name="name"]`, "Same", chromedp.ByQuery),
			chromedp.Click(`form[name="add"] button[type="submit"]`, chromedp.ByQuery),
			waitFor(`document.querySelectorAll('table tbody tr').length === `+want, 5*time.Second),
			waitFor(`window.toasts.length >= `+want, 5*time.Second),
		)
	}
	otherUpdate := func() {
		t.Helper()
		tab.run(t, "open and close the edit form",
			chromedp.Click(`button[name="edit"]`, chromedp.ByQuery),
			chromedp.WaitVisible(`#edit-modal`, chromedp.ByQuery),
			chromedp.Click(`#edit-modal form button[type="button"]`, chromedp.ByQuery),
			chromedp.WaitNotPresent(`#edit-modal`, chromedp.ByQuery),
		)
	}

	tab.run(t, "open the page",
		chromedp.Navigate(getTestURL(port)+"/items"),
		waitForWebSocketReady(5*time.Second),
		chromedp.Evaluate(`window.toasts = [];
			new MutationObserver(records => records.forEach(r => r.addedNodes.forEach(n => {
				if (n.matches && n.matches('[data-lvt-toast-item]')) window.toasts.push(n.innerText);
			}))).observe(document.body, {childList: true, subtree: true}); true`, nil),
	)
	add("1")
	toasts("after the first item", 1)
	otherUpdate()
	otherUpdate()
	toasts("after two other updates", 1)
	add("2") // the same text again
	toasts("after an item with the same name", 2)
	otherUpdate()
	toasts("after one more update", 2)

	var inPage int
	tab.run(t, "reload",
		chromedp.Reload(),
		waitForWebSocketReady(5*time.Second),
		chromedp.Evaluate(`document.querySelectorAll('[data-pending], [data-lvt-toast-item]').length`, &inPage),
	)
	require.Zero(t, inPage, "a reload should show no old toast%s", tab.dump())
}
