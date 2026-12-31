package mainchat

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	must(t, err)
	return string(raw)
}

// What is stored stays byte for byte: an assistant before or after this one reads it.
func TestHandoffIsStoredByteForByte(t *testing.T) {
	c := newProviders(t).chat()
	full := handoff{From: "old", MachineID: "server", Until: at, For: "new", FromEngine: "codex", NativeSessionID: "n", TranscriptPath: "/t",
		FromLauncher: "l", FromModel: "m", Summary: "s", SummarySource: "x", SummaryFallback: "f", OpenTodos: "o", WorkflowProtocols: "w", Partial: true, HistoryMissing: true,
		Recent: []handoffTurn{{"user", "hi"}}, Older: []prompts.EngineHandoffTranscript{{Engine: "claude", Session: "e", Path: "/e"}},
		Pick: &models.ModelPick{MachineID: "server", Launcher: "claude", Model: "p", At: at}}
	for i, v := 0, reflect.ValueOf(full); i < v.NumField(); i++ {
		check(t, !v.Field(i).IsZero(), "fill %s here and in the root's record", v.Type().Field(i).Name)
	}
	for _, tc := range []struct {
		h    handoff
		want string
	}{
		{handoff{}, `{"from":"","machine_id":"","until":"0001-01-01T00:00:00Z"}`},
		{full, `{"from":"old","machine_id":"server","until":"2026-12-01T02:03:04Z","for":"new","from_engine":"codex","native_session_id":"n","transcript_path":"/t","from_launcher":"l","from_model":"m","summary":"s","summary_source":"x","summary_fallback":"f","open_todos":"o","workflow_protocols":"w","partial":true,"history_missing":true,"recent":[{"role":"user","text":"hi"}],"older":[{"engine":"claude","native_session_id":"e","transcript_path":"/e"}],"pick":{"machine_id":"server","launcher":"claude","model":"p","at":"2026-12-01T02:03:04Z"}}`},
	} {
		must(t, c.saveHandoff(t.Context(), tc.h))
		raw, _ := c.core.(*providers).MemStore().Raw("assistant.main_handoff")
		check(t, string(raw) == tc.want, "stored %s\nwant   %s", raw, tc.want)
	}
}

func TestADeletedConversationIsNotReplayed(t *testing.T) {
	p := newProviders(t)
	c := p.chat()
	pick := &models.ModelPick{Launcher: "claude"}
	must(t, c.saveHandoff(t.Context(), handoff{From: "old", MachineID: box, Summary: "verbatim", Pick: pick}))
	p.deleted["old"] = true
	got := read(t, c)
	check(t, got.From == "" && !got.carries() && got.Pick != nil && *got.Pick == *pick, "a deleted source is still queued: %+v", got)
}

// assistant.main_handoff_skips_background leaves background rounds out; off by default, old nodes return every round.
func TestHandoffAsksToSkipTheBackgroundRounds(t *testing.T) {
	for _, skips := range []bool{false, true} {
		p := newProviders(t)
		p.profile.skipsBackground = skips
		var asked map[string]any
		p.HandleCalls(func(_ context.Context, _, _ string, params any) (any, error) {
			asked, _ = params.(map[string]any)
			return handoff{Summary: "the plan so far"}, nil
		})
		h, err := p.chat().prepareHandoff(t.Context(), box, "conv1")
		check(t, err == nil && h.Summary == "the plan so far" && h.From == "conv1" && h.MachineID == box, "handoff: %+v %v", h, err)
		_, set := asked["skip_background"]
		check(t, set == skips && asked["session_id"] == "conv1", "skips=%v asked %v", skips, asked)
	}
}

func TestAWorkflowCommandStaysFirst(t *testing.T) {
	h := handoff{From: "old-main", Summary: "old work", Until: at}
	got := h.render(time.UTC, " /goal ship it\nkeep the body", agentprompt.Antigravity)
	check(t, strings.HasPrefix(got, "/goal ship it\nkeep the body\n\n<persona-context") && strings.Contains(got, "old-main"), "agy handoff = %q", got)
	other := h.render(time.UTC, "/goal ship it", "codex")
	check(t, strings.HasPrefix(other, "<persona-context"), "another agent's order changed: %q", other)
}

