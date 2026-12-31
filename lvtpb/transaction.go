package lvtpb

import (
	"net/http"
	"runtime"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
)

// checkTransaction gives an error if the caller runs in app.RunInTransaction.
// A write of a page would then wait for the only connection that writes, which
// the transaction holds until its function returns. So neither would end. A
// goroutine that the function starts is not seen.
func (s *server) checkTransaction() error {
	db, ok := s.app.NonconcurrentDB().(*dbx.DB)
	if ok && db.DB().Stats().InUse == 0 || !inTransaction() {
		return nil
	}
	s.app.Logger().Error("lvtpb: a page cannot write inside app.RunInTransaction. Write there with the app that the function gets, or call the page's write before or after it")
	return &WriteError{Status: http.StatusInternalServerError, Message: "Nothing was saved. The server log says why.", Detail: "a page write inside app.RunInTransaction"}
}

// inTransaction reads the stack, because PocketBase says nowhere that a
// transaction runs.
func inTransaction() bool {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(2, pcs)
	for n == len(pcs) {
		pcs = make([]uintptr, 2*len(pcs))
		n = runtime.Callers(2, pcs)
	}
	open := false
	for frames := runtime.CallersFrames(pcs[:n]); ; {
		frame, more := frames.Next()
		switch {
		case strings.HasSuffix(frame.Function, "/dbx.(*DB).Transactional"):
			open = true
		case strings.HasSuffix(frame.Function, "/core.(*BaseApp).AuxRunInTransaction"):
			open = false // of the database for the logs
		case open && strings.HasSuffix(frame.Function, "/core.(*BaseApp).RunInTransaction"):
			return true
		}
		if !more {
			return false
		}
	}
}
