# LiveTemplate Testing Framework

An e2e testing framework for LiveTemplate applications. It cuts test boilerplate by 85-90%.

## Installation

```bash
go get github.com/livetemplate/livetemplate/cmd/lvt/testing
```

## Quick Start

```go
package main

import (
    "testing"
    lvttest "github.com/livetemplate/livetemplate/cmd/lvt/testing"
)

func TestMyApp(t *testing.T) {
    // Setup test environment (Chrome + Server)
    test := lvttest.Setup(t, &lvttest.SetupOptions{
        AppPath: "./main.go",
    })
    defer test.Cleanup()

    // Navigate to page
    test.Navigate("/")

    // Create assertion helper
    assert := lvttest.NewAssert(test)

    // Run assertions
    assert.PageContains("Welcome")
    assert.WebSocketConnected()
    assert.NoConsoleErrors()
}
```

## Features

### Automatic Setup
- **Chrome Management**: Automatically starts/stops Docker Chrome or local Chrome
- **Server Management**: Starts your Go server on free port
- **WebSocket Ready**: Waits for LiveTemplate WebSocket connection
- **Cleanup**: Automatic teardown of all resources

### Starting only the server

`StartServer` builds your server, runs it on a free port, waits until it
answers, and stops it when the test ends. Use it when you drive the browser or
HTTP client yourself.

```go
srv := lvttest.StartServer(t, lvttest.ServerOptions{
    Package:     "./cmd",                      // what `go build` compiles
    Env:         []string{"MOUNT_PATH=/app/"}, // added after PORT and LVT_DEV_MODE=true
    ReadyPath:   "/app/",                      // polled until it answers
    ReadyStatus: http.StatusOK,                // 0 accepts any status
})
resp, err := http.Get(srv.URL + "/app/")
```

`srv.Logs` holds the server's stdout and stderr, and they are printed when
the test fails. Call `srv.Stop()` to stop the server before the test ends.

Because `go run` starts the compiled server as a child process, killing
`go run` leaves the server running. `StartServer` runs the built binary
itself, named `lvt-test-server`, so `pgrep -f lvt-test-server` after a test
run should find nothing.

### Two tabs of one visitor

The tabs of one browser share their cookies, so they are one session.
`AppInTwoTabs` builds and starts your server and opens the page in two
connected tabs. When the test fails, each tab prints its console, its
WebSocket messages and its HTML.

```go
first, second := lvttest.AppInTwoTabs(t, "./cmd")

first.Click(t, `button[name="increment"]`)
second.WaitText(t, "h1", "Counter: 1")
```

To test against a server that already runs, use `TwoTabs(t, url)`. For one tab
at a time, use `NewBrowser(t)` and `OpenTab(t, browser, url)`. These functions
start Chrome from your `PATH`, not from Docker.

### Loggers
```go
// Browser console logs
test.Console.GetLogs()
test.Console.GetErrors()
test.Console.PrintErrors()

// Server logs
test.Server.FindLog("pattern")
test.Server.PrintLast(10)

// WebSocket messages
test.WebSocket.GetMessages()
test.WebSocket.CountByDirection("sent")
test.WebSocket.Print()
```

### 17 Built-in Assertions
```go
assert := lvttest.NewAssert(test)

// Content
assert.PageContains("text")
assert.PageNotContains("text")

// Elements
assert.ElementExists("selector")
assert.ElementNotExists("selector")
assert.ElementVisible("selector")
assert.ElementHidden("selector")
assert.ElementCount("selector", 5)

// Text
assert.TextContent("selector", "exact text")
assert.TextContains("selector", "substring")

// Attributes & Classes
assert.AttributeValue("selector", "data-id", "123")
assert.HasClass("selector", "active")
assert.NotHasClass("selector", "disabled")

// Tables
assert.TableRowCount(10)

// Forms
assert.FormFieldValue("input[name='email']", "test@example.com")

// Validation
assert.WebSocketConnected()
assert.NoTemplateErrors()
assert.NoConsoleErrors()
```

### CRUD Testing
```go
crud := lvttest.NewCRUDTester(test, "/products")

// Create with typed fields
crud.Create(
    lvttest.TextField("name", "Widget"),
    lvttest.FloatField("price", 29.99),
    lvttest.IntField("quantity", 100),
    lvttest.BoolField("enabled", true),
)

// Verify existence
crud.VerifyExists("Widget")

// Edit: clicks button[name="edit"][data-id="record-id"], fills the fields
// inside form[name="update"] and submits it
crud.Edit("record-id", lvttest.TextField("name", "Gadget"))

// Delete: clicks the record's delete button and accepts its confirm() prompt
crud.Delete("record-id")
```

