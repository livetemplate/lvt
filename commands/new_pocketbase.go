package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/livetemplate/lvt/internal/starters/pocketbase"
	"golang.org/x/mod/module"
)

const lvtpbModule = "github.com/livetemplate/lvt/lvtpb"

// appNamePattern keeps the app name safe as a directory, a binary name, and
// text inside the starter's Go, HTML and template files.
var appNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*$`)

// newPocketBase writes the PocketBase starter and pins lvtpb to the
// version of this lvt binary. LVT_LVTPB_DIR points the app at a local lvtpb
// checkout instead, for work on lvt itself.
func newPocketBase(appName, moduleName string) error {
	if err := checkPocketBaseNames(appName, moduleName); err != nil {
		return err
	}
	fmt.Printf("Creating new PocketBase app: %s\n", appName)
	if err := pocketbase.Write(appName, moduleName); err != nil {
		return err
	}

	steps := [][]string{}
	if dir := os.Getenv("LVT_LVTPB_DIR"); dir != "" {
		dir, err := filepath.Abs(dir) // the go commands run inside the app directory
		if err != nil {
			return err
		}
		// The replace points at the checkout. The require needs some version
		// for the replace to apply to; v0.0.0 is never fetched, and the go mod
		// tidy below fills in lvtpb's own requirements.
		steps = append(steps,
			[]string{"go", "mod", "edit", "-replace", lvtpbModule + "=" + dir},
			[]string{"go", "mod", "edit", "-require", lvtpbModule + "@v0.0.0"})
	} else {
		steps = append(steps, []string{"go", "get", lvtpbModule + "@" + lvtpbVersion()})
	}
	steps = append(steps, []string{"go", "mod", "tidy"})

	fmt.Println("Installing dependencies...")
	for _, step := range steps {
		cmd := exec.Command(step[0], step[1:]...)
		cmd.Dir = appName
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=auto")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w\n%s\nThe app files are in %s. Fix the error, then run the command again inside it",
				strings.Join(step, " "), err, out, appName)
		}
	}

	fmt.Println()
	fmt.Println("✅ App created. Next steps:")
	fmt.Printf("  cd %s\n", appName)
	fmt.Println("  go run . serve")
	fmt.Println()
	fmt.Println("Then open http://127.0.0.1:8090 for the app and http://127.0.0.1:8090/_/ for the dashboard.")
	return nil
}

// checkPocketBaseNames refuses an app name or module path that would be
// unsafe in a directory path, go.mod, or the starter's files.
func checkPocketBaseNames(appName, moduleName string) error {
	if !appNamePattern.MatchString(appName) {
		return fmt.Errorf("app name %q may use only letters, digits, - and _", appName)
	}
	if err := module.CheckImportPath(moduleName); err != nil {
		return fmt.Errorf("module path: %w", err)
	}
	return nil
}

// lvtpbVersion is the version of this lvt binary, which tags lvtpb too, or
// "latest" for a development build.
func lvtpbVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return releaseOrLatest(info.Main.Version)
	}
	return "latest"
}

// releaseOrLatest returns v when it is a release tag such as v0.3.6, and
// "latest" for a dev build: (devel), a pseudo-version, a pre-release or
// +dirty, none of which `go get` can fetch as lvtpb.
func releaseOrLatest(v string) string {
	if strings.HasPrefix(v, "v") && !strings.ContainsAny(v, "-+") {
		return v
	}
	return "latest"
}
