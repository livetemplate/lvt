package testing

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

// CRUDTester provides helpers for testing CRUD operations on resources.
type CRUDTester struct {
	test        *E2ETest
	resourceURL string
}

// NewCRUDTester creates a CRUD tester for the given resource path.
//
// Example:
//
//	crud := lvttest.NewCRUDTester(test, "/products")
//	crud.Create(
//	    lvttest.TextField("name", "MacBook Pro"),
//	    lvttest.FloatField("price", 2499.99),
//	)
func NewCRUDTester(test *E2ETest, resourcePath string) *CRUDTester {
	return &CRUDTester{
		test:        test,
		resourceURL: resourcePath,
	}
}

// Field represents a form field to be filled during testing.
type Field interface {
	Name() string
	Selector() string
	Fill(ctx context.Context) error
}

// textField implements Field for text input fields.
type textField struct {
	name  string
	value string
}

func (f *textField) Name() string {
	return f.name
}

func (f *textField) Selector() string {
	return fmt.Sprintf(`input[name="%s"]`, f.name)
}

func (f *textField) Fill(ctx context.Context) error {
	return f.fillWithin(ctx, "")
}

func (f *textField) fillWithin(ctx context.Context, scope string) error {
	return typeInto(ctx, scoped(scope, f.Selector()), f.value)
}

// TextField creates a field for text input.
func TextField(name, value string) Field {
	return &textField{name: name, value: value}
}

// textAreaField implements Field for textarea fields.
type textAreaField struct {
	name  string
	value string
}

func (f *textAreaField) Name() string {
	return f.name
}

func (f *textAreaField) Selector() string {
	return fmt.Sprintf(`textarea[name="%s"]`, f.name)
}

func (f *textAreaField) Fill(ctx context.Context) error {
	return f.fillWithin(ctx, "")
}

func (f *textAreaField) fillWithin(ctx context.Context, scope string) error {
	return typeInto(ctx, scoped(scope, f.Selector()), f.value)
}

// TextAreaField creates a field for textarea input.
func TextAreaField(name, value string) Field {
	return &textAreaField{name: name, value: value}
}

// intField implements Field for integer input fields.
type intField struct {
	name  string
	value int64
}

func (f *intField) Name() string {
	return f.name
}

func (f *intField) Selector() string {
	return fmt.Sprintf(`input[name="%s"]`, f.name)
}

func (f *intField) Fill(ctx context.Context) error {
	return f.fillWithin(ctx, "")
}

func (f *intField) fillWithin(ctx context.Context, scope string) error {
	return typeInto(ctx, scoped(scope, f.Selector()), fmt.Sprintf("%d", f.value))
}

// IntField creates a field for integer input.
func IntField(name string, value int64) Field {
	return &intField{name: name, value: value}
}

// floatField implements Field for float input fields.
type floatField struct {
	name  string
	value float64
}

func (f *floatField) Name() string {
	return f.name
}

func (f *floatField) Selector() string {
	return fmt.Sprintf(`input[name="%s"]`, f.name)
}

func (f *floatField) Fill(ctx context.Context) error {
	return f.fillWithin(ctx, "")
}

func (f *floatField) fillWithin(ctx context.Context, scope string) error {
	return typeInto(ctx, scoped(scope, f.Selector()), fmt.Sprintf("%.2f", f.value))
}

// FloatField creates a field for float input.
func FloatField(name string, value float64) Field {
	return &floatField{name: name, value: value}
}

// boolField implements Field for checkbox fields.
type boolField struct {
	name  string
	value bool
}

func (f *boolField) Name() string {
	return f.name
}

func (f *boolField) Selector() string {
	return fmt.Sprintf(`input[name="%s"]`, f.name)
}

func (f *boolField) Fill(ctx context.Context) error {
	return f.fillWithin(ctx, "")
}

func (f *boolField) fillWithin(ctx context.Context, scope string) error {
	selector := scoped(scope, f.Selector())

	// Check current state
	var checked bool
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(selector, chromedp.ByQuery),
		chromedp.Evaluate(fmt.Sprintf(`document.querySelector(%q).checked`, selector), &checked),
	); err != nil {
		return err
	}

	// Only click if we need to change the state
	if checked != f.value {
		return chromedp.Run(ctx,
			chromedp.Click(selector, chromedp.ByQuery),
		)
	}

	return nil
}

// BoolField creates a field for checkbox input.
func BoolField(name string, value bool) Field {
	return &boolField{name: name, value: value}
}

// selectField implements Field for select dropdown fields.
type selectField struct {
	name  string
	value string
}

func (f *selectField) Name() string {
	return f.name
}

func (f *selectField) Selector() string {
	return fmt.Sprintf(`select[name="%s"]`, f.name)
}

func (f *selectField) Fill(ctx context.Context) error {
	return f.fillWithin(ctx, "")
}

