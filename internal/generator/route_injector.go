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
	"regexp"
	"slices"
	"strings"
	"text/template"
)

// RouteInfo contains information about a route to be injected
type RouteInfo struct {
	Path        string // e.g., "/users"
	HandlerCall string // e.g., "users.Handler(queries)"
	ImportPath  string // e.g., "myapp/app/users"
	Protected   bool   // with RequireAuth around the handler
}

// Line is the line of main.go for the route. mux is the name that has the function Handle,
// and guard is the code of RequireAuth.
func (r RouteInfo) Line(mux, guard string) string {
	handler := r.HandlerCall
	if r.Protected {
		handler = guard + "(" + handler + ")"
	}
	return fmt.Sprintf("%s.Handle(%q, %s)", mux, r.Path, handler)
}

// todo is in the comment for new routes in main.go.
const todo = "TODO: Add routes here"

// place is where lvt adds lines to main(): after the comment "TODO: Add routes here", or
// after the last route.
type place struct {
	pos    token.Pos
	offset int // of the next line after it
	indent string
}

func (a *App) place() (p place, err error) {
	src, end := a.files[0].src, token.NoPos
	for _, r := range a.routes {
		if r.call.End() < a.server {
			p.pos, end = r.call.Pos(), r.call.End()
		}
	}
	for _, group := range a.files[0].ast.Comments {
		inside := slices.ContainsFunc(a.main.Body.List, func(s ast.Stmt) bool { return s.Pos() <= group.Pos() && group.Pos() < s.End() })
		if at := slices.IndexFunc(group.List, func(c *ast.Comment) bool { return strings.Contains(c.Text, todo) }); at >= 0 && !inside &&
			a.main.Body.Pos() < group.Pos() && group.Pos() < a.server && (a.mux == nil || a.mux.Pos() < group.Pos()) {
			p.pos, end = group.List[at].Pos(), group.End()
			break
		}
	}
	if !end.IsValid() {
		return p, fmt.Errorf("%s has no line \"%s\" in main()", a.rel(a.files[0].path), todo)
	}
	p.offset = a.offset(end)
	if next := bytes.IndexByte(src[p.offset:], '\n'); next >= 0 {
		p.offset += next + 1
	}
	start := a.offset(p.pos)
	line := src[bytes.LastIndexByte(src[:start], '\n')+1 : start]
	p.indent = string(line[:len(line)-len(bytes.TrimLeft(line, " \t"))])
	return p, nil
}

// means reports whether a name is the one of this package at a place of main(), or free
// there. lvt can import a package that the file does not have.
func (a *App) means(name string, at token.Pos, importPath string) bool {
	obj := a.lookup(name, at)
	pkg, ok := obj.(*types.PkgName)
	return obj == nil || ok && pkg.Imported().Path() == importPath
}

// HTTPName is the name of net/http in main.go.
func (a *App) HTTPName() string {
	if len(a.files) == 0 {
		return "http"
	}
	return cmp.Or(a.files[0].importName("net/http", "http"), "http")
}

// MuxName is the name that has the function Handle. If lvt is not sure, it is http.
func (a *App) MuxName() string {
	if a.mux != nil {
		return a.mux.Name()
	}
	return a.HTTPName()
}

// APIMux is the first argument of api.RegisterRoutes.
func (a *App) APIMux() string {
	if a.mux != nil {
		return a.mux.Name()
	}
	return a.HTTPName() + ".DefaultServeMux"
}

// queries finds the first result of database.InitDB(…) in main(), or the variable queries that
// main() makes with the package models. A resource needs it.
func (a *App) queries(before token.Pos) (*ast.Ident, *ast.AssignStmt) {
	if a.main == nil {
		return nil, nil
	}
	for _, stmt := range a.main.Body.List {
		assign, ok := stmt.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 || before.IsValid() && assign.End() > before {
			continue
		}
		name, _ := assign.Lhs[0].(*ast.Ident)
		made := false
		ast.Inspect(assign.Rhs[0], func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && name != nil {
				from := a.imported(sel.X)
				made = made || sel.Sel.Name == "InitDB" && strings.HasSuffix(from, "/database") || name.Name == "queries" && strings.HasSuffix(from, "/database/models")
			}
			return true
		})
		if made {
			return name, assign
		}
	}
	return nil, nil
}

