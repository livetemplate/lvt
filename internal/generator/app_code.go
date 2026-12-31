package generator

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// App is the code of an app, as lvt reads it to add routes and to say who can open them.
// All generators ask it. If it cannot tell something, it says so.
type App struct {
	root   string
	module string // "" if there is no go.mod
	err    error  // why lvt cannot read package main
	signIn *SignIn
	noSign error // why main.go cannot use the sign-in

	fset   *token.FileSet
	files  []*goFile // package main; main.go is the first
	pkg    *types.Package
	info   *types.Info
	values map[types.Object][]ast.Expr // what a variable or a parameter can be; nil: lvt cannot tell
	funcs  map[types.Object]*ast.FuncDecl
	served map[ast.Node]bool // the muxes that the app serves. A mux is the expression that makes it
	around bool              // RequireAuth stands around a whole mux
	pages  []Page
	paths  map[ast.Node]map[string]muxRoute // the routes of each mux

	pageMuxes map[ast.Node]bool // the served muxes that have pages of the app
	unserved  bool              // main.go has routes, and lvt finds no server for them
}

type goFile struct {
	path string
	src  []byte
	ast  *ast.File
}

// defaultMux stands for http.DefaultServeMux.
var defaultMux ast.Node = &ast.BadExpr{}

// ReadApp reads package main and the sign-in of an app.
func ReadApp(root string) *App {
	a := &App{root: root, module: modulePath(root)}
	if a.err = a.readMain(); a.err == nil {
		a.readValues()
		a.served = a.servedMuxes()
	}
	a.signIn, a.noSign = a.findSignIn()
	if a.err == nil {
		a.pages = a.readPages()
	}
	return a
}

// HasSignIn reports whether the app has a sign-in, also one that lvt cannot use.
func (a *App) HasSignIn() bool { return a.signIn != nil }

// SaysAccess reports whether lvt has to say who can open a page: the app has a sign-in, or
// it can have one that lvt did not find.
func (a *App) SaysAccess() bool { return a.signIn != nil || a.noSign != nil }

func (a *App) readMain() error {
	mainGo := findMainGo(a.root)
	if mainGo == "" {
		return errors.New("the app has no cmd/*/main.go")
	}
	dir := filepath.Dir(mainGo)
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return err
	}
	slices.SortStableFunc(paths, func(x, y string) int { // main.go first
		return strings.Compare(strings.TrimPrefix(x, mainGo), strings.TrimPrefix(y, mainGo))
	})
	a.fset = token.NewFileSet()
	var files []*ast.File
	for _, p := range paths {
		name := filepath.Base(p)
		if ok, err := build.Default.MatchFile(dir, name); p != mainGo && (strings.HasSuffix(name, "_test.go") || err != nil || !ok) {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(a.fset, p, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("lvt cannot read %s: %w", name, err)
		}
		a.files = append(a.files, &goFile{path: p, src: src, ast: file})
		files = append(files, file)
	}
	// The imports are empty packages, so this gives errors. It still finds each name in
	// its scope, and the text constants.
	a.info = &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Types: map[ast.Expr]types.TypeAndValue{}, Implicits: map[ast.Node]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	conf := types.Config{Importer: a, Error: func(error) {}}
	a.pkg, _ = conf.Check("main", a.fset, files, a.info)
	return nil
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
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

// readValues collects what each variable of package main can be. For a parameter these are
// the arguments of all calls.
func (a *App) readValues() {
	a.values, a.funcs = map[types.Object][]ast.Expr{}, map[types.Object]*ast.FuncDecl{}
	set := func(name ast.Expr, value ast.Expr) {
		if id, ok := name.(*ast.Ident); ok {
			if obj := a.info.ObjectOf(id); obj != nil {
				a.values[obj] = append(a.values[obj], value)
			}
		}
	}
	for _, file := range a.files {
		for _, decl := range file.ast.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
				a.funcs[a.info.Defs[fn.Name]] = fn
			}
		}
	}
	a.inspect(func(n ast.Node) {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, name := range n.Lhs {
				if len(n.Lhs) == len(n.Rhs) && (n.Tok == token.DEFINE || n.Tok == token.ASSIGN) {
					set(name, n.Rhs[i])
				} else {
					set(name, nil)
				}
			}
		case *ast.ValueSpec:
			for i, name := range n.Names {
				if len(n.Names) == len(n.Values) {
					set(name, n.Values[i])
				} else if n.Type != nil && a.isHTTP(n.Type, "ServeMux") {
					set(name, n.Type)
				} else if len(n.Values) > 0 {
					set(name, nil)
				}
			}
		case *ast.RangeStmt:
			set(n.Key, nil)
			set(n.Value, nil)
		case *ast.CallExpr:
			id, ok := n.Fun.(*ast.Ident)
			if !ok {
				return
			}
			fn := a.funcs[a.info.Uses[id]]
			if fn == nil {
				return
			}
			i := 0
			for _, field := range fn.Type.Params.List {
				for _, name := range field.Names {
					if _, variadic := field.Type.(*ast.Ellipsis); !variadic && i < len(n.Args) {
						set(name, n.Args[i])
					} else {
						set(name, nil)
					}
					i++
				}
			}
		}
	})
}

