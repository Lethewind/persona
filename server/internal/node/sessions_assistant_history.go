package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historyread"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// assistantRuntimesTimeout bounds what the runtimes together add to one assistant page. It ends before the caller that
// waits least (20 s, durablehistory's quietScanTimeout): a stuck runtime costs its own rows, not the whole page.
const assistantRuntimesTimeout = 12 * time.Second

// assistantSessionsHistory answers sessions.history with assistant:true: the Persona assistant conversations
// behind the assistant.conversations history window. The default sessions.history
// lists coding-Agent sessions and deliberately leaves assistant conversations out (claudeHistory skips the
// assistant projects, codexHistory skips assistant routes); this window lists them across every source with no
// 7-day / 100-row live bound:
//
//   - Claude Code transcripts in this node's own assistant/health project directories (full disk scan);
//   - Codex assistant rollouts resolved from the node's session state, including files moved to
//     archived_sessions (the live at-rest scan hard-skips those, sessions_offline.go);
//   - the assistant-classified rows of every connected runtime that declares caps.history (agy,
//     antigravity-desktop, dsh-files and later runtimes), with no runtime whitelist.
//
// The answer uses the same window/merge/cursor machinery as the Agent history; the manager merges it with the
// decorated live inventory and applies the extension's visibility rules. after is the caller's cursor key.
func (n *Node) assistantSessionsHistory(ctx context.Context, q historywire.Query, after *sessionhistory.Key, ownedOnly bool, exclude func(*proto.Session) bool) historywire.Answer {
	claudeItems, claudeState := n.claudeAssistantHistory(q, ownedOnly)
	codexItems, codexState := n.codexAssistantHistory(q, ownedOnly)
	parts := []sessionhistory.Part[historywire.Row]{sessionhistory.After(claudeItems, after), sessionhistory.After(codexItems, after)}
	sources := []historywire.SourceState{claudeState, codexState}

	if n.runtimes != nil {
		ctx, cancel := context.WithTimeout(ctx, assistantRuntimesTimeout)
		defer cancel()
		read, states := n.runtimesHistory(ctx, n.runtimes.ready(), q, exclude, n.assistantHistoryRuntimeKeep)
		parts, sources = append(parts, read...), append(sources, states...)
	}
	ans := historyread.Answer(parts, sources, q.Limit)
	return sessionexec.FinalizeAssistantHistoryAnswer(ans)
}

// assistantHistoryRuntimeKeep classifies a normalized runtime history row as an assistant conversation.
func (n *Node) assistantHistoryRuntimeKeep(s *proto.Session) bool {
	return sessionexec.AssistantHistoryRuntimeKeep(s, n.runtimeAssistant)
}

