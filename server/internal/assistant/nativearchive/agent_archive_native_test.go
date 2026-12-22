package nativearchive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// nodeCall is one call the component made of a node, its params as the node reads them.
type nodeCall struct {
	Machine, Method string
	Params          map[string]any
}

// seenMark is one read receipt the component moved.
type seenMark struct {
	Machine, Session string
	At               time.Time
}

// personaRecord is one of Persona's own archive records as Lookup tells it.
type personaRecord struct {
	session               proto.Session
	archived, personaOnly bool
}

type personaRecords map[string]personaRecord

func (p personaRecords) Lookup(key string) (proto.Session, bool, bool, bool) {
	r, ok := p[key]
	return r.session, r.archived, r.personaOnly, ok
}

// fakeHost plays the rest of the assistant: a store (nil: no database), the nodes, each node's listing, the read
// receipts and Persona's own archive. It keeps every call, log line and receipt whole.
type fakeHost struct {
	store *platformtest.MemStore

	mu           sync.Mutex
	answer       func(nodeCall) (any, error) // nil: the tool archives it ("done")
	calls        []nodeCall
	logs         []string
	seen         []seenMark
	listed       map[[2]string]proto.Session
	persona      personaRecords
	personaReads int
}

var _ Host = (*fakeHost)(nil)

func newTest() (*Component, *fakeHost) {
	h := &fakeHost{store: &platformtest.MemStore{}, listed: map[[2]string]proto.Session{}}
	return New(h, &Book{}), h
}

func (h *fakeHost) Store() platform.Store {
	if h.store == nil {
		return nil
	}
	return h.store
}

func (h *fakeHost) Logf(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
}

func (h *fakeHost) NodeCall(_ context.Context, machine, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	call := nodeCall{Machine: machine, Method: method}
	if err := json.Unmarshal(raw, &call.Params); err != nil {
		return err
	}
	h.mu.Lock()
	h.calls = append(h.calls, call)
	answer := h.answer
	h.mu.Unlock()
	var res any = map[string]any{"native": "done"}
	if answer != nil {
		if res, err = answer(call); err != nil {
			return err
		}
	}
	if raw, err = json.Marshal(res); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (h *fakeHost) PhysicalSession(machine, session string) (proto.Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	row, ok := h.listed[[2]string{machine, session}]
	return row, ok
}

func (h *fakeHost) RecordSessionSeenAt(_ context.Context, machine, session string, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen = append(h.seen, seenMark{machine, session, at})
}

func (h *fakeHost) PersonaArchives() PersonaArchives {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.personaReads++
	return h.persona
}

// list makes the node list row under machine and the id it was asked by.
func (h *fakeHost) list(machine, id string, row proto.Session) {
	h.mu.Lock()
	h.listed[[2]string{machine, id}] = row
	h.mu.Unlock()
}

func (h *fakeHost) got() (calls []nodeCall, logs []string, seen []seenMark) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls), slices.Clone(h.logs), slices.Clone(h.seen)
}

// recordsKey is the setting the records have always been kept in: under another key a manager would lose them.
const recordsKey = "sessions.archived.native"

