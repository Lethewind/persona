//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
)

func mainHandoffCheck(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

// assistant.main_handoff_skips_background leaves background rounds out; off by default, old nodes return every round.
func TestMainHandoffAsksToSkipTheBackgroundRounds(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newTestService(t, f)
	var asked []map[string]any
	f.answerNode(DeviceAssistantHandoff, func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		asked = append(asked, p)
		return mainHandoff{Summary: "the plan so far"}, nil
	})
	h, err := s.prepareMainHandoff(t.Context(), "server", "conv1")
	mainHandoffCheck(t, err == nil && h.Summary == "the plan so far", "default handoff: %+v %v", h, err)
	setSettings(t, s, func(v *Settings) { v.MainHandoffSkipsBackground = true })
	h, err = s.prepareMainHandoff(t.Context(), "server", "conv1")
	mainHandoffCheck(t, err == nil && h.Summary == "the plan so far", "skipping handoff: %+v %v", h, err)
	mainHandoffCheck(t, len(asked) == 2, "handoff reads: %+v", asked)
	_, set := asked[0]["skip_background"]
	mainHandoffCheck(t, !set, "off by default, the handoff is asked as before: %+v", asked[0])
	mainHandoffCheck(t, asked[1]["skip_background"] == true && asked[1]["session_id"] == "conv1", "on, the handoff is asked to skip the background rounds: %+v", asked[1])
}

func TestMainHandoffBoundsEverySource(t *testing.T) {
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
				h := mainHandoff{From: "old", MachineID: "server", For: "new", Until: time.Unix(1, 0).UTC(), Summary: tc.summary, Partial: tc.partial, Pick: &models.ModelPick{Launcher: "claude", Model: "model"}}
				mainHandoffCheck(t, tc.name != "long_utf8" || ((len(tc.fill)+10)*tc.turns > segmentrotate.RecentTotalMaxBytes && (utf8.RuneCountInString(tc.fill)+7)*tc.turns < 6000), "invalid long UTF-8 fixture")
				for i := 0; i < tc.turns; i++ {
					h.Recent = append(h.Recent, struct {
						Role string `json:"role"`
						Text string `json:"text"`
					}{Role: "user", Text: fmt.Sprintf("turn %d", i) + tc.fill})
				}
				f := newFakeHub().withMachine()
				newService := newTestService
				if source == "memory" {
					newService = newStorelessService
				}
				s := newService(t, f)
				mainHandoffCheck(t, s.handoffForAgent(t.Context(), "new", "", input) == input, "empty handoff changed user text")
				var got mainHandoff
				var err error
				if source == "node" {
					f.answerNode(DeviceAssistantHandoff, func(_ string, _ json.RawMessage) (any, error) { return h, nil })
					got, err = s.prepareMainHandoff(t.Context(), "server", "old")
				} else if err = s.saveHandoff(t.Context(), h); err == nil {
					got, err = s.readHandoff(t.Context())
				}
				mustDo(t, err)
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(boundLogicalHandoff(h, true))
				mainHandoffCheck(t, reversibleJSONEqual(gotJSON, wantJSON) && got.Partial == tc.partial, "handoff mismatch: got=%d bytes, want=%d bytes, partial=%t", len(gotJSON), len(wantJSON), got.Partial)
				mainHandoffCheck(t, got.From == h.From && got.For == h.For && got.Until.Equal(h.Until) && got.Pick != nil && *got.Pick == *h.Pick, "bounding changed routing or model selection")
				mainHandoffCheck(t, len(got.Recent) == tc.wantTurns, "recent turns=%d, want %d", len(got.Recent), tc.wantTurns)
				mainHandoffCheck(t, tc.name != "plain" || (got.Summary == tc.summary && len(got.Recent) == tc.turns), "in-budget handoff changed")
				mainHandoffCheck(t, tc.name != "many" || (got.Recent[0].Text == "turn 1" && got.Recent[11].Text == "turn 12"), "many did not keep the latest 12 turns")
				total := 0
				for i, r := range got.Recent {
					mainHandoffCheck(t, len(r.Text) <= segmentrotate.RecentTurnMaxBytes && utf8.ValidString(r.Text), "invalid recent turn: bytes=%d", len(r.Text))
					mainHandoffCheck(t, tc.name != "plain" || r.Text == fmt.Sprintf("turn %d", i), "in-budget recent turn changed")
					total += len(r.Role) + 3 + len(r.Text)
				}
				mainHandoffCheck(t, len(got.Summary) <= segmentrotate.SummaryMaxBytes && len(got.Recent) <= segmentrotate.RecentMaxTurns && total <= segmentrotate.RecentTotalMaxBytes, "handoff exceeds budget: summary=%d turns=%d recent=%d", len(got.Summary), len(got.Recent), total)
				if source == "node" {
					mustDo(t, s.saveHandoff(t.Context(), got))
				}
				mainHandoffCheck(t, strings.HasSuffix(s.handoffForAgent(t.Context(), "new", "", input), input), "handoff clipped current user text")
				mainHandoffCheck(t, s.handoffForAgent(t.Context(), "new", "", input) == input, "handoff was consumed more than once")
			})
		}
	}
}
