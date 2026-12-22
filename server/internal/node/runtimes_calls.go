package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// claimMethods are the calls that ask the connected runtimes about a session nobody claimed yet: what the apps do
// with a session they show (open it, page it, send to it, switch its modes, stop it).
var claimMethods = map[string]bool{"session.send": true, proto.MethodSessionSendUnseen: true, "session.modes": true,
	"session.items": true, "session.item": true, "session.image": true,
	proto.MethodSessionInputPreviews: true, proto.MethodSessionItemsWindow: true,
	"session.visualization": true, "session.fork": true,
	"session.watch": true, "session.info": true, proto.MethodSessionSwarm: true, "session.interrupt": true}

// awayReads are the calls the node answers itself for a session of a runtime that is away whose conversation is a
// Claude transcript here (runtimeaway.go): its content, its info and the watch of its transcript.
var awayReads = map[string]bool{"session.items": true, "session.item": true, "session.image": true, "session.visualization": true,
	proto.MethodSessionInputPreviews: true, proto.MethodSessionItemsWindow: true,
	"session.watch": true,
	"session.info":  true}

// runtimeClaimTimeout bounds asking one runtime whether it has a session.
var runtimeClaimTimeout = 5 * time.Second

// runtimeFor is the runtime a hub call about session id goes to: the one listing it, else the one that listed it
// before (an older session it no longer lists), else — for a session this machine has nothing else for (no agent, no
// transcript) — the first connected runtime that answers for it. A session of a runtime that is not connected now is
// refused (runtimeAway): it is not a Claude session to resume in a terminal. Only its content is read meanwhile
// when its conversation is a Claude transcript here (runtimeaway.go).
//
// A session none of them has, whose id is one a runtime gives its own sessions ("<runtime id>-…": Paseo's
// paseo-<agent id>), is refused with that runtime's not-found when it says it does not have it (an agent of another
// provider archived or deleted in Paseo, opened from an old link): the node has nothing of it either, and answered with
// its own transcript lookup's failure, a 502 the apps showed as the computer failing (#8131).
type runtimeDispatchCtx = runtimeextras.RuntimeDispatchCtx

func withRuntimeDispatchCtx(ctx context.Context, gen uint64, leased bool) context.Context {
	return runtimeextras.WithRuntimeDispatchCtx(ctx, gen, leased)
}
func runtimeDispatchFrom(ctx context.Context) runtimeDispatchCtx {
	return runtimeextras.RuntimeDispatchFrom(ctx)
}
func isDesktopWriteMethod(method string) bool { return runtimeextras.IsDesktopWriteMethod(method) }

func (n *Node) runtimeFor(ctx context.Context, method, id string) (*runtimeConn, error) {
	h, _, _, err := n.runtimeForGen(ctx, method, id)
	return h, err
}

func (n *Node) runtimeForGen(ctx context.Context, method, id string) (*runtimeConn, uint64, uint64, error) {
	if id == "" || !strings.HasPrefix(method, "session.") || method == "session.start" {
		return nil, 0, 0, nil
	}
	isDesktop := isAgyDesktopSessionID(id)
	isDesktopDestructive := isDesktop && (method == "session.archive" || method == "session.archive_guarded" || method == "session.unarchive" || method == "session.close" || method == "session.rename")
	isDesktopWrite := isDesktop && isDesktopWriteMethod(method)
	h, expectGen, label, known := n.runtimes.belongsGen(id)
	if h != nil {
		var memRev uint64
		if isDesktop {
			if len(n.runtimes.desktopOwnersOf(id)) > 1 {
				return nil, 0, 0, refusal("runtime_ambiguous", "multiple Antigravity Desktop companions match session "+id, nil)
			}
			peers, snapRev, awayLabel, snapOK := n.runtimes.desktopProbeSnapshot(id)
			if !snapOK {
				return nil, 0, 0, n.runtimeAway(ctx, awayLabel)
			}
			memRev = snapRev
			_, starting := n.companionStarting(id)
			closedInfo := method == "session.info" && !starting && len(peers) == 1 && peers[0].c == h && peers[0].gen == expectGen && h.closedOnGen(id, expectGen)
			if isDesktopWrite || (n.runtimes.ownerOf(id) == nil && !closedInfo) {
				if n.runtimes.ownerOf(id) == nil || len(peers) > 1 || starting {
					if resolved, gen, rev, handled, err := n.resolveUnlistedDesktop(ctx, id, !isDesktopDestructive, h, expectGen); handled {
						return resolved, gen, rev, err
					}
				}
			}
		}
		var gen uint64
		var err error
		if isDesktop {
			gen, err = n.runtimes.checkDispatchCtx(h, id, true, runtimeextras.RuntimeDispatchFrom(runtimeextras.WithRuntimeDesktopDispatchCtx(ctx, expectGen, false, memRev)))
		} else {
			gen, err = n.runtimes.checkDispatch(h, id, false, expectGen, false, false)
		}
		if err != nil {
			return nil, 0, 0, err
		}
		return h, gen, memRev, nil
	}
	if known {
		if n.ompStopped(method, id) || n.cursorStored(method, id) ||
			(awayReads[method] && n.runtimeTranscript(id) != "") ||
			(method == proto.MethodSessionSwarm && n.hasLocalAgyConversation(id)) {
			return nil, 0, 0, nil
		}
		if claimMethods[method] || method == "session.rename" || method == "session.close" || method == "session.rewind" || method == "session.archive" || method == "session.archive_guarded" || method == "session.unarchive" ||
			method == "session.queue.edit" || method == "session.queue.send_now" {
			return nil, 0, 0, n.runtimeAway(ctx, label)
		}
		return nil, 0, 0, nil
	}
	if isDesktop && !n.hasOwnSession(id) {
		hasPreHello, unlistedSingle, multiDesktop, unlistedLabel := n.runtimes.desktopPeerSummary(id)
		if hasPreHello {
			return nil, 0, 0, n.runtimeAway(ctx, agyDesktopRuntimeID)
		}
		if rt, starting := n.companionStarting(id); starting {
			return nil, 0, 0, n.runtimeAway(ctx, rt)
		}
		if unlistedSingle {
			return nil, 0, 0, n.runtimeAway(ctx, unlistedLabel)
		}
		if isDesktopWrite || multiDesktop {
			if resolved, gen, rev, handled, err := n.resolveUnlistedDesktop(ctx, id, !isDesktopDestructive, nil, 0); handled {
				return resolved, gen, rev, err
			}
		}
	}
	if !claimMethods[method] {
		return nil, 0, 0, nil
	}
	if !runtimeIDRe.MatchString(id) {
		return nil, 0, 0, nil
	}
	peers := n.runtimes.askablePeers(id)
	if len(peers) == 0 {
		if gone := n.runtimes.goneOf(id); gone != nil && !n.hasOwnSession(id) {
			return nil, 0, 0, n.runtimeGoneErr(id, gone)
		}
		if rt, starting := n.companionStarting(id); starting {
			return nil, 0, 0, n.runtimeAway(ctx, rt)
		}
		return nil, 0, 0, nil
	}
	if n.hasOwnSession(id) {
		return nil, 0, 0, nil
	}
	var gone error
	var skippedQuarantined bool
	var quarantinedOwner *runtimeConn
	drifted := false
	driftedLabel := ""
	var queriedPeers []runtimePeerGen
	for _, p := range peers {
		if isDesktop && !p.c.isAgyDesktopRuntime() {
			continue
		}
		if p.c.quarantined() {
			skippedQuarantined = true
			if quarantinedOwner == nil && p.c.ownsSessionPrefix(id) {
				quarantinedOwner = p.c
			}
			continue
		}
		if _, gerr := n.runtimes.checkPeerGen(p.c, isDesktop, p.gen, true); gerr != nil {
			drifted = true
			if driftedLabel == "" {
				driftedLabel = p.c.label()
			}
			if isDesktop {
				return nil, 0, 0, n.runtimeAway(ctx, p.c.label())
			}
			continue
		}
		queriedPeers = append(queriedPeers, p)
		cctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		err := p.c.peer.Call(cctx, "session.items", map[string]any{"session_id": id, "limit": 1}, &page)
		cancel()
		if hasSession(err) {
			memRev, cerr := n.runtimes.claimAtGen(p.c, id, isDesktop, p.gen)
			if cerr != nil {
				return nil, 0, 0, cerr
			}
			return p.c, p.gen, memRev, nil
		}
		if _, gerr := n.runtimes.checkPeerGen(p.c, isDesktop, p.gen, true); gerr != nil {
			drifted = true
			if driftedLabel == "" {
				driftedLabel = p.c.label()
			}
			if isDesktop {
				return nil, 0, 0, n.runtimeAway(ctx, p.c.label())
			}
			continue
		}
		if rpcCode(err) == codeNotFound && p.c.ownsSessionPrefix(id) {
			gone = err
		}
	}
	if drifted {
		return nil, 0, 0, n.runtimeAway(ctx, driftedLabel)
	}
	if gone == nil {
		if quarantinedOwner != nil {
			return nil, 0, 0, runtimeextras.ErrRuntimeQuarantined(quarantinedOwner.label())
		}
		if rt, starting := n.companionStarting(id); starting {
			return nil, 0, 0, n.runtimeAway(ctx, rt)
		}
		if skippedQuarantined {
			return nil, 0, 0, nil
		}
	}
	if !n.runtimes.unclaimAtGen(id, gone, queriedPeers, isDesktop) {
		awayLabel := driftedLabel
		if awayLabel == "" && len(queriedPeers) > 0 {
			awayLabel = queriedPeers[0].c.label()
		}
		return nil, 0, 0, n.runtimeAway(ctx, awayLabel)
	}
	return nil, 0, 0, n.runtimeGoneErr(id, gone)
}

