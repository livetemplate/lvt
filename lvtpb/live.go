package lvtpb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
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
	// Collection and Fields describe the collection of the generic page.
	Collection string
	Fields     []string
}

// Event is one change from PocketBase's realtime broker. Resync means
// events were dropped, so the page reads the rows again.
type Event struct {
	Action string `json:"action"`
	Record Row    `json:"record"`
	Resync bool   `json:"-"`
}

// eventBuffer is how many events a page holds before it drops them and
// reads its rows again. The broker waits for each page to take an event, so
// a page must never block it.
const eventBuffer = 64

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
	queries    map[string]*QueryDef // the named queries the page's template uses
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
	for name, q := range p.queries {
		if col, err := p.s.app.FindCachedCollectionByNameOrId(q.collection); err == nil {
			out = append(out, source{name: name, col: col, filter: q.filter, sort: q.sort})
		}
	}
	return out
}

func (p *Page) Mount(st State, ctx *livetemplate.Context) (State, error) {
	userID := ctx.UserID()
	auth := p.s.authRecord(userID)
	st.Auth = p.s.authRow(auth)
	st.Live = map[string][]Row{}
	if err := joinUserTopic(ctx); err != nil {
		return st, err
	}
	for _, src := range p.sources() {
		rows, err := p.s.read(src, auth)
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
		livetemplate.Stream(ctx, "live:"+src.name, p.s.subscribe(src, auth, rowIDs(rows)),
			func(st State, ev Event) (State, error) {
				if st.Live == nil {
					st.Live = map[string][]Row{}
				}
				if ev.Resync || (src.sort != "" && ev.Action != "delete") {
					who := auth
					if ev.Resync {
						// Read the user again, for a role changed since Mount. The
						// broker client keeps the Mount-time record until reconnect.
						who = p.s.authRecord(userID)
					}
					rows, err := p.s.read(src, who)
					if err != nil {
						return st, err
					}
					st.Live[src.name] = rows
					return st, nil
				}
				st.Live[src.name] = applyEvent(st.Live[src.name], ev, p.s.cfg.MaxRows)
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

// find is read with a row limit; 0 means no limit.
func (s *server) find(src source, auth *core.Record, limit int) ([]Row, error) {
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
	if err := s.applyFilter(q, src.col, info, src.filter, src.sort); err != nil {
		return nil, err
	}
	if src.sort == "" && !src.col.IsView() {
		// Insertion order, which is also where applyEvent appends a new row.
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

// subscribe returns a Stream source that registers one broker client for
// the list and unregisters it when the page closes. The broker checks the
// list rule and the filter of src for auth on each record it sends. held
// is the ids of the rows the page already shows.
func (s *server) subscribe(src source, auth *core.Record, held []string) func(context.Context) (<-chan Event, error) {
	return func(ctx context.Context) (<-chan Event, error) {
		c := newLiveClient(src, auth, held)
		c.Subscribe(src.topic())
		broker := s.app.SubscriptionsBroker()
		broker.Register(c)
		go func() {
			<-ctx.Done()
			broker.Unregister(c.Id())
			c.close()
		}()
		return c.out, nil
	}
}

// liveClient is the broker client of one live list on one page. PocketBase's
// broker calls Send in line for each record it lets the client see, so Send
// decodes the event and records which rows the page holds before the
// broadcast returns. dropLostRows relies on that.
type liveClient struct {
	*subscriptions.DefaultClient
	src  source
	auth *core.Record

	mu     sync.Mutex
	out    chan Event
	closed bool
	held   map[string]bool // ids of rows the page shows, or may show
	sent   map[string]int  // updates sent per id since dropLostRows last looked
}

func newLiveClient(src source, auth *core.Record, held []string) *liveClient {
	c := &liveClient{
		DefaultClient: subscriptions.NewDefaultClient(),
		src:           src,
		auth:          auth,
		out:           make(chan Event, eventBuffer),
		held:          map[string]bool{},
		sent:          map[string]int{},
	}
	if auth != nil {
		c.Set(apis.RealtimeClientAuthKey, auth)
	}
	for _, id := range held {
		c.held[id] = true
	}
	return c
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

// Send takes one message from the broker, or a delete from dropLostRows.
// It never blocks: see send.
func (c *liveClient) Send(m subscriptions.Message) {
	var ev Event
	if err := json.Unmarshal(m.Data, &ev); err != nil || ev.Record == nil {
		return
	}
	id, _ := ev.Record["id"].(string)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	switch ev.Action {
	case "delete":
		delete(c.held, id)
		delete(c.sent, id)
	case "update":
		c.sent[id]++
		c.held[id] = true
	default:
		c.held[id] = true
	}
	send(c.out, ev)
}

// mayHaveLost reports whether the page holds row id but got no update for
// it since the last call. The broker sends an update only to pages that
// still see the row, so only those pages need a rule check.
func (c *liveClient) mayHaveLost(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.sent[id]; n > 0 {
		if n == 1 {
			delete(c.sent, id)
		} else {
			c.sent[id] = n - 1
		}
		return false
	}
	return c.held[id]
}

func (c *liveClient) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		close(c.out)
	}
}

// send never blocks. When out is full, it empties out and queues one
// Resync event in place of the events it dropped. Callers hold the
// client's lock, so out has one producer: a second one could refill out
// between the drain and the Resync and block the last send.
func send(out chan Event, ev Event) {
	select {
	case out <- ev:
		return
	default:
	}
	for {
		select {
		case <-out:
		default:
			out <- Event{Resync: true}
			return
		}
	}
}

// applyEvent applies one broker event to rows. A create or an update the
// page has not seen is appended while the page holds fewer than max rows
// (0 means no limit). A fresh read keeps the oldest rows, so it would not
// show that row either.
func applyEvent(rows []Row, ev Event, max int) []Row {
	id, _ := ev.Record["id"].(string)
	at := -1
	for i, r := range rows {
		if r["id"] == id {
			at = i
			break
		}
	}
	switch ev.Action {
	case "delete":
		if at >= 0 {
			rows = append(rows[:at:at], rows[at+1:]...)
		}
	case "create", "update":
		if at >= 0 {
			rows[at] = ev.Record
		} else if max == 0 || len(rows) < max {
			rows = append(rows, ev.Record)
		}
	}
	return rows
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
