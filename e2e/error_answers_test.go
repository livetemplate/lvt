//go:build browser

package e2e_test

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/livetemplate/livetemplate"
)

// TestRefusedUploadShowsItsReason: the page shows at the field why the server refused
// the start of an upload, in each mode. The input is empty, and the next file arrives.
func TestRefusedUploadShowsItsReason(t *testing.T) {
	for name, mode := range map[string]livetemplate.UploadMode{
		"volume": livetemplate.UploadModeVolume, "proxied": livetemplate.UploadModeProxied, "direct": livetemplate.UploadModeDirect,
		"preview": livetemplate.UploadModePreview,
	} {
		t.Run(name, func(t *testing.T) {
			refuse := true
			tab, c := openFileForm(t, `<form method="post"><input type="file" id="file" lvt-upload="doc">
				<small>{{.lvt.UploadError "doc"}}</small></form>`,
				livetemplate.UploadConfig{Mode: mode, AutoUpload: true},
				livetemplate.WithActionGuard(func(ctx *livetemplate.Context) error {
					if refuse && ctx.Action() == "upload_start" {
						refuse = false
						return errors.New("your trial is over")
					}
					return nil
				}))
			c.puts.Store(1) // the bucket takes the first file
			close(c.hold)
			chooseFile(t, tab, "#file", "a.txt")
			tab.WaitText(t, "small", "your trial is over")
			waitNoFile(t, tab, "#file")
			if mode == livetemplate.UploadModePreview { // its files stay in the browser
				return
			}
			chooseFile(t, tab, "#file", "b.txt")
			tab.WaitFor(t, `document.querySelector("#uploaded").textContent.startsWith("b.txt=")`)
			tab.WaitText(t, "small", "")
		})
	}
}

// TestNamedFormKeepsItsText: the guard refuses the name of the form. The page says it, and
// the form is open with its text.
func TestNamedFormKeepsItsText(t *testing.T) {
	for _, tt := range []struct{ name, form, want string }{
		{"the guard refuses", "saveA", "no right"},
	} {
		for transport, opts := range map[string][]livetemplate.Option{"websocket": nil, "http": {livetemplate.WithWebSocketDisabled()}} {
			t.Run(tt.name+" over "+transport, func(t *testing.T) {
				c := &replyController{}
				handler := livetemplate.Must(livetemplate.New("named-form-e2e", append(opts, livetemplate.WithParseText(`<!DOCTYPE html>
<html><head><title>Named form</title></head>
<body>
	<form id="a" method="post" name="`+tt.form+`"><input name="text"> <button>Save</button></form>
	<p id="error">{{.lvt.Error "_general"}}</p>
	<script src="/client.js"></script>
</body></html>`))...)).Handle(c, livetemplate.AsState(&replyState{}),
					livetemplate.WithActionGuard(func(*livetemplate.Context) error { return errors.New("no right") }))
				tab, _ := openCoreApp(t, handler)
				tab.WaitFor(t, `!!window.liveTemplateClient?.isReady()`)
				tab.Type(t, "#a [name=text]", "one")
				tab.Click(t, "#a button")
				tab.WaitText(t, "#error", tt.want)
				waitOpen(t, tab, "#a", "one")
			})
		}
	}
}

