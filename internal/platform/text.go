package platform

import (
	"strings"
	"unicode/utf8"
)

// TextProblem describes why s cannot be stored in a Postgres TEXT column, or
// returns "".
func TextProblem(s string) string {
	if !utf8.ValidString(s) {
		return "is not valid UTF-8"
	}
	if strings.ContainsRune(s, 0) {
		return "holds a NUL byte"
	}
	return ""
}

// storableText returns s with each run of invalid UTF-8, and each NUL byte,
// replaced by U+FFFD.
func storableText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
}
