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
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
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
// refused (errRuntimeAway): it is not a Claude session to resume in a terminal. Only its content is read meanwhile
// when its conversation is a Claude transcript here (runtimeaway.go).
//
// A session none of them has, whose id is one a runtime gives its own sessions ("<runtime id>-…": Paseo's
// paseo-<agent id>), is refused with that runtime's not-found when it says it does not have it (an agent of another
// provider archived or deleted in Paseo, opened from an old link): the node has nothing of it either, and answered with
// its own transcript lookup's failure, a 502 the apps showed as the computer failing (#8131).
func (n *Node) runtimeFor(ctx context.Context, method, id string) (*runtimeConn, error) {
	if id == "" || !strings.HasPrefix(method, "session.") || method == "session.start" {
		return nil, nil
	}
	h, label, known := n.runtimes.belongs(id)
	if h != nil {
		return h, nil
	}
	if known {
		// An omp whose extension left with it (omp exited): a stopped session the node answers from its file and a
		// message resumes (ompcalls.go), not a runtime that is away.
		if n.ompStopped(method, id) {
			return nil, nil
		}
		// A Cursor CLI conversation the companion listed before it stopped: the node reads it from disk.
		if n.cursorStored(method, id) {
			return nil, nil
		}
		if awayReads[method] && n.runtimeTranscript(id) != "" {
			return nil, nil // the node reads the transcript (n.file), as it does while the runtime lists the session
		}
		if method == proto.MethodSessionSwarm && n.hasLocalAgyConversation(id) {
			return nil, nil
		}
		if claimMethods[method] || method == "session.rename" || method == "session.close" || method == "session.rewind" || method == "session.archive" || method == "session.unarchive" ||
			method == "session.queue.edit" || method == "session.queue.send_now" {
			return nil, errRuntimeAway(label)
		}
		return nil, nil // unwatching and the like: nothing to refuse
	}
	if !claimMethods[method] || !runtimeIDRe.MatchString(id) {
		return nil, nil
	}
	conns := n.runtimes.askable(id)
	if len(conns) == 0 {
		// Asked lately: what the runtime whose id it is said then, unless this machine has the session by now.
		if gone := n.runtimes.goneOf(id); gone != nil && !n.hasOwnSession(id) {
			return nil, n.runtimeGoneErr(id, gone)
		}
		if rt, starting := n.companionStarting(id); starting {
			return nil, errRuntimeAway(rt)
		}
		return nil, nil
	}
	if n.hasOwnSession(id) {
		return nil, nil
	}
	var gone error
	for _, c := range conns {
		cctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		err := c.peer.Call(cctx, "session.items", map[string]any{"session_id": id, "limit": 1}, &page)
		cancel()
		if hasSession(err) {
			n.runtimes.claim(c, id)
			return c, nil
		}
		if rpcCode(err) == codeNotFound && c.ownsSessionPrefix(id) {
			gone = err
		}
	}
	if gone == nil {
		// The runtimes asked are others; the session's own companion has not connected yet. Nothing is remembered as
		// unclaimed, so it is asked once it has.
		if rt, starting := n.companionStarting(id); starting {
			return nil, errRuntimeAway(rt)
		}
	}
	n.runtimes.unclaim(id, gone)
	return nil, n.runtimeGoneErr(id, gone)
}

// companionStarting: id is a built-in companion's session ("agy-…") whose companion is not connected to this node
// and that this machine has nothing else of. Right after the node starts, the companion takes a moment to dial the
// runtime socket; until it has, a call about its session is refused as away (retryable) rather than answered from
// the node's own files as a session that does not exist, or as history that is gone (#19728).
func (n *Node) companionStarting(id string) (string, bool) {
	rt, ok := n.pendingAutoCompanionRuntime(id)
	if !ok || n.runtimes.connected(rt) || n.hasOwnSession(id) {
		return "", false
	}
	return rt, true
}