func (n *Node) validateDesktopOwner(ctx context.Context, method, id string, h *runtimeConn, expectGen uint64, leased bool) (uint64, uint64, error) {
	return n.validateDesktopTarget(ctx, id, h, expectGen, isAgyDesktopSessionID(id) || expectGen > 0, leased, isDesktopWriteMethod(method), false)
}

func (n *Node) validateDesktopTarget(ctx context.Context, id string, h *runtimeConn, expectGen uint64, checkGen, leased, write, requireOwned bool) (uint64, uint64, error) {
	isDesktop := isAgyDesktopSessionID(id)
	if n.runtimes == nil {
		return expectGen, 0, nil
	}
	if !isDesktop {
		if h != nil {
			gen, err := n.runtimes.checkDispatch(h, id, false, expectGen, checkGen, leased)
			return gen, 0, err
		}
		return expectGen, 0, nil
	}
	if write {
		if n.runtimes.hasPreHelloConn() {
			return 0, 0, n.runtimeAway(ctx, agyDesktopRuntimeID)
		}
		if rt, ok := n.companionStarting(id); ok {
			return 0, 0, n.runtimeAway(ctx, rt)
		}
		if rt, _, ok := n.runtimes.unlistedDesktopByPrefix(id); ok {
			return 0, 0, n.runtimeAway(ctx, rt)
		}
	}
	if h != nil {
		var err error
		if expectGen, err = n.runtimes.checkDispatch(h, id, true, expectGen, checkGen, leased); err != nil {
			return 0, 0, err
		}
	}
	if owners := n.runtimes.desktopOwnersOf(id); len(owners) > 1 || (h != nil && len(owners) == 1 && owners[0] != h) {
		return 0, 0, refusal("runtime_ambiguous", "multiple Antigravity Desktop companions match session "+id, nil)
	} else if requireOwned && len(owners) == 0 {
		return 0, 0, refusal(notRetirable, "this runtime session is not uniquely owned", nil)
	}
	peers, memRev, awayLabel, snapOK := n.runtimes.desktopProbeSnapshot(id)
	if !snapOK {
		return 0, 0, n.runtimeAway(ctx, awayLabel)
	}
	if !write {
		return expectGen, memRev, nil
	}
	if len(peers) > 1 {
		resolved, resGen, rev, handled, err := n.resolveUnlistedDesktop(ctx, id, true, h, expectGen)
		if err != nil {
			return 0, 0, err
		}
		if handled && h != nil && (resolved != h || resGen != expectGen) {
			if resolved == nil || resolved == h {
				return 0, 0, n.runtimeAway(ctx, h.label())
			}
			return 0, 0, refusal("runtime_ambiguous", "multiple Antigravity Desktop companions match session "+id, nil)
		}
		memRev = rev
	}
	if h != nil {
		if _, err := n.runtimes.checkDispatchCtx(h, id, true, runtimeextras.RuntimeDispatchFrom(runtimeextras.WithRuntimeDesktopDispatchCtx(ctx, expectGen, leased, memRev))); err != nil {
			return 0, 0, err
		}
	}
	return expectGen, memRev, nil
}

func (n *Node) resolveUnlistedDesktop(ctx context.Context, id string, multiOnly bool, selected *runtimeConn, expectGen uint64) (*runtimeConn, uint64, uint64, bool, error) {
	if rt, ok := n.companionStarting(id); ok {
		return nil, 0, 0, true, n.runtimeAway(ctx, rt)
	}
	peers, _, awayLabel, ok := n.runtimes.desktopProbeSnapshot(id)
	if !ok {
		return nil, 0, 0, true, n.runtimeAway(ctx, awayLabel)
	}
	if rt, ok := n.runtimes.unlistedRuntimeByPrefix(id); ok {
		if !multiOnly || len(peers) > 0 || len(n.runtimes.askablePeers(id)) > 1 {
			return nil, 0, 0, true, n.runtimeAway(ctx, rt)
		}
		return nil, 0, 0, false, nil
	}
	if selected != nil {
		matchedSel := false
		for _, p := range peers {
			if p.c == selected {
				if p.gen != expectGen {
					return nil, 0, 0, true, n.runtimeAway(ctx, selected.label())
				}
				matchedSel = true
				break
			}
		}
		if !matchedSel {
			return nil, 0, 0, true, n.runtimeAway(ctx, selected.label())
		}
	}
	if len(peers) == 0 {
		return nil, 0, 0, false, nil
	}
	if len(peers) == 1 {
		if peers[0].c.quarantined() {
			return nil, 0, 0, true, runtimeextras.ErrRuntimeQuarantined(peers[0].c.label())
		}
		if !multiOnly || (selected == nil && !peers[0].c.supportsProbeOwner()) {
			memRev, err := n.runtimes.validateDesktopProbeSet(id, peers, peers[0].c, peers[0].gen, false, false)
			if err != nil {
				return nil, 0, 0, true, err
			}
			return peers[0].c, peers[0].gen, memRev, true, nil
		}
		if selected != nil && n.runtimes.ownerOf(id) == selected {
			return nil, 0, 0, false, nil
		}
	}
	var verified []runtimePeerGen
	unverified := 0
	for _, p := range peers {
		if p.c.quarantined() {
			return nil, 0, 0, true, runtimeextras.ErrRuntimeQuarantined(p.c.label())
		}
		if !p.c.supportsProbeOwner() {
			unverified++
			continue
		}
		if _, gerr := n.runtimes.checkPeerGen(p.c, true, p.gen, true); gerr != nil {
			return nil, 0, 0, true, n.runtimeAway(ctx, p.c.label())
		}
		vctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
		var out struct {
			Active, Exists, Verified bool
			SessionID                string `json:"session_id"`
		}
		err := p.c.peer.Call(vctx, "session.verify", map[string]any{"session_id": id, "probe_owner": true}, &out)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return nil, 0, 0, true, ctx.Err()
			}
			if _, gerr := n.runtimes.checkPeerGen(p.c, true, p.gen, true); gerr != nil {
				return nil, 0, 0, true, n.runtimeAway(ctx, p.c.label())
			}
			unverified++
		} else if _, cerr := n.runtimes.checkPeerGen(p.c, true, p.gen, true); cerr != nil {
			return nil, 0, 0, true, n.runtimeAway(ctx, p.c.label())
		} else if !out.Verified {
			unverified++
		} else if out.Active || out.Exists {
			if strings.EqualFold(out.SessionID, id) {
				verified = append(verified, p)
			} else {
				unverified++
			}
		}
	}
	if rt, ok := n.companionStarting(id); ok {
		return nil, 0, 0, true, n.runtimeAway(ctx, rt)
	}
	var winner *runtimeConn
	var winnerGen uint64
	if len(verified) == 1 && unverified == 0 {
		winner, winnerGen = verified[0].c, verified[0].gen
	}
	memRev, err := n.runtimes.validateDesktopProbeSet(id, peers, winner, winnerGen, len(verified) == 0 && unverified == 0, winner != nil)
	if err != nil {
		return nil, 0, 0, true, err
	}
	if winner != nil {
		if selected != nil && winner == selected && winnerGen != expectGen {
			return nil, 0, 0, true, n.runtimeAway(ctx, selected.label())
		}
		return winner, winnerGen, memRev, true, nil
	}
	if len(verified) == 0 && unverified == 0 {
		return nil, 0, 0, true, n.runtimeGoneErr(id, refusal(codeNotFound, "session not found", nil))
	}
	return nil, 0, 0, true, refusal("runtime_ambiguous", "multiple Antigravity Desktop companions match session "+id, nil)
}

