// Package fakes3 is an S3 storage in memory, for the tests of backup and of
// the apps that use it. It knows only what they need, and checks no keys.
package fakes3

import (
	"bytes"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

type object struct {
	data []byte
	at   time.Time
	meta http.Header
}

// Storage is one bucket.
type Storage struct {
	Config core.S3Config

	mu      sync.Mutex
	objects map[string]object
	down    bool
}

// New starts an empty storage for a test.
func New(t testing.TB) *Storage {
	s := &Storage{objects: map[string]object{}}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	s.Config = core.S3Config{Enabled: true, Bucket: "copies", Region: "eu", Endpoint: server.URL, AccessKey: "a", Secret: "b", ForcePathStyle: true}
	return s
}

// Down makes the storage refuse everything, or answer again.
func (s *Storage) Down(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

// Keys are the names of all files.
func (s *Storage) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []string
	for k := range s.objects {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Age makes the files under prefix older.
func (s *Storage) Age(prefix string, by time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, o := range s.objects {
		if strings.HasPrefix(k, prefix) {
			o.at = o.at.Add(-by)
			s.objects[k] = o
		}
	}
}

func (s *Storage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"+s.Config.Bucket), "/")
	o, ok := s.objects[key]
	w.Header().Set("Content-Type", "application/xml")
	switch {
	case s.down:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `<Error><Code>ServiceUnavailable</Code></Error>`)
	case r.Method == http.MethodPut:
		meta := http.Header{}
		for k, v := range r.Header {
			if strings.HasPrefix(k, "X-Amz-Meta-") || k == "Content-Type" {
				meta[k] = v
			}
		}
		s.objects[key] = object{body, time.Now(), meta}
		w.Header().Set("ETag", `"x"`)
	case r.Method == http.MethodDelete:
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
		var req struct {
			Object []struct{ Key string }
		}
		if err := xml.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, d := range req.Object {
			delete(s.objects, d.Key)
		}
		_, _ = io.WriteString(w, `<DeleteResult></DeleteResult>`)
	case r.Method == http.MethodPost:
		http.Error(w, "fakes3 has no uploads in parts", http.StatusNotImplemented)
	case key == "":
		s.list(w, r.URL.Query().Get("prefix"))
	case !ok:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code></Error>`)
	default:
		for k, v := range o.meta {
			w.Header()[k] = v
		}
		w.Header().Set("ETag", `"x"`)
		http.ServeContent(w, r, "", o.at, bytes.NewReader(o.data))
	}
}

func (s *Storage) list(w io.Writer, prefix string) {
	type content struct {
		Key, LastModified, ETag string
		Size                    int
	}
	var list struct {
		XMLName  xml.Name `xml:"ListBucketResult"`
		Contents []content
	}
	for k, o := range s.objects {
		if strings.HasPrefix(k, prefix) {
			list.Contents = append(list.Contents, content{k, o.at.UTC().Format("2006-01-02T15:04:05.000Z"), `"x"`, len(o.data)})
		}
	}
	slices.SortFunc(list.Contents, func(a, b content) int { return strings.Compare(a.Key, b.Key) })
	_ = xml.NewEncoder(w).Encode(list)
}
