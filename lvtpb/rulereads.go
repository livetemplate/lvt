package lvtpb

import (
	"regexp"
	"strings"

	"ganigeorgiev.com/fexpr"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/search"
)

// reads is what rules, filters and sort orders read beside the record that
// they are for. It comes from the parsed rule, in the way that PocketBase
// follows a field (core.RecordFieldResolver).
type reads struct {
	// fields has, by the id of a collection, the fields that they read. A nil
	// map stands for each field. A new or deleted record always counts.
	fields map[string]map[string]bool
	timed  bool // the result also depends on the time
	any    bool // it is not known what they read, so each change counts
}

// anyCollection is the key in clientSets of a list with reads.any.
const anyCollection = "*"

// collections returns the keys in clientSets of what r reads.
func (r *reads) collections() []string {
	var ids []string
	for id := range r.fields {
		ids = append(ids, id)
	}
	if r.any {
		ids = append(ids, anyCollection)
	}
	return ids
}

// concerns reports whether a change of a record of the collection id can
// change the result. saved is nil for a new or a deleted record.
func (r *reads) concerns(id string, saved *savedFields) bool {
	fields, ok := r.fields[id]
	if !ok {
		return r.any
	}
	if saved == nil || saved.any || fields == nil {
		return true
	}
	for name := range saved.names {
		if fields[name] {
			return true
		}
	}
	return false
}

// add notes that a field of col is read. An empty name stands for the
// records themselves: one more or one less counts.
func (r *reads) add(s *server, col *core.Collection, name string) {
	if r.fields == nil {
		r.fields = map[string]map[string]bool{}
	}
	fields, ok := r.fields[col.Id]
	if ok && fields == nil {
		return
	}
	if !ok {
		fields = map[string]bool{}
		r.fields[col.Id] = fields
		if col.IsView() {
			r.addView(s, col)
		}
	}
	if name != "" {
		fields[name] = true
	}
}

// addView notes each field of the collections that a view reads.
func (r *reads) addView(s *server, view *core.Collection) {
	cols, err := s.viewSources(view)
	if err != nil {
		s.app.Logger().Error("lvtpb: find what a view reads", "view", view.Name, "error", err)
		r.any = true
	}
	if r.fields == nil {
		r.fields = map[string]map[string]bool{}
	}
	for _, col := range cols {
		r.fields[col.Id] = nil
	}
}

// reader follows the fields of one rule, filter or sort order.
type reader struct {
	*reads
	s    *server
	col  *core.Collection // of the record that the rule is for
	auth *core.Record
	// own says that a change of this record is noticed without this reader, so
	// its fields do not count.
	own bool
	// client says that PocketBase adds the list rule of each other collection,
	// and the check of a hidden email, as it does for a filter of a user.
	client bool
}

// rule notes what a rule or a filter reads. A text that PocketBase does not
// accept reads nothing, because its query does not run.
func (r reader) rule(text string) {
	if text == "" {
		return
	}
	groups, err := fexpr.Parse(text)
	if err != nil {
		return
	}
	r.groups(groups)
}

func (r reader) groups(groups []fexpr.ExprGroup) {
	for _, g := range groups {
		switch item := g.Item.(type) {
		case fexpr.Expr:
			r.token(item.Left)
			r.token(item.Right)
		case fexpr.ExprGroup:
			r.groups([]fexpr.ExprGroup{item})
		case []fexpr.ExprGroup:
			r.groups(item)
		default:
			r.any = true
		}
	}
}

func (r reader) sort(text string) {
	if text == "" {
		return
	}
	for _, by := range search.ParseSortFromString(text) {
		if !strings.HasPrefix(by.Name, "@row") && by.Name != "@random" {
			r.field(by.Name)
		}
	}
}

func (r reader) token(t fexpr.Token) {
	switch t.Type {
	case fexpr.TokenText, fexpr.TokenNumber:
	case fexpr.TokenIdentifier:
		r.field(t.Literal)
	case fexpr.TokenFunction:
		args, _ := t.Meta.([]fexpr.Token)
		for _, arg := range args {
			r.token(arg)
		}
		switch t.Literal {
		case "geoDistance":
		case "strftime": // SQLite takes the time of now without a second value, and for the text 'now'
			r.timed = r.timed || len(args) < 2 || args[1].Type == fexpr.TokenText
		default:
			r.any, r.timed = true, true
		}
	default:
		r.any = true
	}
}

