package platform

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTextProblem(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty text", "", ""},
		{"plain text", "order-abc", ""},
		{"multibyte text", "café ✓", ""},
		{"a U+FFFD rune", "a�b", ""},
		{"invalid UTF-8", "a\xffb", "is not valid UTF-8"},
		{"a truncated rune", "caf\xc3", "is not valid UTF-8"},
		{"a NUL byte", "a\x00b", "holds a NUL byte"},
		{"a NUL byte alone", "\x00", "holds a NUL byte"},
		{"both, NUL first", "\x00\xff", "is not valid UTF-8"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, TextProblem(tc.in))
		})
	}
}
