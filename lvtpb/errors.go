package lvtpb

import (
	"database/sql"
	"errors"
)

// ruleError is a rule, a filter or a collection that a list cannot use.
type ruleError struct{ error }

func (e ruleError) Unwrap() error { return e.error }

// failure is what an error says about the read that it ended.
type failure int

const (
	notAllowed failure = iota // the rule or the filter cannot be used
	notThere                  // there is no such record or collection
	broken                    // no answer: it says nothing about the rule, the user or the rows
)

func failureOf(err error) failure {
	switch {
	case errors.As(err, new(ruleError)):
		return notAllowed
	case errors.Is(err, sql.ErrNoRows):
		return notThere
	}
	return broken
}

// readFailure is a failed read with a text for the visitor, because its cause
// can name the rule.
type readFailure struct{ cause error }

func (readFailure) Error() string {
	return "This page cannot load its rows. The server log says why."
}

func (e readFailure) Unwrap() error { return e.cause }

// readError logs why list cannot be read, and returns the error for the page.
func (s *server) readError(list string, err error) error {
	s.app.Logger().Error("lvtpb: read live rows", "list", list, "error", err)
	return readFailure{err}
}
