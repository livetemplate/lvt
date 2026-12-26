//go:build browser

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	e2etest "github.com/livetemplate/lvt/testing"
)

const autocompleteApp = `package main

import (
	"log"
	"net/http"
	"os"

	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/components/autocomplete"
	_ "github.com/livetemplate/lvt/components/styles/tailwind"
)

type Controller struct{}

type State struct {
	City, Tag, Street, Home *autocomplete.Autocomplete
	Crew              *autocomplete.MultiAutocomplete
}

func (*Controller) Mount(State, *livetemplate.Context) (State, error) {
	towns := autocomplete.WithSuggestions([]autocomplete.Suggestion{{Value: "b", Label: "Berlin"}, {Value: "h", Label: "Hamburg"}})
	return State{
		City:   autocomplete.New("city", towns),
		Tag:    autocomplete.New("tag", towns, autocomplete.WithAllowCustom(true)),
		Street: autocomplete.New("street", towns),
		Home:   autocomplete.New("Home_Town", towns),
		Crew:   autocomplete.NewMulti("crew", towns),
	}, nil
}

// KeydownCity does not exist, because this app does not use the keyboard for it.
func (*Controller) QueryCity(s State, ctx *livetemplate.Context) (State, error) {
	s.City.SetQuery(ctx.GetString("value"))
	return s, nil
}

func (*Controller) SelectCity(s State, ctx *livetemplate.Context) (State, error) {
	s.City.SelectIndex(ctx.GetInt("index"))
	return s, nil
}

func (*Controller) Query_Home_Town(s State, ctx *livetemplate.Context) (State, error) {
	s.Home.SetQuery(ctx.GetString("value"))
	return s, nil
}

func (*Controller) Select_Home_Town(s State, ctx *livetemplate.Context) (State, error) {
	s.Home.SelectIndex(ctx.GetInt("index"))
	return s, nil
}

func (*Controller) QueryCrew(s State, ctx *livetemplate.Context) (State, error) {
	s.Crew.SetQuery(ctx.GetString("value"))
	return s, nil
}

func (*Controller) SelectMultiCrew(s State, ctx *livetemplate.Context) (State, error) {
	value := ctx.GetString("value")
	s.Crew.SelectMulti(autocomplete.Suggestion{Value: value, Label: value})
	return s, nil
}

func (*Controller) QueryTag(s State, ctx *livetemplate.Context) (State, error) {
	s.Tag.SetQuery(ctx.GetString("value"))
	return s, nil
}

func (*Controller) KeydownTag(s State, _ *livetemplate.Context) (State, error) {
	s.Tag.SelectHighlighted()
	return s, nil
}

func (*Controller) QueryStreet(s State, ctx *livetemplate.Context) (State, error) {
	s.Street.SetQuery(ctx.GetString("value"))
	return s, nil
}

func (*Controller) NextStreet(s State, _ *livetemplate.Context) (State, error) {
	s.Street.HighlightNext()
	return s, nil
}

func (*Controller) KeydownStreet(s State, _ *livetemplate.Context) (State, error) {
	s.Street.SelectHighlighted()
	return s, nil
}

func main() {
	t := livetemplate.Must(livetemplate.New("autocomplete", livetemplate.WithParseFiles("autocomplete.tmpl"), livetemplate.WithDevMode(true),
		livetemplate.WithComponentTemplates(autocomplete.Templates())))
	http.Handle("/", t.Handle(&Controller{}, livetemplate.AsState(&State{})))
	http.HandleFunc("/livetemplate-client.js", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, "livetemplate-client.js") })
	log.Fatal(http.ListenAndServe(":"+os.Getenv("PORT"), nil))
}
`

const autocompletePage = `<!DOCTYPE html>
<html><head><title>autocomplete</title>
<style>[data-autocomplete] { height: 12rem; } /* a list that closes moves no button away from the pointer */</style></head>
<body>
<p id="error">{{.lvt.Error "_general"}}</p>
{{template "lvt:autocomplete:default:v1" .City}} <p id="city">{{with .City.Selected}}{{.Label}}{{end}}</p>
{{template "lvt:autocomplete:default:v1" .Tag}} <p id="tag">{{with .Tag.Selected}}{{.Label}}{{end}}</p>
{{template "lvt:autocomplete:default:v1" .Street}} <p id="street">{{with .Street.Selected}}{{.Label}}{{end}}</p>
{{template "lvt:autocomplete:default:v1" .Home}} <p id="home">{{with .Home.Selected}}{{.Label}}{{end}}</p>
{{template "lvt:autocomplete:multi:v1" .Crew}} <p id="crew">{{range .Crew.SelectedItems}}{{.Label}}{{end}}</p>
<button name="next_street">Next</button>
<script src="/livetemplate-client.js"></script>
</body></html>
`

