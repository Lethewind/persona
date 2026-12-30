package codexstart_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

func testInertControls(text string) string {
	var b strings.Builder
	for _, r := range text {
		switch {
		case r == '\x1b':
			b.WriteString("<ESC>")
		case unicode.Is(unicode.Cc, r) && r != '\n' && r != '\r' && r != '\t':
			fmt.Fprintf(&b, "<U+%04X>", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func TestWindowsCommandLineBoundary32767(t *testing.T) {
	// "codex -- " is 9 UTF-16 units + 1 NUL = 10 units overhead.
	atLimit := []string{"codex", "--", strings.Repeat("a", codexstart.WindowsCommandLineLimit-10)}
	units, err := codexstart.WindowsCommandLineUTF16Units(atLimit)
	if err != nil {
		t.Fatalf("atLimit units error: %v", err)
	}
	if units != codexstart.WindowsCommandLineLimit {
		t.Fatalf("atLimit units = %d, want %d", units, codexstart.WindowsCommandLineLimit)
	}
	if err := codexstart.CheckWindowsCommandLine(atLimit); err != nil {
		t.Fatalf("exact limit 32767 rejected: %v", err)
	}

	overLimit := []string{"codex", "--", strings.Repeat("a", codexstart.WindowsCommandLineLimit-9)}
	units, err = codexstart.WindowsCommandLineUTF16Units(overLimit)
	if err != nil {
		t.Fatalf("overLimit units error: %v", err)
	}
	if units != codexstart.WindowsCommandLineLimit+1 {
		t.Fatalf("overLimit units = %d, want %d", units, codexstart.WindowsCommandLineLimit+1)
	}
	err = codexstart.CheckWindowsCommandLine(overLimit)
	if err == nil || !strings.Contains(err.Error(), "32768") || !strings.Contains(err.Error(), "32767") {
		t.Fatalf("overLimit error = %v, want 32768 / 32767 refusal", err)
	}
}

func TestWindowsCommandLineCJKSurrogatePairsAndQuoting(t *testing.T) {
	// Non-BMP emoji 🧪 (U+1F9EA) encodes as 2 UTF-16 units (surrogate pair).
	// 16378 * 2 + 9 ("codex -- ") + 1 (NUL) = 32766 <= 32767.
	fitEmoji := []string{"codex", "--", strings.Repeat("🧪", 16378)}
	if u, err := codexstart.WindowsCommandLineUTF16Units(fitEmoji); err != nil || u != 32766 {
		t.Fatalf("fitEmoji = (%d, %v), want (32766, nil)", u, err)
	}
	if err := codexstart.CheckWindowsCommandLine(fitEmoji); err != nil {
		t.Fatalf("fitEmoji rejected: %v", err)
	}

	// 16379 * 2 + 10 = 32768 > 32767 (exact overflow via surrogate pairs).
	overEmoji := []string{"codex", "--", strings.Repeat("🧪", 16379)}
	if u, err := codexstart.WindowsCommandLineUTF16Units(overEmoji); err != nil || u != 32768 {
		t.Fatalf("overEmoji = (%d, %v), want (32768, nil)", u, err)
	}
	if err := codexstart.CheckWindowsCommandLine(overEmoji); err == nil {
		t.Fatal("overEmoji accepted")
	}

	// CJK BMP runes are 1 UTF-16 unit each despite 3 UTF-8 bytes each.
	cjk := []string{"codex", "--", strings.Repeat("中", 32757)}
	if u, err := codexstart.WindowsCommandLineUTF16Units(cjk); err != nil || u != 32767 {
		t.Fatalf("cjk = (%d, %v), want (32767, nil)", u, err)
	}

	// Quoting expansion: `\" ` repeats escape `\` -> `\\` and `"` -> `\"` inside outer quotes.
	// Each `\" ` becomes `\\\" ` (5 chars), plus 2 outer quotes + "codex -- " (9) + NUL (1).
	quoted := []string{"codex", "--", strings.Repeat(`\" `, 8500)}
	if u, err := codexstart.WindowsCommandLineUTF16Units(quoted); err != nil || u != 8500*5+12 {
		t.Fatalf("quoted = (%d, %v), want (%d, nil)", u, err, 8500*5+12)
	}
	if err := codexstart.CheckWindowsCommandLine(quoted); err == nil {
		t.Fatal("quoted overflow accepted")
	}

	// Trailing backslashes in space-containing args double before closing quote:
	// `"a b\\"` = 7 units + "codex " (6) + NUL (1) = 14.
	if u, err := codexstart.WindowsCommandLineUTF16Units([]string{"codex", `a b\`}); err != nil || u != 14 {
		t.Fatalf("trailing backslash = (%d, %v), want (14, nil)", u, err)
	}

	// Embedded NUL is rejected.
	if _, err := codexstart.WindowsCommandLineUTF16Units([]string{"codex", "--", "a\x00b"}); !errors.Is(err, codexstart.ErrCommandLineNUL) {
		t.Fatalf("embedded NUL err = %v, want ErrCommandLineNUL", err)
	}
}

func TestShouldDeferPromptAndPlanPromptDelivery(t *testing.T) {
	shortPrompt := "hello 中文 🧪\nline 2"
	// Reproduces issue #46160 (~34,318 UTF-16 units).
	issue46160Prompt := strings.Repeat("Review context 中文 🧪 \"quotes\" \\path\\to\\file\r\n", 750)

	// Short prompt stays on native argv path on Windows.
	norm, filePrompt, deferred := codexstart.PlanPromptDelivery("windows", []string{"codex", "--sandbox", "read-only"}, shortPrompt, testInertControls)
	if deferred || filePrompt != shortPrompt || norm != shortPrompt {
		t.Fatalf("short prompt: deferred=%v, len(filePrompt)=%d, len(norm)=%d", deferred, len(filePrompt), len(norm))
	}

	// Issue #46160 oversized prompt defers on Windows with filePrompt="" and normalized LF + inert controls.
	rawOversized := issue46160Prompt + "\x1b[31m\x00tail"
	norm, filePrompt, deferred = codexstart.PlanPromptDelivery("windows", []string{"CODEX_HOME=C:\\codex", "codex", "--sandbox", "read-only"}, rawOversized, testInertControls)
	if !deferred || filePrompt != "" {
		t.Fatalf("oversized Windows prompt: deferred=%v, filePrompt len=%d, want deferred=true filePrompt=\"\"", deferred, len(filePrompt))
	}
	if strings.ContainsAny(norm, "\r\x1b\x00") || !strings.Contains(norm, "<ESC>[31m<U+0000>tail") {
		t.Fatalf("normalized prompt did not scrub CRLF/controls: tail=%q", norm[len(norm)-40:])
	}

	// Non-Windows platforms never defer even for very large prompts.
	for _, goos := range []string{"linux", "darwin"} {
		normOther, fpOther, defOther := codexstart.PlanPromptDelivery(goos, []string{"codex"}, rawOversized, testInertControls)
		if defOther || fpOther != rawOversized || normOther != rawOversized {
			t.Fatalf("%s unexpectedly deferred or altered prompt: deferred=%v", goos, defOther)
		}
	}

	// Empty prompt never defers on Windows.
	if codexstart.ShouldDeferPrompt("windows", []string{"codex"}, "") {
		t.Fatal("empty prompt deferred")
	}

	// Launcher argv that alone exceeds 32,767 fails closed via CheckCommandLine instead of deferring.
	hugeArgv := []string{"codex", "-c", "developer_instructions=" + strings.Repeat("x", codexstart.WindowsCommandLineLimit)}
	if codexstart.ShouldDeferPrompt("windows", hugeArgv, "short prompt") {
		t.Fatal("already-overflowing launcher argv should not defer")
	}

	// Prompt near limit (within WindowsArgvHeadroom) defers so resolved codex.exe / managed provider flags cannot push over 32,767.
	nearLimit := strings.Repeat("a", codexstart.WindowsPromptArgvLimit)
	if !codexstart.ShouldDeferPrompt("windows", []string{"C:\\Program Files\\Persona\\personad.exe", "launch", "my-codex"}, nearLimit) {
		t.Fatal("near-limit managed launcher prompt did not defer")
	}
}

func TestConfigHomeForArgv(t *testing.T) {
	home, ok := codexstart.ConfigHomeForArgv([]string{"codex", "--model", "gpt-5"}, "/home/u", "/home/u/.codex")
	if !ok || home != "/home/u/.codex" {
		t.Fatalf("plain codex = (%q, %v)", home, ok)
	}
	home, ok = codexstart.ConfigHomeForArgv([]string{"HOME=/tmp/alt", "codex"}, "/home/u", "/home/u/.codex")
	if !ok || home != filepath.Join("/tmp/alt", ".codex") {
		t.Fatalf("HOME override = (%q, %v)", home, ok)
	}
	home, ok = codexstart.ConfigHomeForArgv([]string{"CODEX_HOME=~/custom", "HOME=/tmp/alt", "codex"}, "/home/u", "/home/u/.codex")
	if !ok || home != filepath.Join("/tmp/alt", "custom") {
		t.Fatalf("CODEX_HOME override = (%q, %v)", home, ok)
	}
	if _, ok := codexstart.ConfigHomeForArgv([]string{"personad", "launch", "codex"}, "/home/u", "/home/u/.codex"); ok {
		t.Fatal("non-codex launcher reported plainCodex=true")
	}
}

func TestLaunchChecksCommandLineAfterHerdrFallback(t *testing.T) {
	t.Setenv("PERSONA_HERDR_NATIVE", "1")
	dir := t.TempDir()
	t.Chdir(dir)
	fakeExe := filepath.Join(dir, "codex-profile-fn")
	if err := os.WriteFile(fakeExe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := launchFile(codexstart.StartFile{Argv: []string{"codex"}, Prompt: strings.Repeat("a", 12000), Dir: dir}, fakeExe)
	if err != nil {
		t.Fatal(err)
	}
	checks := 0
	fits := func(argv []string) error { checks++; return codexstart.CheckWindowsCommandLine(argv) }
	path, _, _, err := l.Command(codexstart.LoginShell{}, &fakeBoundary{}, fits, func(string, []string) ([]string, error) {
		// Simulate PowerShell -EncodedCommand UTF-16LE base64 expansion past 32,767.
		return []string{"pwsh.exe", "-NoLogo", "-EncodedCommand", strings.Repeat("A", codexstart.WindowsCommandLineLimit)}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "32767") {
		t.Fatalf("expected 32767 command-line refusal after the native form, got: %v", err)
	}
	if checks != 2 {
		t.Fatalf("command line checks = %d, want 2 (before and after the native form)", checks)
	}
	if path != "" {
		t.Fatalf("%s would run despite an oversized native command line", path)
	}
}
