package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

func (n *Node) modelQueuePane(id, pane, agent string) bool {
	if agent != "claude" || pane == "" || n.hosts == nil || host.ParsePane(pane).Kind == host.Botmux || n.isAssistantSession(id) {
		return false
	}
	h, _ := n.hosts.Pane(pane)
	return h != nil && drivesScreen(h)
}

// ModelQueue is owned by the node's Claude terminal path. Runtime rows keep the
// capabilities negotiated with their own runtime.
func (n *Node) terminalModelQueueRow(s *proto.Session) {
	if !n.modelQueuePane(s.SessionID, s.PaneID, s.Agent) {
		return
	}
	isGuest, _, _, _, _ := n.guests(nil).Lookup(s.SessionID, s.Cwd, false)
	runtimeextras.MarkTerminalModelQueue(s, isGuest)
}

// runtimeEvent takes a runtime's push for the hub (its list is the host's: RuntimeHost.event).
func (n *Node) runtimeEvent(h *runtimeConn, event string, params json.RawMessage) {
	h.mu.Lock()
	ready := h.ready
	h.mu.Unlock()
	if !ready {
		return // hello first
	}
	var about struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(params, &about) == nil && about.SessionID != "" && n.runtimeSessionBlocked(about.SessionID, "") {
		return // a blocked Agent folder (agentdirs.go): nothing of it is sent
	}
	switch event {
	case "usage.report":
		n.runtimeUsageReport(h, params, time.Now())
	case "usage.windows":
		n.quotaWindows().AcceptRuntimeReport(n.usageRuntimeReport(h), params, time.Now())
	case proto.EventModeSet:
		var e proto.ModeSetEvent
		if json.Unmarshal(params, &e) == nil && n.runtimes.owns(h, e.SessionID) {
			if pending, ok := h.takePendingPlanMode(e.SessionID); ok {
				if !n.applyAgyPlanApprovedMode(h, e.SessionID, pending, e.To) {
					return
				}
				if n.peer != nil && pending.actor != nil && e.From != e.To && !n.isReadonlyProtected(h, e.SessionID) {
					_ = n.peer.Notify(proto.EventModeSet, proto.ModeSetEvent{
						SessionID: e.SessionID,
						From:      e.From,
						To:        e.To,
						Actor:     pending.actor,
					})
				}
				return
			}
			if h.traits().plansHere {
				return // no approved plan asked for it: the node keeps this agent's mode itself
			}
			if n.peer != nil {
				_ = n.peer.Notify(proto.EventModeSet, params)
			}
		}
	case "session.items":
		var p struct {
			SessionID      string       `json:"session_id"`
			Items          []proto.Item `json:"items"`
			ToSeq          *int         `json:"to_seq"`
			FromSeq        *int         `json:"from_seq"`
			History        string       `json:"history"`
			CommittedToSeq *int         `json:"committed_to_seq"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		pushGen, ownsPush := n.runtimes.ownsGen(h, p.SessionID)
		if !ownsPush {
			return
		}
		if n.runtimeTranscript(p.SessionID) != "" {
			return // its items are the transcript's, which the node pushes itself (runtimetranscript.go)
		}
		last := 0
		if len(p.Items) > 0 {
			last = p.Items[len(p.Items)-1].Seq
		}
		if p.ToSeq != nil {
			last = max(last, *p.ToSeq)
		}
		if p.CommittedToSeq != nil && *p.CommittedToSeq < last {
			last = max(0, *p.CommittedToSeq)
		}
		if !n.runtimes.acceptItems(n.hubWatches(), h, p.SessionID, pushGen, last, p.History, p.FromSeq != nil && *p.FromSeq == 0) {
			return
		}
		n.runtimeUserInputsFlights.invalidate(p.SessionID)
		if n.peer != nil {
			scopeKey := n.runtimeTrackKey(h, pushGen, p.SessionID)
			allow := func() bool { return n.runtimes.ownsAtGen(h, p.SessionID, pushGen) }
			raw := n.echoedRawOwned(scopeKey, h.serial, pushGen, params, "items", allow) // echo.go
			raw = n.toolViews.attachRawOwnedChecked(scopeKey, h.serial, pushGen, raw, "items", true, allow)
			raw = n.ttft.annotateRawOwnedChecked(scopeKey, h.serial, pushGen, raw, "items", true, allow)
			raw = markTextLangRaw(raw, "items")
			if !allow() {
				return
			}
			_ = n.peer.Notify("session.items", raw)
		}
	case "session.delta":
		var p struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		deltaGen, ownsDelta := n.runtimes.ownsGen(h, p.SessionID)
		if !ownsDelta {
			return
		}
		n.runtimes.agyWorkDelta(h, p.SessionID)
		// TTFT is turn telemetry, not live-reply fan-out: record it even when the hub is absent or the delta is suppressed.
		if p.Text != "" {
			n.ttft.firstTokenOwned(n.runtimeTrackKey(h, deltaGen, p.SessionID), h.serial, deltaGen, time.Now(), "")
		}
		if n.peer == nil {
			return
		}
		// Antigravity's ACP stream is live replies like Claude's (#26900): the machine's switch for the engine settles
		// whether its text goes out at all, and, as for a Claude session's live text (livereply.go), only a session the
		// hub watches is told: a chat nobody has open gets no full text. Its turns' presence above is kept either way.
		// The companion can end already published text after unwatch or after the switch turns off. Forward the empty
		// boundary so the hub clears its retained text before a later subscription.
		if p.Text != "" && h.runs().keepsText(n, h, p.SessionID) {
			return
		}
		n.deltaOrder.Lock()
		if n.runtimes.ownsAtGen(h, p.SessionID, deltaGen) {
			_ = n.peer.Notify("session.delta", params)
		}
		n.deltaOrder.Unlock()
	case "session.live":
		n.runtimeLiveEvent(h, params)
	case "interaction.cancel":
		if n.peer != nil {
			_ = n.peer.Notify("interaction.cancel", n.activeAskTable().CancelNotice(params))
		}
	}
}

// normalizeRuntimeSessions prepares a live row update, using the preceding snapshot from this connection.
func normalizeRuntimeSessions(h *runtimeConn, list []proto.Session) []proto.Session {
	return normalizeRuntimeRows(h, list, h.runtimePreviews())
}

func (n *Node) normalizeRuntimeSessionsWithForkDenied(h *runtimeConn, list []proto.Session, forkDenied map[string]bool) []proto.Session {
	return n.normalizeRuntimeRowsWithForkDenied(h, list, h.runtimePreviews(), forkDenied)
}

// normalizeRuntimeRows keeps the sessions a runtime may list (valid ids, once each) and fills what the apps expect:
// the agent and its label, the space kind (the runtime's id). It works in place: the rows kept are list's first ones,
// in list's own array, the rest cleared, so list is the caller's to give up. Rows share read-only capabilities when equal.
func normalizeRuntimeRows(h *runtimeConn, list []proto.Session, preview func(id, text string) string) []proto.Session {
	return (*Node)(nil).normalizeRuntimeRowsWithForkDenied(h, list, preview, nil)
}

func (n *Node) normalizeRuntimeRowsWithForkDenied(h *runtimeConn, list []proto.Session, preview func(id, text string) string, forkDenied map[string]bool) (rows []proto.Session) {
	var prevUpdated map[string]time.Time
	hasZeroUpdated := slices.ContainsFunc(list, func(s proto.Session) bool { return s.UpdatedAt.IsZero() })
	h.mu.Lock()
	rt, agent, label, caps, daemon := h.hello.Runtime, h.hello.Agent, h.hello.Name, h.hello.Caps, h.daemon != ""
	prevUpdated = runtimeextras.PreviousUpdated(h.sessions, hasZeroUpdated)
	h.mu.Unlock()
	if agent == "" {
		agent = rt
	}
	if label == "" {
		label = rt
	}
	defer runtimeextras.IndependentTurns(list, !daemon && !caps.RemoteAgent && caps.CheckIdle).Apply(&rows)
	noSendReason := label + " 没有开放从手机发消息"
	_, engine := engineRuntimes[rt]
	ownWorkspaces := engine && caps.Workspaces && !daemon
	hostRuntime := rt == paseoRuntimeID || rt == cindyRuntimeID || rt == t3code.RuntimeID || (rt == orcaRuntimeID && !daemon)
	panes := map[string]string{}
	defer func() {
		h.mu.Lock()
		if h.panes == nil {
			h.panes = map[string]string{}
		}
		for id, pane := range panes {
			h.panes[id] = pane
		}
		h.mu.Unlock()
	}()
	return runtimeextras.NormalizeRuntimeRows(
		list, panes, prevUpdated, rt, agent, label, agyProfilePrefix, cursorAgent, paseoRuntimeID, subagentSep,
		daemon, ownWorkspaces, hostRuntime, noSendReason,
		caps.Send, caps.Interrupt, caps.Assistant, caps.SupervisionPolicy, caps.Close, caps.ReversibleClose,
		caps.Rename, caps.Rewind, caps.Fork, caps.QueueEdit, caps.QueueSendNow, caps.RemoteAgent, caps.Modes,
		caps.Model, forkDenied,
		runtimeIDRe.MatchString, light.ValidPane,
		func(id string) (string, bool) {
			if n == nil || n.state == nil {
				return "", false
			}
			state, ok := n.state.PersonaStart(id)
			return state.Launcher(), ok
		},
		n.runtimeQuotaScope, preview, snippet,
		maxRuntimeSubagents, maxRuntimeBackground, agyBackgroundEndedLimit,
		agyStopped, h.setStopCause, h.clearStopCause,
	)
}

// hubWatches is the book of watched sessions of n's own hub connection, nil (an ended book) once another connection is
// served or n's has ended: what n still runs then must not touch the next one's watches.
func (n *Node) hubWatches() *runtimereg.Watches {
	book := n.runtimes.watches.Load() // before the look at the binding: attach binds first, then renews the book
	if rh := n.runtimeHost; rh != nil && rh.hub.Load() != runtimeEndpoint(n) {
		return nil
	}
	return book
}

// acceptItems moves the cursor of session id to the end of a push from h, made while h answered for id under profile
// generation gen. False, and nothing moved, when h does no longer: the push is another connection's past.
func (b *runtimeRegistry) acceptItems(book *runtimereg.Watches, h *runtimeConn, id string, gen uint64, seq int, history string, reset bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now, ok := b.ownsGenLocked(h, id); !ok || now != gen {
		return false
	}
	book.Advance(id, seq, history, reset)
	return true
}

// runtimeWatch makes attempt: it asks h to push session id's new items; for a session whose conversation is a
// transcript here (transcript: true), only its live text. An attempt that no longer counts is not made.
func (n *Node) runtimeWatch(h *runtimeConn, id string, attempt runtimereg.Attempt) {
	since, history, ok := attempt.Request()
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), runtimeCallTimeout)
	defer cancel()
	params := map[string]any{"session_id": id, "since_seq": since}
	if history != "" {
		params["history"] = history
	}
	if n.runtimeTranscript(id) != "" {
		params["since_seq"], params["transcript"] = 0, true
	}
	if err := h.peer.Call(ctx, "session.watch", params, nil); err != nil {
		attempt.Failed()
		n.logger.Printf("runtime %s: watch %s: %v", h.id(), id, err)
	}
}

// runtimeAsk forwards a runtime's question / plan / permission to the phone and returns the answer; {dismiss: true}
// when nobody answered (expired, handed back to the computer, no hub). A hub link that drops under a resumable
// interaction (one with an id the runtime chose or a tool call id) answers with code node_gone: the runtime asks the
// next node with the same id.
func (n *Node) runtimeAsk(ctx context.Context, h *runtimeConn, params json.RawMessage) (any, error) {
	ix, interactionPermissionMode, interactionEnforceReadonly, timeoutSeconds, err := runtimeextras.DecodeAskInteraction(params)
	if err != nil {
		return nil, err
	}
	// Folded-call permissions (#23568): a runtime permission card for a folded meta-call
	// (persona_tool_call / persona_call) must present the real inner tool and
	// arguments. The card title/risk class and the AlwaysKeys computed below all
	// read ix, so canonicalize once here; the shared pure mapping also backs the
	// CC hook, tool-view correlation and Codex live-tool reader.
	canonicalizeFoldInteraction(&ix)
	if !n.runtimes.owns(h, ix.SessionID) {
		return nil, fmt.Errorf("session %s is not listed by this runtime", ix.SessionID)
	}
	rt := h.id()
	// An id the runtime chose is the same when it asks again (the runtime SDK's interactionId derives it from the tool call).
	ownID := runtimeextras.EnsureInteractionID(&ix, rt, h.agyDataDir(), runtimeIDRe.MatchString, func() string { return newUUID() })
	ix = ix.WithoutQuestionBodies()
	// Its id is the same when the runtime asks again through the next node: one the runtime chose, or one made from
	// its tool call. The hub then keeps the card through a hub link drop, and the drop answers node_gone (askOnce), not
	// a dismiss: a dismiss reached the runtime before it heard the hub was gone (detach), and the Paseo bridge took a
	// Codex or ACP card, which has no tool call id, for one the user handed back (#8128). Asked again, it also has the
	// creation time of the first ask, by which the hub knows it for the same card (#41354).
	ix.Resumable = ownID || ix.ToolUseID != ""
	ctx, done := n.runtimes.cards.Ask(ctx, n.peer, rt, &ix, time.Now().UTC(), h.peer.Done())
	defer done()
	if err := n.awaitStateLoaded(ctx); err != nil {
		return proto.Resolution{Dismiss: true}, nil
	}
	s, hasRow := h.row(ix.SessionID)
	assistantSid, isAsstSession, s, hasRow, _ := runtimeextras.ResolveAskAssistantContext(ix.SessionID, s, hasRow, n.state != nil, runtimeIDRe.MatchString, h.row, n.isAssistantSession)
	var st record.View
	if n.state != nil {
		st, _ = n.state.Get(assistantSid)
	}
	sessionCwd, execCwd, rawCwd := runtimeextras.ResolveAskCwd(s.Cwd, st.Cwd(), ix.Cwd, n.home)
	if n.runtimeSessionBlocked(ix.SessionID, "") ||
		(rawCwd != "" && n.runtimeSessionBlocked(ix.SessionID, rawCwd)) ||
		(execCwd != "" && execCwd != rawCwd && n.runtimeSessionBlocked(ix.SessionID, execCwd)) {
		return proto.Resolution{Dismiss: true}, nil // a blocked Agent folder (agentdirs.go): handed back to the computer
	}
	if isAsstSession && n.assistantOrigin(assistantSid) == originInbox {
		if ix.Kind == proto.IxQuestion {
			return proto.Resolution{Dismiss: true}, nil
		}
		if res, handled := runtimeextras.InboxPermissionDecision(ix, sessionCwd, execCwd, inboxMemoryWriteRefusal, n.resolveInboxBaseDir, n.inboxRuntimePermissionMemoryDenied, func(rawCwd, sessionCwd string) bool {
			return n.inboxSecretPathDeniedWithMode(rawCwd, sessionCwd, false)
		}, func(bases []string) bool {
			// Its own spilled tool outputs are the one thing an Antigravity conversation reads in the policy folder (#24923).
			ownSteps := inboxOwnStepsFor(h.id(), ix.SessionID, ix.ToolName)
			for _, base := range bases {
				if n.inboxRuntimePermissionSecretDeniedFor(ownSteps, ix.ToolName, ix.ToolInput, base) {
					return true
				}
			}
			return false
		}); handled {
			return res, nil
		}
	}
	// Who asks, as on a Codex card (proto.Interaction.Agent): the apps draw a runtime's card as its own agent's
	// ("Allow" / "Deny", its reason, "Always allow" only with an always_label it gives), not as Claude's, whose "Always allow for this session" a
	// runtime cannot keep. A runtime hosting Claude Code (agent "claude") gets Claude's card.
	h.mu.Lock()
	helloAgent, helloName, instance := h.hello.Agent, h.hello.Name, h.hello.Instance
	h.mu.Unlock()
	ofBots := instance != "" && instance == n.runtimeHost.orcaBridgeInstance()
	runtimeextras.ResolveAskCardIdentity(&ix, helloAgent, helloName, rt, ofBots, hasRow, s)
	ix = runtimeextras.SanitizeAskInteraction(ix, isAsstSession, sessionCwd, execCwd)
	// "Always allow for this session" kept by the hub for a runtime's permission card (#3974): what it grants is the node's word, never
	// the runtime's. Only for a runtime that asked for it in its hello (caps.keep_always), never in a space or on a card with fields.
	// Local assistant_environment runtimes (such as Antigravity) get scoped tool:* keys matching Claude Code hooks (directory-scoped
	// file tools, inspected non-inbox Bash, or tool:<name>); non-assistant cards that already carry a native always_label keep their
	// native rule without widening. Other keep_always runtimes (e.g. DSH) keep always_label-gated runtime:<rt>:tool:<tool> keys.
	inSpace := runtimeInSpace(h, ix) || identity.InSpace(sessionCwd) || identity.InSpace(execCwd) ||
		(hasRow && (s.Space != "" || identity.InSpace(s.Cwd))) || n.gateOwner().Existing().SpaceSession(assistantSid)
	ix.AlwaysKeys = n.runtimeAlwaysKeys(h, rt, &ix, assistantSid, inSpace, isAsstSession)
	ix.ExpiresAt = time.Now().UTC().Add(runtimeextras.CardWait(timeoutSeconds, nodeclient.HookTimeout, ix.TerminalOnly))
	// Task boundary constraints deny before the read-only allowlist can early-allow a tool the task forbids.
	if (ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan) && (n.hasSessionBoundaryConstraints(ix.SessionID) || assistantSid != "" && n.hasSessionBoundaryConstraints(assistantSid)) {
		if res, denied := n.runtimeBoundaryDecision(ctx, ix, cmp.Or(assistantSid, ix.SessionID), cmp.Or(execCwd, st.Cwd()), st.Cwd()); denied {
			return res, nil
		}
	}
	roRes, roHandled, roErr := n.runtimeAskReadonly(ctx, h, ix, assistantSid, execCwd, sessionCwd, interactionEnforceReadonly, true)
	if roHandled || roErr != nil {
		return roRes, roErr
	}
	// Re-adjudicate early approval exits too: a bind, pending window or conflict may land while a boundary, gate or card decision was pending; only allows/approves are rechecked.
	recheckRO := func(res proto.Resolution, err error) (proto.Resolution, bool, error) {
		return runtimeextras.RecheckApproval(ix, res, err, func() (proto.Resolution, bool, error) {
			// A stale approval entered before the bind never ran inside the OS sandbox of the later read-only
			// process, so the late verdict must use the server-side gate even when the bind carries sandbox evidence.
			return n.runtimeAskReadonly(ctx, h, ix, assistantSid, execCwd, sessionCwd, interactionEnforceReadonly, false)
		}, h.clearPendingPlanMode)
	}
	if kind := writeboundary.ToolKind(ix.ToolName); h.assistantEnvironment() && isAsstSession && (ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan) &&
		(kind == "file" || (kind == "shell" && !strings.EqualFold(ix.ToolName, "Bash"))) {
		decision := n.fileBoundaryDecision(ctx, assistantSid, execCwd, ix.ToolName, ix.ToolInput, nil)
		if decision.Action() == writeboundary.Confirm && ix.Kind == proto.IxPlan {
			ix.AlwaysKeys, ix.AlwaysLabel = nil, "" // the plan confirmation covers its artifact write
		} else if res, handled, err := n.resolveWriteBoundary(ctx, ix, decision); handled {
			res, _, err = recheckRO(res, err)
			return res, err
		}
		if decision.Action() == writeboundary.Allow && ix.Kind == proto.IxPermission && interactionPermissionMode != proto.ModePlan {
			res, _, err := recheckRO(proto.Resolution{Allow: proto.Bool(true)}, nil)
			return res, err
		}
	}
	if h.assistantEnvironment() && ix.Kind == proto.IxPermission && strings.EqualFold(ix.ToolName, "Bash") && isAsstSession {
		requestMode := runtimeextras.AssistantCommandRequestMode(localAgyCompactionRuntime(h), ix.SessionID == assistantSid, interactionPermissionMode)
		if resAny, handled, err := n.runtimeAssistantCommandGate(ctx, ix, assistantSid, sessionCwd, execCwd, hasRow, s, requestMode); handled || err != nil {
			res, _ := resAny.(proto.Resolution)
			res, _, err = recheckRO(res, err)
			return res, err
		}
	}
	if ix.ContinueApprovalID != "" {
		return proto.Resolution{Dismiss: true}, nil
	}
	if ix.Kind == proto.IxPlan {
		if planGuest, _, _, _, _ := n.guests(nil).Resolve(ix.SessionID, cmp.Or(sessionCwd, ix.Cwd)); planGuest {
			h.clearPendingPlanMode(ix.SessionID)
			return proto.Resolution{Dismiss: true}, nil
		}
	}
	res, ok, err := n.ask(ctx, ix)
	if errors.Is(err, errNodeGone) {
		return nil, &rpc.Error{Message: "node going away", Code: "node_gone"}
	}
	if err != nil {
		return nil, err
	}
	if !ok {
		if ix.Kind == proto.IxPlan {
			h.clearPendingPlanMode(ix.SessionID)
		}
		return proto.Resolution{Dismiss: true}, nil
	}
	res, roRechecked, err := recheckRO(res, err)
	if err != nil || roRechecked {
		return res, err
	}
	if ix.Kind == proto.IxPlan && h.traits().plansHere && !h.isDaemon() && !strings.Contains(ix.SessionID, subagentSep) {
		if isGuest, _, _, _, _ := n.guests(nil).Resolve(ix.SessionID, cmp.Or(sessionCwd, ix.Cwd)); isGuest {
			h.clearPendingPlanMode(ix.SessionID)
			return proto.Resolution{Dismiss: true}, nil
		}
		approved := ctx.Err() == nil && !res.Dismiss && ((res.Approve != nil && *res.Approve) || (res.Allow != nil && *res.Allow))
		if approved && n.agyPlanModeAllowed(ix.SessionID, res.Mode) {
			h.notePendingPlanMode(ix.SessionID, res.Mode, res.ModeActor)
		} else {
			h.clearPendingPlanMode(ix.SessionID)
			if res.Mode != "" && !n.agyPlanModeAllowed(ix.SessionID, res.Mode) {
				res.Mode = ""
			}
		}
	}
	isGuestCard, _, _, _, _ := n.guests(nil).Resolve(ix.SessionID, cmp.Or(sessionCwd, ix.Cwd))
	if !isGuestCard && assistantSid != "" && assistantSid != ix.SessionID {
		isGuestCard, _, _, _, _ = n.guests(nil).Resolve(assistantSid, cmp.Or(sessionCwd, ix.Cwd))
	}
	if isGuestCard {
		res.Always = false
		res.Mode = ""
	}
	return res, nil
}

// runtimeAskReadonly evaluates the gate from one registry snapshot before forwarding and after approval, so a bind
// during the decision invalidates the stale answer. allowOSSandbox is entry-only: a late approval predating the bind
// passes false, preventing post-bind sandbox evidence from laundering a stale command.
func (n *Node) runtimeAskReadonly(ctx context.Context, h *runtimeConn, ix proto.Interaction, assistantSid, execCwd, sessionCwd string, interactionEnforceReadonly bool, allowOSSandbox bool) (proto.Resolution, bool, error) {
	st, _ := n.state.Get(ix.SessionID)
	roIDs := n.readonlySessionIDs(h, ix.SessionID)
	pending, enforcedRT, persistedOSSandbox, boundDispatchReadonly, roCwd, bindingConflict := n.runtimes.readonlySnapshot(roIDs, n.readonlyBindingForSessionIDs)
	_, trustedSandbox, _, _, trustedConflict := n.readonlyBindingForSessionIDs(n.trustedSandboxSessionIDs(ix.SessionID)...)
	familyEnforced := h.enforcesReadonly()
	pendingGate, readOnlyInteraction, osSandboxed := runtimeextras.AskReadonlyGate(ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan, pending, bindingConflict, enforcedRT, h.agent(), h.id(), interactionEnforceReadonly, n.isDispatchReadonly(ix.SessionID), boundDispatchReadonly || n.isDispatchReadonly(assistantSid), familyEnforced, allowOSSandbox && persistedOSSandbox && trustedSandbox && !trustedConflict, h.agySandboxSentLocked(), n.runtimeSupportsEnforcedReadonlyForLauncher(h, cmp.Or(st.Launcher(), n.readonlyLauncherForIDs(roIDs))))
	if pendingGate {
		res, err := n.runtimeDispatchReadonlyDecision(ctx, ix, cmp.Or(assistantSid, ix.SessionID), cmp.Or(execCwd, sessionCwd, roCwd), st.Cwd(), false)
		return res, true, err
	}
	if readOnlyInteraction {
		res, err := n.runtimeDispatchReadonlyDecision(ctx, ix, cmp.Or(assistantSid, ix.SessionID), cmp.Or(execCwd, sessionCwd, roCwd), st.Cwd(), osSandboxed)
		return res, true, err
	}
	return proto.Resolution{}, false, nil
}

// agyPlanModeAllowed reports whether mode is a valid non-plan target mode for an Antigravity ExitPlanMode approval,
// respecting Guest lock-down and Inbox mode restrictions (and nil-state lightweight nodes).
func (n *Node) agyPlanModeAllowed(id, mode string) bool {
	if n.isReadonlyProtected(nil, id) {
		return false
	}
	isGuest, _, _, _, _ := n.guests(nil).Resolve(id, "")
	return nodekit.AgyPlanModeAllowed(id, mode, proto.PermissionModes, isGuest, n.state != nil && n.assistantOrigin(id) == originInbox)
}

// applyAgyPlanApprovedMode persists only the exact approved mode (or allowed auto->bypass fallback) after plan approval.
func (n *Node) applyAgyPlanApprovedMode(h *runtimeConn, id string, pending pendingPlanMode, applied string) bool {
	if h == nil || !h.traits().plansHere || h.isDaemon() || id == "" || strings.Contains(id, subagentSep) {
		return false
	}
	if n.isReadonlyProtected(h, id) {
		n.setRuntimeModeAck(id, h, "")
		return false
	}
	if !n.agyPlanModeAllowed(id, applied) {
		return false
	}
	isGuest, _, _, _, _ := n.guests(nil).Resolve(id, "")
	allowed, degraded := nodekit.AgyPlanApprovedTransition(pending.requested, applied, isGuest, n.state != nil && n.assistantOrigin(id) == originInbox)
	if !allowed {
		return false
	}
	assistant := n.state != nil && n.isAssistantSession(id)
	committed := false
	ran := runtimeextras.CommitGuardedMode(&n.runtimes.roModeMu,
		func() bool { return n.isReadonlyProtected(h, id) },
		func() { n.setRuntimeModeAck(id, h, "") },
		func() {
			if assistant {
				n.setRuntimeModeAck(id, h, applied) // the runtime reported it applies the approved plan's mode (#25843)
				n.noteModes(id, applied, "")
				n.writeModes(id, "", applied, "", true, false)
				n.setAutoDegraded(id, degraded)
				committed = true
				return
			}
			blocked := false
			if n.state != nil {
				blocked = n.state.ConfirmRuntimeMode(id, applied, degraded)
			}
			if blocked {
				n.setRuntimeModeAck(id, h, "")
				return
			}
			n.setRuntimeModeAck(id, h, applied)
			n.setAutoDegraded(id, degraded)
			committed = true
		})
	if !ran || !committed {
		return false
	}
	if assistant {
		n.notifySessionsSoon()
	} else {
		n.publishSessionsSoon()
	}
	return true
}

func (n *Node) runtimeBoundaryDecision(ctx context.Context, ix proto.Interaction, sid, cwd, stCwd string) (proto.Resolution, bool) {
	return runtimeextras.BoundaryDecision(ctx, n.sessionBoundaryConstraints(sid), n.home, stCwd, cwd, ix,
		n.dispatchReadonlyClassifier(ctx, sid, func() string { return stCwd }), n.workRoots.StateAndWorkDirs(n.home, n.dir)...)
}

func (n *Node) runtimeDispatchReadonlyDecision(ctx context.Context, ix proto.Interaction, sid, cwd, stCwd string, osSandboxed bool) (proto.Resolution, error) {
	return runtimeextras.DispatchReadonlyDecision(ctx, ix, cwd,
		n.workRoots.StateAndWorkDirs(n.home, n.dir), osSandboxed,
		n.dispatchReadonlyClassifier(ctx, sid, func() string { return stCwd }))
}

// runtimeAssistantCommandGate runs a local assistant_environment runtime's Bash command through Persona's shared
// Lark/command gate (larkCheck) before ordinary permission prompting: classified reads auto-allow, writes confirm on
// the phone and issue one-use gate proxy grants, and configured or exfiltration rules deny. Truncated or empty commands
// fail closed to ordinary confirmation. Non-gated commands auto-allow only for non-guest sessions in bypass mode;
// guest sessions still enforce gate deny rules and explicit card confirmations, but never auto-allow.
func (n *Node) runtimeAssistantCommandGate(ctx context.Context, ix proto.Interaction, session, sessionCwd, execCwd string, hasRow bool, s proto.Session, requestMode string) (any, bool, error) {
	command, commandOK := runtimeextras.ParseGateBashCommand(ix.ToolInput, runtimeextras.IsTruncatedCommandNote)
	if !commandOK {
		// A reported command that could not be verified never receives an
		// ordinary fallback approval while the main boundary is active.
		gateIx := runtimeextras.GateSessionInteraction(ix, session)
		decision := n.fileBoundaryDecision(ctx, session, execCwd, "Bash", nil, nil)
		if decision.Action() != writeboundary.Pass {
			res, _, err := n.resolveWriteBoundary(ctx, gateIx, decision.AsDenied())
			return res, true, err
		}
		return nil, false, nil
	}
	if runtimeextras.GateInSpace(sessionCwd, hasRow, s) {
		n.gates().MarkSpace(session)
	}
	gateCwd := runtimeextras.GateCommandCwd(execCwd, n.home)
	gateIx := runtimeextras.BashGateInteraction(ix, session)
	if gateIx.SessionTitle == "" {
		gateIx.SessionTitle = n.assistantTitle(session, gateCwd)
	}
	cfg := n.assistantLark(ctx)
	call, _, original, editable := n.editableLarkCall(cfg, command, gateCwd)
	gateIx.EditableText = runtimeextras.GateEditableText(editable, original)
	out, err := n.larkCheckOutcome(ctx, session, gateCwd, command, gateIx)
	if errors.Is(err, errNodeGone) {
		return nil, true, &rpc.Error{Message: "node going away", Code: "node_gone"}
	}
	if err != nil {
		return nil, true, err
	}
	isGuest, _, _, _, _ := n.guests(nil).Resolve(session, sessionCwd)
	nonGuest := !isGuest
	mode, _ := n.modesOf(session)
	rowMode := runtimeextras.RowPermissionMode(hasRow, s)
	isInbox := n.assistantOrigin(session) == originInbox
	res, handled := runtimeextras.CommandGateOutcomeResolution(
		out.decision, string(ix.ContinueApprovalID), out.approvalID, out.reason, out.card, gateIx.ID,
		out.pending, out.dismiss, out.userDenied, out.reasonCode, out.userNote,
		out.editedText, original, nonGuest, editable, nodeassistant.WriteBoundaryReason,
		mode, rowMode, isInbox, requestMode,
		func(card proto.LarkLetThrough, edited string) error {
			return n.applyLarkProxyEdit(ctx, cfg, session, card, call, edited)
		},
	)
	if handled {
		return res, true, nil
	}
	return nil, false, nil
}

// runtimeAlwaysKeys computes hub-remembered AlwaysKeys for a runtime permission card.
// Any runtime-supplied always_keys are ignored (caller replaces ix.AlwaysKeys with the return value).
func (n *Node) runtimeAlwaysKeys(h *runtimeConn, rt string, ix *proto.Interaction, assistantSid string, inSpace, isAsstSession bool) []string {
	h.mu.Lock()
	keepAlways := h.hello.Caps.KeepAlways
	remoteCap := h.hello.Caps.RemoteAgent
	h.mu.Unlock()
	origin := n.assistantOrigin(assistantSid)
	return runtimeextras.RuntimeAlwaysKeys(ix, rt, cursor.ECursorACPRuntimeID, assistantSid, origin, n.home, inSpace, isAsstSession, keepAlways, remoteCap, h.remoteAgent(), h.assistantEnvironment(), origin == originInbox, func(id, cwd string) bool {
		isGuest, _, _, _, _ := n.guests(nil).Resolve(id, cwd)
		return isGuest
	}, n.isRemoteRuntimeSession, runtimeextras.IsTruncatedCommandNote, func(input json.RawMessage) string {
		return runtimeextras.FileRuleScope(input, n.home, runtimeextras.IsTruncatedCommandNote, realPath)
	}, func(toolName string, input json.RawMessage, cwd, home, origin string) []string {
		return cursor.ECursorACPAlwaysKeys(toolName, input, cwd, home, origin)
	})
}
func runtimeInSpace(h *runtimeConn, ix proto.Interaction) bool {
	return runtimeextras.RuntimeInSpace(ix, h.row)
}
