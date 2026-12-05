package lvtpb

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/search"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/subscriptions"
)

// Queries are named live queries. A page whose template uses .Live.<name>
// shows the rows of the query with that name.
type Queries map[string]*QueryDef

// QueryDef is one named live query. Build it with Query.
type QueryDef struct {
	collection, filter, sort string
}

// Query starts a live query on a collection. The list rule of the
// collection still applies: Filter can narrow what a user sees, never widen
// it.
func Query(collection string) *QueryDef { return &QueryDef{collection: collection} }

// Filter adds a PocketBase filter, such as "done = false". It is checked
// apart from the list rule, so the two always combine with AND.
func (q *QueryDef) Filter(filter string) *QueryDef { q.filter = filter; return q }

// Sort orders the rows, such as "-created,title". A sorted query reads its
// rows again on each create or update, so new rows land in order.
func (q *QueryDef) Sort(sort string) *QueryDef { q.sort = sort; return q }

// source is one live list on a page: a collection, or a named query on one.
type source struct {
	name   string // the key in State.Live
	col    *core.Collection
	filter string
	sort   string
}

// topic is the broker subscription of src. PocketBase's broker checks the
// filter apart from the list rule for each record it sends.
func (src source) topic() string {
	topic := src.col.Name + "/*"
	if src.filter == "" {
		return topic
	}
	opts, _ := json.Marshal(subscriptions.SubscriptionOptions{Query: map[string]string{search.FilterQueryParam: src.filter}})
	return topic + "?options=" + url.QueryEscape(string(opts))
}

// liveNames finds the names a page template reads as .Live.<name>.
var liveNames = regexp.MustCompile(`\.Live\.([A-Za-z_][A-Za-z0-9_]*)`)

// pageQueries returns the named queries that the text of a page uses.
func pageQueries(text []byte, all Queries) map[string]*QueryDef {
	found := map[string]*QueryDef{}
	for _, m := range liveNames.FindAllSubmatch(text, -1) {
		if q, ok := all[string(m[1])]; ok {
			found[string(m[1])] = q
		}
	}
	return found
}

// applyRule narrows q to the rows that rule lets info see, as PocketBase's
// list API does. A nil rule allows only superusers.
func (s *server) applyRule(q *dbx.SelectQuery, col *core.Collection, info *core.RequestInfo, rule *string) (allowed bool, err error) {
	if info.HasSuperuserAuth() {
		return true, nil
	}
	if rule == nil {
		return false, nil
	}
	if *rule == "" {
		return true, nil
	}
	resolver := core.NewRecordFieldResolver(s.app, col, info, true)
	expr, err := search.FilterData(*rule).BuildExpr(resolver)
	if err != nil {
		return false, err
	}
	q.AndWhere(expr)
	return true, resolver.UpdateQuery(q)
}

// applyFilter narrows q by a query's own filter, in its own WHERE term, so
// a filter such as "id = ” || id != ”" cannot reach past the rule. Like a
// client filter in PocketBase's list API, it cannot read hidden fields.
func (s *server) applyFilter(q *dbx.SelectQuery, col *core.Collection, info *core.RequestInfo, filter, sort string) error {
	if filter == "" && sort == "" {
		return nil
	}
	resolver := core.NewRecordFieldResolver(s.app, col, info, false)
	if filter != "" {
		expr, err := search.FilterData(filter).BuildExpr(resolver)
		if err != nil {
			return fmt.Errorf("filter %q: %w", filter, err)
		}
		q.AndWhere(expr)
	}
	var fields []search.SortField
	if sort != "" {
		fields = search.ParseSortFromString(sort)
	}
	for _, f := range fields {
		expr, err := f.BuildExpr(resolver)
		if err != nil {
			return fmt.Errorf("sort %q: %w", sort, err)
		}
		if expr != "" {
			q.AndOrderBy(expr)
		}
	}
	return resolver.UpdateQuery(q)
}

// canSee reports whether rec passes the list rule and the filter of src for
// auth: what PocketBase's broker checks before it sends a record.
func (s *server) canSee(rec *core.Record, src source, auth *core.Record) bool {
	info := requestInfo(auth)
	if ok, _ := s.app.CanAccessRecord(rec, info, src.col.ListRule); !ok {
		return false
	}
	if src.filter == "" {
		return true
	}
	q := s.app.ConcurrentDB().Select("(1)").From(src.col.Name).
		AndWhere(dbx.HashExp{src.col.Name + ".id": rec.Id})
	if err := s.applyFilter(q, src.col, info, src.filter, ""); err != nil {
		return false
	}
	var exists int
	return q.Limit(1).Row(&exists) == nil && exists > 0
}
