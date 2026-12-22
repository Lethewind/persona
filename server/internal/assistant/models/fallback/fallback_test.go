package fallback

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestValidateTargets(t *testing.T) {
	if err := ValidateTargets("auto", nil); !errors.Is(err, ErrValidation) {
		t.Fatalf("empty targets err = %v, want ErrValidation", err)
	}
	tooMany := make([]proto.FallbackTarget, MaxTargets+1)
	for i := range tooMany {
		tooMany[i] = proto.FallbackTarget{Provider: "gw", Model: "m" + string(rune('a'+i))}
	}
	if err := ValidateTargets("auto", tooMany); !errors.Is(err, ErrValidation) {
		t.Fatalf("oversized targets err = %v, want ErrValidation", err)
	}
	if err := ValidateTargets("auto", []proto.FallbackTarget{{Provider: "auto", Model: "m1"}}); !errors.Is(err, ErrValidation) {
		t.Fatalf("self-reference err = %v, want ErrValidation", err)
	}
	if err := ValidateTargets("auto", []proto.FallbackTarget{{Provider: "gw", Model: "m1"}, {Provider: "launcher.gw", Model: "m1"}}); !errors.Is(err, ErrValidation) {
		t.Fatalf("duplicate target err = %v, want ErrValidation", err)
	}
	if err := ValidateTargets("auto", []proto.FallbackTarget{{Provider: "gw", Model: "m1", Effort: "bogus"}}); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid effort err = %v, want ErrValidation", err)
	}
	if err := ValidateTargets("auto", []proto.FallbackTarget{{Provider: "gw", Model: "bad\nmodel"}}); !errors.Is(err, ErrValidation) {
		t.Fatalf("control char model err = %v, want ErrValidation", err)
	}
	if err := ValidateTargets("auto", []proto.FallbackTarget{
		{Provider: "gw1", Model: "m1", Effort: "off"},
		{Provider: "launcher.gw2", Model: "m2", Effort: "low"},
	}); err != nil {
		t.Fatalf("valid targets unexpected err = %v", err)
	}
}

