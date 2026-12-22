package testing

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/livetemplate/livetemplate"
)

// TestClientCacheIsPerURL makes sure that a cached file of another version is
// not used. The cache had one name for all versions, so that a test could run
// an old client for one hour.
func TestClientCacheIsPerURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("file of " + r.URL.Path))
	}))
	defer srv.Close()
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache) // Linux
	t.Setenv("HOME", cache)           // macOS

	dir := clientCacheDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"livetemplate-client-latest.js", "livetemplate-latest.css"} {
		if err := os.WriteFile(filepath.Join(dir, old), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, version := range []string{"1", "2", "1"} {
		t.Setenv("LVT_CLIENT_CDN_URL", srv.URL+"/client@"+version+"/client.js")
		got, err := fetchClientLibrary()
		if want := "file of /client@" + version + "/client.js"; err != nil || string(got) != want {
			t.Errorf("got %q, %v, want %q", got, err, want)
		}
		t.Setenv("LVT_CSS_CDN_URL", srv.URL+"/client@"+version+"/client.css")
		css, err := fetchCSS()
		if want := "file of /client@" + version + "/client.css"; err != nil || string(css) != want {
			t.Errorf("got %q, %v, want %q", css, err, want)
		}
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*-client.js")); len(files) != 2 {
		t.Errorf("the cache has %v, want one file for each version", files)
	}
}

func TestClientIsTheOneThatCoreNames(t *testing.T) {
	t.Setenv("LVT_CLIENT_CDN_URL", "")
	t.Setenv("LVT_CSS_CDN_URL", "")
	if getClientCDNURL() != livetemplate.ClientScriptURL || getCSSCDNURL() != livetemplate.ClientStyleURL {
		t.Errorf("got %s and %s", getClientCDNURL(), getCSSCDNURL())
	}
}
