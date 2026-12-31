package node

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/resident/update"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// errHostGone: the host a refresh asked is no longer the one registered for its kind (a module switch took it out, or
// put a fresh one in, #20028); its answer is dropped, so a removed host's agents and layout do not come back.
var errHostGone = errors.New("the host left the registry during the refresh")

// hostCurrent reports whether h is still the host registered for its kind. A node without a registry (tests building
// a bare Node) has nothing to compare and takes h as current. A removal that follows advances the engine generation
// (detachHostViews): the pane book then refuses the answer, or drops it again if it was written first.
func (n *Node) hostCurrent(h host.Host) bool {
	return n.hosts == nil || host.SameHost(n.hosts.Get(h.Kind()), h)
}

// errNoHost: the node has no terminal host to look at.
var errNoHost = errors.New("no terminal host")

// refreshHosts takes one snapshot of every host, or of only the hosts given: agents plus the space / slot names shown
// as space / slot. The hosts are asked concurrently, each bounded by its own client's timeouts, so a slow host never
// holds up the other host of a combined engine. It fails only when no host answered; a host that did not answer keeps
// the agents it gave last. A host that is not running (host.ErrNotRunning: herdr-core without its socket) answered.
// It has no agents, except a claude pane a live process still names (drivenAgentsWhileDown): the socket can vanish
// while that process and its terminal keep running, and clearing the row made a send resume the session.
func (n *Node) refreshHosts(ctx context.Context, only ...host.Host) error {
	return n.refreshHostInventoryWithFailures(ctx, false, nil, nil, only...)
}

// refreshHostsWithFailures refreshes only (or every host when empty) and reports which host kinds failed to answer.
// host.ErrNotRunning counts as an answer (not a failure).
func (n *Node) refreshHostsWithFailures(ctx context.Context, only ...host.Host) (map[string]bool, error) {
	failed := map[string]bool{}
	err := n.refreshHostInventoryWithFailures(ctx, false, failed, nil, only...)
	return failed, err
}

// refreshHostInventory retains the display's tolerant refresh by default. An
// update evidence producer must request every host and reject cached fallbacks.
func (n *Node) refreshHostInventory(ctx context.Context, strict bool, only ...host.Host) error {
	return n.refreshHostInventoryWithFailures(ctx, strict, nil, nil, only...)
}

// drivenAgentsWhileDown is the previous claude rows of kind to keep when that host answers that it is not
// running, while a live claude's environment still names the pane. The process is the proof the pane is still
// one Persona drives; a host that is simply not running, with no such process, has no agents. The rows keep the
// status the host last reported (a dialog's blocked), so a socket blip does not drop the session off the list.
func (n *Node) drivenAgentsWhileDown(kind string) []host.Agent {
	if paneEnvOfPID == nil || kind == "" {
		return nil
	}
	prev := slices.Collect(n.panes.View().HostAgentsOf(kind))
	if len(prev) == 0 {
		return nil
	}
	named := map[string]bool{}
	for _, c := range n.liveClaudes() {
		if c.Kind == "bg" || c.Spare || c.pid <= 0 {
			continue
		}
		for _, ref := range n.enginePaneRefs(paneEnvOfPID(c.pid)) {
			if host.ParsePane(ref).Kind == kind {
				named[ref] = true
			}
		}
	}
	if len(named) == 0 {
		return nil
	}
	kept := make([]host.Agent, 0, len(prev))
	for _, a := range prev {
		if a.Agent == "claude" && named[a.PaneID] {
			kept = append(kept, a)
		}
	}
	return kept
}

func (n *Node) refreshHostInventoryWithFailures(ctx context.Context, strict bool, failed map[string]bool, proof *func() bool, only ...host.Host) error {
	return n.panes.RefreshGate().RunRefresh(ctx, strict, proof != nil, func() error {
		return n.refreshHostInventoryOnce(ctx, strict, failed, proof, only...)
	})
}

