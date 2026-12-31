package node

import (
	"cmp"
	"context"
	"encoding/json"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A runtime that runs the Antigravity CLI itself (Paseo, docs/integrations/paseo.md) has sessions whose conversation
// also lives in the local Antigravity CLI store (~/.gemini/antigravity-cli). The local Antigravity companion
// (runtime "agy") lists that conversation on its own as agy-<conversation>, producing a duplicate row alongside the
// runtime's own session (#31599). When the runtime's row names the conversation (runtime.sessions' agy_conversation:
// the conversation UUID), the node lists it once, as the runtime's session: the companion's agy-<conversation> row is
// suppressed, and any Antigravity subagents of that conversation hang off the runtime's session.
//
// While the runtime's session is offline (for example Paseo closed an idle agent with wake-on-send, or retained an
// archived Persona-started agent), the companion's resting agy-<conversation> row stays suppressed so the conversation
// remains a single row under the runtime's title and workspace. If the Antigravity companion itself is actively driving
// agy-<conversation> while the runtime's session is offline, both rows are listed and subagents stay on the active
// companion row until the runtime runs again. Not for a daemon's sessions: their conversations are not on this machine.

// parseAgyConversation validates a runtime session row naming an Antigravity CLI conversation UUID, normalizing the
// UUID to lowercase. A row whose own session id is already agy-<conversation> is ignored so it cannot suppress itself.
func parseAgyConversation(id, conv string) (string, bool) {
	if !runtimeIDRe.MatchString(id) || !rolloutUUID(conv) {
		return "", false
	}
	norm := strings.ToLower(conv)
	if id == agyAgent+"-"+norm {
		return "", false
	}
	return norm, true
}

// runtimeAgyConversations reads the agy_conversation of each session in a runtime.sessions push: session → conversation.
func runtimeAgyConversations(params json.RawMessage) map[string]string {
	return runtimeextras.AgyConversations(params, parseAgyConversation)
}

// setAgyConversations replaces the Antigravity conversations this runtime's sessions are (nil: none).
func (h *runtimeConn) setAgyConversations(m map[string]string) {
	h.mu.Lock()
	h.agyConversations = m
	h.mu.Unlock()
}

// agyClaim is the local runtime session an Antigravity conversation is listed as, and whether that session runs
// (is not offline).
type agyClaim struct {
	session string
	live    bool
}

// agyConversations is the session each named Antigravity conversation is, as the local runtime answering for the
// session lists it: conversation → claim; nil when no local runtime session names one. Daemons and the Antigravity
// companion itself are excluded. Two sessions naming one conversation: the one that is not offline, then the one used
// last, then the lower id, so the answer does not change from list to list.
func (b *runtimeRegistry) agyConversations() map[string]agyClaim {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out map[string]agyClaim
	var used map[string]time.Time
	for _, h := range b.conns {
		h.mu.Lock()
		if h.daemon == "" && !h.runsLocked().traits().localStore && len(h.agyConversations) > 0 {
			for i := range h.sessions {
				s := &h.sessions[i]
				conv := h.agyConversations[s.SessionID]
				if conv == "" || b.owner[s.SessionID] != h {
					continue
				}
				if out == nil {
					out, used = map[string]agyClaim{}, map[string]time.Time{}
				}
				c := agyClaim{session: s.SessionID, live: s.Status != proto.StatusOffline}
				if p, ok := out[conv]; !ok || runsAgyBefore(c, s.UpdatedAt, p, used[conv]) {
					out[conv], used[conv] = c, s.UpdatedAt
				}
			}
		}
		h.mu.Unlock()
	}
	return out
}

// runsAgyBefore: of two sessions naming one Antigravity conversation, a (last used at) is the one it is listed as.
func runsAgyBefore(a agyClaim, at time.Time, b agyClaim, bt time.Time) bool {
	if a.live != b.live {
		return a.live
	}
	if !at.Equal(bt) {
		return at.After(bt)
	}
	return a.session < b.session
}

// agyCompanionRowDriving reports whether the local Antigravity companion itself is actively driving s (rather than
// merely reflecting external CLI or Paseo activity from the local conversation store).
func (n *Node) agyCompanionRowDriving(s *proto.Session, owner *runtimeConn, source agyCompanionRow) bool {
	if s.Starting || len(s.Queued) > 0 || s.PendingInteractions > 0 {
		return true
	}
	if source.acpActive || n.runtimes.agyTurnActive(owner, s.SessionID) {
		return true
	}
	// A native row with agy_acp_active=false reflects external CLI/Paseo state, not companion-driven work.
	// Older companions (acpKnown=false) and persona-driven rows (native=false) fall back to row status.
	return (s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked) && (!source.acpKnown || source.acpActive)
}

// agyClaimedByRuntime reports whether a local Antigravity companion row should be suppressed in favor of a local
// runtime session claiming its conversation through agy_conversation.
func (n *Node) agyClaimedByRuntime(s *proto.Session, claims map[string]agyClaim, companion map[string]agyCompanionRow, pass *listRound) bool {
	if len(claims) == 0 || s == nil || s.PaneID != "" || s.Assistant || s.SourceKind != proto.SourceRuntime || s.SourceInstanceID != agyRuntimeID {
		return false
	}
	conv, ok := agyConversationID(s.SessionID)
	if !ok {
		return false
	}
	claim := claims[conv]
	if claim.session == "" || claim.session == s.SessionID {
		return false
	}
	source, ok := companion[s.SessionID]
	if !ok || n.runtimeAssistantIn(s.SessionID, pass) {
		return false
	}
	owner := n.runtimes.ownerOf(s.SessionID)
	if owner == nil || owner.isDaemon() || owner.remoteAgent() || !owner.traits().localStore {
		return false
	}
	if claim.live {
		return true
	}
	return !n.agyCompanionRowDriving(s, owner, source)
}

// reparentClaimedAgy redirects Antigravity subagent links (ParentSessionID, RootSessionID, and AskingParentSessionID)
// from a suppressed agy-<conversation> row to the live herdr pane or runtime session owning that conversation, before
// hierarchy resolution propagates RootSessionID and space metadata.
func reparentClaimedAgy(sessions []proto.Session, claims map[string]agyClaim, agyRuntimeIDs map[string]string) {
	if (len(claims) == 0 && len(agyRuntimeIDs) == 0) || len(sessions) == 0 {
		return
	}
	var mapped map[string]agysubagent.Claim
	if len(claims) > 0 {
		mapped = make(map[string]agysubagent.Claim, len(claims))
		for conv, claim := range claims {
			mapped[conv] = agysubagent.NewClaim(claim.session, claim.live)
		}
	}
	agysubagent.ReparentSessions(sessions, mapped, agyRuntimeIDs)
}

// agyRuntimeColdCallTimeout bounds node → Antigravity companion calls (session.send, /compact, session.modes) that may cold-start an agy acp worker through agy_cold_start_gate, initialize, origin attestation and loadSession.
const agyRuntimeColdCallTimeout = 2 * time.Minute

// agyRuntime is Antigravity CLI behind a connection: its companion, built-in or external (a second account with a
// runtime id and launcher of its own), or another runtime that runs agy itself.
type agyRuntime struct{ plainRuntime }

// agyHelloFacts are what Antigravity's own runtime ids say of a connection, whichever agent it names.
func agyHelloFacts(hello runtimeHello, here bool) runtimeTraits {
	return runtimeTraits{localStore: hello.Runtime == agyRuntimeID, stopMarks: here && isAgyDesktopRuntimeHello(hello)}
}

// agyRuntimeOf is the agent of a hello that names Antigravity. A start naming host agy may also go to a companion of
// another runtime id, which its hello tells by companion_source; other runtimes running agy declare none.
func agyRuntimeOf(hello runtimeHello, facts runtimeTraits) runtimeAgent {
	facts.coldCall, facts.readonlySandbox, facts.isolatesVisitors, facts.autoMayBypass = agyRuntimeColdCallTimeout, true, true, true
	facts.orchestrator, facts.idleCompacts, facts.confirmsModes, facts.plansHere = true, true, true, true
	facts.mcpAhead, facts.stopMarks, facts.sendNowUnmarks, facts.writeProfile = true, true, true, true
	facts.companionSteer = true
	if strings.TrimSpace(hello.CompanionSource) != "" {
		facts.companionHost = proto.HostAgy
	}
	return agyRuntime{plainRuntime{facts}}
}

// launcher: the companion's own launcher runs a saved profile and a managed Antigravity launcher, not a shell wrapper.
func (agyRuntime) launcher(n *Node, name string) (string, bool) {
	if _, wrapper := discoveredAgyWrapperEnv(name); !wrapper && (strings.HasPrefix(name, agyProfilePrefix) || n.isManagedAgyLauncher(name)) {
		return agyAgent, true
	}
	return name, false
}

func (agyRuntime) modelEffort(n *Node, launcher, model, effort string) (string, string) {
	if model == "" || effort == "" {
		return model, effort
	}
	return n.agyRuntimeModelEffort(launcher, model, effort)
}

func (agyRuntime) readonlyOffer(n *Node) ([]string, bool) {
	sandbox, err := n.writes().AgyReadonlySandbox(nil, n.knownAgyDirs)
	if err != nil || len(sandbox) == 0 {
		return nil, false
	}
	return sandbox, true
}

// compose: the companion keeps a session's model and mode in memory only, so each message says them again.
func (agyRuntime) compose(n *Node, h *runtimeConn, session, model string, req *agentexec.SendRequest) {
	req.Model = model
	if req.Mode == "" && !n.runtimeAssistant(session) {
		req.Mode = runtimeextras.AgySendMode(n.runtimePermissionMode(h, session), n.agyRuntimeMode(session))
	}
}

type agyInfoSink map[string]any

func (s agyInfoSink) Has(k string) bool                                { _, ok := s[k]; return ok }
func (s agyInfoSink) String(k string) string                           { v, _ := s[k].(string); return v }
func (s agyInfoSink) SetString(k, v string)                            { s[k] = v }
func (s agyInfoSink) SetInt(k string, v int)                           { s[k] = v }
func (s agyInfoSink) SetBool(k string, v bool)                         { s[k] = v }
func (s agyInfoSink) SetTime(k string, v time.Time)                    { s[k] = v }
func (s agyInfoSink) SetBreakdown(k string, v *proto.ContextBreakdown) { s[k] = v }
func (s agyInfoSink) Delete(k string)                                  { delete(s, k) }

func (agyRuntime) describe(n *Node, h *runtimeConn, id string, row *proto.Session, conv, rootDir string, summary *proto.SwarmSummary, info map[string]any) {
	if row != nil {
		n.resolveAgyContextWindowIn(row, nil)
		agy.ApplyListedSessionInfo(row, n.runtimeAssistant(row.SessionID), runtimeextras.AgyShownMode(row.PermissionMode, n.agyRuntimeMode(row.SessionID)), agyInfoSink(info))
		return
	}
	if conv != "" {
		agy.ApplyUnlistedSessionInfo(n.agyUnlistedInfoDeps(h), id, conv, rootDir, summary, agyInfoSink(info))
	}
}

func (agyRuntime) refusedAuto(err error) bool { return runtimeextras.IsAgyAutoModeUnavailableErr(err) }

// keepsText: the machine's switch for the engine is off, or nobody has the session open (#26900).
func (agyRuntime) keepsText(n *Node, h *runtimeConn, session string) bool {
	return n.liveBook.AgyOff() || !n.hubWatches().On(h.serial, session)
}

func (agyRuntime) callError(err error, launcher string) error {
	return runtimeextras.NormalizeAgyPreExecError(true, err, cmp.Or(launcher, agyAgent))
}

// localPromptFiles reports whether this connection is the verified local built-in Antigravity companion sharing
// the node's filesystem, which is the only runtime allowed to attach task file references. The hello selected this
// agent, so the public flow asks the capability instead of comparing the agent name.
func (agyRuntime) localPromptFiles(n *Node, h *runtimeConn) bool {
	if n == nil || h == nil || !h.assistant() || h.remoteAgent() || !n.isBuiltinAgyRuntime(h) {
		return false
	}
	if n.runtimeHost != nil {
		h.mu.Lock()
		inst := h.hello.Instance
		peer := h.pid
		h.mu.Unlock()
		cur := n.runtimeHost.builtinAgyInstance()
		if cur == "" || cur != inst {
			return false
		}
		if spawned := n.runtimeHost.builtinAgyPID(); spawned > 0 && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
			if peer <= 0 || (peer != spawned && !strictDescendant(peer, spawned, parentPID)) {
				return false
			}
		}
	}
	return true
}

