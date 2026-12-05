package lvtpb

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/ozzo-validation/v4"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// WriteError is a write that PocketBase refused for a reason other than
// field validation: a rule, a missing record, a rate limit. Its Error is a
// message for the visitor.
type WriteError struct {
	Status  int    // the HTTP status PocketBase answered with
	Message string // for the visitor
	Detail  string // PocketBase's own message, for the server log
}

func (e *WriteError) Error() string { return e.Message }

// Records reads and writes records as one signed-in user, under the
// collection rules. Get one with Page.As.
type Records struct {
	s    *server
	auth *core.Record
}

// As returns Records that act as the user of ctx.
func (p *Page) As(ctx *livetemplate.Context) Records {
	return Records{s: p.s, auth: p.s.authRecord(ctx.UserID())}
}

// Find returns the rows of collection that the list rule lets the user see
// and that match filter ("" for all), in insertion order, with no row
// limit. Pass values from a form through params, as {:name} placeholders
// in filter, never by building the filter string from them:
//
//	recs.Find("tasks", "done = true && list = {:list}", dbx.Params{"list": id})
func (r Records) Find(collection, filter string, params ...dbx.Params) ([]Row, error) {
	col, err := r.s.app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return nil, err
	}
	return r.s.find(source{name: col.Name, col: col, filter: filter, params: params}, r.auth, 0)
}

// Create adds a record through the create rule and returns it. The row is
// nil if PocketBase's answer could not be read; the record was still saved.
func (r Records) Create(collection string, data map[string]any) (Row, error) {
	return r.s.writeRecord(r.auth, http.MethodPost, collection, "", data)
}

// Update changes the given fields of a record through the update rule and
// returns it. As with Create, the row is nil if the answer could not be read.
func (r Records) Update(collection, id string, data map[string]any) (Row, error) {
	return r.s.writeRecord(r.auth, http.MethodPatch, collection, id, data)
}

// Delete removes a record through the delete rule.
func (r Records) Delete(collection, id string) error {
	_, err := r.s.writeRecord(r.auth, http.MethodDelete, collection, id, nil)
	return err
}

// Create is the built-in action that adds a record to the page's
// collection from the form's fields. Each single relation to the auth
// collection that the form leaves out or empty is set to the signed-in
// user; the create rule still checks it.
func (p *Page) Create(st State, ctx *livetemplate.Context) (State, error) {
	col, err := p.writable()
	if err != nil {
		return st, err
	}
	data, err := formData(col, ctx)
	if err != nil {
		return st, err
	}
	recs := p.As(ctx)
	if auth := recs.auth; auth != nil {
		for _, f := range col.Fields {
			rel, ok := f.(*core.RelationField)
			if ok && rel.MaxSelect <= 1 && rel.CollectionId == auth.Collection().Id && (data[rel.Name] == nil || data[rel.Name] == "") {
				data[rel.Name] = auth.Id
			}
		}
	}
	_, err = recs.Create(col.Name, data)
	return st, p.s.visitorError(err)
}

// Update is the built-in action that saves the form's fields into the
// record whose id the form sends.
func (p *Page) Update(st State, ctx *livetemplate.Context) (State, error) {
	col, err := p.writable()
	if err != nil {
		return st, err
	}
	data, err := formData(col, ctx)
	if err != nil {
		return st, err
	}
	_, err = p.As(ctx).Update(col.Name, ctx.GetString("id"), data)
	return st, p.s.visitorError(err)
}

// Delete is the built-in action that removes the record whose id the form
// sends.
func (p *Page) Delete(st State, ctx *livetemplate.Context) (State, error) {
	col, err := p.writable()
	if err != nil {
		return st, err
	}
	return st, p.s.visitorError(p.As(ctx).Delete(col.Name, ctx.GetString("id")))
}

func (p *Page) writable() (*core.Collection, error) {
	if p.collection == "" {
		return nil, errors.New("This page has no collection to change.")
	}
	col, err := p.s.app.FindCachedCollectionByNameOrId(p.collection)
	if err != nil {
		p.s.app.Logger().Error("lvtpb: find collection", "collection", p.collection, "error", err)
		return nil, errors.New("This page cannot change its records. The server log says why.")
	}
	return col, nil
}

// visitorError logs the PocketBase detail of a refused write. The visitor
// sees the WriteError message, or each field error beside its field.
func (s *server) visitorError(err error) error {
	var we *WriteError
	if errors.As(err, &we) {
		s.app.Logger().Warn("lvtpb: write refused", "status", we.Status, "detail", we.Detail)
	}
	return err
}