// companionStarting: id is a built-in companion's session ("agy-…") whose companion is not connected to this node
// and that this machine has nothing else of. Right after the node starts, the companion takes a moment to dial the
// runtime socket; until it has, a call about its session is refused as away (retryable) rather than answered from
// the node's own files as a session that does not exist, or as history that is gone (#19728).
func (n *Node) companionStarting(id string) (string, bool) {
	rt, ok := n.pendingAutoCompanionRuntime(id)
	if !ok || n.hasOwnSession(id) {
		return "", false
	}
	if rt != agyDesktopRuntimeID && n.runtimes.connected(rt) {
		return "", false
	}
	return rt, true
}

// runtimeGoneErr marks an owning-prefix runtime's not_found error with confirmed_missing=true when this node also sees
// no local terminal pane, presence lock, or active start holding the session. Existing message and data fields are kept
// untouched; any live or uncertain local ownership leaves the plain not_found error so callers stay fail-closed.
func (n *Node) runtimeGoneErr(id string, err error) error {
	return runtimeextras.MarkConfirmedMissing(err, codeNotFound, func() bool { return n.runtimeSessionLocallyHeld(id) })
}

// runtimeSessionLocallyHeld reports whether this node still sees local live/starting ownership or an Antigravity
// terminal pane or presence lock for id, vetoing confirmed_missing even when a runtime answered not_found.
func (n *Node) runtimeSessionLocallyHeld(id string) bool {
	if n.hasOwnSession(id) || n.isAssistantSession(id) || n.runtimeAssistant(id) || n.restarting(id) {
		return true
	}
	if r := n.starts.get(id); r != nil && r.ended.IsZero() {
		return true
	}
	if n.externalStarts.has(id) || n.startsBegun.within(id, n.startWait()) {
		return true
	}
	if st, ok := n.state.get(id); ok && (st.AwaitingFirstMessage || !st.StartedAt.IsZero() && time.Since(st.StartedAt) < n.startWait()) {
		return true
	}
	if conversation, ok := agyConversationID(id); ok {
		if _, _, held := n.agyOpenIn(id); held || n.agyHasRawPaneAttribution(conversation) {
			return true
		}
		switch agyPresenceLockProbe(filepath.Join(n.agyRootFor(conversation), "presence", conversation+".lock")) {
		case agyLockHeld, agyLockUnknown:
			return true
		}
	}
	return false
}

// agyHasRawPaneAttribution checks local panes, raw host snapshots, verified pane bindings, and fresh hook reports for
// conversation without cross-pane alias suppression, so twin terminal panes running one conversation still veto
// confirmed_missing.
func (n *Node) agyHasRawPaneAttribution(conversation string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, a := range n.agents {
		if a.PaneID == "" {
			continue
		}
		if n.agyHerdrReportedLocked(a) == conversation || n.agyHookReportedLocked(a.PaneID) == conversation {
			return true
		}
		if b := n.agyBound[a.PaneID]; b.verified && b.conversation == conversation && !n.agyIsClearedLocked(a.PaneID, conversation) {
			return true
		}
	}
	for _, agents := range n.hostAgents {
		for _, a := range agents {
			if a.PaneID != "" && n.agyHerdrReportedLocked(a) == conversation {
				return true
			}
		}
	}
	for pane, rep := range n.agyReports {
		if n.agyHookReportedLocked(pane) == conversation && time.Since(rep.at) <= agyReportGrace {
			return true
		}
	}
	return false
}

// hasSession: a runtime's answer to session.items {limit: 1} says the session is its own. A page does, and so does a
// refusal to read it without starting its agent (proto.CodeNotLoaded: an agent Paseo let go, #8132), which only the
// runtime that has the session gives; the call itself then goes to it, and a watch or a send there starts the agent.
func hasSession(err error) bool { return runtimeextras.HasSession(err) }

// codeNotFound is what a node, or a runtime it asks, answers for a session it does not have (the manager's
// codeSessionNotFound: a card of such a session is withdrawn).
const codeNotFound = "not_found"

// hasOwnSession: this machine has the session itself (a live agent in a terminal, a Claude / Codex and compatible variants record).
func (n *Node) hasOwnSession(id string) bool {
	if _, ok := n.agent(id); ok {
		return true
	}
	if n.transcriptPath(id) != "" {
		return true
	}
	if _, ok := n.cursorChat(id); ok {
		return true
	}
	for _, p := range []string{n.codexPath(id), n.traexPath(id)} {
		if _, err := os.Stat(p); p != "" && err == nil {
			return true
		}
	}
	return false
}

// runtimeAway: a session of a runtime that is not connected (its app is closed, the plugin is off, or it is restarting
// and coming back: runtimeextras.Rejoins), worded in ctx's language (runtimeextras.Away). Nothing was sent.
func (n *Node) runtimeAway(ctx context.Context, label string) error {
	coming := n.runtimes != nil && n.runtimes.rejoins.Coming(label, time.Now())
	return runtimeextras.Away(i18n.From(ctx), label, coming)
}

// errRuntimeUnsupported: a session.* call the session's runtime has nothing for (no terminal, no TUI modes, a cap it
// did not declare). Like a terminal host lacking a capability (host.ErrUnsupported), the text starts with
// "unsupported": the hub reads that prefix (a terminal stream it cannot open falls back to reading the screen).
func errRuntimeUnsupported(label, what string) error {
	return &rpc.Error{Message: fmt.Sprintf("unsupported: %s 的会话不支持%s", label, what), Code: "unsupported"}
}

func runtimeModesUnsupported(ctx context.Context) error {
	return refusal(proto.CodeModesUnsupported, i18n.T(i18n.From(ctx), "rpc-errors.session_modes_unavailable"),
		map[string]any{"delivered": "none", "reason": "session_modes_unavailable"})
}

type runtimeCallParams struct {
	MessageSource     *proto.MessageSource      `json:"message_source"`
	A2AWakeOnSend     bool                      `json:"a2a_wake_on_send"`
	Force             bool                      `json:"force"`
	IdleRetire        bool                      `json:"idle_retire"`
	ExpectedRev       *int64                    `json:"expected_rev"`
	ExpectedUpdatedAt string                    `json:"expected_updated_at"`
	InteractionID     string                    `json:"interaction_id"`
	InteractionIDs    []string                  `json:"interaction_ids"`
	Interactive       bool                      `json:"interactive"`
	SessionID         string                    `json:"session_id"`
	StopBackground    bool                      `json:"stop_background"`
	Text              string                    `json:"text"`
	Images            []proto.Image             `json:"images,omitempty"`
	SinceSeq          int                       `json:"since_seq"`
	History           string                    `json:"history"`
	FoldWork          bool                      `json:"fold_work"`
	BeforeSeq         int                       `json:"before_seq"`
	LazyImages        bool                      `json:"lazy_images"`
	UserInputs        bool                      `json:"user_inputs"`
	MetaOnly          bool                      `json:"meta_only"`
	Highlights        bool                      `json:"highlights"`
	PendingToolUseIDs []string                  `json:"pending_tool_use_ids,omitempty"`
	StarredItemIDs    []string                  `json:"starred_item_ids,omitempty"`
	AfterSeq          *int                      `json:"after_seq"`
	ThroughSeq        int                       `json:"through_seq"`
	Limit             int                       `json:"limit"`
	Turns             int                       `json:"turns"`
	StrictRead        bool                      `json:"strict_read"`
	Title             *string                   `json:"title"`
	ItemID            string                    `json:"item_id"`
	PermissionMode    string                    `json:"permission_mode"`
	Effort            string                    `json:"effort"`
	Model             string                    `json:"model"`
	Orchestrator      *proto.OrchestratorConfig `json:"orchestrator"`
	RetirementToken   string                    `json:"retirement_token"`
}

func (n *Node) runtimeTrackKey(h *runtimeConn, gen uint64, sid string) string {
	if h == nil || h.serial <= 0 || sid == "" || n.runtimeTranscript(sid) != "" {
		return sid
	}
	if !h.isAgyDesktopRuntime() && !isAgyDesktopSessionID(sid) && gen == 0 {
		return sid
	}
	return runtimeextras.TrackerScopeKey(sid, h.serial, gen)
}