// stored is the records as the store holds them (wish is the process's own and is not stored).
func stored(t *testing.T, h *fakeHost) map[string]agentNativeArchive {
	t.Helper()
	raw, ok := h.store.Raw(recordsKey)
	if !ok {
		return nil
	}
	var out map[string]agentNativeArchive
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// loaded makes the book read with recs in it.
func loaded(c *Component, recs map[string]agentNativeArchive) {
	c.book.mu.Lock()
	c.book.loaded, c.book.records = true, recs
	c.book.mu.Unlock()
}

func record(c *Component, key string) (agentNativeArchive, bool) {
	c.book.mu.Lock()
	defer c.book.mu.Unlock()
	rec, ok := c.book.records[key]
	return rec, ok
}

func archiveCall(machine, method, session string) nodeCall {
	return nodeCall{Machine: machine, Method: method, Params: map[string]any{"session_id": session}}
}

func TestBackoffDoublesUpToItsMost(t *testing.T) {
	for tries, want := range map[int]time.Duration{0: time.Minute, 1: time.Minute, 2: 2 * time.Minute,
		3: 4 * time.Minute, 5: 16 * time.Minute, 6: 30 * time.Minute, 40: 30 * time.Minute} {
		if got := nativeArchiveBackoff(tries); got != want {
			t.Errorf("backoff after %d tries = %v, want %v", tries, got, want)
		}
	}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		rec  agentNativeArchive
		want bool
	}{
		{"never tried", agentNativeArchive{State: Pending}, true},
		{"tried twice, a minute ago", agentNativeArchive{State: Pending, At: now.Add(-time.Minute), Tries: 2}, false},
		{"tried twice, two minutes ago", agentNativeArchive{State: Pending, At: now.Add(-2 * time.Minute), Tries: 2}, true},
		{"done", agentNativeArchive{State: Done}, false},
		{"unsupported", agentNativeArchive{State: Unsupported}, false},
	} {
		if got := tc.rec.retryDue(now); got != tc.want {
			t.Errorf("%s: retryDue = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRefusalIsClearedByNewEvidence(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	listedThen := nativeArchiveRefusal{Listed: true, SourceKind: "codex_history", UpdatedAt: at}
	conflict := nativeArchiveRefusal{IdentityConflict: true, Listed: true, SourceKind: "codex_history", UpdatedAt: at}
	newer := proto.Session{SourceKind: "codex_history", UpdatedAt: at.Add(time.Hour)}
	deleted := newer
	deleted.SetDeleted(true)
	for _, tc := range []struct {
		name   string
		r      nativeArchiveRefusal
		row    proto.Session
		listed bool
		want   bool
	}{
		{"not listed", listedThen, newer, false, false},
		{"listed as the assistant", listedThen, proto.Session{Assistant: true, SourceKind: "codex_history", UpdatedAt: at.Add(time.Hour)}, true, false},
		{"listed deleted", listedThen, deleted, true, false},
		{"listed as a conflict", listedThen, proto.Session{SourceKind: nativeArchiveIdentityConflict, UpdatedAt: at.Add(time.Hour)}, true, false},
		{"listed unchanged", listedThen, proto.Session{SourceKind: "codex_history", UpdatedAt: at}, true, false},
		{"listed newer", listedThen, newer, true, true},
		{"listed from another source", listedThen, proto.Session{SourceKind: "runtime", UpdatedAt: at}, true, true},
		{"listed now, not then", nativeArchiveRefusal{SourceKind: "codex_history", UpdatedAt: at}, proto.Session{SourceKind: "codex_history", UpdatedAt: at}, true, true},
		{"conflict, the same source", conflict, newer, true, false},
		{"conflict, no source", conflict, proto.Session{UpdatedAt: at.Add(time.Hour)}, true, false},
		{"conflict, another source", conflict, proto.Session{SourceKind: "runtime", UpdatedAt: at}, true, true},
	} {
		if got := tc.r.clearedBy(tc.row, tc.listed); got != tc.want {
			t.Errorf("%s: clearedBy = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// One call of the worker keeps what the tool answered, whole, in the book and the store, logs a refusal or a retry,
// and moves the read receipt of an archive the tool has.
func TestOnceKeepsWhatTheToolAnswered(t *testing.T) {
	updated := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	row := proto.Session{MachineID: "mac", SessionID: "s1", SourceKind: "codex_history", UpdatedAt: updated}
	evidence := &nativeArchiveRefusal{Listed: true, SourceKind: "codex_history", UpdatedAt: updated}
	for _, tc := range []struct {
		name     string
		restore  bool
		listedAs string // the id the node lists s1 under ("": s1)
		answer   any
		err      error
		want     agentNativeArchive // At, the ids and Archived are filled in
		logs     []string
		seen     []string
	}{
		{name: "done", answer: map[string]any{"native": "done", "via": "app_server"},
			want: agentNativeArchive{State: Done, Via: "app_server"}, seen: []string{"s1"}},
		{name: "done under another id", listedAs: "s1-next", answer: map[string]any{"native": "done", "already": true},
			want: agentNativeArchive{State: Done}, seen: []string{"s1", "s1-next"}},
		{name: "restored", restore: true, answer: map[string]any{"native": "done", "via": "cli"},
			want: agentNativeArchive{State: Done, Via: "cli"}},
		{name: "no archive of its own", answer: map[string]any{"native": "unsupported", "reason": "claude has no archive of its own"},
			want: agentNativeArchive{State: Unsupported, Error: "claude has no archive of its own"}},
		{name: "a node older than native archive", err: &rpc.Error{Message: "unknown method session.archive"},
			want: agentNativeArchive{State: Unsupported}},
		{name: "identity conflict", err: &rpc.Error{Code: "identity_conflict", Message: "ambiguous session"},
			want: agentNativeArchive{State: Unsupported, Error: "ambiguous session", Refusal: &nativeArchiveRefusal{
				IdentityConflict: true, Listed: true, SourceKind: "codex_history", UpdatedAt: updated}},
			logs: []string{"native archive mac/s1 (session.archive): refused: ambiguous session"}},
		{name: "not found", err: &rpc.Error{Code: "not_found", Message: "no such session"},
			want: agentNativeArchive{State: Unsupported, Error: "no such session", Refusal: evidence},
			logs: []string{"native archive mac/s1 (session.archive): refused: no such session"}},
		{name: "nothing to resume", restore: true, err: &rpc.Error{Code: proto.CodeResumeUnknown, Message: "nothing to resume"},
			want: agentNativeArchive{State: Unsupported, Error: "nothing to resume", Refusal: evidence},
			logs: []string{"native archive mac/s1 (session.unarchive): refused: nothing to resume"}},
		{name: "unsupported", err: &rpc.Error{Code: "unsupported", Message: "this runtime has no archive"},
			want: agentNativeArchive{State: Unsupported, Error: "this runtime has no archive"},
			logs: []string{"native archive mac/s1 (session.archive): refused: this runtime has no archive"}},
		{name: "bad request", err: &rpc.Error{Code: "bad_request", Message: "session_id is required"},
			want: agentNativeArchive{State: Unsupported, Error: "session_id is required"},
			logs: []string{"native archive mac/s1 (session.archive): refused: session_id is required"}},
		{name: "invalid id", err: &rpc.Error{Message: `invalid session id "s1"`},
			want: agentNativeArchive{State: Unsupported, Error: `invalid session id "s1"`},
			logs: []string{`native archive mac/s1 (session.archive): refused: invalid session id "s1"`}},
		{name: "offline", err: errors.New("machine offline"),
			want: agentNativeArchive{State: Pending, Error: "machine offline", Tries: 1},
			logs: []string{"native archive mac/s1 (session.archive): machine offline; tried again later"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, h := newTest()
				listed := row
				if tc.listedAs != "" {
					listed.SessionID = tc.listedAs
				}
				h.list("mac", "s1", listed)
				h.answer = func(nodeCall) (any, error) { return tc.answer, tc.err }
				key := archiveread.RuntimeListID("mac", "s1")
				loaded(c, map[string]agentNativeArchive{key: {MachineID: "mac", SessionID: "s1", Archived: !tc.restore, State: Pending, wish: 1}})
				if c.nativeArchiveOnce(t.Context(), key) {
					t.Fatal("another wish reported, none was made")
				}
				want := tc.want
				want.MachineID, want.SessionID, want.Archived, want.At = "mac", "s1", !tc.restore, time.Now().UTC()
				if got := stored(t, h); !reflect.DeepEqual(got, map[string]agentNativeArchive{key: want}) {
					t.Errorf("stored %+v\nwant %+v", got, want)
				}
				want.wish = 1
				if got, _ := record(c, key); !reflect.DeepEqual(got, want) {
					t.Errorf("book %+v\nwant %+v", got, want)
				}
				method := SessionArchive
				if tc.restore {
					method = SessionUnarchive
				}
				var seen []seenMark
				for _, id := range tc.seen {
					seen = append(seen, seenMark{"mac", id, updated})
				}
				calls, logs, gotSeen := h.got()
				if !reflect.DeepEqual(calls, []nodeCall{archiveCall("mac", method, "s1")}) {
					t.Errorf("calls %+v", calls)
				}
				if !reflect.DeepEqual(logs, tc.logs) {
					t.Errorf("logs %q, want %q", logs, tc.logs)
				}
				if !reflect.DeepEqual(gotSeen, seen) {
					t.Errorf("read receipts %+v, want %+v", gotSeen, seen)
				}
				if got := c.View("mac", "s1"); !reflect.DeepEqual(got, &proto.NativeArchive{Archived: !tc.restore, State: want.State, Error: want.Error}) {
					t.Errorf("view %+v", got)
				}
			})
		})
	}
}

// A record is asked of its tool only when a pending try is due or the node lists new evidence about a refusal.
func TestOnceAsksOnlyWhenDue(t *testing.T) {
	at := time.Now().UTC()
	refused := &nativeArchiveRefusal{Listed: true, SourceKind: "codex_history", UpdatedAt: at}
	for _, tc := range []struct {
		name   string
		rec    *agentNativeArchive // nil: no record of the key
		listed proto.Session
		asked  bool
	}{
		{"no record", nil, proto.Session{}, false},
		{"done", &agentNativeArchive{State: Done, At: at.Add(-time.Hour)}, proto.Session{}, false},
		{"pending, not due", &agentNativeArchive{State: Pending, At: at, Tries: 1}, proto.Session{}, false},
		{"pending, due", &agentNativeArchive{State: Pending, At: at.Add(-2 * time.Minute), Tries: 1}, proto.Session{}, true},
		{"refused, listed the same", &agentNativeArchive{State: Unsupported, At: at, Refusal: refused},
			proto.Session{SourceKind: "codex_history", UpdatedAt: at}, false},
		{"refused, listed newer", &agentNativeArchive{State: Unsupported, At: at, Refusal: refused},
			proto.Session{SourceKind: "codex_history", UpdatedAt: at.Add(time.Second)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newTest()
			key := archiveread.RuntimeListID("mac", "s1")
			recs := map[string]agentNativeArchive{}
			if tc.rec != nil {
				rec := *tc.rec
				rec.MachineID, rec.SessionID, rec.Archived, rec.wish = "mac", "s1", true, 1
				recs[key] = rec
			}
			if tc.listed.SourceKind != "" {
				tc.listed.MachineID, tc.listed.SessionID = "mac", "s1"
				h.list("mac", "s1", tc.listed)
			}
			loaded(c, recs)
			c.nativeArchiveOnce(t.Context(), key)
			var wantCalls []nodeCall
			var wantSeen []seenMark
			if tc.asked {
				wantCalls = []nodeCall{archiveCall("mac", SessionArchive, "s1")}
				wantSeen = []seenMark{{"mac", "s1", tc.listed.UpdatedAt}}
			}
			calls, logs, seen := h.got()
			if !reflect.DeepEqual(calls, wantCalls) || len(logs) != 0 || !reflect.DeepEqual(seen, wantSeen) {
				t.Fatalf("calls %+v, logs %q, read receipts %+v; want calls %+v, read receipts %+v", calls, logs, seen, wantCalls, wantSeen)
			}
			if _, ok := h.store.Raw(recordsKey); ok != tc.asked {
				t.Errorf("records written %v, want %v", ok, tc.asked)
			}
		})
	}
}

// The user restores the session while the tool is being asked to archive it: the archive's answer is not kept, and
// the restore is asked next, by the same worker.
func TestAWishMadeDuringTheCallIsMadeNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		row := proto.Session{MachineID: "mac", SessionID: "s1"}
		h.answer = func(call nodeCall) (any, error) {
			if call.Method == SessionArchive {
				c.Wanted(row, false)
			}
			return map[string]any{"native": "done"}, nil
		}
		c.Wanted(row, true)
		synctest.Wait()
		calls, logs, seen := h.got()
		if want := []nodeCall{archiveCall("mac", SessionArchive, "s1"), archiveCall("mac", SessionUnarchive, "s1")}; !reflect.DeepEqual(calls, want) {
			t.Errorf("calls %+v", calls)
		}
		if len(logs) != 0 || len(seen) != 0 {
			t.Errorf("logs %q, read receipts %+v", logs, seen)
		}
		key := archiveread.RuntimeListID("mac", "s1")
		want := agentNativeArchive{MachineID: "mac", SessionID: "s1", State: Done, At: time.Now().UTC()}
		if got := stored(t, h); !reflect.DeepEqual(got, map[string]agentNativeArchive{key: want}) {
			t.Errorf("stored %+v", got)
		}
		if got := c.View("mac", "s1"); !reflect.DeepEqual(got, &proto.NativeArchive{State: Done}) {
			t.Errorf("view %+v", got)
		}
		c.book.mu.Lock()
		running := len(c.book.running)
		c.book.mu.Unlock()
		if running != 0 {
			t.Errorf("%d workers still running", running)
		}
	})
}

// The same archive asked again while the tool is being asked is asked again once the call ends: a wish made during
// a call is made after it, even the same way.
func TestTheSameWishMadeDuringTheCallIsMadeAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		row := proto.Session{MachineID: "mac", SessionID: "s1"}
		var again sync.Once
		h.answer = func(nodeCall) (any, error) {
			again.Do(func() { c.Wanted(row, true) })
			return map[string]any{"native": "done", "via": "cli"}, nil
		}
		c.Wanted(row, true)
		synctest.Wait()
		calls, logs, seen := h.got()
		if want := []nodeCall{archiveCall("mac", SessionArchive, "s1"), archiveCall("mac", SessionArchive, "s1")}; !reflect.DeepEqual(calls, want) {
			t.Errorf("calls %+v", calls)
		}
		// Only the answer that is kept moves the read receipt; the node lists no row of s1, so it moves to no time.
		if want := []seenMark{{"mac", "s1", time.Time{}}}; len(logs) != 0 || !reflect.DeepEqual(seen, want) {
			t.Errorf("logs %q, read receipts %+v", logs, seen)
		}
		key := archiveread.RuntimeListID("mac", "s1")
		want := agentNativeArchive{MachineID: "mac", SessionID: "s1", Archived: true, State: Done, Via: "cli", At: time.Now().UTC()}
		if got := stored(t, h); !reflect.DeepEqual(got, map[string]agentNativeArchive{key: want}) {
			t.Errorf("stored %+v", got)
		}
		want.wish = 2
		if got, _ := record(c, key); !reflect.DeepEqual(got, want) {
			t.Errorf("book %+v", got)
		}
	})
}

