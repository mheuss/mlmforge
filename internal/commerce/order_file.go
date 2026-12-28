package commerce

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
)

// maxOrderLineBytes is the longest line an order file can hold. A carriage
// return counts and the newline does not.
const maxOrderLineBytes = 1 << 20

var byteOrderMark = []byte("\xef\xbb\xbf")

// OrderFile reads a file that holds one JSON order on each line.
type OrderFile struct {
	in   *bufio.Reader
	line int    // The number of the last line read
	buf  []byte // The last line read. Empty after one too long or a read error
}

// NewOrderFile returns an OrderFile that reads from in.
func NewOrderFile(in io.Reader) *OrderFile {
	return &OrderFile{in: bufio.NewReaderSize(in, 64<<10)}
}

// readLine reads the next line into buf, without its newline. It keeps no part
// of a line that is too long.
func (f *OrderFile) readLine() (tooLong bool, err error) {
	f.buf = f.buf[:0]
	for first := true; ; first = false {
		part, err := f.in.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) && err != io.EOF {
			f.buf = f.buf[:0]
			return false, fmt.Errorf("read the file after line %d: %w", f.line, err)
		}
		if err == io.EOF && first && len(part) == 0 {
			return false, io.EOF
		}
		if first && f.line == 0 {
			part = bytes.TrimPrefix(part, byteOrderMark)
		}
		part = bytes.TrimSuffix(part, []byte("\n"))
		if tooLong || len(f.buf)+len(part) > maxOrderLineBytes {
			tooLong, f.buf = true, f.buf[:0]
		} else {
			f.buf = append(f.buf, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			f.line++
			return tooLong, nil
		}
	}
}
