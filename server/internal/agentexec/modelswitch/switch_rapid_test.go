package modelswitch_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Rapid property checks for the W9-B3 switch/config/recovery rules. These are
// pure decision invariants: idempotence, closed vocabularies and source priority.
// No sleeps; the suite stays fast under -race with RAPID_CHECKS.

func TestRapidModelCommandValidity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		model := rapid.StringMatching(`[a-z][a-z0-9.-]{0,20}`).Draw(t, "model")
		cmd, err := modelswitch.ModelCommand(model)
		if !proto.ValidModelID(strings.TrimSpace(model)) {
			if err == nil {
				t.Fatalf("ModelCommand(%q) unexpectedly accepted invalid id", model)
			}
			return
		}
		if err != nil {
			t.Fatalf("ModelCommand(%q): %v", model, err)
		}
		if want := "/model " + strings.TrimSpace(model); cmd != want {
			t.Fatalf("ModelCommand(%q) = %q, want %q", model, cmd, want)
		}
		// Building the command twice is stable.
		if again, _ := modelswitch.ModelCommand(model); again != cmd {
			t.Fatalf("ModelCommand not idempotent: %q vs %q", cmd, again)
		}
	})
}

func TestRapidModelOutcomeClassification(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		model := rapid.SampledFrom([]string{"opus", "claude-sonnet-4", "gpt-5"}).Draw(t, "model")
		// A confirmation line always classifies as success regardless of noise.
		confirmed := "noise\nSet model to " + model + "\nmore"
		if err := modelswitch.ModelOutcome(confirmed, model); err != nil {
			t.Fatalf("confirmed screen rejected: %v", err)
		}
		// A known refusal phrase always yields a non-unconfirmed error.
		bad := rapid.SampledFrom([]string{"model not found", "Invalid model", "Unknown model", "not available"}).Draw(t, "bad")
		err := modelswitch.ModelOutcome(bad+" "+model, model)
		if err == nil {
			t.Fatalf("refusal screen accepted: %q", bad)
		}
		var unconf modelswitch.ModelUnconfirmed
		if errors.As(err, &unconf) {
			t.Fatalf("refusal phrase %q classified unconfirmed", bad)
		}
		// Empty/neutral screen is unconfirmed, never nil.
		err = modelswitch.ModelOutcome("working...", model)
		if err == nil {
			t.Fatal("neutral screen returned nil")
		}
	})
}

func TestRapidModelPicker(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		withSelect := rapid.Bool().Draw(t, "select")
		withConfirm := rapid.Bool().Draw(t, "confirm")
		screen := "nothing"
		if withSelect {
			screen += " Select model"
		}
		if withConfirm {
			screen += " Enter to confirm Esc to exit"
		}
		got := modelswitch.ModelPicker(screen)
		want := withSelect || withConfirm
		if got != want {
			t.Fatalf("ModelPicker(%q) = %v, want %v", screen, got, want)
		}
	})
}

func TestRapidModelRecordInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		model := rapid.SampledFrom([]string{"opus", "sonnet", "gpt-5"}).Draw(t, "model")
		good := append([]byte("<command-args>"+model+"</command-args>"),
			[]byte(`<local-command-stdout>Set model to `+model)...)
		if !modelswitch.ModelRecordIn(good, model) {
			t.Fatal("well-formed switch record not detected")
		}
		// A different model's command never satisfies this model.
		other := append([]byte("<command-args>other-model</command-args>"),
			[]byte("<local-command-stdout>Set model to other-model")...)
		if modelswitch.ModelRecordIn(other, model) {
			t.Fatal("other model record matched")
		}
		// A later command before stdout invalidates the record.
		stale := append([]byte("<command-args>"+model+"</command-args>"),
			[]byte("<command-name>something</command-name><local-command-stdout>Set model to "+model)...)
		if modelswitch.ModelRecordIn(stale, model) {
			t.Fatal("record with intervening command accepted")
		}
		// Idempotent over repeated scans.
		if modelswitch.ModelRecordIn(good, model) != modelswitch.ModelRecordIn(good, model) {
			t.Fatal("record detection not stable")
		}
	})
}

func TestRapidForwardedModel(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		model := rapid.SampledFrom([]string{"opus", "sonnet"}).Draw(t, "model")
		// Codex app-server overrides the CLI flag: always accepted.
		if err := modelswitch.ForwardedModel("codex", nil, model); err != nil {
			t.Fatalf("codex forwarding rejected: %v", err)
		}
		// Exactly one matching flag passes.
		args := []string{"--model", model, "--verbose"}
		if err := modelswitch.ForwardedModel("claude", args, model); err != nil {
			t.Fatalf("matching --model rejected: %v", err)
		}
		// A pinned conflicting value fails.
		conflict := []string{"--model", "other"}
		if err := modelswitch.ForwardedModel("claude", conflict, model); err == nil {
			t.Fatal("conflicting fixed model accepted")
		}
		// No model flag fails (dropped argument).
		if err := modelswitch.ForwardedModel("claude", []string{"--verbose"}, model); err == nil {
			t.Fatal("missing model flag accepted")
		}
		// Equals form with the right value passes.
		eq := []string{"--model=" + model}
		if err := modelswitch.ForwardedModel("claude", eq, model); err != nil {
			t.Fatalf("equals form rejected: %v", err)
		}
	})
}

