package lvtpb

import (
	"bytes"
	"encoding/json"
	"math"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
)

// savedFields says what an update changed in the database.
type savedFields struct {
	names map[string]bool
	any   bool // it is not known, so each field counts
}

// updates finds what each update changes. The record of an update does not
// know: its Original is as it was when somebody loaded it, and this can be
// before a different update.
type updates struct {
	mu sync.Mutex
	// running has the updates of a record that write now, by collection and id.
	running map[string]*sameRecord
	// done has the updates whose hooks after the commit still come.
	done map[*core.Record]*doneUpdate
}

type sameRecord struct {
	n       int
	overlap bool // two at the same time: neither can know what it changes
}

type doneUpdate struct {
	savedFields
	n int // of updates with this record, in a transaction
}

// bindUpdates reads the record before each update that can concern a list,
// and compares.
func (s *server) bindUpdates() {
	s.app.OnModelUpdateExecute().Bind(&hook.Handler[*core.ModelEvent]{
		Priority: math.MaxInt, // the last one before the write
		Func: func(e *core.ModelEvent) error {
			rec := recordOf(e.Model)
			if rec == nil || !s.live.reading(rec.Collection().Id) {
				return e.Next()
			}
			key := rec.Collection().Id + "/" + rec.Id
			same := s.updates.begin(key)
			var before map[string]any
			old, err := e.App.FindRecordById(rec.Collection(), rec.Id)
			if err == nil {
				before, err = old.DBExport(e.App)
			}
			saved := savedFields{any: err != nil}
			err = e.Next()
			if err == nil && !saved.any {
				saved = compare(before, rec, e.App)
			}
			s.updates.end(key, same, rec, saved, err == nil)
			return err
		},
	})
	s.app.OnModelAfterUpdateError().Bind(&hook.Handler[*core.ModelErrorEvent]{
		Priority: math.MinInt, // a hook of the app can end the others
		Func: func(e *core.ModelErrorEvent) error {
			if rec := recordOf(e.Model); rec != nil {
				s.updates.take(rec)
			}
			return e.Next()
		},
	})
}

// compare returns the fields that the update of rec wrote with a value that
// before does not have.
func compare(before map[string]any, rec *core.Record, app core.App) savedFields {
	after, err := rec.DBExport(app)
	if err != nil {
		return savedFields{any: true}
	}
	saved := savedFields{names: map[string]bool{}}
	for name, value := range after {
		was, err1 := json.Marshal(before[name])
		is, err2 := json.Marshal(value)
		if err1 != nil || err2 != nil || !bytes.Equal(was, is) {
			saved.names[name] = true
		}
	}
	return saved
}

func (u *updates) begin(key string) *sameRecord {
	u.mu.Lock()
	defer u.mu.Unlock()
	same := u.running[key]
	if same == nil {
		same = &sameRecord{}
		if u.running == nil {
			u.running = map[string]*sameRecord{}
		}
		u.running[key] = same
	}
	same.n++
	same.overlap = same.overlap || same.n > 1
	return same
}

func (u *updates) end(key string, same *sameRecord, rec *core.Record, saved savedFields, ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if same.n--; same.n == 0 {
		delete(u.running, key)
	}
	if !ok {
		return
	}
	if u.done == nil {
		u.done = map[*core.Record]*doneUpdate{}
	}
	done := u.done[rec]
	if done == nil {
		done = &doneUpdate{savedFields: savedFields{names: map[string]bool{}}}
		u.done[rec] = done
	}
	done.n++
	done.any = done.any || saved.any || same.overlap
	for name := range saved.names {
		done.names[name] = true
	}
}

// take returns what the updates with rec changed, once for each of them. An
// update that no list concerned before it began has no answer, and then each
// field counts.
func (u *updates) take(rec *core.Record) *savedFields {
	u.mu.Lock()
	defer u.mu.Unlock()
	done := u.done[rec]
	if done == nil {
		return &savedFields{any: true}
	}
	if done.n--; done.n == 0 {
		delete(u.done, rec)
	}
	return &done.savedFields
}
