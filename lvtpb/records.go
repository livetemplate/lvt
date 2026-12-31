package lvtpb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/ozzo-validation/v4"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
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
	from *http.Request // the request that opened the visitor's page or WebSocket
	ctx  context.Context
	tx   core.App // the transaction that the calls run in, or nil
	err  error    // the database did not answer for the user: no call works

	least map[string]float64 // the smallest new value of a number, by field, for AtLeast
}

// As returns Records that act as the user of ctx. Their writes carry the
// visitor's address and headers: from the post, or over the WebSocket from
// the request that opened it.
func (p *pageBase) As(ctx *livetemplate.Context) Records {
	auth, err := p.user(ctx)
	return Records{s: p.s, auth: auth, from: ctx.ConnectRequest(), ctx: ctx, err: err}
}

// Find returns the rows of collection that the list rule lets the user see
// and that match filter ("" for all), in insertion order, with no row
// limit. Pass values from a form through params, as {:name} placeholders
// in filter, never by building the filter string from them:
//
//	recs.Find("tasks", "done = true && list = {:list}", dbx.Params{"list": id})
//
// In the Mount of a page with a state of its own (PageOf), Mount runs again
// when these rows change. An action reads them once.
func (r Records) Find(collection, filter string, params ...dbx.Params) ([]Row, error) {
	if r.err != nil {
		return nil, r.err
	}
	col, err := r.s.app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return nil, r.s.readError(collection, err)
	}
	src := source{name: col.Name, col: col, filters: texts(filter), params: params, tx: r.tx}
	var rows []Row
	if v := visitOf(r.ctx); v != nil && v.p.ownState() && r.tx == nil {
		_, rows, _, err = v.find(r.ctx, src, r.auth, allRows)
		rows = copyRows(rows)
	} else {
		rows, err = r.s.find(src, r.auth, 0)
	}
	if err != nil {
		return nil, r.s.readError(collection, err)
	}
	return rows, nil
}

// File is a file on disk to save into a file field. Put it, or a []File,
// in the data of Create or Update under the field's name. For a field that
// holds several files, the key "<field>+" adds to the files it has.
type File struct {
	Path string // the file to read
	Name string // the file name to keep
}

// Create adds a record through the create rule and returns it. The row is
// nil if PocketBase's answer could not be read; the record was still saved.
func (r Records) Create(collection string, data map[string]any) (Row, error) {
	return r.s.writeRecord(r, http.MethodPost, collection, "", data)
}

// Update changes the given fields of a record through the update rule and
// returns it. As with Create, the row is nil if the answer could not be read.
func (r Records) Update(collection, id string, data map[string]any) (Row, error) {
	return r.s.writeRecord(r, http.MethodPatch, collection, id, data)
}

// Delete removes a record through the delete rule.
func (r Records) Delete(collection, id string) error {
	_, err := r.s.writeRecord(r, http.MethodDelete, collection, id, nil)
	return err
}

// Create is the built-in action that adds a record to the page's
// collection from the form's fields. Each single relation to the auth
// collection that the form leaves out or empty is set to the signed-in
// user; the create rule still checks it.
func (p *PageOf[S]) Create(st S, ctx *livetemplate.Context) (S, error) {
	return st, p.create(ctx)
}

func (p *pageBase) create(ctx *livetemplate.Context) error {
	col, err := p.writable()
	if err != nil {
		return err
	}
	data, err := formData(col, ctx)
	if err != nil {
		return err
	}
	cleanup, err := attachUploads(col, ctx, data, false)
	defer cleanup()
	if err != nil {
		return err
	}
	recs := p.As(ctx)
	fillUser(col, data, recs.auth)
	_, err = recs.Create(col.Name, data)
	return p.s.visitorError(err)
}

// fillUser puts auth into each empty single relation of col to its
// collection.
func fillUser(col *core.Collection, data map[string]any, auth *core.Record) {
	if auth == nil {
		return
	}
	for _, f := range col.Fields {
		rel, ok := f.(*core.RelationField)
		if ok && rel.MaxSelect <= 1 && rel.CollectionId == auth.Collection().Id && (data[rel.Name] == nil || data[rel.Name] == "") {
			data[rel.Name] = auth.Id
		}
	}
}

