package peer

import (
	"os"
	"sync"
	"testing"
	"time"
)

// TestCCPluginSameEffortUpdatesTimeWithoutRebuildingList updates the effort observation only
// when the level changes or a newer millisecond stamp arrives; a repeat poll
// with the same level/stamp must not rebuild the list notification.
func TestCCPluginSameEffortUpdatesTimeWithoutRebuildingList(t *testing.T) {
	var r PluginRegistry
	now := time.Unix(1_700_000_000, 0)
	poll := func(level string, at int64) bool {
		_, _, _, _, changed := r.Polled("s1", 1, "", "", PluginCaps{}, false, false, PluginEffort{Level: level, AtMS: at}, now)
		return changed
	}
	if !poll("high", 1) || poll("high", 2) || !poll("low", 3) {
		t.Fatal("expected a list notification only for a new or changed level")
	}
	observed, _ := r.ObservedEffort("s1", now)
	if observed.Level != "low" || observed.AtMS != 3 {
		t.Fatalf("last observation: %+v", observed)
	}
}

// TestCCPluginLineSeen pins the transcript-origin classifier the node
// forwards to: a plugin asUser line and a queue-operation enqueue count;
// delivered-as-message echoes, other plugins, meta peer lines and dequeues do
// not.
func TestCCPluginLineSeen(t *testing.T) {
	const needle = "merge it"
	for _, c := range []struct {
		line string
		want bool
	}{
		{`{"type":"user","message":{"role":"user","content":"merge it now"},"origin":{"kind":"plugin","name":"persona","asUser":true}}`, true},
		{`{"type":"user","message":{"role":"user","content":"The persona plugin sent a message:\nmerge it"},"origin":{"kind":"plugin","name":"persona"}}`, false},
		{`{"type":"user","message":{"role":"user","content":"merge it"},"origin":{"kind":"plugin","name":"other","asUser":true}}`, false},
		{`{"type":"user","message":{"role":"user","content":"merge it"},"isMeta":true,"origin":{"kind":"peer","name":"Persona"}}`, false},
		{`{"type":"queue-operation","operation":"enqueue","content":"merge it"}`, true},
		{`{"type":"queue-operation","operation":"dequeue","content":"merge it"}`, false},
		{`{"type":"user","message":{"role":"user","content":"something else"},"origin":{"kind":"plugin","name":"persona","asUser":true}}`, false},
	} {
		if got := PluginLineSeen([]byte(c.line), needle); got != c.want {
			t.Errorf("%s: %v", c.line, got)
		}
	}
}

// TestIsHTTPRequestLine keeps the request-line detector strict: only a
// method token followed by whitespace and an HTTP version counts.
func TestIsHTTPRequestLine(t *testing.T) {
	for line, want := range map[string]bool{
		"POST /claude-plugin/v1/poll HTTP/1.1\r\n": true,
		"GET / HTTP/1.1\r\n":                       true,
		`{"kind":"ping"}` + "\n":                   false,
		"POSTAL\n":                                 false,
	} {
		if IsHTTPRequestLine([]byte(line)) != want {
			t.Errorf("%q", line)
		}
	}
}

// TestCCPluginCompactionRegistryRacesCleanly exercises the compaction ledger's
// pid-scoped end semantics under concurrent begin/read/end across two sessions.
func TestCCPluginCompactionRegistryRacesCleanly(t *testing.T) {
	var r PluginRegistry
	now := time.Now()
	const sidA = "0d000000-0000-4000-8000-00000000000a"
	const sidB = "0d000000-0000-4000-8000-00000000000b"
	r.BeginCompaction(sidA, PluginCompaction{Pid: 10, Started: now}, now)
	r.EndCompaction(sidA, 11)
	if _, ok := r.Compaction(sidA); !ok {
		t.Fatal("a different process ended the report")
	}
	r.EndCompaction(sidA, 10)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := sidA
			if i%2 == 0 {
				id = sidB
			}
			r.BeginCompaction(id, PluginCompaction{Pid: os.Getpid(), Started: time.Now()}, time.Now())
			_, _ = r.Compaction(id)
			r.EndCompaction(id, os.Getpid())
		}(i)
	}
	wg.Wait()
}
