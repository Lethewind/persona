package agentprefs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type toggleErrStore struct {
	*platformtest.MemStore
	mu      sync.Mutex
	readErr error
	puts    int
}

func (s *toggleErrStore) setReadErr(err error) {
	s.mu.Lock()
	s.readErr = err
	s.mu.Unlock()
}

func (s *toggleErrStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	s.mu.Lock()
	err := s.readErr
	s.mu.Unlock()
	if err != nil {
		return false, err
	}
	return s.MemStore.Setting(ctx, key, dst)
}

func (s *toggleErrStore) PutSetting(ctx context.Context, key string, value any) error {
	s.mu.Lock()
	s.puts++
	s.mu.Unlock()
	return s.MemStore.PutSetting(ctx, key, value)
}

func postPromoteAs(t *testing.T, h *fakeHost, mid, sid, body, role, ext string) (int, map[string]any, string) {
	t.Helper()
	fn := h.Route("POST /api/v1/sessions/{mid}/{sid}/unread-promote")
	if fn == nil {
		t.Fatal("missing unread-promote route")
	}
	req := httptest.NewRequest("POST", "/api/v1/sessions/m/s/unread-promote", strings.NewReader(body))
	req.SetPathValue("mid", mid)
	req.SetPathValue("sid", sid)
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	if ext != "" {
		req.Header.Set(assistantwire.ExtensionHeader, ext)
	}
	w := httptest.NewRecorder()
	fn(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Body.String()
}

func postPromote(t *testing.T, h *fakeHost, mid, sid, body, role string) (int, map[string]any, string) {
	return postPromoteAs(t, h, mid, sid, body, role, "")
}

func TestUnreadPromoteLifecycleValidationAndCanonicalization(t *testing.T) {
	ctx := context.Background()
	st := &platformtest.MemStore{}
	h := &fakeHost{FakeBase: platformtest.NewBase(t), owner: &fakeOwner{}}
	h.SetStore(st)
	h.SetSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "s1", Cwd: "/repo"},
		proto.Session{MachineID: "mac", SessionID: "archived-s", Cwd: "/repo", Archived: true},
	)
	c := New(h, WithCanonicalMachine(func(m string) string {
		if m == "alias-mac" {
			return "mac"
		}
		return m
	}))
	c.Routes()

	// Non-full access is refused.
	if code, _, _ := postPromote(t, h, "mac", "s1", `{"promoted":true}`, "answer"); code != http.StatusForbidden {
		t.Fatalf("answer-only promote = %d, want 403", code)
	}
	// Malformed JSON, top-level null, promoted:null, unknown fields, and trailing JSON return 400.
	for _, bad := range []string{`{`, `null`, `[]`, `true`, `{"promoted":null}`, `{"unknown":true}`, `{"promoted":"yes"}`, `{"promoted":true}{}`} {
		if code, _, _ := postPromote(t, h, "mac", "s1", bad, "full"); code != http.StatusBadRequest {
			t.Fatalf("bad body %s = %d, want 400", bad, code)
		}
	}
	// Invalid machine/session identifiers (control chars, NUL, ASCII/Unicode whitespace, overlong) return 400.
	for _, tc := range []struct{ mid, sid string }{
		{"mac\x00x", "s1"},
		{"mac", "s1\x00x"},
		{"mac ", "s1"},
		{"mac", "s1\u00a0"},
		{"mac", "s\u00851"},
		{"mac", "s\n1"},
		{strings.Repeat("m", 129), "s1"},
		{"mac", strings.Repeat("s", 257)},
	} {
		if code, _, _ := postPromote(t, h, tc.mid, tc.sid, `{"promoted":true}`, "full"); code != http.StatusBadRequest {
			t.Fatalf("bad ids (%q, %q) = %d, want 400", tc.mid, tc.sid, code)
		}
	}
	// Promoting missing or archived sessions returns 404 even for full access, while promoted=false
	// still allows clearing stale preference entries.
	for _, sid := range []string{"missing-s", "archived-s"} {
		if code, _, _ := postPromote(t, h, "mac", sid, `{"promoted":true}`, "full"); code != http.StatusNotFound {
			t.Fatalf("promote unavailable %s = %d, want 404", sid, code)
		}
		if code, _, _ := postPromote(t, h, "mac", sid, `{"promoted":false}`, "full"); code != http.StatusOK {
			t.Fatalf("clear stale %s = %d, want 200", sid, code)
		}
	}

	// Empty body and {} default to promoted=true for full access, canonicalizing alias-mac -> mac.
	code, out, body := postPromote(t, h, "alias-mac", "s1", "", "full")
	if code != http.StatusOK || out["promoted"] != true || out["machine_id"] != "mac" || out["promoted_at"] == "" || h.refreshes != 1 {
		t.Fatalf("promote empty body = %d %s (refreshes=%d)", code, body, h.refreshes)
	}
	now := time.Now().UTC()
	if !c.IsUnreadPromoted("mac", "s1", time.Time{}, now) || !c.IsUnreadPromoted("alias-mac", "s1", time.Time{}, now) {
		t.Fatal("expected active promotion under both canonical and alias machine IDs")
	}
	if !c.IsUnreadPromoted("mac", "s1", now.Add(-time.Hour), now) {
		t.Fatal("expected active promotion when seenAt predates promotion and update")
	}
	if c.IsUnreadPromoted("mac", "s1", now.Add(time.Minute), now) {
		t.Fatal("expected promotion to expire once seenAt >= promotedAt/updatedAt")
	}

	// Reload on a fresh Component simulates manager restart.
	c2, _ := newPrefs(t, st)
	c2.LoadBackgroundUnread(ctx)
	if !c2.IsUnreadPromoted("mac", "s1", time.Time{}, now) {
		t.Fatal("promotion did not survive manager reload")
	}

	// Reversible: promoted=false clears it and triggers republish.
	code, out, body = postPromote(t, h, "alias-mac", "s1", `{"promoted":false}`, "full")
	if code != http.StatusOK || out["promoted"] != false || h.refreshes != 2 {
		t.Fatalf("unpromote = %d %s (refreshes=%d)", code, body, h.refreshes)
	}
	if c.IsUnreadPromoted("mac", "s1", time.Time{}, now) {
		t.Fatal("unpromoted session still reported promoted")
	}
}

