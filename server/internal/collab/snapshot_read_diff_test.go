package collab_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabport"
	"github.com/nwverse/persona/server/internal/collabwire"
)

// countingKV is a KV load/save pair that records every snapshot write. It is the write detector for the read-only
// contract: the decoder never receives it, and the engine/adapter read phase must not increase its call count.
type countingKV struct {
	mu    sync.Mutex
	raw   []byte
	calls int
}

func (k *countingKV) load() ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]byte(nil), k.raw...), nil
}

func (k *countingKV) save(raw []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	k.raw = append([]byte(nil), raw...)
	return nil
}

func (k *countingKV) snapshot() (int, []byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.calls, append([]byte(nil), k.raw...)
}

// diffReport returns a compact, deterministic description of the first value difference (or all via reflect on
// failure). It avoids pulling go-cmp into the direct require list for a test-only comparison.
func diffReport(want, got any) string {
	if reflect.DeepEqual(want, got) {
		return ""
	}
	return fmt.Sprintf("want:\n%#v\n\ngot:\n%#v", want, got)
}

// buildDifferentialFixture constructs a rich collab.state through the real Engine and its KV store, then returns the
// engine, its real messaging adapter, the canonical persisted bytes and the write detector. Every read-only
// projection below is compared against the decoder over those exact bytes.
func buildDifferentialFixture(t *testing.T) (*collab.Engine, *collab.MessagingAdapter, *countingKV, []byte) {
	t.Helper()
	ctx := context.Background()
	clock := newFakeClock()
	kv := &countingKV{}
	store, err := collab.NewKVStore(kv.load, kv.save)
	if err != nil {
		t.Fatalf("NewKVStore: %v", err)
	}
	eng := collab.NewEngine(store, collab.WithClock(clock.Now))
	adapter := collab.NewMessagingAdapter(eng, collab.WithOwnerParticipant(collabport.OwnerParticipantID, "Owner"))
	const owner = collabport.OwnerParticipantID

	addGroup := func(id collabwire.GroupID, name, topic string, vis collabwire.GroupVisibility, pinned bool) collabwire.Group {
		t.Helper()
		g, err := eng.CreateGroup(ctx, collabwire.CreateGroupRequest{
			ID: id, Name: name, Topic: topic, Visibility: vis, Pinned: pinned,
			DefaultPolicy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeLinear},
		})
		if err != nil {
			t.Fatalf("CreateGroup(%s): %v", id, err)
		}
		return g
	}
	addMember := func(gid collabwire.GroupID, pid, name string, kind collabwire.ParticipantKind, role collabwire.GroupMemberRole) {
		t.Helper()
		if _, err := eng.AddMember(ctx, collabwire.AddMemberRequest{
			GroupID: gid, ParticipantID: collabwire.ParticipantID(pid), DisplayName: name,
			Kind: kind, Role: role,
		}); err != nil {
			t.Fatalf("AddMember(%s/%s): %v", gid, pid, err)
		}
	}

	// Private group with owner + three members, a pinned private group and a shared group.
	gPrivate := addGroup("grp_private", "Kernel Architecture", "Multi-agent scheduling invariants", collabwire.GroupVisibilityPrivate, false)
	addMember(gPrivate.ID, string(owner), "Owner", collabwire.ParticipantKindHuman, collabwire.GroupMemberRoleOwner)
	addMember(gPrivate.ID, "p_coder", "Coder", collabwire.ParticipantKindCodingAgent, collabwire.GroupMemberRoleMember)
	addMember(gPrivate.ID, "p_reviewer", "Reviewer", collabwire.ParticipantKindPersonaAgent, collabwire.GroupMemberRoleReviewer)
	addMember(gPrivate.ID, "p_observer", "ObserverBot", collabwire.ParticipantKindPersonaAgent, collabwire.GroupMemberRoleObserver)

	gPinned := addGroup("grp_pinned", "Release Readiness", "Ship v1.4", collabwire.GroupVisibilityPrivate, true)
	addMember(gPinned.ID, string(owner), "Owner", collabwire.ParticipantKindHuman, collabwire.GroupMemberRoleOwner)
	addMember(gPinned.ID, "p_coder", "Coder", collabwire.ParticipantKindCodingAgent, collabwire.GroupMemberRoleMember)

	gShared := addGroup("grp_shared", "Public Design Review", "Open architecture", collabwire.GroupVisibilityShared, false)
	addMember(gShared.ID, string(owner), "Owner", collabwire.ParticipantKindHuman, collabwire.GroupMemberRoleOwner)
	addMember(gShared.ID, "p_coder", "Coder", collabwire.ParticipantKindCodingAgent, collabwire.GroupMemberRoleMember)

	// A private group linked to the org graph; the org people below must NOT gain read access through the link.
	gSecret := addGroup("grp_secret", "Leadership Only", "Confidential plan", collabwire.GroupVisibilityPrivate, false)
	addMember(gSecret.ID, string(owner), "Owner", collabwire.ParticipantKindHuman, collabwire.GroupMemberRoleOwner)

	// Org graph: root -> team, with an owner and a reporting parent.
	for _, n := range []collabwire.CreateOrgNodeRequest{
		{ID: "org_root", Name: "Engineering", Kind: collabwire.OrgNodeKindOrganization, OwnerParticipantID: "p_vp"},
		{ID: "org_team", Name: "Kernel Team", Kind: collabwire.OrgNodeKindTeam, OwnerParticipantID: "p_lead"},
	} {
		if _, err := eng.CreateOrgNode(ctx, n); err != nil {
			t.Fatalf("CreateOrgNode(%s): %v", n.ID, err)
		}
	}
	if _, err := eng.AddReportingEdge(ctx, collabwire.AddReportingEdgeRequest{
		ID: "edge_team_root", ChildNodeID: "org_team", ParentNodeID: "org_root",
		Kind: collabwire.OrgEdgeKindReporting, CycleID: "2026-Q4",
	}); err != nil {
		t.Fatalf("AddReportingEdge: %v", err)
	}
	if _, err := eng.LinkGroupOrg(ctx, collabwire.LinkGroupOrgRequest{
		GroupID: gSecret.ID, OrgNodeID: "org_team", Relation: collabwire.GroupOrgRelationDiscusses,
	}); err != nil {
		t.Fatalf("LinkGroupOrg: %v", err)
	}

	// Messages with distinct senders, a mention and the owner's read position.
	post := func(gid collabwire.GroupID, sender, text string, mentions ...collabwire.ParticipantID) {
		t.Helper()
		clock.Advance(time.Minute)
		if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
			GroupID: gid, SenderID: collabwire.ParticipantID(sender), Text: text, Mentions: mentions,
		}); err != nil {
			t.Fatalf("PostMessage(%s/%s): %v", gid, sender, err)
		}
	}
	post(gPrivate.ID, string(owner), "kickoff: define the decoder boundary")
	post(gPrivate.ID, "p_coder", "I can build the snapshot parser", collabwire.ParticipantID("p_reviewer"))
	post(gPrivate.ID, "p_reviewer", "Please keep the permission predicate exact")
	post(gPrivate.ID, "p_coder", "@Owner the parity tests are the gate")
	post(gPinned.ID, "p_coder", "Release notes draft is ready")
	post(gShared.ID, "p_coder", "Shared group discussion is visible to outsiders")

	// The owner has read through position 3 in the private group: positions 4+ from others are unread.
	if err := eng.MarkGroupRead(ctx, gPrivate.ID, owner, 3); err != nil {
		t.Fatalf("MarkGroupRead: %v", err)
	}

	// A returned-after-takeover message must be excluded from unread and preview, exactly as the adapter excludes it.
	returned := collabwire.GroupMessage{
		GroupID: gPrivate.ID, Revision: 1, SenderID: "p_coder", SenderName: "Coder",
		SenderKind: collabwire.ParticipantKindCodingAgent, Kind: collabwire.GroupMessageKindStatement,
		Text: "THIS_MESSAGE_CAME_BACK_AFTER_TAKEOVER", ReturnedAfterTakeover: true,
		CreatedAt: clock.Now(),
	}
	if _, _, err := store.AppendMessage(ctx, returned); err != nil {
		t.Fatalf("AppendMessage returned: %v", err)
	}
	// A normal final message so the preview is the non-returned one.
	post(gPrivate.ID, "p_reviewer", "Final normal preview line")

	// Active-run preview prefixes: waiting decision and speaking turn.
	waitingRun := &collabwire.GroupRun{
		ID: "run_wait", GroupID: gPrivate.ID, Status: collabwire.GroupRunStatusWaitingDecision,
		StartedAt: clock.Now(), UpdatedAt: clock.Now(),
	}
	speakingRun := &collabwire.GroupRun{
		ID: "run_speak", GroupID: gPinned.ID, Status: collabwire.GroupRunStatusRunning,
		ActiveTurn: &collabwire.TurnPermit{
			RunID: "run_speak", TurnID: "turn_speak_1", SpeakerID: "p_coder",
		},
		StartedAt: clock.Now(), UpdatedAt: clock.Now(),
	}
	for _, r := range []*collabwire.GroupRun{waitingRun, speakingRun} {
		if err := store.PutRun(ctx, *r); err != nil {
			t.Fatalf("PutRun(%s): %v", r.ID, err)
		}
	}
	gPriv, err := eng.GetGroup(ctx, gPrivate.ID)
	if err != nil {
		t.Fatal(err)
	}
	gPriv.ActiveRunID = waitingRun.ID
	if err := store.PutGroup(ctx, gPriv); err != nil {
		t.Fatalf("PutGroup waiting: %v", err)
	}
	gPin, err := eng.GetGroup(ctx, gPinned.ID)
	if err != nil {
		t.Fatal(err)
	}
	gPin.ActiveRunID = speakingRun.ID
	if err := store.PutGroup(ctx, gPin); err != nil {
		t.Fatalf("PutGroup speaking: %v", err)
	}

	// A group with more than one 256-message page exercises listAllMessages chunk reversal parity.
	gBig := addGroup("grp_big", "Big Log", "Many messages", collabwire.GroupVisibilityPrivate, false)
	addMember(gBig.ID, string(owner), "Owner", collabwire.ParticipantKindHuman, collabwire.GroupMemberRoleOwner)
	addMember(gBig.ID, "p_coder", "Coder", collabwire.ParticipantKindCodingAgent, collabwire.GroupMemberRoleMember)
	for i := 0; i < 260; i++ {
		post(gBig.ID, "p_coder", fmt.Sprintf("bulk line %03d", i+1))
	}

	_, raw := kv.snapshot()
	return eng, adapter, kv, raw
}

