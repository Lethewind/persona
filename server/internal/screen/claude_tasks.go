package screen

import (
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// ClaudeTaskInventory tracks the last emitted background-task key. A refresh
// request (initialize) resets the sent flag so the next screen read emits the
// current inventory even when it is unchanged, an explicit empty list included.
type ClaudeTaskInventory struct {
	key  string
	sent bool
}

// Reset arms the next Update to emit again.
func (i *ClaudeTaskInventory) Reset() { i.sent = false }

// Update returns the current tasks when the snapshot must be emitted (first
// read, after Reset, or when the key changed); otherwise it returns nil, false.
func (i *ClaudeTaskInventory) Update(plain string) ([]string, bool) {
	tasks := ClaudeBackgroundTasks(plain)
	key := strings.Join(tasks, "\x00")
	if i.sent && key == i.key {
		return nil, false
	}
	i.key, i.sent = key, true
	return tasks, true
}

// Claude Code's interactive TUI lists background shells/monitors on its mode line
// ("⏵⏵ bypass permissions on · 1 shell") and names the running rows above it
// ("◐ Bash: sleep 40"). The conversation above the current prompt can repeat a
// historical or current count, so counting stops at the last prompt line.

var claudeTasksRe = lazyre.New(`·\s+(\d+)\s+(?:shells?|monitors?|background tasks?|local agents?|background agents?|teammates?)\b`)

var claudePromptRe = lazyre.New(`(?m)^[ \t]*❯(?:[ \t].*)?$`)

var claudeTaskRowRe = lazyre.New(`(?m)^\s*[◐◓◑◒]\s+(.+?)\s*$`)

// claudeEffortRowRe matches Claude Code's effort status indicator ("◐ medium · /effort")
// and model-picker effort row ("◐ Medium effort (default) ←/→ to adjust") that share
// the circle glyph with background-task rows.
var claudeEffortRowRe = lazyre.New(`(?i)^(?:[^:\n]*·\s+/effort|/effort|[^:\n]*\beffort\b.*←/→\s+to\s+adjust)$`)

// ClaudeSpinnerRunning reports a spinner line Claude shows while a turn runs
// ("· Zesting…", "✻ Zesting… (3s · ↓ 120 tokens)"), not the finished line
// ("✻ Brewed for 4s · done 2:14 AM").
var ClaudeSpinnerRunning = lazyre.New(`(?m)^\s*[·✢✳✶✻✽*]\s+\S[^\n]*…`)

// maxClaudeBackgroundTasks bounds the task list returned by ClaudeBackgroundTasks so
// large or overflowing numbers in captured terminal text cannot panic or exhaust memory.
const maxClaudeBackgroundTasks = 64

// ClaudeBackgroundTasks reads the running background work off a plain screen,
// empty when the screen shows no mode line.
func ClaudeBackgroundTasks(plain string) []string {
	footer := plain
	if prompts := claudePromptRe.FindAllStringIndex(plain, -1); len(prompts) > 0 {
		// The conversation above the prompt can repeat a current or historical task count.
		footer = plain[prompts[len(prompts)-1][1]:]
	}
	count := 0
	for _, m := range claudeTasksRe.FindAllStringSubmatch(footer, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			if strings.TrimLeft(m[1], "0") != "" {
				count = maxClaudeBackgroundTasks
				break
			}
			continue
		}
		if n <= 0 {
			continue
		}
		if n >= maxClaudeBackgroundTasks-count {
			count = maxClaudeBackgroundTasks
			break
		}
		count += n
	}
	if count == 0 {
		return []string{}
	}
	matches := claudeTaskRowRe.FindAllStringSubmatch(plain, -1)
	rows := make([]string, 0, len(matches))
	for _, m := range matches {
		if claudeEffortRowRe.MatchString(m[1]) {
			continue
		}
		rows = append(rows, m[1])
	}
	if len(rows) > count {
		rows = rows[len(rows)-count:]
	}
	tasks := make([]string, 0, count)
	for i := range count {
		desc := "background task"
		if i < len(rows) {
			desc = rows[i]
		}
		tasks = append(tasks, desc)
	}
	return tasks
}

// ClaudeHasRunningTask reports whether the mode line below the last prompt names a
// non-zero background count. A count repeated in the conversation above the prompt
// does not count.
func ClaudeHasRunningTask(plain string) bool {
	footer := plain
	if prompts := claudePromptRe.FindAllStringIndex(plain, -1); len(prompts) > 0 {
		footer = plain[prompts[len(prompts)-1][1]:]
	}
	for _, m := range claudeTasksRe.FindAllStringSubmatch(footer, -1) {
		if strings.TrimLeft(m[1], "0") != "" {
			return true
		}
	}
	return false
}
