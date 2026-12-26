//go:build browser

package e2e_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/livetemplate/livetemplate"

	e2etest "github.com/livetemplate/lvt/testing"
)

type fileState struct {
	Bad, Gone bool
	// Saves counts Save, Got has the files it read, and Uploaded those of a complete upload.
	Saves         int
	Got, Uploaded string
}

type fileField struct{ Name, Class string }

// Fields is a list for a form that ranges over its fields.
func (s fileState) Fields() []fileField {
	if s.Bad {
		return []fileField{{"photo", "bob"}}
	}
	return []fileField{{"photo", "ann"}}
}

type fileController struct {
	uploads, puts atomic.Int32
	completes     atomic.Int32
	hold          chan struct{} // OnUpload waits until it closes
	holdSave      chan struct{} // Save waits until it closes, if a test sets it
	refuse        atomic.Bool   // OnUpload refuses the file
	streamed      sync.Map      // the last file that OnUpload read, by the field id of its form
	files         string        // the folder of the files that a test selects
}

// Presign gives an address of the bucket of openFileForm.
func (c *fileController) Presign(file *livetemplate.UploadEntry) (livetemplate.UploadMeta, error) {
	return livetemplate.UploadMeta{Uploader: "s3", URL: "/bucket/" + file.ClientName}, nil
}

