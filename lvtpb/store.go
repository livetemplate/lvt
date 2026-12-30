package lvtpb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Table reads and writes the records of one collection as T, with the user of
// the page and the rules of the collection. lvt gen store writes T and the
// table from the collection:
//
//	tasks, err := store.Tasks.Find(ctx, store.Tasks.Done.Is(false), store.Tasks.Created.Down())
//	_, err = store.Tasks.Update(ctx, id, store.Tasks.Done.To(true))
//
// ctx is the one of Mount, of an action, or of the work of Async.
type Table[T any] struct{ Collection string }

// Field is a field of a collection. V is its type in Go.
type Field[V any] string

// Is finds the records that have the value v in the field.
func (f Field[V]) Is(v V) condition { return condition{string(f), v} }

// To gives the field the value v in an update.
func (f Field[V]) To(v V) setting { return setting{string(f), v} }

// Up sorts by the field, with the smallest value first.
func (f Field[V]) Up() order { return order(f) }

// Down sorts by the field, with the largest value first.
func (f Field[V]) Down() order { return order("-" + f) }

// With is a relation whose record Find also reads.
type With string

// Filter is a filter of PocketBase for Find, such as "title ~ {:text}". Pass
// each value that a user wrote through params, and never in the text.
func Filter(text string, params ...dbx.Params) filter { return filter{text, params} }

// Limit is the most records that Find gives. An n below 1 counts as 1.
func Limit(n int) limit { return limit(n) }

type (
	// finder is what Find takes: Is, Up, Down, Filter, Limit or a With.
	finder interface{ find(*findQuery) }

	findQuery struct {
		source
		limit  int
		values dbx.Params
	}
	condition struct {
		field string
		value any
	}
	setting condition
	order   string
	filter  struct {
		text   string
		params []dbx.Params
	}
	limit int
)

// where adds a condition. Its name for a value is one that no other
// condition has, and that no text of a Filter can hold.
func (q *findQuery) where(text string, params ...dbx.Params) {
	var names []string
	for _, p := range params {
		for name, value := range p {
			unique := fmt.Sprint("value ", len(q.values))
			q.values[unique] = value
			names = append(names, "{:"+name+"}", "{:"+unique+"}")
		}
	}
	text = strings.NewReplacer(names...).Replace(text)
	if q.filter != "" {
		text = q.filter + " && " + text
	}
	q.filter = text
}

func (c condition) find(q *findQuery) { q.where(c.field+" = {:v}", dbx.Params{"v": c.value}) }

func (f filter) find(q *findQuery) {
	if f.text != "" {
		q.where("("+f.text+")", f.params...)
	}
}

func (o order) find(q *findQuery) { q.sort = strings.TrimPrefix(q.sort+","+string(o), ",") }
func (n limit) find(q *findQuery) { q.limit = max(int(n), 1) }
func (w With) find(q *findQuery)  { q.expand = append(q.expand, string(w)) }

var errNoPage = errors.New("lvtpb: the store needs the ctx of a page of lvtpb: the one of Mount, of an action or of Async")

// Find returns the records that the user may see and that match all of how,
// in the order of their creation if how has no other. Without a Limit, it
// returns all of them.
//
// In Mount, and in the work that Mount starts with Async, Mount runs again
// when these records change. In an action, Find reads the database once.
func (t Table[T]) Find(ctx context.Context, how ...finder) ([]T, error) {
	v := visitOf(ctx)
	if v == nil {
		return nil, errNoPage
	}
	s := v.p.lvtpbPage().s
	col, err := s.app.FindCachedCollectionByNameOrId(t.Collection)
	if err != nil {
		return nil, s.readError(t.Collection, err)
	}
	q := findQuery{source: source{name: col.Name, col: col}, limit: allRows, values: dbx.Params{}}
	for _, h := range how {
		h.find(&q)
	}
	q.params = []dbx.Params{q.values}
	recs := v.records(ctx)
	if recs.err != nil {
		return nil, recs.err
	}
	if recs.tx == nil && inTransaction() {
		return nil, errInTransaction
	}
	q.tx = recs.tx
	found, err := t.read(ctx, v, q, recs.auth)
	if err != nil {
		return nil, s.readError(col.Name, err)
	}
	return found, nil
}