func (a *App) inspect(visit func(ast.Node)) {
	for _, file := range a.files {
		ast.Inspect(file.ast, func(n ast.Node) bool {
			visit(n)
			return true
		})
	}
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

// makesMux reports whether x makes a mux: http.NewServeMux() or http.ServeMux{}. The type
// itself stands for "var mux http.ServeMux".
func (a *App) makesMux(x ast.Expr) bool {
	switch x := x.(type) {
	case *ast.CallExpr:
		return a.isHTTP(x.Fun, "NewServeMux")
	case *ast.CompositeLit:
		return a.isHTTP(x.Type, "ServeMux")
	case *ast.SelectorExpr:
		return a.isHTTP(x, "ServeMux")
	}
	return false
}

// muxOf is the mux that x stands for, or nil.
func (a *App) muxOf(x ast.Expr) ast.Node { return a.muxAfter(x, 8) }

// muxAfter goes through some steps of variables. If one has more values, all must be the
// same mux.
func (a *App) muxAfter(x ast.Expr, steps int) ast.Node {
	if x == nil || steps == 0 {
		return nil
	}
	switch y := ast.Unparen(x).(type) {
	case *ast.UnaryExpr:
		return a.muxAfter(y.X, steps-1)
	case *ast.Ident:
		var mux ast.Node
		for i, value := range a.values[a.info.ObjectOf(y)] {
			one := a.muxAfter(value, steps-1)
			if one == nil || i > 0 && one != mux {
				return nil
			}
			mux = one
		}
		return mux
	case *ast.SelectorExpr, *ast.CallExpr, *ast.CompositeLit:
		return a.madeMux(y)
	}
	return nil
}

// madeMux is the mux that the code n makes or names, or nil.
func (a *App) madeMux(n ast.Node) ast.Node {
	x, ok := n.(ast.Expr)
	switch {
	case !ok:
		return nil
	case a.isHTTP(x, "DefaultServeMux"):
		return defaultMux
	case a.makesMux(x):
		return x
	}
	return nil
}

// follow visits the code of root, of the variables in it, and of what its functions
// return. If visit is false, it does not go into the node.
func (a *App) follow(root ast.Node, seen map[types.Object]bool, visit func(ast.Node) bool) {
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil || !visit(n) {
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		obj := a.info.ObjectOf(id)
		if obj == nil || seen[obj] {
			return true
		}
		seen[obj] = true
		for _, value := range a.values[obj] {
			if value != nil {
				a.follow(value, seen, visit)
			}
		}
		if fn := a.funcs[obj]; fn != nil && fn.Body != nil {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if ret, ok := n.(*ast.ReturnStmt); ok {
					for _, x := range ret.Results {
						a.follow(x, seen, visit)
					}
				}
				return true
			})
		}
		return true
	})
}

