package agytranscripttest_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyDirectReadMapsPlannerErrorsAndPersistedPromptNotices(t *testing.T) {
	home := newAgyFixtureHome(t, "agy")
	agyDir := home.agyDir

	const rawID = "44444444-5555-4666-8777-888888888888"
	const sid = "agy-" + rawID
	brainDir := filepath.Join(agyDir, "brain", rawID)
	logsDir := filepath.Join(brainDir, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	created := at.Format(time.RFC3339)
	later := at.Add(10 * time.Second).Format(time.RFC3339)
	transcript := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + created + `","content":"Run task."}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + created + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls"}}]}`,
		`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + created + `","content":"ok"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"ERROR","created_at":"` + created + `","content":"","error":"response encountered a generation error"}`,
		`{"step_index":4,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + later + `","content":"Continue."}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + later + `","content":"Done."}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	// Match the companion's persisted prompt notice receipt for the first input.
	notice := map[string]any{
		"version": 1,
		"notices": []any{map[string]any{
			"input": 1, "startedAt": float64(at.UnixMilli()),
			"textHash": hashForTest("Run task."),
			"notice": map[string]any{"text": "API Error: Verification Required", "ts": at.Add(5 * time.Second).Format(time.RFC3339),
				"error": map[string]any{"turn_error": "Verification Required", "turn_error_kind": "user"}},
		}},
	}
	rawNotice, err := json.Marshal(notice)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brainDir, ".persona-prompt-notices"), rawNotice, 0o600); err != nil {
		t.Fatal(err)
	}

	rpc := startNodeRPC(t, nodeRPCOptions{})
	call := rpc.call

	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := call("session.items", map[string]any{"session_id": sid, "limit": 50}, &page); err != nil {
		t.Fatalf("session.items: %v", err)
	}
	var got []struct {
		id, role, kind, text string
		seq                  int
	}
	for _, item := range page.Items {
		got = append(got, struct {
			id, role, kind, text string
			seq                  int
		}{item.ID, item.Role, item.Kind, item.Text, item.Seq})
	}
	foundError, foundNotice, nextUser := -1, -1, -1
	for i, item := range got {
		if item.kind == "text" && item.text == "API Error: response encountered a generation error" {
			foundError = i
		}
		if item.kind == "text" && item.text == "Continue." {
			nextUser = i
		}
		if item.kind == "notice" && item.text == "API Error: Verification Required" {
			foundNotice = i
			if item.seq != 4 || !strings.HasSuffix(item.id, "#1") {
				t.Fatalf("persisted notice item = %+v, want tail seq 4 and owner item id suffix", item)
			}
		}
	}
	if foundError < 0 {
		t.Fatalf("missing PLANNER_RESPONSE API error item: %+v", got)
	}
	if foundNotice < 0 {
		t.Fatalf("missing persisted prompt notice item: %+v", got)
	}
	if foundNotice < foundError || nextUser < foundNotice {
		t.Fatalf("prompt notice must stay at the tail after the turn steps and before the next input: %+v", got)
	}
}

func hashForTest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
