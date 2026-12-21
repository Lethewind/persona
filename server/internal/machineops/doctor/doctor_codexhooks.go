package doctor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/i18n"
)

// codexHooksCheckName is the stable check name for Codex async observation hooks.
const codexHooksCheckName = "codex-hooks"

// CodexHooksCheckName is the exported check name for root wiring.
const CodexHooksCheckName = codexHooksCheckName

// codexHooksFileIssues validates one discovered Codex home's hooks.json against the events Persona installs.
// installed is set when a Persona hook is present, even if the file also has problems.
func codexHooksFileIssues(home string, lang i18n.Lang, installed *bool) []string {
	path := filepath.Join(home, "hooks.json")
	issue := func(key string) []string {
		return []string{i18n.T(lang, key, i18n.Args{"path": path})}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return issue("node-doctor.codex_hooks_missing")
	}
	var file struct {
		Hooks map[string][]struct {
			Matcher string
			Hooks   []json.RawMessage
		}
	}
	if json.Unmarshal(body, &file) != nil || file.Hooks == nil {
		return issue("node-doctor.codex_hooks_invalid")
	}
	seen := map[string]bool{}
	var issues []string
	for event, groups := range file.Hooks {
		for _, group := range groups {
			for _, raw := range group.Hooks {
				if !codexhooks.IsPersonaHook(raw) {
					continue
				}
				*installed = true
				var hook struct {
					Type    string
					Async   bool
					Timeout int
				}
				_ = json.Unmarshal(raw, &hook)
				if !slices.Contains(codexhooks.Events[:], event) || !hook.Async || hook.Type != "command" || hook.Timeout <= 0 || hook.Timeout > 5 ||
					(event == codexhooks.EventPreTool || event == codexhooks.EventPostTool) && group.Matcher != codexhooks.EventQuestion {
					issues = append(issues, issue("node-doctor.codex_hooks_unsafe")...)
				} else {
					seen[event] = true
				}
			}
		}
	}
	if len(seen) != len(codexhooks.Events) {
		issues = append(issues, issue("node-doctor.codex_hooks_missing")...)
	}
	return issues
}