// Before the records are read, every session counts as asked (a restore asked of a tool with none is harmless) and a
// wish made then wins over what is read.
func TestWishesBeforeTheReadWinOverIt(t *testing.T) {
	c, h := newTest()
	k1, k2 := archiveread.RuntimeListID("mac", "s1"), archiveread.RuntimeListID("mac", "s2")
	saved := map[string]agentNativeArchive{
		k1: {MachineID: "mac", SessionID: "s1", Archived: true, State: Done},
		k2: {MachineID: "mac", SessionID: "s2", Archived: false, State: Done},
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	h.store.SetRaw(recordsKey, raw)
	if !c.Asked(k2) || !c.Asked("unknown") {
		t.Fatal("a session counts as asked before the records are read")
	}
	wish := agentNativeArchive{MachineID: "mac", SessionID: "s1", Archived: false, State: Pending, wish: 1}
	c.book.mu.Lock()
	c.book.intents = map[string]agentNativeArchive{k1: wish}
	c.book.mu.Unlock()
	if c.Asked(k1) {
		t.Fatal("the wish to restore s1 is what was asked")
	}
	if got := c.View("mac", "s1"); !reflect.DeepEqual(got, &proto.NativeArchive{State: Pending}) {
		t.Fatalf("view before the read %+v", got)
	}
	if err := c.load(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.book.mu.Lock()
	records, intents, isLoaded := c.book.records, c.book.intents, c.book.loaded
	c.book.mu.Unlock()
	if want := map[string]agentNativeArchive{k1: wish, k2: saved[k2]}; !isLoaded || intents != nil || !reflect.DeepEqual(records, want) {
		t.Fatalf("after the read: loaded %v, intents %+v, records %+v", isLoaded, intents, records)
	}
	if c.Asked(k1) || c.Asked(k2) || c.Asked("unknown") {
		t.Fatal("after the read only an archive wish counts as asked")
	}
	if got := c.View("mac", "s2"); !reflect.DeepEqual(got, &proto.NativeArchive{State: Done}) {
		t.Fatalf("view of s2 %+v", got)
	}
	if got := c.View("mac", "s3"); got != nil {
		t.Fatalf("view of a session never asked %+v", got)
	}
	if calls, logs, seen := h.got(); len(calls) != 0 || len(logs) != 0 || len(seen) != 0 {
		t.Fatalf("calls %+v, logs %q, read receipts %+v", calls, logs, seen)
	}
}

// An archive request waits for the tool's answer at most nativeArchiveAwait, and not at all when nothing is asked.
func TestAwaitedWaitsALittleForTheTool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		if got := c.Awaited(t.Context(), "mac", "s1"); got != nil {
			t.Fatalf("nothing asked: %+v", got)
		}
		release := make(chan struct{})
		h.answer = func(nodeCall) (any, error) {
			<-release
			return map[string]any{"native": "done"}, nil
		}
		c.Wanted(proto.Session{MachineID: "mac", SessionID: "s1"}, true)
		start := time.Now()
		if got := c.Awaited(t.Context(), "mac", "s1"); !reflect.DeepEqual(got, &proto.NativeArchive{Archived: true, State: Pending}) {
			t.Fatalf("while the tool is slow: %+v", got)
		}
		if waited := time.Since(start); waited != nativeArchiveAwait {
			t.Fatalf("waited %v, want %v", waited, nativeArchiveAwait)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start = time.Now()
		c.Awaited(ctx, "mac", "s1")
		if waited := time.Since(start); waited != time.Second {
			t.Fatalf("waited %v past the request's end", waited)
		}
		close(release)
		synctest.Wait()
		start = time.Now()
		if got := c.Awaited(t.Context(), "mac", "s1"); !reflect.DeepEqual(got, &proto.NativeArchive{Archived: true, State: Done}) || time.Since(start) != 0 {
			t.Fatalf("once the tool answered: %+v after %v", got, time.Since(start))
		}
		calls, logs, seen := h.got()
		if !reflect.DeepEqual(calls, []nodeCall{archiveCall("mac", SessionArchive, "s1")}) || len(logs) != 0 ||
			!reflect.DeepEqual(seen, []seenMark{{"mac", "s1", time.Time{}}}) {
			t.Fatalf("calls %+v, logs %q, read receipts %+v", calls, logs, seen)
		}
	})
}

