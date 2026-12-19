package testing

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/chromedp"
)

// cdnCache holds each CDN asset the test binary has fetched, by URL.
var cdnCache sync.Map // url -> cdnAsset

type cdnAsset struct {
	body        []byte
	contentType string
}

// cdnFetch returns a CDN asset, fetching it once per test binary.
func cdnFetch(url string) (cdnAsset, error) {
	if a, ok := cdnCache.Load(url); ok {
		return a.(cdnAsset), nil
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return cdnAsset{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return cdnAsset{}, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return cdnAsset{}, err
	}
	a := cdnAsset{body: body, contentType: resp.Header.Get("Content-Type")}
	cdnCache.Store(url, a)
	return a, nil
}

// ServeCDNFromCache answers the browser's requests to the CDN from this
// process. A test that starts a fresh browser per scenario has a cold cache
// each time, and under load the CDN fetch for the client script or the
// stylesheet ahead of it can stall for longer than any wait, which leaves the
// page without a client. Fetching each asset once here removes that
// dependency. Run it before Navigate.
func ServeCDNFromCache(ctx context.Context) chromedp.Action {
	chromedp.ListenTarget(ctx, func(ev interface{}) {
		e, ok := ev.(*fetch.EventRequestPaused)
		if !ok {
			return
		}
		go func() {
			c := chromedp.FromContext(ctx)
			execCtx := cdp.WithExecutor(ctx, c.Target)
			a, err := cdnFetch(e.Request.URL)
			if err != nil {
				// Let the browser try the network itself.
				_ = fetch.ContinueRequest(e.RequestID).Do(execCtx)
				return
			}
			_ = fetch.FulfillRequest(e.RequestID, http.StatusOK).
				WithResponseHeaders([]*fetch.HeaderEntry{
					{Name: "Content-Type", Value: a.contentType},
					{Name: "Access-Control-Allow-Origin", Value: "*"},
				}).
				WithBody(base64.StdEncoding.EncodeToString(a.body)).
				Do(execCtx)
		}()
	})
	return fetch.Enable().WithPatterns([]*fetch.RequestPattern{
		{URLPattern: "https://cdn.jsdelivr.net/*"},
	})
}
