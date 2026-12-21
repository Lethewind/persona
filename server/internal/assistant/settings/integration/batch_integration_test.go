package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type batchTestHub struct {
	*trustSettingsTestHub
	locale                string
	autoApproveReversible bool
	outboundVoiceGate     proto.OutboundVoiceGateMode
	outboundComposeMode   string
	outboundDocBriefMode  string
}

func newBatchTestHub(locale string, autoApproveReversible bool, devices ...assistant.Device) *batchTestHub {
	return &batchTestHub{
		trustSettingsTestHub:  newTrustSettingsTestHub(devices...),
		locale:                locale,
		autoApproveReversible: autoApproveReversible,
	}
}

func (h *batchTestHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	loc := h.locale
	h.mu.Unlock()
	if loc == "" {
		loc = "en"
	}
	return assistant.Hello{
		Owner:  "owner",
		Locale: loc,
		Assistant: assistant.Placement{
			MachineID:                     "server",
			AutoApproveReversibleSettings: h.autoApproveReversible,
			OutboundVoiceGate:             h.outboundVoiceGate,
			OutboundComposeMode:           h.outboundComposeMode,
			OutboundDocBriefMode:          h.outboundDocBriefMode,
		},
	}, nil
}

func (h *batchTestHub) Tell(event string, payload any) error {
	if event == assistantwire.EventFleetInteraction {
		if fi, ok := payload.(assistantwire.FleetInteraction); ok && fi.Interaction.ID != "" {
			h.mu.Lock()
			if !h.seenCard[fi.Interaction.ID] {
				h.seenCard[fi.Interaction.ID] = true
				select {
				case h.cards <- fi.Interaction:
				default:
				}
			}
			h.mu.Unlock()
		}
	}
	return nil
}

type durableBatchMemStore struct {
	*platformtest.MemStore
	mu       sync.Mutex
	prepared map[string]durableRecord
}

type durableRecord struct {
	state     string
	createdAt time.Time
	expiresAt time.Time
	envelope  []byte
}

func newDurableBatchMemStore() *durableBatchMemStore {
	return &durableBatchMemStore{
		MemStore: &platformtest.MemStore{},
		prepared: map[string]durableRecord{},
	}
}

func (st *durableBatchMemStore) SavePreparedApproval(_ context.Context, interactionID string, createdAt, expiresAt time.Time, _, _, _, _, _ string, envelope []byte) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.prepared[interactionID] = durableRecord{
		state:     db.PreparedApprovalPending,
		createdAt: createdAt,
		expiresAt: expiresAt,
		envelope:  slices.Clone(envelope),
	}
	return nil
}

func (st *durableBatchMemStore) UpdatePreparedApprovalExpiry(_ context.Context, interactionID string, _ time.Time, expiresAt time.Time, envelope []byte) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	rec := st.prepared[interactionID]
	rec.expiresAt = expiresAt
	rec.envelope = slices.Clone(envelope)
	st.prepared[interactionID] = rec
	return nil
}

func (st *durableBatchMemStore) GetPreparedApproval(_ context.Context, interactionID string) (string, time.Time, time.Time, []byte, bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.prepared[interactionID]
	if !ok {
		return "", time.Time{}, time.Time{}, nil, false, nil
	}
	return rec.state, rec.createdAt, rec.expiresAt, slices.Clone(rec.envelope), true, nil
}

func (st *durableBatchMemStore) ClaimPreparedApprovalExecution(_ context.Context, interactionID string, _, _ time.Time) (bool, string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.prepared[interactionID]
	if !ok {
		return false, "", nil
	}
	if rec.state != db.PreparedApprovalPending {
		return false, rec.state, nil
	}
	rec.state = db.PreparedApprovalExecuting
	st.prepared[interactionID] = rec
	return true, rec.state, nil
}

func (st *durableBatchMemStore) FinishPreparedApproval(_ context.Context, interactionID string, _ time.Time, state string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	rec := st.prepared[interactionID]
	rec.state = state
	st.prepared[interactionID] = rec
	return nil
}

func (st *durableBatchMemStore) ScanPreparedApprovalsByState(_ context.Context, state string, visit func(string, time.Time, time.Time, []byte) error) error {
	st.mu.Lock()
	snapshot := make(map[string]durableRecord, len(st.prepared))
	for k, v := range st.prepared {
		if v.state == state {
			snapshot[k] = v
		}
	}
	st.mu.Unlock()
	for id, rec := range snapshot {
		if err := visit(id, rec.createdAt, rec.expiresAt, slices.Clone(rec.envelope)); err != nil {
			return err
		}
	}
	return nil
}

