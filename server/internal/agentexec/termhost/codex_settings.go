// Codex terminal-route settings confirmation: the bounded rollout scan that
// recognises the thread_settings_applied record Codex writes after a typed
// /model change. Pure file parsing with primitive match fields; the node keeps
// the live wait loop and its test seams.

package termhost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"

	"github.com/nwverse/persona/server/internal/transcript"
)

// CodexSettingsMost is how much of the rollout written after the typing is read
// for the change's record.
const CodexSettingsMost = 8 << 20

// CodexSettingsRecorded reports whether the rollout at path has, past offset
// from, Codex's record of the requested settings (empty fields are ignored):
// the thread_settings_applied it writes as soon as it applies a /model, and
// again when a turn starts.
func CodexSettingsRecorded(path string, from int64, model, effort, tier string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return false
	}
	sc := bufio.NewScanner(io.LimitReader(f, CodexSettingsMost))
	sc.Buffer(make([]byte, 64<<10), 8<<20) // the line carries the thread's instructions
	for sc.Scan() {
		if !bytes.Contains(sc.Bytes(), []byte(`"thread_settings_applied"`)) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type     string                          `json:"type"`
				Settings *transcript.CodexThreadSettings `json:"thread_settings"`
			} `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.Type != "event_msg" || l.Payload.Type != "thread_settings_applied" || l.Payload.Settings == nil {
			continue
		}
		s := l.Payload.Settings
		if (model == "" || s.Model == model) &&
			(effort == "" || s.ReasoningEffort != nil && *s.ReasoningEffort == effort) &&
			(tier == "" || transcript.CodexServiceTier(s.ServiceTier) == tier) {
			return true
		}
	}
	return false
}
