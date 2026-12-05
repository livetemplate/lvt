package lvtpb

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/search"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/subscriptions"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/gorilla/websocket"
	"github.com/livetemplate/livetemplate"
)

// auditApp is a test app with two users and a tasks collection whose rules
// scope every read to the owner.
type auditApp struct {
	*tests.TestApp
	tasks      *core.Collection
	alice, bob *core.Record
}

func newAuditApp(t *testing.T, listRule string) *auditApp {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	newUser := func(email string) *core.Record {
		r := core.NewRecord(users)
		r.SetEmail(email)
		r.SetPassword("1234567890")
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	a := &auditApp{TestApp: app, alice: newUser("alice@audit.test"), bob: newUser("bob@audit.test")}

	tasks := core.NewBaseCollection("audit_tasks")
	tasks.ListRule = types.Pointer(listRule)
	tasks.Fields.Add(
		&core.TextField{Name: "title"},
		&core.TextField{Name: "tenant"},
		&core.RelationField{Name: "owner", CollectionId: users.Id, MaxSelect: 1},
	)
	if err := app.Save(tasks); err != nil {
		t.Fatal(err)
	}
	a.tasks = tasks
	return a
}

func (a *auditApp) addTask(t *testing.T, owner *core.Record, title, tenant string) *core.Record {
	t.Helper()
	r := core.NewRecord(a.tasks)
	r.Set("title", title)
	r.Set("tenant", tenant)
	r.Set("owner", owner.Id)
	if err := a.Save(r); err != nil {
		t.Fatal(err)
	}
	return r
}

// listAs runs the collection's list rule the way apis/record_crud.go does,
// with a RequestInfo that carries headers. lvtpb's read has no headers
// to pass yet (a page's Context has no request), so A2 keeps this copy.
func (a *auditApp) listAs(t *testing.T, info *core.RequestInfo) []string {
	t.Helper()
	resolver := core.NewRecordFieldResolver(a, a.tasks, info, true)
	expr, err := search.FilterData(*a.tasks.ListRule).BuildExpr(resolver)
	if err != nil {
		t.Fatal(err)
	}
	q := a.RecordQuery(a.tasks).AndWhere(expr)
	if err := resolver.UpdateQuery(q); err != nil {
		t.Fatal(err)
	}
	var recs []*core.Record
	if err := q.All(&recs); err != nil {
		t.Fatal(err)
	}
	titles := make([]string, len(recs))
	for i, r := range recs {
		titles[i] = r.GetString("title")
	}
	return titles
}

// subscribe registers a broker client the way apis/realtime.go does, with
// headers in the topic options, which lvtpb's subscribe does not pass yet.
func (a *auditApp) subscribe(t *testing.T, auth *core.Record, headers map[string]string) <-chan string {
	t.Helper()
	client := subscriptions.NewDefaultClient()
	if auth != nil {
		client.Set(apis.RealtimeClientAuthKey, auth)
	}
	topic := a.tasks.Name + "/*"
	if headers != nil {
		raw, _ := json.Marshal(map[string]any{"headers": headers})
		topic += "?options=" + url.QueryEscape(string(raw))
	}
	client.Subscribe(topic)
	a.SubscriptionsBroker().Register(client)
	t.Cleanup(func() { a.SubscriptionsBroker().Unregister(client.Id()) })

	got := make(chan string, 16)
	go func() {
		for msg := range client.Channel() {
			var ev struct {
				Record map[string]any `json:"record"`
			}
			_ = json.Unmarshal(msg.Data, &ev)
			got <- fmt.Sprint(ev.Record["title"])
		}
	}()
	return got
}

func received(ch <-chan string, wait time.Duration) []string {
	var out []string
	deadline := time.After(wait)
	for {
		select {
		case s := <-ch:
			out = append(out, s)
		case <-deadline:
			return out
		}
	}
}

// bindBroker registers the realtime record hooks. PocketBase binds them in
// apis.NewRouter, which `serve` always calls.
func (a *auditApp) bindBroker(t *testing.T) {
	t.Helper()
	if _, err := apis.NewRouter(a); err != nil {
		t.Fatal(err)
	}
}

// A1: a RequestInfo built outside a request resolves @request.auth.* both for
// the first read and in the broker. It runs lvtpb's own read and
// subscribe.
func TestAudit_A1_AuthOutsideRequest(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	a.addTask(t, a.alice, "alice-1", "")
	a.addTask(t, a.bob, "bob-1", "")
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}

	titles := func(auth *core.Record) []string {
		rows, err := s.read(source{name: a.tasks.Name, col: a.tasks}, auth)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, fmt.Sprint(r["title"]))
		}
		return out
	}
	if got := titles(a.alice); len(got) != 1 || got[0] != "alice-1" {
		t.Errorf("first read as alice = %v, want [alice-1]", got)
	}
	if got := titles(nil); len(got) != 0 {
		t.Errorf("first read signed out = %v, want none", got)
	}

	a.bindBroker(t)
	events := func(auth *core.Record) <-chan string {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		ch, err := s.subscribe(source{name: a.tasks.Name, col: a.tasks}, auth, nil)(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan string, 16)
		go func() {
			for ev := range ch {
				got <- fmt.Sprint(ev.Record["title"])
			}
		}()
		return got
	}
	aliceCh, anonCh := events(a.alice), events(nil)
	a.addTask(t, a.bob, "bob-2", "")
	a.addTask(t, a.alice, "alice-2", "")

	if got := received(aliceCh, time.Second); len(got) != 1 || got[0] != "alice-2" {
		t.Errorf("broker events for alice = %v, want [alice-2]", got)
	}
	if got := received(anonCh, 200*time.Millisecond); len(got) != 0 {
		t.Errorf("broker events signed out = %v, want none", got)
	}
}