func (n *Node) refreshHostInventoryOnce(ctx context.Context, strict bool, failed map[string]bool, proof *func() bool, only ...host.Host) error {
	if n.sessionScope != nil {
		if strict {
			return errors.New("scoped node cannot attest complete host inventory")
		}
		return nil
	}
	all := n.hosts.All()
	if len(all) == 0 {
		return errNoHost
	}
	targets := only
	if len(targets) == 0 {
		targets = all
	} else if strict && !n.hosts.SameHostSet(targets) {
		return panes.ErrHostSetChanged
	}
	kinds := make([]string, len(targets))
	for i, h := range targets {
		kinds[i] = h.Kind()
	}
	epoch, seqs := n.panes.BeginRefresh(kinds...) // fence against engine switch and older snapshots (#2133)
	type outcome struct {
		host   host.Host
		kind   string
		seq    uint64
		agents []host.Agent
		agyRaw map[string]string
		full   bool
		err    error
		absent bool // the idle check found that no server of it runs (update.NoServer)
	}
	outs := make([]outcome, len(targets))
	var wg sync.WaitGroup
	for i, h := range targets {
		wg.Add(1)
		go func(i int, h host.Host, seq uint64) {
			defer wg.Done()
			o := &outs[i]
			o.host, o.kind, o.seq = h, h.Kind(), seq
			o.agents, o.agyRaw, o.full, o.err = n.lookAtSnapshotWithRaw(ctx, h, epoch, seq, strict, "")
			o.absent = proof != nil && update.NoServer(ctx, h, o.err)
		}(i, h, seqs[i])
	}
	wg.Wait()
	keptDown := map[string][]host.Agent{}
	if !strict {
		for _, o := range outs {
			if errors.Is(o.err, host.ErrNotRunning) {
				if kept := n.drivenAgentsWhileDown(o.kind); len(kept) > 0 {
					keptDown[o.kind] = kept
				}
			}
		}
	}
	if strict {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, o := range outs {
			if err := update.StrictAnswer(o.kind, o.agents, o.full, o.err, proof != nil); err != nil && !o.absent {
				return err
			}
		}
	}
	v := n.panes.View()
	if strict {
		if err := panes.CheckStrictInventory(v, epoch, n.hosts.SameHostSet(targets), n.hosts.SameInventory(targets, seqs, v.SnapSeq)); err != nil {
			return err
		}
	} else if v.Epoch() != epoch {
		return panes.ErrEngineChanged
	}
	var answers []panes.HostAnswer
	answered, snapped, firstErr := false, false, error(nil)
	heard := map[string]bool{}
	for _, o := range outs {
		if errors.Is(o.err, errHostGone) || !n.hostCurrent(o.host) {
			if strict {
				return panes.ErrHostSetChanged
			}
			continue // the host left the registry meanwhile: its answer is not written back (#20028)
		}
		if o.absent {
			answered = true
			continue // the check only looks: the rows, and what they say of a session cut off, stay as they are
		}
		if o.err != nil && errors.Is(o.err, host.ErrNotRunning) {
			o.err, o.agents = nil, keptDown[o.kind]
		}
		if o.err != nil {
			if firstErr == nil {
				firstErr = o.err
			}
			if failed != nil {
				failed[o.kind] = true
			}
			continue
		}
		answered, snapped = true, snapped || o.full
		heard[o.kind] = true
		answers = append(answers, panes.NewHostAnswer(o.kind, o.seq, o.agents, panebind.PaneRows(o.agents), o.agyRaw))
	}
	if !answered {
		return firstErr
	}
	// Merge even when superseded so callers see newer snapshots (#17826).
	gen, union, err := n.panes.AcceptAnswers(epoch, answers, strict)
	if errors.Is(err, panes.ErrSuperseded) {
		return panes.ErrInventorySuperseded
	} else if err != nil {
		return err
	}
	committed, epochChanged := n.setAgentsAtGen(union, epoch, gen, heard)
	if epochChanged {
		return panes.ErrEngineChanged
	}
	if !committed {
		if strict {
			return panes.ErrMergeSuperseded
		}
		return nil
	}
	if proof != nil {
		*proof = func() bool {
			v := n.panes.View()
			return v.Epoch() == epoch && v.MergeGen() == gen && v.CommittedGen() == gen && n.hosts.SameInventory(targets, seqs, v.SnapSeq)
		}
	}
	n.backfillResume(union)
	if snapped {
		n.panesChanged()
	}
	return nil
}

type paneStrictSnapshotter interface {
	SnapshotForPaneStrict(context.Context, string) (*host.Layout, error)
}

type allStrictSnapshotter interface {
	SnapshotStrictAll(context.Context) (*host.Layout, error)
}