// read reads the records of q. A list keeps them as T for its other pages.
func (t Table[T]) read(ctx context.Context, v *visit, q findQuery, auth *core.Record) ([]T, error) {
	if q.tx == nil && v.follows(ctx) {
		l, rows, _, err := v.find(ctx, q.source, auth, q.limit)
		if err != nil {
			return nil, err
		}
		return typedRows[T](l, rows)
	}
	recs, err := v.p.lvtpbPage().s.records(q.source, auth, q.limit)
	if err != nil {
		return nil, err
	}
	out := make([]T, len(recs))
	for i, rec := range recs {
		raw, err := json.Marshal(rec)
		if err == nil {
			err = json.Unmarshal(raw, &out[i])
		}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// typed holds the rows of a list as T, by id. So a change of one row does not
// decode the others again for each page.
type typed[T any] struct {
	mu   sync.Mutex
	rows map[string]typedRow[T]
}

type typedRow[T any] struct {
	of    Row // the row of the list that it comes from
	raw   []byte
	value T
	whole bool // a copy of value shares nothing with it
}

// typedRows returns the rows of l as T. The records belong to the caller.
func typedRows[T any](l *liveList, rows []Row) ([]T, error) {
	kept, _ := l.typed.LoadOrStore(reflect.TypeFor[T](), &typed[T]{rows: map[string]typedRow[T]{}})
	t := kept.(*typed[T])
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]T, len(rows))
	for i, row := range rows {
		id := rowID(row)
		have, ok := t.rows[id]
		if !ok || reflect.ValueOf(have.of).Pointer() != reflect.ValueOf(row).Pointer() {
			raw, err := json.Marshal(row)
			if err != nil {
				return nil, err
			}
			have = typedRow[T]{of: row, raw: raw}
			if err := json.Unmarshal(raw, &have.value); err != nil {
				return nil, err
			}
			have.whole = !hasReference(reflect.ValueOf(&have.value).Elem())
			t.rows[id] = have
		}
		if out[i] = have.value; !have.whole {
			var own T
			if err := json.Unmarshal(have.raw, &own); err != nil {
				return nil, err
			}
			out[i] = own
		}
	}
	if len(t.rows) > 2*len(rows) {
		shown := map[string]typedRow[T]{}
		for _, row := range rows {
			shown[rowID(row)] = t.rows[rowID(row)]
		}
		t.rows = shown
	}
	return out, nil
}

// hasReference reports whether v leads to data that a copy of v shares.
func hasReference(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if hasReference(v.Field(i)) {
				return true
			}
		}
	case reflect.Array:
		return v.Len() > 0
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return !v.IsNil()
	}
	return false
}

// Create adds a record through the create rule, and returns it as it is then.
// It leaves out each empty field, so the collection gives its own value.
//
// If the create rule says that a relation is the signed-in user, as in
// owner = @request.auth.id, and the record has none there, it gets this user.
// Create changes no other field.
func (t Table[T]) Create(ctx context.Context, record T) (T, error) {
	v := visitOf(ctx)
	if v == nil {
		return record, errNoPage
	}
	var data map[string]any
	if err := convert(record, &data); err != nil {
		return record, err
	}
	delete(data, "expand")
	for name, value := range data {
		if isEmpty(value) {
			delete(data, name)
		}
	}
	recs := v.records(ctx)
	if col, err := recs.s.app.FindCachedCollectionByNameOrId(t.Collection); err == nil {
		for _, name := range ownerFields(col, recs.auth) {
			if _, set := data[name]; !set {
				data[name] = recs.auth.Id
			}
		}
	}
	return t.saved(recs, record)(recs.Create(t.Collection, data))
}

// ownerFields returns the relations that hold auth in each record that the
// create rule of col lets auth add.
func ownerFields(col *core.Collection, auth *core.Record) []string {
	if auth == nil || col.CreateRule == nil {
		return nil
	}
	var names []string
	for _, term := range equalTerms(col, strings.ReplaceAll(*col.CreateRule, "@request.body.", ""), auth.Id) {
		rel, ok := col.Fields.GetByName(term.field).(*core.RelationField)
		if ok && rel.CollectionId == auth.Collection().Id && term.value == auth.Id {
			names = append(names, term.field)
		}
	}
	return names
}

// Update changes the fields that set names, through the update rule, and
// returns the record as it is then. The other fields stay as they are.
func (t Table[T]) Update(ctx context.Context, id string, set ...setting) (T, error) {
	var none T
	v := visitOf(ctx)
	if v == nil {
		return none, errNoPage
	}
	data := map[string]any{}
	for _, one := range set {
		data[one.field] = one.value
	}
	recs := v.records(ctx)
	return t.saved(recs, none)(recs.Update(t.Collection, id, data))
}

// Delete removes a record through the delete rule.
func (t Table[T]) Delete(ctx context.Context, id string) error {
	v := visitOf(ctx)
	if v == nil {
		return errNoPage
	}
	recs := v.records(ctx)
	return recs.s.visitorError(recs.Delete(t.Collection, id))
}

// saved gives the record in the answer to a write. An answer that nobody can
// read is no error, because the record is saved: then it is as record.
func (t Table[T]) saved(recs Records, record T) func(Row, error) (T, error) {
	return func(row Row, err error) (T, error) {
		if err != nil {
			return record, recs.s.visitorError(err)
		}
		var now T
		if row == nil || convert(row, &now) != nil {
			return record, nil
		}
		return now, nil
	}
}

// convert copies from into to, through JSON.
func convert(from, to any) error {
	raw, err := json.Marshal(from)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // a large whole number stays exact in a map
	return dec.Decode(to)
}

func isEmpty(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case bool:
		return !v
	case json.Number:
		n, err := v.Float64()
		return err == nil && n == 0 && !math.Signbit(n)
	case []any:
		return len(v) == 0
	}
	return false
}

func (v *visit) records(ctx context.Context) Records {
	auth, err := v.user(ctx)
	recs := Records{s: v.p.lvtpbPage().s, auth: auth, from: v.r, ctx: ctx, err: err}
	tx, _ := ctx.Value(txKey{}).(core.App)
	return recs.InTransaction(tx)
}
