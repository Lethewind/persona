package rpc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// checkCompactText holds one params or result value against encoding/json: what the scanner accepts, what a decoder
// that has already seen other lines returns, and what Notify writes.
func checkCompactText(t *testing.T, d *envelopeDecoder, id, name, value string) {
	t.Helper()
	var compact bytes.Buffer
	deep := strings.HasPrefix(value, strings.Repeat("[", 64)) // left to encoding/json
	accepted := json.Compact(&compact, []byte(value)) == nil && compact.String() == value && !deep
	if n := compactValue([]byte(value), 0); (n > 0 && n == len(value)) != accepted {
		t.Fatalf("compactValue(%q) = %d of %d, want all of it: %v", value, n, len(value), accepted)
	}
	for _, line := range []string{
		`{"event":` + name + `,"params":` + value + `}`,
		`{"id":` + id + `,"method":` + name + `,"params":` + value + `}`,
		`{"id":` + id + `,"result":` + value + `}`,
	} {
		var want message
		wantErr := json.Unmarshal([]byte(line), &want)
		for _, owned := range []bool{false, true} {
			var got message
			b := []byte(line)
			err := d.decodeEnvelope(b, owned, false, &got)
			if !owned {
				clear(b) // the reader reuses a line it still owns
			}
			if fmt.Sprintf("%T %v", err, err) != fmt.Sprintf("%T %v", wantErr, wantErr) || !reflect.DeepEqual(got, want) {
				t.Fatalf("owned %v, %q:\n got %+v, %v\nwant %+v, %v", owned, line, got, err, want, wantErr)
			}
		}
		if strings.Contains(line, "\n") {
			continue
		}
		if mark, _, _, _ := inspectAhead([]byte(line + "\n")); (mark != 0) != (wantErr != nil || replyActivity(want)) {
			t.Fatalf("read ahead, %q counts as activity: %v", line, mark != 0)
		}
	}
	var got bytes.Buffer
	err := New("h", &got).Notify("e", json.RawMessage(value))
	want, wantErr := oldNotify("e", json.RawMessage(value))
	if fmt.Sprintf("%T %v", err, err) != fmt.Sprintf("%T %v", wantErr, wantErr) || !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("Notify(%q):\n got %q, %v\nwant %q, %v", value, got.Bytes(), err, want, wantErr)
	}
}