// TestAutocompleteKeys: typing sends no action for a key, so an app without such an action
// shows no error. Enter still chooses the custom value and the highlighted suggestion.
func TestAutocompleteKeys(t *testing.T) {
	appDir := createTestApp(t, t.TempDir(), "autocomplete", &AppOptions{Kit: "simple"})
	setupLocalClientLibrary(t, appDir)
	for name, text := range map[string]string{"main.go": autocompleteApp, "autocomplete.tmpl": autocompletePage} {
		if err := os.WriteFile(filepath.Join(appDir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	port := allocateTestPort()
	_ = buildAndRunNative(t, appDir, port)
	d := newRecordedTab(t, appDir)
	d.run(t, "open the page", chromedp.Navigate(e2etest.GetChromeTestURL(port)), e2etest.WaitForWebSocketReady(5*time.Second))

	typeIn := func(id, text string) {
		t.Helper()
		d.run(t, "type in "+id, chromedp.SendKeys(`[data-autocomplete=`+id+`] input`, text, chromedp.ByQuery))
	}
	waitText := func(selector, want string) {
		t.Helper()
		d.run(t, "wait for "+want, e2etest.WaitFor(`document.querySelector('`+selector+`').textContent.trim() === '`+want+`'`, 5*time.Second))
	}
	keyActions := func() (names []string) {
		for _, m := range d.ws.GetSent() {
			if name, _ := m.Parsed["action"].(string); strings.HasPrefix(name, "keydown_") {
				names = append(names, name)
			}
		}
		return names
	}

	typeIn("city", "Ber"+kb.ArrowDown+kb.Enter)
	d.run(t, "one suggestion", e2etest.WaitFor(`document.querySelectorAll('#suggestions_city [data-index]').length === 1`, 5*time.Second))
	typeIn("tag", "Bonn")
	typeIn("street", "Ham")
	d.run(t, "one suggestion", e2etest.WaitFor(`document.querySelectorAll('#suggestions_street [data-index]').length === 1`, 5*time.Second))
	if sent := keyActions(); len(sent) != 0 {
		t.Errorf("typing sent %v%s", sent, d.dump())
	}

	typeIn("tag", kb.Enter)
	waitText("#tag", "Bonn")
	d.run(t, "highlight", chromedp.Click(`[name=next_street]`, chromedp.ByQuery),
		e2etest.WaitFor(`!!document.querySelector('#suggestions_street [aria-selected=true]')`, 5*time.Second))
	typeIn("street", kb.Enter)
	waitText("#street", "Hamburg")
	typeIn("Home_Town", "Ber")
	d.run(t, "one suggestion", e2etest.WaitFor(`document.querySelectorAll('#suggestions_Home_Town [data-index]').length === 1`, 5*time.Second))
	for id, text := range map[string]string{"city": "#city", "Home_Town": "#home"} {
		field, list := `[data-autocomplete=`+id+`]`, `#suggestions_`+id
		for range 2 { // the second time, the list opens again
			d.run(t, "click", chromedp.Click(field+` input`, chromedp.ByQuery), chromedp.Click(list+` [data-index]`, chromedp.ByQuery))
			waitText(text, "Berlin")
			d.run(t, "wait for the answer", chromedp.Sleep(300*time.Millisecond))
			d.run(t, "the list closes", e2etest.WaitFor(`!document.querySelector('`+list+`').checkVisibility()`, 5*time.Second))
		}
	}

	typeIn("crew", "Ham")
	d.run(t, "click", e2etest.WaitFor(`document.querySelectorAll('[data-autocomplete=crew] [data-value]').length === 1`, 5*time.Second),
		chromedp.Click(`[data-autocomplete=crew] [data-value]`, chromedp.ByQuery))
	waitText("#crew", "h")

	if sent := strings.Join(keyActions(), " "); sent != "keydown_tag keydown_street" {
		t.Errorf("Enter sent %q%s", sent, d.dump())
	}
	waitText("#error", "")
}
