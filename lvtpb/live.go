package lvtpb

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/search"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/subscriptions"
	"github.com/livetemplate/livetemplate"
)

// Row is one record as a page sees it: the fields that PocketBase's API
// would return to this user, keyed by field name ("id", "title", ...).
type Row = map[string]any

// State is the data of every lvtpb page.
type State struct {
	// Auth is the signed-in user or guest, or nil.
	Auth Row
	// Guest says that Auth is a guest from Config.GuestCollection.
	Guest bool
	// Lang is the page's language, and Text its messages by key: .Text.<key>.
	// Text is shared by every page of that language: read it, never write it.
	Lang string
	Text map[string]string
	// Languages are Config.Languages when there is more than one, for the
	// language switch; Path is the page's own path, where it sends back to.
	Languages []string
	Path      string
	// Live holds the rows of each live list, by collection or query name.
	Live map[string][]Row
	// Params holds the values of the page's path parameters, by name: for
	// pages/{shop}/index.tmpl at /bakery, .Params.shop is "bakery".
	Params map[string]string
	// QueryParams holds the first value of each query parameter of the
	// page's address, by name: at /tasks?q=milk, .QueryParams.q is "milk".
	// It is read on the page load and again when the WebSocket connects,
	// so a search box can show its words. An action may change it.
	QueryParams map[string]string
	// More says, by list name, whether a list has rows left to show: the
	// show-more action shows the next page of a list with a PageSize.
	More map[string]bool
	// Shown is how many rows each list with a PageSize shows now. It is
	// kept across page loads, so "Show more" also works as a plain form
	// post with JavaScript off, and a reload keeps the rows shown. The
	// visitor's other tabs on the page follow it.
	Shown map[string]int `lvt:"persist,sync"`
	// CodeSignIn is true on the account pages when the auth collection lets
	// users sign in with a code sent by email.
	CodeSignIn bool
	// CodeFor is the email of the account on the code page that a sign-in
	// link opened. The page then needs only a button, not the code.
	CodeFor string
	// OAuth2 lists the sites that the sign-in page offers to sign in with.
	OAuth2 []OAuth2Provider
	// Collection and Fields describe the collection of the generic page.
	Collection string
	Fields     []string
}

// wakeup tells a page that some of its rows may have changed. The ids
// wait in the page's liveClient; the page reads them again as they are
// now, so the order in which signals arrive does not matter.
type wakeup struct{}

// Page is the controller of every lvtpb page. It keeps the page's lists
// live and gives its forms the create, update and delete actions. To add
// actions in Go, embed Page in a struct, add methods, and list the struct
// in Config.Controllers:
//
//	type TasksController struct{ lvtpb.Page }
//
//	func (c *TasksController) ClearDone(s lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
//	    ...
//	}
type Page = PageOf[State]

// pageBase is what every page has, whatever its state is.
type pageBase struct {
	self       pager // the controller that it is in
	s          *server
	name       string               // the page's name, which Remount takes
	collection string               // the collection named like the page, or ""
	queries    map[string]*QueryDef // the other live lists the page's template uses
	params     []string             // the path parameters of the page's route
}

func (p *pageBase) lvtpbPage() *pageBase { return p }

// hasRequired reports whether a query of the page is Required.
func (p *pageBase) hasRequired() bool {
	for _, q := range p.queries {
		if q.required {
			return true
		}
	}
	return false
}

// sources lists the live lists of the page: its collection, then its named
// queries. A collection or query that does not exist yet is skipped.
func (p *pageBase) sources() []source {
	var out []source
	if p.collection != "" {
		if col, err := p.s.app.FindCachedCollectionByNameOrId(p.collection); err == nil {
			out = append(out, source{name: col.Name, col: col})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.queries)) {
		q := p.queries[name]
		if col, err := p.s.app.FindCachedCollectionByNameOrId(q.collection); err == nil {
			out = append(out, source{name: name, col: col, filter: q.filter, sort: q.sort, expand: q.expand, pageSize: q.pageSize, required: q.required})
		}
	}
	return out
}

