package agentwait

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestValidateEffortValue(t *testing.T) {
	for _, valid := range []string{"", "  ", "auto", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", " high "} {
		got, err := ValidateEffortValue(valid)
		if err != nil {
			t.Fatalf("ValidateEffortValue(%q) err = %v", valid, err)
		}
		if got != strings.TrimSpace(valid) {
			t.Fatalf("ValidateEffortValue(%q) = %q, want %q", valid, got, strings.TrimSpace(valid))
		}
	}
	for _, bad := range []string{"turbo", "HIGH", "extreme", "low\n/exit"} {
		if _, err := ValidateEffortValue(bad); err == nil {
			t.Fatalf("ValidateEffortValue(%q) = nil, want error", bad)
		}
	}
}

func TestValidateSendEffortGuards(t *testing.T) {
	running := proto.Session{
		SessionID: "s1",
		Status:    proto.StatusIdle,
		Efforts:   []string{"low", "high", "max"},
		Capabilities: &proto.SessionCapabilities{
			Read:  true,
			Send:  true,
			Modes: proto.CanModes(true),
			Model: proto.Bool(true),
		},
	}

	if err := ValidateSendEffort(running, "Codex", "Studio", "", false, false, false); err != nil {
		t.Fatalf("empty effort should pass: %v", err)
	}
	if err := ValidateSendEffort(running, "Codex", "Studio", "low", false, false, false); err != nil {
		t.Fatalf("supported effort on running agent should pass: %v", err)
	}
	if err := ValidateSendEffort(running, "Codex", "Studio", "auto", false, false, false); err != nil {
		t.Fatalf("auto effort on running agent should pass: %v", err)
	}

	refusals := []struct {
		name      string
		sess      proto.Session
		effort    string
		resume    bool
		isStopped bool
		isExit    bool
		want      string
	}{
		{"exit command", running, "low", false, false, true, "/exit or /quit"},
		{"stopped session", running, "low", false, true, false, "only adjusts a running Agent"},
		{"offline status", proto.Session{SessionID: "s1", Status: proto.StatusOffline}, "low", false, false, false, "only adjusts a running Agent"},
		{"resume flag", running, "low", true, false, false, "cannot be combined with resume"},
		{"unsupported effort", running, "xhigh", false, false, false, "supported: low, high, max"},
		{
			"modes=false without efforts or model",
			proto.Session{
				SessionID:      "s1",
				Status:         proto.StatusIdle,
				ReadOnlyReason: "desktop app",
				Capabilities:   &proto.SessionCapabilities{Send: true, Modes: proto.CanModes(false), Model: proto.Bool(false)},
			},
			"high", false, false, false, "desktop app",
		},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSendEffort(tc.sess, "Codex", "Studio", tc.effort, tc.resume, tc.isStopped, tc.isExit)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestNeedsApplyAndCompensateSendEffort(t *testing.T) {
	sess := proto.Session{SessionID: "s1", Status: proto.StatusIdle, Effort: "high"}
	if NeedsEffortApply(sess, "") {
		t.Fatalf("empty effort should not apply")
	}
	if NeedsEffortApply(sess, "high") {
		t.Fatalf("matching effort should be a no-op")
	}
	pendingLow := "low"
	sessWithPending := sess
	sessWithPending.PendingEffort = &pendingLow
	if !NeedsEffortApply(sessWithPending, "high") {
		t.Fatalf("matching confirmed effort with different PendingEffort must still apply to clear pending_effort")
	}
	if !NeedsEffortApply(sess, "low") {
		t.Fatalf("different effort should apply")
	}
	if !NeedsEffortApply(sess, "auto") {
		t.Fatalf("auto effort should always forward to node")
	}

	// 1. No-op when effort already matches -> zero RPCs.
	called := 0
	note, mutated, queued, err := ApplySendEffort(context.Background(), func(_ context.Context, _ map[string]any, _ any) error {
		called++
		return nil
	}, sess, "Codex", "Studio", "high")
	if err != nil || note != "" || mutated || queued || called != 0 {
		t.Fatalf("no-op apply = (%q, %v, %v, %v, calls=%d), want empty/false and 0 calls", note, mutated, queued, err, called)
	}

	// 2. Applied immediately -> sends session_id, effort & queue_effort:true, returns receipt note and mutated=true.
	var gotParams map[string]any
	note, mutated, queued, err = ApplySendEffort(context.Background(), func(_ context.Context, params map[string]any, _ any) error {
		gotParams = params
		return nil
	}, sess, "Codex", "Studio", "low")
	if err != nil || !mutated || queued || note != " Effort set to low." {
		t.Fatalf("applied = (%q, %v, %v, %v), want ' Effort set to low.', true, false, nil", note, mutated, queued, err)
	}
	if gotParams["session_id"] != "s1" || gotParams["effort"] != "low" || gotParams["queue_effort"] != true {
		t.Fatalf("unexpected RPC params: %+v", gotParams)
	}

	// 3. PendingEffort queued when agent is mid-turn.
	note, mutated, queued, err = ApplySendEffort(context.Background(), func(_ context.Context, _ map[string]any, out any) error {
		r := out.(*struct {
			Changed       *bool  `json:"changed"`
			Applied       string `json:"applied"`
			PendingEffort string `json:"pending_effort"`
		})
		r.PendingEffort = "max"
		return nil
	}, sess, "Codex", "Studio", "max")
	if err != nil || !mutated || !queued || note != " Effort max queued for end of current turn." {
		t.Fatalf("queued = (%q, %v, %v, %v)", note, mutated, queued, err)
	}

	// 4. Stopped-session deferred save (applied="resume") must fail closed before sending.
	_, mutated, queued, err = ApplySendEffort(context.Background(), func(_ context.Context, _ map[string]any, out any) error {
		r := out.(*struct {
			Changed       *bool  `json:"changed"`
			Applied       string `json:"applied"`
			PendingEffort string `json:"pending_effort"`
		})
		r.Applied = "resume"
		return nil
	}, sess, "Codex", "Studio", "low")
	if err == nil || mutated || queued || !strings.Contains(err.Error(), "deferred effort") {
		t.Fatalf("deferred resume apply = (mutated=%v, queued=%v, err=%v), want fail-closed error", mutated, queued, err)
	}

	// 5. Node error fails closed with "nothing was sent".
	_, mutated, queued, err = ApplySendEffort(context.Background(), func(_ context.Context, _ map[string]any, _ any) error {
		return errors.New("unsupported runtime")
	}, sess, "Codex", "Studio", "low")
	if err == nil || mutated || queued || !strings.Contains(err.Error(), "nothing was sent") {
		t.Fatalf("expected fail-closed error, got mutated=%v queued=%v err=%v", mutated, queued, err)
	}

	// 6. CompensateSendEffort restores prior effort when send failed cleanly and owner hasn't changed effort.
	var restored map[string]any
	baseErr := errors.New("dialog_open")
	gotErr := CompensateSendEffort(context.Background(), func(_ context.Context, p map[string]any, _ any) error {
		restored = p
		return nil
	}, proto.Session{SessionID: "s1", Effort: "low"}, "high", "", "low", false, false, baseErr, false)
	if !errors.Is(gotErr, baseErr) || strings.Contains(gotErr.Error(), "already updated") {
		t.Fatalf("clean restore err = %v", gotErr)
	}
	if restored["effort"] != "high" || restored["queue_effort"] != true {
		t.Fatalf("expected restore to 'high' with queue_effort:true, got %+v", restored)
	}

	// 7. CompensateSendEffort clears pending_effort on queued failure (latest.Effort stays prior, latest.PendingEffort holds requested).
	restored = nil
	pendingMax := "max"
	gotErr = CompensateSendEffort(context.Background(), func(_ context.Context, p map[string]any, _ any) error {
		restored = p
		return nil
	}, proto.Session{SessionID: "s1", Effort: "high", PendingEffort: &pendingMax}, "high", "", "max", true, false, baseErr, false)
	if !errors.Is(gotErr, baseErr) || strings.Contains(gotErr.Error(), "remains queued") {
		t.Fatalf("queued clean restore err = %v", gotErr)
	}
	if restored["effort"] != "high" || restored["queue_effort"] != true {
		t.Fatalf("expected pending_effort clear via prior 'high', got %+v", restored)
	}

	// 8. CompensateSendEffort preserves intervening owner change on queued effort and says "remains queued".
	restored = nil
	pendingOther := "minimal"
	gotErr = CompensateSendEffort(context.Background(), func(_ context.Context, p map[string]any, _ any) error {
		restored = p
		return nil
	}, proto.Session{SessionID: "s1", Effort: "high", PendingEffort: &pendingOther}, "high", "", "max", true, false, baseErr, false)
	if restored != nil || !strings.Contains(gotErr.Error(), "effort max remains queued") {
		t.Fatalf("queued owner-changed compensation = (restored=%+v, err=%v)", restored, gotErr)
	}

	// 9. CompensateSendEffort preserves intervening owner change on confirmed effort and annotates error.
	restored = nil
	gotErr = CompensateSendEffort(context.Background(), func(_ context.Context, p map[string]any, _ any) error {
		restored = p
		return nil
	}, proto.Session{SessionID: "s1", Effort: "max"}, "high", "", "low", false, false, baseErr, false)
	if restored != nil || !strings.Contains(gotErr.Error(), "already updated to low") {
		t.Fatalf("owner-changed compensation = (restored=%+v, err=%v)", restored, gotErr)
	}

	// 10. CompensateSendEffort restores a pre-existing owner PendingEffort when our send cleared it back to priorConfirmed.
	restored = nil
	gotErr = CompensateSendEffort(context.Background(), func(_ context.Context, p map[string]any, out any) error {
		restored = p
		r := out.(*struct {
			Applied       string `json:"applied"`
			PendingEffort string `json:"pending_effort"`
		})
		r.PendingEffort = "low"
		return nil
	}, proto.Session{SessionID: "s1", Effort: "high"}, "high", "low", "high", false, false, baseErr, false)
	if restored["effort"] != "low" || !strings.Contains(gotErr.Error(), "restoring prior effort low remains queued") {
		t.Fatalf("restore pre-existing pending = (restored=%+v, err=%v)", restored, gotErr)
	}

	// 11. CompensateSendEffort reports deferred restore when reply.Applied == "resume".
	restored = nil
	gotErr = CompensateSendEffort(context.Background(), func(_ context.Context, p map[string]any, out any) error {
		restored = p
		r := out.(*struct {
			Applied       string `json:"applied"`
			PendingEffort string `json:"pending_effort"`
		})
		r.Applied = "resume"
		return nil
	}, proto.Session{SessionID: "s1", Effort: "low"}, "high", "", "low", false, false, baseErr, false)
	if restored["effort"] != "high" || !strings.Contains(gotErr.Error(), "deferred to next start") {
		t.Fatalf("deferred restore = (restored=%+v, err=%v)", restored, gotErr)
	}

	// 12. CompensateSendEffort skips restore when session stopped or offline, and is a no-op if already back at priorConfirmed.
	restored = nil
	gotErr = CompensateSendEffort(context.Background(), func(_ context.Context, p map[string]any, _ any) error {
		restored = p
		return nil
	}, proto.Session{SessionID: "s1", Status: proto.StatusOffline, Effort: "low"}, "high", "", "low", false, false, baseErr, false)
	if restored != nil || !strings.Contains(gotErr.Error(), "already updated to low") {
		t.Fatalf("offline skip restore = (restored=%+v, err=%v)", restored, gotErr)
	}
	restored = nil
	gotErr = CompensateSendEffort(context.Background(), func(_ context.Context, p map[string]any, _ any) error {
		restored = p
		return nil
	}, proto.Session{SessionID: "s1", Effort: "high"}, "high", "", "max", true, false, baseErr, false)
	if restored != nil || gotErr != baseErr {
		t.Fatalf("already-at-prior no-op = (restored=%+v, err=%v)", restored, gotErr)
	}
}

func TestPriorEffortSnapshotAndWaitPendingEffort(t *testing.T) {
	pend := " max "
	conf, gotPend := PriorEffortSnapshot(proto.Session{Effort: " high ", PendingEffort: &pend})
	if conf != "high" || gotPend != "max" {
		t.Fatalf("PriorEffortSnapshot = (%q, %q), want (high, max)", conf, gotPend)
	}

	// Waits past a lagging pre-pending fleet cache row before settling.
	polls := 0
	settled, err := WaitPendingEffort(context.Background(), func(_ context.Context) (proto.Session, error) {
		polls++
		switch polls {
		case 1:
			return proto.Session{SessionID: "s1", Status: proto.StatusWorking, Effort: "high"}, nil
		case 2:
			p := "max"
			return proto.Session{SessionID: "s1", Status: proto.StatusWorking, Effort: "high", PendingEffort: &p}, nil
		default:
			return proto.Session{SessionID: "s1", Status: proto.StatusIdle, Effort: "max"}, nil
		}
	}, nil, "max", 500*time.Millisecond, 5*time.Millisecond)
	if err != nil || settled.Effort != "max" || polls != 3 {
		t.Fatalf("WaitPendingEffort settle = (%+v, %v, polls=%d)", settled, err, polls)
	}

	// Fails immediately on EffortChangeFailed.
	_, err = WaitPendingEffort(context.Background(), func(_ context.Context) (proto.Session, error) {
		p := "max"
		return proto.Session{SessionID: "s1", Status: proto.StatusIdle, Effort: "high", PendingEffort: &p, EffortChangeFailed: true}, nil
	}, nil, "max", 500*time.Millisecond, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "queued effort change failed") {
		t.Fatalf("WaitPendingEffort failed = %v", err)
	}

	// Fails immediately when Agent stops.
	_, err = WaitPendingEffort(context.Background(), func(_ context.Context) (proto.Session, error) {
		p := "max"
		return proto.Session{SessionID: "s1", Status: proto.StatusOffline, PendingEffort: &p}, nil
	}, nil, "max", 500*time.Millisecond, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "Agent stopped") {
		t.Fatalf("WaitPendingEffort offline = %v", err)
	}

	// Times out cleanly when pending_effort stays set or cache never catches up.
	_, err = WaitPendingEffort(context.Background(), func(_ context.Context) (proto.Session, error) {
		p := "max"
		return proto.Session{SessionID: "s1", Status: proto.StatusWorking, PendingEffort: &p}, nil
	}, nil, "max", 25*time.Millisecond, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out waiting for queued effort") {
		t.Fatalf("WaitPendingEffort timeout = %v", err)
	}
	_, err = WaitPendingEffort(context.Background(), func(_ context.Context) (proto.Session, error) {
		return proto.Session{SessionID: "s1", Status: proto.StatusWorking, Effort: "high"}, nil
	}, nil, "max", 25*time.Millisecond, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out waiting for queued effort") {
		t.Fatalf("WaitPendingEffort stale-cache timeout = %v", err)
	}
}

func TestSendWithEffortWaitRetriesWithFreshMsgID(t *testing.T) {
	pendingErr := errors.New("effort_change_pending")
	var seenIDs []string
	pollCalls, revalidated := 0, 0
	params := map[string]any{"session_id": "s1", "client_msg_id": "asend_first", "wait_for_effort": true}
	err := SendWithEffortWait(
		context.Background(),
		func(_ context.Context) (proto.Session, error) {
			pollCalls++
			if pollCalls == 1 {
				p := "max"
				return proto.Session{SessionID: "s1", Status: proto.StatusWorking, Effort: "high", PendingEffort: &p}, nil
			}
			return proto.Session{SessionID: "s1", Status: proto.StatusIdle, Effort: "max"}, nil
		},
		func(_ context.Context) error {
			revalidated++
			return nil
		},
		func(_ context.Context, p map[string]any) error {
			id, _ := p["client_msg_id"].(string)
			seenIDs = append(seenIDs, id)
			if len(seenIDs) == 1 {
				return pendingErr
			}
			return nil
		},
		func() string { return "asend_retry_2" },
		func(e error) bool { return errors.Is(e, pendingErr) },
		nil,
		"max",
		params,
		500*time.Millisecond,
		5*time.Millisecond,
	)
	if err != nil {
		t.Fatalf("SendWithEffortWait err = %v", err)
	}
	if revalidated != 1 || len(seenIDs) != 2 || seenIDs[0] != "asend_first" || seenIDs[1] != "asend_retry_2" {
		t.Fatalf("revalidated=%d seen client_msg_ids=%v", revalidated, seenIDs)
	}
	if params["client_msg_id"] != "asend_retry_2" {
		t.Fatalf("params client_msg_id = %v, want asend_retry_2", params["client_msg_id"])
	}

	// Rejects retry when an observed pending_effort clears to a different effort (except "auto").
	sends, superPolls := 0, 0
	err = SendWithEffortWait(
		context.Background(),
		func(_ context.Context) (proto.Session, error) {
			superPolls++
			if superPolls == 1 {
				p := "max"
				return proto.Session{SessionID: "s1", Status: proto.StatusWorking, Effort: "high", PendingEffort: &p}, nil
			}
			return proto.Session{SessionID: "s1", Status: proto.StatusIdle, Effort: "minimal"}, nil
		},
		func(_ context.Context) error { return nil },
		func(_ context.Context, _ map[string]any) error {
			sends++
			return pendingErr
		},
		func() string { return "asend_never" },
		func(e error) bool { return errors.Is(e, pendingErr) },
		nil,
		"max",
		map[string]any{"client_msg_id": "asend_1"},
		500*time.Millisecond,
		5*time.Millisecond,
	)
	if !errors.Is(err, ErrEffortSuperseded) || sends != 1 {
		t.Fatalf("mismatched settled effort = (err=%v, sends=%d), want ErrEffortSuperseded and 1 send", err, sends)
	}

	// Rejects retry when target revalidation fails after pending_effort clears.
	sends = 0
	revalErr := errors.New("supervision changed")
	err = SendWithEffortWait(
		context.Background(),
		func(_ context.Context) (proto.Session, error) {
			return proto.Session{SessionID: "s1", Status: proto.StatusIdle, Effort: "max"}, nil
		},
		func(_ context.Context) error { return revalErr },
		func(_ context.Context, _ map[string]any) error {
			sends++
			return pendingErr
		},
		func() string { return "asend_never" },
		func(e error) bool { return errors.Is(e, pendingErr) },
		nil,
		"max",
		map[string]any{"client_msg_id": "asend_1"},
		500*time.Millisecond,
		5*time.Millisecond,
	)
	if !errors.Is(err, revalErr) || sends != 1 {
		t.Fatalf("revalidation failure = (err=%v, sends=%d), want revalErr and 1 send", err, sends)
	}

	// Allows "auto" regardless of settled effort string.
	sends = 0
	err = SendWithEffortWait(
		context.Background(),
		func(_ context.Context) (proto.Session, error) {
			return proto.Session{SessionID: "s1", Status: proto.StatusIdle, Effort: "medium"}, nil
		},
		func(_ context.Context) error { return nil },
		func(_ context.Context, _ map[string]any) error {
			sends++
			if sends == 1 {
				return pendingErr
			}
			return nil
		},
		func() string { return "asend_auto_2" },
		func(e error) bool { return errors.Is(e, pendingErr) },
		nil,
		"auto",
		map[string]any{"client_msg_id": "asend_auto_1"},
		500*time.Millisecond,
		5*time.Millisecond,
	)
	if err != nil || sends != 2 {
		t.Fatalf("auto effort retry = (err=%v, sends=%d), want nil and 2 sends", err, sends)
	}
}

func TestDecodeAgentModesArgsValidation(t *testing.T) {
	bad := []struct {
		name string
		raw  string
		want string
	}{
		{"empty changes", `{"machine":"mac","session_id":"s1"}`, "at least one of model, effort, or permission_mode"},
		{"unknown launcher", `{"machine":"mac","session_id":"s1","launcher":"other","model":"opus"}`, "unknown field"},
		{"unknown ultracode", `{"machine":"mac","session_id":"s1","ultracode":true}`, "unknown field"},
		{"unknown service_tier", `{"machine":"mac","session_id":"s1","service_tier":"fast"}`, "unknown field"},
		{"trailing JSON", `{"machine":"mac","session_id":"s1","model":"opus"}{}`, "exactly one JSON object"},
		{"invalid permission_mode", `{"machine":"mac","session_id":"s1","permission_mode":"root"}`, "invalid permission_mode"},
		{"invalid effort", `{"machine":"mac","session_id":"s1","effort":"turbo"}`, "invalid effort"},
		{"control char in model", `{"machine":"mac","session_id":"s1","model":"opus\n/exit"}`, "control characters"},
		{"oversized model", `{"machine":"mac","session_id":"s1","model":"` + strings.Repeat("a", 201) + `"}`, "exceeds"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, _, _, err := DecodeAgentModesArgs([]byte(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestAgentModesNotes(t *testing.T) {
	for _, c := range []struct {
		applied, pendingEffort string
		queued                 bool
		want                   []string
	}{
		{"now", "", false, nil},
		{"restart", "", false, []string{"permission_mode restart queued for the end of the current turn"}},
		{"resume", "", false, []string{"saved to take effect on next start"}},
		{"", "high", false, []string{"effort high queued for the end of the current turn"}},
		// an Antigravity model (or effort variant) picked while its turn runs (#38181)
		{"", "", true, []string{"model change queued for the end of the current turn"}},
		{"restart", "", true, []string{"permission_mode restart queued for the end of the current turn", "model change queued for the end of the current turn"}},
	} {
		if got := AgentModesNotes(c.applied, c.pendingEffort, c.queued); !slices.Equal(got, c.want) {
			t.Errorf("AgentModesNotes(%q, %q, %v) = %q, want %q", c.applied, c.pendingEffort, c.queued, got, c.want)
		}
	}
}