func newPrefsWithStore(t *testing.T, st platform.Store) (*Component, *fakeHost) {
	t.Helper()
	h := &fakeHost{FakeBase: platformtest.NewBase(t), owner: &fakeOwner{}}
	h.SetStore(st)
	c := New(h)
	c.Routes()
	return c, h
}

func TestAutoPromoteCrossTurnRaceColdCacheAndFailOpen(t *testing.T) {
	ctx := context.Background()
	mem := &platformtest.MemStore{}
	st := &toggleErrStore{MemStore: mem}
	c, h := newPrefsWithStore(t, st)
	c.LoadPromoted(ctx)

	now := time.Now().UTC()
	turn1Updated := now.Add(-2 * time.Minute)
	turn2Updated := now.Add(-10 * time.Second)
	h.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "folded-1", UpdatedAt: turn2Updated})

	c.NoteFolded("mac", []string{"folded-1"})
	// Non-folded session does not write to store.
	if c.PromoteIfFolded(ctx, "mac", "visible-1") {
		t.Fatal("non-folded session should not auto-promote")
	}
	if raw(mem, agentsUnreadPromotedKey) != "" {
		t.Fatal("non-folded session wrote to store")
	}

	// Folded session auto-promotes on owner reply and persists (rev=0 stays 0 so explicit rev=1 never collides).
	if !c.PromoteIfFolded(ctx, "mac", "folded-1") {
		t.Fatal("folded session did not auto-promote")
	}
	if !c.IsUnreadPromoted("mac", "folded-1", time.Time{}, turn2Updated) || h.refreshes != 1 {
		t.Fatalf("auto-promote missing state or refresh=%d", h.refreshes)
	}
	if _, err := c.SetUnreadPromoted(ctx, "mac", "folded-1", true, 1); err != nil {
		t.Fatalf("SetUnreadPromoted rev=1 after rev=0: %v", err)
	}
	if h.refreshes != 2 {
		t.Fatalf("rev=0 collided with explicit rev=1 idempotency: refreshes=%d, want 2", h.refreshes)
	}

	// Cross-turn race: delayed Turn-1 seenAt predating Turn-2 PromotedAt MUST NOT erase promotion.
	turn1Seen := now.Add(-time.Minute)
	c.ClearUnreadPromoted(ctx, "mac", "folded-1", turn1Seen, time.Time{})
	if !c.IsUnreadPromoted("mac", "folded-1", time.Time{}, turn2Updated) {
		t.Fatal("delayed Turn-1 seenAt erased Turn-2 promotion")
	}
	// Delayed Turn-1 observedAt MUST NOT erase Turn-2 promotion even if processed at seenAt > PromotedAt.
	c.ClearUnreadPromoted(ctx, "mac", "folded-1", now.Add(time.Minute), turn1Updated)
	if !c.IsUnreadPromoted("mac", "folded-1", time.Time{}, turn2Updated) {
		t.Fatal("delayed Turn-1 observedAt erased Turn-2 promotion")
	}

	// While keep_seen_unread is enabled, viewing the promoted turn keeps it promoted (real nonzero seenAt > PromotedAt)
	// until a newer turn arrives after seenAt.
	if code, _, body := call(t, h, "PUT", `{"keep_seen_unread":true}`, "full"); code != http.StatusOK {
		t.Fatalf("enable keep_seen_unread = %d %s", code, body)
	}
	viewedAt := time.Now().UTC().Add(time.Second)
	c.ClearUnreadPromoted(ctx, "mac", "folded-1", viewedAt, turn2Updated)
	if !c.IsUnreadPromoted("mac", "folded-1", viewedAt, turn2Updated) {
		t.Fatal("keep_seen_unread lost effective promotion on viewed turn with nonzero seenAt")
	}
	if c.IsUnreadPromoted("mac", "folded-1", viewedAt, viewedAt.Add(time.Minute)) {
		t.Fatal("old promotion should expire once a newer turn arrives after viewedAt")
	}
	// Cold cache with keep_seen_unread=true in store must hydrate keep_seen_unread before clearing.
	coldKeep, _ := newPrefs(t, mem)
	coldKeep.ClearUnreadPromoted(ctx, "mac", "folded-1", viewedAt, turn2Updated)
	if !coldKeep.IsUnreadPromoted("mac", "folded-1", viewedAt, turn2Updated) {
		t.Fatal("cold ClearUnreadPromoted cleared promotion while keep_seen_unread=true in store")
	}
	if code, _, body := call(t, h, "PUT", `{"keep_seen_unread":false}`, "full"); code != http.StatusOK {
		t.Fatalf("disable keep_seen_unread = %d %s", code, body)
	}

	// Cold-cache ClearUnreadPromoted loads from store and clears when seenAt >= PromotedAt and turn matches.
	cold, _ := newPrefs(t, mem)
	cold.ClearUnreadPromoted(ctx, "mac", "folded-1", time.Now().UTC().Add(time.Second), turn2Updated)
	if cold.IsUnreadPromoted("mac", "folded-1", time.Time{}, turn2Updated) {
		t.Fatal("cold-cache ClearUnreadPromoted did not clear promotion")
	}
	reloaded, _ := newPrefs(t, mem)
	reloaded.LoadPromoted(ctx)
	if reloaded.IsUnreadPromoted("mac", "folded-1", time.Time{}, turn2Updated) {
		t.Fatal("cleared promotion reappeared after reload")
	}

	// Fail-open readiness: transient DB error leaves promotedSnap nil and IsUnreadPromoted returns true.
	st.setReadErr(errors.New("db unavailable"))
	failOpen, _ := newPrefsWithStore(t, st)
	failOpen.LoadPromoted(ctx)
	if !failOpen.IsUnreadPromoted("mac", "any-session", time.Time{}, time.Now()) {
		t.Fatal("unloaded store must fail open so promoted rows are never folded during DB outage")
	}
	st.setReadErr(nil)
	failOpen.LoadPromoted(ctx)
	if failOpen.IsUnreadPromoted("mac", "any-session", time.Time{}, time.Now()) {
		t.Fatal("after DB recovery, non-promoted session should no longer fail open")
	}
	// Timestamped receipt with missing inventory fails closed (stale=true) so delayed receipts never stamp seen_at.
	if _, stale := c.StaleSeenReceiptFor("mac", "folded-1", []time.Time{turn1Updated}, time.Time{}, false); !stale {
		t.Fatal("timestamped receipt with missing inventory must fail closed")
	}
	if _, stale := c.StaleSeenReceiptFor("mac", "folded-1", nil, time.Time{}, false); stale {
		t.Fatal("legacy receipt without observed_at should still be accepted")
	}
}

