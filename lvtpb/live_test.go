package lvtpb

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestFirstRead_RefusesRequestRules: a list rule that reads the request
// fails closed on a live page, which has no request to give it.
func TestFirstRead_RefusesRequestRules(t *testing.T) {
	for rule, refused := range map[string]bool{
		"tenant = @request.headers.x_tenant": true,
		"tenant = @request.query.tenant":     true,
		"tenant = @request.body.tenant":      true,
		"owner = @request.auth.id":           false,
	} {
		a := newAuditApp(t, rule)
		s, err := newServer(a, Config{}.withDefaults())
		if err != nil {
			t.Fatal(err)
		}
		col, err := a.FindCollectionByNameOrId("audit_tasks")
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.read(source{name: col.Name, col: col}, a.alice)
		if got := err != nil && strings.Contains(err.Error(), "live pages cannot see"); got != refused {
			t.Errorf("rule %q: refused=%v, want %v (err %v)", rule, got, refused, err)
		}
	}
}

// TestLive_UpdateThatHidesRowRemovesIt: when an update makes a row fail the
// list rule for a page, the page gets a delete for it. PocketBase's broker
// sends that page nothing, so without dropLostRows the row would stay.
func TestLive_UpdateThatHidesRowRemovesIt(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	task := a.addTask(t, a.alice, "alice-1", "")
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	s.bindHooks()
	a.bindBroker(t)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ch, err := s.subscribe(source{name: a.tasks.Name, col: a.tasks}, a.alice, []string{task.Id})(ctx)
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan string, 16)
	go func() {
		for ev := range ch {
			events <- ev.Action + " " + fmt.Sprint(ev.Record["id"])
		}
	}()

	task.Set("owner", a.bob.Id)
	if err := a.Save(task); err != nil {
		t.Fatal(err)
	}
	want := "delete " + task.Id
	if got := received(events, time.Second); len(got) != 1 || got[0] != want {
		t.Errorf("events for alice = %v, want [%s]", got, want)
	}

	// An update that alice can still see arrives as an update, not a delete.
	mine := a.addTask(t, a.alice, "alice-2", "")
	received(events, 200*time.Millisecond)
	mine.Set("title", "alice-2b")
	if err := a.Save(mine); err != nil {
		t.Fatal(err)
	}
	if got := received(events, time.Second); len(got) != 1 || got[0] != "update "+mine.Id {
		t.Errorf("events for alice = %v, want [update %s]", got, mine.Id)
	}
}

func TestApplyEvent(t *testing.T) {
	ids := func(rows []Row) string {
		var out []string
		for _, r := range rows {
			out = append(out, fmt.Sprint(r["id"], "=", r["v"]))
		}
		return strings.Join(out, ",")
	}
	rows := []Row{{"id": "a", "v": 1}, {"id": "b", "v": 1}}
	for _, step := range []struct {
		ev   Event
		want string
	}{
		{Event{Action: "update", Record: Row{"id": "a", "v": 2}}, "a=2,b=1"},
		{Event{Action: "create", Record: Row{"id": "c", "v": 1}}, "a=2,b=1,c=1"},
		{Event{Action: "delete", Record: Row{"id": "b"}}, "a=2,c=1"},
		{Event{Action: "delete", Record: Row{"id": "zz"}}, "a=2,c=1"},
		{Event{Action: "update", Record: Row{"id": "d", "v": 1}}, "a=2,c=1,d=1"},
	} {
		rows = applyEvent(rows, step.ev, 0)
		if got := ids(rows); got != step.want {
			t.Fatalf("after %s %v: %s, want %s", step.ev.Action, step.ev.Record, got, step.want)
		}
	}
}

// TestSend_OverflowQueuesOneResync: a full buffer never blocks the broker;
// its events are dropped for one Resync, which re-reads the rows.
func TestSend_OverflowQueuesOneResync(t *testing.T) {
	out := make(chan Event, 2)
	for i := 0; i < 5; i++ {
		send(out, Event{Action: "update", Record: Row{"id": fmt.Sprint(i)}})
	}
	close(out)
	var got []Event
	for ev := range out {
		got = append(got, ev)
	}
	resyncs := 0
	for _, ev := range got {
		if ev.Resync {
			resyncs++
		}
	}
	if resyncs != 1 {
		t.Errorf("events after overflow = %+v, want exactly one Resync", got)
	}
}

// TestResetProvesEmail: a reset link proves the email it was sent to, and
// only while the account still has that email.
func TestResetProvesEmail(t *testing.T) {
	a := newAuditApp(t, "")
	token, err := a.alice.NewPasswordResetToken()
	if err != nil {
		t.Fatal(err)
	}
	if !resetProvesEmail(a.alice, token) {
		t.Error("a fresh reset token does not prove the email")
	}
	a.alice.SetEmail("alice-new@audit.test")
	if resetProvesEmail(a.alice, token) {
		t.Error("a reset token for the old email proves the new one")
	}
	if resetProvesEmail(a.alice, "not-a-jwt") {
		t.Error("a malformed token proves the email")
	}
}
