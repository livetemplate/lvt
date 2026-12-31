package generator

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/livetemplate/lvt/internal/kits"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

type ViewData struct {
	PackageName   string
	ModuleName    string
	MainPackage   string // Package of the app's main.go (e.g., "./cmd/myapp")
	ViewName      string
	ViewNameLower string
	Kit           *kits.KitInfo // CSS framework kit (new)
	CSSFramework  string        // CSS framework: "tailwind", "bulma", "pico", "none" (for backward compatibility)
	DevMode       bool          // Use local client library instead of CDN
}

// isFirstHome reports whether app/home still has the handler of lvt new. A view can take
// its place. After lvt gen auth, main.go calls the handler in a different way.
func isFirstHome(basePath string) bool {
	src, err := os.ReadFile(filepath.Join(basePath, "app", "home", "home.go"))
	return err == nil && strings.Contains(string(src), "func Handler() http.Handler {\n\tresources := loadResources()")
}

func GenerateView(basePath, moduleName, viewName string, kitName, cssFramework string) (err error) {
	// Load kit using KitLoader
	kitLoader := kits.DefaultLoader()
	kit, err := kitLoader.Load(kitName)
	if err != nil {
		return fmt.Errorf("failed to load kit %q: %w", kitName, err)
	}

	// Inject CSS helpers if kit is CSS-agnostic
	if kit.Helpers == nil {
		if err := kit.SetHelpersForFramework(cssFramework); err != nil {
			return fmt.Errorf("failed to load CSS helpers for framework %q: %w", cssFramework, err)
		}
	}

	// Ensure view name is capitalized
	viewName = cases.Title(language.English).String(viewName)
	viewNameLower := strings.ToLower(viewName)

	if viewNameLower != "home" || !isFirstHome(basePath) {
		if err := isNewPackage(basePath, viewNameLower); err != nil {
			return err
		}
	}

	// Read dev mode setting from .lvtrc
	devMode := ReadDevMode(basePath)

	data := ViewData{
		PackageName:   viewNameLower,
		ModuleName:    moduleName,
		MainPackage:   mainPackage(basePath, moduleName),
		ViewName:      viewName,
		ViewNameLower: viewNameLower,
		Kit:           kit,
		CSSFramework:  cssFramework, // Keep for backward compatibility
		DevMode:       devMode,
	}

	// Create view directory
	viewDir := filepath.Join(basePath, "app", viewNameLower)
	u := &undo{}
	defer u.onError(&err)
	if err := u.mkdir(viewDir); err != nil {
		return fmt.Errorf("failed to create view directory: %w", err)
	}

	// Read templates using kit loader (checks project kits, user kits, then embedded)
	handlerTmpl, err := kitLoader.LoadKitTemplate(kitName, "view/handler.go.tmpl")
	if err != nil {
		return fmt.Errorf("failed to read handler template: %w", err)
	}

	templateTmpl, err := kitLoader.LoadKitTemplate(kitName, "view/template.tmpl.tmpl")
	if err != nil {
		return fmt.Errorf("failed to read template template: %w", err)
	}

	testTmpl, err := kitLoader.LoadKitTemplate(kitName, "view/test.go.tmpl")
	if err != nil {
		return fmt.Errorf("failed to read test template: %w", err)
	}

	// Generate handler
	if err := u.generate(string(handlerTmpl), data, filepath.Join(viewDir, viewNameLower+".go"), kit); err != nil {
		return fmt.Errorf("failed to generate handler: %w", err)
	}

	// Generate template and validate it parses correctly
	tmplPath := filepath.Join(viewDir, viewNameLower+".tmpl")
	if err := u.generate(string(templateTmpl), data, tmplPath, kit); err != nil {
		return fmt.Errorf("failed to generate template: %w", err)
	}
	if err := ValidateTemplate(tmplPath); err != nil {
		return err
	}

	// Generate consolidated test file (E2E + WebSocket). In an app with a sign-in the
	// test signs in, so that it also passes if the developer protects the page.
	testPath := filepath.Join(viewDir, viewNameLower+"_test.go")
	if err := u.generate(string(testTmpl), data, testPath, kit); err != nil {
		return fmt.Errorf("failed to generate test: %w", err)
	}
	app := ReadApp(basePath)
	app.signInTest(testPath, false)

	app.addRoutes(RouteInfo{
		Path:        "/" + viewNameLower,
		HandlerCall: viewNameLower + ".Handler()",
		ImportPath:  moduleName + "/app/" + viewNameLower,
	})

	// Register view for home page
	if err := RegisterResource(basePath, data.ViewName, "/"+viewNameLower, "view"); err != nil {
		fmt.Printf("⚠️  Could not register view in home page: %v\n", err)
	}

	return nil
}
