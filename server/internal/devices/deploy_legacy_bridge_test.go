package devices

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

func assertNotConfirmedReason(t *testing.T, err error, wantWhyKey string, wantSubstrings ...string) {
	t.Helper()
	var msg *i18n.Message
	if !errors.As(err, &msg) || msg.Key != "devices-deploy.not_confirmed_why" {
		t.Fatalf("err = %v, want devices-deploy.not_confirmed_why", err)
	}
	whyErr, ok := msg.Args["why"].(error)
	if !ok {
		t.Fatalf("msg.Args[why] = %#v, want error", msg.Args["why"])
	}
	var whyMsg *i18n.Message
	if !errors.As(whyErr, &whyMsg) || whyMsg.Key != wantWhyKey {
		t.Fatalf("why = %v, want %s", whyErr, wantWhyKey)
	}
	// Verify every locale renders cleanly both directly and via DeploymentText round-trip
	// (the path used after loading persisted deploy_error strings from Postgres).
	canonical := err.Error()
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		direct := i18n.Localize(err, lang)
		persisted := i18n.DeploymentText(lang, canonical)
		if direct != persisted {
			t.Fatalf("%s mismatch between direct (%q) and persisted DeploymentText (%q)", lang, direct, persisted)
		}
		if strings.Contains(direct, "{") || strings.Contains(direct, "devices-deploy.") {
			t.Fatalf("%s has unresolved placeholder or key: %q", lang, direct)
		}
		for _, sub := range wantSubstrings {
			if !strings.Contains(direct, sub) {
				t.Fatalf("%s error %q missing expected detail %q", lang, direct, sub)
			}
		}
	}
}

