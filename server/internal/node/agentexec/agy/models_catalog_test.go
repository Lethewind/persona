package agy

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelsSignOutClassifier(t *testing.T) {
	signOutCases := []string{
		"Error: not signed in. Please run agy to authenticate.",
		"Please sign in",
		"Please log in before continuing",
		"signed out",
		"logged out",
		"not logged in",
		"HTTP 401 Unauthorized",
		"401: Unauthorized",
		"401: UNAUTHENTICATED",
		"401",
		"Error 401: Request had invalid authentication credentials",
		`{"code":401,"status":"Unauthorized"}`,
		"rpc error: code = Unauthenticated desc = invalid credentials",
		"auth required: missing oauth session",
		"Authentication required to list models",
		"OAuth token expired",
		"Your session has expired",
		"invalid refresh token",
		"refresh token is invalid",
		"refresh token for user@example.com has expired",
		"revoked credentials",
		"invalid_grant",
		"re-authenticate with agy",
		"agy_not_logged_in",
		"https://accounts.google.com/o/oauth2/v2/auth?flowName=GlifWebSignIn",
		"http://127.0.0.1:9999/auth_success_gemini",
		"\x1b[31m401 UNAUTHENTICATED\x1b[0m",
	}
	for _, msg := range signOutCases {
		if !textIndicatesModelsSignOut(msg) {
			t.Errorf("textIndicatesModelsSignOut(%q) = false, want true", msg)
		}
		err := errors.New(msg)
		if !IsModelsSignOutError(err) || !IsModelsNoFallbackError(err) {
			t.Errorf("error %q: SignOut=%v NoFallback=%v, want true/true", msg, IsModelsSignOutError(err), IsModelsNoFallbackError(err))
		}
	}

	timeoutCases := []error{
		errors.New("agy_signin_timeout: waiting for sign in"),
		errors.New("signin_timeout"),
		context.DeadlineExceeded,
		context.Canceled,
		wrapModelsTimeoutError(errors.New("agy models failed: exit status 1")),
	}
	for _, err := range timeoutCases {
		if IsModelsSignOutError(err) {
			t.Errorf("timeout %q must not latch as genuine sign-out", err)
		}
		if !IsModelsNoFallbackError(err) {
			t.Errorf("timeout %q must block fallback", err)
		}
	}

	allowFallbackCases := []string{
		"Error: Eligibility check failed: Your current account is not eligible for Antigravity, because it is not currently available in your location.",
		"agy models failed: exit status 1 (EOF)",
		"503 Service Unavailable",
		"Sign-in service unavailable (503)",
		"x509: certificate has expired or is not yet valid",
		"connection reset by peer",
		"model-401\tModel 401",
		"gpt-401-preview\tGPT 401 Preview",
	}
	for _, msg := range allowFallbackCases {
		if textIndicatesModelsSignOut(msg) || textIndicatesModelsSignInTimeout(msg) {
			t.Errorf("non-auth error %q falsely matched sign-out/timeout", msg)
		}
		err := errors.New(msg)
		if IsModelsSignOutError(err) || IsModelsNoFallbackError(err) {
			t.Errorf("non-auth error %q must allow fallback", msg)
		}
	}
}

