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
