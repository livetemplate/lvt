package lvtpb

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"ganigeorgiev.com/fexpr"
	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/search"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/subscriptions"
	"github.com/spf13/cast"
)

// Queries are named live queries. A page whose template uses .Live.<name>
// shows the rows of the query with that name.
type Queries map[string]*QueryDef

// QueryDef is one named live query. Build it with Query.
type QueryDef struct {
	collection, filter, sort string
	expand                   []string
	pageSize                 int
	required                 bool
}

// Query starts a live query on a collection. The list rule of the
// collection still applies: Filter can narrow what a user sees, never widen
// it.
func Query(collection string) *QueryDef { return &QueryDef{collection: collection} }

// The builders return a copy, so one base query can feed several names.

// Filter adds a PocketBase filter, such as "done = false". It is checked
// apart from the list rule, so the two always combine with AND.
func (q QueryDef) Filter(filter string) *QueryDef { q.filter = filter; return &q }

// Sort orders the rows, such as "-created,title". A sorted query reads its
// rows again on each create or update, so new rows land in order.
func (q QueryDef) Sort(sort string) *QueryDef { q.sort = sort; return &q }

// Expand adds the records that relation fields point at, under "expand" in
// each row, as PocketBase's API does with ?expand=. A path is relation
// fields joined by dots, such as "owner" or "owner.team". A related record
// shows only to users that its collection's view rule lets see it. A row
// updates when one of its related records changes.
//
// Back-relations, such as "tasks_via_owner", are not supported. Each page
// reads its related records under its own view rule, so one change costs
// one more query for each open page that expands.
func (q QueryDef) Expand(paths ...string) *QueryDef {
	q.expand = append(slices.Clip(q.expand), paths...)
	return &q
}

// PageSize makes the list show n rows at first, and n more each time the
// page's show-more action runs for it:
//
//	<form method="post"><input type="hidden" name="list" value="open">
//	<button name="show-more">Show more</button></form>
//
// .More.<name> is true while rows are left to show. A list never shows
// more than Config.MaxRows rows, and the server log warns when one
// reaches it. n below 1 counts as 1. Without PageSize, a list shows up to
// Config.MaxRows rows at once.
func (q QueryDef) PageSize(n int) *QueryDef { q.pageSize = max(n, 1); return &q }

// Required makes a page that shows the query a 404 when the query finds no
// row for the visitor, such as a shop page for a slug no shop has, or a
// staff page for a visitor who is not staff. It is checked on every
// request (a page load, a posted action, the WebSocket upgrade) and again
// before each action sent over an open WebSocket, so a visitor who cannot
// load the page cannot act on it either. A query on a collection that does
// not exist counts as finding no row. The collection's list rule still
// decides what each visitor sees, on load and live.
func (q QueryDef) Required() *QueryDef { q.required = true; return &q }

// source is one live list on a page: a collection, or a named query on one.
type source struct {
	name     string // the key in State.Live
	col      *core.Collection
	filters  []string     // a row matches each of them
	params   []dbx.Params // placeholder values for filters
	sort     string
	expand   []string
	pageSize int      // 0: one window of Config.MaxRows rows
	required bool     // the page is a 404 when this list is empty
	tx       core.App // the transaction that reads it, or nil
}

// topic is the broker subscription of src, or "" when the list takes its
// changes from lvtpb's own hooks instead. PocketBase's broker checks the
// filter apart from the list rule for each record it sends.
//
// The broker cannot bind placeholder values, so a filter with values, such
// as a page's {:shop}, would match no record there, and a subscription
// without the filter would wake the list for every record of the
// collection. Such a list is routed: the hooks wake it for a new or changed
// record only when the record can be one of its rows (liveClient.mayShow).
func (src source) topic() string {
	if src.routed() {
		return ""
	}
	topic := src.col.Name + "/*"
	if len(src.filters) == 0 {
		return topic
	}
	opts, err := json.Marshal(subscriptions.SubscriptionOptions{Query: map[string]string{search.FilterQueryParam: src.filters[0]}})
	if err != nil {
		return ""
	}
	return topic + "?options=" + url.QueryEscape(string(opts))
}

// routed reports whether lvtpb's hooks, not the broker, tell the list of
// new and changed records: a list whose filter has placeholders, or one with
// more filters than the broker takes. The hooks
// run for the records that PocketBase saves and deletes, as the broker's
// do, so neither kind of list hears of a write that goes around them.
func (src source) routed() bool {
	return len(src.filters) > 1 || slices.ContainsFunc(src.filters, func(f string) bool { return len(placeholders(f)) > 0 })
}

