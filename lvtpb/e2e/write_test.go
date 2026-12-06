package e2e_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// addTaskInPage fills the add form of the tasks page and submits it.
func addTaskInPage(title, code, owner string) chromedp.Tasks {
	return chromedp.Tasks{
		chromedp.Evaluate(fmt.Sprintf(`(() => {
			const f = document.querySelector("#add").elements;
			f.namedItem("title").value = %q; f.namedItem("code").value = %q; f.namedItem("owner").value = %q;
		})()`, title, code, owner), nil),
		chromedp.Click(`#add button[name="create"]`, chromedp.ByQuery),
	}
}

// row is the selector of the task row whose label holds title.
func row(title string) string {
	return fmt.Sprintf(`//li[.//label[contains(., %q)]]`, title)
}

func (s *server) tasksOf(t *testing.T, filter string) []map[string]any {
	t.Helper()
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	res := s.api(t, http.MethodGet, "/api/collections/tasks/records?filter="+url.QueryEscape(filter), adminTok, nil)
	var out []map[string]any
	for _, item := range res["items"].([]any) {
		out = append(out, item.(map[string]any))
	}
	return out
}

// TestRules_WriteRulesEnforced: the page's forms go through the create,
// update and delete rules, and the page says why a write was refused (S7).
func TestRules_WriteRulesEnforced(t *testing.T) {
	s := startServer(t)
	_, bobID := s.signInAPI(t, "users", bob, bobPw)
	b := newBrowser(t, startChrome(t))
	openTasks(t, b, s, alice, alicePw)

	if err := chromedp.Run(b.ctx, addTaskInPage("mine", "", ""),
		e2etest.WaitForText(`#tasks`, "mine", 10*time.Second),
	); err != nil {
		t.Fatal(err)
	}

	// The create rule: alice cannot add a task for bob.
	if err := chromedp.Run(b.ctx, addTaskInPage("for-bob", "", bobID),
		e2etest.WaitForText(`body`, "You cannot add this record.", 10*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	if got := s.tasksOf(t, "title='for-bob'"); len(got) != 0 {
		t.Fatalf("the create rule let alice add a task for bob: %v", got)
	}

	// The update and delete rules: lock "mine", then try both.
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	locked := "owner = @request.auth.id && title != 'mine'"
	s.api(t, http.MethodPatch, "/api/collections/tasks", adminTok, map[string]any{"updateRule": locked, "deleteRule": locked})
	for i, button := range []string{"update", "delete"} {
		// A successful add in between clears the last error, so each
		// refusal must render its own message.
		spacer := fmt.Sprint("spacer-", i)
		if err := chromedp.Run(b.ctx, addTaskInPage(spacer, "", ""),
			e2etest.WaitForText(`#tasks`, spacer, 10*time.Second),
			waitNoText(`body`, "You cannot", 10*time.Second),
			chromedp.Click(row("mine")+`//button[@name="`+button+`"]`),
			e2etest.WaitForText(`body`, "You cannot change this record", 10*time.Second),
		); err != nil {
			t.Fatalf("%s: %v", button, err)
		}
	}
	if got := s.tasksOf(t, "title='mine'"); len(got) != 1 {
		t.Fatalf("the locked task was changed or deleted: %v", got)
	}
}

// TestActions_ValidationErrors: a required-field error and a unique-index
// error each show beside their field.
func TestActions_ValidationErrors(t *testing.T) {
	s := startServer(t)
	b := newBrowser(t, startChrome(t))
	openTasks(t, b, s, alice, alicePw)

	var invalid string
	if err := chromedp.Run(b.ctx, addTaskInPage("", "", ""),
		e2etest.WaitForText(`#add`, "Cannot be blank.", 10*time.Second),
		chromedp.AttributeValue(`#add input[name="title"]`, "aria-invalid", &invalid, nil, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if invalid != "true" {
		t.Errorf("title aria-invalid = %q, want true", invalid)
	}

	if err := chromedp.Run(b.ctx, addTaskInPage("one", "x1", ""),
		e2etest.WaitForText(`#tasks`, "one", 10*time.Second),
		addTaskInPage("two", "x1", ""),
		e2etest.WaitForText(`#add`, "unique", 10*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	var html string
	if err := chromedp.Run(b.ctx, chromedp.OuterHTML(`#add`, &html, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, `name="code" placeholder="Code" aria-invalid="true"`) {
		t.Errorf("the unique error is not on the code field:\n%s", html)
	}
}

// TestController_ClearDone: a Go action deletes only the signed-in user's
// done tasks, under the delete rule. Ticking and unticking a box saves true
// and false. A save from outside the page, as a cron job makes, reaches the
// open page.
func TestController_ClearDone(t *testing.T) {
	s := startServer(t, "PB_TEST_ROUTES=true")
	aliceTok, aliceID := s.signInAPI(t, "users", alice, alicePw)
	bobTok, bobID := s.signInAPI(t, "users", bob, bobPw)
	s.addTask(t, aliceTok, aliceID, "a-open")
	s.addTask(t, aliceTok, aliceID, "a-done")
	bobDone := s.addTask(t, bobTok, bobID, "b-done")
	s.api(t, http.MethodPatch, "/api/collections/tasks/records/"+bobDone, bobTok, map[string]any{"done": true})

	b := newBrowser(t, startChrome(t))
	openTasks(t, b, s, alice, alicePw)
	box := row("a-done") + `//input[@type="checkbox"]`
	doneIs := func(title string, want bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if got := s.tasksOf(t, fmt.Sprintf("title=%q", title)); len(got) == 1 && got[0]["done"] == want {
				return
			}
		}
		t.Fatalf("%s: done is not %v", title, want)
	}
	if err := chromedp.Run(b.ctx, chromedp.Click(box)); err != nil {
		t.Fatal(err)
	}
	doneIs("a-done", true)
	if err := chromedp.Run(b.ctx, chromedp.Click(box)); err != nil {
		t.Fatal(err)
	}
	doneIs("a-done", false)
	if err := chromedp.Run(b.ctx, chromedp.Click(box)); err != nil {
		t.Fatal(err)
	}
	doneIs("a-done", true)

	if err := chromedp.Run(b.ctx,
		chromedp.Click(`button[name="clear-done"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "Cleared 1 tasks", 10*time.Second),
		waitNoText(`#tasks`, "a-done", 10*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	if got := s.tasksOf(t, "title='b-done'"); len(got) != 1 {
		t.Fatalf("ClearDone deleted bob's done task: %v", got)
	}
	if got := s.tasksOf(t, "title='a-open'"); len(got) != 1 {
		t.Fatalf("ClearDone deleted alice's open task: %v", got)
	}

	// A save with app.Save, outside any page, ticks the box live.
	id := s.tasksOf(t, "title='a-open'")[0]["id"].(string)
	resp, err := http.Post(s.url("/test/mark-done/"+id), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if err := chromedp.Run(b.ctx, e2etest.WaitFor(fmt.Sprintf(`(() => {
		const li = document.querySelector('li[data-key=%q]');
		return li && li.querySelector('input[type=checkbox]').checked;
	})()`, id), 10*time.Second)); err != nil {
		t.Fatal(err)
	}
}

// TestActions_ValidationErrorsWithJSOff: with JavaScript off, a form post
// with an empty field re-renders the page with the error beside the field.
// The button arrives as "create=" beside the empty title, so this needs core
// v0.29.2 to tell which field is the button.
func TestActions_ValidationErrorsWithJSOff(t *testing.T) {
	s := startServer(t)
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		emulation.SetScriptExecutionDisabled(true),
		fillSignIn(s, alice, alicePw),
		chromedp.WaitVisible(`[data-testid="auth-email"]`, chromedp.ByQuery),
		chromedp.Navigate(chromeURL(s, "/tasks")),
		chromedp.WaitVisible(`#add`, chromedp.ByQuery),
		chromedp.Click(`#add button[name="create"]`, chromedp.ByQuery),
		e2etest.WaitForText(`#add`, "Cannot be blank.", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if got := s.tasksOf(t, "title = ''"); len(got) != 0 {
		t.Errorf("a task with no title was saved: %v", got)
	}
}
