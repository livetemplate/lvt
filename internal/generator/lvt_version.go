package generator

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

// LvtVersion is the version of this lvt binary, which tags lvtpb too, or
// "latest" for a development build. Generated code imports lvt at this version,
// because the binary wrote the code for its own packages.
func LvtVersion() string {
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

// lastOlder is the last release of lvt whose packages do not have what the code of
// lvt gen auth needs, and whose handlers do not build with newer packages.
const lastOlder = "v0.18.1"

// checkLibraries stops lvt in an app from an older lvt before it writes, if the command
// needs newer libraries or if go would load them. The handlers of the app need changes first.
func checkLibraries(projectRoot string, needsNewer bool) error {
	const lvt = "github.com/livetemplate/lvt"
	src, err := os.ReadFile(filepath.Join(projectRoot, "go.mod"))
	if err != nil {
		return nil // the developer has not made the module yet
	}
	mod, err := modfile.Parse("go.mod", src, nil)
	if err != nil {
		return fmt.Errorf("failed to read go.mod: %w", err)
	}
	if slices.ContainsFunc(mod.Replace, func(r *modfile.Replace) bool { return r.Old.Path == lvt }) {
		return nil // the version says nothing
	}
	reason := ""
	if i := slices.IndexFunc(mod.Require, func(r *modfile.Require) bool { return r.Mod.Path == lvt }); i >= 0 {
		version := mod.Require[i].Mod.Version
		if !needsNewer || semver.Compare(version, lastOlder) > 0 {
			return nil
		}
		reason = "this app uses lvt " + version + ", and the sign-in needs a newer one"
	} else if file := olderHandler(projectRoot); file != "" { // go loads the newest lvt
		reason = file + " is from an older lvt. It does not build with the newer libraries that the new code needs"
	} else {
		return nil
	}
	return fmt.Errorf(`%s. lvt changed nothing. Update the libraries:

  go get github.com/livetemplate/livetemplate@latest %s@%s %s/components@latest
  go mod tidy

Then change the handlers of the app, and run the command again:
  https://github.com/livetemplate/lvt#apps-from-an-older-lvt`, reason, lvt, LvtVersion(), lvt)
}

// olderHandler finds a handler that lvt v0.18.1 or an older version wrote, or "".
func olderHandler(projectRoot string) string {
	files, _ := filepath.Glob(filepath.Join(projectRoot, "app", "*", "*.go"))
	for _, file := range files {
		if src, err := os.ReadFile(file); err == nil && (bytes.Contains(src, []byte("baseTmpl.Clone()")) || bytes.Contains(src, []byte("baseTmpl.ParseFiles("))) {
			rel, _ := filepath.Rel(projectRoot, file)
			return filepath.ToSlash(rel)
		}
	}
	return ""
}
