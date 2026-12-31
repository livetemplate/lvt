package generator

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
)

// RouteInfo contains information about a route to be injected
type RouteInfo struct {
	Path        string // e.g., "/users"
	HandlerCall string // e.g., "users.Handler(queries)"
	ImportPath  string // e.g., "myapp/app/users"
	Protected   bool   // only signed-in users can open it
}

// Line is the line of main.go for the route. mux is the name that has the function Handle,
// and guard puts a handler behind the sign-in.
func (r RouteInfo) Line(mux, guard string) string {
	handler := r.HandlerCall
	if r.Protected {
		handler = guard + "(" + handler + ")"
	}
	return fmt.Sprintf("%s.Handle(%q, %s)", mux, r.Path, handler)
}

var (
	errNoPlace   = errors.New("main.go has no line \"TODO: Add routes here\" in a function")
	errNoMux     = errors.New("lvt cannot tell which mux the app serves")
	errNoQueries = errors.New("main.go has no variable queries from database.InitDB before this place")
)

// place is where lvt adds lines to package main: after the comment "TODO: Add routes here".
type place struct {
	file   *goFile
	pos    token.Pos // of the comment
	offset int       // of the next line after it
	indent string
	mux    string // the name of the mux that the app serves: http for the default one
	muxID  ast.Node
}

func (a *App) place() (*place, error) {
	if a.err != nil {
		return nil, a.err
	}
	for _, file := range a.files {
		for _, group := range file.ast.Comments {
			at := slices.IndexFunc(group.List, func(c *ast.Comment) bool { return strings.Contains(c.Text, "TODO: Add routes here") })
			inFunc := slices.ContainsFunc(file.ast.Decls, func(d ast.Decl) bool {
				fn, ok := d.(*ast.FuncDecl)
				return ok && fn.Body != nil && fn.Body.Pos() < group.Pos() && group.End() < fn.Body.End()
			})
			if at < 0 || !inFunc {
				continue
			}
			p := &place{file: file, pos: group.List[at].Pos(), offset: a.offset(group.End())}
			if next := bytes.IndexByte(file.src[p.offset:], '\n'); next >= 0 {
				p.offset += next + 1
			}
			start := a.offset(p.pos)
			lineStart := bytes.LastIndexByte(file.src[:start], '\n') + 1
			line := file.src[lineStart:start]
			p.indent = string(line[:len(line)-len(bytes.TrimLeft(line, " \t"))])
			return p, a.chooseMux(p)
		}
	}
	return nil, errNoPlace
}

// nameAt is the name of a package at a place of a file. lvt can import a package that the
// file does not have. It is "" if the name has a different meaning there.
func (a *App) nameAt(file *goFile, at token.Pos, importPath, realName string) string {
	name := cmp.Or(file.importName(importPath, realName), realName)
	switch obj := a.lookup(name, at).(type) {
	case nil:
		return name
	case *types.PkgName:
		if obj.Imported().Path() == importPath {
			return name
		}
	}
	return ""
}

func (a *App) offset(pos token.Pos) int { return a.fset.Position(pos).Offset }

// chooseMux finds the name of a mux that the app serves and that the code at p can use.
// If there are more, it takes the one with the pages.
func (a *App) chooseMux(p *place) error {
	if a.router {
		return a.noMux()
	}
	names, order := map[ast.Node]string{}, []ast.Node{}
	add := func(mux ast.Node, name string) {
		if mux != nil && a.served[mux] && names[mux] == "" {
			names[mux] = name
			order = append(order, mux)
		}
	}
	for scope := a.pkg.Scope().Innermost(p.pos); scope != nil; scope = scope.Parent() {
		for _, name := range scope.Names() {
			obj := a.lookup(name, p.pos)
			if values := a.values[obj]; obj != nil && obj.Parent() == scope && len(values) == 1 && values[0] != nil {
				add(a.muxOf(values[0]), name)
			}
		}
	}
	if name := a.nameAt(p.file, p.pos, "net/http", "http"); name != "" {
		add(defaultMux, name)
	}
	if len(a.served) > 1 {
		order = slices.DeleteFunc(order, func(mux ast.Node) bool { return !a.hasPages(mux) })
	}
	if len(order) != 1 {
		return a.noMux()
	}
	p.muxID, p.mux = order[0], names[order[0]]
	return nil
}

