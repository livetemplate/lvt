package lvtpb

import (
	"context"
	"errors"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
)

// guestApp is an audit app with a guests collection and a tickets
// collection that each guest sees only their own rows of.
func guestApp(t *testing.T) (*auditApp, *server, *core.Collection) {
	t.Helper()
	a := newAuditApp(t, "")
	guests := core.NewAuthCollection("guests")
	guests.Fields.GetByName(core.FieldNameEmail).(*core.EmailField).Required = false
	if err := a.Save(guests); err != nil {
		t.Fatal(err)
	}
	tickets := core.NewBaseCollection("tickets")
	tickets.ListRule = types.Pointer("guest = @request.auth.id")
	tickets.Fields.Add(
		&core.TextField{Name: "number"},
		&core.RelationField{Name: "guest", CollectionId: guests.Id, MaxSelect: 1},
	)
	if err := a.Save(tickets); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(a, Config{GuestCollection: "guests"}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	return a, s, guests
}

func newGuest(t *testing.T, a *auditApp, guests *core.Collection) *core.Record {
	t.Helper()
	g := core.NewRecord(guests)
	g.SetRandomPassword()
	if err := a.Save(g); err != nil {
		t.Fatal(err)
	}
	return g
}

// TestGuest_TokenSignsIn: a guest's token signs in when GuestCollection is
// set, and is refused when it is not.
func TestGuest_TokenSignsIn(t *testing.T) {
	a, s, guests := guestApp(t)
	g := newGuest(t, a, guests)
	token, err := g.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.lookupToken(context.Background(), token)
	if err != nil || id != "guests:"+g.Id {
		t.Fatalf("lookupToken = %q, %v; want %q", id, err, "guests:"+g.Id)
	}
	if rec, err := s.authRecord(id); err != nil || rec == nil || rec.Collection().Name != "guests" {
		t.Fatalf("authRecord(%q) = %v, want the guest", id, rec)
	}
	if rec, err := s.pageAccount(livetemplate.NewContext(context.Background(), "", nil).WithUserID(id)); rec != nil || err != nil {
		t.Fatalf("pageAccount(%q) = %v, %v, want nil: account pages are not for guests", id, rec, err)
	}

	off, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := off.lookupToken(context.Background(), token); err == nil {
		t.Fatal("a guest token signed in with no GuestCollection")
	}
}

// TestGuest_RulesSeeOwnRows: rules scope rows to the guest, as they do for
// a user, and @request.auth.collectionName tells a guest from a user.
func TestGuest_RulesSeeOwnRows(t *testing.T) {
	a, s, guests := guestApp(t)
	g1, g2 := newGuest(t, a, guests), newGuest(t, a, guests)
	tickets, err := a.FindCollectionByNameOrId("tickets")
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range []*core.Record{g1, g1, g2} {
		r := core.NewRecord(tickets)
		r.Set("guest", g.Id)
		if err := a.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	src := source{name: "tickets", col: tickets}
	for _, c := range []struct {
		auth *core.Record
		want int
	}{{g1, 2}, {g2, 1}, {a.alice, 0}, {nil, 0}} {
		rows, err := s.find(src, c.auth, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != c.want {
			t.Errorf("%v sees %d tickets, want %d", c.auth, len(rows), c.want)
		}
	}

	staffOnly := core.NewBaseCollection("desk")
	staffOnly.ListRule = types.Pointer("@request.auth.collectionName = 'users'")
	staffOnly.Fields.Add(&core.TextField{Name: "note"})
	if err := a.Save(staffOnly); err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(staffOnly)
	r.Set("note", "for staff")
	if err := a.Save(r); err != nil {
		t.Fatal(err)
	}
	for auth, want := range map[*core.Record]int{g1: 0, a.alice: 1} {
		rows, err := s.find(source{name: "desk", col: staffOnly}, auth, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != want {
			t.Errorf("%s sees %d staff rows, want %d", auth.Collection().Name, len(rows), want)
		}
	}
}

// TestGuest_CheckRefusesBadCollections: the app stops at start when the
// guest collection cannot hold guests.
func TestGuest_CheckRefusesBadCollections(t *testing.T) {
	a, _, _ := guestApp(t)
	strict := core.NewAuthCollection("strict_guests") // email required, the default
	if err := a.Save(strict); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"":              "",
		"guests":        "",
		"users":         "is the AuthCollection",
		"nope":          "no such collection",
		"audit_tasks":   "must be an auth collection",
		"strict_guests": "make the email field optional",
	} {
		s, err := newServer(a, Config{GuestCollection: name}.withDefaults())
		if err != nil {
			t.Fatal(err)
		}
		err = s.checkGuests()
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: %v, want no error", name, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: %v, want an error with %q", name, err, want)
		}
	}
}

// TestGuest_IDNamesItsCollection: a guest's user ID names its collection,
// so it resolves with one lookup in the right table; the bare record ID is
// not a user. PocketBase also refuses an auth record ID that another auth
// collection already has, which this test relies on and checks.
func TestGuest_IDNamesItsCollection(t *testing.T) {
	a, s, guests := guestApp(t)
	g := newGuest(t, a, guests)
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	twin := core.NewRecord(users)
	twin.Id = g.Id
	twin.SetEmail("twin@audit.test")
	twin.Set("username", "twin")
	twin.SetPassword("1234567890")
	if err := a.Save(twin); err == nil {
		t.Fatal("PocketBase saved a user with a guest's record ID")
	}
	if got, _ := s.authRecord("guests:" + g.Id); got == nil || got.Id != g.Id {
		t.Errorf("authRecord(guests:%s) = %v, want the guest", g.Id, got)
	}
	if got, err := s.authRecord(g.Id); got != nil || err != nil {
		t.Errorf("the bare record ID of a guest resolves to %v, want nil", got)
	}
}

// TestGuest_SignInErrors: SignInGuest needs a guest collection, and an HTTP
// post to set the cookie.
func TestGuest_SignInErrors(t *testing.T) {
	a, s, _ := guestApp(t)
	ws := livetemplate.NewContext(context.Background(), "take-number", nil) // no request: a WebSocket action
	recs, err := (&Page{s: s}).SignInGuest(ws)
	if !errors.Is(err, ErrGuestNeedsHTTP) {
		t.Errorf("over the WebSocket: %v, want ErrGuestNeedsHTTP", err)
	}
	if me := recs.Me(); me != nil {
		t.Errorf("Me of the Records returned with an error = %v, want nil", me)
	}
	off, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&Page{s: off}).SignInGuest(ws); err == nil || !strings.Contains(err.Error(), "GuestCollection") {
		t.Errorf("with no GuestCollection: %v, want an error naming it", err)
	}
}
