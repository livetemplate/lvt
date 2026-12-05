package commands

import (
	"fmt"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"

	"github.com/livetemplate/lvt/internal/starters/pocketbase"
)

const lvtpbModule = "github.com/livetemplate/lvt/lvtpb"

// newPocketBase writes the PocketBase starter and pins lvtpb to the
// version of this lvt binary. LVT_LVTPB_DIR points the app at a local lvtpb
// checkout instead, for work on lvt itself.
func newPocketBase(appName, moduleName string) error {
	fmt.Printf("Creating new PocketBase app: %s\n", appName)
	if err := pocketbase.Write(appName, moduleName); err != nil {
		return err
	}

	steps := [][]string{}
	if dir := os.Getenv("LVT_LVTPB_DIR"); dir != "" {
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
			return fmt.Errorf("%s: %w\n%s", strings.Join(step, " "), err, out)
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

// lvtpbVersion is the version of this lvt binary, which tags lvtpb too, or
// "latest" for a development build.
func lvtpbVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(info.Main.Version, "v") &&
		!strings.Contains(info.Main.Version, "-0.") {
		return info.Main.Version
	}
	return "latest"
}
