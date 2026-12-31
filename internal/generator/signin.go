package generator

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
)

// SignIn is the package app/auth of lvt gen auth. An app without it has none.
type SignIn struct {
	name        string // of the package
	constructor string // makes the controller with the method RequireAuth, from (queries, nil, "")
	tested      bool   // a test can sign in
	config      AuthConfig
}

// cookieName finds the table of the users: its name is in the name of the cookie.
var cookieName = regexp.MustCompile(`"(\w+)_token"`)

// written is the code of the sign-in that lets a visitor through or not, as lvt writes it
// now and as lvt v0.10.0 to v0.18.1 wrote it. NAME is a name of the app. What comes after the
// first lines of RequireAuth is only for a user, so a developer can add to it.
var written = map[string]*regexp.Regexp{
	"RequireAuth": body(`{ return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { user, err := c.GetCurrentUser(r) if err != nil { http.Redirect(w, r, "/auth", http.StatusSeeOther) return } REST`),
	"GetCurrentUser": body(`{ tok := cookie.Get(r, "NAME") if tok == "" { return nil, http.ErrNoCookie } userID, err := c.tokenOwner(tok, "session") `+readUser+`userID) `+giveUser,
		`{ tok := cookie.Get(r, "NAME") if tok == "" { return nil, http.ErrNoCookie } userToken`+readToken+`return nil, err } `+strings.TrimPrefix(readUser, noUser)+`userToken.NAME) `+giveUser),
	"tokenOwner": body(`{ row` + readToken + `return "", err } if row.Context != kind { return "", sql.ErrNoRows } return row.NAME, nil }`),
}

const (
	noUser    = `if err != nil { return nil, err } `
	readUser  = noUser + `user, err := c.queries.NAME(context.Background(), `
	readToken = `, err := c.queries.NAME(context.Background(), models.NAME{ Token: tok, ExpiresAt: sql.NullTime{Time: time.Now(), Valid: true}, }) if err != nil { `
	giveUser  = noUser + `return &user, nil }`
)

func body(texts ...string) *regexp.Regexp {
	for i, text := range texts {
		texts[i] = strings.NewReplacer("NAME", `\w+`, "REST", ".*").Replace(regexp.QuoteMeta(text))
	}
	return regexp.MustCompile("^(" + strings.Join(texts, "|") + ")$")
}

// readSignIn reads app/auth. The error says what is not as lvt writes it.
func (a *App) readSignIn() (*SignIn, error) {
	s := &SignIn{config: AuthConfig{TableName: "users"}}
	found, reads, controller, constructors := false, false, "", map[string]string{}
	var changed error
	paths, _ := filepath.Glob(filepath.Join(a.root, "app", "auth", "*.go"))
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		file, err := a.parse(p)
		if err != nil {
			src, _ := os.ReadFile(p)
			found, changed = found || strings.Contains(string(src), "RequireAuth"), err
			continue
		}
		s.name = file.ast.Name.Name
		for _, decl := range file.ast.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			params, results := typesOf(fn.Type.Params), typesOf(fn.Type.Results)
			switch fn.Name.Name {
			case "RequireAuth", "RequireConfirmed":
				found = true
				fits := fn.Recv != nil && slices.Equal(params, []string{"http.Handler"}) && slices.Equal(results, params)
				if fits && fn.Name.Name == "RequireAuth" {
					controller = typesOf(fn.Recv)[0]
				}
				if !fits || !written["RequireAuth"].MatchString(a.words(fn.Body)) {
					changed = a.at(fn, "has a "+fn.Name.Name+" that lvt did not write")
				}
			case "GetCurrentUser", "tokenOwner":
				reads = reads || fn.Name.Name == "GetCurrentUser"
				if !written[fn.Name.Name].MatchString(a.words(fn.Body)) {
					changed = a.at(fn, "has a "+fn.Name.Name+" that lvt did not write")
				}
			case "LogoutHandler":
				found = true
			case "PasswordLoginHandler":
				s.config.EnablePassword = true
			case "ConfirmEmailHandler":
				s.config.EnableEmailConfirm = true
			}
			if fn.Recv == nil && len(results) == 1 && file.importName("github.com/livetemplate/lvt/pkg/email", "email") == "email" &&
				slices.Equal(params, []string{"*models.Queries", "email.EmailSender", "string"}) {
				constructors[results[0]] = fn.Name.Name
			}
		}
		ast.Inspect(file.ast, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 2 && types.ExprString(call.Fun) == "cookie.Get" {
				if lit, ok := call.Args[1].(*ast.BasicLit); ok {
					if table := cookieName.FindStringSubmatch(lit.Value); table != nil {
						s.config.TableName, s.tested = table[1], true
					}
				}
			}
			return true
		})
	}
	if !found {
		return nil, changed
	}
	if !reads && changed == nil {
		changed = errors.New("app/auth has no GetCurrentUser")
	}
	s.constructor = constructors[controller]
	if s.constructor == "" && changed == nil {
		changed = errors.New("app/auth has no function that makes the controller of RequireAuth from (*models.Queries, email.EmailSender, string)")
	}
	return s, changed
}

