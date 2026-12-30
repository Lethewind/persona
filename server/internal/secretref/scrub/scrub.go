// Package scrub hides handed-over secret values in what a device sends: inside JSON string values as JSON writes
// them, in raw bytes as they are, and their base64 anywhere. Each value comes in several forms; every form is found
// in one pass over what is sent. It is shared by the browser and Cua fill paths and the node secret stage.
//
//persona:layer library
package scrub

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// SecretScrubMost is how many handed-over values the process keeps hiding; the least recently handed over go first.
const SecretScrubMost = 64

// SecretScrubber hides handed-over values in what the node sends: inside JSON string values as JSON writes them, in
// raw bytes as they are, and their base64 anywhere. Each value comes in several forms (scrubForm); every form is
// found in one pass over what is sent (scrubIndex), whatever the number of values.
type SecretScrubber struct {
	mu      sync.RWMutex
	values  [][]byte    // least recently handed over first, at most SecretScrubMost
	lineIdx *scrubIndex // forms inside JSON strings, and base64
	rawIdx  *scrubIndex // forms in raw bytes, and base64
}

// NewSecretScrubber returns an empty scrubber that hides nothing until Add.
func NewSecretScrubber() *SecretScrubber { return &SecretScrubber{} }

// Add records one handed-over value and rebuilds the form indexes.
func (s *SecretScrubber) Add(value []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.values, func(v []byte) bool { return bytes.Equal(v, value) }); i >= 0 {
		// Handed over again: the newest now, the last to go (its forms are the same).
		v := s.values[i] // read before Delete shifts the slice
		s.values = append(slices.Delete(s.values, i, i+1), v)
		return
	}
	s.values = append(s.values, bytes.Clone(value))
	if len(s.values) > SecretScrubMost {
		clear(s.values[0])
		s.values = s.values[1:]
	}
	var inJSON, raw, b64 []scrubForm
	for _, v := range s.values {
		for _, w := range lineEndings(v) { // a multi-line value (a PEM key) as a terminal shows it, CRLF
			raw = appendForm(raw, scrubForm{b: w})
			for _, html := range []bool{false, true} { // the node's own lines leave < > & as they are; other encoders escape them
				var j bytes.Buffer
				enc := json.NewEncoder(&j)
				enc.SetEscapeHTML(html)
				if enc.Encode(string(w)) == nil {
					quoted := bytes.TrimSuffix(j.Bytes(), []byte("\n"))
					inJSON = appendForm(inJSON, scrubForm{b: quoted[1 : len(quoted)-1]})
				}
			}
		}
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			b64 = appendForm(b64, scrubForm{b: []byte(enc.EncodeToString(v)), b64: true})
		}
	}
	s.lineIdx = newScrubIndex(append(slices.Clone(inJSON), b64...))
	s.rawIdx = newScrubIndex(append(raw, b64...))
}

// lineEndings is v, and for a value of several lines the same with LF, with CRLF, and as a terminal shows v itself.
func lineEndings(v []byte) [][]byte {
	if !bytes.ContainsAny(v, "\r\n") {
		return [][]byte{v}
	}
	lf := bytes.ReplaceAll(v, []byte("\r\n"), []byte("\n"))
	crlf := bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n"))
	// A terminal turns each LF into CRLF: a value that had CRLF itself shows with CR CR LF.
	return [][]byte{v, lf, crlf, bytes.ReplaceAll(v, []byte("\n"), []byte("\r\n"))}
}

func appendForm(list []scrubForm, f scrubForm) []scrubForm {
	if len(f.b) == 0 || slices.ContainsFunc(list, func(x scrubForm) bool { return bytes.Equal(x.b, f.b) }) {
		return list
	}
	f.b = bytes.Clone(f.b)
	return append(list, f)
}

// Active reports whether there is something to hide.
func (s *SecretScrubber) Active() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.values) > 0
}

// redactedB64 is what a value's base64 becomes: as long, and base64 itself, so a payload around it still decodes.
func redactedB64(f []byte) []byte {
	out := bytes.Repeat([]byte("A"), len(f))
	for i, c := range f {
		if c == '=' {
			out[i] = '='
		}
	}
	return out
}

// scrubForm is one form of a value; b64 forms are replaced with base64 of the same length, others with proto.Redacted.
type scrubForm struct {
	b   []byte
	b64 bool
}

// scrubIndex finds every form in one pass: a rolling hash over windows of the shortest form's length (at most 16),
// a bit filter of the forms' first windows, then the forms whose first window it is.
type scrubIndex struct {
	window int
	pow    uint64 // scrubPrime^(window-1)
	filter []uint64
	first  map[uint64][]int // the hash of a form's first window → the forms
	forms  []scrubForm
}

const scrubPrime = 1099511628211

func newScrubIndex(forms []scrubForm) *scrubIndex {
	if len(forms) == 0 {
		return nil
	}
	x := &scrubIndex{window: 16, forms: forms, filter: make([]uint64, 1<<16/64), first: map[uint64][]int{}}
	for _, f := range forms {
		x.window = min(x.window, len(f.b))
	}
	x.pow = 1
	for range x.window - 1 {
		x.pow *= scrubPrime
	}
	for i, f := range forms {
		h := hashWindow(f.b[:x.window])
		x.filter[(h&0xffff)>>6] |= 1 << (h & 63)
		x.first[h] = append(x.first[h], i)
	}
	return x
}

func hashWindow(b []byte) uint64 {
	var h uint64
	for _, c := range b {
		h = h*scrubPrime + uint64(c)
	}
	return h
}