// servedMuxes finds the muxes that the servers of the app use, also through middleware.
func (a *App) servedMuxes() map[ast.Node]bool {
	served, seen := map[ast.Node]bool{}, map[types.Object]bool{}
	found := false
	serve := func(x ast.Expr) {
		found = true
		if id, ok := x.(*ast.Ident); x == nil || ok && id.Name == "nil" {
			served[defaultMux] = true
			return
		}
		a.follow(x, seen, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				a.around = a.around || sel.Sel.Name == "RequireAuth" || sel.Sel.Name == "RequireConfirmed"
			}
			mux := a.madeMux(n)
			if mux != nil {
				served[mux] = true
			}
			return mux == nil
		})
	}

	setLater := false // srv.Handler = …
	a.inspect(func(n ast.Node) {
		if n, ok := n.(*ast.AssignStmt); ok && len(n.Lhs) == len(n.Rhs) {
			for i, x := range n.Lhs {
				if sel, ok := x.(*ast.SelectorExpr); ok && sel.Sel.Name == "Handler" && a.imported(sel.X) == "" {
					setLater = true
					serve(n.Rhs[i])
				}
			}
		}
	})
	a.inspect(func(n ast.Node) {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if !a.isHTTP(n.Type, "Server") {
				return
			}
			var handler ast.Expr
			for _, elt := range n.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Handler" {
						handler = kv.Value
					}
				}
			}
			if handler != nil || !setLater {
				serve(handler)
			}
		case *ast.CallExpr:
			for name, i := range map[string]int{"ListenAndServe": 1, "Serve": 1, "ServeTLS": 1, "ListenAndServeTLS": 3} {
				if a.isHTTP(n.Fun, name) && len(n.Args) > i {
					serve(n.Args[i])
				}
			}
		}
	})
	if !found { // the server is in a different package: each mux can be the one
		a.inspect(func(n ast.Node) {
			if x, ok := n.(ast.Expr); ok && a.makesMux(x) {
				served[x] = true
			}
			if sel, ok := n.(*ast.SelectorExpr); ok && a.isHTTP(sel, "Handle", "HandleFunc", "DefaultServeMux") {
				served[defaultMux] = true
			}
		})
	}
	return served
}

// Access says who can open a page.
type Access int

const (
	Everyone Access = iota // no sign-in
	Unclear                // lvt cannot tell
	SignedIn               // behind the sign-in
)

// Page is a place in package main that serves a page of the app, an API or the uploads.
type Page struct {
	Path   string // "" if lvt cannot tell
	Access Access
	Line   string // the code of the route
	Other  string // the line for the other case: with the sign-in, or for everyone. Empty if lvt has none
	API    bool   // RequireAuth does not fit

	pkg     string   // the path of its package; "" for the uploads
	store   bool     // the uploads of a storage.Store
	mux     ast.Node // the served mux
	args    int
	pos     token.Pos
	file    *goFile
	route   *ast.CallExpr // mux.Handle(path, handler)
	handler ast.Expr
	guard   *ast.CallExpr // the RequireAuth(…) in this line
}

// Pages are the pages of the package app/<name>, or all pages of the app without the sign-in.
func (a *App) Pages(name string) []Page {
	var pages []Page
	for _, page := range a.pages {
		if name == "" || strings.HasSuffix(page.pkg, "/app/"+name) {
			pages = append(pages, page)
		}
	}
	return pages
}

// Uploads are the pages at /uploads/.
func (a *App) Uploads() []Page {
	return slices.DeleteFunc(a.Pages(""), func(page Page) bool { return !isUploads(page.Path) })
}

// HasUploads reports whether main.go has a route for /uploads/, on any mux.
func (a *App) HasUploads() bool {
	for _, routes := range a.paths {
		for pattern := range routes {
			if isUploads(pattern) {
				return true
			}
		}
	}
	return false
}

// isUploads reports whether a route, with or without a method, is the one for the uploads.
func isUploads(pattern string) bool {
	return pattern[strings.LastIndexByte(pattern, ' ')+1:] == "/uploads/"
}

type muxRoute struct {
	file *goFile
	call *ast.CallExpr
}

