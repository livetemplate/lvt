//go:build http

package e2e

import (
	"bytes"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/components"
	"github.com/livetemplate/lvt/components/breadcrumbs"
	"github.com/livetemplate/lvt/components/datatable"
	_ "github.com/livetemplate/lvt/components/styles/tailwind"
	"github.com/livetemplate/lvt/components/timeline"
)

// TestComponentFuncs changes one item of a component whose template calls
// functions of its own. The update must hold only the change, and not the full
// HTML of the component.
func TestComponentFuncs(t *testing.T) {
	const items = 50
	for name, make := range map[string]func(changed string) any{
		"datatable": func(changed string) any {
			rows := []datatable.Row{}
			for i := range items {
				rows = append(rows, datatable.Row{ID: fmt.Sprint("r", i), Data: map[string]any{"name": fmt.Sprint("name ", i)}})
			}
			rows[7].Data["name"] = changed
			return datatable.New("table", datatable.WithColumns([]datatable.Column{{ID: "name", Label: "Name"}}),
				datatable.WithRows(rows), datatable.WithPageSize(items))
		},
		"breadcrumbs": func(changed string) any {
			list := []*breadcrumbs.BreadcrumbItem{}
			for i := range items {
				label := fmt.Sprint("page ", i)
				if i == 7 {
					label = changed
				}
				list = append(list, breadcrumbs.NewItem(fmt.Sprint("b", i), breadcrumbs.WithItemLabel(label), breadcrumbs.WithItemHref("/p")))
			}
			return breadcrumbs.New("crumbs", breadcrumbs.WithItems(list...))
		},
		"timeline": func(changed string) any {
			list := []*timeline.TimelineItem{}
			for i := range items {
				title := fmt.Sprint("step ", i)
				if i == 7 {
					title = changed
				}
				list = append(list, timeline.NewItem(fmt.Sprint("t", i), timeline.WithItemTitle(title)))
			}
			return timeline.New("steps", timeline.WithItems(list...))
		},
	} {
		t.Run(name, func(t *testing.T) {
			tmpl, err := livetemplate.New("page", livetemplate.WithComponentTemplates(components.All()...),
				livetemplate.WithParseFS(pageFS(fmt.Sprintf(`<main>{{template "lvt:%s:default:v1" .C}}</main>`, name)), "page.tmpl"))
			if err != nil {
				t.Fatal(err)
			}
			page := tmpl.NewPage()
			update := func(changed string) string {
				t.Helper()
				var b bytes.Buffer
				if err := page.Update(&b, map[string]any{"C": make(changed)}); err != nil {
					t.Fatal(err)
				}
				return b.String()
			}
			full := update("before")
			small := update("after")
			t.Logf("the full component has %d bytes, and the change %d", len(full), len(small))
			if !bytes.Contains([]byte(small), []byte("after")) || len(small) >= 1024 || len(full) < 5*len(small) {
				t.Errorf("the change is %.2000s", small)
			}
		})
	}
}

func pageFS(text string) fstest.MapFS {
	return fstest.MapFS{"page.tmpl": {Data: []byte(text)}}
}
