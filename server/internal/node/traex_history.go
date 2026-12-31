package node

import (
	"cmp"
	"context"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"os"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/traex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// traexAgent is the canonical closed-set TRAE family id carried on the node's
// string-typed agent fields. It stays as a thin alias so read-only history and
// pane identification keep naming the family after the in-tree launch path moved
// to the external runtime driver.
const traexAgent = string(proto.DriverFamilyTraex)

// TRAE CLI 0.215 stores new conversations in state_<n>.sqlite and thread_history_<n>.sqlite, without a rollout.
// Reuse the paginated Codex reader: both CLIs store the same ThreadItems. Writer locks still identify the exact
// process and conversation. Subagent histories never become independent terminal conversations.
func (n *Node) traexThreads() map[string]appdb.Thread {
	return traexThreadsForHome(n.traexHome())
}

// traexThreadsForHome is codexPaginatedThreads, indirected so tests can count TRAE snapshot rebuilds.
var traexThreadsForHome = codexPaginatedThreads

// traexThreadIn is n.traexThread with the home's paginated snapshot memoized once per list pass (listRound): many
// rows asking for a TRAE id then take one snapshot instead of re-acquiring its lock and map each time. A nil pass
// resolves the snapshot directly, exactly as n.traexThread does.
func (n *Node) traexThreadIn(id string, pass *rolloutRound) (appdb.Thread, bool) {
	t, ok := pass.paginatedThreadOf(codexSource{home: n.traexHome(), thread: id})
	if !ok {
		return appdb.Thread{}, false
	}
	t.IncludeRunning, t.RebuildOnChange = true, true
	return t, traex.Conversation(traex.Thread{ID: t.ID, Source: t.Source})
}

func (n *Node) traexThread(id string) (appdb.Thread, bool) {
	t, ok := n.traexThreads()[id]
	t.IncludeRunning, t.RebuildOnChange = true, true
	return t, ok && traex.Conversation(traex.Thread{ID: t.ID, Source: t.Source})
}

// traexRefreshHistory updates the projected transcript for a live or recently stopped paginated TRAE
// conversation so final reply text and completion timestamps stay attached without projecting cold history.
func (n *Node) traexRefreshHistory(id string) {
	if !validID(id) || n.codexAppHistoryDir() == "" {
		return
	}
	codexPaginatedThreadsFresh(n.traexHome())
	_ = n.refreshCodexAppHistory(id)
}

func (n *Node) traexSessionsIn(seen map[string]bool, pass *listRound) []proto.Session {
	var out []proto.Session
	for id, t := range n.traexThreads() {
		if seen[id] || !traex.Conversation(traex.Thread{ID: t.ID, Source: t.Source}) {
			continue
		}
		s := traex.OfflineSession(id, t.Title, t.Cwd, t.Model, t.Effort, codexdaemon.RouteTerminal, t.Updated())
		if p := n.traexPathIn(id, pass.rolloutFacts()); p != "" {
			if st, err := pass.files().stat(p); err == nil {
				m := n.meta(p, st)
				s.LastText, s.Rev = snippet(m.lastText), st.Size()
				s.UpdatedAt = traex.LatestActivity(s.UpdatedAt, m.activity)
				m.turnErr.set(&s)
			}
		}
		n.decorateIn(&s, pass)
		out = append(out, s)
	}
	// The final list's stable time sort must not inherit random map order for ties.
	traex.SortSessionsByID(out)
	return out
}

// traexHistory lists every TRAE CLI conversation thread updated in the window, whatever its age or count: the
// uncapped sessions.history counterpart of traexSessionsIn (the live list reads the paginated state-DB snapshot). The
// paginated thread read has no age or row limit; the history scan additionally asks for archived threads so archived
// TRAE conversations stay reachable. A database read that fails (no sqlite CLI, older schema) falls back to the
// cached unarchived snapshot the live list uses.
func (n *Node) traexHistory(q historywire.Query, ownedOnly bool) []sessionhistory.Item[historywire.Row] {
	home := n.traexHome()
	threads := n.traexHistoryThreads(home)
	archived := n.traexArchivedSet(home)
	keep := n.listPolicy.KeepSnapshot()
	var out []sessionhistory.Item[historywire.Row]
	for id, t := range threads {
		if !traex.Conversation(traex.Thread{ID: t.ID, Source: t.Source}) {
			continue // subagent histories never become independent terminal conversations
		}
		updated := t.Updated()
		var lastText string
		var rev int64
		if p := n.traexPath(id); p != "" {
			if st, err := os.Stat(p); err == nil {
				m := n.meta(p, st)
				lastText = snippet(m.lastText)
				rev = st.Size()
				updated = traex.LatestActivity(updated, m.activity)
			}
		}
		if updated.IsZero() || !q.In(updated) {
			continue
		}
		if ownedOnly && !n.state.OwnsLaunch(id) {
			continue
		}
		if !n.sessionScopeAllows(t.Cwd) || n.restBlocked(id, t.Cwd, keep) {
			continue
		}
		s := traex.HistorySession(id, t.Title, t.Cwd, t.Model, t.Effort, codexdaemon.RouteTerminal, updated, rev, lastText, archived[id])
		n.decorateIn(&s, nil)
		var r historywire.Row
		r.Session = s
		r.Source = historySourceTraex
		r.ActiveAt = updated
		out = append(out, n.historyItem(r))
	}
	return sessionhistory.Sorted(out)
}

// traexHistoryThreads returns the paginated TRAE threads including archived ones for the history scan.
func (n *Node) traexHistoryThreads(home string) map[string]appdb.Thread {
	if db := codexAppDBPath(home); db != "" {
		if rows, err := readCodexThreads(context.Background(), db, "history_mode = 'paginated'"); err == nil {
			for id, row := range rows {
				row.Paginated = true
				rows[id] = row
			}
			return rows
		}
	}
	return n.traexThreads()
}

// traexArchivedSet reports the archived thread ids in the TRAE state database; nil when the database cannot be read.
func (n *Node) traexArchivedSet(home string) map[string]bool {
	db := codexAppDBPath(home)
	if db == "" {
		return nil
	}
	return readCodexArchivedIDs(context.Background(), db)
}

// traexCLI is TRAE CLI: Codex's screen and files under a home of its own, with no app-server.
type traexCLI struct{ plainCLI }

func (traexCLI) owner(m paneSend) paneOwner { return traexSend{codexSend{paneSend: m}} }
func (traexCLI) live(r *listedPane) liveRow { return traexPaneRow{r} }
func (traexCLI) resumable() bool            { return true }

// findRollout is TRAE's own rollout path for the session.
func (c traexCLI) findRollout(id string, pass *listRound) string {
	return c.n.traexPathIn(id, pass.rolloutFacts())
}

// endedTraexLocked is the TRAE sessions live at the last list and no more, now that agents are. n.mu is held.
func (n *Node) endedTraexLocked(agents map[string]host.Agent) (ended []string) {
	live := map[string]bool{}
	for id, a := range agents {
		if a.Agent == traexAgent {
			live[id] = true
		}
	}
	for id := range n.traexLive {
		if !live[id] {
			ended = append(ended, id)
		}
	}
	n.traexLive = live
	return ended
}

// traexPaneRow is the row of a live TRAE CLI pane.
type traexPaneRow struct{ *listedPane }

func (r traexPaneRow) identify() bool {
	title := r.n.traexTitle(r.id) // the thread's name; the terminal title adds " | <directory>"
	if r.pane.Kind != host.Botmux {
		r.s.Title, r.s.CodexRoute, r.s.CodexRouteNote = title, codexdaemon.RouteTerminal, "TRAE CLI 没有共享的 app-server"
	} else if title != "" {
		r.s.Title = title
	}
	return true
}

func (r traexPaneRow) settled() {
	if r.s.Status != proto.StatusWorking {
		r.n.traexRefreshHistory(r.id)
	}
}

func (r traexPaneRow) said(m quickMeta) (title, model string) { return "", m.model }

func (r traexPaneRow) modes() {
	t, ok := r.n.traexThread(r.id)
	if !ok {
		return
	}
	s := &r.s
	s.Title, s.Model = cmp.Or(s.Title, t.Title), cmp.Or(s.Model, t.Model)
	// Projected history with no turns yet has a synthetic file mtime; keep the database timestamp.
	synthetic := r.meta.activity.IsZero() && r.path != ""
	if updated := t.Updated(); !updated.IsZero() && (synthetic || s.UpdatedAt.IsZero() || updated.After(s.UpdatedAt)) {
		s.UpdatedAt = updated
	}
}

func (r traexPaneRow) merge()         {} // its conversation is on disk, read already
func (r traexPaneRow) archived() bool { return cachedCodexArchivedInDB(r.n.traexHome(), r.id) }
