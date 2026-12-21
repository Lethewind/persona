package bgmatch

import (
	"bufio"
	"bytes"
	"encoding/json/jsontext"
)

// recordType reads just the outer type, skipping nested values without decoding
// conversation history. A partial first fragment may not have reached it yet.
func recordType(line []byte) string {
	// Match the transcript decoder when a tool result contains invalid UTF-8.
	d := jsontext.NewDecoder(bytes.NewBuffer(line), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if t, err := d.ReadToken(); err != nil || t.Kind() != '{' {
		return ""
	}
	for d.PeekKind() == '"' {
		key, err := d.ReadToken()
		if err != nil {
			break
		}
		if key.String() == "type" {
			if v, err := d.ReadToken(); err == nil && v.Kind() == '"' {
				return v.String()
			}
			break
		}
		if d.SkipValue() != nil {
			break
		}
	}
	return ""
}

func requestHistory(kind string) bool {
	switch kind {
	case "api-request-blob", "api-request-shape", "api-request", "tools-used":
		return true
	}
	return false
}

// Keep at most one split row per scan. Beyond this bound, drain through the
// newline without treating a truncated result as evidence of completion.
const maxSplitLine = 8 << 20

// Lines reuses scratch storage for the duration of one background scan.
type Lines struct{ buf []byte }

// Read returns a borrowed line and its physical byte count. A nil line with
// no error is a complete, skipped row. Only commit the count on success.
func (s *Lines) Read(r *bufio.Reader) ([]byte, int64, error) {
	part, err := r.ReadSlice('\n')
	n := int64(len(part))
	if err != bufio.ErrBufferFull {
		if len(part) > MaxParseLine && requestHistory(recordType(part)) {
			part = nil
		}
		return part, n, err
	}

	// Skip known requests before copying. Either the marker or the type may
	// straddle fragments, so an unknown prefix needs a second look when whole.
	kind := recordType(part)
	keep := !requestHistory(kind)
	s.buf = s.buf[:0]
	for {
		if keep && n <= maxSplitLine {
			s.buf = append(s.buf, part...)
		} else {
			keep = false
		}
		if err != bufio.ErrBufferFull {
			break
		}
		part, err = r.ReadSlice('\n')
		n += int64(len(part))
	}
	if err != nil || !keep || kind == "" && requestHistory(recordType(s.buf)) {
		return nil, n, err
	}
	return s.buf, n, nil
}
