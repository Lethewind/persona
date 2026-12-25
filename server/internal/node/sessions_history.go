package node

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historyread"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Sessions active in a time window, archived, finished and offline ones too (sessions.history; docs/protocol/protocol.md
// "Session history"). The live list keeps only the recent: Claude transcripts of the last 7 days (the 80 newest),
// Codex rollouts of the last 14, and what each runtime chooses to push (the SDK's rt.recent: 7 days, 80). An
// extension reading the user's past sessions sees nothing older that way, so this lists by the window instead: the
// node reads its own Claude Code and Codex records with no age or count limit, and asks every runtime that declares
// caps.history. History rows are only read: they never enter the live list.

// runtimeHistoryTimeout bounds one runtime's answer to one sessions.history page.
const runtimeHistoryTimeout = 30 * time.Second

// The node names its built-in sources. The hub relays these strings unchanged;
// the canonical constants live with the history rules in sessionexec.
const (
	historySourceTraex  = sessionexec.HistorySourceTraex
	historySourceOmp    = sessionexec.HistorySourceOmp
	historySourceCursor = sessionexec.HistorySourceCursor
)

// historyParams is the node-facing alias of the core request record.
type historyParams = sessionexec.HistoryParams

func init() { nodeRPC("sessions.history", (*Node).sessionsHistory) } // sessions active in a time window, inactive ones too

// sessionsHistory answers sessions.history: one page of every source's sessions in the window (or of the one source
// asked), merged newest first, and how each source answered.
func (n *Node) sessionsHistory(ctx context.Context, raw json.RawMessage) (historywire.Answer, error) {
	p, err := sessionexec.ParseHistoryParams(raw)
	if err != nil {
		return historywire.Answer{}, err
	}
	q, err := historywire.Parse(p.Since, p.Until, p.Cursor, p.Limit, time.Now())
	if err != nil {
		return historywire.Answer{}, err
	}
	if !sessionexec.ValidHistorySource(p.Source) {
		return historywire.Answer{}, sessionexec.UnknownHistorySourceError(p.Source)
	}
	after := historyread.CursorKey(q)
	wants := func(source string) bool { return p.Source == "" || p.Source == source }
	// Warm startup can serve History before this connection's full node.configure reaches the node.
	if n.sessionListingPending.Load() && n.sessionConfigReady != nil {
		select {
		case <-n.sessionConfigReady:
		case <-ctx.Done():
			return historywire.Answer{}, ctx.Err()
		}
	}
	ownedOnly := n.personaStartedSessionsOnly.Load()
	// History is one-shot, unlike the live list which publishes again when the launch state arrives. Wait for the
	// initial copy even without the Persona-only filter: the rows assembled below restore their origin from it.
	if err := n.state.loaded(ctx); err != nil {
		return historywire.Answer{}, err
	}
	linkedCursor := n.cursorPanes.LinkedIDs()
	exclude := func(s *proto.Session) bool {
		return linkedCursor[s.SessionID] || (ownedOnly && !n.startedByPersona(s)) || n.listBlocked(s.SessionID, s.Cwd)
	}
	if p.Assistant {
		return n.assistantSessionsHistory(ctx, q, after, ownedOnly, exclude), nil
	}
	var sources []historywire.SourceState
	var parts []sessionhistory.Part[historywire.Row]
	local := func(source string, items []sessionhistory.Item[historywire.Row]) {
		parts = append(parts, sessionhistory.After(items, after))
		sources = append(sources, historywire.SourceState{Source: source, Honored: true, Complete: true})
	}
	if wants(historywire.SourceClaude) {
		local(historywire.SourceClaude, n.claudeHistory(q, ownedOnly))
	}
	if wants(historywire.SourceCodex) {
		local(historywire.SourceCodex, n.codexHistory(q, ownedOnly))
	}
	if wants(historywire.SourceRuntime) && n.runtimes != nil {
		asked := slices.DeleteFunc(n.runtimes.ready(), func(h *runtimeConn) bool { return p.Runtime != "" && p.Runtime != h.id() })
		read, states := n.runtimesHistory(ctx, asked, q, exclude, nil)
		parts, sources = append(parts, read...), append(sources, states...)
	}
	// The connected omp extension runs as an omp-<pid> runtime and already serves its full catalog through
	// listHistory; the built-in omp disk scan covers stopped sessions with no extension connection. Dedup by id so
	// the same file is not listed twice when both sources answer.
	runtimeHistoryIDs := map[string]bool{}
	for _, part := range parts {
		for _, it := range part.Items {
			if it.V.Source == historywire.SourceRuntime {
				runtimeHistoryIDs[it.V.Session.SessionID] = true
			}
		}
	}
	if wants(historySourceTraex) {
		local(historySourceTraex, n.traexHistory(q, ownedOnly))
	}
	if wants(historySourceOmp) {
		local(historySourceOmp, n.ompHistory(q, ownedOnly, runtimeHistoryIDs))
	}
	if wants(historySourceCursor) && n.cursor.on.Load() {
		local(historySourceCursor, n.cursorHistory(q, ownedOnly, runtimeHistoryIDs))
	}
	ans := historyread.Answer(parts, sources, q.Limit)
	return sessionexec.FinalizeHistoryAnswer(ans), nil
}