// isVarOfMain reports whether x is a variable of main() itself, or _.
func (a *App) isVarOfMain(x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	obj := a.info.ObjectOf(id)
	return id.Name == "_" || obj != nil && obj.Parent() == a.pkg.Scope().Innermost(a.main.Body.Lbrace+1)
}

// edit replaces the bytes from start to end.
type edit struct {
	start, end int
	text       string
}

// applyEdits changes src, whose first byte has the offset base. The same edit for two pages
// counts one time.
func applyEdits(src []byte, base int, edits []edit) []byte {
	edits = slices.Clone(edits)
	slices.SortStableFunc(edits, func(x, y edit) int { return x.start - y.start })
	var out []byte
	at := base
	for _, e := range slices.Compact(edits) {
		out = append(out, src[at-base:e.start-base]...)
		out = append(out, e.text...)
		at = e.end
	}
	return append(out, src[at-base:]...)
}

// write changes main.go, if the result is Go code, and reads the app again.
func (a *App) write(edits []edit) error {
	file := a.files[0]
	src := applyEdits(file.src, 0, edits)
	if _, err := parser.ParseFile(token.NewFileSet(), file.path, src, parser.SkipObjectResolution); err != nil {
		return fmt.Errorf("lvt cannot change %s: %w", a.rel(file.path), err)
	}
	if err := os.WriteFile(file.path, src, 0o644); err != nil {
		return err
	}
	*a = *ReadApp(a.root)
	return a.unknown
}

