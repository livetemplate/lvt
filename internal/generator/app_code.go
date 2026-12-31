package generator

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/constant"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// App is the code of an app, as lvt reads it to add routes and to say who can open them.
//
// lvt knows an app whose routes stand in main() as lvt writes them: one mux, one server, and
// each route a line of its own with a constant path. It marks these places as known. Each
// other use of a mux, a route or a server makes the app unknown. lvt then changes nothing in
// main.go, and says nothing about who can open a page.
type App struct {
	root    string
	module  string // "" if there is no go.mod
	unknown error  // the first thing that lvt does not know
	signIn  *SignIn

	fset   *token.FileSet
	files  []*goFile // package main; main.go is the first
	pkg    *types.Package
	info   *types.Info
	values map[types.Object][]ast.Expr // of a variable of package main; nil: lvt cannot tell

	main     *ast.FuncDecl
	known    map[ast.Node]bool     // the places where lvt accepts a mux, a route, a server or a page
	muxes    map[types.Object]bool // the variables with a mux
	mux      types.Object          // the served one; nil: http.DefaultServeMux
	served   bool                  // lvt found the server and its mux
	server   token.Pos
	routes   []route
	pages    []Page
	login    bool   // the sign-in has its route
	homeUser string // a test that calls the handler of the home page
}

type goFile struct {
	path string
	src  []byte
	ast  *ast.File
}

type route struct {
	path string
	call *ast.CallExpr // mux.Handle(path, handler)
}

// ReadApp reads the code of an app.
func ReadApp(root string) *App {
	a := &App{root: root, module: modulePath(root), fset: token.NewFileSet(), known: map[ast.Node]bool{}, muxes: map[types.Object]bool{}}
	// The imports are empty packages, so go/types finds errors. It still finds each name in
	// its scope, and the text constants.
	a.info = &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}}
	var authErr error
	a.signIn, authErr = a.readSignIn()
	a.unknown = a.readMain()
	for _, read := range []func() error{a.readServer, a.readRoutes, a.readModule, func() error { return authErr }} {
		if a.unknown == nil {
			a.unknown = read()
		}
	}
	if a.unknown == nil && a.signIn != nil && !a.login {
		a.unknown = fmt.Errorf("%s has no route for the login", a.rel(a.files[0].path))
	}
	return a
}

// Unknown says why lvt does not know the routes of the app, or nil.
func (a *App) Unknown() error { return a.unknown }

// HasSignIn reports whether the app has the sign-in of lvt gen auth.
func (a *App) HasSignIn() bool { return a.signIn != nil }

func (a *App) readMain() error {
	mainGo := findMainGo(a.root)
	if mainGo == "" {
		return errors.New("the app has no cmd/*/main.go")
	}
	programs, _ := filepath.Glob(filepath.Join(a.root, "cmd", "*", "main.go"))
	if withPlace := slices.DeleteFunc(slices.Clone(programs), func(p string) bool {
		src, _ := os.ReadFile(p)
		return !strings.Contains(string(src), todo)
	}); len(programs) > 1 && len(withPlace) != 1 {
		return fmt.Errorf("lvt cannot tell which program in cmd has the pages: %d of them have the line \"%s\"", len(withPlace), todo)
	}
	dir := filepath.Dir(mainGo)
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return err
	}
	slices.SortStableFunc(paths, func(x, y string) int { // main.go first
		return strings.Compare(strings.TrimPrefix(x, mainGo), strings.TrimPrefix(y, mainGo))
	})
	var files []*ast.File
	for _, p := range paths {
		name := filepath.Base(p)
		if ok, err := build.Default.MatchFile(dir, name); p != mainGo && (strings.HasSuffix(name, "_test.go") || err != nil || !ok) {
			continue // readModule reads it
		}
		file, err := a.parse(p)
		if err != nil {
			return err
		}
		a.files = append(a.files, file)
		files = append(files, file.ast)
	}
	a.pkg = a.check(files)
	a.values = map[types.Object][]ast.Expr{}
	for _, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "main" {
				a.main = fn
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				a.set(n.Lhs, n.Rhs)
			case *ast.ValueSpec:
				for _, name := range n.Names {
					a.set([]ast.Expr{name}, n.Values)
				}
			}
			return true
		})
	}
	if a.main == nil || a.main.Body == nil {
		return fmt.Errorf("%s has no function main", a.rel(mainGo))
	}
	return nil
}

