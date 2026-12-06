package lvtpb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/spf13/cobra"
)

// pageCommand is the hidden "page <collection>" command of the app, which
// `lvt gen page` runs. Only the running app can read its collections.
func pageCommand(app core.App, cfg Config) *cobra.Command {
	var dir string
	var force bool
	cmd := &cobra.Command{
		Use:    "page <collection>",
		Short:  "Write a page template for a collection (runs the app's migrations first, as serve does)",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// serve runs the app's migrations; so does this, so a fresh
			// checkout finds the collections that pb_migrations makes.
			if err := app.RunAllMigrations(); err != nil {
				return err
			}
			col, err := app.FindCollectionByNameOrId(args[0])
			if err != nil {
				return fmt.Errorf("collection %q: %w", args[0], err)
			}
			auth, _ := app.FindCollectionByNameOrId(cfg.withDefaults().AuthCollection)
			text, err := pageTemplate(col, auth, func(id string) *core.Collection {
				c, _ := app.FindCollectionByNameOrId(id)
				return c
			})
			if err != nil {
				return err
			}
			path := filepath.Join(dir, col.Name+".tmpl")
			if _, err := os.Stat(path); err == nil && !force {
				return fmt.Errorf("%s exists; pass --force to replace it", path)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "wrote %s; the page serves /%s\n", path, col.Name)
			return nil
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "pages", "the pages directory")
	cmd.Flags().BoolVar(&force, "force", false, "replace an existing template")
	return cmd
}

