package runtimereg

import (
	"testing"
	"time"
)

func TestAwayHoldsThreadWithoutListingIt(t *testing.T) {
	now := time.Unix(100, 0)
	claims := map[string]string{"worker": "thread"}
	record := RetainCodexThreads(Away{}, "", claims, now)
	delete(claims, "worker")
	away := map[string]Away{"runtime": record}
	if len(record.Rows) != 0 || !AwayHoldsThread(away, "opaque", "thread", now, time.Minute) ||
		AwayHoldsThread(away, "opaque", "other", now, time.Minute) || AwayHoldsThread(away, "opaque", "thread", now.Add(2*time.Minute), time.Minute) {
		t.Fatal("wrong retained claim or display row")
	}
	if !NamesNativeThread("opaque", "thread", nil, map[string]string{"worker": "opaque"}) ||
		!NamesNativeThread("opaque", "thread", nil, map[string]string{"worker": "thread"}) {
		t.Fatal("lost a reverse transcript claim")
	}
	if a := RetainCodexThreads(Away{}, "remote", map[string]string{"worker": "thread"}, now); len(a.CodexThreads) != 0 {
		t.Fatal("retained a remote-only thread")
	}
}
