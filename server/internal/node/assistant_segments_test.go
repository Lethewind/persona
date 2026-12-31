//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSegmentCheckResolvesDiscoveredShellWrappersAndFailsClosed(t *testing.T) {
	n, _ := runtimeNode(t)
	now := time.Now()

	useTestDiscovery(t)
	tkSetDiscoveryLoaded(true)
	tkSetDiscoveryList([]proto.Launcher{
		{Name: "shell-claude-wrap", Source: "zshrc"},
		{Name: "shell-codex-wrap", Source: "zshrc", Agent: "codex"},
		{Name: "shell-pi-wrap", Source: "zshrc", Agent: "pi"},
	})
	tkSetDiscoveryCodex(map[string][]string{
		"shell-codex-wrap": {"codex", "--profile", "work"},
	})

	probeNames := []string{"shell-claude-wrap", "shell-codex-wrap", "shell-pi-wrap", "shell-cursor-probed", "unregistered-unknown"}
	restoreProbe := map[string]func(){}
	for _, name := range probeNames {
		restoreProbe[name] = mprobe.DefaultLauncherCache.ForTestSet(name, now, &proto.LauncherDetail{Error: "probe failed"})
	}
	restoreCursor := mprobe.DefaultLauncherCache.ForTestSet("shell-cursor-probed", now, &proto.LauncherDetail{Agent: "cursor"})
	t.Cleanup(func() {
		for _, restore := range restoreProbe {
			restore()
		}
		restoreCursor()
	})

	for _, tc := range []struct {
		name       string
		launcher   string
		wantEngine string
		wantPolicy bool
		wantErr    bool
	}{
		{name: "discovered claude shell wrapper with failed probe", launcher: "shell-claude-wrap", wantEngine: "claude", wantPolicy: true},
		{name: "discovered codex shell alias with failed probe", launcher: "shell-codex-wrap", wantEngine: "codex", wantPolicy: true},
		{name: "discovered unsupported agent wrapper stays refused", launcher: "shell-pi-wrap", wantErr: true},
		{name: "probed unsupported agent stays refused", launcher: "shell-cursor-probed", wantErr: true},
		{name: "unrecognized launcher fails closed", launcher: "unregistered-unknown", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := nodeCall(t, n, "assistant.segment.check", map[string]any{"launcher": tc.launcher})
			if tc.wantErr {
				var refused *rpc.Error
				if !errors.As(err, &refused) || refused.Code != "unknown_engine" {
					t.Fatalf("assistant.segment.check(%q) = %s, %v; want unknown_engine", tc.launcher, raw, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("assistant.segment.check(%q): %v", tc.launcher, err)
			}
			var target struct {
				Engine      string `json:"engine"`
				Registered  bool   `json:"registered"`
				Supervision bool   `json:"supervision_policy"`
				Prepare     bool   `json:"prepare"`
			}
			if err := json.Unmarshal(raw, &target); err != nil {
				t.Fatalf("decode target: %s: %v", raw, err)
			}
			if target.Engine != tc.wantEngine || !target.Registered || target.Supervision != tc.wantPolicy || !target.Prepare {
				t.Fatalf("target = %+v, want engine=%q registered=true supervision=%v prepare=true", target, tc.wantEngine, tc.wantPolicy)
			}
		})
	}
}

func TestPreLoadSegmentInputFlushesOnFetchState(t *testing.T) {
	n, hub := runtimeNode(t)
	sid := "pre-load-session"
	var mu sync.Mutex
	var persisted []recordtest.Row
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		if method == "state.load" {
			return map[string]any{
				"sessions": map[string]recordtest.Row{
					sid:  {Launcher: "agy", Cwd: t.TempDir(), SegmentInputs: []string{"segment-once:from-hub"}},
					sidA: {Pane: "w1:p1"}, sidB: {Pane: "w1:p2"},
				},
			}, nil, true
		}
		return nil, nil, false
	}
	recordtest.OnSave(n.state, func(id string, v recordtest.Row) {
		if id != sid {
			return
		}
		mu.Lock()
		persisted = append(persisted, v)
		mu.Unlock()
	})

	// Receipt accepted before state.load returns has no state record yet.
	n.recordSegmentInput(sid, "segment-input:pre-load")
	token := bindReadonlyReport(t, n, "w1:p1", sidC) // a hook came first: the hub's older binding of its pane loses
	if !n.fetchState(t.Context()) {
		t.Fatal("fetchState returned false")
	}
	if boundTo(n, "w1:p1") != sidC || boundTo(n, "w1:p2") != sidB || !n.readonlyReports.Make().Has(token) {
		t.Fatal("the restore took a live pane, missed a free one, or ended a grant")
	}
	if !segmentInputAcceptedRPC(t, n, sid, "segment-once:from-hub") || !segmentInputAcceptedRPC(t, n, sid, "segment-input:pre-load") {
		t.Fatal("fetchState did not keep both hub and pre-load receipts")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(persisted) == 0 {
		t.Fatal("fetchState did not flush pre-load segment receipt through state.put")
	}
	last := persisted[len(persisted)-1]
	if !slices.Contains(last.SegmentInputs, "segment-once:from-hub") || !slices.Contains(last.SegmentInputs, "segment-input:pre-load") {
		t.Fatalf("flushed state.put SegmentInputs = %v, want both hub and pre-load receipts", last.SegmentInputs)
	}
}

func segmentInputAcceptedRPC(t *testing.T, n *Node, sessionID, clientMsgID string) bool {
	t.Helper()
	raw, err := nodeCall(t, n, "assistant.segment.input", map[string]any{"session_id": sessionID, "client_msg_id": clientMsgID})
	if err != nil {
		t.Fatalf("assistant.segment.input(%q, %q): %v", sessionID, clientMsgID, err)
	}
	var out struct {
		Accepted bool `json:"accepted"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode assistant.segment.input: %s: %v", raw, err)
	}
	return out.Accepted
}