// pageTemplate writes the page template for col: a form that adds a record,
// and a live list whose rows can be edited in place and deleted. The widget
// for each field follows the plan's field-to-widget contract. auth is the
// auth collection (or nil): a single relation to it is left out, because
// the create action fills it with the signed-in user. related finds the
// collection that a relation field points at.
func pageTemplate(col *core.Collection, auth *core.Collection, related func(id string) *core.Collection) (string, error) {
	if col.IsView() {
		return "", errors.New("a view collection has no writes; list it with .Live." + col.Name)
	}
	var add, row strings.Builder
	multipart := false
	for _, f := range col.Fields {
		name := f.GetName()
		if name == "id" || f.GetHidden() {
			continue
		}
		label := fmt.Sprintf("  <label>%s ", name)
		errTag := fmt.Sprintf("  {{.lvt.ErrorTag %q}}\n", name)
		aria := fmt.Sprintf(" {{.lvt.AriaInvalid %q}}", name)
		cell := "$row." + name
		switch ff := f.(type) {
		case *core.TextField:
			req := ""
			if ff.Required {
				req = " required"
			}
			if ff.Max > 255 {
				textarea(&add, &row, label, name, req+aria, errTag, cell)
			} else {
				fmt.Fprintf(&add, "%s<input name=%q%s%s></label>\n%s", label, name, req, aria, errTag)
				fmt.Fprintf(&row, "      <input name=%q value=\"{{%s}}\">\n", name, cell)
			}
		case *core.EditorField:
			textarea(&add, &row, label, name, aria, errTag, cell)
		case *core.NumberField:
			step := "any"
			if ff.OnlyInt {
				step = "1"
			}
			fmt.Fprintf(&add, "%s<input type=\"number\" step=%q name=%q%s></label>\n%s", label, step, name, aria, errTag)
			fmt.Fprintf(&row, "      <input type=\"number\" step=%q name=%q value=\"{{%s}}\">\n", step, name, cell)
		case *core.BoolField:
			// The hidden false lets a plain form post save an unticked box.
			fmt.Fprintf(&add, "  <input type=\"hidden\" name=%q value=\"false\">\n%s<input type=\"checkbox\" name=%q></label>\n%s", name, label, name, errTag)
			// A label around the box, as in the add form: a bare box is
			// followed by the next widget, which CSS such as Pico's
			// helper-text rule (input + small) can lay over it.
			fmt.Fprintf(&row, "      <input type=\"hidden\" name=%q value=\"false\">\n      <label><input type=\"checkbox\" name=%q {{if %s}}checked{{end}}> %s</label>\n", name, name, cell, name)
		case *core.EmailField:
			typedInput(&add, &row, label, "email", name, aria, errTag, cell)
		case *core.URLField:
			typedInput(&add, &row, label, "url", name, aria, errTag, cell)
		case *core.DateField:
			fmt.Fprintf(&add, "%s<input type=\"datetime-local\" name=%q%s></label> {{/* lvtpb saves this time as UTC */}}\n%s", label, name, aria, errTag)
			fmt.Fprintf(&row, "      <time>{{%s}}</time>\n", cell)
		case *core.AutodateField:
			fmt.Fprintf(&row, "      <time>{{%s}}</time>\n", cell)
		case *core.SelectField:
			multiple, selected := "", fmt.Sprintf("{{if eq %s $v}}selected{{end}}", cell)
			if ff.IsMultiple() {
				multiple = " multiple"
				selected = fmt.Sprintf("{{range %s}}{{if eq . $v}}selected{{end}}{{end}}", cell)
			}
			fmt.Fprintf(&add, "%s<select name=%q%s%s>\n", label, name, multiple, aria)
			fmt.Fprintf(&row, "      <select name=%q%s>\n", name, multiple)
			// Values go in as template string literals, so html/template
			// escapes them and a value cannot break the template.
			for _, v := range ff.Values {
				fmt.Fprintf(&add, "    <option>{{%q}}</option>\n", v)
				fmt.Fprintf(&row, "        {{$v := %q}}<option %s>{{$v}}</option>\n", v, selected)
			}
			add.WriteString("  </select></label>\n" + errTag)
			row.WriteString("      </select>\n")
		case *core.RelationField:
			if auth != nil && ff.CollectionId == auth.Id && !ff.IsMultiple() {
				fmt.Fprintf(&add, "  {{/* %s: the create action fills in the signed-in user */}}\n", name)
				continue
			}
			target := related(ff.CollectionId)
			if target == nil {
				fmt.Fprintf(&add, "  {{/* %s: its collection was not found */}}\n", name)
				continue
			}
			show := labelField(target)
			multiple, selected := "", fmt.Sprintf("{{if eq .id %s}}selected{{end}}", cell)
			if ff.IsMultiple() {
				multiple = " multiple"
				selected = fmt.Sprintf("{{$id := .id}}{{range %s}}{{if eq . $id}}selected{{end}}{{end}}", cell)
			}
			fmt.Fprintf(&add, "%s<select name=%q%s%s>\n    <option value=\"\"></option>\n    {{range $.Live.%s}}<option value=\"{{.id}}\">{{.%s}}</option>{{end}}\n  </select></label>\n%s",
				label, name, multiple, aria, target.Name, show, errTag)
			fmt.Fprintf(&row, "      <select name=%q%s>\n        <option value=\"\"></option>\n        {{range $.Live.%s}}<option value=\"{{.id}}\" %s>{{.%s}}</option>{{end}}\n      </select>\n",
				name, multiple, target.Name, selected, show)
		case *core.FileField:
			multipart = true
			multiple, each := "", fmt.Sprintf("{{with %s}}%%s{{end}}", cell)
			if ff.IsMultiple() {
				multiple, each = " multiple", fmt.Sprintf("{{range %s}}%%s {{end}}", cell)
			}
			fmt.Fprintf(&add, "%s<input type=\"file\" name=%q%s></label>\n  {{if .lvt.HasUploadError %q}}<small>{{.lvt.UploadError %q}}</small>{{end}}\n%s",
				label, name, multiple, name, name, errTag)
			// Rows link files; a hand-written form with an <input
			// type="file"> and the update action replaces a single file, or
			// adds to a field that holds several.
			link := fmt.Sprintf("<a href=\"/files/%s/{{$row.id}}/{{.}}\">{{.}}</a>", col.Name)
			fmt.Fprintf(&row, "      "+each+"\n", link)
		default:
			fmt.Fprintf(&add, "  {{/* %s (%s) is not in the form */}}\n", name, f.Type())
		}
	}
	enctype := ""
	if multipart {
		enctype = ` enctype="multipart/form-data"`
	}
	first, size := utf8.DecodeRuneInString(col.Name)
	title := string(unicode.ToUpper(first)) + col.Name[size:]
	var out strings.Builder
	fmt.Fprintf(&out, "{{define \"title\"}}%s{{end}}\n{{define \"page\"}}\n<h1>%s</h1>\n{{.lvt.ErrorTag \"_general\"}}\n", title, title)
	fmt.Fprintf(&out, "<form method=\"post\" id=\"add\"%s>\n%s  <button name=\"create\">Add</button>\n</form>\n", enctype, add.String())
	fmt.Fprintf(&out, "<ul id=%q>\n  {{range $row := .Live.%s}}\n  <li data-key=\"{{$row.id}}\">\n", col.Name, col.Name)
	out.WriteString("    <form method=\"post\" lvt-on:change=\"update\">\n      <input type=\"hidden\" name=\"id\" value=\"{{$row.id}}\">\n")
	out.WriteString(row.String())
	out.WriteString("      <button name=\"update\">Save</button>\n      <button name=\"delete\">Delete</button>\n    </form>\n  </li>\n  {{end}}\n</ul>\n{{end}}\n")
	return out.String(), nil
}

// textarea writes a <textarea> to the add form and to the row.
func textarea(add, row *strings.Builder, label, name, attrs, errTag, cell string) {
	fmt.Fprintf(add, "%s<textarea name=%q%s></textarea></label>\n%s", label, name, attrs, errTag)
	fmt.Fprintf(row, "      <textarea name=%q>{{%s}}</textarea>\n", name, cell)
}

// typedInput writes an <input type=typ> to the add form and to the row.
func typedInput(add, row *strings.Builder, label, typ, name, aria, errTag, cell string) {
	fmt.Fprintf(add, "%s<input type=%q name=%q%s></label>\n%s", label, typ, name, aria, errTag)
	fmt.Fprintf(row, "      <input type=%q name=%q value=\"{{%s}}\">\n", typ, name, cell)
}

// labelField picks the field that names a related record in a <select>:
// "name" or "title" when the collection has one, then its first text field,
// then the id.
func labelField(col *core.Collection) string {
	for _, n := range []string{"name", "title"} {
		if f := col.Fields.GetByName(n); f != nil && !f.GetHidden() {
			return n
		}
	}
	for _, f := range col.Fields {
		if _, ok := f.(*core.TextField); ok && f.GetName() != "id" && !f.GetHidden() {
			return f.GetName()
		}
	}
	if col.IsAuth() {
		return "email"
	}
	return "id"
}
