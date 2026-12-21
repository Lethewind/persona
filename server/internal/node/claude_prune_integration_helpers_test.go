//go:build !node_shard || node_claude

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pruneToolResult(uuid string) string {
	return pruningLine("user", `"uuid":"`+uuid+`"`,
		`"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}`)
}

func pruneAssistant(uuid, stopReason, content string) string {
	return pruningLine("assistant", `"uuid":"`+uuid+`"`, `"message":{"role":"assistant","model":"primary-model",`+
		stopReason+`"content":`+content+`}`)
}

func cleanTurn(text string) []string {
	return []string{prunePrompt("u-"+text, text), pruneAssistant("a-"+text, `"stop_reason":"end_turn",`, pruneText("done "+text))}
}

func readPruneFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func overflowSyntheticLine(uuid, text string) string {
	return pruneSynthetic(uuid, `"error":"invalid_request","isApiErrorMessage":true,`, pruneText(text))
}

func overflowCompactTailLines() []string {
	return []string{
		pruningLine("queue-operation", `"uuid":"q-compact"`, `"operation":"enqueue","content":"/compact"`, `"timestamp":"2026-12-07T00:00:00.000Z"`),
		pruningLine("user", `"uuid":"u-caveat"`, `"isMeta":true`, `"message":{"role":"user","content":`+
			quote("<local-command-caveat>Press enter to run the command</local-command-caveat>")+`}`),
		pruningLine("user", `"uuid":"u-command"`, `"isMeta":false`, `"message":{"role":"user","content":`+
			quote("<command-name>/compact</command-name><command-message>compact</command-message><command-args></command-args>")+`}`),
		pruningLine("system", `"uuid":"s-local"`, `"subtype":"local_command"`, `"commandRun":{"command":"compact","exitCode":1}`,
			`"message":{"role":"system","content":`+
				quote("<local-command-stderr>Error during compaction: "+overflowFixtureText+"</local-command-stderr>")+`}`),
	}
}

func overflowTurnLines(tag, promptText, overflowText string, withCompactTail bool) []string {
	lines := []string{
		pruningLine("queue-operation", `"uuid":"q-ov-`+tag+`"`, `"operation":"enqueue","content":`+quote(promptText)),
		prunePrompt("u-ov-"+tag, promptText),
		pruneAssistant("a-ov-"+tag, `"stop_reason":"tool_use",`, `[{"type":"tool_use","id":"t-ov-"+tag,"name":"Bash","input":{}}]`),
		pruneToolResult("tr-ov-" + tag),
		overflowSyntheticLine("e-ov-"+tag, overflowText),
	}
	if withCompactTail {
		lines = append(lines, overflowCompactTailLines()...)
	}
	return lines
}

func assertOverflowBackup(t *testing.T, path, original string) {
	t.Helper()
	backup := path + overflowBackupSuffix
	if filepath.Ext(backup) != ".bak" || strings.HasSuffix(backup, ".jsonl") {
		t.Fatalf("the backup name must not be a session file: %s", backup)
	}
	st, err := os.Stat(backup)
	if err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("the backup is %o, want 0600", st.Mode().Perm())
	}
	if got := readPruneFile(t, backup); got != original {
		t.Fatal("the backup is not the complete original transcript")
	}
}