// historyItem is the shared assembly point for the node's own history rows. It restores launch provenance before the
// row enters a page, so ended and archived sessions use the live Persona-only filter's ownership decision instead
// of defaulting to false.
func (n *Node) historyItem(r historywire.Row) sessionhistory.Item[historywire.Row] {
	n.restoreHistoryOrigin(&r.Session)
	return sessionhistory.NewItem(sessionhistory.NewKey(r.At().UnixMilli(), r.NodeKey()), r)
}

// restoreHistoryOrigin applies the live Persona-only filter's launch-origin decision without recomputing a history
// row's ordering key. Normalizing a runtime row can fill UpdatedAt with the current time, which must not move a row
// that only had started_at out of its requested window.
func (n *Node) restoreHistoryOrigin(s *proto.Session) {
	s.StartedByPersona = n.startedByPersona(s)
}

// runtimesHistory asks the runtimes for the page side by side, so it waits for the slowest and not for their sum.
func (n *Node) runtimesHistory(ctx context.Context, asked []*runtimeConn, q historywire.Query, exclude, keep func(*proto.Session) bool) ([]sessionhistory.Part[historywire.Row], []historywire.SourceState) {
	return historyread.SideBySide(asked, func(h *runtimeConn) (sessionhistory.Part[historywire.Row], historywire.SourceState) {
		return n.runtimeHistory(ctx, h, q, exclude, keep)
	})
}

