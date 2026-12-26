package analytics

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/lvtpb"
)

//go:embed page
var own embed.FS

// addPages adds the dashboard to cfg: its pages, their controllers and texts.
func (k *counter) addPages(cfg *lvtpb.Config) error {
	// "/statistics" is the address of "statistics".
	k.cfg.Page, k.cfg.OwnPage = strings.Trim(k.cfg.Page, "/"), strings.Trim(k.cfg.OwnPage, "/")
	names := k.dashboards()
	if len(names) == 0 {
		return nil
	}
	if k.cfg.Allow == nil {
		return errors.New("Config.Allow must say who sees the dashboard")
	}
	block, err := own.ReadFile("page/analytics.tmpl")
	if err != nil {
		return err
	}
	pages := fstest.MapFS{}
	cfg.Controllers = maps.Clone(cfg.Controllers)
	if cfg.Controllers == nil {
		cfg.Controllers = map[string]any{}
	}
	for _, name := range names {
		if !fs.ValidPath(name) {
			return fmt.Errorf("%q cannot be the name of a page", name)
		}
		ofSite := k.cfg.Site.Param != "" && strings.Contains(name, "{"+k.cfg.Site.Param+"}")
		if strings.Contains(name, "{") && !ofSite {
			return fmt.Errorf("the page %q has a path parameter, but Config.Site.Param is %q", name, k.cfg.Site.Param)
		}
		if _, has := cfg.Controllers[name]; has {
			return fmt.Errorf("the page %q has a controller of the app", name)
		}
		// The app's own file has the frame, and {{template "analytics" .}}
		// where the numbers go.
		frame, err := readFile(cfg.Pages, name+".tmpl")
		if errors.Is(err, fs.ErrNotExist) {
			frame, err = own.ReadFile("page/page.tmpl")
		}
		if err != nil {
			return err
		}
		pages[name+".tmpl"] = &fstest.MapFile{Data: slices.Concat(frame, block)}
		d := &dashboard{k: k, site: ofSite}
		cfg.Controllers[name], k.pagesOf = d, append(k.pagesOf, d)
	}
	cfg.Pages = layers{pages, cfg.Pages}
	cfg.Locales, err = texts(cfg.Languages, cfg.Locales)
	return err
}

// connected says whether lvtpb serves the dashboards with their controllers.
func (k *counter) connected() bool {
	return !slices.ContainsFunc(k.pagesOf, func(d *dashboard) bool { return reflect.ValueOf(d.Page).IsZero() })
}

