package lvtpb

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"ganigeorgiev.com/fexpr"
	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
)

// reads is what the queries of a list read beside the records that the list
// is for. It comes from the queries that PocketBase builds, and SQLite names
// their tables. So it needs no knowledge of how a rule leads to a table.
type reads struct {
	// fields has, by the id of a collection, the fields that they read. A nil
	// map stands for each field. A new or deleted record always counts.
	fields map[string]map[string]bool
	timed  bool // the result also depends on the time
}

// concerns reports whether a change of a record of the collection id can
// change the result. saved has the fields that changed. It is nil if each
// field counts, as for a new or a deleted record.
func (r *reads) concerns(id string, saved map[string]bool) bool {
	fields, ok := r.fields[id]
	if !ok || saved == nil || fields == nil {
		return ok
	}
	for name := range saved {
		if fields[name] {
			return true
		}
	}
	return false
}

// add notes that fields of the collection id are read, or each field for nil.
func (r *reads) add(id string, fields map[string]bool) {
	if r.fields == nil {
		r.fields = map[string]map[string]bool{}
	}
	have, ok := r.fields[id]
	if ok && have == nil || fields == nil {
		r.fields[id] = nil
		return
	}
	if !ok {
		have = map[string]bool{}
		r.fields[id] = have
	}
	for name := range fields {
		have[name] = true
	}
}

// The parts of a query of PocketBase. Each table but the first has an alias,
// and each column has the alias of its table.
var (
	// tableInQuery also has the alias in "ON `alias`.`id`={:user}", which is
	// the row of the user, and the one in "ON [[alias.id]] = [[relation]]".
	tableInQuery  = regexp.MustCompile("(?:FROM|JOIN) `(\\w+)` `(\\w+)`(?: ON (?:`(\\w+)`\\.`id`=\\{:\\w+\\}|\\[\\[(\\w+)\\.id\\]\\] = \\[\\[))?")
	columnInQuery = regexp.MustCompile("(\\w+)(?:`\\.`|\\.)(\\w+)")
)

// addQuery notes what q reads. col is the collection of its records. client
// says that q has a filter of a user, for which PocketBase adds the list rule
// of each other collection.
//
// SQLite names the tables. The text of the query then says which fields count,
// and which rows need no signal of their own: the record itself, the user
// (refreshUser), and a record of which only the id is read through a relation,
// because the relation has the id. If the text leaves a doubt, each field of
// the table counts.
func (r *reads) addQuery(s *server, col *core.Collection, q *dbx.SelectQuery, client bool) error {
	built := q.Select("[[" + col.Name + ".id]]").Build()
	text := built.SQL()
	views := col.IsView()
	if !views && !strings.Contains(text, " JOIN ") {
		return nil // it has only its first table
	}
	columns := map[string]map[string]bool{} // by alias
	for _, m := range columnInQuery.FindAllStringSubmatch(text, -1) {
		if columns[m[1]] == nil {
			columns[m[1]] = map[string]bool{}
		}
		columns[m[1]][m[2]] = true
	}
	named, counts := map[string]int{col.Name: 1}, map[string][]map[string]bool{}
	for _, m := range tableInQuery.FindAllStringSubmatch(text, -1) {
		table, alias, user, related := m[1], m[2], m[3], m[4]
		named[table]++
		onlyID := related == alias && len(columns[alias]) == 1 // the id, which joins it
		if user != alias && !onlyID && (table != col.Name || alias != "__mm_"+table) {
			counts[table] = append(counts[table], columns[alias])
		}
		if other, err := s.app.FindCachedCollectionByNameOrId(table); err == nil {
			views = views || other.IsView()
			if client && other.ListRule != nil {
				r.timed = r.timed || usesTime(*other.ListRule)
			}
		}
	}
	tables, err := s.tablesOf(text, built.Params())
	if err != nil {
		return err
	}
	for _, table := range tables {
		other, err := s.app.FindCachedCollectionByNameOrId(table)
		if err != nil {
			continue // a table that PocketBase does not write records to
		}
		if views || strings.Count(text+" ", "`"+table+"` ") != named[table] {
			r.add(other.Id, nil)
			continue
		}
		for _, fields := range counts[table] {
			r.add(other.Id, fields)
		}
	}
	return nil
}

