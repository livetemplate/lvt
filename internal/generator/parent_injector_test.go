package generator

import (
	"fmt"
	"strings"
	"testing"
)

func newChildData() ResourceData {
	return ResourceData{
		PackageName:            "comments",
		ModuleName:             "testapp",
		ResourceName:           "Comments",
		ResourceNameLower:      "comments",
		ResourceNameSingular:   "Comment",
		ResourceNamePlural:     "Comments",
		TableName:              "comments",
		ParentResource:         "posts",
		ParentPackageName:      "posts",
		ParentResourceSingular: "Post",
		ParentReferenceField:   "post_id",
		IsEmbedded:             true,
		Fields: []FieldData{
			{Name: "post_id", GoType: "string", IsReference: true, ReferencedTable: "posts"},
			{Name: "author", GoType: "string"},
			{Name: "text", GoType: "string"},
		},
	}
}

const parentGoTemplate = `package posts

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/livetemplate/livetemplate"
	"testapp/database/models"
)

type PostsItem = models.Post

type PostsController struct {
	Queries *models.Queries
}

type PostsState struct {
	Title        string        ` + "`" + `json:"title"` + "`" + `
	EditingID    string        ` + "`" + `json:"editing_id"` + "`" + `
	EditingPosts *PostsItem    ` + "`" + `json:"editing_posts"` + "`" + `
	LastUpdated   string        ` + "`" + `json:"last_updated"` + "`" + `
	IsEditingMode bool          ` + "`" + `json:"is_editing_mode"` + "`" + `
}

func (c *PostsController) View(state PostsState, ctx *livetemplate.Context) (PostsState, error) {
	state.EditingID = "test-id"
	state.LastUpdated = formatTime()
	return state, nil
}

func (c *PostsController) Mount(state PostsState, ctx *livetemplate.Context) (PostsState, error) {
	// Page mode: check if navigating to a detail URL via _resource_id query param
	resourceID := ctx.GetString("_resource_id")
	if resourceID != "" {
		state.EditingID = resourceID
		dbCtx := context.Background()
		postss, err := c.Queries.GetAllPosts(dbCtx)
		if err != nil {
			return state, fmt.Errorf("failed to load postss: %w", err)
		}
		for _, item := range postss {
			if item.ID == resourceID {
				itemCopy := item
				state.EditingPosts = &itemCopy
				break
			}
		}
		return state, nil
	}
	state.EditingID = ""
	state.EditingPosts = nil
	return c.loadPostss(state, context.Background())
}

func (c *PostsController) loadPostss(state PostsState, ctx context.Context) (PostsState, error) {
	return state, nil
}

func formatTime() string {
	return time.Now().Format("2006-01-02 15:04:05")
}

func Handler(queries *models.Queries) http.Handler {
	controller := &PostsController{
		Queries: queries,
	}

	initialState := &PostsState{
		Title:       "Posts Management",
		LastUpdated: formatTime(),
	}

	tmpl := livetemplate.Must(livetemplate.New("posts",
		livetemplate.WithParseFiles("app/posts/posts.tmpl"),
		livetemplate.WithDevMode(false),
	))

	handler := tmpl.Handle(controller, livetemplate.AsState(initialState))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	})
}
`

const parentTmplTemplate = `{{define "detailPage"}}
  {{if .EditingPosts}}
  <!-- View Mode -->
  <div style="display: flex;">
    <a href="/posts">Back</a>
    <button lvt-click="delete" lvt-data-id="{{.EditingID}}" onclick="return confirm('Are you sure?')">Delete</button>
  </div>

  <!-- Detail Content -->
  <h2>Post Details</h2>

  <div style="max-width: 600px;">
    <div>
      <label>Title</label>
      <div>{{.EditingPosts.Title}}</div>
    </div>
  </div>
  {{end}}
{{end}}
`

