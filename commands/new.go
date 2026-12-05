package commands

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/livetemplate/lvt/internal/generator"
)

func New(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("app name required")
	}

	// Check for subcommands first (before help check)
	if args[0] == "component" {
		return NewComponent(args[1:])
	}

	// Handle --help flag
	if ShowHelpIfRequested(args, printNewHelp) {
		return nil
	}

	appName := args[0]

	// Validate that app name doesn't look like a flag
	if err := ValidatePositionalArg(appName, "app name"); err != nil {
		return err
	}
	moduleName := appName       // Default to app name
	devMode := false            // Default to production (use CDN)
	kit := "multi"              // Default kit
	stylesAdapter := "tailwind" // Default style adapter
	pocketBase := false
	var otherKitFlags []string // flags of the default kit, which --pocketbase does not take

	// Check for flags
	for i := 1; i < len(args); i++ {
		if args[i] == "--module" && i+1 < len(args) {
			moduleName = args[i+1]
			i++ // Skip next arg
		} else if args[i] == "--dev" {
			devMode = true
			otherKitFlags = append(otherKitFlags, args[i])
		} else if args[i] == "--kit" && i+1 < len(args) {
			kit = args[i+1]
			otherKitFlags = append(otherKitFlags, args[i])
			i++ // Skip next arg
		} else if args[i] == "--pocketbase" {
			pocketBase = true
		} else if args[i] == "--styles" && i+1 < len(args) {
			stylesAdapter = args[i+1]
			otherKitFlags = append(otherKitFlags, args[i])
			i++ // Skip next arg
		}
	}

	if pocketBase {
		if len(otherKitFlags) > 0 {
			return fmt.Errorf("--pocketbase does not take %s", strings.Join(otherKitFlags, ", "))
		}
		return newPocketBase(appName, moduleName)
	}

	// Validate styles adapter
	validStyles := map[string]bool{"tailwind": true, "unstyled": true}
	if !validStyles[stylesAdapter] {
		return fmt.Errorf("invalid styles adapter: %s (valid: tailwind, unstyled)", stylesAdapter)
	}

	// Validate kit
	validKits := map[string]bool{"multi": true, "single": true, "simple": true}
	if !validKits[kit] {
		return fmt.Errorf("invalid kit: %s (valid: multi, single, simple)", kit)
	}

	fmt.Printf("Creating new LiveTemplate app: %s\n", appName)
	fmt.Printf("Kit: %s\n", kit)
	fmt.Printf("Styles: %s\n", stylesAdapter)
	if devMode {
		fmt.Println("Mode: Development (using local client library)")
	}

	// Check if we're inside another Go module
	isNested := false
	if _, err := os.Stat("go.mod"); err == nil {
		isNested = true
	}

	if err := generator.GenerateApp(appName, moduleName, kit, stylesAdapter, devMode); err != nil {
		return err
	}

	fmt.Println()
	fmt.Println("✅ App created successfully!")

	if isNested {
		fmt.Println()
		fmt.Println("⚠️  Warning: Creating app inside another Go module")
		if kit == "simple" {
			fmt.Printf("   You'll need to use: GOWORK=off go run main.go\n")
		} else {
			fmt.Printf("   You'll need to use: GOWORK=off go run cmd/%s/main.go\n", appName)
		}
		fmt.Println("   For production, create apps outside Go module directories")
	}

	fmt.Println()

	// Run go mod tidy to resolve and download dependencies
	fmt.Println("Installing dependencies...")
	cmd := exec.Command("go", "mod", "tidy")
	cmd.Dir = appName
	// Disable workspace mode to prevent background processes
	cmd.Env = append(os.Environ(), "GOWORK=off")

	// Use CombinedOutput() to capture stdout/stderr and properly close pipes
	// This prevents "Test I/O incomplete" errors when running under test frameworks
	output, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Printf("⚠️  Warning: failed to install dependencies: %v\n", err)
		if len(output) > 0 {
			fmt.Printf("   Output: %s\n", string(output))
		}
		fmt.Printf("   You can run it manually: cd %s && go mod tidy\n", appName)
	} else {
		if len(output) > 0 {
			fmt.Print(string(output))
		}
		fmt.Println("✅ Dependencies installed!")
	}

	fmt.Println()
	fmt.Println("Next steps:")
	fmt.Printf("  cd %s\n", appName)

	// Different instructions based on kit type
	if kit == "simple" {
		fmt.Println("  go run main.go")
		fmt.Println()
		fmt.Println("Then open http://localhost:8080 in your browser")
		fmt.Println()
		fmt.Println("Edit main.go to customize your app logic")
		fmt.Printf("Edit %s.tmpl to modify the UI\n", appName)
	} else {
		fmt.Println("  lvt gen users name:string email:string")
		fmt.Println("  lvt migration up")
		fmt.Printf("  go run cmd/%s/main.go\n", appName)
	}
	fmt.Println()

	return nil
}
