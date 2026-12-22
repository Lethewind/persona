package codexhooks_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
)

func TestCodexHooksTrustRejectsUnsafeMetadata(t *testing.T) {
	for _, patch := range []string{
		`"async":false`, `"enabled":false`, `"timeoutSec":60`, `"timeoutSec":0`, `"eventName":"permissionRequest"`, `"trustStatus":"future"`,
	} {
		t.Run(patch, func(t *testing.T) {
			raw := json.RawMessage(`{"command":"personad codex-hook","handlerType":"command","async":true,"enabled":true,"timeoutSec":5,"eventName":"sessionStart","trustStatus":"trusted"}`)
			var hook map[string]json.RawMessage
			_ = json.Unmarshal(raw, &hook)
			var changed map[string]json.RawMessage
			if err := json.Unmarshal([]byte("{"+patch+"}"), &changed); err != nil {
				t.Fatal(err)
			}
			for key, value := range changed {
				hook[key] = value
			}
			raw, _ = json.Marshal(hook)
			var entry codexhooks.HooksListEntry
			if err := json.Unmarshal([]byte(`{"hooks":[`+string(raw)+`]}`), &entry); err != nil {
				t.Fatal(err)
			}
			entries := []codexhooks.HooksListEntry{entry}
			if issues := codexhooks.TrustIssues(entries, t.TempDir(), "en", true); len(issues) == 0 {
				t.Fatalf("unsafe metadata was accepted: %s", raw)
			}
		})
	}
}

