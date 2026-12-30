//go:build browser

package e2e_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/livetemplate/livetemplate"

	e2etest "github.com/livetemplate/lvt/testing"
)

type addressState struct {
	Address string `lvt:"persist"`
}

type addressController struct{}

func (addressController) UploadDocComplete(s addressState, ctx *livetemplate.Context) (addressState, error) {
	for _, file := range ctx.GetCompletedUploads("doc") {
		s.Address = file.ExternalRef
	}
	return s, nil
}

// Presign gives an address of the bucket that the test serves.
func (addressController) Presign(file *livetemplate.UploadEntry) (livetemplate.UploadMeta, error) {
	return livetemplate.UploadMeta{Uploader: "s3", URL: "/bucket/" + file.ID}, nil
}

const addressTemplate = `<!DOCTYPE html>
<html>
<head><title>Direct upload</title></head>
<body>
	<input id="doc" type="file" lvt-upload="doc">
	<p id="address">{{.Address}}</p>
	<script src="/client.js"></script>
</body>
</html>`

// TestDirectUploadAddress: a Direct upload works in the browser, and a page cannot
// give the app an address that core did not give.
func TestDirectUploadAddress(t *testing.T) {
	const text = "the text of the file"
	files := t.TempDir()
	if err := os.WriteFile(filepath.Join(files, "a.txt"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}

	for name, opts := range map[string][]livetemplate.Option{
		"with a WebSocket":    nil,
		"without a WebSocket": {livetemplate.WithWebSocketDisabled()},
	} {
		t.Run(name, func(t *testing.T) {
			bucket := e2etest.NewSafeBuffer()
			mux := http.NewServeMux()
			mux.HandleFunc("PUT /bucket/{id}", func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(bucket, r.Body) })
			mux.Handle("/", livetemplate.Must(livetemplate.New("address-e2e", append(opts,
				livetemplate.WithParseText(addressTemplate),
				livetemplate.WithUpload("doc", livetemplate.UploadConfig{
					Mode: livetemplate.UploadModeDirect, External: addressController{}, AutoUpload: true, MaxFileSize: 1000,
				}))...)).Handle(addressController{}, livetemplate.AsState(&addressState{})))
			tab, _ := openCoreApp(t, mux, files+":/files:ro")
			tab.WaitFor(t, `!!window.liveTemplateClient?.isReady()`)

			tab.Run(t, "choose a file", chromedp.SetUploadFiles("#doc", []string{"/files/a.txt"}, chromedp.ByQuery))
			tab.WaitFor(t, `document.querySelector("#address").textContent.startsWith("/bucket/")`)
			if got := bucket.String(); got != text {
				t.Errorf("the bucket got %q, want %q", got, text)
			}

			// send does one phase of an upload, as the client does without a WebSocket.
			send := func(phase, message string) (answer string) {
				tab.Run(t, "send "+message, chromedp.Evaluate(fmt.Sprintf(`fetch("/", {
					method: "POST",
					headers: {"Content-Type": "application/json", "Accept": "application/json", "X-Lvt-Upload": %q},
					body: %q,
				}).then(r => r.text())`, phase, message), &answer, func(p *runtime.EvaluateParams) *runtime.EvaluateParams {
					return p.WithAwaitPromise(true)
				}))
				return answer
			}
			// complete says that the file is in the bucket.
			complete := func(entry map[string]any) string {
				entry["client_name"], entry["type"], entry["size"] = "a.txt", "text/plain", len(text)
				message, err := json.Marshal(map[string]any{"action": "upload_complete", "upload_name": "doc", "entries": []any{entry}})
				if err != nil {
					t.Fatal(err)
				}
				return send("complete", string(message))
			}
			var started struct {
				Entries []struct {
					Sealed   string
					External struct{ URL string }
				}
			}
			start := fmt.Sprintf(`{"action":"upload_start","upload_name":"doc","files":[{"name":"a.txt","type":"text/plain","size":%d}]}`, len(text))
			if answer := send("start", start); json.Unmarshal([]byte(answer), &started) != nil || len(started.Entries) != 1 {
				t.Fatalf("core did not start the upload: %s", answer)
			}
			sealed, address := started.Entries[0].Sealed, started.Entries[0].External.URL
			if got := complete(map[string]any{"sealed": sealed}); !strings.Contains(got, `"success":true`) || !strings.Contains(got, address) {
				t.Errorf("core refused its own address: %s", got)
			}
			const forged = "http://127.0.0.1/secret"
			for _, entry := range []map[string]any{
				{"ref": forged},
				{"ref": forged, "sealed": forged},
				{"ref": forged, "sealed": sealed[1:]},
			} {
				got := complete(entry)
				if !strings.Contains(got, `"success":false`) || !strings.Contains(got, "the upload is not known") || strings.Contains(got, forged) {
					t.Errorf("core took an address that it did not give: %s", got)
				}
			}
			tab.Run(t, "load the page again", chromedp.Reload())
			tab.WaitText(t, "#address", address)
		})
	}
}
