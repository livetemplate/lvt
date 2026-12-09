package lvtpb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/subscriptions"
	"github.com/livetemplate/livetemplate"
)

// Row is one record as a page sees it: the fields that PocketBase's API
// would return to this user, keyed by field name ("id", "title", ...).
type Row = map[string]any

// State is the data of every lvtpb page.
type State struct {
	// Auth is the signed-in user, or nil.
	Auth Row
	// Live holds the rows of each live list, by collection or query name.
	Live map[string][]Row
	// CodeSignIn is true on the account pages when the auth collection lets
	// users sign in with a code sent by email.
	CodeSignIn bool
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
type Page struct {
	s          *server
	collection string               // the collection named like the page, or ""
	queries    map[string]*QueryDef // the other live lists the page's template uses
}

func (p *Page) lvtpbPage() *Page { return p }

// sources lists the live lists of the page: its collection, then its named
// queries. A collection or query that does not exist yet is skipped.
func (p *Page) sources() []source {
	var out []source
	if p.collection != "" {
		if col, err := p.s.app.FindCachedCollectionByNameOrId(p.collection); err == nil {
			out = append(out, source{name: col.Name, col: col})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.queries)) {
		q := p.queries[name]
		if col, err := p.s.app.FindCachedCollectionByNameOrId(q.collection); err == nil {
			out = append(out, source{name: name, col: col, filter: q.filter, sort: q.sort})
		}
	}
	return out
}

func (p *Page) Mount(st State, ctx *livetemplate.Context) (State, error) {
	auth := p.s.authRecord(ctx.UserID())
	st.Auth = p.s.authRow(auth)
	st.Live = map[string][]Row{}
	if err := joinUserTopic(ctx); err != nil {
		return st, err
	}
	for _, src := range p.sources() {
		rows, err := p.s.read(src, auth)
		if err == nil && len(rows) == p.s.cfg.MaxRows {
			p.s.app.Logger().Warn("lvtpb: a live list is full; newer rows do not show", "list", src.name, "maxRows", p.s.cfg.MaxRows)
		}
		if err != nil {
			// The error can name the rule; the visitor gets a plain message.
			p.s.app.Logger().Error("lvtpb: read live rows", "list", src.name, "error", err)
			return st, errors.New("This page cannot load its rows. The server log says why.")
		}
		st.Live[src.name] = rows
		if src.name == p.collection {
			st.Collection = src.col.Name
			st.Fields = fieldNames(src.col)
		}
		c := newLiveClient(src, auth, rowIDs(rows))
		livetemplate.Stream(ctx, "live:"+src.name, p.s.subscribe(c),
			func(st State, _ wakeup) (State, error) {
				if st.Live == nil {
					st.Live = map[string][]Row{}
				}
				st.Live[src.name] = p.s.recheck(c, st.Live[src.name])
				return st, nil
			})
	}
	return st, nil
}

// checkLiveRule refuses a list rule that reads the request's headers,
// query or body. A live page has no request (livetemplate#587), so such a
// rule would see empty values and could show rows the REST API hides.
func checkLiveRule(col *core.Collection) error {
	if col.ListRule == nil {
		return nil
	}
	for _, field := range []string{"@request.headers", "@request.query", "@request.body"} {
		if strings.Contains(*col.ListRule, field) {
			return fmt.Errorf("lvtpb: the list rule of %q uses %s, which live pages cannot see", col.Name, field)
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
	return s.find(src, auth, s.cfg.MaxRows)
}

// find is read with a row limit (0 means no limit), and only the given
// ids when there are any.
func (s *server) find(src source, auth *core.Record, limit int, ids ...string) ([]Row, error) {
	src, err := s.current(src)
	if err != nil {
		return nil, err
	}
	if err := checkLiveRule(src.col); err != nil {
		return nil, err
	}
	info := requestInfo(auth)
	q := s.app.RecordQuery(src.col)
	allowed, err := s.applyRule(q, src.col, info, src.col.ListRule)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return []Row{}, nil
	}
	if err := s.applyFilter(q, src.col, info, src.filter, src.sort, src.params...); err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		q.AndWhere(dbx.In(src.col.Name+".id", list.ToInterfaceSlice(ids)...))
	}
	if src.sort == "" && !src.col.IsView() {
		// Insertion order, which is also where applyRecheck appends a new row.
		q.OrderBy("[[" + src.col.Name + ".rowid]] ASC")
	}
	if limit > 0 {
		q.Limit(int64(limit))
	}
	var recs []*core.Record
	if err := q.All(&recs); err != nil {
		return nil, err
	}
	rows := make([]Row, 0, len(recs))
	for _, rec := range recs {
		row, err := s.exportRow(rec, info)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// exportRow gives rec the same treatment that the broker gives a record
// before it sends it: the enrich hooks, hidden fields shown only to
// superusers, and the email of an auth record shown to its owner and to
// users that its collection's manage rule allows.
func (s *server) exportRow(rec *core.Record, info *core.RequestInfo) (Row, error) {
	rec = rec.Fresh()
	if info.HasSuperuserAuth() {
		rec.Unhide(rec.Collection().Fields.FieldNames()...)
	}
	if col := rec.Collection(); col.IsAuth() {
		isOwner := info.Auth != nil && info.Auth.Id == rec.Id && info.Auth.Collection().Id == col.Id
		if isOwner {
			rec.IgnoreEmailVisibility(true)
		} else if ok, _ := s.app.CanAccessRecord(rec, info, col.ManageRule); ok {
			rec.IgnoreEmailVisibility(true)
		}
	}
	ev := &core.RecordEnrichEvent{App: s.app, RequestInfo: info}
	ev.Record = rec
	if err := s.app.OnRecordEnrich().Trigger(ev, func(e *core.RecordEnrichEvent) error { return e.Next() }); err != nil {
		return nil, err
	}
	return toRow(rec)
}

// authRow is the signed-in user as .Auth: their own record, email included.
func (s *server) authRow(auth *core.Record) Row {
	if auth == nil {
		return nil
	}
	row, err := s.exportRow(auth, requestInfo(auth))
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

// subscribe returns a Stream source that registers c with PocketBase's
// broker and unregisters it when the page closes.
func (s *server) subscribe(c *liveClient) func(context.Context) (<-chan wakeup, error) {
	return func(ctx context.Context) (<-chan wakeup, error) {
		// The broker client is made here, not in Mount: Mount also runs for
		// plain HTTP requests, which never stream.
		c.DefaultClient = subscriptions.NewDefaultClient()
		if c.auth != nil {
			c.Set(apis.RealtimeClientAuthKey, c.auth)
		}
		c.Subscribe(c.src.topic())
		broker := s.app.SubscriptionsBroker()
		broker.Register(c)
		s.liveCols.add(c.src.col.Id, 1)
		// Changes between Mount's read and now reached no page: read the
		// whole list once more, now that changes do reach this one.
		c.resyncAll()
		go func() {
			<-ctx.Done()
			broker.Unregister(c.Id())
			s.liveCols.add(c.src.col.Id, -1)
		}()
		return c.kick, nil
	}
}

// recheck reads the rows that c has waiting, as they are now: under the
// current list rule and filter, for the user the broker holds now. A row
// that comes back replaces or joins rows; a row that does not, or was
// deleted, is removed. A sorted list reads all its rows again, so they
// stay in order.
//
// A read that fails hides the rows it was for: the page must not keep
// showing rows it could not check. The error goes to the server log.
func (s *server) recheck(c *liveClient, rows []Row) []Row {
	ids, gone, full := c.take()
	if full {
		fresh, err := s.read(c.src, c.user())
		if err != nil {
			s.app.Logger().Error("lvtpb: read live rows", "list", c.src.name, "error", err)
			fresh = []Row{}
		}
		c.setHeld(rowIDs(fresh))
		return fresh
	}
	if len(ids)+len(gone) == 0 {
		return rows
	}
	var found []Row
	if len(ids) > 0 {
		var err error
		if found, err = s.find(c.src, c.user(), 0, ids...); err != nil {
			s.app.Logger().Error("lvtpb: recheck live rows", "list", c.src.name, "error", err)
			found = nil
		}
	}
	rows = applyRecheck(rows, slices.Concat(ids, gone), found, s.cfg.MaxRows)
	c.setHeld(rowIDs(rows))
	return rows
}

// applyRecheck applies a recheck of ids to rows: found holds the ids that
// the user can still see. A row the page does not show yet is appended
// while the page holds fewer than max rows (0 means no limit); a fresh read
// keeps the oldest rows, so it would not show that row either.
func applyRecheck(rows []Row, ids []string, found []Row, max int) []Row {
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
		case ok && (max == 0 || len(rows) < max):
			rows = append(rows, row)
		case !ok && at >= 0:
			rows = append(rows[:at:at], rows[at+1:]...)
		}
	}
	return rows
}

// liveClient is the broker client of one live list on one page. It does
// not trust the broker's messages: PocketBase sends each one from its own
// goroutine, so they can arrive late or out of order. Each message only
// queues its record id for a recheck. The broker sends nothing to a page
// that lost a row, so the update and delete hooks queue the ids of rows the
// page holds; Send skips those to avoid a second read.
type liveClient struct {
	*subscriptions.DefaultClient // made by subscribe
	src                          source
	auth                         *core.Record // the user at Mount; the broker keeps it current

	kick    chan wakeup // holds at most one wake-up; the ids wait in pending
	mu      sync.Mutex
	pending map[string]bool // id -> deleted, so a deleted row needs no read
	all     bool            // read the whole list, not just pending
	held    map[string]bool // ids of the rows the page shows, or is reading
	reading bool            // a read of the whole list is running
}

func newLiveClient(src source, auth *core.Record, held []string) *liveClient {
	c := &liveClient{src: src, auth: auth, kick: make(chan wakeup, 1), pending: map[string]bool{}}
	c.setHeld(held)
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

// signal queues a recheck of id; deleted says the record is gone for good.
func (c *liveClient) signal(id string, deleted bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queue(id, deleted)
}

// queue adds id to pending and wakes the page. The caller holds mu.
func (c *liveClient) queue(id string, deleted bool) {
	c.pending[id] = c.pending[id] || deleted
	c.wake()
}

// resyncAll queues a read of the whole list.
func (c *liveClient) resyncAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.all = true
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

// take returns the ids waiting for a read, the ids deleted for good, and
// whether to read the whole list (always, for a sorted list), and clears
// them. What the page is about to read counts as held from here on, so a
// change during the read queues another recheck and the read cannot keep a
// row that the change hid.
func (c *liveClient) take() (ids, gone []string, full bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	full = c.all || (c.src.sort != "" && len(c.pending) > 0)
	for id, deleted := range c.pending {
		if deleted {
			gone = append(gone, id)
		} else {
			ids = append(ids, id)
			c.held[id] = true
		}
	}
	clear(c.pending)
	c.all = false
	c.reading = full
	return ids, gone, full
}

func (c *liveClient) holds(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reading || c.held[id]
}

func (c *liveClient) setHeld(ids []string) {
	held := make(map[string]bool, len(ids))
	for _, id := range ids {
		held[id] = true
	}
	c.mu.Lock()
	c.held = held
	c.reading = false
	c.mu.Unlock()
}

// user is the client's user as the broker holds it now. PocketBase
// replaces it when the auth record changes, for example a new role.
func (c *liveClient) user() *core.Record {
	auth, _ := c.Get(apis.RealtimeClientAuthKey).(*core.Record)
	return auth
}

// liveCounts counts the live lists open on each collection, so the hooks
// can skip writes to collections that no page shows.
type liveCounts struct {
	mu sync.Mutex
	n  map[string]int
}

func (l *liveCounts) add(colID string, d int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n == nil {
		l.n = map[string]int{}
	}
	if l.n[colID] += d; l.n[colID] <= 0 {
		delete(l.n, colID)
	}
}

func (l *liveCounts) has(colID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n[colID] > 0
}

// rowIDs returns the ids of rows, so a long-lived client keeps only those.
func rowIDs(rows []Row) []string {
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		if id, ok := r["id"].(string); ok {
			ids = append(ids, id)
		}
	}
	return ids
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
