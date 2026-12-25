//go:build browser

package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	e2etest "github.com/livetemplate/lvt/testing"
)

const hoverApp = `package main

import (
	"log"
	"net/http"
	"os"

	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/components/rating"
	_ "github.com/livetemplate/lvt/components/styles/tailwind"
	"github.com/livetemplate/lvt/components/tagsinput"
	"github.com/livetemplate/lvt/components/tooltip"
)

type Controller struct{}

type State struct {
	Hover, Focus, Click, Slow *tooltip.Tooltip
	Stars, Half, Fixed        *rating.Rating
	Tags, Last                *tagsinput.TagsInput
}

func (*Controller) Mount(State, *livetemplate.Context) (State, error) {
	text := tooltip.WithContent("Ends after 30 days")
	below := tooltip.WithPosition(tooltip.PositionBottom)
	return State{
		Hover: tooltip.New("hover", text, below, tooltip.WithLabel("Trial")),
		Focus: tooltip.New("focus", text, below, tooltip.WithTrigger(tooltip.TriggerFocus)),
		Click: tooltip.New("click", text, below, tooltip.WithTrigger(tooltip.TriggerClick)),
		Slow:  tooltip.New("slow", text, below, tooltip.WithDelay(600), tooltip.WithHideDelay(600)),
		Stars: rating.New("stars", rating.WithValue(4)),
		Half:  rating.New("half", rating.WithAllowHalf(true), rating.WithValue(2.5)),
		Fixed: rating.New("fixed", rating.WithReadonly(true), rating.WithValue(2)),
		Tags:  tagsinput.New("tags", tagsinput.WithTags("a", "b"), tagsinput.WithSuggestions("golang", "gopher")),
		Last:  tagsinput.New("last", tagsinput.WithTags("a"), tagsinput.WithMaxTags(2), tagsinput.WithSuggestions("golang", "gopher")),
	}, nil
}

func (*Controller) ToggleClick(s State, _ *livetemplate.Context) (State, error) {
	s.Click.Toggle()
	return s, nil
}

func (*Controller) ClickStars(s State, ctx *livetemplate.Context) (State, error) {
	s.Stars.Click(ctx.GetInt("star"))
	return s, nil
}

func (*Controller) InputTagTags(s State, ctx *livetemplate.Context) (State, error) {
	s.Tags.SetInput(ctx.GetString("value"))
	return s, nil
}

func (*Controller) KeydownTagTags(s State, _ *livetemplate.Context) (State, error) {
	return s, nil
}

func (*Controller) SelectSuggestionTags(s State, ctx *livetemplate.Context) (State, error) {
	s.Tags.AddTag(ctx.GetString("value"))
	return s, nil
}

func (*Controller) RemoveTagTags(s State, ctx *livetemplate.Context) (State, error) {
	s.Tags.RemoveTag(ctx.GetString("value"))
	return s, nil
}

func (*Controller) InputTagLast(s State, ctx *livetemplate.Context) (State, error) {
	s.Last.SetInput(ctx.GetString("value"))
	return s, nil
}

func (*Controller) KeydownTagLast(s State, _ *livetemplate.Context) (State, error) {
	return s, nil
}

func (*Controller) SelectSuggestionLast(s State, ctx *livetemplate.Context) (State, error) {
	s.Last.AddTag(ctx.GetString("value"))
	return s, nil
}

func (*Controller) RemoveTagLast(s State, ctx *livetemplate.Context) (State, error) {
	s.Last.RemoveTag(ctx.GetString("value"))
	return s, nil
}

func main() {
	t := livetemplate.Must(livetemplate.New("hover", livetemplate.WithParseFiles("hover.tmpl"), livetemplate.WithDevMode(true),
		livetemplate.WithComponentTemplates(tooltip.Templates(), rating.Templates(), tagsinput.Templates())))
	http.Handle("/", t.Handle(&Controller{}, livetemplate.AsState(&State{})))
	http.HandleFunc("/livetemplate-client.js", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, "livetemplate-client.js") })
	log.Fatal(http.ListenAndServe(":"+os.Getenv("PORT"), nil))
}
`

