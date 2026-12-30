package lvtpb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/gorilla/websocket"
	"github.com/livetemplate/livetemplate"
)

// mixState is the state of a page that shows the notes in each way that
// lvtpb has. Shows is #<when the reads began>#<list>=<rows>;...#end, and a
// row is id:title:done:name of the owner.
type mixState struct {
	State
	Began int64
	Shows string
}

// BeforeMount notes the time before lvtpb reads .Live.
func (s *mixState) BeforeMount(ctx *livetemplate.Context) error {
	s.Began = time.Now().UnixNano()
	return s.State.BeforeMount(ctx)
}

type mixPage struct{ PageOf[mixState] }

func (c *mixPage) Mount(s mixState, ctx *livetemplate.Context) (mixState, error) {
	var live []string
	for _, row := range s.Live["notes"] {
		live = append(live, fmt.Sprintf("%v:%v:%v:", row["id"], row["title"], row["done"]))
	}
	texts, err := mixLists(ctx)
	s.Shows = fmt.Sprintf("#%d#live=%s;%s#end", s.Began, strings.Join(live, ","), texts)
	return s, err
}

type mixAsyncPage struct{ PageOf[mixState] }

func (c *mixAsyncPage) Mount(s mixState, ctx *livetemplate.Context) (mixState, error) {
	livetemplate.Async(ctx, func(ctx context.Context) (string, error) {
		began := time.Now().UnixNano()
		texts, err := mixLists(ctx)
		return fmt.Sprintf("#%d#%s#end", began, texts), err
	}, func(s mixState, shows string, err error) (mixState, error) {
		if err == nil {
			s.Shows = shows
		}
		return s, err
	})
	return s, nil
}

// mixQueries are the lists of the pages, for PocketBase's own list API.
var mixQueries = map[string]url.Values{
	"live":  {"sort": {"@rowid"}},
	"plain": {"sort": {"@rowid"}},
	"all":   {"sort": {"@rowid"}, "expand": {"owner"}},
	"top":   {"sort": {"done,-title"}, "perPage": {"3"}},
	"by":    {"sort": {"title,id"}},
	"some":  {"sort": {"@rowid"}, "filter": {"done = false && title ~ '5'"}},
	"rel":   {"sort": {"-owner.username,id"}, "expand": {"owner"}},
	"lim":   {"sort": {"@rowid"}, "perPage": {"4"}},
	"team":  {"sort": {"@rowid"}, "filter": {"team.name ~ '1'"}},
	"own":   {"sort": {"title"}, "filter": {"owner.verified = true || team.name = 't0'"}},
	"recs":  {"sort": {"@rowid"}, "filter": {"done = true"}},
	"view":  {"sort": {"id"}},
}

// notesView is a view of the notes with rules of its own.
var notesView = Table[note]{"notes_view"}

func mixLists(ctx context.Context) (string, error) {
	all, err1 := notes.Find(ctx, notes.WithOwner)
	top, err2 := notes.Find(ctx, notes.Done.Up(), notes.Title.Down(), Limit(3))
	by, err4 := notes.Find(ctx, notes.Title.Up(), notes.ID.Up())
	some, err3 := notes.Find(ctx, notes.Done.Is(false), Filter("title ~ {:t}", dbx.Params{"t": "5"}))
	rel, err5 := notes.Find(ctx, Field[string]("owner.username").Down(), notes.ID.Up(), notes.WithOwner)
	lim, err6 := notes.Find(ctx, Limit(4))
	team, err7 := notes.Find(ctx, Filter("team.name ~ {:t}", dbx.Params{"t": "1"}))
	own, err8 := notes.Find(ctx, Filter("owner.verified = true || team.name = {:t}", dbx.Params{"t": "t0"}), notes.Title.Up())
	view, err9 := notesView.Find(ctx, notes.ID.Up())
	raw, err10 := visitOf(ctx).records(ctx).Find("notes", "done = true")
	var recs []string
	for _, row := range raw {
		recs = append(recs, fmt.Sprintf("%v:%v:%v:", row["id"], row["title"], row["done"]))
	}
	texts := func(found []note) string {
		var out []string
		for _, n := range found {
			name := ""
			if n.Expand.Owner != nil {
				name = n.Expand.Owner.Username
			}
			out = append(out, fmt.Sprintf("%s:%s:%v:%s", n.ID, n.Title, n.Done, name))
		}
		return strings.Join(out, ",")
	}
	lists := []string{"all=" + texts(all), "top=" + texts(top), "some=" + texts(some), "by=" + texts(by), "rel=" + texts(rel),
		"lim=" + texts(lim), "team=" + texts(team), "own=" + texts(own), "view=" + texts(view), "recs=" + strings.Join(recs, ",")}
	return strings.Join(lists, ";"), errors.Join(err1, err2, err3, err4, err5, err6, err7, err8, err9, err10)
}