func TestLegacyToSessionHostUpgradeConfirms(t *testing.T) {
	t.Run("legacy_drain_node_with_reclaimed_companion_confirms", func(t *testing.T) {
		withShortDrainTimers(t, 2*time.Second, 10*time.Millisecond, time.Second, time.Second)
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()

		// Predecessor predates session_host_v1 (and node_hot_update_v1): drain-capable resident
		// running a companion runtime runner with no handover snapshot or update.json.
		makeDrainCapable(m)
		m.mu.Lock()
		m.info.Capabilities = append(m.info.Capabilities, nodeproto.NodeInstance)
		m.info.Instance = &proto.NodeInstance{ID: "inst-legacy", PID: 100, StartedAt: time.Now().UTC()}
		m.mu.Unlock()
		n.committed = make(chan struct{})

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		run, err := m.startRPCDeploymentRun(nodePackage{Version: h.hubVersion(), path: bin}, nil)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- m.waitDeploy(ctx, run) }()

		select {
		case <-n.committed:
		case <-ctx.Done():
			t.Fatalf("commit did not arrive: %v", ctx.Err())
		}
		waitMachineFast(t, m, 2*time.Second, func(s proto.Machine) bool { return s.DeployPhase == "draining" })
		if err := n.peer.NotifyContext(ctx, nodeproto.EventRestarting, proto.NodeUpdateDraining{ID: "update-one", Target: h.hubVersion()}); err != nil {
			t.Fatal(err)
		}
		waitMachineFast(t, m, 2*time.Second, func(s proto.Machine) bool { return s.DeployPhase == "confirming" })

		// Successor (current build) reclaimed the predecessor's stale companion runner, started
		// a fresh companion runner, and announces session_host_v1 with Handover == nil.
		m.mu.Lock()
		m.info.Version = h.hubVersion()
		m.info.Capabilities = []string{
			nodeproto.Sessions,
			nodeproto.NodeUpdate,
			nodeproto.NodeUpdateIdle,
			nodeproto.NodeUpdateDrain,
			nodeproto.NodeInstance,
			nodeproto.SessionHost,
		}
		m.info.Instance = &proto.NodeInstance{ID: "inst-session-host", PID: 100, StartedAt: time.Now().UTC()}
		m.info.Handover = nil
		m.info.RunnersBefore = nil
		m.info.RunnersReattached = nil
		m.mu.Unlock()

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("legacy->session_host_v1 upgrade failed: %v", err)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for confirmation: %v", ctx.Err())
		}
		if s := m.snapshot(); s.Deploying || s.DeployError != "" || s.DeployPhase != "" {
			t.Fatalf("unexpected final snapshot: %+v", s)
		}
		var saved nodeDeployRecord
		found, err := h.opts.Store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" || saved.SessionHost {
			t.Fatalf("saved record = %+v found=%v err=%v", saved, found, err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 1 {
			t.Fatalf("confirms = %d, want 1", n.confirms)
		}
	})

	t.Run("legacy_hot_update_node_zero_claude_reclaimed_companion_confirms", func(t *testing.T) {
		withShortDrainTimers(t, 2*time.Second, 10*time.Millisecond, time.Second, time.Second)
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()

		// Predecessor had node_hot_update_v1 without session_host_v1, 0 Claude conversations,
		// and a companion runner that the successor reclaimed and replaced.
		makeDrainCapable(m)
		m.mu.Lock()
		m.info.Capabilities = append(m.info.Capabilities, nodeproto.NodeInstance, nodeproto.NodeHotUpdate)
		m.info.Instance = &proto.NodeInstance{ID: "inst-legacy-hot", PID: 100, StartedAt: time.Now().UTC()}
		m.info.Runners = nil
		m.mu.Unlock()
		n.busySession = true
		n.hotCommit = func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			zero := 0
			m.info.Capabilities = []string{
				nodeproto.Sessions,
				nodeproto.NodeUpdate,
				nodeproto.NodeUpdateIdle,
				nodeproto.NodeUpdateDrain,
				nodeproto.NodeInstance,
				nodeproto.SessionHost, // Retired node_hot_update_v1 is no longer announced.
			}
			m.info.Instance = &proto.NodeInstance{ID: "inst-session-host", PID: 100, StartedAt: time.Now().UTC()}
			m.info.RunnersBefore = &zero
			m.info.RunnersReattached = &zero
			m.info.Handover = nil
		}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		record := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
		if err := m.performRPCDeployment(ctx, bin, &record); err != nil {
			t.Fatalf("legacy hot-update -> session_host_v1 upgrade failed: %v", err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.confirms != 1 {
			t.Fatalf("confirms = %d, want 1", n.confirms)
		}
	})

	t.Run("legacy_hot_update_node_adopts_claude_via_poll_and_confirms", func(t *testing.T) {
		withShortDrainTimers(t, 2*time.Second, 10*time.Millisecond, time.Second, time.Second)
		h, m, n, bin := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()

		makeDrainCapable(m)
		m.mu.Lock()
		m.info.Capabilities = append(m.info.Capabilities, nodeproto.NodeInstance, nodeproto.NodeHotUpdate)
		m.info.Instance = &proto.NodeInstance{ID: "inst-legacy-hot", PID: 100, StartedAt: time.Now().UTC()}
		m.info.Runners = []proto.NodeRunner{{Session: "claude-conv-1", RunnerVersion: "old-build"}}
		m.mu.Unlock()
		n.busySession = true

		d1 := sampleHandoverDigest(1, "claude-conv-1")
		n.hotCommit = func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			before, attached := 1, 0
			m.info.Capabilities = []string{
				nodeproto.Sessions,
				nodeproto.NodeUpdate,
				nodeproto.NodeInstance,
				nodeproto.SessionHost,
			}
			m.info.Instance = &proto.NodeInstance{ID: "inst-session-host", PID: 100, StartedAt: time.Now().UTC()}
			m.info.RunnersBefore = &before
			m.info.RunnersReattached = &attached
			m.info.Handover = nil // Adoption still finishing on first handshake.
		}
		n.hotInfo = func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			before, attached := 1, 1
			m.info.RunnersBefore = &before
			m.info.RunnersReattached = &attached
			m.info.Handover = &sessionhost.Report{
				Update:       "update-one",
				Generation:   1,
				Before:       1,
				Reattached:   1,
				Finished:     0,
				DigestBefore: d1,
				DigestAfter:  d1,
				Outcome:      sessionhost.OutcomeCommitted,
			}
		}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		record := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
		if err := m.performRPCDeployment(ctx, bin, &record); err != nil {
			t.Fatalf("expected eventual Claude adoption confirmation, got %v", err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.infoCalls == 0 || n.confirms != 1 {
			t.Fatalf("infoCalls=%d confirms=%d, want >=1 / 1", n.infoCalls, n.confirms)
		}
	})

	t.Run("hub_restart_during_legacy_to_session_host_confirm_succeeds", func(t *testing.T) {
		withShortDrainTimers(t, 2*time.Second, 10*time.Millisecond, time.Second, time.Second)
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		h.cfg.AutoUpdateNodes = false
		h.opts.Store = newMemStore()

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:           h.hubVersion(),
			TransactionID:    "tx-legacy",
			State:            "queued",
			Phase:            "confirming",
			SessionHost:      false,
			HotUpdate:        false,
			PreviousInstance: "inst-legacy",
		}); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		m.info.Version = h.hubVersion()
		m.info.Protocol = nodeproto.Version
		m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
		m.info.Instance = &proto.NodeInstance{ID: "inst-session-host", PID: 101, StartedAt: time.Now().UTC()}
		m.info.Handover = nil
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)
		waitMachineFast(t, m, 2*time.Second, func(s proto.Machine) bool { return !s.Deploying && s.DeployError == "" })
		var saved nodeDeployRecord
		found, err := h.opts.Store.Setting(ctx, m.deployRecordKey(), &saved)
		if err != nil || !found || saved.State != "succeeded" {
			t.Fatalf("saved = %+v found=%v err=%v", saved, found, err)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.begin != 0 || n.commits != 0 || n.confirms != 1 {
			t.Fatalf("begin=%d commits=%d confirms=%d, want 0/0/1", n.begin, n.commits, n.confirms)
		}
	})

	t.Run("late_reconnect_after_failed_legacy_deploy_checks_handover_safety", func(t *testing.T) {
		ctx := t.Context()
		h, m, n, _ := linkedDeployFixture(t, kindLink)
		h.opts.Store = newMemStore()
		if err := m.saveDeployRecord(ctx, nodeDeployRecord{
			Target:           h.hubVersion(),
			State:            "failed",
			Error:            "prior timeout",
			PreviousInstance: "inst-legacy",
		}); err != nil {
			t.Fatal(err)
		}

		// Broken handover on late reconnect must NOT confirm.
		m.mu.Lock()
		m.info.Version = h.hubVersion()
		m.info.Protocol = nodeproto.Version
		m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
		m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 200, StartedAt: time.Now().UTC()}
		m.info.Handover = &sessionhost.Report{
			Generation:  1,
			Before:      1,
			Reattached:  0,
			Missing:     []sessionhost.ConvID{"c1"},
			Outcome:     sessionhost.OutcomeRollbackFailed,
			FailedStage: sessionhost.StageRollback,
			Cause:       "lost session",
		}
		info, peer := m.info, m.peer
		m.mu.Unlock()

		m.nodeUpdateConnected(ctx, peer, info)
		n.mu.Lock()
		confirms := n.confirms
		n.mu.Unlock()
		if confirms != 0 {
			t.Fatalf("confirmed late reconnect with failed handover (%d)", confirms)
		}

		// Healthy session_host_v1 replacement without handover failure clears and confirms.
		m.mu.Lock()
		m.info.Handover = nil
		info = m.info
		m.mu.Unlock()
		m.nodeUpdateConnected(ctx, peer, info)
		n.mu.Lock()
		confirms = n.confirms
		n.mu.Unlock()
		if confirms != 1 {
			t.Fatalf("confirms = %d after healthy late reconnect, want 1", confirms)
		}
	})
}

