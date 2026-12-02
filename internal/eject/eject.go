// Package eject provides functionality to eject component source code
// from the components library to a user's project.
package eject

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/livetemplate/lvt/components"
)

// ComponentInfo holds information about an ejectable component.
type ComponentInfo struct {
	Name        string
	Package     string // e.g., "github.com/livetemplate/lvt/components/dropdown"
	Description string
	Templates   []string
}

// AvailableComponents returns the list of components that can be ejected.
// Each component's Templates come from the template files the component
// embeds, so the list cannot drift from what the component ships.
func AvailableComponents() []ComponentInfo {
	infos := componentCatalog()
	templates := embeddedTemplates()
	for i := range infos {
		infos[i].Templates = templates[infos[i].Name]
	}
	return infos
}

// embeddedTemplates maps each component to the template variants it embeds:
// one per .tmpl file, named after the file. Files starting with "_" hold
// shared partials, not variants, and are left out. "default" sorts first.
func embeddedTemplates() map[string][]string {
	result := make(map[string][]string)
	for _, set := range components.All() {
		files, err := fs.Glob(set.FS, set.Pattern)
		if err != nil {
			continue
		}
		var names []string
		for _, f := range files {
			name := strings.TrimSuffix(path.Base(f), ".tmpl")
			if strings.HasPrefix(name, "_") {
				continue
			}
			names = append(names, name)
		}
		sort.Slice(names, func(i, j int) bool {
			if (names[i] == "default") != (names[j] == "default") {
				return names[i] == "default"
			}
			return names[i] < names[j]
		})
		result[set.Namespace] = names
	}
	return result
}

// componentCatalog lists the ejectable components without their templates.
func componentCatalog() []ComponentInfo {
	return []ComponentInfo{
		{Name: "accordion", Package: "github.com/livetemplate/lvt/components/accordion", Description: "Collapsible content sections"},
		{Name: "autocomplete", Package: "github.com/livetemplate/lvt/components/autocomplete", Description: "Search with suggestions"},
		{Name: "breadcrumbs", Package: "github.com/livetemplate/lvt/components/breadcrumbs", Description: "Navigation breadcrumb trail"},
		{Name: "datatable", Package: "github.com/livetemplate/lvt/components/datatable", Description: "Data tables with sorting/pagination"},
		{Name: "datepicker", Package: "github.com/livetemplate/lvt/components/datepicker", Description: "Date selection"},
		{Name: "drawer", Package: "github.com/livetemplate/lvt/components/drawer", Description: "Slide-out panels"},
		{Name: "dropdown", Package: "github.com/livetemplate/lvt/components/dropdown", Description: "Dropdown menus"},
		{Name: "menu", Package: "github.com/livetemplate/lvt/components/menu", Description: "Navigation menus"},
		{Name: "modal", Package: "github.com/livetemplate/lvt/components/modal", Description: "Modal dialogs"},
		{Name: "popover", Package: "github.com/livetemplate/lvt/components/popover", Description: "Rich content popovers"},
		{Name: "progress", Package: "github.com/livetemplate/lvt/components/progress", Description: "Progress indicators"},
		{Name: "rating", Package: "github.com/livetemplate/lvt/components/rating", Description: "Star ratings"},
		{Name: "skeleton", Package: "github.com/livetemplate/lvt/components/skeleton", Description: "Loading placeholders"},
		{Name: "tabs", Package: "github.com/livetemplate/lvt/components/tabs", Description: "Tab navigation"},
		{Name: "tagsinput", Package: "github.com/livetemplate/lvt/components/tagsinput", Description: "Tag/chip input"},
		{Name: "timeline", Package: "github.com/livetemplate/lvt/components/timeline", Description: "Event timelines"},
		{Name: "timepicker", Package: "github.com/livetemplate/lvt/components/timepicker", Description: "Time selection"},
		{Name: "toast", Package: "github.com/livetemplate/lvt/components/toast", Description: "Toast notifications"},
		{Name: "toggle", Package: "github.com/livetemplate/lvt/components/toggle", Description: "Toggle switches"},
		{Name: "tooltip", Package: "github.com/livetemplate/lvt/components/tooltip", Description: "Tooltips"},
	}
}

