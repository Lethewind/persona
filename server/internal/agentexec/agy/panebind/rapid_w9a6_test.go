package panebind_test

// Trigger-based property checks for the W9-A6 rules sunk into panebind.
// They use no time.Sleep and run with a small check budget so -race stays fast.

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidChannelEnvHashOrderIndependent(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 12).Draw(t, "keys")
		env := map[string]string{}
		for i := 0; i < n; i++ {
			k := rapid.StringMatching(`[A-Z_]{2,12}`).Draw(t, "k") + strconv.Itoa(i)
			v := rapid.StringMatching(`[A-Za-z0-9_./:-]{0,24}`).Draw(t, "v")
			env[k] = v
		}
		h1 := panebind.ChannelEnvHash(env)
		h2 := panebind.ChannelEnvHash(env)
		if h1 != h2 || len(h1) != 12 {
			t.Fatalf("hash not stable/bounded: %q %q", h1, h2)
		}
		for k := range env {
			without := make(map[string]string, len(env)-1)
			for kk, vv := range env {
				if kk != k {
					without[kk] = vv
				}
			}
			if len(without) > 0 && panebind.ChannelEnvHash(without) == h1 {
				t.Fatalf("hash unchanged after dropping %q", k)
			}
			break
		}
	})
}

func TestRapidProcLocksRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		major := uint32(rapid.IntRange(0, 1024).Draw(t, "major"))
		minor := uint32(rapid.IntRange(0, 1024).Draw(t, "minor"))
		ino := uint64(rapid.IntRange(1, 1<<40).Draw(t, "ino"))
		line := fmt.Sprintf("123: FLOCK ADVISORY WRITE %d %x:%x:%d 0 EOF\n",
			rapid.IntRange(1, 65535).Draw(t, "pid"), major, minor, ino)
		file, ok := panebind.LockedFile([]byte(line))
		if !ok {
			t.Fatalf("valid lock line rejected: %q", line)
		}
		if file.Major != major || file.Minor != minor || file.Ino != ino {
			t.Fatalf("parsed %+v want %d:%d:%d", file, major, minor, ino)
		}
		if !panebind.LocksHasDevIno([]byte(line), major, minor, ino) {
			t.Fatal("LocksHasDevIno missed the parsed lock")
		}
		held := panebind.LocksHeld([]byte(line))
		if !held[panebind.NewLockFile(major, minor, ino)] {
			t.Fatal("LocksHeld did not contain the lock")
		}
		waiter := "123: FLOCK ADVISORY WRITE -> 456 1:2:3 0 EOF\n"
		if panebind.LocksHasDevIno([]byte(waiter), 1, 2, 3) {
			t.Fatal("waiter line counted as held lock")
		}
	})
}

func TestRapidPresenceConversationDisambiguation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id1 := rapid.StringMatching(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`).Draw(t, "id1")
		id2 := rapid.StringMatching(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`).Draw(t, "id2")
		if id1 == id2 {
			id2 = "00000000-0000-4000-8000-" + strings.Repeat("0", 11) + "1"
		}
		one := []string{"/x/presence/" + id1 + ".lock"}
		if got := panebind.PresenceConversation(one); got != id1 {
			t.Fatalf("single lock = %q want %q", got, id1)
		}
		two := []string{"/x/presence/" + id1 + ".lock", "/x/presence/" + id2 + ".lock"}
		if got := panebind.PresenceConversation(two); got != "" {
			t.Fatalf("two distinct locks = %q want empty", got)
		}
	})
}

func TestRapidIndexAfterBoundaries(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		seqs := rapid.SliceOfN(rapid.IntRange(0, 1000), 1, 40).Draw(t, "seqs")
		sorted := append([]int(nil), seqs...)
		for i := 1; i < len(sorted); i++ {
			for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
				sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
			}
		}
		items := make([]proto.Item, len(sorted))
		for i, s := range sorted {
			items[i] = proto.Item{Seq: s}
		}
		at := rapid.IntRange(-1, 1001).Draw(t, "at")
		if panebind.Index(items, at) != firstIndex(sorted, at, true) {
			t.Fatalf("Index mismatch at %d seqs=%v", at, sorted)
		}
		if panebind.After(items, at) != firstIndex(sorted, at, false) {
			t.Fatalf("After mismatch at %d seqs=%v", at, sorted)
		}
	})
}

func firstIndex(sorted []int, at int, ge bool) int {
	for i, s := range sorted {
		if ge && s >= at {
			return i
		}
		if !ge && s > at {
			return i
		}
	}
	return len(sorted)
}
