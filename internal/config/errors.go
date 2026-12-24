package config

import (
	"fmt"
	"strings"
)

// Severity constants for ValidationError.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

// ValidationError represents a single validation issue found during
// compensation plan validation. Errors are structural (JSON Schema) or
// semantic (business-rule). Path uses JSON Pointer syntax.
type ValidationError struct {
	Path     string `json:"path"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Severity string `json:"severity"`
}

// maxPlanErrors bounds how many entries of a list are kept before the one that counts the rest.
const maxPlanErrors = 100

// leftOut is the entry that ends a list cut at maxPlanErrors.
func leftOut(listed int, severity, what string) ValidationError {
	return ValidationError{
		Code:     "too_many_errors",
		Message:  fmt.Sprintf("only %d entries are listed; left out: %s", listed, what),
		Severity: severity,
	}
}

// limitErrors cuts a list to maxPlanErrors entries plus one that counts the
// rest, dropping warnings first.
func limitErrors(errs []ValidationError) []ValidationError {
	if len(errs) <= maxPlanErrors {
		return errs
	}
	hard := 0
	for _, e := range errs {
		if e.Severity == SeverityError {
			hard++
		}
	}
	errorRoom := min(hard, maxPlanErrors)
	warningRoom := maxPlanErrors - errorRoom
	errorsLeft := hard - errorRoom
	warningsLeft := len(errs) - hard - warningRoom

	kept := make([]ValidationError, 0, maxPlanErrors+1)
	for _, e := range errs {
		room := &warningRoom
		if e.Severity == SeverityError {
			room = &errorRoom
		}
		if *room > 0 {
			*room--
			kept = append(kept, e)
		}
	}

	// An error here would refuse a plan whose only findings are warnings.
	severity := SeverityWarning
	if errorsLeft > 0 {
		severity = SeverityError
	}
	return append(kept, leftOut(len(kept), severity, fmt.Sprintf("%d errors, %d warnings", errorsLeft, warningsLeft)))
}

// maxListedNames bounds how many names of a list a message repeats.
const maxListedNames = 10

// listNames quotes the names of a list for a message, and counts the ones it leaves out.
func listNames(names []string) string {
	shown := min(len(names), maxListedNames)
	quoted := make([]string, shown)
	for i, name := range names[:shown] {
		quoted[i] = quoteKey(name)
	}
	list := strings.Join(quoted, ", ")
	if left := len(names) - shown; left > 0 {
		list += fmt.Sprintf(" and %d more", left)
	}
	return list
}
