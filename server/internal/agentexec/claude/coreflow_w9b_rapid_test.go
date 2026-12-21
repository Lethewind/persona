package claude

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestCoreFlowPickedEnvTable pins the parser precedence and first-non-empty
// value rule on hard separator/key cases.
func TestCoreFlowPickedEnvTable(t *testing.T) {
	keys := []string{"CODEX_THREAD_ID", "PERSONA_AGENT_INTRODUCED", "CLAUDECODE"}
	cases := []struct {
		name    string
		listing string
		want    map[string]string
	}{
		{"nul separated", "FOO=bar\x00CODEX_THREAD_ID=t9\x00PERSONA_AGENT_INTRODUCED=1",
			map[string]string{"CODEX_THREAD_ID": "t9", "PERSONA_AGENT_INTRODUCED": "1"}},
		{"space separated", "CLAUDECODE=1 CODEX_THREAD_ID=t2",
			map[string]string{"CLAUDECODE": "1", "CODEX_THREAD_ID": "t2"}},
		{"tab and cr separators", "CODEX_THREAD_ID=a\tCLAUDECODE=1\r",
			map[string]string{"CODEX_THREAD_ID": "a", "CLAUDECODE": "1"}},
		{"unknown key dropped", "UNRELATED=x CODEX_THREAD_ID=keep",
			map[string]string{"CODEX_THREAD_ID": "keep"}},
		{"first non empty wins", "CODEX_THREAD_ID=first CODEX_THREAD_ID=second",
			map[string]string{"CODEX_THREAD_ID": "first"}},
		{"empty first then value", "CODEX_THREAD_ID= CODEX_THREAD_ID=later",
			map[string]string{"CODEX_THREAD_ID": "later"}},
		{"value may contain equals", "CODEX_THREAD_ID=a=b=c",
			map[string]string{"CODEX_THREAD_ID": "a=b=c"}},
		{"no equals ignored", "JUSTKEY CODEX_THREAD_ID=v",
			map[string]string{"CODEX_THREAD_ID": "v"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PickedEnv(tc.listing, keys)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("PickedEnv=%v want %v", got, tc.want)
			}
		})
	}
}

// TestRapidCoreFlowPickedEnvInvariant generates arbitrary NAME=VALUE tokens and
// checks that every returned key is allowed and every value matches its token.
func TestRapidCoreFlowPickedEnvInvariant(t *testing.T) {
	allowed := []string{"A", "B", "C"}
	rapid.Check(t, func(rt *rapid.T) {
		var parts []string
		want := map[string]string{}
		for i := 0; i < rapid.IntRange(0, 12).Draw(rt, "tokens"); i++ {
			key := rapid.SampledFrom(allowed).Draw(rt, "key")
			val := rapid.StringMatching(`[a-z0-9]{0,6}`).Draw(rt, "val")
			sep := rapid.SampledFrom([]string{"\x00", " ", "\t", "\n", "\r"}).Draw(rt, "sep")
			parts = append(parts, key+"="+val)
			if _, seen := want[key]; !seen && val != "" {
				want[key] = val
			}
			parts = append(parts, sep)
		}
		got := PickedEnv(strings.Join(parts, ""), allowed)
		for k, v := range got {
			if !containsKey(allowed, k) {
				rt.Fatalf("returned disallowed key %q", k)
			}
			if want[k] != v {
				rt.Fatalf("key %q=%q want %q (first non-empty)", k, v, want[k])
			}
		}
	})
}

func containsKey(keys []string, want string) bool {
	for _, k := range keys {
		if k == want {
			return true
		}
	}
	return false
}

