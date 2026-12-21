package transcript

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestPageTurnsBackgroundScanBudgetCrossesManyRounds proves the internal raw scan budget (10000) lets a single
// turns=2 request cross dozens of compressed patrol rounds, while the legacy 2000-item budget would stop early.
// The file holds 30 patrol rounds each with several tool rows between two real exchanges.
func TestPageTurnsBackgroundScanBudgetCrossesManyRounds(t *testing.T) {
	var b []byte
	line := func(s string) { b = append(b, []byte(s+"\n")...) }
	line(`{"type":"user","uuid":"u1","timestamp":"2026-12-19T10:00:00Z","message":{"role":"user","content":"first real question"}}`)
	line(`{"type":"assistant","uuid":"a1","timestamp":"2026-12-19T10:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"first answer"}]}}`)
	for i := 0; i < 30; i++ {
		ts := fmt.Sprintf("2026-12-19T10:%02d:00Z", i%60)
		// The real patrol/follow-up head makes ParseInjected recognize the row as automated, so IsPagePrompt is
		// false and turns=2 counts only the two human exchanges.
		body := fmt.Sprintf("⏰ routine patrol %d（你之前安排的跟进）\ncheck the routine", i)
		prompt := prompts.MessageSourceText(body,
			&proto.MessageSource{Kind: proto.SourcePatrol, Title: "routine patrol"})
		line(fmt.Sprintf(`{"type":"user","uuid":"p%d","timestamp":%q,"message":{"role":"user","content":%q}}`, i, ts, prompt))
		line(fmt.Sprintf(`{"type":"assistant","uuid":"pc%d","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"checked %d"}]}}`, i, ts, i))
		for j := 0; j < 6; j++ {
			id := fmt.Sprintf("call-%d-%d", i, j)
			line(fmt.Sprintf(`{"type":"assistant","uuid":"tc%d-%d","timestamp":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":"echo"}}]}}`, i, j, ts, id))
			line(fmt.Sprintf(`{"type":"user","uuid":"tr%d-%d","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"ok"}]}}`, i, j, ts, id))
		}
	}
	line(`{"type":"user","uuid":"u2","timestamp":"2026-12-19T11:00:00Z","message":{"role":"user","content":"second real question"}}`)
	line(`{"type":"assistant","uuid":"a2","timestamp":"2026-12-19T11:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"second answer"}]}}`)
	path := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	f := NewFile(path)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	page, more, _ := f.PageTurns(0, 2, BackgroundRawScanLimit)
	if len(page) == 0 {
		t.Fatal("empty page")
	}
	opts := NewBackgroundFoldOptions(nil, TailRoundLive(page))
	folded := FoldBackground(page, opts)
	var bgFolds, realUsers int
	var rounds int
	for _, it := range folded {
		if it.Kind == proto.KindFold && it.Fold != nil && it.Fold.Scope == proto.FoldScopeBackground {
			bgFolds++
			rounds = it.Fold.Rounds
		}
		if IsPagePrompt(it) {
			realUsers++
		}
	}
	if bgFolds != 1 || realUsers != 2 || rounds < 20 {
		t.Fatalf("want 1 fold(>=20 rounds) + 2 real prompts, got folds=%d rounds=%d users=%d more=%v items=%d",
			bgFolds, rounds, realUsers, more, len(folded))
	}
}
