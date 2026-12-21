package modelpool

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidModesStateReconcile generates runtime replies and checks the reconciliation rules: unknown/equal/empty
// replies never adopt, inbox replies never land on auto/plan/bypass, and only a normal auto->bypass reply degrades.
func TestRapidModesStateReconcile(t *testing.T) {
	modes := []string{"default", "acceptEdits", "plan", "auto", proto.ModeBypass, "dontAsk", "yolo", ""}
	rapid.Check(t, func(rt *rapid.T) {
		reply := rapid.SampledFrom(modes).Draw(rt, "reply")
		requested := rapid.SampledFrom(modes).Draw(rt, "requested")
		current := rapid.SampledFrom(modes).Draw(rt, "current")
		isInbox := rapid.Bool().Draw(rt, "inbox")
		isGuest := rapid.Bool().Draw(rt, "guest")

		got, degraded := ReconcileRuntimeMode(reply, requested, current, isInbox, isGuest)

		// The effective mode is always a known permission mode or the unchanged current.
		if got != current && !containsMode(got) {
			rt.Fatalf("effective mode %q not known/current", got)
		}
		if degraded {
			if isInbox || isGuest || requested != "auto" || got != proto.ModeBypass {
				rt.Fatalf("unexpected degradation: reply=%q req=%q cur=%q inbox=%v guest=%v got=%q", reply, requested, current, isInbox, isGuest, got)
			}
		}
		// An inbox reply that the rules forbid must be ignored (effective stays current).
		if isInbox && (reply == "auto" || reply == proto.ModePlan || (requested != proto.ModeBypass && reply == proto.ModeBypass)) &&
			reply != "" && reply != current && containsMode(reply) {
			if got != current {
				rt.Fatalf("inbox forbidden reply %q adopted as %q", reply, got)
			}
		}
		// Guest escalation predicate is total and exact.
		if GuestModeEscalation(reply) != (reply != "" && reply != proto.ModeDefault) {
			rt.Fatalf("GuestModeEscalation(%q) mismatch", reply)
		}
	})
}

func containsMode(m string) bool {
	for _, x := range proto.PermissionModes {
		if x == m {
			return true
		}
	}
	return false
}

// TestRapidModesStateStoppedPatch checks the diff predicate against an independent comparison of the same inputs.
func TestRapidModesStateStoppedPatch(t *testing.T) {
	modes := []string{"", "plan", "auto", proto.ModeBypass}
	efforts := []string{"", "low", "high", "auto"}
	models := []string{"", "sonnet", "opus"}
	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom(modes).Draw(rt, "mode")
		effort := rapid.SampledFrom(efforts).Draw(rt, "effort")
		reqModel := rapid.SampledFrom(models).Draw(rt, "reqModel")
		storedModel := rapid.SampledFrom(models).Draw(rt, "storedModel")
		prevMode := rapid.SampledFrom(modes).Draw(rt, "prevMode")
		prevEffort := rapid.SampledFrom(efforts).Draw(rt, "prevEffort")
		prevModel := rapid.SampledFrom(models).Draw(rt, "prevModel")
		now := rapid.IntRange(1, 1<<62).Draw(rt, "now")

		p := NewStoppedSettingsPatch(mode, effort, reqModel, storedModel, int64(now), prevMode, prevEffort, prevModel)
		wantChanged := (mode != "" && mode != prevMode) ||
			(effort != "" && effort != prevEffort) ||
			(reqModel != "" && storedModel != prevModel)
		if p.ChangedAny() != wantChanged {
			rt.Fatalf("ChangedAny=%v want %v", p.ChangedAny(), wantChanged)
		}
		if p.SetMode() != (mode != "") || p.Mode() != mode || p.ModeAt() != int64(now) {
			rt.Fatalf("mode patch wrong: %+v", p)
		}
		if p.SetEffort() != (effort != "") || p.Effort() != effort {
			rt.Fatalf("effort patch wrong: %+v", p)
		}
		if p.SetModel() != (reqModel != "") || p.Model() != storedModel {
			rt.Fatalf("model patch wrong: %+v", p)
		}
	})
}

