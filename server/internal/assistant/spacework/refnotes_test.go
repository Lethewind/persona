package spacework

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type fakeRefReader struct {
	got          [][2]string
	rows         map[[2]string]string
	err          error
	beforeReturn func()
}

func (f *fakeRefReader) ConversationSpacesByRefs(_ context.Context, refs [][2]string) (map[[2]string]string, error) {
	f.got = append(f.got[:0], refs...)
	if f.beforeReturn != nil {
		f.beforeReturn()
	}
	if f.err != nil {
		return nil, f.err
	}
	out := map[[2]string]string{}
	for _, r := range refs {
		if sp, ok := f.rows[r]; ok {
			out[r] = sp
		}
	}
	return out, nil
}

func TestRefNotesCacheHitAndBatchLoad(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	cache := map[[2]string]string{{"server", "a"}: "health", {"box", "empty"}: ""}
	// The empty cached value is not authoritative with a reader and is re-verified; the absent
	// pair is a miss too. Both are batched; only the non-empty hit "server/a" is skipped.
	reader := &fakeRefReader{rows: map[[2]string]string{{"server", "b"}: "app", {"box", "empty"}: ""}}

	refs := [][2]string{{"server", "a"}, {"box", "empty"}, {"server", "b"}}
	got, err := RefNotes(ctx, refs, &cache, &mu, reader)
	if err != nil {
		t.Fatal(err)
	}
	if got[[2]string{"server", "a"}] != "health" || got[[2]string{"box", "empty"}] != "" || got[[2]string{"server", "b"}] != "app" {
		t.Fatalf("notes = %v", got)
	}
	wantMiss := [][2]string{{"box", "empty"}, {"server", "b"}}
	if !reflect.DeepEqual(reader.got, wantMiss) {
		t.Fatalf("reader refs = %v, want %v (only the non-empty hit is skipped)", reader.got, wantMiss)
	}
	if cache[[2]string{"server", "b"}] != "app" {
		t.Fatalf("loaded row not merged into cache: %v", cache)
	}

	// A second call serves the non-empty pair from cache and re-verifies only the empty pair; it
	// must not re-read the non-empty "server/b" again.
	got2, err := RefNotes(ctx, refs, &cache, &mu, reader)
	if err != nil || len(got2) != 3 {
		t.Fatalf("second read: %v %v", got2, err)
	}
	if want := [][2]string{{"box", "empty"}}; !reflect.DeepEqual(reader.got, want) {
		t.Fatalf("second reader refs = %v, want %v", reader.got, want)
	}
}

func TestRefNotesWarmNonEmptyCacheSkipsReader(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	cache := map[[2]string]string{{"server", "a"}: "health", {"server", "b"}: "app"}
	reader := &fakeRefReader{rows: map[[2]string]string{}}
	got, err := RefNotes(ctx, [][2]string{{"server", "a"}, {"server", "b"}}, &cache, &mu, reader)
	if err != nil {
		t.Fatal(err)
	}
	if got[[2]string{"server", "a"}] != "health" || got[[2]string{"server", "b"}] != "app" || len(reader.got) != 0 {
		t.Fatalf("warm non-empty cache must skip the reader: got=%v reader=%v", got, reader.got)
	}
}

func TestRefNotesNilReaderAndEmpty(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var cache map[[2]string]string // lazy init must work
	got, err := RefNotes(ctx, [][2]string{{"server", "a"}}, &cache, &mu, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("nil reader: %v %v", got, err)
	}
	got, err = RefNotes(ctx, nil, &cache, &mu, &fakeRefReader{})
	if err != nil || len(got) != 0 {
		t.Fatalf("empty refs: %v %v", got, err)
	}
}

func TestRefNotesReaderErrorKeepsCachedHits(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	cache := map[[2]string]string{{"server", "a"}: "health"}
	wantErr := errors.New("db down")
	reader := &fakeRefReader{err: wantErr}
	got, err := RefNotes(ctx, [][2]string{{"server", "a"}, {"server", "b"}}, &cache, &mu, reader)
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if got[[2]string{"server", "a"}] != "health" {
		t.Fatalf("cached hit lost on reader error: %v", got)
	}
}

