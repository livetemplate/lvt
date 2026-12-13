package lvtpb

import (
	"fmt"
	"testing"
	"testing/fstest"
)

// TestPathPage_Names: page files in folders become routes, {name} parts
// become parameters, index serves its folder, and partials and the default
// pages at the top are left out.
func TestPathPage_Names(t *testing.T) {
	fsys := fstest.MapFS{
		"tasks.tmpl":                 {},
		"signin.tmpl":                {}, // a default page
		"_nav.tmpl":                  {}, // a partial
		"_parts/row.tmpl":            {},
		"{shop}/index.tmpl":          {},
		"{shop}/orders/{order}.tmpl": {},
		"help/signin.tmpl":           {}, // not the default: it sits in a folder
		"notes.txt":                  {},
	}
	names, err := walkPages(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(names); got != "[help/signin tasks {shop}/index {shop}/orders/{order}]" {
		t.Fatalf("pages = %s", got)
	}
	for _, c := range []struct {
		name, route, params, collection string
		every, inner                    bool
	}{
		{"tasks", "/tasks", "[]", "tasks", false, false},
		{"help/signin", "/help/signin", "[]", "", false, false},
		{"{shop}/index", "/{shop}", "[shop]", "", true, true},
		{"{shop}/orders/{order}", "/{shop}/orders/{order}", "[shop order]", "", false, true},
	} {
		if got := pageRoute(c.name); got != c.route {
			t.Errorf("pageRoute(%q) = %q, want %q", c.name, got, c.route)
		}
		if got := fmt.Sprint(pageParams(c.name)); got != c.params {
			t.Errorf("pageParams(%q) = %s, want %s", c.name, got, c.params)
		}
		if got := pageCollection(c.name); got != c.collection {
			t.Errorf("pageCollection(%q) = %q, want %q", c.name, got, c.collection)
		}
		if got := takesEveryName(c.route); got != c.every {
			t.Errorf("takesEveryName(%q) = %v", c.route, got)
		}
		if got := startsWithParam(c.route); got != c.inner {
			t.Errorf("startsWithParam(%q) = %v", c.route, got)
		}
	}
}

// TestPathPage_Placeholders: the start-up check binds every {:name} of a
// filter, and nothing else.
func TestPathPage_Placeholders(t *testing.T) {
	got := placeholders("shop.slug = {:shop} && id = {:order} && note != '{x}'")
	if len(got) != 2 || got["shop"] != "" || got["order"] != "" {
		t.Fatalf("placeholders = %v, want shop and order", got)
	}
}