// hasPages reports whether a served mux has the pages of the app. If lvt sees no page, it is
// the mux with the home page. Or it is the only one with routes, and a package of the app
// adds more to it.
func (a *App) hasPages(mux ast.Node) bool {
	if len(a.pageMuxes) > 0 {
		return a.pageMuxes[mux]
	}
	home := func(mux ast.Node) bool {
		return slices.ContainsFunc([]string{"/", "/{$}", "GET /", "GET /{$}"}, func(path string) bool { _, ok := a.paths[mux][path]; return ok })
	}
	others := false
	for one := range a.served {
		if home(one) {
			return home(mux)
		}
		others = others || one != mux && len(a.paths[one]) > 0
	}
	return a.given[mux] && !others
}

// noMux says that lvt cannot tell the mux, and between which ones.
func (a *App) noMux() error {
	if len(a.names) < 2 {
		return errNoMux
	}
	return fmt.Errorf("%w: %s", errNoMux, strings.Join(a.names, " or "))
}

// initDB finds "_, err := database.InitDB(…)", whose first name a resource needs, for the
// code at a place, or for any place.
func (a *App) initDB(at token.Pos) *ast.Ident {
	var found *ast.Ident
	a.inspect(func(n ast.Node) {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 2 || len(assign.Rhs) != 1 || assign.Tok != token.DEFINE || at.IsValid() && assign.End() > at {
			return
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok {
			return
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if name, _ := assign.Lhs[0].(*ast.Ident); ok && sel.Sel.Name == "InitDB" && name != nil && name.Name == "_" {
			if scope := a.pkg.Scope().Innermost(assign.Pos()); !at.IsValid() || scope != nil && scope.Contains(at) {
				found = name
			}
		}
	})
	return found
}

// edit replaces the bytes from start to end.
type edit struct {
	start, end int
	text       string
}

// applyEdits changes src, whose first byte has the offset base.
func applyEdits(src []byte, base int, edits []edit) []byte {
	edits = slices.Clone(edits)
	slices.SortStableFunc(edits, func(x, y edit) int { return x.start - y.start })
	var out []byte
	at := base
	for _, e := range edits {
		out = append(out, src[at-base:e.start-base]...)
		out = append(out, e.text...)
		at = e.end
	}
	return append(out, src[at-base:]...)
}

// write changes files of package main, if the results are Go code, and reads the app again.
func (a *App) write(edits map[*goFile][]edit) error {
	changed := map[string][]byte{}
	for file, list := range edits {
		src := applyEdits(file.src, 0, list)
		if _, err := parser.ParseFile(token.NewFileSet(), file.path, src, parser.SkipObjectResolution); err != nil {
			return fmt.Errorf("lvt cannot change %s: %w", filepath.Base(file.path), err)
		}
		changed[file.path] = src
	}
	for name, src := range changed {
		if err := os.WriteFile(name, src, 0o644); err != nil {
			return err
		}
	}
	*a = *readApp(a.root, a.ownAuth)
	return a.err
}

// importEdit adds an import to a file. It gives no edit if the file has it.
func (a *App) importEdit(file *goFile, importPath string) ([]edit, error) {
	if file.importName(importPath, "imported") != "" {
		return nil, nil
	}
	var after *ast.ImportSpec // the import of the database, or else the last one
	for _, spec := range file.ast.Imports {
		if after == nil || !strings.HasSuffix(after.Path.Value, `/database"`) {
			after = spec
		}
	}
	if after == nil {
		return nil, fmt.Errorf("%s has no imports", filepath.Base(file.path))
	}
	line := fmt.Sprintf("\n\t%q", importPath)
	for _, decl := range file.ast.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.IMPORT && !gen.Lparen.IsValid() && gen.Pos() <= after.Pos() && after.End() <= gen.End() {
			line = fmt.Sprintf("\nimport %q", importPath)
		}
	}
	at := a.offset(after.End())
	if next := bytes.IndexByte(file.src[at:], '\n'); next >= 0 {
		at += next // after a comment on this line
	}
	return []edit{{at, at, line}}, nil
}

// needs gives a file its imports for new code at a place, and the variable queries.
func (a *App) needs(file *goFile, at token.Pos, code string, imports ...string) ([]edit, error) {
	var edits []edit
	for _, importPath := range imports {
		add, err := a.importEdit(file, importPath)
		if err != nil {
			return nil, err
		}
		edits = append(edits, add...)
	}
	if !strings.Contains(code, "queries") {
		return edits, nil
	}
	if _, ok := a.lookup("queries", at).(*types.Var); ok {
		return edits, nil
	}
	if name := a.initDB(at); name != nil {
		return append(edits, edit{a.offset(name.Pos()), a.offset(name.End()), "queries"}), nil
	}
	return nil, errNoQueries
}

// addLine adds a line at the place.
func (a *App) addLine(p *place, line string, imports ...string) error {
	edits, err := a.needs(p.file, p.pos, line, imports...)
	if err != nil {
		return err
	}
	return a.write(map[*goFile][]edit{p.file: append(edits, edit{p.offset, p.offset, p.indent + line + "\n"})})
}

// addRoute adds a route to main.go. A route that main.go has stays as it is.
func (a *App) addRoute(route RouteInfo) error {
	p, err := a.place()
	if err != nil {
		return err
	}
	guard := ""
	if route.Protected {
		if guard, err = a.guardAt(p.file, p.pos); err != nil {
			return err
		}
	}
	if there, ok := a.paths[p.muxID][route.Path]; ok {
		call, _, _ := strings.Cut(route.HandlerCall, "(")
		if strings.Contains(there.file.text(a.fset, there.call), call+"(") {
			return nil
		}
		return fmt.Errorf("main.go has a different handler for %s", route.Path)
	}
	if name := path.Base(route.ImportPath); a.nameAt(p.file, p.pos, route.ImportPath, name) != name {
		return fmt.Errorf("%s has a different meaning for the name %s", filepath.Base(p.file.path), name)
	}
	imports := []string{route.ImportPath}
	if p.muxID == defaultMux {
		imports = append(imports, "net/http")
	}
	if route.Protected && !a.signIn.main {
		imports = append(imports, a.signIn.path)
	}
	return a.addLine(p, route.Line(p.mux, guard), imports...)
}

// addRoutes adds the routes of a page to main.go. If lvt cannot do it, it prints the lines
// that the developer has to write.
func (a *App) addRoutes(routes ...RouteInfo) {
	for i, route := range routes {
		if err := a.addRoute(route); err != nil {
			a.printLines(err, routes[i:])
			return
		}
	}
}

func (a *App) printLines(err error, routes []RouteInfo) {
	var paths, lines, protected []string
	for _, route := range routes {
		paths = append(paths, route.Path)
		lines = append(lines, "     "+a.lineToPrint(route))
		route.Protected = a.HasSignIn()
		protected = append(protected, "     "+a.lineToPrint(route))
	}
	if errors.Is(err, a.noSign) {
		err = errors.New("lvt cannot protect it")
	}
	fmt.Printf("⚠️  lvt added no route for %s: %v.\n", strings.Join(paths, " and "), err)
	fmt.Printf("   Import %q and write in main.go:\n%s\n", routes[0].ImportPath, strings.Join(lines, "\n"))
	if note := a.QueriesNote(append(lines, protected...)...); note != "" {
		fmt.Printf("   %s.\n", note)
	}
	theLogin := a.HasSignIn() && a.localDir(routes[0].ImportPath) == a.signIn.dir
	if a.HasSignIn() && !routes[0].Protected && !theLogin {
		fmt.Printf("   Everyone can then open this page. To put it behind the sign-in, write:\n%s\n", strings.Join(protected, "\n"))
	}
	if theLogin {
		return
	}
	if note := cmp.Or(a.SignInNote(), a.SignInPackage()); note != "" {
		fmt.Printf("   %s.\n", note)
	}
}

// QueriesNote says how main.go gets the variable queries for lines that the developer writes,
// or "" if they do not need it or if it is there.
func (a *App) QueriesNote(lines ...string) string {
	if a.initDB(token.NoPos) == nil || !slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "queries") }) {
		return ""
	}
	return "The lines need the variable queries: in main.go, give this name to the first result of database.InitDB, in place of _"
}

