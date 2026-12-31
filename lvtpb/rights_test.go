package lvtpb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/gorilla/websocket"
	"github.com/livetemplate/livetemplate"
)

// The pages of TestRights show lists of each kind: with a filter over a second
// collection, with expanded records and their emails, sorted, with a limit, and
// of a view.
type rightsState struct {
	State
	Shows string
}

type (
	rightsPage  struct{ PageOf[rightsState] }
	rightsAsync struct{ PageOf[rightsState] } // the same lists in the work of Mount
)

type rightsRow struct {
	ID       string         `json:"id"`
	Title    string         `json:"title"`
	Username string         `json:"username"`
	Email    string         `json:"email"`
	Role     string         `json:"role"`
	Expand   map[string]any `json:"expand"`
}

func rightsText(ctx context.Context) string {
	show := func(name, collection string, how ...finder) string {
		found, err := Table[rightsRow]{collection}.Find(ctx, how...)
		text, _ := json.Marshal(found)
		if err != nil {
			text = []byte("ERROR " + err.Error())
		}
		return name + "=" + string(text)
	}
	return "BEGIN " + strings.Join([]string{
		show("all", "notes"),
		show("owner", "notes", With("owner"), With("team")),
		show("team", "notes", Filter("team.name = {:n}", dbx.Params{"n": "red"})),
		show("member", "notes", Filter("team.members.id ?!= {:n}", dbx.Params{"n": "x"})),
		show("mine", "notes", Filter("@request.auth.role.name = {:n} || @request.auth.username = ''", dbx.Params{"n": "boss"})),
		show("two", "notes", Field[string]("owner.username").Down(), Limit(2)),
		show("view", "notes_view"),
		show("people", "users", Filter("username ~ 'right'"), With("role"), Field[string]("role.name").Up(), Field[string]("username").Up()),
	}, ";\n") + " END"
}

func (c *rightsPage) Mount(s rightsState, ctx *livetemplate.Context) (rightsState, error) {
	s.Shows = rightsText(ctx)
	return s, nil
}

func (c *rightsAsync) Mount(s rightsState, ctx *livetemplate.Context) (rightsState, error) {
	livetemplate.Async(ctx, func(ctx context.Context) (string, error) { return rightsText(ctx), nil },
		func(s rightsState, shows string, err error) (rightsState, error) { s.Shows = shows; return s, err })
	return s, nil
}

// Do writes as a page does: alone, or in a transaction that works or fails.
func (c *rightsPage) Do(s rightsState, ctx *livetemplate.Context) (rightsState, error) {
	rows, id, title := Table[rightsRow]{"notes"}, ctx.GetString("id"), Field[string]("title").To(ctx.GetString("title"))
	switch ctx.GetInt("what") {
	case 0:
		_, _ = rows.Create(ctx, rightsRow{Title: ctx.GetString("title")})
	case 1:
		_, _ = rows.Update(ctx, id, title)
	default:
		_ = c.s.app.RunInTransaction(func(tx core.App) error {
			ctx := InTransaction(ctx, tx)
			_, _ = rows.Create(ctx, rightsRow{Title: "tx"})
			_, _ = rows.Update(ctx, id, title)
			if id < "h" {
				return errors.New("no")
			}
			return nil
		})
	}
	return s, nil
}