// load fills st for a Mount: the user, the language, the address and the
// live lists.
func (p *pageBase) load(st *State, ctx *livetemplate.Context) error {
	if err := p.s.holdSignIn(ctx); err != nil {
		return err
	}
	auth, err := p.user(ctx)
	if err != nil {
		return err
	}
	st.Auth = p.s.authRow(auth)
	st.Guest = auth != nil && p.s.cfg.GuestCollection != "" && auth.Collection().Name == p.s.cfg.GuestCollection
	p.s.setLanguage(st, ctx.ConnectRequest())
	st.Live = map[string][]Row{}
	st.Params = p.pathParams(ctx.ConnectRequest())
	st.QueryParams = mountQuery(ctx)
	if err := ctx.Subscribe(remountTopic(p.name)); err != nil {
		return err
	}
	if auth != nil && p.self.ownState() {
		livetemplate.Reads(ctx, p.s.userSet, "id", auth.Id)
	}
	for _, src := range p.sources() {
		src = bind(src, st.Params)
		if err := p.show(ctx, st, src, auth, p.s.window(src, *st)); err != nil {
			return err
		}
		if src.name == p.collection {
			st.Collection = src.col.Name
			st.Fields = fieldNames(src.col)
		}
	}
	*st = p.s.mount(*st, ctx.ConnectRequest())
	return nil
}

// user is the user of ctx.
func (p *pageBase) user(ctx *livetemplate.Context) (*core.Record, error) {
	if v := visitOf(ctx); v != nil {
		return v.user(ctx)
	}
	return p.s.pageUser(ctx)
}

// mount runs Config.Mount on st, when the app has one.
func (s *server) mount(st State, r *http.Request) State {
	if s.cfg.Mount == nil {
		return st
	}
	if st.Live == nil {
		st.Live = map[string][]Row{}
	}
	return s.cfg.Mount(st, r)
}

// show puts the first n rows of src into st and keeps them live: it starts
// the list's stream, or starts it again for a new n. The page reads its
// own rows, under the rules and as the user of this moment, and then
// shares the list with the user's other open pages that show it (liveList).
//
// A page with a state of its own has no stream: Mount reads the list, and
// runs again when it changes (visit.find).
func (p *pageBase) show(ctx *livetemplate.Context, st *State, src source, auth *core.Record, n int) error {
	capped := n >= p.s.cfg.MaxRows
	var rows []Row
	var more bool
	var err error
	if p.self.ownState() {
		_, rows, more, err = visitOf(ctx).find(ctx, src, auth, n)
		rows = copyRows(rows)
	} else {
		rows, more, err = p.s.readWindow(src, auth, n)
	}
	if err != nil {
		return p.s.readError(src.name, err)
	}
	if more && capped {
		p.s.app.Logger().Warn("lvtpb: a live list is full; newer rows do not show", "list", src.name, "maxRows", p.s.cfg.MaxRows)
	}
	showMore := more && !capped
	st.initMaps()
	st.Live[src.name] = rows
	st.More[src.name] = showMore
	if src.pageSize > 0 {
		st.Shown[src.name] = n
	}
	if p.self.ownState() {
		return nil
	}
	key, err := listKey(src, auth, n)
	if err != nil {
		return p.s.readError(src.name, err)
	}
	seat := newListSeat()
	start := func() (*liveClient, []Row) {
		c := newLiveClient(src, auth, rows)
		c.window, c.more, c.capped = n, more, capped
		return c, rows
	}
	livetemplate.Stream(ctx, "live:"+src.name, p.s.join(key, seat, rows, showMore, start), func(st State, _ wakeup) (State, error) {
		st.initMaps()
		st.Live[src.name], st.More[src.name] = seat.rows()
		return st, nil
	})
	return nil
}

// initMaps makes the maps of st that pages fill.
func (st *State) initMaps() {
	if st.Live == nil {
		st.Live = map[string][]Row{}
	}
	if st.More == nil {
		st.More = map[string]bool{}
	}
	if st.Shown == nil {
		st.Shown = map[string]int{}
	}
}

// ShowMore shows the next page of the list named by the form's "list"
// field, for a query with a PageSize.
func (p *PageOf[S]) ShowMore(st S, ctx *livetemplate.Context) (S, error) {
	return st, p.showMore(partOf(&st), ctx)
}

func (p *pageBase) showMore(st *State, ctx *livetemplate.Context) error {
	name := ctx.GetString("list")
	srcs := p.sources()
	i := slices.IndexFunc(srcs, func(s source) bool { return s.name == name })
	if i < 0 || srcs[i].pageSize == 0 {
		return fmt.Errorf("lvtpb: %q is not a list with a page size on this page", name)
	}
	src := bind(srcs[i], p.pathParams(ctx.ConnectRequest()))
	n := min(p.s.window(src, *st)+src.pageSize, p.s.cfg.MaxRows)
	auth, err := p.user(ctx)
	if err != nil {
		return err
	}
	if p.self.ownState() {
		// Mount reads the longer list, before the answer.
		st.initMaps()
		st.Shown[src.name] = n
		visitOf(ctx).loadAgain(ctx, src.name)
		return nil
	}
	return p.show(ctx, st, src, auth, n)
}

