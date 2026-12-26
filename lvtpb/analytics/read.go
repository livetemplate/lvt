package analytics

import (
	"errors"
	"log/slog"
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Few is the number of views from which on the dashboard shows the number of a
// page or a source. Below it, it shows "under 5". The sum stays exact, so the
// number of a single rare page can still be worked out.
const Few = 5

// Report has the numbers of a period that ends today.
type Report struct {
	// Views are all page views, and Before those of the period of the same
	// length before it. HasBefore is false when the numbers do not go back
	// that far.
	Views, Before int
	HasBefore     bool
	// Days are the views of each day, the oldest first.
	Days []Day
	// Pages, Results and Sources have the names of Config that were counted,
	// in its order. The name of a page is its route, such as "/{shop}/menu".
	Pages, Results, Sources []Number
}

// Day is one day.
type Day struct {
	Date  time.Time
	Views int
}

// Number is how often something was counted.
type Number struct {
	Name string
	N    int
}

// Read reads the numbers of the last days for site, or for the app itself
// when site is nil. The counts of the last minute are in it, except in a
// transaction.
func Read(app core.App, site *core.Record, days int) (Report, error) {
	k := of(app)
	if k == nil {
		return Report{}, errors.New("analytics: Register was not called")
	}
	// In a transaction, the caller holds the one connection that writes.
	if !app.IsTransactional() {
		if err := k.save(); err != nil {
			app.Logger().Error("analytics: save the counts", slog.String("error", err.Error()))
		}
	}
	days = max(days, 1)
	y, m, d := k.now().In(k.cfg.Zone).Date()
	// Noon in UTC: adding days never meets a change of the clock.
	today := time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
	first, before := today.AddDate(0, 0, 1-days), today.AddDate(0, 0, 1-2*days)
	where := dbx.HashExp{}
	if p := k.cfg.Site.Param; p != "" {
		where[p] = ""
		if site != nil {
			where[p] = site.Id
		}
	}
	var rows []row
	err := app.DB().Select("day", "views", "pages", "results", "sources").From(Collection).Where(where).
		AndWhere(dbx.NewExp("[[day]] >= {:from} AND [[day]] <= {:to}", dbx.Params{"from": before.Format(dayFormat), "to": today.Format(dayFormat)})).All(&rows)
	if err != nil {
		return Report{}, err
	}
	var oldest string
	if err := app.DB().Select("COALESCE(MIN([[day]]), '')").From(Collection).Where(where).Row(&oldest); err != nil {
		return Report{}, err
	}
	r := Report{HasBefore: oldest != "" && oldest <= before.Format(dayFormat)}
	all, views := newCounts(), map[string]int{}
	for _, row := range rows {
		if row.Day < first.Format(dayFormat) {
			r.Before += row.Views
			continue
		}
		views[row.Day] = row.Views
		all.join(&counts{row.Views, row.Pages, row.Results, row.Sources})
	}
	for day := first; !day.After(today); day = day.AddDate(0, 0, 1) {
		r.Days = append(r.Days, Day{day, views[day.Format(dayFormat)]})
	}
	r.Views = all.views
	r.Pages, r.Results, r.Sources = numbers(k.routes, all.pages), numbers(k.cfg.Results, all.results), numbers(k.cfg.Sources, all.sources)
	slices.SortStableFunc(r.Pages, func(a, b Number) int { return b.N - a.N })
	return r, nil
}

func numbers(names []string, from map[string]int) (list []Number) {
	for _, name := range names {
		if n := from[name]; n > 0 {
			list = append(list, Number{name, n})
		}
	}
	return list
}