// rightsRules has a rule for each way that a right can lead to a record.
var rightsRules = map[string][]string{
	"notes.list": {"NIL", "owner = @request.auth.id", "team.members.id ?= @request.auth.id", "team.members.username ?= @request.auth.username",
		"@request.auth.role.admin = true", "team.boss.role.admin = true && @request.auth.id != ''", "@request.auth.note_teams_via_members.role.admin ?= true",
		"@request.auth.verified = true", "owner.verified = true", "team.role.name = @request.auth.role.name", "@collection.note_teams.members.id ?= @request.auth.id",
		"@request.auth.roles.name ?= 'boss'", "owner.role.id = @request.auth.role.id", "@collection.roles:r.users_via_role.id ?= @request.auth.id",
		"geoDistance(team.place.lon, team.place.lat, @request.auth.role.place.lon, @request.auth.role.place.lat) < 100", "team.members:length > 1",
		"team.data.open = true // the open ones", "NEW"},
	"users.list":      {"verified = true", "id = @request.auth.id", "@request.auth.role.admin = true", "note_teams_via_members.members.id ?= @request.auth.id", "role.admin = true"},
	"users.view":      {"NIL", "verified = true", "id = @request.auth.id", "@request.auth.role.admin = true", "note_teams_via_members.members.id ?= @request.auth.id", "role.name = 'boss'"},
	"users.manage":    {"@request.auth.role.admin = true", "note_teams_via_members.boss = @request.auth.id", "@request.auth.verified = true && verified = false", "@collection.note_teams.boss.id ?= @request.auth.id"},
	"note_teams.list": {"members.id ?= @request.auth.id", "role.admin = true", "name != 'blue'"},
	"note_teams.view": {"NIL", "members.id ?= @request.auth.id", "boss.role.admin = true"},
	"roles.list":      {"admin = true", "users_via_role.id ?= @request.auth.id"},
	"roles.view":      {"NIL", "admin = true", "users_via_role.id ?= @request.auth.id"},
	"notes_view.list": {"NIL", "owner = @request.auth.id", "@request.auth.role.admin = true", "@collection.note_teams.members.id ?= @request.auth.id"},
}

var rightsFields = map[string][]string{
	"roles":      {"name", "admin", "place"},
	"users":      {"verified", "username", "emailVisibility", "role", "roles"},
	"note_teams": {"name", "boss", "members", "data", "role", "place"},
	"notes":      {"title", "owner", "team"},
}

// openRights is one open page of a person.
type openRights struct {
	who, page string
	c         *websocket.Conn
	mu        sync.Mutex
	shows     string
}

type rightsRun struct {
	*testing.T
	b      *boardServer
	rnd    *rand.Rand
	tokens map[string]string // by person; a visitor has none
	pages  []*openRights
	log    []string
	text   string // of the rule that works now
	extra  int    // relations to a role that the users got during the test
	names  int
}

func (r *rightsRun) must(err error) {
	r.Helper()
	if err != nil {
		r.Fatalf("%v, after %q", err, r.log)
	}
}

func (r *rightsRun) pick(from ...string) string { return from[r.rnd.IntN(len(from))] }

func (r *rightsRun) col(name string) *core.Collection {
	r.Helper()
	col, err := r.b.app.FindCollectionByNameOrId(name)
	r.must(err)
	return col
}

func newRightsRun(t *testing.T) *rightsRun {
	seed := uint64(time.Now().UnixNano())
	if text := os.Getenv("LVTPB_SEED"); text != "" {
		seed, _ = strconv.ParseUint(text, 10, 64)
	}
	t.Logf("LVTPB_SEED=%d", seed)
	page := func(text string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(`{{define "title"}}x{{end}}{{define "page"}}<p>` + text + `</p>{{end}}`)}
	}
	b := newBoardServer(t, "users", func(cfg *Config) {
		cfg.Pages = fstest.MapFS{"typed.tmpl": page(`{{.Shows}}`), "async.tmpl": page(`{{.Shows}}`),
			"live.tmpl": page(`{{printf "BEGIN few=%v%v;own=%v;people=%v END" .Live.few .More.few .Live.own .Live.people}}`)}
		cfg.Live = Queries{"few": Query("notes").PageSize(3), "own": Query("notes").Filter("team.name = 'red'"), "people": Query("users").Filter("username ~ 'right'")}
		cfg.Controllers = map[string]any{"typed": &rightsPage{}, "async": &rightsAsync{}}
	})
	b.addNotes(t)
	r := &rightsRun{T: t, b: b, rnd: rand.New(rand.NewPCG(seed, 5)), tokens: map[string]string{"visitor": ""}}
	add := func(col *core.Collection, fields ...core.Field) string {
		col.Fields.Add(fields...)
		r.must(b.app.Save(col))
		return col.Id
	}
	roles := add(core.NewBaseCollection("roles"), &core.TextField{Name: "name"}, &core.BoolField{Name: "admin"}, &core.GeoPointField{Name: "place"})
	users := add(r.col("users"), &core.RelationField{Name: "role", CollectionId: roles, MaxSelect: 1}, &core.RelationField{Name: "roles", CollectionId: roles, MaxSelect: 5})
	add(r.col("note_teams"), &core.RelationField{Name: "boss", CollectionId: users, MaxSelect: 1}, &core.RelationField{Name: "role", CollectionId: roles, MaxSelect: 1},
		&core.GeoPointField{Name: "place"}, &core.JSONField{Name: "data"})
	b.setRule(t, "")
	view := core.NewViewCollection("notes_view")
	view.ViewQuery = "SELECT notes.id, notes.title, notes.owner FROM notes LEFT JOIN note_teams ON note_teams.id = notes.team WHERE note_teams.name != 'blue' OR notes.team = ''"
	r.must(b.app.Save(view))
	for range 3 {
		r.makes("roles")
	}
	for i := range 3 {
		user := core.NewRecord(r.col("users"))
		user.SetEmail(fmt.Sprintf("right%d@example.com", i))
		user.Set("username", fmt.Sprint("right", i))
		givePassword(user)
		r.must(b.app.Save(user))
		token, err := user.NewAuthToken()
		r.must(err)
		r.tokens[fmt.Sprint("user", i)] = token
	}
	for range 3 {
		r.makes("note_teams")
	}
	for range 7 {
		r.makes("notes")
	}
	return r
}

