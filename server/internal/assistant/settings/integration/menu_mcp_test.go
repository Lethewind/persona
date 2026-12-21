package integration_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	menuKey   = "labs.main_context_menu"
	menuSet   = `{"action":"set","key":"labs.main_context_menu","value":true}`
	fontSet   = `{"action":"set","key":"web.fonts.sans","value":{"preset":"inter"}}`
	menuBatch = `{"action":"batch","changes":[` + fontSet + `,` + menuSet + `]}`
)

type menuMCPStore struct {
	*labsTestStore
	writes, fences atomic.Int32
	beforeCAS      func()
	loseReply      bool
}

func (st *menuMCPStore) SettingWithRevision(ctx context.Context, key string, dst any) (int64, bool, error) {
	revs, err := st.SettingsWithRevisions(ctx, map[string]any{key: dst})
	return revs[key], revs[key] != 0, err
}

func (st *menuMCPStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	_, profile := values[settings.ProfileKey]
	if _, checked := expected[settings.ProfileKey]; checked {
		if profile {
			st.writes.Add(1)
			if st.beforeCAS != nil {
				st.beforeCAS()
			}
		} else {
			st.fences.Add(1)
		}
	}
	revs, saved, err := st.MemStore.CompareSettingsRevisions(ctx, expected, values)
	if profile && saved && st.loseReply {
		return nil, false, io.ErrUnexpectedEOF
	}
	return revs, saved, err
}

type menuMCPHub struct {
	*fleetTestHub
	events, snapshots atomic.Int32
	onSettings        func()
}

func (h *menuMCPHub) Broadcast(_ context.Context, b assistant.Broadcast) {
	var event w.SettingsChangedEvent
	if json.Unmarshal(b.Message, &event) == nil && event.Type == w.SettingsChangedEventType {
		h.events.Add(1)
		if h.onSettings != nil {
			h.onSettings()
		}
	}
}

func (h *menuMCPHub) Snapshot(ctx context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.snapshots.Add(1)
	return h.batchTestHub.Snapshot(ctx, snap)
}

type menuDevices struct{ *fleetTestDevices }

func (menuDevices) SetAttention(link.Attention) {}

func newMenuManager(t *testing.T, store assistant.Store, restart bool) (*assistant.Service, *menuMCPHub) {
	t.Helper()
	h := &menuMCPHub{fleetTestHub: newFleetTestHub(false, assistant.Device{ID: "server", Online: true, Reachable: true})}
	h.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true}}
	opts := assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: safeBatchLogf(t)}
	if restart {
		opts.Devices = menuDevices{&fleetTestDevices{hub: h.fleetTestHub}}
	}
	return assistant.New(opts), h
}

func newMenuMCP(t *testing.T, auto bool) (*assistant.Service, *menuMCPHub, *menuMCPStore) {
	t.Helper()
	st := &menuMCPStore{labsTestStore: &labsTestStore{durableBatchMemStore: newDurableBatchMemStore()}}
	g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, AutoApproveReversibleSettings: &auto})
	if auto {
		seedGuidedOwner(t, st, "conv1")
	}
	s, h := newMenuManager(t, st, false)
	return s, h, st
}

func (st *menuMCPStore) check(t *testing.T, h *menuMCPHub, writes, events int32, revision int64, want w.LabChoice) {
	t.Helper()
	var saved assistant.Settings
	rev, _, err := st.SettingWithRevision(t.Context(), settings.ProfileKey, &saved)
	t.Logf("profile revision=%d conditional writes=%d events=%d snapshots=%d", rev, st.writes.Load(), h.events.Load(), h.snapshots.Load())
	if err != nil || rev != revision || saved.MainContextMenu != want || st.writes.Load() != writes || h.events.Load() != events || h.snapshots.Load() != 0 {
		t.Fatalf("menu=%v, want %v with %d writes and %d events at revision %d, err=%v", saved.MainContextMenu, want, writes, events, revision, err)
	}
}