func (a *App) parse(p string) (*goFile, error) {
	src, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("lvt cannot read %s", a.rel(p))
	}
	file, err := parser.ParseFile(a.fset, p, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil && len(src) > 0 {
		err = err.(scanner.ErrorList)[0]
	}
	if err != nil {
		return nil, fmt.Errorf("lvt cannot read %s: %w", a.rel(p), err)
	}
	return &goFile{path: p, src: src, ast: file}, nil
}

func (a *App) check(files []*ast.File) *types.Package {
	conf := types.Config{Importer: a, Error: func(error) {}}
	pkg, _ := conf.Check("main", a.fset, files, a.info)
	return pkg
}

// Import gives an empty package with the correct name. It is for go/types.
func (a *App) Import(importPath string) (*types.Package, error) {
	name := path.Base(importPath)
	if dir := a.localDir(importPath); dir != "" {
		if files, _ := filepath.Glob(filepath.Join(dir, "*.go")); len(files) > 0 {
			if file, err := parser.ParseFile(token.NewFileSet(), files[0], nil, parser.PackageClauseOnly); err == nil {
				name = strings.TrimSuffix(file.Name.Name, "_test")
			}
		}
	}
	pkg := types.NewPackage(importPath, name)
	pkg.MarkComplete()
	return pkg, nil
}

// localDir is the folder of a package of this app, or "" for a different one.
func (a *App) localDir(importPath string) string {
	module := a.module
	if module == "" { // the name of the module is then the first part of the path
		module, _, _ = strings.Cut(importPath, "/")
	}
	rest, inModule := strings.CutPrefix(importPath, module+"/")
	if !inModule {
		return ""
	}
	dir := filepath.Join(a.root, filepath.FromSlash(rest))
	if info, err := os.Stat(dir); err == nil && !info.IsDir() || a.module == "" && err != nil {
		return ""
	}
	return dir
}

// set remembers what the variables on the left get.
func (a *App) set(left, right []ast.Expr) {
	for i, x := range left {
		id, ok := x.(*ast.Ident)
		if !ok {
			continue
		}
		var value ast.Expr
		if len(left) == len(right) {
			value = right[i]
		}
		if obj := a.info.ObjectOf(id); obj != nil {
			a.values[obj] = append(a.values[obj], value)
		}
	}
}

// at says where n stands, for a person who looks for it.
func (a *App) at(n ast.Node, text string) error {
	pos := a.fset.Position(n.Pos())
	return fmt.Errorf("%s:%d %s", a.rel(pos.Filename), pos.Line, text)
}

// imported is the path of the package that x names, or "".
func (a *App) imported(x ast.Expr) string {
	if id, ok := x.(*ast.Ident); ok {
		if name, ok := a.info.Uses[id].(*types.PkgName); ok {
			return name.Imported().Path()
		}
	}
	return ""
}

// isHTTP reports whether x is a name of the package net/http.
func (a *App) isHTTP(x ast.Expr, names ...string) bool {
	sel, ok := x.(*ast.SelectorExpr)
	return ok && slices.Contains(names, sel.Sel.Name) && a.imported(sel.X) == "net/http"
}

// inApp reports whether importPath is a page package of the app: app/<name>.
func (a *App) inApp(importPath string) bool {
	return strings.HasPrefix(a.localDir(importPath), filepath.Join(a.root, "app")+string(filepath.Separator))
}

func (a *App) isAuth(importPath string) bool {
	return a.localDir(importPath) == filepath.Join(a.root, "app", "auth")
}

