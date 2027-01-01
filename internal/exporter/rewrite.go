package exporter

import (
	"bytes"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

func normalizeBasePath(basePath string) (string, error) {
	basePath = strings.TrimSpace(basePath)
	if basePath == "" || basePath == "/" {
		return "", nil
	}
	parsed, err := url.Parse(basePath)
	if err != nil {
		return "", fmt.Errorf("invalid base path: %w", err)
	}
	if parsed.IsAbs() || parsed.Host != "" {
		return "", fmt.Errorf("base path must be a local path, not a URL")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("base path cannot contain a query or fragment")
	}
	if !strings.HasPrefix(parsed.Path, "/") {
		parsed.Path = "/" + parsed.Path
	}
	if err := validateURLPath(parsed.Path); err != nil {
		return "", fmt.Errorf("invalid base path: %w", err)
	}
	lowerEscaped := strings.ToLower(parsed.EscapedPath())
	if strings.Contains(lowerEscaped, "%2f") || strings.Contains(lowerEscaped, "%5c") {
		return "", fmt.Errorf("base path cannot contain encoded path separators")
	}
	cleaned := path.Clean("/" + parsed.Path)
	if cleaned == "/" {
		return "", nil
	}
	return (&url.URL{Path: cleaned}).EscapedPath(), nil
}

func (c *crawler) resolveReference(raw string, current *url.URL) (*url.URL, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return nil, false, nil
	}
	reference, err := url.Parse(trimmed)
	if err != nil {
		return nil, false, fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	if reference.Scheme != "" && reference.Scheme != "http" && reference.Scheme != "https" {
		return nil, false, nil
	}
	resolved := current.ResolveReference(reference)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return nil, false, nil
	}
	if resolved.Scheme != c.origin.Scheme || !strings.EqualFold(resolved.Host, c.origin.Host) {
		return nil, false, nil
	}
	if resolved.User != nil {
		return nil, false, fmt.Errorf("urls with user information are not supported")
	}
	if err := validateURLPath(resolved.Path); err != nil {
		return nil, false, err
	}
	return resolved, true, nil
}

func (c *crawler) rewriteReference(raw string, current *url.URL) (string, bool, error) {
	resolved, local, err := c.resolveReference(raw, current)
	if err != nil || !local {
		return raw, local, err
	}
	c.enqueue(resolved)

	trimmed := strings.TrimSpace(raw)
	reference, err := url.Parse(trimmed)
	if err != nil {
		return "", false, err
	}
	if !strings.HasPrefix(trimmed, "/") && !reference.IsAbs() && reference.Host == "" {
		return raw, true, nil
	}

	escapedPath := resolved.EscapedPath()
	if escapedPath == "" {
		escapedPath = "/"
	}
	rewritten := c.basePath + escapedPath
	if resolved.ForceQuery || resolved.RawQuery != "" {
		rewritten += "?" + resolved.RawQuery
	}
	if resolved.Fragment != "" {
		rewritten += "#" + resolved.EscapedFragment()
	}
	return rewritten, true, nil
}