// A machine's new session list follows a restore Persona made by itself, unless the archive was Persona's alone, and
// tries again what is due on that machine. Persona's records are read once for the whole list.
func TestListedFollowsPersonasOwnRestore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		key := func(machine, session string) string { return archiveread.RuntimeListID(machine, session) }
		done := time.Now().UTC().Add(-time.Hour)
		loaded(c, map[string]agentNativeArchive{
			key("mac", "s1"): {MachineID: "mac", SessionID: "s1", Archived: true, State: Done, At: done},
			key("mac", "s2"): {MachineID: "mac", SessionID: "s2", Archived: false, State: Done, At: done},
			key("mac", "s3"): {MachineID: "mac", SessionID: "s3", Archived: true, State: Pending},
			key("box", "s4"): {MachineID: "box", SessionID: "s4", Archived: true, State: Pending},
			key("mac", "s5"): {MachineID: "mac", SessionID: "s5", Archived: true, State: Done, At: done},
		})
		h.persona = personaRecords{
			key("mac", "s1"): {session: proto.Session{MachineID: "mac", SessionID: "s1"}, archived: false},
			key("mac", "s2"): {session: proto.Session{MachineID: "mac", SessionID: "s2"}, archived: true, personaOnly: true},
			key("mac", "s5"): {session: proto.Session{MachineID: "mac", SessionID: "s5"}, archived: true},
		}
		c.Listed("mac")
		synctest.Wait()
		calls, logs, seen := h.got()
		slices.SortFunc(calls, func(a, b nodeCall) int {
			return strings.Compare(a.Params["session_id"].(string), b.Params["session_id"].(string))
		})
		want := []nodeCall{archiveCall("mac", SessionUnarchive, "s1"), archiveCall("mac", SessionArchive, "s3")}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls %+v\nwant %+v", calls, want)
		}
		if h.personaReads != 1 {
			t.Fatalf("Persona's records read %d times for one list", h.personaReads)
		}
		// The archive of s3 the tool now has moves its read receipt; the restore of s1 moves none.
		if want := []seenMark{{"mac", "s3", time.Time{}}}; len(logs) != 0 || !reflect.DeepEqual(seen, want) {
			t.Fatalf("logs %q, read receipts %+v", logs, seen)
		}
		if got := c.View("mac", "s1"); !reflect.DeepEqual(got, &proto.NativeArchive{State: Done}) {
			t.Fatalf("s1 %+v", got)
		}
	})
}

// Before the records are read, a machine's list starts the wishes made for that machine, which read them.
func TestListedBeforeTheReadStartsThatMachinesWishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		k1, k2 := archiveread.RuntimeListID("mac", "s1"), archiveread.RuntimeListID("box", "s2")
		c.book.intents = map[string]agentNativeArchive{
			k1: {MachineID: "mac", SessionID: "s1", Archived: true, State: Pending, wish: 1},
			k2: {MachineID: "box", SessionID: "s2", Archived: true, State: Pending, wish: 2},
		}
		c.Listed("mac")
		synctest.Wait()
		calls, logs, seen := h.got()
		if want := []nodeCall{archiveCall("mac", SessionArchive, "s1")}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls %+v", calls)
		}
		if want := []seenMark{{"mac", "s1", time.Time{}}}; len(logs) != 0 || !reflect.DeepEqual(seen, want) {
			t.Fatalf("logs %q, read receipts %+v", logs, seen)
		}
		// The read took both wishes in; box's waits for box's list.
		want := map[string]agentNativeArchive{
			k1: {MachineID: "mac", SessionID: "s1", Archived: true, State: Done, At: time.Now().UTC()},
			k2: {MachineID: "box", SessionID: "s2", Archived: true, State: Pending},
		}
		if got := stored(t, h); !reflect.DeepEqual(got, want) {
			t.Fatalf("stored %+v\nwant %+v", got, want)
		}
		if h.personaReads != 0 {
			t.Fatalf("Persona's records read %d times before the native ones", h.personaReads)
		}
	})
}

// Without a database the records are never read, and nothing is asked; a write the store refuses is logged.
func TestStoreFailuresAreLogged(t *testing.T) {
	c, h := newTest()
	h.store = nil
	key := archiveread.RuntimeListID("mac", "s1")
	c.book.intents = map[string]agentNativeArchive{key: {MachineID: "mac", SessionID: "s1", Archived: true, State: Pending, wish: 1}}
	if c.nativeArchiveOnce(t.Context(), key) {
		t.Fatal("another wish reported")
	}
	calls, logs, seen := h.got()
	if len(calls) != 0 || len(seen) != 0 || !reflect.DeepEqual(logs, []string{"native archive: no database"}) {
		t.Fatalf("without a database: calls %+v, logs %q, read receipts %+v", calls, logs, seen)
	}

	c, h = newTest()
	h.store.FailPuts(errors.New("disk full"))
	loaded(c, map[string]agentNativeArchive{key: {MachineID: "mac", SessionID: "s1", Archived: true, State: Pending, wish: 1}})
	c.nativeArchiveOnce(t.Context(), key)
	calls, logs, seen = h.got()
	if !reflect.DeepEqual(calls, []nodeCall{archiveCall("mac", SessionArchive, "s1")}) ||
		!reflect.DeepEqual(logs, []string{"save native archive: disk full"}) || !reflect.DeepEqual(seen, []seenMark{{"mac", "s1", time.Time{}}}) {
		t.Fatalf("a refused write: calls %+v, logs %q, read receipts %+v", calls, logs, seen)
	}
	if got, _ := record(c, key); got.State != Done {
		t.Fatalf("the answer is kept in memory: %+v", got)
	}
}

// Repeated native_archive_failed answers settle to Unsupported once nativeArchiveMaxFailedTries is reached, instead of
// polling the node every 30 minutes forever, and retry again only if the node later lists changed session evidence.
func TestNativeArchiveFailedCapsRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		key := archiveread.RuntimeListID("mac", "s1")
		at := time.Now().UTC()
		row := proto.Session{MachineID: "mac", SessionID: "s1", SourceKind: "codex_history", UpdatedAt: at}
		h.list("mac", "s1", row)
		h.answer = func(nodeCall) (any, error) {
			return nil, &rpc.Error{Code: nativeArchiveFailed, Message: "Codex did not unarchive it: Error: failed to unarchive session"}
		}

		loaded(c, map[string]agentNativeArchive{
			key: {
				MachineID: "mac",
				SessionID: "s1",
				Archived:  false,
				State:     Pending,
				At:        at.Add(-time.Hour),
				Tries:     nativeArchiveMaxFailedTries - 2,
				wish:      1,
			},
		})

		// The (cap - 1)-th attempt still remains Pending for one final retry window.
		c.Listed("mac")
		synctest.Wait()
		if got, _ := record(c, key); got.State != Pending || got.Tries != nativeArchiveMaxFailedTries-1 {
			t.Fatalf("before cap: %+v", got)
		}

		// Advancing past nativeArchiveRetryMost triggers the cap-th failure and settles to Unsupported with Refusal.
		<-time.After(nativeArchiveRetryMost)
		c.Listed("mac")
		synctest.Wait()
		got, _ := record(c, key)
		if got.State != Unsupported || got.Tries != 0 || got.Refusal == nil || !got.Refusal.Listed {
			t.Fatalf("at cap: %+v", got)
		}

		// Further Listed events with the same metadata do not keep calling the node.
		<-time.After(2 * nativeArchiveRetryMost)
		c.Listed("mac")
		synctest.Wait()
		calls, _, _ := h.got()
		if len(calls) != 2 {
			t.Fatalf("calls after cap = %d, want 2: %+v", len(calls), calls)
		}

		// Updated rollout evidence clears the refusal and retries once.
		row.UpdatedAt = time.Now().UTC()
		h.list("mac", "s1", row)
		h.answer = func(nodeCall) (any, error) { return map[string]any{"native": Done, "via": "cli"}, nil }
		c.Listed("mac")
		synctest.Wait()
		if after, _ := record(c, key); after.State != Done || after.Archived {
			t.Fatalf("after refreshed row: %+v", after)
		}
	})
}

