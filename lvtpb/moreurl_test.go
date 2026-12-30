package lvtpb

import (
	"maps"
	"net/http/httptest"
	"net/url"
	"testing"
)

// pagedState is a page at query that shows two of the lists a and b, five rows
// at a time. a shows ten rows and has more.
func pagedState(query url.Values) State {
	return State{
		QueryParams: firstValues(query),
		query:       query,
		More:        map[string]bool{"a": true, "b": false},
		Shown:       map[string]int{"a": 10, "b": 5},
		pageSizes:   map[string]int{"a": 5, "b": 5},
	}
}

func TestMoreURL(t *testing.T) {
	st := pagedState(url.Values{"shown.a": {"10"}, "tag": {"x", "y"}, "q": {"old"}, "off": {"1"}})
	want := map[string]string{"a": "?off=1&q=old&shown.a=15&tag=x&tag=y"}
	if got := st.MoreURL(); !maps.Equal(got, want) {
		t.Errorf("MoreURL = %v, want %v", got, want)
	}

	// An action changed what the page searches for.
	delete(st.QueryParams, "off")
	st.QueryParams["q"], st.QueryParams["empty"] = "a & b", ""
	want["a"] = "?empty=&q=a+%26+b&shown.a=15&tag=x&tag=y"
	if got := st.MoreURL(); !maps.Equal(got, want) {
		t.Errorf("after an action, MoreURL = %v, want %v", got, want)
	}

	if got := (State{}).MoreURL(); len(got) != 0 {
		t.Errorf("a page without lists: MoreURL = %v, want none", got)
	}
}

// TestSetPath: Path, where the language switch goes back to, has the rows
// that the page shows now and not those of the address it connected with.
func TestSetPath(t *testing.T) {
	for _, tt := range []struct{ connected, now, want string }{
		{"/x%2Fy/list?tag=1&tag=2&shown.a=10", "tag=1&tag=2&shown.a=10", "/x%2Fy/list?tag=1&tag=2&shown.a=10"},
		{"/x%2Fy/list?q=1", "q=2", "/x%2Fy/list?q=2&shown.a=10"},
	} {
		r := httptest.NewRequest("GET", tt.connected, nil)
		query, err := url.ParseQuery(tt.now)
		if err != nil {
			t.Fatal(err)
		}
		st := pagedState(query)
		st.Path = r.URL.RequestURI()
		st.setPath(r)
		if st.Path != tt.want {
			t.Errorf("connected at %s, now at ?%s: Path = %q, want %q", tt.connected, tt.now, st.Path, tt.want)
		}
	}
}