func (c *mixPage) Do(s mixState, ctx *livetemplate.Context) (mixState, error) {
	return s, mixWrite(ctx)
}
func (c *mixAsyncPage) Do(s mixState, ctx *livetemplate.Context) (mixState, error) {
	return s, mixWrite(ctx)
}

// mixWrite writes as the user of the page. The rules can refuse it.
func mixWrite(ctx *livetemplate.Context) error {
	id, title := ctx.GetString("id"), ctx.GetString("title")
	switch ctx.GetString("what") {
	case "create":
		_, _ = notes.Create(ctx, note{Title: title})
	case "update":
		_, _ = notes.Update(ctx, id, notes.Title.To(title))
	case "delete":
		_ = notes.Delete(ctx, id)
	}
	return nil
}

// everything is the name that a moment has for the superuser.
const everything = "everything"

// leastLost is how often a page must lose rows in a run, because its user has
// no right to them any more. With fewer, the run says little.
const leastLost = 5

// moment is what each user may read between two writes. A write is on its
// way from starts to ends, so then both moments hold.
type moment struct {
	starts, ends int64
	rows         map[string]map[string]bool // by user, id:title:done
}

// shown is what a page got.
type shown struct {
	user  string
	page  string
	began int64 // when its Mount began, or 0 if nobody knows
	came  int64
	rows  []string
}

type mixUser struct {
	name, token string
	id          string
}

type mixOpen struct {
	user   mixUser
	name   string
	c      *websocket.Conn
	mu     sync.Mutex
	latest map[string]string // the text of each list
	answer chan struct{}     // an action of the page has its answer
	closed bool
}

type mixRun struct {
	*testing.T
	b       *boardServer
	rnd     *rand.Rand
	users   []mixUser
	super   string
	teams   []string
	open    []*mixOpen
	moments []moment
	titles  int
	tag     string
	log     []string // the writes, for a failure
	old     []*core.Record
	down    atomic.Bool // the reads of the pages fail
	lost    int         // see leastLost

	mu    sync.Mutex
	shown []shown
}

// TestStoreRandom: two apps with users, teams and changing rules, and writes
// by pages, jobs, the API and the dashboard. Some reads of the pages fail.
// When all is quiet, each open page shows what PocketBase's API gives its
// user. During the run, no page shows a row that its user could not read at
// any moment since the reads of the page began. A row goes away from an open
// page when its user loses the right to it.
//
// LVTPB_SEED=<n> runs one seed again, and LVTPB_STEPS=<n> sets the number of
// writes.
func TestStoreRandom(t *testing.T) {
	seed := uint64(time.Now().UnixNano())
	if text := os.Getenv("LVTPB_SEED"); text != "" {
		seed, _ = strconv.ParseUint(text, 10, 64)
	}
	steps := 150
	if n, err := strconv.Atoi(os.Getenv("LVTPB_STEPS")); err == nil {
		steps = n
	}
	t.Logf("LVTPB_SEED=%d", seed)
	var runs []*mixRun
	for i, tag := range []string{"a", "b"} {
		runs = append(runs, newMixRun(t, rand.New(rand.NewPCG(seed, uint64(i))), tag))
	}
	t.Cleanup(func() { // each app waits for the end of all lists of the process
		for _, r := range runs {
			for _, p := range r.open {
				p.close()
			}
		}
	})
	var wg sync.WaitGroup
	for _, r := range runs {
		wg.Go(func() {
			for range steps {
				r.step(false)
			}
			for i := 0; r.lost < leastLost && i < 200; i++ {
				r.step(true)
			}
			if r.lost < leastLost {
				r.Errorf("app %s: only %d times a page lost rows because of a right", r.tag, r.lost)
			}
			r.quiet()
			r.check()
		})
	}
	wg.Wait()
}