// Update is the built-in action that saves the form's fields into the
// record whose id the form sends.
func (p *PageOf[S]) Update(st S, ctx *livetemplate.Context) (S, error) {
	return st, p.update(ctx)
}

func (p *pageBase) update(ctx *livetemplate.Context) error {
	col, err := p.writable()
	if err != nil {
		return err
	}
	data, err := formData(col, ctx)
	if err != nil {
		return err
	}
	cleanup, err := attachUploads(col, ctx, data, true)
	defer cleanup()
	if err != nil {
		return err
	}
	_, err = p.As(ctx).Update(col.Name, ctx.GetString("id"), data)
	return p.s.visitorError(err)
}

// Delete is the built-in action that removes the record whose id the form
// sends.
func (p *PageOf[S]) Delete(st S, ctx *livetemplate.Context) (S, error) {
	return st, p.remove(ctx)
}

func (p *pageBase) remove(ctx *livetemplate.Context) error {
	col, err := p.writable()
	if err != nil {
		return err
	}
	return p.s.visitorError(p.As(ctx).Delete(col.Name, ctx.GetString("id")))
}

func (p *pageBase) writable() (*core.Collection, error) {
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

// attachUploads adds the form's finished uploads to data, one upload per
// file field of col, named like the field. On an update, files for a field
// that holds several are added to the ones it has. The returned func
// deletes the uploaded temp files.
//
// Core runs the action even when it refused a file (too big, wrong type),
// and shows that error beside the field. A field with an upload but no
// accepted file is an error here, so the record is not saved without the
// file the visitor chose.
func attachUploads(col *core.Collection, ctx *livetemplate.Context, data map[string]any, update bool) (func(), error) {
	var temps []string
	cleanup := func() {
		for _, p := range temps {
			_ = os.Remove(p)
		}
	}
	var refused bool
	for _, f := range col.Fields {
		ff, ok := f.(*core.FileField)
		if !ok {
			continue
		}
		var files []File
		for _, e := range ctx.GetCompletedUploads(ff.Name) {
			files = append(files, File{Path: e.TempPath, Name: e.ClientName})
			temps = append(temps, e.TempPath)
		}
		if len(files) == 0 {
			refused = refused || ctx.HasUploads(ff.Name)
			continue
		}
		key := ff.Name
		if update && ff.IsMultiple() {
			key += "+"
		}
		data[key] = files
	}
	if refused {
		return cleanup, errors.New("Nothing was saved: a file was not accepted. The reason is beside the file field.")
	}
	return cleanup, nil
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
		case core.FieldTypeDate:
			v = formDate(v)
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

// formDate turns an <input type="datetime-local"> value, such as
// "2026-12-24T10:30", into the form PocketBase reads; PocketBase drops the
// browser's form with no error. The time is taken as UTC.
func formDate(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	if len(s) == len("2006-01-02T15:04") && s[10] == 'T' {
		s += ":00" // the one browser form PocketBase's parser lacks
	}
	if dt, err := types.ParseDateTime(s); err == nil && !dt.IsZero() {
		return dt.String()
	}
	return v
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
// process, signed in as the user of r. The route applies the collection
// rules, field validation, manage access and the app's request hooks,
// exactly as for the REST API. The write carries the address and headers of
// the request that opened the visitor's page or WebSocket, or 127.0.0.1 when
// there is none.
//
// When it returns, or at the end of its transaction, the lists that Mount of
// this page reads have the change. So an action answers with it.
func (s *server) writeRecord(r Records, method, collection, id string, data map[string]any) (Row, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.tx == nil && inTransaction() {
		return nil, errInTransaction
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
	body, contentType, err := requestBody(data)
	if err != nil {
		return nil, err
	}
	if c, ok := body.(io.Closer); ok {
		defer c.Close() // stops the multipart writer if the route did not read it all
	}
	w := &write{ctx: r.ctx, tx: r.tx, least: r.least}
	status, raw, err := s.serveRoute(context.WithValue(context.Background(), writeKey{}, w), r.from, r.auth, method, path, body, contentType)
	if err != nil {
		return nil, err
	}
	if w.refused != nil {
		return nil, w.refused
	}
	if len(w.least) > 0 && !w.looked && status < 300 {
		return nil, fmt.Errorf("lvtpb: a hook of %s saved a different record, so AtLeast could not look at it", collection)
	}
	if r.tx == nil {
		w.refresh(s)
	} else {
		if method != http.MethodDelete && w.saved != nil {
			raw = w.saved
		}
		r.tx.TxInfo().OnComplete(func(err error) error {
			if err == nil {
				w.refresh(s)
			}
			return nil
		})
	}
	return writeResult(method, status, raw)
}

// count makes an update that changes a number by an amount, or that has a least
// value. It runs in one transaction that has the right to write from its first
// step. So PocketBase adds to the value that stays until the write.
func (r Records) count(collection, id string, c newValues) (Row, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.tx == nil && inTransaction() {
		return nil, errInTransaction
	}
	col, err := r.s.app.FindCachedCollectionByNameOrId(collection)
	if err != nil {
		return r.Update(collection, id, c.data) // which gives the error
	}
	for _, names := range []map[string]float64{c.add, c.least} {
		for name := range names {
			if _, ok := col.Fields.GetByName(name).(*core.NumberField); !ok {
				return nil, fmt.Errorf("lvtpb: %s.%s is no field with a number", collection, name)
			}
		}
	}
	for name, by := range c.add {
		if _, both := c.data[name]; both {
			return nil, fmt.Errorf("lvtpb: one update of %s.%s has both To and Add", collection, name)
		}
		c.data[name+"+"] = by
	}
	r.least = c.least
	var row Row
	var refused error
	run := func(tx core.App) error {
		if err := takeWrite(context.Background(), tx, col.Name); err != nil {
			return err
		}
		row, refused = r.InTransaction(tx).Update(collection, id, c.data)
		return refused
	}
	if r.tx != nil {
		err = run(r.tx)
	} else {
		err = r.s.app.RunInTransaction(run)
	}
	switch {
	case refused != nil:
		return nil, refused
	case err != nil:
		return nil, &WriteError{Status: http.StatusServiceUnavailable, Message: "The change was not saved. Try again in a moment.", Detail: err.Error()}
	}
	return row, nil
}

// requestBody encodes data as JSON, or as multipart when it holds files:
// the other fields go in PocketBase's @jsonPayload part.
// A *bytes.Reader keeps its length, which an empty DELETE body needs.
func requestBody(data map[string]any) (io.Reader, string, error) {
	if data == nil {
		return bytes.NewReader(nil), "application/json", nil
	}
	fields := map[string]any{}
	files := map[string][]File{}
	for k, v := range data {
		switch f := v.(type) {
		case File:
			files[k] = []File{f}
		case []File:
			files[k] = f
		default:
			fields[k] = v
		}
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return nil, "", err
	}
	if len(files) == 0 {
		return bytes.NewReader(payload), "application/json", nil
	}
	// Stream the files from disk instead of holding them in memory.
	pr, pw := io.Pipe()
	w := multipart.NewWriter(pw)
	go func() {
		err := w.WriteField("@jsonPayload", string(payload))
		for field, list := range files {
			for _, f := range list {
				if err == nil {
					err = copyFilePart(w, field, f)
				}
			}
		}
		if err == nil {
			err = w.Close()
		}
		pw.CloseWithError(err)
	}()
	return pr, w.FormDataContentType(), nil
}

func copyFilePart(w *multipart.Writer, field string, f File) error {
	src, err := os.Open(f.Path)
	if err != nil {
		return err
	}
	defer src.Close()
	part, err := w.CreateFormFile(field, f.Name)
	if err != nil {
		return err
	}
	_, err = io.Copy(part, src)
	return err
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
