package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

type trustSettingsTestHub struct {
	mu       sync.Mutex
	devices  []assistant.Device
	sessions map[string][]proto.Session
	cards    chan proto.Interaction
	seenCard map[string]bool
}

func newTrustSettingsTestHub(devices ...assistant.Device) *trustSettingsTestHub {
	return &trustSettingsTestHub{
		devices:  devices,
		sessions: map[string][]proto.Session{},
		cards:    make(chan proto.Interaction, 16),
		seenCard: map[string]bool{},
	}
}

func (*trustSettingsTestHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:     "owner",
		Locale:    "en",
		Assistant: assistant.Placement{MachineID: "server"},
	}, nil
}

func (h *trustSettingsTestHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		raw, err := json.Marshal(map[string]any{"devices": h.devices, "complete": true})
		return raw, err
	case assistant.DeviceSessionsList:
		raw, err := json.Marshal(map[string]any{"sessions": h.sessions[call.Device]})
		return raw, err
	case assistant.DeviceSessionGet:
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == args.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*trustSettingsTestHub) CredentialRevoked(context.Context, string) (bool, error) {
	return false, nil
}
func (*trustSettingsTestHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*trustSettingsTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*trustSettingsTestHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*trustSettingsTestHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*trustSettingsTestHub) Tell(string, any) error                                   { return nil }

func (h *trustSettingsTestHub) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ix := range snap.Interactions {
		if ix.ID != "" && !h.seenCard[ix.ID] {
			h.seenCard[ix.ID] = true
			select {
			case h.cards <- ix:
			default:
			}
		}
	}
	return assistant.SnapshotResult{}, nil
}

func (h *trustSettingsTestHub) pendingCardCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.cards)
}