func (agyRuntime) startOptions(ctx context.Context, n *Node, h *runtimeConn, p runtimeStartParams, session string, readonly bool, params map[string]any) (account startAccount, err error) {
	if err := runtimeextras.ValidateRuntimeOrchestratorModel(p.Model, p.Orchestrator, refusal); err != nil {
		return account, err
	}
	if orch := p.Orchestrator.Normalized(); orch != nil {
		params["orchestrator"] = orch
	}
	ctx, account.session = sourceproxy.WithSessionSource(ctx, p.ModelSource, session, newUUID)
	if err := n.limitTurnParams(ctx, h, account.session, p.Launcher, params, readonly, true); err != nil {
		return account, err
	}
	sandbox, _ := params["readonly_sandbox"].([]string)
	account.sandboxed = len(sandbox) > 0
	if ch, ok := params["channel"].(*agyChannelSpec); ok && ch != nil {
		account.scope = ch.Scope
	}
	return account, nil
}

func (agyRuntime) limitTurn(ctx context.Context, n *Node, h *runtimeConn, sid, launcher string, req *agentexec.SendRequest, forceRO, setChannel bool) (err error) {
	enforceRO := forceRO || (sid != "" && n.isDispatchReadonly(sid))
	if enforceRO && !n.runtimeSupportsEnforcedReadonlyForLauncher(h, launcher) {
		return readonlyStartUnsupported()
	}
	ctx = n.withSessionAgySource(ctx, sid)
	var ch *agyChannelSpec
	if launcher != "" && (setChannel || enforceRO) {
		if ch, err = n.agyChannelForRuntime(ctx, h, launcher); err != nil {
			return err
		}
		if ch != nil && setChannel {
			req.Channel = ch
		}
	}
	if enforceRO {
		if req.ReadonlySandbox, err = n.writes().AgyReadonlySandbox(ch, n.knownAgyDirs); err != nil {
			return readonlyStartUnsupported()
		}
		req.EnforceReadonly = true
	}
	req.Channel, err = runtimeextras.AgyNativeMigrateChannel(ctx, true, !setChannel || (sid != "" && n.sessionFlags().Visitor(sid)), req.Channel)
	return err
}