func TestValidateGraphAndExpand(t *testing.T) {
	cycle := []proto.ManagedLauncher{
		{Name: "a", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.b"}}},
		{Name: "b", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.a"}}},
	}
	if err := ValidateGraph(cycle); !errors.Is(err, ErrValidation) {
		t.Fatalf("cycle err = %v, want ErrValidation", err)
	}
	tooDeep := []proto.ManagedLauncher{
		{Name: "f1", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.f2"}}},
		{Name: "f2", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.f3"}}},
		{Name: "f3", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.f4"}}},
		{Name: "f4", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.f5"}}},
		{Name: "f5", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.gw"}}},
	}
	if err := ValidateGraph(tooDeep); !errors.Is(err, ErrValidation) {
		t.Fatalf("depth > MaxDepth err = %v, want ErrValidation", err)
	}

	dag := []proto.ManagedLauncher{
		{Name: "inner", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{
			{Provider: "gw1", Model: "m1", Effort: "off"},
			{Provider: "gw2", Model: "m2"},
		}},
		{Name: "outer", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{
			{Provider: "inner", Effort: "low"},
			{Provider: "gw1", Model: "m1", Effort: "off"}, // duplicate leaf deduped
			{Provider: "gw3"},
		}},
	}
	if err := ValidateGraph(dag); err != nil {
		t.Fatalf("valid DAG err = %v", err)
	}
	got := Expand(dag, "outer", "", "medium")
	if len(got) != 3 {
		t.Fatalf("Expand len = %d (%+v), want 3", len(got), got)
	}
	if got[0] != (proto.FallbackTarget{Provider: "launcher.gw1", Model: "m1", Effort: "off"}) {
		t.Fatalf("leaf 0 = %+v", got[0])
	}
	if got[1] != (proto.FallbackTarget{Provider: "launcher.gw2", Model: "m2", Effort: "low"}) {
		t.Fatalf("leaf 1 = %+v", got[1])
	}
	if got[2] != (proto.FallbackTarget{Provider: "launcher.gw3", Model: "", Effort: "medium"}) {
		t.Fatalf("leaf 2 = %+v", got[2])
	}

	refs := DirectReferences(dag, "launcher.gw1")
	if len(refs) != 2 {
		t.Fatalf("DirectReferences = %v, want 2 refs", refs)
	}
	names := ExpandLauncherNames(dag, []string{"outer", "gw4"})
	if len(names) != 4 || names[0] != "gw1" || names[1] != "gw2" || names[2] != "gw3" || names[3] != "gw4" {
		t.Fatalf("ExpandLauncherNames = %v", names)
	}
}

func TestShouldDegrade(t *testing.T) {
	ctx := context.Background()
	canceled, cancel := context.WithCancel(ctx)
	cancel()

	if !ShouldDegrade(ctx, &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota, Until: time.Now().Add(time.Minute)}}, false) {
		t.Fatal("PausedError should degrade")
	}
	if !ShouldDegrade(ctx, ai.ModelUnavailableError(), false) {
		t.Fatal("ModelUnavailableError should degrade")
	}
	if !ShouldDegrade(ctx, ai.ErrImageInputUnsupported, false) {
		t.Fatal("ErrImageInputUnsupported should degrade")
	}
	if !ShouldDegrade(ctx, io.EOF, false) {
		t.Fatal("io.EOF should degrade")
	}
	if !ShouldDegrade(ctx, context.DeadlineExceeded, false) {
		t.Fatal("per-attempt DeadlineExceeded with live caller ctx should degrade")
	}
	if ShouldDegrade(canceled, io.EOF, false) {
		t.Fatal("canceled caller ctx must not degrade")
	}
	if ShouldDegrade(ctx, io.EOF, true) {
		t.Fatal("already-streamed text must not degrade")
	}
	if ShouldDegrade(ctx, &ai.RefusalError{StopReason: "refusal"}, false) {
		t.Fatal("refusal must not degrade")
	}
}

func TestRunChain(t *testing.T) {
	targets := []proto.FallbackTarget{
		{Provider: "launcher.gw1", Model: "m1"},
		{Provider: "launcher.gw2", Model: "m2"},
	}
	t.Run("degrades on transient error", func(t *testing.T) {
		var degraded int
		reply, err := RunChain(context.Background(), ai.Request{}, targets, func(_ context.Context, i int, _ proto.FallbackTarget, _ ai.Request) (ai.Reply, error) {
			if i == 0 {
				return ai.Reply{}, io.EOF
			}
			return ai.Reply{Text: "from-gw2"}, nil
		}, func(_, _ proto.FallbackTarget, _ error) { degraded++ })
		if err != nil || reply.Text != "from-gw2" || degraded != 1 {
			t.Fatalf("reply=%+v err=%v degraded=%d", reply, err, degraded)
		}
	})

	t.Run("does not degrade after streaming text", func(t *testing.T) {
		var calls int
		var seen string
		_, err := RunChain(context.Background(), ai.Request{OnText: func(s string) { seen += s }}, targets, func(_ context.Context, i int, _ proto.FallbackTarget, req ai.Request) (ai.Reply, error) {
			calls++
			req.OnText("partial")
			return ai.Reply{}, io.EOF
		}, nil)
		if !errors.Is(err, io.EOF) || calls != 1 || seen != "partial" {
			t.Fatalf("calls=%d seen=%q err=%v", calls, seen, err)
		}
	})

	t.Run("skips paused target and returns first skip cause if all skipped", func(t *testing.T) {
		pauseErr := &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota, Until: time.Now().Add(time.Minute)}}
		_, err := RunChain(context.Background(), ai.Request{}, targets, func(_ context.Context, _ int, _ proto.FallbackTarget, _ ai.Request) (ai.Reply, error) {
			return ai.Reply{}, WrapSkip(pauseErr)
		}, nil)
		if !errors.Is(err, pauseErr) {
			t.Fatalf("err = %v, want %v", err, pauseErr)
		}
	})
}

func TestValidateGraphFiveNodeCycleAndHelpers(t *testing.T) {
	// 5-node cycle (A->B->C->D->E->A, where MaxDepth == 4) must still report cycle rather than depth.
	cycle5 := []proto.ManagedLauncher{
		{Name: "a", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.b"}}},
		{Name: "b", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.c"}}},
		{Name: "c", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.d"}}},
		{Name: "d", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{{Provider: "launcher.a"}}},
	}
	err := ValidateGraph(cycle5)
	if !errors.Is(err, ErrValidation) || !strings.Contains(strings.ToLower(i18n.Localize(err, i18n.En)), "cycle") {
		t.Fatalf("ValidateGraph 5-node cycle = %v, want cycle validation error", err)
	}

	// Unknown legacy.* ID and whitespace self-ref rejected.
	if err := ValidateTargets("a", []proto.FallbackTarget{{Provider: "legacy.typo"}}); !errors.Is(err, ErrValidation) {
		t.Fatalf("unknown legacy target err = %v, want ErrValidation", err)
	}
	if err := ValidateTargets(" a ", []proto.FallbackTarget{{Provider: "a"}}); !errors.Is(err, ErrValidation) {
		t.Fatalf("whitespace self-ref err = %v, want ErrValidation", err)
	}

	// SelectLauncher honors target-pinned model/effort over caller base.
	got, ok := SelectLauncher(
		[]proto.FallbackTarget{{Provider: "launcher.backup", Model: "m-backup", Effort: "medium"}},
		assistantwire.ModelBinding{Provider: "launcher.auto", Model: "m-base", Effort: "high"},
		func(proto.FallbackTarget) (bool, bool, bool) { return true, true, false },
	)
	if !ok || got.Model != "m-backup" || got.Effort != "medium" {
		t.Fatalf("SelectLauncher = %+v (ok=%v), want m-backup/medium", got, ok)
	}

	// ExpandLimitSuffix strictly emits targets after currentLauncher, never earlier primaries.
	managed := []proto.ManagedLauncher{
		{Name: "chain", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{
			{Provider: "launcher.l1"},
			{Provider: "launcher.l2"},
			{Provider: "launcher.l3"},
		}},
	}
	suffix := ExpandLimitSuffix(managed, "launcher.l2", []string{"launcher.chain"})
	if !slices.Equal(suffix, []string{"l3"}) {
		t.Fatalf("ExpandLimitSuffix(l2) = %v, want [l3]", suffix)
	}
	// A plain name is kept as configured, even the current launcher.
	if plain := ExpandLimitSuffix(managed, "l2", []string{"l2", "chain", "x"}); !slices.Equal(plain, []string{"l2", "l3", "x"}) {
		t.Fatalf("ExpandLimitSuffix(plain) = %v, want [l2 l3 x]", plain)
	}
	allSuffix, allEarlier := ChainSplitAll(managed, []string{"plain", "chain", "chain"}, "l2")
	if !slices.Equal(allSuffix, []string{"l3"}) || !slices.Equal(allEarlier, []string{"l1"}) {
		t.Fatalf("ChainSplitAll(l2) = (%v, %v), want ([l3], [l1])", allSuffix, allEarlier)
	}
	modelChain := []proto.ManagedLauncher{
		{Name: "mchain", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{
			{Provider: "launcher.claude", Model: "model-a"},
			{Provider: "launcher.claude", Model: "model-b"},
			{Provider: "launcher.codex", Model: "model-x"},
		}},
	}
	for _, tc := range []struct {
		name       string
		cur, next  string
		configured []string
		want       bool
	}{
		{"explicit concrete different model", "model-a", "model-b", []string{"claude"}, true},
		{"explicit concrete same model", "model-a", "model-a", []string{"claude"}, false},
		{"explicit different launcher only", "model-a", "model-b", []string{"codex"}, false},
		{"chain forward same launcher", "model-a", "model-b", []string{"launcher.mchain"}, true},
		{"chain backward same launcher", "model-b", "model-a", []string{"launcher.mchain"}, false},
		{"chain unlisted model on same launcher", "model-a", "model-c", []string{"launcher.mchain"}, false},
		{"chain plus explicit concrete", "model-a", "model-c", []string{"mchain", "claude"}, true},
	} {
		if got := AllowsSameLauncherTarget(modelChain, "claude", tc.cur, tc.next, tc.configured); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}

	// TestChain respects canceled context and surfaces ctx error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := TestChain(ctx, []proto.FallbackTarget{{Provider: "launcher.a"}}, func(proto.FallbackTarget) map[string]any {
		t.Fatal("probeOne must not run after ctx cancellation")
		return nil
	})
	if res["ok"] != false || res["error"] == nil || res["error"] == "" {
		t.Fatalf("canceled TestChain = %+v", res)
	}
}
