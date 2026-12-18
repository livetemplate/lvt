package testing

import "testing"

func TestJSStringIsAJavaScriptLiteral(t *testing.T) {
	for in, want := range map[string]string{
		`plain`:        `"plain"`,
		`a "b" \ c`:    `"a \"b\" \\ c"`,
		"line\nbreak":  `"line\nbreak"`,
		"\u0085":       "\"\u0085\"",
		"\U0010FFFF":   "\"\U0010FFFF\"",
		`input[x="1"]`: `"input[x=\"1\"]"`,
	} {
		if got := jsString(in); got != want {
			t.Errorf("jsString(%q) = %s, want %s", in, got, want)
		}
	}
}
