package lvtpb

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/livetemplate/livetemplate"
)

type rowsState struct {
	State
	Rows []note
}

type rowsPage struct {
	PageOf[rowsState]
	how []finder
}

func (c *rowsPage) Mount(s rowsState, ctx *livetemplate.Context) (_ rowsState, err error) {
	s.Rows, err = notes.Find(ctx, c.how...)
	return s, err
}

// BenchmarkTypedFind500x100: 100 users have a page with 500 rows open, and
// one row changes. "live" shows them as .Live, and "find" through the store.
// With "all", each user sees the row, and with "one" only one user does. It
// reports the time until each of these pages has the change, and the queries
// and the CPU time of the change.
//
// Core runs Mount of a page at most each 100 ms, so between two changes the
// benchmark waits, off the clock.
func BenchmarkTypedFind500x100(b *testing.B) {
	for _, order := range []string{"unsorted", "sorted"} {
		for _, sees := range []string{"all", "one"} {
			for _, how := range []string{"live", "find"} {
				b.Run(order+"/"+sees+"/"+how, func(b *testing.B) { find500x100(b, order == "sorted", sees == "all", how == "live") })
			}
		}
	}
}

func find500x100(b *testing.B, sorted, all, live bool) {
	const pages, rows = 100, 500
	ctrl := &rowsPage{}
	query := Query("notes")
	if sorted {
		ctrl.how, query = []finder{notes.List.Up()}, query.Sort("list")
	}
	srv := newBoardServer(b, "users", func(cfg *Config) {
		cfg.Pages = fstest.MapFS{
			"find.tmpl": {Data: []byte(`{{define "title"}}F{{end}}{{define "page"}}<ul>{{range .Rows}}<li data-key="{{.ID}}">{{.Title}}</li>{{end}}</ul>{{end}}`)},
			"live.tmpl": {Data: []byte(`{{define "title"}}L{{end}}{{define "page"}}<ul>{{range .Live.board}}<li data-key="{{.id}}">{{.title}}</li>{{end}}</ul>{{end}}`)},
		}
		cfg.Live = Queries{"board": query}
		cfg.Controllers = map[string]any{"find": ctrl}
	})
	srv.addNotes(b)
	rule := ownRows
	if all {
		rule = "@request.auth.id != ''"
	}
	srv.setRule(b, rule)
	var changes []*core.Record
	var tokens []string
	for range pages {
		user, token := srv.user(b)
		tokens = append(tokens, token)
		if len(changes) > 0 && all {
			continue
		}
		err := srv.app.RunInTransaction(func(tx core.App) error {
			for i := range rows {
				_, err := tx.DB().Insert("notes", dbx.Params{"id": security.RandomString(15), "title": fmt.Sprint("t", i), "list": fmt.Sprintf("%04d", i), "owner": user.Id}).Execute()
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			b.Fatal(err)
		}
		rec, err := srv.app.FindFirstRecordByFilter("notes", "owner = {:o} && title = 't250'", dbx.Params{"o": user.Id})
		if err != nil {
			b.Fatal(err)
		}
		changes = append(changes, rec)
	}
	page := "find"
	if live {
		page = "live"
	}
	type change struct {
		token []byte
		seen  sync.WaitGroup
	}
	var current atomic.Pointer[change]
	var frames atomic.Int64
	for _, token := range tokens {
		p := srv.openAt(b, page, token)
		go func() {
			var last *change
			for frame := range p.frames {
				frames.Add(1)
				if ch := current.Load(); ch != nil && ch != last && bytes.Contains(frame, ch.token) {
					last = ch
					ch.seen.Done()
				}
			}
		}()
	}
	for last := int64(-1); last != frames.Load(); time.Sleep(500 * time.Millisecond) {
		last = frames.Load()
	}
	var queries atomic.Int64
	if db, ok := srv.app.ConcurrentDB().(*dbx.DB); ok {
		db.QueryLogFunc = func(context.Context, time.Duration, string, *sql.Rows, error) { queries.Add(1) }
		defer func() { db.QueryLogFunc = nil }()
	}
	before := cpuTime(b)
	b.ResetTimer()
	for i := range b.N {
		ch := &change{token: fmt.Appendf(nil, "v%07d", i)}
		ch.seen.Add(pages)
		if !all {
			ch.seen.Add(1 - pages)
		}
		current.Store(ch)
		rec := changes[i%len(changes)]
		rec.Set("title", string(ch.token))
		if err := srv.app.Save(rec); err != nil {
			b.Fatal(err)
		}
		ch.seen.Wait()
		b.StopTimer()
		time.Sleep(400 * time.Millisecond)
		b.StartTimer()
	}
	b.StopTimer()
	n := float64(b.N)
	b.ReportMetric(float64(queries.Load())/n, "queries/change")
	b.ReportMetric(float64((cpuTime(b)-before).Microseconds())/1000/n, "cpu-ms/change")
}
