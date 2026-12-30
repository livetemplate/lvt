package lvtpb

import (
	"fmt"
	"testing"
	"testing/fstest"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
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

// TestPathPage_BadNames: a parameter a filter cannot read, and two pages
// whose routes clash, are errors at start, not panics.
func TestPathPage_BadNames(t *testing.T) {
	for name, bad := range map[string]bool{
		"{shop}/index": false, "{shop_2}/x": false,
		"{my-shop}/index": true, "{rest...}/x": true, "{a}/x/{a}": true,
	} {
		if err := checkPageName(name); (err != nil) != bad {
			t.Errorf("checkPageName(%q) = %v", name, err)
		}
	}
	in := newInnerRoutes(func(e *core.RequestEvent) error { return e.NotFoundError("", nil) })
	noop := func(*core.RequestEvent) error { return nil }
	if err := in.add("/{a}/x", noop); err != nil {
		t.Fatal(err)
	}
	if err := in.add("/{b}/x", noop); err == nil {
		t.Error("two clashing routes registered without an error")
	}
}

// TestPathPage_BindDoesNotAlias: binding values to a copy of a source never
// writes into the original's params.
func TestPathPage_BindDoesNotAlias(t *testing.T) {
	src := source{params: make([]dbx.Params, 1, 4)}
	a := bind(src, map[string]string{"shop": "a"})
	b := bind(src, map[string]string{"shop": "b"})
	if a.params[1]["shop"] != "a" || b.params[1]["shop"] != "b" {
		t.Fatalf("bind aliased: %v %v", a.params, b.params)
	}
}

// TestPathPage_PlaceholderNeedsParam: a page that shows a query reading
// {:shop} must have {shop} in its path.
func TestPathPage_PlaceholderNeedsParam(t *testing.T) {
	q := map[string]*QueryDef{"shop": Query("shops").Filter("slug = {:shop}")}
	if err := checkPagePlaceholders("{shop}/index", &Page{pageBase{queries: q}}); err != nil {
		t.Errorf("a page with {shop}: %v", err)
	}
	if err := checkPagePlaceholders("shops", &Page{pageBase{queries: q}}); err == nil {
		t.Error("a page without {shop} passed")
	}
}

// TestPathPage_OneRouteOnePage: two pages on one route are an error.
func TestPathPage_OneRouteOnePage(t *testing.T) {
	if err := checkRoutes([]string{"shop", "shop/orders", "{shop}/index"}); err != nil {
		t.Errorf("distinct routes: %v", err)
	}
	if err := checkRoutes([]string{"shop", "shop/index"}); err == nil {
		t.Error("shop and shop/index both serve /shop, with no error")
	}
}
