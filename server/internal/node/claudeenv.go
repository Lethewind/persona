package node

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
)

// paneEnvOfPID reads the engine pane variables from a process environment (per platform claudeenv_*.go); nil where
// unreadable, and then every cli claude counts as outside. Cached per pid and start; the list rebuilds every second.
var paneEnvOfPID func(pid int) map[string]string = cachedPaneEnv

var paneEnvCache = struct {
	sync.Mutex
	m map[int]paneEnvEntry
}{m: map[int]paneEnvEntry{}}

type paneEnvEntry struct {
	start string // procStartMark when read ("" where the system does not tell)
	env   map[string]string
	at    time.Time
}

// paneEnvKeep bounds reuse where no start time distinguishes a reused pid (macOS, Windows).
const paneEnvKeep = 30 * time.Second

func cachedPaneEnv(pid int) map[string]string {
	start := procStartMark(pid)
	paneEnvCache.Lock()
	e, ok := paneEnvCache.m[pid]
	paneEnvCache.Unlock()
	if ok && e.start == start && (start != "" || time.Since(e.at) < paneEnvKeep) {
		return e.env
	}
	env := readPaneEnv(pid)
	paneEnvCache.Lock()
	if len(paneEnvCache.m) > 512 {
		paneEnvCache.m = map[int]paneEnvEntry{}
	}
	paneEnvCache.m[pid] = paneEnvEntry{start: start, env: env, at: time.Now()}
	paneEnvCache.Unlock()
	return env
}

const agyConversationEnv = "ANTIGRAVITY_CONVERSATION_ID"

var personaSessionEnvNames = claude.PersonaSessionEnvNames()

// runtimeEnvSessionID prefers the canonical PERSONA_SESSION_ID over its compatibility alias.
var runtimeEnvSessionID = func(env map[string]string) string { return claude.RuntimeEnvSessionID(env, personaSessionEnvNames) }

// observedClaudeEnvKeys is the allowed-key set the pane scan extracts; the table is built in the sink.
var observedClaudeEnvKeys = claude.ObservedClaudeEnvKeys(paneEnvKeys, personaSessionEnvNames)

// agentEnvMarkers is the ordered marker table the introduction detector walks; the comparison core is in the sink.
var agentEnvMarkers = claude.DefaultAgentEnvMarkers

var agentIntroducedByEnv = func(env map[string]string, agent, ownID string) bool {
	return claude.AgentIntroducedByEnv(env, agent, ownID, agentEnvMarkers)
}

// pickedEnv scans NUL- or whitespace-separated NAME=VALUE listings in one zero-regex pass.
var pickedEnv = func(listing string) map[string]string { return claude.PickedEnv(listing, observedClaudeEnvKeys) }

var attachImages = claude.AttachImages