func TestWantedWithTokenForwardsAndVetoesStaleRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		at := time.Now().UTC()
		sid := "desktop-agy-14141414-2222-4222-8222-222222222222"
		row := proto.Session{MachineID: "mac", SessionID: sid, SourceKind: proto.SourceRuntime, UpdatedAt: at}
		key := archiveread.RuntimeListID("mac", sid)
		h.list("mac", sid, row)

		var gotCalls []nodeCall
		h.answer = func(call nodeCall) (any, error) {
			gotCalls = append(gotCalls, call)
			return nil, &rpc.Error{Code: "stale_retirement", Message: "Desktop retirement token is no longer valid"}
		}

		c.WantedWithToken(row, true, "ret-tok-A")
		synctest.Wait()
		if len(gotCalls) != 1 || gotCalls[0].Method != SessionArchiveGuarded || gotCalls[0].Params["retirement_token"] != "ret-tok-A" {
			t.Fatalf("forwarded calls = %+v, want %s with retirement_token=ret-tok-A", gotCalls, SessionArchiveGuarded)
		}
		rec, ok := record(c, key)
		if !ok || rec.State != Unsupported || rec.Refusal != nil || !rec.TokenRequired {
			t.Fatalf("after stale_retirement: rec=%+v ok=%v, want Unsupported with nil Refusal and TokenRequired=true", rec, ok)
		}

		// Replacement profile lists the same SID with a newer UpdatedAt: MUST NOT retry the stale retirement archive!
		row.UpdatedAt = at.Add(time.Minute)
		h.list("mac", sid, row)
		c.Listed("mac")
		synctest.Wait()
		if len(gotCalls) != 1 {
			t.Fatalf("stale retirement retried on replacement profile: calls=%d, want 1", len(gotCalls))
		}

		// not_found on a token-bound retirement archive also settles permanently without refusal retry.
		sid2 := "desktop-agy-14141414-3333-4333-8333-333333333333"
		row2 := proto.Session{MachineID: "mac", SessionID: sid2, SourceKind: proto.SourceRuntime, UpdatedAt: at}
		key2 := archiveread.RuntimeListID("mac", sid2)
		h.list("mac", sid2, row2)
		h.answer = func(call nodeCall) (any, error) {
			gotCalls = append(gotCalls, call)
			return nil, &rpc.Error{Code: "not_found", Message: "no such session"}
		}
		c.WantedWithToken(row2, true, "ret-tok-B")
		synctest.Wait()
		if rec2, _ := record(c, key2); rec2.State != Unsupported || rec2.Refusal != nil {
			t.Fatalf("token-bound not_found rec = %+v, want Unsupported with nil Refusal", rec2)
		}
		row2.UpdatedAt = at.Add(2 * time.Minute)
		h.list("mac", sid2, row2)
		c.Listed("mac")
		synctest.Wait()
		if len(gotCalls) != 2 {
			t.Fatalf("token-bound not_found retried on replacement profile: calls=%d, want 2", len(gotCalls))
		}

		// Explicit user unarchive clears the stale RetirementToken and succeeds without forwarding it.
		h.answer = func(call nodeCall) (any, error) {
			gotCalls = append(gotCalls, call)
			return map[string]any{"native": Done}, nil
		}
		c.Wanted(row, false)
		synctest.Wait()
		if len(gotCalls) != 3 || gotCalls[2].Method != SessionUnarchive {
			t.Fatalf("expected unarchive call, got %+v", gotCalls)
		}
		if _, hasTok := gotCalls[2].Params["retirement_token"]; hasTok {
			t.Fatalf("explicit unarchive unexpectedly forwarded retirement_token: %+v", gotCalls[2].Params)
		}
		if after, _ := record(c, key); after.State != Done || after.Archived || after.RetirementToken != "" || after.TokenRequired {
			t.Fatalf("after user unarchive: %+v", after)
		}

		// R15 P1-15-05/06: WantedGuarded with empty token settles permanently to Unsupported with 0 node calls,
		// and unknown method session.archive_guarded on an older node NEVER falls back to plain session.archive.
		sid3 := "desktop-agy-14141414-4444-4444-8444-444444444444"
		row3 := proto.Session{MachineID: "mac", SessionID: sid3, SourceKind: proto.SourceRuntime, UpdatedAt: at}
		key3 := archiveread.RuntimeListID("mac", sid3)
		h.list("mac", sid3, row3)
		c.WantedGuarded(row3, "")
		synctest.Wait()
		if len(gotCalls) != 3 {
			t.Fatalf("WantedGuarded with empty token called node: %+v", gotCalls[3:])
		}
		if rec3, _ := record(c, key3); rec3.State != Unsupported || rec3.Refusal != nil || !rec3.TokenRequired {
			t.Fatalf("empty-token WantedGuarded rec = %+v, want Unsupported with TokenRequired", rec3)
		}

		sid4 := "desktop-agy-14141414-5555-4555-8555-555555555555"
		row4 := proto.Session{MachineID: "mac", SessionID: sid4, SourceKind: proto.SourceRuntime, UpdatedAt: at}
		key4 := archiveread.RuntimeListID("mac", sid4)
		h.list("mac", sid4, row4)
		h.answer = func(call nodeCall) (any, error) {
			gotCalls = append(gotCalls, call)
			return nil, &rpc.Error{Message: "unknown method session.archive_guarded"}
		}
		c.WantedGuarded(row4, "ret-tok-old-node")
		synctest.Wait()
		if len(gotCalls) != 4 || gotCalls[3].Method != SessionArchiveGuarded {
			t.Fatalf("old-node guarded archive fell back or retried: %+v", gotCalls[3:])
		}
		if rec4, _ := record(c, key4); rec4.State != Unsupported || rec4.Refusal != nil {
			t.Fatalf("old-node guarded archive rec = %+v, want Unsupported without Refusal", rec4)
		}

		// R15 P1-15-06: reconcileFromPersona CAS rejects stale wish & never replaces a TokenRequired archive with tokenless Wanted.
		c.reconcileFromPersona(key, row, true, 0) // stale wish -> no-op
		c.reconcileFromPersona(key3, row3, true, 999)
		if after3, _ := record(c, key3); !after3.TokenRequired || after3.State != Unsupported {
			t.Fatalf("reconcileFromPersona downgraded TokenRequired record: %+v", after3)
		}

		// R16 P1-16-07: Guarded wish persists token_required=true BEFORE NodeCall dispatch!
		sid5 := "desktop-agy-16161616-6666-4666-8666-666666666666"
		row5 := proto.Session{MachineID: "mac", SessionID: sid5, SourceKind: proto.SourceRuntime, UpdatedAt: at}
		key5 := archiveread.RuntimeListID("mac", sid5)
		h.list("mac", sid5, row5)
		persistedBeforeCall := false
		h.answer = func(call nodeCall) (any, error) {
			gotCalls = append(gotCalls, call)
			persistedBeforeCall = stored(t, h)[key5].TokenRequired
			return map[string]any{"native": Done, "via": "runtime"}, nil
		}
		c.WantedGuarded(row5, "ret-tok-r16")
		synctest.Wait()
		if !persistedBeforeCall {
			t.Fatal("P1-16-07: token_required=true was NOT persisted to store before NodeCall dispatch")
		}
	})
}