// rule gives one collection a rule, such as "notes.list".
func (r *rightsRun) rule(what, text string) {
	name, kind, _ := strings.Cut(what, ".")
	col := r.col(name)
	if text == "NEW" { // the users get a new field, and the rule reads it
		r.extra++
		field := fmt.Sprint("extra", r.extra)
		users := r.col("users")
		users.Fields.Add(&core.RelationField{Name: field, CollectionId: r.col("roles").Id, MaxSelect: 1})
		r.must(r.b.app.Save(users))
		text = "@request.auth." + field + ".admin = true"
	}
	rule := map[bool]*string{false: &text}[text == "NIL"]
	switch kind {
	case "list":
		col.ListRule = rule
	case "view":
		col.ViewRule = rule
	case "manage":
		col.ManageRule = rule
	}
	r.log, r.text = append(r.log, what+" is "+text), text
	r.must(r.b.app.Save(col))
}

// some returns a random record, and the ids of about half of the records.
func (r *rightsRun) some(col string) (*core.Record, []string) {
	filter := "id != ''"
	if col == "users" {
		filter = "username ~ 'right'"
	}
	recs, err := r.b.app.FindRecordsByFilter(col, filter, "@rowid", 0, 0)
	r.must(err)
	var ids []string
	for _, rec := range recs {
		if r.rnd.IntN(2) == 0 {
			ids = append(ids, rec.Id)
		}
	}
	return recs[r.rnd.IntN(len(recs))], ids
}

func (r *rightsRun) fill(rec *core.Record, field string) {
	relation := func(col string) string {
		some, _ := r.some(col)
		return r.pick(some.Id, some.Id, some.Id, "")
	}
	switch field {
	case "admin", "verified":
		rec.Set(field, r.rnd.IntN(2) == 0)
	case "emailVisibility":
		rec.Set(field, r.rnd.IntN(4) == 0)
	case "place":
		rec.Set(field, types.GeoPoint{Lon: float64(r.rnd.IntN(2) * 40), Lat: 10})
	case "data":
		rec.Set(field, map[string]any{"open": r.rnd.IntN(2) == 0})
	case "username", "title":
		r.names++
		rec.Set(field, fmt.Sprint("right", "x", r.names))
	case "name":
		rec.Set(field, map[string]string{"roles": r.pick("boss", "clerk"), "note_teams": r.pick("red", "blue", "green")}[rec.Collection().Name])
	case "boss", "owner":
		rec.Set(field, relation("users"))
	case "team":
		rec.Set(field, relation("note_teams"))
	case "members":
		_, ids := r.some("users")
		rec.Set(field, ids)
	case "roles":
		_, ids := r.some("roles")
		rec.Set(field, ids)
	default: // role, and the fields that the users got during the test
		rec.Set(field, relation("roles"))
	}
}