type toolViewOwner struct {
	sid, key string
	h        *runtimeConn
	gen      uint64
	dropOnly bool
}

func (n *Node) captureToolViewOwner(sid string) toolViewOwner {
	if sid == "" || n.runtimes == nil || n.runtimeTranscript(sid) != "" {
		return toolViewOwner{sid: sid, key: sid}
	}
	if h, gen, ok := n.runtimes.ownerConnGen(sid); ok {
		return toolViewOwner{sid: sid, key: n.runtimeTrackKey(h, gen, sid), h: h, gen: gen}
	}
	if h, gen, _, known := n.runtimes.belongsGen(sid); known {
		if h != nil {
			return toolViewOwner{sid: sid, key: n.runtimeTrackKey(h, gen, sid), h: h, gen: gen}
		}
		return toolViewOwner{sid: sid, dropOnly: true}
	}
	if isAgyDesktopSessionID(sid) {
		return toolViewOwner{sid: sid, dropOnly: true}
	}
	return toolViewOwner{sid: sid, key: sid}
}

func (n *Node) stripToolViewsForOwner(o toolViewOwner, toolName string, res *proto.ToolResult) {
	if o.dropOnly {
		if res != nil {
			res.ToolViews = nil
		}
		return
	}
	if o.h == nil {
		n.toolViews.stripResult(o.key, toolName, res)
		return
	}
	n.toolViews.stripResultOwned(o.key, o.h.serial, o.gen, toolName, res, func() bool {
		return n.runtimes != nil && n.runtimes.ownsAtGen(o.h, o.sid, o.gen)
	})
}