`Edit` and `Delete` find a record by the `data-id` on its buttons, which is the
record's ID. They select the markup `lvt gen resource` renders:

| Helper | Clicks |
|--------|--------|
| `Edit(id, fields...)` | `button[name="edit"][data-id="<id>"]` or `[lvt-on:click="edit"][data-id="<id>"]`, then `form[name="update"] button[type="submit"]` |
| `Delete(id)` | `button[name="delete"][data-id="<id>"]` or `[lvt-on:click="delete"][data-id="<id>"]` |

`Edit` waits for the form to hold the record's ID
(`form[name="update"] input[name="id"][value="<id>"]`), replaces each field's
current value, and returns once the form has closed. `Delete` opens the record's edit form first when the delete button
lives there, which is where the default templates put it.

### Modal Testing
```go
modal := lvttest.NewModalTester(test).
    WithModalSelector("#edit-modal")

// Open by action: clicks button[name="edit"] or [lvt-on:click="edit"]
modal.OpenByAction("edit")

// Verify visibility
modal.VerifyVisible()

// Fill form
modal.FillForm(
    lvttest.TextField("name", "New Item"),
)

// Click button
modal.ClickButton("Create")

// Wait for close
modal.WaitForClose(2 * time.Second)
```

## Chrome Modes

### Docker (Default)
```go
test := lvttest.Setup(t, &lvttest.SetupOptions{
    AppPath:    "./main.go",
    ChromeMode: lvttest.ChromeDocker, // default
})
```

### Local Chrome
```go
test := lvttest.Setup(t, &lvttest.SetupOptions{
    AppPath:    "./main.go",
    ChromeMode: lvttest.ChromeLocal,
    ChromePath: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
})
```

### Testing an unreleased client build

The browser tests load the published `@livetemplate/client` bundle. To run them
against a local build instead, point `LVT_LOCAL_CLIENT_JS` at it:

```bash
LVT_LOCAL_CLIENT_JS=../client/dist/livetemplate-client.browser.js \
  go test -tags browser ./e2e/...
```

A relative path resolves against the test package's directory (`e2e/` above),
which is where `go test` runs it. `GetClientLibraryJS` (and so
`ServeClientLibrary`) then serves that file and
logs `[lvt/testing] Using local client library <path> (<n> bytes)`; an
unreadable path panics with an error naming it.

## Field Types

```go
// All field types for form filling
lvttest.TextField("name", "value")
lvttest.TextAreaField("description", "long text")
lvttest.IntField("quantity", 42)
lvttest.FloatField("price", 19.99)
lvttest.BoolField("enabled", true)
lvttest.SelectField("category", "Electronics")
```

## Examples

See `examples/testing/` for complete examples:
- `01_basic/` - Simple smoke test
- `02_crud/` - Full CRUD operations
- `03_debugging/` - Console & debugging
- `04_assertions/` - All assertion types
- `05_modal/` - Modal interactions

## Code Reduction

**Before (Manual Setup):**
```go
// ~100 lines of boilerplate
func TestManual(t *testing.T) {
    serverPort, _ := e2etest.GetFreePort()

    // Leaks: go run starts the server as a child process, and Kill
    // stops only go run.
    serverCmd := exec.Command("go", "run", "main.go")
    serverCmd.Env = append([]string{"PORT=" + fmt.Sprintf("%d", serverPort)}, ...)
    serverCmd.Start()
    defer serverCmd.Process.Kill()

    time.Sleep(2 * time.Second)

    // Docker picks the Chrome port, so no other process can take it first.
    chromePort, _ := e2etest.StartDockerChromeOnFreePort(t)
    defer e2etest.StopDockerChrome(t, chromePort)

    allocCtx, allocCancel := chromedp.NewRemoteAllocator(...)
    defer allocCancel()

    ctx, cancel := chromedp.NewContext(allocCtx, ...)
    defer cancel()

    ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
    defer cancel()

    var html string
    chromedp.Run(ctx,
        chromedp.Navigate(fmt.Sprintf("http://localhost:%d", serverPort)),
        chromedp.WaitVisible("h1", chromedp.ByQuery),
        chromedp.OuterHTML("body", &html, chromedp.ByQuery),
    )

    if !strings.Contains(html, "Welcome") {
        t.Error("Page title not found")
    }
}
```

**After (With Framework):**
```go
// ~10 lines - 90% reduction!
func TestFramework(t *testing.T) {
    test := lvttest.Setup(t, &lvttest.SetupOptions{
        AppPath: "./main.go",
    })
    defer test.Cleanup()

    test.Navigate("/")

    assert := lvttest.NewAssert(test)
    assert.PageContains("Welcome")
}
```

