package lvtpb

import (
	"fmt"
	"net"
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// dashboardPath is where PocketBase serves its dashboard.
const dashboardPath = "/_/"

// collectionsAPI is the start of the address of a collection's API.
const collectionsAPI = "/api/collections/"

// bindDashboard closes PocketBase's dashboard unless the app is in
// development mode or Config.Dashboard is set. The dashboard signs in to
// the whole database, so a server that anyone can reach offers no page
// and no API to sign in to it, and makes no first superuser with a link
// to it in the log.
func (s *server) bindDashboard(se *core.ServeEvent) {
	if s.cfg.Dashboard {
		return
	}
	if se.App.IsDev() {
		if se.Server != nil && !loopback(se.Server.Addr) {
			se.App.Logger().Warn("Development mode serves PocketBase's dashboard, and this server listens beyond this machine. Start it with --dev=false to close the dashboard.", "address", se.Server.Addr)
		}
		return
	}
	se.InstallerFunc = nil
	// PocketBase's start message names the dashboard's address.
	if se.StartBannerFunc != nil {
		se.StartBannerFunc = startBanner
	}
	// The batch and realtime routes do not come through here for what they
	// carry. A batch only writes records and realtime signs nobody in, so
	// check both again when PocketBase's version changes.
	se.Router.BindFunc(func(e *core.RequestEvent) error {
		path := e.Request.URL.Path
		if path+"/" == dashboardPath || strings.HasPrefix(path, dashboardPath) || s.superuserAPI(e.Request) {
			return s.notFound(e)
		}
		return e.Next()
	})
}

// superuserAPI reports whether r asks for the API of the superuser
// collection, which signs a superuser in. PocketBase takes a collection
// by its name in any case or by its id, so it is PocketBase that says
// which collection the address names.
func (s *server) superuserAPI(r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, collectionsAPI)
	if !ok {
		return false
	}
	name, _, _ := strings.Cut(rest, "/")
	col, err := s.app.FindCachedCollectionByNameOrId(name)
	return err == nil && col.Name == core.CollectionNameSuperusers
}

// loopback reports whether a server that listens on addr answers this
// machine only.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// startBanner is the start message of a server without the dashboard.
func startBanner(baseURL string) {
	fmt.Println("Server started at " + baseURL)
	fmt.Println("> REST API:  " + baseURL + "/api/")
	fmt.Println("> Dashboard: off outside development mode (serve --dev, or lvtpb.Config.Dashboard)")
}