func TestIsClaudeCodexInit(t *testing.T) {
	strJSON := func(s string) json.RawMessage {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, tc := range []struct {
		name            string
		rawUA           json.RawMessage
		rawPlatformOs   json.RawMessage
		expectedClient  string
		expectedVersion string
		want            bool
	}{
		{
			name:            "claude-codex macos",
			rawUA:           strJSON("persona/0.163.0-alpha.10.2 (macos; aarch64) claude-codex (persona; 0.3.4)"),
			rawPlatformOs:   strJSON("macos"),
			expectedClient:  "persona",
			expectedVersion: "0.3.4",
			want:            true,
		},
		{
			name:            "claude-codex linux empty node version maps to unknown",
			rawUA:           strJSON("persona/0.177.3 (linux; x86_64) claude-codex (persona; unknown)"),
			rawPlatformOs:   strJSON("linux"),
			expectedClient:  "persona",
			expectedVersion: "",
			want:            true,
		},
		{
			name:            "claude-codex nested parens in client version",
			rawUA:           strJSON("persona/0.177.3 (windows; x86_64) claude-codex (persona; 1.0 (dev))"),
			rawPlatformOs:   strJSON("windows"),
			expectedClient:  "persona",
			expectedVersion: "1.0 (dev)",
			want:            true,
		},
		{
			name:            "claude-codex omitted platformOs",
			rawUA:           strJSON("persona/0.163.0-alpha.10.2 (macos; aarch64) claude-codex (persona; 0.3.4)"),
			rawPlatformOs:   nil,
			expectedClient:  "persona",
			expectedVersion: "0.3.4",
			want:            true,
		},
		{
			name:            "claude-codex null platformOs",
			rawUA:           strJSON("persona/0.163.0-alpha.10.2 (macos; aarch64) claude-codex (persona; 0.3.4)"),
			rawPlatformOs:   json.RawMessage(`null`),
			expectedClient:  "persona",
			expectedVersion: "0.3.4",
			want:            true,
		},
		{
			name:            "different echoed client name rejected",
			rawUA:           strJSON("codex-app/0.163.0-alpha.10.2 (macos; aarch64) claude-codex (codex-app; 0.3.4)"),
			rawPlatformOs:   strJSON("macos"),
			expectedClient:  "persona",
			expectedVersion: "0.3.4",
			want:            false,
		},
		{
			name:            "different echoed client version rejected",
			rawUA:           strJSON("persona/0.163.0-alpha.10.2 (macos; aarch64) claude-codex (persona; 9.9.9)"),
			rawPlatformOs:   strJSON("macos"),
			expectedClient:  "persona",
			expectedVersion: "0.3.4",
			want:            false,
		},
		{
			name:            "non-string userAgent fails closed",
			rawUA:           json.RawMessage(`123`),
			rawPlatformOs:   strJSON("macos"),
			expectedClient:  "persona",
			expectedVersion: "0.3.4",
			want:            false,
		},
		{
			name:            "non-string platformOs fails closed",
			rawUA:           strJSON("persona/0.163.0-alpha.10.2 (macos; aarch64) claude-codex (persona; 0.3.4)"),
			rawPlatformOs:   json.RawMessage(`{"name":"macos"}`),
			expectedClient:  "persona",
			expectedVersion: "0.3.4",
			want:            false,
		},
		{
			name:            "empty string platformOs fails closed",
			rawUA:           strJSON("persona/0.163.0-alpha.10.2 (macos; aarch64) claude-codex (persona; 0.3.4)"),
			rawPlatformOs:   strJSON(""),
			expectedClient:  "persona",
			expectedVersion: "0.3.4",
			want:            false,
		},
		{
			name:            "native codex macos with TERM_PROGRAM=claude-codex rejected",
			rawUA:           strJSON("persona/0.177.3 (Mac OS 27.2.1; arm64) claude-codex (persona; 1.2.3)"),
			rawPlatformOs:   strJSON("macos"),
			expectedClient:  "persona",
			expectedVersion: "1.2.3",
			want:            false,
		},
		{
			name:            "native codex linux ubuntu with TERM=claude-codex rejected",
			rawUA:           strJSON("persona/0.177.3 (Ubuntu 24.04; x86_64) claude-codex (persona; 1.2.3)"),
			rawPlatformOs:   strJSON("linux"),
			expectedClient:  "persona",
			expectedVersion: "1.2.3",
			want:            false,
		},
		{
			name:            "native codex linux unknown with TERM=claude-codex rejected",
			rawUA:           strJSON("persona/0.177.3 (Linux Unknown; aarch64) claude-codex (persona; 1.2.3)"),
			rawPlatformOs:   strJSON("linux"),
			expectedClient:  "persona",
			expectedVersion: "1.2.3",
			want:            false,
		},
		{
			name:            "native codex windows with TERM=claude-codex rejected",
			rawUA:           strJSON("persona/0.177.3 (Windows 11; x86_64) claude-codex (persona; 1.2.3)"),
			rawPlatformOs:   strJSON("windows"),
			expectedClient:  "persona",
			expectedVersion: "1.2.3",
			want:            false,
		},
		{
			name:            "native codex arm64 cpu rejected even with lowercase os",
			rawUA:           strJSON("persona/0.177.3 (macos; arm64) claude-codex (persona; 1.2.3)"),
			rawPlatformOs:   strJSON("macos"),
			expectedClient:  "persona",
			expectedVersion: "1.2.3",
			want:            false,
		},
		{
			name:            "platformOs mismatch rejected",
			rawUA:           strJSON("persona/0.163.0-alpha.10.2 (linux; x86_64) claude-codex (persona; 0.3.4)"),
			rawPlatformOs:   strJSON("macos"),
			expectedClient:  "persona",
			expectedVersion: "0.3.4",
			want:            false,
		},
		{
			name:            "native codex dumb",
			rawUA:           strJSON("persona/0.177.3 (Mac OS 27.2.1; arm64) dumb (persona; 1.2.3)"),
			rawPlatformOs:   strJSON("macos"),
			expectedClient:  "persona",
			expectedVersion: "1.2.3",
			want:            false,
		},
		{
			name:            "native codex xterm",
			rawUA:           strJSON("persona/0.177.3 (Mac OS 27.2.1; arm64) xterm-256color (persona; 1.2.3)"),
			rawPlatformOs:   strJSON("macos"),
			expectedClient:  "persona",
			expectedVersion: "1.2.3",
			want:            false,
		},
		{
			name:            "native codex unknown terminal",
			rawUA:           strJSON("persona/0.177.3 (Mac OS 27.2.1; arm64) unknown (persona; 1.2.3)"),
			rawPlatformOs:   strJSON("macos"),
			expectedClient:  "persona",
			expectedVersion: "1.2.3",
			want:            false,
		},
		{
			name:            "empty",
			rawUA:           strJSON(""),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
		{
			name:            "bare marker",
			rawUA:           strJSON("claude-codex"),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
		{
			name:            "spoofed in client name",
			rawUA:           strJSON("claude-codex/0.177.3 (Mac OS 27.2.1; arm64) dumb (claude-codex; 1.0)"),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
		{
			name:            "spoofed in os slot",
			rawUA:           strJSON("persona/0.177.3 (claude-codex; arm64) dumb (persona; 1.0)"),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
		{
			name:            "spoofed in client version",
			rawUA:           strJSON("persona/0.177.3 (Mac OS 27.2.1; arm64) dumb (persona; claude-codex)"),
			expectedClient:  "persona",
			expectedVersion: "claude-codex",
			want:            false,
		},
		{
			name:            "originator with suffix",
			rawUA:           strJSON("persona/0.177.3 (macos; aarch64) claude-codex-fork (persona; 1.0)"),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
		{
			name:            "originator with extra token",
			rawUA:           strJSON("persona/0.177.3 (macos; aarch64) xterm claude-codex (persona; 1.0)"),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
		{
			name:            "missing space before platform group",
			rawUA:           strJSON("persona/1(linux; x86_64) claude-codex (persona; 1)"),
			expectedClient:  "persona",
			expectedVersion: "1",
			want:            false,
		},
		{
			name:            "extra parenthesized group after marker",
			rawUA:           strJSON("persona/1 (linux; x86_64) claude-codex (preview) (persona; 1)"),
			expectedClient:  "persona",
			expectedVersion: "1",
			want:            false,
		},
		{
			name:            "unbalanced nested paren in client version",
			rawUA:           strJSON("persona/1 (linux; x86_64) claude-codex (persona; 1 (dev)"),
			expectedClient:  "persona",
			expectedVersion: "1 (dev",
			want:            false,
		},
		{
			name:            "mismatched client names",
			rawUA:           strJSON("persona/1 (linux; x86_64) claude-codex (other; 1)"),
			expectedClient:  "persona",
			expectedVersion: "1",
			want:            false,
		},
		{
			name:            "control whitespace around marker",
			rawUA:           strJSON("persona/1 (linux; x86_64)\tclaude-codex\t(persona; 1)"),
			expectedClient:  "persona",
			expectedVersion: "1",
			want:            false,
		},
		{
			name:            "leading whitespace",
			rawUA:           strJSON(" persona/1 (linux; x86_64) claude-codex (persona; 1)"),
			expectedClient:  "persona",
			expectedVersion: "1",
			want:            false,
		},
		{
			name:            "trailing whitespace",
			rawUA:           strJSON("persona/1 (linux; x86_64) claude-codex (persona; 1) "),
			expectedClient:  "persona",
			expectedVersion: "1",
			want:            false,
		},
		{
			name:            "missing spaces around marker",
			rawUA:           strJSON("persona/0.163.0 (macos; aarch64)claude-codex(persona; 1.0)"),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
		{
			name:            "missing semicolon in platform",
			rawUA:           strJSON("persona/0.163.0 (macos) claude-codex (persona; 1.0)"),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
		{
			name:            "missing space after semicolon in platform",
			rawUA:           strJSON("persona/0.163.0 (macos;aarch64) claude-codex (persona; 1.0)"),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
		{
			name:            "missing semicolon in client info",
			rawUA:           strJSON("persona/0.163.0 (macos; aarch64) claude-codex (persona)"),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
		{
			name:            "unclosed trailing paren",
			rawUA:           strJSON("persona/0.163.0 (macos; aarch64) claude-codex (persona; 1.0"),
			expectedClient:  "persona",
			expectedVersion: "1.0",
			want:            false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexhooks.IsClaudeCodexInit(tc.rawUA, tc.rawPlatformOs, tc.expectedClient, tc.expectedVersion); got != tc.want {
				t.Fatalf("IsClaudeCodexInit(%s, %s, %q, %q) = %v, want %v", tc.rawUA, tc.rawPlatformOs, tc.expectedClient, tc.expectedVersion, got, tc.want)
			}
		})
	}
}
