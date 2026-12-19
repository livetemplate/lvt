package lvtpb

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// visitorMessages are lvtpb's messages to visitors in its Go source: the
// texts passed to SetFlash, flash, tr and trCtx, the err* and accountReady
// constants, and what collectionRefusal and SignUp's msg say.
func visitorMessages(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	lit := func(e ast.Expr) {
		if b, ok := e.(*ast.BasicLit); ok && b.Kind == token.STRING {
			if s, err := strconv.Unquote(b.Value); err == nil && s != "" {
				out[s] = true
			}
		}
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "SetFlash":
					if len(n.Args) > 1 {
						lit(n.Args[1])
					}
				case "tr", "trCtx":
					if len(n.Args) > 1 {
						lit(n.Args[1])
					}
				case "flash":
					if len(n.Args) > 2 {
						lit(n.Args[2])
					}
				}
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if (strings.HasPrefix(name.Name, "err") || name.Name == "accountReady") && i < len(n.Values) {
						lit(n.Values[i])
					}
				}
			case *ast.FuncDecl:
				if n.Name.Name == "collectionRefusal" {
					ast.Inspect(n, func(m ast.Node) bool {
						if r, ok := m.(*ast.ReturnStmt); ok && len(r.Results) == 1 {
							lit(r.Results[0])
						}
						return true
					})
				}
			case *ast.AssignStmt:
				if id, ok := n.Lhs[0].(*ast.Ident); ok && id.Name == "msg" && len(n.Rhs) == 1 {
					lit(n.Rhs[0])
				}
			}
			return true
		})
	}
	return out
}

// TestI18n_EveryMessageHasGerman: every message lvtpb shows visitors from
// Go has a German text, so a new message cannot ship English-only.
func TestI18n_EveryMessageHasGerman(t *testing.T) {
	b, err := builtinLocales.ReadFile("locales/de.json")
	if err != nil {
		t.Fatal(err)
	}
	de := map[string]string{}
	if err := json.Unmarshal(b, &de); err != nil {
		t.Fatal(err)
	}
	msgs := visitorMessages(t)
	if len(msgs) < 25 {
		t.Fatalf("found only %d messages; the source scan is broken", len(msgs))
	}
	for m := range msgs {
		if _, ok := de[m]; !ok {
			t.Errorf("no German for %q", m)
		}
	}
}

// TestI18n_TemplateKeysInBothLanguages: lvtpb's English and German files
// have the same template keys.
func TestI18n_TemplateKeysInBothLanguages(t *testing.T) {
	read := func(lang string) map[string]string {
		b, err := builtinLocales.ReadFile("locales/" + lang + ".json")
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	en, de := read("en"), read("de")
	for k := range en {
		if _, ok := de[k]; !ok {
			t.Errorf("de.json lacks %q", k)
		}
	}
}

// TestI18n_Language: the cookie wins, then Accept-Language, then the
// default; a language the app does not speak is skipped.
func TestI18n_Language(t *testing.T) {
	s := &server{cfg: Config{Languages: []string{"de", "en"}}}
	for _, c := range []struct {
		cookie, accept, want string
	}{
		{"", "", "de"},
		{"", "en-US,en;q=0.9", "en"},
		{"", "fr-FR,en;q=0.5", "en"},
		{"", "fr", "de"},
		{"en", "de-DE", "en"},
		{"fr", "en", "en"},
		{"", "en;q=0.1, de;q=0.9", "de"},
		{"", "de;q=0, en;q=0.5", "en"},
		{"", "DE-CH", "de"},
		{"", "*", "de"},
		{"", "en;q=NaN, fr", "de"},
		{"", ";;,en;q=abc,,de-AT;q=2", "de"},
	} {
		r, _ := http.NewRequest(http.MethodGet, "/", nil)
		if c.cookie != "" {
			r.AddCookie(&http.Cookie{Name: langCookie, Value: c.cookie})
		}
		r.Header.Set("Accept-Language", c.accept)
		if got := s.language(r); got != c.want {
			t.Errorf("cookie %q, accept %q: %q, want %q", c.cookie, c.accept, got, c.want)
		}
	}
}

// TestI18n_RegionTag: a configured region tag matches itself first, and
// Languages are compared lowercase.
func TestI18n_RegionTag(t *testing.T) {
	s := &server{cfg: Config{Languages: []string{"pt-br", "en"}}}
	r, _ := http.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "pt-BR,pt;q=0.8")
	if got := s.language(r); got != "pt-br" {
		t.Errorf("pt-BR: %q, want pt-br", got)
	}
	if got := (Config{Languages: []string{"DE", "en"}}).withDefaults().Languages[0]; got != "de" {
		t.Errorf("withDefaults kept %q, want de", got)
	}
}

// TestI18n_SameVerbs: a translation keeps the fmt verbs of its English
// text, so tr never prints %!s(MISSING).
func TestI18n_SameVerbs(t *testing.T) {
	read := func(lang string) map[string]string {
		b, err := builtinLocales.ReadFile("locales/" + lang + ".json")
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	verb := regexp.MustCompile(`%[a-z]`)
	en := read("en")
	for k, v := range read("de") {
		english := k
		if e, ok := en[k]; ok {
			english = e
		}
		if a, b := verb.FindAllString(english, -1), verb.FindAllString(v, -1); !slices.Equal(a, b) {
			t.Errorf("%q has verbs %v, its German %v", english, a, b)
		}
	}
}

// TestI18n_AppMessages: an app's file adds keys and replaces lvtpb's; a key
// missing in a language shows the default language's text.
func TestI18n_AppMessages(t *testing.T) {
	app := fstest.MapFS{
		"de.json": {Data: []byte(`{"welcome": "Willkommen", "signin_title": "Hereinspaziert"}`)},
		"en.json": {Data: []byte(`{}`)},
	}
	m, err := loadMessages([]string{"de", "en"}, app)
	if err != nil {
		t.Fatal(err)
	}
	if m["de"]["welcome"] != "Willkommen" || m["de"]["signin_title"] != "Hereinspaziert" {
		t.Errorf("de = %v", m["de"])
	}
	if m["en"]["welcome"] != "Willkommen" {
		t.Errorf("a key only German has shows %q in English, want the German", m["en"]["welcome"])
	}
	if m["en"]["signin_title"] != "Sign in" {
		t.Errorf("English signin_title = %q", m["en"]["signin_title"])
	}
	if _, err := loadMessages([]string{"de"}, fstest.MapFS{"de.json": {Data: []byte(`{`)}}); err == nil {
		t.Error("a broken de.json loaded")
	}
	if _, err := loadMessages([]string{"en", "fr"}, nil); err == nil {
		t.Error("a language with no messages file loaded")
	}
	for _, langs := range [][]string{{"en", ""}, {"en", "de", "en"}} {
		if _, err := loadMessages(langs, nil); err == nil {
			t.Errorf("Languages %q loaded", langs)
		}
	}
	if _, err := loadMessages([]string{"en", "fr"}, fstest.MapFS{"fr.json": {Data: []byte(`{}`)}}); err != nil {
		t.Errorf("an empty fr.json: %v", err)
	}
	m, err = loadMessages([]string{"fr"}, fstest.MapFS{"fr.json": {Data: []byte(`{"signin_title": "Connexion"}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if m["fr"]["signin_title"] != "Connexion" || m["fr"]["not_found_title"] != "Page not found" {
		t.Errorf("fr = %q, %q, want its own title and lvtpb's English for a key it lacks", m["fr"]["signin_title"], m["fr"]["not_found_title"])
	}
}