// checkLiveRule refuses a rule that reads the request's headers, query or
// body. A live page has no request (livetemplate#587), so such a rule would
// see empty values and could show records the REST API hides. kind names
// the rule in the error: "list" or "view".
func checkLiveRule(col *core.Collection, kind string, rule *string) error {
	if rule == nil {
		return nil
	}
	for _, field := range []string{"@request.headers", "@request.query", "@request.body"} {
		if strings.Contains(*rule, field) {
			return fmt.Errorf("lvtpb: the %s rule of %q uses %s, which live pages cannot see", kind, col.Name, field)
		}
	}
	return nil
}

// requestInfo is what the collection rules see for a page of auth. Pages
// use the realtime context for the first read too, so a rule on
// @request.context gives the same rows on load and on each update.
func requestInfo(auth *core.Record) *core.RequestInfo {
	return &core.RequestInfo{Context: core.RequestInfoContextRealtime, Method: "GET", Auth: auth}
}

// read lists the rows of src that auth may see, the way PocketBase's list
// API does: the list rule, then the query's own filter and sort. It reads
// at most Config.MaxRows rows.
func (s *server) read(src source, auth *core.Record) ([]Row, error) {
	rows, _, err := s.readWindow(src, auth, s.cfg.MaxRows)
	return rows, err
}

// readWindow is read with at most n rows, and reports whether more rows
// match: it reads one row more than it returns.
func (s *server) readWindow(src source, auth *core.Record, n int) ([]Row, bool, error) {
	rows, err := s.find(src, auth, n+1)
	if err != nil || len(rows) <= n {
		return rows, false, err
	}
	return rows[:n], true, nil
}

// window is how many rows src shows on a page in state st: the shown rows
// of a list with a PageSize, at least one page, and Config.MaxRows at most.
func (s *server) window(src source, st State) int {
	if src.pageSize == 0 {
		return s.cfg.MaxRows
	}
	return min(max(st.Shown[src.name], src.pageSize), s.cfg.MaxRows)
}

// query is the read of src for auth in its order, without a limit, or nil when
// only a superuser may list the collection.
func (s *server) query(src source, auth *core.Record) (*dbx.SelectQuery, error) {
	if err := checkLiveRule(src.col, "list", src.col.ListRule); err != nil {
		return nil, ruleError{err}
	}
	// checkQueries checked the paths at startup; this catches a view rule
	// changed in the dashboard since.
	if _, err := s.expandCollections(src.col, src.expand); err != nil {
		return nil, ruleError{err}
	}
	q := s.appOf(src).RecordQuery(src.col)
	allowed, err := s.narrow(q, src, requestInfo(auth), src.col.ListRule)
	if err != nil {
		return nil, ruleError{err}
	}
	if !allowed {
		return nil, nil
	}
	if src.sort == "" && !src.col.IsView() {
		// Insertion order, which is also where applyRecheck appends a new row.
		q.OrderBy("[[" + src.col.Name + ".rowid]] ASC")
	}
	return q, nil
}

// hasRows reports whether a read of src for auth gives the records of rows,
// in this order, and more if there are more. It reads only their ids.
func (s *server) hasRows(src source, auth *core.Record, rows []Row, more bool, limit int) (bool, error) {
	src, err := s.current(src)
	if err != nil {
		return false, ruleError{err}
	}
	q, err := s.query(src, auth)
	if err != nil || q == nil {
		return len(rows) == 0, err
	}
	var ids []string
	if err := q.Select("[[" + src.col.Name + ".id]]").Limit(int64(limit) + 1).Column(&ids); err != nil {
		return false, err
	}
	if (len(ids) > limit) != more {
		return false, nil
	}
	return slices.EqualFunc(ids[:min(len(ids), limit)], rows, func(id string, row Row) bool { return rowID(row) == id }), nil
}

// find is read with a row limit (0 means no limit), and only the given
// ids when there are any.
func (s *server) find(src source, auth *core.Record, limit int, ids ...string) ([]Row, error) {
	recs, err := s.records(src, auth, limit, ids...)
	if err != nil {
		return nil, err
	}
	return toRows(recs)
}

// records is find before the records are plain data.
func (s *server) records(src source, auth *core.Record, limit int, ids ...string) ([]*core.Record, error) {
	src, err := s.current(src)
	if err != nil {
		return nil, ruleError{err}
	}
	q, err := s.query(src, auth)
	if err != nil {
		return nil, err
	}
	if q == nil {
		return nil, nil
	}
	if len(ids) > 0 {
		q.AndWhere(dbx.In(src.col.Name+".id", list.ToInterfaceSlice(ids)...))
	}
	if limit > 0 {
		q.Limit(int64(limit))
	}
	var recs []*core.Record
	if err := q.All(&recs); err != nil {
		return nil, err
	}
	return recs, s.enrich(s.appOf(src), recs, auth, src.expand)
}

