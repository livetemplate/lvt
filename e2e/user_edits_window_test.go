//go:build browser

package e2e_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// TestUserEditsInAWindow: what the browser opens in a window of its own, and a change of
// the tab. A headless Chrome has neither.
func TestUserEditsInAWindow(t *testing.T) {
	if os.Getenv(chromeWithWindow) == "" {
		t.Skipf("set %s to the path of a Chrome, and DISPLAY to a display with a window manager and xdotool", chromeWithWindow)
	}
	const html = `<p class="{{.V.class}}">{{.V.list}}</p>{{if .Is "more" "true"}}<b>more</b>{{end}}
<input name="note" class="{{.V.class}}" value="{{.V.note}}" list="all" autocomplete="off"><datalist id="all"><option value="apple"><option value="avocado"></datalist>
<select name="size" class="{{.V.class}}"><option>S</option><option>M</option><option>L</option></select>
<input type="date" name="day" class="{{.V.class}}" value="{{.V.day}}">
<input name="area" value="{{.V.area}}" lvt-on:input="save">`
	open := openEdits(t, `const wrong = [], isOpen = (name) => field(name).matches(":open");
const change = async () => { await push({list: "one"}); await push({class: "b", list: "two"}); await push({more: true}); is(wrong, "the text", $("p").textContent, "two"); };`, editPage{html: html})
	press := func(keys ...string) chromedp.Action { // keys of the display, because those of chromedp do not reach a list
		return chromedp.ActionFunc(func(context.Context) error {
			for _, key := range keys {
				if out, err := exec.Command("xdotool", "key", key).CombinedOutput(); err != nil {
					return fmt.Errorf("xdotool: %w: %s", err, out)
				}
				time.Sleep(100 * time.Millisecond)
			}
			return nil
		})
	}
	newTab := chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := target.CreateTarget("about:blank").Do(cdp.WithExecutor(ctx, chromedp.FromContext(ctx).Browser))
		return err
	})
	for _, c := range []struct {
		name  string
		steps []any // a string is a script
	}{
		{"an open select", []any{
			`field("size").focus();`, press("alt+Down"), `await until(() => isOpen("size"), "list"); await change(); is(wrong, "the list is open", isOpen("size"), true);`,
			press("Down", "Return"), `await until(() => shows("size") === "M" && !isOpen("size"), "choice");`,
		}},
		{"an open date picker", []any{
			`field("day").focus();`, press("alt+Down"), `await until(() => isOpen("day"), "picker"); await change(); is(wrong, "the picker is open", isOpen("day"), true);`,
			press("Return"), `await until(() => shows("day") !== "" && !isOpen("day"), "date");`,
		}},
		{"an open list of suggestions", []any{
			`field("note").focus();`, press("a"), `await sleep(700); await change(); is(wrong, "note", shows("note"), "a");`,
			press("Down", "Return"), `await until(() => shows("note") === "apple", "suggestion in the field"); await push({class: "c"}); is(wrong, "note", shows("note"), "apple");`,
		}},
		{"a change of the tab", []any{
			`await plan({Save: "clean"}); field("area").focus();`, chromedp.KeyEvent(" ab"),
			`await until(() => field("area").defaultValue === "AB", "answer"); is(wrong, "area", shows("area"), " ab");`,
			newTab, `await until(() => document.hidden && !document.hasFocus(), "change of the tab"); await push({list: "one"}); is(wrong, "area in the other tab", shows("area"), " ab");`,
			page.BringToFront(), `await until(() => document.hasFocus(), "tab"); is(wrong, "area after it", shows("area"), " ab");
			 field("note").focus(); is(wrong, "area after the user left", shows("area"), "AB");`,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tab := open(t, 0)
			tab.Run(t, "show the tab", page.BringToFront())
			for _, s := range c.steps {
				if action, ok := s.(chromedp.Action); ok {
					tab.Run(t, "input", action)
				} else {
					problems(t, tab, `(async () => { wrong.length = 0; `+s.(string)+` return wrong; })()`)
				}
			}
			tab.NoConsoleErrors(t)
		})
	}
}