// scrubSpan is a place a form was found, [at, end), or several overlapping ones joined.
type scrubSpan struct {
	at, end int
	b64     bool
}

// find is every place in b a form starts.
func (x *scrubIndex) find(b []byte) []scrubSpan {
	if x == nil || len(b) < x.window {
		return nil
	}
	var hits []scrubSpan
	h := hashWindow(b[:x.window])
	for i := 0; ; i++ {
		if x.filter[(h&0xffff)>>6]&(1<<(h&63)) != 0 {
			for _, fi := range x.first[h] {
				if f := x.forms[fi]; bytes.HasPrefix(b[i:], f.b) {
					hits = append(hits, scrubSpan{at: i, end: i + len(f.b), b64: f.b64})
				}
			}
		}
		if i+x.window >= len(b) {
			return hits
		}
		h = (h-uint64(b[i])*x.pow)*scrubPrime + uint64(b[i+x.window])
	}
}

// replaceSpans is b with the hits that ok accepts replaced, overlapping ones as one (base64 of the same length only
// when each of them is a base64 form).
func replaceSpans(b []byte, hits []scrubSpan, ok func(scrubSpan) bool) []byte {
	slices.SortFunc(hits, func(x, y scrubSpan) int {
		if x.at != y.at {
			return x.at - y.at
		}
		return y.end - x.end
	})
	var spans []scrubSpan
	for _, h := range hits {
		if ok != nil && !ok(h) {
			continue
		}
		if n := len(spans); n > 0 && h.at < spans[n-1].end {
			spans[n-1].end = max(spans[n-1].end, h.end)
			spans[n-1].b64 = spans[n-1].b64 && h.b64
			continue
		}
		spans = append(spans, h)
	}
	if len(spans) == 0 {
		return b
	}
	var out bytes.Buffer
	out.Grow(len(b))
	last := 0
	for _, sp := range spans {
		out.Write(b[last:sp.at])
		if sp.b64 {
			out.Write(redactedB64(b[sp.at:sp.end]))
		} else {
			out.WriteString(proto.Redacted)
		}
		last = sp.end
	}
	out.Write(b[last:])
	return out.Bytes()
}

// Bytes hides every value and its base64 in b, raw bytes the node sends (a terminal's output).
func (s *SecretScrubber) Bytes(b []byte) []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return replaceSpans(b, s.rawIdx.find(b), nil)
}

// Base64 is a base64 payload the node sends (a terminal frame's data) with the values hidden in the bytes it holds:
// decoded, hidden, encoded again. One that does not decode goes as it is (Filter still sees it).
func (s *SecretScrubber) Base64(data string) string {
	if !s.Active() || data == "" {
		return data
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return data
	}
	clean := s.Bytes(raw)
	if bytes.Equal(clean, raw) {
		return data
	}
	return base64.StdEncoding.EncodeToString(clean)
}

// Line hides the values inside one JSON line's string values, never in object keys: a match must start where a
// character or escape starts and end inside the same string, so the line stays valid JSON. A value's base64 becomes
// as many base64 characters, so a base64 payload stays one (its bytes there garbled).
func (s *SecretScrubber) Line(b []byte) []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	hits := s.lineIdx.find(b)
	if len(hits) == 0 {
		return b
	}
	str, unit := stringValues(b)
	return replaceSpans(b, hits, func(h scrubSpan) bool {
		return str[h.at] != 0 && str[h.at] == str[h.end-1] && unit[h.at]
	})
}

// Filter is the node connection's rpc.Peer.LineFilter (Serve): every line it writes with the values hidden, once
// there are some, just before the line goes out (framed, as its first frame does).
func (s *SecretScrubber) Filter(line []byte) []byte {
	if !s.Active() {
		return line
	}
	return s.Line(line)
}

// Wipe zeroes the values a scrubber holds and drops its indexes.
func (s *SecretScrubber) Wipe() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.values {
		clear(v)
	}
	s.values, s.lineIdx, s.rawIdx = nil, nil, nil
}

// String hides the handed-over values in text. A nil scrubber returns text unchanged.
func String(scrub *SecretScrubber, text string) string {
	if scrub == nil || text == "" {
		return text
	}
	return string(scrub.Bytes([]byte(text)))
}

// stringValues maps line b: str[i] is the number (from 1) of the JSON string value byte i is inside (0 outside one,
// on its quotes, in an object key or in an unclosed string), and unit[i] says a character or an escape starts there.
func stringValues(b []byte) (str []int32, unit []bool) {
	str, unit = make([]int32, len(b)), make([]bool, len(b))
	var n int32
	for i := 0; i < len(b); {
		if b[i] != '"' {
			i++
			continue
		}
		end := i + 1 // the closing quote
		for end < len(b) && b[end] != '"' {
			if b[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(b) {
			break // not closed: left as it is
		}
		if !isKey(b, end+1) {
			n++
			for j := i + 1; j < end; {
				str[j], unit[j] = n, true
				step := 1
				switch {
				case b[j] == '\\' && j+1 < end && b[j+1] == 'u': // \uXXXX is one unit
					step = 6
				case b[j] == '\\':
					step = 2
				}
				for k := j + 1; k < j+step && k < end; k++ {
					str[k] = n
				}
				j += step
			}
		}
		i = end + 1
	}
	return str, unit
}

// isKey reports whether what follows a string's closing quote (at i) makes it an object key.
func isKey(b []byte, i int) bool {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	return i < len(b) && b[i] == ':'
}