// TestCoreFlowAgentIntroducedTable pins the marker precedence table.
func TestCoreFlowAgentIntroducedTable(t *testing.T) {
	markers := DefaultAgentEnvMarkers
	cases := []struct {
		name       string
		env        map[string]string
		agent, own string
		want       bool
	}{
		{"empty", nil, "claude", "s1", false},
		{"claude own session", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, "claude", "s1", false},
		{"claude parent session", map[string]string{"CLAUDE_CODE_SESSION_ID": "s2"}, "claude", "s1", true},
		{"claude child flag", map[string]string{"CLAUDE_CODE_CHILD_SESSION": "1"}, "claude", "s2", true},
		{"codex thread", map[string]string{"CODEX_THREAD_ID": "t1"}, "claude", "s2", true},
		{"codex own", map[string]string{"CODEX_THREAD_ID": "t1"}, "codex", "t1", false},
		{"codex parent", map[string]string{"CODEX_THREAD_ID": "t2"}, "codex", "t1", true},
		{"agy own conversation", map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "c1"}, "agy", "c1", false},
		{"persona introduced one", map[string]string{"PERSONA_AGENT_INTRODUCED": "1"}, "codex", "t1", true},
		{"persona introduced zero", map[string]string{"PERSONA_AGENT_INTRODUCED": "0"}, "codex", "t1", false},
		{"persona introduced false", map[string]string{"PERSONA_AGENT_INTRODUCED": "false"}, "codex", "t1", false},
		{"claude marker own agent", map[string]string{"CLAUDECODE": "1"}, "claude", "x", false},
		{"claude marker other agent", map[string]string{"CLAUDECODE": "1"}, "codex", "x", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AgentIntroducedByEnv(tc.env, tc.agent, tc.own, markers); got != tc.want {
				t.Fatalf("AgentIntroducedByEnv=%v want %v", got, tc.want)
			}
		})
	}
}

// TestCoreFlowRuntimeSessionIDAlias checks canonical-over-alias precedence.
func TestCoreFlowRuntimeSessionIDAlias(t *testing.T) {
	names := []string{"PERSONA_SESSION_ID", "PERSONA_SESSION_ID_LEGACY"}
	if got := RuntimeEnvSessionID(map[string]string{"PERSONA_SESSION_ID": "canon", "PERSONA_SESSION_ID_LEGACY": "leg"}, names); got != "canon" {
		t.Fatalf("canonical must win, got %q", got)
	}
	if got := RuntimeEnvSessionID(map[string]string{"PERSONA_SESSION_ID_LEGACY": "leg"}, names); got != "leg" {
		t.Fatalf("alias fallback got %q", got)
	}
	if got := RuntimeEnvSessionID(map[string]string{}, names); got != "" {
		t.Fatalf("empty env got %q", got)
	}
}

// TestCoreFlowPowerShellPath pins the prepend and case-insensitive first-entry
// precedence. The prefix is always the first segment; the chosen base is the
// settings PATH when present, else the process PATH.
func TestCoreFlowPowerShellPath(t *testing.T) {
	pwsh := filepath.Join("opt", "PowerShell", "7", "pwsh")
	prefix := filepath.Dir(pwsh)
	sep := string(os.PathListSeparator)

	// No settings PATH: the process PATH is the base and the prefix is prepended.
	if got := ResolvePowerShellPath("", "/usr/bin"+sep+"/bin", pwsh, false); got != prefix+sep+"/usr/bin"+sep+"/bin" {
		t.Fatalf("prepend got %q", got)
	}
	// The prefix already leads (case-insensitively): no duplicate.
	already := prefix + sep + "/usr/bin"
	if got := ResolvePowerShellPath("", already, pwsh, false); got != already {
		t.Fatalf("already-first must be unchanged, got %q", got)
	}
	// A settings PATH overrides the process PATH as the base; the prefix is still prepended.
	settingsBase := "/settings/bin" + sep + "/x"
	got := ResolvePowerShellPath(settingsBase, "/proc/bin", pwsh, true)
	if want := prefix + sep + settingsBase; got != want {
		t.Fatalf("settings base got %q want %q", got, want)
	}
	if strings.Contains(got, "/proc/bin") {
		t.Fatalf("process PATH leaked into settings result: %q", got)
	}
	// Case-insensitive first-segment match still counts as already present.
	upper := strings.ToUpper(prefix) + sep + "/usr/bin"
	if got := ResolvePowerShellPath("", upper, pwsh, false); got != upper {
		t.Fatalf("case-insensitive prefix must not duplicate, got %q", got)
	}
}