// enrich makes recs as PocketBase's API sends them to auth, through the
// API's own apis.EnrichRecords: the enrich hooks, hidden fields, the email
// of an auth record, and each expand path under the view rule of the
// related collection. A live page has no request, so the event is built
// here, with the realtime context that the first read also uses.
func (s *server) enrich(app core.App, recs []*core.Record, auth *core.Record, expand []string) error {
	e := &core.RequestEvent{App: app, Auth: auth}
	e.Request = &http.Request{Method: http.MethodGet, URL: &url.URL{}, Header: http.Header{}}
	e.Set(core.RequestEventKeyInfoContext, core.RequestInfoContextRealtime)
	return apis.EnrichRecords(e, recs, expand...)
}

// toRows is toRow for each record.
func toRows(recs []*core.Record) ([]Row, error) {
	rows := make([]Row, 0, len(recs))
	for _, rec := range recs {
		row, err := toRow(rec)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// authRow is the signed-in user as .Auth: their own record, email included.
func (s *server) authRow(auth *core.Record) Row {
	if auth == nil {
		return nil
	}
	own := auth.Fresh()
	err := s.enrich(s.app, []*core.Record{own}, auth, nil)
	var row Row
	if err == nil {
		row, err = toRow(own)
	}
	if err != nil {
		s.app.Logger().Error("lvtpb: export auth record", "error", err)
		return nil
	}
	return row
}

// toRow turns a record into plain JSON data, which is what page state must be.
func toRow(rec *core.Record) (Row, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	var row Row
	return row, json.Unmarshal(raw, &row)
}

// subscribe returns a Stream source that registers c for the changes to
// its rows and unregisters it when ctx ends. A routed list hears of them
// from lvtpb's hooks alone. Any other list is also a client of PocketBase's
// broker, which matches each new and changed record against the filter.
func (s *server) subscribe(c *liveClient) func(context.Context) (<-chan wakeup, error) {
	return func(ctx context.Context) (<-chan wakeup, error) {
		// The broker client is made here, not in Mount: Mount also runs for
		// plain HTTP requests, which never stream.
		c.DefaultClient = subscriptions.NewDefaultClient()
		if c.auth != nil {
			c.Set(apis.RealtimeClientAuthKey, c.auth)
			c.tokenKey = c.auth.TokenKey()
			c.secret = c.auth.Collection().AuthToken.Secret
		}
		// The hooks read routed without a lock, so it is set before the
		// client is registered and never changes. The broker sends its
		// messages from goroutines of its own, so a list that Mount reads is
		// routed too: a Mount after a write must find the change waiting.
		if topic := c.src.topic(); topic != "" && !c.mounted {
			c.Subscribe(topic)
		} else {
			c.routed = true
		}
		watch, err := s.watchOf(c.src, c.auth)
		if err != nil {
			return nil, err
		}
		if c.src.col.IsView() && len(watch.content.fields) == 0 {
			s.app.Logger().Warn("lvtpb: found no collection that a view reads; its page will not update", "view", c.src.col.Name)
		}
		// A routed list stays out of the broker: the broker would look at
		// it on every write to any collection and never send it a thing.
		broker := s.app.SubscriptionsBroker()
		if !c.routed {
			broker.Register(c)
		}
		s.live.register(c, watch)
		// Changes between Mount's read and now reached no page: read the
		// user and the whole list once more, now that changes do reach
		// this one.
		s.reloadUser(c)
		c.resyncAll(nil)
		context.AfterFunc(ctx, func() {
			if !c.routed {
				broker.Unregister(c.Id())
			}
			s.live.unregister(c)
		})
		return c.kick, nil
	}
}

// viewSources returns the collections that view's query reads. SQLite's
// EXPLAIN of a read of the view opens each table it reads, by root page;
// sqlite_master names the table of each root page, also for an index.
func (s *server) viewSources(view *core.Collection) ([]*core.Collection, error) {
	var ops []struct {
		Opcode string `db:"opcode"`
		P2     int    `db:"p2"`
	}
	if err := s.app.DB().NewQuery("EXPLAIN SELECT * FROM {{" + view.Name + "}}").All(&ops); err != nil {
		return nil, fmt.Errorf("lvtpb: find the tables of view %q: %w", view.Name, err)
	}
	var pages []any
	for _, op := range ops {
		if op.Opcode == "OpenRead" {
			pages = append(pages, op.P2)
		}
	}
	var tables []string
	if len(pages) > 0 {
		if err := s.app.DB().Select("tbl_name").Distinct(true).From("sqlite_master").
			Where(dbx.In("rootpage", pages...)).Column(&tables); err != nil {
			return nil, fmt.Errorf("lvtpb: find the tables of view %q: %w", view.Name, err)
		}
	}
	var out []*core.Collection
	for _, table := range tables {
		if col, err := s.app.FindCachedCollectionByNameOrId(table); err == nil {
			out = append(out, col)
		}
	}
	return out, nil
}

// recheck reads the rows that c has waiting, as they are now: under the
// current list rule and filter, for the user the broker holds now. A row
// that comes back replaces or joins rows; a row that does not, or was
// deleted, is removed. A sorted list reads all its rows again if one can
// have another place, so they stay in order.
//
// A read that fails hides the rows it was for: the page must not keep
// showing rows it could not check. The error goes to the server log. If the
// database did not answer, the list reads again, and one that Mount reads can
// keep its rows, see keeps.
func (s *server) recheck(c *liveClient, rows []Row) []Row {
	c.err = nil
	ids, gone, how := c.take()
	if how == readList {
		return s.readAgain(c, rows)
	}
	if len(ids)+len(gone) > 0 {
		var whole bool
		if rows, whole = s.recheckIDs(c, rows, ids, gone); whole {
			return rows
		}
	}
	if how != readIDs || c.err != nil {
		return rows
	}
	same, err := s.hasRows(c.src, c.user(), rows, c.rowsBeyond(), c.windowSize(s.cfg.MaxRows))
	if err == nil && same {
		return rows
	}
	return s.readAgain(c, rows)
}

// recheckIDs is recheck for the rows with ids and the deleted ones with
// gone. whole reports that it read the whole list.
func (s *server) recheckIDs(c *liveClient, rows []Row, ids, gone []string) (_ []Row, whole bool) {
	sorted, onlyNew := c.src.sort != "", len(c.unseen) == len(ids)+len(gone)
	isNew := func(row Row) bool { return c.unseen[rowID(row)] }
	// A record that a change brings into the list can be older than the rows
	// that the list has. The last row, read with it, shows its place.
	last := ""
	if !sorted && len(rows) > 0 && len(c.unseen) > 0 {
		last = rowID(rows[len(rows)-1])
	}
	var found []Row
	if len(ids) > 0 {
		var err error
		if found, err = s.find(c.src, c.user(), 0, withID(ids, last)...); err != nil {
			s.app.Logger().Error("lvtpb: recheck live rows", "list", c.src.name, "error", err)
			if s.keeps(c, err) {
				return rows, false
			}
			found, last = nil, ""
		}
	}
	switch joins := slices.ContainsFunc(found, isNew); {
	case !joins && onlyNew:
		c.release()
		return rows, false
	case sorted && (joins || !samePlaces(c.src.sort, rows, found)):
		return s.readAgain(c, rows), true
	case joins && last != "":
		end := slices.IndexFunc(found, func(row Row) bool { return rowID(row) == last })
		if end < 0 || slices.ContainsFunc(found[:end], isNew) {
			return s.readAgain(c, rows), true
		}
	}
	// New rows join in the order of the read.
	var checked []string
	for _, row := range found {
		checked = append(checked, rowID(row))
	}
	before := len(rows)
	rows, dropped := applyRecheck(rows, slices.Concat(checked, ids, gone), found, c.windowSize(s.cfg.MaxRows))
	if c.rowsBeyond() && len(rows) < before {
		// A row left a list that has rows beyond its window: the next one
		// moves in.
		return s.readAgain(c, rows), true
	}
	if dropped {
		c.setMore(true)
	}
	c.hold(rows)
	return rows, false
}

// samePlaces reports whether the rows that found has anew keep their places
// in rows: the values that they are sorted by are the same.
func samePlaces(sort string, rows, found []Row) bool {
	fields := search.ParseSortFromString(sort)
	for _, now := range found {
		at := slices.IndexFunc(rows, func(row Row) bool { return rowID(row) == rowID(now) })
		for _, by := range fields {
			// A value that the row does not have is a hidden field, or one of a
			// different collection.
			was, ok := rows[at][by.Name]
			if !ok || !reflect.DeepEqual(was, now[by.Name]) {
				return false
			}
		}
	}
	return true
}

func rowID(row Row) string {
	id, _ := row["id"].(string)
	return id
}

// withID returns ids with id too.
func withID(ids []string, id string) []string {
	if id == "" || slices.Contains(ids, id) {
		return ids
	}
	return append(slices.Clone(ids), id)
}

// readAgain reads c's whole window again. It marks the read first, so a
// change during it to a row that is moving in is queued (holds), and hold
// clears the mark. rows are the rows that c has.
func (s *server) readAgain(c *liveClient, rows []Row) []Row {
	c.mu.Lock()
	c.reading = true
	c.mu.Unlock()
	var err error
	if c.asksUser() {
		_, err = s.reloadUser(c)
	}
	if err == nil {
		err = s.rewatch(c)
	}
	var fresh []Row
	var more bool
	if err == nil {
		fresh, more, err = s.readWindow(c.src, c.user(), c.windowSize(s.cfg.MaxRows))
	}
	if err != nil {
		s.app.Logger().Error("lvtpb: read live rows", "list", c.src.name, "error", err)
		if s.keeps(c, err) {
			return rows
		}
		fresh, more = []Row{}, false
	}
	c.hold(fresh)
	c.setMore(more)
	if err == nil {
		c.under = c.watch.cols
		c.answered()
	}
	return fresh
}

// maxPause is the longest time between two reads of a list whose database
// does not answer.
const maxPause = 30 * time.Second

// keeps reports whether c keeps its rows after a read that failed with err,
// and notes the error. If the database did not answer, c reads everything
// again after a pause, or with the next change.
//
// Only a list that Mount reads keeps its rows, and only if its rules are the
// ones of the last read: its Mount gets the error, and the page keeps its
// data. Else the rows go.
func (s *server) keeps(c *liveClient, err error) bool {
	c.err = err
	if failureOf(err) != broken {
		return false
	}
	keep := c.list != nil && s.sameRules(c.under)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.all = true
	c.causedBy(nil)
	if c.again == nil { // a change in the pause makes it no longer
		c.pause = min(max(2*c.pause, time.Second), maxPause)
		c.again = time.AfterFunc(c.pause, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.again = nil
			c.wake()
		})
	}
	if keep {
		c.reading, c.inflight = false, nil
	} else {
		c.err = ruleError{err} // the page must not keep them either
	}
	return keep
}

// answered ends the tries after a read without an answer.
func (c *liveClient) answered() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pause = 0
	if c.again != nil {
		c.again.Stop()
		c.again = nil
	}
}

