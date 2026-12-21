package claude

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClaudeOnboardingVerdict(t *testing.T) {
	dir := t.TempDir()

	missing := filepath.Join(dir, "missing.json")
	if ready, known := OnboardingVerdict(missing); !known || ready {
		t.Fatalf("missing config: ready=%v known=%v, want not ready, known", ready, known)
	}

	writeConfig := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	cases := []struct {
		name      string
		file      string
		wantReady bool
		wantKnown bool
	}{
		{"flag true", writeConfig(t.Name()+"-true.json", `{"hasCompletedOnboarding":true}`), true, true},
		{"flag false", writeConfig(t.Name()+"-false.json", `{"hasCompletedOnboarding":false}`), false, true},
		{"flag absent", writeConfig(t.Name()+"-absent.json", `{}`), false, true},
		{"flag among other keys", writeConfig(t.Name()+"-other.json", `{"theme":"dark","hasCompletedOnboarding":true,"foo":1}`), true, true},
		{"malformed json", writeConfig(t.Name()+"-bad.json", `{not json`), true, false},
		{"empty file", writeConfig(t.Name()+"-empty.json", ``), true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ready, known := OnboardingVerdict(tc.file)
			if ready != tc.wantReady || known != tc.wantKnown {
				t.Fatalf("got ready=%v known=%v, want ready=%v known=%v", ready, known, tc.wantReady, tc.wantKnown)
			}
		})
	}

	// A directory where a file is expected is an unreadable-for-another-reason case: unknown, not a verdict.
	if ready, known := OnboardingVerdict(t.TempDir()); known || !ready {
		t.Fatalf("directory path: ready=%v known=%v, want unknown", ready, known)
	}
}

func TestModernClaudeConfig(t *testing.T) {
	for _, p := range []string{
		"/home/me/.claude.json",
		"/home/me/.claude/.claude-custom-oauth.json",
	} {
		if !ModernClaudeConfig(p) {
			t.Errorf("%s should carry hasCompletedOnboarding", p)
		}
	}
	for _, p := range []string{
		"/home/me/.claude/.config.json",
		"/home/me/settings.json",
	} {
		if ModernClaudeConfig(p) {
			t.Errorf("%s is not a modern onboarding config", p)
		}
	}
}