// recordStart persists an explicit Antigravity mode because the companion keeps it in memory only.
func (agyRuntime) recordStart(n *Node, h *runtimeConn, s *proto.Session, p runtimeStartParams, start recordwire.AcceptedStart) {
	if s == nil || s.SessionID == "" || n.state == nil {
		return
	}
	managedAgy := p.Launcher != "" && p.Launcher != agyAgent
	src := sourceproxy.SafeIfSet(p.ModelSource)
	if src.Role != "" {
		src = sourceSession(src, s.SessionID)
	}
	if p.Resume == "" && p.PermissionMode == "" && !managedAgy && !start.Dispatch && src.Role == "" && !start.HasTaskInstructions {
		return
	}
	start.Launcher, start.Cwd, start.Dispatch = cmp.Or(p.Launcher, s.Launcher, agyAgent), cmp.Or(s.Cwd, p.Cwd), start.Dispatch || p.EnforceReadonly
	if p.Resume != "" {
		n.state.AcceptAgyResume(s.SessionID, start, src)
		return
	}
	mode, degraded, asked := runtimeextras.AgyStartModeDecision(start.Runtime != "", p.PermissionMode, s.PermissionMode)
	if asked {
		s.AutoDegraded = s.AutoDegraded || degraded
		n.setAutoDegraded(s.SessionID, degraded)
	}
	start.Model, start.Effort, start.Remote = modelswitch.RuntimeStartModel(h.agent(), p.Model, s.Model, start.InsteadModel, start.KeepDefaultModel), cmp.Or(s.Effort, p.Effort), h.remoteAgent()
	n.state.AcceptAgyStart(s.SessionID, start, mode, asked, degraded, src, managedAgy)
}