// sameRules reports whether the rules and the fields of cols are still the
// same. PocketBase makes a new object of each collection after a change of
// any, so only the text counts.
func (s *server) sameRules(cols []*core.Collection) bool {
	text := func(c *core.Collection) []any {
		return []any{c.ListRule, c.ViewRule, c.ManageRule, c.ViewQuery, c.Fields.String()}
	}
	for _, was := range cols {
		now, err := s.app.FindCachedCollectionByNameOrId(was.Id)
		if err != nil || now != was && !reflect.DeepEqual(text(now), text(was)) {
			return false
		}
	}
	return true
}

// applyRecheck applies a recheck of ids to rows: found holds the ids that
// the user can still see. A row the page does not show yet is appended
// while the page holds fewer than maxRows rows (0 means no limit); a fresh read
// keeps the oldest rows, so it would not show that row either. dropped
// reports such a row.
func applyRecheck(rows []Row, ids []string, found []Row, maxRows int) (_ []Row, dropped bool) {
	byID := make(map[string]Row, len(found))
	for _, r := range found {
		if id, ok := r["id"].(string); ok {
			byID[id] = r
		}
	}
	for _, id := range ids {
		at := slices.IndexFunc(rows, func(r Row) bool { return r["id"] == id })
		row, ok := byID[id]
		switch {
		case ok && at >= 0:
			rows[at] = row // in place: core runs one apply at a time per page
		case ok && (maxRows == 0 || len(rows) < maxRows):
			rows = append(rows, row)
		case ok:
			dropped = true
		case !ok && at >= 0:
			rows = append(rows[:at:at], rows[at+1:]...)
		}
	}
	return rows, dropped
}

