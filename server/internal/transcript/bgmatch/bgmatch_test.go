package bgmatch_test

import (
	"bytes"
	"testing"

	"github.com/nwverse/persona/server/internal/transcript/bgmatch"
)

func TestMatcherGroups(t *testing.T) {
	g0 := [][]byte{[]byte("alpha"), []byte("beta")}
	g1 := [][]byte{[]byte("gamma"), []byte("betamax")}
	g2 := [][]byte{[]byte("delta")}
	m := bgmatch.NewGroups(g0, g1, g2)
	for _, line := range [][]byte{
		[]byte(""),
		[]byte("nothing here"),
		[]byte("alpha only"),
		[]byte("betamax hits both g0 and g1"),
		[]byte("delta and gamma"),
		[]byte("alpha beta gamma delta"),
		[]byte("alph bet gamm delt"),
	} {
		var want uint8
		for i, grp := range [][][]byte{g0, g1, g2} {
			for _, sub := range grp {
				if bytes.Contains(line, sub) {
					want |= 1 << i
					break
				}
			}
		}
		if got := m.Mask(line); got != want {
			t.Fatalf("Mask(%q) = %03b, want %03b", line, got, want)
		}
		if got := m.Match(line); got != (want != 0) {
			t.Fatalf("Match(%q) = %v, want %v", line, got, want != 0)
		}
	}
	if m.TableBytes() <= 0 {
		t.Fatalf("TableBytes() = %d, want > 0", m.TableBytes())
	}
}
