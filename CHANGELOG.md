# Changelog

All notable changes to the LVT CLI will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed

- **A resource that you add to an app with a sign-in gets `RequireAuth`.** `lvt gen resource` puts it around all routes of the resource, and its generated test signs in. For a page without a sign-in, remove `RequireAuth` from the lines in `main.go`. lvt prints both versions. The lines that it prints for a resource with files have it too, also the one for `/uploads/`. Your existing routes do not change. See [Pages in an App with a Sign-in](README.md#pages-in-an-app-with-a-sign-in).
  - In an app with a sign-in, `lvt gen view` prints the line with `RequireAuth`, and `lvt gen api` says that its endpoints need a check of your own.
  - lvt says which lines of `main.go` have `RequireAuth`. Your own routes and middleware can still answer for a part of these addresses. lvt names a route of yours there if it finds one without `RequireAuth`.
- **A restart lets running actions end.** An app got SIGTERM and stopped its HTTP server, which does not wait for WebSockets. So a deploy cut each open page and each action that ran. Now a new app closes its pages first, waits up to 30 seconds for their actions, and gives each page the close code 1001. In the kit `simple` it waits up to 10 seconds. It calls `livetemplate.Shutdown` for this. The HTTP server then has 5 seconds more, so a form that comes near the end can finish.
  - lvtpb does the same when PocketBase ends, before the analytics, the backup and the database close. The app needs no change. PocketBase waited 1 second. After all pages are closed, lvtpb answers a new form with 503, so that new forms do not hold up the end. Give your host a limit of 70 seconds, because the last copy of the backup can need 20 of them. If your app has LiveTemplate pages beside lvtpb, close them in a hook of your own. The docs of the package `lvtpb` have it.
  - An existing app from a kit keeps its `main.go`. Update LiveTemplate and [replace the end of `main`](README.md#the-end-of-main). The new lines close the pages first. They also have `return` in place of `os.Exit(1)`, so that the database closes.
  - `lvt gen stack` writes 70 seconds as the time to end: `kill_timeout` for Fly.io, `stop_grace_period` for Docker Compose and `terminationGracePeriodSeconds` for Kubernetes. The default of Fly.io is 5 seconds, and of Docker 10 seconds. `make stop` of the Docker files now sends SIGTERM first.
  - If the time is over, `main.go` closes the database and ends with the status 0. Before, it ended with the status 1 and closed nothing.
- **lvtpb: "Show more" is in the address.** `.MoreURL.<list>` is a link that shows the next page of a list with a `PageSize`, for example `?shown.recent=40`. The number of rows stays after a reload, after a break of the connection and in Back. The link also works without JavaScript:

  ```html
  {{with .MoreURL.recent}}<a href="{{.}}">Show more</a>{{end}}
  ```

  Put this link in the place of the form with `<button name="show-more">`. The button still shows the next page, and without a WebSocket it opens the same address. But over a WebSocket it does not change the address. So after a reload or a break, the page shows the first rows again.

  `State.Shown` has no tag `lvt:"persist,sync"` any more. "Show more" in one tab does not change the other tabs of the visitor.

- **lvt changes `main.go` only if it knows all routes of the app.** The routes must stand in `main()` as lvt writes them: one mux, one server, and a line with a constant path for each route. Your own routes and middleware are fine. In a different app, for example with chi, a second server or a route in a loop, lvt changes nothing in `main.go` and on the home page. It prints the lines to add and the first place that it does not know. Before, lvt could add a route to a mux that nobody serves, or leave an app that does not build. See [When lvt Changes main.go](README.md#when-lvt-changes-maingo).
  - A route goes after the last one if `main.go` has no line `TODO: Add routes here`.
- **`lvt gen auth` puts `RequireAuth` around all resources.** This includes a resource with files, its files in `/uploads/`, and a page with your own middleware. lvt then prints which lines have it. For a page without a sign-in, remove `RequireAuth` from its line in `main.go`.
  - lvt asks no question about the resources any more, because each answer gave the same result. A script that sends an answer still works.
  - A page with a handler of your own outside `app/` stays as it is, for example a payment webhook. lvt prints the line with `RequireAuth` for it. The same is true for `/uploads/` with your own handler, but there lvt prints only the name of the route.
  - `main.go` gets no variable `authController`. If your own code needs one, make it with `auth.NewUserController(queries, nil, "")`.
- **An app from lvt v0.18.1 or older needs changes in its handlers after an update.** LiveTemplate has no `ParseFiles` and no `Clone` any more. The README has the lines for the resources, the views and the sign-in: [Apps from an Older lvt](README.md#apps-from-an-older-lvt). Without the update, the app works as before.
  - `lvt gen auth` needs the newer libraries. In an app with older ones, it writes nothing and prints the command for the update.
  - `lvt gen resource` does the same in an older app that has only views, because Go would load the newest lvt.

### Fixed

- **`lvt gen` works in an app that has the variable `err` before the database.** `_, err = database.InitDB(…)` in `main.go` becomes `queries, err := …`.
- **`lvt gen auth` works with a second test file for a page.** The package gets the function `signIn` one time.
- **`lvt gen api` adds the import for its routes in the kit `single` too.** Before, the app did not build.
- **`lvt gen resource --parent` works with a resource from an older lvt.** It changes the call of `ParseFiles` in the parent to the option `WithParseFiles`. If you changed this part, lvt says what to write. It checks the parent before it writes a file.
- **`lvt gen resource` and `lvt gen view` do not write over a page.** If `app/<name>` exists, they stop before they write a file. `lvt gen view home` still takes the place of the first home page. They also refuse the name `auth`, because `app/auth` is the package of the sign-in.
- **`lvt gen resource` and `lvt gen view` leave nothing behind after an error.** They remove the files and folders that they made and put back the other files, so the same command works after the repair.
- **`lvt gen` works in an app with a folder that it cannot read.** Such a folder can hold the data of a database in Docker. If the folder is a part of the app, lvt names it and prints the lines for `main.go`.
- **The `.gitignore` of a new app names the program as `/<app>`.** For an existing app, see [The File `.gitignore`](README.md#the-file-gitignore).
- **lvtpb: a page's write in a transaction gives an error at once.** `Create`, `Update`, `Delete` and `SignInGuest` cannot be a part of `app.RunInTransaction`. In it, write with the app that the function gets. Call the write of the page before the transaction or after it. The server log says so.
- **lvtpb: a page shows a hidden email only to a person who may manage its user.** An open page now follows the records that the manage rule reads. If a manage rule reads the headers, the query or the body of a request, a page shows only the own hidden email of the visitor, because a page has no such request.
- **lvtpb: a database that does not answer signs nobody out.** The open pages stay signed in, and an action says "The server cannot answer now. Try again in a moment." A live list shows its rows again as soon as it can read its user. A page load gives an error for this time, and works later. `Records.Me` is nil during this time, and each call of the `Records` gives the error.
- **lvtpb: without a WebSocket, a page shows its own writes.** After `create`, `update`, `delete` or a write through `Records`, the answer has the new rows. Before, a deleted row stayed until a reload. A record that an action saves with `app.Save` still shows only after a reload.
- **Typing in the autocomplete sends no action for each key.** The component sent `keydown_<ID>` for every key. The next LiveTemplate shows "This action does not exist." if the app has no such method. Now the component sends it only for Enter, and only if Enter can choose something. That is so with `WithAllowCustom`, or while a suggestion is highlighted. An app that calls `SelectHighlighted` in this method does not change. If you ejected the template, make this change in your copy.
- **A click on a suggestion of the autocomplete chooses it.** The press of the mouse took the focus from the field, so the list closed before the click arrived. Now the list stays open during the click, and closes after it. A click on the field or typing opens it again. If you ejected the template, make this change in your copy.
- **The tags input has no `keydown_tag_<ID>` any more.** Its template named two keys, but the client accepts only one. So the browser never sent this action. You can remove the method from your app.
- **An app without password reset does not offer it.** After `lvt gen auth --no-password-reset`, the login page still had "Forgot password?". The form behind it did nothing. This concerns only new apps. In an existing app, remove the button from `app/auth/auth.tmpl`.
- **Text for one record does not go into a different one.** The edit form of a generated resource did not say which record it shows. If a user typed for one record and then opened a second one with the same value in this field, the text stayed. The next save then stored it in the second record. Now each form and each row that shows a record has a `data-key`. This is also so for the form for a new child on the page of a parent, and for the rows of the components `datatable` and `dropdown` (multi).

  Your generated files do not change by themselves. In each `app/<resource>/<resource>.tmpl`, add the attribute:

  ```html
  <form name="update" data-key="update-{{.EditingID}}">
  ```

  For a resource with `--parent`, change `<form name="comment_add">` to `<form name="comment_add" data-key="comment_add-{{.ParentID}}">`, with the name of your resource.
- **The X of the edit window closes it on the server too.** It only hid the window in the browser, so the next Edit opened a window that nobody could see. The X now sends `cancel_edit`, as "Cancel" does. In an existing app with the kit `multi`, replace `lvt-el:toggleAttr:on:click="hidden" data-lvt-target="#edit-modal"` with `name="cancel_edit"`. The edit page (`--edit-mode page`) has no X any more, because it did nothing there.

## [v0.18.1] - 2026-12-26

### Changes

- fix(lvtpb): analytics turns off over the live connection too (#421) (293ee79)



## [v0.18.0] - 2026-12-26

### Changes

- feat(lvtpb): analytics shows how a PocketBase app is used (#420) (60ac8bc)



## [v0.17.0] - 2026-12-26

### Changes

- feat(lvtpb): backup keeps a continuous backup of a PocketBase app's data (#419) (8c7e330)



## [v0.16.0] - 2026-12-26

### Changes

- feat(lvtpb)!: the dashboard answers only in development mode (#418) (5fdbbdc)
- test(lvtpb): the list tests wait for their lists before the app closes (#416) (987b51f)



## [v0.15.7] - 2026-12-25

### Changes

- perf(lvtpb): a change wakes only the pages whose rows it changed (#415) (a1a1240)



## [v0.15.6] - 2026-12-23

### Changes

- fix: name the version of sqlc in the go.mod of a new app (#414) (c621749)



## [v0.15.5] - 2026-12-22

### Changes

- fix(lvtpb): QueryParams follow a link that changes only the query (#413) (d97eb1d)



## [v0.15.4] - 2026-12-21

### Changes

- test: a slot that shows one of two lists shows the new list in Chrome (#412) (75f8226)



## [v0.15.3] - 2026-12-21

### Changes

- feat(lvtpb): Remount runs Mount again on a page's open copies (#411) (34a7be7)
- fix: use LiveTemplate v0.39.9, where live updates escape each value for its place (#410) (b51639e)



## [v0.15.2] - 2026-12-21

### Changes

- fix(lvtpb): accept LVT_ALLOWED_ORIGINS in the cross-site check (#409) (b240231)



## [v0.15.1] - 2026-12-21

### Changes

- fix(lvtpb): a PocketBase route called from a page sees the page's language (#408) (3366bca)



## [v0.15.0] - 2026-12-21

### Changes

- feat(lvtpb): Config.Mount adds data to every page (#407) (b047a7f)



## [v0.14.0] - 2026-12-20

### Changes

- feat(lvtpb): sign in with the link in the code email (#406) (12983ad)



## [v0.13.0] - 2026-12-19

### Changes

- feat(lvtpb): ClaimLink hands a record to whoever opens its address (#405) (becca00)



## [v0.12.0] - 2026-12-19

### Changes

- feat(lvtpb): a page for addresses that do not exist (#404) (4107d02)



## [v0.11.0] - 2026-12-19

### Changes

- feat: tests for `lvt:"persist,sync"`, and steadier test helpers (eb7e238)
- test(e2e): a successful submit resets checkboxes and radios (#403) (235142b)



## [v0.10.0] - 2026-12-18

### Changes

- fix(lvtpb): a Required query guards actions, not only page loads (#401) (ecc758c)
- fix(testing): review fixes for the free-port Chrome start (5330ad8)
- fix(testing): let Docker pick the Chrome port (#367) (16614da)



## [v0.9.1] - 2026-12-17

### Changes

- fix: core v0.36.1, a variable assigned in a range keeps its value (#399) (995cd94)
- test(e2e): one user's tabs stay in step with no app code (2199366)



## [v0.9.0] - 2026-12-16

### Changes

- feat(lvtpb): sign a guest in from Mount on a page load (#398) (f8f756a)



## [v0.8.3] - 2026-12-15

### Changes

- feat: use core v0.34.0, so a page title built from data updates live (#396) (2065ff7)
- chore(lvtpb): name no app in comments (#395) (24f0948)



## [v0.8.2] - 2026-12-14

### Changes

- lvtpb: show a page's query parameters as .QueryParams (#394) (c6ba54b)



## [v0.8.1] - 2026-12-13

### Changes

- fix(lvtpb): shared relations in rule and filter; live rows on path-param pages (#393) (ee30595)



## [v0.8.0] - 2026-12-13

### Changes

- feat(lvtpb): pages in more than one language (#392) (0862dfe)
- feat(lvtpb): pages in folders, with path parameters (#391) (6186323)
- feat(lvtpb): sign visitors in as guests, without an account (#390) (9572833)



## [v0.7.2] - 2026-12-11

### Changes

- chore(deps): livetemplate v0.32.0; lvtpb pages no longer subscribe to be signed out (#389) (82bb7a8)



## [v0.7.1] - 2026-12-11

### Changes

- fix(lvtpb): "Show more" works with JavaScript off (#388) (cb3565d)



## [v0.7.0] - 2026-12-11

### Changes

- docs(lvtpb): starter guide for paged lists and live views (#387) (837db63)
- feat(lvtpb): keep view collections live (#386) (ed7d129)
- feat(lvtpb): page writes over the WebSocket carry the visitor (#385) (a3e5c47)
- feat(lvtpb): page long lists with Query(...).PageSize(n) (#383) (53a05ae)
- chore(deps): livetemplate v0.31.0; browser test for trailing scripts (#384) (9fceb94)



## [v0.6.0] - 2026-12-10

### Changes

- feat(lvtpb): verify before the first sign-in; starter guide for accounts (#382) (8765134)
- feat(lvtpb): sign in with another site through OAuth2 (#381) (a8699f4)
- feat(lvtpb): Expand related records on live queries (#380) (c368fc1)
- feat(lvtpb): account pages through PocketBase's own routes (M3 Phase 1) (#379) (973f82e)
- test: browser test for the client's duplicate key warning (5c702b2)
- test: check the committed go.mod for replace lines, not the working copy (#377) (1c43f8d)
- fix: lvt version after go install; say that views do not update live (#376) (2118aa7)



## [v0.5.2] - 2026-12-06

### Changes

- fix: go install github.com/livetemplate/lvt works again (#375) (8445533)



## [v0.5.1] - 2026-12-06

### Changes

- fix(lvtpb): a generated row's checkbox can be clicked (#374) (75d137d)



## [v0.5.0] - 2026-12-06

### Changes

- fix(lvtpb): require livetemplate v0.29.2, so field errors show with JavaScript off (#373) (bfd6502)
- fix(testing): WaitForWebSocketReady waits inside its own timeout (#372) (c93c93d)
- feat(lvtpb): starter AGENTS.md that an agent can build the app from (M2 Phase 3) (#371) (4c91c90)
- feat(lvtpb): file fields and lvt gen page (M2 Phase 2b) (#370) (6e1b8d3)
- feat(lvtpb): page writes under the collection rules, Go actions, named queries (M2 Phase 2a) (#369) (858a16b)



## [v0.4.0] - 2026-12-05

### Changes

- feat(lvtpb): live PocketBase pages, sign-in and lvt new --pocketbase (M2 Phase 1) (#368) (50c74a7)



## [v0.3.5] - 2026-12-03

### Changes

- fix(authz): keep forged livetemplate-id cookies out of users' session groups (#366) (e3f77f5)



## [v0.3.4] - 2026-12-03

### Changes

- chore(deps): upgrade livetemplate to v0.28.0 (24c484f)



## [v0.3.3] - 2026-12-03

### Changes

- fix(testing): select the markup generated resources render (6487603)
- fix(component): derive template lists from the embedded files (1c22c2c)



## [v0.3.2] - 2026-11-28

### Changes

- fix(testing): run the built server binary so test servers stop (#361) (ce24d1c)



## [v0.3.1] - 2026-11-25

### Changes

- chore(kits): drop the data-expected-value select workaround (#359) (73b12ce)
- chore(kits): drop scripts and an action the client replaced (#355) (ad05cc1)
- chore(deps): livetemplate v0.25.15; regenerate the two todos goldens (#354) (e924743)
- chore(deps): livetemplate v0.25.14; regenerate the counter reset golden (#353) (6d0ce02)
- test(e2e): cover lvt-on:click and form submits before the WebSocket opens (#352) (7bb62ca)
- test(e2e): custom-attribute click before the WebSocket opens (#351) (d09d5ae)
- test(e2e): a ctx.signal listener stops when the attribute goes and does not stack when it returns (#350) (386985c)
- docs(changelog): note the livetemplate v0.25.2 adoption and lvt/testing changes in v0.3.0 (#349) (146655c)



## [v0.3.0] - 2026-11-15

Adopts **livetemplate v0.25.2** (from v0.19.0), so apps that load the client through `ClientScriptURL` get **client 0.25.4**, including the `lvt-*` attribute handler registry (livetemplate#473). Also:

- **`lvt gen auth` apps build without a manual `go mod tidy`** (#345). Generated auth apps had been fetching `chromedp@latest`, which no longer compiles against `lvt/testing`.
- **`lvt/testing` removes `WaitForMessageCount` and `WaitForActionResponse`** (#348). Both polled client debug globals the client no longer sets, so they could only time out. To wait on or inspect WebSocket traffic, use `RecordWSFrames` and its logger.
- **`lvt/testing` honours `LVT_LOCAL_CLIENT_JS`** (#346): point it at a local client build to run the browser suite against an unreleased client.

### Changes

- fix: stop relying on client debug globals removed in client 58cf0c2 (#348) (e654def)
- chore(deps): adopt livetemplate v0.25.2 (serves client 0.25.4) (#347) (da89089)
- test(e2e): cover attribute queue, connect pass, census and delegatedEvents (#473) (#346) (3b9be42)
- fix(generator): generated auth apps build with lvt's chromedp, no manual tidy (#345) (d5f640e)
- test(e2e): cover the client's lvt-* attribute handler registry (#344) (86aefc1)



## [v0.2.1] - 2026-08-15

### Changes

- docs: drop the hype words from the mirrored CLI pages (#343) (08914ed)
- docs: point the cross-repo reference links at the docs site (#342) (5374b32)
- fix(release): refuse to bump on top of an unpublished release (#340) (beb5608)
- fix(release): survive an aborted release instead of leaving a half-bumped tree (#339) (dca2768)
- docs(changelog): note the v0.19.0 wire-format and recursion changes in v0.2.0 (d0d669c)



## [v0.2.0] - 2026-07-18

Adopts **livetemplate v0.19.0** (from v0.11.1). Two things matter for apps scaffolded or served by this CLI:

- **Range updates use a different wire format.** The differential range path now emits granular ops (`r`/`u`/`i`/`o`/`p`) instead of re-sending the whole range payload, so deep edits scope to the changed leaf. No app change is required, and published `@livetemplate/client` builds have handled the format since v0.8.2 — but any pinned client older than that should be moved forward.
- **Recursive `{{template}}` now renders.** Self-referential templates (file trees, comment threads, nested navigation) are supported rather than rejected at parse time.

### Changes

- chore(deps): adopt livetemplate v0.19.0 + land release-gated C8 goldens and e2e (#337) (bc1659c)
- test(e2e): migrate older WS-ready guards to WaitForWebSocketReady (closes #335) (#336) (f3a6dff)
- test(e2e): chromedp regression for livetemplate#414 + bump to v0.11.1 (#334) (2a7b37a)
- docs(roadmap): clarify lvt transport broadcast vs livetemplate topic publish (#333) (8cfe136)



## [v0.1.8] - 2026-05-21

### Changes

- Phase 6: lvt#331 fix + GOWORK=off + PollUntil helper + V14 key-assertion (v0.1.8-prep) (#332) (e3b78fa)



## [v0.1.7] - 2026-05-20

### Changes

- feat(broadcast)!: Phase 5 — pin livetemplate v0.10.0; rename Broadcast→ReloadClients; integrate V14 e2e (#330) (92b0848)
- chore: clear pre-existing lint baseline + add .golangci.yml config (#329) (3bd71f2)
- chore(scripts): fix pre-commit lint invocation for golangci-lint v2 (#328) (d2ffa33)
- test(e2e): chromedp coverage for lifecycle ergonomics (livetemplate#408) (#323) (e9f6628)
- test(e2e): pin explicit-submitter round-trip via chromedp (#321) (2ead2a9)
- chore: bump livetemplate to v0.9.0 (#320) (9cdf846)
- docs(README): cross-link to https://livetemplate.fly.dev docs site (#319) (f488d41)
- ci: dispatch livetemplate/docs sync on release tag (#318) (9c2715b)



## [v0.1.6] - 2026-05-02

### Changes

- feat(testing): add RecordWSFrames as canonical WS-frame capture helper (#317) (093d95f)
- test(e2e): regenerate todos goldens for streaming range Phase 4 (#316) (8f27b68)



## [v0.1.5] - 2026-04-27

### Changes

- fix(testing): respect test PORT/LVT_DEV_MODE over inherited env (#315) (7275c8f)



## [v0.1.4] - 2026-04-26

### Changes

- fix(testing): un-throttle Chrome container so server-pushed renders apply at 1Hz (#314) (e187813)
- refactor: replace scroll-sentinel id with lvt-scroll-sentinel attribute (#313) (03bca0d)
- feat: migrate add modal to native dialog + command/commandfor (#312) (1f01b84)
- fix: gracefully handle missing CSS instead of panicking (2f54313)



## [v0.1.3] - 2026-04-10

### Changes

- fix: exclude .worktrees/ from nested module tag discovery in release script (0e77a6d)
- fix: save screenshot to working directory for Claude CLI sandbox access (2ac2581)
- refactor: use claude CLI instead of Anthropic SDK for visual checks (ae46a2f)
- feat: add ValidateScreenshotWithLLM() for LLM-powered visual UI review (03fb143)
- feat: add ValidatePicoCSS() chromedp action for Pico CSS convention checking (82dce8c)
- fix(ci): fix YAML parse error in components-independence workflow (#310) (e7c8582)
- feat(testing): add ServeCSS for shared LiveTemplate CSS (1e9976a)



## [v0.1.2] - 2026-04-05

### Changes

- feat!: attribute reduction — client-side open/close + template migration (#292) (eb9cd54)
- fix(release): auto-tag nested Go modules on release (9843894)



## [v0.1.0] - 2025-11-03

Initial release of LVT CLI as a standalone package extracted from the LiveTemplate monorepo.

### Features

- **Code Generation**
  - Generate CRUD resources with models, handlers, and views
  - Generate standalone views
  - Generate complete applications
  - Field parsing and validation

- **Kit System**
  - Built-in kits: Tailwind CSS, Bulma, Pico CSS, None
  - Kit cascade: Project → User → System
  - ~60 CSS helper methods per kit
  - Component templates
  - Generator templates
  - Kit creation and customization tools
  - Kit validation

- **Development Server**
  - Hot reload via WebSocket
  - File watching with fsnotify
  - Automatic browser refresh
  - Serves static assets
  - Live template rendering

- **Database Tools**
  - Migration creation and management
  - Seeder creation and execution
  - SQLite and modernc.org/sqlite support
  - Migration status tracking

- **Stack Generators**
  - Docker configurations
  - Systemd service files
  - Deployment scripts

- **Interactive UI**
  - Terminal UI for app creation
  - Resource generator wizard
  - View generator wizard
  - Built with Bubble Tea and Lipgloss

- **Testing Utilities**
  - E2E test helpers
  - Chromedp integration for browser testing
  - Test server utilities
  - Golden file testing

### Infrastructure

- **Release Automation**: Automated release script with version synchronization
- **CI/CD**: GitHub Actions workflows
- **Pre-commit Hooks**: Go formatting, linting, and testing
- **GoReleaser**: Multi-platform binary builds
- **Version Tracking**: VERSION file for release management

### Documentation

- Complete README with examples
- Contributing guidelines
- Version synchronization strategy with core library

### Related Versions

- Core Library: v0.1.0
- Client Library: v0.1.0
- Examples: v0.1.0

---

## Version Synchronization

LVT follows the LiveTemplate core library's major.minor version (X.Y):

- Patch versions (X.Y.Z) are independent
- Minor/major versions must match core library
- See README.md for details
