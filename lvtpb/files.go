package lvtpb

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// serveFile serves /files/<collection>/<record>/<filename> through
// PocketBase's own file route, in process. A signed-in user's request gets
// a fresh file token, so PocketBase checks the view rule for a protected
// file, and a link on a page that has been open for hours still works.
// ?thumb=WxH and ?download=1 pass through to PocketBase.
func (s *server) serveFile(e *core.RequestEvent) error {
	h := s.recordRoutes()
	if h == nil {
		return e.NotFoundError("", nil)
	}
	q := url.Values{}
	for _, k := range []string{"thumb", "download"} {
		if v := e.Request.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}
	protected, token := s.fileToken(e.Request)
	if token != "" {
		q.Set("token", token)
	}
	if protected {
		// The URL holds no token, so a shared cache must not keep one
		// user's file for the next. PocketBase sets Cache-Control only
		// when it is missing.
		e.Response.Header().Set("Cache-Control", "private, no-store")
	}
	// Path holds the decoded segments and RawPath the escaped ones, so a
	// name that needs escaping reaches PocketBase once-encoded, and a "/"
	// inside a segment stays in that segment.
	parts := []string{e.Request.PathValue("collection"), e.Request.PathValue("record"), e.Request.PathValue("filename")}
	escaped := make([]string, len(parts))
	for i, p := range parts {
		escaped[i] = url.PathEscape(p)
	}
	req := e.Request.Clone(e.Request.Context())
	req.URL = &url.URL{
		Path:     "/api/files/" + strings.Join(parts, "/"),
		RawPath:  "/api/files/" + strings.Join(escaped, "/"),
		RawQuery: q.Encode(),
	}
	req.RequestURI = req.URL.RequestURI()
	req.Header.Del("Authorization")
	if e.Request.MultipartForm == nil { // else net/http removes its files
		defer removeForm(req)
	}
	h.ServeHTTP(e.Response, req)
	return nil
}

// fileToken reports whether the collection of r has a protected file field
// and, if so, returns a file token for the signed-in user of r, or "".
// PocketBase reads the token only for protected fields, so other
// collections skip the work.
func (s *server) fileToken(r *http.Request) (protected bool, token string) {
	col, err := s.app.FindCachedCollectionByNameOrId(r.PathValue("collection"))
	if err != nil || !slices.ContainsFunc(col.Fields, func(f core.Field) bool {
		ff, ok := f.(*core.FileField)
		return ok && ff.Protected
	}) {
		return false, ""
	}
	c, err := r.Cookie(s.cfg.CookieName)
	if err != nil {
		return true, ""
	}
	user, err := s.app.FindAuthRecordByToken(c.Value, core.TokenTypeAuth)
	if err != nil || !s.signsIn(user) {
		return true, ""
	}
	token, err = user.NewFileToken()
	if err != nil { // PocketBase then answers 404 for the protected file
		s.app.Logger().Error("lvtpb: make a file token", "user", user.Id, "error", err)
	}
	return true, token
}
