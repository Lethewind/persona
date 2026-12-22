// White-box rule tests moved from the node root package; the
// transcript-prune rule tests move with the pure cores they cover.

package claude

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const pruneRuleID = "11111111-2222-3333-4444-555555555555"

// overflowFixtureText is the exact production gateway fixture (#24951), used verbatim as a positive.
const overflowFixtureText = "prompt length 1202961 exceeds max length 1040384"

func prunePermIs(fi os.FileInfo, want os.FileMode) bool {
	return runtime.GOOS == "windows" || fi.Mode().Perm() == want
}

func pruningLine(typ string, extra ...string) string {
	parts := []string{`"type":"` + typ + `"`}
	for _, e := range extra {
		if e = strings.TrimSuffix(e, ","); e != "" {
			parts = append(parts, e)
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func prunePrompt(uuid, text string) string {
	return pruningLine("user", `"uuid":"`+uuid+`"`, `"message":{"role":"user","content":`+quote(text)+`}`)
}

func pruneVirtualPrompt(uuid, text string) string {
	return pruningLine("user", `"uuid":"`+uuid+`"`, `"isVirtual":true`, `"message":{"role":"user","content":`+quote(text)+`}`)
}

func pruneToolResult(uuid string) string {
	return pruningLine("user", `"uuid":"`+uuid+`"`,
		`"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}`)
}

func pruneAssistant(uuid, stopReason, content string) string {
	return pruningLine("assistant", `"uuid":"`+uuid+`"`, `"message":{"role":"assistant","model":"primary-model",`+
		stopReason+`"content":`+content+`}`)
}

func pruneSynthetic(uuid, extra, content string) string {
	return pruningLine("assistant", `"uuid":"`+uuid+`"`, extra,
		`"message":{"role":"assistant","model":"<synthetic>","content":`+content+`}`)
}

func pruneText(s string) string { return `[{"type":"text","text":` + quote(s) + `}]` }

func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func cleanTurn(text string) []string {
	return []string{prunePrompt("u-"+text, text), pruneAssistant("a-"+text, `"stop_reason":"end_turn",`, pruneText("done "+text))}
}

func refusalTurnLines(text string) []string {
	return []string{
		prunePrompt("u-r-"+text, text),
		pruningLine("system", `"subtype":"model_refusal_no_fallback"`),
		pruneSynthetic("e-r-"+text, `"error":"invalid_request",`,
			pruneText("API Error: Opus 5.5 can't help with this. Start a new session to continue.")),
	}
}

func writePruneFile(t *testing.T, lines []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), pruneRuleID+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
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

func cleanBoundaryMeta() []string {
	return []string{
		pruningLine("last-prompt", `"leafUuid":"u-one"`),
		pruningLine("cost-state", `"cost":{"total":1}`),
	}
}

func assertOverflowBackup(t *testing.T, path, original string) {
	t.Helper()
	backup := path + OverflowBackupSuffix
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

func TestPruneCleanTranscriptUntouched(t *testing.T) {
	path := writePruneFile(t, append(cleanTurn("one"), cleanTurn("two")...))
	before := readPruneFile(t, path)
	pruned, hasClean, err := PruneClaudeRefusalFile(path)
	if err != nil || pruned || !hasClean {
		t.Fatalf("clean transcript: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatalf("a clean transcript changed:\n%s", got)
	}
	if _, err := os.Stat(path + RefusalBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a clean transcript was backed up: %v", err)
	}
}

func TestPruneSingleRefusalTruncatesToTheLastCleanTurn(t *testing.T) {
	clean := cleanTurn("one")
	lines := append(append([]string{}, clean...), pruningLine("last-prompt", `"leafUuid":"u-r-x"`))
	lines = append(lines, refusalTurnLines("x")...)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)

	pruned, hasClean, err := PruneClaudeRefusalFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("refusal turn: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	want := strings.Join(clean, "\n") + "\n" + strings.Join(lines[len(clean):len(clean)+1], "\n") + "\n"
	if got := readPruneFile(t, path); got != want {
		t.Fatalf("not truncated to the clean turn:\n%s\nwant:\n%s", got, want)
	}
	backup := path + RefusalBackupSuffix
	if filepath.Ext(backup) != ".bak" || strings.HasSuffix(backup, ".jsonl") {
		t.Fatalf("the backup name is a session: %s", backup)
	}
	st, err := os.Stat(backup)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("the backup is %o, want 0600", st.Mode().Perm())
	}
	if got := readPruneFile(t, backup); got != original {
		t.Fatal("the backup is not the original")
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the truncated file's mode changed: %v %v", st, err)
	}
}

func TestPruneMultiStepRefusalTurn(t *testing.T) {
	clean := cleanTurn("one")
	lines := append([]string{}, clean...)
	lines = append(lines,
		prunePrompt("u-r-two", "second request"),
		pruneAssistant("a-tool", `"stop_reason":"tool_use",`, `[{"type":"tool_use","id":"t1","name":"Read","input":{}}]`),
		pruneToolResult("u-result"),
		pruningLine("system", `"subtype":"informational"`),
		pruneVirtualPrompt("u-virtual", "virtual"),
		pruningLine("system", `"subtype":"model_refusal_no_fallback"`),
		pruneSynthetic("e-r-two", `"error":"invalid_request",`,
			pruneText("API Error: Opus 5.5 can't help with this. Start a new session to continue.")),
	)
	path := writePruneFile(t, lines)
	pruned, hasClean, err := PruneClaudeRefusalFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("multi-step refusal: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, path); got != strings.Join(clean, "\n")+"\n" {
		t.Fatalf("the whole failed turn was not pruned:\n%s", got)
	}
}

func TestPruneConsecutiveRefusedTurns(t *testing.T) {
	clean := cleanTurn("one")
	lines := append([]string{}, clean...)
	lines = append(lines, refusalTurnLines("two")...)
	lines = append(lines, refusalTurnLines("three")...)
	path := writePruneFile(t, lines)
	pruned, hasClean, err := PruneClaudeRefusalFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("consecutive refusals: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, path); got != strings.Join(clean, "\n")+"\n" {
		t.Fatalf("not every trailing refused turn was pruned:\n%s", got)
	}
}

func TestPruneTakesTheQueueOperationPrefix(t *testing.T) {
	clean := cleanTurn("one")
	lines := append([]string{}, clean...)
	lines = append(lines, pruningLine("queue-operation", `"operation":"enqueue","content":"second"`))
	lines = append(lines, refusalTurnLines("two")...)
	path := writePruneFile(t, lines)
	if pruned, _, err := PruneClaudeRefusalFile(path); err != nil || !pruned {
		t.Fatalf("pruned=%v err=%v", pruned, err)
	}
	if got := readPruneFile(t, path); got != strings.Join(clean, "\n")+"\n" {
		t.Fatalf("the queue-operation line stayed:\n%s", got)
	}
}

func TestPruneFirstTurnRemoved(t *testing.T) {
	lines := append([]string{pruningLine("summary", `"summary":"t"`)}, refusalTurnLines("one")...)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)
	pruned, hasClean, err := PruneClaudeRefusalFile(path)
	if err != nil || !pruned || hasClean {
		t.Fatalf("first-turn refusal: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the poisoned transcript stayed: %v", err)
	}
	if got := readPruneFile(t, path+RefusalBackupSuffix); got != original {
		t.Fatal("the backup is not the original")
	}
}

func TestPruneKeepsOtherSyntheticFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		turn []string
	}{
		{"a fallback model the gateway does not serve", []string{
			prunePrompt("u-r", "second"),
			pruningLine("system", `"subtype":"model_refusal_fallback"`),
			pruneSynthetic("e-r", `"error":"model_not_found","apiErrorStatus":404,`, pruneText("API Error: 404 fallback-model is not available")),
		}},
		{"prompt too long", []string{
			prunePrompt("u-r", "second"),
			pruneSynthetic("e-r", `"error":"invalid_request",`, pruneText("Prompt is too long")),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writePruneFile(t, append(cleanTurn("one"), tc.turn...))
			before := readPruneFile(t, path)
			if pruned, hasClean, err := PruneClaudeRefusalFile(path); err != nil || pruned || !hasClean {
				t.Fatalf("pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
			}
			if got := readPruneFile(t, path); got != before {
				t.Fatalf("the transcript changed:\n%s", got)
			}
		})
	}
}

func TestPruneSyntheticTextRefusal(t *testing.T) {
	lines := append([]string{}, cleanTurn("one")...)
	lines = append(lines,
		prunePrompt("u-r", "second"),
		pruneSynthetic("e-r", ``, pruneText("API Error: opus's safeguards flagged this message")))
	path := writePruneFile(t, lines)
	if pruned, _, err := PruneClaudeRefusalFile(path); err != nil || !pruned {
		t.Fatalf("the safeguard refusal was kept: pruned=%v err=%v", pruned, err)
	}
}

func TestPruneLargeTranscriptTailFastPath(t *testing.T) {
	bigReply := strings.Repeat("x", 700<<10)
	clean := append([]string{}, cleanTurn("head")...)
	clean = append(clean, prunePrompt("u-big", "big"), pruneAssistant("a-big", `"stop_reason":"end_turn",`, pruneText(bigReply)))
	cleanPath := writePruneFile(t, clean)
	if pruned, hasClean, err := PruneClaudeRefusalFile(cleanPath); err != nil || pruned || !hasClean {
		t.Fatalf("large clean transcript: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}

	refused := append([]string{}, clean...)
	refused = append(refused, refusalTurnLines("tail-refusal")...)
	refusedPath := writePruneFile(t, refused)
	if pruned, hasClean, err := PruneClaudeRefusalFile(refusedPath); err != nil || !pruned || !hasClean {
		t.Fatalf("large refused transcript: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, refusedPath); got != strings.Join(clean, "\n")+"\n" {
		t.Fatalf("large refused transcript did not truncate cleanly (len=%d)", len(got))
	}
}

func TestPruneRefusalWithLocalCommandTail(t *testing.T) {
	clean := cleanTurn("one")
	lines := append([]string{}, clean...)
	lines = append(lines, refusalTurnLines("refused")...)
	lines = append(lines,
		pruningLine("queue-operation", `"operation":"enqueue","content":"/compact"`),
		prunePrompt("u-cmd", "<command-name>/compact</command-name>"),
		prunePrompt("u-cav", "<local-command-caveat>Caveat</local-command-caveat>"),
		prunePrompt("u-err", "\ufeff<local-command-stderr>Error during compaction</local-command-stderr>"),
		prunePrompt("u-out", "<local-command-stdout>Done</local-command-stdout>"),
	)
	path := writePruneFile(t, lines)
	if !HasTrailingClaudeRefusalFile(path) {
		t.Fatalf("expected HasTrailingClaudeRefusalFile=true despite local-command tail")
	}
	pruned, hasClean, err := PruneClaudeRefusalFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("local-command tail after refusal: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, path); got != strings.Join(clean, "\n")+"\n" {
		t.Fatalf("expected refusal + local-command tail to be truncated:\n%s", got)
	}
}

func TestPruneRefusalHonorsCompactBarrier(t *testing.T) {
	compactBoundary := pruningLine("system", `"subtype":"compact_boundary"`)
	compactSummary := pruningLine("user", `"uuid":"u-sum"`, `"isCompactSummary":true`, `"message":{"role":"user","content":"Summary of earlier conversation"}`)

	t.Run("seals pre-barrier refusal turn", func(t *testing.T) {
		lines := append([]string{}, refusalTurnLines("first-refused")...)
		lines = append(lines, compactBoundary, compactSummary)
		path := writePruneFile(t, lines)
		before := readPruneFile(t, path)
		if HasTrailingClaudeRefusalFile(path) {
			t.Fatalf("expected compact barrier to seal prior refusal")
		}
		pruned, hasClean, err := PruneClaudeRefusalFile(path)
		if err != nil || pruned || !hasClean {
			t.Fatalf("pre-barrier refusal sealed by compact: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
		}
		if got := readPruneFile(t, path); got != before {
			t.Fatalf("compacted transcript was modified:\n%s", got)
		}
		if _, err := os.Stat(path + RefusalBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("sealed transcript should not create backup: %v", err)
		}
	})

	t.Run("post-barrier orphan refusal cuts strictly after barrier", func(t *testing.T) {
		prefix := append([]string{}, cleanTurn("one")...)
		prefix = append(prefix, refusalTurnLines("older-refused")...)
		prefix = append(prefix, compactBoundary, compactSummary)
		lines := append([]string{}, prefix...)
		lines = append(lines,
			pruningLine("system", `"subtype":"model_refusal_no_fallback"`),
			pruneSynthetic("e-orphan", `"error":"invalid_request",`,
				pruneText("API Error: Opus 5.5 can't help with this. Start a new session to continue.")),
		)
		path := writePruneFile(t, lines)
		pruned, hasClean, err := PruneClaudeRefusalFile(path)
		if err != nil || !pruned || !hasClean {
			t.Fatalf("post-barrier orphan refusal: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
		}
		want := strings.Join(prefix, "\n") + "\n"
		if got := readPruneFile(t, path); got != want {
			t.Fatalf("post-barrier orphan cut across barrier:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("post-barrier orphan refusal with no prior turn keeps summary file", func(t *testing.T) {
		prefix := []string{compactBoundary, compactSummary}
		lines := append([]string{}, prefix...)
		lines = append(lines,
			pruneSynthetic("e-orphan-only", ``,
				pruneText("API Error: opus's safeguards flagged this message")),
		)
		path := writePruneFile(t, lines)
		pruned, hasClean, err := PruneClaudeRefusalFile(path)
		if err != nil || !pruned || !hasClean {
			t.Fatalf("post-barrier orphan without prior prompt: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
		}
		want := strings.Join(prefix, "\n") + "\n"
		if got := readPruneFile(t, path); got != want {
			t.Fatalf("summary was not preserved:\n%s\nwant:\n%s", got, want)
		}
	})
}

func TestBackupRefusalFileAtomicPreservesPriorBackup(t *testing.T) {
	path := writePruneFile(t, cleanTurn("one"))
	backup := path + RefusalBackupSuffix
	if err := os.WriteFile(backup, []byte("previous-backup\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(backup)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if err := BackupRefusalFile(f, path); err == nil {
		t.Fatalf("expected error from closed source file")
	}
	if got := readPruneFile(t, backup); got != "previous-backup\n" {
		t.Fatalf("failed backup corrupted prior backup: %q", got)
	}

	f2, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	if err := BackupRefusalFile(f2, path); err != nil {
		t.Fatalf("BackupRefusalFile: %v", err)
	}
	if got, want := readPruneFile(t, backup), readPruneFile(t, path); got != want {
		t.Fatalf("atomic backup mismatch")
	}
	afterInfo, err := os.Stat(backup)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if afterInfo.Mode().Perm() != 0o600 {
			t.Fatalf("backup mode %o, want 0600", afterInfo.Mode().Perm())
		}
		if os.SameFile(beforeInfo, afterInfo) {
			t.Fatalf("expected atomic rename to replace backup inode rather than truncate in place")
		}
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".refusal-bak-") {
			t.Fatalf("leftover temp backup file: %s", e.Name())
		}
	}
}

func TestOverflowPruneCleanTranscriptUntouched(t *testing.T) {
	path := writePruneFile(t, append(cleanTurn("one"), cleanTurn("two")...))
	before := readPruneFile(t, path)
	if HasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the predicate flagged a clean transcript")
	}
	pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
	if err != nil || pruned || !hasClean {
		t.Fatalf("clean transcript: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatalf("a clean transcript changed:\n%s", got)
	}
	if _, err := os.Stat(path + OverflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a clean transcript was backed up: %v", err)
	}
}

func TestOverflowPruneSingleTurnTruncatesToLastCleanTurn(t *testing.T) {
	clean := cleanTurn("one")
	meta := cleanBoundaryMeta()
	lines := append(append(append([]string{}, clean...), meta...), overflowTurnLines("x", "overflowing request", overflowFixtureText, false)...)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)
	if !HasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the predicate did not see the trailing overflow")
	}

	pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("overflow turn: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	want := strings.Join(append(append([]string{}, clean...), meta...), "\n") + "\n"
	if got := readPruneFile(t, path); got != want {
		t.Fatalf("not truncated to the clean boundary:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(readPruneFile(t, path), overflowFixtureText) {
		t.Fatal("the overflow text survived truncation")
	}
	assertOverflowBackup(t, path, original)
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the truncated file's mode changed: %v %v", st, err)
	}
	if HasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the predicate still flags the truncated transcript")
	}
}

func TestOverflowPruneSkipsFailedCompactTail(t *testing.T) {
	clean := cleanTurn("one")
	lines := append(append([]string{}, clean...), overflowTurnLines("x", "overflowing request", overflowFixtureText, true)...)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)

	pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("overflow with compact tail: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	want := strings.Join(clean, "\n") + "\n"
	got := readPruneFile(t, path)
	if got != want {
		t.Fatalf("the overflow turn and compact tail were not cut to the clean turn:\n%s", got)
	}
	for _, marker := range []string{overflowFixtureText, "<command-name>/compact</command-name>", "<local-command-stderr>", "queue-operation"} {
		if strings.Contains(got, marker) {
			t.Fatalf("the pruned file still contains %q", marker)
		}
	}
	assertOverflowBackup(t, path, original)
	// The backup keeps the exact production tail shape for recovery.
	backup := readPruneFile(t, path+OverflowBackupSuffix)
	if !strings.Contains(backup, "<command-name>/compact</command-name>") || !strings.Contains(backup, overflowFixtureText) {
		t.Fatal("the backup lost the failed-compact tail or overflow entry")
	}
}

func TestOverflowPruneLargePayloads(t *testing.T) {
	big := strings.Repeat("x", 700<<10)

	t.Run("large clean turn before a small overflow tail", func(t *testing.T) {
		clean := append([]string{}, cleanTurn("head")...)
		clean = append(clean, prunePrompt("u-big", "big request"),
			pruneAssistant("a-big", `"stop_reason":"end_turn",`, pruneText(big)))
		lines := append(append([]string{}, clean...), overflowTurnLines("tail", "tail request", overflowFixtureText, false)...)
		path := writePruneFile(t, lines)
		if pruned, hasClean, err := PruneClaudeContextOverflowFile(path); err != nil || !pruned || !hasClean {
			t.Fatalf("large clean + overflow: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
		}
		want := strings.Join(clean, "\n") + "\n"
		if got := readPruneFile(t, path); got != want {
			t.Fatalf("large transcript did not truncate cleanly (got %d bytes, want %d)", len(got), len(want))
		}
	})

	t.Run("large tool result inside the overflow turn", func(t *testing.T) {
		clean := cleanTurn("one")
		bigResult := pruningLine("user", `"uuid":"u-big-result"`,
			`"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t-big","content":`+quote(big)+`}]}`)
		ov := []string{
			prunePrompt("u-ov-big", "request with a huge tool result"),
			pruneAssistant("a-ov-big", `"stop_reason":"tool_use",`, `[{"type":"tool_use","id":"t-big","name":"Read","input":{}}]`),
			bigResult,
			overflowSyntheticLine("e-ov-big", overflowFixtureText),
		}
		lines := append(append([]string{}, clean...), ov...)
		path := writePruneFile(t, lines)
		if !HasTrailingClaudeContextOverflowFile(path) {
			t.Fatal("predicate missed the overflow behind a >512KiB tool result")
		}
		if pruned, hasClean, err := PruneClaudeContextOverflowFile(path); err != nil || !pruned || !hasClean {
			t.Fatalf("large overflow turn: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
		}
		if got := readPruneFile(t, path); got != strings.Join(clean, "\n")+"\n" {
			t.Fatalf("the large poisoned turn was not removed exactly (len=%d)", len(got))
		}
	})
}

func TestOverflowPruneConsecutiveOverflowTurns(t *testing.T) {
	clean := cleanTurn("one")
	lines := append([]string{}, clean...)
	lines = append(lines, overflowTurnLines("two", "second", overflowFixtureText, false)...)
	lines = append(lines, overflowTurnLines("three", "third", "maximum context length is 200000 tokens", true)...)
	path := writePruneFile(t, lines)
	pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("consecutive overflows: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, path); got != strings.Join(clean, "\n")+"\n" {
		t.Fatalf("not every trailing overflow turn was pruned:\n%s", got)
	}
}

func TestOverflowPruneFirstTurnRemoved(t *testing.T) {
	lines := overflowTurnLines("one", "first message", overflowFixtureText, true)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)
	pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || hasClean {
		t.Fatalf("first-turn overflow: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the poisoned transcript stayed: %v", err)
	}
	assertOverflowBackup(t, path, original)
}

func TestOverflowPruneKeepsOtherSyntheticFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
	}{
		{"http 500", "API Error: 500 internal server error"},
		{"http 429", "API Error: 429 Too Many Requests"},
		{"auth", "Invalid API key · Fix external API key"},
		{"output token limit", "API Error: 400 max_tokens 1000000 exceeds the maximum output token limit of 64000"},
		{"command too long", "command too long"},
		{"refusal safeguards", "API Error: Opus can't help with this. Start a new session to continue."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := append(append([]string{}, cleanTurn("one")...),
				prunePrompt("u-r", "second request"),
				overflowSyntheticLine("e-r", tc.text))
			path := writePruneFile(t, lines)
			before := readPruneFile(t, path)
			if HasTrailingClaudeContextOverflowFile(path) {
				t.Fatal("predicate flagged a non-overflow trailing error")
			}
			pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
			if err != nil || pruned || !hasClean {
				t.Fatalf("other error: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
			}
			if got := readPruneFile(t, path); got != before {
				t.Fatalf("the transcript changed for %q", tc.text)
			}
			if _, err := os.Stat(path + OverflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("a non-overflow error was backed up: %v", err)
			}
		})
	}
}

func TestIsLocalCommandRecordTags(t *testing.T) {
	yes := []string{
		"<command-name>/compact</command-name>",
		"<command-name>/compact<command-message>compact</command-message></command-name>",
		"  <local-command-stderr>Error during compaction: boom</local-command-stderr>  ",
		"\ufeff<local-command-stdout>Compacted.</local-command-stdout>",
		"<local-command-caveat>Press enter to run the command</local-command-caveat>",
	}
	for _, text := range yes {
		if !IsLocalCommandRecord(text) {
			t.Errorf("IsLocalCommandRecord(%q) = false, want true", text)
		}
	}
	no := []string{
		"please compact this conversation",
		`the <command-name> tag marks a slash command in the transcript`,
		`see <local-command-stderr> handling in the docs`,
		`"<command-name>/compact</command-name>" is an example in prose`,
		"Prompt is too long",
		"<other-tag>not a local command wrapper</other-tag>",
		"",
	}
	for _, text := range no {
		if IsLocalCommandRecord(text) {
			t.Errorf("IsLocalCommandRecord(%q) = true, want false", text)
		}
	}
}

func TestOverflowPruneUserLocalCommandOutputTail(t *testing.T) {
	tags := []string{
		"<command-name>/compact</command-name><command-message>compact</command-message>",
		"<local-command-stderr>Error during compaction: " + overflowFixtureText + "</local-command-stderr>",
		"<local-command-stdout>Compacted.</local-command-stdout>",
		"<local-command-caveat>Press enter to run the command</local-command-caveat>",
	}
	for _, tag := range tags {
		t.Run(tag, func(t *testing.T) {
			clean := cleanTurn("one")
			lines := append(append([]string{}, clean...), overflowTurnLines("x", "overflowing request", overflowFixtureText, false)...)
			lines = append(lines, pruningLine("user", `"uuid":"u-local-out"`, `"isMeta":false`,
				`"message":{"role":"user","content":`+quote(tag)+`}`))
			path := writePruneFile(t, lines)
			if !HasTrailingClaudeContextOverflowFile(path) {
				t.Fatal("the trailing overflow was not detected with the user local-command tail")
			}
			pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
			if err != nil || !pruned || !hasClean {
				t.Fatalf("pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
			}
			want := strings.Join(clean, "\n") + "\n"
			if got := readPruneFile(t, path); got != want {
				t.Fatalf("the user local-command row was counted as a new prompt turn or the cut was wrong:\n%s", got)
			}
		})
	}
}

func TestOverflowPruneStopsAtSuccessfulCompactBarrier(t *testing.T) {
	clean := cleanTurn("one")
	lines := append(append([]string{}, clean...), overflowTurnLines("x", "overflowing request", overflowFixtureText, true)...)
	lines = append(lines,
		pruningLine("system", `"uuid":"s-boundary"`, `"subtype":"compact_boundary"`, `"compactMetadata":{"trigger":"manual","preTokens":42}`),
		pruningLine("user", `"uuid":"u-summary"`, `"isCompactSummary":true`,
			`"message":{"role":"user","content":`+quote("Summary of the earlier conversation.")+`}`),
	)
	path := writePruneFile(t, lines)
	before := readPruneFile(t, path)
	if HasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the compact barrier did not clear the trailing overflow candidate")
	}
	pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
	if err != nil || pruned || !hasClean {
		t.Fatalf("a barrier-closed transcript must be untouched: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	if got := readPruneFile(t, path); got != before {
		t.Fatal("the barrier-closed transcript was mutated")
	}
	if _, err := os.Stat(path + OverflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a barrier-closed transcript was backed up: %v", err)
	}

	// Either barrier marker alone is sufficient (an isCompactSummary without a boundary row).
	summaryOnly := append(append([]string{}, clean...), overflowTurnLines("y", "req", overflowFixtureText, false)...)
	summaryOnly = append(summaryOnly, pruningLine("user", `"uuid":"u-summary2"`, `"isCompactSummary":true`,
		`"message":{"role":"user","content":`+quote("another compact summary")+`}`))
	path2 := writePruneFile(t, summaryOnly)
	if HasTrailingClaudeContextOverflowFile(path2) {
		t.Fatal("an isCompactSummary barrier did not clear the overflow candidate")
	}
	if pruned, _, err := PruneClaudeContextOverflowFile(path2); err != nil || pruned {
		t.Fatalf("an isCompactSummary barrier transcript was pruned: pruned=%v err=%v", pruned, err)
	}
}

func TestOverflowPruneAfterBarrierCutsOnlyNewOverflow(t *testing.T) {
	clean := cleanTurn("one")
	oldOverflow := overflowTurnLines("old", "old big request", overflowFixtureText, true)
	barrier := []string{
		pruningLine("system", `"uuid":"s-boundary2"`, `"subtype":"compact_boundary"`),
		pruningLine("user", `"uuid":"u-summary3"`, `"isCompactSummary":true`,
			`"message":{"role":"user","content":`+quote("compact summary preserved")+`}`),
	}
	newOverflow := overflowTurnLines("new", "new request after compact", "maximum context length is 4096 tokens", false)
	lines := append(append(append([]string{}, clean...), oldOverflow...), barrier...)
	lines = append(lines, newOverflow...)
	path := writePruneFile(t, lines)
	if !HasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the post-barrier overflow was not detected")
	}
	pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("post-barrier overflow: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	want := strings.Join(append(append(append([]string{}, clean...), oldOverflow...), barrier...), "\n") + "\n"
	if got := readPruneFile(t, path); got != want {
		t.Fatalf("the cut crossed the compact barrier:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	got := readPruneFile(t, path)
	if !strings.Contains(got, `"subtype":"compact_boundary"`) || !strings.Contains(got, "compact summary preserved") {
		t.Fatal("the successful compaction boundary or summary was truncated away")
	}
	if strings.Contains(got, "new request after compact") {
		t.Fatal("the new post-barrier overflow prompt survived truncation")
	}
}

func TestOverflowPruneBarrierOrphanOverflowBeforeNewPrompt(t *testing.T) {
	firstRound := overflowTurnLines("first", "first message that overflowed", overflowFixtureText, true)
	barrier := []string{
		pruningLine("system", `"uuid":"s-boundary-orphan"`, `"subtype":"compact_boundary"`, `"compactMetadata":{"trigger":"auto","preTokens":42}`),
		pruningLine("user", `"uuid":"u-summary-orphan"`, `"isCompactSummary":true`,
			`"message":{"role":"user","content":`+quote("Compacted summary of the first round, preserved.")+`}`),
	}
	// No new user prompt between the summary and this synthetic overflow line.
	orphanText := "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (8192 in the messages, 16 in the completion)."
	orphan := overflowSyntheticLine("e-orphan-after-summary", orphanText)
	lines := append(append(append([]string{}, firstRound...), barrier...), orphan)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)

	if !HasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the post-barrier orphan overflow was not detected as the trailing overflow")
	}
	pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("barrier orphan overflow: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	got := readPruneFile(t, path)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the JSONL must survive a barrier-bound orphan overflow: %v", err)
	}
	for _, marker := range []string{
		`"subtype":"compact_boundary"`,
		"Compacted summary of the first round, preserved.",
		"first message that overflowed",
		overflowFixtureText, // the first round's own overflow text is behind the successful compaction and stays
	} {
		if !strings.Contains(got, marker) {
			t.Fatalf("the prune crossed the compact barrier and lost %q:\n%s", marker, got)
		}
	}
	if strings.Contains(got, orphanText) {
		t.Fatal("the orphan synthetic overflow line after the summary survived the prune")
	}
	// The cut point is strictly after the summary record: the last non-empty line of the kept file is the summary.
	tailLines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	lastLine := tailLines[len(tailLines)-1]
	if !strings.Contains(lastLine, `"isCompactSummary":true`) || !strings.Contains(lastLine, "Compacted summary") {
		t.Fatalf("the kept file does not end on the compact summary line:\n%s", lastLine)
	}
	assertOverflowBackup(t, path, original)
	if HasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the pruned transcript still flags a trailing overflow")
	}
}

func TestOverflowPruneBarrierThenNewUserOverflowCutsOnlyNewTurn(t *testing.T) {
	first := cleanTurn("first")
	barrier := []string{
		pruningLine("system", `"uuid":"s-boundary-new"`, `"subtype":"compact_boundary"`),
		pruningLine("user", `"uuid":"u-summary-new"`, `"isCompactSummary":true`,
			`"message":{"role":"user","content":`+quote("compact summary before the new question")+`}`),
	}
	newOverflowText := "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (8192 in the messages, 16 in the completion)."
	newTurn := overflowTurnLines("new", "new question after compaction", newOverflowText, false)
	lines := append(append(append([]string{}, first...), barrier...), newTurn...)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)

	if !HasTrailingClaudeContextOverflowFile(path) {
		t.Fatal("the post-barrier new-turn overflow was not detected")
	}
	pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
	if err != nil || !pruned || !hasClean {
		t.Fatalf("post-barrier new turn: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
	}
	want := strings.Join(append(append([]string{}, first...), barrier...), "\n") + "\n"
	if got := readPruneFile(t, path); got != want {
		t.Fatalf("the cut did not stop at the new post-barrier turn's start:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	got := readPruneFile(t, path)
	for _, marker := range []string{`"subtype":"compact_boundary"`, "compact summary before the new question", "done first"} {
		if !strings.Contains(got, marker) {
			t.Fatalf("the barrier or earlier history was truncated away: missing %q", marker)
		}
	}
	if strings.Contains(got, "new question after compaction") || strings.Contains(got, newOverflowText) {
		t.Fatal("the new post-barrier overflow turn survived truncation")
	}
	assertOverflowBackup(t, path, original)
}

func TestOverflowPruneSummaryOnlyStartPreservesFile(t *testing.T) {
	barrier := []string{
		pruningLine("system", `"uuid":"s-boundary-head"`, `"subtype":"compact_boundary"`, `"compactMetadata":{"trigger":"manual","preTokens":42}`),
		pruningLine("user", `"uuid":"u-summary-head"`, `"isCompactSummary":true`,
			`"message":{"role":"user","content":`+quote("Compacted summary at head of transcript.")+`}`),
	}
	wantPrefix := strings.Join(barrier, "\n") + "\n"

	t.Run("post-barrier orphan overflow with no prior turn keeps summary file", func(t *testing.T) {
		orphanText := "This model's maximum context length is 4096 tokens. However, you requested 8208 tokens (8192 in the messages, 16 in the completion)."
		lines := append(append([]string{}, barrier...), overflowSyntheticLine("e-orphan-head", orphanText))
		path := writePruneFile(t, lines)
		original := readPruneFile(t, path)

		if !HasTrailingClaudeContextOverflowFile(path) {
			t.Fatal("the post-barrier orphan overflow was not detected")
		}
		pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
		if err != nil || !pruned || !hasClean {
			t.Fatalf("post-barrier orphan without prior prompt: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
		}
		if got := readPruneFile(t, path); got != wantPrefix {
			t.Fatalf("summary was not preserved:\n--- got ---\n%s\n--- want ---\n%s", got, wantPrefix)
		}
		assertOverflowBackup(t, path, original)
		if HasTrailingClaudeContextOverflowFile(path) {
			t.Fatal("the pruned summary-only transcript still flags a trailing overflow")
		}
	})

	t.Run("post-barrier first user turn overflow with no prior turn keeps summary file", func(t *testing.T) {
		lines := append(append([]string{}, barrier...), overflowTurnLines("after-head", "first question after handoff", overflowFixtureText, true)...)
		path := writePruneFile(t, lines)
		original := readPruneFile(t, path)

		if !HasTrailingClaudeContextOverflowFile(path) {
			t.Fatal("the post-barrier user turn overflow was not detected")
		}
		pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
		if err != nil || !pruned || !hasClean {
			t.Fatalf("post-barrier first user turn overflow: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
		}
		if got := readPruneFile(t, path); got != wantPrefix {
			t.Fatalf("summary was not preserved:\n--- got ---\n%s\n--- want ---\n%s", got, wantPrefix)
		}
		assertOverflowBackup(t, path, original)
	})

	t.Run("clean summary-only transcript reports hasCleanTurns true and untouched", func(t *testing.T) {
		path := writePruneFile(t, barrier)
		pruned, hasClean, err := PruneClaudeContextOverflowFile(path)
		if err != nil || pruned || !hasClean {
			t.Fatalf("clean summary-only transcript: pruned=%v hasClean=%v err=%v", pruned, hasClean, err)
		}
		if got := readPruneFile(t, path); got != wantPrefix {
			t.Fatalf("clean summary-only transcript changed:\n%s", got)
		}
		if _, err := os.Stat(path + OverflowBackupSuffix); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("clean summary-only transcript was backed up: %v", err)
		}
	})
}

func TestOverflowBackupAtomicReplacesOldBackupWith0600(t *testing.T) {
	lines := append(append([]string{}, cleanTurn("one")...), overflowTurnLines("x", "req", overflowFixtureText, false)...)
	path := writePruneFile(t, lines)
	original := readPruneFile(t, path)
	oldBackup := path + OverflowBackupSuffix
	if err := os.WriteFile(oldBackup, []byte("stale complete old backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := BackupOverflowFile(f, path); err != nil {
		_ = f.Close()
		t.Fatalf("BackupOverflowFile: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(oldBackup); err != nil {
		t.Fatalf("the backup was not replaced: %v", err)
	} else if !prunePermIs(st, 0o600) {
		t.Fatalf("the replaced backup is mode %o, want 0600", st.Mode().Perm())
	}
	if got := readPruneFile(t, oldBackup); got != original {
		t.Fatal("the replaced backup is not the complete current transcript")
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".overflow-bak-") {
			t.Fatalf("a temp backup file was left behind: %s", e.Name())
		}
	}
}

func TestOverflowBackupFailureKeepsOldBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, pruneRuleID+".jsonl")
	if err := os.WriteFile(path, []byte("transcript"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldBackup := path + OverflowBackupSuffix
	oldContent := "the previous complete backup"
	if err := os.WriteFile(oldBackup, []byte(oldContent), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := BackupOverflowFile(src, path); err == nil {
		t.Fatal("expected the directory-source copy to fail")
	}
	if got := readPruneFile(t, oldBackup); got != oldContent {
		t.Fatalf("the old backup was destroyed or overwritten on copy failure: %q", got)
	}
	st, err := os.Stat(oldBackup)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("the old backup mode changed to %o after a failed copy", st.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".overflow-bak-") {
			t.Fatalf("a temp file was left after the failed backup: %s", e.Name())
		}
	}
}
