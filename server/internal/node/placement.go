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

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// errEngineChanged: the engine was switched while a refresh ran; its result is the old engine's and is dropped.
var errEngineChanged = errors.New("the engine changed during the refresh")

// errHostGone: the host a refresh asked is no longer the one registered for its kind (a module switch took it out, or
// put a fresh one in, #20028); its answer is dropped, so a removed host's agents and layout do not come back.
var errHostGone = errors.New("the host left the registry during the refresh")

// hostCurrent reports whether h is still the host registered for its kind. A node without a registry (tests building
// a bare Node) has nothing to compare and takes h as current. Caller holds n.mu, so a removal that follows bumps
// n.engEpoch (detachHostViews) after this answer is written and drops it again.
func (n *Node) hostCurrent(h host.Host) bool {
	return n.hosts == nil || host.SameHost(n.hosts.Get(h.Kind()), h)
}

// errNoHost: the node has no terminal host to look at.
var errNoHost = errors.New("no terminal host")

// layout remembers a host's space and slot names from its last snapshot.
type layout struct {
	spaces map[string]host.Space
	slots  map[string]host.Slot
	// panes is every usable pane of the snapshot: the terminal browser lists shells from it (panes.go).
	panes []host.Agent
	// paneIndex is each pane's place in its slot (host.Layout.PaneIndex), nil when the host does not say.
	paneIndex map[string]int
	at        time.Time
}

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

func (n *Node) nextHostSnapSeqLocked(kind string) uint64 {
	if n.hostSnapSeq == nil {
		n.hostSnapSeq = map[string]uint64{}
	}
	n.hostSnapSeq[kind]++
	return n.hostSnapSeq[kind]
}

