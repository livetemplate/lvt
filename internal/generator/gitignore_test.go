package generator

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGenerateApp_Gitignore: git ignores the program in the first folder of a new app, and
// not the code in cmd.
func TestGenerateApp_Gitignore(t *testing.T) {
	var env []string // a hook of git gives its own repository in GIT_DIR
	for _, one := range os.Environ() {
		if !strings.HasPrefix(one, "GIT_") {
			env = append(env, one)
		}
	}
	env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	for kit, code := range map[string]string{"multi": "cmd/shop/main.go", "single": "cmd/shop/main.go", "simple": "main.go"} {
		t.Run(kit, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := GenerateApp("shop", "shop", kit, "tailwind", false); err != nil {
				t.Fatal(err)
			}
			git := func(args ...string) (string, error) {
				cmd := exec.Command("git", args...)
				cmd.Dir, cmd.Env = "shop", env
				out, err := cmd.CombinedOutput()
				return strings.TrimSpace(string(out)), err
			}
			if out, err := git("init", "-q"); err != nil {
				t.Fatal(err, out)
			}
			if _, err := os.Stat(filepath.Join("shop", code)); err != nil {
				t.Fatal(err)
			}
			if out, err := git("check-ignore", "-v", code); err == nil {
				t.Errorf("git ignores %s: %s", code, out)
			}
			for _, name := range []string{"shop", ".env"} {
				if out, err := git("check-ignore", name); err != nil {
					t.Errorf("git does not ignore %s: %v %s", name, err, out)
				}
			}
		})
	}
}
