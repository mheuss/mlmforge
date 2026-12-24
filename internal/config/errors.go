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