// readPages follows each route from the server to the handlers of the app.
func (a *App) readPages() []Page {
	var pages []Page
	a.paths, a.pageMuxes = map[ast.Node]map[string]muxRoute{}, map[ast.Node]bool{}
	routes := map[ast.Node][]muxRoute{}
	registers := map[ast.Node][]muxRoute{} // api.RegisterRoutes(mux, …)
	for _, file := range a.files {
		ast.Inspect(file.ast, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch {
			case sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc":
				mux := a.muxOf(sel.X)
				if a.imported(sel.X) == "net/http" {
					mux = defaultMux
				}
				routes[mux] = append(routes[mux], muxRoute{file, call}) // nil: lvt does not know the mux
				if a.paths[mux] == nil {
					a.paths[mux] = map[string]muxRoute{}
				}
				a.paths[mux][a.text(call.Args[0])] = muxRoute{file, call}
			case sel.Sel.Name == "RegisterRoutes" && a.localDir(a.imported(sel.X)) != "":
				mux := a.muxOf(call.Args[0])
				registers[mux] = append(registers[mux], muxRoute{file, call})
			}
			return true
		})
	}

	seen, open := map[*ast.CallExpr]bool{}, map[ast.Node]bool{}
	var walkMux func(served, mux ast.Node, access Access)
	var walk func(page Page, x ast.Expr)
	add := func(page Page, call *ast.CallExpr, pkg string) {
		seen[call] = true
		if a.signIn != nil && a.signIn.path != "" && pkg == a.signIn.path {
			return // the login itself
		}
		page.pkg, page.args, page.pos = pkg, len(call.Args), call.Pos()
		pages = append(pages, page)
		if page.mux != nil {
			a.pageMuxes[page.mux] = true
		}
	}
	walkAll := func(page Page, xs ...ast.Expr) {
		for _, x := range xs {
			walk(page, x)
		}
	}
	walk = func(page Page, x ast.Expr) {
		unclear := page
		if page.Access != SignedIn {
			unclear.Access = Unclear
		}
		if mux := a.muxOf(x); mux != nil {
			walkMux(page.mux, mux, page.Access)
			return
		}
		switch x := x.(type) {
		case *ast.ParenExpr:
			walk(page, x.X)
		case *ast.SelectorExpr: // posts.Handler(queries).ServeHTTP
			walk(page, x.X)
		case *ast.Ident:
			values := a.values[a.info.ObjectOf(x)]
			if len(values) == 1 && values[0] != nil && !open[x] {
				open[x] = true // a variable can be made from itself
				walk(page, values[0])
				open[x] = false
			}
		case *ast.CallExpr:
			sel, _ := x.Fun.(*ast.SelectorExpr)
			switch {
			case sel != nil && sel.Sel.Name == "Handler" && a.localDir(a.imported(sel.X)) != "":
				add(page, x, a.imported(sel.X))
			case sel != nil && sel.Sel.Name == "FileServer" && len(x.Args) == 0:
				page.pos, page.store = x.Pos(), true
				pages = append(pages, page)
			case a.signIn.isGuard(a, x):
				if page.Access != SignedIn && page.route != nil && page.route.Pos() <= x.Pos() && x.End() <= page.route.End() {
					page.guard = x
				}
				page.Access = SignedIn
				walk(page, x.Args[0])
			case sel != nil && a.imported(sel.X) == "net/http":
				if sel.Sel.Name == "FileServer" && strings.Contains(page.Path, "/uploads/") {
					page.pos = x.Pos()
					pages = append(pages, page)
				}
				walkAll(page, x.Args...)
			default: // middleware of the app
				if sel != nil {
					walk(unclear, sel.X)
				}
				walkAll(unclear, x.Args...)
			}
		}
	}
	walkMux = func(served, mux ast.Node, access Access) {
		if open[mux] {
			return
		}
		open[mux] = true
		for _, r := range routes[mux] {
			page, before := Page{Path: a.text(r.call.Args[0]), Access: access, mux: served, file: r.file, route: r.call, handler: r.call.Args[1]}, len(pages)
			walk(page, r.call.Args[1])
			if len(pages) == before && strings.Contains(page.Path, "/uploads/") { // files of a handler that lvt does not know
				page.Access, page.pos = Unclear, r.call.Pos()
				pages = append(pages, page)
			}
		}
		for _, r := range registers[mux] {
			seen[r.call] = true
			pages = append(pages, Page{Path: "/api/", Access: access, API: true, file: r.file, route: r.call, pos: r.call.Pos(), pkg: a.imported(r.call.Fun.(*ast.SelectorExpr).X)})
		}
		open[mux] = false
	}
	start := Everyone
	if a.around {
		start = Unclear
	}
	for mux := range a.served {
		walkMux(mux, mux, start)
	}

	used := a.usedMuxes(routes)
	for _, list := range []map[ast.Node][]muxRoute{routes, registers} {
		for mux := range list {
			a.unserved = a.unserved || mux != nil && !used[mux]
		}
	}

	// A page that no route of the server has, such as one in a loop.
	for _, file := range a.files {
		ast.Inspect(file.ast, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || seen[call] {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && a.localDir(a.imported(sel.X)) != "" && (sel.Sel.Name == "Handler" || sel.Sel.Name == "RegisterRoutes") {
				add(Page{Access: Unclear, file: file, API: sel.Sel.Name == "RegisterRoutes", Line: file.lineAt(a.fset, call.Pos())}, call, a.imported(sel.X))
			}
			return true
		})
	}

	for i := range pages {
		page := &pages[i]
		if page.route == nil {
			// All pages can be on a mux that lvt does not know, such as a router of a library.
			a.unserved = a.unserved || len(a.pageMuxes) == 0 && len(routes[nil])+len(registers[nil]) > 0
			continue
		}
		page.Line = page.file.text(a.fset, page.route)
		if edits := a.otherAccess(*page); edits != nil {
			page.Other = string(applyEdits([]byte(page.Line), a.fset.Position(page.route.Pos()).Offset, edits))
		}
	}
	slices.SortFunc(pages, func(x, y Page) int {
		return cmp.Or(strings.Compare(x.Path, y.Path), cmp.Compare(x.pos, y.pos), cmp.Compare(x.Access, y.Access))
	})
	// A page that the app serves in two ways is as open as the more open one.
	return slices.CompactFunc(pages, func(x, y Page) bool { return x.Path == y.Path && x.pos == y.pos })
}

