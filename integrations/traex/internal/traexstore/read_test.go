package traexstore

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExtractSummaryFallsBackToEnvelopeTimestampForStartedAt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	body := `{"timestamp":"2026-12-21T09:00:00Z","type":"session_meta","payload":{"id":"11111111-2222-4333-8444-555555555555","cwd":"/work/repo"}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	sum, err := extractSummary(path)
	if err != nil {
		t.Fatalf("extractSummary: %v", err)
	}
	want := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	if !sum.StartedAt.Equal(want) {
		t.Fatalf("StartedAt = %v, want %v", sum.StartedAt, want)
	}
	if sum.CWD != "/work/repo" {
		t.Fatalf("CWD = %q, want /work/repo", sum.CWD)
	}
}

func TestExtractSummaryHandlesItemCompletedAndTaskCompleteWithoutLeakingStartedOrReasoning(t *testing.T) {
	t.Run("item_completed AgentMessage wins and ignores item_started and reasoning", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "rollout.jsonl")
		body := "" +
			`{"timestamp":"2026-12-21T09:00:00Z","type":"session_meta","payload":{"id":"11111111-2222-4333-8444-555555555555","cwd":"/work"}}` + "\n" +
			`{"timestamp":"2026-12-21T09:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a-1","content":[{"type":"Text","text":"Final check done."}]}}}` + "\n" +
			`{"timestamp":"2026-12-21T09:00:02Z","type":"event_msg","payload":{"type":"item_started","item":{"type":"AgentMessage","id":"a-2","text":"partial started","status":"in_progress"}}}` + "\n" +
			`{"timestamp":"2026-12-21T09:00:03Z","type":"response_item","payload":{"type":"reasoning","id":"r-1","role":"assistant","text":"private chain of thought"}}` + "\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}

		sum, err := extractSummary(path)
		if err != nil {
			t.Fatalf("extractSummary: %v", err)
		}
		if sum.LastText != "Final check done." {
			t.Fatalf("LastText = %q, want %q", sum.LastText, "Final check done.")
		}
	})

	t.Run("task_complete last_agent_message populates preview", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "rollout.jsonl")
		body := "" +
			`{"timestamp":"2026-12-21T09:00:00Z","type":"session_meta","payload":{"id":"22222222-3333-4444-8555-666666666666","cwd":"/work"}}` + "\n" +
			`{"timestamp":"2026-12-21T09:00:05Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t-1","last_agent_message":"All checks passed."}}` + "\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}

		sum, err := extractSummary(path)
		if err != nil {
			t.Fatalf("extractSummary: %v", err)
		}
		if sum.LastText != "All checks passed." {
			t.Fatalf("LastText = %q, want %q", sum.LastText, "All checks passed.")
		}
	})
}

func TestExtractSummaryExtractsAgentMessageItemPreview(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "item_completed snake_case agent_message",
			line: `{"timestamp":"2026-12-21T09:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"agent_message","id":"a-1","content":[{"type":"text","text":"Snake case preview."}]}}}`,
			want: "Snake case preview.",
		},
		{
			name: "response_item snake_case agent_message",
			line: `{"timestamp":"2026-12-21T09:00:02Z","type":"response_item","payload":{"type":"agent_message","id":"a-2","text":"Response item preview."}}`,
			want: "Response item preview.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			body := `{"timestamp":"2026-12-21T09:00:00Z","type":"session_meta","payload":{"id":"33333333-4444-4555-8666-777777777777","cwd":"/work"}}` + "\n" + tc.line + "\n"
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			sum, err := extractSummary(path)
			if err != nil {
				t.Fatalf("extractSummary: %v", err)
			}
			if sum.LastText != tc.want {
				t.Fatalf("LastText = %q, want %q", sum.LastText, tc.want)
			}
		})
	}
}

func TestExtractSummaryExtractsHistoryMutationDisplayCompletionsPreview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	body := "" +
		`{"timestamp":"2026-12-21T09:00:00Z","type":"session_meta","payload":{"id":"44444444-5555-4666-8777-888888888888","cwd":"/work"}}` + "\n" +
		`{"timestamp":"2026-12-21T09:00:01Z","type":"history_mutation","payload":{"version":1,"turn_id":"t-1","items":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"raw model context should not leak"}]}],"display_completions":[{"item":{"type":"UserMessage","id":"u-1","content":[{"type":"text","text":"check status"}]}},{"item":{"type":"Reasoning","id":"r-1","summary":[{"type":"summary_text","text":"thinking"}]}},{"item":{"type":"AgentMessage","id":"a-1","content":[{"type":"Text","text":"Checking repo first."}]}},{"item":{"type":"AgentMessage","id":"a-2","content":[{"type":"Text","text":"Final mutation reply."}]}},{"item":{"type":"AgentMessage","id":"a-3","status":"in_progress","text":"streaming draft"}}]}}` + "\n" +
		`{"timestamp":"2026-12-21T09:00:02Z","type":"history_mutation","payload":{"version":1,"turn_id":"t-2","items":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"later raw context only"}]}]}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	sum, err := extractSummary(path)
	if err != nil {
		t.Fatalf("extractSummary: %v", err)
	}
	if sum.LastText != "Final mutation reply." {
		t.Fatalf("LastText = %q, want %q", sum.LastText, "Final mutation reply.")
	}
}