// readServer finds the one server in main() and its mux. The mux is http.DefaultServeMux or
// a variable of main().
func (a *App) readServer() error {
	scope := a.pkg.Scope().Innermost(a.main.Body.Lbrace + 1)
	for obj, values := range a.values {
		if call, ok := values[0].(*ast.CallExpr); ok && len(values) == 1 && obj.Parent() == scope && a.isHTTP(call.Fun, "NewServeMux") {
			a.muxes[obj], a.known[call.Fun] = true, true
		}
	}
	var handlers []ast.Expr
	var err error
	found := func(n, name ast.Node, handler ast.Expr) {
		a.known[name], a.server = true, n.Pos()
		if handlers = append(handlers, handler); len(handlers) > 1 {
			err = cmp.Or(err, a.at(n, "is a second server"))
		}
	}
	ast.Inspect(a.main, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if a.isHTTP(n.Type, "Server") {
				var handler ast.Expr
				for _, elt := range n.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok && types.ExprString(kv.Key) == "Handler" {
						handler = kv.Value
					}
				}
				found(n, n.Type, handler)
			}
		case *ast.CallExpr:
			for name, i := range map[string]int{"ListenAndServe": 1, "Serve": 1, "ServeTLS": 1, "ListenAndServeTLS": 3} {
				if a.isHTTP(n.Fun, name) && len(n.Args) > i {
					found(n, n.Fun, n.Args[i])
				}
			}
		}
		return true
	})
	switch {
	case err != nil:
		return err
	case len(handlers) == 0:
		return fmt.Errorf("%s has no http.Server in main()", a.rel(a.files[0].path))
	}
	if a.mux, a.served = a.servedMux(handlers[0], 20); !a.served {
		return a.at(handlers[0], "gives the server a handler that is not a mux of main() with middleware around it")
	}
	return nil
}

// servedMux is the mux in a handler: the mux itself, or a call of middleware with it, such as
// chainMiddleware(http.DefaultServeMux, …).
func (a *App) servedMux(x ast.Expr, steps int) (mux types.Object, ok bool) {
	if x == nil || steps == 0 {
		return nil, x == nil
	}
	switch x := ast.Unparen(x).(type) {
	case *ast.SelectorExpr:
		if a.isHTTP(x, "DefaultServeMux") {
			a.known[x] = true
			return nil, true
		}
	case *ast.CallExpr:
		found := 0
		for _, arg := range x.Args {
			if one, ok := a.servedMux(arg, steps-1); ok && types.ExprString(arg) != "nil" {
				mux = one
				found++
			}
		}
		return mux, found == 1
	case *ast.Ident:
		obj := a.info.ObjectOf(x)
		if a.muxes[obj] {
			a.known[x] = true
			return obj, true
		}
		if obj == types.Universe.Lookup("nil") {
			return nil, true
		}
		found := 0
		for _, value := range a.values[obj] {
			if a.uses(value, obj) { // handler = logging(handler)
				continue
			}
			one, ok := a.servedMux(value, steps-1)
			if value == nil || !ok || found > 0 && one != mux {
				return nil, false
			}
			mux = one
			found++
		}
		return mux, found > 0
	}
	return nil, false
}

// uses reports whether the variable obj is an argument in x.
func (a *App) uses(x ast.Expr, obj types.Object) bool {
	call, ok := x.(*ast.CallExpr)
	return ok && slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
		id, ok := arg.(*ast.Ident)
		return ok && a.info.ObjectOf(id) == obj || a.uses(arg, obj)
	})
}

// isMux reports whether x is a variable with a mux.
func (a *App) isMux(x ast.Expr, mux types.Object) bool {
	id, ok := x.(*ast.Ident)
	return ok && mux != nil && a.info.Uses[id] == mux
}

// Access says who can open a page.
type Access int

const (
	Everyone Access = iota // no sign-in
	Unclear                // lvt cannot tell
	SignedIn               // behind the sign-in
)

// Page is a route in main() with a page of the app, an API or the uploads.
type Page struct {
	Path   string
	Access Access
	Line   string // the code of the route
	Other  string // the line for the other case: with the sign-in, or for everyone. Empty if lvt has none
	API    bool   // RequireAuth does not fit

	pkg   string        // the path of its package; "" for the uploads
	store bool          // the uploads of a storage.Store
	call  *ast.CallExpr // posts.Handler(queries); nil for a different function of the package
	route *ast.CallExpr
	guard *ast.CallExpr // the RequireAuth(…) in this line
}