// lineToPrint is the line for a route that the developer writes.
func (a *App) lineToPrint(route RouteInfo) string {
	guard := ""
	if route.Protected {
		guard = a.guardToPrint()
	}
	return route.Line(a.MuxName(), guard)
}

// APIMux is the first argument of api.RegisterRoutes in a line that the developer writes.
func (a *App) APIMux() string {
	mux, web := a.MuxName(), "http"
	if len(a.files) > 0 {
		web = cmp.Or(a.files[0].importName("net/http", web), web)
	}
	if mux == web {
		return mux + ".DefaultServeMux"
	}
	return mux
}

// MuxName is the name that has the function Handle, for a line that the developer writes.
func (a *App) MuxName() string {
	if p, err := a.place(); err == nil {
		return p.mux
	}
	if len(a.names) > 0 {
		return a.names[0]
	}
	return "http"
}

// otherAccess changes the route of a page from open to protected, or back. It returns nil
// if lvt cannot do this in the line of the route.
func (a *App) otherAccess(page Page) []edit {
	if page.guard != nil {
		arg := page.guard.Args[0]
		return []edit{{a.offset(page.guard.Pos()), a.offset(arg.Pos()), ""}, {a.offset(arg.End()), a.offset(page.guard.End()), ""}}
	}
	if a.signIn == nil || page.API || page.route == nil || page.Access == SignedIn {
		return nil
	}
	return a.protect(page, a.guardToPrint())
}