func TestResolveHandoffsExactPairIsolationAndHiddenWins(t *testing.T) {
	ctx := context.Background()
	notes := func(_ context.Context, pairs [][2]string) (map[[2]string]string, error) {
		return map[[2]string]string{
			{"server", "a"}: "health", // persisted hidden note
			{"box", "b"}:    "health",
		}, nil
	}
	leaders := func(_ context.Context, machine, sid string) ([]string, bool) {
		// Every leader link reads as an empty/out-of-track directory: the fail-open reproducer.
		return []string{""}, true
	}
	refs := map[string][2]string{
		"server/a": {"server", "a"},
		"box/b":    {"box", "b"},
		"server/b": {"server", "b"},
	}
	got := ResolveHandoffs(ctx, refs, notes, leaders)

	if !containsSpace(got["server/a"].Spaces(), "health") || !got["server/a"].Known() {
		t.Fatalf("server/a must keep the hidden note: %+v", got["server/a"])
	}
	if !containsSpace(got["box/b"].Spaces(), "health") {
		t.Fatalf("box/b must carry its own hidden note: %+v", got["box/b"])
	}
	// server/b has no note and its leader is the out-of-track empty dir: known but visible.
	if !got["server/b"].Known() || containsSpace(got["server/b"].Spaces(), "health") {
		t.Fatalf("server/b must not inherit box/b's note: %+v", got["server/b"])
	}
}

func TestResolveHandoffsNoEvidenceUnknown(t *testing.T) {
	ctx := context.Background()
	notes := func(context.Context, [][2]string) (map[[2]string]string, error) {
		return map[[2]string]string{}, nil
	}
	leaders := func(context.Context, string, string) ([]string, bool) { return []string{""}, false }
	got := ResolveHandoffs(ctx, map[string][2]string{"server/x": {"server", "x"}}, notes, leaders)
	if got["server/x"].Known() {
		t.Fatalf("a ref with no note and no leader evidence must stay unknown: %+v", got["server/x"])
	}
}

// TestResolveHandoffsNoteReadErrorFailsClosed is P1-1: when the exact note read fails and the pair has
// no authoritative non-empty cached note, a leader that only reports an out-of-space visible directory
// must not make the ref known. The root gate blocks every !known handoff, so the hidden receipt is held.
func TestResolveHandoffsNoteReadErrorFailsClosed(t *testing.T) {
	ctx := context.Background()
	wantErr := errors.New("conversation spaces: db down")
	notes := func(context.Context, [][2]string) (map[[2]string]string, error) {
		return map[[2]string]string{}, wantErr
	}
	// The leader's links resolve to the assistant's own/out-of-track empty directory: the fail-open reproducer.
	leaders := func(context.Context, string, string) ([]string, bool) { return []string{""}, true }
	got := ResolveHandoffs(ctx, map[string][2]string{"server/a": {"server", "a"}}, notes, leaders)
	h := got["server/a"]
	if h.Known() {
		t.Fatalf("a failed note read with no authoritative note must stay unknown, got %+v", h)
	}
	// This is exactly the predicate unshownConversationsFor applies (todo_scope.go): !known blocks.
	blocked := !h.Known() || containsSpace(h.Spaces(), "health")
	if !blocked {
		t.Fatalf("the error-path handoff must be blocked by the unshown gate: %+v", h)
	}

	// A pair that DID get an authoritative non-empty cached hit survives the same read error: its
	// hidden space stays in the union and the ref remains known (the policy gate blocks it anyway).
	notesHit := func(context.Context, [][2]string) (map[[2]string]string, error) {
		return map[[2]string]string{{"server", "a"}: "health"}, wantErr
	}
	hit := ResolveHandoffs(ctx, map[string][2]string{"server/a": {"server", "a"}}, notesHit, leaders)["server/a"]
	if !hit.Known() || !containsSpace(hit.Spaces(), "health") {
		t.Fatalf("an authoritative non-empty note must survive a read error: %+v", hit)
	}
}