// importEdit adds an import to main.go. It gives no edit if the file has it.
func (a *App) importEdit(importPath string) ([]edit, error) {
	file := a.files[0]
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
		return nil, fmt.Errorf("%s has no imports", a.rel(file.path))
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

// needs gives main.go the imports for new code at a place, and the variable queries.
func (a *App) needs(at token.Pos, code string, imports ...string) ([]edit, error) {
	var edits []edit
	for _, importPath := range imports {
		add, err := a.importEdit(importPath)
		if err != nil {
			return nil, err
		}
		edits = append(edits, add...)
	}
	if !strings.Contains(code, "queries") {
		return edits, nil
	}
	name, assign := a.queries(at)
	// A second variable queries of main() can have a different type.
	other := a.pkg.Scope().Innermost(a.main.Body.Lbrace + 1).Lookup("queries")
	switch {
	case name != nil && name.Name == "_" && other == nil:
		edits = append(edits, edit{a.offset(name.Pos()), a.offset(name.End()), "queries"})
		if to := a.offset(assign.TokPos); assign.Tok == token.ASSIGN { // := keeps the variables of main()
			if !slices.ContainsFunc(assign.Lhs[1:], func(x ast.Expr) bool { return !a.isVarOfMain(x) }) {
				return append(edits, edit{to, to, ":"}), nil
			}
			break
		}
		return edits, nil
	case name != nil && name.Name == "queries" && a.info.ObjectOf(name) == a.lookup("queries", at):
		return edits, nil
	}
	return nil, errors.New("main() has no variable queries from database.InitDB before this place")
}

// addLine adds a line at the place.
func (a *App) addLine(p place, line string, imports ...string) error {
	edits, err := a.needs(p.pos, line, imports...)
	if err != nil {
		return err
	}
	return a.write(append(edits, edit{p.offset, p.offset, p.indent + line + "\n"}))
}

// addRoute adds a route to main.go. A route that main.go has stays as it is.
func (a *App) addRoute(route RouteInfo) error {
	if a.unknown != nil {
		return a.unknown
	}
	p, err := a.place()
	if err != nil {
		return err
	}
	for _, there := range a.routes {
		if there.path == route.Path {
			if call, _, _ := strings.Cut(route.HandlerCall, "("); strings.Contains(a.source(there.call), call+"(") {
				return nil
			}
			return fmt.Errorf("main.go has a different handler for %s", route.Path)
		}
	}
	names := map[string]string{path.Base(route.ImportPath): route.ImportPath}
	if a.mux == nil {
		names[a.HTTPName()] = "net/http"
	}
	guard := ""
	if route.Protected {
		guard = a.guard()
		name, _, _ := strings.Cut(guard, ".")
		names[name] = a.authPath()
	}
	for name, importPath := range names {
		if !a.means(name, p.pos, importPath) {
			return fmt.Errorf("main.go has a different meaning for the name %s. Import %q with a name of your own, and use this name in the lines", name, importPath)
		}
	}
	return a.addLine(p, route.Line(a.MuxName(), guard), route.ImportPath)
}

// addRoutes adds the routes of a page to main.go. If lvt cannot do it, it prints the lines
// that the developer has to write, and returns false.
func (a *App) addRoutes(routes ...RouteInfo) bool {
	for i, route := range routes {
		if err := a.addRoute(route); err != nil {
			a.printLines(err, routes[i:])
			return false
		}
	}
	return true
}

func (a *App) printLines(err error, routes []RouteInfo) {
	var paths, lines, protected []string
	for _, route := range routes {
		paths = append(paths, route.Path)
		lines = append(lines, "     "+a.lineToPrint(route))
		if a.HasSignIn() && !route.Protected && path.Base(route.ImportPath) != "auth" {
			route.Protected = true
			protected = append(protected, "     "+a.lineToPrint(route))
		}
	}
	fmt.Printf("⚠️  lvt added no route for %s: %s.\n", strings.Join(paths, " and "), a.reason(err))
	fmt.Printf("   Import %q and write in main.go:\n%s\n", routes[0].ImportPath, strings.Join(lines, "\n"))
	if protected != nil {
		fmt.Printf("   Or, with RequireAuth around the page:\n%s\n", strings.Join(protected, "\n"))
	}
	for _, note := range a.Notes(append(lines, protected...)...) {
		fmt.Printf("   %s\n", note)
	}
}

func (a *App) reason(err error) string {
	if err == a.unknown {
		return "it does not know all routes of this app, because " + err.Error()
	}
	return err.Error()
}

// NoGuardNote is for an app whose routes lvt does not know.
const NoGuardNote = "lvt puts no sign-in around a line without RequireAuth."

// Notes are what a developer has to know about lines that he writes in main.go.
func (a *App) Notes(lines ...string) []string {
	var notes []string
	has := func(text string) bool {
		return slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, text) })
	}
	if !a.served {
		notes = append(notes, "Write the name of your mux or router in place of "+a.HTTPName()+". A router can need a different path for a folder, such as /posts/* for /posts/.")
	}
	if name, _ := a.queries(token.NoPos); has("queries") && (name == nil || name.Name != "queries") {
		notes = append(notes, "The lines need the variable queries: in main.go, give this name to the first result of database.InitDB.")
	}
	if has("authController") {
		notes = append(notes, "authController is your controller with the method RequireAuth.")
	}
	if a.unknown != nil && a.HasSignIn() {
		notes = append(notes, NoGuardNote)
	}
	return notes
}

// lineToPrint is the line for a route that the developer writes.
func (a *App) lineToPrint(route RouteInfo) string {
	guard := ""
	if route.Protected {
		guard = a.guard()
	}
	return route.Line(a.MuxName(), guard)
}

// otherLine puts RequireAuth around the page of a route, or takes it away. It returns nil
// if lvt cannot do this in the line of the route.
func (a *App) otherLine(page Page) []edit {
	if page.guard != nil {
		arg := page.guard.Args[0]
		return []edit{{a.offset(page.guard.Pos()), a.offset(arg.Pos()), ""}, {a.offset(arg.End()), a.offset(page.guard.End()), ""}}
	}
	if a.signIn == nil || page.API || page.Around == RequireAuth {
		return nil
	}
	return a.protect(page)
}

func (a *App) protect(page Page) []edit {
	open, end := a.guard()+"(", ")"
	var edits []edit
	if name := page.route.Fun.(*ast.SelectorExpr).Sel; name.Name == "HandleFunc" {
		edits = append(edits, edit{a.offset(name.Pos()), a.offset(name.End()), "Handle"})
		open, end = open+a.HTTPName()+".HandlerFunc(", "))"
	}
	from, to := a.offset(page.route.Args[1].Pos()), a.offset(page.route.Args[1].End())
	return append(edits, edit{from, from, open}, edit{to, to, end})
}

