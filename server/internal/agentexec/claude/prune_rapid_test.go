package claude

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestRapidPruneCleanPrefixInvariant generates arbitrary clean turn
// prefixes followed by a synthetic overflow or refusal tail and proves both
// pruners cut exactly back to the last clean turn: the clean prefix survives
// byte-for-byte, no synthetic entry remains, and the file keeps a trailing
// newline. This is the property behind the hand-written boundary tables.
func TestRapidPruneCleanPrefixInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 1).Draw(rt, "kind")
		cleanTurns := rapid.IntRange(1, 6).Draw(rt, "cleanTurns")
		var prefixLines []string
		for i := 0; i < cleanTurns; i++ {
			text := rapid.StringMatching(`[a-z ]{1,40}`).Draw(rt, "cleanText")
			prefixLines = append(prefixLines, cleanTurn("c"+rapidItoa(i)+text)...)
		}
		prefix := strings.Join(prefixLines, "\n") + "\n"

		var poisonedLines []string
		if kind == 0 {
			prompt := rapid.StringMatching(`[a-z ]{0,60}`).Draw(rt, "overflowPrompt")
			poisonedLines = overflowTurnLines("ov"+rapidItoa(cleanTurns), prompt, overflowFixtureText, true)
		} else {
			poisonedLines = refusalTurnLines("rf" + rapidItoa(cleanTurns))
		}
		full := prefix + strings.Join(poisonedLines, "\n") + "\n"

		path := filepath.Join(t.TempDir(), "rapid.jsonl")
		if err := os.WriteFile(path, []byte(full), 0o600); err != nil {
			rt.Fatal(err)
		}
		var pruned, hasClean bool
		var err error
		if kind == 0 {
			pruned, hasClean, err = PruneClaudeContextOverflowFile(path)
		} else {
			pruned, hasClean, err = PruneClaudeRefusalFile(path)
		}
		if err != nil {
			rt.Fatal(err)
		}
		if !pruned || !hasClean {
			rt.Fatalf("poisoned tail was not pruned: pruned=%v clean=%v", pruned, hasClean)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			rt.Fatal(err)
		}
		if !bytes.Equal(got, []byte(prefix)) {
			rt.Fatalf("clean prefix was not preserved byte-for-byte:\nwant %q\ngot  %q", prefix, got)
		}
		if bytes.Contains(got, []byte("synthetic")) {
			rt.Fatalf("a synthetic poisoned entry survived: %q", got)
		}
	})
}

// TestRapidPruneCleanOnlyNeverMutates generates transcripts with no
// synthetic terminal failure and asserts both pruners report untouched and
// leave the bytes exactly as written.
func TestRapidPruneCleanOnlyNeverMutates(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 1).Draw(rt, "kind")
		turns := rapid.IntRange(1, 5).Draw(rt, "turns")
		var lines []string
		for i := 0; i < turns; i++ {
			text := rapid.StringMatching(`[a-z ]{1,30}`).Draw(rt, "text")
			lines = append(lines, cleanTurn("k"+rapidItoa(i)+text)...)
		}
		body := strings.Join(lines, "\n") + "\n"
		path := filepath.Join(t.TempDir(), "clean.jsonl")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			rt.Fatal(err)
		}
		var pruned, hasClean bool
		var err error
		if kind == 0 {
			pruned, hasClean, err = PruneClaudeContextOverflowFile(path)
		} else {
			pruned, hasClean, err = PruneClaudeRefusalFile(path)
		}
		if err != nil {
			rt.Fatal(err)
		}
		if pruned || !hasClean {
			rt.Fatalf("clean transcript reported pruned=%v clean=%v", pruned, hasClean)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			rt.Fatal(err)
		}
		if string(got) != body {
			rt.Fatalf("clean transcript mutated:\nwant %q\ngot  %q", body, got)
		}
	})
}

func rapidItoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
