package secgate

import (
	"bytes"
	"compress/gzip"
	"errors"
	"strings"
	"testing"
)

func gzipped(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	_, _ = zw.Write([]byte(s))
	_ = zw.Close()
	return b.Bytes()
}

type endless struct{ served, giveUp int }

func (e *endless) Read(p []byte) (int, error) {
	if e.served >= e.giveUp {
		return 0, errors.New("read far past the limit")
	}
	n := min(len(p), e.giveUp-e.served)
	clear(p[:n])
	e.served += n
	return n, nil
}

func TestGunzipCapped(t *testing.T) {
	const most = 1 << 10
	for _, c := range []struct {
		name string
		in   []byte
		ok   bool
	}{
		{"a small answer", gzipped(t, `{"message_id":"om_1"}`), true},
		{"exactly the most", gzipped(t, strings.Repeat("a", most)), true},
		{"one byte over", gzipped(t, strings.Repeat("a", most+1)), false},
		{"a bomb", gzipped(t, strings.Repeat("\x00", 8<<20)), false},
		{"not gzip", []byte(`{"message_id":"om_2"}`), false},
		{"cut off", gzipped(t, strings.Repeat("a", most))[:20], false},
	} {
		if got, ok := GunzipCapped(c.in, most); ok != c.ok || (ok && len(got) == 0) || len(got) > most {
			t.Errorf("%s: %d bytes, %v, want %v", c.name, len(got), ok, c.ok)
		}
	}
}

func TestReadCappedReadsOneByteOverAtMost(t *testing.T) {
	const most = 1 << 10
	e := &endless{giveUp: 8 << 20}
	if got, ok := ReadCapped(e, most); ok || got != nil || e.served > most+1 {
		t.Fatalf("an endless reader: %d bytes, %v, after %d bytes served (at most %d may be)", len(got), ok, e.served, most+1)
	}
	if got, ok := ReadCapped(strings.NewReader(strings.Repeat("a", most)), most); !ok || len(got) != most {
		t.Fatalf("exactly the most: %d bytes, %v", len(got), ok)
	}
}
