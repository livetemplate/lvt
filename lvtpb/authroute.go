package lvtpb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// routeHeaderSkip lists the visitor's headers that a call into PocketBase's
// routes does not copy: lvtpb sets the body and the authorization itself,
// the visitor's cookies are for lvtpb, a compressed answer would not
// decode, and a WebSocket's upgrade request carries handshake headers that
// a record call is not.
var routeHeaderSkip = []string{"Authorization", "Cookie", "Content-Type", "Content-Length", "Accept-Encoding",
	"Upgrade", "Connection", "Sec-Websocket-Key", "Sec-Websocket-Version", "Sec-Websocket-Extensions", "Sec-Websocket-Protocol"}

// routeAnswer is what one of PocketBase's routes answered.
type routeAnswer struct {
	Status int
	Body   map[string]any
	raw    []byte
}

// errNoRequest refuses an account step that did not arrive as an HTTP post.
// Its call into PocketBase must carry the visitor's address, so that rate
// limits count each visitor apart. lvtpb's own forms post over HTTP
// (lvt-form:no-intercept); a page template that drops that gets this error.
var errNoRequest = errors.New("lvtpb: this form must post over HTTP; keep lvt-form:no-intercept on it")

// authRoute calls PocketBase's auth route path for the auth collection, in
// process, as the visitor who sent from: with their address and headers.
// PocketBase's rate limits, MFA, auth alerts and request hooks then apply
// to the visitor, as they do for the REST API.
func (s *server) authRoute(from *http.Request, path string, auth *core.Record, body map[string]any) (routeAnswer, error) {
	if from == nil {
		return routeAnswer{}, errNoRequest
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return routeAnswer{}, err
	}
	status, out, err := s.serveRoute(context.Background(), from, auth, http.MethodPost, s.authPath(path), bytes.NewReader(raw), "application/json")
	if err != nil {
		return routeAnswer{}, err
	}
	ans := routeAnswer{Status: status, raw: out}
	_ = json.Unmarshal(out, &ans.Body) // a 204 has no body
	return ans, nil
}

// authPath is the path of PocketBase's auth route name for the auth
// collection.
func (s *server) authPath(name string) string {
	return "/api/collections/" + url.PathEscape(s.cfg.AuthCollection) + "/" + name
}

// serveRoute sends a request to the app's own router, as the visitor who
// sent from (127.0.0.1 when from is nil, as over a WebSocket), signed in
// as auth when auth is not nil. With more than one language, its
// Accept-Language is the language of the visitor's pages, as one tag. It
// returns the status and the body. ctx goes to PocketBase's request hooks.
func (s *server) serveRoute(ctx context.Context, from *http.Request, auth *core.Record, method, path string, body io.Reader, contentType string) (int, []byte, error) {
	h := s.recordRoutes()
	if h == nil {
		return 0, nil, errors.New("lvtpb: the app is not serving yet")
	}
	req := httptest.NewRequestWithContext(ctx, method, path, body)
	setVisitor(req, from)
	s.routeLanguage(req, from)
	req.Header.Set("Content-Type", contentType)
	if auth != nil {
		token, err := auth.NewAuthToken()
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", token)
	}
	defer removeForm(req)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes(), nil
}

// removeForm removes the temporary files that PocketBase wrote for a large form in r.
// net/http does this only for the request that it made itself.
func removeForm(r *http.Request) {
	if r.MultipartForm != nil {
		_ = r.MultipartForm.RemoveAll()
	}
}

// routeLanguage sets req's Accept-Language to one tag, the language of
// from's pages (the default language when from is nil), when the app has
// more than one language. A route's hooks then see the language that the
// visitor picked with the switch, whose cookie is not passed on.
func (s *server) routeLanguage(req, from *http.Request) {
	if len(s.cfg.Languages) > 1 {
		req.Header.Set("Accept-Language", s.language(from))
	}
}

// setVisitor gives req the address and headers of from, or 127.0.0.1 when
// there is no from.
func setVisitor(req, from *http.Request) {
	req.RemoteAddr = "127.0.0.1:0"
	if from == nil {
		return
	}
	req.RemoteAddr = from.RemoteAddr
	for name, values := range from.Header {
		if !slices.Contains(routeHeaderSkip, http.CanonicalHeaderKey(name)) {
			req.Header[name] = slices.Clone(values)
		}
	}
}

// str returns the string under key in a route's answer, or "".
func (a routeAnswer) str(key string) string {
	v, _ := a.Body[key].(string)
	return v
}

// fieldErrors returns the field errors of a 400 answer, or nil. It reuses
// writeResult's parse of PocketBase's error body, which returns field
// errors as validation.Errors and anything else as a *WriteError; the
// method only picks writeResult's message for that other case.
func (a routeAnswer) fieldErrors() error {
	if a.Status != http.StatusBadRequest {
		return nil
	}
	_, err := writeResult(http.MethodPatch, a.Status, a.raw)
	var we *WriteError
	if errors.As(err, &we) {
		return nil
	}
	return err
}

// limited reports whether PocketBase's rate limit refused the step, and if
// so says so on the page.
func (s *server) limited(ctx reply, ans routeAnswer) bool {
	if ans.Status != http.StatusTooManyRequests {
		return false
	}
	s.flash(ctx, "error", errTooMany)
	return true
}
