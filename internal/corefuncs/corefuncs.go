// Package corefuncs has the template functions that livetemplate gives to every
// template. A check that reads a page with plain html/template needs them, or
// it reports a correct page as an error.
package corefuncs

import (
	"html/template"

	"github.com/livetemplate/livetemplate"
)

func Map() template.FuncMap {
	return template.FuncMap{
		"lvtClientScriptURL": func() string { return livetemplate.ClientScriptURL },
		"lvtClientStyleURL":  func() string { return livetemplate.ClientStyleURL },
	}
}
