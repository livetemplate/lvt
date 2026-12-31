package generator

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

// SignIn is the package of an app that lets a person sign in. It is nil in an app without one.
type SignIn struct {
	dir         string
	path        string // for the import; "" if it is package main
	name        string // of the package
	function    bool   // RequireAuth is a function, and not a method
	constructor string // makes the controller with the method RequireAuth, from (queries, nil, "")
	main        bool
	written     bool // by lvt: a test can sign in
	config      AuthConfig
}

var errSignIn = errors.New("lvt cannot use the sign-in of this app. It looks for RequireAuth(http.Handler) http.Handler, as a function or as a method of a controller that lvt can make")

// sessionCookie finds the table of the users: its name is in the name of the cookie.
var sessionCookie = regexp.MustCompile(`^(\w+)_token$`)

// findSignIn finds the package with RequireAuth. It can stand anywhere in the app, but
// app/auth comes first if main.go uses it, or if main.go uses no other. An error means that
// lvt cannot use the sign-in in main.go, or that there can be one in a folder that lvt
// cannot read.
func (a *App) findSignIn() (*SignIn, error) {
	var all, used []*SignIn
	var unread []string
	skip := func(at string, err error) {
		if failed := (*fs.PathError)(nil); errors.As(err, &failed) {
			at = failed.Path
		}
		unread = append(unread, a.rel(at))
	}
	imports, seen := map[string]string{filepath.Join(a.root, "app", "auth"): ""}, map[string]bool{}
	for _, file := range a.files {
		for _, spec := range file.ast.Imports {
			if p, err := strconv.Unquote(spec.Path.Value); err == nil && a.localDir(p) != "" {
				imports[a.localDir(p)] = p
			}
		}
	}
	read := func(dir string) {
		if seen[dir] {
			return
		}
		seen[dir] = true
		s, err := readSignIn(dir)
		if err != nil {
			skip(dir, err)
		}
		if s == nil {
			return
		}
		s.path = imports[dir]
		all = append(all, s)
		if s.main = len(a.files) > 0 && dir == filepath.Dir(a.files[0].path); s.main || s.path != "" {
			used = append(used, s)
		}
	}
	_ = filepath.WalkDir(a.root, func(dir string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			skip(dir, err)
			return fs.SkipDir
		case !d.IsDir():
			return nil
		case dir != a.root && notOfApp(dir):
			return fs.SkipDir
		}
		read(dir)
		return nil
	})
	for _, dir := range slices.Sorted(maps.Keys(imports)) { // also behind a link, which WalkDir does not follow
		read(dir)
	}
	a.unread = strings.Join(unread, " and ")
	if len(all) == 0 {
		if unread != nil {
			return nil, fmt.Errorf("lvt finds no sign-in, but it cannot read %s. If the sign-in is there, put its RequireAuth around the page", a.unread)
		}
		return nil, nil
	}
	if i := slices.IndexFunc(all, func(s *SignIn) bool { return s.dir == filepath.Join(a.root, "app", "auth") }); i >= 0 && (all[i].path != "" || len(used) == 0 || a.ownAuth) {
		used = nil
		if all[i].path != "" {
			used = all[i : i+1]
		}
		all = all[i : i+1]
	}
	switch {
	case len(used) == 0:
		return all[0], fmt.Errorf("main.go does not import %s, which has the sign-in", a.rel(all[0].dir))
	case len(used) > 1:
		return used[0], errors.New("main.go has more than one sign-in")
	case !used[0].function && used[0].constructor == "":
		return used[0], errSignIn
	}
	return used[0], nil
}

