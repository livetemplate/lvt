package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// chooseCover puts a generated file of size bytes in the add form's file
// input. Chrome runs in Docker and cannot read host paths, so the file is
// built in the page.
func chooseCover(name string, size int) chromedp.Action {
	return chromedp.Evaluate(fmt.Sprintf(`(() => {
		const dt = new DataTransfer();
		dt.items.add(new File([new Uint8Array(%d).fill(97)], %q, {type: 'text/plain'}));
		document.querySelector('#add input[name="cover"]').files = dt.files;
	})()`, size, name), nil)
}

// fetchStatus fetches path from the page, with the page's cookies, and
// returns "status length".
func fetchStatus(path string, out *string) chromedp.Action {
	return chromedp.Evaluate(fmt.Sprintf(`fetch(%q).then(async r => r.status + " " + (await r.text()).length)`, path), out,
		func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) })
}

// TestFiles_UploadIntoFileField: a file over the field's MaxSize is refused
// beside the field; a smaller one is saved into the field, and its /files
// link serves it to the owner but not to another user. The cover field is
// protected, so the link works only through lvtpb's file token.
func TestFiles_UploadIntoFileField(t *testing.T) {
	s := startServer(t)
	alloc := startChrome(t)
	ab, bb := newBrowser(t, alloc), newBrowser(t, alloc)
	openTasks(t, ab, s, alice, alicePw)

	if err := chromedp.Run(ab.ctx,
		chromedp.Evaluate(`document.querySelector('#add input[name="title"]').value = "too-big"`, nil),
		chooseCover("big.txt", 4096),
		chromedp.Click(`#add button[name="create"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`#cover-error`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if got := s.tasksOf(t, "title='too-big'"); len(got) != 0 {
		t.Fatalf("a file over MaxSize was saved: %v", got)
	}

	var href string
	if err := chromedp.Run(ab.ctx,
		chromedp.Evaluate(`document.querySelector('#add input[name="title"]').value = "small"`, nil),
		chooseCover("small.txt", 500),
		chromedp.Click(`#add button[name="create"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`a.cover`, chromedp.ByQuery),
		chromedp.AttributeValue(`a.cover`, "href", &href, nil, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(href, "/files/tasks/") {
		t.Fatalf("cover link = %q", href)
	}
	var got string
	if err := chromedp.Run(ab.ctx, fetchStatus(href, &got)); err != nil {
		t.Fatal(err)
	}
	if got != "200 500" {
		t.Errorf("alice fetching her file: %q, want 200 and 500 bytes", got)
	}
	// PocketBase's safety headers survive the hop through /files: an
	// uploaded file must not run script in the app's origin.
	var headers string
	if err := chromedp.Run(ab.ctx, chromedp.Evaluate(fmt.Sprintf(
		`fetch(%q).then(r => [r.headers.get("content-security-policy"), r.headers.get("content-disposition"), r.headers.get("cache-control")].join(" | "))`, href),
		&headers, func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) })); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(headers, "sandbox") || !strings.Contains(headers, "attachment") || !strings.Contains(headers, "private, no-store") {
		t.Errorf("file headers = %q, want a sandboxing CSP, an attachment disposition, and private no-store caching", headers)
	}

	if err := signIn(bb.ctx, s, bob, bobPw); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(bb.ctx, fetchStatus(href, &got)); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(got, "200") {
		t.Errorf("bob fetched alice's protected file: %q", got)
	}
}

// TestPageCmd_WritesTemplate: the app's hidden page command writes a
// template for a collection, which `lvt gen page` runs.
func TestPageCmd_WritesTemplate(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(appBinary, "page", "tasks", "--dir", filepath.Join(dir, "pages"))
	cmd.Env = append(os.Environ(), "PB_DATA="+filepath.Join(dir, "pb_data"), "PAGES="+pagesDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("page tasks: %v\n%s", err, out)
	}
	text, err := os.ReadFile(filepath.Join(dir, "pages", "tasks.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`name="title"`, `type="file" name="cover"`, `{{range $row := .Live.tasks}}`} {
		if !strings.Contains(string(text), want) {
			t.Errorf("tasks.tmpl lacks %q:\n%s", want, text)
		}
	}
	again := exec.Command(appBinary, "page", "tasks", "--dir", filepath.Join(dir, "pages"))
	again.Env = cmd.Env
	if out, err := again.CombinedOutput(); err == nil {
		t.Errorf("a second run replaced the file without --force:\n%s", out)
	}

	// The generated page works in a browser: no row control is covered by
	// another element, and ticking a row's box saves it.
	s := startServer(t, "PAGES="+filepath.Join(dir, "pages"))
	tok, id := s.signInAPI(t, "users", alice, alicePw)
	s.addTask(t, tok, id, "generated-row")
	b := newBrowser(t, startChrome(t))
	openTasks(t, b, s, alice, alicePw)
	var covered []string
	if err := chromedp.Run(b.ctx, chromedp.Evaluate(`[...document.querySelectorAll('#tasks li input:not([type=hidden]), #tasks li button')].filter(el => {
		el.scrollIntoView({block: 'center'});
		const r = el.getBoundingClientRect();
		const top = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2);
		return !top || !(top === el || el.contains(top) || top.contains(el) && top.tagName === 'LABEL');
	}).map(el => el.outerHTML)`, &covered)); err != nil {
		t.Fatal(err)
	}
	if len(covered) > 0 {
		t.Errorf("row controls covered by another element: %v\n%s", covered, text)
	}
	if err := chromedp.Run(b.ctx, chromedp.Click(`#tasks li input[type="checkbox"]`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if got := s.tasksOf(t, "title='generated-row'"); len(got) == 1 && got[0]["done"] == true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ticking the generated row's box did not save it\n%s", bodyHTML(t, b.ctx))
		}
	}
}
