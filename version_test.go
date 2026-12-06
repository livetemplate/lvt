package main

import (
	"runtime/debug"
	"testing"
)

func TestVersionString(t *testing.T) {
	built := func(v string) *debug.BuildInfo { return &debug.BuildInfo{Main: debug.Module{Version: v}} }
	for _, tc := range []struct {
		injected string
		info     *debug.BuildInfo
		want     string
	}{
		{"0.5.2", built("(devel)"), "0.5.2"},
		{"dev", built("v0.5.2"), "0.5.2"},
		{"dev", built("(devel)"), "dev"},
		{"dev", built(""), "dev"},
		{"dev", nil, "dev"},
	} {
		if got := versionString(tc.injected, tc.info); got != tc.want {
			t.Errorf("versionString(%q, %+v) = %q, want %q", tc.injected, tc.info, got, tc.want)
		}
	}
}