// listed: a session whose turn was cut sends its queue once the companion lists it again.
func (agyRuntime) listed(n *Node, h *runtimeConn, l []proto.Session) {
	if h.isDaemon() {
		return
	}
	owned := slices.DeleteFunc(slices.Clone(l), func(s proto.Session) bool { return n.runtimes.ownerOf(s.SessionID) != h })
	n.agyResume.Observe(h.serial, owned, n.stopCause, func(id string) error {
		p, _ := json.Marshal(map[string]any{"session_id": id, "source": "agy_resume_observe", "reason": "resume_queued"})
		_, e, _ := n.runtimeHandle(context.Background(), h, "session.queue.send_now", p)
		return e
	})
}

func (n *Node) agyUnlistedInfoDeps(h *runtimeConn) agy.UnlistedInfoDeps {
	listed := h == nil || h.listedSessions()
	return agy.NewUnlistedInfoDeps(
		n.sessionScope != nil, h != nil && h.agyDataDir() != "", listed,
		n.startWait(), agyPresenceNow, sessionassistant.UUIDPattern.MatchString, isAgyDesktopSessionID, agyHasConversation, n.agyDesktopRootFor,
		func(id, conv string) bool {
			r := n.starts.get(id)
			_, liveAgent := n.agent(id)
			if n.switching().UnderWay(id) || n.externalStarts.has(id) || n.startsBegun.within(id, n.startWait()) ||
				(r != nil && r.ended.IsZero()) || liveAgent ||
				(h != nil && n.runtimes != nil && (n.runtimes.underWay.MayBe(h.id(), id) || n.runtimes.agyTurnActive(h, id))) {
				return true
			}
			if conv == "" {
				return false
			}
			_, livePane := n.agyLivePanes()[conv]
			return livePane || n.agyHasRawPaneAttribution(conv)
		},
		func(id string) (record.View, bool) {
			if n.state == nil {
				return record.View{}, false
			}
			return n.state.Get(id)
		},
		agyPresenceLockProbe,
		func(conv string, writtenAt, now time.Time) bool {
			return n.runtimes != nil && n.runtimes.agyCompanionOwnsWrite(conv, writtenAt, now)
		},
		func(rootDir, conv, rel, id, stateModel, stateLauncher string) (agy.UnlistedMeta, bool) {
			u, ok := n.agyTranscriptMetaIn(rootDir, conv, time.Now().UTC(), rel)
			if !ok {
				return agy.UnlistedMeta{}, false
			}
			row := proto.Session{SessionID: id, Model: cmp.Or(u.Model(), stateModel), Launcher: stateLauncher}
			n.setAgyTranscriptContext(&row, u.agyTranscriptUsage)
			return agy.NewUnlistedMeta(
				u.ModTime(), u.Cwd(), u.First(), u.Model(),
				u.Compactions(), u.Turns(), u.ContextTokens(), u.OutputTokens(), u.HasUsage(), row.ContextBreakdown(),
			), true
		},
		promptTitle,
		func(id string) bool { return n.runtimeAssistant(id) || n.isAssistantSession(id) },
		func(id string) string { return runtimeextras.AgyShownMode("", n.agyRuntimeMode(id)) },
	)
}

func (n *Node) describeUnlistedAgySubagent(id, parent, parentConv, sub string, info map[string]any) {
	_, parentLive := n.agent(parent)
	var parentOwner *runtimeConn
	if !parentLive && n.runtimes != nil {
		if h := n.runtimes.ownerOf(parent); h != nil {
			parentOwner = h
			_, parentLive = h.row(parent)
		}
	}
	agy.ApplyUnlistedSubagentSessionInfo(
		n.agyUnlistedInfoDeps(parentOwner), n.agyUnlistedInfoDeps(nil),
		parentLive, id, parent, parentConv, n.agyRootFor(parentConv), sub, n.agyRootFor(sub), agyInfoSink(info),
	)
}