// Pages are the pages of the package app/<name>, or all pages of the app without the sign-in.
// An app that lvt does not know has none.
func (a *App) Pages(name string) []Page {
	var pages []Page
	for _, page := range a.pages {
		if a.unknown == nil && (name == "" || strings.HasSuffix(page.pkg, "/app/"+name)) {
			pages = append(pages, page)
		}
	}
	// A page that a route has in two ways is as open as the more open one.
	return slices.CompactFunc(pages, func(x, y Page) bool { return x.route == y.route })
}

// Uploads are the routes in /uploads/.
func (a *App) Uploads() []Page {
	return slices.DeleteFunc(a.Pages(""), func(page Page) bool { return !strings.Contains(page.Path, "/uploads/") })
}

// HasUploads reports whether main.go has a route for /uploads/.
func (a *App) HasUploads() bool {
	return a.unknown == nil && slices.ContainsFunc(a.routes, func(r route) bool { return isUploads(r.path) })
}

// uploadsRoute is a route that answers for the files in /uploads/, on each host.
var uploadsRoute = regexp.MustCompile(`^(GET[ \t]+)?/uploads/(\{\w+(\.\.\.)?\})?$`)

func isUploads(pattern string) bool { return uploadsRoute.MatchString(pattern) }

// readRoutes reads the lines of main() that add a route.
func (a *App) readRoutes() error {
	apis := map[types.Object]*ast.CallExpr{} // a mux that only the API gets, for a check around it
	for _, stmt := range a.main.Body.List {
		line, _ := stmt.(*ast.ExprStmt)
		if line == nil {
			continue
		}
		call, _ := line.X.(*ast.CallExpr)
		if call == nil {
			continue
		}
		sel, _ := call.Fun.(*ast.SelectorExpr)
		switch {
		case sel == nil:
		case sel.Sel.Name == "RegisterRoutes" && a.localDir(a.imported(sel.X)) == filepath.Join(a.root, "app", "api") && len(call.Args) > 0:
			mux := call.Args[0]
			if a.mux == nil && a.isHTTP(mux, "DefaultServeMux") || a.isMux(mux, a.mux) {
				a.known[mux] = true
				a.pages = append(a.pages, a.apiPage(call, call, Everyone))
			} else if id, ok := mux.(*ast.Ident); ok && a.muxes[a.info.Uses[id]] {
				a.known[mux] = true
				apis[a.info.Uses[id]] = call
			}
		case (sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc") && len(call.Args) == 2 && (a.mux == nil && a.imported(sel.X) == "net/http" || a.isMux(sel.X, a.mux)):
			r := route{a.text(call.Args[0]), call}
			if r.path == "" {
				return a.at(call, "has a route whose path is not a constant text")
			}
			a.known[sel], a.known[sel.X] = true, true
			a.routes = append(a.routes, r)
			a.readHandler(Page{Path: r.path, route: call}, call.Args[1], apis)
		}
	}
	for i := range a.pages {
		page := &a.pages[i]
		page.Line = a.source(page.route)
		if edits := a.otherAccess(*page); edits != nil {
			page.Other = string(applyEdits([]byte(page.Line), a.offset(page.route.Pos()), edits))
		}
	}
	slices.SortStableFunc(a.pages, func(x, y Page) int {
		return cmp.Or(strings.Compare(x.Path, y.Path), cmp.Compare(x.Access, y.Access))
	})
	return nil
}

func (a *App) apiPage(registers, route *ast.CallExpr, access Access) Page {
	return Page{Path: "/api/", Access: access, API: true, route: route, pkg: a.imported(registers.Fun.(*ast.SelectorExpr).X)}
}

// readHandler finds the page in the handler of a route, and what stands around it.
func (a *App) readHandler(page Page, handler ast.Expr, apis map[types.Object]*ast.CallExpr) {
	ast.Inspect(handler, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && isGuardName(sel.Sel.Name) {
			a.known[sel] = true
		}
		return true
	})
	before := len(a.pages)
	var walk func(page Page, x ast.Expr)
	walk = func(page Page, x ast.Expr) {
		switch x := ast.Unparen(x).(type) {
		case *ast.Ident:
			if registers := apis[a.info.Uses[x]]; registers != nil && page.Path == "/api/" {
				a.known[x] = true
				a.pages = append(a.pages, a.apiPage(registers, page.route, page.Access))
			}
		case *ast.SelectorExpr: // posts.Handler(queries).ServeHTTP
			if page.pkg = a.imported(x.X); a.inApp(page.pkg) {
				a.pages = append(a.pages, page)
			}
			walk(page, x.X)
		case *ast.CallExpr:
			sel, _ := x.Fun.(*ast.SelectorExpr)
			switch {
			case sel != nil && a.isAuth(a.imported(sel.X)) && a.signIn != nil: // the login itself
				a.known[sel] = true
				a.login = a.login || sel.Sel.Name == "Handler"
			case sel != nil && sel.Sel.Name == "Handler" && a.localDir(a.imported(sel.X)) != "":
				a.known[sel] = true
				page.pkg, page.call = a.imported(sel.X), x
				a.pages = append(a.pages, page)
			case sel != nil && sel.Sel.Name == "FileServer" && len(x.Args) == 0:
				page.store = true
				a.pages = append(a.pages, page)
			case a.isGuard(x):
				if page.Access != SignedIn {
					page.guard, page.Access = x, SignedIn
				}
				walk(page, x.Args[0])
			case a.isHTTP(x.Fun, "FileServer"):
				if strings.Contains(page.Path, "/uploads/") {
					a.pages = append(a.pages, page)
				}
			default:
				access := page.Access
				if page.Access != SignedIn && !a.isHTTP(x.Fun, "StripPrefix", "HandlerFunc") { // middleware of the app
					page.Access = Unclear
				}
				for _, arg := range x.Args {
					walk(page, arg)
				}
				if len(a.pages) == before { // no page in it
					if sel != nil && a.inApp(a.imported(sel.X)) {
						page.Access = access
					}
					walk(page, x.Fun)
				}
			}
		}
	}
	walk(page, handler)
	if len(a.pages) == before && strings.Contains(page.Path, "/uploads/") { // files of a handler that lvt does not know
		page.Access = Unclear
		a.pages = append(a.pages, page)
	}
}

