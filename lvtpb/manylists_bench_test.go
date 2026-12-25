package lvtpb

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/gorilla/websocket"
)

// BenchmarkLive_ManyLists: many boards are open at once, each on its own
// pages, and one row of one board changes. Every board is the same page,
// b/{id}, whose lists filter by the path parameter, and every visitor is a
// guest. A sub-benchmark is named <boards>x<pages of each board>.
//
// It reports the time until every page of the changed board has the new
// row, the SQL queries and the CPU time of one change, and the frames that
// one change sends to pages of the other boards. The CPU time includes the
// test's own WebSocket clients, which run in this process. The queries are
// those of a change: a page that connects reads its own rows, and a
// signed-in page its user, before the benchmark starts counting.
//
// The test's clients run in this process too, so each page takes two
// sockets, and the largest size needs 8,000 of them: raise the shell's
// limit on open files first (ulimit -n 10240, the most that macOS gives one
// process).
func BenchmarkLive_ManyLists(b *testing.B) {
	for _, size := range []struct{ boards, pages int }{{1, 200}, {10, 100}, {100, 40}} {
		b.Run(fmt.Sprintf("%dx%d", size.boards, size.pages), func(b *testing.B) {
			manyLists(b, size.boards, size.pages)
		})
	}
}

// change is the row change that the pages of one board wait for.
type change struct {
	board int
	token []byte
	seen  *sync.WaitGroup
}

func manyLists(b *testing.B, boards, pages int) {
	app, srv, boardIDs, first := boardsApp(b, boards, 10)

	var (
		current atomic.Pointer[change]
		stray   atomic.Int64 // frames to pages of a board that did not change
		frames  atomic.Int64 // all frames
		closing atomic.Bool
	)
	base := "ws" + strings.TrimPrefix(srv.URL, "http") + "/b/"
	conns := make([]*websocket.Conn, 0, boards*pages)
	defer func() {
		closing.Store(true)
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	for board, id := range boardIDs {
		for range pages {
			c, _, err := websocket.DefaultDialer.Dial(base+id, nil)
			if err != nil {
				b.Fatalf("open page %d: %v (is the limit on open files high enough? ulimit -n 10240)", len(conns), err)
			}
			if _, _, err := c.ReadMessage(); err != nil {
				b.Fatal(err)
			}
			conns = append(conns, c)
			go func() {
				var last *change // the change this page has already seen
				for {
					_, frame, err := c.ReadMessage()
					if err != nil {
						if !closing.Load() {
							b.Error(err)
						}
						return
					}
					frames.Add(1)
					ch := current.Load()
					if ch == nil {
						continue
					}
					if ch.board != board {
						stray.Add(1)
					} else if ch != last && bytes.Contains(frame, ch.token) {
						last = ch
						ch.seen.Done()
					}
				}
			}()
		}
	}
	// Each page reads its lists once more when it connects; let those
	// frames pass before counting.
	for last := int64(-1); last != frames.Load(); time.Sleep(300 * time.Millisecond) {
		last = frames.Load()
	}

	var queries atomic.Int64
	if db, ok := app.ConcurrentDB().(*dbx.DB); ok {
		db.QueryLogFunc = func(context.Context, time.Duration, string, *sql.Rows, error) { queries.Add(1) }
		defer func() { db.QueryLogFunc = nil }()
	}
	cpuBefore := cpuTime(b)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		board := i % boards
		ch := &change{board: board, token: fmt.Appendf(nil, "v%07d", i), seen: &sync.WaitGroup{}}
		ch.seen.Add(pages)
		current.Store(ch)
		first[board].Set("name", string(ch.token))
		if err := app.Save(first[board]); err != nil {
			b.Fatal(err)
		}
		done := make(chan struct{})
		go func() { ch.seen.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Minute):
			b.Fatalf("change %d did not reach every page of its board", i)
		}
	}
	b.StopTimer()
	// The frames to other boards' pages may still be on their way.
	for last := int64(-1); last != frames.Load(); time.Sleep(300 * time.Millisecond) {
		last = frames.Load()
	}
	n := float64(b.N)
	b.ReportMetric(float64(queries.Load())/n, "queries/change")
	b.ReportMetric(float64(stray.Load())/n, "stray-frames/change")
	b.ReportMetric(float64((cpuTime(b)-cpuBefore).Microseconds())/1000/n, "cpu-ms/change")
}

// boardsApp serves the page b/{id} over a test app with the given number of
// boards, each with rows entries. The page lists the board and its entries
// through named queries that filter by the path parameter, and anyone may
// read them. first holds the entry of each board that sorts first.
func boardsApp(tb testing.TB, boards, rows int) (app *tests.TestApp, srv *httptest.Server, boardIDs []string, first []*core.Record) {
	tb.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(app.Cleanup)

	boardCol := core.NewBaseCollection("bench_boards")
	boardCol.ListRule = types.Pointer("")
	boardCol.Fields.Add(&core.TextField{Name: "title"})
	if err := app.Save(boardCol); err != nil {
		tb.Fatal(err)
	}
	entryCol := core.NewBaseCollection("bench_entries")
	entryCol.ListRule = types.Pointer("")
	entryCol.Fields.Add(
		&core.RelationField{Name: "board", CollectionId: boardCol.Id, MaxSelect: 1},
		&core.TextField{Name: "name"},
		&core.NumberField{Name: "score"},
		&core.NumberField{Name: "position"},
	)
	if err := app.Save(entryCol); err != nil {
		tb.Fatal(err)
	}
	boardIDs = make([]string, boards)
	first = make([]*core.Record, boards)
	for i := range boardIDs {
		board := core.NewRecord(boardCol)
		board.Set("title", fmt.Sprintf("Board %d", i))
		if err := app.Save(board); err != nil {
			tb.Fatal(err)
		}
		boardIDs[i] = board.Id
		for j := range rows {
			entry := core.NewRecord(entryCol)
			entry.Set("board", board.Id)
			entry.Set("name", fmt.Sprintf("player %d", j))
			entry.Set("score", rows-j)
			entry.Set("position", j)
			if err := app.Save(entry); err != nil {
				tb.Fatal(err)
			}
			if j == 0 {
				first[i] = entry
			}
		}
	}

	cfg := Config{
		Pages: fstest.MapFS{"b/{id}.tmpl": {Data: []byte(`{{define "title"}}Board{{end}}{{define "page"}}{{range .Live.board}}<h1 data-key="{{.id}}">{{.title}}</h1>{{end}}<ol>{{range .Live.entries}}<li data-key="{{.id}}">{{.name}} {{.score}}</li>{{end}}</ol>{{end}}`)}},
		Live: Queries{
			"board":   Query("bench_boards").Filter("id = {:id}"),
			"entries": Query("bench_entries").Filter("board = {:id}").Sort("-score,position"),
		},
	}
	router, err := apis.NewRouter(app)
	if err != nil {
		tb.Fatal(err)
	}
	s, err := newServer(app, cfg.withDefaults())
	if err != nil {
		tb.Fatal(err)
	}
	if err := s.bindRoutes(&core.ServeEvent{App: app, Router: router}); err != nil {
		tb.Fatal(err)
	}
	s.bindHooks()
	mux, err := router.BuildMux()
	if err != nil {
		tb.Fatal(err)
	}
	srv = httptest.NewServer(mux)
	tb.Cleanup(srv.Close)
	return app, srv, boardIDs, first
}

// cpuTime is the CPU time this process has used, in user and system mode.
func cpuTime(b *testing.B) time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		b.Fatal(err)
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