func newMixRun(t *testing.T, rnd *rand.Rand, tag string) *mixRun {
	text := `{{define "title"}}Mix{{end}}{{define "page"}}<p>{{.Shows}}</p>{{end}}`
	b := newBoardServer(t, "users", func(cfg *Config) {
		cfg.Pages = fstest.MapFS{
			"mix.tmpl":   {Data: []byte(text + "{{/* .Live.notes */}}")},
			"async.tmpl": {Data: []byte(text)},
			"plain.tmpl": {Data: []byte(`{{define "title"}}Plain{{end}}{{define "page"}}<p>{{printf "#0#plain=%v#end" .Live.notes}}</p>{{end}}`)},
		}
		cfg.Live, cfg.Controllers = nil, map[string]any{"mix": &mixPage{}, "async": &mixAsyncPage{}}
	})
	b.addNotes(t)
	r := &mixRun{T: t, b: b, rnd: rnd, tag: tag, users: []mixUser{{name: "visitor"}}}
	users, err := b.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.ViewRule = types.Pointer("@request.auth.id != '' && verified = true")
	users.ListRule = types.Pointer("")
	if err := b.app.Save(users); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		// The same ids in both apps.
		user := core.NewRecord(users)
		user.Id = fmt.Sprintf("mixuser%08d", i)
		user.SetEmail(fmt.Sprintf("mix%d@example.com", i))
		user.Set("username", fmt.Sprintf("mix%d", i))
		user.SetPassword("1234567890")
		if err := b.app.Save(user); err != nil {
			t.Fatal(err)
		}
		token, err := user.NewAuthToken()
		if err != nil {
			t.Fatal(err)
		}
		r.users = append(r.users, mixUser{name: user.GetString("username"), token: token, id: user.Id})
	}
	supers, err := b.app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	super := core.NewRecord(supers)
	super.SetEmail("super@mix.example")
	super.SetPassword("1234567890")
	if err := b.app.Save(super); err != nil {
		t.Fatal(err)
	}
	if r.super, err = super.NewAuthToken(); err != nil {
		t.Fatal(err)
	}
	teams, err := b.app.FindCollectionByNameOrId("note_teams")
	if err != nil {
		t.Fatal(err)
	}
	teams.ListRule, teams.ViewRule = types.Pointer(""), types.Pointer("")
	if err := b.app.Save(teams); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		team := core.NewRecord(teams)
		team.Set("name", fmt.Sprint("t", len(r.teams)))
		team.Set("members", r.someUsers())
		if err := b.app.Save(team); err != nil {
			t.Fatal(err)
		}
		r.teams = append(r.teams, team.Id)
	}
	// A sorted list of more than smallList rows has a path of its own.
	for range map[string]int{"a": 6, "b": smallList + 20}[tag] {
		r.jobCreates(b.app)
	}
	r.b.setRule(t, mixRules[1])
	view := core.NewViewCollection("notes_view")
	view.ViewQuery = "SELECT id, title, done, owner, team FROM notes WHERE title NOT LIKE '%7%'"
	view.ListRule = types.Pointer(mixRules[1])
	if err := b.app.Save(view); err != nil {
		t.Fatal(err)
	}
	b.app.OnRecordEnrich().BindFunc(func(e *core.RecordEnrichEvent) error {
		// Only a read of lvtpb has a body here. PocketBase's broker drops its
		// message for good after an error, so a .Live list never hears of it.
		if r.down.Load() && e.RequestInfo != nil && e.RequestInfo.Context == core.RequestInfoContextRealtime && e.RequestInfo.Body != nil {
			return errors.New("the database does not answer")
		}
		return e.Next()
	})
	r.note(time.Now().UnixNano())
	for _, user := range r.users {
		for _, name := range []string{"mix", "async", "plain"} {
			r.opens(user, name)
		}
	}
	return r
}

var mixRules = []string{
	"owner = @request.auth.id",
	"owner = @request.auth.id || team.members.id ?= @request.auth.id",
	"@request.auth.id != '' && @request.auth.verified = true",
	"done = false",
	"@request.auth.id != '' && team.members.id ?= @request.auth.id && done = false",
	"@collection.note_teams.members.id ?= @request.auth.id && team = ''",
	"",
}

