package lvtpb

import (
	"math"
	"net/http"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
	"github.com/livetemplate/livetemplate"
)

type limitHandler = hook.Handler[*core.RequestEvent]

// limitOf returns the body limit of all routes, or nil.
func limitOf(all *router.Router[*core.RequestEvent]) *limitHandler {
	for _, h := range slices.Backward(all.Middlewares) {
		if h.Id == apis.DefaultBodyLimitMiddlewareId {
			return h
		}
	}
	return nil
}

// limitBody takes the place of PocketBase's body limit on a page. A page has the
// same limit, 32 MB, and a form with files gets more if the file fields of the
// page's collection take more. A body limit that the app itself sets for all
// routes stays.
func (s *server) limitBody(all *router.Router[*core.RequestEvent], collection func(*core.RequestEvent) *core.Collection) *limitHandler {
	return &limitHandler{
		Id:       apis.DefaultBodyLimitMiddlewareId,
		Priority: apis.DefaultBodyLimitMiddlewarePriority,
		Func: func(e *core.RequestEvent) error {
			set := limitOf(all)
			if set == nil { // the app removed the limit
				return e.Next()
			}
			if set != s.bodyLimit {
				return set.Func(e)
			}
			return s.limitPage(e, collection)
		},
	}
}

func (s *server) limitPage(e *core.RequestEvent, collection func(*core.RequestEvent) *core.Collection) error {
	size, limit := e.Request.ContentLength, apis.DefaultMaxBodySize
	if size >= 0 && size <= limit {
		return e.Next() // net/http reads no more than size
	}
	files := e.Request.Method == http.MethodPost && sendsFiles(e.Request)
	if files {
		if col := collection(e); col != nil && s.maySendFiles(col, e.Request) {
			limit = withFiles(limit, col)
		}
	}
	if body, ok := e.Request.Body.(*router.RereadableReadCloser); ok && files && size <= limit {
		body.ReadCloser = http.MaxBytesReader(e.Response, body.ReadCloser, limit)
		return e.Next()
	}
	return apis.BodyLimit(limit).Func(e)
}

func sendsFiles(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data")
}

// maySendFiles reports whether the visitor of r can get a larger limit: a signed-in
// user or guest, or everybody if a write rule of col does not ask who writes.
func (s *server) maySendFiles(col *core.Collection, r *http.Request) bool {
	for _, rule := range []*string{col.CreateRule, col.UpdateRule} {
		if rule != nil && !strings.Contains(*rule, "@request.auth") {
			return true
		}
	}
	id, err := s.auth.Identify(r)
	return err == nil && id != ""
}

// withFiles adds the largest files that the fields of col take to limit. It stops
// at the largest number, because PocketBase reads a negative limit as none.
func withFiles(limit int64, col *core.Collection) int64 {
	for _, f := range col.Fields {
		if ff, ok := f.(*core.FileField); ok {
			c := uploadConfig(ff, livetemplate.UploadConfig{})
			if c.MaxFileSize > (math.MaxInt64-limit)/int64(c.MaxEntries) {
				return math.MaxInt64
			}
			limit += c.MaxFileSize * int64(c.MaxEntries)
		}
	}
	return limit
}

// answer runs the page of h. PocketBase keeps a copy of each body, so that it can be
// read again. A form with files goes to the page without this copy.
func (s *server) answer(h http.Handler, e *core.RequestEvent) {
	done, ok := s.countForm(e.Request)
	defer done()
	if !ok {
		http.Error(e.Response, "Service is shutting down", http.StatusServiceUnavailable)
		return
	}
	s.varyByLanguage(e.Response)
	if body, ok := e.Request.Body.(*router.RereadableReadCloser); ok && sendsFiles(e.Request) {
		e.Request.Body = body.ReadCloser
	}
	h.ServeHTTP(e.Response, e.Request)
}