// usedMuxes are the served muxes, and each mux that a handler of a used mux names.
func (a *App) usedMuxes(routes map[ast.Node][]muxRoute) map[ast.Node]bool {
	used, seen, inside := map[ast.Node]bool{}, map[types.Object]bool{}, map[*ast.FuncDecl]bool{}
	var use func(mux ast.Node)
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		if mux := a.madeMux(n); mux != nil {
			use(mux)
			return false
		}
		if id, ok := n.(*ast.Ident); ok { // a handler that is a function uses the mux in its body
			if fn := a.funcs[a.info.Uses[id]]; fn != nil && fn.Body != nil && !inside[fn] {
				inside[fn] = true
				a.follow(fn.Body, seen, visit)
			}
		}
		return true
	}
	use = func(mux ast.Node) {
		if used[mux] {
			return
		}
		used[mux] = true
		for _, r := range routes[mux] {
			a.follow(r.call.Args[1], seen, visit)
		}
	}
	for mux := range a.served {
		use(mux)
	}
	return used
}

// text is the value of x if it is a constant text.
func (a *App) text(x ast.Expr) string {
	if value := a.info.Types[x].Value; value != nil && value.Kind() == constant.String {
		return constant.StringVal(value)
	}
	return ""
}

func (f *goFile) text(fset *token.FileSet, n ast.Node) string {
	return string(f.src[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset])
}

func (f *goFile) lineAt(fset *token.FileSet, pos token.Pos) string {
	at := fset.Position(pos).Offset
	before, after := string(f.src[:at]), string(f.src[at:])
	line, _, _ := strings.Cut(after, "\n")
	return strings.TrimSpace(before[strings.LastIndex(before, "\n")+1:] + line)
}

// importName is the name that a file has for a package, or "".
func (f *goFile) importName(importPath string, realName string) string {
	for _, spec := range f.ast.Imports {
		if p, err := strconv.Unquote(spec.Path.Value); err != nil || p != importPath {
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

// lookup finds what a name means at a place of the code.
func (a *App) lookup(name string, at token.Pos) types.Object {
	scope := a.pkg.Scope().Innermost(at)
	if scope == nil {
		return nil
	}
	_, obj := scope.LookupParent(name, at)
	return obj
}