// texts returns the filters of a source that has at most one.
func texts(filter string) []string {
	if filter == "" {
		return nil
	}
	return []string{filter}
}

// bound returns src's filters with the values in them: the text of the query
// that runs, and so of the key of a shared list (listKey).
func (src source) bound() ([]string, error) {
	var values []string
	for _, params := range src.params {
		for name, value := range params {
			text, err := filterValue(value)
			if err != nil {
				return nil, fmt.Errorf("filter %q: the value of %q: %w", src.filters, name, err)
			}
			values = append(values, "{:"+name+"}", text)
		}
	}
	with := strings.NewReplacer(values...)
	filters := make([]string, len(src.filters))
	for i, filter := range src.filters {
		filters[i] = with.Replace(filter)
	}
	return filters, nil
}

// filterValue writes a value into a filter. PocketBase does the same with
// strconv.Quote, which writes a non-breaking space or a part of an emoji as
// an escape that fexpr does not read back. Such a value then finds nothing.
func filterValue(value any) (string, error) {
	switch value.(type) {
	case nil:
		return "null", nil
	case bool, float64, float32, int, int64, int32, int16, int8, uint, uint64, uint32, uint16, uint8:
		return cast.ToStringE(value)
	}
	text, err := cast.ToStringE(value)
	if err != nil {
		raw, err := json.Marshal(value)
		if err != nil {
			return "", err
		}
		text = string(raw)
	}
	if strings.ContainsRune(text, 0) || !utf8.ValidString(text) {
		return strconv.Quote(text), nil // fexpr cannot hold it, and no record has it
	}
	return `"` + textQuotes.Replace(text) + `"`, nil
}

// textQuotes escapes what ends a text or starts an escape in a filter.
var textQuotes = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// equalTerm is a term of a filter, field = value, that every row of the
// list satisfies.
type equalTerm struct{ field, value string }

// equalTerms returns the terms of src's filters that a record can be
// checked against without a query, see the function of that name.
//
// The filters are bound as in the read, so each value is the one that
// PocketBase compares with.
func (src source) equalTerms() (terms []equalTerm) {
	filters, _ := src.bound() // none after an error
	for _, filter := range filters {
		terms = append(terms, equalTerms(src.col, filter, "")...)
	}
	return terms
}

// equalTerms returns the terms of a filter or a rule of col that a record
// can be checked against without a query: field = 'text' at the top of a
// filter that joins its terms with && only, for a field that holds one plain
// text value. A record that differs from one of them is not a row of the
// list; a record that agrees with all of them may be, and the list reads it
// to find out. A filter of another shape gives no terms.
//
// user is the value of @request.auth.id in a rule, or "" when there is none.
func equalTerms(col *core.Collection, filter, user string) []equalTerm {
	if filter == "" {
		return nil
	}
	groups, err := fexpr.Parse(filter)
	if err != nil {
		return nil
	}
	var terms []equalTerm
	for _, g := range groups {
		if g.Join != fexpr.JoinAnd {
			return nil
		}
		e, ok := g.Item.(fexpr.Expr)
		if !ok || e.Op != fexpr.SignEq {
			continue
		}
		field, value := e.Left, e.Right
		if field.Type != fexpr.TokenIdentifier || field.Literal == "@request.auth.id" {
			field, value = value, field
		}
		if user != "" && value.Type == fexpr.TokenIdentifier && value.Literal == "@request.auth.id" {
			value = fexpr.Token{Type: fexpr.TokenText, Literal: user}
		}
		if field.Type == fexpr.TokenIdentifier && value.Type == fexpr.TokenText && holdsPlainText(col.Fields.GetByName(field.Literal)) {
			terms = append(terms, equalTerm{field: field.Literal, value: value.Literal})
		}
	}
	return terms
}

// holdsPlainText reports whether f stores one text value that SQLite
// compares byte for byte, as Go compares strings.
func holdsPlainText(f core.Field) bool {
	switch f := f.(type) {
	case *core.TextField, *core.EmailField, *core.URLField:
		return true
	case *core.RelationField:
		return !f.IsMultiple()
	case *core.SelectField:
		return !f.IsMultiple()
	}
	return false
}

// liveNames finds the names a page template reads as .Live.<name>.
var liveNames = regexp.MustCompile(`\.Live\.([A-Za-z_][A-Za-z0-9_]*)`)

