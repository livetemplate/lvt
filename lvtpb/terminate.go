package lvtpb

import (
	"context"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
)

// closeTime is how long the actions of the pages can run on after the signal
// to end. An action over HTTP can start until all pages are closed, so it gets
// formTime more.
const (
	closeTime = 30 * time.Second
	formTime  = 5 * time.Second
)

// bindTerminate closes the pages before everything else ends. PocketBase stops
// its server with the priority -9999, waits only 1 second for it, and does not
// wait for WebSockets. Then lvtpb/analytics and lvtpb/backup store their last
// data, and the database closes.
func (s *server) bindTerminate() {
	s.app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Id: "lvtpbPages", Priority: math.MinInt, Func: func(e *core.TerminateEvent) error {
		ctx, cancel := context.WithTimeout(context.Background(), closeTime+formTime)
		defer cancel()
		s.shutdownPages(ctx)
		return e.Next()
	}})
}

// shutdownPages closes the WebSockets of all pages and waits until their actions
// end. An action can open a page of a collection, so it does not hold s.mu.
func (s *server) shutdownPages(ctx context.Context) {
	pagesCtx, cancel := context.WithTimeout(ctx, closeTime)
	defer cancel()
	s.mu.Lock()
	s.closing = true
	handlers := slices.Collect(maps.Values(s.handlers))
	s.mu.Unlock()
	var all sync.WaitGroup
	for _, h := range handlers {
		all.Go(func() {
			if err := h.Shutdown(pagesCtx); err != nil {
				s.app.Logger().Error("lvtpb: actions still ran at the end of the time", slog.String("error", err.Error()))
			}
		})
	}
	all.Wait()

	for s.forms.Load() > 0 && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
}

// countForm lets shutdownPages wait for the action of r, until the caller calls
// done. A new page load or a WebSocket has no action that could be cut.
func (s *server) countForm(r *http.Request) (done func()) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return func() {}
	}
	s.forms.Add(1)
	return func() { s.forms.Add(-1) }
}
