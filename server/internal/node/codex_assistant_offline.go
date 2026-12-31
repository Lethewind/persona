package node

import (
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

const codexAssistantRetry = 5 * time.Second

func (n *Node) resolvedCodexAssistantDir(id, storedCwd string, pass *codexRound) string {
	if storedCwd != "" {
		if n.ownedCodexAssistantDir(storedCwd, n.assistantManagerID.Load(), pass.rolloutFacts().files()) != "" {
			return storedCwd
		}
		return ""
	}
	if n.state == nil || n.codices == nil || !validID(id) || n.sessionListingPending.Load() {
		return ""
	}
	current, ok := n.state.Get(id)
	if !ok || !current.CanRestoreCodexAssistant() {
		return ""
	}
	if current.Cwd() != "" {
		return n.resolvedCodexAssistantDir(id, current.Cwd(), pass)
	}
	manager := n.assistantManagerID.Load()
	if manager != nil && *manager == "" || manager == nil && n.sessionScope == nil {
		return ""
	}
	source, _ := n.codexSource(id)
	registry := n.codices
	registry.mu.Lock()
	miss, cached := registry.assistantMisses.Get(id)
	registry.mu.Unlock()
	if cached && miss.Source() == codexhome.NewAssistantSource(source.home, source.thread, source.path) && miss.Manager() == manager && time.Now().Before(miss.Until()) {
		return ""
	}

	rollout := n.offlineCodexAssistantSource(id, source, pass.rolloutFacts())
	cwd := n.verifiedCodexAssistantDir(id, rollout, manager, pass)
	if cwd == "" {
		if !pass.rolloutFacts().homeUnavailable(rollout.home) && (rollout.home != "" || pass == nil || len(pass.rollouts.unavailableHomes) == 0) {
			registry.mu.Lock()
			registry.assistantMisses.Put(id, codexhome.NewAssistantMiss(codexhome.NewAssistantSource(source.home, source.thread, source.path), manager, time.Now().Add(codexAssistantRetry)))
			registry.mu.Unlock()
		}
		return ""
	}
	if source.home == "" && n.registerCanonicalCodex(rollout.home, rollout.thread, rollout.path) != id {
		return ""
	}
	return n.state.ReuseCodexDirectory(id, cwd, current.CreationID(), current.Incarnation(), current.TodoCreationID(), manager, n.assistantManagerID.Load)
}

func (n *Node) assistantDirScope() codexhome.AssistantDirScope {
	if n.sessionScope != nil {
		return codexhome.NewAssistantDirScope(n.home, n.dir, n.sessionScope.dir, true)
	}
	return codexhome.NewAssistantDirScope(n.home, n.dir, "", false)
}

func assistantDirResolver(pass *listFS) func(string) string {
	return func(p string) string { return nodeassistant.ScopePathIn(p, pass.evalSymlinks) }
}

func (n *Node) checkAssistantDir(cwd string, manager *string) error {
	return codexhome.CheckAssistantDir(cwd, manager, n.assistantDirScope(), assistantDirResolver(nil))
}

func (n *Node) checkLiveAssistantDir(ref nodeassistant.Ref) error {
	idn, ok := n.Assistants().Read(ref)
	if !ok || !idn.Alive {
		return nil
	}
	manager := n.assistantManagerID.Load()
	if manager != nil && *manager == "" {
		return codexhome.ErrAssistantDirectoryUnverified
	}
	if codexhome.IsCodexAssistantAgent(idn.Agent) || manager != nil && identity.IsAssistantDir(idn.Cwd) {
		return n.checkAssistantDir(idn.Cwd, manager)
	}
	return nil
}

func (n *Node) codexAssistantResumeDir(id string, st record.View) (string, error) {
	cwd := st.Cwd()
	if cwd == "" {
		cwd = n.resolvedCodexAssistantDir(id, st.Cwd(), nil)
	}
	return cwd, n.checkAssistantDir(cwd, n.assistantManagerID.Load())
}

func (n *Node) offlineCodexAssistantSource(id string, src codexSource, pass *rolloutRound) codexSource {
	if src.home != "" {
		src.path = rolloutPathIn(src.home, src.thread, pass)
		return src
	}
	if !strings.HasPrefix(id, "c0de-") {
		src.home = n.legacyCodexHome()
		src.thread = id
		src.path = rolloutPathIn(src.home, id, pass)
		return src
	}
	if path := n.oldCodexTranscriptIn(id, pass); path != "" {
		for _, home := range n.codexInventory().Homes {
			if codexhome.AssistantRolloutIn(home, path) {
				meta, _ := metaOfIn(home, path, pass)
				return codexSource{home: home, thread: meta.threadID, path: path}
			}
		}
	}
	return src
}

func (n *Node) codexAssistantResumeSource(id string, pass *rolloutRound) (codexSource, bool) {
	if n.codices == nil || !validID(id) || n.codexBlocked(id) {
		return codexSource{}, false
	}
	src, known := n.codexSource(id)
	if known {
		if path, err := resolveCodexRolloutPath(src.path, pass.files()); err == nil {
			src.path = path
		} else {
			src.path = rolloutPathIn(src.home, src.thread, pass)
		}
	} else {
		src = n.offlineCodexAssistantSource(id, src, pass)
	}
	if src.home == "" || !rolloutUUID(src.thread) || !n.codices.matchesSourceID(id, src) ||
		!codexhome.AssistantRolloutIn(src.home, src.path) || !n.scopedTranscript(src.path) {
		return codexSource{}, false
	}
	if info, err := pass.files().stat(src.path); err != nil || !info.Mode().IsRegular() ||
		rolloutThreadIDIn(src.home, src.path, pass) != src.thread {
		return codexSource{}, false
	}
	if n.registerCanonicalCodex(src.home, src.thread, src.path) != id {
		return codexSource{}, false
	}
	return src, true
}

func (n *Node) verifiedCodexAssistantDir(id string, src codexSource, manager *string, pass *codexRound) string {
	if src.path == "" || !n.codices.matchesSourceID(id, src) || n.codexBlocked(id) ||
		filepath.Base(filepath.Dir(src.path)) == "archived_sessions" ||
		!sessionScopeWithin(filepath.Join(src.home, "sessions"), src.path) || !n.scopedTranscript(src.path) {
		return ""
	}
	if info, err := pass.rolloutFacts().files().stat(src.path); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	meta, ok := readRolloutMeta(src.path)
	if !ok || !meta.valid || meta.threadID != src.thread || meta.sub {
		return ""
	}
	// Backfilling a stored directory uses the current link target.
	cwd := n.ownedCodexAssistantDir(meta.cwd, manager, nil)
	if cwd == "" {
		return ""
	}
	origin := codexdesktop.ReadOriginNow(src.path)
	if origin.Originator() != codexAssistantClient || origin.CLI() || origin.Source() == "cli" || origin.Source() == "tui" ||
		origin.Exec() || origin.Guardian() || origin.Sub() || origin.AgentCreated() || desktopOriginThread(origin, src, pass) {
		return ""
	}
	if n.codexAssistantOwnedElsewhere(id, src) {
		return ""
	}
	return cwd
}

func (n *Node) ownedCodexAssistantDir(cwd string, manager *string, pass *listFS) string {
	return codexhome.OwnedAssistantDir(cwd, manager, n.assistantDirScope(), assistantDirResolver(pass))
}

func (n *Node) codexAssistantOwnedElsewhere(id string, src codexSource) bool {
	n.mu.Lock()
	_, agent := n.panes.View().AgentOK(id)
	proc := n.processes.Has(id)
	cachedPath := n.localTranscripts.Paths().Path(id)
	n.mu.Unlock()
	if agent || proc || n.paneOf(id) != "" || n.externalStarts.has(id) ||
		isClaudeTranscript(cachedPath, id) || n.isRoundFork(id) {
		return true
	}
	if _, _, known := n.runtimes.belongs(id); known || n.runtimes.codexThreads()[src.thread].session != "" {
		return true
	}
	n.codices.mu.Lock()
	held := n.codices.liveRollouts[id] != ""
	n.codices.mu.Unlock()
	if _, _, err := n.codexSourceOwner(src); held || !errors.Is(err, errCodexNoOwner) {
		return true
	}
	return n.codexWriterLockHeldIn(src, nil) || n.codexHeldNow(src.path) || len(n.globProjects("*", id+".jsonl")) > 0
}