func (f *selectField) fillWithin(ctx context.Context, scope string) error {
	selector := scoped(scope, f.Selector())
	return chromedp.Run(ctx,
		chromedp.WaitVisible(selector, chromedp.ByQuery),
		chromedp.SetValue(selector, f.value, chromedp.ByQuery),
	)
}

// SelectField creates a field for select dropdown.
func SelectField(name, value string) Field {
	return &selectField{name: name, value: value}
}

// Create fills the create form with the given fields and submits it.
// It waits for the WebSocket update to complete after submission.
func (c *CRUDTester) Create(fields ...Field) error {
	c.test.T.Helper()

	// Fill all fields
	for _, field := range fields {
		if err := field.Fill(c.test.Context); err != nil {
			return fmt.Errorf("failed to fill field %q: %w", field.Name(), err)
		}
	}

	// Submit the form
	err := chromedp.Run(c.test.Context,
		chromedp.Click(`button[type="submit"]`, chromedp.ByQuery),
		chromedp.Sleep(1*time.Second), // Wait for WebSocket update
	)

	if err != nil {
		return fmt.Errorf("failed to submit form: %w", err)
	}

	return nil
}

// VerifyExists checks if a record containing the given text appears in the page.
func (c *CRUDTester) VerifyExists(searchText string) error {
	c.test.T.Helper()

	var html string
	err := chromedp.Run(c.test.Context,
		chromedp.OuterHTML("body", &html, chromedp.ByQuery),
	)

	if err != nil {
		return fmt.Errorf("failed to get page HTML: %w", err)
	}

	if !strings.Contains(html, searchText) {
		return fmt.Errorf("record with text %q not found in page", searchText)
	}

	return nil
}

// VerifyNotExists checks if a record containing the given text does NOT appear in the page.
func (c *CRUDTester) VerifyNotExists(searchText string) error {
	c.test.T.Helper()

	var html string
	err := chromedp.Run(c.test.Context,
		chromedp.OuterHTML("body", &html, chromedp.ByQuery),
	)

	if err != nil {
		return fmt.Errorf("failed to get page HTML: %w", err)
	}

	if strings.Contains(html, searchText) {
		return fmt.Errorf("record with text %q should not exist but was found", searchText)
	}

	return nil
}

// Selectors for the markup `lvt gen resource` renders. The client routes a
// click on <button name="X"> or on an element with lvt-on:click="X" to
// action X, and sends the element's data-* attributes with it.
const (
	// editFormSelector is the form the edit modal and the edit page render.
	editFormSelector = `form[name="update"]`

	// actionWait bounds how long Edit and Delete wait for the server's update.
	actionWait = 10 * time.Second
)

// actionSelector matches the elements that trigger a LiveTemplate action on
// click: a button named after the action, or any element with
// lvt-on:click="action".
func actionSelector(action string) string {
	return recordActionSelector(action, "")
}

// recordActionSelector is actionSelector narrowed to one record's data-id.
// An empty recordID matches any record.
func recordActionSelector(action, recordID string) string {
	id := ""
	if recordID != "" {
		id = fmt.Sprintf(`[data-id="%s"]`, recordID)
	}
	return fmt.Sprintf(`button[name="%[1]s"]%[2]s, [lvt-on\:click="%[1]s"]%[2]s`, action, id)
}

// scoped prefixes selector with scope, so it only matches inside scope.
func scoped(scope, selector string) string {
	if scope == "" {
		return selector
	}
	return scope + " " + selector
}

// scopedField is a Field that can fill the control inside one form. A page
// generated by lvt holds the add form and the edit form at once, and both use
// the same field names.
type scopedField interface {
	fillWithin(ctx context.Context, scope string) error
}

// typeInto replaces the value of the control at selector with value.
func typeInto(ctx context.Context, selector, value string) error {
	return chromedp.Run(ctx,
		chromedp.WaitVisible(selector, chromedp.ByQuery),
		chromedp.Evaluate(fmt.Sprintf(`document.querySelector(%q).value = ""`, selector), nil),
		chromedp.SendKeys(selector, value, chromedp.ByQuery),
	)
}

// runWithin runs actions and fails if they take longer than timeout, so a
// selector that never matches reports an error instead of blocking the test.
func runWithin(ctx context.Context, timeout time.Duration, actions ...chromedp.Action) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return chromedp.Run(ctx, actions...)
}

// exists reports whether any element matches selector.
func exists(ctx context.Context, selector string) (bool, error) {
	var found bool
	err := chromedp.Run(ctx,
		chromedp.Evaluate(fmt.Sprintf(`document.querySelector(%q) !== null`, selector), &found),
	)
	return found, err
}

// waitGone waits until no element matches selector.
func waitGone(ctx context.Context, selector string, timeout time.Duration) error {
	return chromedp.Run(ctx,
		WaitFor(fmt.Sprintf(`document.querySelector(%q) === null`, selector), timeout),
	)
}

