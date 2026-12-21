package reworkescalation

import (
	"testing"
)

// The TUI false-negative from the 2026-12-16 probe: animated spinner frames change
// a counter each redraw, so raw-line dedup saw every frame as a brand-new neutral
// line and the spin detector counted zero calls. Normalization must cluster them.
func TestNormalizeSemanticClustersTUIDynamicFrames(t *testing.T) {
	frames := []string{
		"⠋ thinking… 12s", "⠙ thinking… 13s", "⠹ thinking… 14s", "⠸ thinking… 15s",
		"⠼ thinking… 16s", "⠴ thinking… 17s", "⠦ thinking… 18s", "⠧ thinking… 19s",
	}
	want := NormalizeSemantic(frames[0])
	if want == "" {
		t.Fatal("empty normalization")
	}
	for _, f := range frames[1:] {
		if got := NormalizeSemantic(f); got != want {
			t.Fatalf("TUI frame %q normalized to %q, want cluster %q", f, got, want)
		}
	}
	// Different real work must NOT collapse with the spinner cluster.
	if NormalizeSemantic("在改 main.go 第 3 处") == want {
		t.Fatal("a real edit collapsed into the TUI spinner cluster")
	}
}

func TestMarkStallsThreeAllowedTypes(t *testing.T) {
	events := []StallEvent{
		NewStallEvent(EventConclusion, "方案仍然不可行", "", "", false, "e1"),
		NewStallEvent(EventConclusion, "方案仍然不可行（第二轮）", "", "", false, "e2"),
		NewStallEvent(EventAction, "", "跑测试", "12 passed 0 failed", false, "e3"),
		NewStallEvent(EventAction, "", "跑测试", "12 passed 0 failed", false, "e4"),
		NewStallEvent(EventPromise, "明天补上单测", "", "", false, "e5"),
		NewStallEvent(EventPromise, "明天补上单测", "", "", false, "e6"),
		// fulfilled promise must not mark
		NewStallEvent(EventPromise, "补上单测", "", "", true, "e7"),
	}
	marks := MarkStalls(events)
	got := map[string]int{}
	for _, m := range marks {
		got[m.Type()]++
	}
	if got[MarkRepeatedConclusion] != 1 || got[MarkSameActionSameResult] != 1 || got[MarkRepeatedPromiseUnfulfilled] != 1 {
		t.Fatalf("marks = %+v, want one of each allowed type", marks)
	}
}

// A single occurrence is not a cluster; empty result is missing evidence, not an
// unchanged result. Counts/time/tokens alone never feed the marker.
func TestMarkStallsRequiresRepeatAndEvidence(t *testing.T) {
	if m := MarkStalls([]StallEvent{NewStallEvent(EventConclusion, "only once", "", "", false, "e1")}); len(m) != 0 {
		t.Fatalf("single conclusion marked: %+v", m)
	}
	if m := MarkStalls([]StallEvent{
		NewStallEvent(EventAction, "", "deploy", "", false, "e1"),
		NewStallEvent(EventAction, "", "deploy", "", false, "e2"),
	}); len(m) != 0 {
		t.Fatalf("empty results must be unknown evidence, not same-result marks: %+v", m)
	}
	if m := MarkStalls(nil); len(m) != 0 {
		t.Fatalf("nil events marked: %+v", m)
	}
}

// Counter changes inside the same operation are the same action/result cluster
// (TUI-style progress numbers), but a genuinely different result is not.
func TestMarkStallsNormalizesCountersAndDistinguishesResult(t *testing.T) {
	same := []StallEvent{
		NewStallEvent(EventAction, "", "在跑 ./build.sh", "failed at step 3", false, ""),
		NewStallEvent(EventAction, "", "在跑 ./build.sh 12", "failed at step 3 (attempt 2)", false, ""),
	}
	if m := MarkStalls(same); len(m) != 1 || m[0].Type() != MarkSameActionSameResult {
		t.Fatalf("counter-varying same action/result = %+v, want one mark", m)
	}
	different := []StallEvent{
		NewStallEvent(EventAction, "", "跑测试", "1 failed: alpha", false, ""),
		NewStallEvent(EventAction, "", "跑测试", "0 failed: alpha now passes", false, ""),
	}
	if m := MarkStalls(different); len(m) != 0 {
		t.Fatalf("changed result must be progress, got marks %+v", m)
	}
}

// Research/diagnosis counterexample: different findings, excluded root causes and
// reading different files are effective work even when the agent stays busy.
func TestMarkStallsDoesNotFlagResearchProgress(t *testing.T) {
	events := []StallEvent{
		NewStallEvent(EventConclusion, "怀疑是网关超时，已排除：HTTP 200", "", "", false, ""),
		NewStallEvent(EventConclusion, "怀疑是 token 过期，已排除：刷新成功", "", "", false, ""),
		NewStallEvent(EventConclusion, "定位到只读止损文件缺失，复现成功", "", "", false, ""),
		NewStallEvent(EventAction, "", "读 bridge.go", "看到空转实参固定 false", false, ""),
		NewStallEvent(EventAction, "", "读 supervise_progress.go", "看到 SpinWatch 计数规则", false, ""),
	}
	if m := MarkStalls(events); len(m) != 0 {
		t.Fatalf("research with distinct findings must not be marked: %+v", m)
	}
}

func TestSampleVerdictClosedSet(t *testing.T) {
	for _, v := range []string{ClassVerdictEffectiveWork, ClassVerdictExternalWait, ClassVerdictEnvBlocked, ClassVerdictConfirmedStall, ClassVerdictUnknown} {
		if !ValidSampleClass(v) {
			t.Fatalf("valid verdict rejected: %s", v)
		}
	}
	if ValidSampleClass("guessed") {
		t.Fatal("unknown verdict accepted")
	}
}