func (c *fileController) write(t *testing.T, name, text string) {
	t.Helper()
	path := filepath.Join(c.files, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fileTexts(ctx *livetemplate.Context, field string) string {
	var texts []string
	for _, file := range ctx.GetCompletedUploads(field) {
		text := file.ExternalRef
		if file.TempPath != "" {
			data, err := os.ReadFile(file.TempPath)
			text = string(data)
			if err != nil {
				text = err.Error()
			}
		}
		texts = append(texts, file.ClientName+"="+text)
	}
	return strings.Join(texts, ",")
}

func (c *fileController) Save(s fileState, ctx *livetemplate.Context) (fileState, error) {
	if c.holdSave != nil {
		<-c.holdSave
	}
	if ctx.GetString("title") == "bad" {
		return s, livetemplate.NewFieldError("title", errors.New("a bad title"))
	}
	s.Saves++
	s.Got = fileTexts(ctx, "photo")
	return s, nil
}

func (c *fileController) Mark(s fileState, _ *livetemplate.Context) (fileState, error) {
	s.Bad = true
	return s, nil
}

func (c *fileController) Remove(s fileState, _ *livetemplate.Context) (fileState, error) {
	s.Gone = true
	return s, nil
}

func (c *fileController) UploadDocComplete(s fileState, ctx *livetemplate.Context) (fileState, error) {
	c.completes.Add(1)
	s.Uploaded = fileTexts(ctx, "doc")
	return s, nil
}

func (c *fileController) OnUpload(part *livetemplate.UploadPart, ctx *livetemplate.Context) error {
	c.uploads.Add(1)
	<-c.hold
	if c.refuse.Load() {
		return errors.New("the storage is full")
	}
	text, err := io.ReadAll(part)
	c.streamed.Store(ctx.GetString("id"), string(text))
	part.SetResult(string(text))
	return err
}

// openFileForm opens a page with body. The field "doc" has the config doc, and the
// field "photo" is for an input without lvt-upload. The buttons outside the forms
// change the page while a form holds a file. The bucket of a Direct upload refuses
// the first file.
func openFileForm(t *testing.T, body string, doc livetemplate.UploadConfig, opts ...livetemplate.HandleOption) (*e2etest.Tab, *fileController) {
	t.Helper()
	tab, c := openFilePage(t, body, doc, nil, opts...)
	tab.WaitConnected(t)
	return tab, c
}

func openFilePage(t *testing.T, body string, doc livetemplate.UploadConfig, newOpts []livetemplate.Option, opts ...livetemplate.HandleOption) (*e2etest.Tab, *fileController) {
	t.Helper()
	c := &fileController{hold: make(chan struct{}), files: t.TempDir()}
	c.write(t, "a.txt", "one")
	c.write(t, "b.txt", "two")
	c.write(t, "big.txt", strings.Repeat("x", 1001))
	c.write(t, "big2.txt", strings.Repeat("x", 1001))
	doc.MaxFileSize, doc.MaxEntries = 1000, 3
	if doc.Mode == livetemplate.UploadModeDirect {
		doc.External = c
	}
	handler := livetemplate.Must(livetemplate.New("file-input-e2e", append([]livetemplate.Option{
		livetemplate.WithParseText(`<!DOCTYPE html>
<html>
<head><title>File input</title></head>
<body>
	` + body + `
	<button name="mark">Mark</button> <button name="remove">Remove</button>
	<p id="saves">{{.Saves}}</p> <p id="got">{{.Got}}</p> <p id="uploaded">{{.Uploaded}}</p>
	<script src="/client.js"></script>
</body>
</html>`),
		livetemplate.WithUpload("doc", doc),
		livetemplate.WithUpload("photo", livetemplate.UploadConfig{MaxFileSize: 1000, MaxEntries: 1}),
	}, newOpts...)...)).Handle(c, livetemplate.AsState(&fileState{}), opts...)
	mux := http.NewServeMux()
	mux.Handle("/", handler)
	mux.HandleFunc("PUT /bucket/{name}", func(w http.ResponseWriter, _ *http.Request) {
		if c.puts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	tab, _ := openCoreApp(t, mux, c.files+":/files:ro")
	return tab, c
}

// chooseFile selects a file, and keeps the element to compare it later.
func chooseFile(t *testing.T, tab *e2etest.Tab, selector, name string) {
	t.Helper()
	tab.Run(t, "choose "+name,
		chromedp.SetUploadFiles(selector, []string{"/files/" + name}, chromedp.ByQuery),
		chromedp.Evaluate(fmt.Sprintf(`void ((window.chosen ??= {})[%[1]q] = document.querySelector(%[1]q))`, selector), nil))
}

// checkFile tests which file an input shows, and that it is the element of chooseFile.
func checkFile(t *testing.T, tab *e2etest.Tab, selector, want string) {
	t.Helper()
	var got string
	tab.Run(t, "read "+selector, chromedp.Evaluate(fmt.Sprintf(`(input =>
		[...input.files].map(f => f.name).join() + (input === window.chosen[%[1]q] ? "" : " in a new element")
	)(document.querySelector(%[1]q))`, selector), &got))
	if got != want {
		t.Errorf("the input %s has %q, want %q", selector, got, want)
	}
}

func waitNoFile(t *testing.T, tab *e2etest.Tab, selector string) {
	t.Helper()
	tab.WaitFor(t, fmt.Sprintf(`document.querySelector(%q).files.length === 0`, selector))
}

// TestFileInputThatChanges: an update that changes a file input empties it, until M5f.
// The user selects the file again. An upload that runs goes on.
func TestFileInputThatChanges(t *testing.T) {
	t.Run("a refused form", func(t *testing.T) {
		tab, _ := openFileForm(t, `<form method="post" enctype="multipart/form-data">
			<input name="title">
			<input type="file" id="file" name="photo" {{if .lvt.HasError "title"}}class="bad" aria-invalid="true"{{end}}>
			<button name="save">Save</button> <button type="reset">Reset</button>
		</form>`, livetemplate.UploadConfig{})

		chooseFile(t, tab, "#file", "a.txt")
		tab.Click(t, "[type=reset]")
		waitNoFile(t, tab, "#file")

		chooseFile(t, tab, "#file", "a.txt")
		tab.Type(t, "[name=title]", "bad")
		tab.Click(t, "[name=save]")
		tab.WaitFor(t, `document.querySelector("#file.bad")?.ariaInvalid === "true"`)
		checkFile(t, tab, "#file", "")

		tab.Run(t, "correct the title", chromedp.SetValue("[name=title]", "good", chromedp.ByQuery))
		chooseFile(t, tab, "#file", "a.txt")
		tab.Click(t, "[name=save]")
		tab.WaitText(t, "#got", "a.txt=one")
		tab.WaitFor(t, `!document.querySelector("#file").ariaInvalid && !document.querySelector("#file").className`)
		waitNoFile(t, tab, "#file")
	})

	t.Run("a refused form during an upload", func(t *testing.T) {
		tab, c := openFileForm(t, `<form method="post">
			<input name="title" value="bad">
			<input type="file" id="file" lvt-upload="doc" {{if .lvt.HasError "title"}}class="bad" aria-invalid="true"{{end}}>
			<button name="save">Save</button>
		</form>`, livetemplate.UploadConfig{Mode: livetemplate.UploadModeProxied, AutoUpload: true})
		release := sync.OnceFunc(func() { close(c.hold) })
		defer release()

		chooseFile(t, tab, "#file", "a.txt")
		if !waitFor(func() bool { return c.uploads.Load() > 0 }, 10*time.Second) {
			t.Fatal("the upload did not start")
		}
		tab.Click(t, "[name=save]")
		tab.WaitFor(t, `document.querySelector("#file.bad")?.ariaInvalid === "true"`)
		checkFile(t, tab, "#file", "")
		release()
		tab.WaitText(t, "#uploaded", "a.txt=one")
		if n := c.uploads.Load(); n != 1 {
			t.Errorf("OnUpload ran %d times for one file, want 1", n)
		}
	})

	const attributes, text = `{{if .Bad}}class="bad" aria-invalid="true"{{end}}`, `{{if .Bad}}<p class="bad">no</p>{{end}}`
	for _, c := range []struct{ name, front, attrs string }{
		{"lvt-upload with a name, and a new class", "", `name="doc" ` + attributes},
		{"lvt-upload without a name, and a new class", "", attributes},
		{"lvt-upload without a name, and a text in front", text, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			// The file waits for the submit, because a complete upload empties the input.
			tab, _ := openFileForm(t, `<form method="post">`+c.front+`
				<input type="file" id="file" lvt-upload="doc" `+c.attrs+`> <button name="save">Save</button>
			</form>`, livetemplate.UploadConfig{})
			chooseFile(t, tab, "#file", "a.txt")
			tab.Click(t, "[name=mark]")
			tab.WaitFor(t, `!!document.querySelector(".bad")`)
			waitNoFile(t, tab, "#file")
			chooseFile(t, tab, "#file", "b.txt")
			tab.Run(t, "wait for the answer", chromedp.Sleep(500*time.Millisecond))
			tab.Click(t, "[name=save]")
			tab.WaitText(t, "#uploaded", "b.txt=two")
			waitNoFile(t, tab, "#file")
		})
	}

	t.Run("two forms with one upload field", func(t *testing.T) {
		tab, _ := openFileForm(t, `<form method="post" id="one">`+text+`<input type="file" lvt-upload="doc"></form>
			<form method="post" id="two">`+text+`<input type="file" lvt-upload="doc"></form>`, livetemplate.UploadConfig{})
		const one, two = "#one [type=file]", "#two [type=file]"
		chooseFile(t, tab, one, "a.txt")
		chooseFile(t, tab, two, "b.txt")
		tab.Click(t, "[name=mark]")
		tab.WaitFor(t, `document.querySelectorAll(".bad").length === 2`)
		waitNoFile(t, tab, one)
		waitNoFile(t, tab, two)
	})
}

// TestUploadAndReset: the user saves, and selects a file before the answer. The
// success empties the form, and the automatic upload still arrives.
func TestUploadAndReset(t *testing.T) {
	tab, c := openFileForm(t, `<form method="post">
		<input name="title"> <input type="file" id="file" lvt-upload="doc"> <button name="save">Save</button>
	</form>`, livetemplate.UploadConfig{AutoUpload: true})
	c.holdSave = make(chan struct{})
	release := sync.OnceFunc(func() { close(c.holdSave) })
	defer release()

	tab.Click(t, "[name=save]")
	chooseFile(t, tab, "#file", "a.txt")
	if _, err := tab.WS.WaitForSentMessage(`"action":"upload_start"`, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	checkFile(t, tab, "#file", "a.txt")
	release() // core answers the save first
	tab.WaitText(t, "#saves", "1")
	tab.WaitText(t, "#uploaded", "a.txt=one")
	waitNoFile(t, tab, "#file")
	tab.NoConsoleErrors(t)
}

// TestUploadWithFieldset: an upload that waits for the submit takes the fields of a
// fieldset with it. After No, nothing goes, and the file stays.
func TestUploadWithFieldset(t *testing.T) {
	for _, ask := range []string{`data-confirm="Sure?"`, `onsubmit="return confirm('Sure?')"`} {
		t.Run(ask, func(t *testing.T) {
			tab, c := openFileForm(t, `<form method="post" `+ask+`><fieldset>
				<input type="hidden" name="id" value="7" lvt-upload-with>
				<input type="file" id="file" lvt-upload="doc"> <button name="save">Save</button>
			</fieldset></form>`, livetemplate.UploadConfig{Mode: livetemplate.UploadModeProxied})
			close(c.hold)
			chooseFile(t, tab, "#file", "a.txt")
			if _, err := tab.WS.WaitForMessage("entry_id", 10*time.Second); err != nil {
				t.Fatal(err)
			}

			tab.Run(t, "answer No", chromedp.Evaluate(`void (window.confirm = () => false)`, nil))
			tab.Click(t, "[name=save]")
			time.Sleep(500 * time.Millisecond) // for an upload that starts after all
			if n := c.uploads.Load(); n != 0 {
				t.Errorf("OnUpload ran %d times after No", n)
			}
			checkFile(t, tab, "#file", "a.txt")

			tab.Run(t, "answer Yes", chromedp.Evaluate(`void (window.confirm = () => true)`, nil))
			tab.Click(t, "[name=save]")
			tab.WaitText(t, "#uploaded", "a.txt=one")
			if text, _ := c.streamed.Load("7"); text != "one" {
				t.Errorf("OnUpload got %v for record 7, want one", text)
			}
		})
	}
}

// TestRefusedUpload: a refused file gives an error, and does not change the next upload.
func TestRefusedUpload(t *testing.T) {
	const row = `<form method="post"><input type="hidden" name="id" value="%[1]d" lvt-upload-with>
		<input type="file" id="file%[1]d" lvt-upload="doc"></form>`
	var refuseStart atomic.Bool
	tab, c := openFileForm(t, fmt.Sprintf(row, 1)+fmt.Sprintf(row, 2),
		livetemplate.UploadConfig{Mode: livetemplate.UploadModeProxied, AutoUpload: true},
		livetemplate.WithActionGuard(func(ctx *livetemplate.Context) error {
			if refuseStart.Load() && ctx.Action() == "upload_start" {
				return errors.New("record 1 is closed")
			}
			return nil
		}))
	close(c.hold)
	c.write(t, "1/image.jpg", "photo of 1")
	c.write(t, "2/image.jpg", "photo of 2")
	tab.Run(t, "listen", chromedp.Evaluate(`window.events = []; for (const type of ["error", "complete"])
		document.addEventListener("lvt:upload:" + type, (e) => events.push(e.detail.error ?? type), true)`, nil))

	refuseStart.Store(true)
	chooseFile(t, tab, "#file1", "1/image.jpg")
	tab.WaitValue(t, `events.join()`, "record 1 is closed")
	checkFile(t, tab, "#file1", "")

	refuseStart.Store(false)
	chooseFile(t, tab, "#file2", "2/image.jpg")
	tab.WaitText(t, "#uploaded", "image.jpg=photo of 2")
	if text, _ := c.streamed.Load("2"); text != "photo of 2" {
		t.Errorf("OnUpload got %v for record 2", text)
	}
	if text, ok := c.streamed.Load("1"); ok {
		t.Errorf("OnUpload got %v for record 1, which was refused", text)
	}

	c.refuse.Store(true)
	chooseFile(t, tab, "#file1", "1/image.jpg")
	tab.WaitValue(t, `events.join()`, "record 1 is closed,complete,the storage is full")
	checkFile(t, tab, "#file1", "")
}

// TestFileInputOfDifferentRecord: an update puts a different record or a different
// field in the place of a file input. The file does not go with it.
func TestFileInputOfDifferentRecord(t *testing.T) {
	const id = `<input type="hidden" name="id" value="{{if .Bad}}2{{else}}1{{end}}">`
	for _, c := range []struct{ name, front, attrs string }{
		{"an attribute that depends on the record", "", `{{if not .Bad}}required{{end}}`},
		{"a label that names the record", "", `aria-label="Photo of {{if .Bad}}Bob{{else}}Ann{{end}}"`},
		{"a class and the id of the record", id, `class="{{if .Bad}}bob{{else}}ann{{end}}"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			tab, _ := openFileForm(t, `<form method="post" enctype="multipart/form-data">`+c.front+`
				<input type="file" id="file" name="photo" `+c.attrs+`> <button name="save">Save</button>
				{{if .Bad}}<p id="second">second record</p>{{end}}
			</form>`, livetemplate.UploadConfig{})
			chooseFile(t, tab, "#file", "a.txt")
			tab.Click(t, "[name=mark]")
			tab.WaitFor(t, `!!document.querySelector("#second")`)
			checkFile(t, tab, "#file", "")
			tab.Click(t, "[name=save]")
			tab.WaitText(t, "#saves", "1")
			tab.WaitText(t, "#got", "")
		})
	}

	t.Run("a keyed field in a form with the id of the record", func(t *testing.T) {
		tab, _ := openFileForm(t, `<form method="post" enctype="multipart/form-data">`+id+`
			{{range .Fields}}<div data-key="{{.Name}}">{{.Name}} <input type="file" name="photo" class="{{.Class}}"></div>{{end}}
			<button name="save">Save</button></form>`, livetemplate.UploadConfig{})
		chooseFile(t, tab, "[type=file]", "a.txt")
		tab.Click(t, "[name=mark]")
		tab.WaitFor(t, `document.querySelector("[type=hidden]").value === "2" && !!document.querySelector("[type=file].bob")`)
		checkFile(t, tab, "[type=file]", "")
		tab.Click(t, "[name=save]")
		tab.WaitText(t, "#saves", "1")
		tab.WaitText(t, "#got", "")
	})

	for _, c := range []struct{ name, start, end string }{
		{"a form in a table", `<table><form method="post" action="/{{if .Bad}}2{{else}}1{{end}}"><tr><td>`, `</td></tr></form></table>`},
		{"a row in a row with the key of the record", `<div data-key="{{if .Bad}}2{{else}}1{{end}}"><form method="post"><div data-key="photo">`, `</div></form></div>`},
	} {
		t.Run(c.name, func(t *testing.T) {
			tab, _ := openFileForm(t, c.start+`<input type="file" name="photo" class="{{if .Bad}}bad{{end}}">`+c.end, livetemplate.UploadConfig{})
			chooseFile(t, tab, "[type=file]", "a.txt")
			tab.Click(t, "[name=mark]")
			tab.WaitFor(t, `!!document.querySelector(".bad")`)
			waitNoFile(t, tab, "[type=file]")
		})
	}

	t.Run("an upload that waits for the submit", func(t *testing.T) {
		tab, _ := openFileForm(t, `<form method="post">`+id+`
			<input type="file" id="file" lvt-upload="doc" class="{{if .Bad}}bad{{end}}"> <button name="save">Save</button>
		</form>`, livetemplate.UploadConfig{})
		chooseFile(t, tab, "#file", "a.txt")
		if _, err := tab.WS.WaitForMessage("entry_id", 10*time.Second); err != nil {
			t.Fatal(err)
		}
		tab.Click(t, "[name=mark]")
		tab.WaitFor(t, `!!document.querySelector("#file.bad")`)
		checkFile(t, tab, "#file", "")
		tab.Click(t, "[name=save]")
		tab.WaitText(t, "#saves", "1")
		time.Sleep(500 * time.Millisecond) // for an upload that starts after all
		if n := tab.WS.CountMatching("upload_chunk"); n != 0 {
			t.Error("the submit of record 2 sent the file of record 1")
		}
	})

	t.Run("the next row of a list without keys", func(t *testing.T) {
		const row = `<li><form method="post" enctype="multipart/form-data">
			<input type="file" name="photo" aria-label="Photo of %[1]s"> <button name="save" id="%[1]s">Save</button></form></li>`
		tab, _ := openFileForm(t, `<ul>{{if not .Gone}}`+fmt.Sprintf(row, "Ann")+`{{end}}`+fmt.Sprintf(row, "Bob")+`</ul>`, livetemplate.UploadConfig{})
		chooseFile(t, tab, "[aria-label='Photo of Ann']", "a.txt")
		tab.Click(t, "[name=remove]")
		tab.WaitFor(t, `document.querySelectorAll("li").length === 1`)
		tab.Click(t, "#Bob")
		tab.WaitText(t, "#saves", "1")
		tab.WaitText(t, "#got", "")
	})

	t.Run("a different form with the same upload field", func(t *testing.T) {
		tab, _ := openFileForm(t, `{{if .Bad}}<form method="post"><input type="hidden" name="id" value="7"><img alt="">
			<input type="file" lvt-upload="doc"> <button name="save">Save</button></form>
			{{else}}<form method="post"><input type="file" lvt-upload="doc"> <button name="add">Add</button></form>{{end}}`, livetemplate.UploadConfig{})
		chooseFile(t, tab, "[type=file]", "a.txt")
		tab.Click(t, "[name=mark]")
		tab.WaitFor(t, `!!document.querySelector("[type=hidden]")`)
		waitNoFile(t, tab, "[type=file]")
	})

	t.Run("a typed field that becomes a file input", func(t *testing.T) {
		tab, _ := openFileForm(t, `<form method="post" enctype="multipart/form-data">
			{{if .Bad}}<input type="file" name="photo">{{else}}<input type="url" name="photo">{{end}} <button name="save">Save</button>
		</form>`, livetemplate.UploadConfig{})
		tab.Type(t, "[name=photo]", "https://example.com/a.png")
		tab.Click(t, "[name=mark]")
		tab.WaitFor(t, `document.querySelector("[name=photo]").type === "file"`)
		chooseFile(t, tab, "[name=photo]", "a.txt")
		tab.Click(t, "[name=save]")
		tab.WaitText(t, "#got", "a.txt=one")
		tab.NoConsoleErrors(t)
	})
}

// TestSameFileAgain: after a refused or failed upload, the user can choose the same
// file again, because the client takes it out of the input.
func TestSameFileAgain(t *testing.T) {
	const form = `<form method="post">
		<input type="file" id="file" name="doc" lvt-upload="doc" %s>
		<button name="save">Save</button>
	</form>`

	t.Run("a file that was too large", func(t *testing.T) {
		tab, c := openFileForm(t, fmt.Sprintf(form, ""), livetemplate.UploadConfig{AutoUpload: true})
		chooseFile(t, tab, "#file", "big.txt")
		waitNoFile(t, tab, "#file")
		c.write(t, "big.txt", "small")
		chooseFile(t, tab, "#file", "big.txt")
		tab.WaitText(t, "#uploaded", "big.txt=small")
	})

	t.Run("a file that the storage refused", func(t *testing.T) {
		tab, c := openFileForm(t, fmt.Sprintf(form, ""), livetemplate.UploadConfig{Mode: livetemplate.UploadModeDirect, AutoUpload: true})
		chooseFile(t, tab, "#file", "a.txt")
		if !waitFor(func() bool { return c.puts.Load() > 0 }, 10*time.Second) {
			t.Fatal("the upload did not start")
		}
		waitNoFile(t, tab, "#file")
		chooseFile(t, tab, "#file", "a.txt")
		tab.WaitText(t, "#uploaded", "a.txt=/bucket/a.txt")
	})

	t.Run("two of three files", func(t *testing.T) {
		tab, c := openFileForm(t, fmt.Sprintf(form, "multiple"), livetemplate.UploadConfig{})
		tab.Run(t, "choose three files", chromedp.SetUploadFiles("#file", []string{"/files/big.txt", "/files/a.txt", "/files/big2.txt"}, chromedp.ByQuery))
		tab.WaitFor(t, `[...document.querySelector("#file").files].map(f => f.name).join() === "a.txt"`)
		tab.Click(t, "[name=save]")
		tab.WaitText(t, "#uploaded", "a.txt=one")
		waitNoFile(t, tab, "#file")
		c.write(t, "big.txt", "small")
		chooseFile(t, tab, "#file", "big.txt")
		tab.Click(t, "[name=save]")
		tab.WaitFor(t, `document.querySelector("#uploaded").textContent.includes("big.txt=small")`)
	})
}

// TestFileInputOfForm: a submit sends the files of the inputs that the browser
// counts to the form, and no others.
func TestFileInputOfForm(t *testing.T) {
	const form = `<form method="post" id="f" enctype="multipart/form-data"><button name="save">Save</button>%s</form>
		<form id="other"></form> %s`

	t.Run("a usual input outside the form", func(t *testing.T) {
		tab, _ := openFileForm(t, fmt.Sprintf(form, "", `<input type="file" id="file" form="f" name="photo">`), livetemplate.UploadConfig{})
		chooseFile(t, tab, "#file", "a.txt")
		tab.Click(t, "[name=save]")
		tab.WaitText(t, "#saves", "1")
		tab.WaitText(t, "#got", "a.txt=one")
	})

	t.Run("lvt-upload outside the form", func(t *testing.T) {
		tab, _ := openFileForm(t, fmt.Sprintf(form, "", `<input type="file" id="file" form="f" lvt-upload="doc">`), livetemplate.UploadConfig{})
		chooseFile(t, tab, "#file", "a.txt")
		tab.Click(t, "[name=save]")
		tab.WaitText(t, "#uploaded", "a.txt=one")
	})

	t.Run("inputs in the form that belong to a different form", func(t *testing.T) {
		tab, _ := openFileForm(t, fmt.Sprintf(form, `<input type="file" id="plain" form="other" name="photo">
			<input type="file" id="upload" form="other" lvt-upload="doc">`, ""), livetemplate.UploadConfig{})
		chooseFile(t, tab, "#plain", "a.txt")
		chooseFile(t, tab, "#upload", "b.txt")
		tab.Click(t, "[name=save]")
		tab.WaitText(t, "#saves", "1")
		time.Sleep(500 * time.Millisecond) // for an upload that starts after all
		if n := tab.WS.CountMatching("upload_chunk"); n != 0 {
			t.Errorf("the submit started an upload of a different form")
		}
		tab.WaitText(t, "#uploaded", "")
		if _, ok := tab.WS.FindSentMessage(`"action":"save"`); !ok {
			t.Errorf("the submit sent no message, so it went as a request with a file")
		}
	})
}

// TestReplacedFile: the user selects a second file, and only this one goes.
func TestReplacedFile(t *testing.T) {
	tab, _ := openFileForm(t, `<form method="post">
		<input type="file" id="file" lvt-upload="doc"> <button name="save">Save</button>
	</form>`, livetemplate.UploadConfig{})
	chooseFile(t, tab, "#file", "a.txt")
	chooseFile(t, tab, "#file", "b.txt")
	checkFile(t, tab, "#file", "b.txt")
	tab.Run(t, "wait for both answers", chromedp.Sleep(500*time.Millisecond))
	tab.Click(t, "[name=save]")
	tab.WaitText(t, "#uploaded", "b.txt=two")
	waitNoFile(t, tab, "#file")
	tab.NoConsoleErrors(t)
}

// TestFieldWithNameOfMember: a field hides the member of its form that has its name.
// The page still works, also with a file in the form.
func TestFieldWithNameOfMember(t *testing.T) {
	for _, name := range []string{"parentElement", "parentNode", "matches", "contains", "children"} {
		t.Run(name, func(t *testing.T) {
			tab, _ := openFileForm(t, `<form method="post" enctype="multipart/form-data"><input name="`+name+`">
				<p class="{{if .Gone}}bad{{end}}">text</p> <input type="file" id="file" name="photo"> <button name="save">Save</button>
			</form>
			<form><input name="`+name+`"><b id="tap" lvt-el:addClass:on:click="tapped">tap</b>
				<ul>{{range .Fields}}<li data-key="{{.Name}}" class="{{.Class}}">text</li>{{end}}</ul></form>
			<form name="extra" class="{{if .Bad}}bad{{end}}"><input name="`+name+`">
				{{if .Bad}}<b id="new" lvt-el:addClass:on:mouseenter="over">new</b>{{end}}</form>`, livetemplate.UploadConfig{})
			chooseFile(t, tab, "#file", "a.txt")
			tab.Click(t, "#tap")
			tab.WaitFor(t, `!!document.querySelector("#tap.tapped")`)
			tab.Click(t, "[name=mark]") // changes the list, and not the first form
			tab.WaitFor(t, `!!document.querySelector("li.bob")`)
			tab.WaitFor(t, `(el => !!el && el.dispatchEvent(new Event("mouseenter")) && el.className === "over")(document.querySelector(".bad #new"))`)
			tab.Click(t, "[name=remove]") // changes the first form
			tab.WaitFor(t, `!!document.querySelector("p.bad")`)
			checkFile(t, tab, "#file", "a.txt")
			tab.Click(t, "[name=save]")
			tab.WaitText(t, "#got", "a.txt=one")
			tab.NoConsoleErrors(t)
		})
	}
}

// TestSubmitDuringUpload: a submit while the upload runs does not start it again.
func TestSubmitDuringUpload(t *testing.T) {
	tab, c := openFileForm(t, `<form method="post">
		<input type="file" id="file" name="doc" lvt-upload="doc"> <button name="save">Save</button>
	</form>`, livetemplate.UploadConfig{Mode: livetemplate.UploadModeProxied, AutoUpload: true})
	release := sync.OnceFunc(func() { close(c.hold) })
	defer release()

	chooseFile(t, tab, "#file", "a.txt")
	if !waitFor(func() bool { return c.uploads.Load() > 0 }, 10*time.Second) {
		t.Fatal("the upload did not start")
	}
	tab.Click(t, "[name=save]")
	if _, err := tab.WS.WaitForSentMessage(`"action":"save"`, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second) // for a second upload
	release()
	tab.WaitText(t, "#uploaded", "a.txt=one")
	if n := c.uploads.Load(); n != 1 {
		t.Errorf("OnUpload ran %d times for one file, want 1", n)
	}
}
