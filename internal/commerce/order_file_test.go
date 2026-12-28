package commerce

import (
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readLines reads every line of in and returns each with its number.
func readLines(in io.Reader) ([]string, error) {
	file := NewOrderFile(in)
	var lines []string
	for {
		tooLong, err := file.readLine()
		if err != nil {
			return lines, err
		}
		text := string(file.buf)
		if tooLong {
			text = "too long" + text
		}
		lines = append(lines, strconv.Itoa(file.line)+":"+text)
	}
}

func TestOrderFile_ReadsLines(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		want []string
	}{
		"empty":                       {"", nil},
		"last line with no newline":   {"a\nb", []string{"1:a", "2:b"}},
		"last line with a newline":    {"a\nb\n", []string{"1:a", "2:b"}},
		"blank lines":                 {"\na\n\n \nb\n", []string{"1:", "2:a", "3:", "4: ", "5:b"}},
		"Windows line endings":        {"a\r\nb\r\n", []string{"1:a\r", "2:b\r"}},
		"byte order mark":             {"\ufeffa\n\ufeffb\n", []string{"1:a", "2:\ufeffb"}},
		"only a byte order mark":      {"\ufeff", []string{"1:"}},
		"a line longer than a buffer": {strings.Repeat("x", 200_000) + "\nb", []string{"1:" + strings.Repeat("x", 200_000), "2:b"}},
	} {
		t.Run(name, func(t *testing.T) {
			lines, err := readLines(strings.NewReader(tc.file))

			require.ErrorIs(t, err, io.EOF)
			assert.Equal(t, tc.want, lines)
		})
	}
}

func TestOrderFile_KeepsNoPartOfALineOverTheLimit(t *testing.T) {
	limit := strings.Repeat("x", maxOrderLineBytes)
	for name, tc := range map[string]struct{ line, want string }{
		"at the limit":                         {limit, "1:" + limit},
		"at the limit with a carriage return":  {limit[1:] + "\r", "1:" + limit[1:] + "\r"},
		"at the limit after a byte order mark": {"\ufeff" + limit, "1:" + limit},
		"a byte over":                          {limit + "x", "1:too long"},
		"over by a carriage return":            {limit + "\r", "1:too long"},
		"many times the limit":                 {strings.Repeat(limit, 20), "1:too long"},
	} {
		t.Run(name, func(t *testing.T) {
			lines, err := readLines(strings.NewReader(tc.line + "\nb"))

			require.ErrorIs(t, err, io.EOF)
			require.Len(t, lines, 2)
			assert.True(t, tc.want == lines[0], "line 1 has %d bytes; expected %d", len(lines[0]), len(tc.want))
			assert.Equal(t, "2:b", lines[1])
		})
	}
}

func TestOrderFile_MemoryDoesNotGrowWithALongLine(t *testing.T) {
	file := NewOrderFile(io.MultiReader(strings.NewReader(strings.Repeat("x", 20*maxOrderLineBytes)+"\n"), strings.NewReader("b\n")))
	for {
		if _, err := file.readLine(); err != nil {
			require.ErrorIs(t, err, io.EOF)
			break
		}
		assert.Less(t, cap(file.buf), 2*maxOrderLineBytes, "bytes held after line %d", file.line)
	}
	assert.Equal(t, 2, file.line, "lines read")
}

func TestOrderFile_AReadErrorNamesTheLastLineRead(t *testing.T) {
	broken := errors.New("input/output error")

	lines, err := readLines(io.MultiReader(strings.NewReader("a\nb\nhalf"), iotest.ErrReader(broken)))

	require.ErrorIs(t, err, broken)
	assert.EqualError(t, err, "read the file after line 2: input/output error")
	assert.Equal(t, []string{"1:a", "2:b"}, lines)
}