func (a *App) protect(page Page, guard string) []edit {
	open, end := guard+"(", ")"
	var edits []edit
	if name := page.route.Fun.(*ast.SelectorExpr).Sel; name.Name == "HandleFunc" {
		edits = append(edits, edit{a.offset(name.Pos()), a.offset(name.End()), "Handle"})
		open, end = open+cmp.Or(page.file.importName("net/http", "http"), "http")+".HandlerFunc(", "))"
	}
	from, to := a.offset(page.handler.Pos()), a.offset(page.handler.End())
	return append(edits, edit{from, from, open}, edit{to, to, end})
}

// isMade reports whether lvt gen auth protects a page: it has data and its package is in
// app/, or it has the uploads of the store of lvt. The home page, a health check and each
// handler from a different folder stay open.
func (a *App) isMade(p Page) bool {
	if p.store {
		return isUploads(p.Path)
	}
	return strings.HasPrefix(a.localDir(p.pkg), filepath.Join(a.root, "app")+string(filepath.Separator)) &&
		p.args > 0 && !strings.HasSuffix(p.pkg, "/app/home") && p.Path != "/" && p.Path != "/health" && !strings.HasPrefix(p.Path, "/health/")
}

// protectPages puts what lvt made behind the sign-in, if it can change the route. All other
// pages stay as they are.
func (a *App) protectPages() error {
	edits, done := map[*goFile][]edit{}, map[*ast.CallExpr]bool{}
	for _, page := range a.pages {
		if page.route == nil || page.Access == SignedIn || page.API || done[page.route] || !a.isMade(page) {
			continue
		}
		guard, err := a.guardAt(page.file, page.route.Pos())
		if err != nil {
			continue
		}
		var imports []string
		if !a.signIn.main {
			imports = append(imports, a.signIn.path)
		}
		needs, err := a.needs(page.file, page.route.Pos(), guard, imports...)
		if err != nil {
			continue
		}
		for _, e := range needs {
			if !slices.Contains(edits[page.file], e) { // from a different page
				edits[page.file] = append(edits[page.file], e)
			}
		}
		done[page.route] = true
		edits[page.file] = append(edits[page.file], a.protect(page, guard)...)
	}
	return a.write(edits)
}

// UpdateResourceTestsForAuth updates existing resource test files to include authentication.
// This is called when auth is generated to ensure existing resource tests still work
// with the newly protected routes.
func UpdateResourceTestsForAuth(projectRoot string, authConfig *AuthConfig) error {
	appDir := filepath.Join(projectRoot, "app")

	// Find all test files in app subdirectories
	entries, err := os.ReadDir(appDir)
	if err != nil {
		return fmt.Errorf("failed to read app directory: %w", err)
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		// Skip auth and home directories
		if entry.Name() == "auth" || entry.Name() == "home" {
			continue
		}

		resourceDir := filepath.Join(appDir, entry.Name())
		files, err := os.ReadDir(resourceDir)
		if err != nil {
			continue
		}

		for _, file := range files {
			if !strings.HasSuffix(file.Name(), "_test.go") {
				continue
			}

			testPath := filepath.Join(resourceDir, file.Name())
			if err := updateTestFileForAuth(testPath, authConfig); err != nil {
				// Log but don't fail - some tests might not need updating
				fmt.Printf("   Note: Could not update %s: %v\n", testPath, err)
			}
		}
	}

	return nil
}

