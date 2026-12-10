package lvtpb

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/livetemplate/livetemplate"
)

// orderOf is the page's titles in the order it holds them.
func (p *testPage) orderOf() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, r := range p.rows {
		out = append(out, fmt.Sprint(r["title"]))
	}
	return strings.Join(out, " ")
}

// TestAudit_M4_A1_SortedInsertOrder: a new row lands in sort order in an
// open page whose query sorts. (M4 plan, A1)
func TestAudit_M4_A1_SortedInsertOrder(t *testing.T) {
	a := newAuditApp(t, "")
	for _, title := range []string{"b", "d"} {
		a.addTask(t, a.alice, title, "")
	}
	_, page := serveLive(t, a, source{name: "sorted", col: a.tasks, sort: "title"}, a.alice)
	if got := page.orderOf(); got != "b d" {
		t.Fatalf("first read: %q", got)
	}
	a.addTask(t, a.alice, "a", "")
	time.Sleep(300 * time.Millisecond)
	t.Logf("A1: after adding %q to a list sorted by title, the page holds %q", "a", page.orderOf())
	// A sorted list reads all its rows again on each change (recheck), so
	// the new row lands in sort order: the plan's suspicion was wrong.
	if got := page.orderOf(); got != "a b d" {
		t.Errorf("A1: the page holds %q, want the sorted %q", got, "a b d")
	}
}

// TestAudit_M4_A2_WindowDiff: a list read again in a new order, with a new
// row in the middle, becomes keyed range operations, not a full list.
// (M4 plan, A2)
func TestAudit_M4_A2_WindowDiff(t *testing.T) {
	tmpl, err := livetemplate.Must(livetemplate.New("window")).Parse(
		`<ul>{{range .Rows}}<li data-key="{{.ID}}">{{.Title}}</li>{{end}}</ul>`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ ID, Title string }
	render := func(rows ...row) string {
		var buf bytes.Buffer
		if err := tmpl.ExecuteUpdates(&buf, map[string]any{"Rows": rows}); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	var first bytes.Buffer
	if err := tmpl.Execute(&first, map[string]any{"Rows": []row{{"b", "b"}, {"d", "d"}}}); err != nil {
		t.Fatal(err)
	}
	render(row{"b", "b"}, row{"d", "d"})
	insert := render(row{"b", "b"}, row{"c", "c"}, row{"d", "d"})
	move := render(row{"d", "d"}, row{"b", "b"}, row{"c", "c"})
	t.Logf("A2 insert in the middle: %s", insert)
	t.Logf("A2 move to the top:     %s", move)
	for name, out := range map[string]string{"insert": insert, "move": move} {
		if strings.Contains(out, `"s":`) {
			t.Errorf("A2 %s resends statics: %s", name, out)
		}
	}
	if !strings.Contains(insert, `["i"`) && !strings.Contains(insert, `"i"`) {
		t.Errorf("A2: the insert is not an insert operation: %s", insert)
	}
}
