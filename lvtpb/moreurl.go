package lvtpb

import (
	"maps"
	"net/http"
	"net/url"
	"strconv"
)

// shownParam starts the query parameter with the number of rows that a list
// shows: at /tasks?shown.recent=40, the list "recent" shows 40 rows.
const shownParam = "shown."

// MoreURL is, by list name, the address that shows the next page of a list
// with a PageSize. A list with no rows left to show has none:
//
//	{{with .MoreURL.recent}}<a href="{{.}}">Show more</a>{{end}}
//
// It keeps the other parameters of the address, and the rows that the other
// lists show.
func (st State) MoreURL() map[string]string {
	urls := map[string]string{}
	for name := range st.pageSizes {
		if st.More[name] {
			urls[name] = "?" + st.address(name).Encode()
		}
	}
	return urls
}

// address is the query for the page as it is now, with one page more of the
// list named more. It has the changes that an action made to QueryParams.
func (st State) address(more string) url.Values {
	query := url.Values{}
	for name, v := range st.QueryParams {
		query[name] = []string{v}
		if all := st.query[name]; len(all) > 0 && all[0] == v {
			query[name] = all
		}
	}
	for name, size := range st.pageSizes {
		n := st.Shown[name]
		if name == more {
			n += size
		}
		if n > size {
			query.Set(shownParam+name, strconv.Itoa(n))
		} else {
			query.Del(shownParam + name)
		}
	}
	return query
}

// setPath sets Path to the address of the page as it is now. On a WebSocket,
// r has the address from when it connected.
func (st *State) setPath(r *http.Request) {
	if r == nil {
		return
	}
	query := st.address("")
	if maps.Equal(firstValues(query), firstValues(r.URL.Query())) {
		return
	}
	st.Path = (&url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: query.Encode()}).RequestURI()
}