func (r *rightsRun) makes(col string) {
	rec := core.NewRecord(r.col(col))
	for _, field := range rightsFields[col] {
		r.fill(rec, field)
	}
	r.log = append(r.log, "a new record of "+col)
	r.must(r.b.app.Save(rec))
}

// change writes one time, as a job, as the dashboard or as a page does.
func (r *rightsRun) change() {
	// Most changes are of a field that the rule names.
	type place struct{ col, field string }
	var all, named []place
	for _, col := range []string{"roles", "users", "note_teams"} {
		fields := rightsFields[col]
		if col == "users" && r.extra > 0 {
			fields = append(slices.Clone(fields), fmt.Sprint("extra", r.extra))
		}
		for _, field := range fields {
			all = append(all, place{col, field})
			if strings.Contains(r.text, field) {
				named = append(named, place{col, field})
			}
		}
	}
	if len(named) > 0 && r.rnd.IntN(4) > 0 {
		all = named
	}
	at := all[r.rnd.IntN(len(all))]
	app, col, field := r.b.app, at.col, at.field
	rec, _ := r.some(col)
	switch what := r.rnd.IntN(20); {
	case what == 0 && col != "users":
		r.makes(col)
		r.log = append(r.log, "delete "+col+" "+rec.Id)
		r.must(app.Delete(rec))
	case what == 1: // a page writes
		at := slices.IndexFunc(r.pages, func(p *openRights) bool { return p.page == "typed" && r.rnd.IntN(2) == 0 })
		if at < 0 {
			return
		}
		row, _ := r.some("notes")
		do, _ := json.Marshal(map[string]any{"action": "do", "data": map[string]any{"what": r.rnd.IntN(3), "id": row.Id, "title": "by a page"}})
		r.log = append(r.log, fmt.Sprintf("%s writes: %s", r.pages[at].who, do))
		r.must(r.pages[at].c.WriteMessage(websocket.TextMessage, do))
		time.Sleep(20 * time.Millisecond)
	case what < 5: // in a transaction
		r.fill(rec, field)
		r.log = append(r.log, fmt.Sprintf("%s.%s of %s is %v, in a transaction", col, field, rec.Id, rec.Get(field)))
		r.must(app.RunInTransaction(func(tx core.App) error {
			return tx.RunInTransaction(func(tx core.App) error { return tx.Save(rec) })
		}))
	case what < 9: // an older copy, which waits for a transaction and then takes its change back
		old := loaded(r.T, app, rec)
		r.fill(rec, field)
		r.log = append(r.log, fmt.Sprintf("%s.%s of %s is %v, and then again %v", col, field, rec.Id, rec.Get(field), old.Get(field)))
		wrote, done := make(chan struct{}), make(chan error)
		go func() {
			done <- app.RunInTransaction(func(tx core.App) error {
				defer time.Sleep(15 * time.Millisecond)
				defer close(wrote)
				return tx.Save(rec)
			})
		}()
		<-wrote
		go func() {
			done <- app.RunInTransaction(func(core.App) error { time.Sleep(15 * time.Millisecond); return nil })
		}()
		time.Sleep(5 * time.Millisecond)
		go func() { done <- app.Save(old) }()
		for range 3 {
			r.must(<-done)
		}
	default:
		r.fill(rec, field)
		r.log = append(r.log, fmt.Sprintf("%s.%s of %s is %v", col, field, rec.Id, rec.Get(field)))
		r.must(app.Save(rec))
	}
}

// rightsShown returns the lists in the text of a page, without the marks around them.
func rightsShown(page string) string {
	_, lists, _ := strings.Cut(html.UnescapeString(page), "BEGIN ")
	lists, _, _ = strings.Cut(lists, " END")
	return lists
}

func (r *rightsRun) header(who string) http.Header {
	header := http.Header{"Accept": {"text/html"}, "Cookie": {"livetemplate-id=5b0a4c9e-7a51-4a7e-9f0e-2f1f0d9a7c11"}} // one browser for all persons
	if r.tokens[who] != "" {
		header.Add("Cookie", "pb_auth="+r.tokens[who])
	}
	return header
}

