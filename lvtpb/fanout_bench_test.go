package lvtpb

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/gorilla/websocket"
)

// BenchmarkLive_Fanout100: one record change reaches 100 open pages, each
// signed in as a different user. It reports the time until every page has
// its frame, the SQL queries per change, and the goroutines still running
// after all pages close (R1).
func BenchmarkLive_Fanout100(b *testing.B) {
	const pages = 100
	app, err := tests.NewTestApp()
	if err != nil {
		b.Fatal(err)
	}
	defer app.Cleanup()

	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		b.Fatal(err)
	}
	tasks := core.NewBaseCollection("bench_tasks")
	tasks.ListRule = types.Pointer("@request.auth.id != ''")
	tasks.Fields.Add(&core.TextField{Name: "title"})
	if err := app.Save(tasks); err != nil {
		b.Fatal(err)
	}
	task := core.NewRecord(tasks)
	task.Set("title", "v0")
	if err := app.Save(task); err != nil {
		b.Fatal(err)
	}

	router, err := apis.NewRouter(app)
	if err != nil {
		b.Fatal(err)
	}
	s, err := newServer(app, Config{}.withDefaults())
	if err != nil {
		b.Fatal(err)
	}
	s.bindRoutes(&core.ServeEvent{App: app, Router: router})
	mux, err := router.BuildMux()
	if err != nil {
		b.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Build the page's handler first: its own background goroutines live as
	// long as the app, so they are not counted as leaks.
	if _, err := s.handler("collection:bench_tasks", "collection", &pageController{s: s, collection: "bench_tasks"}); err != nil {
		b.Fatal(err)
	}
	baseline := runtime.NumGoroutine()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/bench_tasks"
	conns := make([]*websocket.Conn, pages)
	for i := range conns {
		u := core.NewRecord(users)
		u.SetEmail(fmt.Sprintf("bench%d@example.com", i))
		u.SetPassword("1234567890")
		if err := app.Save(u); err != nil {
			b.Fatal(err)
		}
		token, err := u.NewAuthToken()
		if err != nil {
			b.Fatal(err)
		}
		hdr := http.Header{"Cookie": {"pb_auth=" + token}}
		c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			b.Fatal(err)
		}
		if _, _, err := c.ReadMessage(); err != nil {
			b.Fatal(err)
		}
		conns[i] = c
	}

	var queries atomic.Int64
	if db, ok := app.ConcurrentDB().(*dbx.DB); ok {
		db.QueryLogFunc = func(context.Context, time.Duration, string, *sql.Rows, error) { queries.Add(1) }
		defer func() { db.QueryLogFunc = nil }()
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var wg sync.WaitGroup
		wg.Add(pages)
		for _, c := range conns {
			go func(c *websocket.Conn) {
				defer wg.Done()
				_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
				if _, _, err := c.ReadMessage(); err != nil {
					b.Error(err)
				}
			}(c)
		}
		task.Set("title", fmt.Sprintf("v%d", i+1))
		if err := app.Save(task); err != nil {
			b.Fatal(err)
		}
		wg.Wait()
	}
	b.StopTimer()
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/change")

	for _, c := range conns {
		_ = c.Close()
	}
	leaked := 0
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if leaked = runtime.NumGoroutine() - baseline; leaked <= 0 {
			break
		}
	}
	b.ReportMetric(float64(max(leaked, 0)), "goroutines-after-close")
	if n := len(app.SubscriptionsBroker().Clients()); n != 0 {
		b.Errorf("%d broker clients still registered after close", n)
	}
}