func TestModelsAuthScannerPastBufferAndSummaryLimits(t *testing.T) {
	var sanitizedInputs []string
	sanitizer := func(parts ...string) string {
		joined := strings.Join(parts, "\n")
		sanitizedInputs = append(sanitizedInputs, joined)
		joined = strings.ReplaceAll(joined, "sk-ant-verysecretvalue1234567890", "•••")
		return clipRunes(joined, maxScannerSummaryRunes)
	}
	scanner := newModelsAuthScanner(func(line string) string {
		if strings.HasPrefix(line, "[startup-noise]") {
			return ""
		}
		return line
	}, sanitizer)
	// Startup noise mentioning auth must be filtered out.
	if _, err := scanner.Write([]byte("[startup-noise] 401 unauthorized\n")); err != nil {
		t.Fatal(err)
	}
	if scanner.DetectedSignOut() {
		t.Fatal("filtered startup noise should not trigger sign-out")
	}

	// Unfiltered shell-startup login warning before 0x1e frame marker must be cleared on 0x1e.
	if _, err := scanner.Write([]byte("gh: not logged in\n\x1e")); err != nil {
		t.Fatal(err)
	}
	if scanner.DetectedSignOut() || scanner.Summary() != "" {
		t.Fatalf("0x1e frame marker failed to clear pre-frame state: signOut=%v summary=%q", scanner.DetectedSignOut(), scanner.Summary())
	}

	// Early auth marker split across chunks with secret past 200 chars -> sanitizer sees full unclipped line before clipping.
	pad := strings.Repeat("x", 210)
	if _, err := scanner.Write([]byte("401: UNAUTH")); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.Write([]byte("ENTICATED: invalid refresh token " + pad + " Bearer sk-ant-verysecretvalue1234567890\n")); err != nil {
		t.Fatal(err)
	}
	noise := strings.Repeat("stack trace frame line with no auth keywords at all\n", 300) // >15 KiB
	if n, err := scanner.Write([]byte(noise)); err != nil || n != len(noise) {
		t.Fatalf("Write noise = (%d, %v), want (%d, nil)", n, err, len(noise))
	}
	scanner.Flush()
	if !scanner.DetectedSignOut() {
		t.Fatal("scanner lost early auth marker after >12 KiB trailing output")
	}
	if !strings.Contains(scanner.Summary(), "invalid refresh token") {
		t.Fatalf("scanner summary = %q", scanner.Summary())
	}
	if strings.Contains(scanner.Summary(), "sk-ant-verysecretvalue1234567890") {
		t.Fatalf("secret leaked into scanner summary: %q", scanner.Summary())
	}
	if len(sanitizedInputs) == 0 || !strings.Contains(sanitizedInputs[len(sanitizedInputs)-1], "sk-ant-verysecretvalue1234567890") {
		t.Fatalf("sanitizer did not receive full unclipped line before clipping: %q", sanitizedInputs)
	}

	// Trailing partial line without newline must be detected on Flush().
	noNL := newModelsAuthScanner(nil, nil)
	if _, err := noNL.Write([]byte("Please sign in")); err != nil {
		t.Fatal(err)
	}
	noNL.Flush()
	if !noNL.DetectedSignOut() {
		t.Fatal("Flush did not detect trailing line without newline")
	}

	// Overlong single line (>4096 bytes) splitting a JSON secret across the boundary must detect sign-out
	// and substitute a fixed safe diagnostic without leaking any partial credential prefix.
	split := newModelsAuthScanner(nil, sanitizer)
	const splitSecret = "rt-splitsecret-prefix-9999999999"
	overlong := `401: Unauthorized ` + strings.Repeat("z", 4065) + ` {"refresh_token":"` + splitSecret + `"}`
	if _, err := split.Write([]byte(overlong)); err != nil {
		t.Fatal(err)
	}
	split.Flush()
	if !split.DetectedSignOut() || split.Summary() != "authentication required" || strings.Contains(split.Summary(), "rt-splitsecret") {
		t.Fatalf("overlong split JSON secret = (signOut=%v summary=%q), want safe fixed summary", split.DetectedSignOut(), split.Summary())
	}

	// Framed scanner ignores all bytes until 0x1e arrives.
	framed := newFramedModelsAuthScanner(nil, nil)
	if _, err := framed.Write([]byte("gh: not logged in\n")); err != nil {
		t.Fatal(err)
	}
	framed.Flush()
	if framed.SawFrame() || framed.DetectedSignOut() {
		t.Fatalf("framed scanner saw pre-frame text: sawFrame=%v signOut=%v", framed.SawFrame(), framed.DetectedSignOut())
	}

	// Timeout marker does not set DetectedSignOut.
	to := newModelsAuthScanner(nil, nil)
	if _, err := to.Write([]byte("agy_signin_timeout\n")); err != nil {
		t.Fatal(err)
	}
	if to.DetectedSignOut() || !to.DetectedTimeout() {
		t.Fatalf("timeout scanner = (signOut=%v, timeout=%v), want (false, true)", to.DetectedSignOut(), to.DetectedTimeout())
	}
}