func TestHandoffBoundsEverySource(t *testing.T) {
	input := strings.Repeat("\u7528\u6237\u672c\u6761\u8f93\u5165", 1000)
	for _, tc := range []struct {
		name, summary, fill string
		turns, wantTurns    int
		partial             bool
	}{
		{name: "plain", summary: "plain summary", turns: 12, wantTurns: 12},
		{name: "many", summary: "plain summary", turns: 13, wantTurns: 12},
		{name: "long_utf8", summary: "plain summary", fill: strings.Repeat("\u754c", 165), turns: 12, wantTurns: 11},
		{name: "oversized", summary: strings.Repeat("\u6458", segmentrotate.SummaryMaxBytes), fill: strings.Repeat("\u754c", 500), turns: 14, wantTurns: 4},
		{name: "source_partial", summary: "plain summary", turns: 12, wantTurns: 12, partial: true},
	} {
		for _, source := range []string{"node", "durable", "memory"} {
			t.Run(tc.name+"/"+source, func(t *testing.T) {
				h := handoff{From: "old", MachineID: "server", For: "new", Until: time.Unix(1, 0).UTC(), Summary: tc.summary, Partial: tc.partial, Pick: &models.ModelPick{Launcher: "claude", Model: "model"}}
				check(t, tc.name != "long_utf8" || ((len(tc.fill)+10)*tc.turns > segmentrotate.RecentTotalMaxBytes && (utf8.RuneCountInString(tc.fill)+7)*tc.turns < 6000), "invalid long UTF-8 fixture")
				for i := range tc.turns {
					h.Recent = append(h.Recent, handoffTurn{Role: "user", Text: fmt.Sprintf("turn %d", i) + tc.fill})
				}
				p := newProviders(t)
				if source == "memory" {
					p.SetStore(nil)
				}
				c := p.chat()
				first := func() string { return c.FirstMessage(t.Context(), "new", "", input) }
				check(t, first() == input, "empty handoff changed user text")
				var got handoff
				var err error
				if source == "node" {
					p.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
						check(t, method == assistantwire.DeviceAssistantHandoff, "asked %s", method)
						return h, nil
					})
					got, err = c.prepareHandoff(t.Context(), "server", "old")
				} else if err = c.saveHandoff(t.Context(), h); err == nil {
					got, err = c.readHandoff(t.Context())
				}
				must(t, err)
				check(t, mustJSON(t, got) == mustJSON(t, h.bounded()) && got.Partial == tc.partial, "handoff mismatch, partial=%t", got.Partial)
				check(t, got.From == h.From && got.For == h.For && got.Until.Equal(h.Until) && got.Pick != nil && *got.Pick == *h.Pick, "bounding changed routing or model selection")
				check(t, len(got.Recent) == tc.wantTurns, "recent turns=%d, want %d", len(got.Recent), tc.wantTurns)
				check(t, tc.name != "plain" || (got.Summary == tc.summary && len(got.Recent) == tc.turns), "in-budget handoff changed")
				check(t, tc.name != "many" || (got.Recent[0].Text == "turn 1" && got.Recent[11].Text == "turn 12"), "many did not keep the latest 12 turns")
				total := 0
				for i, r := range got.Recent {
					check(t, len(r.Text) <= segmentrotate.RecentTurnMaxBytes && utf8.ValidString(r.Text), "invalid recent turn: bytes=%d", len(r.Text))
					check(t, tc.name != "plain" || r.Text == fmt.Sprintf("turn %d", i), "in-budget recent turn changed")
					total += len(r.Role) + 3 + len(r.Text)
				}
				check(t, len(got.Summary) <= segmentrotate.SummaryMaxBytes && len(got.Recent) <= segmentrotate.RecentMaxTurns && total <= segmentrotate.RecentTotalMaxBytes, "handoff exceeds budget: summary=%d turns=%d recent=%d", len(got.Summary), len(got.Recent), total)
				if source == "node" {
					must(t, c.saveHandoff(t.Context(), got))
				}
				check(t, strings.HasSuffix(first(), input), "handoff clipped current user text")
				check(t, first() == input, "handoff was consumed more than once")
			})
		}
	}
}

func TestMainStateFitsFullHandoff(t *testing.T) {
	p := newProviders(t)
	p.rollingState = "[open concern] Check the sample"
	p.HandleCalls(func(context.Context, string, string, any) (any, error) {
		return handoff{Summary: strings.Repeat("🍃", segmentrotate.SummaryMaxBytes), HistoryMissing: true}, nil
	})
	c := p.chat()
	h, err := c.prepareHandoff(t.Context(), box, "conv1")
	must(t, err)
	h.For = "next"
	must(t, c.saveHandoff(t.Context(), h))
	saved := read(t, c)
	if !saved.HistoryMissing || len(saved.Summary) > segmentrotate.SummaryMaxBytes || !utf8.ValidString(saved.Summary) || !strings.HasPrefix(saved.Summary, p.rollingState+"\n\n🍃") {
		t.Fatalf("bounded handoff: missing=%v bytes=%d", saved.HistoryMissing, len(saved.Summary))
	}
}