// TestCoreFlowRewriteSettingsArgs pins --settings stripping, separator
// preservation and the missing-value error.
func TestCoreFlowRewriteSettingsArgs(t *testing.T) {
	got, err := RewriteSettingsArgs([]string{"--settings", "/old.json", "claude", "--settings=/eq.json", "--", "prompt"}, "/new.json")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"claude", "--settings", "/new.json", "--", "prompt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if _, err := RewriteSettingsArgs([]string{"--settings"}, "/new.json"); err == nil ||
		!strings.Contains(err.Error(), "requires a value before the prompt separator") {
		t.Fatalf("missing value error = %v", err)
	}
}

// TestCoreFlowManagedEnvLayersOrder creates managed-settings.json plus drop-ins
// and verifies reverse-alphabetical drop-ins precede the file and hidden files
// are skipped.
func TestCoreFlowManagedEnvLayersOrder(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "managed-settings.d")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.json", "b.json", ".hidden.json", "note.txt"} {
		if err := os.WriteFile(filepath.Join(d, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "managed-settings.json")
	got := ManagedEnvLayers([]string{file})
	want := []string{
		filepath.Join(d, "b.json"),
		filepath.Join(d, "a.json"),
		file,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("layers=%v want %v", got, want)
	}
}

// TestCoreFlowPolicyPaths pins platform inputs and ordering.
func TestCoreFlowPolicyPaths(t *testing.T) {
	got := PolicyPaths("/profile", []string{"/mac/managed.json"}, []string{"/mac/d"}, `C:\PF`)
	wantPrefix := []string{
		filepath.Join("/profile", "remote-settings.json"),
		"/etc/claude-code/managed-settings.json",
		"/etc/claude-code/managed-settings.d",
		"/mac/managed.json",
		"/mac/d",
		filepath.Join(`C:\PF`, "ClaudeCode", "managed-settings.json"),
		filepath.Join(`C:\PF`, "ClaudeCode", "managed-settings.d"),
	}
	if !reflect.DeepEqual(got, wantPrefix) {
		t.Fatalf("paths=%v want %v", got, wantPrefix)
	}
}

// TestCoreFlowTempDirClassifier pins the stable cross-platform classification.
func TestCoreFlowTempDirClassifier(t *testing.T) {
	for _, dir := range []string{"/tmp/claude-prof", "/private/tmp/claude", "/var/tmp/x", "/home/me/tmp-test", "/home/me/test-temp"} {
		if !IsTempClaudeDir(dir) {
			t.Errorf("expected temp: %s", dir)
		}
	}
	for _, dir := range []string{"/home/me/.claude", "/home/me/work", "/opt/claude"} {
		if IsTempClaudeDir(dir) {
			t.Errorf("expected not temp: %s", dir)
		}
	}
}

