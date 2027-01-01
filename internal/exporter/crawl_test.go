package exporter

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestCrawlerExportsStaticSite(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var requests []string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.RequestURI())
		mu.Unlock()
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><html><head>
<link rel="stylesheet" href="/assets/app.css">
<script src="/assets/app.js"></script>
</head><body>
<a href="/about">About</a>
<a href="#welcome">Welcome</a>
<a href="http://127.0.0.1:1/external">External</a>
<form action="http://127.0.0.1:1/subscribe" method="post"><button>Subscribe</button></form>
<img src="/assets/image.png" srcset="/assets/image.png 1x, /assets/image-large.png 2x">
<a href="/assets/audio.wav">Sound</a>
<div style="background-image: url('/assets/bg.png')"></div>
<style>.inline { background: url("/assets/inline.png") }</style>
</body></html>`)
		case "/about":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!doctype html><html><body><a href="/">Home</a><img src="assets/about.png"></body></html>`)
		case "/assets/app.css":
			w.Header().Set("Content-Type", "text/css")
			fmt.Fprint(w, `@import "reset.css"; .hero { background: url('/assets/bg.png') }`)
		case "/assets/reset.css":
			w.Header().Set("Content-Type", "text/css")
			fmt.Fprint(w, `body { margin: 0 }`)
		case "/assets/app.js":
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, `const audio = new Audio(link.href);`)
		case "/assets/image.png", "/assets/image-large.png", "/assets/about.png", "/assets/bg.png", "/assets/inline.png":
			w.Header().Set("Content-Type", "image/png")
			fmt.Fprint(w, r.URL.Path)
		case "/assets/audio.wav":
			w.Header().Set("Content-Type", "audio/wav")
			fmt.Fprint(w, "wav")
		default:
			http.NotFound(w, r)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	origin, _ := url.Parse(server.URL)
	out := t.TempDir()
	crawler := newCrawler(origin, "/repo", out)
	result, err := crawler.crawl(context.Background(), []string{"/"})
	if err != nil {
		t.Fatalf("crawl failed: %v", err)
	}
	if result.Files != 11 {
		t.Fatalf("exported %d files, want 11", result.Files)
	}

	index := readExportedFile(t, out, "index.html")
	for _, want := range []string{
		`href="/repo/assets/app.css"`,
		`src="/repo/assets/app.js"`,
		`href="/repo/about"`,
		`href="#welcome"`,
		`href="http://127.0.0.1:1/external"`,
		`action="http://127.0.0.1:1/subscribe"`,
		`src="/repo/assets/image.png"`,
		`/repo/assets/image-large.png 2x`,
		`href="/repo/assets/audio.wav"`,
		`/repo/assets/bg.png`,
		`/repo/assets/inline.png`,
	} {
		if !strings.Contains(index, want) {
			t.Errorf("index.html does not contain %q:\n%s", want, index)
		}
	}
	if strings.Contains(index, strings.TrimPrefix(server.URL, "http://")) {
		t.Errorf("index.html leaked the temporary app origin:\n%s", index)
	}

	about := readExportedFile(t, out, "about.html")
	if !strings.Contains(about, `href="/repo/"`) || !strings.Contains(about, `src="assets/about.png"`) {
		t.Errorf("about.html has incorrect rewritten links:\n%s", about)
	}
	css := readExportedFile(t, out, "assets/app.css")
	if !strings.Contains(css, `@import "reset.css"`) || !strings.Contains(css, `url("/repo/assets/bg.png")`) {
		t.Errorf("app.css has incorrect rewritten URLs:\n%s", css)
	}
	for _, name := range []string{
		"assets/reset.css", "assets/app.js", "assets/image.png", "assets/image-large.png",
		"assets/about.png", "assets/bg.png", "assets/inline.png", "assets/audio.wav",
	} {
		readExportedFile(t, out, filepath.FromSlash(name))
	}

	mu.Lock()
	defer mu.Unlock()
	for _, request := range requests {
		if strings.Contains(request, "external") || strings.Contains(request, "subscribe") || strings.Contains(request, "#") {
			t.Errorf("crawler made an unexpected request: %s", request)
		}
	}
}