// runtimeHistory asks one runtime for the page: not at all when it does not declare caps.history. A session the live
// list would exclude is dropped before paging, so a page stays full. keep, when non-nil, further filters the
// normalized rows (the assistant history window keeps only assistant conversations); the raw row's assistant mark
// is restored before keep runs.
func (n *Node) runtimeHistory(ctx context.Context, h *runtimeConn, q historywire.Query, exclude func(*proto.Session) bool, keep func(*proto.Session) bool) (sessionhistory.Part[historywire.Row], historywire.SourceState) {
	h.mu.Lock()
	id, supported := h.hello.Runtime, h.hello.Caps.History
	h.mu.Unlock()
	var empty sessionhistory.Part[historywire.Row]
	state := historywire.SourceState{Source: historywire.SourceRuntime, Runtime: id}
	if !supported {
		state.Reason = historywire.ReasonUnsupported
		return empty, state
	}
	fetch := func(ctx context.Context, sub historywire.Query, cursor string) (historyread.Page[historywire.Row], error) {
		cctx, cancel := context.WithTimeout(ctx, runtimeHistoryTimeout)
		defer cancel()
		var res struct {
			Rows       []json.RawMessage `json:"rows"`
			NextCursor string            `json:"next_cursor"`
			Complete   bool              `json:"complete"`
		}
		if err := h.peer.Call(cctx, "sessions.history", sub.Params(cursor), &res); err != nil {
			return historyread.Page[historywire.Row]{}, err
		}
		page := historyread.NewPage[historywire.Row](res.NextCursor, res.Complete)
		// Keyed by the runtime's own ids and times, before normalizing: its order goes by them. A deleted session is
		// in no history; a row that does not read is dropped, as a list drops it.
		rows := map[string]historywire.Row{}
		var sessions []proto.Session
		for _, raw := range res.Rows {
			r, deleted, err := historywire.RuntimeRow(raw)
			if err != nil || deleted || r.Session.SessionID == "" {
				continue
			}
			r.Session.PaneID = "" // a pane is the live list's (runtimes_events.go), never a past session's
			r.Source, r.Runtime = historywire.SourceRuntime, id
			if _, dup := rows[r.Session.SessionID]; dup {
				continue
			}
			rows[r.Session.SessionID] = r
			sessions = append(sessions, r.Session)
		}
		// This snapshot can predate the live list, so only its own text belongs in the page.
		preview := func(_ string, text string) string { return transcript.WithoutBotmuxSentinel(text) }
		for _, s := range n.normalizeRuntimeRowsWithForkDenied(h, sessions, preview, nil) {
			r := rows[s.SessionID]
			key := sessionhistory.NewKey(r.At().UnixMilli(), r.NodeKey())
			page.Reach(key) // even a filtered row advances the page
			if exclude(&s) {
				continue
			}
			s.Archived = r.Session.Archived
			if keep != nil {
				s.Assistant = r.Session.Assistant
				if !keep(&s) {
					continue
				}
			}
			r.Session = s
			n.restoreHistoryOrigin(&r.Session)
			page.Add(key, r)
		}
		return page, nil
	}
	part, complete, err := historyread.Collect(ctx, fetch, q)
	if err != nil {
		state.Reason = historywire.ReasonFailed
		return empty, state
	}
	state.Honored, state.Complete = true, complete
	return part, state
}

// claudeHistory lists the Claude Code transcripts updated in the window, whatever their age, with the live list's
// filters on whose they are (scope, blocked directories, other platforms' and programs' runs, probes that never said
// anything). The assistant's conversations are not Agents' sessions: left out.
func (n *Node) claudeHistory(q historywire.Query, ownedOnly bool) []sessionhistory.Item[historywire.Row] {
	type cand struct {
		path string
		st   os.FileInfo
	}
	n.mu.Lock()
	forked := maps.Clone(n.forked)
	n.mu.Unlock()
	own := n.ownPersonaOf()
	persona := n.personaProjectDirs()
	unlisted := n.runtimes.unlistedTranscripts()
	newest := map[string]cand{} // an older copy in another config directory is the same session
	for _, p := range n.globProjects("*", "*.jsonl") {
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if !validID(id) {
			continue
		}
		if ownedOnly && !n.state.ownsLaunch(id) {
			continue
		}
		st, err := os.Stat(p)
		if err != nil || st.ModTime().UnixMilli() < q.Since.UnixMilli() || (st.Size() < 2048 && !forked[id] && !ownedOnly) {
			continue // a record last written before the window was not used in it
		}
		// The assistant's conversations are not Agents' work, this node's nor another Persona's on the computer (#22961).
		if base := filepath.Base(filepath.Dir(p)); own.assistantProject(base) || assistantShapedProject(base) {
			continue
		}
		if !forked[id] && (n.agentFiltered("claude", p) || !unlisted[id] && n.oneShotRun(id, filepath.Base(filepath.Dir(p)), p, st, persona)) {
			continue
		}
		if c, ok := newest[id]; ok && !st.ModTime().After(c.st.ModTime()) {
			continue
		}
		newest[id] = cand{p, st}
	}
	keep := n.keptSessions()
	var out []sessionhistory.Item[historywire.Row]
	for id, c := range newest {
		m := n.metaQuick(c.path, c.st)
		updated := lastUsed(m, c.st)
		if !q.In(updated) || isLauncherCheckRun(c.path, m) {
			continue
		}
		if !n.sessionScopeAllows(m.cwd) || n.restBlocked(id, m.cwd, keep) {
			continue
		}
		if m.lastText == "" && m.lastTextAt.IsZero() && m.title == "" && !forked[id] && c.st.Size() <= quickTail {
			continue
		}
		s := proto.Session{
			SessionID: id, Title: m.title, Cwd: m.cwd, Status: proto.StatusOffline, Model: m.model,
			Agent: "claude", AgentSurface: m.surface,
			LastText: snippet(m.lastText), UpdatedAt: updated, Rev: c.st.Size(),
			Capabilities: &proto.SessionCapabilities{Read: true},
		}
		untitled(&s, m)
		out = append(out, n.historyItem(historywire.Row{Session: s, Source: historywire.SourceClaude, ActiveAt: updated}))
	}
	return sessionhistory.Sorted(out)
}

