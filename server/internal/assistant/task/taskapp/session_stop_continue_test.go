package taskapp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func testSwitchStopped(c proto.Session) bool {
	return outboundonce.StoppedAgent(c) || c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted
}

func staticState(sess proto.Session, hasSess bool, liveRow proto.Session, isStopped, listed bool, queued int, listErr error) func(context.Context) ContinuedStopState {
	return func(context.Context) ContinuedStopState {
		return ContinuedStopState{
			session:   sess,
			hasSess:   hasSess,
			liveRow:   liveRow,
			isStopped: isStopped,
			listed:    listed,
			queued:    queued,
			listErr:   listErr,
		}
	}
}

func TestStopContinuedTaskAgentCancelledExecutionProof(t *testing.T) {
	stopNotSaved := &rpc.Error{
		Code:    "stop_not_saved",
		Message: "The stop state could not be saved. Nothing was started, stopped or closed; try again.",
	}
	noTerminal := &rpc.Error{
		Code:    "no_terminal",
		Message: "this session belongs to another tool",
	}
	stateUnknown := func(err error) error {
		if err != nil {
			return err
		}
		return errors.New("agent state unknown")
	}
	unresolved := func() error { return errors.New("unresolved approval") }

	t.Run("cancelled unlisted confirmed stopped via ProbeSessionStop skips session.stop", func(t *testing.T) {
		for _, reply := range []string{
			`{"session_id":"agent01","confirmed_stopped":true}`,
			`{"session_id":"agent01","confirmed_stopped":true,"stopped_history":{"session_id":"agent01","agent":"codex","source_kind":"codex_history","status":"offline","rev":12,"updated_at":"2026-01-01T00:00:00Z","capabilities":{"read":true}}}`,
		} {
			var probeCalls, stopCalls, endCardCalls, stateReads int
			call := func(_ context.Context, machine, method string, params, out any) error {
				args := params.(map[string]any)
				if method == "session.info" && args["check_stopped"] == true {
					probeCalls++
					return json.Unmarshal([]byte(reply), out)
				}
				t.Fatalf("unexpected RPC %s %v", method, args)
				return nil
			}
			err := StopContinuedTaskAgent(
				t.Context(), "todo_cancel", "box", "agent01",
				false, false, true,
				func(context.Context) ContinuedStopState {
					stateReads++
					return ContinuedStopState{
						session: proto.Session{MachineID: "box", SessionID: "agent01", Agent: "codex"},
						hasSess: true,
					}
				},
				func(proto.Session) bool { return false },
				unresolved, stateUnknown,
				call,
				func(string) bool { return true },
				func(string) (uint64, time.Time) { return 7, time.Unix(100, 0) },
				func(context.Context) bool { return true },
				func() { endCardCalls++ },
				func(proto.Session, bool, error) error { stopCalls++; return stopNotSaved },
				func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
				func(string, ...any) {},
			)
			if err != nil {
				t.Fatalf("cancelled confirmed-stopped predecessor failed: %v", err)
			}
			if probeCalls != 1 || stopCalls != 0 || endCardCalls != 1 || stateReads != 2 {
				t.Fatalf("calls: probe=%d stop=%d endCards=%d stateReads=%d, want 1/0/1/2", probeCalls, stopCalls, endCardCalls, stateReads)
			}
		}
	})

	t.Run("old node historical stop_cause without confirmed_stopped does not skip session.stop", func(t *testing.T) {
		var stopCalls int
		call := func(_ context.Context, _, method string, params, out any) error {
			if method == "session.info" {
				return json.Unmarshal([]byte(`{"session_id":"agent01","stop_cause":"task_completed"}`), out)
			}
			return nil
		}
		err := StopContinuedTaskAgent(
			t.Context(), "todo_cancel_old", "box", "agent01",
			false, false, true,
			staticState(proto.Session{MachineID: "box", SessionID: "agent01", Agent: "codex"}, true, proto.Session{}, false, false, 0, nil),
			func(proto.Session) bool { return false },
			unresolved, stateUnknown,
			call,
			func(string) bool { return true },
			func(string) (uint64, time.Time) { return 1, time.Unix(100, 0) },
			func(context.Context) bool { return true }, // stale sessions.exists=false must NOT suffice
			func() {},
			func(proto.Session, bool, error) error { stopCalls++; return stopNotSaved },
			func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
			func(string, ...any) {},
		)
		if err == nil || stopCalls != 1 {
			t.Fatalf("historical stop_cause + probeMissing bypassed session.stop: err=%v stopCalls=%d", err, stopCalls)
		}
	})

	t.Run("just-resumed or starting predecessor rejected by ProbeSessionStop falls back to session.stop", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			reply string
		}{
			{"unconfirmed stopped", `{"session_id":"agent01","confirmed_stopped":false}`},
			{"starting in history", `{"session_id":"agent01","confirmed_stopped":true,"stopped_history":{"session_id":"agent01","agent":"codex","source_kind":"codex_history","status":"offline","starting":true,"rev":12,"updated_at":"2026-01-01T00:00:00Z","capabilities":{"read":true}}}`},
			{"working in history", `{"session_id":"agent01","confirmed_stopped":true,"stopped_history":{"session_id":"agent01","agent":"codex","source_kind":"codex_history","status":"working","rev":12,"updated_at":"2026-01-01T00:00:00Z","capabilities":{"read":true}}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var stopCalls int
				call := func(_ context.Context, _, method string, _, out any) error {
					if method == "session.info" {
						return json.Unmarshal([]byte(tc.reply), out)
					}
					return nil
				}
				err := StopContinuedTaskAgent(
					t.Context(), "todo_cancel_resumed", "box", "agent01",
					false, false, true,
					staticState(proto.Session{MachineID: "box", SessionID: "agent01", Agent: "codex"}, true, proto.Session{}, false, false, 0, nil),
					func(proto.Session) bool { return false },
					unresolved, stateUnknown,
					call,
					func(string) bool { return true },
					func(string) (uint64, time.Time) { return 3, time.Unix(100, 0) },
					func(context.Context) bool { return true },
					func() {},
					func(proto.Session, bool, error) error {
						stopCalls++
						return &rpc.Error{Code: "not_retirable", Message: "still starting"}
					},
					func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
					func(string, ...any) {},
				)
				if err == nil || stopCalls != 1 {
					t.Fatalf("%s: expected fail-closed session.stop call, got err=%v stopCalls=%d", tc.name, err, stopCalls)
				}
			})
		}
	})

	t.Run("same-connection resume during ProbeSessionStop rejects stale proof and calls stopAgent", func(t *testing.T) {
		var list []proto.Session
		var stopTarget string
		var stopListed bool
		var stopCalls, endCardCalls int
		call := func(_ context.Context, _, method string, params, out any) error {
			args := params.(map[string]any)
			if method == "session.info" && args["check_stopped"] == true {
				// On the SAME connection (ProofEpoch unchanged), the predecessor resumes right as the
				// probe returns confirmed_stopped=true.
				list = []proto.Session{{
					SessionID: "agent01", Agent: "codex", PaneID: "w1:p1", Status: proto.StatusWorking,
				}}
				return json.Unmarshal([]byte(`{"session_id":"agent01","confirmed_stopped":true}`), out)
			}
			t.Fatalf("unexpected fallback RPC %s %v after live reappearance", method, args)
			return nil
		}
		err := StopContinuedTaskAgent(
			t.Context(), "todo_cancel_same_conn_resume", "box", "agent01",
			false, false, true,
			func(context.Context) ContinuedStopState {
				row, stopped, listed := StopPresenceRow(list, "agent01", testSwitchStopped)
				return ContinuedStopState{
					session:   proto.Session{MachineID: "box", SessionID: "agent01", Agent: "codex"},
					hasSess:   true,
					liveRow:   row,
					isStopped: stopped,
					listed:    listed,
				}
			},
			func(proto.Session) bool { return false },
			unresolved, stateUnknown,
			call,
			func(string) bool { return true },
			func(string) (uint64, time.Time) { return 7, time.Unix(100, 0) }, // unchanged ProofEpoch
			func(context.Context) bool { return true },
			func() { endCardCalls++ },
			func(target proto.Session, listed bool, _ error) error {
				stopCalls++
				stopTarget = target.SessionID
				stopListed = listed
				return stopNotSaved
			},
			func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
			func(string, ...any) {},
		)
		if err == nil || stopCalls != 1 || stopTarget != "agent01" || !stopListed || endCardCalls != 0 {
			t.Fatalf("same-connection resume bypassed stop: err=%v stopCalls=%d target=%q listed=%v endCards=%d",
				err, stopCalls, stopTarget, stopListed, endCardCalls)
		}
	})

	t.Run("same-connection new live alias during ProbeSessionStop rejects stale proof and stops live alias", func(t *testing.T) {
		var list []proto.Session
		var stopTarget string
		var stopListed bool
		var stopCalls, endCardCalls int
		call := func(_ context.Context, _, method string, params, out any) error {
			args := params.(map[string]any)
			if method == "session.info" && args["check_stopped"] == true {
				// On the SAME connection, a new live pane row aliasing agent01 appears before handoff.
				liveAlias := proto.Session{
					SessionID: "pane-live-02", Agent: "codex", PaneID: "w1:p2", Status: proto.StatusWorking,
				}
				liveAlias.SetAliases([]string{"agent01"})
				list = []proto.Session{liveAlias}
				return json.Unmarshal([]byte(`{"session_id":"agent01","confirmed_stopped":true}`), out)
			}
			t.Fatalf("unexpected fallback RPC %s %v after live alias reappearance", method, args)
			return nil
		}
		err := StopContinuedTaskAgent(
			t.Context(), "todo_cancel_same_conn_alias", "box", "agent01",
			false, false, true,
			func(context.Context) ContinuedStopState {
				row, stopped, listed := StopPresenceRow(list, "agent01", testSwitchStopped)
				return ContinuedStopState{
					session:   proto.Session{MachineID: "box", SessionID: "agent01", Agent: "codex"},
					hasSess:   true,
					liveRow:   row,
					isStopped: stopped,
					listed:    listed,
				}
			},
			func(proto.Session) bool { return false },
			unresolved, stateUnknown,
			call,
			func(string) bool { return true },
			func(string) (uint64, time.Time) { return 7, time.Unix(100, 0) }, // unchanged ProofEpoch
			func(context.Context) bool { return true },
			func() { endCardCalls++ },
			func(target proto.Session, listed bool, _ error) error {
				stopCalls++
				stopTarget = target.SessionID
				stopListed = listed
				return stopNotSaved
			},
			func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
			func(string, ...any) {},
		)
		if err == nil || stopCalls != 1 || stopTarget != "pane-live-02" || !stopListed || endCardCalls != 0 {
			t.Fatalf("same-connection live alias bypassed stop: err=%v stopCalls=%d target=%q listed=%v endCards=%d",
				err, stopCalls, stopTarget, stopListed, endCardCalls)
		}
	})

	t.Run("mid-probe new approval or queued work blocks or forces stop without ending cards", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			probeErr    error
			mutate      func(*ContinuedStopState, *bool)
			wantStop    int
			wantErrPart string
		}{
			{
				name: "unresolved approval after confirmed_stopped",
				mutate: func(_ *ContinuedStopState, approval *bool) {
					*approval = true
				},
				wantStop:    0,
				wantErrPart: "unresolved approval",
			},
			{
				name: "queued work after confirmed_stopped",
				mutate: func(st *ContinuedStopState, _ *bool) {
					st.queued = 1
				},
				wantStop:    1,
				wantErrPart: "cannot stop agent",
			},
			{
				name:     "queued work after confirmed_missing",
				probeErr: &rpc.Error{Code: proto.CodeNotFound, Data: json.RawMessage(`{"confirmed_missing":true}`)},
				mutate: func(st *ContinuedStopState, _ *bool) {
					st.queued = 1
				},
				wantStop:    1,
				wantErrPart: "cannot stop agent",
			},
			{
				name: "list error on post-probe recheck",
				mutate: func(st *ContinuedStopState, _ *bool) {
					st.listErr = errors.New("list rpc failed")
				},
				wantStop:    0,
				wantErrPart: "list rpc failed",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				state := ContinuedStopState{
					session: proto.Session{MachineID: "box", SessionID: "agent01", Agent: "codex"},
					hasSess: true,
				}
				var hasApproval bool
				var stopCalls, endCardCalls int
				call := func(_ context.Context, _, method string, params, out any) error {
					args := params.(map[string]any)
					if method == "session.info" && args["check_stopped"] == true {
						tc.mutate(&state, &hasApproval)
						if tc.probeErr != nil {
							return tc.probeErr
						}
						return json.Unmarshal([]byte(`{"session_id":"agent01","confirmed_stopped":true}`), out)
					}
					t.Fatalf("unexpected fallback RPC %s %v", method, args)
					return nil
				}
				err := StopContinuedTaskAgent(
					t.Context(), "todo_cancel_midprobe", "box", "agent01",
					false, false, true,
					func(context.Context) ContinuedStopState { return state },
					func(proto.Session) bool { return hasApproval },
					unresolved, stateUnknown,
					call,
					func(string) bool { return true },
					func(string) (uint64, time.Time) { return 7, time.Unix(100, 0) },
					func(context.Context) bool { return true },
					func() { endCardCalls++ },
					func(proto.Session, bool, error) error { stopCalls++; return stopNotSaved },
					func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
					func(string, ...any) {},
				)
				if err == nil || !strings.Contains(err.Error(), tc.wantErrPart) || stopCalls != tc.wantStop || endCardCalls != 0 {
					t.Fatalf("%s: err=%v stopCalls=%d endCards=%d, want err~%q stop=%d endCards=0",
						tc.name, err, stopCalls, endCardCalls, tc.wantErrPart, tc.wantStop)
				}
			})
		}
	})

	t.Run("reconnect mid-probe invalidates ProbeSessionStop and enforces session.stop", func(t *testing.T) {
		var gen uint64 = 1
		var stopCalls int
		call := func(_ context.Context, _, method string, params, out any) error {
			args := params.(map[string]any)
			if method == "session.info" && args["check_stopped"] == true {
				gen++ // machine reconnected while probe was in flight
				return json.Unmarshal([]byte(`{"session_id":"agent01","confirmed_stopped":true}`), out)
			}
			return json.Unmarshal([]byte(`{"session_id":"agent01","stop_cause":"task_completed"}`), out)
		}
		err := StopContinuedTaskAgent(
			t.Context(), "todo_cancel_reconn", "box", "agent01",
			false, false, true,
			staticState(proto.Session{MachineID: "box", SessionID: "agent01", Agent: "codex"}, true, proto.Session{}, false, false, 0, nil),
			func(proto.Session) bool { return false },
			unresolved, stateUnknown,
			call,
			func(string) bool { return true },
			func(string) (uint64, time.Time) { return gen, time.Unix(100, 0) },
			func(context.Context) bool { return true },
			func() {},
			func(proto.Session, bool, error) error { stopCalls++; return stopNotSaved },
			func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
			func(string, ...any) {},
		)
		if err == nil || stopCalls != 1 {
			t.Fatalf("reconnect mid-probe bypassed session.stop: err=%v stopCalls=%d", err, stopCalls)
		}
	})

	t.Run("stale connection does not trust ProbeSessionStop and fails closed", func(t *testing.T) {
		var checkStoppedCalls, stopCalls int
		call := func(_ context.Context, _, method string, params, out any) error {
			args := params.(map[string]any)
			if method == "session.info" && args["check_stopped"] == true {
				checkStoppedCalls++
				return json.Unmarshal([]byte(`{"session_id":"agent01","confirmed_stopped":true}`), out)
			}
			return json.Unmarshal([]byte(`{"session_id":"agent01","stop_cause":"task_completed"}`), out)
		}
		err := StopContinuedTaskAgent(
			t.Context(), "todo_cancel_stale", "box", "agent01",
			false, false, true,
			staticState(proto.Session{MachineID: "box", SessionID: "agent01", Agent: "codex"}, true, proto.Session{}, false, false, 0, nil),
			func(proto.Session) bool { return false },
			unresolved, stateUnknown,
			call,
			func(string) bool { return false }, // stale connection
			func(string) (uint64, time.Time) { return 1, time.Unix(100, 0) },
			func(context.Context) bool { return false },
			func() {},
			func(proto.Session, bool, error) error { stopCalls++; return nil },
			func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
			func(string, ...any) {},
		)
		if err == nil || checkStoppedCalls != 0 || stopCalls != 0 {
			t.Fatalf("stale connection must fail closed without check_stopped: err=%v checkStopped=%d stop=%d", err, checkStoppedCalls, stopCalls)
		}
	})

	t.Run("background work or pending activity vetoes ProbeSessionStop and requires session.stop", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			queued int
			mod    func(*proto.Session)
		}{
			{"background_working", 0, func(s *proto.Session) { s.BackgroundWorking = true }},
			{"background_waiting", 0, func(s *proto.Session) { s.BackgroundWaiting = true }},
			{"awaits_reply", 0, func(s *proto.Session) { s.AwaitsReply = true }},
			{"queued_relayed", 0, func(s *proto.Session) { s.QueuedRelayed = 1 }},
			{"queued_input", 0, func(s *proto.Session) { s.Queued = []string{"next"} }},
			{"hub_queued", 1, func(*proto.Session) {}},
			{"compaction_running", 0, func(s *proto.Session) { s.Compaction = &proto.Compaction{State: proto.CompactionRunning} }},
			{"starting", 0, func(s *proto.Session) { s.Starting = true }},
			{"loop_active", 0, func(s *proto.Session) { s.Loop = &proto.LoopInfo{} }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sess := proto.Session{MachineID: "box", SessionID: "agent01", Agent: "codex"}
				tc.mod(&sess)
				var checkStoppedCalls, stopCalls int
				call := func(_ context.Context, _, method string, params, out any) error {
					args := params.(map[string]any)
					if method == "session.info" && args["check_stopped"] == true {
						checkStoppedCalls++
						return json.Unmarshal([]byte(`{"session_id":"agent01","confirmed_stopped":true}`), out)
					}
					return json.Unmarshal([]byte(`{"session_id":"agent01","stop_cause":"task_completed"}`), out)
				}
				err := StopContinuedTaskAgent(
					t.Context(), "todo_cancel_bg", "box", "agent01",
					false, false, true,
					staticState(sess, true, proto.Session{}, false, false, tc.queued, nil),
					func(proto.Session) bool { return false },
					unresolved, stateUnknown,
					call,
					func(string) bool { return true },
					func(string) (uint64, time.Time) { return 1, time.Unix(100, 0) },
					func(context.Context) bool { return true },
					func() {},
					func(proto.Session, bool, error) error { stopCalls++; return stopNotSaved },
					func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
					func(string, ...any) {},
				)
				if err == nil || checkStoppedCalls != 0 || stopCalls != 1 {
					t.Fatalf("%s: expected veto of ProbeSessionStop and fail-closed stop, got err=%v checkStopped=%d stop=%d",
						tc.name, err, checkStoppedCalls, stopCalls)
				}
			})
		}
	})

	t.Run("alias race keeps live alias fail-closed on cancelled task", func(t *testing.T) {
		stoppedHistory := proto.Session{
			SessionID: "agent01", SourceKind: "codex_history", Status: proto.StatusOffline,
			Capabilities: &proto.SessionCapabilities{Read: true},
		}
		liveAlias := proto.Session{
			SessionID: "pane-live-02", Agent: "codex", PaneID: "w1:p2", Status: proto.StatusWorking,
		}
		liveAlias.SetAliases([]string{"agent01"})
		liveRow, isStopped, listed := StopPresenceRow([]proto.Session{stoppedHistory, liveAlias}, "agent01", testSwitchStopped)
		if !listed || isStopped || liveRow.SessionID != "pane-live-02" {
			t.Fatalf("StopPresenceRow = (%+v, stopped=%v, listed=%v), want live alias pane-live-02", liveRow, isStopped, listed)
		}
		var stopTarget string
		err := StopContinuedTaskAgent(
			t.Context(), "todo_cancel_alias", "box", "agent01",
			false, false, true,
			staticState(stoppedHistory, true, liveRow, isStopped, listed, 0, nil),
			func(proto.Session) bool { return false },
			unresolved, stateUnknown,
			func(context.Context, string, string, any, any) error {
				t.Fatal("listed live alias must not call session.info")
				return nil
			},
			func(string) bool { return true },
			func(string) (uint64, time.Time) { return 1, time.Unix(100, 0) },
			func(context.Context) bool { return true },
			func() {},
			func(target proto.Session, _ bool, _ error) error {
				stopTarget = target.SessionID
				return stopNotSaved
			},
			func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
			func(string, ...any) {},
		)
		if err == nil || stopTarget != "pane-live-02" {
			t.Fatalf("live alias race must call stopAgent on live alias and fail closed: err=%v target=%q", err, stopTarget)
		}
	})

	t.Run("listed view-only codex_history on cancelled task still calls session.stop and accepts no_terminal", func(t *testing.T) {
		viewOnly := proto.Session{
			SessionID: "agent01", SourceKind: "codex_history", Status: proto.StatusDone,
			State: proto.StateIdle, Capabilities: &proto.SessionCapabilities{Read: true},
		}
		var stopCalls, endCardCalls int
		err := StopContinuedTaskAgent(
			t.Context(), "todo_cancel_view", "box", "agent01",
			false, false, true,
			staticState(viewOnly, true, viewOnly, false, true, 0, nil),
			func(proto.Session) bool { return false },
			unresolved, stateUnknown,
			func(context.Context, string, string, any, any) error { return nil },
			func(string) bool { return true },
			func(string) (uint64, time.Time) { return 1, time.Unix(100, 0) },
			func(context.Context) bool { return true },
			func() { endCardCalls++ },
			func(proto.Session, bool, error) error { stopCalls++; return noTerminal },
			func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
			func(string, ...any) {},
		)
		if err != nil || stopCalls != 1 || endCardCalls != 1 {
			t.Fatalf("listed view-only codex_history with node no_terminal: err=%v stop=%d endCards=%d", err, stopCalls, endCardCalls)
		}
	})
}

func TestStopContinuedTaskAgentCancelledProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		cancelled := rapid.Bool().Draw(t, "cancelled")
		timedOut := !cancelled && rapid.Bool().Draw(t, "timedOut")
		isCompanion := rapid.Bool().Draw(t, "isCompanion")
		listed := rapid.Bool().Draw(t, "listed")
		hasLiveAlias := listed && rapid.Bool().Draw(t, "hasLiveAlias")
		hasApproval := rapid.Bool().Draw(t, "hasApproval")
		sessBusy := rapid.Bool().Draw(t, "sessBusy")
		sessBgWait := rapid.Bool().Draw(t, "sessBgWait")
		sessAwaits := rapid.Bool().Draw(t, "sessAwaits")
		sessRelayed := rapid.IntRange(0, 1).Draw(t, "sessRelayed")
		initQueued := rapid.IntRange(0, 1).Draw(t, "initQueued")
		sessCompact := rapid.Bool().Draw(t, "sessCompact")
		sessLoop := rapid.Bool().Draw(t, "sessLoop")
		fresh := rapid.Bool().Draw(t, "fresh")
		reconnectMidProbe := rapid.Bool().Draw(t, "reconnectMidProbe")
		probeReplyKind := rapid.SampledFrom([]string{
			"confirmed_stopped",
			"confirmed_with_working_history",
			"old_node_historical_stop_cause",
			"unconfirmed",
			"confirmed_missing",
			"no_transcript",
			"rpc_error",
		}).Draw(t, "probeReplyKind")
		postProbeChange := rapid.SampledFrom([]string{
			"none",
			"resumed_live",
			"new_live_alias",
			"new_approval",
			"new_queued",
			"new_busy",
			"list_error",
			"stale_after_probe",
			"epoch_bump_after_probe",
		}).Draw(t, "postProbeChange")
		probeMissing := rapid.Bool().Draw(t, "probeMissing")
		stopFails := rapid.Bool().Draw(t, "stopFails")

		sess := proto.Session{
			MachineID:         "box",
			SessionID:         "agent01",
			Agent:             "codex",
			BackgroundWorking: sessBusy,
			BackgroundWaiting: sessBgWait,
			AwaitsReply:       sessAwaits,
			QueuedRelayed:     uint16(sessRelayed),
		}
		if sessCompact {
			sess.Compaction = &proto.Compaction{State: proto.CompactionRunning}
		}
		if sessLoop {
			sess.Loop = &proto.LoopInfo{}
		}
		var list []proto.Session
		if listed {
			stoppedRow := proto.Session{
				SessionID: "agent01", SourceKind: "codex_history", Status: proto.StatusOffline,
				Capabilities: &proto.SessionCapabilities{Read: true},
			}
			list = append(list, stoppedRow)
			if hasLiveAlias {
				live := proto.Session{
					SessionID: "live-pane", Agent: "codex", PaneID: "w1:p1", Status: proto.StatusWorking,
				}
				live.SetAliases([]string{"agent01"})
				list = append(list, live)
			}
		}

		curSess := sess
		curList := list
		curQueued := initQueued
		curApproval := hasApproval
		curFresh := fresh
		var curListErr error
		var gen uint64 = 10
		var stopCalls, endCardCalls int
		var stopTarget string
		var probedAfterReturn bool

		call := func(_ context.Context, _, method string, params, out any) error {
			if method != "session.info" {
				return nil
			}
			args := params.(map[string]any)
			if args["check_stopped"] == true {
				if reconnectMidProbe {
					gen++
				} else {
					probedAfterReturn = true
				}
			}
			switch probeReplyKind {
			case "confirmed_stopped":
				if args["check_stopped"] == true {
					return json.Unmarshal([]byte(`{"session_id":"agent01","confirmed_stopped":true}`), out)
				}
				return json.Unmarshal([]byte(`{"session_id":"agent01","stop_cause":"task_completed"}`), out)
			case "confirmed_with_working_history":
				return json.Unmarshal([]byte(`{"session_id":"agent01","confirmed_stopped":true,"stopped_history":{"session_id":"agent01","agent":"codex","source_kind":"codex_history","status":"working","rev":1,"updated_at":"2026-01-01T00:00:00Z","capabilities":{"read":true}}}`), out)
			case "old_node_historical_stop_cause":
				return json.Unmarshal([]byte(`{"session_id":"agent01","stop_cause":"task_completed"}`), out)
			case "unconfirmed":
				return json.Unmarshal([]byte(`{"session_id":"agent01","confirmed_stopped":false}`), out)
			case "confirmed_missing":
				return &rpc.Error{Code: proto.CodeNotFound, Data: json.RawMessage(`{"confirmed_missing":true}`)}
			case "no_transcript":
				return &rpc.Error{Code: proto.CodeNotFound, Data: json.RawMessage(`{"reason":"no_transcript"}`)}
			default:
				return errors.New("rpc unavailable")
			}
		}

		readCount := 0
		readState := func(context.Context) ContinuedStopState {
			readCount++
			if readCount == 2 && probedAfterReturn {
				switch postProbeChange {
				case "resumed_live":
					curList = []proto.Session{{
						SessionID: "agent01", Agent: "codex", PaneID: "w1:p1", Status: proto.StatusWorking,
					}}
				case "new_live_alias":
					alias := proto.Session{
						SessionID: "live-alias", Agent: "codex", PaneID: "w1:p2", Status: proto.StatusWorking,
					}
					alias.SetAliases([]string{"agent01"})
					curList = []proto.Session{alias}
				case "new_approval":
					curApproval = true
				case "new_queued":
					curQueued = 1
				case "new_busy":
					curSess.BackgroundWorking = true
				case "list_error":
					curListErr = errors.New("post-probe list failed")
				case "stale_after_probe":
					curFresh = false
				case "epoch_bump_after_probe":
					gen++
				}
			}
			row, isStopped, isListed := StopPresenceRow(curList, "agent01", testSwitchStopped)
			return ContinuedStopState{
				session:   curSess,
				hasSess:   true,
				liveRow:   row,
				isStopped: isStopped,
				listed:    isListed,
				queued:    curQueued,
				listErr:   curListErr,
			}
		}

		err := StopContinuedTaskAgent(
			t.Context(), "todo_prop", "box", "agent01",
			isCompanion, timedOut, cancelled,
			readState,
			func(proto.Session) bool { return curApproval },
			func() error { return errors.New("unresolved approval") },
			func(err error) error {
				if err != nil {
					return err
				}
				return errors.New("agent state unknown")
			},
			call,
			func(string) bool { return curFresh },
			func(string) (uint64, time.Time) { return gen, time.Unix(100, 0) },
			func(context.Context) bool { return probeMissing },
			func() { endCardCalls++ },
			func(target proto.Session, _ bool, _ error) error {
				stopCalls++
				stopTarget = target.SessionID
				if stopFails {
					return &rpc.Error{Code: "stop_not_saved", Message: "failed"}
				}
				return nil
			},
			func(err error) bool { return StopErrSaysSessionGone(err, "agent01") },
			func(string, ...any) {},
		)

		// Global invariant: a failed handoff must never have ended session cards.
		if err != nil && endCardCalls != 0 {
			t.Fatalf("failed handoff ended session cards: err=%v endCardCalls=%d", err, endCardCalls)
		}

		// Invariant 1: initial unresolved approval always blocks handoff without calling stop.
		if hasApproval {
			if err == nil || stopCalls != 0 {
				t.Fatalf("unresolved approval must block without stop: err=%v stopCalls=%d", err, stopCalls)
			}
			return
		}

		// Invariant 2: an initially listed live alias is NEVER released without calling stopAgent,
		// and fails closed if stop fails.
		if hasLiveAlias {
			if stopCalls != 1 || stopTarget != "live-pane" {
				t.Fatalf("live alias was not stopped: stopCalls=%d target=%q err=%v", stopCalls, stopTarget, err)
			}
			if stopFails && (err == nil || !strings.Contains(err.Error(), "cannot stop agent")) {
				t.Fatalf("live alias with failing stop was not fail-closed: err=%v", err)
			}
			return
		}

		cleanSess := initQueued == 0 && !sessBusy && !sessBgWait && !sessAwaits && sessRelayed == 0 && !sessCompact && !sessLoop
		probeRanAndConfirmed := !listed && cancelled && !isCompanion && cleanSess && fresh && !reconnectMidProbe &&
			(probeReplyKind == "confirmed_stopped" || probeReplyKind == "confirmed_missing")

		// Invariant 3: when ProbeSessionStop confirmed stopped (including confirmed_missing), any dynamic
		// mid-probe change on the same connection must be caught by the post-probe recheck before ending cards.
		if probeRanAndConfirmed {
			switch postProbeChange {
			case "none":
				if err != nil || stopCalls != 0 || endCardCalls != 1 {
					t.Fatalf("clean post-probe recheck should settle without stop: err=%v stop=%d endCards=%d", err, stopCalls, endCardCalls)
				}
			case "new_approval", "list_error", "stale_after_probe":
				if err == nil || stopCalls != 0 || endCardCalls != 0 {
					t.Fatalf("post-probe %s must fail closed without stop/endCards: err=%v stop=%d endCards=%d", postProbeChange, err, stopCalls, endCardCalls)
				}
			case "resumed_live":
				if stopCalls != 1 || stopTarget != "agent01" {
					t.Fatalf("post-probe resumed_live must stop agent01: stop=%d target=%q err=%v", stopCalls, stopTarget, err)
				}
				if stopFails && err == nil {
					t.Fatalf("post-probe resumed_live with failing stop returned nil")
				}
			case "new_live_alias":
				if stopCalls != 1 || stopTarget != "live-alias" {
					t.Fatalf("post-probe new_live_alias must stop live-alias: stop=%d target=%q err=%v", stopCalls, stopTarget, err)
				}
				if stopFails && err == nil {
					t.Fatalf("post-probe new_live_alias with failing stop returned nil")
				}
			case "new_queued", "new_busy", "epoch_bump_after_probe":
				if stopCalls != 1 {
					t.Fatalf("post-probe %s must reject stale proof and call stopAgent: stop=%d err=%v", postProbeChange, stopCalls, err)
				}
				if stopFails && err == nil {
					t.Fatalf("post-probe %s with failing stop returned nil", postProbeChange)
				}
			}
			return
		}

		// Invariant 4: unlisted confirmed_missing on the fallback session.info path (never skipped).
		if !listed && probeReplyKind == "confirmed_missing" {
			if err != nil || stopCalls != 0 || endCardCalls != 1 {
				t.Fatalf("fallback confirmed_missing must settle cleanly: err=%v stop=%d endCards=%d", err, stopCalls, endCardCalls)
			}
			return
		}

		// Invariant 5: any other unlisted predecessor without authoritative proof must NEVER return nil
		// without calling stopAgent, and must fail closed if stopAgent fails.
		if !listed {
			if err == nil && stopCalls == 0 {
				t.Fatalf("unproven unlisted predecessor released without stop: cancelled=%v companion=%v clean=%v fresh=%v reconn=%v reply=%s probeMissing=%v",
					cancelled, isCompanion, cleanSess, fresh, reconnectMidProbe, probeReplyKind, probeMissing)
			}
			if stopCalls > 0 && stopFails && err == nil {
				t.Fatalf("failing stop on unproven predecessor returned nil")
			}
		}
	})
}
