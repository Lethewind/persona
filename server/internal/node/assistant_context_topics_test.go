//go:build !node_shard || node_assistant

package node

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestTurnContextConversationTopicsIncrementalAndCompaction(t *testing.T) {
	for _, tc := range []struct {
		name     string
		language string
		heading  string
	}{
		{name: "zh-Hans", language: "", heading: "当前对话议题"},
		{name: "English", language: "English", heading: "Conversation topics"},
		{name: "Japanese", language: "日本語", heading: "この会話のトピック"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := assistantNode(t)
			const id = "11111111-2222-3333-4444-555555555555"

			topicsV1 := prompts.RenderConversationTopicsSnapshot(prompts.ConversationTopicsSnapshot{
				Language: tc.language,
				Entries: []prompts.ConversationTopicEntry{
					{Status: "needs_action", Title: "Confirm trip dates"},
					{Status: "resolved", Title: "Choose hotel", Detail: "Booked downtown"},
				},
			})
			topicsV2 := prompts.RenderConversationTopicsSnapshot(prompts.ConversationTopicsSnapshot{
				Language: tc.language,
				Entries: []prompts.ConversationTopicEntry{
					{Status: "needs_action", Title: "Confirm trip dates"},
					{Status: "needs_action", Title: "Reserve train tickets"},
				},
			})

			snap1 := snapA + "\n" + topicsV1
			snap1Later := strings.Replace(snap1, "15:04", "15:10", 1)
			snap2 := strings.Replace(snapA, "15:04", "15:20", 1) + "\n" + topicsV2
			snapEmpty := strings.Replace(snapA, "15:04", "15:30", 1)

			// 1. First turn: full <persona-context> includes the Conversation Topics section.
			block1, commit1 := n.turnContext(id, contextAnswer{Text: snap1})
			commit1()
			if !strings.Contains(block1, tc.heading) || !strings.Contains(block1, "Confirm trip dates") || !strings.Contains(block1, "Choose hotel") {
				t.Fatalf("first turn missing topics section:\n%s", block1)
			}

			// 2. Second turn: only clock moved; unchanged topics section must NOT be re-sent (0 extra bytes).
			block2, commit2 := n.turnContext(id, contextAnswer{Text: snap1Later})
			commit2()
			if strings.Contains(block2, tc.heading) || strings.Contains(block2, "Confirm trip dates") || strings.Contains(block2, "Choose hotel") {
				t.Fatalf("unchanged topics section was repeated:\n%s", block2)
			}
			if !strings.Contains(block2, "15:10") {
				t.Fatalf("expected time update in delta block:\n%s", block2)
			}

			// 3. Third turn: topics changed; updated section is sent and old section is NOT marked Gone.
			block3, commit3 := n.turnContext(id, contextAnswer{Text: snap2})
			commit3()
			if !strings.Contains(block3, tc.heading) || !strings.Contains(block3, "Reserve train tickets") {
				t.Fatalf("changed topics section was not re-sent:\n%s", block3)
			}
			if strings.Contains(block3, "这份快照里已经没有的段落") {
				t.Fatalf("updating topics must keep the same section key instead of marking Gone:\n%s", block3)
			}

			// 4. Fourth turn: all topics deleted (empty state omits section) -> reported in Gone.
			block4, commit4 := n.turnContext(id, contextAnswer{Text: snapEmpty})
			commit4()
			if !strings.Contains(block4, "这份快照里已经没有的段落") || !strings.Contains(block4, tc.heading) {
				t.Fatalf("clearing all topics must report section gone:\n%s", block4)
			}

			// 5. Topics return, then compaction fires: next turn sends Full <persona-context> restoring topics once.
			_, commit5 := n.turnContext(id, contextAnswer{Text: snap2})
			commit5()
			n.contextCompacted(id)
			st, _ := n.state.get(id)
			recovery := `<persona-context kind="compaction-recovery" title="Compaction recovery" checkpoint="` + st.RecoveryPending + `">checkpoint body</persona-context>`
			blockAfterCompact, commitAfterCompact := n.turnContext(id, contextAnswer{
				Text:       snap2,
				RecoveryID: st.RecoveryPending,
				Recovery:   recovery,
			})
			commitAfterCompact()
			if !strings.Contains(blockAfterCompact, "实时快照（") || !strings.Contains(blockAfterCompact, "Reserve train tickets") {
				t.Fatalf("post-compaction turn must restore full topics section:\n%s", blockAfterCompact)
			}
			if strings.Count(blockAfterCompact, "Reserve train tickets") != 1 {
				t.Fatalf("post-compaction turn must include topics exactly once, got:\n%s", blockAfterCompact)
			}

			// 6. Turn immediately after compaction with unchanged topics skips topics again.
			blockAfterStable, commitAfterStable := n.turnContext(id, contextAnswer{Text: strings.Replace(snap2, "15:20", "15:25", 1)})
			commitAfterStable()
			if strings.Contains(blockAfterStable, tc.heading) || strings.Contains(blockAfterStable, "Reserve train tickets") {
				t.Fatalf("unchanged topics repeated after compaction recovery:\n%s", blockAfterStable)
			}

			// 7. Node restart (fresh in-memory ctxSent) automatically re-sends topics on first message.
			restarted := assistantNode(t)
			blockRestart, _ := restarted.turnContext(id, contextAnswer{Text: snap2})
			if !strings.Contains(blockRestart, "实时快照（") || !strings.Contains(blockRestart, "Reserve train tickets") {
				t.Fatalf("node restart must restore full topics section:\n%s", blockRestart)
			}
		})
	}
}