// notOfApp reports whether a folder in an app has no packages of the app.
func notOfApp(dir string) bool {
	_, nested := os.Stat(filepath.Join(dir, "go.mod"))
	name := filepath.Base(dir)
	return nested == nil || name == "vendor" || name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// rel is a folder of the app, relative to its root.
func (a *App) rel(dir string) string {
	rel, err := filepath.Rel(a.root, dir)
	if err != nil {
		return dir
	}
	return filepath.ToSlash(rel)
}

// SignInPackage says which RequireAuth lvt uses, or "".
func (a *App) SignInPackage() string {
	if a.signIn == nil || a.noSign != nil {
		return ""
	}
	from := "RequireAuth is from " + a.rel(a.signIn.dir)
	if note := a.UnreadNote(); note != "" {
		from += ". " + note
	}
	return from
}

// UnreadNote names what lvt cannot read, if the sign-in can be there, or "". An app that
// uses app/auth has its sign-in, if lvt can read RequireAuth there.
func (a *App) UnreadNote() string {
	if a.unread == "" || a.signIn == nil || a.noSign == nil && a.signIn.dir == filepath.Join(a.root, "app", "auth") {
		return ""
	}
	return fmt.Sprintf("lvt cannot read %s. If the sign-in is there, use its RequireAuth", a.unread)
}

// readSignIn reads the Go files of a folder. It returns nil if they have no sign-in. With an
// error it has read the other files.
func readSignIn(dir string) (*SignIn, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	s := &SignIn{dir: dir, config: AuthConfig{TableName: "users"}}
	found, controller, constructors := false, "", map[string]string{}
	var unread error
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") || strings.HasPrefix(filepath.Base(p), ".") {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			unread = err
			continue
		}
		// The parser also returns the readable part of a file with an error.
		file, err := parser.ParseFile(token.NewFileSet(), p, src, parser.SkipObjectResolution)
		if err != nil && bytes.Contains(src, []byte("RequireAuth")) {
			found = true
		}
		if file == nil {
			continue
		}
		s.name = file.Name.Name
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			params, results := typesOf(fn.Type.Params), typesOf(fn.Type.Results)
			switch fn.Name.Name {
			case "RequireAuth":
				found = true
				if slices.Equal(params, []string{"http.Handler"}) && slices.Equal(results, params) {
					s.function = fn.Recv == nil
					if fn.Recv != nil {
						controller = typesOf(fn.Recv)[0]
					}
				}
			case "LogoutHandler":
				found = true
			case "PasswordLoginHandler":
				s.config.EnablePassword = true
			case "ConfirmEmailHandler":
				s.config.EnableEmailConfirm = true
			}
			if fn.Recv == nil && fn.Name.IsExported() && len(results) == 1 && importsEmail(file) &&
				slices.Equal(params, []string{"*models.Queries", "email.EmailSender", "string"}) {
				constructors[results[0]] = fn.Name.Name
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 2 && types.ExprString(call.Fun) == "cookie.Get" {
				if lit, ok := call.Args[1].(*ast.BasicLit); ok {
					if table := sessionCookie.FindStringSubmatch(strings.Trim(lit.Value, `"`)); table != nil {
						s.config.TableName, s.written = table[1], true
					}
				}
			}
			return true
		})
	}
	if !found {
		return nil, unread
	}
	if controller != "" {
		s.constructor = constructors[controller]
	}
	return s, unread
}

// importsEmail: only the sender of lvt can be nil for sure.
func importsEmail(file *ast.File) bool {
	return slices.ContainsFunc(file.Imports, func(spec *ast.ImportSpec) bool {
		return spec.Name == nil && spec.Path.Value == `"github.com/livetemplate/lvt/pkg/email"`
	})
}

// typesOf gives the type of each parameter.
func typesOf(list *ast.FieldList) []string {
	var all []string
	if list != nil {
		for _, field := range list.List {
			for range max(1, len(field.Names)) {
				all = append(all, types.ExprString(field.Type))
			}
		}
	}
	return all
}