func TestPersistedTokenlessDesktopWishReconciledWithoutNodeCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		sid := "desktop-agy-16161616-7777-4777-8777-777777777777"
		key := archiveread.RuntimeListID("mac", sid)
		// Simulate a legacy/interrupted persisted pending wish lacking token_required and retirement_token.
		if err := h.store.PutSetting(t.Context(), agentNativeArchivesKey, map[string]agentNativeArchive{
			key: {MachineID: "mac", SessionID: sid, Archived: true, State: Pending},
		}); err != nil {
			t.Fatal(err)
		}
		h.persona = personaRecords{
			key: {session: proto.Session{MachineID: "mac", SessionID: sid, Agent: "antigravity-desktop"}, archived: true, personaOnly: true},
		}
		if err := c.load(t.Context()); err != nil {
			t.Fatal(err)
		}
		c.Listed("mac")
		synctest.Wait()
		calls, _, _ := h.got()
		if len(calls) != 0 {
			t.Fatalf("P1-16-07: persisted tokenless Desktop wish dispatched node calls: %+v", calls)
		}
		rec, ok := record(c, key)
		if !ok || !rec.TokenRequired || rec.State != Unsupported || rec.Refusal != nil {
			t.Fatalf("P1-16-07: reconciled record = %+v (ok=%v), want TokenRequired=true State=Unsupported Refusal=nil", rec, ok)
		}
		if saved := stored(t, h)[key]; !saved.TokenRequired || saved.State != Unsupported {
			t.Fatalf("P1-16-07: persisted record = %+v, want TokenRequired=true State=Unsupported", saved)
		}
	})
}

type failingSaveStore struct {
	platform.Store
	failPut bool
}

func (s *failingSaveStore) PutSetting(ctx context.Context, key string, v any) error {
	if s.failPut {
		return errors.New("disk unavailable")
	}
	return s.Store.PutSetting(ctx, key, v)
}

type hookPersonaHost struct {
	*fakeHost
	overrideStore platform.Store
	onPersona     func() PersonaArchives
}

func (h *hookPersonaHost) Store() platform.Store {
	if h.overrideStore != nil {
		return h.overrideStore
	}
	return h.fakeHost.Store()
}

func (h *hookPersonaHost) PersonaArchives() PersonaArchives {
	if h.onPersona != nil {
		return h.onPersona()
	}
	return h.fakeHost.PersonaArchives()
}

func TestNativeArchiveR17Hardening(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 1. Cold/nil PersonaArchives fails closed on Desktop sessions with zero NodeCalls.
		cNil, hNil := newTest()
		nilHost := &hookPersonaHost{fakeHost: hNil, onPersona: func() PersonaArchives { return nil }}
		cNil = New(nilHost, cNil.book)
		sidNil := "desktop-agy-17171717-1111-4111-8111-111111111111"
		keyNil := archiveread.RuntimeListID("mac", sidNil)
		if err := hNil.store.PutSetting(t.Context(), agentNativeArchivesKey, map[string]agentNativeArchive{
			keyNil: {MachineID: "mac", SessionID: sidNil, Archived: true, State: Pending},
		}); err != nil {
			t.Fatal(err)
		}
		cNil.Wanted(proto.Session{MachineID: "mac", SessionID: sidNil}, true)
		synctest.Wait()
		if calls, _, _ := hNil.got(); len(calls) != 0 {
			t.Fatalf("nil PersonaArchives dispatched node calls: %+v", calls)
		}

		// 2. In-backoff tokenless Desktop record bypasses backoff on upgrade and settles Unsupported with 0 calls.
		cBackoff, hBackoff := newTest()
		sidB := "desktop-agy-17171717-2222-4222-8222-222222222222"
		keyB := archiveread.RuntimeListID("mac", sidB)
		if err := hBackoff.store.PutSetting(t.Context(), agentNativeArchivesKey, map[string]agentNativeArchive{
			keyB: {MachineID: "mac", SessionID: sidB, Archived: true, State: Pending, At: time.Now().UTC(), Tries: 3},
		}); err != nil {
			t.Fatal(err)
		}
		hBackoff.persona = personaRecords{
			keyB: {session: proto.Session{MachineID: "mac", SessionID: sidB, Agent: "antigravity-desktop"}, archived: true, personaOnly: true},
		}
		if err := cBackoff.load(t.Context()); err != nil {
			t.Fatal(err)
		}
		cBackoff.Listed("mac")
		synctest.Wait()
		if calls, _, _ := hBackoff.got(); len(calls) != 0 {
			t.Fatalf("in-backoff upgraded Desktop record called node: %+v", calls)
		}
		if rec, ok := record(cBackoff, keyB); !ok || !rec.TokenRequired || rec.State != Unsupported {
			t.Fatalf("in-backoff Desktop record = %+v (ok=%v), want TokenRequired=true State=Unsupported", rec, ok)
		}

		// 3. CAS loss during guard upgrade restarts reconciliation with the newer guarded wish (never dispatching stale SessionArchive).
		cCAS, hCAS := newTest()
		sidCAS := "desktop-agy-17171717-3333-4333-8333-333333333333"
		keyCAS := archiveread.RuntimeListID("mac", sidCAS)
		if err := hCAS.store.PutSetting(t.Context(), agentNativeArchivesKey, map[string]agentNativeArchive{
			keyCAS: {MachineID: "mac", SessionID: sidCAS, Archived: true, State: Pending},
		}); err != nil {
			t.Fatal(err)
		}
		if err := cCAS.load(t.Context()); err != nil {
			t.Fatal(err)
		}
		hCAS.persona = personaRecords{
			keyCAS: {session: proto.Session{MachineID: "mac", SessionID: sidCAS, Agent: "antigravity-desktop"}, archived: true, personaOnly: true},
		}
		injected := false
		casHost := &hookPersonaHost{fakeHost: hCAS}
		cCAS = New(casHost, cCAS.book)
		casHost.onPersona = func() PersonaArchives {
			if !injected {
				injected = true
				// Simulate a concurrent guarded retirement wish arriving during PersonaArchives lookup!
				cCAS.book.mu.Lock()
				cCAS.book.wishes++
				cCAS.book.records[keyCAS] = agentNativeArchive{
					MachineID: "mac", SessionID: sidCAS, Archived: true, State: Pending,
					RetirementToken: "fresh-tok-r17", TokenRequired: true, guardDirty: true, wish: cCAS.book.wishes,
				}
				cCAS.book.mu.Unlock()
			}
			return hCAS.persona
		}
		cCAS.nativeArchiveOnce(t.Context(), keyCAS)
		calls, _, _ := hCAS.got()
		if len(calls) != 1 || calls[0].Method != SessionArchiveGuarded || calls[0].Params["retirement_token"] != "fresh-tok-r17" {
			t.Fatalf("CAS-loss reconciliation dispatched %+v, want single SessionArchiveGuarded with fresh-tok-r17", calls)
		}

		// 4. Failed guard persistence fails closed with zero NodeCalls and keeps guardDirty for next retry.
		cSave, hSave := newTest()
		failStore := &failingSaveStore{Store: hSave.store, failPut: true}
		cSave = New(&hookPersonaHost{fakeHost: hSave, overrideStore: failStore}, cSave.book)
		sidS := "desktop-agy-17171717-4444-4444-8444-444444444444"
		cSave.WantedGuarded(proto.Session{MachineID: "mac", SessionID: sidS}, "tok-save-fail")
		synctest.Wait()
		if calls, _, _ := hSave.got(); len(calls) != 0 {
			t.Fatalf("failed guard save still dispatched NodeCall: %+v", calls)
		}
		failStore.failPut = false
		cSave.Listed("mac")
		synctest.Wait()
		if calls, _, _ := hSave.got(); len(calls) != 1 || calls[0].Method != SessionArchiveGuarded {
			t.Fatalf("retry after save recovery got %+v, want 1 SessionArchiveGuarded", calls)
		}
	})
}

