// Package lvtpb serves live LiveTemplate pages from a PocketBase app.
//
// Register serves every pages/*.tmpl at /<name>, a live table for each
// collection at /<collection>, and the sign-in, sign-up, sign-out and
// password reset pages. A page shows what PocketBase's REST API would show
// the signed-in user: the collection's list rule applies on the first read
// and on every change.
//
// A page named after a collection gets three actions for its forms:
// create, update and delete. They go through PocketBase's own record
// routes, so the collection's write rules, field validation and request
// hooks apply exactly as for the REST API. A field error shows beside its
// field ({{.lvt.ErrorTag "title"}}), and any other refusal shows as the
// page's general error ({{.lvt.ErrorTag "_general"}}).
//
// Any page can show a collection live by naming it: .Live.<collection>.
// Config.Live adds named queries, a filter and a sort on a collection,
// shown at .Live.<name> in the same way. The filter is checked apart from
// the list rule, so it can narrow what a user sees but never widen it.
//
// A file field takes uploads from an <input type="file" name="<field>"> in
// a form with enctype="multipart/form-data". The field's MaxSize, MimeTypes
// and MaxSelect set the upload limits, read on each page load; a refused
// file shows at {{.lvt.UploadError "<field>"}} and nothing is saved. A page
// links a saved file as /files/<collection>/<record>/<filename> (add
// ?thumb=100x100 for an image thumb). lvtpb serves it through PocketBase's
// file route with a fresh file token, so a protected file follows the view
// rule and the link does not expire.
//
// lvt gen page <collection> writes pages/<collection>.tmpl with a widget
// for each field; it runs the app's hidden "page" command, which Register
// adds when the app is a *pocketbase.PocketBase.
//
// A checkbox needs a hidden input of the same name with the value false in
// front of it, so a plain form post (JavaScript off) can save false; over
// the WebSocket the client sends true or false itself.
//
// A form can name any field of the collection. The write rules decide what
// a user may set, exactly as for the REST API: guard sensitive fields in
// the rules, for example with @request.body.role:isset = false.
//
// Config.Controllers adds Go actions to a page. A controller embeds Page,
// and Page.As gives it Find, Create, Update and Delete as the signed-in
// user, under the collection rules.
//
// PocketBase moved off GitHub, so its module path is
// ganigeorgiev.com/pocketbase/pocketbase.
//
// # Things to know before production
//
// Set the app URL in PocketBase's settings to an https:// URL, or set
// Config.SecureCookies. The auth and reset cookies get the Secure flag only
// then, also behind a proxy that ends TLS.
//
// PocketBase's rate limiter covers these pages only when its rules name
// their paths, for example "POST /signin", "POST /signup" and
// "POST /forgot-password". Every form posts to its own page's path.
//
// Page writes reach PocketBase's record routes as a request with no client
// IP or headers. A collection rate-limit rule such as "tasks:create" then
// counts all page users as one client, and request hooks see an empty
// request.
//
// Signing out deletes the cookie. A PocketBase token stays valid until it
// expires, so a copied cookie keeps working until then. A password change
// ends every token of that account and closes its open pages.
//
// A page reads the signed-in user once, when it connects. A change to that
// user that affects a list rule, such as a new role, shows after the page
// reconnects or reloads.
//
// The sign-in page signs in with an email and a password only, whatever
// identity fields the collection allows. It does not fire PocketBase's
// auth request hooks (OnRecordAuthRequest), so an app that audits sign-ins
// there does not see these.
//
// The sign-up page shows PocketBase's own validation errors, so it tells
// whether an email already has an account, as PocketBase's REST API does.
// The sign-in and reset pages do not.
//
// A live page refuses a collection whose list rule reads @request.headers,
// @request.query or @request.body: a page has no request, so the rule
// would see empty values. For the same reason a page write is refused when
// its create, update or delete rule reads @request.headers or
// @request.query; @request.body works.
//
// A view collection has no live updates, because PocketBase sends no event
// when the rows under a view change. A page can show one as .Live.<name>; it
// holds the rows as they were when the page connected. A view has no table
// at /<name> and lvt gen page writes no page for it.
//
// A live list holds at most Config.MaxRows rows (500 by default), the
// oldest first. Once a list is full, a new row is saved but does not show
// on the page, and the server log warns. There is no paging yet.
package lvtpb