// Promotions loaded after a list was told republish it only when an unloaded snapshot answered one of its rows (fail
// open): a list no promotion could change is already what the load would tell, and telling it again copies it whole.
func TestPromotedLoadRepublishesOnlyAfterAFailOpenAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // Wait: the load runs on its own goroutine
		unread := func(id string, child bool) proto.Session {
			return proto.Session{SessionID: id, State: proto.StateUnread, IsSubagent: child}
		}
		for _, tc := range []struct {
			name string
			list []proto.Session
			want int
		}{
			{"no row a promotion changes", []proto.Session{unread("top", false), {SessionID: "idle", State: proto.StateIdle, IsSubagent: true}}, 0},
			{"an Agent-introduced unread row", []proto.Session{unread("top", false), unread("child", true)}, 1},
		} {
			c, h := newPrefs(t, &platformtest.MemStore{})
			c.ProjectQuietUnread("mac", tc.list, time.Now(), nil, nil)
			synctest.Wait()
			if !c.promotedReady() || h.refreshes != tc.want {
				t.Errorf("%s: loaded %v, republished %d times, want %d", tc.name, c.promotedReady(), h.refreshes, tc.want)
			}
		}
	})
}

func TestUnreadPromoteHardCapAndCoalescing(t *testing.T) {
	ctx := context.Background()
	mem := &platformtest.MemStore{}
	st := &toggleErrStore{MemStore: mem}
	fixedNow := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	h := &fakeHost{FakeBase: platformtest.NewBase(t), owner: &fakeOwner{}}
	h.SetStore(st)
	c := New(h, WithClock(func() time.Time { return fixedNow }))
	c.Routes()

	// Pre-populate 2050 entries with timestamps relative to fixedNow (deterministic regardless of wall clock).
	seed := map[string]unreadPromoteEntry{}
	base := fixedNow.Add(-2 * time.Hour)
	for i := range maxUnreadPromotedEntries + 2 {
		sid := fmt.Sprintf("s-%04d", i)
		seed[unreadPromoteKey("mac", sid)] = unreadPromoteEntry{
			MachineID:  "mac",
			SessionID:  sid,
			PromotedAt: base.Add(time.Duration(i) * time.Second),
			Revision:   1,
		}
	}
	rawSeed, _ := json.Marshal(seed)
	mem.SetRaw(agentsUnreadPromotedKey, rawSeed)
	// Cold loading enforces the hard cap immediately.
	c.LoadPromoted(ctx)
	if snap := c.promotedSnap.Load(); snap == nil || len(*snap) != maxUnreadPromotedEntries {
		t.Fatalf("cold loaded len = %v, want hard cap %d", snap, maxUnreadPromotedEntries)
	}

	if _, err := c.SetUnreadPromoted(ctx, "mac", "newest", true, 7); err != nil {
		t.Fatalf("SetUnreadPromoted newest: %v", err)
	}
	snap := *c.promotedSnap.Load()
	if len(snap) != maxUnreadPromotedEntries {
		t.Fatalf("promoted len = %d, want hard cap %d", len(snap), maxUnreadPromotedEntries)
	}
	if _, kept := snap[unreadPromoteKey("mac", "newest")]; !kept {
		t.Fatal("newly promoted key was evicted")
	}
	if _, evicted := snap[unreadPromoteKey("mac", "s-0000")]; evicted {
		t.Fatal("oldest key s-0000 was not evicted under hard cap")
	}

	// Redundant promotion at same revision coalesces without another PutSetting write.
	putsBefore := st.puts
	if _, err := c.SetUnreadPromoted(ctx, "mac", "newest", true, 7); err != nil {
		t.Fatalf("coalesced SetUnreadPromoted: %v", err)
	}
	if st.puts != putsBefore {
		t.Fatalf("redundant same-rev promotion triggered store write: puts %d -> %d", putsBefore, st.puts)
	}
}

