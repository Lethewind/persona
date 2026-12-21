package claude

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Deterministic precedence/ordering cases for the moved auth-status parser: banners and escape codes are stripped,
// the last parseable object carrying a boolean loggedIn wins, and account fields are discarded.
func TestRunflowParseAuthStatusTable(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want proto.ClaudeAuthStatus
		ok   bool
	}{
		{
			name: "claude ai behind banner and OSC escape",
			in: "Welcome\n\x1b]1337;ShellIntegrationVersion=14\x07\n" +
				`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","email":"me@example.com","orgId":"org-1"}`,
			want: proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn, AuthMethod: "claude.ai", APIProvider: "firstParty"},
			ok:   true,
		},
		{
			name: "signed out exit one body",
			in:   `{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}`,
			want: proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn, AuthMethod: "none", APIProvider: "firstParty"},
			ok:   true,
		},
		{
			name: "api key source name kept",
			in:   `{"loggedIn":true,"authMethod":"api_key","apiProvider":"firstParty","apiKeySource":"ANTHROPIC_API_KEY"}`,
			want: proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn, AuthMethod: "api_key", APIProvider: "firstParty", KeySource: "ANTHROPIC_API_KEY"},
			ok:   true,
		},
		{
			name: "key itself is not a source",
			in:   `{"loggedIn":true,"apiKeySource":"sk-ant-abcdefghijklmnop"}`,
			want: proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn},
			ok:   true,
		},
		{
			name: "last object wins over an earlier decodable one",
			in: `{"loggedIn":false,"authMethod":"old"}
noise {"loggedIn":true,"authMethod":"new","apiProvider":"gw"}`,
			want: proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn, AuthMethod: "new", APIProvider: "gw"},
			ok:   true,
		},
		{
			name: "command not found is not a status",
			in:   "zsh:1: command not found: claude\n",
			ok:   false,
		},
		{
			name: "object without boolean loggedIn ignored",
			in:   `{"authMethod":"none"}`,
			ok:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseAuthStatus(tc.in)
			if ok != tc.ok {
				t.Fatalf("ok=%v, want %v (status=%+v)", ok, tc.ok, got)
			}
			if ok && got != tc.want {
				t.Fatalf("status=%+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRunflowKeySourceNameTable(t *testing.T) {
	cases := map[string]string{
		"ANTHROPIC_API_KEY":              "ANTHROPIC_API_KEY",
		"apiKeyHelper":                   "apiKeyHelper",
		"/login managed key":             "/login managed key",
		"  trimmed source  ":             "trimmed source",
		"":                               "",
		"sk-ant-abcdefghijklmnop":        "",
		"ghp_" + strings.Repeat("a", 40): "",
		strings.Repeat("x", 41):          "", // over the 40-char name bound
	}
	for in, want := range cases {
		if got := KeySourceName(in); got != want {
			t.Errorf("KeySourceName(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestRunflowAuthVersionTable(t *testing.T) {
	min := AuthMinVersion
	cases := map[string]bool{
		"2.1.41":     true,
		"2.1.42":     true,
		"2.1.308":    true,
		"3.0.0":      true,
		"2.2.0":      true,
		"2.1.40":     false,
		"2.0.99":     false,
		"1.9.9":      false,
		"2.1.41-rc1": true, // prerelease suffix ignored for the numeric compare
		"nonsense":   false,
		"2.1":        false,
		"":           false,
	}
	for v, want := range cases {
		if got := AuthVersionAtLeast(v, min); got != want {
			t.Errorf("AuthVersionAtLeast(%q)=%v, want %v", v, got, want)
		}
	}
}

func TestRunflowAssistantProfileTable(t *testing.T) {
	if HasAssistantProfile("", "", "") {
		t.Fatal("bare request must not select an assistant profile")
	}
	for _, ok := range []bool{
		HasAssistantProfile("assistant", "", ""),
		HasAssistantProfile("", "c-1", ""),
		HasAssistantProfile("", "", "legacy"),
	} {
		if !ok {
			t.Fatal("assistant context flag must select a profile")
		}
	}
}

// The one-shot program classification matrix mirrors the node white-box test: every exception row forces false, and the
// plain session under the source project is a program line.
func TestRunflowClassifyOneShotProgramTable(t *testing.T) {
	const plain = "5d500000-0000-4000-8000-0000000000a1"
	unlisted := map[string]bool{"u": true}
	forked := map[string]bool{"f": true}
	persona := []string{"-home-zhang-persona-"}
	path := "/home/u/.claude/projects/-src-app/" + plain + ".jsonl"
	underPersona := "/home/u/.claude/projects/-home-zhang-persona-assistant-x/" + plain + ".jsonl"

	base := func(id string) *proto.Session { return &proto.Session{SessionID: id} }
	cases := []struct {
		name string
		s    *proto.Session
		p    string
		unl  map[string]bool
		fork map[string]bool
		want bool
	}{
		{"plain program", base(plain), path, nil, nil, true},
		{"runtime source", &proto.Session{SessionID: "r", SourceKind: proto.SourceRuntime}, path, nil, nil, false},
		{"claude desktop", &proto.Session{SessionID: "d", SourceKind: proto.SourceClaudeDesktop}, path, nil, nil, false},
		{"started by persona", &proto.Session{SessionID: "p", StartedByPersona: true}, path, nil, nil, false},
		{"unlisted row", base("u"), path, unlisted, nil, false},
		{"forked row", base("f"), path, nil, forked, false},
		{"persona project prefix", base(plain), underPersona, nil, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyOneShotProgram(tc.s, tc.p, tc.unl, tc.fork, persona); got != tc.want {
				t.Fatalf("classify=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestRunflowEntrypointPairAndPrefix(t *testing.T) {
	if !OneShotPair("sdk-cli", "sdk-cli") {
		t.Fatal("sdk-cli both ends is a one-shot run")
	}
	if OneShotPair("cli", "sdk-cli") || OneShotPair("sdk-cli", "cli") {
		t.Fatal("a terminal end or start is not a pure one-shot pair")
	}
	prefixes := PersonaProjectPrefixes([]string{"/home/u/.persona", "/real/persona"})
	// "/." are two non-alphanumeric characters, so the separator before "persona" is two dashes, exactly as the
	// node's per-character nonAlnum replacement produces.
	if !HasPersonaProjectPrefix("-home-u--persona-", prefixes) {
		t.Fatalf("normalized prefix missing from %v", prefixes)
	}
	if !HasPersonaProjectPrefix("-real-persona-", prefixes) {
		t.Fatalf("resolved prefix missing from %v", prefixes)
	}
	if HasPersonaProjectPrefix("-src-app-", prefixes) {
		t.Fatal("unrelated project must not match persona prefixes")
	}
}

// Settings merge precedence cases: flat set/remove, dotted nested edit preserving siblings, the non-object guard and
// the JSON-null-parent replacement.
func TestRunflowEditSettingJSONTable(t *testing.T) {
	edit := func(t *testing.T, b string, key string, value any) map[string]json.RawMessage {
		t.Helper()
		out, err := EditSettingJSON("/cfg/settings.json", []byte(b), key, value)
		if err != nil {
			t.Fatalf("EditSettingJSON: %v", err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(out, &raw); err != nil {
			t.Fatalf("output is not JSON: %v\n%s", err, out)
		}
		return raw
	}

	t.Run("flat set and remove", func(t *testing.T) {
		raw := edit(t, `{"language":"中文"}`, "awaySummaryEnabled", false)
		if string(raw["awaySummaryEnabled"]) != "false" || string(raw["language"]) != `"中文"` {
			t.Fatalf("set failed: %v", raw)
		}
		raw = edit(t, `{"awaySummaryEnabled":false,"language":"中文"}`, "language", nil)
		if _, ok := raw["language"]; ok {
			t.Fatal("nil must remove the key")
		}
		raw = edit(t, `{"language":"中文"}`, "language", "")
		if _, ok := raw["language"]; ok {
			t.Fatal("empty string must remove the key")
		}
	})

	t.Run("dotted leaf preserves siblings", func(t *testing.T) {
		raw := edit(t, `{"permissions":{"allow":["Bash(ls)"]}}`, "permissions.defaultMode", "auto")
		var perms map[string]any
		_ = json.Unmarshal(raw["permissions"], &perms)
		if perms["defaultMode"] != "auto" || len(perms["allow"].([]any)) != 1 {
			t.Fatalf("nested set lost siblings: %v", perms)
		}
		raw = edit(t, `{"permissions":{"allow":["Bash(ls)"],"defaultMode":"auto"}}`, "permissions.defaultMode", nil)
		perms = map[string]any{} // fresh map: Unmarshal merges into a reused map and would keep the old key
		_ = json.Unmarshal(raw["permissions"], &perms)
		if _, ok := perms["defaultMode"]; ok {
			t.Fatal("dotted leaf must be deleted")
		}
		if len(perms["allow"].([]any)) != 1 {
			t.Fatalf("sibling allow lost: %v", perms)
		}
	})

	t.Run("non object parent rejected and names path", func(t *testing.T) {
		_, err := EditSettingJSON("/cfg/settings.json", []byte(`{"permissions":"odd"}`), "permissions.defaultMode", "plan")
		if err == nil || !strings.Contains(err.Error(), "/cfg/settings.json: permissions is not an object") {
			t.Fatalf("err=%v, want path/object error", err)
		}
	})

	t.Run("invalid json wraps path", func(t *testing.T) {
		_, err := EditSettingJSON("/cfg/settings.json", []byte(`{not json`), "language", "en")
		if err == nil || !strings.Contains(err.Error(), "/cfg/settings.json is not valid JSON") {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("null parent is replaced", func(t *testing.T) {
		raw := edit(t, `{"permissions":null}`, "permissions.defaultMode", "plan")
		var perms map[string]any
		if err := json.Unmarshal(raw["permissions"], &perms); err != nil || perms["defaultMode"] != "plan" {
			t.Fatalf("null parent not replaced: %s", raw["permissions"])
		}
	})

	t.Run("empty file creates object", func(t *testing.T) {
		raw := edit(t, ``, "language", "中文")
		if string(raw["language"]) != `"中文"` {
			t.Fatalf("empty input: %v", raw)
		}
	})
}

func TestRunflowValidateSettingValueTable(t *testing.T) {
	catalog := SettingsCatalog()
	byKey := map[string]SettingSpec{}
	for _, s := range catalog {
		byKey[s.Key()] = s
	}
	if err := ValidateSettingValue("awaySummaryEnabled", "bool", nil, true); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSettingValue("awaySummaryEnabled", "bool", nil, "true"); err == nil {
		t.Fatal("string accepted for bool")
	}
	if err := ValidateSettingValue("effortLevel", "enum", byKey["effortLevel"].Options(), "xhigh"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSettingValue("effortLevel", "enum", byKey["effortLevel"].Options(), "max"); err == nil {
		t.Fatal("max must be rejected by settings enum")
	}
	if err := ValidateSettingValue("language", "string", nil, "中文"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSettingValue("language", "string", nil, 7); err == nil {
		t.Fatal("number accepted for string")
	}
	if err := ValidateSettingValue("anything", "bool", nil, nil); err != nil {
		t.Fatalf("nil removal must validate: %v", err)
	}
}

// Rapid invariant: for any generated flat key/value edit over a settings document with an unrelated sibling, the
// sibling survives and the target key matches the requested set/remove semantics.
func TestRapidRunflowFlatMergeInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		key := rapid.SampledFrom([]string{"awaySummaryEnabled", "alwaysThinkingEnabled", "language", "autoUpdatesChannel"}).Draw(t, "key")
		remove := rapid.Bool().Draw(t, "remove")
		var value any
		if !remove {
			value = rapid.SampledFrom([]any{true, false, "low", "stable", "中文"}).Draw(t, "value")
		}
		doc := `{"hooks":{"Stop":[]},"language":"keep"}`
		out, err := EditSettingJSON("/p/settings.json", []byte(doc), key, value)
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(out, &raw); err != nil {
			t.Fatal(err)
		}
		if _, ok := raw["hooks"]; !ok {
			t.Fatal("unrelated hooks key lost")
		}
		if remove || value == "" {
			if _, ok := raw[key]; ok {
				t.Fatalf("key %s should be removed for value %v", key, value)
			}
			return
		}
		var got any
		if err := json.Unmarshal(raw[key], &got); err != nil {
			t.Fatal(err)
		}
		if !jsonEqual(got, value) {
			t.Fatalf("key %s: got %v, want %v", key, got, value)
		}
	})
}

// Rapid invariant: KeySourceName never returns a value longer than the bound or one that matches the credential shape.
func TestRapidRunflowKeySourceInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.StringMatching(`[A-Za-z0-9_/ .-]{0,60}`).Draw(t, "source")
		got := KeySourceName(s)
		if len(got) > 40 {
			t.Fatalf("source %q too long: %q", s, got)
		}
		if got != "" && tokenLike.MatchString(got) {
			t.Fatalf("returned credential-like source %q from %q", got, s)
		}
	})
}

func jsonEqual(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}
