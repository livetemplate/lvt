// Package lvtpb serves live LiveTemplate pages from a PocketBase app.
//
// Register serves every pages/*.tmpl at /<name>, a live table for each
// collection at /<collection>, and the account pages: sign-in (with a
// password, a code sent by email, or another site such as Google, as the
// collection allows, and with two of them when MFA is on), sign-up,
// sign-out, password reset, and
// /account, where a user verifies their email or changes it. The links in
// PocketBase's reset, verification and email change emails open these
// pages, and opening a link changes nothing until the user presses its
// button. PocketBase's code email also gets a sign-in link,
// which works in any browser and names the account with a signature. A
// custom code email keeps its text, and its link
// {APP_URL}/signin/code?otp={OTP_ID}&code={OTP}, written exactly so, gets
// the signature. The
// pages move a link's
// token or code into a cookie and out of the address before PocketBase's
// request log records it. A page shows what PocketBase's REST API would show
// the signed-in user: the collection's list rule applies on the first read
// and on every change.
//
// A browser that opens a page that does not exist gets not-found.tmpl in
// the layout, with status 404: for a path no page matches, a Required
// query that finds no row, or a controller's Mount that returns
// livetemplate.ErrNotFound. A not-found.tmpl in Config.Pages replaces it.
// The page is static, so the client does not connect. Requests that do not
// ask for HTML, and everything under /api/, get a plain 404.
//
// PocketBase's dashboard at /_/ signs in to the whole database, so lvtpb
// serves it only in development mode, which go run and the --dev flag
// turn on. Anywhere else the dashboard and the API of the superuser
// collection are not found, and the server makes no first superuser.
// Config.Dashboard serves them there too. PocketBase also takes a binary
// whose path starts with the system's temp folder for a go run build, so
// a server that keeps its binary there starts it with --dev=false. A
// server in development mode that listens beyond its own machine logs a
// warning that names this flag.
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
// A live list follows the records and the collections that PocketBase
// saves and deletes: through its API, its dashboard, and app.Save and
// app.Delete. A write that goes around them, such as SQL run on the
// database, reaches an open list only when its page loads again. That
// holds for a collection's rules too: a list keeps the rows it read under
// the old rules until then.
//
// Config.Mount adds values to the State of every page, lvtpb's own pages
// and the not-found page included, for example a notice in the layout:
// st.Live["notice"] = []lvtpb.Row{{"text": "Test server"}}. It gets the
// request that opened the page, so it can also read a cookie.
//
// Remount(app, "admin") runs Mount again on every open copy of the page
// named admin and sends each its changes. Use it when data that Mount
// reads changed outside PocketBase's records, which live lists follow by
// themselves: a value that Config.Mount reads, for example.
//
// A named query can expand relation fields, as ?expand= does in the REST
// API: with Query("tasks").Expand("owner"), a row shows its owner's name as
// {{with .expand}}{{with .owner}}{{.name}}{{end}}{{end}}. A related record
// shows only to users that its collection's view rule lets see it. When a
// related record changes, the rows that point at it update.
//
// A list rule can read a second collection, as in
// team.members.id ?= @request.auth.id. A change in that collection reads the
// list again, so a person who leaves a team loses its rows. A rule or a
// filter that uses the time, as @now does, sends no change by itself: the
// page is right after the next change of the list, or after a reload.
//
// A named query with PageSize shows a page of rows at first. A form that
// posts its name in a "list" field to the show-more action shows the next
// page: <input type="hidden" name="list" value="open"> and
// <button name="show-more">. .More.<name> is true while rows are left. The
// list stays live: a new row that sorts into it pushes the last one out,
// and when a row leaves, the next one moves in. The number of rows shown is
// kept with the session (lvt:"persist,sync"), so the form also works as a plain
// post with JavaScript off, and a reload keeps the rows shown. The same
// visitor's other tabs on the page show as many rows.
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
// A page takes a request of 32 MB, as PocketBase does. A form with files can
// have more, if the file fields of the page's collection take more. For a
// visitor who is not signed in, this is so only if the create rule or the
// update rule does not use @request.auth. A limit that the app sets for all
// routes, such as se.Router.Bind(apis.BodyLimit(n)), is stronger.
//
// lvt gen page <collection> writes pages/<collection>.tmpl with a widget
// for each field; it runs the app's hidden "page" command, which Register
// adds when the app is a *pocketbase.PocketBase. A relation field becomes a
// <select> of the related collection's records. To show a related record
// on a row instead, list the rows with a named query that expands it.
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
// A page can have fields of its own in its state. Its state embeds State,
// and its controller embeds PageOf[TasksState]. The user, the language and
// the live lists are in the state before Mount runs, so a Mount of the app
// calls no method of lvtpb. In such a page, Mount runs again when a live
// list or the rows of Records.Find change, and an action answers with the
// change that it wrote. So set each field that Mount owns at each run. The
// app does not start if a method of the
// controller takes the state of a different page.
//
// Table reads and writes records as a Go type, so the compiler knows each
// field: store.Tasks.Find(ctx, store.Tasks.Done.Is(false)). It uses the user
// of the page and the rules of the collection, as Page.As does. Find returns
// all records that match, or as many as Limit says.
//
// A field of a number is a Number. Its Add counts from the value that the
// database has at this moment, and AtLeast refuses an update that makes the
// number too small. A shop sells its last cup only once with them, however many
// people click at the same time:
//
//	func (c *Shop) Buy(s ShopState, ctx *livetemplate.Context) (ShopState, error) {
//		id, stock := ctx.GetString("product"), store.Products.Stock
//		err := c.App.RunInTransaction(func(tx core.App) error {
//			ctx := lvtpb.InTransaction(ctx, tx)
//			if _, err := store.Products.Update(ctx, id, stock.Add(-1), stock.AtLeast(0)); err != nil {
//				return err
//			}
//			_, err := store.Orders.Create(ctx, store.Order{Product: id})
//			return err
//		})
//		if errors.Is(err, lvtpb.ErrTooSmall) {
//			return s, errors.New("Sold out.")
//		}
//		return s, err
//	}
//
// The transaction holds both writes together: if the order fails, the cup is
// back. An update alone needs no transaction. Do not read the stock and write
// it back with To, because two visitors can read the same number. Count money
// in cents: the database keeps a number such as 0.1 only nearly.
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
// The account pages sign in, sign up and reset a password through
// PocketBase's own routes, as the visitor: with the visitor's address and
// headers. So a rate-limit rule on those routes, such as
// "*:authWithPassword", counts each visitor apart, and PocketBase's auth
// request hooks (OnRecordAuthRequest) and login alerts run for page
// sign-ins. A rule can also name a page's own path, such as "POST /signin".
//
// To sign in with another site, turn its provider on in the collection's
// OAuth2 settings, and register <app URL>/signin/oauth2/return with the
// provider as the redirect URL. The sign-in page shows a button for each
// provider. lvtpb leaves Apple out: Apple returns with a post from its own
// site, which does not carry the cookie that holds the sign-in's state.
// A rate-limit rule such as "*:authWithOAuth2" counts each visitor apart.
//
// Suppose a user signs in with another site, and an account with that
// email exists but is not verified. PocketBase then links the site to the
// account, marks it verified and gives it a random password, because
// whoever made the account may not own the email. The user signs in with
// the site, or resets the password.
//
// A page write carries the visitor's address and headers too: those of the
// post, or over the WebSocket those of the request that opened it. So a
// collection rate-limit rule such as "tasks:create" counts each visitor
// apart, and request hooks see the visitor. Over the WebSocket the headers
// and cookies are as they were when the page connected.
//
// Signing out deletes the cookie. A PocketBase token stays valid until it
// expires, so a copied cookie keeps working until then. A password change
// ends every token of that account and closes its open pages.
//
// A page reads the signed-in user once, when it connects. A change to that
// user, such as a new role or a verified email, shows after the page
// reconnects or reloads. A new email or password signs the user's pages
// out.
//
// When the auth rule of the auth collection, such as "verified = true",
// refuses a correct password only because the email is not verified, the
// sign-up and sign-in pages email a verification link and say so.
// PocketBase checks the password first, so this tells nobody
// else which emails have accounts. The link's page verifies the email
// without a sign-in. PocketBase sends at most one such email per account
// every 2 minutes.
//
// The sign-up page shows PocketBase's own validation errors, so it tells
// whether an email already has an account, as PocketBase's REST API does.
// The sign-in and reset pages do not.
//
// A live page refuses a collection whose list rule reads @request.headers,
// @request.query or @request.body: a page has no request, so the rule
// would see empty values. The view rule of each collection that a query
// expands must not read them either. For the same reason a page write is
// refused when its create, update or delete rule reads @request.headers or
// @request.query; @request.body works.
//
// A page rechecks a related record when that record changes. When a change
// to some other record decides whether a user may view it, such as a new
// team member, the row shows the change after the row or the related
// record changes, or after a reload. On a path such as "owner.team", a
// team is watched only while the user may view the owner.
//
// A page can show a view collection as .Live.<name>. PocketBase sends no
// event when the rows under a view change, so a page reads the view again
// whenever a record changes in a collection that the view's query reads.
// lvtpb finds those collections with SQLite's EXPLAIN when the page
// connects. A view has no table at /<name> and lvt gen page writes no page
// for it.
//
// A live list holds at most Config.MaxRows rows (500 by default), the
// oldest first, also when its pages are shown one by one with PageSize.
// Once a list without PageSize is full, a new row is saved but does not
// show on the page, and the server log warns.
package lvtpb