// updateTestFileForAuth makes the WebSocket test in a file sign in first.
func updateTestFileForAuth(testPath string, authConfig *AuthConfig) error {
	content, err := os.ReadFile(testPath)
	if err != nil {
		return err
	}
	src := string(content)

	// Skip a test that signs in already, and one without a WebSocket
	const dialer = "websocket.Dialer{}"
	if strings.Contains(src, "cookiejar") || !strings.Contains(src, dialer) {
		return nil
	}
	for _, name := range []string{"serverURL", "serverLogs"} {
		if !strings.Contains(src, name) {
			return fmt.Errorf("the test has no %s to sign in with", name)
		}
	}

	src = strings.Replace(src, dialer, "websocket.Dialer{Jar: signIn(t, serverURL, serverLogs)}", 1)
	imports := []string{"fmt", "net/http", "net/http/cookiejar", "net/url"}
	if authConfig.EnableEmailConfirm || !authConfig.EnablePassword { // opens a link from a mail
		imports = append(imports, "regexp")
	}
	for _, pkg := range imports {
		if line := fmt.Sprintf("\t%q\n", pkg); !strings.Contains(src, line) {
			src = strings.Replace(src, "import (\n", "import (\n"+line, 1)
		}
	}
	buf := bytes.NewBufferString(src)
	if err := signInTemplate.Execute(buf, authConfig); err != nil {
		return err
	}
	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		return fmt.Errorf("the test does not parse after the change: %w", err)
	}
	return os.WriteFile(testPath, formatted, 0644)
}

// signInTemplate is the function that a resource test signs in with. It goes the
// way that the options of "lvt gen auth" leave open to a user: a password, after
// the link in the confirmation mail if there is one, or else a magic link.
var signInTemplate = template.Must(template.New("signIn").Parse(`
// signIn makes a user, as a person with a browser does, and returns the cookies
// of the session. The app writes its mails to the log.
func signIn(t *testing.T, serverURL string, serverLogs fmt.Stringer) http.CookieJar {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("Failed to create cookie jar: %v", err)
	}
	client := &http.Client{Jar: jar}

	submit := func(path string, form url.Values) {
		t.Helper()
		resp, err := client.PostForm(serverURL+path, form)
		if err != nil {
			t.Fatalf("Failed to submit %s: %v", path, err)
		}
		resp.Body.Close()
	}
{{- if or .EnableEmailConfirm (not .EnablePassword) }}
	openLink := func(path string) {
		t.Helper()
		link := regexp.MustCompile(regexp.QuoteMeta(path) + "\\?token=\\S+")
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if found := link.FindString(serverLogs.String()); found != "" {
				resp, err := client.Get(serverURL + found)
				if err != nil {
					t.Fatalf("Failed to open %s: %v", path, err)
				}
				resp.Body.Close()
				return
			}
		}
		t.Fatalf("No mail with a link to %s\nServer logs:\n%s", path, serverLogs.String())
	}
{{- end }}

	const email = "test@example.com"
{{- if .EnablePassword }}
	const password = "TestPassword123!"
	submit("/auth", url.Values{"lvt-action": {"Register"}, "email": {email}, "password": {password}})
{{- if .EnableEmailConfirm }}
	openLink("/auth/confirm")
{{- end }}
	submit("/auth/login", url.Values{"email": {email}, "password": {password}})
{{- else }}
	submit("/auth", url.Values{"lvt-action": {"MagicLink"}, "email": {email}})
	openLink("/auth/magic")
{{- end }}

	home, err := url.Parse(serverURL)
	if err != nil {
		t.Fatalf("Failed to parse %s: %v", serverURL, err)
	}
	for _, c := range jar.Cookies(home) {
		if c.Name == "{{ .TableName }}_token" {
			return jar
		}
	}
	t.Fatalf("The sign-in set no session cookie\nServer logs:\n%s", serverLogs.String())
	return nil
}
`))

// InjectAPIRegistration adds api.RegisterRoutes(mux, queries) and its import to main.go.
func InjectAPIRegistration(projectRoot, importPath string) error {
	a := ReadApp(projectRoot)
	for _, page := range a.pages {
		if page.API && page.pkg == importPath {
			return nil
		}
	}
	p, err := a.place()
	if err != nil {
		return err
	}
	mux := p.mux
	if p.muxID == defaultMux {
		mux += ".DefaultServeMux"
	}
	name := a.nameAt(p.file, p.pos, importPath, "api")
	if name == "" {
		return fmt.Errorf("%s has a different meaning for the name api", filepath.Base(p.file.path))
	}
	return a.addLine(p, fmt.Sprintf("%s.RegisterRoutes(%s, queries)", name, mux), importPath)
}
