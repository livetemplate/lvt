package lvtpb

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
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

// checkRoutes refuses two pages on one route, such as shop.tmpl and
// shop/index.tmpl, which both serve /shop.
func checkRoutes(names []string) error {
	routeOf := map[string]string{}
	for _, name := range names {
		route := pageRoute(name)
		if other, ok := routeOf[route]; ok {
			return fmt.Errorf("pages %q and %q both serve %s", other, name, route)
		}
		routeOf[route] = name
	}
	return nil
}

// checkPagePlaceholders refuses a page whose live queries read a {:name}
// that the page's path does not have: the filter would only ever see "".
func checkPagePlaceholders(name string, ctrl any) error {
	pg, ok := ctrl.(pager)
	if !ok {
		return nil
	}
	params := pageParams(name)
	for q, def := range pg.lvtpbPage().queries {
		for p := range placeholders(def.filter) {
			if !slices.Contains(params, p) {
				return fmt.Errorf("page %q shows query %q, whose filter reads {:%s}, but the page's path has no {%s}", name, q, p, p)
			}
		}
	}
	return nil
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

// isParam reports whether a path segment is a parameter, such as {shop}.
func isParam(seg string) bool {
	return len(seg) > 2 && strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}")
}

// paramName is the form of a path parameter's name: the same as a filter
// placeholder's, so {shop} in a path is {:shop} in a filter.
var paramName = regexp.MustCompile(`^\w+$`)

// checkPageName refuses a page whose path parameters a filter could not
// read, such as {my-shop} or Go's {rest...}.
func checkPageName(name string) error {
	seen := map[string]bool{}
	for _, p := range pageParams(name) {
		if !paramName.MatchString(p) {
			return fmt.Errorf("page %q: the path parameter {%s} must be letters, digits and _ only", name, p)
		}
		if seen[p] {
			return fmt.Errorf("page %q: the path parameter {%s} appears twice", name, p)
		}
		seen[p] = true
	}
	return nil
}

// pageParams are the path parameters of a page name, in order.
func pageParams(name string) []string {
	var params []string
	for _, seg := range strings.Split(name, "/") {
		if isParam(seg) {
			params = append(params, strings.Trim(seg, "{}"))
		}
	}
	return params
}

// pageCollection is the collection a page lists under its own name: a page
// at the top named like a collection. Pages in folders list none.
func pageCollection(name string) string {
	if strings.Contains(name, "/") || isParam(name) {
		return ""
	}
	return name
}

// takesEveryName reports whether a route matches every one-segment path,
// as "/{shop}" does.
func takesEveryName(route string) bool {
	return startsWithParam(route) && strings.Count(route, "/") == 1
}

// pathParams are the values of the page's path parameters in r, or nil
// when the page has none or there is no request. A page's WebSocket connects
// on the page's own path, through the same route, so its values match the
// page load's.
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

// mountQuery is the query of the page that Mount runs for. On a WebSocket,
// core gives Mount that query as the context's data: the socket's address
// on connect, a link's new query on a navigate, and the latest of them on a
// remount. Over HTTP the data can be a posted form, so the query comes from
// the address. ctx.IsHTTP cannot tell the two apart: it is false in the
// Mount of a form post too.
func mountQuery(ctx *livetemplate.Context) url.Values {
	r := ctx.ConnectRequest()
	if r == nil {
		return nil
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return r.URL.Query()
	}
	var data map[string]any
	if err := ctx.Bind(&data); err != nil {
		slog.Warn("lvtpb: read the page's query", "error", err)
		return nil
	}
	return queryValues(data)
}

// queryValues is a query that core sends as data, where a repeated parameter
// is a list. Every value of a query is a string.
func queryValues(data map[string]any) url.Values {
	query := url.Values{}
	for name, v := range data {
		vs, ok := v.([]any)
		if !ok {
			vs = []any{v}
		}
		for _, v := range vs {
			if text, ok := v.(string); ok {
				query.Add(name, text)
			}
		}
	}
	return query
}

