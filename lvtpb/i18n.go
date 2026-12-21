package lvtpb

import (
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// Pages speak the visitor's language when Config.Languages names more than
// one. The text of a page is .Text, a map of messages:
//
//	<h1>{{.Text.welcome}}</h1>
//	<p>{{index .Text .status}}</p>   (a key held in a field)
//
// Each language has a file <lang>.json in Config.Locales, a flat object of
// keys and texts. lvtpb's own pages bring English and German; an app's
// file adds keys and can replace lvtpb's. A key missing in a language shows
// the default language's text, then the key itself.
//
// The language is the visitor's choice from the switch in the layout (a
// cookie), else the most wanted of Accept-Language that Config.Languages
// has (a region tag such as de-CH matches de), else the first of
// Config.Languages. A language with no messages file is an error at
// start. The switch is a plain form that posts to /lang, so it works with
// JavaScript off. The lang cookie is set only when the visitor presses the
// switch, to keep the choice they asked for.
//
// lvtpb's messages from Go, such as "Wrong email or password.", are keyed
// by their English text, so a language file translates them by that text.
// They are translated before they become flashes, so a layout's FlashTag
// shows them in the page language.

//go:embed locales/*.json
var builtinLocales embed.FS

// langCookie holds the visitor's choice from the language switch.
const langCookie = "lang"

// loadMessages builds the messages of each language: lvtpb's own, then the
// app's on top, then the default language's for any key still missing, then
// lvtpb's English.
func loadMessages(languages []string, app fs.FS) (map[string]map[string]string, error) {
	own, err := fs.Sub(builtinLocales, "locales")
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]string{}
	for _, lang := range languages {
		if lang == "" {
			return nil, errors.New("lvtpb: Config.Languages has an empty entry")
		}
		if _, dup := out[lang]; dup {
			return nil, fmt.Errorf("lvtpb: Config.Languages names %q twice", lang)
		}
		m := map[string]string{}
		found := false
		for _, src := range []fs.FS{own, app} {
			if src == nil {
				continue
			}
			b, err := fs.ReadFile(src, lang+".json")
			if errors.Is(err, fs.ErrNotExist) {
				continue // a language need not have a file in both
			}
			if err != nil {
				return nil, fmt.Errorf("lvtpb: %s.json: %w", lang, err)
			}
			if err := json.Unmarshal(b, &m); err != nil {
				return nil, fmt.Errorf("lvtpb: %s.json: %w", lang, err)
			}
			found = true
		}
		if !found {
			return nil, fmt.Errorf("lvtpb: Config.Languages names %q, but Config.Locales has no %s.json", lang, lang)
		}
		out[lang] = m
	}
	english := map[string]string{}
	b, err := fs.ReadFile(own, "en.json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &english); err != nil {
		return nil, fmt.Errorf("lvtpb: en.json: %w", err)
	}
	def := out[languages[0]]
	for _, fallback := range []map[string]string{def, english} {
		for _, m := range out {
			for k, v := range fallback {
				if _, ok := m[k]; !ok {
					m[k] = v
				}
			}
		}
	}
	return out, nil
}

// language is the page language of r: the switch's cookie, then
// Accept-Language, then the default.
func (s *server) language(r *http.Request) string {
	langs := s.cfg.Languages
	if r == nil {
		return langs[0]
	}
	if c := requestCookie(r, langCookie); s.speaks(c) {
		return c
	}
	for _, tag := range acceptedLanguages(r.Header.Get("Accept-Language")) {
		if s.speaks(tag) {
			return tag
		}
		if base, _, _ := strings.Cut(tag, "-"); s.speaks(base) {
			return base
		}
	}
	return langs[0]
}

// acceptedLanguages are the tags of an Accept-Language header, lowercased,
// the most wanted first by their q values; tags with q=0 are left out.
func acceptedLanguages(header string) []string {
	type tag struct {
		name string
		q    float64
	}
	var tags []tag
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(part, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		q := 1.0
		if v, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || math.IsNaN(f) {
				continue // a tag with a q nobody can read is left out
			}
			q = min(f, 1)
		}
		if name != "" && q > 0 {
			tags = append(tags, tag{name, q})
		}
	}
	slices.SortStableFunc(tags, func(a, b tag) int { return cmp.Compare(b.q, a.q) })
	out := make([]string, len(tags))
	for i, t := range tags {
		out[i] = t.name
	}
	return out
}

// varyByLanguage tells caches that a page's language depends on the
// visitor's cookie and Accept-Language.
func (s *server) varyByLanguage(w http.ResponseWriter) {
	if len(s.cfg.Languages) > 1 {
		w.Header().Add("Vary", "Accept-Language")
		w.Header().Add("Vary", "Cookie")
	}
}

func (s *server) speaks(lang string) bool { return slices.Contains(s.cfg.Languages, lang) }

// tr translates a message of lvtpb's Go code, keyed by its English text,
// into the language of r, and fills in args as fmt.Sprintf does.
func (s *server) tr(r *http.Request, english string, args ...any) string {
	msg := english
	if t, ok := s.messages[s.language(r)][english]; ok {
		msg = t
	}
	if len(args) > 0 {
		return fmt.Sprintf(msg, args...)
	}
	return msg
}

// trCtx is tr for an action: its post, or the request that opened its
// page or WebSocket.
func (s *server) trCtx(ctx *livetemplate.Context, english string, args ...any) string {
	return s.tr(replyRequest(ctx), english, args...)
}

// flash shows a message, keyed by its English text, in the visitor's
// language. Every flash lvtpb shows goes through it, so a layout's
// FlashTag shows it translated.
func (s *server) flash(to reply, kind, english string, args ...any) {
	to.SetFlash(kind, s.tr(replyRequest(to), english, args...))
}

// replyRequest is the request an answer goes to: an action's post, the
// request that opened its page or WebSocket, or a plain route's request.
func replyRequest(to reply) *http.Request {
	switch v := to.(type) {
	case *livetemplate.Context:
		if r := v.Request(); r != nil {
			return r
		}
		return v.ConnectRequest()
	case *routeReply:
		return v.e.Request
	}
	return nil
}

// setLanguage fills the language fields of a page's state.
func (s *server) setLanguage(st *State, r *http.Request) {
	st.Lang = s.language(r)
	st.Text = s.messages[st.Lang]
	if len(s.cfg.Languages) > 1 {
		st.Languages = s.cfg.Languages
	}
	if r != nil {
		st.Path = r.URL.RequestURI()
	}
}

// switchLanguage handles the language switch: it keeps the choice in a
// cookie for a year and sends the visitor back to the page they were on.
func (s *server) switchLanguage(e *core.RequestEvent) error {
	if s.crossSite(e.Request) {
		return e.ForbiddenError("", nil)
	}
	to := e.Request.PostFormValue("to")
	if !s.speaks(to) {
		return e.BadRequestError("unknown language", nil)
	}
	http.SetCookie(e.Response, s.cookie(langCookie, to, "/", 365*24*3600))
	return redirect(e, localPath(e.Request.PostFormValue("back")))
}

// localPath returns back if it is a path on this site, and "/" otherwise,
// so the switch cannot send a visitor to another site. Browsers read a
// backslash as a slash, so "/\evil.example" is refused like "//evil.example".
func localPath(back string) string {
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") ||
		strings.ContainsAny(back, "\\\r\n\t") {
		return "/"
	}
	u, err := url.Parse(back)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return back
}