## Generated Tests

When using `lvt gen`, tests are automatically generated with the framework:

```bash
lvt gen products name price:float quantity:int
```

Generates:
```go
func TestProductsE2E(t *testing.T) {
    test := lvttest.Setup(t, &lvttest.SetupOptions{
        AppPath: "../../cmd/myapp/main.go",
    })
    defer test.Cleanup()

    test.Navigate("/products")

    assert := lvttest.NewAssert(test)
    crud := lvttest.NewCRUDTester(test, "/products")

    // Automatic CRUD testing
    crud.Create(
        lvttest.TextField("name", "Test Product"),
        lvttest.FloatField("price", 29.99),
        lvttest.IntField("quantity", 100),
    )

    crud.VerifyExists("Test Product")
}
```

## Requirements

- **Docker** (for ChromeDocker mode) OR **Local Chrome** (for ChromeLocal mode)
- **Go 1.21+**

## Best Practices

1. **Skip in short mode**:
   ```go
   if testing.Short() {
       t.Skip("Skipping E2E test in short mode")
   }
   ```

2. **Use subtests**: Group related tests with `t.Run()`

3. **Print debug info on failure**:
   ```go
   if err := assert.NoConsoleErrors(); err != nil {
       test.Console.PrintErrors()
       test.WebSocket.PrintLast(10)
       t.Error(err)
   }
   ```

4. **Clean up test data**: Use `defer` for cleanup operations

5. **Use descriptive test names**: Make failures easy to understand

## Troubleshooting

### Chrome Container Issues
```bash
# Restart Docker
docker restart <chrome-container>

# Check logs
docker logs <chrome-container>
```

### WebSocket Connection Timeout
- Increase timeout in SetupOptions
- Check server logs with `test.Server.Print()`
- Verify WebSocket initialization in browser console

### Test Flakiness
- Use `WaitFor*` methods instead of `Sleep`
- Check console errors: `test.Console.PrintErrors()`
- Monitor WebSocket messages: `test.WebSocket.Print()`

## API Reference

### Core Types

**E2ETest**
- `Context` - chromedp context
- `ServerPort` - allocated server port
- `ChromePort` - allocated Chrome debug port
- `Console` - ConsoleLogger
- `Server` - ServerLogger
- `WebSocket` - WSMessageLogger

**SetupOptions**
- `AppPath` (required) - Path to main.go
- `Port` - Server port (auto if 0)
- `Timeout` - Test timeout (default 60s)
- `ChromeMode` - Docker/Local/Shared
- `ChromePath` - Path to Chrome binary

**ServerOptions** (for `StartServer`)
- `Package` - What `go build` compiles, such as `./cmd` or `main.go`
- `BinaryPath` - A pre-built binary; skips the build
- `Port` - Server port (auto if 0)
- `Env` - Extra environment variables
- `ReadyPath`, `ReadyStatus`, `ReadyTimeout` - The readiness check (default `/`, any status, 10s)

**Server**
- `Port`, `URL` - Where the server listens
- `Cmd` - The server process
- `Logs` - Its stdout and stderr
- `Stop()` - Stops it; also runs when the test ends

**Assert**
- 17 assertion methods
- All return `error` (nil on success)
- All use `T.Helper()` for proper error reporting

**CRUDTester**
- `Create(fields ...Field)` - Create record
- `Edit(id, fields ...Field)` - Update record
- `Delete(id)` - Delete record
- `VerifyExists(text)` - Check presence
- `VerifyNotExists(text)` - Check absence

**ModalTester**
- `OpenByAction(action)` - Click `button[name="<action>"]` or `[lvt-on:click="<action>"]` to open the modal
- `CloseByAction(action)` - Click the same selector for the closing action, such as `cancel_edit`
- `VerifyVisible()` - Check visibility
- `VerifyHidden()` - Check hidden
- `FillForm(fields ...Field)` - Fill modal form
- `WaitForOpen(timeout)` - Wait for modal
- `WaitForClose(timeout)` - Wait for close

**Wait Utilities**
- `WaitFor(condition, timeout)` - Wait for JavaScript condition to be true
- `WaitForText(selector, text, timeout)` - Wait for element text to contain substring
- `WaitForCount(selector, count, timeout)` - Wait for specific element count
- `WaitForWebSocketReady(timeout)` - Wait for WebSocket connection and initial sync

## License

Same as LiveTemplate project.

## Contributing

Contributions welcome! Please ensure:
- All tests pass
- Code is formatted with `go fmt`
- Examples work correctly
- Documentation is updated
