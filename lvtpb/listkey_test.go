package lvtpb

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// TestListKey_ValueThatJSONRefuses: a time with a year below zero is a value
// that JSON refuses. Two users with this value have a list each.
func TestListKey_ValueThatJSONRefuses(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		since := time.Now().UTC().AddDate(0, 0, -ctx.GetInt("days"))
		return showNotes(notes.Find(ctx, Filter("created >= {:since}", dbx.Params{"since": since})))
	}
	b := newStoreApp(t, ownRows, map[string]any{"rows": c})
	col, err := b.app.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	col.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	if err := b.app.Save(col); err != nil {
		t.Fatal(err)
	}
	one, tokenOne := b.user(t)
	two, tokenTwo := b.user(t)
	b.note(t, "title", "first-of-one", "owner", one.Id)
	b.note(t, "title", "first-of-two", "owner", two.Id)
	b.openAt(t, "rows?days=999999", tokenOne)
	page := b.openAt(t, "rows?days=999999", tokenTwo)
	if got := b.get(t, "rows?days=999999", ""); strings.Contains(got, "first-of-one") {
		t.Error("a visitor who is not signed in sees the rows of a user")
	}
	b.note(t, "title", "later-of-one", "owner", one.Id)
	if got := pageText(page, time.Second); strings.Contains(got, "of-one") {
		t.Errorf("a user gets the rows of a different one: %s", got)
	}
}

type slug struct{ text string }

func (s slug) String() string { return s.text }

// TestListKey_ValuesWithOneJSON: JSON writes these two values as {}, and the
// query has their text.
func TestListKey_ValuesWithOneJSON(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		return showNotes(notes.Find(ctx, Filter("list = {:l}", dbx.Params{"l": slug{ctx.GetString("list")}})))
	}
	b := newStoreApp(t, "", map[string]any{"rows": c})
	b.note(t, "title", "in-a", "list", "a")
	b.note(t, "title", "in-b", "list", "b")
	frameWith(t, b.openAt(t, "rows?list=a", "").frames, "rows[in-a]", "the page of list a")
	frameWith(t, b.openAt(t, "rows?list=b", "").frames, "rows[in-b]", "the page of list b")
}

// TestValues: a filter finds each text that a record can have.
func TestValues(t *testing.T) {
	texts := []string{`a\b`, "a\nb", `a"b`, "a'b", "a\tb", "ä€😀", "{:p1}", "{:value 0}", "@now", "true", "null", "12", "a%b", "a_b",
		"\u2028x", "x\x01y", "// x", " lead", "non\u00a0breaking", "👨\u200d👩\u200d👧", "é", `\`, `\"`, `\u00a0`}
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		var wrong []string
		for i, text := range texts {
			typed, err := showNotes(notes.Find(ctx, notes.List.Is(text), Filter("title != {:p1}", dbx.Params{"p1": "x"})))
			if err != nil || len(typed) != 1 || typed[0] != fmt.Sprint("n", i) {
				wrong = append(wrong, fmt.Sprintf("Find of %q gives %v, %v", text, typed, err))
			}
			rows, err := c.As(ctx).Find("notes", "list = {:list}", dbx.Params{"list": text})
			if err != nil || len(rows) != 1 || rows[0]["title"] != fmt.Sprint("n", i) {
				wrong = append(wrong, fmt.Sprintf("Records.Find of %q gives %v, %v", text, titlesOf(rows), err))
			}
		}
		if wrong != nil {
			t.Error(strings.Join(wrong, "\n"))
		}
		return nil, nil
	}
	b := newStoreApp(t, "", map[string]any{"rows": c})
	for i, text := range texts {
		b.note(t, "title", fmt.Sprint("n", i), "list", text)
	}
	b.get(t, "rows", "")
}

// pageText returns the frames that a page gets in the time wait.
func pageText(p *openPage, wait time.Duration) string {
	var out strings.Builder
	for after := time.After(wait); ; {
		select {
		case frame, open := <-p.frames:
			if !open {
				return out.String() + "CLOSED"
			}
			out.Write(frame)
			out.WriteByte('\n')
		case <-after:
			return out.String()
		}
	}
}