func readStoredTrust(t *testing.T, st *platformtest.MemStore) []string {
	t.Helper()
	var keys []string
	if _, err := st.Setting(t.Context(), "tasks.trust", &keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestTaskTrustRemoveOfflineAndOnlineBoundaries(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	seed := []string{
		"retired-node|/srv/work/app|edit",
		"retired-node|/srv/work/app/sub|edit",
		"retired-node|/srv/work/app|read",
		"retired-node|~/work/notes|edit",
		`win-retired|C:\Projects\Demo|edit`,
		"offline-reg|~/repos/svc|edit",
	}
	if err := store.PutSetting(ctx, "tasks.trust", seed); err != nil {
		t.Fatal(err)
	}
	hub := newTrustSettingsTestHub(
		assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true},
		assistant.Device{ID: "box", Name: "Work Box", Home: "/srv/dev", HomeReal: "/mnt/srv/dev", Online: true, Reachable: true},
		assistant.Device{ID: "offline-reg", Name: "Offline Laptop", SSHHost: "off-laptop", Online: false, Reachable: false},
	)
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})

	callTrust := func(action, value string) (string, bool) {
		r := s.Tool(ctx, assistant.ToolCall{
			Name:      "persona_settings",
			MachineID: "server",
			SessionID: "c1",
			Arguments: json.RawMessage(`{"action":"` + action + `","key":"tasks.trust","value":` + value + `}`),
		})
		return r.Content[0].Text, r.IsError
	}
	approveNext := func(wantSummaryPrefix string) {
		t.Helper()
		testkit.Go(t, func() {
			select {
			case card := <-hub.cards:
				if wantSummaryPrefix != "" && !strings.HasPrefix(card.Summary, wantSummaryPrefix) {
					t.Errorf("card summary = %q, want prefix %q", card.Summary, wantSummaryPrefix)
				}
				allow := true
				raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
				if _, err := s.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
					t.Errorf("answer card %s: %v", card.ID, err)
				}
			case <-time.After(5 * time.Second):
				t.Error("timed out waiting for approval card")
			}
		})
	}

	en := i18n.En

	// 1. Removing a decommissioned machine's exact POSIX directory succeeds after owner approval
	//    and leaves child directory and read-access entries untouched.
	approveNext(i18n.T(en, "assistant-settings_tool.change_task_trust_remove_edit",
		i18n.Args{"machine": "retired-node", "directory": "/srv/work/app"}))
	if out, isErr := callTrust("remove", `{"machine":"RETIRED-NODE","directory":"/srv/work/app/"}`); isErr || !strings.Contains(out, "Forgotten") {
		t.Fatalf("offline exact POSIX remove failed: out=%q isErr=%v", out, isErr)
	}
	got := readStoredTrust(t, store)
	if slices.Contains(got, "retired-node|/srv/work/app|edit") {
		t.Fatalf("removed entry still present: %v", got)
	}
	for _, keep := range []string{"retired-node|/srv/work/app/sub|edit", "retired-node|/srv/work/app|read"} {
		if !slices.Contains(got, keep) {
			t.Fatalf("unrelated entry %q was deleted: %v", keep, got)
		}
	}

	// 2. Removing a decommissioned machine's ~/... entry and Windows drive entry succeed.
	approveNext(i18n.T(en, "assistant-settings_tool.change_task_trust_remove_edit",
		i18n.Args{"machine": "retired-node", "directory": "~/work/notes"}))
	if out, isErr := callTrust("remove", `{"machine":"retired-node","directory":"~/work/notes/"}`); isErr || !strings.Contains(out, "Forgotten") {
		t.Fatalf("offline tilde remove failed: out=%q isErr=%v", out, isErr)
	}
	approveNext(i18n.T(en, "assistant-settings_tool.change_task_trust_remove_edit",
		i18n.Args{"machine": "win-retired", "directory": `C:\projects\demo`}))
	if out, isErr := callTrust("remove", `{"machine":"win-retired","directory":"c:/projects/demo/"}`); isErr || !strings.Contains(out, "Forgotten") {
		t.Fatalf("offline windows remove failed: out=%q isErr=%v", out, isErr)
	}

	// 3. Removing an offline registered machine's ~/... entry by display Name alias succeeds even with Home == "".
	approveNext(i18n.T(en, "assistant-settings_tool.change_task_trust_remove_edit",
		i18n.Args{"machine": "Offline Laptop", "directory": "~/repos/svc"}))
	if out, isErr := callTrust("remove", `{"machine":"Offline Laptop","directory":"~/repos/svc"}`); isErr || !strings.Contains(out, "Forgotten") {
		t.Fatalf("offline registered alias remove failed: out=%q isErr=%v", out, isErr)
	}

	// 4. Negative remove cases: non-existent machine, non-existent dir, parent dir, wrong access all error with no card.
	for _, bad := range []string{
		`{"machine":"never-existed","directory":"/srv/work/app"}`,
		`{"machine":"retired-node","directory":"/srv/work/missing"}`,
		`{"machine":"retired-node","directory":"/srv/work"}`,
		`{"machine":"retired-node","directory":"/srv/work/app/sub","access":"read"}`,
		`{"machine":"","directory":"/srv/work/app"}`,
	} {
		if out, isErr := callTrust("remove", bad); !isErr || hub.pendingCardCount() != 0 {
			t.Fatalf("remove %s: expected error and no card, got out=%q isErr=%v cards=%d", bad, out, isErr, hub.pendingCardCount())
		}
	}

	// 5. add still rejects unknown/decommissioned machines (even with residual entries!) and broad paths.
	for _, bad := range []string{
		`{"machine":"retired-node","directory":"/srv/work/new"}`,
		`{"machine":"never-existed","directory":"/srv/work/new"}`,
		`{"machine":"","directory":"/srv/work/new"}`,
		`{"machine":"box","directory":"/"}`,
		`{"machine":"box","directory":"/srv"}`,
		`{"machine":"box","directory":"~"}`,
		`{"machine":"box","directory":"/mnt/srv/dev"}`,
		`{"machine":"box","directory":"relative/dir"}`,
	} {
		if out, isErr := callTrust("add", bad); !isErr || hub.pendingCardCount() != 0 {
			t.Fatalf("add %s: expected error and no card, got out=%q isErr=%v cards=%d", bad, out, isErr, hub.pendingCardCount())
		}
	}

	// 6. Online machine normal add and remove remain unaffected.
	approveNext(i18n.T(en, "assistant-settings_tool.change_task_trust_add_edit",
		i18n.Args{"machine": "Work Box", "directory": "/srv/dev/projects/demo"}))
	if out, isErr := callTrust("add", `{"machine":"Work Box","directory":"~/projects/demo/"}`); isErr || !strings.Contains(out, "Remembered") {
		t.Fatalf("online add failed: out=%q isErr=%v", out, isErr)
	}
	if !slices.Contains(readStoredTrust(t, store), "box|/srv/dev/projects/demo|edit") {
		t.Fatalf("online add missing from store: %v", readStoredTrust(t, store))
	}
	approveNext(i18n.T(en, "assistant-settings_tool.change_task_trust_remove_edit",
		i18n.Args{"machine": "Work Box", "directory": "/srv/dev/projects/demo"}))
	if out, isErr := callTrust("remove", `{"machine":"box","directory":"/mnt/srv/dev/projects/demo"}`); isErr || !strings.Contains(out, "Forgotten") {
		t.Fatalf("online remove failed: out=%q isErr=%v", out, isErr)
	}
	if out, isErr := callTrust("remove", `{"machine":"box","directory":"/srv/dev/projects/demo"}`); isErr || !strings.Contains(out, "Not remembered") || hub.pendingCardCount() != 0 {
		t.Fatalf("online remove absent entry: out=%q isErr=%v cards=%d", out, isErr, hub.pendingCardCount())
	}
}

