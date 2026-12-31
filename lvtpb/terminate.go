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
// to end.
const closeTime = 30 * time.Second

// bindTerminate closes the pages before everything else ends. PocketBase stops
// its server with the priority -9999, waits only 1 second for it, and does not
// wait for WebSockets. Then lvtpb/analytics and lvtpb/backup store their last
// data, and the database closes.
func (s *server) bindTerminate() {
	s.app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Id: "lvtpbPages", Priority: math.MinInt, Func: func(e *core.TerminateEvent) error {
		ctx, cancel := context.WithTimeout(context.Background(), closeTime)
		defer cancel()
		s.shutdownPages(ctx)
		return e.Next()
	}})
}

// shutdownPages closes the WebSockets of all pages and waits until their actions
// end. An action can open a page of a collection, so it does not hold s.mu.
func (s *server) shutdownPages(ctx context.Context) {
	s.mu.Lock()
	s.closing = true
	handlers := slices.Collect(maps.Values(s.handlers))
	s.mu.Unlock()
	var all sync.WaitGroup
	for _, h := range handlers {
		all.Go(func() {
			if err := h.Shutdown(ctx); err != nil {
				s.app.Logger().Error("lvtpb: actions still ran at the end of the time", slog.String("error", err.Error()))
			}
		})
	}
	all.Wait()

	done := make(chan struct{})
	go func() {
		s.forms.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// countForm lets shutdownPages wait for the action of r, until the caller calls
// done. A new page load or a WebSocket has no action that could be cut.
func (s *server) countForm(r *http.Request) (done func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return func() {}
	}
	s.forms.Add(1)
	return s.forms.Done
}
