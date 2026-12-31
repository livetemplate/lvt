package generator

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// SignIn is the sign-in of an app, from "lvt gen auth". It is nil in an app without one.
type SignIn struct {
	guard  string // puts a handler behind the sign-in in main.go: auth.NewUserController(queries, nil, "").RequireAuth
	config AuthConfig
}

// sessionCookie finds the table of the users: its name is in the name of the cookie.
var sessionCookie = regexp.MustCompile(`cookie\.Get\(\w+, "(\w+)_token"\)`)

// ofSignIn is code that only the package of a sign-in has. A page can have the name auth too.
var ofSignIn = regexp.MustCompile(`\) RequireAuth\(|func LogoutHandler\(`)

// ReadSignIn reads the sign-in from app/auth and main.go. An error means that the app
// can have a sign-in, but lvt does not know how main.go can use it. The SignIn then calls
// the controller authController, for a message.
func ReadSignIn(projectRoot string) (*SignIn, error) {
	s, err := readSignIn(projectRoot)
	if err != nil {
		err = fmt.Errorf("%w. In the line to write, authController is your controller from app/auth", err)
	}
	return s, err
}

func readSignIn(projectRoot string) (*SignIn, error) {
	dir := filepath.Join(projectRoot, "app", "auth")
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	s := &SignIn{guard: "authController.RequireAuth", config: AuthConfig{TableName: "users"}}
	if err != nil {
		return s, err
	}
	controller, constructors, found := "", map[string]string{}, false
	for _, entry := range files {
		path := filepath.Join(dir, entry.Name())
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return s, err
		}
		if table := sessionCookie.FindSubmatch(src); table != nil {
			s.config.TableName = string(table[1])
		}
		found = found || ofSignIn.Match(src)
		file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			continue // then the controller or its function is not found
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			switch fn.Name.Name {
			case "RequireAuth":
				if fn.Recv != nil && fn.Type.Params.NumFields() == 1 {
					controller = pointerTo(fn.Recv)
				}
			case "PasswordLoginHandler":
				s.config.EnablePassword = true
			case "ConfirmEmailHandler":
				s.config.EnableEmailConfirm = true
			}
			if fn.Recv == nil && fn.Name.IsExported() && fn.Type.Params.NumFields() == 3 {
				constructors[pointerTo(fn.Type.Results)] = fn.Name.Name
			}
		}
	}
	if !found {
		return nil, nil
	}
	constructor := constructors[controller]
	if controller == "" || constructor == "" {
		return s, errors.New("app/auth has no controller with RequireAuth that lvt can make")
	}
	name, err := importedAs(findMainGo(projectRoot), "/app/auth")
	if err != nil {
		return s, err
	}
	s.guard = fmt.Sprintf(`%s.%s(queries, nil, "").RequireAuth`, name, constructor)
	return s, nil
}

// Protect puts a handler of main.go behind the sign-in. Each call makes a controller of
// its own: a line with it can stand anywhere, and main.go still compiles without it.
func (s *SignIn) Protect(handler string) string {
	if s == nil {
		return handler
	}
	return s.guard + "(" + handler + ")"
}

// pointerTo gives T for a list with only a *T.
func pointerTo(list *ast.FieldList) string {
	if list.NumFields() == 1 {
		if star, ok := list.List[0].Type.(*ast.StarExpr); ok {
			if name, ok := star.X.(*ast.Ident); ok {
				return name.Name
			}
		}
	}
	return ""
}

// importedAs is the name that a Go file has for the package whose path ends with suffix.
func importedAs(goFile, suffix string) (string, error) {
	if goFile == "" {
		return "", errors.New("the app has no cmd/*/main.go")
	}
	file, err := parser.ParseFile(token.NewFileSet(), goFile, nil, parser.ImportsOnly)
	if err != nil {
		return "", err
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || !strings.HasSuffix(path, suffix) {
			continue
		}
		if spec.Name == nil {
			return suffix[strings.LastIndex(suffix, "/")+1:], nil
		}
		if spec.Name.Name != "_" && spec.Name.Name != "." {
			return spec.Name.Name, nil
		}
	}
	return "", fmt.Errorf("main.go does not import %s", strings.TrimPrefix(suffix, "/"))
}