func (st *durableBatchMemStore) InsertInteraction(context.Context, proto.Interaction) error {
	return nil
}
func (st *durableBatchMemStore) FinishInteraction(context.Context, string, string, *proto.Resolution) error {
	return nil
}
func (st *durableBatchMemStore) FinishInteractionOccurrence(context.Context, proto.Interaction, string, *proto.Resolution) (bool, bool, error) {
	return true, false, nil
}
func (st *durableBatchMemStore) InteractionOutcome(context.Context, string) (string, *proto.Resolution, error) {
	return "", nil, nil
}
func (st *durableBatchMemStore) Interactions(context.Context, string, string, int) ([]db.InteractionRecord, error) {
	return nil, nil
}
func (st *durableBatchMemStore) AllowAlways(context.Context, string, string, []string) error {
	return nil
}
func (st *durableBatchMemStore) AlwaysAllowed(context.Context, string, string, []string) (bool, error) {
	return false, nil
}
func (st *durableBatchMemStore) MarkSeen(context.Context, string, string, time.Time) error {
	return nil
}
func (st *durableBatchMemStore) SeenTimes(context.Context) (map[[2]string]time.Time, error) {
	return nil, nil
}
func (st *durableBatchMemStore) InsertResolvedInteraction(context.Context, proto.Interaction, *proto.Resolution) error {
	return nil
}
func (st *durableBatchMemStore) MarkResolvedInteractionOutcome(context.Context, string, time.Time, string, time.Time) error {
	return nil
}

func newBatchService(t *testing.T, hub *batchTestHub, store assistant.Store) *assistant.Service {
	t.Helper()
	return assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeBatchLogf(t),
	})
}

// safeBatchLogf returns the Service logger for a batch fixture. Background timers outlive the test: the direction-tree
// settle timer (about a second, direction_tree.go) can fire after the test function and its cleanups have finished, and
// its error path logs through the Service Logf. Calling t.Logf then panics the whole binary ("Log in goroutine after …
// has completed", #28919). While the test is running every line goes to t.Logf unchanged; once it has ended, late lines
// go to the standard logger instead, so a real background error stays visible rather than being dropped. The mutex
// serializes the flag with the logger, so a line in flight cannot call t.Logf after testing marks the test done.
func safeBatchLogf(t *testing.T) func(format string, args ...any) {
	t.Helper()
	var mu sync.Mutex
	ended := false
	t.Cleanup(func() {
		mu.Lock()
		ended = true
		mu.Unlock()
	})
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !ended {
			t.Logf(format, args...)
			return
		}
		log.Print("assistant background log after " + t.Name() + " ended: " + fmt.Sprintf(format, args...))
	}
}

func callSettingsTool(ctx context.Context, s *assistant.Service, sessionID string, payload any) proto.ToolResult {
	raw, _ := json.Marshal(payload)
	return s.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: sessionID,
		Arguments: raw,
	})
}

func awaitBatchCard(t *testing.T, hub *batchTestHub) proto.Interaction {
	t.Helper()
	select {
	case card := <-hub.cards:
		return card
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for batch approval card")
		return proto.Interaction{}
	}
}

func tryAnswerCard(ctx context.Context, s *assistant.Service, cardID string, allow bool) error {
	raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
	_, err := s.Action(ctx, assistant.Action{Op: "answer", InteractionID: cardID, Answer: raw})
	return err
}

func answerCard(t *testing.T, ctx context.Context, s *assistant.Service, cardID string, allow bool) {
	t.Helper()
	if err := tryAnswerCard(ctx, s, cardID, allow); err != nil {
		t.Fatalf("answer card %s: %v", cardID, err)
	}
}

func answerCardExpectEnded(t *testing.T, ctx context.Context, s *assistant.Service, cardID string, allow bool) {
	t.Helper()
	err := tryAnswerCard(ctx, s, cardID, allow)
	if !errors.Is(err, approvaldurable.ErrNotPending) {
		t.Fatalf("answer card %s: err = %v, want approvaldurable.ErrNotPending", cardID, err)
	}
	got := i18n.Localize(err, i18n.En)
	wantStale := i18n.T(i18n.En, "assistant-answered.ended_stale")
	wantConflict := i18n.T(i18n.En, "assistant-models.err_conflict")
	if got != wantStale && got != wantConflict {
		t.Fatalf("answer card %s: localized error = %q, want %q or %q (approval_stale)", cardID, got, wantStale, wantConflict)
	}
}

