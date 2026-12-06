package commands

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// GenPage writes pages/<collection>.tmpl for a PocketBase app made with
// `lvt new --pocketbase`. Only the app can read its collections, so this
// runs the app's hidden "page" command: go run . page <collection>.
func GenPage(args []string) error {
	if ShowHelpIfRequested(args, printGenPageHelp) {
		return nil
	}
	var collection string
	var pass []string
	for _, a := range args {
		switch {
		case a == "--force":
			pass = append(pass, a)
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("unknown flag %s for gen page", a)
		case collection == "":
			collection = a
		default:
			return errors.New("gen page takes one collection name")
		}
	}
	if collection == "" {
		return errors.New("collection name required: lvt gen page <collection>")
	}
	if err := ValidatePositionalArg(collection, "collection"); err != nil {
		return err
	}
	mod, err := os.ReadFile("go.mod")
	if err != nil || !strings.Contains(string(mod), "github.com/livetemplate/lvt/lvtpb") {
		return errors.New("lvt gen page runs in a PocketBase app made with `lvt new --pocketbase` (no lvtpb in ./go.mod)")
	}
	// --dev=false: under go run PocketBase logs every SQL query, which
	// would bury the one line this prints.
	cmd := exec.Command("go", append([]string{"run", ".", "page", collection, "--dev=false"}, pass...)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go run . page %s: %w (the app's main.go must call lvtpb.Register on the app from pocketbase.New())", collection, err)
	}
	return nil
}

func printGenPageHelp() {
	fmt.Println(`Usage: lvt gen page <collection> [--force]

Writes pages/<collection>.tmpl for a PocketBase app: a form that adds a
record and a live list whose rows can be edited and deleted. Each field gets
a widget for its type. Run it in the app's directory, after the collection
exists (create it in the dashboard at /_/). --force replaces an existing file.

It runs the app (go run . page <collection>), which applies the app's
migrations to pb_data first, as serve does.`)
}
