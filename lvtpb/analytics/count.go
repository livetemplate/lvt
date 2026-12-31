package analytics

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"zgo.at/isbot"
)

// count counts the request when it is a page view.
//
// It reads the browser's name to leave out programs, and keeps nothing of it.
// Of the address it keeps the page's pattern, such as /{shop}/orders/{order}:
// the rest can be the secret of one person.
func (k *counter) count(e *core.RequestEvent) error {
	if !asksForPage(e.Request) {
		return e.Next()
	}
	// lvtpb takes secrets out of the address while the page runs.
	query := e.Request.URL.RawQuery
	if err := e.Next(); err != nil {
		return err
	}
	// The request now has the pattern and the parameters of its page.
	page := e.Request.Pattern
	if _, p, ok := strings.Cut(page, " "); ok {
		page = p // without the method
	}
	page = strings.TrimSuffix(page, "{$}")
	if !k.pages[page] {
		return nil
	}
	status := e.Status()
	moved := status == http.StatusFound || status == http.StatusSeeOther || status == http.StatusTemporaryRedirect
	via := k.source(e, query, moved)
	if status != http.StatusOK && (!moved || via == "") {
		return nil
	}
	if k.cfg.Skip != nil {
		now := e.Request.URL.RawQuery
		e.Request.URL.RawQuery = query
		skip := k.cfg.Skip(e, k.user(e.Request))
		e.Request.URL.RawQuery = now
		if skip {
			return nil
		}
	}
	at := key{day: k.today()}
	if p := k.cfg.Site.Param; p != "" {
		if name := e.Request.PathValue(p); name != "" {
			if at.site = k.siteOf(name); at.site == "" {
				return nil // a name that somebody made up
			}
		}
	}
	k.add(at, func(c *counts) {
		if !moved {
			c.views++
			c.pages[page]++
		}
		if via != "" {
			c.sources[via]++
		}
	})
	return nil
}

// source is the mark in the address of somebody who arrives, or "". The mark
// stays in the address, so a form or the language switch sends it again, but
// then the browser says that it comes from this same site.
//
// A page can send its visitor on, for example to the order they have. The mark
// counts there when the next address still has it, and here when not.
func (k *counter) source(e *core.RequestEvent, query string, moved bool) string {
	values, _ := url.ParseQuery(query)
	via := values.Get(sourceParam)
	h := e.Request.Header
	if !slices.Contains(k.cfg.Sources, via) || h.Get("Sec-Fetch-Site") == "same-origin" || pressed(h) {
		return ""
	}
	if moved {
		if to, err := e.Request.URL.Parse(e.Response.Header().Get("Location")); err == nil && to.Query().Get(sourceParam) == via {
			return ""
		}
	}
	return via
}

// user is who the cookie of lvtpb signs in, or nil.
func (k *counter) user(r *http.Request) *core.Record {
	c, err := r.Cookie(k.cookie)
	if err != nil {
		return nil
	}
	rec, err := k.app.FindAuthRecordByToken(c.Value, core.TokenTypeAuth)
	if err != nil {
		return nil
	}
	if name := rec.Collection().Name; name != k.users && (k.guests == "" || name != k.guests) {
		return nil
	}
	return rec
}

// asksForPage says whether a person's browser asks for a page now.
func asksForPage(r *http.Request) bool {
	h := r.Header
	return r.Method == http.MethodGet && h.Get("Upgrade") == "" &&
		strings.Contains(h.Get("Accept"), "text/html") &&
		(pressed(h) || !aheadOfTime(h)) && !isbot.Is(isbot.UserAgent(h.Get("User-Agent")))
}

// pressed says whether the user pressed the mouse button on a link of the page. The client of
// LiveTemplate lets the browser fetch the page then, and no request comes at the click.
func pressed(h http.Header) bool {
	return h.Get("Sec-Purpose") == "prefetch" && strings.Contains(h.Get("Sec-Speculation-Tags"), `"lvt"`)
}

// aheadOfTime says whether the browser loads the page in case it is needed.
func aheadOfTime(h http.Header) bool {
	for _, name := range []string{"Sec-Purpose", "Purpose", "X-Purpose", "X-Moz"} {
		if v := strings.ToLower(h.Get(name)); strings.Contains(v, "prefetch") || strings.Contains(v, "preview") {
			return true
		}
	}
	return false
}
