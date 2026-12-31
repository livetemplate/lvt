package generator

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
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

// authTooNewFor is the last release of lvt whose packages do not have what the code of
// lvt gen auth needs.
const authTooNewFor = "v0.18.1"

// checkLibraries stops lvt gen auth in an app with older libraries. An update changes
// more than the sign-in: the handlers of an older app do not build with it.
func checkLibraries(projectRoot string) error {
	const lvt = "github.com/livetemplate/lvt"
	src, err := os.ReadFile(filepath.Join(projectRoot, "go.mod"))
	if err != nil {
		return nil // go get adds the libraries
	}
	mod, err := modfile.Parse("go.mod", src, nil)
	if err != nil {
		return fmt.Errorf("failed to read go.mod: %w", err)
	}
	for _, r := range mod.Replace {
		if r.Old.Path == lvt {
			return nil // the version says nothing
		}
	}
	for _, r := range mod.Require {
		if r.Mod.Path == lvt && semver.Compare(r.Mod.Version, authTooNewFor) <= 0 {
			return fmt.Errorf(`this app uses lvt %s, and the sign-in needs a newer one. lvt changed nothing. Update the libraries:

  go get github.com/livetemplate/livetemplate@latest %s@%s %s/components@latest
  go mod tidy

Then change the handlers of the app, and run the command again:
  https://github.com/livetemplate/lvt#apps-from-an-older-lvt`, r.Mod.Version, lvt, LvtVersion(), lvt)
		}
	}
	return nil
}