func (r *mixRun) someUsers() []string {
	var ids []string
	for _, u := range r.users[1:] {
		if r.rnd.IntN(2) == 0 {
			ids = append(ids, u.id)
		}
	}
	return ids
}

func (r *mixRun) title() string {
	r.titles++
	return fmt.Sprintf("%s%d", r.tag, r.titles)
}

func (r *mixRun) must(err error) {
	if err != nil {
		r.Helper()
		r.Errorf("app %s: %v", r.tag, err)
	}
}

// fill gives rec random values.
func (r *mixRun) fill(rec *core.Record) {
	rec.Set("title", r.title())
	rec.Set("done", r.rnd.IntN(3) == 0)
	rec.Set("owner", append([]string{""}, r.ids()...)[r.rnd.IntN(len(r.users))])
	rec.Set("team", append([]string{""}, r.teams...)[r.rnd.IntN(len(r.teams)+1)])
}

func (r *mixRun) ids() []string {
	var ids []string
	for _, u := range r.users[1:] {
		ids = append(ids, u.id)
	}
	return ids
}

func (r *mixRun) jobCreates(app core.App) {
	col, err := app.FindCollectionByNameOrId("notes")
	r.must(err)
	rec := core.NewRecord(col)
	r.fill(rec)
	r.must(app.Save(rec))
}

// some gives a random note, or nil.
func (r *mixRun) some() *core.Record {
	recs, err := r.b.app.FindRecordsByFilter("notes", "id != ''", "@rowid", 0, 0)
	r.must(err)
	if len(recs) == 0 {
		return nil
	}
	return recs[r.rnd.IntN(len(recs))]
}

// api sends a request to PocketBase's own API.
func (r *mixRun) api(method, path, token string, body any) (int, []byte) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(method, "http"+strings.TrimPrefix(r.b.url, "ws")+path, bytes.NewReader(raw))
	r.must(err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.must(err)
		return 0, nil
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	r.must(err)
	return res.StatusCode, out
}

// list gives the rows of one list as the API gives them to user.
func (r *mixRun) list(name string, user mixUser) []string {
	query := url.Values{"perPage": {"500"}, "skipTotal": {"1"}}
	for k, v := range mixQueries[name] {
		query[k] = v
	}
	from := "notes"
	if name == "view" {
		from = "notes_view"
	}
	status, raw := r.api(http.MethodGet, "api/collections/"+from+"/records?"+query.Encode(), user.token, nil)
	var page struct {
		Items []struct {
			ID, Title string
			Done      bool
			Expand    struct{ Owner struct{ Username string } }
		}
	}
	if err := json.Unmarshal(raw, &page); err != nil || status != http.StatusOK {
		r.Errorf("the API gives %s for %s: %d %s", user.name, name, status, raw)
	}
	rows := []string{}
	for _, it := range page.Items {
		rows = append(rows, fmt.Sprintf("%s:%s:%v:%s", it.ID, it.Title, it.Done, it.Expand.Owner.Username))
	}
	return rows
}

// note adds the moment after a write that started at starts.
func (r *mixRun) note(starts int64) {
	m := moment{starts: starts, ends: time.Now().UnixNano(), rows: map[string]map[string]bool{}}
	for _, u := range r.users {
		m.rows[u.name] = map[string]bool{}
		for _, row := range r.list("live", u) {
			m.rows[u.name][row] = true
		}
	}
	m.rows[everything] = map[string]bool{}
	for _, row := range r.list("live", mixUser{name: everything, token: r.super}) {
		m.rows[everything][row] = true
	}
	r.moments = append(r.moments, m)
}