func (r *rightsRun) open(who, page string) *openRights {
	c, _, err := websocket.DefaultDialer.Dial(r.b.url+page, r.header(who))
	r.must(err)
	r.b.conns = append(r.b.conns, c)
	p := &openRights{who: who, page: page, c: c}
	go func() {
		for {
			_, frame, err := c.ReadMessage()
			var sent struct {
				Tree map[string]any `json:"tree"`
			}
			p.mu.Lock()
			if err != nil {
				p.shows = "closed"
				p.mu.Unlock()
				return
			}
			if json.Unmarshal(frame, &sent) == nil {
				for _, value := range sent.Tree {
					if lists := rightsShown(fmt.Sprint(value)); lists != "" {
						p.shows = lists
					}
				}
			}
			p.mu.Unlock()
		}
	}()
	return p
}

func (p *openRights) now() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shows
}

func (r *rightsRun) fresh(p *openRights) string {
	req, err := http.NewRequest(http.MethodGet, "http"+strings.TrimPrefix(r.b.url, "ws")+p.page, nil)
	r.must(err)
	req.Header = r.header(p.who)
	res, err := http.DefaultClient.Do(req)
	r.must(err)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if lists := rightsShown(string(body)); lists != "" {
		return lists
	}
	return "status " + res.Status
}

// compare waits until each open page shows what a new page of its person does.
func (r *rightsRun) compare() {
	r.Helper()
	settleLists(r.T, r.b.s)
	for _, p := range r.pages {
		want, got := r.fresh(p), p.now()
		for end := time.Now().Add(3 * time.Second); got != want && time.Now().Before(end); got = p.now() {
			time.Sleep(5 * time.Millisecond)
		}
		if got == want {
			continue
		}
		has, new := strings.Split(got, ";\n"), strings.Split(want, ";\n")
		for i := range min(len(has), len(new)) {
			if has[i] != new[i] {
				r.Errorf("the open page %s of %s shows %s\na new one shows %s", p.page, p.who, has[i], new[i])
			}
		}
		r.Fatalf("this was after %q", r.log[max(0, len(r.log)-9):])
	}
}

// TestRights: whatever a person gets or loses, each open page shows what a new
// page of this person shows. Each rule works alone for some changes, so that no
// other rule hides a fault of it. LVTPB_ROUNDS=0 takes each rule.
func TestRights(t *testing.T) {
	r := newRightsRun(t)
	opens := func(what string) { r.rule(what, map[bool]string{true: "NIL"}[what == "users.manage"]) }
	for what := range rightsRules {
		opens(what)
	}
	for _, who := range slices.Sorted(maps.Keys(r.tokens)) {
		for _, page := range []string{"typed", "async", "live"} {
			r.pages = append(r.pages, r.open(who, page))
		}
	}
	type rule struct{ what, text string }
	var all []rule
	for _, what := range slices.Sorted(maps.Keys(rightsRules)) {
		for _, text := range rightsRules[what] {
			all = append(all, rule{what, text})
		}
	}
	r.rnd.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
	rounds := 12
	if n, err := strconv.Atoi(os.Getenv("LVTPB_ROUNDS")); err == nil {
		rounds = n
	}
	if rounds > 0 && rounds < len(all) {
		all = all[:rounds]
	}
	changes := 6
	if n, err := strconv.Atoi(os.Getenv("LVTPB_CHANGES")); err == nil {
		changes = n
	}
	smaller := 0
	for _, one := range all {
		r.log = nil
		r.rule(one.what, one.text)
		r.compare()
		for range changes {
			before := map[*openRights]int{}
			for _, p := range r.pages {
				before[p] = len(p.now())
			}
			r.change()
			r.compare()
			if slices.ContainsFunc(r.pages, func(p *openRights) bool { return len(p.now()) < before[p] }) {
				smaller++
			}
		}
		opens(one.what)
	}
	t.Logf("%d rules with %d changes each, %d times pages got smaller", len(all), changes, smaller)
}