// pageQueries returns the live lists that the text of a page uses, other
// than own (the page's own collection): each .Live.<name> is the named query
// of that name, or else the collection of that name, unfiltered. A name that
// is neither is skipped when the page loads.
func pageQueries(text []byte, all Queries, own string) map[string]*QueryDef {
	found := map[string]*QueryDef{}
	for _, m := range liveNames.FindAllSubmatch(text, -1) {
		name := string(m[1])
		if q, ok := all[name]; ok {
			found[name] = q
		} else if name != own {
			found[name] = Query(name)
		}
	}
	return found
}

// narrow narrows q to the rows that rule lets info see, then by a query's
// own filters and sort, as PocketBase's list API does. A nil rule allows
// only superusers. Each filter is its own WHERE term, so a filter such as
// "id = ” || id != ”" cannot reach past the rule or a different filter, and
// like a client filter it cannot read hidden fields.
//
// The rule and the filters share one resolver, so when two walk the same
// relation, such as a rule on team.owner and a filter on team.slug,
// the query joins it once. Two resolvers would each join it under the same
// alias, and SQLite refuses the column as ambiguous.
func (s *server) narrow(q *dbx.SelectQuery, src source, info *core.RequestInfo, rule *string) (allowed bool, err error) {
	resolver := core.NewRecordFieldResolver(s.appOf(src), src.col, info, true)
	if !info.HasSuperuserAuth() {
		if rule == nil {
			return false, nil
		}
		if *rule != "" {
			expr, err := search.FilterData(*rule).BuildExpr(resolver)
			if err != nil {
				return false, err
			}
			q.AndWhere(expr)
		}
	}
	// From here on the resolver refuses hidden fields: the rule above was
	// built with them, the filter and sort below are not. Keep this order.
	resolver.SetAllowHiddenFields(false)
	filters, err := src.bound()
	if err != nil {
		return false, err
	}
	for i, filter := range filters {
		expr, err := search.FilterData(filter).BuildExpr(resolver)
		if err != nil {
			return false, fmt.Errorf("filter %q: %w", src.filters[i], err)
		}
		q.AndWhere(expr)
	}
	var fields []search.SortField
	if src.sort != "" {
		fields = search.ParseSortFromString(src.sort)
	}
	for _, f := range fields {
		expr, err := f.BuildExpr(resolver)
		if err != nil {
			return false, fmt.Errorf("sort %q: %w", src.sort, err)
		}
		if expr != "" {
			q.AndOrderBy(expr)
		}
	}
	return true, resolver.UpdateQuery(q)
}

// maxExpandDepth is PocketBase's limit on relations in one expand path.
// It ignores the rest of a deeper path without a word, so lvtpb refuses it.
const maxExpandDepth = 6

// expandCollections returns the collections that the expand paths of a
// list reach, one for each relation field on each path. Their view rules
// decide which related records a user sees, so like a list rule they must
// not read the request.
func (s *server) expandCollections(col *core.Collection, paths []string) ([]*core.Collection, error) {
	var out []*core.Collection
	for _, path := range paths {
		if strings.Count(path, ".") >= maxExpandDepth {
			return nil, fmt.Errorf("expand %q: PocketBase expands at most %d relations deep", path, maxExpandDepth)
		}
		at := col
		for name := range strings.SplitSeq(path, ".") {
			if strings.Contains(name, "_via_") {
				return nil, fmt.Errorf("expand %q: back-relations such as %q are not supported", path, name)
			}
			rel, ok := at.Fields.GetByName(name).(*core.RelationField)
			if !ok {
				return nil, fmt.Errorf("expand %q: %q is not a relation field of %q", path, name, at.Name)
			}
			next, err := s.app.FindCachedCollectionByNameOrId(rel.CollectionId)
			if err != nil {
				return nil, fmt.Errorf("expand %q: %w", path, err)
			}
			if err := checkLiveRule(next, "view", next.ViewRule); err != nil {
				return nil, err
			}
			out = append(out, next)
			at = next
		}
	}
	return out, nil
}

// appOf is the app that reads src.
func (s *server) appOf(src source) core.App {
	if src.tx != nil {
		return src.tx
	}
	return s.app
}

// current returns src with the collection as it is now, so a rule changed
// in the dashboard applies from the next read or check, as it does in
// PocketBase's broker. A deleted collection is an error.
func (s *server) current(src source) (source, error) {
	col, err := s.app.FindCachedCollectionByNameOrId(src.col.Id)
	if err != nil {
		return src, fmt.Errorf("collection %q: %w", src.col.Name, err)
	}
	src.col = col
	return src, nil
}