// TestRapidModesStateWritePatch verifies the field-diff patch only marks a field changed when the current value
// differs and the requested write is non-empty.
func TestRapidModesStateWritePatch(t *testing.T) {
	strings := []string{"", "a", "b", "plan", "high"}
	rapid.Check(t, func(rt *rapid.T) {
		curCwd := rapid.SampledFrom(strings).Draw(rt, "curCwd")
		curMode := rapid.SampledFrom(strings).Draw(rt, "curMode")
		curExplicit := rapid.Bool().Draw(rt, "curExplicit")
		curEffort := rapid.SampledFrom(strings).Draw(rt, "curEffort")
		curModelEffort := rapid.SampledFrom(strings).Draw(rt, "curModelEffort")
		cwd := rapid.SampledFrom(strings).Draw(rt, "cwd")
		mode := rapid.SampledFrom(strings).Draw(rt, "mode")
		effort := rapid.SampledFrom(strings).Draw(rt, "effort")
		explicit := rapid.Bool().Draw(rt, "explicit")
		modelEffort := rapid.Bool().Draw(rt, "modelEffort")

		p := PlanModesWrite(curCwd, curMode, curExplicit, curEffort, curModelEffort, cwd, mode, effort, explicit, modelEffort)

		wantChanged := (curCwd == "" && cwd != "") ||
			(mode != "" && curMode != mode) ||
			(explicit && mode != "" && !curExplicit) ||
			(effort != "" && curEffort != effort) ||
			(modelEffort && effort != "" && curModelEffort != effort)
		if p.Changed() != wantChanged {
			rt.Fatalf("Changed=%v want %v patch=%+v", p.Changed(), wantChanged, p)
		}
		if p.SetCwd() && (curCwd != "" || cwd == "") {
			rt.Fatal("SetCwd inconsistent")
		}
		if p.SetAppMode() && (mode == "" || curMode == mode) {
			rt.Fatal("SetAppMode inconsistent")
		}
		if p.SetExplicit() && !(explicit && mode != "" && !curExplicit) {
			rt.Fatal("SetExplicit inconsistent")
		}
	})
}

// TestRapidModesStateMerge checks timestamp precedence: a strictly newer memory value wins, and dispatch readonly
// forces plan mode regardless of inputs.
func TestRapidModesStateMerge(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	rapid.Check(t, func(rt *rapid.T) {
		tMode := rapid.SampledFrom([]string{"default", "plan", "auto", "weird"}).Draw(rt, "tMode")
		tEffort := rapid.SampledFrom([]string{"low", "high", "medium"}).Draw(rt, "tEffort")
		tModeAt := base.Add(time.Duration(rapid.IntRange(0, 1000).Draw(rt, "tModeDelta")) * time.Second)
		tEffortAt := base.Add(time.Duration(rapid.IntRange(0, 1000).Draw(rt, "tEffortDelta")) * time.Second)
		memMode := rapid.SampledFrom([]string{"plan", "auto", "bypassPermissions", ""}).Draw(rt, "memMode")
		memEffort := rapid.SampledFrom([]string{"low", "max", ""}).Draw(rt, "memEffort")
		memModeAt := base.Add(time.Duration(rapid.IntRange(0, 2000).Draw(rt, "memModeDelta")) * time.Second)
		memEffortAt := base.Add(time.Duration(rapid.IntRange(0, 2000).Draw(rt, "memEffortDelta")) * time.Second)
		readonly := rapid.Bool().Draw(rt, "readonly")

		in := NewModeMerge(
			tMode, tEffort, "", tModeAt, tEffortAt, false,
			"", "", false, false,
			memMode, memEffort, memModeAt, memEffortAt,
			"", time.Time{}, readonly,
		)
		mode, _ := MergeModes(in)
		if readonly && mode != proto.ModePlan {
			rt.Fatalf("dispatch readonly must force plan, got %q", mode)
		}
		// A newer non-empty memory mode overrides the transcript; an older one does not.
		if memMode != "" && memModeAt.After(tModeAt) && !readonly {
			if mode != memMode {
				rt.Fatalf("newer memory mode %q not adopted, got %q", memMode, mode)
			}
		}
	})

	// Confirmed observation newer than the effective effort timestamp wins.
	rapid.Check(t, func(rt *rapid.T) {
		effortAt := base
		observedAt := base.Add(time.Duration(rapid.IntRange(1, 500).Draw(rt, "obsDelta")) * time.Second)
		in := NewModeMerge(
			"default", "low", "", effortAt, effortAt, false,
			"", "", false, false,
			"", "", time.Time{}, time.Time{},
			"xhigh", observedAt, false,
		)
		_, effort := MergeModes(in)
		if effort != "xhigh" {
			rt.Fatalf("newer confirmed observation should win, got %q", effort)
		}
	})
}