func TestEmbedChild_HandlerModifications(t *testing.T) {
	childData := newChildData()
	src, err := embedChild(parentGoTemplate, childData)
	if err != nil {
		t.Fatalf("embedChild failed: %v", err)
	}

	// Verify import was added
	if !strings.Contains(src, `"testapp/app/comments"`) {
		t.Error("expected child import to be added")
	}

	// Verify state field was added
	if !strings.Contains(src, `Comments *comments.EmbeddedState`) {
		t.Error("expected Comments field to be added to PostsState")
	}

	// Verify controller field was added
	if !strings.Contains(src, `CommentsCtrl *comments.EmbeddedController`) {
		t.Error("expected CommentsCtrl field to be added to PostsController")
	}

	// Verify controller initialization
	if !strings.Contains(src, `controller.CommentsCtrl = comments.NewEmbeddedController(queries)`) {
		t.Error("expected child controller initialization")
	}

	// Verify initial state includes child state
	if !strings.Contains(src, `Comments: &comments.EmbeddedState{}`) {
		t.Error("expected child state initialization")
	}

	// Verify ParseFiles includes child template
	if !strings.Contains(src, `livetemplate.WithParseFiles("app/posts/posts.tmpl", "app/comments/comments.tmpl")`) {
		t.Error("expected child template to be added to WithParseFiles")
	}

	// Verify forwarding methods have correct names (not doubled like CommentAddAdd)
	for _, method := range []string{"CommentAdd", "CommentEdit", "CommentUpdate", "CommentDelete", "CommentCancelEdit"} {
		sig := fmt.Sprintf("func (c *PostsController) %s(", method)
		if !strings.Contains(src, sig) {
			t.Errorf("expected forwarding method signature %q to be generated", sig)
		}
		// Verify no doubled names
		doubled := method + strings.TrimPrefix(method, "Comment")
		doubledSig := fmt.Sprintf("func (c *PostsController) %s(", doubled)
		if strings.Contains(src, doubledSig) {
			t.Errorf("found doubled method name %q — should be %q", doubled, method)
		}
	}

	// Verify View method loads child data
	if !strings.Contains(src, `c.CommentsCtrl.Load(state.Comments`) {
		t.Error("expected child loading in View method")
	}

	// Verify Mount method loads child data in page-mode detail branch
	mountMethod := strings.Index(src, `func (c *PostsController) Mount(`)
	if mountMethod == -1 {
		t.Fatal("expected Mount method in fixture")
	}
	afterMount := src[mountMethod:]
	if !strings.Contains(afterMount, `c.CommentsCtrl.Load(state.Comments, context.Background(), resourceID)`) {
		t.Error("expected child loading in Mount page-mode detail branch")
	}

	// Note: The new handler template uses a single shared handler (no resourceState).
	// resourceState injection steps are backward-compat no-ops when the pattern is absent.
}

func TestEmbedChild_Idempotent(t *testing.T) {
	childData := newChildData()

	// Inject twice
	src, err := embedChild(parentGoTemplate, childData)
	if err != nil {
		t.Fatalf("first injection failed: %v", err)
	}
	src, err = embedChild(src, childData)
	if err != nil {
		t.Fatalf("second injection failed: %v", err)
	}

	// Verify no duplication
	count := strings.Count(src, `Comments *comments.EmbeddedState`)
	if count != 1 {
		t.Errorf("expected exactly 1 Comments field, got %d", count)
	}

	count = strings.Count(src, `CommentsCtrl *comments.EmbeddedController`)
	if count != 1 {
		t.Errorf("expected exactly 1 CommentsCtrl field, got %d", count)
	}
}

func TestEmbedChildTemplate(t *testing.T) {
	childData := newChildData()
	src, err := embedChildTemplate(parentTmplTemplate, childData)
	if err != nil {
		t.Fatalf("embedChildTemplate failed: %v", err)
	}

	// Verify child section template call was added
	if !strings.Contains(src, `{{template "comments:section" .Comments}}`) {
		t.Error("expected child section template call to be inserted")
	}
}