func (c *crawler) rewriteHTML(current *url.URL, body []byte) ([]byte, error) {
	document, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("parse HTML: %w", err)
	}

	var walk func(*html.Node) error
	walk = func(node *html.Node) error {
		if node.Type == html.TextNode && node.Parent != nil && node.Parent.Data == "style" {
			rewritten, err := c.rewriteCSSString(current, node.Data)
			if err != nil {
				return err
			}
			node.Data = rewritten
		}
		if node.Type == html.ElementNode {
			if node.Data == "base" && htmlAttribute(node, "href") != "" {
				return fmt.Errorf("base href elements are not supported because they change relative URL resolution")
			}
			if node.Data == "form" {
				action := htmlAttribute(node, "action")
				if action == "" {
					return fmt.Errorf("local forms are not supported by static export")
				}
				_, local, err := c.resolveReference(action, current)
				if err != nil {
					return err
				}
				if local {
					return fmt.Errorf("form action %q requires a server; static export only supports external form services", action)
				}
			}

			for i := range node.Attr {
				attribute := &node.Attr[i]
				key := strings.ToLower(attribute.Key)
				if isLiveMarker(key) {
					return fmt.Errorf("found LiveTemplate live marker %q; static export requires pages rendered with WithStaticPage", attribute.Key)
				}
				if node.Data == "script" && key == "src" && isLiveClientURL(attribute.Val) {
					return fmt.Errorf("found the LiveTemplate browser client; static export requires pages that do not load it")
				}
				if key == "formaction" {
					if strings.TrimSpace(attribute.Val) == "" {
						return fmt.Errorf("an empty formaction requires a server")
					}
					_, local, err := c.resolveReference(attribute.Val, current)
					if err != nil {
						return err
					}
					if local {
						return fmt.Errorf("form action %q requires a server", attribute.Val)
					}
					continue
				}

				var rewrite bool
				switch key {
				case "href", "src", "poster":
					rewrite = true
				case "data":
					rewrite = node.Data == "object"
				}
				if rewrite {
					value, _, err := c.rewriteReference(attribute.Val, current)
					if err != nil {
						return err
					}
					attribute.Val = value
					continue
				}
				if key == "srcset" {
					value, err := c.rewriteSrcset(current, attribute.Val)
					if err != nil {
						return err
					}
					attribute.Val = value
					continue
				}
				if key == "style" {
					value, err := c.rewriteCSSString(current, attribute.Val)
					if err != nil {
						return err
					}
					attribute.Val = value
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(document); err != nil {
		return nil, err
	}

	var output bytes.Buffer
	if err := html.Render(&output, document); err != nil {
		return nil, fmt.Errorf("render HTML: %w", err)
	}
	return output.Bytes(), nil
}

func htmlAttribute(node *html.Node, name string) string {
	for _, attribute := range node.Attr {
		if strings.EqualFold(attribute.Key, name) {
			return strings.TrimSpace(attribute.Val)
		}
	}
	return ""
}

func isLiveMarker(attribute string) bool {
	switch attribute {
	case "data-lvt-id", "data-lvt-loading", "data-lvt-target", "data-lvt-toast-stack":
		return true
	}
	return strings.HasPrefix(attribute, "lvt-on:") || strings.HasPrefix(attribute, "lvt-el:")
}

func isLiveClientURL(value string) bool {
	lower := strings.ToLower(value)
	return strings.Contains(lower, "@livetemplate/client") || strings.Contains(lower, "livetemplate-client")
}

type srcsetCandidate struct {
	url        string
	descriptor string
}

func (c *crawler) rewriteSrcset(current *url.URL, value string) (string, error) {
	parsed := parseSrcset(value)
	candidates := make([]string, 0, len(parsed))
	for _, candidate := range parsed {
		rewritten, _, err := c.rewriteReference(candidate.url, current)
		if err != nil {
			return "", err
		}
		if candidate.descriptor != "" {
			rewritten += " " + candidate.descriptor
		}
		candidates = append(candidates, rewritten)
	}
	return strings.Join(candidates, ", "), nil
}

// parseSrcset follows the HTML splitting rules closely enough to preserve
// commas inside URLs and data URLs instead of treating every comma as a separator.
func parseSrcset(value string) []srcsetCandidate {
	var candidates []srcsetCandidate
	for position := 0; position < len(value); {
		for position < len(value) && (isHTMLSpace(value[position]) || value[position] == ',') {
			position++
		}
		if position >= len(value) {
			break
		}

		start := position
		for position < len(value) && !isHTMLSpace(value[position]) {
			position++
		}
		rawURL := value[start:position]
		trimmed := strings.TrimRight(rawURL, ",")
		if trimmed != rawURL {
			if trimmed != "" {
				candidates = append(candidates, srcsetCandidate{url: trimmed})
			}
			continue
		}

		for position < len(value) && isHTMLSpace(value[position]) {
			position++
		}
		descriptorStart := position
		depth := 0
		for position < len(value) {
			switch value[position] {
			case '(':
				depth++
			case ')':
				if depth > 0 {
					depth--
				}
			case ',':
				if depth == 0 {
					goto descriptorComplete
				}
			}
			position++
		}
	descriptorComplete:
		candidates = append(candidates, srcsetCandidate{
			url:        rawURL,
			descriptor: strings.TrimSpace(value[descriptorStart:position]),
		})
	}
	return candidates
}

func isHTMLSpace(value byte) bool {
	switch value {
	case ' ', '\t', '\n', '\f', '\r':
		return true
	}
	return false
}

var (
	cssURLPattern    = regexp.MustCompile(`(?i)url\(\s*(?:"([^"]*)"|'([^']*)'|([^)'"]*))\s*\)`)
	cssImportPattern = regexp.MustCompile(`(?i)@import\s+(?:"([^"]*)"|'([^']*)')`)
)

func (c *crawler) rewriteCSS(current *url.URL, body string) ([]byte, error) {
	rewritten, err := c.rewriteCSSString(current, body)
	if err != nil {
		return nil, err
	}
	return []byte(rewritten), nil
}

func (c *crawler) rewriteCSSString(current *url.URL, body string) (string, error) {
	var rewriteErr error
	output := cssURLPattern.ReplaceAllStringFunc(body, func(match string) string {
		parts := cssURLPattern.FindStringSubmatch(match)
		raw := strings.TrimSpace(parts[1] + parts[2] + parts[3])
		if err := validateSimpleCSSURL(raw); err != nil {
			rewriteErr = err
			return match
		}
		rewritten, local, err := c.rewriteReference(raw, current)
		if err != nil {
			rewriteErr = err
			return match
		}
		if !local {
			return match
		}
		return `url("` + escapeCSSString(rewritten) + `")`
	})
	if rewriteErr != nil {
		return "", rewriteErr
	}

	output = cssImportPattern.ReplaceAllStringFunc(output, func(match string) string {
		parts := cssImportPattern.FindStringSubmatch(match)
		raw := strings.TrimSpace(parts[1] + parts[2])
		if err := validateSimpleCSSURL(raw); err != nil {
			rewriteErr = err
			return match
		}
		rewritten, local, err := c.rewriteReference(raw, current)
		if err != nil {
			rewriteErr = err
			return match
		}
		if !local {
			return match
		}
		return `@import "` + escapeCSSString(rewritten) + `"`
	})
	if rewriteErr != nil {
		return "", rewriteErr
	}
	return output, nil
}

func validateSimpleCSSURL(raw string) error {
	if strings.ContainsAny(raw, "()\\") {
		return fmt.Errorf("CSS URL %q contains parentheses or backslash escapes, which are not supported", raw)
	}
	return nil
}

func escapeCSSString(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	value = strings.ReplaceAll(value, "\n", `\a `)
	value = strings.ReplaceAll(value, "\r", `\d `)
	return value
}