// Route is a line of main.go that serves a page.
type Route struct {
	Path  string // "" if it stands on a different line
	Line  string
	Open  bool   // no sign-in on this line
	Other string // the line for the other case: with the sign-in, or for everyone. Empty if lvt cannot tell
}

var (
	requires  = regexp.MustCompile(`\.Require\w+\(`)
	routePath = regexp.MustCompile(`\w+\.Handle\("([^"]+)"`)
)

// Routes finds the lines of main.go that serve the pages of the package pkg.
func (s *SignIn) Routes(projectRoot, pkg string) []Route {
	src, err := os.ReadFile(findMainGo(projectRoot))
	if err != nil {
		return nil
	}
	handler := regexp.MustCompile(`\b` + regexp.QuoteMeta(pkg) + `\.Handler\([^()]*\)`)
	var routes []Route
	for line := range strings.Lines(withoutComments(string(src))) {
		call := handler.FindString(line)
		if call == "" {
			continue
		}
		route := Route{Line: strings.TrimSpace(line), Open: !requires.MatchString(line)}
		if path := routePath.FindStringSubmatch(line); path != nil {
			route.Path = path[1]
		}
		from, to := s.Protect(call), call
		if route.Open {
			from, to = to, from
		}
		if other := strings.Replace(route.Line, from, to, 1); other != route.Line {
			route.Other = other
		}
		routes = append(routes, route)
	}
	return routes
}

// resourceRoutes are the routes of a resource. One with detail pages has two.
func resourceRoutes(pkg, moduleName, args string, detailPages bool, signIn *SignIn) []RouteInfo {
	route := RouteInfo{
		Path:        "/" + pkg,
		PackageName: pkg,
		HandlerCall: pkg + ".Handler" + args,
		ImportPath:  moduleName + "/app/" + pkg,
		SignIn:      signIn,
	}
	if !detailPages {
		return []RouteInfo{route}
	}
	detail := route
	detail.Path += "/"
	return []RouteInfo{route, detail}
}

// UploadRoutes are the lines for main.go of a resource with file uploads. The sign-in is
// also for the files.
func (s *SignIn) UploadRoutes(projectRoot, pkg string, detailPages bool) []string {
	src, _ := os.ReadFile(findMainGo(projectRoot))
	add := handleFunc(string(src))
	files := RouteInfo{Path: "/uploads/", HandlerCall: `http.StripPrefix("/uploads/", store.FileServer())`, SignIn: s}
	lines := []string{`store := storage.NewLocalStore("uploads", "/uploads")`, files.Line(add)}
	for _, route := range resourceRoutes(pkg, "", "(queries, store)", detailPages, s) {
		lines = append(lines, route.Line(add))
	}
	return lines
}

// addRoutes adds routes to main.go. It adds none if err is not nil, or if main.go has no
// place for them. Then it prints the lines that the developer has to write.
func addRoutes(projectRoot string, err error, routes ...RouteInfo) {
	mainGo := findMainGo(projectRoot)
	if err == nil && mainGo == "" {
		err = errors.New("the app has no cmd/*/main.go")
	}
	for _, route := range routes {
		if err == nil {
			err = InjectRoute(mainGo, route)
		}
		if err != nil {
			src, _ := os.ReadFile(mainGo)
			fmt.Printf("⚠️  lvt added no route for %s: %v\n", route.Path, err)
			fmt.Printf("   Import %q and write in main.go: %s\n", route.ImportPath, route.Line(handleFunc(string(src))))
			if signIn, _ := ReadSignIn(projectRoot); route.SignIn == nil && signIn != nil {
				route.SignIn = signIn
				fmt.Printf("   Everyone can then open this page. To put it behind the sign-in, write: %s\n", route.Line(handleFunc(string(src))))
			}
		}
	}
}

// handleFunc is the function that main.go adds a route with. The templates call an
// explicit mux "mux". lvt does not know another name.
func handleFunc(mainGo string) string {
	if strings.Contains(mainGo, "mux.Handle(") || strings.Contains(mainGo, "mux := http.NewServeMux()") {
		return "mux.Handle"
	}
	return "http.Handle"
}
