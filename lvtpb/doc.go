// Package lvtpb serves live LiveTemplate pages from a PocketBase app.
//
// Register serves every pages/*.tmpl at /<name>, a live table for each
// collection at /<collection>, and the sign-in, sign-up, sign-out and
// password reset pages. A page shows what PocketBase's REST API would show
// the signed-in user: the collection's list rule applies on the first read
// and on every change.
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
// would see empty values.
//
// A page holds every row the list rule allows, in insertion order. There
// is no paging yet.
package lvtpb
