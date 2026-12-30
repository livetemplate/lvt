package lvtpb

import (
	"maps"
	"testing"
)

func TestFirstValues(t *testing.T) {
	got := firstValues(queryValues(map[string]any{
		"tab":   "clock",
		"from":  []any{"list", "other"},
		"empty": "",
		"none":  []any{},
		"n":     1.5,
	}))
	want := map[string]string{"tab": "clock", "from": "list", "empty": ""}
	if !maps.Equal(got, want) {
		t.Errorf("firstValues = %v, want %v", got, want)
	}
	if got := firstValues(nil); got != nil {
		t.Errorf("firstValues(nil) = %v, want nil", got)
	}
}