// isGuard reports whether call lets only signed-in users through to its argument.
func (s *SignIn) isGuard(a *App, call *ast.CallExpr) bool {
	if s == nil || len(call.Args) != 1 {
		return false
	}
	if id, ok := call.Fun.(*ast.Ident); ok {
		return s.main && s.function && id.Name == "RequireAuth" && a.funcs[a.info.Uses[id]] != nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "RequireAuth" && sel.Sel.Name != "RequireConfirmed" {
		return false
	}
	if s.main {
		method := a.info.Selections[sel]
		return method != nil && method.Obj().Pkg() == a.pkg
	}
	if s.path == "" {
		return false
	}
	if a.imported(sel.X) == s.path {
		return s.function
	}
	made := sel.X
	for range 20 { // steps through variables
		id, ok := made.(*ast.Ident)
		if !ok {
			break
		}
		values := a.values[a.info.ObjectOf(id)]
		if len(values) != 1 || values[0] == nil {
			return false
		}
		made = values[0]
	}
	if call, ok := made.(*ast.CallExpr); ok {
		if maker, ok := call.Fun.(*ast.SelectorExpr); ok {
			return a.imported(maker.X) == s.path
		}
	}
	return false
}

// guardAt is the code that puts a handler behind the sign-in at a place of main.go, up to
// the bracket. Each use makes a controller of its own: a line with it can stand anywhere,
// and main.go still compiles without it.
func (a *App) guardAt(file *goFile, at token.Pos) (string, error) {
	s := a.signIn
	if a.noSign != nil {
		return "", a.noSign
	}
	if s.main {
		return "RequireAuth", nil
	}
	name := a.nameAt(file, at, s.path, s.name)
	if name == "" {
		return "", fmt.Errorf("%s has a different meaning for the name %s", filepath.Base(file.path), s.name)
	}
	return s.guard(name), nil
}

func (s *SignIn) guard(name string) string {
	if s.function {
		return name + ".RequireAuth"
	}
	return fmt.Sprintf(`%s.%s(queries, nil, "").RequireAuth`, name, s.constructor)
}

// guardToPrint is guardAt for a line that the developer writes.
func (a *App) guardToPrint() string {
	switch s := a.signIn; {
	case !s.function && s.constructor == "":
		return "authController.RequireAuth"
	case s.main:
		return "RequireAuth"
	case len(a.files) == 0: // lvt cannot read main.go
		return s.guard(s.name)
	default:
		return s.guard(a.files[0].signInName(s))
	}
}

func (f *goFile) signInName(s *SignIn) string {
	if name := f.importName(s.path, s.name); name != "" {
		return name
	}
	return s.name
}

// SignInNote says why lvt cannot use the sign-in, or that it may have missed one, or "".
func (a *App) SignInNote() string {
	if a.noSign == nil {
		return ""
	}
	note := a.noSign.Error()
	if s := a.signIn; s != nil && !s.function && s.constructor == "" {
		note += ". In the lines to write, authController is your controller with the method RequireAuth"
	}
	if unread := a.UnreadNote(); unread != "" {
		note += ". " + unread
	}
	return note
}

// signInTest makes the test of a new page sign in. The page can be open for now, and
// needsLogin says that it is not.
func (a *App) signInTest(testPath string, needsLogin bool) {
	if a.signIn == nil {
		return
	}
	if !a.signIn.written {
		if needsLogin {
			fmt.Printf("⚠️  The test %s does not sign in, because lvt did not write the sign-in of this app. Add your login to it.\n", filepath.Base(testPath))
		}
		return
	}
	if err := updateTestFileForAuth(testPath, &a.signIn.config); err != nil {
		fmt.Printf("⚠️  Could not make the test %s sign in: %v\n", filepath.Base(testPath), err)
	}
}

// resourceRoutes are the routes of a resource. One with detail pages has two.
func resourceRoutes(pkg, moduleName, args string, detailPages, protected bool) []RouteInfo {
	route := RouteInfo{
		Path:        "/" + pkg,
		HandlerCall: pkg + ".Handler" + args,
		ImportPath:  moduleName + "/app/" + pkg,
		Protected:   protected,
	}
	if !detailPages {
		return []RouteInfo{route}
	}
	detail := route
	detail.Path += "/"
	return []RouteInfo{route, detail}
}

// UploadRoutes are the lines for main.go of a resource with file uploads. The sign-in is
// also for the files. If main.go has a route for /uploads/, there is no second one.
func (a *App) UploadRoutes(pkg string, detailPages bool) []string {
	files := RouteInfo{Path: "/uploads/", HandlerCall: `http.StripPrefix("/uploads/", store.FileServer())`, Protected: a.HasSignIn()}
	lines := []string{`store := storage.NewLocalStore("uploads", "/uploads")`}
	if !a.HasUploads() {
		lines = append(lines, a.lineToPrint(files))
	}
	for _, route := range resourceRoutes(pkg, "", "(queries, store)", detailPages, a.HasSignIn()) {
		lines = append(lines, a.lineToPrint(route))
	}
	return lines
}

// modulePath is the module name in go.mod, or "".
func modulePath(root string) string {
	src, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return ""
	}
	return modfile.ModulePath(src)
}