// refreshHostForPaneStrict refreshes host h with a guaranteed fresh (non-cached) snapshot for the server or
// named session owning paneID, refusing partial/list fallbacks and cached lastLayout fallbacks.
func (n *Node) refreshHostForPaneStrict(ctx context.Context, h host.Host, paneID string) error {
	if n.sessionScope != nil {
		return errors.New("scoped node cannot verify live host state")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	epoch, seqs := n.panes.BeginRefresh(h.Kind())
	agents, agyRaw, full, err := n.lookAtSnapshotWithRaw(ctx, h, epoch, seqs[0], true, paneID)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err != nil {
		if !errors.Is(err, host.ErrNotRunning) {
			return fmt.Errorf("incomplete host inventory %s: %w", h.Kind(), err)
		}
		agents, agyRaw, full, err = nil, nil, true, nil
	}
	if !full {
		return fmt.Errorf("incomplete host inventory %s: full snapshot unavailable", h.Kind())
	}
	if n.panes.View().Epoch() != epoch {
		return panes.ErrEngineChanged
	}
	if !n.hostCurrent(h) {
		return errHostGone
	}
	// A newer snapshot of this host already kept stays (#2133); the merge below still runs, so the caller reads
	// agents at least as new as this snapshot (refreshHostInventoryWithFailures, #17826).
	gen, union, err := n.panes.AcceptAnswers(epoch, []panes.HostAnswer{panes.NewHostAnswer(h.Kind(), seqs[0], agents, panebind.PaneRows(agents), agyRaw)}, false)
	if err != nil {
		return err
	}
	committed, epochChanged := n.setAgentsAtGen(union, epoch, gen, map[string]bool{h.Kind(): true})
	if epochChanged {
		return panes.ErrEngineChanged
	}
	if !committed {
		return nil
	}
	n.backfillResume(union)
	n.panesChanged()
	return nil
}

// lookAtSnapshotWithRaw is one host's agents: from a snapshot (full), which also gives the space / slot names; a host
// that cannot snapshot (older herdr without `api snapshot`) gives its agent list instead.
func (n *Node) lookAtSnapshotWithRaw(ctx context.Context, h host.Host, epoch, seq uint64, strict bool, targetPane string) (agents []host.Agent, agyRaw map[string]string, full bool, err error) {
	var (
		snap *host.Layout
		serr error
	)
	if strict {
		if targetPane != "" {
			if ps, ok := h.(paneStrictSnapshotter); ok {
				snap, serr = ps.SnapshotForPaneStrict(ctx, targetPane)
			} else {
				snap, serr = h.Snapshot(ctx)
			}
		} else if as, ok := h.(allStrictSnapshotter); ok {
			snap, serr = as.SnapshotStrictAll(ctx)
		} else {
			snap, serr = h.Snapshot(ctx)
		}
		if serr != nil {
			return nil, nil, false, serr
		}
	} else {
		snap, serr = h.Snapshot(ctx)
		if serr != nil {
			agents, aerr := h.Agents(ctx)
			if aerr != nil {
				return nil, nil, false, serr
			}
			agyRaw = n.enrichAgyPresence(ctx, h, agents)
			return agents, agyRaw, false, nil
		}
	}
	snapshotPanes := snap.Panes
	failedRestore := func(p host.Agent) bool { return p.RestoreFailed }
	if slices.ContainsFunc(snapshotPanes, failedRestore) {
		snapshotPanes = slices.DeleteFunc(slices.Clone(snapshotPanes), failedRestore)
	}
	spaces := map[string]host.Space{}
	for _, w := range snap.Spaces {
		spaces[w.ID] = w
	}
	slots := map[string]host.Slot{}
	for _, t := range snap.Slots {
		slots[t.ID] = t
	}
	l := panes.NewLayout(spaces, slots, snapshotPanes, snap.PaneIndex, time.Now())
	if n.panes.View().Epoch() != epoch {
		return nil, nil, false, panes.ErrEngineChanged
	}
	if !n.hostCurrent(h) {
		return nil, nil, false, errHostGone
	}
	if err := n.panes.AcceptLayout(epoch, h.Kind(), seq, l); err != nil {
		return nil, nil, false, err
	}
	// Panes running an agent the host does not detect (a compatible CLI) become agents of our own.
	agents = append(snap.Agents, n.traexSnapshotAgents(ctx, snapshotPanes, snap.Agents)...)
	agyRaw = n.enrichAgyPresence(ctx, h, agents)
	// Retain active Claude agents when Herdr temporarily drops agent detection during tool or subshell execution (#1641).
	return append(agents, n.claudeGraceAgents(snapshotPanes, agents)...), agyRaw, true, nil
}

// claudeGraceAgents recovers live Claude agents whose terminal panes are still open in snap.Panes
// but were temporarily omitted from snap.Agents because the host's foreground process detection
// flapped to a child tool process or subshell (#1641).
func (n *Node) claudeGraceAgents(panes, agents []host.Agent) []host.Agent {
	if len(panes) == 0 {
		return nil
	}
	hasAgent := make(map[string]bool, len(agents))
	claimedSessions := make(map[string]bool, len(agents))
	for _, a := range agents {
		if a.PaneID != "" {
			hasAgent[a.PaneID] = true
		}
		if id := a.SessionID(); id != "" {
			claimedSessions[id] = true
		}
	}

	panesByID := make(map[string]host.Agent, len(panes))
	for _, p := range panes {
		if p.PaneID != "" {
			panesByID[p.PaneID] = p
		}
	}

	claudes := n.liveClaudes()
	liveSessions := make(map[string]bool, len(claudes))
	for _, c := range claudes {
		if c.SessionID != "" && c.Kind != "bg" {
			liveSessions[c.SessionID] = true
		}
	}
	if len(liveSessions) == 0 {
		return nil
	}

	var out []host.Agent
	for id, prev := range n.panes.View().Agents() {
		if prev.Agent != "claude" || prev.PaneID == "" {
			continue
		}
		if hasAgent[prev.PaneID] || claimedSessions[id] {
			continue
		}
		if !liveSessions[id] {
			continue
		}
		p, ok := panesByID[prev.PaneID]
		if !ok {
			continue
		}
		retained := prev
		retained.WorkspaceID = p.WorkspaceID
		retained.TabID = p.TabID
		if p.Cwd != "" {
			retained.Cwd = p.Cwd
		}
		if p.Title != "" {
			retained.Title = p.Title
			retained.RawTitle = p.RawTitle
		}
		if p.Tokens != nil {
			retained.Tokens = p.Tokens
		}
		if retained.AgentSession == nil {
			retained.AgentSession = &host.AgentSession{Kind: "id", Value: id}
		}
		if retained.AgentStatus == "" {
			retained.AgentStatus = proto.StatusWorking
		}
		out = append(out, retained)
		hasAgent[prev.PaneID] = true
		claimedSessions[id] = true
	}
	return out
}

// placeIn fills the space / slot fields of a live session; its space role is the home space's as panes.list marks it
// (panes_home.go), so clients never match a label.
func (n *Node) placeIn(s *proto.Session, a host.Agent) {
	kind := n.hosts.Ref(a.PaneID).Kind
	h := n.hosts.Get(kind)
	l, _ := n.panes.View().LayoutOf(kind)
	w, wok := l.Space(a.WorkspaceID)
	home := wok && homeSpaceCandidate(h, w) && homeSpaceIn(h, l) == w.ID
	t, tok := l.Slot(a.TabID)
	pi, piok := l.PaneIndex(a.PaneID)
	s.SpaceKind, s.SpaceID, s.SlotID = kind, a.WorkspaceID, a.TabID
	s.SpaceRole = proto.SessionSpaceOrdinary
	if wok {
		s.SpaceName, s.SpaceIndex, s.ParentSpaceID = w.Label, int32(w.Number), w.ParentID
	}
	if home {
		s.SpaceRole = proto.SessionSpaceHome
	}
	if tok {
		s.SlotName, s.SlotIndex = t.Label, int32(t.Number)
	}
	s.PaneIndex = nil
	if piok {
		s.PaneIndex = &pi
	}
	if a.Tokens != nil && a.Tokens["persona_from"] != "" {
		s.SpawnFrom = a.Tokens["persona_from"]
		if s.SpawnFrom != "" {
			s.SetAgentIntroduced(true)
		}
	}
}

// unplaced: a claude in a terminal (not a background session, not parked) runs a session no pane is named after.
func unplaced(procs []claudeProc, agents []host.Agent) bool {
	named := map[string]bool{}
	for _, a := range agents {
		if id := a.SessionID(); id != "" {
			named[id] = true
		}
	}
	for _, c := range procs {
		if c.Kind == "interactive" && c.ParkedJobID == "" && validID(c.SessionID) && !named[c.SessionID] {
			return true
		}
	}
	return false
}

// setAgents maps live claude agents to session ids: the host's own report when it knows (herdr's claude integration),
// else what our hooks told us about the pane, else the newest transcript in the agent's project directory.
func (n *Node) setAgents(agents []host.Agent) {
	n.setAgentsAt(agents, n.panes.View().Epoch(), nil)
}

// setAgentsAt is setAgents for a refresh of engine epoch: false (nothing set) when the engine changed since. heard is
// the hosts that answered the refresh (nil: every host): only their panes' processes are asked for. The merge covers
// every host's agents, and asking all of them tied each host's refresh to the others' I/O (#5816): Orca's poll every
// second asked herdr, and herdr's refresh ran Orca's process scan (three ps runs, about 0.2 s on a Mac). A pane of
// another host keeps the pid its own refresh found (sessionFromKnownProcess), and is looked at again only by that
// host's refresh. Ownership's rule 1 still asks every candidate's host (resolve).
func (n *Node) setAgentsAt(agents []host.Agent, epoch uint64, heard map[string]bool) bool {
	committed, _ := n.setAgentsAtGen(agents, epoch, 0, heard)
	return committed
}

// setAgentsAtGen is setAgentsAt for merge gen of the hosts' rows (0: none). It sets nothing (committed false) when a newer
// merge was written already, and says when the engine changed since (epochChanged).
func (n *Node) setAgentsAtGen(agents []host.Agent, epoch, gen uint64, heard map[string]bool) (committed, epochChanged bool) {
	m, onList := map[string]host.Agent{}, map[string]bool{}
	var unknown, codex, family, opencode, cursorAgents, botmux []host.Agent
	cursorBound := map[string]string{}
	other := map[string]host.Agent{} // terminal-only agents by their row id (opencode.go)
	contested := contest{}           // sessions live in two hosts at once: an owner is picked below (ownership.go)
	procs := n.liveClaudes()
	liveByPID := make(map[int]claudeProc, len(procs))
	for _, p := range procs {
		if p.pid > 0 && p.SessionID != "" {
			liveByPID[p.pid] = p
		}
	}
	fromProcess := func(pane string) string {
		if heard == nil || heard[host.ParsePane(pane).Kind] {
			return n.sessionFromProcessIn(pane, liveByPID)
		}
		return n.sessionFromKnownProcessIn(pane, liveByPID)
	}
	parked := parkedClaudeSessions(procs)    // claudebg.go
	botmuxThreads := n.botmuxThreads(agents) // hostbotmux_bridge.go
	// What the claude in each pane says it runs, for the panes herdr names a session for: herdr takes the session from
	// a SessionStart hook that reported HERDR_PANE_ID, and a claude elsewhere that inherited the variable (botmux's
	// tmux server, first started in a herdr pane, 2026-11-04) reports into the pane too. The pane's own claude wins.
	// Asked only while a terminal claude runs a session herdr names for no pane (the pane's own one, then): one
	// process lookup per pane, kept a minute.
	own := map[string]string{}
	if unplaced(procs, agents) {
		for _, a := range agents {
			if a.Agent == "claude" && a.SessionID() != "" && a.PaneID != "" {
				if id := fromProcess(a.PaneID); id != "" {
					own[a.PaneID] = id
				}
			}
		}
	}
	n.mu.Lock()
	v := n.panes.View()
	for _, a := range agents {
		if (a.Agent == "codex" || a.Agent == traexAgent) && host.ParsePane(a.PaneID).Kind == host.Botmux || cursor.IsBotmux(a) {
			botmux = append(botmux, a) // after the panes that run their thread themselves
			continue
		}
		if a.Agent == "codex" {
			codex = append(codex, a)
			continue
		}
		if a.Agent == cursorAgent { // its native conversation id (cursor-cli-<uuid>), falling back to cursor-<pane> (cursor_pane.go)
			cursorAgents = append(cursorAgents, a)
			if a.PaneID != "" {
				cursorBound[a.PaneID] = v.Session(a.PaneID)
			}
			continue
		}
		if a.Agent == agyAgent { // a work agent herdr detects (workagent.go): its own row
			if id := otherSession(a); id != "" {
				other[id] = a
			}
			continue
		}
		if light.IsPiFamily(a.Agent) { // its session: herdr's integration, or the extension in it (pi.go, pifamily.go)
			family = append(family, a)
			continue
		}
		if a.Agent == opencodeAgent { // its session: herdr's opencode plugin, or the Persona plugin in the server (opencode.go)
			opencode = append(opencode, a)
			continue
		}
		if a.Agent == traexAgent { // found by its process, which names its session (the compatible CLI integration)
			if id := a.SessionID(); id != "" {
				m[id] = a
			}
			continue
		}
		if a.Agent != "claude" {
			// An agent nothing here reads is still an agent the user runs: listed with its terminal (opencode.go).
			if otherAgent(a) {
				if id := otherSession(a); id != "" {
					other[id] = a
				}
			}
			continue
		}
		if id := a.SessionID(); id != "" {
			if p := own[a.PaneID]; p != "" && p != id {
				id = p // reported by a claude outside the pane (above)
			}
			if j, ok := parked[id]; ok {
				// its claude sent the session to the background: the pane shows Claude's agents view, or the job
				if bg := j.ShownIn(a.Title, validID); bg != "" {
					if !liveTaken(m, bg) {
						m[bg] = a
					}
				} else if !liveTaken(m, id) {
					m[id], onList[id] = claude.OnAgentsList(a), true
				}
				continue
			}
			if liveTaken(m, id) && a.AgentStatus == proto.StatusOffline {
				continue // the same session runs in another host's pane (botmux's parked row, herdr's resume)
			}
			if crossHost(m, id, a) {
				contested.add(id, m[id], a) // live in another host too: its owner is picked below
				continue
			}
			m[id] = a
			continue
		}
		unknown = append(unknown, a)
	}
	n.notePanes(unknown)
	n.mu.Unlock()
	var omps []familyNote
	for _, a := range family {
		id := n.piSession(a)
		if a.Agent == ompAgent && a.PaneID != "" {
			omps = append(omps, familyNote{pane: a.PaneID, session: id}) // the panes that may write a file ompdisk.go lists
		}
		if id == "" {
			id = otherSession(a) // nothing reported its session yet: the pane is the row, terminal only (pi.go)
		}
		if id != "" {
			if _, taken := m[id]; !taken {
				m[id] = a
			}
		}
	}
	n.noteFamilyPanes(omps)
	for _, a := range opencode {
		id := n.opencodeSession(a)
		if id == "" {
			id = otherSession(a) // herdr reported no session id (an older integration): the pane is the row, terminal only
		}
		if id != "" {
			if _, taken := m[id]; !taken {
				m[id] = a
			}
		}
	}
	for _, a := range cursorAgents {
		id := n.cursorPaneSessionID(a, cursorBound[a.PaneID])
		if id == "" || liveTaken(m, id) {
			id = otherSession(a)
		}
		if id != "" {
			if _, taken := m[id]; !taken {
				m[id] = a
			}
		}
	}
	for id, a := range other {
		if _, taken := m[id]; !taken {
			m[id] = a
		}
	}
	for _, a := range unknown {
		// Without herdr's claude integration the pane's claude process says which session it runs. A pane binding
		// (our start, a hook) comes after it: the bindings of sessions Persona started are kept in the hub's
		// database and come back when node restarts, long after another claude took the pane (2026-10-31: after a
		// redeploy two panes showed sessions they had run days earlier). A guess (title, then newest transcript in
		// the directory) is the last resort — six agents in one repo got each other's tab names that way.
		id := fromProcess(a.PaneID)
		if id != "" {
			// The process file is the pane's session. Remember it so the next empty read (a missed scan, a pid of 0,
			// the socket down) does not fall through to a stale hook binding or the newest transcript — often the
			// parent this pane forked from, whose files stay newer. A new file (/resume, a fork) replaces it.
			n.noteProcessSession(a.PaneID, id)
		} else if remembered := n.processSession(a.PaneID); remembered != "" {
			id = remembered
		}
		if j, ok := parked[id]; ok { // the same, as the pane's own claude tells it
			if bg := j.ShownIn(a.Title, validID); bg != "" {
				if !liveTaken(m, bg) {
					m[bg] = a
				}
			} else if !liveTaken(m, id) {
				m[id], onList[id] = claude.OnAgentsList(a), true
			}
			continue
		}
		if id != "" && crossHost(m, id, a) { // its own claude runs a session another host's pane lists
			contested.add(id, m[id], a)
			continue
		}
		if id == "" {
			id = n.panes.View().Session(a.PaneID)
			if isCodexWaitID(id) {
				id = "" // a Codex that waited for its first message ran here (codex_waiting.go); this agent is another
			}
		}
		if id == "" || liveTaken(m, id) {
			if n.freshPane(a.PaneID) {
				continue // its claude has not written sessions/<pid>.json yet; the newest transcript is an older session
			}
			id = n.guessSession(a, m)
		}
		if id != "" {
			m[id] = a
		}
	}
	n.resolve(m, contested) // the owner of every session live in two hosts (ownership.go)
	// Codex panes: the thread named in the title (what the pane shows now: a /resume in Codex changes it), else what
	// herdr's Codex integration or our own start said. An unidentified Codex in a herdr tab has its own waiting row.
	if n.codices != nil {
		n.codices.paneReads.retain(codex)
	}
	paneDeadline := time.Now().Add(n.codexHomeListBudget())
	pidOf := func(a host.Agent) (int, string, time.Time) {
		return codexhome.ResolvePanePID(a, procStartMarkOf, func(pane string) (int, string) {
			if n.codices == nil {
				return 0, ""
			}
			n.codices.mu.Lock()
			defer n.codices.mu.Unlock()
			return n.codices.byPanePID[pane], n.codices.byPanePIDStart[pane]
		})
	}
	baseM := m
	var (
		after            []func()
		releasedBindings [][2]string
		committedView    panes.View
		guessedCodex     map[string]string
		unknownCodex     map[string]string
		outcome          = panes.ScanStale
	)
	for outcome == panes.ScanStale {
		view := n.panes.View()
		n.mu.Lock()
		hookBefore := maps.Clone(n.codexHookPanes)
		n.mu.Unlock()
		paneUpdate, restartedCodex, leftCodex := n.codexPanes.PlanObserve(codex, maps.Collect(view.All()), view.Starting, pidOf, heard, time.Now())
		prevByPane := codexhome.PrevCodexAgentsByPane(view.Agents(), isCodexWaitID)
		curM := maps.Clone(baseM)
		var (
			unnamed, manual []host.Agent
			named           = map[*panes.Wait]codexPaneMatch{}
			codexReleases   [][2]string
			dropManualWaits []*panes.Wait
			restoreWaits    []*panes.Wait
		)
		unknownCodex = nil
		for _, a := range codex {
			w, needRestore := n.codexWaitPlanned(view, a.PaneID)
			bound, reported := view.Session(a.PaneID), a.SessionID()
			replacedID, isRestarted := restartedCodex[a.PaneID]
			isRestarted = isRestarted && !view.Starting(a.PaneID)
			if isRestarted {
				if excludedPublic := firstNonEmpty(prevByPane[a.PaneID], bound, replacedID); excludedPublic != "" && !isCodexWaitID(excludedPublic) {
					restartedCodex[a.PaneID] = excludedPublic
					paneUpdate.SetExcluded(a.PaneID, excludedPublic)
				}
				if w != nil && w.Manual() {
					dropManualWaits = append(dropManualWaits, w)
					w, needRestore, bound = nil, false, ""
				}
				if bound != "" && !isCodexWaitID(bound) {
					codexReleases = append(codexReleases, [2]string{a.PaneID, bound})
					bound = ""
				}
			}
			if w != nil && needRestore {
				restoreWaits = append(restoreWaits, w)
			}
			if w == nil && reported == "" && isCodexWaitID(bound) {
				curM[bound] = a
				continue
			}
			excludedID := n.codexPanes.ExcludedIDFrom(paneUpdate, a.PaneID)
			aForID, reported, ignoreHook := codexhome.IsolateRestartedAgent(a, reported, excludedID, hookBefore[a.PaneID], isRestarted)
			look, ok := n.codexPaneIdentityWith(aForID, bound, w != nil, curM, paneDeadline, ignoreHook)
			if ok && excludedID != "" {
				look.id, look.named, look.titled = codexhome.FilterExcludedIdentity(excludedID, look.id, look.named, look.titled)
			}
			if w != nil {
				if ok {
					named[w] = look
				}
				curM[w.ID()] = a
				continue
			}
			if !ok {
				if preserved := codexhome.PreservedUnknownSession(bound, prevByPane[a.PaneID], isRestarted, isCodexWaitID); preserved != "" {
					if unknownCodex == nil {
						unknownCodex = map[string]string{}
					}
					unknownCodex[a.PaneID] = preserved
				}
				continue
			}
			id := look.id
			if _, taken := curM[id]; id == "" || taken {
				kind := host.ParsePane(a.PaneID).Kind
				if kind == host.Herdr || kind == host.HerdrCore {
					if a.PaneID != "" && reported == "" && bound == "" && a.AgentStatus != proto.StatusOffline {
						manual = append(manual, a)
					}
				} else {
					unnamed = append(unnamed, a)
				}
				continue
			}
			curM[id] = a
		}
		for _, a := range botmux {
			id := botmuxThreads[a.PaneID]
			if id == "" || (a.AgentStatus == proto.StatusOffline && liveTaken(curM, id)) {
				continue
			}
			curM[id] = a
		}
		postByCwd := codexhome.PostStartupCwdCounts(unnamed, view.Starting, func(pane string) time.Time {
			return n.codexPanes.AppearedAtFrom(paneUpdate, pane)
		})
		guessedCodex = nil
		for _, a := range unnamed {
			if view.Starting(a.PaneID) {
				continue
			}
			if !n.codexPanes.AppearedAtFrom(paneUpdate, a.PaneID).IsZero() && postByCwd[firstNonEmpty(a.ForegroundCwd, a.Cwd)] > 1 {
				continue // multiple post-startup candidate panes in one directory: refuse to guess
			}
			if id := n.codexSessionWith(paneUpdate, a, curM); id != "" {
				curM[id] = a
				if guessedCodex == nil {
					guessedCodex = map[string]string{}
				}
				guessedCodex[a.PaneID] = id
			}
		}
		grants := n.sweepingGrants(n.resolveCodexRows(curM))
		releasedBindings = releasedBindings[:0]
		n.mu.Lock()
		plan, moves, then := n.judgeScanWithRestartedLocked(view, epoch, gen, curM, onList, manual, heard, restartedCodex)
		for _, w := range restoreWaits {
			plan = plan.WithRestoreWait(w)
		}
		for _, w := range dropManualWaits {
			plan = plan.WithDropManualWait(w)
		}
		for _, r := range codexReleases {
			plan = plan.WithReleaseIdle(r[0], r[1])
		}
		for pane := range unknownCodex {
			plan = plan.WithPreserveManual(pane)
		}
		for id, prev := range view.Agents() {
			if codexhome.IsCodexAgent(prev.Agent) && prev.PaneID != "" && curM[id].PaneID != prev.PaneID && unknownCodex[prev.PaneID] == "" {
				plan = plan.WithReleaseIdle(prev.PaneID, id)
			}
		}
		plan = plan.WithOnRelease(func(pane, session string) {
			releasedBindings = append(releasedBindings, [2]string{pane, session})
		}).WithOnCommit(func(cv panes.View) {
			committedView = cv
			n.codexPanes.Commit(paneUpdate, guessedCodex, unknownCodex)
		})
		for w, look := range named {
			plan = plan.WithHeard(w, look.named, look.titled)
		}
		if outcome = n.panes.CommitScan(grants, plan); outcome == panes.ScanCommitted {
			codexhome.PruneStaleHooks(n.codexHookPanes, hookBefore, leftCodex, restartedCodex)
			if len(restoreWaits) > 0 {
				n.lookForWaitsLocked()
			}
			after = then
			n.followScanLocked(agents, moves)
		}
		n.mu.Unlock()
	}
	if outcome == panes.ScanCommitted {
		for _, r := range releasedBindings {
			n.state.LeaveSwitchPane(r[1], r[0])
		}
		n.observeCodexExitsWith(committedView, guessedCodex, unknownCodex)
	}
	// Session state moved to a pane's real id is written once mu is released: a write tells the hub (record.Store.Connect).
	for _, do := range after {
		do()
	}
	return outcome == panes.ScanCommitted, outcome == panes.ScanEngineChanged
}

// judgeScanLocked holds what a scan found against v, who runs where: found has a row for each session, onList marks the
// parked ones on Claude's agents list, manual are the Codex of the user's that no session is known for, and heard is as
// setAgentsAt has it. It returns the plan to commit and, for once it is, whose launch records move and what to do
// after n.mu is released.
func (n *Node) judgeScanLocked(v panes.View, epoch, gen uint64, found map[string]host.Agent, onList map[string]bool, manual []host.Agent, heard map[string]bool) (plan panes.ScanPlan, moves []launchMove, after []func()) {
	return n.judgeScanWithRestartedLocked(v, epoch, gen, found, onList, manual, heard, nil)
}

func (n *Node) judgeScanWithRestartedLocked(v panes.View, epoch, gen uint64, found map[string]host.Agent, onList map[string]bool, manual []host.Agent, heard map[string]bool, restartedCodex map[string]string) (plan panes.ScanPlan, moves []launchMove, after []func()) {
	m := maps.Clone(found)
	for id, a := range found {
		if isCodexWaitID(id) && v.Session(a.PaneID) != id {
			// The look for threads won a concurrent refresh. Follow the current binding, including a pane that left.
			delete(m, id)
			_, isRestarted := restartedCodex[a.PaneID]
			if bound := v.Session(a.PaneID); bound != "" && !isRestarted && !isCodexWaitID(bound) && !liveTaken(m, bound) {
				m[bound] = a
			}
		}
	}
	waits := map[string]*panes.Wait{}
	for _, a := range manual {
		if waits[a.PaneID] != nil {
			continue // its host listed the pane twice
		}
		if v.Starting(a.PaneID) || n.state.IsLoading() {
			continue // the app's start, or the manager's stored binding, has the identity for this pane
		}
		_, isRestarted := restartedCodex[a.PaneID]
		if bound := v.Session(a.PaneID); bound != "" && !isRestarted {
			if !liveTaken(m, bound) {
				m[bound] = a // another refresh already created its row or attached its thread
			}
			continue
		}
		// Its own row until its thread is known. Only Persona starts have a recorded launcher.
		w := panes.NewWait(codexWaitID(), a.PaneID, firstNonEmpty(a.ForegroundCwd, a.Cwd), time.Now().UTC(), true, restartedCodex[a.PaneID])
		m[w.ID()] = a
		waits[w.Pane()] = w
		after = append(after, func() { // for a restart, unless its thread was identified or its pane went by now
			n.mu.Lock()
			n.lookForWaitsLocked()
			n.mu.Unlock()
			n.state.RecordManualWait(w, time.Now, n.observePlacement)
		})
	}
	// A pane that now runs another session than it did: rare, and the first thing to look at when a session drops off
	// the live list while its agent runs (#5463: a tmux worker took its manager's pane).
	was := map[string]string{}
	for id, a := range v.Agents() {
		if a.PaneID != "" {
			was[a.PaneID] = id
		}
	}
	for id, a := range m {
		if old := was[a.PaneID]; a.PaneID != "" && old != "" && old != id {
			after = append(after, func() { log.Printf("agents: pane %s runs session %s now, not %s", a.PaneID, id, old) })
		}
	}
	// A pane first listed by its fallback id (omp-w1-p2), then by its session: a client holding the fallback row keeps
	// working (pifamily.go).
	plan = panes.NewScanPlan(v, epoch, gen, m, onList, n.agyScan(v, m, heard))
	for _, w := range waits {
		plan = plan.WithManualWait(w)
	}
	for id, a := range m {
		if a.PaneID == "" {
			continue
		}
		cursorUpgrade, cursorRebind := false, false
		if a.Agent == cursorAgent && !cursor.IsBotmux(a) { // botmux names its own at each look: no binding to keep
			cursorUpgrade, cursorRebind = cursor.ClassifyPaneTransition(was[a.PaneID], v.Session(a.PaneID), id)
		}
		if old := was[a.PaneID]; old != "" && old != id &&
			(!validID(old) && light.IsPiFamily(a.Agent) || cursorUpgrade) {
			plan = plan.WithAlias(old, panes.NewAlias(id, a.PaneID))
			// The pane is the session's now: herdr's restore and a later send find the real id (herdrresume.go stays
			// out of a fallback id it cannot resume).
			prevBound := v.Session(a.PaneID)
			source, sourceExists := n.state.Get(old)
			matchedAtScan := sourceExists && source.Pane() == a.PaneID
			// The placeholder may already have been claimed by the session an earlier committed scan found, whose
			// deferred write has not run yet. A second session on the same pane must not take that start record.
			claimed, claimedByOther := v.Alias(old)
			plan = plan.WithRelabel(a.PaneID, id)
			// A manual Cursor pane has no start record: only the pane binding is kept, so a node restart restores
			// cursor-cli-<uuid> without marking the session as StartedByPersona. A start record that is not id's to take
			// still leaves id the pane, and the session bound there before without it.
			after = append(after, func() {
				if (!claimedByOther || claimed == id) &&
					n.state.TransferPaneStart(id, a.PaneID, old, matchedAtScan, time.Now, n.observePlacement, prevBound) {
					return
				}
				if _, started := n.state.Get(old); started || cursorUpgrade {
					n.state.RecordPaneMove(id, a.PaneID, time.Now, n.observePlacement, prevBound)
				}
			})
			if l, ok := n.launches.Of(a.PaneID); ok && l.ID == old {
				move := launchMove{a.PaneID, old, id, a.Agent == cursorAgent}
				moves = append(moves, move)
				if move.again {
					after = append(after, func() { n.reportCursorResumeMove(move, l) })
				}
			}
		} else if cursorRebind {
			// Keep n.panes and persisted pane binding pointing at the pane's current Cursor conversation (first link
			// or /new / /resume). Never carry over task/model/history metadata from a different prior conversation.
			prevBound := v.Session(a.PaneID)
			plan = plan.WithRelabel(a.PaneID, id)
			if l, ok := n.launches.Of(a.PaneID); ok && l.Agent == cursorAgent && l.ID != id {
				move := launchMove{a.PaneID, l.ID, id, true}
				moves = append(moves, move)
				after = append(after, func() { n.reportCursorResumeMove(move, l) })
			}
			// After a node restart the pane may be linked on its first listing, so it never passes through the
			// placeholder branch above: a start record still under the pane's own placeholder (cursor-<pane>) is the
			// same pane's, and moves to the conversation so a Persona start stays Persona's.
			if prevBound != "" && prevBound == otherSession(a) {
				_, linked := n.state.Get(id)
				if st, ok := n.state.Get(prevBound); ok && !linked && st.Pane() == a.PaneID {
					plan = plan.WithAlias(prevBound, panes.NewAlias(id, a.PaneID))
					after = append(after, func() { n.state.TransferPaneStart(id, a.PaneID, prevBound, true, time.Now, n.observePlacement) })
					continue
				}
			}
			after = append(after, func() { n.state.RecordPaneMove(id, a.PaneID, time.Now, n.observePlacement, was[a.PaneID], prevBound) })
		}
	}
	return plan, moves, after
}

// followScanLocked is what goes with a committed scan of agents: the launch records move with their panes' sessions.
func (n *Node) followScanLocked(agents []host.Agent, moves []launchMove) {
	for _, m := range moves {
		n.launches.Move(m.pane, m.from, m.to, m.again)
	}
	// herdr's omp integration reports the session file: what resuming a stopped one needs (ompresume.go).
	if n.ompFiles == nil {
		n.ompFiles = map[string]string{}
	}
	for _, a := range agents {
		if a.Agent == ompAgent {
			if p := a.SessionPath(); p != "" {
				if id := a.SessionID(); id != "" {
					n.ompFiles[id] = p
				}
			}
		}
	}
	if n.processSessions != nil {
		liveClaudePane := map[string]bool{}
		for _, a := range n.panes.View().Agents() {
			if a.Agent == "claude" && a.PaneID != "" {
				liveClaudePane[a.PaneID] = true
			}
		}
		for pane := range n.processSessions {
			if !liveClaudePane[pane] {
				delete(n.processSessions, pane) // its claude is gone: the next one is not this session
			}
		}
	}
}

// agyScan is what the scan that found m, judged by v, knows of its Antigravity panes besides the rows. heard is as
// setAgentsAt has it.
func (n *Node) agyScan(v panes.View, m map[string]host.Agent, heard map[string]bool) panes.AgyScan {
	rows, own, restarting := map[string]panes.AgyRow{}, map[string]bool{}, map[string]bool{}
	for id, a := range m {
		if a.Agent == agyAgent {
			rows[id] = panebind.PaneRow(a)
			own[a.PaneID] = own[a.PaneID] || id == otherSession(a)
		}
	}
	for pane := range v.AgyClearedPanes() {
		restarting[pane] = n.switching().UnderWay(otherSession(host.Agent{Agent: agyAgent, PaneID: pane}))
	}
	return panes.NewAgyScan(rows, own, heard, restarting, time.Now())
}

// liveTaken: a running agent already has session id in m. An offline one (a parked botmux session) gives way to the
// pane that runs it.
func liveTaken(m map[string]host.Agent, id string) bool {
	a, ok := m[id]
	return ok && a.AgentStatus != proto.StatusOffline
}
