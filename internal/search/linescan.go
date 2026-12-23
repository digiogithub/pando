package search

import (
	"bufio"
	"bytes"
	"io"
)

// MaxScanLineBytes is the longest line (in bytes) kept by NewLineScanner; the
// remainder of a longer line is dropped instead of failing the scan.
const MaxScanLineBytes = 1 << 20

// NewLineScanner returns a bufio.Scanner that splits on newlines and never fails
// on long lines: a line longer than maxLine bytes is truncated to maxLine bytes
// and its remainder is skipped.
func NewLineScanner(r io.Reader, maxLine int) *bufio.Scanner {
	if maxLine <= 0 {
		maxLine = MaxScanLineBytes
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLine+1024)
	sc.Split(truncatingLineSplit(maxLine))
	return sc
}

func truncatingLineSplit(maxLine int) bufio.SplitFunc {
	skipping := false
	return func(data []byte, atEOF bool) (int, []byte, error) {
		if skipping {
			if i := bytes.IndexByte(data, '\n'); i >= 0 {
				skipping = false
				return i + 1, nil, nil
			}
			return len(data), nil, nil
		}
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line := data[:i]
			if len(line) > maxLine {
				line = line[:maxLine]
			}
			return i + 1, bytes.TrimSuffix(line, []byte("\r")), nil
		}
		if len(data) > maxLine {
			skipping = true
			return len(data), data[:maxLine], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), bytes.TrimSuffix(data, []byte("\r")), nil
		}
		return 0, nil, nil
	}
}