// words is the code of a function without its comments and lines.
func (a *App) words(body *ast.BlockStmt) string {
	var code bytes.Buffer
	_ = format.Node(&code, a.fset, body)
	return strings.Join(strings.Fields(code.String()), " ")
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

// isGuard reports whether call lets only signed-in users through to its argument. The
// controller can be in a variable, as an older lvt wrote it.
func (a *App) isGuard(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || a.signIn == nil || len(call.Args) != 1 || !isGuardName(sel.Sel.Name) {
		return false
	}
	made := sel.X
	if id, ok := made.(*ast.Ident); ok {
		if values := a.values[a.info.ObjectOf(id)]; len(values) == 1 {
			made = values[0]
		}
	}
	maker, ok := made.(*ast.CallExpr)
	if !ok {
		return false
	}
	name, ok := maker.Fun.(*ast.SelectorExpr)
	return ok && name.Sel.Name == a.signIn.constructor && a.isAuth(a.imported(name.X))
}

// guard is the code that puts RequireAuth around a handler, up to the bracket. Each use makes
// a controller of its own: a line with it can stand anywhere, and main.go still compiles
// without it.
func (a *App) guard() string {
	if a.signIn.constructor == "" {
		return "authController.RequireAuth"
	}
	name := a.signIn.name
	if len(a.files) > 0 {
		name = cmp.Or(a.files[0].importName(a.authPath(), name), name)
	}
	return fmt.Sprintf(`%s.%s(queries, nil, "").RequireAuth`, name, a.signIn.constructor)
}

// authPath is the import path of app/auth in main.go, or "".
func (a *App) authPath() string {
	for _, spec := range a.files[0].ast.Imports {
		if a.isAuth(importOf(spec)) {
			return importOf(spec)
		}
	}
	return ""
}

// signInTest makes the test of a new page sign in. The page can be open for now, and
// needsLogin says that it is not.
func (a *App) signInTest(testPath string, needsLogin bool) {
	if a.signIn == nil {
		return
	}
	if !a.signIn.tested {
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

// UploadRoutes are the lines for main.go of a resource with file uploads. RequireAuth is
// also around the files. If main.go has a route for /uploads/, there is no second one.
func (a *App) UploadRoutes(pkg string, detailPages bool) []string {
	files := RouteInfo{Path: "/uploads/", HandlerCall: a.HTTPName() + `.StripPrefix("/uploads/", store.FileServer())`, Protected: a.HasSignIn()}
	var lines []string
	if !a.HasStore() {
		lines = append(lines, `store := storage.NewLocalStore("uploads", "/uploads")`)
	}
	if !a.HasUploads() {
		lines = append(lines, a.lineToPrint(files))
	}
	for _, route := range resourceRoutes(pkg, "", "(queries, store)", detailPages, a.HasSignIn()) {
		lines = append(lines, a.lineToPrint(route))
	}
	return lines
}

// HasStore reports whether main() has the variable store of a resource with file uploads.
func (a *App) HasStore() bool {
	for obj, values := range a.values {
		call, _ := values[0].(*ast.CallExpr)
		if call != nil && obj.Name() == "store" && obj.Parent() == a.pkg.Scope().Innermost(a.main.Body.Lbrace+1) && strings.HasSuffix(types.ExprString(call.Fun), ".NewLocalStore") {
			return true
		}
	}
	return false
}

// modulePath is the module name in go.mod, or "".
func modulePath(root string) string {
	src, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return ""
	}
	return modfile.ModulePath(src)
}