func TestEmbedChildTemplate_Idempotent(t *testing.T) {
	childData := newChildData()

	// Inject twice
	src, err := embedChildTemplate(parentTmplTemplate, childData)
	if err != nil {
		t.Fatalf("first injection failed: %v", err)
	}
	src, err = embedChildTemplate(src, childData)
	if err != nil {
		t.Fatalf("second injection failed: %v", err)
	}

	count := strings.Count(src, `{{template "comments:section" .Comments}}`)
	if count != 1 {
		t.Errorf("expected exactly 1 child section call, got %d", count)
	}
}

// TestEmbedChild_OlderHandler: the handler that lvt v0.18.1 wrote gets the option
// WithParseFiles. With a different call of ParseFiles, lvt says what to change.
func TestEmbedChild_OlderHandler(t *testing.T) {
	const option = "\t\tlivetemplate.WithParseFiles(\"app/posts/posts.tmpl\"),\n"
	const parse = "\tif _, err := baseTmpl.ParseFiles(\"app/posts/posts.tmpl\"); err != nil {\n\t\tlog.Fatalf(\"Failed to parse template: %v\", err)\n\t}\n"
	older := strings.NewReplacer(option, "", "\t))\n", "\t))\n"+parse, "tmpl.Handle", "baseTmpl.Handle", "tmpl :=", "baseTmpl :=", "\t\"fmt\"\n", "\t\"fmt\"\n\t\"log\"\n").Replace(parentGoTemplate)

	got, err := embedChild(older, newChildData())
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]int{
		"\t\tlivetemplate.WithParseFiles(\"app/posts/posts.tmpl\", \"app/comments/comments.tmpl\"),\n\t))\n": 1,
		"baseTmpl.ParseFiles": 0, "\"log\"": 0,
	} {
		if n := strings.Count(got, text); n != want {
			t.Errorf("the handler has %q %d times, want %d:\n%s", text, n, want, got)
		}
	}
	got, err = embedChild(strings.Replace(older, "\treturn http", "\tlog.Print(1)\n\treturn http", 1), newChildData())
	if err != nil || !strings.Contains(got, "\"log\"") {
		t.Errorf("the handler lost an import that it uses, error %v", err)
	}
	if _, err = embedChild(strings.Replace(older, "Failed to parse", "No", 1), newChildData()); err == nil || !strings.Contains(err.Error(), `WithParseFiles("app/posts/posts.tmpl"). Add it`) {
		t.Errorf("a different call of ParseFiles: the error is %v", err)
	}
}

func TestFindClosingBrace(t *testing.T) {
	tests := []struct {
		name     string
		src      string
		startIdx int
		want     int
	}{
		{
			name:     "simple struct",
			src:      "type Foo struct { bar int }",
			startIdx: 0,
			want:     26, // index of the closing }
		},
		{
			name:     "nested braces",
			src:      "func() { if true { x++ } }",
			startIdx: 0,
			want:     25, // index of the outer closing }
		},
		{
			name:     "no closing brace",
			src:      "type Foo struct {",
			startIdx: 0,
			want:     -1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findClosingBrace(tt.src, tt.startIdx)
			if got != tt.want {
				t.Errorf("findClosingBrace() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestNonReferenceFields(t *testing.T) {
	data := ResourceData{
		ParentReferenceField: "post_id",
		Fields: []FieldData{
			{Name: "post_id", GoType: "string", IsReference: true, ReferencedTable: "posts"},
			{Name: "author", GoType: "string"},
			{Name: "text", GoType: "string"},
		},
	}

	nonRef := data.NonReferenceFields()
	if len(nonRef) != 2 {
		t.Errorf("expected 2 non-reference fields, got %d", len(nonRef))
	}
	for _, f := range nonRef {
		if f.Name == "post_id" {
			t.Error("expected post_id to be excluded from non-reference fields")
		}
	}
}

func TestNonReferenceFields_NoParent(t *testing.T) {
	data := ResourceData{
		Fields: []FieldData{
			{Name: "name", GoType: "string"},
			{Name: "email", GoType: "string"},
		},
	}

	nonRef := data.NonReferenceFields()
	if len(nonRef) != 2 {
		t.Errorf("expected all 2 fields when no parent ref, got %d", len(nonRef))
	}
}