type blockingPutStore struct {
	platform.Store
	mu         sync.Mutex
	blockFirst bool
	firstInPut chan struct{}
	releasePut chan struct{}
	putCount   int
}

func (s *blockingPutStore) PutSetting(ctx context.Context, key string, v any) error {
	s.mu.Lock()
	s.putCount++
	block := s.blockFirst && s.putCount == 1
	s.mu.Unlock()
	if block {
		close(s.firstInPut)
		<-s.releasePut
	}
	return s.Store.PutSetting(ctx, key, v)
}

func TestNativeArchiveR18ColdListedSerializedSaveAndNoRefusalSpin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 1. Cold Listed() automatically loads persisted pending Desktop records without a prior load()/Wanted().
		cCold, hCold := newTest()
		sidTokenless := "desktop-agy-18181818-1111-4111-8111-111111111111"
		sidGuarded := "desktop-agy-18181818-2222-4222-8222-222222222222"
		kTokenless := archiveread.RuntimeListID("mac", sidTokenless)
		kGuarded := archiveread.RuntimeListID("mac", sidGuarded)
		if err := hCold.store.PutSetting(t.Context(), agentNativeArchivesKey, map[string]agentNativeArchive{
			kTokenless: {MachineID: "mac", SessionID: sidTokenless, Archived: true, State: Pending, At: time.Now().UTC(), Tries: 2},
			kGuarded:   {MachineID: "mac", SessionID: sidGuarded, Archived: true, State: Pending, RetirementToken: "tok-cold-r18", TokenRequired: true},
		}); err != nil {
			t.Fatal(err)
		}
		hCold.persona = personaRecords{
			kTokenless: {session: proto.Session{MachineID: "mac", SessionID: sidTokenless, Agent: "antigravity-desktop"}, archived: true, personaOnly: true},
			kGuarded:   {session: proto.Session{MachineID: "mac", SessionID: sidGuarded, Agent: "antigravity-desktop"}, archived: true, personaOnly: true},
		}
		// Never call cCold.load() or Wanted() — first Listed("mac") after cold restart must load and reconcile both!
		cCold.Listed("mac")
		synctest.Wait()
		calls, _, _ := hCold.got()
		if len(calls) != 1 || calls[0].Method != SessionArchiveGuarded || calls[0].Params["session_id"] != sidGuarded || calls[0].Params["retirement_token"] != "tok-cold-r18" {
			t.Fatalf("cold Listed() calls = %+v, want single SessionArchiveGuarded for %s", calls, sidGuarded)
		}
		if rec, ok := record(cCold, kTokenless); !ok || !rec.TokenRequired || rec.State != Unsupported {
			t.Fatalf("cold Listed() tokenless record = %+v (ok=%v), want TokenRequired=true Unsupported", rec, ok)
		}
		if rec, ok := record(cCold, kGuarded); !ok || rec.State != Done {
			t.Fatalf("cold Listed() guarded record = %+v (ok=%v), want State=Done", rec, ok)
		}

		// 3. Deferred guard check on a record with an already-cleared Refusal exits cleanly without spinning.
		cSpin, hSpin := newTest()
		sidSpin := "desktop-agy-18181818-4444-4444-8444-444444444444"
		kSpin := archiveread.RuntimeListID("mac", sidSpin)
		hSpin.list("mac", sidSpin, proto.Session{
			MachineID: "mac", SessionID: sidSpin, SourceKind: "runtime",
			UpdatedAt: time.Now().UTC().Add(time.Minute),
		})
		loaded(cSpin, map[string]agentNativeArchive{
			kSpin: {
				MachineID: "mac", SessionID: sidSpin, Archived: true, State: Unsupported, wish: 1,
				Refusal: &nativeArchiveRefusal{Listed: true, SourceKind: "runtime", UpdatedAt: time.Now().UTC()},
			},
		})
		personaCalls := 0
		spinHost := &hookPersonaHost{fakeHost: hSpin, onPersona: func() PersonaArchives {
			personaCalls++
			return nil
		}}
		cSpin = New(spinHost, cSpin.book)
		cSpin.nativeArchiveKick(kSpin)
		synctest.Wait()
		if personaCalls != 1 {
			t.Fatalf("deferred refusal spun: personaCalls = %d, want 1", personaCalls)
		}
		cSpin.book.mu.Lock()
		running := len(cSpin.book.running)
		cSpin.book.mu.Unlock()
		if running != 0 {
			t.Fatalf("worker still running after deferred refusal: %d", running)
		}
	})

	// 2. saveNativeArchives serializes snapshot + PutSetting via saveMu so an older write cannot overwrite a newer guarded save.
	// Run outside synctest because sync.Mutex.Lock is not a durably-blocking synctest operation.
	t.Run("serialized_save", func(t *testing.T) {
		cSer, hSer := newTest()
		bStore := &blockingPutStore{
			Store:      hSer.store,
			blockFirst: true,
			firstInPut: make(chan struct{}),
			releasePut: make(chan struct{}),
		}
		cSer = New(&hookPersonaHost{fakeHost: hSer, overrideStore: bStore}, cSer.book)
		kA := archiveread.RuntimeListID("mac", "s-ser-a")
		kB := archiveread.RuntimeListID("mac", "desktop-agy-18181818-3333-4333-8333-333333333333")
		loaded(cSer, map[string]agentNativeArchive{
			kA: {MachineID: "mac", SessionID: "s-ser-a", Archived: true, State: Done, wish: 1},
		})
		saveADone := make(chan error, 1)
		go func() { saveADone <- cSer.saveNativeArchives(t.Context()) }()
		<-bStore.firstInPut
		// While A's PutSetting is blocked, update memory with guarded record B and start save B.
		cSer.book.mu.Lock()
		recs := maps.Clone(cSer.book.records)
		recs[kB] = agentNativeArchive{MachineID: "mac", SessionID: "desktop-agy-18181818-3333-4333-8333-333333333333", Archived: true, State: Pending, RetirementToken: "tok-b", TokenRequired: true, wish: 2}
		cSer.book.records = recs
		cSer.book.mu.Unlock()
		saveBStarted := make(chan struct{})
		saveBDone := make(chan error, 1)
		go func() {
			close(saveBStarted)
			saveBDone <- cSer.saveNativeArchives(t.Context())
		}()
		<-saveBStarted
		select {
		case err := <-saveBDone:
			t.Fatalf("save B completed while save A held saveMu (err=%v)", err)
		default:
		}
		bStore.mu.Lock()
		putsBeforeRelease := bStore.putCount
		bStore.mu.Unlock()
		if putsBeforeRelease != 1 {
			t.Fatalf("concurrent PutSetting entered before saveMu released: putCount=%d", putsBeforeRelease)
		}
		close(bStore.releasePut)
		if err := <-saveADone; err != nil {
			t.Fatalf("save A: %v", err)
		}
		if err := <-saveBDone; err != nil {
			t.Fatalf("save B: %v", err)
		}
		gotStored := stored(t, hSer)
		if gotStored[kB].RetirementToken != "tok-b" || !gotStored[kB].TokenRequired || gotStored[kA].State != Done {
			t.Fatalf("serialized store missing guarded record B or A: %+v", gotStored)
		}
	})
}

type failFirstReadStore struct {
	platform.Store
	mu          sync.Mutex
	failedOnce  bool
	onFirstRead func()
}

func (s *failFirstReadStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	first := !s.failedOnce
	s.failedOnce = true
	cb := s.onFirstRead
	s.mu.Unlock()
	if first {
		if cb != nil {
			cb()
		}
		return false, errors.New("transient read failed")
	}
	return s.Store.Setting(ctx, key, out)
}