func pendingMenu(t *testing.T, ctx context.Context, s *assistant.Service, h *menuMCPHub, args string) (proto.Interaction, <-chan proto.ToolResult) {
	t.Helper()
	done := make(chan proto.ToolResult, 1)
	go func() { done <- callSettingsTool(ctx, s, "conv1", json.RawMessage(args)) }()
	select {
	case card := <-h.cards:
		if !strings.Contains(string(card.ToolInput), menuKey) || !strings.Contains(string(card.ToolInput), `"before":"false"`) || !strings.Contains(string(card.ToolInput), `"after":"true"`) {
			t.Fatalf("missing menu preview: %s", card.ToolInput)
		}
		return card, done
	case got := <-done:
		t.Fatalf("expected approval, got %s", labResultText(got))
	case <-time.After(5 * time.Second):
		t.Fatal("missing approval card")
	}
	return proto.Interaction{}, nil
}

func TestMCPMenuApproval(t *testing.T) {
	for _, tc := range []struct{ name, args string }{
		{"single", menuSet}, {"menu-only batch", `{"changes":[` + menuSet + `]}`}, {"batch", menuBatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h, st := newMenuMCP(t, false)
			ctx := t.Context()
			card, done := pendingMenu(t, ctx, s, h, tc.args)
			st.check(t, h, 0, 0, 1, w.LabUnset)
			answerCard(t, ctx, s, card.ID, true)
			res := <-done
			if res.IsError || !strings.Contains(labResultText(res), "Saved "+menuKey) || len(st.auditRecords()) != 0 {
				t.Fatalf("approved: %s", labResultText(res))
			}
			if tc.args == menuBatch && (!strings.Contains(labResultText(res), "2. Saved") || !strings.Contains(string(card.ToolInput), "web.fonts.sans")) {
				t.Fatalf("batch order: %s, %s", card.ToolInput, labResultText(res))
			}
			st.check(t, h, 1, 1, 2, w.LabOn)
			if got := callSettingsTool(ctx, s, "conv1", json.RawMessage(tc.args)); got.IsError || !strings.Contains(labResultText(got), "unchanged") {
				t.Fatalf("repeat: %s", labResultText(got))
			}
			st.check(t, h, 1, 1, 2, w.LabOn)
		})
	}
}

func TestMCPMenuReentrantNotification(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		s, h, st := newMenuMCP(t, automatic)
		h.onSettings = func() {
			// Re-enter the same profile writer. Its expectation requires the committed choice.
			out := labsProfileRequest(t, s, "PATCH", w.AssistantID, "full", `{"main_context_menu":true,"expected_ui_labs":{"main_context_menu":true}}`)
			if out.Code != 200 {
				t.Errorf("re-entry status %d: %s", out.Code, out.Body)
			}
		}
		ctx := t.Context()
		if automatic {
			if got := callLabSetting(ctx, s, "set", menuKey, "true"); got.IsError {
				t.Fatal(labResultText(got))
			}
		} else {
			card, done := pendingMenu(t, ctx, s, h, menuSet)
			answerCard(t, ctx, s, card.ID, true)
			if got := <-done; got.IsError {
				t.Fatal(labResultText(got))
			}
		}
		st.check(t, h, 1, 1, 2, w.LabOn)
	}
}

func TestMCPMenuStaleApproval(t *testing.T) {
	for _, args := range []string{menuSet, menuBatch} {
		s, h, st := newMenuMCP(t, false)
		card, done := pendingMenu(t, t.Context(), s, h, args)
		// Changing only the saved source leaves the visible preview identical.
		var writes int32
		if args == menuBatch {
			// A peer edit leaves a fresh but outdated profile in the local cache.
			g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, UILabs: w.UILabs{MainContextMenu: w.LabOff}})
		} else {
			// The approval waiter must leave the local writer available.
			out := labsProfileRequest(t, s, "PATCH", w.AssistantID, "full", `{"main_context_menu":false}`)
			if out.Code != 200 {
				t.Fatalf("concurrent edit: %s", out.Body)
			}
			writes = 1
		}
		answerCardExpectEnded(t, t.Context(), s, card.ID, true)
		if got := <-done; !strings.Contains(labResultText(got), "fresh approval") {
			t.Fatalf("stale approval: %s", labResultText(got))
		}
		if ok, err := st.Setting(t.Context(), "web.fonts.sans", new(json.RawMessage)); err != nil || ok {
			t.Fatal("stale batch applied its first item")
		}
		st.check(t, h, writes, writes, 2, w.LabOff)
	}
}

