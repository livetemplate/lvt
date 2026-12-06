package commands

import (
	"os"
	"strings"
	"testing"
)

func TestGenPage_Args(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "collection name required"},
		{[]string{"tasks", "notes"}, "one collection"},
		{[]string{"tasks", "--dir=x"}, "unknown flag"},
		{[]string{"tasks"}, "no lvtpb in ./go.mod"},
	} {
		err := GenPage(tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("GenPage(%v) = %v, want an error with %q", tc.args, err, tc.want)
		}
	}
	if err := os.WriteFile("go.mod", []byte("module app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := GenPage([]string{"tasks"}); err == nil || !strings.Contains(err.Error(), "no lvtpb") {
		t.Errorf("a module without lvtpb: %v", err)
	}
}