func TestNativeSignOutLatch(t *testing.T) {
	var latch nativeSignOutLatch
	rootA := filepath.Join(t.TempDir(), "root-a")
	rootB := filepath.Join(t.TempDir(), "root-b")

	latch.MarkSignedOut(rootA, "account:aaa:111", true)
	if !latch.IsSignedOut(rootA, "account:aaa:111", true) {
		t.Fatal("expected rootA to stay latched for same credential stamp")
	}
	if latch.IsSignedOut(rootB, "account:bbb:222", true) {
		t.Fatal("rootB must stay independent of rootA")
	}
	// A second 401 with missing/unauthenticated stamp must NOT overwrite account:aaa:111 so restoring account:aaa:111 stays latched.
	latch.MarkSignedOut(rootA, "none", false)
	if !latch.IsSignedOut(rootA, "account:aaa:111", true) {
		t.Fatal("second 401 with none must not overwrite latched account stamp")
	}
	// Credential disappearance ("none") and malformed/unreadable stamps (authenticated=false) must NOT clear sign-out.
	if !latch.IsSignedOut(rootA, "none", false) {
		t.Fatal("credential disappearance (none) must keep sign-out latched")
	}
	if !latch.IsSignedOut(rootA, "content:deadbeef", false) || !latch.IsSignedOut(rootA, "stat:{0 0}", false) {
		t.Fatal("malformed/unreadable credential stamp must keep sign-out latched")
	}
	// Changing to a genuinely authenticated credential stamp automatically clears the latch.
	if latch.IsSignedOut(rootA, "account:aaa:new-token", true) {
		t.Fatal("changed authenticated credential stamp must clear latch")
	}
	if latch.IsSignedOut(rootA, "account:aaa:111", true) {
		t.Fatal("cleared latch must remain cleared")
	}

	// Authoritative CLI success clears even unknown-stamp latch.
	latch.MarkSignedOut(rootA, "", false)
	if !latch.IsSignedOut(rootA, "", false) {
		t.Fatal("unknown-stamp sign-out must stay latched until cleared")
	}
	latch.Clear(rootA)
	if latch.IsSignedOut(rootA, "", false) {
		t.Fatal("Clear must release latch")
	}

	// NativeSignInState classifies valid tokens as authenticated and empty/malformed/missing files as unauthenticated.
	t.Setenv(FileSignInEnv, "1")
	stateRoot := t.TempDir()
	tokenFile := filepath.Join(stateRoot, LegacyTokenFile)
	if _, auth := NativeSignInState(stateRoot, nil); auth {
		t.Fatal("missing token file must not be authenticated")
	}
	for name, body := range map[string]string{"empty": "", "malformed": "{not-json"} {
		if err := os.WriteFile(tokenFile, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, auth := NativeSignInState(stateRoot, nil); auth {
			t.Errorf("%s token file must not be authenticated", name)
		}
	}
	if err := os.WriteFile(tokenFile, []byte(`{"id_token_email":"u@example.com","refresh_token":"rt-ok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if stamp, auth := NativeSignInState(stateRoot, nil); !auth || !strings.HasPrefix(stamp, "account:") {
		t.Fatalf("valid token file = (%q, %v), want (account:..., true)", stamp, auth)
	}
	// Inherited AGY_CLI_FORCE_FILE_TOKEN_STORAGE=0 (off mode) is preserved even when a token file exists.
	origKC := KeychainStampFn
	t.Cleanup(func() { KeychainStampFn = origKC })
	KeychainStampFn = func() string { return "keychain:account:kc-email:kc-rt" }
	t.Setenv(FileSignInEnv, "0")
	if err := os.WriteFile(tokenFile, []byte("{malformed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if stamp, auth := NativeSignInState(stateRoot, nil); !auth || stamp != "account:kc-email:kc-rt" {
		t.Fatalf("off mode with inherited =0 got (%q, %v), want (account:kc-email:kc-rt, true)", stamp, auth)
	}
	// Unset env with malformed file forces file mode (matching FileSignInAssignment) and stays unauthenticated.
	t.Setenv(FileSignInEnv, "")
	if stamp, auth := NativeSignInState(stateRoot, []string{}); auth || !strings.HasPrefix(stamp, "content:") {
		t.Fatalf("unset env with malformed file got (%q, %v), want (content:..., false)", stamp, auth)
	}
}

func TestNormalizePaneModelsLoneSuffixParity(t *testing.T) {
	in := []proto.AgentModel{
		{ID: "solo-max", Name: "Solo Max", Efforts: []string{"max"}, DefaultEffort: "max"},
		{ID: "solo-default-max", Name: "Solo Default Max", DefaultEffort: "max"},
		{ID: "solo-explicit-max", Name: "Solo Explicit Multi", Efforts: []string{"low", "high"}, DefaultEffort: "high"},
		{ID: "gemini-4-neon-low", Name: "Neon Low", Efforts: []string{"low", "high"}, DefaultEffort: "low"},
		{ID: "gemini-4-neon-high", Name: "Neon High", Efforts: []string{"low", "high"}, DefaultEffort: "high"},
	}
	got := NormalizePaneModels(in)
	if len(got[0].Efforts) != 0 || got[0].DefaultEffort != "" {
		t.Fatalf("synthetic lone-suffix single effort retained pinning: %+v", got[0])
	}
	if len(got[1].Efforts) != 0 || got[1].DefaultEffort != "" {
		t.Fatalf("synthetic lone-suffix default-only retained pinning: %+v", got[1])
	}
	if !slices.Equal(got[2].Efforts, []string{"low", "high"}) || got[2].DefaultEffort != "high" {
		t.Fatalf("explicit multi-effort metadata on lone-suffix model was stripped: %+v", got[2])
	}
	if !slices.Equal(got[3].Efforts, []string{"low", "high"}) || got[3].DefaultEffort != "low" ||
		!slices.Equal(got[4].Efforts, []string{"low", "high"}) || got[4].DefaultEffort != "high" {
		t.Fatalf("multi-variant siblings altered: %+v", got[3:])
	}
	// Input slice must not be mutated in place.
	if len(in[0].Efforts) != 1 || in[0].DefaultEffort != "max" {
		t.Fatalf("NormalizePaneModels mutated caller slice: %+v", in[0])
	}
}

func TestPathScriptOverridesAccount(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, body []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, body, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Compiled binary (non-#! ELF/Mach-O/PE magic) -> allowed.
	nativeBin := write("agy-bin", []byte{0xcf, 0xfa, 0xed, 0xfe, 0x00, 0x01})
	if pathScriptOverridesAccount(nativeBin) {
		t.Fatal("compiled native binary must not be flagged as account override")
	}
	// Transparent transport-only shim reading $HOME without assigning it (and comments mentioning AGY_ACCOUNT) -> allowed.
	shim := write("agy-shim", []byte("#!/usr/bin/env bash\n# Comment: AGY_ACCOUNT=ignored\nREAL_AGY=\"$HOME/.local/bin/agy\"\nexport CLOUD_CODE_URL=\"http://127.0.0.1:18121\"\nexec \"$REAL_AGY\" \"$@\"\n"))
	if pathScriptOverridesAccount(shim) {
		t.Fatal("transparent transport-only shim must not be flagged as account override")
	}
	// Account / config / API-key / storage / data-dir / remote-agent / shebang-free / quoted / PowerShell overrides -> rejected.
	for name, body := range map[string]string{
		"agy-acct":         "#!/bin/sh\nAGY_ACCOUNT=work exec /usr/local/bin/agy \"$@\"\n",
		"agy-noshebang":    "AGY_ACCOUNT=work exec /usr/local/bin/agy \"$@\"\n",
		"agy-quoted":       "#!/bin/sh\nexport \"AGY_ACCOUNT=work\"\nexec agy \"$@\"\n",
		"agy-storage":      "#!/bin/sh\nAGY_CLI_FORCE_FILE_TOKEN_STORAGE=0 exec agy \"$@\"\n",
		"agy-cfg":          "#!/bin/sh\nexport ANTIGRAVITY_CLI_CONFIG_DIR=/tmp/alt\nexec agy \"$@\"\n",
		"agy-appenv":       "#!/bin/sh\nexport ANTIGRAVITY_APP_DATA_DIR=/tmp/alt\nexec agy \"$@\"\n",
		"agy-profenv":      "#!/bin/sh\nexport PERSONA_AGY_PROFILE=work\nexec agy \"$@\"\n",
		"agy-gac":          "#!/bin/sh\nexport GOOGLE_APPLICATION_CREDENTIALS=/tmp/sa.json\nexec agy \"$@\"\n",
		"agy-key":          "#!/bin/sh\nGEMINI_API_KEY=secret exec agy \"$@\"\n",
		"agy-home":         "#!/bin/sh\nHOME=/tmp/other exec agy \"$@\"\n",
		"agy-remote":       "#!/bin/sh\nexec agy --remote-agent \"$@\"\n",
		"agy-set":          "#!/bin/sh\nexec agy --settings '{\"modelProvider\":\"gemini\"}' \"$@\"\n",
		"agy-gemdir":       "#!/bin/sh\nexec agy --gemini_dir /tmp/g \"$@\"\n",
		"agy-gemdir-quote": "#!/bin/sh\nexec agy \"--gemini_dir=/tmp/g\" \"$@\"\n",
		"agy-gemdir2":      "#!/bin/sh\nexec agy --gemini-dir=/tmp/g \"$@\"\n",
		"agy-appdir":       "#!/bin/sh\nexec agy --app_data_dir /tmp/a \"$@\"\n",
		"agy-clidir":       "#!/bin/sh\nexec agy --cli_dir_name alt \"$@\"\n",
		"agy-mz-text":      "MZ=1\nAGY_ACCOUNT=work exec agy \"$@\"\n",
		"agy.ps1":          "$env:AGY_ACCOUNT = 'work'\n& agy @args\n",
	} {
		p := write(name, []byte(body))
		if !pathScriptOverridesAccount(p) {
			t.Errorf("%s: expected pathScriptOverridesAccount=true", name)
		}
	}
	// Valid ELF and valid PE headers are treated as compiled binaries.
	if pathScriptOverridesAccount(write("agy-elf", []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0})) {
		t.Fatal("ELF binary must not be flagged as script override")
	}
	pe := make([]byte, 128)
	pe[0], pe[1], pe[60] = 'M', 'Z', 64
	copy(pe[64:68], []byte{'P', 'E', 0, 0})
	if pathScriptOverridesAccount(write("agy.exe", pe)) {
		t.Fatal("PE binary must not be flagged as script override")
	}
	// Oversized non-compiled script (>64 KiB) fails closed.
	oversized := append([]byte("#!/bin/sh\n"), bytes.Repeat([]byte("echo ok\n"), 9000)...)
	if !pathScriptOverridesAccount(write("agy-huge", oversized)) {
		t.Fatal("non-compiled script >64 KiB must fail closed")
	}
	// Missing or empty path fails closed.
	if !pathScriptOverridesAccount("") || !pathScriptOverridesAccount(filepath.Join(dir, "missing")) {
		t.Fatal("missing/empty path must fail closed")
	}
}

func TestShellRCOverridesAgyAccount(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ZDOTDIR", "")
	if ShellRCOverridesAgyAccount(home) {
		t.Fatal("empty home should not report override")
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("# export AGY_ACCOUNT=ignored\nexport PATH=/usr/local/bin:$PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ShellRCOverridesAgyAccount(home) {
		t.Fatal("commented or unrelated exports must not report override")
	}
	for _, rcCase := range []struct {
		rel, line string
	}{
		{".zshrc", "export AGY_ACCOUNT=work\n"},
		{".zlogin", "export AGY_ACCOUNT=login-work\n"},
		{".zshenv", "ANTIGRAVITY_CLI_CONFIG_DIR=/tmp/alt\n"},
		{".bash_profile", "export GEMINI_API_KEY=secret\n"},
		{".profile", "export HOME=/tmp/other-home\n"},
		{filepath.Join("Documents", "PowerShell", "Microsoft.PowerShell_profile.ps1"), "$env:AGY_ACCOUNT = 'ps-work'\n"},
	} {
		h := t.TempDir()
		p := filepath.Join(h, rcCase.rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rcCase.line), 0o600); err != nil {
			t.Fatal(err)
		}
		if !ShellRCOverridesAgyAccount(h) {
			t.Errorf("%s (%q): expected ShellRCOverridesAgyAccount=true", rcCase.rel, rcCase.line)
		}
	}
	// Sourced local files (including multiple source directives on the same line) overriding AGY_ACCOUNT are followed and rejected.
	sourcedHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(sourcedHome, ".safe_env"), []byte("export FOO=bar\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourcedHome, ".agy_work"), []byte("export AGY_ACCOUNT=sourced-work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourcedHome, ".zshrc"), []byte("source ~/.safe_env; source ~/.agy_work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !ShellRCOverridesAgyAccount(sourcedHome) {
		t.Fatal("second sourced ~/.agy_work assigning AGY_ACCOUNT on same line must report override")
	}
	// ZDOTDIR override is also inspected.
	zdot := t.TempDir()
	if err := os.WriteFile(filepath.Join(zdot, ".zshrc"), []byte("export AGY_ACCOUNT=zdot-work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZDOTDIR", zdot)
	if !ShellRCOverridesAgyAccount(home) {
		t.Fatal("ZDOTDIR/.zshrc AGY_ACCOUNT export must report override")
	}
}

func TestParseModelListWithWindowsFrameReset(t *testing.T) {
	in := "startup-junk\tStartup Junk\nbanner\x1ereal-model\tReal Model\t1000000\n"
	models, windows, err := ParseModelListWithWindows(strings.NewReader(in), func(s string) int {
		if s == "1000000" {
			return 1_000_000
		}
		return 0
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "real-model" || windows["real-model"] != 1_000_000 {
		t.Fatalf("framed parse got models=%+v windows=%+v", models, windows)
	}
}

func TestNativeFallbackCoordinatorRejectsStaleCLIGen(t *testing.T) {
	var coord NativeFallbackCoordinator
	root := filepath.Join(t.TempDir(), "agy-root")
	preGen := coord.CLISuccessGen(root)
	entered := make(chan struct{})
	release := make(chan struct{})
	var committed bool
	done := make(chan bool, 1)
	go func() {
		_, changed, ok := coord.Fetch(t.Context(), root, preGen, func(context.Context) (proto.LauncherModels, error) {
			close(entered)
			<-release
			return proto.LauncherModels{Agent: "agy", Models: []proto.AgentModel{{ID: "stale-fallback"}}}, nil
		}, func() bool { return true }, func(proto.LauncherModels) bool {
			committed = true
			return true
		})
		done <- ok || changed
	}()
	<-entered
	coord.NoteCLISuccess(root, false, nil)
	close(release)
	if published := <-done; published || committed {
		t.Fatalf("stale fallback after newer CLI success must be rejected: published=%v committed=%v", published, committed)
	}
	// Non-native CLI success (clearSignOut=false) advances generation without clearing latched native sign-out.
	coord.MarkSignedOut(root, "account:aaa:111", true)
	coord.NoteCLISuccess(root, false, nil)
	if !coord.IsSignedOut(root, "account:aaa:111", true) {
		t.Fatal("non-native NoteCLISuccess(clearSignOut=false) must not clear latched native sign-out")
	}
	coord.NoteCLISuccess(root, true, nil)
	if coord.IsSignedOut(root, "account:aaa:111", true) {
		t.Fatal("native NoteCLISuccess(clearSignOut=true) must clear latched native sign-out")
	}
}

func TestDiscoverModelsRedactsAuthSummaryAndRejectsExitZeroTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh fixture")
	}
	redact := func(parts ...string) string {
		return strings.ReplaceAll(strings.Join(parts, " "), "secret-token-xyz", "[REDACTED]")
	}
	// Exit-0 with a sign-in banner containing a secret must fail as sign-out AND redact the secret.
	cmd := exec.Command("sh", "-c", "printf 'bogus\\tBogus\\n'; printf 'Please sign in bearer=secret-token-xyz\\n' >&2")
	_, _, err := DiscoverModels(t.Context(), cmd, "agy", false, func(s string) string { return s }, redact, nil)
	if err == nil || !IsModelsSignOutError(err) || strings.Contains(err.Error(), "secret-token-xyz") || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("exit-0 sign-in redaction got err=%v", err)
	}
	// Exit-0 with agy_signin_timeout alongside rows must fail as timeout (not sign-out, no fallback).
	cmdTO := exec.Command("sh", "-c", "printf 'bogus\\tBogus\\n'; printf 'agy_signin_timeout\\n' >&2")
	_, _, err = DiscoverModels(t.Context(), cmdTO, "agy", false, func(s string) string { return s }, redact, nil)
	if err == nil || IsModelsSignOutError(err) || !IsModelsNoFallbackError(err) {
		t.Fatalf("exit-0 signin_timeout got err=%v (signOut=%v noFallback=%v)", err, IsModelsSignOutError(err), IsModelsNoFallbackError(err))
	}
	// Genuine 401 printed before context deadline exceeded preserves sign-out classification.
	// exec: a sleep of its own would outlive the killed sh and hold stderr open.
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	cmdHang := exec.CommandContext(ctx, "sh", "-c", "printf '401 UNAUTHENTICATED bearer=secret-token-xyz\\n' >&2; exec sleep 5")
	_, _, err = DiscoverModels(ctx, cmdHang, "agy", false, func(s string) string { return s }, redact, nil)
	if err == nil || !IsModelsSignOutError(err) || strings.Contains(err.Error(), "secret-token-xyz") {
		t.Fatalf("401-before-timeout got err=%v (signOut=%v)", err, IsModelsSignOutError(err))
	}
	// Framed discovery rejects pre-frame startup output on both exit-0 and exit-1 without latching sign-out.
	cmdPre0 := exec.Command("sh", "-c", "printf 'startup-junk\\tStartup Junk\\n'")
	_, _, err = DiscoverModels(t.Context(), cmdPre0, "agy", true, func(s string) string { return s }, redact, nil)
	if err == nil || IsModelsSignOutError(err) || !IsModelsNoFallbackError(err) || !strings.Contains(err.Error(), "missing catalog marker") {
		t.Fatalf("framed exit-0 without 0x1e got err=%v (signOut=%v noFallback=%v)", err, IsModelsSignOutError(err), IsModelsNoFallbackError(err))
	}
	cmdPre1 := exec.Command("sh", "-c", "printf 'gh: not logged in\\n' >&2; exit 1")
	_, _, err = DiscoverModels(t.Context(), cmdPre1, "agy", true, func(s string) string { return s }, redact, nil)
	if err == nil || IsModelsSignOutError(err) || !IsModelsNoFallbackError(err) {
		t.Fatalf("framed exit-1 before 0x1e got err=%v (signOut=%v noFallback=%v)", err, IsModelsSignOutError(err), IsModelsNoFallbackError(err))
	}
	// Nonzero exit with an overlong (>4096-byte) single line containing a truncated secret still uses safe summary (never raw tail).
	cmdOverflow := exec.Command("sh", "-c", "printf '401: Unauthorized %4100s {\"refresh_token\":\"secret-token-xyz\"}' '' >&2; exit 1")
	_, _, err = DiscoverModels(t.Context(), cmdOverflow, "agy", false, func(s string) string { return s }, func(parts ...string) string { return strings.Join(parts, " ") }, nil)
	if err == nil || !IsModelsSignOutError(err) || strings.Contains(err.Error(), "secret-token-xyz") || !strings.Contains(err.Error(), "authentication required") {
		t.Fatalf("overflow nonzero exit leaked raw tail: err=%v", err)
	}
	// Nonzero exit with an overlong (>4096-byte) line AFTER an early 401 line still marks HasOverflow and uses safe summary (never raw tail).
	cmdPostOverflow := exec.Command("sh", "-c", "printf '401: Unauthorized\\n%4100s {\"refresh_token\":\"secret-token-xyz\"}\\n' '' >&2; exit 1")
	_, _, err = DiscoverModels(t.Context(), cmdPostOverflow, "agy", false, func(s string) string { return s }, func(parts ...string) string { return strings.Join(parts, " ") }, nil)
	if err == nil || !IsModelsSignOutError(err) || strings.Contains(err.Error(), "secret-token-xyz") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("post-signout overflow nonzero exit leaked raw tail: err=%v", err)
	}
	// WrapModelsNonNativeError blocks fallback without classifying as sign-out.
	nonNativeErr := WrapModelsNonNativeError(errors.New("Eligibility check failed"))
	if IsModelsSignOutError(nonNativeErr) || !IsModelsNoFallbackError(nonNativeErr) {
		t.Fatalf("WrapModelsNonNativeError: signOut=%v noFallback=%v, want false/true", IsModelsSignOutError(nonNativeErr), IsModelsNoFallbackError(nonNativeErr))
	}
}