const hoverPage = `<!DOCTYPE html>
<html><head><title>hover</title><script src="https://cdn.jsdelivr.net/npm/@tailwindcss/browser@4"></script></head>
<body>
<div style="display:grid; gap:4rem; justify-items:start; padding:4rem">
{{template "lvt:tooltip:default:v1" .Hover}}
{{template "lvt:tooltip:default:v1" .Focus}}
{{template "lvt:tooltip:default:v1" .Slow}}
{{template "lvt:tooltip:default:v1" .Click}}
{{template "lvt:rating:default:v1" .Stars}}
{{template "lvt:rating:default:v1" .Half}}
{{template "lvt:rating:default:v1" .Fixed}}
{{template "lvt:tagsinput:default:v1" .Tags}}
{{template "lvt:tagsinput:default:v1" .Last}}
</div>
<script src="/livetemplate-client.js"></script>
</body></html>
`

// TestComponentsHoverAndFocus: a tooltip, a rating and a tags input react to
// the pointer and to the focus in the browser, and the server gets no message.
func TestComponentsHoverAndFocus(t *testing.T) {
	appDir := createTestApp(t, t.TempDir(), "hover", &AppOptions{Kit: "simple"})
	setupLocalClientLibrary(t, appDir)
	for name, text := range map[string]string{"main.go": hoverApp, "hover.tmpl": hoverPage} {
		if err := os.WriteFile(filepath.Join(appDir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	port := allocateTestPort()
	_ = buildAndRunNative(t, appDir, port)
	d := newRecordedTab(t, appDir)
	d.run(t, "open the page",
		e2etest.ServeCDNFromCache(d.ctx),
		chromedp.Navigate(e2etest.GetChromeTestURL(port)),
		e2etest.WaitForWebSocketReady(5*time.Second),
		e2etest.WaitFor(`getComputedStyle(document.querySelector('[data-tooltip=hover]')).position === 'relative'`, 5*time.Second))

	eval := func(js string) (v any) {
		t.Helper()
		d.run(t, js, chromedp.Evaluate(js, &v))
		return v
	}
	middle := func(js string) (x, y float64) {
		t.Helper()
		p := eval(`(e => {
			e.scrollIntoView({block: 'nearest'});
			const r = e.getBoundingClientRect();
			return [r.x + r.width/2, r.y + r.height/2];
		})(` + js + `)`).([]any)
		return p[0].(float64), p[1].(float64)
	}
	// point moves the real pointer to the middle of an element.
	point := func(js string) {
		t.Helper()
		x, y := middle(js)
		d.run(t, "move the pointer", chromedp.MouseEvent(input.MouseMoved, x, y))
	}
	away := func() {
		t.Helper()
		d.run(t, "move the pointer away", chromedp.MouseEvent(input.MouseMoved, 1, 1))
	}
	panel := func(id string) string {
		return `document.querySelector('[data-tooltip=` + id + `] [role=tooltip]')`
	}
	trigger := func(id string) string {
		return `document.querySelector('[data-tooltip=` + id + `] button')`
	}
	shown := func(id string, want bool, when string) {
		t.Helper()
		if got := eval(`(p => !!p && p.checkVisibility({visibilityProperty: true}))(` + panel(id) + `)`); got != want {
			t.Errorf("%s: the tooltip %s is visible: %v, want %v%s", when, id, got, want, d.dump())
		}
	}
	frames := func() int {
		n := 0
		for _, m := range d.ws.GetSent() {
			if m.Parsed["action"] != nil {
				n++
			}
		}
		return n
	}

	shown("hover", false, "at the start")
	point(trigger("hover"))
	shown("hover", true, "with the pointer on the trigger")
	gap := eval(`((a, b) => [a.x + a.width/2, (a.bottom + b.top)/2, b.top - a.bottom])(` + trigger("hover") + `.getBoundingClientRect(), ` + panel("hover") + `.getBoundingClientRect())`).([]any)
	if gap[2].(float64) <= 0 {
		t.Errorf("no gap to test between the trigger and the tooltip: %v", gap)
	}
	d.run(t, "move the pointer into the gap", chromedp.MouseEvent(input.MouseMoved, gap[0].(float64), gap[1].(float64)))
	shown("hover", true, "with the pointer between the trigger and the tooltip")
	point(panel("hover"))
	shown("hover", true, "with the pointer on the tooltip")
	away()
	shown("hover", false, "with the pointer away")
	point(trigger("focus"))
	shown("focus", false, "with the pointer on the trigger")
	away()

	d.run(t, "Tab", chromedp.KeyEvent(kb.Tab))
	shown("hover", true, "with the keyboard focus")
	d.run(t, "Escape", chromedp.KeyEvent(kb.Escape))
	shown("hover", false, "after Escape")
	d.run(t, "Tab", chromedp.KeyEvent(kb.Tab))
	shown("hover", false, "with the focus on the next trigger")
	shown("focus", true, "with the keyboard focus")
	d.run(t, "Shift+Tab", chromedp.KeyEvent(kb.Tab, chromedp.KeyModifiers(input.ModifierShift)))
	shown("hover", true, "with the focus back after Escape")
	eval(`document.activeElement.blur()`)

	point(trigger("slow"))
	shown("slow", false, "before the delay")
	d.run(t, "the delay", e2etest.WaitFor(panel("slow")+`.checkVisibility({visibilityProperty: true})`, 5*time.Second))
	away()
	shown("slow", true, "before the delay to hide")
	d.run(t, "the delay to hide", e2etest.WaitFor(`!`+panel("slow")+`.checkVisibility({visibilityProperty: true})`, 5*time.Second))

	// A screen reader gets the name and the text also while the tooltip is hidden.
	d.run(t, "read the accessibility tree", chromedp.QueryAfter(`[data-tooltip=hover] button`, readAX(t, "Trial", "Ends after 30 days"), chromedp.ByQuery))

	// filled gives for each star "1" for the active color, "0" for the empty
	// color, and "h" for a star with a half in each color.
	filled := func(id string) string {
		return eval(`[...document.querySelectorAll('[data-rating=` + id + `] > :last-child > span')].map(star => {
			const colors = [...star.querySelectorAll('span')].filter(s => !s.children.length).map(s => getComputedStyle(s).color !== getComputedStyle(star).color);
			return colors.every(Boolean) ? '1' : colors.some(Boolean) ? 'h' : '0';
		}).join('')`).(string)
	}
	star := func(id string, n int) string {
		return fmt.Sprintf(`document.querySelectorAll('[data-rating=%s] > :last-child > span')[%d]`, id, n-1)
	}
	for _, c := range []struct {
		id    string
		hover int
		want  string
	}{
		{"stars", 0, "11110"}, {"stars", 2, "11000"}, {"stars", 5, "11111"},
		{"half", 0, "11h00"}, {"half", 1, "10000"}, {"half", 3, "11100"}, {"half", 4, "11110"},
		{"fixed", 0, "11000"}, {"fixed", 4, "11000"},
	} {
		away()
		if c.hover > 0 {
			point(star(c.id, c.hover))
		}
		if got := filled(c.id); got != c.want {
			t.Errorf("rating %s with the pointer on star %d: %s, want %s%s", c.id, c.hover, got, c.want, d.dump())
		}
	}
	away()
	d.run(t, "focus the tags input", chromedp.Focus(`[data-tagsinput=tags] input`, chromedp.ByQuery))
	eval(`document.activeElement.blur()`)

	if n := frames(); n != 0 {
		t.Errorf("hover and focus sent %d messages%s", n, d.dump())
	}

	click := func(js string) {
		t.Helper()
		x, y := middle(js)
		d.run(t, "click", chromedp.MouseClickXY(x, y))
	}
	click(star("stars", 2))
	away()
	d.run(t, "a click on star 2", e2etest.WaitFor(`!!`+star("stars", 3)+`.querySelector('[data-rating-fill=empty]')`, 5*time.Second))
	if got := filled("stars"); got != "11000" {
		t.Errorf("after a click on star 2: %s, want 11000", got)
	}
	click(trigger("click"))
	d.run(t, "a click on the trigger", e2etest.WaitFor(panel("click")+`.checkVisibility()`, 5*time.Second))
	if !d.sentAction("click_stars") || !d.sentAction("toggle_click") {
		t.Errorf("a click sent no message%s", d.dump())
	}

	click(trigger("hover"))
	shown("hover", true, "after a click, with the pointer on the trigger")
	away()
	shown("hover", false, "after a click, with the pointer away")
	click(trigger("focus"))
	away()
	shown("focus", true, "with the focus after a click")

	const field = `[data-tagsinput=tags] input`
	suggestions := `[...document.querySelectorAll('[data-tagsinput] [data-tagsinput-suggestions] [data-value]')].filter(e => e.checkVisibility()).map(e => e.dataset.value).join()`
	tags := func(id string) string {
		return `[...document.querySelectorAll('[data-tagsinput=` + id + `] button')].map(e => e.dataset.value).join()`
	}
	d.run(t, "type a tag", chromedp.SendKeys(field, "go", chromedp.ByQuery),
		e2etest.WaitFor(suggestions+` === 'golang,gopher'`, 5*time.Second))
	eval(`document.activeElement.blur()`)
	if got := eval(suggestions); got != "" {
		t.Errorf("the suggestions %v show without the focus", got)
	}
	d.run(t, "focus the tags input", chromedp.Focus(field, chromedp.ByQuery))
	if got := eval(suggestions); got != "golang,gopher" {
		t.Errorf("with the focus back, the suggestions are %q", got)
	}
	click(`document.querySelector('[data-tagsinput=tags] [data-value=gopher]')`)
	d.run(t, "a click on a suggestion", e2etest.WaitFor(tags("tags")+` === 'a,b,gopher'`, 5*time.Second))
	if eval(`document.activeElement === document.querySelector('`+field+`')`) != true {
		t.Errorf("after a click on a suggestion, the focus is on %v", eval(`document.activeElement.outerHTML`))
	}

	// The last tag takes the input away. Enter then deletes no tag.
	d.run(t, "type the last tag", chromedp.SendKeys(`[data-tagsinput=last] input`, "go", chromedp.ByQuery),
		e2etest.WaitFor(suggestions+` === 'golang,gopher'`, 5*time.Second))
	click(`document.querySelector('[data-tagsinput=last] [data-value=gopher]')`)
	d.run(t, "add the last tag", e2etest.WaitFor(tags("last")+` === 'a,gopher' && !document.querySelector('[data-tagsinput=last] input')`, 5*time.Second),
		chromedp.KeyEvent(kb.Enter))
	if d.sentAction("remove_tag_tags") || d.sentAction("remove_tag_last") {
		t.Errorf("Enter after a click on a suggestion deleted a tag%s", d.dump())
	}
	click(`document.querySelector('[data-tagsinput=last] [data-value=a]')`)
	d.run(t, "remove a tag", e2etest.WaitFor(tags("last")+` === 'gopher'`, 5*time.Second))

	if d.console.HasErrors() {
		t.Errorf("the console has an error%s", d.dump())
	}
}

// readAX checks the name and the description of a control as a screen reader gets them.
func readAX(t *testing.T, name, description string) func(context.Context, runtime.ExecutionContextID, ...*cdp.Node) error {
	return func(ctx context.Context, _ runtime.ExecutionContextID, nodes ...*cdp.Node) error {
		ax, err := accessibility.GetPartialAXTree().WithNodeID(nodes[0].NodeID).WithFetchRelatives(false).Do(ctx)
		if err != nil {
			return err
		}
		got := fmt.Sprintf("%s %s %s", ax[0].Role.Value, ax[0].Name.Value, ax[0].Description.Value)
		if want := fmt.Sprintf(`"button" %q %q`, name, description); got != want {
			t.Errorf("the control is %s, want %s", got, want)
		}
		return nil
	}
}