func TestRapidIsModelReply(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		model := rapid.SampledFrom([]string{"claude-opus", "<synthetic>", ""}).Draw(t, "model")
		sidechain := rapid.Bool().Draw(t, "sidechain")
		apiErr := rapid.Bool().Draw(t, "apiErr")
		line := []byte(`{"type":"assistant","isSidechain":` + boolStr(sidechain) +
			`,"isApiErrorMessage":` + boolStr(apiErr) +
			`,"message":{"model":"` + model + `"}}`)
		got := modelswitch.IsModelReply(line)
		want := !sidechain && !apiErr && model != "" && model != "<synthetic>"
		if got != want {
			t.Fatalf("IsModelReply(%s) = %v want %v", line, got, want)
		}
		// Non-assistant JSON is never a model reply.
		if modelswitch.IsModelReply([]byte(`{"type":"user"}`)) {
			t.Fatal("user line classified as model reply")
		}
	})
}

func TestRapidFallbackClassification(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		hasFallback := rapid.Bool().Draw(t, "fallback")
		bgWait := rapid.Bool().Draw(t, "bgWait")
		var fb *proto.ModelRefusal
		if hasFallback {
			fb = &proto.ModelRefusal{FallbackModel: "cheap"}
		}
		err := modelswitch.FallbackError(fb, bgWait)
		switch {
		case hasFallback:
			if err != nil {
				t.Fatalf("fallback present but error: %v", err)
			}
		case bgWait:
			if err == nil {
				t.Fatal("background scan pending must be unknown, not nothing")
			}
		default:
			if err == nil {
				t.Fatal("no fallback must be refused as nothing")
			}
		}
	})
}

func TestRapidEngineEffortClosedSet(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		to := rapid.SampledFrom([]string{"claude", "codex", "agy", "other"}).Draw(t, "to")
		effort := rapid.SampledFrom([]string{"", "auto", "low", "medium", "high", "ultra", "bogus"}).Draw(t, "effort")
		err := modelswitch.ValidEngineEffort(to, effort)
		if effort == "" || effort == "auto" {
			if err != nil {
				t.Fatalf("empty/auto effort rejected for %s: %v", to, err)
			}
			return
		}
		switch to {
		case "codex":
			allowed := contains(modelswitch.CodexEffortLevels, effort)
			if allowed && err != nil {
				t.Fatalf("codex level %q rejected: %v", effort, err)
			}
			if !allowed && err == nil {
				t.Fatalf("bogus codex effort %q accepted", effort)
			}
		case "agy":
			allowed := contains(proto.EffortLevels, effort)
			if allowed && err != nil {
				t.Fatalf("agy level %q rejected: %v", effort, err)
			}
			if !allowed && err == nil {
				t.Fatalf("bogus agy effort %q accepted", effort)
			}
		default:
			// Generic vocabulary: only proto levels are valid.
			if contains(proto.EffortLevels, effort) && err != nil {
				t.Fatalf("generic level %q rejected: %v", effort, err)
			}
		}
	})
}

func TestRapidSourcePriority(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		isMain := rapid.Bool().Draw(t, "main")
		strict := rapid.Bool().Draw(t, "strict")
		origin := rapid.SampledFrom([]string{"", "inbox", "task", "user", "channel"}).Draw(t, "origin")
		got := modelswitch.AssistantModelSource(isMain, strict, origin).Role
		want := "main"
		switch {
		case isMain:
			want = "main"
		case origin == "inbox":
			want = "background"
		case strict:
			want = "routine"
		case origin == "task":
			want = "background"
		}
		if got != want {
			t.Fatalf("source role (%v,%v,%q) = %q want %q", isMain, strict, origin, got, want)
		}
		// Origin tool policy only distinguishes inbox.
		policy := modelswitch.AssistantOriginToolPolicy(origin)
		if (origin == "inbox") != (policy == "inbox") {
			t.Fatalf("origin policy mismatch for %q: %q", origin, policy)
		}
	})
}

func TestRapidCodexBareKeyAndOverride(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		key := rapid.StringMatching(`[a-zA-Z0-9_.\-]{0,12}`).Draw(t, "key")
		bare := modelswitch.CodexBareKey(key)
		// Bare keys are non-empty and contain only letters/digits/_/-.
		expected := key != ""
		for _, r := range key {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
				expected = false
			}
		}
		if bare != expected {
			t.Fatalf("CodexBareKey(%q)=%v want %v", key, bare, expected)
		}
		// A valid dotted override merges without error and is reachable.
		cfg := map[string]any{}
		if err := modelhttp.SetCodexOverride(cfg, "model_provider=custom"); err != nil {
			t.Fatalf("override rejected: %v", err)
		}
		if cfg["model_provider"] != "custom" {
			t.Fatalf("override not applied: %#v", cfg)
		}
		// Merge is deep and idempotent-ish: merging same values keeps them.
		modelhttp.MergeCodexConfig(cfg, map[string]any{"model_provider": "custom"})
		if cfg["model_provider"] != "custom" {
			t.Fatal("merge changed scalar")
		}
	})
}

func TestRapidHandoffSpansMonotonic(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(t, "legs")
		now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		legs := make([]proto.EngineLeg, n)
		for i := range legs {
			legs[i] = proto.EngineLeg{SessionID: "s", Agent: "codex", Until: now.Add(time.Duration(i+1) * time.Minute)}
		}
		after := rapid.IntRange(-1, n-1).Draw(t, "after")
		spans := modelswitch.HandoffSpans(legs, after, "cur", "claude")
		// Always one terminal current span.
		if len(spans) == 0 || spans[len(spans)-1].SessionID != "cur" {
			t.Fatalf("bad terminal span: %+v", spans)
		}
		// After timestamps are non-decreasing.
		for i := 1; i < len(spans); i++ {
			if spans[i].After.Before(spans[i-1].After) {
				t.Fatal("span After out of order")
			}
		}
	})
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