// formData picks the form values that are fields of col. A form can carry
// other values (a button's name, a hidden id), and PocketBase would treat
// an unknown key as an error. Files arrive through uploads, not here. Any
// field the form names goes to PocketBase, whose route applies the rules
// and refuses hidden and manager-only fields, as for the REST API.
func formData(col *core.Collection, ctx *livetemplate.Context) (map[string]any, error) {
	var raw map[string]any
	if err := ctx.Bind(&raw); err != nil {
		return nil, fmt.Errorf("The form could not be read: %w", err)
	}
	data := map[string]any{}
	for _, f := range col.Fields {
		name := f.GetName()
		v, ok := raw[name]
		if !ok || name == "id" {
			continue
		}
		switch f.Type() {
		case core.FieldTypeAutodate, core.FieldTypeFile:
			continue
		case core.FieldTypeBool:
			v = formBool(v)
		}
		data[name] = v
	}
	if col.IsAuth() {
		if v, ok := raw["passwordConfirm"]; ok {
			data["passwordConfirm"] = v
		}
	}
	return data, nil
}

// formBool reads a checkbox. Over a WebSocket the client sends true or
// false. A plain form post sends "on", and with a hidden "false" input in
// front of the box, ["false", "on"]: the last value is the box. PocketBase
// reads "true", "false", "1" and "0" itself, but not "on".
func formBool(v any) any {
	if list, ok := v.([]any); ok && len(list) > 0 {
		v = list[len(list)-1]
	}
	if s, ok := v.(string); ok && strings.EqualFold(s, "on") {
		return true
	}
	return v
}

// writeRecord sends one write through PocketBase's own record route, in
// process, signed in as auth. The route applies the collection rules,
// field validation, manage access and the app's request hooks, exactly as
// for the REST API. The request carries no client IP or headers
// (livetemplate#587).
func (s *server) writeRecord(auth *core.Record, method, collection, id string, data map[string]any) (Row, error) {
	h := s.recordRoutes()
	if h == nil {
		return nil, errors.New("lvtpb: the app is not serving yet")
	}
	if err := s.checkWriteRule(method, collection); err != nil {
		return nil, err
	}
	path := "/api/collections/" + url.PathEscape(collection) + "/records"
	if method != http.MethodPost {
		if id == "" {
			return nil, &WriteError{Status: http.StatusNotFound, Message: notFoundMessage, Detail: "no record id"}
		}
		path += "/" + url.PathEscape(id)
	}
	var body []byte
	if data != nil {
		var err error
		if body, err = json.Marshal(data); err != nil {
			return nil, err
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:0"
	req.Header.Set("Content-Type", "application/json")
	if auth != nil {
		token, err := auth.NewAuthToken()
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return writeResult(method, rec.Code, rec.Body.Bytes())
}

// checkWriteRule refuses a write whose rule reads the request's headers or
// query: the in-process request has neither (livetemplate#587), so the
// rule would see empty values. @request.body is filled from the form.
func (s *server) checkWriteRule(method, collection string) error {
	col, err := s.app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return nil // the route answers 404
	}
	rules := map[string]*string{
		"write": map[string]*string{http.MethodPost: col.CreateRule, http.MethodPatch: col.UpdateRule, http.MethodDelete: col.DeleteRule}[method],
	}
	if col.IsAuth() {
		rules["manage"] = col.ManageRule // PocketBase checks it on auth writes
	}
	for kind, rule := range rules {
		if rule == nil {
			continue
		}
		for _, field := range []string{"@request.headers", "@request.query"} {
			if strings.Contains(*rule, field) {
				return &WriteError{Status: http.StatusForbidden, Message: "This page cannot make this change. The server log says why.",
					Detail: fmt.Sprintf("the %s rule of %q (%s) uses %s, which page writes cannot send", kind, col.Name, method, field)}
			}
		}
	}
	return nil
}

const notFoundMessage = "You cannot change this record, or it no longer exists."

// writeResult turns PocketBase's answer into a row or an error.
func writeResult(method string, status int, body []byte) (Row, error) {
	if status >= 200 && status < 300 {
		if status == http.StatusNoContent {
			return nil, nil
		}
		// The write happened: a body that does not parse is no reason to
		// tell the visitor it failed, and a retry could write twice.
		var row Row
		_ = json.Unmarshal(body, &row)
		return row, nil
	}
	var apiErr struct {
		Message string                              `json:"message"`
		Data    map[string]struct{ Message string } `json:"data"`
	}
	_ = json.Unmarshal(body, &apiErr)
	if status == http.StatusBadRequest && len(apiErr.Data) > 0 {
		fields := validation.Errors{}
		for name, e := range apiErr.Data {
			fields[name] = errors.New(e.Message)
		}
		return nil, fields
	}
	we := &WriteError{Status: status, Detail: apiErr.Message}
	switch {
	case status == http.StatusTooManyRequests:
		we.Message = "Too many changes at once. Try again in a moment."
	case status == http.StatusForbidden:
		we.Message = "You are not allowed to do this."
	case status == http.StatusNotFound:
		we.Message = notFoundMessage
	case status == http.StatusBadRequest && method == http.MethodPost:
		we.Message = "You cannot add this record."
	default:
		we.Message = fmt.Sprintf("The change was not saved (%d).", status)
	}
	return nil, we
}
