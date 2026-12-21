package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/collabport"
)

// collabStateWriteCount wraps the in-memory settings store and counts PutSetting calls so the read-only decoder path
// can be proven not to write the collab.state key.
type collabStateWriteCount struct {
	*memStore
	mu        sync.Mutex
	puts      int
	statePuts int
}

func (s *collabStateWriteCount) PutSetting(ctx context.Context, key string, v any) error {
	s.mu.Lock()
	s.puts++
	if key == collabStateKey {
		s.statePuts++
	}
	s.mu.Unlock()
	return s.memStore.PutSetting(ctx, key, v)
}

func (s *collabStateWriteCount) counts() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.puts, s.statePuts
}

// TestCollabStateReadOnlyDecoderAtSettingsBoundary wires the neutral decoder to the exact settings key the online host
// reads (collab.state) and proves: (1) the stored bytes decode with the same permission/read projection, (2) decoding
// and projecting issue no PutSetting and leave the stored bytes identical, and (3) adding the decoder does not change
// the live contract: with no engine factory the two GET routes still answer 503. This test never starts an engine.
func TestCollabStateReadOnlyDecoderAtSettingsBoundary(t *testing.T) {
	h := newTestManager(t)
	store := &collabStateWriteCount{memStore: newMemStore()}
	h.store = store

	// A hand-authored snapshot in the exact persisted JSON shape: one private group the owner is in, one private
	// group an outsider is in, and one shared group. The org link to the private group must not authorize the org
	// participant.
	snapshot := map[string]any{
		"groups": map[string]any{
			"grp_ro_private": map[string]any{
				"id": "grp_ro_private", "name": "Read Only Private", "topic": "T",
				"visibility": "private", "created_at": "2026-11-30T12:00:00Z",
				"updated_at": "2026-11-30T12:05:00Z",
			},
			"grp_ro_shared": map[string]any{
				"id": "grp_ro_shared", "name": "Read Only Shared",
				"visibility": "shared", "created_at": "2026-11-30T12:00:00Z",
				"updated_at": "2026-11-30T12:01:00Z",
			},
			"grp_ro_secret": map[string]any{
				"id": "grp_ro_secret", "name": "Secret", "visibility": "private",
				"created_at": "2026-11-30T12:00:00Z", "updated_at": "2026-11-30T12:06:00Z",
			},
		},
		"members": map[string]any{
			"grp_ro_private": map[string]any{
				"owner": map[string]any{"group_id": "grp_ro_private", "participant_id": "owner",
					"display_name": "Owner", "kind": "human", "role": "owner",
					"joined_at": "2026-11-30T12:00:00Z"},
				"p_coder": map[string]any{"group_id": "grp_ro_private", "participant_id": "p_coder",
					"display_name": "Coder", "kind": "coding_agent", "role": "member",
					"joined_at": "2026-11-30T12:00:00Z"},
			},
			"grp_ro_shared": map[string]any{
				"owner": map[string]any{"group_id": "grp_ro_shared", "participant_id": "owner",
					"display_name": "Owner", "kind": "human", "role": "owner",
					"joined_at": "2026-11-30T12:00:00Z"},
			},
			"grp_ro_secret": map[string]any{
				"owner": map[string]any{"group_id": "grp_ro_secret", "participant_id": "owner",
					"display_name": "Owner", "kind": "human", "role": "owner",
					"joined_at": "2026-11-30T12:00:00Z"},
			},
		},
		"messages": map[string]any{
			"grp_ro_private": []any{
				map[string]any{"id": "msg_1", "group_id": "grp_ro_private", "position": 1,
					"sender_id": "p_coder", "sender_name": "Coder", "sender_kind": "coding_agent",
					"kind": "statement", "text": "boundary read message", "created_at": "2026-11-30T12:02:00Z"},
			},
		},
		"read_positions": map[string]int64{"grp_ro_private\x1fowner": 1},
		"group_org_links": []any{
			map[string]any{"group_id": "grp_ro_secret", "org_node_id": "org_team", "relation": "discusses",
				"created_at": "2026-11-30T12:00:00Z"},
		},
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(context.Background(), collabStateKey, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
	_, statePutsAfterSeed := store.counts()

	// Read through the exact settings access collabEngine uses for its KV loader.
	var loaded json.RawMessage
	if ok, err := h.store.Setting(context.Background(), collabStateKey, &loaded); err != nil || !ok {
		t.Fatalf("Setting(%s): ok=%v err=%v", collabStateKey, ok, err)
	}
	dec, err := collabport.DecodeReadOnlySnapshot(loaded)
	if err != nil {
		t.Fatalf("DecodeReadOnlySnapshot: %v", err)
	}

	// Permission facts at the settings boundary.
	if !dec.CanParticipantReadGroup(collabOwnerID, "grp_ro_private") {
		t.Fatal("owner must read the private group it belongs to")
	}
	if !dec.CanParticipantReadGroup("p_coder", "grp_ro_private") {
		t.Fatal("coder member must read the private group")
	}
	if !dec.CanParticipantReadGroup("p_stranger", "grp_ro_shared") {
		t.Fatal("shared group must be readable by a stranger")
	}
	if dec.CanParticipantReadGroup("p_org_lead", "grp_ro_secret") {
		t.Fatal("a group-org link must not grant the org participant read access")
	}
	if dec.CanParticipantReadGroup("p_stranger", "grp_ro_private") {
		t.Fatal("stranger must not read a private group")
	}

	page := dec.Conversations(collabOwnerID, "primary", "", 60)
	ids := map[string]bool{}
	for _, c := range page.Conversations {
		ids[c.ID] = true
	}
	// The owner is a member of all three fixture groups, so all three are visible; the org-link non-grant is asserted
	// separately below for p_org_lead and p_stranger.
	if !ids["grp_ro_private"] || !ids["grp_ro_shared"] || !ids["grp_ro_secret"] {
		t.Fatalf("owner visible conversations = %v, want all three owner-member/shared groups", ids)
	}
	// An outsider sees only the shared group.
	outPage := dec.Conversations("p_stranger", "primary", "", 60)
	outIDs := map[string]bool{}
	for _, c := range outPage.Conversations {
		outIDs[c.ID] = true
	}
	if !outIDs["grp_ro_shared"] || outIDs["grp_ro_private"] || outIDs["grp_ro_secret"] {
		t.Fatalf("stranger conversations = %v, want only grp_ro_shared", outIDs)
	}
	var foundPreview bool
	for _, c := range page.Conversations {
		if c.ID == "grp_ro_private" && c.Preview == "boundary read message" {
			foundPreview = true
		}
	}
	if !foundPreview {
		t.Fatalf("private conversation preview missing projected message: %+v", page.Conversations)
	}

	// Decode + projection must issue no writes and leave the stored document byte-identical.
	totalPuts, statePuts := store.counts()
	if totalPuts != statePutsAfterSeed || statePuts != statePutsAfterSeed {
		t.Fatalf("decoder/projection issued writes: puts=%d statePuts=%d after seed=%d", totalPuts, statePuts, statePutsAfterSeed)
	}
	var reread json.RawMessage
	if _, err := h.store.Setting(context.Background(), collabStateKey, &reread); err != nil {
		t.Fatal(err)
	}
	if string(reread) != string(raw) {
		t.Fatalf("stored collab.state changed after read-only decode:\nbefore=%s\nafter=%s", raw, reread)
	}

	// Online contract unchanged: the new decoder is not wired into the route.
	mux := h.routes()
	tok := deviceToken("phone-collab-ro-boundary", roleFull)

	// Disabled (the default): both GET routes keep answering 404 collab_off even though a decodable snapshot is stored.
	for _, path := range []string{"/api/v1/collab/groups", "/api/v1/messaging/collab/conversations"} {
		if code, _ := call(t, mux, http.MethodGet, path, tok, ""); code != http.StatusNotFound {
			t.Fatalf("GET %s while collab off: %d, want 404 (read-only decoder must not change the live contract)", path, code)
		}
	}

	// Enabled but with no concrete engine factory: the two GETs still return 503.
	prev := collabPortFactory
	collabPortFactory = func() collabport.EngineFactory { return nil }
	t.Cleanup(func() { collabPortFactory = prev })
	if code, _ := call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`); code != http.StatusOK {
		t.Fatalf("enable collab: %d", code)
	}
	for _, path := range []string{"/api/v1/collab/groups", "/api/v1/messaging/collab/conversations"} {
		if code, _ := call(t, mux, http.MethodGet, path, tok, ""); code != http.StatusServiceUnavailable {
			t.Fatalf("GET %s with nil factory: %d, want 503 (read-only decoder must not change the live contract)", path, code)
		}
	}
}
