package lvtpb

import (
	"bytes"
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
	"github.com/livetemplate/livetemplate"
)

// notFound answers a request for a page that does not exist. A browser
// loading a page gets not-found.tmpl in the layout, with status 404. An
// API call, a posted action, the WebSocket and a request that does not
// ask for HTML get PocketBase's usual 404.
func (s *server) notFound(e *core.RequestEvent) error {
	e.Response.Header().Add("Vary", "Accept")
	if !wantsPage(e.Request) {
		return e.NotFoundError("", nil)
	}
	s.writeNotFound(e.Response, e.Request)
	return nil
}

// mountNotFound answers for a page whose Mount returned ErrNotFound, or
// whose guard refused a posted form. LiveTemplate answers a request for
// JSON itself.
func (s *server) mountNotFound(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Accept")
	if !acceptsHTML(r) {
		router.ErrorHandler(w, r, router.NewNotFoundError("", nil))
		return
	}
	s.writeNotFound(w, r)
}

// wantsPage reports whether r is a browser loading a page. An address
// under /api/ is PocketBase's whoever asks.
func wantsPage(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		!strings.HasPrefix(r.URL.Path, "/api/") && acceptsHTML(r)
}

// acceptsHTML reports whether r asks for HTML by name, as a browser does.
// An API client sends application/json, */* or nothing.
func acceptsHTML(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

// writeNotFound writes not-found.tmpl in the layout, with status 404. The
// page is static: it has no live wrapper, so the client does not connect
// to an address that does not exist.
func (s *server) writeNotFound(w http.ResponseWriter, r *http.Request) {
	var st State
	if id, err := s.auth.Identify(r); err == nil {
		auth := s.authRecord(id)
		st.Auth = s.authRow(auth)
		st.Guest = auth != nil && s.cfg.GuestCollection != "" && auth.Collection().Name == s.cfg.GuestCollection
	}
	s.setLanguage(&st, r)
	st = s.mount(st, r)
	// Rendered before the status is sent, so a page that fails still
	// leaves room for a plain 404.
	var page bytes.Buffer
	tmpl, err := s.notFoundPage()
	if err == nil {
		err = tmpl.Execute(&page, st)
	}
	if err != nil {
		s.app.Logger().Error("lvtpb: not-found page", "error", err)
		http.NotFound(w, r)
		return
	}
	s.varyByLanguage(w)
	// The layout names the signed-in user, and any address can be a 404:
	// a cache that stored it would show one user's page to the next.
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = page.WriteTo(w) // a failed write is a visitor who left
}

// parseNotFoundPage parses not-found.tmpl in the layout.
func (s *server) parseNotFoundPage() (*livetemplate.Template, error) {
	return livetemplate.New("not-found", livetemplate.WithStaticPage(),
		livetemplate.WithParseFS(s.pages, "layout.tmpl", "not-found.tmpl"))
}