func TestPersonaSettingsBatchMultiKeyAndMixedTrustAtomicApply(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	if err := store.PutSetting(ctx, "tasks.trust", []string{
		"retired-node|/srv/old/app|edit",
		"retired-node|/srv/old/keep|edit",
	}); err != nil {
		t.Fatal(err)
	}
	hub := newBatchTestHub("en", false,
		assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true},
		assistant.Device{ID: "box", Name: "Work Box", Home: "/srv/dev", HomeReal: "/mnt/srv/dev", Online: true, Reachable: true},
	)
	s := newBatchService(t, hub, store)

	const guidance = "Verify merged PR and CI evidence before accepting."
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "c1", map[string]any{
			"changes": []map[string]any{
				{"action": "set", "key": "assistant.readonly_mode", "value": "prompt"},
				{"action": "set", "key": "assistant.leader_acceptance_prompt", "value": guidance},
				{"action": "set", "key": "assistant.max_rework_rounds", "value": 4},
				{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "Work Box", "directory": "~/projects/demo/"}},
				{"action": "remove", "key": "tasks.trust", "value": map[string]any{"machine": "RETIRED-NODE", "directory": "/srv/old/app/"}},
			},
			"reason":     "Use prompt-only read-only tasks and update workspace trust",
			"user_quote": "switch read-only tasks to prompt and update trust list",
		})
	}()

	card := awaitBatchCard(t, hub)
	if card.ToolName != "persona_settings" || card.DecisionClass != proto.DecisionDirection {
		t.Fatalf("unexpected card metadata: tool=%q class=%q", card.ToolName, card.DecisionClass)
	}
	for _, want := range []string{
		"Apply 5 setting changes:",
		"1. ", "2. ", "3. ", "4. ", "5. ",
		"sandbox -> prompt",
		guidance,
		"Work Box", "/srv/dev/projects/demo",
		"retired-node", "/srv/old/app",
		"Use prompt-only read-only tasks and update workspace trust",
		"switch read-only tasks to prompt and update trust list",
	} {
		if !strings.Contains(card.Summary, want) {
			t.Errorf("batch card summary missing %q:\n%s", want, card.Summary)
		}
	}
	var ti struct {
		Action  string           `json:"action"`
		Count   int              `json:"count"`
		Changes []map[string]any `json:"changes"`
	}
	if err := json.Unmarshal(card.ToolInput, &ti); err != nil {
		t.Fatalf("decode tool_input: %v (%s)", err, string(card.ToolInput))
	}
	if ti.Action != "batch" || ti.Count != 5 || len(ti.Changes) != 5 {
		t.Fatalf("unexpected batch tool_input: %+v", ti)
	}
	if ti.Changes[1]["after"] != guidance {
		t.Fatalf("leader_acceptance_prompt preview missing full after: %+v", ti.Changes[1])
	}

	answerCard(t, ctx, s, card.ID, true)
	res := <-done
	if res.IsError {
		t.Fatalf("approved batch returned error: %+v", res)
	}
	if hub.pendingCardCount() != 0 {
		t.Fatalf("unexpected extra cards emitted: %d", hub.pendingCardCount())
	}

	// Verify every setting and tasks.trust took effect atomically.
	for _, check := range []struct {
		key  string
		want string
	}{
		{"assistant.readonly_mode", "prompt"},
		{"assistant.leader_acceptance_prompt", guidance},
		{"assistant.max_rework_rounds", "4"},
	} {
		got := callSettingsTool(ctx, s, "c1", map[string]any{"action": "get", "key": check.key})
		if got.IsError || got.Content[0].Text != check.want {
			t.Fatalf("get %s = %+v, want %q", check.key, got, check.want)
		}
	}
	gotTrust := readStoredTrust(t, store)
	wantTrust := []string{"box|/srv/dev/projects/demo|edit", "retired-node|/srv/old/keep|edit"}
	if !slices.Equal(gotTrust, wantTrust) {
		t.Fatalf("stored tasks.trust = %v, want %v", gotTrust, wantTrust)
	}
}

func TestPersonaSettingsBatchPureTrustCompositionAndCancellation(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	if err := store.PutSetting(ctx, "tasks.trust", []string{
		"box|/srv/dev/repo|edit",
		"retired|/srv/legacy/a|edit",
		`win-retired|C:\Legacy\App|edit`,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newBatchTestHub("en", false,
		assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true},
		assistant.Device{ID: "box", Name: "Work Box", Home: "/srv/dev", HomeReal: "/mnt/srv/dev", Online: true, Reachable: true},
	)
	s := newBatchService(t, hub, store)

	// Pure tasks.trust batch: narrow parent -> child, add sibling + covered grandchild (skipped),
	// remove 2 offline entries + duplicate offline remove (skipped).
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "c1", map[string]any{
			"action": "batch",
			"changes": []map[string]any{
				{"action": "remove", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "/mnt/srv/dev/repo"}},
				{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "~/repo/sub"}},
				{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "~/other"}},
				{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "~/other/nested"}},
				{"action": "remove", "key": "tasks.trust", "value": map[string]any{"machine": "retired", "directory": "/srv/legacy/a/"}},
				{"action": "remove", "key": "tasks.trust", "value": map[string]any{"machine": "retired", "directory": "/srv/legacy/a"}},
				{"action": "remove", "key": "tasks.trust", "value": map[string]any{"machine": "win-retired", "directory": "c:/legacy/app/"}},
			},
		})
	}()

	card := awaitBatchCard(t, hub)
	if !strings.HasPrefix(card.Summary, "Apply 5 setting changes:") {
		t.Fatalf("expected 5 effective trust changes after dedup/coverage filtering:\n%s", card.Summary)
	}
	answerCard(t, ctx, s, card.ID, true)
	res := <-done
	if res.IsError || !strings.Contains(res.Content[0].Text, "Unchanged (skipped):") {
		t.Fatalf("pure trust batch result = %+v", res)
	}
	wantTrust := []string{"box|/srv/dev/other|edit", "box|/srv/dev/repo/sub|edit"}
	if got := readStoredTrust(t, store); !slices.Equal(got, wantTrust) {
		t.Fatalf("final tasks.trust = %v, want %v", got, wantTrust)
	}

	// Add + remove same new entry cancels out with 0 cards.
	cancelRes := callSettingsTool(ctx, s, "c1", map[string]any{
		"changes": []map[string]any{
			{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "~/temp"}},
			{"action": "remove", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "~/temp"}},
		},
	})
	if cancelRes.IsError || hub.pendingCardCount() != 0 || !strings.Contains(cancelRes.Content[0].Text, "No settings changed") {
		t.Fatalf("cancelled trust batch = %+v cards=%d", cancelRes, hub.pendingCardCount())
	}
	if got := readStoredTrust(t, store); !slices.Equal(got, wantTrust) {
		t.Fatalf("cancelled batch mutated tasks.trust: %v", got)
	}
}