// field notes what one name of a rule reads.
func (r reader) field(name string) {
	switch path := strings.Split(name, "."); {
	case strings.HasPrefix(name, "@request.auth."):
		if r.auth != nil { // else it is null
			r.own = true // refreshUser notices a change of the user
			if name != "@request.auth.id" {
				r.listRule(r.auth.Collection(), true)
			}
			r.follow(r.auth.Collection(), path[2:])
		}
	case strings.HasPrefix(name, "@request."):
		// a value of the request
	case strings.HasPrefix(name, "@collection.") && len(path) > 2:
		name, _, _ := strings.Cut(path[1], ":")
		if col := r.enter(name); col != nil {
			r.add(r.s, col, "")
			r.own = false
			r.follow(col, path[2:])
		}
	case strings.HasPrefix(name, "@"):
		r.timed = true
	default:
		r.follow(r.col, path)
	}
}

// enter returns the collection that a rule goes on to.
func (r reader) enter(nameOrID string) *core.Collection {
	col, err := r.s.app.FindCachedCollectionByNameOrId(nameOrID)
	if err != nil {
		r.any = true
		return nil
	}
	r.listRule(col, false)
	return col
}

// listRule notes the list rule of a collection that a filter of a user goes
// on to. own is that of reader, for the record there.
func (r reader) listRule(col *core.Collection, own bool) {
	if r.client && col.ListRule != nil {
		reader{reads: r.reads, s: r.s, col: col, auth: r.auth, own: own}.rule(*col.ListRule)
	}
}

// backRelation is the name of a relation in the other direction.
var backRelation = regexp.MustCompile(`^(\w+)_via_(\w+)$`)

// follow goes along path, from a record of col.
func (r reader) follow(col *core.Collection, path []string) {
	for i, name := range path {
		name, _, _ = strings.Cut(name, ":") // a modifier, such as :length
		field := col.Fields.GetByName(name)
		if field != nil && !r.own {
			r.add(r.s, col, name)
			if r.client && name == core.FieldNameEmail {
				r.add(r.s, col, core.FieldNameEmailVisibility)
			}
		}
		if i == len(path)-1 {
			return
		}
		switch f := field.(type) {
		case *core.RelationField:
			onlyID := i == len(path)-2 && path[i+1] == core.FieldNameId
			if onlyID && !f.IsMultiple() {
				return // PocketBase takes the id from the relation
			}
			if col = r.enter(f.CollectionId); col == nil || onlyID {
				return // the relation holds the ids
			}
			r.add(r.s, col, "")
		case nil:
			back := backRelation.FindStringSubmatch(name)
			if back == nil {
				return // null, or a query that does not run
			}
			if col = r.enter(back[1]); col == nil {
				return
			}
			r.add(r.s, col, back[2])
		default:
			return // the rest is a path in a JSON value
		}
		r.own = false
	}
}

// rowReads returns what decides which records of src auth sees, and in which
// order.
func (s *server) rowReads(src source, auth *core.Record) *reads {
	out := &reads{}
	r := reader{reads: out, s: s, col: src.col, auth: auth, own: true}
	if src.col.ListRule != nil {
		r.rule(*src.col.ListRule)
	}
	r.client = true
	if filter, err := src.bound(); err == nil { // else the query does not run
		r.rule(filter)
	}
	r.sort(src.sort)
	return out
}

// contentReads returns what decides how a record of src looks to auth: the
// fields of a view, the hidden email of a user, and the records that the list
// expands, which are of related.
func (s *server) contentReads(src source, related []*core.Collection, auth *core.Record) *reads {
	out := &reads{}
	if src.col.IsView() {
		out.addView(s, src.col)
	}
	rule := func(col *core.Collection, rule *string) {
		if rule != nil {
			reader{reads: out, s: s, col: col, auth: auth, own: true}.rule(*rule)
		}
	}
	rule(src.col, src.col.ManageRule)
	for _, col := range related {
		rule(col, col.ViewRule)
		rule(col, col.ManageRule)
	}
	return out
}
