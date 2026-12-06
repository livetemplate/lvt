package lvtpb

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// Phase 2b audit: files go through PocketBase's own routes, in process.

func TestAudit_F_FilesThroughRouter(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	a.tasks.ViewRule = types.Pointer("owner = @request.auth.id")
	a.tasks.CreateRule = types.Pointer("@request.auth.id != '' && @request.body.owner = @request.auth.id")
	a.tasks.Fields.Add(
		&core.FileField{Name: "cover", MaxSelect: 1, MaxSize: 1024, Protected: true},
		&core.DateField{Name: "due"},
	)
	if err := a.Save(a.tasks); err != nil {
		t.Fatal(err)
	}
	mux := auditMux(t, a)

	// F1: multipart with @jsonPayload and a file part creates the record.
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	payload, _ := json.Marshal(map[string]any{"title": "with file", "owner": a.alice.Id, "due": "2026-12-24T10:30"})
	_ = w.WriteField("@jsonPayload", string(payload))
	part, _ := w.CreateFormFile("cover", "note.txt")
	_, _ = part.Write([]byte("hello file"))
	_ = w.Close()
	req := httptest.NewRequest("POST", "/api/collections/"+a.tasks.Name+"/records", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	token, _ := a.alice.NewAuthToken()
	req.Header.Set("Authorization", token)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var row map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &row)
	if rec.Code != 200 || row["cover"] == "" {
		t.Fatalf("F1 multipart create: %d %s", rec.Code, rec.Body.String())
	}
	// F3: PocketBase drops a datetime-local value ("2026-12-24T10:30")
	// without an error, so lvtpb's formData converts date fields (formDate).
	if row["due"] != "" {
		t.Errorf("F3 PocketBase now accepts datetime-local (%v); formDate may be unneeded", row["due"])
	}

	// F2: the protected file is served with alice's file token, not without.
	get := func(tok string) int {
		path := "/api/files/" + a.tasks.Name + "/" + row["id"].(string) + "/" + row["cover"].(string)
		if tok != "" {
			path += "?token=" + tok
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		_, _ = io.Copy(io.Discard, rec.Body)
		return rec.Code
	}
	aliceTok, _ := a.alice.NewFileToken()
	bobTok, _ := a.bob.NewFileToken()
	if got := get(aliceTok); got != 200 {
		t.Errorf("F2 alice's file token: %d, want 200", got)
	}
	if got := get(""); got == 200 {
		t.Errorf("F2 no token: %d, want a refusal", got)
	}
	if got := get(bobTok); got == 200 {
		t.Errorf("F2 bob's file token: %d, want a refusal (view rule)", got)
	}
}