// isMade reports whether lvt gen auth puts RequireAuth around a page: it has data and its package is in
// app/, or it has the uploads of the store of lvt. The home page, a health check and each
// handler from a different folder stay as they are.
func (a *App) isMade(p Page) bool {
	if p.store {
		return isUploads(p.Path)
	}
	return a.inApp(p.pkg) && p.call != nil &&
		len(p.call.Args) > 0 && !strings.HasSuffix(p.pkg, "/app/home") && p.Path != "/" && p.Path != "/health" && !strings.HasPrefix(p.Path, "/health/")
}

// protectPages puts RequireAuth around what lvt made, if it can change the route. All other
// pages stay as they are.
func (a *App) protectPages() error {
	var edits []edit
	for _, page := range a.pages {
		if page.Around == RequireAuth || page.API || !a.isMade(page) {
			continue
		}
		needs, err := a.needs(page.route.Pos(), "queries")
		if err != nil {
			continue
		}
		edits = append(append(edits, needs...), a.protect(page)...)
	}
	return a.write(edits)
}

// UpdateResourceTestsForAuth updates existing resource test files to include authentication.
// This is called when auth is generated to ensure existing resource tests still work
// with RequireAuth around the routes.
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
	switch there, err := signInOf(testPath, src); {
	case err != nil:
		return err
	case there: // in a second file with tests
		return os.WriteFile(testPath, []byte(src), 0o644)
	}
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

var (
	packageLine = regexp.MustCompile(`(?m)^package \w+`)
	signInLine  = regexp.MustCompile(`(?m)^(func|var|const|type) signIn\b.*`)
)

// signInOf reports whether the package of a test has the function signIn of lvt. It gives an
// error if signIn is something else there.
func signInOf(testPath, src string) (there bool, err error) {
	ours := signInLine.FindString(signInTemplate.Root.String())
	paths, _ := filepath.Glob(filepath.Join(filepath.Dir(testPath), "*.go"))
	for _, p := range paths {
		other, err := os.ReadFile(p)
		if err != nil || packageLine.FindString(string(other)) != packageLine.FindString(src) {
			continue
		}
		if line := signInLine.FindString(string(other)); line == ours {
			there = true
		} else if line != "" {
			return false, fmt.Errorf("%s has a signIn of its own", filepath.Base(p))
		}
	}
	return there, nil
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

// InjectAPIRegistration adds api.RegisterRoutes(mux, queries) and its import to main.go. If
// lvt cannot do it, it prints the lines that the developer has to write.
func InjectAPIRegistration(projectRoot, importPath string) {
	a := ReadApp(projectRoot)
	if slices.ContainsFunc(a.Pages(""), func(page Page) bool { return page.API }) {
		return
	}
	err := a.unknown
	if err == nil {
		var p place
		if p, err = a.place(); err == nil && !a.means("api", p.pos, importPath) {
			err = fmt.Errorf("main.go has a different meaning for the name api. Import %q with a name of your own, and use this name in the lines", importPath)
		}
		if err == nil {
			err = a.addLine(p, fmt.Sprintf("api.RegisterRoutes(%s, queries)", a.APIMux()), importPath)
		}
	}
	if err == nil {
		return
	}
	lines := []string{"     api.RegisterRoutes(" + a.APIMux() + ", queries)"}
	if !a.served { // a router is not an *http.ServeMux
		lines = []string{"     apiMux := " + a.HTTPName() + ".NewServeMux()", "     api.RegisterRoutes(apiMux, queries)", "     " + a.MuxName() + `.Handle("/api/", apiMux)`}
	}
	fmt.Printf("⚠️  lvt added no route for the API: %s.\n", a.reason(err))
	fmt.Printf("   Import %q and write in main.go:\n%s\n", importPath, strings.Join(lines, "\n"))
	for _, note := range a.Notes(lines...) {
		fmt.Printf("   %s\n", note)
	}
}