// runtimeHandle serves a hub call for a session a runtime lists; handled is false for methods that are not about one
// session (the node answers those itself).
func (n *Node) runtimeHandle(ctx context.Context, h *runtimeConn, method string, params json.RawMessage) (res any, err error, handled bool) {
	var p runtimeCallParams
	_ = json.Unmarshal(params, &p)
	isDesktop := isAgyDesktopSessionID(p.SessionID)
	dctx := runtimeDispatchFrom(ctx)
	expectGen, err := n.runtimes.checkDispatchCtx(h, p.SessionID, isDesktop, dctx)
	if err != nil {
		return nil, err, true
	}
	ctx = runtimeextras.PreserveRuntimeDispatchCtx(ctx, dctx, expectGen)
	curDctx := runtimeDispatchFrom(ctx)
	scopeKey := n.runtimeTrackKey(h, expectGen, p.SessionID)
	label := h.label()
	h.mu.Lock()
	caps := h.hello.Caps
	h.mu.Unlock()
	checkLive := func() error {
		if h.quarantined() {
			return runtimeextras.ErrRuntimeQuarantined(label)
		}
		_, err := n.runtimes.checkDispatchCtx(h, p.SessionID, isDesktop, curDctx)
		return err
	}
	call := func(m string, arg any) (json.RawMessage, error) {
		if err := checkLive(); err != nil {
			return nil, err
		}
		timeout := runtimeCallTimeout
		if m == "session.send" || m == proto.MethodSessionSendUnseen || m == "session.modes" {
			timeout = runtimeSendCallTimeout(h)
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var out json.RawMessage
		err := h.peer.Call(runtimeextras.PropagateRuntimeTrace(ctx), m, arg, &out)
		if err != nil && !isRPCError(err) {
			err = fmt.Errorf("%s: %w", label, err)
		}
		return out, err
	}
	// A session whose conversation is a Claude transcript here (runtimetranscript.go): its content is the node's.
	if n.runtimeTranscript(p.SessionID) != "" {
		if transcriptCalls[method] {
			return nil, nil, false // node.handle reads the transcript (n.file)
		}
		if res, err, handled := n.runtimeTranscriptCall(ctx, h, method, p, call); handled {
			return res, err, true
		}
	}
	// A session in a terminal pane (a pi in herdr, pi.go): the pane is the engine's — the screen, the keys, closing
	// it, its tab's name — and the rest is the runtime's.
	if a, inPane := n.agent(p.SessionID); inPane && a.PaneID != "" {
		switch method {
		case "session.keys", "session.screen", "session.screen.before", "terminal.watch", "terminal.unwatch", "session.close":
			return nil, nil, false
		case "session.rename":
			if p.Title == nil || strings.TrimSpace(*p.Title) == "" {
				return nil, nil, false
			}
		}
	}
	readItems := func(params any) (json.RawMessage, error) { return call("session.items", params) }
	switch method {
	case proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
		defer n.enterRuntimeForeground(h)()
		res, err := serveSessionNavigation(ctx, runtimeNavigation{node: n, read: readItems, serial: h.serial, gen: expectGen, scopeKey: scopeKey, validate: checkLive}, method, params)
		if verr := checkLive(); verr != nil {
			return nil, verr, true
		}
		return res, err, true
	case "session.items":
		if p.UserInputs {
			defer n.enterRuntimeForeground(h)()
			index, err := n.callRuntimeUserInputs(ctx, h, label, p)
			return index, err, true
		}
		out, err := n.callRuntimeSessionItems(ctx, h, label, p, params)
		if err != nil {
			return nil, err, true
		}
		return out, nil, true
	case "session.image", "session.item", "session.visualization":
		defer n.enterRuntimeForeground(h)()
		out, err := call(method, params)
		if verr := checkLive(); verr != nil {
			return nil, verr, true
		}
		if method == "session.item" && err == nil {
			out = n.toolViews.attachItemRawOwnedChecked(scopeKey, h.serial, expectGen, out, func() bool { return checkLive() == nil })
			if verr := checkLive(); verr != nil {
				return nil, verr, true
			}
		}
		return out, err, true
	case "session.watch":
		defer n.enterRuntimeForeground(h)()
		attempt := n.runtimes.watch(h, p.SessionID, p.SinceSeq, p.History, rpc.ConnContext(ctx))
		params := map[string]any{"session_id": p.SessionID, "since_seq": p.SinceSeq}
		if p.History != "" {
			params["history"] = p.History
		}
		_, err := call("session.watch", params)
		if err != nil {
			n.runtimes.watchFailed(h, p.SessionID, attempt.token)
		}
		return okResult(err), err, true
	case "session.unwatch":
		defer n.enterRuntimeForeground(h)()
		n.runtimes.unwatch(p.SessionID)
		if n.runtimes.clearLive(p.SessionID) {
			n.pushLive(p.SessionID, nil)
		}
		_, err := call("session.unwatch", map[string]any{"session_id": p.SessionID})
		return okResult(err), err, true
	case "session.send", proto.MethodSessionSendUnseen:
		if err := n.awaitStateLoaded(ctx); err != nil {
			return nil, err, true
		}
		if isGuest, _, _, _, _ := n.guestSessionInfo(p.SessionID, ""); isGuest {
			return nil, refusal(
				proto.CodeLauncherIncompatible,
				errGuestAgent.Error(),
				map[string]any{"retryable": false, "reason": "guest_direct_runtime_send_forbidden"},
			), true
		}
		if n.assistantOrigin(p.SessionID) == originInbox {
			return nil, refusal(
				proto.CodeLauncherIncompatible,
				i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
				map[string]any{"retryable": false, "reason": "inbox_direct_runtime_send_forbidden"},
			), true
		}
		n.invalidateRuntimeReadFlights(p.SessionID)
		defer n.invalidateRuntimeReadFlights(p.SessionID)
		if !caps.Send {
			return nil, errRuntimeUnsupported(label, "从手机发消息"), true
		}
		// A session that ran in the terminal engine and has stopped: resumed there, then sent to (pi.go).
		if argv := h.resumeArgv(p.SessionID); len(argv) > 0 && n.runtimeStatus(h, p.SessionID) == proto.StatusOffline {
			res, err := n.resumeInEngine(ctx, h, p.SessionID, argv, params)
			return res, err, true
		}
		orch := p.Orchestrator.Normalized()
		var opts sendOpts
		_ = json.Unmarshal(params, &opts)
		var retry *echoRecord
		var previous *sessionexec.Receipt
		if method == proto.MethodSessionSendUnseen {
			if r, ok := n.echoes.recordOwned(scopeKey, h.serial, expectGen, opts.ClientMsgID); ok && r.Line != "" && time.Since(r.SentAt) <= echoKeep {
				return map[string]any{"ok": true}, nil, true
			}
			check := n.checkEchoOwned(ctx, p.SessionID, opts.ClientMsgID, scopeKey, h.serial, expectGen)
			switch check.state {
			case proto.EchoSeen:
				return map[string]any{"ok": true}, nil, true
			case proto.EchoKnownUnseen:
				retry, previous = &check.record, check.previous
			default:
				return nil, echoUnconfirmed(), true
			}
		}
		var said json.RawMessage // what the runtime answered: it may say the message only queued behind the turn
		syntheticSegment := isSyntheticSegmentMsgID(opts.ClientMsgID)
		sendCloseGen := h.closeGenOf(p.SessionID)
		err := n.execution().Deliveries().OnceReplacing(opts.ClientMsgID, previous, func() error {
			release, err := n.inputTurn(ctx, p.SessionID)
			if err != nil {
				if retry != nil {
					return echoUnconfirmed()
				}
				return err
			}
			defer release()
			sendFn := func() error {
				if h.closeGenOf(p.SessionID) != sendCloseGen {
					return refusal("cancelled", "session was closed before send", nil)
				}
				if orch != nil {
					if h.agent() != agyAgent {
						return refusal("unsupported", errRuntimeUnsupported(label, "Orchestrator").Error(), nil)
					}
					if err := runtimeextras.ValidateRuntimeOrchestratorModel(p.Model, orch, refusal); err != nil {
						return err
					}
					if p.Model != "" && !caps.Model {
						return refusal(proto.CodeOrchestratorOverrideUnsupported, "This runtime cannot select the requested Orchestrator model", map[string]any{"retryable": false})
					}
				}
				if err := n.a2aSendReady(ctx, p.SessionID); err != nil {
					return err
				}
				if h.agent() == agyAgent {
					if err := n.agyIdleCompactBeforeInput(ctx, h, p.SessionID, p.Text, p.Images, false, true); err != nil {
						return err
					}
				}
				enforceRO := h.agent() == agyAgent && n.isDispatchReadonly(p.SessionID)
				rowPerm, savedMode := "", ""
				if !enforceRO && p.PermissionMode == "" && h.agent() == agyAgent && !n.runtimeAssistant(p.SessionID) {
					rowPerm, savedMode = n.runtimePermissionMode(h, p.SessionID), n.agyRuntimeMode(p.SessionID)
				}
				input, err := runtimeextras.BuildRuntimeSendBase(p.SessionID, p.Text, p.Model, p.PermissionMode, p.Images, opts.ClientMsgID, syntheticSegment, h.agent() == agyAgent, caps.Model, enforceRO, n.runtimeAssistant(p.SessionID), rowPerm, savedMode, func() error { return runtimeModesUnsupported(ctx) })
				if err != nil {
					return err
				}
				if orch != nil {
					input["orchestrator"] = orch
				}
				launcher := ""
				if n.state != nil {
					if st, ok := n.state.get(p.SessionID); ok {
						launcher = st.Launcher
					}
				}
				if err := n.applyAgySessionParams(ctx, h, p.SessionID, launcher, input, enforceRO, !n.runtimeAssistant(p.SessionID)); err != nil {
					return err
				}
				if h.agent() == cursorAgent && n.state != nil {
					row, hasRow := h.row(p.SessionID)
					if !hasRow || strings.TrimSpace(row.Model) == "" {
						if st, ok := n.state.get(p.SessionID); ok && strings.TrimSpace(st.Model) != "" {
							input["fallback_model"] = strings.TrimSpace(st.Model)
							if eff := strings.TrimSpace(st.ModelEffort); eff != "" {
								input["fallback_effort"] = eff
							}
						}
					}
				}
				if p.A2AWakeOnSend {
					input["a2a_wake_on_send"] = true
				}
				if opts.Steer {
					if err := checkLive(); err != nil {
						return err
					}
					native, err := n.steerRuntime(ctx, h, p.SessionID, false)
					if err != nil {
						return err
					}
					if native {
						input["steer"] = true
					}
				}
				if h.agent() == agyAgent && p.SessionID != "" && !n.isAssistantSession(p.SessionID) {
					n.prewarmMCPDiscovery(p.SessionID, false)
				}
				if err := admissionFrom(ctx).Check(); err != nil {
					return err
				}
				if h.closeGenOf(p.SessionID) != sendCloseGen {
					return refusal("cancelled", "session was closed before send", nil)
				}
				sentAt := time.Now()
				n.ttft.armOwned(scopeKey, h.serial, expectGen, sentAt, "")
				finishAgy := n.runtimes.agyWorkBegin(h, method, p.SessionID)
				out, err := call(method, input)
				finishAgy(err, false)
				if err = runtimeextras.NormalizeAgyPreExecError(h.agent() == agyAgent, err, runtimeextras.PickLauncher(n.ownLauncher(p.SessionID))); err != nil {
					n.logRuntimeSendErr(h, method, p.SessionID, err)
				}
				said = out
				if err == nil && admissionFrom(ctx).Check() == nil {
					if n.runtimes.clearCloseStateAtGen(h, p.SessionID, expectGen, true, sendCloseGen) &&
						(h.agent() == agyAgent || h.isAgyDesktopRuntime()) && n.clearAgyStopped(p.SessionID, sentAt) {
						n.publishSessionsSoon()
					}
				}
				if (err != nil && !maybeDelivered(err)) || (err == nil && runtimeAnswerFlag(out, "queued")) {
					n.ttft.disarmOwned(scopeKey, h.serial, expectGen, sentAt)
				}
				return err
			}
			if syntheticSegment && retry == nil {
				err := sendFn()
				if err == nil {
					n.recordSegmentInput(p.SessionID, opts.ClientMsgID)
				}
				return err
			}
			var after echoAfter
			if opts.ClientMsgID != "" {
				after = echoAfter{seq: n.runtimes.lastPushed(p.SessionID), in: echoInRuntime}
				if n.runtimeTranscript(p.SessionID) != "" { // its items are the transcript's: its copy comes after its end
					after = n.echoBase(p.SessionID)
				}
			}
			if retry != nil {
				// The turn may have changed while waiting for prior input.
				check := n.readEchoOwned(ctx, p.SessionID, opts.ClientMsgID, scopeKey, h.serial, expectGen)
				if check.state == proto.EchoSeen {
					return nil
				}
				if check.state != proto.EchoKnownUnseen || !check.record.SentAt.Equal(retry.SentAt) {
					return echoUnconfirmed()
				}
				retry, after = &check.record, check.after
			}
			return n.sendWithEchoKeyOwned(scopeKey, h.serial, expectGen, p.SessionID, opts.ClientMsgID, p.Text, len(p.Images), after, p.MessageSource, retry, sendFn)
		})
		if rpcCode(err) == runtimeHandover && ctx.Value(handingOver{}) == nil {
			res, err := n.handOver(ctx, h, p.SessionID, params)
			return res, err, true
		}
		return withFlag(okResult(err), said, "queued"), err, true
	case "session.interrupt":
		if !caps.Interrupt {
			return nil, errRuntimeUnsupported(label, "中断"), true
		}
		// A runtime that waited for the turn to end says so (settled); one that only asked it to stop does not.
		settled, err := n.interruptRuntimeTurn(ctx, h, p.SessionID, p.Interactive)
		return nodekit.InterruptAnswer(err, settled), err, true
	case "session.close":
		if !caps.Close {
			return nil, errRuntimeUnsupported(label, "从手机关闭"), true
		}
		if p.Force && (n.runtimeAssistant(p.SessionID) || n.runtimeStatus(h, p.SessionID) != proto.StatusBlocked) {
			return nil, refusal("agent_busy", "the Agent is no longer waiting for confirmation", nil), true
		}
		closeParams := runtimeextras.RuntimeCloseParams(p.SessionID, p.Force, p.IdleRetire, ctx.Value(runtimeRetireCloseKey{}) != nil, p.ExpectedRev, p.ExpectedUpdatedAt, p.InteractionID, p.InteractionIDs)
		finishAgy := n.runtimes.agyWorkBegin(h, method, p.SessionID)
		closeOut, err := call("session.close", closeParams)
		finishAgy(err, true)
		if err == nil {
			if !n.runtimes.markClosedAtGen(h, p.SessionID, expectGen, true) {
				code := "runtime_away"
				if ctx.Value(runtimeRetireCloseKey{}) != nil {
					code = notRetirable
				}
				return nil, failure(code, "runtime profile changed before close completed", nil), true
			}
			n.runtimes.clearAttestedWorker(h, p.SessionID)
			if gp := n.existingGates(); gp != nil {
				gp.releaseSession(p.SessionID)
			}
			if ctx.Value(runtimeRetireCloseKey{}) == nil {
				_ = n.runtimeStopCause(ctx, h, p.SessionID, proto.StopUser, false)
			}
			n.publishSessionsSoon()
			if tok := runtimeextras.RetirementTokenFromClose(closeOut); tok != "" {
				return map[string]any{"ok": true, "retirement_token": tok}, nil, true
			}
		}
		return okResult(err), err, true
	case "session.archive", "session.archive_guarded", "session.unarchive":
		// Its own archive (archive.go): one that has none keeps the archive Persona's alone.
		if !caps.Archive || strings.Contains(p.SessionID, subagentSep) {
			return archiveUnsupported(label + " has no archive the node can drive"), nil, true
		}
		if method == "session.archive_guarded" && strings.TrimSpace(p.RetirementToken) == "" {
			return nil, refusal("bad_request", "retirement_token is required", nil), true
		}
		if method == "session.archive" || method == "session.archive_guarded" {
			release, err := n.inputTurn(ctx, p.SessionID)
			if err != nil {
				return nil, err, true
			}
			defer release()
		}
		if _, err := call(method, runtimeextras.ArchiveCallParams(p.SessionID, p.RetirementToken)); err != nil {
			if rpcCode(err) == "unsupported" || strings.HasPrefix(err.Error(), "unknown method") {
				return archiveUnsupported(err.Error()), nil, true
			}
			return nil, err, true
		}
		if method == "session.archive" || method == "session.archive_guarded" {
			if n.runtimes.markArchivedAtGen(h, p.SessionID, expectGen, true) {
				n.publishSessionsSoon()
			}
		}
		return nativeArchiveResult{Native: nativeArchiveDone, Via: "runtime"}, nil, true
	case "session.seen":
		// Only a runtime with an unread mark of its own is told (caps.seen); for any other there is nothing to clear.
		if !caps.Seen || strings.Contains(p.SessionID, subagentSep) {
			return okResult(nil), nil, true
		}
		_, err := call("session.seen", map[string]any{"session_id": p.SessionID})
		return okResult(err), err, true
	case "session.rename":
		if p.Title == nil {
			return okResult(nil), nil, true // a tab name: these sessions have no tab
		}
		nextTitle := strings.Join(strings.Fields(*p.Title), " ")
		if nextTitle == "" {
			return okResult(nil), nil, true
		}
		if !caps.Rename {
			return nil, errRuntimeUnsupported(label, "改名"), true
		}
		_, err := call("session.rename", map[string]any{"session_id": p.SessionID, "title": nextTitle})
		if err == nil {
			if n.runtimes.setSessionManualTitleAtGen(h, p.SessionID, expectGen, true, nextTitle) {
				n.publishSessionsSoon()
			}
		}
		return okResult(err), err, true
	case "session.screen":
		status := proto.StatusUnknown
		if row, ok := h.row(p.SessionID); ok {
			status = n.agyRuntimeReadRow(h, row).Status
		}
		return map[string]any{"text": "", "status": status}, nil, true
	case proto.MethodSessionSwarm:
		res, err := n.runtimeSessionSwarm(ctx, h, p.SessionID, params)
		return res, err, true
	case "session.info":
		stopCause := n.effectiveStopCause(p.SessionID)
		if cause, ok := h.stopCause(p.SessionID); ok {
			stopCause = cause
		}
		var row *proto.Session
		var mode string
		for _, s := range h.sessionsCopy() {
			if s.SessionID == p.SessionID {
				s = n.agyRuntimeReadRow(h, s)
				mode = s.PermissionMode
				if h.agent() == agyAgent && !n.runtimeAssistant(p.SessionID) {
					mode = agyShownMode(mode, n.agyRuntimeMode(p.SessionID))
				}
				if h.agent() == agyAgent {
					n.resolveAgyContextWindow(&s)
				}
				row = &s
			}
		}
		var workers any
		var summary *proto.SwarmSummary
		var hasWorkers bool
		if conv, _, ok := n.agyRuntimeConversation(h, p.SessionID); ok {
			w, sum := n.agySwarmInfoFor(n.agyRootForRuntime(h, conv), conv)
			workers, hasWorkers, summary = w, len(w) > 0, sum
		}
		return runtimeextras.BuildRuntimeSessionInfo(p.SessionID, h.agent(), stopCause, row, mode, h.agent() == agyAgent, workers, hasWorkers, summary), nil, true
	case "session.keys", "session.screen.before", "terminal.watch":
		return nil, errRuntimeUnsupported(label, "终端"), true
	case "terminal.unwatch":
		return okResult(nil), nil, true
	case "session.modes":
		if err := runtimeextras.ValidateRuntimeModesCaps(caps.Modes, caps.Model, label, h.agent(), agyAgent, subagentSep, p.SessionID, p.Model, p.PermissionMode, p.Effort, p.Orchestrator, validModes,
			func() error { return errRuntimeUnsupported(label, "这个操作") }, errRuntimeUnsupported,
			func() error { return runtimeModesUnsupported(ctx) }, refusal); err != nil {
			return nil, err, true
		}
		if err := n.awaitStateLoaded(ctx); err != nil {
			return nil, err, true
		}
		isGuest, isRoom, guestKind, guestTools, guestCwd := n.guestSessionInfo(p.SessionID, "")
		isInbox := n.assistantOrigin(p.SessionID) == originInbox && !isGuest
		if err := runtimeextras.ValidateRuntimeModesOrigin(p.Model, p.PermissionMode, p.Orchestrator, isGuest, isInbox); err != nil {
			return nil, err, true
		}
		sendMode := p.PermissionMode
		if isGuest {
			sendMode = proto.ModeDefault
		}
		var st sessionState
		if n.state != nil {
			st, _ = n.state.get(p.SessionID)
		}
		sendModel, sendEffort := p.Model, p.Effort
		if h.agent() == agyAgent && sendModel != "" && sendEffort != "" {
			sendModel, sendEffort = n.agyRuntimeModelEffort(st.Launcher, sendModel, sendEffort)
		}
		modeParams := map[string]any{"session_id": p.SessionID, "permission_mode": sendMode, "effort": sendEffort, "model": sendModel}
		if runtimeextras.CancelsQueuedModel(params) {
			modeParams["cancel_queued_model"] = true
		}
		if orch := p.Orchestrator.Normalized(); orch != nil {
			modeParams["orchestrator"] = orch
		}
		if isGuest {
			if !n.runtimeSupportsGuest(h) {
				return nil, errGuestAgent, true
			}
			if err := n.validateGuestRuntimePolicy(isRoom, guestKind, guestTools, guestCwd); err != nil {
				return nil, err, true
			}
			guestKind = guestRuntimeKind(guestKind)
		}
		if isInbox && !n.runtimeSupportsInbox(h) {
			return nil, refusal(
				proto.CodeLauncherIncompatible,
				i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
				map[string]any{"retryable": false, "reason": "inbox_launcher_unsupported"},
			), true
		}
		if h.agent() == agyAgent && n.isDispatchReadonly(p.SessionID) && p.PermissionMode != "" {
			return nil, runtimeModesUnsupported(ctx), true
		}
		if err := n.applyAgySessionParams(ctx, h, p.SessionID, st.Launcher, modeParams, false, true); err != nil {
			return nil, err, true
		}
		if h.agent() == agyAgent && st.IsMain && st.RuntimeAssistant && !isInbox && !isGuest {
			if err := n.applyRuntimeWriteProfile(ctx, h, p.SessionID, "", st, modeParams); err != nil {
				return nil, err, true
			}
		}
		if isInbox {
			cwd := n.runtimeAssistantCwd(p.SessionID, "", st)
			modeToken := randHex(16)
			pendingOrigin := n.runtimes.beginOriginStart(h, modeToken, originInbox, st.Launcher, cwd, p.SessionID)
			defer n.runtimes.abortOriginStart(pendingOrigin)
			modeParams["assistant"] = true
			modeParams["origin"] = originInbox
			modeParams["origin_token"] = modeToken
			modeParams["inbox_policy"] = n.inboxRuntimePolicy(cwd)
		}
		var pendingGuest *pendingGuestStart
		if isGuest {
			modeGuestToken := randHex(16)
			pendingGuest = n.runtimes.beginGuestStart(h, modeGuestToken, guestKind, guestTools, st.Launcher, guestCwd, st.GuestRoomID, p.SessionID)
			defer n.runtimes.abortGuestStart(pendingGuest)
			modeParams["assistant"] = true
			if env := n.guestEnvForRuntime(h); env != nil {
				modeParams["env"] = env
			}
			modeParams["guest_policy"] = guestRuntimePolicy{
				Kind:              guestKind,
				Tools:             slices.Clone(guestTools),
				Cwd:               guestCwd,
				StripBuiltinTools: true,
				IsolateOwnerSetup: true,
			}
			modeParams["guest_token"] = modeGuestToken
		}
		out, err := call("session.modes", modeParams)
		if isGuest && err != nil {
			if attestedID, ok := n.runtimes.abortGuestStartIfUnattested(pendingGuest); ok && attestedID != "" {
				n.closeUnattestedRuntimeSession(ctx, h, attestedID)
			}
		}
		resMode, resModel, resEffort := runtimeextras.DecodeRuntimeModesResponse(out, err)
		if err != nil && !isInbox && !isGuest && (h.agent() == agyAgent || h.agent() == cursorAgent) && p.PermissionMode == "auto" && runtimeextras.IsRuntimeAutoModeUnavailableErr(h.agent(), cursorAgent, err) {
			fallbackParams := maps.Clone(modeParams)
			fallbackParams["permission_mode"] = proto.ModeBypass
			out, err = call("session.modes", fallbackParams)
			if err == nil {
				resMode = proto.ModeBypass
			}
		}
		if err == nil && isGuest && resMode != "" && resMode != proto.ModeDefault {
			n.state.revokeGuest(p.SessionID, guestKind)
			n.closeUnattestedRuntimeSession(ctx, h, p.SessionID)
			return nil, errors.New("guest runtime session escalated permission mode"), true
		}
		effectiveMode := resMode
		if err == nil && (h.agent() == agyAgent || h.agent() == cursorAgent) && p.PermissionMode != "" {
			if h.agent() == agyAgent {
				h.clearPendingPlanMode(p.SessionID)
			}
			var degraded bool
			effectiveMode, degraded = runtimeextras.RuntimeEffectiveMode(p.PermissionMode, resMode, isInbox, isGuest, permissionModes)
			n.setAutoDegraded(p.SessionID, degraded)
			if n.state != nil {
				n.state.update(p.SessionID, func(st *sessionState) bool {
					if st.AppMode == effectiveMode && st.AutoDegraded == degraded {
						return false
					}
					st.AppMode = effectiveMode
					st.AutoDegraded = degraded
					return true
				})
			}
		}
		if err == nil && h.agent() == cursorAgent && (p.Model != "" || p.Effort != "") && n.state != nil {
			effModel, effEffort := strings.TrimSpace(resModel), strings.TrimSpace(resEffort)
			if effModel != "" || effEffort != "" {
				n.state.update(p.SessionID, func(st *sessionState) bool {
					changed := (effModel != "" && st.Model != effModel) || st.ModelEffort != effEffort
					if effModel != "" {
						st.Model = effModel
					}
					st.ModelEffort = effEffort
					return changed
				})
			}
		}
		if err != nil {
			return nil, err, true
		}
		return runtimeextras.RuntimeModesResult(out, p.PermissionMode, effectiveMode), nil, true
	case "session.queue.edit":
		if !caps.QueueEdit || strings.Contains(p.SessionID, subagentSep) {
			return nil, errRuntimeUnsupported(label, "这个操作"), true
		}
		editParams, err := runtimeextras.SessionQueueEditParams(p.SessionID, params)
		if err != nil {
			return nil, err, true
		}
		n.invalidateRuntimeReadFlights(p.SessionID)
		defer n.invalidateRuntimeReadFlights(p.SessionID)
		out, err := call(method, editParams)
		return out, err, true
	case "session.queue.send_now":
		if !caps.QueueSendNow || strings.Contains(p.SessionID, subagentSep) {
			return nil, errRuntimeUnsupported(label, "这个操作"), true
		}
		n.invalidateRuntimeReadFlights(p.SessionID)
		defer n.invalidateRuntimeReadFlights(p.SessionID)
		sendNowParams := map[string]any{"session_id": p.SessionID, "stop_background": p.StopBackground}
		if h.agent() == agyAgent && n.state != nil {
			if st, ok := n.state.get(p.SessionID); ok && st.IsMain && st.RuntimeAssistant && st.Origin != originInbox && st.Guest == nil {
				if err := n.applyRuntimeWriteProfile(ctx, h, p.SessionID, "", st, sendNowParams); err != nil {
					return nil, err, true
				}
			}
		}
		sentAt := time.Now()
		finishAgy := n.runtimes.agyWorkBegin(h, method, p.SessionID)
		_, err := call(method, sendNowParams)
		finishAgy(err, false)
		if err != nil {
			return nil, n.runtimeBackgroundRefusal(ctx, p.SessionID, err), true
		}
		if h.agent() == agyAgent && n.clearAgyStopped(p.SessionID, sentAt) {
			n.publishSessionsSoon()
		}
		return map[string]any{"sent": true}, nil, true
	}
	return nil, nil, false
}

// agyRuntimeMode returns the persisted permission mode for a Persona-started non-assistant agy companion session, or ""
// when none was recorded (settings-derived or externally started sessions).
func (n *Node) agyRuntimeMode(id string) string {
	if n.state == nil || id == "" {
		return ""
	}
	st, ok := n.state.get(id)
	if !ok || st.AppMode == "" {
		return ""
	}
	return st.AppMode
}

func agyLiveAutoFallback(rowMode, savedMode string) bool {
	return runtimeextras.AgyLiveAutoFallback(rowMode, savedMode)
}
func agyShownMode(rowMode, savedMode string) string {
	return runtimeextras.AgyShownMode(rowMode, savedMode)
}
func agySendMode(rowMode, savedMode string) string {
	return runtimeextras.AgySendMode(rowMode, savedMode)
}

func (n *Node) runtimePermissionMode(h *runtimeConn, id string) string {
	if h == nil {
		return ""
	}
	return runtimeextras.SessionPermissionMode(h.sessionsCopy(), id)
}

func (n *Node) runtimeStatus(h *runtimeConn, id string) string {
	return runtimeextras.SessionStatus(h.sessionsCopy(), id)
}

// runtimeHandover is the code of a send a runtime hands over instead of taking (it lists the session from disk, and
// has asked the program that runs it to start): handOver delivers it to the runtime that takes the session.
const runtimeHandover = "handover"

// runtimeHandoverWait bounds the wait for the runtime that takes a handed-over session.
var runtimeHandoverWait = 45 * time.Second

// handingOver marks the context of a send handOver forwards: the runtime it reaches cannot hand it over again.
type handingOver struct{}

// handOver delivers a send that from (the session's owner) handed over: to the connection that lists the session as
// running once one does (prefer_running), or to the first other runtime that answers for it (an older session it
// does not list; the claim path of runtimeFor), whichever comes first within runtimeHandoverWait. Nothing is sent
// when none does.
func (n *Node) handOver(ctx context.Context, from *runtimeConn, id string, params json.RawMessage) (any, error) {
	ctx = context.WithValue(ctx, handingOver{}, true)
	isDesktop := isAgyDesktopSessionID(id)
	deadline := time.Now().Add(runtimeHandoverWait)
	var asked time.Time
	for {
		if r, owner, toGen, ok := n.runtimes.rowOfGen(id); ok && owner != from && runtimereg.LiveSessionRow(r) && !owner.closedOnGen(id, toGen) {
			hctx := runtimeextras.WithRuntimeLiveHandoverCtx(ctx, toGen)
			if isDesktop {
				validGen, memRev, err := n.validateDesktopTarget(ctx, id, owner, toGen, true, false, true, true)
				if err != nil {
					return nil, err
				}
				hctx = runtimeextras.WithRuntimeDesktopLiveHandoverCtx(ctx, validGen, memRev)
			}
			res, err, _ := n.runtimeHandle(hctx, owner, "session.send", params)
			return res, err
		}
		if time.Since(asked) > 2*time.Second {
			asked = time.Now()
			for _, p := range n.runtimes.readyPeers() {
				if p.c == from || p.c.quarantined() || (isDesktop && !p.c.isAgyDesktopRuntime()) || p.c.hasRowOrClosed(id) {
					continue
				}
				cctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
				err := p.c.peer.Call(cctx, "session.items", map[string]any{"session_id": id, "limit": 1}, nil)
				cancel()
				if hasSession(err) {
					if memRev, cerr := n.runtimes.claimHandoverAtGen(p.c, from, id, isDesktop, p.gen); cerr == nil {
						hctx := runtimeextras.WithRuntimeHistoricalHandoverCtx(ctx, p.gen, from)
						if isDesktop {
							hctx = runtimeextras.WithRuntimeDesktopHistoricalHandoverCtx(ctx, p.gen, from, memRev)
						}
						res, err, _ := n.runtimeHandle(hctx, p.c, "session.send", params)
						return res, err
					}
				}
			}
		}
		if time.Now().After(deadline) {
			return nil, refusal("not_running", fmt.Sprintf("%s 把这个会话交给运行它的程序，%d 秒内没等到它接手，这次没有发送。",
				from.label(), int(runtimeHandoverWait.Seconds())), nil)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func rpcCode(err error) string                { return runtimeextras.RPCCode(err) }
func okResult(err error) any                  { return runtimeextras.OKResult(err) }
func isRPCError(err error) bool               { return runtimeextras.IsRPCError(err) }
func unexpectedRuntimeSendErr(err error) bool { return runtimeextras.UnexpectedRuntimeSendErr(err) }
func withFlag(res any, answer json.RawMessage, flag string) any {
	return runtimeextras.WithFlag(res, answer, flag)
}
func runtimeAnswerFlag(answer json.RawMessage, flag string) bool {
	return runtimeextras.RuntimeAnswerFlag(answer, flag)
}

func (n *Node) logRuntimeSendErr(h *runtimeConn, method, sessionID string, err error) {
	if h == nil || !unexpectedRuntimeSendErr(err) {
		return
	}
	msg := textfmt.Clip(textfmt.OneLine(redactSecrets(err.Error())), 400)
	n.logf("runtime %s %s failed (session=%s): %s", h.id(), method, sessionID, msg)
}

type runtimeItemsFlightKey struct {
	conn       *runtimeConn
	profileGen uint64
	leased     bool
	sessionID  string
	normParams string
}

type runtimeItemsFlightGroup struct {
	fg transcriptindex.FlightGroup[runtimeItemsFlightKey, json.RawMessage]
}

func normalizeSessionItemsKey(conn *runtimeConn, sessionID string, params json.RawMessage) (runtimeItemsFlightKey, bool) {
	if conn == nil || sessionID == "" {
		return runtimeItemsFlightKey{}, false
	}
	canonical, ok := transcriptindex.NormalizeJSONParams(params)
	if !ok {
		return runtimeItemsFlightKey{}, false
	}
	return runtimeItemsFlightKey{conn: conn, sessionID: sessionID, normParams: canonical}, true
}

func (n *Node) invalidateRuntimeReadFlights(sessionID string) {
	if n == nil || sessionID == "" {
		return
	}
	n.runtimeItemsFlights.invalidate(sessionID)
	n.runtimeUserInputsFlights.invalidate(sessionID)
}

func (n *Node) invalidateRuntimeConnFlights(conn *runtimeConn) {
	if n == nil || conn == nil {
		return
	}
	n.runtimeItemsFlights.invalidateConn(conn)
	n.runtimeUserInputsFlights.invalidateConn(conn)
	n.purgeRuntimeTrackers(conn, conn.currentProfileGen())
}

func (n *Node) purgeRuntimeTrackers(conn *runtimeConn, minGen uint64) {
	if n == nil || conn == nil || conn.serial <= 0 {
		return
	}
	n.echoes.purgeConn(conn.serial, minGen)
	n.toolViews.purgeConn(conn.serial, minGen)
	n.ttft.purgeConn(conn.serial, minGen)
}

func (g *runtimeItemsFlightGroup) invalidate(sessionID string) {
	if g != nil && sessionID != "" {
		g.fg.Invalidate(func(k runtimeItemsFlightKey) bool { return k.sessionID == sessionID })
	}
}

func (g *runtimeItemsFlightGroup) invalidateConn(conn *runtimeConn) {
	if g != nil && conn != nil {
		g.fg.InvalidateCancel(func(k runtimeItemsFlightKey) bool { return k.conn == conn })
	}
}

func (g *runtimeItemsFlightGroup) do(ctx context.Context, key runtimeItemsFlightKey, fn func(context.Context) (json.RawMessage, error)) (json.RawMessage, error) {
	return g.fg.Do(ctx, key, runtimeCallTimeout, func(b json.RawMessage) json.RawMessage { return bytes.Clone(b) }, fn)
}

func (n *Node) callRuntimeSessionItems(ctx context.Context, h *runtimeConn, label string, p runtimeCallParams, params json.RawMessage) (json.RawMessage, error) {
	if h.quarantined() {
		return nil, runtimeextras.ErrRuntimeQuarantined(label)
	}
	isDesktop := isAgyDesktopSessionID(p.SessionID)
	dctx := runtimeDispatchFrom(ctx)
	expectGen, err := n.runtimes.checkDispatchCtx(h, p.SessionID, isDesktop, dctx)
	if err != nil {
		return nil, err
	}
	curDctx := runtimeextras.RuntimeDispatchFrom(runtimeextras.PreserveRuntimeDispatchCtx(ctx, dctx, expectGen))
	scopeKey := n.runtimeTrackKey(h, expectGen, p.SessionID)
	backfill := isRuntimeBackfillItems(p)
	if !backfill && !isRuntimeGenerationProbe(p) {
		defer n.enterRuntimeForeground(h)()
	}
	stillValid := func(c context.Context) error {
		if err := c.Err(); err != nil {
			return err
		}
		if h.quarantined() {
			return runtimeextras.ErrRuntimeQuarantined(label)
		}
		_, err := n.runtimes.checkDispatchCtx(h, p.SessionID, isDesktop, curDctx)
		return err
	}
	run := func(callCtx context.Context) (json.RawMessage, error) {
		if backfill {
			release, err := n.acquireRuntimeBackfill(callCtx, h)
			if err != nil {
				return nil, err
			}
			defer release()
		}
		if err := stillValid(callCtx); err != nil {
			return nil, err
		}
		var out json.RawMessage
		err := h.peer.Call(callCtx, "session.items", params, &out)
		if err != nil {
			if !isRPCError(err) {
				err = fmt.Errorf("%s: %w", label, err)
			}
			return nil, err
		}
		if err := stillValid(callCtx); err != nil {
			return nil, err
		}
		processed := n.processRuntimeItemsPayloadOwned(h.serial, expectGen, scopeKey, out, p, func() bool { return stillValid(callCtx) == nil })
		if err := stillValid(callCtx); err != nil {
			return nil, err
		}
		return processed, nil
	}
	finalize := func(res json.RawMessage, err error) (json.RawMessage, error) {
		if verr := stillValid(ctx); verr != nil {
			return nil, verr
		}
		if err != nil && ctx.Err() == nil && errors.Is(err, context.Canceled) {
			return nil, n.runtimeAway(ctx, label)
		}
		return res, err
	}
	key, ok := normalizeSessionItemsKey(h, p.SessionID, params)
	if !ok {
		callCtx, cancel := context.WithTimeout(ctx, runtimeCallTimeout)
		defer cancel()
		return finalize(run(callCtx))
	}
	key.profileGen, key.leased = expectGen, curDctx.Leased()
	return finalize(n.runtimeItemsFlights.do(ctx, key, run))
}

func (n *Node) processRuntimeItemsPayload(sessionID string, raw json.RawMessage, p runtimeCallParams) json.RawMessage {
	return n.processRuntimeItemsPayloadOwned(0, 0, sessionID, raw, p, nil)
}

func (n *Node) processRuntimeItemsPayloadOwned(serial int, gen uint64, scopeKey string, raw json.RawMessage, p runtimeCallParams, allowMutate func() bool) json.RawMessage {
	allowBind := p.BeforeSeq == 0 && p.ThroughSeq == 0
	return runtimeextras.ProcessRuntimeItemsPayload(raw, n.echoes.knownOwned(scopeKey, serial, gen), n.toolViews.mayAttachRawOwned(scopeKey, serial, gen, raw, allowBind),
		n.ttft.mayAnnotateRawOwned(scopeKey, serial, gen, raw), p.FoldWork && p.AfterSeq == nil && p.ThroughSeq <= 0, p.BeforeSeq, allowMutate,
		func(items []proto.Item) ([]proto.Item, bool) {
			return n.echoedRuntimeItemsOwned(scopeKey, serial, gen, items, allowMutate)
		},
		func(items []proto.Item) bool {
			return n.toolViews.attachWithUsesOwnedIf(scopeKey, serial, gen, items, allowBind, nil, allowMutate)
		},
		func(items []proto.Item) bool {
			return n.ttft.annotateOwnedIf(scopeKey, serial, gen, items, allowBind, allowMutate)
		}, markTextLang)
}
