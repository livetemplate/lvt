package exporter

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const maxResponseBytes int64 = 512 << 20

type crawler struct {
	client       *http.Client
	origin       *url.URL
	basePath     string
	outDir       string
	queue        []*url.URL
	queued       map[string]bool
	visited      map[string]bool
	outputs      map[string]string
	excludePaths []string
	maxBytes     int64
	files        int
	bytes        int64
}

func newCrawler(origin *url.URL, basePath, outDir string) *crawler {
	return &crawler{
		client: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		origin:   origin,
		basePath: basePath,
		outDir:   outDir,
		queued:   make(map[string]bool),
		visited:  make(map[string]bool),
		outputs:  make(map[string]string),
		maxBytes: maxResponseBytes,
	}
}

func (c *crawler) crawl(ctx context.Context, routes []string) (Result, error) {
	for _, route := range routes {
		reference, err := url.Parse(route)
		if err != nil {
			return Result{}, fmt.Errorf("parse route %q: %w", route, err)
		}
		resolved := c.origin.ResolveReference(reference)
		if c.excluded(resolved.Path) {
			return Result{}, fmt.Errorf("route %s is inside the export output directory", route)
		}
		c.enqueue(resolved)
	}

	for len(c.queue) > 0 {
		current := c.queue[0]
		c.queue = c.queue[1:]
		key := canonicalURL(current)
		if c.visited[key] {
			continue
		}
		c.visited[key] = true
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if err := c.fetch(ctx, current); err != nil {
			return Result{}, fmt.Errorf("export %s: %w", current.String(), err)
		}
	}
	return Result{Files: c.files, Bytes: c.bytes}, nil
}

func (c *crawler) enqueue(u *url.URL) {
	if u == nil || c.excluded(u.Path) {
		return
	}
	copy := *u
	copy.Fragment = ""
	copy.RawFragment = ""
	key := canonicalURL(&copy)
	if c.queued[key] {
		return
	}
	c.queued[key] = true
	c.queue = append(c.queue, &copy)
}

func (c *crawler) excluded(urlPath string) bool {
	if urlPath == "" {
		urlPath = "/"
	}
	for _, prefix := range c.excludePaths {
		if prefix == "" {
			continue
		}
		prefix = "/" + strings.Trim(prefix, "/")
		if urlPath == prefix || strings.HasPrefix(urlPath, prefix+"/") {
			return true
		}
	}
	return false
}

func outputExclusionPaths(appDir string, paths ...string) []string {
	canonicalApp, err := canonicalPath(appDir)
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var excluded []string
	for _, name := range paths {
		canonical, err := canonicalPath(name)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(canonicalApp, canonical)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		prefix := "/" + filepath.ToSlash(rel)
		if !seen[prefix] {
			seen[prefix] = true
			excluded = append(excluded, prefix)
		}
	}
	return excluded
}

func canonicalURL(u *url.URL) string {
	copy := *u
	copy.Fragment = ""
	copy.RawFragment = ""
	return copy.String()
}

func (c *crawler) fetch(ctx context.Context, current *url.URL) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, current.String(), nil)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("GET returned %s (redirects and error responses are not exported)", resp.Status)
	}
	maxBytes := c.maxBytes
	if maxBytes <= 0 {
		maxBytes = maxResponseBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if int64(len(body)) > maxBytes {
		return fmt.Errorf("response exceeds the %d-byte export limit", maxBytes)
	}

	mediaType := responseMediaType(resp, body)
	genericType := mediaType == "" || mediaType == "text/plain" || mediaType == "application/octet-stream" || mediaType == "binary/octet-stream"
	detectedType := http.DetectContentType(body)
	extension := strings.ToLower(path.Ext(current.Path))
	isHTML := mediaType == "text/html" || mediaType == "application/xhtml+xml" ||
		(genericType && (strings.HasPrefix(detectedType, "text/html") || extension == ".html" || extension == ".htm"))
	isCSS := mediaType == "text/css" || (genericType && extension == ".css")
	if isHTML && current.RawQuery != "" {
		return fmt.Errorf("query-dependent HTML is not supported; use a path without a query")
	}

	switch {
	case isHTML:
		body, err = c.rewriteHTML(current, body)
	case isCSS:
		body, err = c.rewriteCSS(current, string(body))
	}
	if err != nil {
		return err
	}

	outputPath, err := c.outputPath(current, isHTML)
	if err != nil {
		return err
	}
	if previous, exists := c.outputs[outputPath]; exists && previous != canonicalURL(current) {
		return fmt.Errorf("urls %s and %s both map to %s", previous, canonicalURL(current), outputPath)
	}
	c.outputs[outputPath] = canonicalURL(current)

	destination := filepath.Join(c.outDir, filepath.FromSlash(outputPath))
	rel, err := filepath.Rel(c.outDir, destination)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("unsafe output path for %s", current.Path)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return fmt.Errorf("create asset directory: %w", err)
	}
	if err := os.WriteFile(destination, body, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", outputPath, err)
	}
	c.files++
	c.bytes += int64(len(body))
	return nil
}

func responseMediaType(resp *http.Response, body []byte) string {
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = http.DetectContentType(body)
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	}
	return strings.ToLower(mediaType)
}

func (c *crawler) outputPath(u *url.URL, isHTML bool) (string, error) {
	escapedPath := u.EscapedPath()
	lowerPath := strings.ToLower(escapedPath)
	if strings.Contains(lowerPath, "%2f") || strings.Contains(lowerPath, "%5c") {
		return "", fmt.Errorf("encoded path separators are not supported")
	}
	if err := validateURLPath(u.Path); err != nil {
		return "", err
	}

	urlPath := u.Path
	if urlPath == "" {
		urlPath = "/"
	}
	if urlPath == "/" {
		if !isHTML {
			return "", fmt.Errorf("a non-HTML response cannot be saved at /")
		}
		return "index.html", nil
	}

	trailingSlash := strings.HasSuffix(urlPath, "/")
	cleaned := path.Clean("/" + urlPath)
	relative := strings.TrimPrefix(cleaned, "/")
	if trailingSlash {
		if !isHTML {
			return "", fmt.Errorf("a non-HTML response cannot be saved at %s", u.Path)
		}
		relative = path.Join(relative, "index.html")
	} else if isHTML && path.Ext(relative) == "" {
		relative += ".html"
	}
	if relative == "" || relative == "." {
		return "", fmt.Errorf("cannot derive an output path for %s", u.Path)
	}
	return relative, nil
}

func validateURLPath(urlPath string) error {
	if strings.Contains(urlPath, "\\") || strings.ContainsRune(urlPath, '\x00') {
		return fmt.Errorf("path contains an unsupported separator or NUL byte")
	}
	for _, segment := range strings.Split(urlPath, "/") {
		if segment == ".." {
			return fmt.Errorf("path traversal is not supported")
		}
	}
	return nil
}