func TestPersonaSettingsBatchPartialFailureRejectsAll(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	if err := store.PutSetting(ctx, "assistant", map[string]any{"main": "main-session"}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(ctx, "tasks.trust", []string{"retired|/srv/old/app|edit"}); err != nil {
		t.Fatal(err)
	}
	hub := newBatchTestHub("en", false,
		assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true},
		assistant.Device{ID: "box", Name: "Work Box", Home: "/srv/dev", Online: true, Reachable: true},
	)
	s := newBatchService(t, hub, store)

	validFirst := map[string]any{"action": "set", "key": "assistant.readonly_mode", "value": "prompt"}
	cases := []struct {
		name      string
		sessionID string
		second    map[string]any
	}{
		{"invalid enum value", "main-session", map[string]any{"action": "set", "key": "assistant.max_rework_rounds", "value": 999}},
		{"broad root trust add", "main-session", map[string]any{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "/"}}},
		{"broad home trust add", "main-session", map[string]any{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "~"}}},
		{"offline machine trust add", "main-session", map[string]any{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "retired", "directory": "/srv/old/new"}}},
		{"missing offline trust remove", "main-session", map[string]any{"action": "remove", "key": "tasks.trust", "value": map[string]any{"machine": "retired", "directory": "/srv/old/missing"}}},
		{"unknown non-managed setting", "main-session", map[string]any{"action": "set", "key": "inbox.rules", "value": "x"}},
		{"non-main standing authorizations", "side-session", map[string]any{"action": "set", "key": "assistant.standing_authorizations", "value": map[string]any{"revision": 0, "authorizations": []any{}}}},
		{"conflicting duplicate key", "main-session", map[string]any{"action": "set", "key": "assistant.readonly_mode", "value": "sandbox"}},
	}

	for _, tc := range cases {
		res := callSettingsTool(ctx, s, tc.sessionID, map[string]any{
			"changes": []map[string]any{validFirst, tc.second},
		})
		if !res.IsError || hub.pendingCardCount() != 0 {
			t.Fatalf("%s: expected error and 0 cards, got res=%+v cards=%d", tc.name, res, hub.pendingCardCount())
		}
		got := callSettingsTool(ctx, s, "main-session", map[string]any{"action": "get", "key": "assistant.readonly_mode"})
		if got.Content[0].Text != "sandbox" {
			t.Fatalf("%s: partial write leaked! readonly_mode=%q", tc.name, got.Content[0].Text)
		}
	}

	// Coupled alias conflict also rejects entire batch.
	res := callSettingsTool(ctx, s, "main-session", map[string]any{
		"changes": []map[string]any{
			{"action": "set", "key": "assistant.delivery_gate", "value": "merged"},
			{"action": "set", "key": "assistant.done_needs_delivery", "value": false},
		},
	})
	if !res.IsError || hub.pendingCardCount() != 0 {
		t.Fatalf("coupled alias batch should fail with 0 cards: %+v cards=%d", res, hub.pendingCardCount())
	}
}

func TestPersonaSettingsBatchDeclineAndStaleAtomicity(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	if err := store.PutSetting(ctx, "tasks.trust", []string{"retired|/srv/old/app|edit"}); err != nil {
		t.Fatal(err)
	}
	hub := newBatchTestHub("en", false,
		assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true},
		assistant.Device{ID: "box", Name: "Work Box", Home: "/srv/dev", Online: true, Reachable: true},
	)
	s := newBatchService(t, hub, store)

	// 1. Declining leaves everything unchanged.
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "c1", map[string]any{
			"changes": []map[string]any{
				{"action": "set", "key": "assistant.readonly_mode", "value": "prompt"},
				{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "~/repo"}},
			},
		})
	}()
	card := awaitBatchCard(t, hub)
	answerCard(t, ctx, s, card.ID, false)
	res := <-done
	if res.IsError || !strings.Contains(res.Content[0].Text, "declined") {
		t.Fatalf("declined batch result = %+v", res)
	}
	if got := callSettingsTool(ctx, s, "c1", map[string]any{"action": "get", "key": "assistant.readonly_mode"}); got.Content[0].Text != "sandbox" {
		t.Fatalf("declined batch changed readonly_mode: %q", got.Content[0].Text)
	}
	if got := readStoredTrust(t, store); !slices.Equal(got, []string{"retired|/srv/old/app|edit"}) {
		t.Fatalf("declined batch changed tasks.trust: %v", got)
	}

	// 2. Concurrent change to tasks.trust while card is pending -> stale rejection, 0 writes to regular settings too!
	done = make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "c1", map[string]any{
			"changes": []map[string]any{
				{"action": "set", "key": "assistant.readonly_mode", "value": "prompt"},
				{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "~/repo"}},
			},
		})
	}()
	card = awaitBatchCard(t, hub)
	if err := store.PutSetting(ctx, "tasks.trust", []string{"retired|/srv/old/app|edit", "box|/srv/dev/concurrent|edit"}); err != nil {
		t.Fatal(err)
	}
	answerCardExpectEnded(t, ctx, s, card.ID, true)
	res = <-done
	if res.IsError || !strings.Contains(res.Content[0].Text, "fresh approval") {
		t.Fatalf("expected stale fresh-approval message, got %+v", res)
	}
	if got := callSettingsTool(ctx, s, "c1", map[string]any{"action": "get", "key": "assistant.readonly_mode"}); got.Content[0].Text != "sandbox" {
		t.Fatalf("stale batch partially wrote readonly_mode: %q", got.Content[0].Text)
	}
	if got := readStoredTrust(t, store); slices.Contains(got, "box|/srv/dev/repo|edit") {
		t.Fatalf("stale batch partially wrote tasks.trust: %v", got)
	}

	// 3. Concurrent change to a regular setting while card is pending -> stale rejection, 0 writes to tasks.trust too!
	done = make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "c1", map[string]any{
			"changes": []map[string]any{
				{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "~/repo"}},
				{"action": "set", "key": "assistant.leader_acceptance_prompt", "value": "Check tests."},
			},
		})
	}()
	card = awaitBatchCard(t, hub)
	if err := store.PutSetting(ctx, "assistant", map[string]any{"leader_acceptance_prompt": "Concurrent prompt"}); err != nil {
		t.Fatal(err)
	}
	answerCardExpectEnded(t, ctx, s, card.ID, true)
	res = <-done
	if res.IsError || !strings.Contains(res.Content[0].Text, "fresh approval") {
		t.Fatalf("expected stale fresh-approval message on setting race, got %+v", res)
	}
	if got := readStoredTrust(t, store); slices.Contains(got, "box|/srv/dev/repo|edit") {
		t.Fatalf("stale setting race still wrote tasks.trust: %v", got)
	}
}