// TestGoodFileAfterRefusedOne: the server refuses a file, and the page shows the reason at
// the field. The user takes a good file and saves. The reason goes away, and the file stays.
func TestGoodFileAfterRefusedOne(t *testing.T) {
	const reason = `{{.lvt.UploadError "doc"}}`
	const input, end = `<input type="file" id="file" lvt-upload="doc" `, `> <button name="save">Save</button></form>`
	atInput := `<form method="post">` + input + `name="doc" {{if .lvt.UploadError "doc"}}aria-invalid="true"{{end}}` + end + `<small>` + reason + `</small>`
	inFront := `<form method="post">{{with .lvt.UploadError "doc"}}<small>{{.}}</small>{{end}}` + input + `multiple` + end
	for _, tt := range []struct {
		name, body string
		mode       livetemplate.UploadMode
		together   bool // the user chooses both files at once
	}{
		{"volume", atInput, livetemplate.UploadModeVolume, false},
		{"direct", atInput, livetemplate.UploadModeDirect, false},
		{"proxied", atInput, livetemplate.UploadModeProxied, false},
		{"both files at once, and the reason comes in front", inFront, livetemplate.UploadModeVolume, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tab, c := openFileForm(t, tt.body, livetemplate.UploadConfig{Mode: tt.mode})
			c.puts.Store(1) // the bucket takes the first file
			close(c.hold)
			files := []string{"/files/big.txt"}
			if tt.together {
				files = append(files, "/files/a.txt")
			}
			tab.Run(t, "choose", chromedp.SetUploadFiles("#file", files, chromedp.ByQuery))
			tab.WaitFor(t, `!!document.querySelector("small")?.textContent`)
			if !tt.together {
				waitNoFile(t, tab, "#file")
				chooseFile(t, tab, "#file", "a.txt")
				tab.WaitFor(t, `!document.querySelector("small").textContent && !document.querySelector("#file").ariaInvalid`)
			}
			tab.WaitValue(t, `[...document.querySelector("#file").files].map(f => f.name).join()`, "a.txt")
			tab.Click(t, "[name=save]")
			tab.WaitFor(t, `document.querySelector("#uploaded").textContent.startsWith("a.txt=")`)
		})
	}
}

// TestSubmitWithFileOverHTTP: the form and its file are two requests, and the slow one can
// have the newer page. A state without a tag shows only the result of the newest one.
func TestSubmitWithFileOverHTTP(t *testing.T) {
	for name, mode := range map[string]livetemplate.UploadMode{"volume": livetemplate.UploadModeVolume, "proxied": livetemplate.UploadModeProxied} {
		t.Run(name, func(t *testing.T) {
			tab, c := openFilePage(t, `<form method="post"><input type="file" id="file" lvt-upload="doc"> <button name="save">Save</button></form>`,
				livetemplate.UploadConfig{Mode: mode}, []livetemplate.Option{livetemplate.WithWebSocketDisabled()})
			close(c.hold)
			tab.WaitFor(t, `!!window.liveTemplateClient?.isReady()`)
			chooseFile(t, tab, "#file", "a.txt")
			tab.Run(t, "wait for the answer", chromedp.Sleep(500*time.Millisecond))
			tab.Click(t, "[name=save]")
			if !waitFor(func() bool { return c.completes.Load() > 0 }, 10*time.Second) {
				t.Fatal("the file did not arrive")
			}
			tab.Run(t, "wait for the page", chromedp.Sleep(time.Second))
			tab.WaitFor(t, `document.querySelector("#uploaded").textContent === "a.txt=one" || document.querySelector("#saves").textContent === "1"`)
		})
	}
}

type listState struct{ Rows int }

type listController struct{ failures atomic.Int32 }

func (c *listController) LoadMore(s listState, _ *livetemplate.Context) (listState, error) {
	if c.failures.Add(-1) >= 0 {
		return s, errors.New("the store is busy")
	}
	return listState{s.Rows + 1}, nil
}

// TestShortListLoadsAfterAnError: the end of a short list is always in view, so the user
// cannot scroll to it again.
func TestShortListLoadsAfterAnError(t *testing.T) {
	c := &listController{}
	c.failures.Store(2)
	tab, _ := openCoreApp(t, livetemplate.Must(livetemplate.New("short-list-e2e", livetemplate.WithParseText(`<!DOCTYPE html>
<html><head><title>Short list</title></head>
<body><p id="rows">{{.Rows}}</p><p id="error">{{.lvt.Error "_general"}}</p>
{{if lt .Rows 2}}<div lvt-scroll-sentinel>More</div>{{end}}
<script src="/client.js"></script></body></html>`))).Handle(c, livetemplate.AsState(&listState{})))
	tab.WaitText(t, "#error", "the store is busy")
	tab.WaitText(t, "#rows", "2")
	tab.WaitText(t, "#error", "")
	if n := c.failures.Load(); n != -2 {
		t.Errorf("the client asked %d times, want 4", 2-n)
	}
}