// FindComponent returns component info by name, or nil if not found.
func FindComponent(name string) *ComponentInfo {
	for _, c := range AvailableComponents() {
		if c.Name == name {
			return &c
		}
	}
	return nil
}

// EjectOptions configures the eject operation.
type EjectOptions struct {
	// ComponentName is the name of the component to eject.
	ComponentName string

	// DestDir is the destination directory (default: internal/components/<name>).
	DestDir string

	// ModuleName is the current project's Go module name.
	ModuleName string

	// Force overwrites existing files.
	Force bool
}

// EjectComponent copies the full component source to the user's project.
func EjectComponent(opts EjectOptions) error {
	comp := FindComponent(opts.ComponentName)
	if comp == nil {
		return fmt.Errorf("unknown component: %s\nRun 'lvt component list' to see available components", opts.ComponentName)
	}

	// Determine destination directory
	destDir := opts.DestDir
	if destDir == "" {
		destDir = filepath.Join("internal", "components", opts.ComponentName)
	}

	// Check if destination exists
	if !opts.Force {
		if _, err := os.Stat(destDir); err == nil {
			return fmt.Errorf("destination already exists: %s\nUse --force to overwrite", destDir)
		}
	}

	// Find the component source in Go module cache
	srcDir, err := findModulePath(comp.Package)
	if err != nil {
		return fmt.Errorf("component not found in module cache: %v\nRun 'go get %s' first", err, comp.Package)
	}

	// Create destination directory
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return fmt.Errorf("failed to create directory: %v", err)
	}

	// Copy all files
	files, err := copyDir(srcDir, destDir)
	if err != nil {
		return fmt.Errorf("failed to copy files: %v", err)
	}

	// Update package imports in copied files if module name is provided
	if opts.ModuleName != "" {
		newPkg := opts.ModuleName + "/internal/components/" + opts.ComponentName
		for _, file := range files {
			if strings.HasSuffix(file, ".go") {
				if err := updateImports(file, comp.Package, newPkg); err != nil {
					fmt.Printf("Warning: failed to update imports in %s: %v\n", file, err)
				}
			}
		}
	}

	fmt.Printf("✅ Ejected %s to %s\n", opts.ComponentName, destDir)
	fmt.Println()
	fmt.Println("Ejected files:")
	for _, f := range files {
		rel, _ := filepath.Rel(destDir, f)
		fmt.Printf("  - %s\n", rel)
	}
	fmt.Println()
	fmt.Println("Next steps:")
	fmt.Printf("  1. Update your imports from:\n")
	fmt.Printf("       %s\n", comp.Package)
	fmt.Printf("     to:\n")
	if opts.ModuleName != "" {
		fmt.Printf("       %s/internal/components/%s\n", opts.ModuleName, opts.ComponentName)
	} else {
		fmt.Printf("       yourmodule/internal/components/%s\n", opts.ComponentName)
	}
	fmt.Printf("  2. Customize the component as needed\n")

	return nil
}

// EjectTemplateOptions configures template-only ejection.
type EjectTemplateOptions struct {
	// ComponentName is the name of the component.
	ComponentName string

	// TemplateName is the template variant to eject.
	TemplateName string

	// DestDir is the destination directory (default: internal/templates).
	DestDir string

	// Force overwrites existing files.
	Force bool
}