type lockProbeHost struct {
	*fakeHost
	book     *Book
	lockHeld atomic.Bool
}

func (h *lockProbeHost) PhysicalSession(machine, session string) (proto.Session, bool) {
	if h.book.mu.TryLock() {
		h.book.mu.Unlock()
	} else {
		h.lockHeld.Store(true)
	}
	return h.fakeHost.PhysicalSession(machine, session)
}

// A concurrent Listed guard upgrade that lands while a worker is saving a non-guarded attempt must be
// reconciled and durably persisted by the running worker instead of being dropped when nativeArchiveRun exits.
func TestNativeArchiveRunReconcilesGuardUpgradeDuringSave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		bStore := &blockingPutStore{
			Store:      h.store,
			blockFirst: true,
			firstInPut: make(chan struct{}),
			releasePut: make(chan struct{}),
		}
		c = New(&hookPersonaHost{fakeHost: h, overrideStore: bStore}, c.book)

		sid := "s-desktop-guard-race"
		key := archiveread.RuntimeListID("mac", sid)
		loaded(c, map[string]agentNativeArchive{
			key: {MachineID: "mac", SessionID: sid, Archived: true, State: Pending, wish: 1},
		})
		h.answer = func(nodeCall) (any, error) {
			return nil, errors.New("machine offline")
		}

		c.nativeArchiveKick(key)
		<-bStore.firstInPut

		// While the first save writes the unguarded Pending snapshot, Listed upgrades the record in place.
		h.mu.Lock()
		h.persona = personaRecords{
			key: {session: proto.Session{MachineID: "mac", SessionID: sid, Agent: "antigravity-desktop"}, archived: true, personaOnly: true},
		}
		h.mu.Unlock()
		c.Listed("mac")

		close(bStore.releasePut)
		synctest.Wait()

		calls, _, _ := h.got()
		if len(calls) != 1 {
			t.Fatalf("calls = %+v, want only the initial attempt before guard upgrade", calls)
		}
		rec, ok := record(c, key)
		if !ok || !rec.TokenRequired || rec.State != Unsupported || rec.guardDirty {
			t.Fatalf("in-memory record after guard upgrade = %+v (ok=%v), want TokenRequired=true State=Unsupported guardDirty=false", rec, ok)
		}
		saved := stored(t, h)[key]
		if !saved.TokenRequired || saved.State != Unsupported {
			t.Fatalf("persisted record after guard upgrade = %+v, want TokenRequired=true State=Unsupported", saved)
		}
	})
}

// A newer wish queued into b.intents while load() fails transiently must be picked up by the active worker
// rather than dropped when nativeArchiveRun checks only b.records on exit.
func TestNativeArchiveRunReplaysIntentQueuedDuringFailedLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		row := proto.Session{MachineID: "mac", SessionID: "s1"}
		key := archiveread.RuntimeListID("mac", "s1")
		var fStore *failFirstReadStore
		fStore = &failFirstReadStore{
			Store: h.store,
			onFirstRead: func() {
				c.Wanted(row, false)
			},
		}
		c = New(&hookPersonaHost{fakeHost: h, overrideStore: fStore}, c.book)

		c.Wanted(row, true)
		synctest.Wait()

		calls, _, _ := h.got()
		if want := []nodeCall{archiveCall("mac", SessionUnarchive, "s1")}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %+v, want %+v", calls, want)
		}
		rec, ok := record(c, key)
		if !ok || rec.Archived || rec.State != Done {
			t.Fatalf("record = %+v (ok=%v), want Archived=false State=Done", rec, ok)
		}
	})
}

// nativeArchiveRun must release Book.mu before calling host.PhysicalSession to check whether a new refusal
// has already been cleared by a concurrent session list update.
func TestNativeArchiveRunChecksRefusalClearedWithoutHoldingBookLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		probe := &lockProbeHost{fakeHost: h, book: c.book}
		c = New(probe, c.book)

		at := time.Now().UTC()
		row := proto.Session{MachineID: "mac", SessionID: "s1", SourceKind: "runtime", UpdatedAt: at}
		key := archiveread.RuntimeListID("mac", "s1")
		var attempt atomic.Int32
		h.answer = func(nodeCall) (any, error) {
			if attempt.Add(1) == 1 {
				// Simulate a session list update arriving while the refusal is recorded.
				updated := row
				updated.UpdatedAt = at.Add(time.Minute)
				h.list("mac", "s1", updated)
				return nil, &rpc.Error{Code: codeSessionNotFound, Message: "no such session"}
			}
			return map[string]any{"native": Done, "via": "runtime"}, nil
		}

		c.Wanted(row, true)
		synctest.Wait()

		if probe.lockHeld.Load() {
			t.Fatal("host.PhysicalSession was called while Book.mu was held")
		}
		calls, _, _ := h.got()
		if len(calls) != 2 {
			t.Fatalf("calls = %+v, want 2 (initial refusal + cleared retry)", calls)
		}
		rec, ok := record(c, key)
		if !ok || rec.State != Done || !rec.Archived {
			t.Fatalf("record = %+v (ok=%v), want Archived=true State=Done", rec, ok)
		}
	})
}

type refusalCheckHookHost struct {
	*fakeHost
	onPhysical func(machine, session string) (proto.Session, bool)
}

func (h *refusalCheckHookHost) PhysicalSession(machine, session string) (proto.Session, bool) {
	if h.onPhysical != nil {
		return h.onPhysical(machine, session)
	}
	return h.fakeHost.PhysicalSession(machine, session)
}

// A Listed wakeup carrying refusal-clearing evidence that arrives while nativeArchiveRun is running its
// unlocked nativeArchiveRefusalCleared check against the older row must not be dropped when the worker exits.
func TestNativeArchiveRunPreservesRefusalClearWakeupDuringUnlockedCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newTest()
		at := time.Now().UTC()
		row := proto.Session{MachineID: "mac", SessionID: "s1", SourceKind: "runtime", UpdatedAt: at}
		key := archiveread.RuntimeListID("mac", "s1")
		h.list("mac", "s1", row)

		var injected atomic.Bool
		hookHost := &refusalCheckHookHost{fakeHost: h}
		c = New(hookHost, c.book)
		hookHost.onPhysical = func(machine, session string) (proto.Session, bool) {
			oldRow, ok := h.PhysicalSession(machine, session)
			rec, hasRec := record(c, key)
			if hasRec && rec.Refusal != nil && injected.CompareAndSwap(false, true) {
				// Simulate a new session list arriving and calling Listed("mac") while the worker
				// has already read the stale row during its unlocked refusal check.
				updated := row
				updated.UpdatedAt = at.Add(time.Minute)
				h.list("mac", "s1", updated)
				c.Listed("mac")
				return oldRow, ok
			}
			return oldRow, ok
		}

		var attempt atomic.Int32
		h.answer = func(nodeCall) (any, error) {
			if attempt.Add(1) == 1 {
				return nil, &rpc.Error{Code: codeSessionNotFound, Message: "no such session"}
			}
			return map[string]any{"native": Done, "via": "runtime"}, nil
		}

		c.Wanted(row, true)
		synctest.Wait()

		if !injected.Load() {
			t.Fatal("refusal-clear wakeup hook never fired during unlocked check")
		}
		calls, _, _ := h.got()
		if len(calls) != 2 {
			t.Fatalf("calls = %+v, want 2 (initial refusal + retry from coalesced Listed wakeup)", calls)
		}
		rec, ok := record(c, key)
		if !ok || rec.State != Done || !rec.Archived {
			t.Fatalf("record = %+v (ok=%v), want Archived=true State=Done", rec, ok)
		}
	})
}
