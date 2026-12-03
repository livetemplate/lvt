//go:build browser

package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// TestTestingHelpers_GeneratedResource runs CRUDTester and ModalTester against
// the markup `lvt gen resource` renders, in a real browser. It fails when the
// helpers' selectors and the generator's templates drift apart (lvt#362).
func TestTestingHelpers_GeneratedResource(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	appDir := filepath.Join(tmpDir, "testapp")

	if err := runLvtCommand(t, tmpDir, "new", "testapp"); err != nil {
		t.Fatalf("Failed to create app: %v", err)
	}
	enableDevMode(t, appDir)
	if err := runLvtCommand(t, appDir, "gen", "resource", "products", "name", "price:float"); err != nil {
		t.Fatalf("Failed to generate resource: %v", err)
	}
	if err := runLvtCommand(t, appDir, "migration", "up"); err != nil {
		t.Fatalf("Failed to run migration: %v", err)
	}

	port := allocateTestPort()
	_ = buildAndRunNative(t, appDir, port)

	ctx, _, cleanup := GetPooledChrome(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(ctx, getBrowserTimeout()*3)
	defer cancel()

	console := e2etest.NewConsoleLogger()
	console.Start(ctx)
	ws := e2etest.RecordWSFrames(ctx)

	test := &e2etest.E2ETest{T: t, Context: ctx, Console: console, WebSocket: ws}
	crud := e2etest.NewCRUDTester(test, "/products")

	// On failure, dump everything needed to debug: rendered HTML, browser
	// console, WebSocket frames and the server log. A defer, not t.Cleanup:
	// it has to run before the browser context above is cancelled.
	defer func() {
		if !t.Failed() {
			return
		}
		var html string
		if err := chromedp.Run(ctx, chromedp.OuterHTML("html", &html, chromedp.ByQuery)); err == nil {
			t.Logf("Rendered HTML:\n%s", html)
		}
		for _, l := range console.GetLogs() {
			t.Logf("[console.%s] %s", l.Type, l.Message)
		}
		for _, m := range ws.GetMessages() {
			t.Logf("[ws %s] %s", m.Direction, m.Data)
		}
		if serverLog, err := os.ReadFile(filepath.Join(appDir, "server.log")); err == nil {
			t.Logf("Server log:\n%s", serverLog)
		}
	}()

	err := chromedp.Run(ctx,
		chromedp.Navigate(fmt.Sprintf("%s/products", e2etest.GetChromeTestURL(port))),
		waitForWebSocketReady(30*time.Second),
	)
	if err != nil {
		t.Fatalf("Failed to load products page: %v", err)
	}

	// Seed two records through the generated add modal.
	addModal := e2etest.NewModalTester(test).
		WithModalSelector("#add-modal").
		WithOpenSelector(`[command="show-modal"][commandfor="add-modal"]`)
	// Widget's price is typed as "9.50". The client sends that as a JSON
	// string, because the number 9.5 would not print back as typed, and Bind
	// rejected a string in a float field before livetemplate v0.28.0
	// ("readNumberAsString: invalid number"). 29.99 prints back as typed, so
	// it goes as a JSON number and covers the other wire form.
	prices := map[string]float64{"Widget": 9.5, "Gadget": 29.99}
	for i, name := range []string{"Widget", "Gadget"} {
		// The success toast of the previous add sits over the Add button
		// until it dismisses itself.
		if err := chromedp.Run(ctx, waitFor(`document.querySelector('[data-lvt-toast-item]') === null`, 15*time.Second)); err != nil {
			t.Fatalf("Toast did not dismiss: %v", err)
		}
		if err := addModal.Open(); err != nil {
			t.Fatalf("Open add modal: %v", err)
		}
		if err := addModal.WaitForOpen(5 * time.Second); err != nil {
			t.Fatalf("Add modal did not open: %v", err)
		}
		if err := crud.Create(e2etest.TextField("name", name), e2etest.FloatField("price", prices[name])); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
		rows := fmt.Sprintf(`document.querySelectorAll('button[name="edit"][data-id]').length === %d`, i+1)
		if err := chromedp.Run(ctx, waitFor(rows, 10*time.Second)); err != nil {
			t.Fatalf("Record %s did not appear: %v", name, err)
		}
		if err := addModal.WaitForClose(5 * time.Second); err != nil {
			t.Fatalf("Add modal did not close after creating %s: %v", name, err)
		}
	}

	widgetID := recordIDByText(t, ctx, "Widget")
	gadgetID := recordIDByText(t, ctx, "Gadget")

	t.Run("add form stores a float typed as 9.50", func(t *testing.T) {
		editModal := e2etest.NewModalTester(test).WithModalSelector("#edit-modal")
		for name, id := range map[string]string{"Widget": widgetID, "Gadget": gadgetID} {
			want := strconv.FormatFloat(prices[name], 'f', -1, 64)
			if got := storedPrice(t, ctx, editModal, id); got != want {
				t.Errorf("%s: edit form shows price %q, want %q", name, got, want)
			}
		}
	})

	t.Run("ModalTester OpenByAction and CloseByAction", func(t *testing.T) {
		editModal := e2etest.NewModalTester(test).WithModalSelector("#edit-modal")

		if err := editModal.OpenByAction("edit"); err != nil {
			t.Fatalf("OpenByAction: %v", err)
		}
		if err := editModal.WaitForOpen(10 * time.Second); err != nil {
			t.Fatalf("Edit modal did not open: %v", err)
		}
		if err := editModal.CloseByAction("cancel_edit"); err != nil {
			t.Fatalf("CloseByAction: %v", err)
		}
		if err := editModal.WaitForClose(10 * time.Second); err != nil {
			t.Fatalf("Edit modal did not close: %v", err)
		}
	})

	t.Run("CRUDTester Edit", func(t *testing.T) {
		if err := crud.Edit(widgetID, e2etest.TextField("name", "Sprocket")); err != nil {
			t.Fatalf("Edit: %v", err)
		}
		if got := recordText(t, ctx, widgetID); got != "Sprocket" {
			t.Errorf("edited record shows %q, want %q", got, "Sprocket")
		}
		if err := crud.VerifyNotExists("Widget"); err != nil {
			t.Error(err)
		}
		if err := crud.VerifyExists("Gadget"); err != nil {
			t.Errorf("Edit touched another record: %v", err)
		}
	})

	t.Run("CRUDTester Delete", func(t *testing.T) {
		if err := crud.Delete(gadgetID); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if err := crud.VerifyNotExists("Gadget"); err != nil {
			t.Error(err)
		}
		if err := crud.VerifyExists("Sprocket"); err != nil {
			t.Errorf("Delete removed another record: %v", err)
		}
	})

	for _, l := range console.GetErrors() {
		t.Errorf("browser console error: %s", l.Message)
	}
}

// storedPrice opens the edit form for recordID, reads the price it was saved
// with, and closes the form again.
func storedPrice(t *testing.T, ctx context.Context, editModal *e2etest.ModalTester, recordID string) string {
	t.Helper()
	const priceInput = `#edit-modal input[name="price"]`
	var price string
	err := chromedp.Run(ctx,
		chromedp.Click(fmt.Sprintf(`button[name="edit"][data-id=%q]`, recordID), chromedp.ByQuery),
		waitFor(fmt.Sprintf(`(() => { const el = document.querySelector(%q); return el !== null && el.value !== ''; })()`, priceInput), 10*time.Second),
	)
	if err != nil {
		t.Fatalf("Failed to open the edit form of record %s: %v", recordID, err)
	}
	if err := editModal.WaitForOpen(10 * time.Second); err != nil {
		t.Fatalf("Edit form of record %s did not open: %v", recordID, err)
	}
	if err := chromedp.Run(ctx, chromedp.Value(priceInput, &price, chromedp.ByQuery)); err != nil {
		t.Fatalf("Failed to read the price of record %s: %v", recordID, err)
	}
	if err := editModal.CloseByAction("cancel_edit"); err != nil {
		t.Fatalf("Close edit form of record %s: %v", recordID, err)
	}
	if err := editModal.WaitForClose(10 * time.Second); err != nil {
		t.Fatalf("Edit form of record %s did not close: %v", recordID, err)
	}
	return price
}

// recordText returns the text of the first cell in the table row for recordID.
func recordText(t *testing.T, ctx context.Context, recordID string) string {
	t.Helper()
	var text string
	js := fmt.Sprintf(`(() => {
		const row = document.querySelector('tr[data-key=%q]');
		return row ? row.querySelector('td').innerText.trim() : '';
	})()`, recordID)
	if err := chromedp.Run(ctx, chromedp.Evaluate(js, &text)); err != nil {
		t.Fatalf("Failed to read record %s: %v", recordID, err)
	}
	return text
}

// recordIDByText returns the id of the table row whose first cell shows text.
func recordIDByText(t *testing.T, ctx context.Context, text string) string {
	t.Helper()
	var id string
	js := fmt.Sprintf(`(() => {
		for (const row of document.querySelectorAll('tr[data-key]')) {
			if (row.querySelector('td').innerText.trim() === %q) return row.getAttribute('data-key');
		}
		return '';
	})()`, text)
	if err := chromedp.Run(ctx, chromedp.Evaluate(js, &id)); err != nil {
		t.Fatalf("Failed to find record %q: %v", text, err)
	}
	if id == "" {
		t.Fatalf("No record shows %q", text)
	}
	return id
}