func TestPersonaSettingsBatchSecurityBoundariesAndLocales(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	// Enable AutoApproveReversibleSettings with a reversible-capable store: batch must STILL require phone approval!
	hub := newBatchTestHub("zh-Hans", true,
		assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true},
	)
	s := newBatchService(t, hub, store)

	// 1. High-risk decision class escalation: direction + irreversible -> DecisionIrreversible & cannot-undo footer.
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "c1", map[string]any{
			"changes": []map[string]any{
				{"action": "set", "key": "assistant.readonly_mode", "value": "prompt"},
				{"action": "set", "key": "assistant.recording_audio_days", "value": 7},
			},
		})
	}()
	card := awaitBatchCard(t, hub)
	if card.DecisionClass != proto.DecisionIrreversible {
		t.Fatalf("expected DecisionIrreversible escalation, got %q", card.DecisionClass)
	}
	if !strings.HasPrefix(card.Summary, "批量更改 2 项设置：") {
		t.Fatalf("zh-Hans batch header missing:\n%s", card.Summary)
	}
	if !strings.Contains(card.Summary, i18n.T(i18n.ZhHans, "assistant-settings_tool.card_context_no_undo")) {
		t.Fatalf("irreversible batch missing no-undo footer:\n%s", card.Summary)
	}
	answerCard(t, ctx, s, card.ID, false)
	<-done

	// 2. Reversible allowlisted keys inside a batch must NEVER auto-approve without phone confirmation.
	done = make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "c1", map[string]any{
			"changes": []map[string]any{
				{"action": "set", "key": "assistant.main_background_folded", "value": false},
				{"action": "set", "key": "assistant.recent_task_chats", "value": true},
			},
		})
	}()
	card = awaitBatchCard(t, hub)
	answerCard(t, ctx, s, card.ID, false)
	res := <-done
	if res.IsError || !strings.Contains(res.Content[0].Text, "declined") {
		t.Fatalf("expected phone confirmation card for reversible batch, got %+v", res)
	}

	// 3. Japanese locale + partial noop (1 noop + 1 effective -> single-item card + skipped report).
	hubJa := newBatchTestHub("ja", false,
		assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true},
	)
	sJa := newBatchService(t, hubJa, store)
	done = make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, sJa, "c1", map[string]any{
			"changes": []map[string]any{
				{"action": "set", "key": "assistant.orchestration_policy", "value": "guided"}, // already guided (noop)
				{"action": "set", "key": "assistant.max_rework_rounds", "value": 3},
				{"action": "set", "key": "assistant.leader_acceptance_prompt", "value": "CIを確認してください。"},
			},
		})
	}()
	card = awaitBatchCard(t, hubJa)
	if !strings.HasPrefix(card.Summary, "2 件の設定を一括変更します：") {
		t.Fatalf("ja batch header missing:\n%s", card.Summary)
	}
	answerCard(t, ctx, sJa, card.ID, true)
	res = <-done
	if res.IsError || !strings.Contains(res.Content[0].Text, "Unchanged (skipped):") {
		t.Fatalf("partial noop batch result = %+v", res)
	}

	// 4. All-noop batch emits 0 cards; the retired model_led is guided, a no-op here, never a hard error.
	noopRes := callSettingsTool(ctx, sJa, "c1", map[string]any{
		"changes": []map[string]any{
			{"action": "set", "key": "assistant.orchestration_policy", "value": "model_led"},
			{"action": "set", "key": "assistant.max_rework_rounds", "value": 3},
		},
	})
	if noopRes.IsError || hubJa.pendingCardCount() != 0 || !strings.Contains(noopRes.Content[0].Text, "No settings changed") {
		t.Fatalf("all-noop batch = %+v cards=%d", noopRes, hubJa.pendingCardCount())
	}
}