func TestCrawlerRejectsServerDependentHTML(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{"live wrapper", `<div data-lvt-id="live"></div>`, "live marker"},
		{"loading marker", `<div data-lvt-loading="true"></div>`, "live marker"},
		{"action attribute", `<button lvt-on:click="save">Save</button>`, "live marker"},
		{"browser client", `<script src="https://cdn.jsdelivr.net/npm/@livetemplate/client@1.0.0/dist/livetemplate-client.browser.js"></script>`, "browser client"},
		{"local form", `<form action="/save" method="post"></form>`, "requires a server"},
		{"empty form action", `<form method="post"></form>`, "local forms"},
		{"local button action", `<button formaction="/save">Save</button>`, "requires a server"},
		{"empty button action", `<button formaction="">Save</button>`, "empty formaction"},
		{"base href", `<base href="/">`, "base href"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, `<!doctype html><html><body>`+test.body+`</body></html>`)
			}))
			defer server.Close()
			origin, _ := url.Parse(server.URL)
			crawler := newCrawler(origin, "", t.TempDir())
			_, err := crawler.crawl(context.Background(), []string{"/"})
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("crawl error = %v, want text %q", err, test.wantErr)
			}
		})
	}
}

func TestCrawlerRejectsQueriesRedirectsAndCollisions(t *testing.T) {
	t.Parallel()

	t.Run("query HTML", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<a href="/search?q=gophers">Search</a>`)
		})
		mux.HandleFunc("/search", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<p>Results</p>`)
		})
		server := httptest.NewServer(mux)
		defer server.Close()
		origin, _ := url.Parse(server.URL)
		crawler := newCrawler(origin, "", t.TempDir())
		_, err := crawler.crawl(context.Background(), []string{"/"})
		if err == nil || !strings.Contains(err.Error(), "query-dependent HTML") {
			t.Fatalf("crawl error = %v, want query-dependent HTML error", err)
		}
	})

	t.Run("redirect", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<a href="/old">Old</a>`)
		})
		mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/new", http.StatusFound)
		})
		server := httptest.NewServer(mux)
		defer server.Close()
		origin, _ := url.Parse(server.URL)
		crawler := newCrawler(origin, "", t.TempDir())
		_, err := crawler.crawl(context.Background(), []string{"/"})
		if err == nil || !strings.Contains(err.Error(), "redirects and error responses") {
			t.Fatalf("crawl error = %v, want redirect error", err)
		}
	})

	t.Run("output collision", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<link href="/assets/app.css?v=1" rel="stylesheet"><link href="/assets/app.css?v=2" rel="stylesheet">`)
		})
		mux.HandleFunc("/assets/app.css", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/css")
			fmt.Fprint(w, `body {}`)
		})
		server := httptest.NewServer(mux)
		defer server.Close()
		origin, _ := url.Parse(server.URL)
		crawler := newCrawler(origin, "", t.TempDir())
		_, err := crawler.crawl(context.Background(), []string{"/"})
		if err == nil || !strings.Contains(err.Error(), "both map to") {
			t.Fatalf("crawl error = %v, want output collision", err)
		}
	})
}

func TestOutputPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		rawURL  string
		isHTML  bool
		want    string
		wantErr bool
	}{
		{"http://example.com/", true, "index.html", false},
		{"http://example.com/about", true, "about.html", false},
		{"http://example.com/about/", true, "about/index.html", false},
		{"http://example.com/about/team", true, "about/team.html", false},
		{"http://example.com/assets/app.css", false, "assets/app.css", false},
		{"http://example.com/assets/app.css", true, "assets/app.css", false},
		{"http://example.com/assets/", false, "", true},
		{"http://example.com/../secret", true, "", true},
		{"http://example.com/assets%2Fapp.css", false, "", true},
	}
	for _, test := range tests {
		u, err := url.Parse(test.rawURL)
		if err != nil {
			t.Fatal(err)
		}
		crawler := &crawler{}
		got, err := crawler.outputPath(u, test.isHTML)
		if test.wantErr {
			if err == nil {
				t.Errorf("outputPath(%s, %v) = %q, want error", test.rawURL, test.isHTML, got)
			}
			continue
		}
		if err != nil || got != test.want {
			t.Errorf("outputPath(%s, %v) = %q, %v; want %q", test.rawURL, test.isHTML, got, err, test.want)
		}
	}
}

func TestCrawlerResponseLimit(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "12345678901")
	}))
	defer server.Close()
	origin, _ := url.Parse(server.URL)
	crawler := newCrawler(origin, "", t.TempDir())
	crawler.maxBytes = 10
	_, err := crawler.crawl(context.Background(), []string{"/"})
	if err == nil || !strings.Contains(err.Error(), "10-byte export limit") {
		t.Fatalf("crawl error = %v, want response-size error", err)
	}
}

func TestCrawlerRewritesGenericContentTypes(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, `<!doctype html><html><head><link rel="stylesheet" href="/assets/app.css"></head><body><h1>Fixture</h1></body></html>`)
	})
	mux.HandleFunc("/assets/app.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		fmt.Fprint(w, `body { background: url('/assets/bg.png') }`)
	})
	mux.HandleFunc("/assets/bg.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		fmt.Fprint(w, "png")
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	origin, _ := url.Parse(server.URL)
	out := t.TempDir()
	crawler := newCrawler(origin, "/repo", out)
	result, err := crawler.crawl(context.Background(), []string{"/"})
	if err != nil {
		t.Fatalf("crawl failed: %v", err)
	}
	if result.Files != 3 {
		t.Fatalf("exported %d files, want 3", result.Files)
	}
	if index := readExportedFile(t, out, "index.html"); !strings.Contains(index, `href="/repo/assets/app.css"`) {
		t.Errorf("mislabeled HTML was not rewritten:\n%s", index)
	}
	if css := readExportedFile(t, out, "assets/app.css"); !strings.Contains(css, `url("/repo/assets/bg.png")`) {
		t.Errorf("mislabeled CSS was not rewritten:\n%s", css)
	}
}

func TestCrawlerExcludesOutputDirectories(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var excludedRequests []string
	recordExcluded := func(r *http.Request) {
		mu.Lock()
		excludedRequests = append(excludedRequests, r.URL.Path)
		mu.Unlock()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			recordExcluded(r)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<a href="/assets/recursive.txt">Recursive</a>`)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<a href="/.lvt-static-export-123/">Staging</a><a href="/dist/old.html">Old</a><a href="/assets/ok.txt">OK</a>`)
	})
	mux.HandleFunc("/assets/ok.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "ok")
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	origin, _ := url.Parse(server.URL)
	out := t.TempDir()
	crawler := newCrawler(origin, "", out)
	crawler.excludePaths = []string{"/.lvt-static-export-123", "/dist"}
	result, err := crawler.crawl(context.Background(), []string{"/"})
	if err != nil {
		t.Fatalf("crawl failed: %v", err)
	}
	if result.Files != 2 {
		t.Errorf("exported %d files, want only the index and OK asset", result.Files)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(excludedRequests) != 0 {
		t.Errorf("crawler requested output directories: %v", excludedRequests)
	}

	seedCrawler := newCrawler(origin, "", t.TempDir())
	seedCrawler.excludePaths = []string{"/dist"}
	if _, err := seedCrawler.crawl(context.Background(), []string{"/dist"}); err == nil || !strings.Contains(err.Error(), "inside the export output directory") {
		t.Errorf("excluded seed route error = %v", err)
	}
}

func readExportedFile(t *testing.T, dir, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(body)
}
