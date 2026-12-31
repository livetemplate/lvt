package commands

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/livetemplate/lvt/internal/config"
	"github.com/livetemplate/lvt/internal/generator"
	"github.com/livetemplate/lvt/internal/telemetry"
)

type AuthFlags struct {
	NoPassword      bool
	NoMagicLink     bool
	NoEmailConfirm  bool
	NoPasswordReset bool
	NoSessionsUI    bool
	NoCSRF          bool
}

func Auth(args []string) error {
	flags := &AuthFlags{}
	skipValidation := false
	var structName, tableName string
	var positionalArgs []string

	// Separate flags from positional arguments
	for _, arg := range args {
		switch arg {
		case "--no-password":
			flags.NoPassword = true
		case "--no-magic-link":
			flags.NoMagicLink = true
		case "--no-email-confirm":
			flags.NoEmailConfirm = true
		case "--no-password-reset":
			flags.NoPasswordReset = true
		case "--no-sessions-ui":
			flags.NoSessionsUI = true
		case "--no-csrf":
			flags.NoCSRF = true
		case "--skip-validation":
			skipValidation = true
		default:
			if !startsWithDash(arg) {
				positionalArgs = append(positionalArgs, arg)
			}
		}
	}

	// Parse positional arguments: [struct_name] [table_name]
	if len(positionalArgs) > 0 {
		structName = positionalArgs[0]
	}
	if len(positionalArgs) > 1 {
		tableName = positionalArgs[1]
	}

	// Default to User/users if not specified
	if structName == "" {
		structName = "User"
	}
	if tableName == "" {
		tableName = pluralizeNoun(structName)
	}

	// Validate flags
	if flags.NoPassword && flags.NoMagicLink {
		return errors.New("at least one authentication method (password or magic-link) must be enabled")
	}

	// Get project root
	wd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to get working directory: %w", err)
	}

	// Load project config
	cfg, err := config.LoadProjectConfig(wd)
	if err != nil {
		return fmt.Errorf("failed to load project config: %w", err)
	}

	// Create generator config
	genConfig := &generator.AuthConfig{
		ModuleName:          cfg.Module,
		StructName:          structName,
		TableName:           tableName,
		EnablePassword:      !flags.NoPassword,
		EnableMagicLink:     !flags.NoMagicLink,
		EnableEmailConfirm:  !flags.NoEmailConfirm,
		EnablePasswordReset: !flags.NoPasswordReset,
		EnableSessionsUI:    !flags.NoSessionsUI,
		EnableCSRF:          !flags.NoCSRF,
	}

	// Start telemetry capture
	collector := telemetry.NewCollector()
	defer collector.Close()
	capture := collector.StartCapture("gen auth", map[string]any{
		"struct_name": structName,
		"table_name":  tableName,
	})

	// Generate auth files
	fmt.Println("Generating authentication system...")
	if err := generator.GenerateAuth(wd, genConfig); err != nil {
		capture.RecordError(telemetry.GenerationError{Phase: "generation", Message: err.Error()})
		capture.Complete(false, "")
		return fmt.Errorf("failed to generate auth: %w", err)
	}

	fmt.Println("✅ Authentication system generated successfully!")
	fmt.Println("\n📁 Generated files:")
	fmt.Println("  - app/auth/auth.go          (handler with all auth flows)")
	fmt.Println("  - app/auth/auth.tmpl        (LiveTemplate UI)")
	fmt.Println("  - app/auth/middleware.go    (route protection middleware)")
	fmt.Println("  - app/auth/auth_e2e_test.go (E2E tests with chromedp)")
	fmt.Println("  - database/migrations/      (auth tables migration)")
	fmt.Println("  - database/queries.sql      (auth SQL queries)")
	fmt.Println("\n📦 Dependencies added:")
	fmt.Println("  - github.com/livetemplate/lvt/pkg/password (bcrypt utilities)")
	fmt.Println("  - github.com/livetemplate/lvt/pkg/email    (email sender interface)")

	printPages(wd)

	// Post-generation validation. gen.go defers this error to show the full file listing.
	var validationResultJSON string
	if !skipValidation {
		validationResult, validationErr := runPostGenValidation(wd)
		validationResultJSON = marshalValidationResult(validationResult)
		if validationErr != nil {
			capture.RecordError(telemetry.GenerationError{
				Phase:   "validation",
				Message: validationErr.Error(),
			})
			capture.Complete(false, validationResultJSON)
			return validationErr
		}
	}

	fmt.Println("\n📝 Next steps:")
	fmt.Println("  1. Run migrations:")
	fmt.Println("     lvt migration up")
	fmt.Println("\n  2. Generate sqlc code:")
	fmt.Println("     sqlc generate")
	fmt.Println("\n  3. Configure email sender (see github.com/livetemplate/lvt/pkg/email)")
	fmt.Println("\n  4. Run E2E tests (requires Docker):")
	fmt.Println("     go test ./app/auth -run TestAuthE2E -v")
	fmt.Println("\n💡 Tip: Check app/auth/auth.go for complete usage examples!")

	capture.Complete(true, validationResultJSON)
	return nil
}

// printPages says which pages have the new sign-in around them. For an app that lvt
// does not know, lvt gen auth has printed what to do.
func printPages(root string) {
	app := generator.ReadApp(root)
	if app.Unknown() != nil {
		return
	}
	printAround(app, app.Pages(""), "/uploads/")
	resources, err := generator.ReadResources(root)
	if err != nil {
		fmt.Printf("⚠️  Could not read resources: %v\n", err)
	}
	for _, r := range resources {
		if r.Type == "resource" && len(app.Pages(strings.ToLower(r.Name))) == 0 {
			fmt.Printf("\n⚠️  lvt finds no route for %s in main.go.\n", r.Path)
		}
	}
	fmt.Println("\nlvt gen resource also puts RequireAuth around a resource that you add later.")
}

// startsWithDash checks if a string starts with a dash (flag indicator)
func startsWithDash(s string) bool {
	return strings.HasPrefix(s, "-")
}

// pluralizeNoun converts a singular noun to plural (simple English rules)
func pluralizeNoun(word string) string {
	if word == "" {
		return ""
	}

	lower := strings.ToLower(word)

	// Handle special cases
	if lower == "user" {
		return "users"
	}
	if lower == "account" {
		return "accounts"
	}
	if lower == "admin" {
		return "admins"
	}
	if lower == "member" {
		return "members"
	}

	// General rules
	if strings.HasSuffix(lower, "s") || strings.HasSuffix(lower, "x") || strings.HasSuffix(lower, "z") ||
		strings.HasSuffix(lower, "ch") || strings.HasSuffix(lower, "sh") {
		return lower + "es"
	}

	if strings.HasSuffix(lower, "y") && len(lower) > 1 {
		// Check if preceded by consonant
		secondLast := lower[len(lower)-2]
		if !isVowel(secondLast) {
			return lower[:len(lower)-1] + "ies"
		}
	}

	return lower + "s"
}

// isVowel checks if a character is a vowel
func isVowel(c byte) bool {
	return c == 'a' || c == 'e' || c == 'i' || c == 'o' || c == 'u'
}
