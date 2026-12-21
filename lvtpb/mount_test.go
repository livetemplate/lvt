package lvtpb

import (
	"net/http"
	"testing"
)

func TestServerMount_NoHook(t *testing.T) {
	s := &server{}
	st := s.mount(State{}, nil)
	if st.Live != nil {
		t.Fatalf("with no hook, mount changed the State: %+v", st)
	}
}

func TestServerMount_NilLive(t *testing.T) {
	var got *http.Request
	s := &server{cfg: Config{Mount: func(st State, r *http.Request) State {
		got = r
		st.Live["hook"] = []Row{{"ok": true}}
		return st
	}}}
	st := s.mount(State{}, nil)
	if got != nil {
		t.Fatalf("hook got request %v, want nil", got)
	}
	if len(st.Live["hook"]) != 1 {
		t.Fatalf("the hook's rows are missing: %+v", st.Live)
	}
}