// codexHistory lists the Codex rollouts (every configured home, archived ones too) updated in the window, whatever
// their age: the conversations only, not their subagents' threads or programs' one-shot runs (codex exec), with the
// live list's filters on whose they are. The assistant's conversations are left out.
func (n *Node) codexHistory(q historywire.Query, ownedOnly bool) []sessionhistory.Item[historywire.Row] {
	if n.codices == nil {
		return nil
	}
	type cand struct {
		home, path, thread string
		st                 os.FileInfo
		archived           bool
	}
	newest := map[string]cand{}
	deadline := time.Now().Add(n.codexHomeListBudget())
	for _, home := range n.codexInventory().Homes {
		if !n.codexHomeReadable(home, deadline) {
			continue
		}
		live, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*.jsonl"))
		archived, _ := filepath.Glob(filepath.Join(home, "archived_sessions", "rollout-*.jsonl"))
		for i, p := range append(live, archived...) {
			thread := rolloutID(p)
			if thread == "" {
				continue
			}
			st, err := os.Stat(p)
			if err != nil || st.ModTime().UnixMilli() < q.Since.UnixMilli() {
				continue
			}
			if meta := metaOf(home, p); meta.sub || identity.IsAssistantDir(meta.cwd) || readCodexOrigin(p).exec {
				continue
			}
			id := n.codexPublicID(home, thread)
			if ownedOnly && !n.state.ownsLaunch(id) {
				continue
			}
			if c, ok := newest[id]; ok && !st.ModTime().After(c.st.ModTime()) {
				continue
			}
			newest[id] = cand{home, p, thread, st, i >= len(live)}
		}
	}
	keep := n.keptSessions()
	var out []sessionhistory.Item[historywire.Row]
	for id, c := range newest {
		if n.isAssistantSession(id) || n.agentFiltered("codex", c.path) && !keep[id] || n.codexBlocked(id) {
			continue
		}
		m := n.metaQuick(c.path, c.st)
		updated := lastUsed(m, c.st)
		if !q.In(updated) || !n.sessionScopeAllows(m.cwd) || n.restBlocked(id, m.cwd, keep) {
			continue
		}
		s := proto.Session{
			SessionID: id, Agent: "codex", SourceKind: "codex_history", SourceThreadID: c.thread, Status: proto.StatusOffline,
			Cwd: m.cwd, Model: m.model, LastText: snippet(m.lastText), UpdatedAt: updated, Rev: c.st.Size(),
			AgentSurface: m.surface, Title: threadTitle(c.home, c.thread), AgentName: filepath.Base(c.home),
			Archived: c.archived, Capabilities: &proto.SessionCapabilities{Read: true},
		}
		if m.surface == transcript.SurfaceT3Code {
			s.AgentName = "T3 Code"
		}
		untitled(&s, m)
		out = append(out, n.historyItem(historywire.Row{Session: s, Source: historywire.SourceCodex, ActiveAt: updated}))
	}
	return sessionhistory.Sorted(out)
}