// firstValues are the first values of the parameters of query.
func firstValues(query url.Values) map[string]string {
	if len(query) == 0 {
		return nil
	}
	values := make(map[string]string, len(query))
	for name, vs := range query {
		values[name] = vs[0]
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
	src.params = append(slices.Clip(src.params), params) // never into a shared array
	return src
}

// missingRequired reports whether a Required query of the page finds no row
// for the visitor of r, which makes the request a 404. It checks every
// request, a page load, a posted action and the WebSocket upgrade, so a
// visitor who could not load the page cannot act on it either.
//
// TODO: a not-found error that Mount can return would let Mount answer the
// 404 from the rows it reads anyway, without this extra read.
func (s *server) missingRequired(p *Page, r *http.Request) (bool, error) {
	if !p.hasRequired() {
		return false, nil
	}
	id, err := s.auth.Identify(r)
	if err != nil {
		return false, err
	}
	auth, err := s.authRecord(id)
	if err != nil {
		return false, err
	}
	return s.requiredMissing(p, auth, p.pathParams(r))
}

// requiredMissing reports whether a Required query of the page finds no
// row for auth with the path values. A Required query whose collection does
// not exist has no source and counts as finding none: the check fails
// closed. This relies on sources() skipping a query only when its
// collection does not exist.
func (s *server) requiredMissing(p *Page, auth *core.Record, values map[string]string) (bool, error) {
	want, found := 0, 0
	for _, q := range p.queries {
		if q.required {
			want++
		}
	}
	for _, src := range p.sources() {
		if !src.required {
			continue
		}
		found++
		rows, err := s.find(bind(src, values), auth, 1)
		if err != nil {
			return false, err
		}
		if len(rows) == 0 {
			return true, nil
		}
	}
	return found < want, nil
}

// actionGuard checks the page's Required queries again before each action
// a client sends over the WebSocket, so a visitor who loses access while
// the page is open cannot act on it any more. An HTTP request was checked
// when it arrived (serve), so the guard passes it.
func (s *server) actionGuard(p *Page) func(*livetemplate.Context) error {
	return func(ctx *livetemplate.Context) error {
		if ctx.IsHTTP() {
			return nil
		}
		auth, err := s.pageUser(ctx)
		if err != nil {
			return err
		}
		missing, err := s.requiredMissing(p, auth, p.pathParams(ctx.ConnectRequest()))
		if err != nil { // fail closed: an error refuses the action, and the log says why
			s.app.Logger().Warn("lvtpb: check the page's required queries", "error", err)
			return livetemplate.ErrNotFound
		}
		if missing {
			return livetemplate.ErrNotFound
		}
		return nil
	}
}

// startsWithParam reports whether a route's first segment is a path
// parameter, such as /{shop}/orders.
func startsWithParam(route string) bool {
	first, _, _ := strings.Cut(strings.TrimPrefix(route, "/"), "/")
	return isParam(first)
}

// innerRoutes are the routes that start with a path parameter. They live in
// a ServeMux of their own, behind one catch-all route in PocketBase's router.
type innerRoutes struct {
	mux  *http.ServeMux
	used bool
}

// dispatch carries the PocketBase event through the inner mux and the
// handler's error back out.
type dispatch struct {
	e   *core.RequestEvent
	err error
}

type dispatchKey struct{}

// newInnerRoutes answers a path that no inner route matches with notFound.
func newInnerRoutes(notFound func(*core.RequestEvent) error) *innerRoutes {
	in := &innerRoutes{mux: http.NewServeMux()}
	in.mux.HandleFunc("/", func(_ http.ResponseWriter, r *http.Request) {
		d := r.Context().Value(dispatchKey{}).(*dispatch)
		d.err = notFound(d.e)
	})
	return in
}

// add registers route. Two pages whose routes clash, such as {a}/x and
// {b}/x, are an error rather than ServeMux's panic.
func (in *innerRoutes) add(route string, h func(*core.RequestEvent) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("lvtpb: route %s: %v", route, r)
		}
	}()
	in.used = true
	in.mux.HandleFunc(route, func(_ http.ResponseWriter, r *http.Request) {
		d := r.Context().Value(dispatchKey{}).(*dispatch)
		d.e.Request = r // it carries the route's path values
		d.err = h(d.e)
	})
	return nil
}

func (in *innerRoutes) empty() bool { return !in.used }

func (in *innerRoutes) serve(e *core.RequestEvent) error {
	d := &dispatch{e: e}
	in.mux.ServeHTTP(e.Response, e.Request.WithContext(context.WithValue(e.Request.Context(), dispatchKey{}, d)))
	return d.err
}