// drivenAgentsWhileDown is the previous claude rows of kind to keep when that host answers that it is not
// running, while a live claude's environment still names the pane. The process is the proof the pane is still
// one Persona drives; a host that is simply not running, with no such process, has no agents. The rows keep the
// status the host last reported (a dialog's blocked), so a socket blip does not drop the session off the list.
func (n *Node) drivenAgentsWhileDown(kind string) []host.Agent {
	if paneEnvOfPID == nil || kind == "" {
		return nil
	}
	n.mu.Lock()
	prev := slices.Clone(n.hostAgents[kind])
	n.mu.Unlock()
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

func withoutPane(agents []host.Agent, pane string) []host.Agent {
	return slices.DeleteFunc(slices.Clone(agents), func(a host.Agent) bool { return a.PaneID == pane })
}

func (n *Node) evictHerdrPane(h *herdrHost, pane string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	h.NamedSessions().EvictPane(pane)
	if agents, ok := n.hostAgents[host.Herdr]; ok {
		n.hostAgents[host.Herdr] = withoutPane(agents, pane)
	}
	if raw := n.hostAgyRaw[host.Herdr]; raw != nil {
		delete(raw, pane)
	}
	if l, ok := n.layouts[host.Herdr]; ok {
		l.panes = withoutPane(l.panes, pane)
		l.paneIndex = maps.Clone(l.paneIndex)
		delete(l.paneIndex, pane)
		n.layouts[host.Herdr] = l
	}
	for id, a := range n.agents {
		if a.PaneID == pane {
			delete(n.agents, id)
			if n.onAgentsList[id] {
				n.onAgentsList = maps.Clone(n.onAgentsList)
				delete(n.onAgentsList, id)
			}
		}
	}
	delete(n.panes, pane)
	for id, alias := range n.idAlias {
		if alias.pane == pane {
			delete(n.idAlias, id)
		}
	}
	// Fence snapshots and merges already reading the old placement.
	seq := n.nextHostSnapSeqLocked(host.Herdr)
	if n.hostAgentsSeq == nil {
		n.hostAgentsSeq = map[string]uint64{}
	}
	if n.hostLayoutSeq == nil {
		n.hostLayoutSeq = map[string]uint64{}
	}
	n.hostAgentsSeq[host.Herdr], n.hostLayoutSeq[host.Herdr] = seq, seq
	n.agentsGen++
	n.agentsCommitted = n.agentsGen
}

func (n *Node) refreshHostInventoryWithFailures(ctx context.Context, strict bool, failed map[string]bool, proof *func() bool, only ...host.Host) error {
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
	}
	// Capture engine epoch and per-host snapshot sequence numbers before querying hosts
	// so a delayed older snapshot cannot overwrite a newer live snapshot (#2133).
	seqs := make([]uint64, len(targets))
	n.mu.Lock()
	epoch := n.engEpoch // a refresh that outlives an engine switch must not bring the old engine's agents back
	for i, h := range targets {
		seqs[i] = n.nextHostSnapSeqLocked(h.Kind())
	}
	n.mu.Unlock()
	type outcome struct {
		host   host.Host
		kind   string
		seq    uint64
		agents []host.Agent
		agyRaw map[string]string
		full   bool
		err    error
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
		}(i, h, seqs[i])
	}
	wg.Wait()
	// A display refresh keeps a claude row whose process still names the pane. A strict inventory (update evidence)
	// does not: it must not attest a pane it could not read.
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
			if o.err != nil && !errors.Is(o.err, host.ErrNotRunning) {
				return fmt.Errorf("incomplete host inventory %s: %w", o.kind, o.err)
			}
			if proof != nil && slices.ContainsFunc(o.agents, nodekit.TerminalBlocksSwitch) {
				return fmt.Errorf("terminal host %s has active or uncertain work", o.kind)
			}
			if o.err == nil && !o.full {
				return fmt.Errorf("incomplete host inventory %s: full snapshot unavailable", o.kind)
			}
		}
	}
	n.mu.Lock()
	if strict && !n.hosts.SameInventory(targets, seqs, n.hostSnapSeq) {
		n.mu.Unlock()
		return errors.New("incomplete or superseded host inventory")
	}
	if n.engEpoch != epoch {
		n.mu.Unlock()
		return errEngineChanged
	}
	if n.hostAgents == nil {
		n.hostAgents = map[string][]host.Agent{}
	}
	if n.hostAgyRaw == nil {
		n.hostAgyRaw = map[string]map[string]string{}
	}
	if n.hostAgentsSeq == nil {
		n.hostAgentsSeq = map[string]uint64{}
	}
	answered, snapped, firstErr := false, false, error(nil)
	heard := map[string]bool{} // the hosts that answered: the merge asks only their panes what they run (setAgentsAt)
	for _, o := range outs {
		if errors.Is(o.err, errHostGone) || !n.hostCurrent(o.host) {
			if strict {
				n.mu.Unlock()
				return errors.New("host inventory target set differs from configured hosts")
			}
			continue // the host left the registry meanwhile: its answer is not written back (#20028)
		}
		if o.err != nil && errors.Is(o.err, host.ErrNotRunning) {
			if kept := keptDown[o.kind]; len(kept) > 0 {
				o.err, o.agents = nil, kept // the process is still in the pane; the socket is not
			} else {
				o.err, o.agents = nil, nil // an answer: nothing runs there
			}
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
		heard[o.kind] = true // its entry is this snapshot now, or a newer one
		if o.seq < n.hostAgentsSeq[o.kind] {
			continue // a newer snapshot of this host is in hostAgents already: it stays (#2133)
		}
		n.hostAgentsSeq[o.kind] = o.seq
		n.hostAgents[o.kind] = o.agents
		n.hostAgyRaw[o.kind] = o.agyRaw
	}
	if !answered {
		n.mu.Unlock()
		return firstErr
	}
	// Merged even when every snapshot here was superseded: the refresh that superseded it may not have written agents
	// yet, and this one's caller reads them next (sessions.list, the list engine.use sends). Before, it returned and its
	// caller got the agents from before both, which right after an engine switch is none (#17826). The merge is of
	// hostAgents as they are now, so of the newer snapshots, never of this refresh's older ones.
	n.agentsGen++
	gen := n.agentsGen
	union := n.mergedHostAgents()
	n.mu.Unlock()

	committed, epochChanged := n.setAgentsAtGen(union, epoch, gen, heard)
	if epochChanged {
		return errEngineChanged
	}
	if !committed {
		if strict {
			return errors.New("host inventory merge superseded")
		}
		return nil
	}
	if proof != nil {
		// Capture this merge. Sampling after refresh could pick up a newer,
		// display-only fallback while the native checks are still in flight.
		*proof = func() bool {
			n.mu.Lock()
			defer n.mu.Unlock()
			return n.engEpoch == epoch && n.agentsGen == gen && n.agentsCommitted == gen && n.hosts.SameInventory(targets, seqs, n.hostSnapSeq)
		}
	}
	n.backfillResume(union) // herdrresume.go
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
	n.mu.Lock()
	epoch := n.engEpoch
	seq := n.nextHostSnapSeqLocked(h.Kind())
	n.mu.Unlock()
	agents, agyRaw, full, err := n.lookAtSnapshotWithRaw(ctx, h, epoch, seq, true, paneID)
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
	n.mu.Lock()
	if n.engEpoch != epoch {
		n.mu.Unlock()
		return errEngineChanged
	}
	if !n.hostCurrent(h) {
		n.mu.Unlock()
		return errHostGone
	}
	if n.hostAgentsSeq == nil {
		n.hostAgentsSeq = map[string]uint64{}
	}
	if n.hostAgents == nil {
		n.hostAgents = map[string][]host.Agent{}
	}
	if n.hostAgyRaw == nil {
		n.hostAgyRaw = map[string]map[string]string{}
	}
	// A newer snapshot of this host already in hostAgents stays (#2133); the merge below still runs, so the caller reads
	// agents at least as new as this snapshot (refreshHostInventoryWithFailures, #17826).
	if seq >= n.hostAgentsSeq[h.Kind()] {
		n.hostAgentsSeq[h.Kind()] = seq
		n.hostAgents[h.Kind()] = agents
		n.hostAgyRaw[h.Kind()] = agyRaw
	}
	n.agentsGen++
	gen := n.agentsGen
	union := n.mergedHostAgents()
	n.mu.Unlock()
	committed, epochChanged := n.setAgentsAtGen(union, epoch, gen, map[string]bool{h.Kind(): true})
	if epochChanged {
		return errEngineChanged
	}
	if !committed {
		return nil
	}
	n.backfillResume(union)
	n.panesChanged()
	return nil
}