func TestPersonaSettingsBatchDurableApprovalAndSingleKeyCompat(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	hub := newBatchTestHub("en", false,
		assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true},
		assistant.Device{ID: "box", Name: "Work Box", Home: "/srv/dev", Online: true, Reachable: true},
	)
	hub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "c1", Assistant: true}}
	s := newBatchService(t, hub, store)

	// Start batch approval so a durable prepared approval is saved.
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "c1", map[string]any{
			"changes": []map[string]any{
				{"action": "set", "key": "assistant.readonly_mode", "value": "prompt"},
				{"action": "add", "key": "tasks.trust", "value": map[string]any{"machine": "box", "directory": "~/app"}},
			},
		})
	}()
	card := awaitBatchCard(t, hub)

	// Verify durable envelope was persisted.
	state, _, _, _, found, err := store.GetPreparedApproval(ctx, card.ID)
	if err != nil || !found || state != db.PreparedApprovalPending {
		t.Fatalf("durable batch approval not saved: found=%v state=%q err=%v", found, state, err)
	}
	answerCard(t, ctx, s, card.ID, true)
	res := <-done
	if res.IsError {
		t.Fatalf("durable batch approval failed: %+v", res)
	}
	if stateAfter, _, _, _, _, _ := store.GetPreparedApproval(ctx, card.ID); stateAfter != db.PreparedApprovalCompleted {
		t.Fatalf("durable batch approval final state = %q, want %q", stateAfter, db.PreparedApprovalCompleted)
	}
	if got := callSettingsTool(ctx, s, "c1", map[string]any{"action": "get", "key": "assistant.readonly_mode"}); got.Content[0].Text != "prompt" {
		t.Fatalf("durable batch did not apply readonly_mode: %+v", got)
	}
	if got := readStoredTrust(t, store.MemStore); !slices.Equal(got, []string{"box|/srv/dev/app|edit"}) {
		t.Fatalf("durable batch did not apply tasks.trust: %v", got)
	}

	// Single-key backward compatibility remains intact.
	doneSingle := make(chan proto.ToolResult, 1)
	go func() {
		doneSingle <- callSettingsTool(ctx, s, "c1", map[string]any{
			"action": "set",
			"key":    "assistant.readonly_mode",
			"value":  "sandbox",
		})
	}()
	singleCard := awaitBatchCard(t, hub)
	answerCard(t, ctx, s, singleCard.ID, true)
	singleRes := <-doneSingle
	if singleRes.IsError {
		t.Fatalf("single-key set failed: %+v", singleRes)
	}
	if got := callSettingsTool(ctx, s, "c1", map[string]any{"action": "get", "key": "assistant.readonly_mode"}); got.Content[0].Text != "sandbox" {
		t.Fatalf("single-key set did not apply: %+v", got)
	}

	// owner_action_prepare rejects nested persona_settings batch calls cleanly.
	if err := store.PutSetting(ctx, "assistant", map[string]any{"owner_reply_approval": true}); err != nil {
		t.Fatal(err)
	}
	nestedArgs, _ := json.Marshal(map[string]any{
		"items": []map[string]any{
			{
				"tool": "persona_settings",
				"input": map[string]any{
					"action": "batch",
					"changes": []map[string]any{
						{"action": "set", "key": "assistant.readonly_mode", "value": "prompt"},
					},
				},
			},
		},
	})
	nestedRes := s.Tool(ctx, assistant.ToolCall{
		Name:      "owner_action_prepare",
		MachineID: "server",
		SessionID: "c1",
		Arguments: nestedArgs,
	})
	if !nestedRes.IsError || hub.pendingCardCount() != 0 {
		t.Fatalf("expected owner_action_prepare to reject nested batch call, got %+v cards=%d", nestedRes, hub.pendingCardCount())
	}
}