// losesRights waits until no open page shows a row that the last write took
// from its user, and that is still there as it was.
func (r *mixRun) losesRights() {
	was, now := r.moments[len(r.moments)-2], r.moments[len(r.moments)-1]
	deadline := time.Now().Add(10 * time.Second)
	for _, p := range r.open {
		var gone []string
		for row := range was.rows[p.user.name] {
			if !now.rows[p.user.name][row] && now.rows[everything][row] {
				gone = append(gone, row)
			}
		}
		if len(gone) == 0 {
			continue
		}
		r.lost++
		for p.shows(gone) {
			if time.Now().After(deadline) {
				r.Errorf("app %s: the open page %s of %s keeps rows without the right to them: %v. %s", r.tag, p.name, p.user.name, gone, r.log[len(r.log)-1])
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

// shows reports whether the page has one of rows in a list with the rule of
// the notes.
func (p *mixOpen) shows(rows []string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for name, list := range p.latest {
		if name != "view" && slices.ContainsFunc(rows, func(row string) bool { return strings.Contains(list, row) }) {
			return true
		}
	}
	return false
}

// step makes one random change, of a right only if right is set, and lets the
// pages work for a random time.
func (r *mixRun) step(right bool) {
	starts := time.Now().UnixNano()
	rec := r.some()
	what := r.rnd.IntN(25)
	if right {
		what = 15 + r.rnd.IntN(4)
	}
	if what < 19 && r.rnd.IntN(4) == 0 {
		r.down.Store(true)
	}
	switch {
	case rec == nil:
		r.jobCreates(r.b.app)
		rec = r.some()
	case what < 3:
		r.jobCreates(r.b.app)
	case what < 6:
		if r.rnd.IntN(2) == 0 {
			r.old = append(r.old, rec.Fresh())
		}
		r.fill(rec)
		r.must(r.b.app.Save(rec))
	case what < 7:
		r.must(r.b.app.Delete(rec))
	case what < 8: // an old copy, which a job kept
		if len(r.old) > 0 {
			old := r.old[0]
			r.old = r.old[1:]
			if _, err := r.b.app.FindRecordById("notes", old.Id); err == nil {
				_ = r.b.app.Save(old) // its team can be gone
			}
		}
	case what < 10:
		stop := errors.New("stop")
		if r.rnd.IntN(2) == 0 {
			stop = nil
		}
		err := r.b.app.RunInTransaction(func(tx core.App) error {
			r.jobCreates(tx)
			r.fill(rec)
			r.must(tx.Save(rec))
			r.fill(rec)
			r.must(tx.Save(rec))
			time.Sleep(time.Duration(r.rnd.IntN(5)) * time.Millisecond)
			return stop
		})
		if !errors.Is(err, stop) {
			r.must(err)
		}
	case what < 11: // the dashboard
		r.api(http.MethodPatch, "api/collections/notes/records/"+rec.Id, r.super, map[string]any{"title": r.title(), "done": r.rnd.IntN(2) == 0})
	case what < 12: // the API, for a user
		r.api(http.MethodPatch, "api/collections/notes/records/"+rec.Id, r.anyUser().token, map[string]any{"title": r.title()})
	case what < 15:
		r.pageWrites(rec)
	case what < 16:
		team, err := r.b.app.FindRecordById("note_teams", r.teams[r.rnd.IntN(len(r.teams))])
		r.must(err)
		team.Set("members", r.someUsers())
		r.must(r.b.app.Save(team))
	case what < 17:
		if r.rnd.IntN(2) == 0 { // the change of the user then counts more often
			r.b.setRule(r, mixRules[2])
			r.note(starts)
			starts = time.Now().UnixNano()
		}
		user, err := r.b.app.FindRecordById("users", r.ids()[r.rnd.IntN(len(r.users)-1)])
		r.must(err)
		user.SetVerified(!user.Verified())
		r.must(r.b.app.Save(user))
	case what < 18:
		r.b.setRule(r, mixRules[r.rnd.IntN(len(mixRules))])
	case what < 19: // a team goes away, and a new one comes
		team, err := r.b.app.FindRecordById("note_teams", r.teams[0])
		r.must(err)
		r.must(r.b.app.Delete(team))
		next := core.NewRecord(team.Collection())
		next.Set("members", r.someUsers())
		next.Set("name", fmt.Sprint("t", r.rnd.IntN(3)))
		r.must(r.b.app.Save(next))
		r.teams = append(r.teams[1:], next.Id)
	case what < 20:
		col, err := r.b.app.FindCollectionByNameOrId("users")
		r.must(err)
		rule := []string{"", "@request.auth.id != '' && verified = true", "id = @request.auth.id",
			"note_teams_via_members.members.id ?= @request.auth.id", "@collection.note_teams.members.id ?= @request.auth.id"}[r.rnd.IntN(5)]
		col.ViewRule, col.ListRule = &rule, &rule
		r.must(r.b.app.Save(col))
	case what < 21:
		col, err := r.b.app.FindCollectionByNameOrId("note_teams")
		r.must(err)
		rule := []string{"", "@request.auth.id != ''", "members.id ?= @request.auth.id", "name = 't0'"}[r.rnd.IntN(4)]
		col.ViewRule, col.ListRule = &rule, &rule
		r.must(r.b.app.Save(col))
	case what < 22:
		team, err := r.b.app.FindRecordById("note_teams", r.teams[r.rnd.IntN(len(r.teams))])
		r.must(err)
		team.Set("name", fmt.Sprint("t", r.rnd.IntN(3)))
		r.must(r.b.app.Save(team))
	case what < 23:
		user, err := r.b.app.FindRecordById("users", r.ids()[r.rnd.IntN(len(r.users)-1)])
		r.must(err)
		user.Set("username", fmt.Sprint("mix", r.rnd.IntN(1e9)))
		r.must(r.b.app.Save(user))
	case what < 24:
		col, err := r.b.app.FindCollectionByNameOrId("notes_view")
		r.must(err)
		rule := mixRules[r.rnd.IntN(len(mixRules)-2)]
		col.ListRule, col.ViewRule = &rule, &rule
		r.must(r.b.app.Save(col))
	default:
		i := r.rnd.IntN(len(r.open))
		p := r.open[i]
		p.close()
		r.opens(p.user, p.name)
		r.open = slices.Delete(r.open, i, i+1)
		r.loads()
	}
	r.log = append(r.log, fmt.Sprintf("%d of %s", what, rec.Id))
	r.note(starts)
	time.Sleep(time.Duration(r.rnd.IntN(30)) * time.Millisecond)
	r.down.Store(false)
	if right || r.rnd.IntN(2) == 0 {
		r.losesRights()
	}
}

func (r *mixRun) anyUser() mixUser { return r.users[r.rnd.IntN(len(r.users))] }

// loads checks a page load over HTTP: it shows what the API gives now.
func (r *mixRun) loads() {
	user := r.anyUser()
	page := []string{"mix", "async", "plain"}[r.rnd.IntN(3)]
	lists := listsIn(r.b.get(r.T, page, user.token))
	if len(lists) == 0 {
		r.Errorf("app %s: the page %s of %s has no list", r.tag, page, user.name)
	}
	for name, got := range lists {
		if want := strings.Join(r.list(name, user), ","); got != want {
			r.Errorf("app %s: a new page %s of %s has %s=%s, want %s", r.tag, page, user.name, name, got, want)
		}
	}
}

// pageWrites writes from an open page, and waits for its answer.
func (r *mixRun) pageWrites(rec *core.Record) {
	p := r.open[r.rnd.IntN(len(r.open))]
	p.mu.Lock()
	ready := p.latest != nil
	p.mu.Unlock()
	if p.name == "plain" || !ready {
		return
	}
	select {
	case <-p.answer:
	default:
	}
	data, _ := json.Marshal(map[string]any{"action": "do", "data": map[string]any{
		"what": []string{"create", "update", "delete"}[r.rnd.IntN(3)], "id": rec.Id, "title": r.title()}})
	r.must(p.conn().WriteMessage(websocket.TextMessage, data))
	select {
	case <-p.answer:
	case <-time.After(10 * time.Second):
		r.Errorf("app %s: the page %s of %s gave no answer", r.tag, p.name, p.user.name)
	}
}

var (
	mixText = regexp.MustCompile(`#(\d+)#([^#]*)#end`)
	mapText = regexp.MustCompile(`done:(\w+) .*?\bid:(\w+) .*?title:(\w+)\]`)
)

// listsIn finds the lists in a frame or in a page.
func listsIn(text string) map[string]string {
	m := mixText.FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	lists := map[string]string{}
	for part := range strings.SplitSeq(m[2], ";") {
		name, rows, _ := strings.Cut(part, "=")
		if name == "plain" {
			var out []string
			for _, row := range mapText.FindAllStringSubmatch(rows, -1) {
				out = append(out, row[2]+":"+row[3]+":"+row[1]+":")
			}
			rows = strings.Join(out, ",")
		}
		lists[name] = rows
	}
	return lists
}

// opens opens a page, and reads what it gets. A page whose first Mount fails
// closes, and the browser opens it again.
func (r *mixRun) opens(user mixUser, name string) {
	p := &mixOpen{user: user, name: name, answer: make(chan struct{}, 1)}
	r.open = append(r.open, p)
	if !r.dials(p) {
		return
	}
	go func() {
		for {
			_, frame, err := p.conn().ReadMessage()
			if err == nil {
				r.got(p, string(frame))
				continue
			}
			p.mu.Lock()
			again := !p.closed && p.latest == nil
			if !p.closed && !again && !r.Failed() {
				p.latest = map[string]string{"closed": err.Error()}
			}
			p.mu.Unlock()
			if !again || !r.dials(p) {
				return
			}
		}
	}()
}

func (r *mixRun) dials(p *mixOpen) bool {
	header := http.Header{}
	if p.user.token != "" {
		header.Set("Cookie", "pb_auth="+p.user.token)
	}
	c, _, err := websocket.DefaultDialer.Dial(r.b.url+p.name, header)
	if err != nil {
		r.Errorf("app %s: %v", r.tag, err)
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.c = c
	if p.closed {
		_ = c.Close()
	}
	return true
}

func (p *mixOpen) conn() *websocket.Conn {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.c
}

func (p *mixOpen) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	_ = p.c.Close()
}

func (r *mixRun) got(p *mixOpen, frame string) {
	came := time.Now().UnixNano()
	if lists := listsIn(frame); lists != nil {
		p.mu.Lock()
		p.latest = lists
		p.mu.Unlock()
		began, _ := strconv.ParseInt(mixText.FindStringSubmatch(frame)[1], 10, 64)
		var rows []string
		for name, list := range lists {
			if name == "view" { // it has a rule of its own
				continue
			}
			for row := range strings.SplitSeq(list, ",") {
				if row != "" {
					rows = append(rows, row[:strings.LastIndex(row, ":")+1])
				}
			}
		}
		r.mu.Lock()
		r.shown = append(r.shown, shown{user: p.user.name, page: p.name, began: began, came: came, rows: rows})
		r.mu.Unlock()
	}
	if strings.Contains(frame, `"action":"do"`) {
		select {
		case p.answer <- struct{}{}:
		default:
		}
	}
}

// quiet waits until each page shows what the API gives its user.
func (r *mixRun) quiet() {
	deadline := time.Now().Add(15 * time.Second)
	for _, p := range r.open {
		for name := range mixQueries {
			want := strings.Join(r.list(name, p.user), ",")
			for ; ; time.Sleep(20 * time.Millisecond) {
				p.mu.Lock()
				got, has := p.latest[name]
				end := p.latest["closed"]
				p.mu.Unlock()
				if end == "" && (!has && p.lacks(name) || has && got == want) {
					break
				}
				if time.Now().After(deadline) {
					has, new := strings.Split(got, ","), strings.Split(want, ",")
					i := 0
					for i < min(len(has), len(new)) && has[i] == new[i] {
						i++
					}
					r.Errorf("app %s: the open page %s of %s has the list %s with %d rows, and a new one with %d. From row %d it is %v, and must be %v. %s",
						r.tag, p.name, p.user.name, name, len(has), len(new), i, has[i:min(i+3, len(has))], new[i:min(i+3, len(new))], end)
					r.Log(strings.Join(r.log[max(0, len(r.log)-30):], ", "))
					break
				}
			}
		}
	}
}

// lacks reports whether the page does not have the list name.
func (p *mixOpen) lacks(name string) bool {
	switch p.name {
	case "plain":
		return name != "plain"
	case "async":
		return name == "live" || name == "plain"
	}
	return name == "plain"
}

// check looks at all that the pages got.
func (r *mixRun) check() {
	r.mu.Lock()
	defer r.mu.Unlock()
	frames, bad := 0, 0
	for _, s := range r.shown {
		if s.began == 0 {
			continue // the page of a Stream does not say when it read
		}
		frames++
		may := map[string]bool{}
		for i, m := range r.moments {
			if m.starts > s.came || i+1 < len(r.moments) && r.moments[i+1].ends < s.began {
				continue
			}
			for row := range m.rows[s.user] {
				may[row] = true
			}
		}
		for _, row := range s.rows {
			if !may[row] && bad < 10 {
				bad++
				r.Errorf("app %s: the page %s of %s shows %s, which the user could not read since the page began to read", r.tag, s.page, s.user, row)
			}
		}
	}
	r.Logf("app %s: %d writes, %d texts of pages checked, %d times a page lost rows because of a right", r.tag, len(r.moments), frames, r.lost)
}