// readModule looks at all code of the module, without the tests. Each mux, route, server and
// page must stand at a place that readServer or readRoutes knows.
func (a *App) readModule() error {
	for _, file := range a.files {
		if err := a.look(file, a.root); err != nil {
			return err
		}
	}
	closed, seen := map[string]error{}, map[string]bool{}
	read := func(dir string) (imports []string, err error) {
		if real, err := filepath.EvalSymlinks(dir); err != nil || seen[real] {
			return nil, nil
		} else {
			seen[real] = true
		}
		paths, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, p := range paths {
			if slices.ContainsFunc(a.files, func(f *goFile) bool { return f.path == p }) || strings.HasPrefix(filepath.Base(p), ".") {
				continue
			}
			file, err := a.parse(p)
			switch {
			case err != nil && strings.HasSuffix(p, "_test.go"):
				continue
			case err != nil && errors.Unwrap(err) == nil:
				closed[p] = err
				continue
			case err != nil:
				return nil, err
			}
			a.check([]*ast.File{file.ast})
			if err := a.look(file, dir); err != nil {
				return nil, err
			}
			imports = append(imports, a.localImports(file)...)
		}
		return imports, nil
	}
	// First what the app uses. A folder can be a link, which WalkDir does not follow.
	used, _ := filepath.Glob(filepath.Join(a.root, "app", "*"))
	for _, file := range a.files {
		used = append(used, a.localImports(file)...)
	}
	for i := 0; i < len(used); i++ {
		imports, err := read(used[i])
		if err != nil {
			return err
		}
		used = append(used, imports...)
	}
	err := filepath.WalkDir(a.root, func(dir string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			closed[dir] = fmt.Errorf("lvt cannot read %s", a.rel(dir))
			return fs.SkipDir
		case !d.IsDir():
			return nil
		case dir != a.root && a.notOfApp(dir):
			return fs.SkipDir
		}
		imports, err := read(dir)
		used = append(used, imports...)
		return err
	})
	if err != nil {
		return err
	}
	// The app cannot use a closed folder if nothing imports it, such as the data of a database.
	for at, err := range closed {
		for _, dir := range append(used, filepath.Dir(a.files[0].path)) {
			if rel, _ := filepath.Rel(at, dir); !strings.HasPrefix(rel, "..") || filepath.Dir(at) == dir {
				return err
			}
		}
	}
	return nil
}

