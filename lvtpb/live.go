package lvtpb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/search"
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
	// Live holds the rows of each live collection, by collection name.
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

// pageController serves a page and keeps its collection live.
type pageController struct {
	s          *server
	collection string
}

func (c *pageController) Mount(st State, ctx *livetemplate.Context) (State, error) {
	userID := ctx.UserID()
	auth := c.s.authRecord(userID)
	st.Auth = c.s.authRow(auth)
	st.Live = nil
	if err := joinUserTopic(ctx); err != nil {
		return st, err
	}
	if c.collection == "" {
		return st, nil
	}
	col, err := c.s.app.FindCachedCollectionByNameOrId(c.collection)
	if err != nil {
		return st, nil // a page written before its collection exists
	}
	rows, err := c.s.firstRead(col, auth)
	if err != nil {
		// The error can name the rule; the visitor gets a plain message.
		c.s.app.Logger().Error("lvtpb: read live rows", "collection", col.Name, "error", err)
		return st, errors.New("This page cannot load its rows. The server log says why.")
	}
	st.Live = map[string][]Row{col.Name: rows}
	st.Collection = col.Name
	st.Fields = fieldNames(col)
	livetemplate.Stream(ctx, "live:"+col.Name, c.s.subscribe(col, auth),
		func(st State, ev Event) (State, error) {
			if ev.Resync {
				// Read the user again, for a role changed since Mount. The
				// broker client keeps the Mount-time record until reconnect.
				rows, err := c.s.firstRead(col, c.s.authRecord(userID))
				if err != nil {
					return st, err
				}
				st.Live = map[string][]Row{col.Name: rows}
				return st, nil
			}
			if st.Live == nil {
				st.Live = map[string][]Row{}
			}
			st.Live[col.Name] = applyEvent(st.Live[col.Name], ev)
			return st, nil
		})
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

// firstRead lists the rows of col that its list rule lets auth see, the way
// PocketBase's list API does. A nil list rule allows only superusers.
func (s *server) firstRead(col *core.Collection, auth *core.Record) ([]Row, error) {
	if err := checkLiveRule(col); err != nil {
		return nil, err
	}
	info := requestInfo(auth)
	q := s.app.RecordQuery(col)
	if !info.HasSuperuserAuth() {
		if col.ListRule == nil {
			return []Row{}, nil
		}
		if *col.ListRule != "" {
			resolver := core.NewRecordFieldResolver(s.app, col, info, true)
			expr, err := search.FilterData(*col.ListRule).BuildExpr(resolver)
			if err != nil {
				return nil, err
			}
			q.AndWhere(expr)
			if err := resolver.UpdateQuery(q); err != nil {
				return nil, err
			}
		}
	}
	if !col.IsView() {
		// Insertion order, which is also where applyEvent appends a new row.
		q.OrderBy("[[" + col.Name + ".rowid]] ASC")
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
// the page and unregisters it when the page closes. The broker checks the
// list rule of col for auth on each record it sends.
func (s *server) subscribe(col *core.Collection, auth *core.Record) func(context.Context) (<-chan Event, error) {
	return func(ctx context.Context) (<-chan Event, error) {
		client := subscriptions.NewDefaultClient()
		client.Set(liveClientKey, true)
		if auth != nil {
			client.Set(apis.RealtimeClientAuthKey, auth)
		}
		client.Subscribe(col.Name + "/*")
		broker := s.app.SubscriptionsBroker()
		broker.Register(client)

		out := make(chan Event, eventBuffer)
		go func() {
			defer close(out)
			defer broker.Unregister(client.Id())
			for {
				select {
				case <-ctx.Done():
					return
				case msg, ok := <-client.Channel():
					if !ok {
						return
					}
					var ev Event
					if err := json.Unmarshal(msg.Data, &ev); err != nil || ev.Record == nil {
						continue
					}
					send(out, ev)
				}
			}
		}()
		return out, nil
	}
}

// liveClientKey marks the broker clients of live pages, so dropLostRows
// does not touch PocketBase's own realtime clients.
const liveClientKey = "lvtpb.live"

// send never blocks. When out is full, it empties out and queues one
// Resync event in place of the events it dropped. It assumes one producer
// per channel (the subscribe goroutine): a second one could refill out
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
// page has not seen is appended; the first read has no sort, so new rows go
// last there too.
func applyEvent(rows []Row, ev Event) []Row {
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
		} else {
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