func TestPinnedMatcher(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), owner: &fakeOwner{}}
	c := New(h, WithCanonicalMachine(func(m string) string {
		if m == "alias-mac" {
			return "mac"
		}
		return m
	}))
	if c.PinnedMatcher("mac") != nil {
		t.Fatal("expected nil matcher without pins")
	}
	c.SetPins(assistantwire.Pins{Sessions: []string{"alias-mac/s1", "other/s2"}})
	match := c.PinnedMatcher("mac")
	if match == nil || !match("s1") || match("s2") {
		t.Fatal("pinned matcher mismatch")
	}
}

func TestUnreadPromoteExtensionOwnershipAndLiveInventory(t *testing.T) {
	st := &platformtest.MemStore{}
	st.SetRaw("assistant", []byte(`{"main":"main-chat","background_supervisor":"bg-sup"}`))
	st.SetRaw("assistant.external_agent_origins", []byte(`{
		"3:macdirect-own":{"session_id":"direct-own","machine_id":"mac","role":"extension","ext":"chat-bridge","creator_ext":"chat-bridge","origin":"lark_agent","origin_ref":"chat-bridge"},
		"3:mactwo-ext":{"session_id":"two-ext","machine_id":"mac","role":"extension","ext":"ext-b","creator_ext":"ext-a","origin":"lark_agent","origin_ref":"ext-a"},
		"3:macscoped-resumed":{"session_id":"scoped-resumed","machine_id":"mac","role":"scoped","ext":"ext-a","creator_ext":"ext-a","origin":"lark_agent","origin_ref":"ext-a"},
		"3:macdirect-other":{"session_id":"direct-other","machine_id":"mac","role":"extension","ext":"other-ext","creator_ext":"other-ext","origin":"extension","origin_ref":"other-ext"},
		"3:macresumed-owner":{"session_id":"resumed-owner","machine_id":"mac","role":"extension","ext":"chat-bridge"},
		"3:macdeleted-own":{"session_id":"deleted-own","machine_id":"mac","role":"extension","ext":"chat-bridge","creator_ext":"chat-bridge","origin":"lark_agent","origin_ref":"chat-bridge"},
		"3:machidden-own":{"session_id":"hidden-own","machine_id":"mac","role":"extension","ext":"chat-bridge","creator_ext":"chat-bridge","origin":"lark_agent","origin_ref":"chat-bridge"},
		"3:macprivate-own":{"session_id":"private-own","machine_id":"mac","role":"extension","ext":"chat-bridge","creator_ext":"chat-bridge","origin":"lark_agent","origin_ref":"chat-bridge"},
		"3:macstale-own":{"session_id":"stale-own","machine_id":"mac","role":"extension","ext":"chat-bridge","creator_ext":"chat-bridge","origin":"lark_agent","origin_ref":"chat-bridge"}
	}`))
	st.SetRaw("assistant.origins", []byte(`{
		"asst-own":{"machine_id":"mac","origin":"lark_agent","ext":"chat-bridge"},
		"asst-user":{"machine_id":"mac","origin":"user","ext":"chat-bridge"},
		"main-chat":{"machine_id":"mac","origin":"lark_agent","ext":"chat-bridge"},
		"bg-sup":{"machine_id":"mac","origin":"lark_agent","ext":"chat-bridge"}
	}`))
	c, h := newPrefs(t, st)
	deletedRow := proto.Session{MachineID: "mac", SessionID: "deleted-own", Cwd: "/repo"}
	deletedRow.SetDeleted(true)
	hiddenRow := proto.Session{MachineID: "mac", SessionID: "hidden-own", Cwd: "/repo"}
	hiddenRow.SetHiddenByDirectory(true)
	h.SetSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "direct-own", Cwd: "/repo"},
		proto.Session{MachineID: "mac", SessionID: "two-ext", Cwd: "/repo"},
		proto.Session{MachineID: "mac", SessionID: "scoped-resumed", Cwd: "/repo"},
		proto.Session{MachineID: "mac", SessionID: "direct-other", Cwd: "/repo"},
		proto.Session{MachineID: "mac", SessionID: "resumed-owner", Cwd: "/repo"},
		proto.Session{MachineID: "mac", SessionID: "asst-own", Cwd: "/repo", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "asst-user", Cwd: "/repo", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "main-chat", Cwd: "/repo", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "bg-sup", Cwd: "/repo", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "private-own", Space: "health", Cwd: "/repo"},
		deletedRow,
		hiddenRow,
	)
	now := time.Now().UTC()

	// Extension must send explicit promoted:true (empty body / {} -> 400).
	for _, body := range []string{"", `{}`} {
		if code, _, rawBody := postPromoteAs(t, h, "mac", "direct-own", body, "extension", "chat-bridge"); code != http.StatusBadRequest {
			t.Fatalf("extension body %q = %d %s, want 400", body, code, rawBody)
		}
	}

	// Extension may promote its own live visible direct and non-main assistant sessions.
	for _, tc := range []struct{ sid, ext string }{
		{"direct-own", "chat-bridge"},
		{"asst-own", "chat-bridge"},
		{"two-ext", "ext-a"},        // Ext A created, Ext B later resumed -> Ext A still allowed
		{"scoped-resumed", "ext-a"}, // roleScoped resumed -> Ext A not locked out
	} {
		code, out, body := postPromoteAs(t, h, "mac", tc.sid, `{"promoted":true}`, "extension", tc.ext)
		if code != http.StatusOK || out["promoted"] != true {
			t.Fatalf("own session %s (%s) promote = %d %s, want 200", tc.sid, tc.ext, code, body)
		}
		if !c.IsUnreadPromoted("mac", tc.sid, time.Time{}, now) {
			t.Fatalf("own session %s not marked promoted", tc.sid)
		}
	}

	// Extension may NOT clear promotion (promoted=false), even on its own session.
	if code, _, body := postPromoteAs(t, h, "mac", "direct-own", `{"promoted":false}`, "extension", "chat-bridge"); code != http.StatusForbidden {
		t.Fatalf("extension unpromote = %d %s, want 403", code, body)
	}

	// Extension B resuming Ext A's session MUST get 403, along with deleted/hidden/private/stale/main/supervisor.
	for _, tc := range []struct{ mid, sid, role, ext string }{
		{"mac", "two-ext", "extension", "ext-b"},
		{"mac", "direct-other", "extension", "chat-bridge"},
		{"mac", "resumed-owner", "extension", "chat-bridge"},
		{"mac", "owner-coding", "extension", "chat-bridge"},
		{"mac", "asst-user", "extension", "chat-bridge"},
		{"mac", "main-chat", "extension", "chat-bridge"},
		{"mac", "bg-sup", "extension", "chat-bridge"},
		{"mac", "deleted-own", "extension", "chat-bridge"},
		{"mac", "hidden-own", "extension", "chat-bridge"},
		{"mac", "private-own", "extension", "chat-bridge"},
		{"mac", "stale-own", "extension", "chat-bridge"},
		{"other-box", "direct-own", "extension", "chat-bridge"},
		{"mac", "direct-own", "scoped", ""},
		{"mac", "direct-own", "extension", ""},
		{"mac", "direct-own", "full", "chat-bridge"},
	} {
		if code, _, body := postPromoteAs(t, h, tc.mid, tc.sid, `{"promoted":true}`, tc.role, tc.ext); code != http.StatusForbidden {
			t.Fatalf("case %+v = %d %s, want 403", tc, code, body)
		}
	}

	// Archived session in decorated live inventory MUST be rejected even if the node still lists it.
	hArch := &fakeHost{FakeBase: platformtest.NewBase(t), owner: &fakeOwner{}}
	hArch.SetStore(st)
	cArch := New(hArch, WithLiveSession(func(mid, sid string) (proto.Session, bool) {
		if mid == "mac" && sid == "direct-own" {
			return proto.Session{MachineID: "mac", SessionID: "direct-own", Archived: true, Cwd: "/repo"}, true
		}
		return proto.Session{}, false
	}))
	cArch.Routes()
	if code, _, body := postPromoteAs(t, hArch, "mac", "direct-own", `{"promoted":true}`, "extension", "chat-bridge"); code != http.StatusForbidden {
		t.Fatalf("extension promote archived = %d %s, want 403", code, body)
	}
	if code, _, body := postPromote(t, hArch, "mac", "direct-own", `{"promoted":true}`, "full"); code != http.StatusNotFound {
		t.Fatalf("full promote archived = %d %s, want 404", code, body)
	}
}