// liveClient is the broker client of one live list on one page. It does
// not trust the broker's messages: PocketBase sends each one from its own
// goroutine, so they can arrive late or out of order. Each message only
// queues its record id for a recheck. The broker sends nothing to a page
// that lost a row, so the update and delete hooks queue the ids of rows the
// page holds; Send skips those to avoid a second read. The broker sends
// nothing about related records either, so the hooks also queue the rows
// that point at a related record that changed.
type liveClient struct {
	*subscriptions.DefaultClient // made by subscribe
	src                          source
	auth                         *core.Record // the user at Mount; user() is the user now
	routed                       bool         // the hooks, not the broker, tell of new and changed records; set by subscribe
	mounted                      bool         // Mount reads the list
	list                         *liveList    // for a list that Mount reads; set by openList
	watch                        watch        // what the hooks look for; the mu of server.live guards it

	// Only the goroutine that reads the list uses these.
	err   error              // of the last read
	under []*core.Collection // whose rules and fields the last whole read used

	kick     chan wakeup // holds at most one wake-up; the ids wait in pending
	mu       sync.Mutex
	pending  map[string]bool     // id -> deleted, so a deleted row needs no read
	all      bool                // read the whole list, not just pending
	compare  bool                // a rule can give other rows: look at the ids of all rows
	causes   []*write            // behind what waits; nil is a write of no page
	held     map[string]bool     // ids of the rows the page shows, or is reading
	related  map[string][]string // related record id -> ids of the rows that point at it
	inflight []string            // ids of the rows being read now
	unseen   map[string]bool     // ids that the last take gave, and that were not held
	reading  bool                // a read of the whole list is running
	window   int                 // the most rows the page shows; 0 means Config.MaxRows
	capped   bool                // the window is Config.MaxRows: show-more can show no more
	more     bool                // rows beyond the window match
	tokenKey string              // the token key of the user the list reads as, "" for no user
	secret   string              // the token secret of the user's collection when the user signed in; set by subscribe
	userSeq  uint64              // counts the changes that the hooks made to the user
	askUser  bool                // the database did not answer for the user
	pause    time.Duration       // before the next try, after a read without an answer
	again    *time.Timer         // the next try, while c waits for it
}