// TestRapidModesStatePartial applies the partial-error classifier to generated codes/reasons and verifies the flags
// are always set and the key stays in the partial namespace.
func TestRapidModesStatePartial(t *testing.T) {
	codes := []string{"", "not_delivered", "dialog_open", proto.CodeModesBypassUnavailable, "other_code"}
	reasons := []string{"", "terminal_finished", "network"}
	rapid.Check(t, func(rt *rapid.T) {
		code := rapid.SampledFrom(codes).Draw(rt, "code")
		reason := rapid.SampledFrom(reasons).Draw(rt, "reason")
		orig := rapid.String().Draw(rt, "orig")
		data := map[string]json.RawMessage{}
		if reason != "" {
			data["reason"] = rawJSON(reason)
		}
		key, appendOrig := ApplyPartialMode(data, code, orig, "unknown", "not_delivered")
		var flags struct {
			Delivered string `json:"delivered"`
			Partial   bool   `json:"partial"`
			Retryable bool   `json:"retryable"`
		}
		_ = json.Unmarshal(rawJSON(data), &flags)
		if flags.Delivered != "unknown" || !flags.Partial || flags.Retryable {
			rt.Fatalf("flags not set: %s", rawJSON(data))
		}
		if key == "" || !startsWith(key, "rpc-errors.") {
			rt.Fatalf("bad key %q", key)
		}
		if appendOrig != (code == "" && orig != "") {
			rt.Fatalf("appendOrig=%v mismatch", appendOrig)
		}
		if _, ok := data["detail"]; !ok && orig != "" {
			rt.Fatal("detail should be populated from origMsg")
		}
		// The terminal_finished reason refines the not-delivered key.
		if code == "not_delivered" && reason == "terminal_finished" && key != "rpc-errors.modes_partial_terminal_finished" {
			rt.Fatalf("key=%q want terminal_finished", key)
		}
	})
}

func startsWith(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// TestRapidModesStateTuiStepAndConfirm checks the step classifier is total and the confirm-key decision follows the
// refresh/slider rules.
func TestRapidModesStateTuiStepAndConfirm(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		screen := rapid.String().Draw(rt, "screen")
		target := rapid.SampledFrom([]string{"plan", "auto", "default", "bypassPermissions", "low"}).Draw(rt, "target")
		step, head := DecideTuiModeStep(screen, target)
		switch step {
		case TuiModeStepDone, TuiModeStepPress, TuiModeStepDialog, TuiModeStepNoComposer:
		default:
			rt.Fatalf("unknown step %q", step)
		}
		if step == TuiModeStepDialog && head == "" {
			// DialogHead may be empty for some dialogs; the node only adds data when non-empty, so this is allowed.
		}
		if step == TuiModeStepDone && TuiMode(screen) != target {
			rt.Fatal("Done but current mode differs")
		}

		picker := rapid.SampledFrom([]string{"", "list", "slider", "session-slider"}).Draw(rt, "picker")
		refresh := rapid.Bool().Draw(rt, "refresh")
		refreshed := rapid.String().Draw(rt, "refreshed")
		key, notOpen := EffortConfirmKey(picker, refresh, refreshed)
		if refresh {
			if notOpen && key != "" {
				rt.Fatal("notOpen must carry empty key")
			}
			if !notOpen && key != "s" && key != "enter" {
				rt.Fatalf("refresh key %q", key)
			}
		} else {
			if notOpen {
				rt.Fatal("non-refresh never reports notOpen")
			}
			want := "s"
			if picker == "slider" {
				want = "enter"
			}
			if key != want {
				rt.Fatalf("confirm key %q want %q", key, want)
			}
		}
	})
}