// Edit opens the edit form for a record, fills the fields, and saves.
//
// It clicks the record's edit button, button[name="edit"][data-id="<recordID>"]
// or [lvt-on:click="edit"][data-id="<recordID>"], waits for form[name="update"]
// to hold the record's ID, fills the fields inside that form, replacing their
// current values, and clicks its submit button. It returns once the form has closed;
// a form that stays open (a validation error, for example) is an error.
func (c *CRUDTester) Edit(recordID string, fields ...Field) error {
	c.test.T.Helper()
	ctx := c.test.Context

	// Click edit button for the record
	editSelector := recordActionSelector("edit", recordID)
	// The form carries the record's ID in a hidden input; waiting on it makes
	// sure the form that opened is this record's, not one left open earlier.
	formIDSelector := scoped(editFormSelector, fmt.Sprintf(`input[name="id"][value="%s"]`, recordID))
	err := runWithin(ctx, actionWait,
		chromedp.WaitVisible(editSelector, chromedp.ByQuery),
		chromedp.Click(editSelector, chromedp.ByQuery),
		chromedp.WaitReady(formIDSelector, chromedp.ByQuery),
		chromedp.WaitVisible(editFormSelector, chromedp.ByQuery),
	)
	if err != nil {
		return fmt.Errorf("failed to open edit form for record %q: %w", recordID, err)
	}

	// Fill all fields, inside the edit form only
	for _, field := range fields {
		var err error
		if sf, ok := field.(scopedField); ok {
			err = sf.fillWithin(ctx, editFormSelector)
		} else {
			err = field.Fill(ctx)
		}
		if err != nil {
			return fmt.Errorf("failed to fill edit field %q: %w", field.Name(), err)
		}
	}

	// Submit the edit form and wait for the server to close it
	submitSelector := scoped(editFormSelector, `button[type="submit"]`)
	if err := runWithin(ctx, actionWait, chromedp.Click(submitSelector, chromedp.ByQuery)); err != nil {
		return fmt.Errorf("failed to submit edit form: %w", err)
	}
	if err := waitGone(ctx, editFormSelector, actionWait); err != nil {
		return fmt.Errorf("edit form for record %q did not close after submit: %w", recordID, err)
	}

	return nil
}

// Delete clicks the delete button for a record and confirms.
//
// The delete button is button[name="delete"][data-id="<recordID>"] or
// [lvt-on:click="delete"][data-id="<recordID>"]. Generated templates render it
// in the table row, on the detail page, or inside the edit form; when the page
// shows none for the record, Delete opens the record's edit form first. It
// accepts the confirm() prompt the button raises and returns once the page no
// longer shows the record's edit or delete buttons.
func (c *CRUDTester) Delete(recordID string) error {
	c.test.T.Helper()
	ctx := c.test.Context

	deleteSelector := recordActionSelector("delete", recordID)
	editSelector := recordActionSelector("edit", recordID)

	found, err := exists(ctx, deleteSelector)
	if err != nil {
		return fmt.Errorf("failed to look for delete button for record %q: %w", recordID, err)
	}
	if !found {
		// The delete button lives in the edit form: open it
		err := runWithin(ctx, actionWait,
			chromedp.WaitVisible(editSelector, chromedp.ByQuery),
			chromedp.Click(editSelector, chromedp.ByQuery),
		)
		if err != nil {
			return fmt.Errorf("no delete button for record %q, and failed to open its edit form: %w", recordID, err)
		}
	}

	// Click delete, accepting the confirm() prompt for this one click
	err = runWithin(ctx, actionWait,
		chromedp.WaitVisible(deleteSelector, chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const original = window.confirm;
			window.confirm = () => { window.confirm = original; return true; };
		})()`, nil),
		chromedp.Click(deleteSelector, chromedp.ByQuery),
	)
	if err != nil {
		return fmt.Errorf("failed to click delete button for record %q: %w", recordID, err)
	}

	if err := waitGone(ctx, deleteSelector+", "+editSelector, actionWait); err != nil {
		return fmt.Errorf("record %q is still on the page after delete: %w", recordID, err)
	}

	return nil
}

// GetTableRows extracts table row data from the page.
// This is useful for verifying record order, content, etc.
func (c *CRUDTester) GetTableRows() ([]map[string]string, error) {
	c.test.T.Helper()

	var rows []map[string]string

	// This is a simplified implementation - in real usage, you'd want to
	// customize this based on your table structure
	var html string
	err := chromedp.Run(c.test.Context,
		chromedp.OuterHTML("tbody", &html, chromedp.ByQuery),
	)

	if err != nil {
		return nil, fmt.Errorf("failed to get table HTML: %w", err)
	}

	// For now, just return the raw HTML in a single row
	// A more sophisticated implementation would parse the actual table structure
	rows = append(rows, map[string]string{
		"html": html,
	})

	return rows, nil
}