// TestCoreFlowAttachImages pins the empty-path passthrough and tag shape.
func TestCoreFlowAttachImages(t *testing.T) {
	if got := AttachImages("hello", nil); got != "hello" {
		t.Fatalf("no paths should return text unchanged, got %q", got)
	}
	got := AttachImages("  text  ", []string{"/a.png", "/b.png"})
	want := "text\n\n<attached_images>\n/a.png\n/b.png\n</attached_images>"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

// TestCoreFlowDesktopVersion walks up to the claude-code version directory.
func TestCoreFlowDesktopVersion(t *testing.T) {
	p := filepath.Join("root", "claude-code", "2.1.326", "build", "claude.app", "Contents", "MacOS", "claude")
	if got := DesktopCLIVersion(p); got != "2.1.326" {
		t.Fatalf("version=%q want 2.1.326", got)
	}
	if got := DesktopCLIVersion(filepath.Join("root", "other", "claude")); got != "" {
		t.Fatalf("version without claude-code root=%q want empty", got)
	}
}

// TestCoreFlowOnboardingReadyAggregation covers legacy unknown, the default
// verdict and a finished alternate profile.
func TestCoreFlowOnboardingReadyAggregation(t *testing.T) {
	home := t.TempDir()
	legacy := filepath.Join(home, ".config.json")
	if ready, known := OnboardingReady(legacy, nil); known || !ready {
		t.Fatalf("legacy: ready=%v known=%v want true,false", ready, known)
	}
	defaultPath := filepath.Join(home, ".claude.json")
	if ready, known := OnboardingReady(defaultPath, nil); !known || ready {
		t.Fatalf("missing default: ready=%v known=%v want false,true", ready, known)
	}
	if err := os.WriteFile(defaultPath, []byte(`{"hasCompletedOnboarding":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	alt := t.TempDir()
	if err := os.WriteFile(filepath.Join(alt, ".claude.json"), []byte(`{"hasCompletedOnboarding":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if ready, known := OnboardingReady(defaultPath, []string{alt, "/relative/placeholder"}); known || !ready {
		t.Fatalf("onboarded alt: ready=%v known=%v want true,false", ready, known)
	}
	if ready, known := OnboardingReady(defaultPath, []string{t.TempDir()}); !known || ready {
		t.Fatalf("fresh alt: ready=%v known=%v want false,true", ready, known)
	}
}

// TestCoreFlowMessageStrings pins the exact user-facing refusal wording anchors.
func TestCoreFlowMessageStrings(t *testing.T) {
	msg := NotSignedInMessage("claude-work")
	if !strings.Contains(msg, `launcher "claude-work"`) || !strings.Contains(msg, "claude auth login") {
		t.Fatalf("default message missing anchors: %q", msg)
	}
	guessed := GuessedLauncherSignInMessage("claude", []string{"claude-work"})
	if !strings.Contains(guessed, "launchers here: claude-work") || !strings.Contains(guessed, "plain `claude`") {
		t.Fatalf("guessed message missing anchors: %q", guessed)
	}
	if hint := OnboardingBlockHint(false, true); !strings.Contains(hint, "hasCompletedOnboarding is unset") {
		t.Fatalf("block hint missing anchor: %q", hint)
	}
	if OnboardingBlockHint(true, true) != "" || OnboardingBlockHint(false, false) != "" {
		t.Fatal("block hint must be empty unless known and not ready")
	}
}

// TestCoreFlowLastShellLine pins the final-line extraction and trimming.
func TestCoreFlowLastShellLine(t *testing.T) {
	cases := map[string]string{
		"only\nlast":         "last",
		"noise\n  value  \n": "value",
		"  \n":               "",
		"":                   "",
		"single":             "single",
	}
	for in, want := range cases {
		if got := LastShellLine(in); got != want {
			t.Fatalf("LastShellLine(%q)=%q want %q", in, got, want)
		}
	}
}

// TestCoreFlowConfigDirInUse pins explicit-dir, default ~/.claude and the
// answers exclusion, using real directories so same-file comparison applies.
func TestCoreFlowConfigDirInUse(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	explicit := func() map[int]string { return map[int]string{1: dir} }
	if !ConfigDirInUse(home, explicit, nil)(dir) {
		t.Fatal("explicit matching config dir must count as in use")
	}
	defaultScan := func() map[int]string { return map[int]string{2: ""} }
	if !ConfigDirInUse(home, defaultScan, nil)(dir) {
		t.Fatal("empty CLAUDE_CONFIG_DIR must resolve to home/.claude")
	}
	answered := func(pid int) bool { return pid == 1 }
	if ConfigDirInUse(home, explicit, answered)(dir) {
		t.Fatal("a process the node answers must not count")
	}
	if !ConfigDirInUse(home, explicit, func(int) bool { return false })(dir) {
		t.Fatal("answers=false must leave the process counting")
	}
	other := t.TempDir()
	if ConfigDirInUse(home, explicit, nil)(other) {
		t.Fatal("an unrelated directory must not match")
	}
}
