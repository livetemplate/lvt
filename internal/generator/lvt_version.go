package generator

import (
	"runtime/debug"
	"strings"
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