var (
	textPieces = []string{"a", " ", "<&>", "abcdefg", "abcdefgh", "构建", "😀", "“", "\x7f", "\u2028", "\u2029", // as they are
		`\n`, `\"`, `\\`, `\/`, `\b\f\r\t`, `\u00e9`, `\u2028`, `\uD83D\uDE00`, `\ud800`, // escaped
		"\xff", "\xc3", "\xe2\x80", "\xed\xa0\x80"} // not UTF-8
	scalars = []string{"null", "true", "false", "0", "-0", "7", "-12", "1234567890123", "0.10", "-1.5", "1e5", "1E+05", "2.5e-07"}
	broken  = []string{`{`, `}`, `[`, `]`, `,`, `:`, `"`, `\`, `\x`, `\u12`, `\u12g4`, `\u:000`, "\x00", "\x1f", "\n", "\t", " ",
		"-", "--1", "-x", "01", "-01", "1.", ".5", "1.e5", "1e", "1e+", "+1", "0x1", "nul", "True", `,"params":1`}
)

func pick(r *rand.Rand, from []string) string { return from[r.IntN(len(from))] }

func randomText(r *rand.Rand) string {
	var s strings.Builder
	for range r.IntN(7) {
		s.WriteString(pick(r, textPieces))
	}
	return `"` + s.String() + `"`
}

func randomValue(r *rand.Rand, depth int) string {
	kind := r.IntN(8)
	if kind < 3 || depth == 4 {
		return randomText(r)
	}
	if kind < 5 {
		return pick(r, scalars)
	}
	parts := make([]string, r.IntN(4))
	for i := range parts {
		parts[i] = randomValue(r, depth+1)
		if kind > 5 {
			parts[i] = randomText(r) + ":" + parts[i]
		}
	}
	if kind > 5 {
		return "{" + strings.Join(parts, ",") + "}"
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// damagedValue cuts, drops or inserts something at one place in every other value.
func damagedValue(r *rand.Rand) string {
	value := randomValue(r, 0)
	at := r.IntN(len(value))
	switch r.IntN(8) {
	case 0:
		return value[:at]
	case 1:
		return value[:at] + value[at+1:]
	case 2, 3:
		return value[:at] + pick(r, broken) + value[at:]
	}
	return value
}

func TestCompactTextMatchesEncodingJSON(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var d envelopeDecoder
	for range 8000 {
		id, name := `"h1"`, pick(r, []string{`"e"`, `"session.delta"`})
		if r.IntN(4) == 0 {
			id, name = randomText(r), randomText(r)
		}
		checkCompactText(t, &d, id, name, damagedValue(r))
	}
}

// Lines found valid by the read-ahead are not scanned again when they are decoded.
func TestCompactTextReadAheadMatchesEncodingJSON(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var stream bytes.Buffer
	for i := range 4000 {
		value := randomValue(r, 0)
		if i%32 == 0 { // a line that fails ends the run of valid ones
			value = damagedValue(r)
		}
		fmt.Fprintf(&stream, `{"event":%s,"params":%s}`+"\n", pick(r, []string{`"e"`, `"session.delta"`}), value)
	}
	lines := newLineReader(readsOf{&stream, 2 << 10}, 1<<20)
	var d envelopeDecoder
	verified := 0
	for lines.Scan() {
		var got, want message
		if lines.verified() {
			verified++
		}
		wantErr := json.Unmarshal(lines.Bytes(), &want)
		err := d.decodeEnvelope(lines.Bytes(), lines.Owned(), lines.verified(), &got)
		if fmt.Sprint(err) != fmt.Sprint(wantErr) || !reflect.DeepEqual(got, want) {
			t.Fatalf("%q:\n got %+v, %v\nwant %+v, %v", lines.Bytes(), got, err, want, wantErr)
		}
	}
	requireOK(t, lines.Err())
	require(t, verified > 1000, "only %d lines were decoded as verified", verified)
}

// Every byte after each byte that stops the scan, or nearly does, at every offset in a word: a borrow from the first
// reaches the second.
func TestCompactTextStopsAtTheFirstByte(t *testing.T) {
	for _, first := range []byte("\x00\x1f\x20\x21\"#[\\]\x7f\x80\x9f\xa0\xa2\xdc\xff") {
		for second := range 256 {
			for at := range 8 {
				value := []byte(`"0123456789abcdef"`)
				value[1+at], value[2+at] = first, byte(second)
				if got, want := compactValue(value, 0) == len(value), json.Valid(value); got != want {
					t.Fatalf("%q: accepted %v, valid %v", value, got, want)
				}
			}
		}
	}
}

func TestCompactTextEdges(t *testing.T) {
	var d envelopeDecoder
	whole := `{"k\n":[-1.5e+3,"构\u00e9\\"],"":{"a":-0}}`
	for end := range len(whole) + 1 {
		checkCompactText(t, &d, `"h1"`, `"e"`, whole[:end])
	}
	for _, number := range append(scalars, broken...) {
		checkCompactText(t, &d, `"h1"`, `"e"`, number)
		checkCompactText(t, &d, `"h1"`, `"e"`, "["+number+"]")
	}
	for c := range 256 { // every byte as an escape, a hex digit, a value and inside a number
		for _, around := range [][2]string{{`"\`, `"`}, {`"\u00`, `0"`}, {``, ``}, {`1`, `2`}} {
			checkCompactText(t, &d, `"h1"`, `"e"`, around[0]+string([]byte{byte(c)})+around[1])
		}
	}
	var trusted bytes.Buffer // written as it is, separators included
	requireOK(t, New("h", &trusted).Notify("e", Marshaled("\"\u2028\u2029\"")))
	require(t, trusted.String() == "{\"event\":\"e\",\"params\":\"\u2028\u2029\"}\n", "trusted params became %q", trusted.String())
	for _, signs := range []int{1, 2, 1000} {
		checkCompactText(t, &d, `"h1"`, `"e"`, strings.Repeat("-", signs)+"1")
	}
	for _, depth := range []int{63, 64, 100} {
		checkCompactText(t, &d, `"h1"`, `"e"`, strings.Repeat("[", depth)+"-1"+strings.Repeat("]", depth))
	}
}
