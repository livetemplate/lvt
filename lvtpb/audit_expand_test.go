package lvtpb

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// TestAudit_M3_A2_EnrichOutsideRequest: apis.EnrichRecords with a
// RequestEvent built outside a request expands a relation exactly as
// PocketBase's list API does: the related record shows only to a user that
// its view rule lets see it.
func TestAudit_M3_A2_EnrichOutsideRequest(t *testing.T) {
	a := newAuditApp(t, "")
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.ViewRule = types.Pointer("id = @request.auth.id")
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	task := a.addTask(t, a.alice, "alice's", "t1")
	mux := auditMux(t, a)

	for _, user := range []*core.Record{a.alice, a.bob} {
		e := &core.RequestEvent{App: a}
		e.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		e.Auth = user
		e.Set(core.RequestEventKeyInfoContext, core.RequestInfoContextRealtime)
		rec, err := a.FindRecordById(a.tasks, task.Id)
		if err != nil {
			t.Fatal(err)
		}
		if err := apis.EnrichRecords(e, []*core.Record{rec}, "owner"); err != nil {
			t.Fatalf("%s: %v", user.Email(), err)
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}

		status, list := auditWrite(t, mux, user, http.MethodGet, "/api/collections/audit_tasks/records?expand=owner", "")
		if status != http.StatusOK {
			t.Fatalf("%s: list API answered %d: %v", user.Email(), status, list)
		}
		items, _ := list["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("%s: list API gave %d items", user.Email(), len(items))
		}
		wantJSON, _ := json.Marshal(items[0].(map[string]any)["expand"])
		gotJSON, _ := json.Marshal(got["expand"])
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("%s: expand = %s, list API = %s", user.Email(), gotJSON, wantJSON)
		}
		_, shown := got["expand"].(map[string]any)["owner"]
		if want := user.Id == a.alice.Id; shown != want {
			t.Errorf("%s: owner expanded = %v, want %v", user.Email(), shown, want)
		}
	}
}
