package backup

import (
	"errors"
	"testing"
	"time"
)

func TestChoose(t *testing.T) {
	day := func(d float64) time.Time {
		return time.Unix(1_800_000_000, 0).Add(time.Duration(d * 24 * float64(time.Hour)))
	}
	first := Place{ID: "first", From: day(0), To: day(3)}
	second := Place{ID: "second", From: day(4), To: day(9)} // on a new server
	trial := Place{ID: "trial", From: day(5), To: day(5.5)}
	for _, p := range []*Place{&first, &second, &trial} {
		p.Seen = p.To
	}
	// The real server had no change since the trial started, and runs.
	idle := Place{ID: "idle", From: day(0), To: day(4), Seen: day(9)}
	bad := Place{ID: "bad", To: day(20), Seen: day(20), Err: errors.New("no place.json")}
	next := Place{ID: "next", From: day(9).Add(-time.Minute), To: day(12), Seen: day(12), After: "second"} // the storage's clock is ahead
	for name, c := range map[string]struct {
		places []Place
		from   string
		at     time.Time
		want   string // "?" for a question
	}{
		"none":                       {want: ""},
		"the newest":                 {places: []Place{second, first}, want: "second"},
		"before all":                 {places: []Place{second, first}, at: day(-1), want: ""},
		"the past":                   {places: []Place{second, first}, at: day(2), want: "first"},
		"between two":                {places: []Place{second, first}, at: day(3.5), want: "first"},
		"beside a trial":             {places: []Place{second, trial, first}, want: "?"},
		"before the trial":           {places: []Place{second, trial, first}, at: day(4.5), want: "second"},
		"beside an idle server":      {places: []Place{trial, idle}, want: "?"},
		"with a bad one":             {places: []Place{bad, second, first}, want: "second"},
		"the bad one":                {places: []Place{bad, second}, from: "bad", want: "bad"},
		"named":                      {places: []Place{second, trial, first}, from: "second", want: "second"},
		"goes on from the other one": {places: []Place{next, second}, want: "next"},
		"a small overlap":            {places: []Place{{ID: "next", From: next.From, To: next.To, Seen: next.Seen}, second}, want: "?"},
	} {
		p, err := choose(c.places, c.from, c.at)
		var several *AmbiguousError
		switch {
		case c.want == "?":
			if !errors.As(err, &several) || len(several.Places) != 2 {
				t.Errorf("%s: %v, %v, want a question", name, p, err)
			}
		case c.want == "":
			if !errors.Is(err, ErrNoBackup) {
				t.Errorf("%s: %v, %v, want no copy", name, p, err)
			}
		case err != nil || p.ID != c.want:
			t.Errorf("%s: %v, %v, want %s", name, p, err, c.want)
		}
	}
}