func newLiveClient(src source, auth *core.Record, rows []Row) *liveClient {
	c := &liveClient{src: src, auth: auth, kick: make(chan wakeup, 1), pending: map[string]bool{}}
	c.hold(rows)
	return c
}

// Send takes one message from the broker. It never blocks.
func (c *liveClient) Send(m subscriptions.Message) {
	var msg struct {
		Action string `json:"action"`
		Record struct {
			Id string `json:"id"`
		} `json:"record"`
	}
	if err := json.Unmarshal(m.Data, &msg); err != nil || msg.Record.Id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.held[msg.Record.Id] {
		c.queue(msg.Record.Id, msg.Action == "delete")
	}
}

// mayShow reports whether rec can be a row of a routed list. It is false
// only when rec differs from a value the list's filter requires.
func (c *liveClient) mayShow(rec *core.Record) bool {
	for _, term := range c.watch.must {
		if rec.GetString(term.field) != term.value {
			return false
		}
	}
	return true
}

// signal queues a recheck of id; deleted says the record is gone for good.
// by is the write of a page behind it, or nil.
func (c *liveClient) signal(id string, deleted bool, by *write) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.causedBy(by)
	c.queue(id, deleted)
}

// causedBy notes the write behind the change that the caller queues. The
// caller holds mu.
func (c *liveClient) causedBy(by *write) {
	if c.list == nil {
		return
	}
	if !slices.Contains(c.causes, by) {
		c.causes = append(c.causes, by)
	}
	by.touch(c)
}

// takeCauses returns the writes behind what waits, and whether anything
// waits. The caller reads it next.
func (c *liveClient) takeCauses() (why []*write, waits bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.all && !c.compare && len(c.pending) == 0 {
		return nil, false
	}
	why, c.causes = c.causes, nil
	return why, true
}

// queue adds id to pending and wakes the page. The caller holds mu.
func (c *liveClient) queue(id string, deleted bool) {
	c.pending[id] = c.pending[id] || deleted
	c.wake()
}

// signalRelated queues a recheck of the rows that point at the related
// record id. A deleted related record is a recheck too: the row stays and
// loses its expand. The rows being read now may point at id with values
// the map does not have yet, so they are read again; during a read of the
// whole list, the whole list is.
func (c *liveClient) signalRelated(id string, by *write) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reading {
		c.causedBy(by)
		c.all = true
		c.wake()
		return
	}
	for _, row := range slices.Concat(c.related[id], c.inflight) {
		c.causedBy(by)
		c.queue(row, false)
	}
}

// resyncAll queues a read of the whole list.
func (c *liveClient) resyncAll(by *write) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.causedBy(by)
	c.all = true
	c.wake()
}

// compareRows queues a look at the ids of all rows, which is enough for a
// change that can only bring rows into the list or take them out.
func (c *liveClient) compareRows(by *write) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.causedBy(by)
	c.compare = true
	c.wake()
}