func TestMCPMenuAutomaticAndUndo(t *testing.T) {
	s, h, st := newMenuMCP(t, true)
	ctx := t.Context()
	if got := callLabSetting(ctx, s, "set", menuKey, "false"); got.IsError {
		t.Fatal(labResultText(got))
	}
	st.check(t, h, 1, 1, 2, w.LabOff)
	if got := callLabSetting(ctx, s, "set", menuKey, "false"); got.IsError || !strings.Contains(labResultText(got), "unchanged") {
		t.Fatal(labResultText(got))
	}
	st.check(t, h, 1, 1, 2, w.LabOff)
	records := st.auditRecords()
	if len(records) != 1 {
		t.Fatalf("audits=%d", len(records))
	}
	requireReversibleOutcome(t, records[0], "saved")
	restore := requireReversibleRestore(t, records[0])
	if restore.Arguments.Key != menuKey || string(restore.Arguments.Value) != "null" {
		t.Fatalf("restore=%+v", restore)
	}
	if got := callSettingsTool(ctx, s, "conv1", restore.Arguments); got.IsError {
		t.Fatal(labResultText(got))
	}
	st.check(t, h, 2, 2, 3, w.LabUnset)
	records = st.auditRecords()
	if len(records) != 2 || h.pendingCardCount() != 0 {
		t.Fatalf("audits=%d cards=%d", len(records), h.pendingCardCount())
	}
	requireReversibleOutcome(t, records[1], "saved")
	if got := string(requireReversibleRestore(t, records[1]).Arguments.Value); got != "false" {
		t.Fatalf("restore lost explicit off: %s", got)
	}
}

func TestMCPMenuAutomaticRecheck(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		choice  w.LabChoice
	}{
		{"disabled", false, w.LabUnset}, {"explicit off", true, w.LabOff}, {"already on", true, w.LabOn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h, st := newMenuMCP(t, true)
			st.resolvedInsertStarted, st.resolvedInsertGate = make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan proto.ToolResult, 1)
			go func() { done <- callLabSetting(ctx, s, "set", menuKey, "true") }()
			select {
			case <-st.resolvedInsertStarted:
			case <-ctx.Done():
				t.Fatal("missing audit")
			}
			// Another writer changed the row without refreshing this manager's cache.
			g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, AutoApproveReversibleSettings: &tc.enabled, UILabs: w.UILabs{MainContextMenu: tc.choice}})
			close(st.resolvedInsertGate)
			if got := <-done; !got.IsError || !strings.Contains(labResultText(got), "stale") {
				t.Fatal(labResultText(got))
			}
			st.check(t, h, 0, 0, 2, tc.choice)
			requireReversibleOutcome(t, st.auditRecords()[0], "not_saved")
		})
	}
}

func TestMCPMenuAutomaticLostReply(t *testing.T) {
	s, h, st := newMenuMCP(t, true)
	st.loseReply = true
	got := callLabSetting(t.Context(), s, "set", menuKey, "true")
	if !got.IsError || !strings.Contains(labResultText(got), settings.ErrCommitUnknown.Error()) {
		t.Fatal(labResultText(got))
	}
	st.check(t, h, 1, 0, 2, w.LabOn)
	got = callLabSetting(t.Context(), s, "get", menuKey, "null")
	if got.IsError || !strings.Contains(labResultText(got), "Current: true") || st.fences.Load() != 1 {
		t.Fatalf("read: %s, fences=%d", labResultText(got), st.fences.Load())
	}
	st.check(t, h, 1, 0, 2, w.LabOn)
	records := st.auditRecords()
	if len(records) != 1 {
		t.Fatalf("audit replayed: %d", len(records))
	}
	requireReversibleOutcome(t, records[0], "attempted")
}

func TestMCPMenuCASConflict(t *testing.T) {
	for _, args := range []string{menuSet, menuBatch} {
		s, h, st := newMenuMCP(t, false)
		card, done := pendingMenu(t, t.Context(), s, h, args)
		st.beforeCAS = func() {
			g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, UILabs: w.UILabs{MainContextMenu: w.LabOff}})
		}
		if args == menuBatch {
			answerCard(t, t.Context(), s, card.ID, true)
		} else {
			answerCardExpectEnded(t, t.Context(), s, card.ID, true)
		}
		res := <-done
		text := labResultText(res)
		if args == menuBatch {
			if !strings.Contains(text, "applied 1 of 2") || strings.Contains(text, "Nothing was applied") || !strings.Contains(g.ReadRow(t, st, "web.fonts.sans").JSON, "inter") {
				t.Fatalf("partial outcome: %s", text)
			}
		} else if !strings.Contains(text, "fresh approval") {
			t.Fatalf("lost comparison: %s", text)
		}
		st.check(t, h, 1, 0, 2, w.LabOff)
	}
}

