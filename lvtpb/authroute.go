package lvtpb

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// routeHeaderSkip lists the visitor's headers that a call into PocketBase's
// routes does not copy: lvtpb sets the body and the authorization itself,
// the visitor's cookies are for lvtpb, and a compressed answer would not
// decode.
var routeHeaderSkip = []string{"Authorization", "Cookie", "Content-Type", "Content-Length", "Accept-Encoding"}

// routeAnswer is what one of PocketBase's routes answered.
type routeAnswer struct {
	Status int
	Body   map[string]any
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
	return s.callRoute(from, http.MethodPost, "/api/collections/"+url.PathEscape(s.cfg.AuthCollection)+"/"+path, auth, body)
}

// callRoute sends a JSON request to the app's own router. from gives the
// visitor's address and headers; with no from, the request comes from
// 127.0.0.1.
func (s *server) callRoute(from *http.Request, method, path string, auth *core.Record, body map[string]any) (routeAnswer, error) {
	h := s.recordRoutes()
	if h == nil {
		return routeAnswer{}, errors.New("lvtpb: the app is not serving yet")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return routeAnswer{}, err
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	setVisitor(req, from)
	req.Header.Set("Content-Type", "application/json")
	if auth != nil {
		token, err := auth.NewAuthToken()
		if err != nil {
			return routeAnswer{}, err
		}
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	ans := routeAnswer{Status: rec.Code}
	_ = json.Unmarshal(rec.Body.Bytes(), &ans.Body) // a 204 has no body
	return ans, nil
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

// fieldErrors returns the field errors of a 400 answer, or nil.
func (a routeAnswer) fieldErrors() error {
	if a.Status != http.StatusBadRequest {
		return nil
	}
	raw, _ := json.Marshal(a.Body)
	_, err := writeResult(http.MethodPatch, a.Status, raw)
	var we *WriteError
	if errors.As(err, &we) {
		return nil
	}
	return err
}