// wake sends a wake-up unless one is already waiting; the page takes every
// pending id when it wakes. The caller holds mu.
func (c *liveClient) wake() {
	select {
	case c.kick <- wakeup{}:
	default:
	}
}

// maxRecheck is how many rows a list rechecks by id. With more, it reads
// itself again, because SQLite limits the values of one query.
const maxRecheck = 1000

// smallList is how many rows a sorted list reads again without a look at the
// changed ones first, because this costs about the same.
const smallList = 50

// howToRead says what a recheck reads beside the waiting rows.
type howToRead int

const (
	readRows howToRead = iota // nothing
	readIDs                   // the ids of the whole list
	readList                  // the whole list
)

// take returns the ids waiting for a read, the ids deleted for good, and
// what else to read, and clears them. A small sorted list is read as a
// whole. But a routed one also hears of records that it does not show, so
// recheck looks at those first. What the page is about to read counts as
// held from here on, so a change during the read queues another recheck and
// the read cannot keep a row that the change hid.
func (c *liveClient) take() (ids, gone []string, how howToRead) {
	c.mu.Lock()
	defer c.mu.Unlock()
	small := c.src.sort != "" && len(c.held) <= smallList
	c.unseen = map[string]bool{}
	for id, deleted := range c.pending {
		if !c.held[id] {
			c.unseen[id] = true
		}
		if deleted {
			gone = append(gone, id)
		} else {
			ids = append(ids, id)
			c.held[id] = true
		}
	}
	waits := len(c.pending) > 0
	switch {
	case c.all || len(c.pending) > maxRecheck || (waits || c.compare) && c.watch.timed ||
		small && (len(c.unseen) < len(c.pending) || waits && !c.routed):
		how = readList
	case c.compare:
		how = readIDs
	}
	clear(c.pending)
	c.all, c.compare = false, false
	c.reading = how == readList
	c.inflight = ids
	return ids, gone, how
}

// windowSize is c's window, or maxRows when c has none.
func (c *liveClient) windowSize(maxRows int) int {
	if c.window > 0 {
		return c.window
	}
	return maxRows
}

// hasMore reports whether show-more has rows to show: rows match beyond
// the window, and the window can still grow.
func (c *liveClient) hasMore() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.more && !c.capped
}

// rowsBeyond reports whether rows match beyond the window.
func (c *liveClient) rowsBeyond() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.more
}

func (c *liveClient) setMore(v bool) {
	c.mu.Lock()
	c.more = v
	c.mu.Unlock()
}

func (c *liveClient) holds(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reading || c.held[id]
}

// release ends a read of ids that the list does not show.
func (c *liveClient) release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.unseen {
		delete(c.held, id)
	}
	c.inflight = nil
}

// hold records the rows the page shows after a read, and the related
// records they point at.
func (c *liveClient) hold(rows []Row) {
	held := make(map[string]bool, len(rows))
	related := map[string][]string{}
	for _, r := range rows {
		id, ok := r["id"].(string)
		if !ok {
			continue
		}
		held[id] = true
		for _, rel := range relatedIDs(r, c.src.expand) {
			related[rel] = append(related[rel], id)
		}
	}
	c.mu.Lock()
	c.held = held
	c.related = related
	c.inflight = nil
	c.reading = false
	c.mu.Unlock()
}

// relatedIDs returns the ids that the expand paths of row point at. They
// come from the relation fields, not from what was expanded, so a related
// record that the user may not see yet is watched too.
func relatedIDs(row Row, paths []string) []string {
	var ids []string
	for _, path := range paths {
		level := []Row{row}
		for name := range strings.SplitSeq(path, ".") {
			var next []Row
			for _, r := range level {
				ids = append(ids, list.ToUniqueStringSlice(r[name])...)
				expanded, _ := r["expand"].(map[string]any)
				switch v := expanded[name].(type) {
				case map[string]any:
					next = append(next, v)
				case []any:
					for _, rec := range v {
						if rec, ok := rec.(map[string]any); ok {
							next = append(next, rec)
						}
					}
				}
			}
			level = next
		}
	}
	return ids
}

// asksUser reports whether c must read its user before its rows.
func (c *liveClient) asksUser() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.askUser
}

// user is the client's user now. refreshUser replaces the user's record
// when it changes, for example a new role.
func (c *liveClient) user() *core.Record {
	auth, _ := c.Get(apis.RealtimeClientAuthKey).(*core.Record)
	return auth
}

func fieldNames(col *core.Collection) []string {
	var names []string
	for _, f := range col.Fields {
		if f.GetHidden() || f.GetName() == "id" {
			continue
		}
		names = append(names, f.GetName())
	}
	return names
}