func TestPersonaSettingsBatchBindingsAgentNewAndMultiTierAtomicApply(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	hub := newBatchTestHub("en", false, assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true})
	hub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "sess_1", Assistant: true}}
	s := newBatchService(t, hub, store)

	seed := func() {
		t.Helper()
		for k, v := range map[string]any{
			models.LaunchersManagedKey: []models.StoredLauncher{
				{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Kind: "launcher", Agent: "claude", Model: "gw_default"}},
				{ManagedLauncher: proto.ManagedLauncher{Name: "gem", Kind: "launcher", Agent: "agy", Model: "gem_default"}},
			},
			models.ModelProfilesKey: models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{
				{ID: "performance", Name: "Performance",
					Purposes: map[string]assistantwire.ModelBinding{"assistant": {Provider: "launcher.gw", Model: "old_chat"}, "agent.new": {Provider: "launcher.gw", Model: "old_agent"}},
					Tiers:    map[string]models.ModelTier{"core": {Launcher: "gw", Model: "old_core", Aliases: []string{"strong"}}, "dev": {Launcher: "gw", Model: "old_coding", Aliases: []string{"standard"}}}},
				{ID: "economy", Name: "Economy",
					Purposes: map[string]assistantwire.ModelBinding{"agent.new": {Provider: "launcher.gw", Model: "eco_agent"}},
					Tiers:    map[string]models.ModelTier{"core": {Launcher: "gw", Model: "eco_core", Aliases: []string{"strong"}}, "dev": {Launcher: "gw", Model: "eco_coding", Aliases: []string{"standard"}}}},
			}},
			models.ModelProfileStateKey: models.ModelProfileState{Active: "performance"},
		} {
			if err := store.PutSetting(ctx, k, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	readProfiles := func() models.ModelProfiles {
		t.Helper()
		var ps models.ModelProfiles
		if ok, err := store.Setting(ctx, models.ModelProfilesKey, &ps); err != nil || !ok {
			t.Fatalf("read profiles: ok=%v err=%v", ok, err)
		}
		return ps
	}
	tierSet := func(tier, model string, profiles ...string) map[string]any {
		v := map[string]any{"tier": tier, "launcher": "gem", "model": model}
		if len(profiles) > 0 {
			v["profiles"] = profiles
		}
		return map[string]any{"action": "set", "key": "model_profiles.tiers", "value": v}
	}
	runBatchApproved := func(changes []map[string]any, checkCard func(proto.Interaction), expectEnded ...bool) proto.ToolResult {
		t.Helper()
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- callSettingsTool(ctx, s, "sess_1", map[string]any{"action": "batch", "changes": changes})
		}()
		card := awaitBatchCard(t, hub)
		if checkCard != nil {
			checkCard(card)
		}
		if slices.Contains(expectEnded, true) {
			answerCardExpectEnded(t, ctx, s, card.ID, true)
		} else {
			answerCard(t, ctx, s, card.ID, true)
		}
		return <-done
	}

	// 1. Symmetric get + combined batch: model_profiles.bindings (agent.new) + merged core/dev tiers.
	seed()
	if got := callSettingsTool(ctx, s, "sess_1", map[string]any{"action": "get", "key": "model_profiles.bindings"}); got.IsError || !strings.Contains(got.Content[0].Text, `"agent.new"`) {
		t.Fatalf("get bindings=%+v", got)
	}
	res := runBatchApproved([]map[string]any{
		{"action": "set", "key": "model_profiles.bindings", "value": map[string]any{
			"profile":  "performance",
			"purposes": map[string]any{"assistant": map[string]any{"provider": "launcher.gem", "model": "gem_core"}, "agent.new": map[string]any{"provider": "launcher.gem", "model": "gem_coding", "effort": "high"}},
		}},
		tierSet("core", "gem_core", "performance"),
		tierSet("dev", "gem_coding", "performance"),
	}, func(card proto.Interaction) {
		for _, want := range []string{"purposes.agent.new", "gem_core", "gem_coding", "Performance · core", "Performance · dev"} {
			if !strings.Contains(card.Summary, want) {
				t.Errorf("card missing %q", want)
			}
		}
		var ti struct {
			Action       string                                    `json:"action"`
			Count        int                                       `json:"count"`
			SettingsDiff struct{ Groups []struct{ Title string } } `json:"settings_diff"`
		}
		if err := json.Unmarshal(card.ToolInput, &ti); err != nil || ti.Action != "batch" || ti.Count != 2 {
			t.Fatalf("tool_input=(%+v,%v)", ti, err)
		}
		var titles []string
		for _, g := range ti.SettingsDiff.Groups {
			titles = append(titles, g.Title)
		}
		for _, want := range []string{"Performance · agent.new", "Performance · core", "Performance · dev"} {
			if !slices.Contains(titles, want) {
				t.Errorf("diff groups %v missing %q", titles, want)
			}
		}
	})
	if res.IsError || hub.pendingCardCount() != 0 {
		t.Fatalf("batch=%+v cards=%d", res, hub.pendingCardCount())
	}
	if ps := readProfiles(); ps.Revision != 3 || ps.Profiles[0].Purposes["agent.new"] != (assistantwire.ModelBinding{Provider: "launcher.gem", Model: "gem_coding", Effort: "high"}) ||
		ps.Profiles[0].Tiers["core"].Model != "gem_core" || ps.Profiles[0].Tiers["dev"].Model != "gem_coding" {
		t.Fatalf("saved rev=%d perf=%+v", ps.Revision, ps.Profiles[0])
	}

	// 2. Tiers before bindings + cross-profile disjoint tiers (RestoreArgs shape).
	seed()
	if res = runBatchApproved([]map[string]any{
		tierSet("dev", "perf_alt", "performance"),
		tierSet("dev", "eco_alt", "economy"),
		{"action": "set", "key": "model_profiles.bindings", "value": map[string]any{"profile": "performance", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gem", "model": "perf_alt"}}}},
	}, nil); res.IsError {
		t.Fatalf("tiers-before-bindings=%+v", res)
	}
	if ps := readProfiles(); ps.Revision != 3 || ps.Profiles[0].Tiers["dev"].Model != "perf_alt" || ps.Profiles[1].Tiers["dev"].Model != "eco_alt" || ps.Profiles[0].Purposes["agent.new"].Model != "perf_alt" {
		t.Fatalf("reverse-order rev=%d perf=%+v eco=%+v", ps.Revision, ps.Profiles[0], ps.Profiles[1])
	}

	// 3. Conflicting same (profile, tier) edits (direct & alias) emit 0 cards and 0 writes.
	seed()
	for _, changes := range [][]map[string]any{
		{tierSet("core", "model_a"), tierSet("core", "model_b")},
		{tierSet("dev", "model_a", "performance"), tierSet("standard", "model_b", "performance")},
	} {
		if bad := callSettingsTool(ctx, s, "sess_1", map[string]any{"action": "batch", "changes": changes}); !bad.IsError || !strings.Contains(bad.Content[0].Text, "conflicts with an earlier change") || hub.pendingCardCount() != 0 || readProfiles().Revision != 1 {
			t.Fatalf("bad=%+v cards=%d rev=%d", bad, hub.pendingCardCount(), readProfiles().Revision)
		}
	}

	// 4. Stale concurrent edit while multi-tier card waits leaves all tiers unchanged.
	res = runBatchApproved([]map[string]any{tierSet("core", "race_core", "performance"), tierSet("dev", "race_coding", "performance")}, func(proto.Interaction) {
		cur := readProfiles()
		cur.Revision++
		cur.Profiles[0].Description = "edited concurrently"
		if err := store.PutSetting(ctx, models.ModelProfilesKey, cur); err != nil {
			t.Fatal(err)
		}
	}, true)
	if res.IsError || !strings.Contains(res.Content[0].Text, "fresh approval") {
		t.Fatalf("stale=%+v", res)
	}
	if cur := readProfiles(); cur.Profiles[0].Tiers["core"].Model != "old_core" || cur.Profiles[0].Tiers["dev"].Model != "old_coding" {
		t.Fatalf("stale write=%+v", cur.Profiles[0].Tiers)
	}
}

func TestPersonaSettingsBatchNotes(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprintf("stale=%v", stale), func(t *testing.T) {
			ctx := t.Context()
			st := &platformtest.MemStore{}
			h := newBatchTestHub("en", false, assistant.Device{ID: "server", Online: true})
			s := newBatchService(t, h, st)
			done := make(chan proto.ToolResult, 1)
			go func() {
				done <- callSettingsTool(ctx, s, "c1", json.RawMessage(`{"action":"batch","changes":[
				{"action":"set","key":"assistant.notes","value":"  new notes  "},
				{"action":"set","key":"assistant.readonly_mode","value":"prompt"}]}`))
			}()
			var card proto.Interaction
			select {
			case card = <-h.cards:
			case got := <-done:
				t.Fatalf("expected approval, got %s", toolResultText(got))
			case <-time.After(5 * time.Second):
				t.Fatal("missing approval")
			}
			if stale {
				if err := st.PutSetting(ctx, "assistant", map[string]string{"notes": "concurrent"}); err != nil {
					t.Fatal(err)
				}
			}
			if stale {
				answerCardExpectEnded(t, ctx, s, card.ID, true)
			} else {
				answerCard(t, ctx, s, card.ID, true)
			}
			got := <-done
			var saved assistant.Settings
			revs, err := st.SettingsWithRevisions(ctx, map[string]any{"assistant": &saved})
			wantNotes, wantMode, wantText := "new notes", "prompt", "Applied 2 setting changes"
			if stale {
				wantNotes, wantMode, wantText = "concurrent", "", "fresh approval"
			}
			if err != nil || revs["assistant"] != 1 || saved.Notes == nil || *saved.Notes != wantNotes || saved.ReadonlyMode != wantMode || !strings.Contains(toolResultText(got), wantText) {
				t.Fatalf("notes=%v mode=%q revs=%v err=%v result=%s", saved.Notes, saved.ReadonlyMode, revs, err, toolResultText(got))
			}
		})
	}
}