// TestReadOnlySnapshotDecodeDifferential proves the neutral decoder and the real engine/adapter agree on permissions,
// lists, search and preview, and that decoding plus every read projection is side-effect free with byte-identical
// collab.state before and after.
func TestReadOnlySnapshotDecodeDifferential(t *testing.T) {
	eng, adapter, kv, raw := buildDifferentialFixture(t)
	ctx := context.Background()
	const owner = collabport.OwnerParticipantID

	// Persist the canonical document to a real file named like the runtime snapshot and hash it before reads.
	statePath := filepath.Join(t.TempDir(), "collab.state")
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	beforeBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	dec, err := collabport.DecodeReadOnlySnapshot(beforeBytes)
	if err != nil {
		t.Fatalf("DecodeReadOnlySnapshot: %v", err)
	}
	writesBefore, _ := kv.snapshot()

	// 1. Permission matrix: members, shared, outsiders and organization relations.
	permCases := []struct {
		who  string
		gid  collabwire.GroupID
		want bool
		why  string
	}{
		{string(owner), "grp_private", true, "owner member reads private"},
		{"p_coder", "grp_private", true, "agent member reads private"},
		{"p_reviewer", "grp_private", true, "reviewer member reads private"},
		{"p_observer", "grp_private", true, "observer member reads private"},
		{"p_stranger", "grp_private", false, "outsider denied private"},
		{"p_stranger", "grp_secret", false, "outsider denied secret"},
		{"p_lead", "grp_secret", false, "org node owner relation does not grant group access"},
		{"p_vp", "grp_secret", false, "reporting parent relation does not grant group access"},
		{"p_stranger", "grp_shared", true, "shared group readable by anyone"},
		{"p_lead", "grp_shared", true, "shared group readable by org person too"},
		{"p_stranger", "grp_missing", false, "missing group is not readable"},
	}
	for _, c := range permCases {
		wantEngine, err := eng.CanParticipantReadGroup(ctx, collabwire.ParticipantID(c.who), c.gid)
		if err != nil {
			t.Fatalf("engine CanRead(%s,%s): %v", c.who, c.gid, err)
		}
		gotDecoder := dec.CanParticipantReadGroup(collabwire.ParticipantID(c.who), c.gid)
		if wantEngine != c.want || gotDecoder != c.want {
			t.Fatalf("permission %s/%s (%s): engine=%v decoder=%v want=%v", c.who, c.gid, c.why, wantEngine, gotDecoder, c.want)
		}
	}

	// 2. Conversation list/page projection across limits and cursors, full wire equality.
	pageCases := []ext.MessagingConversationsRequest{
		{Account: "primary", Limit: 0},   // default 60
		{Account: "primary", Limit: 100}, // clamp ceiling
		{Account: "primary", Limit: 2},   // pagination
		{Account: "primary", Limit: 2, Cursor: "grp_pinned"},
		{Account: "primary", Limit: 3, Cursor: "grp_private"},
		{Account: "primary", Limit: 1, Cursor: "does-not-exist"},
		{Account: "", Limit: 50},
	}
	for i, req := range pageCases {
		wantPage, err := adapter.Conversations(ctx, req)
		if err != nil {
			t.Fatalf("adapter.Conversations[%d]: %v", i, err)
		}
		gotPage := dec.Conversations(owner, req.Account, req.Cursor, req.Limit)
		if report := diffReport(wantPage, gotPage); report != "" {
			t.Fatalf("Conversations[%d] req=%+v mismatch:\n%s", i, req, report)
		}
	}

	// 3. Pinned projection equality.
	wantPinned, err := adapter.Pinned(ctx, "primary")
	if err != nil {
		t.Fatalf("adapter.Pinned: %v", err)
	}
	gotPinned := dec.PinnedConversations(owner, "primary")
	if report := diffReport(wantPinned, gotPinned); report != "" {
		t.Fatalf("Pinned mismatch:\n%s", report)
	}

	// 4. Member/search projection: exact equality for queries and limits, plus deny/missing mapping.
	memberCases := []struct {
		gid   collabwire.GroupID
		q     string
		limit int
	}{
		{"grp_private", "", 0},
		{"grp_private", "cod", 0},      // display-name substring
		{"grp_private", "reviewer", 0}, // name substring
		{"grp_private", "P_CODER", 0},  // case-insensitive id
		{"grp_private", "nobody", 0},   // no hit
		{"grp_private", "", 2},         // limit
		{"grp_private", "", 999},       // clamp to 100 default path? limit>200 -> 100
		{"grp_pinned", "code", 10},
		{"grp_shared", "", 0},
		{"grp_secret", "", 0}, // owner only, owner is the caller so allowed
	}
	for i, mc := range memberCases {
		wantMembers, err := adapter.Members(ctx, mc.gid, mc.q, mc.limit)
		if err != nil {
			t.Fatalf("adapter.Members[%d] %s q=%q: %v", i, mc.gid, mc.q, err)
		}
		gotMembers, ok := dec.Members(owner, mc.gid, mc.q, mc.limit)
		if !ok {
			t.Fatalf("dec.Members[%d] %s q=%q returned not-ok but engine allowed", i, mc.gid, mc.q)
		}
		if report := diffReport(wantMembers, gotMembers); report != "" {
			t.Fatalf("Members[%d] %s q=%q limit=%d mismatch:\n%s", i, mc.gid, mc.q, mc.limit, report)
		}
	}
	// An outsider decoding the private group must get ok=false; the engine maps it to ErrNotFound via the same predicate.
	if _, ok := dec.Members("p_stranger", "grp_private", "", 0); ok {
		t.Fatal("decoder exposed private members to an outsider")
	}
	if allowed, err := eng.CanParticipantReadGroup(ctx, "p_stranger", "grp_private"); err != nil || allowed {
		t.Fatalf("engine outsider read = %v, %v; want false, nil", allowed, err)
	}
	if _, ok := dec.Members(owner, "grp_missing", "", 0); ok {
		t.Fatal("decoder returned members for a missing group")
	}

	// 5. Byte identity and zero writes across all read-only operations.
	afterBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("collab.state bytes changed during read-only decode/projection")
	}
	if sum := sha256Hex(beforeBytes); sum != sha256Hex(afterBytes) {
		t.Fatalf("collab.state hash changed: %s -> %s", sum, sha256Hex(afterBytes))
	}
	writesAfter, lastRaw := kv.snapshot()
	if writesAfter != writesBefore {
		t.Fatalf("write calls increased during reads: before=%d after=%d", writesBefore, writesAfter)
	}
	if !bytes.Equal(lastRaw, raw) {
		t.Fatal("KV snapshot payload changed during read-only operations")
	}

	// 6. The decoder must itself be unable to write: it accepts only bytes and exposes no store/save handle. This is a
	// compile-time-ish guarantee exercised by calling it repeatedly on the same byte slice and confirming the slice is
	// untouched.
	sentinel := append([]byte(nil), beforeBytes...)
	for i := 0; i < 50; i++ {
		d, err := collabport.DecodeReadOnlySnapshot(sentinel)
		if err != nil {
			t.Fatal(err)
		}
		_ = d.Conversations(owner, "p", "", 0)
		_ = d.PinnedConversations(owner, "p")
		_, _ = d.Members(owner, "grp_private", "cod", 10)
		_ = d.CanParticipantReadGroup(owner, "grp_private")
	}
	if !bytes.Equal(sentinel, beforeBytes) {
		t.Fatal("input byte slice was modified by decoding")
	}
}