func (a *App) localImports(file *goFile) (dirs []string) {
	for _, spec := range file.ast.Imports {
		if dir := a.localDir(importOf(spec)); dir != "" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// notOfApp reports whether a folder has no packages of the app. A module in a folder counts
// if the app can use it. A copy of LiveTemplate does not: it is no code of the app.
func (a *App) notOfApp(dir string) bool {
	name := filepath.Base(dir)
	if name == "vendor" || name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	module := modulePath(dir)
	if module == "" {
		return false
	}
	if module == "github.com/livetemplate/livetemplate" || module == "github.com/livetemplate/lvt" || module == "github.com/livetemplate/lvt/components" {
		return true
	}
	mod, _ := os.ReadFile(filepath.Join(a.root, "go.mod"))
	_, err := os.Stat(filepath.Join(a.root, "go.work"))
	return err != nil && !strings.Contains(string(mod), module+" ")
}

var (
	muxNames    = []string{"Handle", "HandleFunc", "DefaultServeMux", "NewServeMux", "ServeMux"}
	serverNames = []string{"Server", "ListenAndServe", "ListenAndServeTLS", "Serve", "ServeTLS"}
	routerPath  = regexp.MustCompile(`^[^/]+\..*[/.-](chi|mux|gin|echo|fiber|iris|beego|goji|pat|bone|router|httprouter|httptreemux|bunrouter)(/v\d+)?$`)
)

func isGuardName(name string) bool { return name == "RequireAuth" || name == "RequireConfirmed" }

// look finds the first thing in a file that lvt does not know. dir is the folder of a file
// that is not a part of the program, or the root of the app.
func (a *App) look(file *goFile, dir string) (found error) {
	unknown := func(n ast.Node, text string) {
		if found == nil && !a.known[n] {
			found = a.at(n, text)
		}
	}
	ofMain := dir == a.root
	if strings.HasSuffix(file.path, "_test.go") {
		a.lookAtTest(file, dir)
		return nil
	}
	// A different program has a mux of its own. It must only not serve the pages of the app.
	program := !ofMain && file.ast.Name.Name == "main" && dir != filepath.Dir(a.files[0].path)
	for _, spec := range file.ast.Imports {
		p := importOf(spec)
		switch {
		case program:
		case spec.Name != nil && spec.Name.Name == "." && (p == "net/http" || a.localDir(p) != ""):
			unknown(spec, "imports a package without its name")
		case routerPath.MatchString(p) && a.localDir(p) == "":
			unknown(spec, "imports a router")
		case (p == "net/http/pprof" || p == "expvar") && a.mux == nil:
			unknown(spec, "imports "+p+", which adds a route to http.DefaultServeMux")
		}
	}
	isAPI := dir == filepath.Join(a.root, "app", "api")
	isAuth := dir == filepath.Join(a.root, "app", "auth")
	ast.Inspect(file.ast, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.StarExpr:
			if a.isHTTP(n.X, "Server") { // for its Shutdown
				a.known[n.X] = true
			}
		case *ast.FuncDecl:
			if isAPI {
				a.readAPI(n)
			}
			if !isAuth && !program && (isGuardName(n.Name.Name) || n.Name.Name == "LogoutHandler") {
				unknown(n, "has a sign-in that lvt did not write")
			}
		case *ast.AssignStmt:
			for _, x := range n.Lhs {
				if sel, ok := x.(*ast.SelectorExpr); ok && sel.Sel.Name == "Handler" && !program && file.importName("net/http", "http") != "" {
					unknown(x, "gives a server its handler later")
				}
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && !program && (sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc") && len(n.Args) > 1 && strings.Contains(a.text(n.Args[0]), "/") && !a.known[sel] {
				unknown(n, "adds a route that is not a line of its own in main()")
			}
		case *ast.Ident:
			if a.muxes[a.info.Uses[n]] {
				unknown(n, "uses the mux "+n.Name+" for more than the routes and the server of main()")
			}
		case *ast.SelectorExpr:
			switch {
			case n.Sel.Name == "Handler" && a.inApp(a.imported(n.X)):
				unknown(n, "uses "+types.ExprString(n)+" outside a route of main()")
			case program:
			case a.isHTTP(n, muxNames...):
				unknown(n, "uses "+types.ExprString(n)+", but it is not a route of main()")
			case a.isHTTP(n, serverNames...):
				unknown(n, "uses "+types.ExprString(n)+", but it is not the server of main()")
			case ofMain && isGuardName(n.Sel.Name):
				unknown(n, "uses "+n.Sel.Name+" outside a route of main()")
			}
		}
		return true
	})
	return found
}

// readAPI knows the routes of lvt gen api: constant paths in /api/ on the mux of main().
func (a *App) readAPI(fn *ast.FuncDecl) {
	for _, field := range fn.Type.Params.List {
		star, ok := field.Type.(*ast.StarExpr)
		if !ok || !a.isHTTP(star.X, "ServeMux") {
			continue
		}
		a.known[star.X] = true
		for _, name := range field.Names {
			a.muxes[a.info.Defs[name]] = true
		}
	}
	ast.Inspect(fn, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 2 {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc") && apiRoute.MatchString(a.text(call.Args[0])) {
				a.known[sel], a.known[sel.X], a.known[call] = true, true, true
			}
		}
		return true
	})
}

