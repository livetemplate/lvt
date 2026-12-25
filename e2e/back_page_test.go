//go:build browser

package e2e_test

import (
	"net/http"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/livetemplate/livetemplate"
)

type backState struct{ Q string }

type backController struct{}

func (backController) Mount(s backState, ctx *livetemplate.Context) (backState, error) {
	s.Q = ctx.GetString("q")
	return s, nil
}

const backTemplate = `<!DOCTYPE html>
<html>
<head><title>Back</title></head>
<body>
	<p id="q">q={{.Q}}</p>
	<a id="next" href="/?q=9" lvt-nav:no-intercept>Next</a>
	<script src="/client.js"></script>
</body>
</html>`

// TestBackShowsPage opens a live page without a WebSocket. Its client asks the
// address of the page for JSON. After Back, the browser must show the page and not
// this JSON, also if the app lets the browser keep its page.
func TestBackShowsPage(t *testing.T) {
	for name, cacheControl := range map[string]string{"default": "", "page in the cache": "private, max-age=600"} {
		t.Run(name, func(t *testing.T) {
			page := livetemplate.Must(livetemplate.New("back-e2e", livetemplate.WithWebSocketDisabled(), livetemplate.WithParseText(backTemplate))).
				Handle(backController{}, livetemplate.AsState(&backState{}))
			mux := http.NewServeMux()
			mux.HandleFunc("/plain", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<p id="plain">plain</p>`))
			})
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				if cacheControl != "" {
					w.Header().Set("Cache-Control", cacheControl)
				}
				page.ServeHTTP(w, r)
			})
			tab, url := openCoreApp(t, mux)
			shows := func(q string) {
				t.Helper()
				tab.WaitFor(t, `document.readyState === "complete"`)
				tab.WaitValue(t, `document.contentType`, "text/html")
				tab.WaitText(t, "#q", "q="+q)
				tab.WaitFor(t, `!!window.liveTemplateClient?.isReady()`)
			}

			shows("")
			tab.Click(t, "#next")
			shows("9")
			tab.Run(t, "go back", chromedp.NavigateBack())
			shows("")
			tab.Run(t, "open a page without the client", chromedp.Navigate(url+"/plain"), chromedp.WaitVisible("#plain", chromedp.ByID))
			tab.Run(t, "go back", chromedp.NavigateBack())
			shows("")
			tab.NoConsoleErrors(t)
		})
	}
}