func TestLegacyToSessionHostNegativeCasesWithholdConfirmationWithReason(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	d1 := sampleHandoverDigest(1, "claude-conv-1")

	cases := []struct {
		name           string
		preHotUpdate   bool
		preRunners     []proto.NodeRunner
		afterCommit    func(m *Machine, n *updatingNode)
		confirmErr     error
		wantWhyKey     string
		wantSubstrings []string
	}{
		{
			name: "successor_crashes_offline",
			afterCommit: func(m *Machine, _ *updatingNode) {
				m.online = false
				m.peer = nil
			},
			wantWhyKey: "devices-deploy.not_confirmed_offline",
		},
		{
			name: "version_mismatch",
			afterCommit: func(m *Machine, n *updatingNode) {
				n.stayOld = true
				m.info.Version = "old-build"
				m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 100, StartedAt: time.Now().UTC()}
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
			},
			wantWhyKey:     "devices-deploy.not_confirmed_version",
			wantSubstrings: []string{"old-build", "new-build"},
		},
		{
			name: "instance_unchanged",
			afterCommit: func(m *Machine, _ *updatingNode) {
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
				m.info.Instance = &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: time.Now().UTC()}
			},
			wantWhyKey: "devices-deploy.not_confirmed_instance_unchanged",
		},
		{
			name: "instance_missing",
			afterCommit: func(m *Machine, _ *updatingNode) {
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
				m.info.Instance = nil
			},
			wantWhyKey: "devices-deploy.not_confirmed_instance_missing",
		},
		{
			name:         "capability_downgrade_missing_hot_and_session_host",
			preHotUpdate: true,
			afterCommit: func(m *Machine, _ *updatingNode) {
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
				m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 100, StartedAt: time.Now().UTC()}
				m.info.RunnersBefore = intPtr(0)
				m.info.RunnersReattached = intPtr(0)
			},
			wantWhyKey:     "devices-deploy.not_confirmed_capability_missing",
			wantSubstrings: []string{nodeproto.NodeHotUpdate, nodeproto.SessionHost},
		},
		{
			name:         "claude_conversation_runner_lost_counts_mismatch",
			preHotUpdate: true,
			preRunners:   []proto.NodeRunner{{Session: "claude-conv-1", RunnerVersion: "old-build"}},
			afterCommit: func(m *Machine, _ *updatingNode) {
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
				m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 100, StartedAt: time.Now().UTC()}
				m.info.RunnersBefore = intPtr(1)
				m.info.RunnersReattached = intPtr(0)
				m.info.Handover = nil
			},
			wantWhyKey:     "devices-deploy.not_confirmed_runners_mismatch",
			wantSubstrings: []string{"1", "0"},
		},
		{
			name: "claude_runner_lost_even_without_hot_update_record",
			afterCommit: func(m *Machine, _ *updatingNode) {
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
				m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 100, StartedAt: time.Now().UTC()}
				m.info.RunnersBefore = intPtr(1)
				m.info.RunnersReattached = intPtr(0)
			},
			wantWhyKey:     "devices-deploy.not_confirmed_runners_mismatch",
			wantSubstrings: []string{"1", "0"},
		},
		{
			name:         "claude_conversation_runner_lost_terminal_handover",
			preHotUpdate: true,
			preRunners:   []proto.NodeRunner{{Session: "claude-conv-1", RunnerVersion: "old-build"}},
			afterCommit: func(m *Machine, _ *updatingNode) {
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
				m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 100, StartedAt: time.Now().UTC()}
				m.info.RunnersBefore = intPtr(1)
				m.info.RunnersReattached = intPtr(0)
				m.info.Handover = &sessionhost.Report{
					Update:       "update-one",
					Generation:   1,
					Before:       1,
					Reattached:   0,
					DigestBefore: d1,
					DigestAfter:  d1,
					Missing:      []sessionhost.ConvID{"claude-conv-1"},
					Outcome:      sessionhost.OutcomeRolledBack,
					FailedStage:  sessionhost.StageVerify,
					Cause:        "runner gone",
				}
			},
			wantWhyKey:     "devices-deploy.not_confirmed_handover_failed",
			wantSubstrings: []string{"outcome_not_committed", "before=1 reattached=0", "missing=1", "runner gone"},
		},
		{
			name:         "runners_dropped_below_pre_transfer_count",
			preHotUpdate: true,
			preRunners: []proto.NodeRunner{
				{Session: "claude-conv-1", RunnerVersion: "old-build"},
				{Session: "claude-conv-2", RunnerVersion: "old-build"},
			},
			afterCommit: func(m *Machine, _ *updatingNode) {
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
				m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 100, StartedAt: time.Now().UTC()}
				m.info.RunnersBefore = intPtr(1)
				m.info.RunnersReattached = intPtr(1)
			},
			wantWhyKey:     "devices-deploy.not_confirmed_runners_dropped",
			wantSubstrings: []string{"1", "2"},
		},
		{
			name:         "runners_counts_missing",
			preHotUpdate: true,
			afterCommit: func(m *Machine, _ *updatingNode) {
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
				m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 100, StartedAt: time.Now().UTC()}
				m.info.RunnersBefore = nil
				m.info.RunnersReattached = nil
			},
			wantWhyKey: "devices-deploy.not_confirmed_runners_missing",
		},
		{
			name: "confirm_rpc_refused_by_node",
			afterCommit: func(m *Machine, _ *updatingNode) {
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance, nodeproto.SessionHost}
				m.info.Instance = &proto.NodeInstance{ID: "inst-new", PID: 100, StartedAt: time.Now().UTC()}
			},
			confirmErr:     errors.New("runner handover is not complete: confirmation refused"),
			wantWhyKey:     "devices-deploy.not_confirmed_confirm_failed",
			wantSubstrings: []string{"runner handover is not complete: confirmation refused"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				withShortDrainTimers(t, 120*time.Millisecond, 10*time.Millisecond, time.Second, time.Second)
				h, m, n, bin := linkedDeployFixture(t, kindLink)
				h.opts.Store = newMemStore()

				m.mu.Lock()
				m.info.Protocol = nodeproto.Version
				m.info.Capabilities = []string{nodeproto.Sessions, nodeproto.NodeUpdate, nodeproto.NodeInstance}
				if tc.preHotUpdate {
					m.info.Capabilities = append(m.info.Capabilities, nodeproto.NodeHotUpdate)
				}
				m.info.Instance = &proto.NodeInstance{ID: "inst-old", PID: 100, StartedAt: time.Now().UTC()}
				m.info.Runners = tc.preRunners
				m.mu.Unlock()

				if tc.confirmErr != nil {
					orig := n.peer.OnRequest
					n.peer.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
						if method == "node.update.confirm" {
							return nil, tc.confirmErr
						}
						return orig(rctx, method, params)
					}
				}
				n.hotCommit = func() {
					m.mu.Lock()
					defer m.mu.Unlock()
					tc.afterCommit(m, n)
				}

				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				record := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
				err := m.performRPCDeployment(ctx, bin, &record)
				if err == nil {
					t.Fatalf("expected confirmation to be withheld (%s), got nil", tc.wantWhyKey)
				}
				assertNotConfirmedReason(t, err, tc.wantWhyKey, tc.wantSubstrings...)

				n.mu.Lock()
				confirms := n.confirms
				n.mu.Unlock()
				if confirms != 0 {
					t.Fatalf("confirms = %d, want 0", confirms)
				}
			})
		})
	}
}
