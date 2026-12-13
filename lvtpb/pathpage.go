package lvtpb

import (
	"context"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Pages can sit in folders. A page's name is its path under Config.Pages
// without ".tmpl", and its route is "/" plus that name, so
// pages/shop/basket.tmpl serves /shop/basket. index.tmpl in a folder serves
// the folder: pages/shop/index.tmpl serves /shop.
//
// A folder or file named {name} is a path parameter, as in Go's ServeMux:
// pages/{shop}/orders/{order}.tmpl serves /bakery/orders/abc. The page's
// live queries read it as {:name} in their filter, bound as a parameter and
// never pasted into the filter, and templates read it as .Params.name:
//
//	"shop":   lvtpb.Query("shops").Filter("slug = {:shop}").Required(),
//	"orders": lvtpb.Query("orders").Filter("shop.slug = {:shop}"),
//
// A page at pages/{name}/index.tmpl serves every one-segment path, so the
// generic collection pages at /<collection> are then off; a collection still
// gets a page from a file named after it.

// walkPages lists the .tmpl files under fsys, in folders too, as page names.
// It skips the default pages at the top and every file or folder whose name
// starts with "_", which hold partials.
func walkPages(fsys fs.FS) ([]string, error) {
	var names []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), "_") && p != "." {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || path.Ext(p) != ".tmpl" {
			return nil
		}
		name := strings.TrimSuffix(p, ".tmpl")
		if !strings.Contains(name, "/") && isBuiltin(name) {
			return nil
		}
		names = append(names, name)
		return nil
	})
	return names, err
}

// placeholderNames matches the {:name} placeholders of a filter.
var placeholderNames = regexp.MustCompile(`\{:(\w+)\}`)

// placeholders binds an empty value to each {:name} in filter, so a query
// that reads a path parameter can be checked at start, when no path has one.
func placeholders(filter string) dbx.Params {
	params := dbx.Params{}
	for _, m := range placeholderNames.FindAllStringSubmatch(filter, -1) {
		params[m[1]] = ""
	}
	return params
}

// pageRoute is the route of a page name: "/" plus the name, without a last
// "index" segment in a folder.
func pageRoute(name string) string {
	if dir, last := path.Split(name); last == "index" && dir != "" {
		return "/" + strings.TrimSuffix(dir, "/")
	}
	return "/" + name
}

// pageParams are the path parameters of a page name, in order.
func pageParams(name string) []string {
	var params []string
	for _, seg := range strings.Split(name, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			params = append(params, strings.Trim(seg, "{}"))
		}
	}
	return params
}

// pageCollection is the collection a page lists under its own name: a page
// at the top named like a collection. Pages in folders list none.
func pageCollection(name string) string {
	if strings.ContainsAny(name, "/{") {
		return ""
	}
	return name
}

// takesEveryName reports whether a route matches every one-segment path,
// as "/{shop}" does.
func takesEveryName(route string) bool {
	seg := strings.TrimPrefix(route, "/")
	return !strings.Contains(seg, "/") && strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}")
}

// pathParams are the values of the page's path parameters in r, or nil
// when the page has none or there is no request.
func (p *Page) pathParams(r *http.Request) map[string]string {
	if len(p.params) == 0 || r == nil {
		return nil
	}
	values := make(map[string]string, len(p.params))
	for _, name := range p.params {
		values[name] = r.PathValue(name)
	}
	return values
}

// bind gives src the path parameter values as filter placeholders.
func bind(src source, values map[string]string) source {
	if len(values) == 0 {
		return src
	}
	params := dbx.Params{}
	for k, v := range values {
		params[k] = v
	}
	src.params = append(src.params, params)
	return src
}

// missingRequired reports whether a Required query of the page finds no row
// for the visitor of r, which makes the page a 404.
func (s *server) missingRequired(p *Page, r *http.Request) (bool, error) {
	values := p.pathParams(r)
	var auth *core.Record
	for _, src := range p.sources() {
		if !src.required {
			continue
		}
		if auth == nil {
			auth = s.visitor(r)
		}
		rows, err := s.find(bind(src, values), auth, 1)
		if err != nil {
			return false, err
		}
		if len(rows) == 0 {
			return true, nil
		}
	}
	return false, nil
}

// visitor is the signed-in user or guest of r, from its sign-in cookie, or
// nil.
func (s *server) visitor(r *http.Request) *core.Record {
	token := requestCookie(r, s.cfg.CookieName)
	if token == "" {
		return nil
	}
	id, err := s.lookupToken(r.Context(), token)
	if err != nil {
		return nil
	}
	return s.authRecord(id)
}

// startsWithParam reports whether a route's first segment is a path
// parameter, such as /{shop}/orders.
func startsWithParam(route string) bool {
	return strings.HasPrefix(route, "/{")
}

// innerRoutes are the routes that start with a path parameter. They live in
// a ServeMux of their own, behind one catch-all route in PocketBase's router.
type innerRoutes struct {
	mux    *http.ServeMux
	routes int
}

// dispatch carries the PocketBase event through the inner mux and the
// handler's error back out.
type dispatch struct {
	e   *core.RequestEvent
	err error
}

type dispatchKey struct{}

func newInnerRoutes() *innerRoutes {
	in := &innerRoutes{mux: http.NewServeMux()}
	// A path that no inner route matches is PocketBase's usual 404.
	in.mux.HandleFunc("/", func(_ http.ResponseWriter, r *http.Request) {
		d := r.Context().Value(dispatchKey{}).(*dispatch)
		d.err = d.e.NotFoundError("", nil)
	})
	return in
}

func (in *innerRoutes) add(route string, h func(*core.RequestEvent) error) {
	in.routes++
	in.mux.HandleFunc(route, func(_ http.ResponseWriter, r *http.Request) {
		d := r.Context().Value(dispatchKey{}).(*dispatch)
		d.e.Request = r // it carries the route's path values
		d.err = h(d.e)
	})
}

func (in *innerRoutes) empty() bool { return in.routes == 0 }

func (in *innerRoutes) serve(e *core.RequestEvent) error {
	d := &dispatch{e: e}
	in.mux.ServeHTTP(e.Response, e.Request.WithContext(context.WithValue(e.Request.Context(), dispatchKey{}, d)))
	return d.err
}