func (k *counter) dashboards() (names []string) {
	for _, name := range []string{k.cfg.Page, k.cfg.OwnPage} {
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

func readFile(fsys fs.FS, name string) ([]byte, error) {
	if fsys == nil {
		return nil, fs.ErrNotExist
	}
	return fs.ReadFile(fsys, name)
}

// texts adds the package's texts to those of the app, which win. A language
// that the package does not speak gets the English ones, for the app to
// translate.
func texts(languages []string, app fs.FS) (fs.FS, error) {
	merged := fstest.MapFS{}
	for _, lang := range append([]string{"en", "de"}, languages...) {
		from := "en"
		if base, _, _ := strings.Cut(strings.ToLower(lang), "-"); base == "de" {
			from = "de"
		}
		if _, err := readFile(app, lang+".json"); errors.Is(err, fs.ErrNotExist) && lang != from {
			continue // lvtpb says that the file is missing
		}
		all := map[string]string{}
		data, err := own.ReadFile("page/" + from + ".json")
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &all); err != nil {
			return nil, err
		}
		if data, err = readFile(app, lang+".json"); err == nil {
			err = json.Unmarshal(data, &all)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s.json: %w", lang, err)
		}
		var out bytes.Buffer
		if err := json.NewEncoder(&out).Encode(all); err != nil {
			return nil, err
		}
		merged[lang+".json"] = &fstest.MapFile{Data: out.Bytes()}
	}
	return layers{merged, app}, nil
}

// layers serves the files of top and bottom as one tree. top wins.
type layers struct{ top, bottom fs.FS }

func (l layers) Open(name string) (fs.File, error) {
	f, err := l.top.Open(name)
	if errors.Is(err, fs.ErrNotExist) && l.bottom != nil {
		return l.bottom.Open(name)
	}
	return f, err
}

// ReadDir is what fs.WalkDir lists a folder with.
func (l layers) ReadDir(name string) ([]fs.DirEntry, error) {
	list, err := fs.ReadDir(l.top, name)
	if l.bottom == nil || err != nil && !errors.Is(err, fs.ErrNotExist) {
		return list, err
	}
	below, belowErr := fs.ReadDir(l.bottom, name)
	if belowErr != nil && (err != nil || !errors.Is(belowErr, fs.ErrNotExist)) {
		return nil, belowErr
	}
	for _, d := range below {
		if !slices.ContainsFunc(list, func(o fs.DirEntry) bool { return o.Name() == d.Name() }) {
			list = append(list, d)
		}
	}
	slices.SortFunc(list, func(a, b fs.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
	return list, nil
}

// dashboard is the page with the numbers of one site, or of the app itself.
type dashboard struct {
	lvtpb.Page
	k    *counter
	site bool // whether the page is of a site
}

// periods are the days of the dashboard's periods.
var periods = []int{7, 28, 365}

// see returns the site of the page. It is ErrNotFound for a visitor who may
// not see the numbers. It asks for the user of now: a sign-in can end while
// the page is open.
func (d *dashboard) see(st lvtpb.State, ctx *livetemplate.Context) (*core.Record, error) {
	id, _ := d.As(ctx).Me()["id"].(string)
	if id == "" || st.Guest {
		return nil, livetemplate.ErrNotFound
	}
	user, err := d.k.app.FindRecordById(d.k.users, id)
	if err != nil {
		return nil, livetemplate.ErrNotFound
	}
	var site *core.Record
	if d.site {
		s := d.k.cfg.Site
		list, err := d.k.app.FindAllRecords(s.Collection, dbx.HashExp{s.Field: st.Params[s.Param]})
		if err != nil {
			return nil, err
		}
		if len(list) != 1 {
			return nil, livetemplate.ErrNotFound
		}
		site = list[0]
	}
	if !d.k.cfg.Allow(user, site) {
		return nil, livetemplate.ErrNotFound
	}
	return site, nil
}

// Mount shows the numbers.
func (d *dashboard) Mount(st lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	st, err := d.Page.Mount(st, ctx)
	if err != nil {
		return st, err
	}
	site, err := d.see(st, ctx)
	if err != nil {
		return st, err
	}
	return d.show(st, site)
}

// AnalyticsSwitch turns the counting of a site off and on again.
func (d *dashboard) AnalyticsSwitch(st lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	site, err := d.see(st, ctx)
	if err != nil {
		return st, err
	}
	if site == nil || d.k.cfg.Site.Off == "" {
		return st, livetemplate.ErrNotFound
	}
	// What was counted until now stays.
	if err := d.k.save(); err != nil {
		d.k.app.Logger().Error("analytics: save the counts", "error", err)
	}
	site.Set(d.k.cfg.Site.Off, ctx.GetString("off") == "true")
	if err := d.k.app.Save(site); err != nil {
		return st, err
	}
	return d.show(st, site)
}

func (d *dashboard) show(st lvtpb.State, site *core.Record) (lvtpb.State, error) {
	days, _ := strconv.Atoi(st.QueryParams["days"])
	if !slices.Contains(periods, days) {
		days = periods[0]
	}
	n := days
	if days == 365 {
		// From the first day of a month, so that no bar is a cut month.
		now := d.k.now().In(d.k.cfg.Zone)
		today := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.UTC)
		n = int(today.Sub(time.Date(now.Year(), now.Month()-11, 1, 12, 0, 0, 0, time.UTC)).Hours()/24) + 1
	}
	r, err := Read(d.k.app, site, n)
	if err != nil {
		return st, err
	}
	w := words{st.Text}
	view := lvtpb.Row{
		"any": r.Views+r.Before > 0 || len(r.Results) > 0, "views": w.number(r.Views), "about": w.about(r),
		"width": chartWidth, "bars": w.bars(r.Days), "lists": d.lists(w, r),
	}
	list := []lvtpb.Row{}
	for _, n := range periods {
		key := strconv.Itoa(n)
		list = append(list, lvtpb.Row{"key": key, "href": "?days=" + key, "label": w.text["analytics_"+key], "on": n == days})
	}
	view["periods"] = list
	if off := d.k.cfg.Site.Off; off != "" && site != nil {
		view["switch"], view["off"] = true, site.GetBool(off)
	}
	// A new map: the page before may still read the old one.
	st.Live = maps.Clone(st.Live)
	if st.Live == nil {
		st.Live = map[string][]lvtpb.Row{}
	}
	st.Live["analytics_report"] = []lvtpb.Row{view}
	return st, nil
}

// lists are the groups of the app, then the pages, the other results, and
// the sources. An empty one does not show.
func (d *dashboard) lists(w words, r Report) (lists []lvtpb.Row) {
	add := func(key, title string, rows []lvtpb.Row) {
		if len(rows) > 0 {
			lists = append(lists, lvtpb.Row{"key": key, "title": title, "rows": rows})
		}
	}
	find := func(list []Number, name string) int {
		if i := slices.IndexFunc(list, func(n Number) bool { return n.Name == name }); i >= 0 {
			return list[i].N
		}
		return 0
	}
	grouped := map[string]bool{}
	for _, g := range d.k.cfg.Groups {
		var rows []lvtpb.Row
		for _, page := range g.Pages {
			if n := find(r.Pages, route(page)); n > 0 {
				rows = append(rows, lvtpb.Row{"key": route(page), "label": strings.ReplaceAll(w.text["analytics_opened"], "{page}", w.name(route(page))), "n": w.few(n)})
			}
		}
		for _, result := range g.Results {
			grouped[result] = true
			if n := find(r.Results, result); n > 0 {
				rows = append(rows, lvtpb.Row{"key": result, "label": w.name(result), "n": w.number(n)})
			}
		}
		add("group-"+g.Name, w.name(g.Name), rows)
	}
	var results, pages, sources []lvtpb.Row
	for _, n := range r.Results {
		if !grouped[n.Name] {
			results = append(results, lvtpb.Row{"key": n.Name, "label": w.name(n.Name), "n": w.number(n.N)})
		}
	}
	for _, n := range r.Pages {
		pages = append(pages, lvtpb.Row{"key": n.Name, "label": w.name(n.Name), "n": w.few(n.N)})
	}
	for _, n := range r.Sources {
		sources = append(sources, lvtpb.Row{"key": n.Name, "label": w.name(n.Name), "n": w.few(n.N)})
	}
	add("results", w.text["analytics_results"], results)
	add("pages", w.text["analytics_pages"], pages)
	add("sources", w.text["analytics_sources"], sources)
	return lists
}

// words writes in the language of the page.
type words struct{ text map[string]string }

// name is the app's text for the name of a page, a result, a source or a
// group: the message "analytics:<name>", or the name itself.
func (w words) name(name string) string {
	return cmp.Or(w.text["analytics:"+name], name)
}

func (w words) number(n int) string {
	digits := strconv.Itoa(n)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + w.text["analytics_thousands"] + digits[i:]
	}
	return digits
}

// few shows a number below Few only as "under 5".
func (w words) few(n int) string {
	if n < Few {
		return strings.ReplaceAll(w.text["analytics_few"], "{n}", strconv.Itoa(Few))
	}
	return w.number(n)
}

// about is the line below the sum, such as "page views, 23 more than in the
// period before".
func (w words) about(r Report) string {
	unit := w.text["analytics_views"]
	if r.Views == 1 {
		unit = w.text["analytics_view"]
	}
	if !r.HasBefore {
		return unit
	}
	key, n := "analytics_same", r.Views-r.Before
	if n > 0 {
		key = "analytics_more"
	} else if n < 0 {
		key, n = "analytics_less", -n
	}
	return unit + ", " + strings.ReplaceAll(w.text[key], "{n}", w.number(n))
}

const (
	chartWidth = 360
	chartTop   = 104 // the height of the highest bar
	base       = 108
)

// bars are one for each day, or for each month of a long period.
func (w words) bars(days []Day) []lvtpb.Row {
	type bar struct {
		key, label, name string
		n                int
	}
	var bars []bar
	months, weekdays := strings.Fields(w.text["analytics_months"]), strings.Fields(w.text["analytics_weekdays"])
	for i, d := range days {
		if len(days) > 31 {
			key := d.Date.Format("2006-01")
			if len(bars) == 0 || bars[len(bars)-1].key != key {
				month := at(months, int(d.Date.Month())-1)
				bars = append(bars, bar{key: key, label: month, name: month + " " + d.Date.Format("2006")})
			}
			bars[len(bars)-1].n += d.Views
			continue
		}
		date := d.Date.Format(w.text["analytics_date"])
		b := bar{key: d.Date.Format(dayFormat), name: at(weekdays, int(d.Date.Weekday())) + " " + date, n: d.Views}
		if len(days) <= 7 {
			b.label = at(weekdays, int(d.Date.Weekday()))
		} else if (len(days)-1-i)%7 == 0 {
			b.label = date
		}
		bars = append(bars, b)
	}
	high := 1
	for _, b := range bars {
		high = max(high, b.n)
	}
	rows := make([]lvtpb.Row, len(bars))
	each := float64(chartWidth) / float64(len(bars))
	short := func(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) }
	for i, b := range bars {
		h := float64(b.n) / float64(high) * chartTop
		rows[i] = lvtpb.Row{
			"key": b.key, "label": b.label, "name": b.name, "n": w.number(b.n),
			"x": short(float64(i)*each + each*0.08), "w": short(each * 0.84), "mid": short((float64(i) + 0.5) * each),
			"y": short(base - h), "h": short(h),
		}
	}
	return rows
}

func at(list []string, i int) string {
	if i < len(list) {
		return list[i]
	}
	return strconv.Itoa(i + 1)
}

// refresh shows new numbers on the open dashboards.
func (k *counter) refresh() {
	for _, name := range k.dashboards() {
		if err := lvtpb.Remount(k.app, name); err != nil {
			k.app.Logger().Warn("analytics: refresh the dashboard", "error", err)
		}
	}
}