// tablesOf returns the tables that a query reads, also through a view.
// SQLite's EXPLAIN gives the first page of each table and index that the query
// opens, and sqlite_master has the table of each page.
func (s *server) tablesOf(query string, params dbx.Params) ([]string, error) {
	db, ok := s.app.ConcurrentDB().(*dbx.DB)
	if !ok {
		return nil, fmt.Errorf("lvtpb: the database is a %T", s.app.ConcurrentDB())
	}
	var tables []string
	err := db.Transactional(func(tx *dbx.Tx) error {
		// A VACUUM or a new field gives tables other pages. A transaction sees one
		// state of the database from its first read on, so all of this is of one
		// state. The first read also makes the connection load a new schema, which
		// EXPLAIN alone does not do.
		var one int
		if err := tx.NewQuery("SELECT count(*) FROM (SELECT 1 FROM sqlite_master LIMIT 1)").Row(&one); err != nil {
			return err
		}
		var ops []struct {
			Opcode string `db:"opcode"`
			P2     int    `db:"p2"`
		}
		if err := tx.NewQuery("EXPLAIN " + query).Bind(params).All(&ops); err != nil {
			return err
		}
		opened := map[int]bool{}
		for _, op := range ops {
			if op.Opcode == "OpenRead" || op.Opcode == "ReopenIdx" {
				opened[op.P2] = true
			}
		}
		if len(opened) == 0 {
			return nil
		}
		var pages []struct {
			Page  int    `db:"rootpage"`
			Table string `db:"tbl_name"`
		}
		if err := tx.Select("rootpage", "tbl_name").From("sqlite_master").Where(dbx.In("rootpage", list.ToInterfaceSlice(slices.Collect(maps.Keys(opened)))...)).All(&pages); err != nil {
			return err
		}
		delete(opened, 1) // of sqlite_master itself
		for _, p := range pages {
			delete(opened, p.Page)
			if !slices.Contains(tables, p.Table) {
				tables = append(tables, p.Table)
			}
		}
		if len(opened) > 0 {
			return fmt.Errorf("lvtpb: SQLite has no name for the tables at the pages %v", slices.Sorted(maps.Keys(opened)))
		}
		return nil
	})
	return tables, err
}

// rowReads returns what decides which records of src auth sees, and in which
// order. If a rule or a filter cannot be used, the list has no rows and reads
// nothing: a change of a collection reads each list again.
func (s *server) rowReads(src source, auth *core.Record) (*reads, error) {
	out := &reads{}
	if src.col.ListRule != nil {
		out.timed = usesTime(*src.col.ListRule)
	}
	filters, err := src.bound()
	if err != nil {
		return out, nil
	}
	for _, filter := range filters {
		out.timed = out.timed || usesTime(filter)
	}
	q, err := s.query(src, auth)
	if err != nil || q == nil {
		return out, nil
	}
	return out, out.addQuery(s, src.col, q, true)
}

// contentReads returns what decides how a record of src looks to auth: the
// fields of a view, the hidden email of a user, and the records that the list
// expands, which are of related.
func (s *server) contentReads(src source, related []*core.Collection, auth *core.Record) (*reads, error) {
	out := &reads{}
	if src.col.IsView() {
		cols, err := s.viewSources(src.col)
		if err != nil {
			return nil, err
		}
		for _, col := range cols {
			out.add(col.Id, nil)
		}
	}
	rule := func(col *core.Collection, kind string, rule *string) error {
		if rule == nil || *rule == "" || checkLiveRule(col, kind, rule) != nil {
			return nil
		}
		out.timed = out.timed || usesTime(*rule)
		q := s.app.RecordQuery(col)
		if _, err := s.narrow(q, source{col: col}, requestInfo(auth), rule); err != nil {
			return nil // PocketBase then shows less
		}
		return out.addQuery(s, col, q, false)
	}
	if err := rule(src.col, "manage", src.col.ManageRule); err != nil {
		return nil, err
	}
	for _, col := range related {
		if err := rule(col, "view", col.ViewRule); err != nil {
			return nil, err
		}
		if err := rule(col, "manage", col.ManageRule); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// viewSources returns the collections that the query of a view reads.
func (s *server) viewSources(view *core.Collection) ([]*core.Collection, error) {
	tables, err := s.tablesOf("SELECT * FROM {{"+view.Name+"}}", nil)
	if err != nil {
		return nil, fmt.Errorf("lvtpb: find the tables of view %q: %w", view.Name, err)
	}
	var out []*core.Collection
	for _, table := range tables {
		if col, err := s.app.FindCachedCollectionByNameOrId(table); err == nil {
			out = append(out, col)
		}
	}
	return out, nil
}

// usesTime reports whether the result of a rule or a filter depends on the
// time. The query does not say it, because PocketBase puts the time of now in
// as a value.
func usesTime(text string) bool {
	groups, err := fexpr.Parse(text)
	return err == nil && groupsUseTime(groups) // else its query does not run
}

func groupsUseTime(groups []fexpr.ExprGroup) bool {
	for _, g := range groups {
		uses := true // of a kind that this version of lvtpb does not know
		switch item := g.Item.(type) {
		case fexpr.Expr:
			uses = tokenUsesTime(item.Left) || tokenUsesTime(item.Right)
		case fexpr.ExprGroup:
			uses = groupsUseTime([]fexpr.ExprGroup{item})
		case []fexpr.ExprGroup:
			uses = groupsUseTime(item)
		}
		if uses {
			return true
		}
	}
	return false
}

func tokenUsesTime(t fexpr.Token) bool {
	switch t.Type {
	case fexpr.TokenText, fexpr.TokenNumber:
		return false
	case fexpr.TokenIdentifier:
		return strings.HasPrefix(t.Literal, "@") && !strings.HasPrefix(t.Literal, "@request.") && !strings.HasPrefix(t.Literal, "@collection.")
	case fexpr.TokenFunction:
		args, _ := t.Meta.([]fexpr.Token)
		for _, arg := range args {
			if tokenUsesTime(arg) {
				return true
			}
		}
		// SQLite takes the time of now without a second value, and for the text 'now'.
		return t.Literal != "geoDistance" && (t.Literal != "strftime" || len(args) < 2 || args[1].Type == fexpr.TokenText)
	}
	return true
}