// EjectTemplate copies only the template file to the user's project.
func EjectTemplate(opts EjectTemplateOptions) error {
	comp := FindComponent(opts.ComponentName)
	if comp == nil {
		return fmt.Errorf("unknown component: %s\nRun 'lvt component list' to see available components", opts.ComponentName)
	}

	// Validate template name
	found := false
	for _, t := range comp.Templates {
		if t == opts.TemplateName {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("unknown template '%s' for component '%s'\nAvailable: %v", opts.TemplateName, opts.ComponentName, comp.Templates)
	}

	// Determine destination
	destDir := opts.DestDir
	if destDir == "" {
		destDir = filepath.Join("internal", "templates")
	}

	destFile := filepath.Join(destDir, fmt.Sprintf("%s-%s.tmpl", opts.ComponentName, opts.TemplateName))

	// Check if destination exists
	if !opts.Force {
		if _, err := os.Stat(destFile); err == nil {
			return fmt.Errorf("destination already exists: %s\nUse --force to overwrite", destFile)
		}
	}

	// Find the component source in Go module cache
	srcDir, err := findModulePath(comp.Package)
	if err != nil {
		return fmt.Errorf("component not found in module cache: %v\nRun 'go get %s' first", err, comp.Package)
	}

	// Find the template file
	srcFile := filepath.Join(srcDir, "templates", opts.TemplateName+".tmpl")
	if _, err := os.Stat(srcFile); os.IsNotExist(err) {
		return fmt.Errorf("template file not found: %s", srcFile)
	}

	// Create destination directory
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return fmt.Errorf("failed to create directory: %v", err)
	}

	// Copy the template file
	if err := copyFile(srcFile, destFile); err != nil {
		return fmt.Errorf("failed to copy template: %v", err)
	}

	fmt.Printf("✅ Ejected template to %s\n", destFile)
	fmt.Println()
	fmt.Println("The template will automatically override the library version.")
	fmt.Println("The Go logic remains in the library and updates with 'go get -u'.")

	return nil
}

// findModulePath locates a package in the Go module cache.
func findModulePath(pkg string) (string, error) {
	// Use 'go list' to find the module directory
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", pkg)
	output, err := cmd.Output()
	if err != nil {
		// Try without the module flag for packages
		cmd = exec.Command("go", "list", "-f", "{{.Dir}}", pkg)
		output, err = cmd.Output()
		if err != nil {
			return "", fmt.Errorf("package not found: %s", pkg)
		}
	}

	dir := strings.TrimSpace(string(output))
	if dir == "" {
		return "", fmt.Errorf("empty module path for: %s", pkg)
	}

	return dir, nil
}

// copyDir recursively copies a directory and returns list of copied files.
func copyDir(src, dst string) ([]string, error) {
	var copied []string

	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Calculate relative path
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}

		// Skip hidden files and test files
		if strings.HasPrefix(filepath.Base(path), ".") {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}

		destPath := filepath.Join(dst, rel)

		if info.IsDir() {
			return os.MkdirAll(destPath, info.Mode())
		}

		if err := copyFile(path, destPath); err != nil {
			return err
		}
		copied = append(copied, destPath)

		return nil
	})

	return copied, err
}

// copyFile copies a single file.
func copyFile(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	dstFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer dstFile.Close()

	_, err = io.Copy(dstFile, srcFile)
	return err
}

// updateImports updates import paths in a Go file.
// Only replaces within import statements to avoid false positives in comments/strings.
// Handles both exact package matches and subpackage imports (e.g., oldPkg/internal).
func updateImports(file, oldPkg, newPkg string) error {
	content, err := os.ReadFile(file)
	if err != nil {
		return err
	}

	lines := strings.Split(string(content), "\n")
	inImportBlock := false
	modified := false

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)

		// Track import block boundaries
		if strings.HasPrefix(trimmed, "import (") {
			inImportBlock = true
			continue
		}
		if inImportBlock && trimmed == ")" {
			inImportBlock = false
			continue
		}

		// Check for single-line import
		isSingleImport := strings.HasPrefix(trimmed, "import \"") || strings.HasPrefix(trimmed, "import\t\"")

		// Only replace within import statements
		if (inImportBlock || isSingleImport) && strings.Contains(line, oldPkg) {
			// Check for exact match: "oldPkg"
			if strings.Contains(line, "\""+oldPkg+"\"") {
				lines[i] = strings.Replace(line, "\""+oldPkg+"\"", "\""+newPkg+"\"", 1)
				modified = true
			} else if strings.Contains(line, "\""+oldPkg+"/") {
				// Check for subpackage match: "oldPkg/subpkg"
				lines[i] = strings.Replace(line, "\""+oldPkg+"/", "\""+newPkg+"/", 1)
				modified = true
			}
		}
	}

	if !modified {
		return nil
	}

	return os.WriteFile(file, []byte(strings.Join(lines, "\n")), 0644)
}

// GetModuleName attempts to get the current Go module name from go.mod.
func GetModuleName() (string, error) {
	cmd := exec.Command("go", "list", "-m")
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}