type menuPGStore struct {
	*repositorystore.Store
	writes, waits atomic.Int32
	beforeWrite   func()
}

func (st *menuPGStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if _, checked := expected[settings.ProfileKey]; checked {
		if values[settings.ProfileKey] != nil {
			st.writes.Add(1)
			if st.beforeWrite != nil {
				st.beforeWrite()
			}
		} else if len(values) == 0 {
			st.waits.Add(1)
		}
	}
	return st.Store.CompareSettingsRevisions(ctx, expected, values)
}

func TestMCPMenuRestartPostgres(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		stale      bool
	}{
		{"single", menuSet, false}, {"batch", menuBatch, false}, {"changed source", menuSet, true}, {"stale batch", menuBatch, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			url := pooltest.Migrated(t, db.ManagerSet, true)
			first, _, _ := pooltest.OpenObserved(t, url)
			initial := repositorystore.New(first)
			g.Put(t, initial, settings.ProfileKey, json.RawMessage(menuProfile))
			s, h := newMenuManager(t, initial, false)
			wait, cancel := context.WithCancel(ctx)
			defer cancel()
			card, done := pendingMenu(t, wait, s, h, tc.args)
			// Lose the old manager's store before releasing its waiter. Only the
			// persistent interaction and prepared envelope survive the restart.
			first.Close()
			cancel()
			<-done
			second, observer, _ := pooltest.OpenObserved(t, url)
			st := &menuPGStore{Store: repositorystore.New(second)}
			if state, _, _, envelope, found, err := st.GetPreparedApproval(ctx, card.ID); err != nil || !found || state != db.PreparedApprovalPending || len(envelope) == 0 {
				t.Fatalf("pending approval: %q, found=%v, err=%v", state, found, err)
			}
			wantState, wantMenu, count := db.PreparedApprovalCompleted, w.LabOn, int32(1)
			if tc.stale {
				g.Put(t, st, settings.ProfileKey, assistant.Settings{PinnedDirectionsMigrated: true, UILabs: w.UILabs{MainContextMenu: w.LabOff}})
				wantState, wantMenu, count = db.PreparedApprovalCancelled, w.LabOff, 0
			}
			restarted, hub := newMenuManager(t, st, true)
			restarted.FleetUp(ctx)
			// FleetUp also broadcasts the initial sidebar under the same event type.
			eventsBefore := hub.events.Load()
			if tc.stale { // the restored apply finds the source changed and applies nothing: the answer is 410 (#35410)
				answerCardExpectEnded(t, ctx, restarted, card.ID, true)
			} else {
				answerCard(t, ctx, restarted, card.ID, true)
			}
			if _, err := restarted.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`)}); err == nil {
				t.Fatal("duplicate approval succeeded")
			}
			state, _, _, _, _, err := st.GetPreparedApproval(ctx, card.ID)
			if err != nil || state != wantState {
				t.Fatalf("final state=%q, err=%v", state, err)
			}
			var revision int64
			var profile assistant.Settings
			if err := observer.QueryRow(ctx, "SELECT revision, value FROM settings WHERE key=$1", settings.ProfileKey).Scan(&revision, &profile); err != nil {
				t.Fatal(err)
			}
			t.Logf("revision=%d writes=%d events=%d snapshots=%d", revision, st.writes.Load(), hub.events.Load()-eventsBefore, hub.snapshots.Load())
			if revision != 2 || profile.MainContextMenu != wantMenu || st.writes.Load() != count || hub.events.Load()-eventsBefore != count || hub.snapshots.Load() != 0 {
				t.Fatalf("restored menu=%v, want %v", profile.MainContextMenu, wantMenu)
			}
			if saved, err := st.Setting(ctx, "web.fonts.sans", new(json.RawMessage)); err != nil || saved != (tc.args == menuBatch && !tc.stale) {
				t.Fatalf("font saved=%t, err=%v", saved, err)
			}
		})
	}
}