// The leader acceptance guidance the retired model_led tier rendered is the autonomous tier's now.
func TestAutonomousLeaderAcceptancePromptDispatchedViaService(t *testing.T) {
	ctx := t.Context()
	const guidance = "Inspect merged PRs and verify CI evidence before accepting."
	store := &platformtest.MemStore{}
	saveSettings := func(prompt string) {
		t.Helper()
		cfg := map[string]any{
			"main":                     "conv1",
			"leaders":                  []string{"lead1"},
			"orchestration_policy":     "autonomous",
			"leader_acceptance_prompt": prompt,
		}
		if err := store.PutSetting(ctx, "assistant", cfg); err != nil {
			t.Fatal(err)
		}
	}
	saveSettings(guidance)
	if err := store.PutSetting(ctx, "assistant.supervision_roles", map[string]string{
		"6:serverconv1": "main",
		"6:serverlead1": "leader",
	}); err != nil {
		t.Fatal(err)
	}

	hub := newTrustSettingsTestHub(
		assistant.Device{ID: "server", Name: "Server", Home: "/var/server", Online: true, Reachable: true},
	)
	hub.sessions["server"] = []proto.Session{
		{SessionID: "conv1", Assistant: true},
		{SessionID: "lead1", Assistant: true},
	}
	newSvc := func() *assistant.Service {
		return assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return store },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
	}

	sendPolicy := func(s *assistant.Service, sessionID, msgID string) string {
		t.Helper()
		resolved, err := s.SendParams(ctx, assistant.SendParams{
			MachineID: "server",
			SessionID: sessionID,
			Params:    map[string]any{"text": "check status", "client_msg_id": msgID},
		})
		if err != nil {
			t.Fatalf("SendParams(%s): %v", sessionID, err)
		}
		got, _ := resolved["supervision_instructions"].(string)
		return got
	}

	s := newSvc()
	leadPolicy := sendPolicy(s, "lead1", "msg-lead-1")
	if !strings.Contains(leadPolicy, "## Task supervision (autonomous)") || !strings.Contains(leadPolicy, guidance) {
		t.Fatalf("autonomous leader policy missing template header or LeaderAcceptance:\n%s", leadPolicy)
	}
	mainPolicy := sendPolicy(s, "conv1", "msg-main-1")
	if !strings.Contains(mainPolicy, "## Task supervision (autonomous)") || strings.Contains(mainPolicy, guidance) || strings.Contains(mainPolicy, "Apply the owner's guidance") {
		t.Fatalf("autonomous main policy unexpectedly rendered LeaderAcceptance:\n%s", mainPolicy)
	}

	saveSettings("")
	sCleared := newSvc()
	clearedLead := sendPolicy(sCleared, "lead1", "msg-lead-2")
	if !strings.Contains(clearedLead, "## Task supervision (autonomous)") || strings.Contains(clearedLead, guidance) || strings.Contains(clearedLead, "Apply the owner's guidance") {
		t.Fatalf("cleared autonomous leader policy still rendered LeaderAcceptance:\n%s", clearedLead)
	}
}