// TestRefNotesStaleEmptyCacheReVerified is P1-2: after a restart the book may hold "" for a pair whose
// durable row is the hidden "health" space. With a reader, that empty cache entry is not authoritative;
// RefNotes must query the store and return the persisted non-empty space so the ref is blocked.
func TestRefNotesStaleEmptyCacheReVerified(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	k := [2]string{"server", "a"}
	cache := map[[2]string]string{k: ""} // stale empty written before the durable health note survived
	reader := &fakeRefReader{rows: map[[2]string]string{k: "health"}}

	got, err := RefNotes(ctx, [][2]string{k}, &cache, &mu, reader)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reader.got, [][2]string{k}) {
		t.Fatalf("the empty cache entry must be re-read from the DB, got %v", reader.got)
	}
	if got[k] != "health" {
		t.Fatalf("RefNotes = %q, want the persisted health space", got[k])
	}
	if cache[k] != "health" {
		t.Fatalf("cache = %q, want health after DB verification", cache[k])
	}

	// The returned note must drive the fail-closed hidden-space decision through ResolveHandoffs.
	notes := func(_ context.Context, _ [][2]string) (map[[2]string]string, error) {
		return got, nil
	}
	leaders := func(context.Context, string, string) ([]string, bool) { return []string{""}, true }
	h := ResolveHandoffs(ctx, map[string][2]string{"server/a": k}, notes, leaders)["server/a"]
	if !containsSpace(h.Spaces(), "health") {
		t.Fatalf("the verified health note must be in the handoff spaces: %+v", h)
	}
}

// TestRefNotesConcurrentNonEmptyWinsWriteback is P1-2: a DB read that returns "" must not overwrite a
// non-empty space a concurrent note promoted into the cache between the read and the write-back. Both the
// cache and the returned value keep the non-empty space.
func TestRefNotesConcurrentNonEmptyWinsWriteback(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	k := [2]string{"server", "a"}
	cache := map[[2]string]string{k: ""}
	reader := &fakeRefReader{rows: map[[2]string]string{k: ""}}
	// Simulate a concurrent noteConversationSpaces promotion landing after the DB read but before merge.
	reader.beforeReturn = func() {
		mu.Lock()
		cache[k] = "health"
		mu.Unlock()
	}

	got, err := RefNotes(ctx, [][2]string{k}, &cache, &mu, reader)
	if err != nil {
		t.Fatal(err)
	}
	if got[k] != "health" {
		t.Fatalf("returned note = %q, want the concurrent non-empty health space", got[k])
	}
	if cache[k] != "health" {
		t.Fatalf("cache = %q, want health not overwritten by the stale empty read", cache[k])
	}
}

func containsSpace(spaces []string, want string) bool {
	for _, sp := range spaces {
		if sp == want {
			return true
		}
	}
	return false
}

func TestLeaderSpaces(t *testing.T) {
	runCalled := false
	run := func() (string, bool, error) {
		runCalled = true
		return "app", true, nil
	}
	if spaces, known := LeaderSpaces([]string{"health", "app"}, false, run); !known || len(spaces) != 2 {
		t.Fatalf("cwd spaces: %v %v", spaces, known)
	}
	if runCalled {
		t.Fatal("the run fallback must not run when cwd spaces exist")
	}
	if spaces, known := LeaderSpaces(nil, true, run); !known || len(spaces) != 1 || spaces[0] != "" {
		t.Fatalf("kept out-of-track cwd: %v %v", spaces, known)
	}
	if spaces, known := LeaderSpaces(nil, false, run); !known || spaces[0] != "app" {
		t.Fatalf("run found: %v %v", spaces, known)
	}
	if spaces, known := LeaderSpaces(nil, false, func() (string, bool, error) { return "", false, nil }); known || spaces[0] != "" {
		t.Fatalf("run missing must be unknown: %v %v", spaces, known)
	}
	if spaces, known := LeaderSpaces(nil, false, func() (string, bool, error) { return "", false, errors.New("boom") }); known || spaces[0] != "" {
		t.Fatalf("run error must be unknown: %v %v", spaces, known)
	}
}

func TestRunSessionSpace(t *testing.T) {
	list := []proto.Session{
		{SessionID: "a", Space: "health"},
		{SessionID: "b", Cwd: "/home/u/code/app"},
	}
	if sp, ok := RunSessionSpace(list, "a"); !ok || sp != "health" {
		t.Fatalf("explicit space: %q %v", sp, ok)
	}
	if _, ok := RunSessionSpace(list, "missing"); ok {
		t.Fatal("a missing session must report not found")
	}
}