var apiRoute = regexp.MustCompile(`^([A-Z]+ )?/api/`)

// lookAtTest finds a test that calls the handler of the home page.
func (a *App) lookAtTest(file *goFile, dir string) {
	ast.Inspect(file.ast, func(n ast.Node) bool {
		home := filepath.Join(a.root, "app", "home")
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if n.Sel.Name == "Handler" && a.localDir(a.imported(n.X)) == home {
				a.homeUser = a.rel(file.path)
			}
		case *ast.CallExpr:
			if fn, ok := n.Fun.(*ast.Ident); ok && dir == home && fn.Name == "Handler" {
				a.homeUser = a.rel(file.path)
			}
		}
		return true
	})
}

// text is the value of x if it is a constant text.
func (a *App) text(x ast.Expr) string {
	if value := a.info.Types[x].Value; value != nil && value.Kind() == constant.String {
		return constant.StringVal(value)
	}
	return ""
}

func (a *App) offset(pos token.Pos) int { return a.fset.Position(pos).Offset }

// mainFile is the file with main().
func (a *App) mainFile() *goFile {
	return a.files[slices.IndexFunc(a.files, func(f *goFile) bool { return f.path == a.fset.Position(a.main.Pos()).Filename })]
}

// source is the code of a node in main().
func (a *App) source(n ast.Node) string {
	return string(a.mainFile().src[a.offset(n.Pos()):a.offset(n.End())])
}

func importOf(spec *ast.ImportSpec) string {
	p, _ := strconv.Unquote(spec.Path.Value)
	return p
}

// importName is the name that a file has for a package, or "".
func (f *goFile) importName(importPath string, realName string) string {
	for _, spec := range f.ast.Imports {
		if importOf(spec) != importPath {
			continue
		}
		if spec.Name == nil {
			return realName
		}
		if spec.Name.Name != "_" && spec.Name.Name != "." {
			return spec.Name.Name
		}
	}
	return ""
}

// lookup finds what a name means at a place of main().
func (a *App) lookup(name string, at token.Pos) types.Object {
	_, obj := a.pkg.Scope().Innermost(at).LookupParent(name, at)
	return obj
}

// rel is a file or folder of the app, relative to its root.
func (a *App) rel(name string) string {
	rel, err := filepath.Rel(a.root, name)
	if err != nil {
		return name
	}
	return filepath.ToSlash(rel)
}