// A2: @request.headers.* resolves from the subscription options in the broker
// and from RequestInfo.Headers in the first read, so lvtpb can pass the
// WebSocket upgrade request's headers. Headers are snake_cased, as in
// PocketBase's own request info.
func TestAudit_A2_HeaderRules(t *testing.T) {
	a := newAuditApp(t, "tenant = @request.headers.x_tenant")
	a.addTask(t, a.alice, "t1-1", "t1")
	a.addTask(t, a.alice, "t2-1", "t2")

	if got := a.listAs(t, &core.RequestInfo{Method: "GET", Headers: map[string]string{"x_tenant": "t1"}}); len(got) != 1 || got[0] != "t1-1" {
		t.Errorf("first read with header = %v, want [t1-1]", got)
	}
	if got := a.listAs(t, &core.RequestInfo{Method: "GET"}); len(got) != 0 {
		t.Errorf("first read without header = %v, want none", got)
	}

	a.bindBroker(t)
	withHeader := a.subscribe(t, nil, map[string]string{"X-Tenant": "t1"})
	noHeader := a.subscribe(t, nil, nil)
	a.addTask(t, a.bob, "t1-2", "t1")
	a.addTask(t, a.bob, "t2-2", "t2")

	if got := received(withHeader, time.Second); len(got) != 1 || got[0] != "t1-2" {
		t.Errorf("broker events with header = %v, want [t1-2]", got)
	}
	if got := received(noHeader, 200*time.Millisecond); len(got) != 0 {
		t.Errorf("broker events without header = %v, want none", got)
	}
}

type idleState struct{ Count int }
type idleController struct{}

func (idleController) Increment(s idleState, _ *livetemplate.Context) (idleState, error) {
	s.Count++
	return s, nil
}

// A3: a WebSocket served through PocketBase's http.Server (ReadTimeout and
// WriteTimeout of 5 minutes) still works after 6 idle minutes. It takes 6
// minutes, so it runs only with LVTPB_AUDIT_LONG=1.
func TestAudit_A3_WebSocketOutlivesServerTimeouts(t *testing.T) {
	if os.Getenv("LVTPB_AUDIT_LONG") == "" {
		t.Skip("set LVTPB_AUDIT_LONG=1 to hold a WebSocket idle for 6 minutes")
	}
	idle := 6 * time.Minute
	if d, err := time.ParseDuration(os.Getenv("LVTPB_AUDIT_IDLE")); err == nil {
		idle = d
	}

	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	tmpl, err := livetemplate.New("idle", livetemplate.WithParseFS(fstest.MapFS{
		"idle.tmpl": {Data: []byte(`<div>{{.Count}}</div>`)},
	}, "idle.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	h := tmpl.Handle(idleController{}, livetemplate.AsState(&idleState{}))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		se.Router.Any("/live", apis.WrapStdHandler(h))
		return se.Next()
	})
	go func() {
		err := apis.Serve(app, apis.ServeConfig{HttpAddr: addr, ShowStartBanner: false})
		if err != nil && err != http.ErrServerClosed {
			t.Errorf("serve: %v", err)
		}
	}()

	var ws *websocket.Conn
	for i := 0; i < 50; i++ {
		if ws, _, err = websocket.DefaultDialer.Dial("ws://"+addr+"/live", nil); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer ws.Close()
	if _, _, err := ws.ReadMessage(); err != nil {
		t.Fatalf("initial render: %v", err)
	}

	t.Logf("holding the WebSocket idle for %s", idle)
	time.Sleep(idle)

	if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"action":"Increment"}`)); err != nil {
		t.Fatalf("write after idle: %v", err)
	}
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, msg, err := ws.ReadMessage()
	if err != nil {
		t.Fatalf("read after idle: %v", err)
	}
	t.Logf("reply after idle: %s", msg)
}
