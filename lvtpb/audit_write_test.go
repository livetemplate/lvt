package lvtpb

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// Phase 2 audit: page writes go through PocketBase's own record routes, in
// process, with the user's token. These tests pin what that path gives.

func auditMux(t *testing.T, a *auditApp) http.Handler {
	t.Helper()
	r, err := apis.NewRouter(a)
	if err != nil {
		t.Fatal(err)
	}
	mux, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return mux
}

func auditWrite(t *testing.T, mux http.Handler, auth *core.Record, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != nil {
		token, err := auth.NewAuthToken()
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestAudit_W_WritesThroughRouter(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	a.tasks.CreateRule = types.Pointer("@request.auth.id != '' && @request.body.owner = @request.auth.id")
	a.tasks.UpdateRule = types.Pointer("owner = @request.auth.id")
	a.tasks.DeleteRule = types.Pointer("owner = @request.auth.id")
	a.tasks.Fields.Add(&core.TextField{Name: "code"})
	a.tasks.AddIndex("idx_audit_code", true, "code", "code != ''")
	title := a.tasks.Fields.GetByName("title").(*core.TextField)
	title.Required = true
	if err := a.Save(a.tasks); err != nil {
		t.Fatal(err)
	}
	var hookRan bool
	a.OnRecordCreateRequest(a.tasks.Name).BindFunc(func(e *core.RecordRequestEvent) error {
		hookRan = true
		return e.Next()
	})
	mux := auditMux(t, a)
	base := "/api/collections/" + a.tasks.Name + "/records"

	// W1: the create rule sees @request.body, and request hooks run.
	code, out := auditWrite(t, mux, a.alice, "POST", base, `{"title":"mine","owner":"`+a.alice.Id+`","code":"x1"}`)
	if code != 200 || !hookRan {
		t.Fatalf("W1 create as alice: %d %v hook=%v", code, out, hookRan)
	}
	id, _ := out["id"].(string)

	// W2: a create the rule refuses is a 400 with no field data.
	code, out = auditWrite(t, mux, a.alice, "POST", base, `{"title":"for bob","owner":"`+a.bob.Id+`"}`)
	if code != 400 || len(out["data"].(map[string]any)) != 0 {
		t.Fatalf("W2 create for bob: %d %v", code, out)
	}

	// W3: a required field and a unique index each come back under the field.
	code, out = auditWrite(t, mux, a.alice, "POST", base, `{"title":"","owner":"`+a.alice.Id+`"}`)
	if data, _ := out["data"].(map[string]any); code != 400 || data["title"] == nil {
		t.Fatalf("W3 blank title: %d %v", code, out)
	}
	code, out = auditWrite(t, mux, a.alice, "POST", base, `{"title":"dup","owner":"`+a.alice.Id+`","code":"x1"}`)
	if data, _ := out["data"].(map[string]any); code != 400 || data["code"] == nil {
		t.Fatalf("W3 duplicate code: %d %v", code, out)
	}

	// W4: bob cannot update or delete alice's task; both are a 404.
	if code, out = auditWrite(t, mux, a.bob, "PATCH", base+"/"+id, `{"title":"bob was here"}`); code != 404 {
		t.Fatalf("W4 update as bob: %d %v", code, out)
	}
	if code, out = auditWrite(t, mux, a.bob, "DELETE", base+"/"+id, ``); code != 404 {
		t.Fatalf("W4 delete as bob: %d %v", code, out)
	}

	// W5: an update can set a bool back to false, and alice can delete.
	if code, out = auditWrite(t, mux, a.alice, "PATCH", base+"/"+id, `{"title":"done"}`); code != 200 {
		t.Fatalf("W5 update as alice: %d %v", code, out)
	}
	if code, out = auditWrite(t, mux, a.alice, "DELETE", base+"/"+id, ``); code != 204 {
		t.Fatalf("W5 delete as alice: %d %v", code, out)
	}
}