// runtimeGoneErr marks an owning-prefix runtime's not_found error with confirmed_missing=true when this node also sees
// no local terminal pane, presence lock, or active start holding the session. Existing message and data fields are kept
// untouched; any live or uncertain local ownership leaves the plain not_found error so callers stay fail-closed.
func (n *Node) runtimeGoneErr(id string, err error) error {
	if err == nil {
		return nil
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeNotFound {
		return err
	}
	if n.runtimeSessionLocallyHeld(id) {
		return err
	}
	out := *re
	fields := map[string]any{}
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &fields) != nil {
		return err
	}
	fields["confirmed_missing"] = true
	if raw, merr := json.Marshal(fields); merr == nil {
		out.Data = raw
	}
	return &out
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
func hasSession(err error) bool {
	return err == nil || rpcCode(err) == proto.CodeNotLoaded
}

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

// errRuntimeAway: a session of a runtime that is not connected (its app is closed, the plugin is off). Nothing was
// sent; the hub may let the app send it again.
func errRuntimeAway(label string) error {
	return &rpc.Error{Message: fmt.Sprintf("%s 没有连上这台电脑的 Persona（%s 没在运行，或插件没装好），没有发出去", label, label),
		Code: "runtime_away", Data: json.RawMessage(`{"delivered":"none"}`)}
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

// runtimeCallParams are the parameters of a hub call about a runtime's session that the node looks at.
type runtimeCallParams struct {
	MessageSource     *proto.MessageSource      `json:"message_source"`
	A2AWakeOnSend     bool                      `json:"a2a_wake_on_send"`
	Force             bool                      `json:"force"`
	Interactive       bool                      `json:"interactive"` // a person pressed Stop: the runtime may acknowledge before the turn ends
	SessionID         string                    `json:"session_id"`
	StopBackground    bool                      `json:"stop_background"` // session.queue.send_now: stop background work and send (#32474)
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
}

// runtimeHandle serves a hub call for a session a runtime lists; handled is false for methods that are not about one
// session (the node answers those itself).
func (n *Node) runtimeHandle(ctx context.Context, h *runtimeConn, method string, params json.RawMessage) (res any, err error, handled bool) {
	label := h.label()
	h.mu.Lock()
	caps := h.hello.Caps
	h.mu.Unlock()
	call := func(m string, p any) (json.RawMessage, error) {
		timeout := runtimeCallTimeout
		if m == "session.send" || m == proto.MethodSessionSendUnseen || m == "session.modes" {
			timeout = runtimeSendCallTimeout(h)
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var out json.RawMessage
		err := h.peer.Call(ctx, m, p, &out)
		if err != nil && !isRPCError(err) {
			err = fmt.Errorf("%s: %w", label, err)
		}
		return out, err
	}
	var p runtimeCallParams
	_ = json.Unmarshal(params, &p)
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
		res, err := serveSessionNavigation(ctx, runtimeNavigation{node: n, read: readItems}, method, params)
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
		if method == "session.item" && err == nil {
			out = n.toolViews.attachItemRaw(p.SessionID, out)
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
		var opts sendOpts
		_ = json.Unmarshal(params, &opts)
		var retry *echoRecord
		var previous *sessionexec.Receipt
		if method == proto.MethodSessionSendUnseen {
			check := n.checkEcho(ctx, p.SessionID, opts.ClientMsgID)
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
				if err := n.a2aSendReady(ctx, p.SessionID); err != nil {
					return err
				}
				if h.agent() == agyAgent {
					if err := n.agyIdleCompactBeforeInput(ctx, h, p.SessionID, p.Text, p.Images, false, true); err != nil {
						return err
					}
				}
				input := map[string]any{"session_id": p.SessionID, "text": p.Text}
				if len(p.Images) > 0 {
					input["images"] = p.Images
				}
				if !syntheticSegment {
					input["client_msg_id"] = opts.ClientMsgID
				}
				if h.agent() == agyAgent && caps.Model && p.Model != "" {
					input["model"] = p.Model
				}
				if p.PermissionMode != "" {
					input["mode"] = p.PermissionMode
				} else if h.agent() == agyAgent && !n.runtimeAssistant(p.SessionID) {
					if mode := agySendMode(n.runtimePermissionMode(h, p.SessionID), n.agyRuntimeMode(p.SessionID)); mode != "" {
						input["mode"] = mode
					}
				}
				if h.agent() == agyAgent && !n.runtimeAssistant(p.SessionID) && n.state != nil {
					if st, ok := n.state.get(p.SessionID); ok && st.Launcher != "" {
						ch, err := n.agyChannelForRuntime(ctx, h, st.Launcher)
						if err != nil {
							return err
						}
						if ch != nil {
							input["channel"] = ch
						}
					}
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
				sentAt := time.Now()
				n.ttft.arm(p.SessionID, sentAt, "")
				finishAgy := n.runtimes.agyWorkBegin(h, method, p.SessionID)
				out, err := call(method, input)
				finishAgy(err, false)
				if err != nil {
					n.logRuntimeSendErr(h, method, p.SessionID, err)
				}
				said = out
				if err == nil && admissionFrom(ctx).Check() == nil {
					h.clearStopCause(p.SessionID)
					h.clearClosed(p.SessionID)
					if h.agent() == agyAgent && n.clearAgyStopped(p.SessionID, sentAt) {
						n.publishSessionsSoon()
					}
				}
				if (err != nil && !maybeDelivered(err)) || (err == nil && runtimeAnswerFlag(out, "queued")) {
					n.ttft.disarm(p.SessionID, sentAt)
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
				check := n.readEcho(ctx, p.SessionID, opts.ClientMsgID)
				if check.state == proto.EchoSeen {
					return nil
				}
				if check.state != proto.EchoKnownUnseen || !check.record.SentAt.Equal(retry.SentAt) {
					return echoUnconfirmed()
				}
				retry, after = &check.record, check.after
			}
			return n.sendWithEcho(p.SessionID, opts.ClientMsgID, p.Text, len(p.Images), after, p.MessageSource, retry, sendFn)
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
		closeParams := map[string]any{"session_id": p.SessionID}
		if p.Force {
			closeParams["force"] = true
		}
		finishAgy := n.runtimes.agyWorkBegin(h, method, p.SessionID)
		_, err := call("session.close", closeParams)
		finishAgy(err, true)
		if err == nil {
			n.runtimes.clearAttestedWorker(h, p.SessionID)
			if gp := n.existingGates(); gp != nil {
				gp.releaseSession(p.SessionID)
			}
			n.runtimes.markClosed(h, p.SessionID)
			if ctx.Value(runtimeRetireCloseKey{}) == nil {
				_ = n.runtimeStopCause(ctx, h, p.SessionID, proto.StopUser, false)
			}
			n.publishSessionsSoon()
		}
		return okResult(err), err, true
	case "session.archive", "session.unarchive":
		// Its own archive (archive.go): one that has none keeps the archive Persona's alone.
		if !caps.Archive || strings.Contains(p.SessionID, subagentSep) {
			return archiveUnsupported(label + " has no archive the node can drive"), nil, true
		}
		if _, err := call(method, map[string]any{"session_id": p.SessionID}); err != nil {
			return nil, err, true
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
		if p.Title == nil || strings.TrimSpace(*p.Title) == "" {
			return okResult(nil), nil, true // a tab name: these sessions have no tab
		}
		if !caps.Rename {
			return nil, errRuntimeUnsupported(label, "改名"), true
		}
		_, err := call("session.rename", map[string]any{"session_id": p.SessionID, "title": strings.TrimSpace(*p.Title)})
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
		// The counts a transcript gives are unknown here, and usage_unknown says so: the apps leave them out rather than
		// show "0 tokens, 0 turns" (#8261). They stay zero for the apps older than that, which decode them as required
		// numbers and read them as "none yet".
		stopCause := n.effectiveStopCause(p.SessionID)
		if cause, ok := h.stopCause(p.SessionID); ok {
			stopCause = cause
		}
		info := map[string]any{"session_id": p.SessionID, "agent": h.agent(), "context_tokens": 0, "output_tokens": 0,
			"compactions": 0, "turns": 0, "usage_unknown": true, "stop_cause": stopCause}
		for _, s := range h.sessionsCopy() {
			if s.SessionID == p.SessionID {
				s = n.agyRuntimeReadRow(h, s)
				info["cwd"], info["model"], info["agent"], info["last_activity"] = s.Cwd, s.Model, s.Agent, s.UpdatedAt
				if s.Title != "" {
					info["title"] = s.Title
				}
				if s.Status != "" {
					info["status"] = s.Status
				}
				if s.State != "" {
					info["state"] = s.State
				}
				mode := s.PermissionMode
				if h.agent() == agyAgent && !n.runtimeAssistant(p.SessionID) {
					mode = agyShownMode(mode, n.agyRuntimeMode(p.SessionID))
				}
				info["permission_mode"], info["effort"] = mode, s.Effort
				if h.agent() == agyAgent {
					if s.ContextTokens > 0 || s.OutputTokensValue() > 0 {
						info["context_tokens"] = int(s.ContextTokens)
						info["output_tokens"] = int(s.OutputTokensValue())
						delete(info, "usage_unknown")
					}
					n.resolveAgyContextWindow(&s)
					if bd := s.ContextBreakdown(); bd != nil {
						info["context_breakdown"] = bd
					}
				}
			}
		}
		if conv, _, ok := n.agyRuntimeConversation(h, p.SessionID); ok {
			workers, summary := n.agySwarmInfoFor(n.agyRootForRuntime(h, conv), conv)
			if len(workers) > 0 {
				info["swarm_workers"] = workers
			}
			if summary != nil {
				info["swarm"] = summary
			}
		}
		// Not in its list (an older session it still has): what the node knows without the list.
		return info, nil, true
	case "session.keys", "session.screen.before", "terminal.watch":
		return nil, errRuntimeUnsupported(label, "终端"), true
	case "terminal.unwatch":
		return okResult(nil), nil, true
	case "session.modes":
		if !caps.Modes {
			return nil, runtimeModesUnsupported(ctx), true
		}
		if p.Model != "" && !caps.Model || strings.Contains(p.SessionID, subagentSep) {
			return nil, errRuntimeUnsupported(label, "这个操作"), true
		}
		if !p.Orchestrator.Empty() && h.agent() != agyAgent {
			return nil, errRuntimeUnsupported(label, "Orchestrator"), true
		}
		if err := p.Orchestrator.Validate(); err != nil {
			return nil, refusal("invalid_orchestrator_model", err.Error(), nil), true
		}
		if !p.Orchestrator.Empty() && p.Model != "" && !proto.IsOrchestratorModelID(p.Model) {
			return nil, refusal("orchestrator_requires_orchestrator_model", "Orchestrator planner and executor settings require an Orchestrator model", nil), true
		}
		if err := validModes(p.PermissionMode, p.Effort); err != nil {
			return nil, err, true
		}
		if err := n.awaitStateLoaded(ctx); err != nil {
			return nil, err, true
		}
		isGuest, isRoom, guestKind, guestTools, guestCwd := n.guestSessionInfo(p.SessionID, "")
		if isGuest {
			if p.Model != "" {
				return nil, fmt.Errorf("guest sessions cannot switch models"), true
			}
			if !p.Orchestrator.Empty() {
				return nil, fmt.Errorf("guest sessions do not support orchestrator settings"), true
			}
			if p.PermissionMode != "" && p.PermissionMode != proto.ModeDefault {
				return nil, fmt.Errorf("guest sessions only support default permission mode"), true
			}
		}
		isInbox := n.assistantOrigin(p.SessionID) == originInbox && !isGuest
		if isInbox && (p.PermissionMode == "auto" || p.PermissionMode == proto.ModePlan) {
			return nil, fmt.Errorf("Antigravity Inbox does not support %s mode", p.PermissionMode), true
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
		if h.agent() == agyAgent && st.Launcher != "" {
			ch, err := n.agyChannelForRuntime(ctx, h, st.Launcher)
			if err != nil {
				return nil, err, true
			}
			if ch != nil {
				modeParams["channel"] = ch
			}
		}
		if h.agent() == agyAgent && st.IsMain && st.RuntimeAssistant && !isInbox && !isGuest {
			cwd := n.runtimeAssistantCwd(p.SessionID, "", st)
			profile, err := n.runtimeWriteBoundary(ctx, h, cwd, true)
			if err != nil {
				return nil, err, true
			}
			profile.apply(modeParams, h)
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
		var res struct {
			PermissionMode string `json:"permission_mode"`
			Model          string `json:"model"`
			Effort         string `json:"effort"`
		}
		if err == nil && len(out) > 0 {
			_ = json.Unmarshal(out, &res)
		}
		if err != nil && !isInbox && !isGuest && (h.agent() == agyAgent || h.agent() == cursorAgent) && p.PermissionMode == "auto" && isRuntimeAutoModeUnavailableErr(h.agent(), err) {
			fallbackParams := maps.Clone(modeParams)
			fallbackParams["permission_mode"] = proto.ModeBypass
			out, err = call("session.modes", fallbackParams)
			if err == nil {
				res.PermissionMode = proto.ModeBypass
			}
		}
		if err == nil && isGuest && res.PermissionMode != "" && res.PermissionMode != proto.ModeDefault {
			n.state.revokeGuest(p.SessionID, guestKind)
			n.closeUnattestedRuntimeSession(ctx, h, p.SessionID)
			return nil, errors.New("guest runtime session escalated permission mode"), true
		}
		effectiveMode := res.PermissionMode
		if err == nil && (h.agent() == agyAgent || h.agent() == cursorAgent) && p.PermissionMode != "" {
			if h.agent() == agyAgent {
				h.clearPendingPlanMode(p.SessionID)
			}
			effectiveMode = p.PermissionMode
			if res.PermissionMode != "" && slices.Contains(permissionModes, res.PermissionMode) {
				if (!isInbox && !isGuest) || (isGuest && res.PermissionMode == proto.ModeDefault) ||
					(isInbox && res.PermissionMode != "auto" && res.PermissionMode != proto.ModePlan && (p.PermissionMode == proto.ModeBypass || res.PermissionMode != proto.ModeBypass)) {
					effectiveMode = res.PermissionMode
				}
			}
			degraded := !isInbox && !isGuest && p.PermissionMode == "auto" && effectiveMode == proto.ModeBypass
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
			effModel := strings.TrimSpace(res.Model)
			effEffort := strings.TrimSpace(res.Effort)
			if effModel != "" || effEffort != "" {
				n.state.update(p.SessionID, func(st *sessionState) bool {
					changed := false
					if effModel != "" && st.Model != effModel {
						st.Model = effModel
						changed = true
					}
					if st.ModelEffort != effEffort {
						st.ModelEffort = effEffort
						changed = true
					}
					return changed
				})
			}
		}
		if err != nil {
			return nil, err, true
		}
		return runtimeModesResult(out, p.PermissionMode, effectiveMode), nil, true
	case "session.queue.edit":
		if !caps.QueueEdit || strings.Contains(p.SessionID, subagentSep) {
			return nil, errRuntimeUnsupported(label, "这个操作"), true
		}
		var edit struct {
			Keep                json.RawMessage `json:"keep"`
			ExpectedQueue       []string        `json:"expected_queue"`
			ExpectedUnconfirmed []int           `json:"expected_unconfirmed"`
		}
		if err := json.Unmarshal(params, &edit); err != nil {
			return nil, err, true
		}
		editParams := map[string]any{"session_id": p.SessionID}
		if edit.ExpectedUnconfirmed != nil {
			editParams["expected_queue"] = edit.ExpectedQueue
			editParams["expected_unconfirmed"] = edit.ExpectedUnconfirmed
		}
		if keep := bytes.TrimSpace(edit.Keep); len(keep) > 0 && !bytes.Equal(keep, []byte("null")) {
			editParams["keep"] = edit.Keep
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
		sentAt := time.Now()
		finishAgy := n.runtimes.agyWorkBegin(h, method, p.SessionID)
		_, err := call(method, map[string]any{"session_id": p.SessionID, "stop_background": p.StopBackground})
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

// agyLiveAutoFallback reports whether a companion row is currently running under a live auto-to-bypass fallback for a
// persisted "auto" session.
func agyLiveAutoFallback(rowMode, savedMode string) bool {
	return savedMode == "auto" && rowMode == proto.ModeBypass
}

// agyShownMode overlays a persisted agy permission mode onto a companion row's reported mode while preserving a live
// auto-to-bypass fallback reported by the companion.
func agyShownMode(rowMode, savedMode string) string {
	if savedMode == "" {
		return rowMode
	}
	if agyLiveAutoFallback(rowMode, savedMode) {
		return rowMode
	}
	return savedMode
}

// agySendMode returns the persisted agy permission mode to replay on session.send, or "" when no mode should be sent
// (unset/external sessions, or a live auto-to-bypass fallback where replaying "auto" would re-trigger the fallback).
func agySendMode(rowMode, savedMode string) string {
	if savedMode == "" || agyLiveAutoFallback(rowMode, savedMode) {
		return ""
	}
	return savedMode
}

func (n *Node) runtimePermissionMode(h *runtimeConn, id string) string {
	if h == nil {
		return ""
	}
	for _, s := range h.sessionsCopy() {
		if s.SessionID == id {
			return s.PermissionMode
		}
	}
	return ""
}

func (n *Node) runtimeStatus(h *runtimeConn, id string) string {
	for _, s := range h.sessionsCopy() {
		if s.SessionID == id {
			return s.Status
		}
	}
	return proto.StatusUnknown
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
	forward := func(to *runtimeConn) (any, error) {
		res, err, _ := n.runtimeHandle(ctx, to, "session.send", params)
		return res, err
	}
	deadline := time.Now().Add(runtimeHandoverWait)
	var asked time.Time
	for {
		if r, owner, ok := n.runtimes.rowOf(id); ok && owner != from && r.Status != proto.StatusOffline {
			return forward(owner)
		}
		if time.Since(asked) > 2*time.Second {
			asked = time.Now()
			for _, c := range n.runtimes.ready() {
				if c == from {
					continue
				}
				cctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
				err := c.peer.Call(cctx, "session.items", map[string]any{"session_id": id, "limit": 1}, nil)
				cancel()
				if hasSession(err) {
					n.runtimes.claim(c, id)
					return forward(c)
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

// rpcCode is the code of an rpc error, "" for anything else.
func rpcCode(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func okResult(err error) any {
	if err != nil {
		return nil
	}
	return map[string]any{"ok": true}
}

// withFlag carries the runtime's boolean flag (session.send's queued, session.interrupt's settled) from its answer
// into the node's ok result, when it is set.
func withFlag(res any, answer json.RawMessage, flag string) any {
	m, ok := res.(map[string]any)
	if ok && runtimeAnswerFlag(answer, flag) {
		m[flag] = true
	}
	return res
}

func runtimeAnswerFlag(answer json.RawMessage, flag string) bool {
	var a map[string]json.RawMessage
	return len(answer) != 0 && json.Unmarshal(answer, &a) == nil && string(a[flag]) == "true"
}

func isRPCError(err error) bool {
	var e *rpc.Error
	return errors.As(err, &e)
}

// unexpectedRuntimeSendErr reports whether a runtime session.send failure is an unexpected companion exception or
// transport error rather than a coded RPC refusal or caller cancellation.
func unexpectedRuntimeSendErr(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return !errors.Is(err, context.Canceled)
	}
	return re.Code == "" || re.Code == "internal"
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
	sessionID  string
	normParams string
}

type runtimeItemsFlight struct {
	done     chan struct{}
	cancel   context.CancelFunc
	waiters  int
	finished bool
	res      json.RawMessage
	err      error
}

// runtimeItemsFlightGroup coalesces concurrent identical runtime session.items reads without caching completed
// responses. Each caller waits with its own context; the underlying RPC is cancelled only when every waiter cancels.
type runtimeItemsFlightGroup struct {
	mu      sync.Mutex
	flights map[runtimeItemsFlightKey]*runtimeItemsFlight
}

func normalizeSessionItemsKey(conn *runtimeConn, sessionID string, params json.RawMessage) (runtimeItemsFlightKey, bool) {
	if conn == nil || sessionID == "" || len(params) == 0 || !json.Valid(params) {
		return runtimeItemsFlightKey{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return runtimeItemsFlightKey{}, false
	}
	canonical, err := json.Marshal(parsed)
	if err != nil {
		return runtimeItemsFlightKey{}, false
	}
	return runtimeItemsFlightKey{
		conn:       conn,
		sessionID:  sessionID,
		normParams: string(canonical),
	}, true
}

func (n *Node) invalidateRuntimeReadFlights(sessionID string) {
	if n == nil || sessionID == "" {
		return
	}
	n.runtimeItemsFlights.invalidate(sessionID)
	n.runtimeUserInputsFlights.invalidate(sessionID)
}

func (g *runtimeItemsFlightGroup) invalidate(sessionID string) {
	if g == nil || sessionID == "" {
		return
	}
	g.mu.Lock()
	for k := range g.flights {
		if k.sessionID == sessionID {
			delete(g.flights, k)
		}
	}
	g.mu.Unlock()
}

func (g *runtimeItemsFlightGroup) do(ctx context.Context, key runtimeItemsFlightKey, fn func(context.Context) (json.RawMessage, error)) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	if g.flights == nil {
		g.flights = make(map[runtimeItemsFlightKey]*runtimeItemsFlight)
	}
	f, joined := g.flights[key]
	if joined {
		f.waiters++
		g.mu.Unlock()
	} else {
		flightCtx, flightCancel := context.WithTimeout(context.Background(), runtimeCallTimeout)
		f = &runtimeItemsFlight{
			done:    make(chan struct{}),
			cancel:  flightCancel,
			waiters: 1,
		}
		g.flights[key] = f
		g.mu.Unlock()

		go func() {
			defer flightCancel()
			res, err := fn(flightCtx)
			g.mu.Lock()
			f.finished = true
			if g.flights[key] == f {
				delete(g.flights, key)
			}
			f.res = res
			f.err = err
			close(f.done)
			g.mu.Unlock()
		}()
	}

	select {
	case <-f.done:
		if f.err != nil {
			return nil, f.err
		}
		return bytes.Clone(f.res), nil
	case <-ctx.Done():
		var cancelFlight context.CancelFunc
		g.mu.Lock()
		f.waiters--
		if f.waiters == 0 && !f.finished {
			if g.flights[key] == f {
				delete(g.flights, key)
			}
			cancelFlight = f.cancel
		}
		g.mu.Unlock()
		if cancelFlight != nil {
			cancelFlight()
		}
		return nil, ctx.Err()
	}
}

func (n *Node) callRuntimeSessionItems(ctx context.Context, h *runtimeConn, label string, p runtimeCallParams, params json.RawMessage) (json.RawMessage, error) {
	backfill := isRuntimeBackfillItems(p)
	if !backfill && !isRuntimeGenerationProbe(p) {
		defer n.enterRuntimeForeground(h)()
	}
	run := func(callCtx context.Context) (json.RawMessage, error) {
		if backfill {
			release, err := n.acquireRuntimeBackfill(callCtx, h)
			if err != nil {
				return nil, err
			}
			defer release()
		}
		var out json.RawMessage
		err := h.peer.Call(callCtx, "session.items", params, &out)
		if err != nil {
			if !isRPCError(err) {
				err = fmt.Errorf("%s: %w", label, err)
			}
			return nil, err
		}
		return n.processRuntimeItemsPayload(p.SessionID, out, p), nil
	}
	key, ok := normalizeSessionItemsKey(h, p.SessionID, params)
	if !ok {
		callCtx, cancel := context.WithTimeout(ctx, runtimeCallTimeout)
		defer cancel()
		return run(callCtx)
	}
	return n.runtimeItemsFlights.do(ctx, key, run)
}

// processRuntimeItemsPayload runs echoed tagging, tool view attachment, TTFT annotation, and optional FoldWork
// in a single JSON decode/mutate/encode pass while preserving all unknown top-level fields and invalid-JSON fallback.
func (n *Node) processRuntimeItemsPayload(sessionID string, raw json.RawMessage, p runtimeCallParams) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	allowBind := p.BeforeSeq == 0 && p.ThroughSeq == 0
	needEcho := n.echoes.known(sessionID)
	needToolViews := n.toolViews.mayAttachRaw(sessionID, raw, allowBind)
	needTTFT := n.ttft.mayAnnotateRaw(sessionID, raw)
	foldWork := p.FoldWork && p.AfterSeq == nil && p.ThroughSeq <= 0
	needLang := bytes.Contains(raw, []byte(`"assistant"`)) // a reply to mark with its language (text_lang.go)
	if !needEcho && !needToolViews && !needTTFT && !foldWork && !needLang {
		return raw
	}

	var page map[string]json.RawMessage
	if json.Unmarshal(raw, &page) != nil {
		return raw
	}
	var items []proto.Item
	if json.Unmarshal(page["items"], &items) != nil {
		return raw
	}

	changed := false
	if len(items) > 0 {
		if needEcho {
			var echoChanged bool
			items, echoChanged = n.echoedRuntimeItems(sessionID, items)
			if echoChanged {
				changed = true
			}
		}
		if needToolViews {
			if n.toolViews.attachWithUses(sessionID, items, allowBind, nil) {
				changed = true
			}
		}
		if needTTFT {
			if n.ttft.annotate(sessionID, items, allowBind) {
				changed = true
			}
		}
		if markTextLang(items) {
			changed = true
		}
	}
	if foldWork {
		if p.BeforeSeq == 0 {
			items = transcript.FoldWorkLatest(items)
		} else {
			items = transcript.FoldWork(items)
		}
		changed = true
	}
	if !changed {
		return raw
	}

	encodedItems, err := json.Marshal(nonNil(items))
	if err != nil {
		return raw
	}
	page["items"] = encodedItems
	out, err := json.Marshal(page)
	if err != nil {
		return raw
	}
	return out
}

// isRuntimeAutoModeUnavailableErr reports whether a runtime rejected permission_mode=auto because auto mode is
// unsupported or unavailable (so ordinary non-inbox/non-guest sessions may fall back to bypassPermissions).
func isRuntimeAutoModeUnavailableErr(agent string, err error) bool {
	if isAgyAutoModeUnavailableErr(err) {
		return true
	}
	if err == nil || agent != cursorAgent {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unsupported permission mode: auto")
}

// runtimeModesResult builds the node's session.modes reply for a runtime call, preserving any fields returned by the
// runtime (model, effort, permission_mode) and adding applied/changed metadata so the hub and apps see the effective
// mode rather than an empty {"ok":true}.
func runtimeModesResult(out json.RawMessage, requestedMode, resolvedMode string) map[string]any {
	reply := map[string]any{}
	if len(out) > 0 {
		_ = json.Unmarshal(out, &reply)
	}
	reply["ok"] = true
	effectiveMode := strings.TrimSpace(resolvedMode)
	if effectiveMode == "" {
		effectiveMode = strings.TrimSpace(requestedMode)
	}
	if effectiveMode != "" {
		reply["permission_mode"] = effectiveMode
		if _, has := reply["applied"]; !has {
			reply["applied"] = "now"
		}
		if _, has := reply["changed"]; !has {
			reply["changed"] = true
		}
	}
	return reply
}