func TestPersonaSettingsBatchChatRelay(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict=%v", conflict), func(t *testing.T) {
			ctx := t.Context()
			st := &menuMCPStore{labsTestStore: &labsTestStore{durableBatchMemStore: newDurableBatchMemStore()}}
			on := true
			profile := assistant.Settings{ChatReplyRelay: &on, PinnedDirectionsMigrated: true}
			if err := st.PutSettings(ctx, map[string]any{"assistant": profile, "assistant.relay": json.RawMessage(`{"queue":{"target":[{"tool":"chat_reply"},{"tool":"conversation_send"}]}}`)}); err != nil {
				t.Fatal(err)
			}
			h := newBatchTestHub("en", false, assistant.Device{ID: "server", Online: true})
			s := newBatchService(t, h, st)
			done := make(chan proto.ToolResult, 1)
			go func() {
				done <- callSettingsTool(ctx, s, "c1", json.RawMessage(`{"action":"batch","changes":[
				{"action":"set","key":"assistant.chat_reply_relay","value":false},
				{"action":"set","key":"assistant.readonly_mode","value":"prompt"}]}`))
			}()
			card := awaitBatchCard(t, h)
			if conflict {
				st.beforeCAS = func() {
					if err := st.PutSetting(ctx, "assistant", profile); err != nil {
						t.Error(err)
					}
				}
			}
			if conflict {
				answerCardExpectEnded(t, ctx, s, card.ID, true)
			} else {
				answerCard(t, ctx, s, card.ID, true)
			}
			got := <-done
			var relay struct {
				Queue map[string][]struct{ Tool string }
			}
			if _, err := st.Setting(ctx, "assistant.relay", &relay); err != nil {
				t.Fatal(err)
			}
			var tools []string
			for _, msg := range relay.Queue["target"] {
				tools = append(tools, msg.Tool)
			}
			want, wantText := []string{"conversation_send"}, "Applied 2 setting changes"
			if conflict {
				want, wantText = []string{"chat_reply", "conversation_send"}, "fresh approval"
			}
			if !slices.Equal(tools, want) || !strings.Contains(toolResultText(got), wantText) {
				t.Fatalf("queue=%v result=%s", tools, toolResultText(got))
			}
		})
	}
}