// TestReadOnlySnapshotCorruptAndLegacy covers malformed snapshots (both reject) and the pre-#31820 NUL read-position key
// migration parity between the concrete loader and the neutral decoder.
func TestReadOnlySnapshotCorruptAndLegacy(t *testing.T) {
	// Malformed documents must be rejected by the decoder and by the concrete KV loader alike.
	corrupt := []string{
		`{not json`,
		`{"groups": 123}`,
		`[1,2,3]`,
		`{"members": "nope"}`,
		`{"messages": {"grp_x": "not-a-list"}}`,
		// Non-projected sections keep their declared container kind, so a wrong shape is rejected by both decoders.
		`{"org_nodes": [1,2]}`,
		`{"edges": "nope"}`,
		`{"objectives": 7}`,
		`{"key_results": "x"}`,
		`{"group_org_links": {"not": "array"}}`,
		`{"todo_links": 5}`,
		`{"revoked_permits": []}`,
		`{"revoked_permit_order": "nope"}`,
		`{"budgets": [1]}`,
		`{"seq_high_water": "high"}`,
	}
	for i, doc := range corrupt {
		if _, err := collabport.DecodeReadOnlySnapshot([]byte(doc)); err == nil {
			t.Fatalf("corrupt case %d: decoder accepted %q", i, doc)
		}
		kv := &countingKV{raw: []byte(doc)}
		if _, err := collab.NewKVStore(kv.load, kv.save); err == nil {
			t.Fatalf("corrupt case %d: concrete KV store accepted %q", i, doc)
		}
	}

	// Empty and nil documents decode to an empty, usable snapshot.
	for _, raw := range [][]byte{nil, {}, []byte(``)} {
		d, err := collabport.DecodeReadOnlySnapshot(raw)
		if err != nil {
			t.Fatalf("empty decode %v: %v", raw, err)
		}
		if d.CanParticipantReadGroup("owner", "grp_x") {
			t.Fatal("empty snapshot must not authorize")
		}
		if page := d.Conversations("owner", "", "", 10); len(page.Conversations) != 0 {
			t.Fatalf("empty snapshot conversations: %d", len(page.Conversations))
		}
	}

	// Legacy NUL-separated read-position key migrates to U+001F in both loaders; the position is identical.
	legacy := map[string]any{
		"read_positions": map[string]int64{"grp_legacy\x00owner": 17},
		"groups": map[string]any{
			"grp_legacy": map[string]any{
				"id": "grp_legacy", "name": "Legacy", "visibility": "private",
				"created_at": "2026-11-30T12:00:00Z", "updated_at": "2026-11-30T12:00:00Z",
			},
		},
		"members": map[string]any{
			"grp_legacy": map[string]any{
				"owner": map[string]any{
					"group_id": "grp_legacy", "participant_id": "owner", "display_name": "Owner",
					"kind": "human", "role": "owner", "joined_at": "2026-11-30T12:00:00Z",
				},
			},
		},
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	d, err := collabport.DecodeReadOnlySnapshot(raw)
	if err != nil {
		t.Fatalf("legacy decode: %v", err)
	}
	if got := d.ReadPosition("owner", "grp_legacy"); got != 17 {
		t.Fatalf("decoder legacy read position = %d, want 17", got)
	}

	kv := &countingKV{raw: raw}
	store, err := collab.NewKVStore(kv.load, kv.save)
	if err != nil {
		t.Fatalf("concrete legacy load: %v", err)
	}
	gotPos, err := store.GetReadPosition(context.Background(), "grp_legacy", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if gotPos != 17 {
		t.Fatalf("engine legacy read position = %d, want 17", gotPos)
	}
	// The engine's loaded/migrated read position must match the decoder projection exactly.
	if d.ReadPosition("owner", "grp_legacy") != gotPos {
		t.Fatal("legacy read position parity mismatch")
	}
}

// TestReadOnlySnapshotDecoderDoesNotImportConcreteEngine guards the dependency direction in the neutral package's
// test build: collabport must not depend on internal/collab. This is structural; the compile of collabport's own test
// binary plus archguard edge rules enforce it. Here we only assert the sentinel identity the host relies on.
func TestReadOnlySnapshotSentinelParity(t *testing.T) {
	if !errors.Is(collab.ErrNotFound, collabport.ErrNotFound) {
		t.Fatal("collab.ErrNotFound must alias collabport.ErrNotFound")
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return fmt.Sprintf("%x", sum)
}