// mergedHostAgents reconciles the same pane and writer snapshots, including
// hosts retained across partial refreshes. Caller holds n.mu.
func (n *Node) mergedHostAgents() []host.Agent {
	var union []host.Agent
	for _, agents := range n.hostAgents {
		union = append(union, agents...)
	}
	return union
}

// lookAt is one host's agents: from a snapshot (full), which also gives the space / slot names; a host that cannot
// snapshot (older herdr without `api snapshot`) gives its agent list instead.
func (n *Node) lookAt(ctx context.Context, h host.Host, epoch uint64) (agents []host.Agent, full bool, err error) {
	return n.lookAtSnapshot(ctx, h, epoch, 0, false, "")
}

func (n *Node) lookAtSnapshot(ctx context.Context, h host.Host, epoch, seq uint64, strict bool, targetPane string) (agents []host.Agent, full bool, err error) {
	agents, _, full, err = n.lookAtSnapshotWithRaw(ctx, h, epoch, seq, strict, targetPane)
	return agents, full, err
}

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
	panes := snap.Panes
	failedRestore := func(p host.Agent) bool { return p.RestoreFailed }
	if slices.ContainsFunc(panes, failedRestore) {
		panes = slices.DeleteFunc(slices.Clone(panes), failedRestore)
	}
	l := layout{spaces: map[string]host.Space{}, slots: map[string]host.Slot{}, panes: panes, paneIndex: snap.PaneIndex, at: time.Now()}
	for _, w := range snap.Spaces {
		l.spaces[w.ID] = w
	}
	for _, t := range snap.Slots {
		l.slots[t.ID] = t
	}
	n.mu.Lock()
	if n.engEpoch != epoch {
		n.mu.Unlock()
		return nil, nil, false, errEngineChanged
	}
	if !n.hostCurrent(h) {
		n.mu.Unlock()
		return nil, nil, false, errHostGone
	}
	if n.hostLayoutSeq == nil {
		n.hostLayoutSeq = map[string]uint64{}
	}
	if seq == 0 || seq >= n.hostLayoutSeq[h.Kind()] {
		if seq > 0 {
			n.hostLayoutSeq[h.Kind()] = seq
		}
		if n.layouts == nil {
			n.layouts = map[string]layout{}
		}
		n.layouts[h.Kind()] = l
	}
	n.mu.Unlock()
	// Panes running an agent the host does not detect (a compatible CLI) become agents of our own.
	agents = append(snap.Agents, n.traexSnapshotAgents(ctx, panes, snap.Agents)...)
	agyRaw = n.enrichAgyPresence(ctx, h, agents)
	// Retain active Claude agents when Herdr temporarily drops agent detection during tool or subshell execution (#1641).
	return append(agents, n.claudeGraceAgents(panes, agents)...), agyRaw, true, nil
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

	n.mu.Lock()
	defer n.mu.Unlock()

	var out []host.Agent
	for id, prev := range n.agents {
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
	n.mu.Lock()
	l := n.layouts[kind]
	w, wok := l.spaces[a.WorkspaceID]
	home := wok && homeSpaceCandidate(h, w) && homeSpaceIn(h, l) == w.ID
	t, tok := l.slots[a.TabID]
	pi, piok := l.paneIndex[a.PaneID]
	n.mu.Unlock()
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
	n.mu.Lock()
	epoch := n.engEpoch
	n.mu.Unlock()
	n.setAgentsAt(agents, epoch, nil)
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

// setAgentsAtGen is setAgentsAt for merge gen of hostAgents (0: none). It sets nothing (committed false) when a newer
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
	for _, a := range agents {
		if (a.Agent == "codex" || a.Agent == traexAgent) && host.ParsePane(a.PaneID).Kind == host.Botmux {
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
				cursorBound[a.PaneID] = n.panes[a.PaneID]
			}
			continue
		}
		if a.Agent == agyAgent { // a work agent herdr detects (workagent.go): its own row
			if id := otherSession(a); id != "" {
				other[id] = a
			}
			continue
		}
		if piFamily(a.Agent) { // its session: herdr's integration, or the extension in it (pi.go, pifamily.go)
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
				if bg := j.shownIn(a); bg != "" {
					if !liveTaken(m, bg) {
						m[bg] = a
					}
				} else if !liveTaken(m, id) {
					m[id], onList[id] = onAgentsList(a), true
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
			if bg := j.shownIn(a); bg != "" {
				if !liveTaken(m, bg) {
					m[bg] = a
				}
			} else if !liveTaken(m, id) {
				m[id], onList[id] = onAgentsList(a), true
			}
			continue
		}
		if id != "" && crossHost(m, id, a) { // its own claude runs a session another host's pane lists
			contested.add(id, m[id], a)
			continue
		}
		if id == "" {
			n.mu.Lock()
			id = n.panes[a.PaneID]
			n.mu.Unlock()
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
	var unnamed, manual []host.Agent
	if n.codices != nil {
		n.codices.paneReads.retain(codex)
	}
	paneDeadline := time.Now().Add(n.codexHomeListBudget())
	for _, a := range codex {
		w := n.codexWaitOf(a.PaneID)
		n.mu.Lock()
		bound := n.panes[a.PaneID]
		n.mu.Unlock()
		reported := a.SessionID()
		if w == nil && reported == "" && isCodexWaitID(bound) {
			m[bound] = a
			continue
		}
		look, ok := n.codexPaneIdentity(a, bound, w != nil, m, paneDeadline)
		if w != nil {
			n.mu.Lock()
			w.herdr, w.titled = look.named, look.titled
			n.mu.Unlock()
			m[w.id] = a
			continue
		}
		if !ok {
			continue // an unreadable or ambiguous owner cannot drive this pane
		}
		id := look.id
		if _, taken := m[id]; id == "" || taken {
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
		m[id] = a
	}
	// botmux's Codex and compatible variants sessions, by the thread their rollout names (botmuxThreads), before any guess could take
	// that rollout for another pane. A parked one gives way to a pane that runs the same thread.
	for _, a := range botmux {
		id := botmuxThreads[a.PaneID]
		if id == "" || (a.AgentStatus == proto.StatusOffline && liveTaken(m, id)) {
			continue
		}
		m[id] = a
	}
	for _, a := range unnamed {
		n.mu.Lock()
		starting := n.codexStarting[a.PaneID]
		n.mu.Unlock()
		if starting {
			continue // a start of ours: its thread is not on disk yet, and an older one in the directory is not it
		}
		if id := n.codexSession(a, m); id != "" {
			m[id] = a
		}
	}
	// Session state moved to a pane's real id is written once mu is released: a write tells the hub (stateFile.persist).
	var moved []func()
	defer func() {
		for _, put := range moved {
			put()
		}
	}()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.engEpoch != epoch {
		return false, true
	}
	if gen != 0 {
		// Only a newer merge already written wins. One still running does not: dropped for it, this refresh's caller
		// would read the agents from before both (#17826).
		if gen < n.agentsCommitted {
			return false, false
		}
		n.agentsCommitted = gen
	}
	for id, a := range m {
		if isCodexWaitID(id) && n.panes[a.PaneID] != id {
			// The look for threads won a concurrent refresh. Follow the current binding, including a pane that left.
			delete(m, id)
			if bound := n.panes[a.PaneID]; bound != "" && !liveTaken(m, bound) {
				m[bound] = a
			}
		}
	}
	for _, a := range manual {
		if n.codexStarting[a.PaneID] || n.state.isLoading() {
			continue // the app's start, or the manager's stored binding, has the identity for this pane
		}
		if bound := n.panes[a.PaneID]; bound != "" {
			if !liveTaken(m, bound) {
				m[bound] = a // another refresh already created its row or attached its thread
			}
			continue
		}
		w := n.watchManualCodexLocked(a)
		m[w.id] = a
		moved = append(moved, func() { n.saveManualCodexWait(w) })
	}
	// A pane that now runs another session than it did: rare, and the first thing to look at when a session drops off
	// the live list while its agent runs (#5463: a tmux worker took its manager's pane).
	was := map[string]string{}
	for id, a := range n.agents {
		if a.PaneID != "" {
			was[a.PaneID] = id
		}
	}
	for id, a := range m {
		if old := was[a.PaneID]; a.PaneID != "" && old != "" && old != id {
			log.Printf("agents: pane %s runs session %s now, not %s", a.PaneID, id, old)
		}
	}
	// A pane first listed by its fallback id (omp-w1-p2), then by its session: a client holding the fallback row keeps
	// working (pifamily.go).
	if n.idAlias == nil {
		n.idAlias = map[string]paneAlias{}
	}
	if n.panes == nil {
		n.panes = map[string]string{}
	}
	live := map[string]bool{}
	for id, a := range m {
		if a.PaneID == "" {
			continue
		}
		live[a.PaneID] = true
		if old := was[a.PaneID]; old != "" && old != id &&
			(!validID(old) && piFamily(a.Agent) || a.Agent == cursorAgent && !cursor.EIsCursorSessionID(old) && cursor.EIsCursorSessionID(id)) {
			prevBound := n.panes[a.PaneID]
			n.idAlias[old] = paneAlias{id: id, pane: a.PaneID}
			// The pane is the session's now: herdr's restore and a later send find the real id (herdrresume.go stays
			// out of a fallback id it cannot resume).
			n.panes[a.PaneID] = id
			movedOld, movedPrev, movedID, movedPane := old, prevBound, id, a.PaneID
			if st, ok := n.state.get(old); ok {
				st.Pane = a.PaneID
				movedSt := st
				moved = append(moved, func() {
					n.state.put(movedID, movedSt)
					for _, stale := range []string{movedOld, movedPrev} {
						if stale == "" || stale == movedID {
							continue
						}
						n.state.update(stale, func(v *sessionState) bool {
							if v.Pane != movedPane {
								return false
							}
							v.Pane = ""
							return true
						})
					}
				})
			} else if a.Agent == cursorAgent {
				// Manual Cursor pane (no prior Persona start record): persist only the pane binding so a node
				// restart restores cursor-cli-<uuid> without marking the session as StartedByPersona.
				moved = append(moved, func() {
					n.state.updateOrCreate(movedID, sessionState{}, func(v *sessionState) bool {
						if v.Pane == movedPane {
							return false
						}
						v.Pane = movedPane
						return true
					})
					if movedPrev != "" && movedPrev != movedID {
						n.state.update(movedPrev, func(v *sessionState) bool {
							if v.Pane != movedPane {
								return false
							}
							v.Pane = ""
							return true
						})
					}
				})
			}
			if l, ok := n.launches[a.PaneID]; ok && l.ID == old {
				l.ID = id
				if a.Agent == cursorAgent {
					l.Server = ""
					movedLaunch, launchPane, launchPrevID, launchID := l, a.PaneID, old, id
					moved = append(moved, func() {
						n.reportCursorResumeMove(launchPane, launchPrevID, launchID, movedLaunch)
					})
				}
				n.launches[a.PaneID] = l
			}
		} else if a.Agent == cursorAgent && cursor.EIsCursorSessionID(id) && n.panes[a.PaneID] != id {
			// Keep n.panes and persisted pane binding pointing at the pane's current Cursor conversation (first link
			// or /new / /resume). Never carry over task/model/history metadata from a different prior conversation.
			prevBound := n.panes[a.PaneID]
			n.panes[a.PaneID] = id
			movedOld, movedPrev, movedID, movedPane := was[a.PaneID], prevBound, id, a.PaneID
			if l, ok := n.launches[a.PaneID]; ok && l.Agent == cursorAgent && l.ID != id {
				prevLaunchID := l.ID
				l.ID = id
				l.Server = ""
				n.launches[a.PaneID] = l
				movedLaunch := l
				moved = append(moved, func() {
					n.reportCursorResumeMove(movedPane, prevLaunchID, movedID, movedLaunch)
				})
			}
			// After a node restart the pane may be linked on its first listing, so it never passes through the
			// placeholder branch above: a start record still under the pane's own placeholder (cursor-<pane>) is the
			// same pane's, and moves to the conversation so a Persona start stays Persona's.
			if prevBound != "" && prevBound == otherSession(a) {
				_, linked := n.state.get(id)
				if st, ok := n.state.get(prevBound); ok && !linked && st.Pane == a.PaneID {
					n.idAlias[prevBound] = paneAlias{id: id, pane: a.PaneID}
					movedSt := st
					moved = append(moved, func() {
						n.state.put(movedID, movedSt)
						n.state.update(movedPrev, func(v *sessionState) bool {
							if v.Pane != movedPane {
								return false
							}
							v.Pane = ""
							return true
						})
					})
					continue
				}
			}
			moved = append(moved, func() {
				n.state.updateOrCreate(movedID, sessionState{}, func(v *sessionState) bool {
					if v.Pane == movedPane {
						return false
					}
					v.Pane = movedPane
					return true
				})
				for _, stale := range []string{movedOld, movedPrev} {
					if stale == "" || stale == movedID {
						continue
					}
					n.state.update(stale, func(v *sessionState) bool {
						if v.Pane != movedPane {
							return false
						}
						v.Pane = ""
						return true
					})
				}
			})
		}
	}
	for pane, thread := range n.codexManual {
		if m[thread].PaneID != pane {
			delete(n.codexManual, pane)
			if n.panes[pane] == thread {
				delete(n.panes, pane)
			}
		}
	}
	for fallback, alias := range n.idAlias {
		if !live[alias.pane] {
			delete(n.idAlias, fallback) // its pane is gone: nothing is left to point at
		}
	}
	for pane := range n.agyBound {
		a, ok := m[otherSession(host.Agent{Agent: agyAgent, PaneID: pane})]
		if !ok || a.Agent != agyAgent || a.PaneID != pane {
			delete(n.agyBound, pane)
		}
	}
	for pane, r := range n.agyReports { // a pane whose agent is gone, or that no engine lists any more
		row, listed := agyRowOfPane(m, pane)
		if listed && row.Agent != agyAgent || !listed && time.Since(r.at) > agyReportGrace {
			delete(n.agyReports, pane)
		}
	}
	for pane, cleared := range n.agyCleared {
		if len(cleared) == 0 {
			delete(n.agyCleared, pane)
			continue
		}
		kind := host.ParsePane(pane).Kind
		if heard != nil && !heard[kind] {
			continue
		}
		row, listed := agyRowOfPane(m, pane)
		switch {
		case listed && row.Agent != agyAgent:
			delete(n.agyCleared, pane)
		case listed && row.Agent == agyAgent:
			if b := n.agyBound[pane]; b.conversation != "" && !cleared[b.conversation] {
				for old := range cleared {
					if reportedAgyConversation(row) != old && !n.agyPaneHasRawLocked(pane, old) {
						delete(cleared, old)
					}
				}
				if len(cleared) == 0 {
					delete(n.agyCleared, pane)
				}
			}
		case !listed:
			if n.restarting(otherSession(host.Agent{Agent: agyAgent, PaneID: pane})) {
				continue
			}
			for old := range cleared {
				if !n.agyPaneHasRawLocked(pane, old) {
					delete(cleared, old)
				}
			}
			if len(cleared) == 0 {
				delete(n.agyCleared, pane)
			}
		}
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
		for _, a := range m {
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
	n.agents = m
	n.onAgentsList = onList
	if n.lastPanes == nil {
		n.lastPanes = map[string]string{}
	}
	for id, a := range m {
		n.lastPanes[id] = a.PaneID
	}
	return true, false
}

// liveTaken: a running agent already has session id in m. An offline one (a parked botmux session) gives way to the
// pane that runs it.
func liveTaken(m map[string]host.Agent, id string) bool {
	a, ok := m[id]
	return ok && a.AgentStatus != proto.StatusOffline
}