// claudeAssistantHistory lists every Claude Code transcript in this node's own assistant/health project
// directories updated in the window, whatever its age or count. The filters mirror scanOffline's assistants
// category and claudeHistory's scope/ownership checks.
func (n *Node) claudeAssistantHistory(q historywire.Query, ownedOnly bool) ([]sessionhistory.Item[historywire.Row], historywire.SourceState) {
	state := historywire.SourceState{Source: historywire.SourceClaude, Honored: true, Complete: true}
	own := n.lazyOwnPersona()
	keep := n.listPolicy.KeepSnapshot()
	type cand struct {
		path, base string
		st         os.FileInfo
	}
	newest := map[string]cand{} // an older copy in another config directory is the same session
	for _, p := range n.globProjects("*", "*.jsonl") {
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if !validID(id) {
			continue
		}
		base := filepath.Base(filepath.Dir(p))
		if !own().assistantProject(base) {
			continue // another Persona manager's assistant project on this computer (#22961)
		}
		st, err := os.Stat(p)
		if err != nil || (!q.Since.IsZero() && st.ModTime().Before(q.Since.Truncate(time.Millisecond))) {
			continue
		}
		if ownedOnly && !n.state.OwnsLaunch(id) {
			continue
		}
		if c, ok := newest[id]; ok && !st.ModTime().After(c.st.ModTime()) {
			continue
		}
		newest[id] = cand{path: p, base: base, st: st}
	}
	var out []sessionhistory.Item[historywire.Row]
	for id, c := range newest {
		m := n.metaQuick(c.path, c.st)
		updated := lastUsed(m, c.st)
		if !q.In(updated) {
			continue
		}
		cwd := n.assistantHome(id, m.cwd)
		if !identity.IsAssistantDir(cwd) && !identity.InSpace(cwd) {
			if dir := n.assistantDirOfProject(c.base); dir != "" {
				cwd = dir
			} else {
				cwd = identity.AssistantDir(n.home)
			}
		}
		if !n.sessionScopeAllows(cwd) || n.restBlocked(id, cwd, keep) || n.foreignAssistantRow(id, "", cwd, own) {
			continue
		}
		s := proto.Session{
			SessionID: id, Title: m.title, Cwd: cwd, Status: proto.StatusOffline, Model: m.model,
			Agent: "claude", AgentSurface: m.surface, LastText: snippet(m.lastText), UpdatedAt: updated,
			Rev: c.st.Size(), Assistant: true, Capabilities: &proto.SessionCapabilities{Read: true},
		}
		untitled(&s, m)
		out = append(out, n.historyItem(historywire.Row{Session: s, Source: historywire.SourceClaude, ActiveAt: updated}))
	}
	return sessionhistory.Sorted(out), state
}

// codexAssistantHistory lists the Codex assistant conversations resolved from the node's session state and
// updated in the window, including rollouts the Codex app moved to archived_sessions (marked Archived). It is the
// uncapped, windowed counterpart of codexAssistantsAtRestIn, which keeps only the last offlineWindow and
// maxAssistantOffline quiet rows and hard-skips archived paths.
func (n *Node) codexAssistantHistory(q historywire.Query, ownedOnly bool) ([]sessionhistory.Item[historywire.Row], historywire.SourceState) {
	state := historywire.SourceState{Source: historywire.SourceCodex, Honored: true, Complete: true}
	if n.state == nil || n.codices == nil {
		return nil, state
	}
	cwds := n.state.CodexAssistantCwds()
	keep := n.listPolicy.KeepSnapshot()
	pass := newListRound()
	var out []sessionhistory.Item[historywire.Row]
	for id, storedCwd := range cwds {
		cwd := n.resolvedCodexAssistantDir(id, storedCwd, pass.codexFacts())
		if cwd == "" {
			continue
		}
		src, ok := n.codexAssistantResumeSource(id, pass.rolloutFacts())
		if !ok || src.path == "" {
			continue
		}
		path := src.path // the resolved rollout, which may live under archived_sessions
		st, err := pass.files().stat(path)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		archived := filepath.Base(filepath.Dir(path)) == "archived_sessions"
		if !q.Since.IsZero() && st.ModTime().Before(q.Since.Truncate(time.Millisecond)) {
			continue
		}
		m := n.metaQuick(path, st)
		updated := lastUsed(m, st)
		if !q.In(updated) {
			continue
		}
		if ownedOnly && !n.state.OwnsLaunch(id) {
			continue
		}
		if n.codexBlocked(id) || !n.sessionScopeAllows(cwd) || n.restBlocked(id, cwd, keep) {
			continue
		}
		s := proto.Session{
			SessionID: id, Title: threadTitle(src.home, src.thread), Cwd: cwd, Status: proto.StatusOffline,
			Model: m.model, LastText: snippet(m.lastText), UpdatedAt: updated, Rev: st.Size(),
			AgentName: filepath.Base(src.home), Archived: archived, Assistant: true,
			Capabilities: &proto.SessionCapabilities{Read: true},
		}
		untitled(&s, m)
		out = append(out, n.historyItem(historywire.Row{Session: s, Source: historywire.SourceCodex, ActiveAt: updated}))
	}
	return sessionhistory.Sorted(out), state
}
