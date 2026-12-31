package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate/runtimebind"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Forking a conversation ("Branch to New Chat", #2137): a new Claude Code session that knows the conversation up to one of its
// replies, the original untouched. The transcript is copied under a new id up to the end of the turn that reply is in
// (so no tool call is cut from its result) and the copy is an offline session like any other: the next message to it
// resumes it (claude --resume <new id>) in a new tab, or in the assistant's process for an assistant conversation.
// `claude --resume --fork-session` copies the whole conversation only, and --resume-session-at, which would cut it,
// is not honoured by an interactive claude (tried 2026-11-05), so the node makes the copy itself.

// forkableIn checks for a native fork or a local Claude transcript that the node can copy. The guest checks read the disk,
// so they run last, only for a session that could otherwise be forked: the conditions are all required, so their
// order changes no answer (#24466 asked them first, for every row of every list).
func (n *Node) forkableIn(s proto.Session, pass *listRound) bool {
	if !runtimeextras.ForkTarget(s) {
		return false
	}
	var ok bool
	var t string
	copied, copies := n.cli(s.Agent).(transcriptForker)
	if s.SourceKind == proto.SourceRuntime {
		if s.Capabilities != nil && s.Capabilities.Fork {
			ok = n.assistantOrigin(s.SessionID) != originInbox
		} else {
			t = n.runtimes.TranscriptOf(s.SessionID)
			ok = t != "" && copies && !n.runtimeAssistantIn(s.SessionID, pass) && copied.forkSource(t) != ""
		}
	} else {
		switch s.SourceKind {
		case "", proto.SourceClaudeTerminal, proto.SourceClaudeDesktop, proto.SourceClaudeBg:
		default:
			return false
		}
		if _, codex := n.codexSource(s.SessionID); codex || !copies || !validID(s.SessionID) || n.runtimeAssistantIn(s.SessionID, pass) {
			return false
		}
		ok = copied.forkSource(s.SessionID) != ""
	}
	if !ok {
		return false
	}
	if isGuest, _, _, _, _ := n.guests(pass).Lookup(s.SessionID, s.Cwd, false); isGuest {
		return false
	}
	if t != "" {
		if isGuest, _, _, _, _ := n.guests(pass).Lookup(t, s.Cwd, false); isGuest {
			return false
		}
	}
	return true
}

// transcriptForker is a CLI whose transcript the node copies into a branch: that of id, "" when it is not known.
type transcriptForker interface{ forkSource(id string) string }

func (c claudeCLI) forkSource(id string) string { return c.n.claudeTranscript(id, false) }

// claudeTranscript is session id's own Claude transcript (<id>.jsonl), or "". look: find it when it is not known yet;
// the session list does not (it has looked for every row already, and a glob per row on every rebuild is costly).
func (n *Node) claudeTranscript(id string, look bool) string {
	var p string
	if look {
		p = n.transcriptPath(id)
	} else {
		n.mu.Lock()
		p = n.localTranscripts.Paths().Path(id)
		n.mu.Unlock()
	}
	if p == "" || filepath.Base(p) != id+".jsonl" {
		return ""
	}
	return p
}

// fork copies session id's transcript up to the turn of item at (a transcript item id, "<uuid>#<n>"). An empty at
// copies the latest persisted turn, excluding an open turn still being written by an external process.
func (n *Node) fork(ctx context.Context, id, at string) (string, error) {
	newID, _, err := n.forkWith(ctx, id, at, forkOptions{})
	return newID, err
}

// forkOptions are what an assistant side chat (assistant_aside.go) asks of a fork beyond a Branch's.
type forkOptions struct {
	newID string // the copy's id, chosen by the manager (it notes the side's origin before the copy exists)
	title string // the copy's name instead of the Branch's
	// asideOf: the copy is a side chat of this conversation. Its state carries the side's origin and link, and
	// none of the conversation's roles; a turn still running is left out (the copy ends at the last finished one)
	// instead of refusing the fork.
	asideOf string
}

// forkWith is fork with options. midTurn: the copy ends at the last finished turn because one was still running.
func (n *Node) forkWith(ctx context.Context, id, at string, o forkOptions) (newID string, midTurn bool, err error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return "", false, err
	}
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(id, ""); isGuest {
		return "", false, refusal("fork_unsupported", "Guest sessions cannot be forked", nil)
	}
	if n.sessionFlags().Visitor(id) {
		return "", false, refusal("fork_unsupported", "Visitor sessions cannot be forked", nil)
	}
	if h, _, _ := n.runtimes.belongs(id); n.readonlyForkBlocked(h, id) {
		return "", false, readonlyStartUnsupported()
	}
	if h, _, _ := n.runtimes.belongs(id); h != nil {
		if o.asideOf != "" {
			return "", false, refusal("fork_unsupported", "A side chat of a runtime's conversation is not supported yet", nil)
		}
		s, ok := h.row(id)
		if !ok {
			h.mu.Lock()
			s = proto.Session{SessionID: id, SourceKind: proto.SourceRuntime, Agent: h.hello.Agent}
			h.mu.Unlock()
		}
		newID, err := n.forkRuntime(ctx, s, at)
		return newID, false, err
	}
	if !validID(id) {
		return "", false, fmt.Errorf("invalid session id %q", id)
	}
	a, live := n.agent(id)
	var st record.View
	var recorded bool
	if n.state != nil {
		st, recorded = n.state.Get(id)
	}
	from := st.ForkSource()
	src := n.claudeTranscript(id, true)
	if src == "" || !n.forkableIn(proto.Session{SessionID: id, Agent: a.Agent, IsSubagent: st.IsSubagent()}, nil) {
		return "", false, refusal("fork_unsupported", "这个会话不能分支：只支持 Claude Code 的会话", nil)
	}
	file, err := os.Lstat(src)
	if err != nil || !file.Mode().IsRegular() {
		return "", false, refusal("fork_unsupported", i18n.Err("claude-takeover.fork_transcript").Error(), nil)
	}
	m := n.meta(src, file)
	var outside claudeProc
	if !live {
		outside, _ = n.liveClaudeByIDIn(id, nil)
		if outside.Spare || outside.ParkedJobID != "" {
			outside = claudeProc{}
		}
	}
	profile := claude.TranscriptProfile(src)
	desktop := m.surface == transcript.SurfaceDesktop || claude.IsDesktopEntrypoint(outside.Entrypoint)
	var desktopCwd string
	if desktop && outside.Cwd == "" && n.sessionScope == nil {
		desktopCwd = claudedesktop.ReadIndex(n.home).About[id].Cwd
	}
	cwd := claude.TranscriptCwd(src, []string{st.Cwd(), outside.Cwd, m.start, m.cwd, desktopCwd}, sessionassistant.ClaudeProjectName)
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(id, cwd); isGuest || n.guestPaths(nil).GuestTranscript(src) {
		return "", false, refusal("fork_unsupported", "Guest sessions cannot be forked", nil)
	}
	knownProject := outside.pid != 0 || desktop
	if !n.sessionScopeAllows(cwd) || n.listBlockedIn(id, firstNonEmpty(cwd, st.Cwd(), m.cwd), nil) ||
		knownProject && (profile == "" || cwd == "") {
		return "", false, refusal("fork_unsupported", i18n.Err("claude-takeover.fork_project").Error(), nil)
	}
	uuid, _, _ := strings.Cut(at, "#")
	newID = newUUID()
	if o.newID != "" {
		if !validID(o.newID) {
			return "", false, fmt.Errorf("invalid session id %q", o.newID)
		}
		newID = o.newID
	}
	dst := filepath.Join(filepath.Dir(src), newID+".jsonl")
	// Outside sessions can still be writing without any of our hooks. Use only a completed turn when their
	// registry does not show them at rest. A stable size bounds the copy even if a new append arrives during it.
	outstandingTurn := outside.pid != 0 && outside.Status != "idle" && outside.Status != "shell"
	// A side chat opened while its conversation answers copies the turns already finished (the bounded copy cuts at
	// the last turn's close), rather than waiting for the turn as a Branch does.
	asideRunning := o.asideOf != "" && (live && a.AgentStatus == proto.StatusWorking || n.assistantBusy(id))
	title := forkTitle(m.title, m.first)
	if o.title != "" {
		title = o.title
	}
	whole, err := copyTranscriptUntil(src, dst, id, newID, uuid, title, file, outstandingTurn || asideRunning)
	if err != nil {
		return "", false, err
	}
	if whole && !asideRunning && (live && a.AgentStatus == proto.StatusWorking || n.assistantBusy(id)) {
		// The turn is still being written: the copy could end on a tool call without its result.
		_ = os.Remove(dst)
		return "", false, refusal("fork_turn_running", "这一轮还没做完，等它停下再分支", nil)
	}
	midTurn = asideRunning && !whole
	exposure := mcpcatalog.NewAgentExposure(n.dir, n.home, n.logf)
	forkModel := modelswitch.InheritedModel(nil, firstNonEmpty(n.pickedModel(id), st.Model()), "", true, false)
	forkFP, forkEff := modelswitch.InheritedModelFingerprint(forkModel, st.Model(), st.ModelFingerprint(), agySameModel), modelswitch.InheritedModelEffort(forkModel, st.Model(), st.ModelEffort(), agySameModel)
	if o.asideOf != "" {
		// Keep the source's execution settings without making another supervisor or following future main-chat picks.
		if n.state != nil {
			mode, effort := n.currentModes(id, m)
			from.Model, from.Fingerprint, from.Effort = forkModel, forkFP, forkEff
			limits := recordwire.ForkLimits{Boundary: n.sessionBoundaryConstraints(id), Policy: exposure.ForFork(st, recorded, st.Launcher(), st.Cwd())}
			n.state.ForkAside(newID, o.asideOf, from, mode, effort, limits, time.Now().UTC())
		}
		n.forkMade(newID, dst)
		return newID, midTurn, nil
	}
	if n.state != nil {
		from.Model, from.Fingerprint, from.Effort = forkModel, forkFP, forkEff
		limits := recordwire.ForkLimits{Boundary: n.sessionBoundaryConstraints(id)}
		assistant := identity.IsAssistantDir(st.Cwd()) || n.isAssistantSession(id)
		profileFork := (!live || st.Launcher() == "" || st.ConfigDir() != "") && cwd != "" && profile != ""
		guest := slices.Clone(st.Guest())
		if assistant || !profileFork {
			var startedAt time.Time
			if !assistant && !recorded {
				startedAt = time.Now().UTC()
			}
			limits.Policy = exposure.ForFork(st, recorded, st.Launcher(), st.Cwd())
			n.state.ForkLocal(newID, from, assistant, guest, limits, startedAt)
		} else {
			launcher, _ := n.resumeLauncher(st, id, sendOpts{})
			launcher, _ = terminalLauncher(launcher, newID)
			config := n.branchProfile(profile, st.ConfigDir())
			_, owned := n.state.PersonaStart(id)
			model := modelswitch.InheritedModel(nil, forkModel, m.model, owned, false)
			from.Model, from.Fingerprint, from.Effort = model, modelswitch.InheritedModelFingerprint(model, st.Model(), st.ModelFingerprint(), agySameModel), modelswitch.InheritedModelEffort(model, st.Model(), st.ModelEffort(), agySameModel)
			mode, effort := n.currentModes(id, m)
			limits.Policy = exposure.ForFork(st, recorded, launcher, cwd)
			n.state.ForkProfile(newID, from, recordwire.ForkProfile{Launcher: launcher, Cwd: cwd, Config: config, Model: model, Mode: mode, Effort: effort}, guest, limits)
		}
	}
	n.forkMade(newID, dst)
	return newID, false, nil
}

// branchProfile is the Claude profile a branch resumes in: its transcript's (profile), named so the resume finds it
// whatever the shell's default is. Claude Code's own default (~/.claude) stays unnamed unless the original's start
// named it (recorded): named, it is a second .claude.json inside ~/.claude and, on a Mac, another keychain login, so
// the branch would start signed out or at the first-run screens (docs/lessons/agents.md, plugins from a folder).
func (n *Node) branchProfile(profile, recorded string) string {
	if recorded == "" && nodeassistant.SameScopePath(profile, filepath.Join(n.home, ".claude")) {
		return ""
	}
	return profile
}

// forkResumeFailed is err, the start of a branch its first message could not make, as that message's refusal
// (#22976): nothing was typed, and the reason goes with it (data.detail, proto.CodeForkResumeFailed) so the branch's
// chat says why, not the generic "the computer could not do it". A refusal the hub words already (a launcher the
// terminal does not have, a terminal not ready…), one that may have been typed, and a call given up keep their own.
func forkResumeFailed(ctx context.Context, id string, err error) error {
	var re *rpc.Error
	if ctx.Err() != nil || maybeDelivered(err) || errors.As(err, &re) && re.Code != "" && re.Code != "internal" {
		return err
	}
	reason := startFailureReason(err.Error(), id)
	log.Printf("send %s: the branch could not be resumed, nothing typed: %s", id, strings.ReplaceAll(reason, "\n", " | "))
	return refusal(proto.CodeForkResumeFailed, i18n.T(i18n.From(ctx), "rpc-errors.fork_resume_failed", i18n.Args{"detail": reason}),
		map[string]any{"detail": reason})
}
func startFailureReason(text, id string) string {
	return runtimeextras.StartFailureReason(text, id, startScriptPrefix)
}

// Terminal-profile forks continue with the managed terminal even when the machine's default engine is a runtime.
func (n *Node) forkTerminal(ctx context.Context, id string) (context.Context, error) {
	if st, ok := n.state.Get(id); ok && st.ConfigDir() != "" && n.freshFork(id) && !n.isAssistantSession(id) {
		return n.takeoverHost(ctx)
	}
	return ctx, nil
}

// forkRuntime delegates to a runtime that can fork, or copies the Claude transcript it names (#6298). The copy is of that
// transcript, under a new Claude session id, named after the session. Like any branch it is an offline Claude session;
// its first message continues it with the machine's engine (on a Paseo machine Paseo takes it over, runtimecontrol.go).
// The node keeps state for it (its directory, model and launcher): the copy reads like the runtime's own runs of Claude
// Code's command line, which the offline list leaves out, and a session the node keeps state for is listed
// (claude_oneshot.go). The launcher is the one the session ran on (Paseo: its provider), which the takeover asks for:
// without it Paseo went on with whichever Claude provider ran last, maybe another account's (#8130).
func (n *Node) forkRuntime(ctx context.Context, s proto.Session, at string) (string, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return "", err
	}
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(s.SessionID, s.Cwd); isGuest {
		return "", refusal("fork_unsupported", "Guest sessions cannot be forked", nil)
	}
	h, _, _ := n.runtimes.belongs(s.SessionID)
	if n.readonlyForkBlocked(h, s.SessionID) {
		return "", readonlyStartUnsupported()
	}
	if h != nil {
		h.mu.Lock()
		caps := h.hello.Caps
		h.mu.Unlock()
		if caps.Fork {
			if !runtimeextras.ForkTarget(s) || (s.Capabilities != nil && !s.Capabilities.Fork) {
				return "", refusal("fork_unsupported", "This session cannot be forked", nil)
			}
			return n.forkOnRuntime(ctx, h, s, at)
		}
	}
	t := n.runtimes.TranscriptOf(s.SessionID)
	src := ""
	if t != "" {
		src = n.claudeTranscript(t, true)
		if isGuest, _, _, _, _ := n.guests(nil).Resolve(t, s.Cwd); isGuest || n.guestPaths(nil).GuestTranscript(src) {
			return "", refusal("fork_unsupported", "Guest sessions cannot be forked", nil)
		}
	}
	if src == "" || !n.forkableIn(s, nil) {
		return "", refusal("fork_unsupported", "这个会话不能分支：只支持 Claude Code 的会话", nil)
	}
	uuid, _, _ := strings.Cut(at, "#")
	newID := newUUID()
	dst := filepath.Join(filepath.Dir(src), newID+".jsonl")
	var first string
	if st, err := os.Stat(src); err == nil {
		first = n.meta(src, st).first
	}
	whole, err := copyTranscriptUntil(src, dst, t, newID, uuid, forkTitle(s.Title, first), nil, false)
	if err != nil {
		return "", err
	}
	if whole && (s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked) {
		// The turn is still being written: the copy could end on a tool call without its result.
		_ = os.Remove(dst)
		return "", refusal("fork_turn_running", "这一轮还没做完，等它停下再分支", nil)
	}
	if n.state != nil {
		sourceState, recorded := n.state.Get(s.SessionID)
		_, owned := n.state.PersonaStart(s.SessionID)
		inherited := modelswitch.InheritedModel(s.RequestedModel, firstNonEmpty(n.pickedModel(s.SessionID), sourceState.Model()), s.Model, owned, false)
		launcher, cwd := firstNonEmpty(s.Launcher, sourceState.Launcher()), firstNonEmpty(s.Cwd, sourceState.Cwd())
		limits := recordwire.ForkLimits{Boundary: n.sessionBoundaryConstraints(s.SessionID), Policy: mcpcatalog.NewAgentExposure(n.dir, n.home, n.logf).ForFork(sourceState, recorded, launcher, cwd)}
		n.state.ForkTranscript(newID, launcher, cwd, inherited, sourceState.DispatchReadonly(), limits)
	}
	n.forkMade(newID, dst)
	return newID, nil
}

func (n *Node) forkOnRuntime(ctx context.Context, h *runtimeConn, source proto.Session, at string) (string, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return "", err
	}
	if isGuest, _, _, _, _ := n.guests(nil).Resolve(source.SessionID, source.Cwd); isGuest {
		return "", refusal("fork_unsupported", "Guest sessions cannot be forked", nil)
	}
	if n.assistantOrigin(source.SessionID) == originInbox {
		return "", refusal("fork_unsupported", "Inbox sessions cannot be forked", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, runtimeCallTimeout)
	defer cancel()
	var out struct {
		ID      string         `json:"session_id"`
		Session *proto.Session `json:"session"`
	}
	var st record.View
	var recorded bool
	if n.state != nil {
		st, recorded = n.state.Get(source.SessionID)
	}
	from := st.ForkSource()
	_, isEngine := engineRuntimes[h.id()]
	roIDs := n.readonlySessionIDs(h, source.SessionID)
	_, boundRuntime, _, dispatchReadonly, conflict, _ := n.readonlyCallBinding(h, source.SessionID)
	if conflict || n.runtimes.isPendingReadonly(roIDs...) {
		return "", readonlyStartUnsupported()
	}
	sourceEnforce := boundRuntime != "" || (dispatchReadonly && !isEngine && h.enforcesReadonly())
	startGen, startCapGen := h.currentProfileGen(), h.currentCapGen()
	if sourceEnforce {
		if err := n.verifyRuntimeEnforcedReadonlyCall(h, roIDs, st, startGen, startCapGen); err != nil {
			return "", err
		}
	}
	assistant := n.runtimeAssistant(source.SessionID)
	params := map[string]any{"session_id": source.SessionID, "at_item_id": at, "assistant": assistant}
	if assistant {
		if env := n.assistantEnvForRuntime(h, n.runtimeAssistantCwd(source.SessionID, source.Cwd, st), source.SessionID); env != nil {
			params["env"] = env
		}
	}
	forkSandbox := false
	if sourceEnforce && h.traits().readonlySandbox {
		if err := n.limitTurnParams(ctx, h, source.SessionID, st.Launcher(), params, true, true); err != nil {
			return "", err
		}
		sandbox, ok := params["readonly_sandbox"].([]string)
		if !ok || len(sandbox) == 0 {
			return "", readonlyStartUnsupported()
		}
		forkSandbox = true
	} else if err := n.limitTurnParams(ctx, h, source.SessionID, st.Launcher(), params, false, true); err != nil {
		return "", err
	} else if sourceEnforce && !isEngine {
		params["enforce_readonly"] = true
	}
	if h.traits().writeProfile && assistant && st.IsMain() && st.Guest() == nil {
		if err := n.applyRuntimeWriteProfile(ctx, h, source.SessionID, source.Cwd, st, params); err != nil {
			return "", err
		}
	}
	curRO := n.readonlySessionIDs(h, source.SessionID)
	forkStrict := sourceEnforce && !isEngine
	b := n.runtimes
	var start runtimebind.Start
	var startAllowed bool
	roForkOK, roForkID, roForkRowID := false, "", ""
	if forkStrict {
		allowRO := func() bool {
			curIDs := runtimeextras.AppendTrustedSessionIDs(curRO, n.trustedSandboxSessionIDs, source.SessionID)
			requestedLauncher := cmp.Or(st.Launcher(), h.helloLauncher())
			return runtimeextras.ReadonlyStartWindowForIDs(h.currentProfileGen(), h.currentCapGen(), startGen, startCapGen, b.roStarts.Pending, n.readonlyBindingForSessionIDs, n.readonlyLauncherForIDs, n.trustedSandboxSessionIDs, curIDs, nil, h.id(), forkSandbox, h.traits().readonlySandbox, h.agySandboxSentLocked(), runtimeextras.OtherOwner(b.owner, h, source.SessionID), requestedLauncher, n.runtimeSupportsEnforcedReadonlyForLauncher(h, requestedLauncher))
		}
		if start, startAllowed = b.beginReadonlyStart(h, allowRO); !startAllowed {
			return "", readonlyStartUnsupported()
		}
		defer func() { b.finishReadonlyStart(start, roForkOK, roForkID, roForkRowID) }()
	} else {
		start, startAllowed = b.beginPlainStart(h, "", curRO, func() bool {
			return runtimeextras.PlainStartAllowed(h.currentProfileGen(), h.currentCapGen(), startGen, startCapGen, b.roStarts.Pending, n.readonlyBindingForSessionIDs, curRO, isEngine && dispatchReadonly, n.trustedSandboxSessionIDs, source.SessionID)
		})
		if !startAllowed {
			return "", readonlyStartUnsupported()
		}
	}
	finishAgy := n.runtimes.agyWorkBegin(h, "session.fork", source.SessionID)
	err := h.peer.Call(ctx, "session.fork", params, &out)
	finishAgy(err, false)
	if err != nil {
		return "", err
	}
	if forkStrict {
		roForkID, roForkRowID = runtimeextras.ForkCandidateIDs(source.SessionID, out.ID, out.Session, runtimeIDRe.MatchString, n.readonlyExcludedID(h, start))
	}
	if forkStrict && (start.AlreadyOwned(out.ID) || out.Session != nil && start.AlreadyOwned(out.Session.SessionID)) {
		return "", readonlyStartUnsupported()
	}
	if !runtimeIDRe.MatchString(out.ID) || out.ID == source.SessionID || out.Session != nil && out.Session.SessionID != out.ID {
		return "", errors.New("runtime returned an invalid forked session")
	}
	if forkStrict && out.Session != nil && out.Session.StartError != "" {
		return "", fmt.Errorf("%s: %s", h.label(), out.Session.StartError)
	}
	persistFork := func() {
		_, owned := n.state.PersonaStart(source.SessionID)
		inheritedModel := modelswitch.InheritedModelForAgent(h.agent(), proto.SourceRuntime, source.RequestedModel, firstNonEmpty(n.pickedModel(source.SessionID), st.Model()), source.Model, owned)
		inheritedFP, inheritedEffort := modelswitch.InheritedModelFingerprint(inheritedModel, st.Model(), st.ModelFingerprint(), agySameModel), modelswitch.InheritedModelEffort(inheritedModel, st.Model(), st.ModelEffort(), agySameModel)
		if assistant || out.Session != nil && identity.IsAssistantDir(out.Session.Cwd) {
			cwd, launcher := firstNonEmpty(st.Cwd(), source.Cwd), firstNonEmpty(st.Launcher(), source.Launcher)
			if out.Session != nil {
				cwd, launcher = firstNonEmpty(cwd, out.Session.Cwd), firstNonEmpty(launcher, out.Session.Launcher)
			}
			forkBinding := ""
			if forkStrict {
				forkBinding = cmp.Or(boundRuntime, h.id())
			}
			if n.state != nil {
				from.Model, from.Fingerprint, from.Effort = inheritedModel, inheritedFP, inheritedEffort
				limits := recordwire.ForkLimits{
					Boundary: n.sessionBoundaryConstraints(source.SessionID),
					Policy:   mcpcatalog.NewAgentExposure(n.dir, n.home, n.logf).ForFork(st, recorded, launcher, cwd),
				}
				n.state.ForkRuntimeAssistant(out.ID, from, recordwire.RuntimeFork{Launcher: launcher, Cwd: cwd, Model: inheritedModel, Binding: forkBinding,
					Enforced: sourceEnforce, Sandbox: forkSandbox, Remote: st.RemoteAgent() || h.remoteAgent()}, limits, time.Now().UTC())
			}
		} else if !h.isDaemon() {
			branch := cmp.Or(out.Session, &proto.Session{SessionID: out.ID})
			forkEvidence := recordwire.AcceptedStart{Runtime: runtimeextras.ReadonlyRuntimeBinding(forkStrict, h.id()), Sandbox: forkSandbox, Dispatch: forkStrict || st.DispatchReadonly(), KeepDefaultModel: modelswitch.KeepRuntimeDefaultModel(h.agent(), owned, inheritedModel)}
			startParams := runtimeStartParams{Cwd: firstNonEmpty(st.Cwd(), source.Cwd), Launcher: firstNonEmpty(st.Launcher(), source.Launcher), Model: inheritedModel, Effort: firstNonEmpty(inheritedEffort, source.Effort), PermissionMode: st.AppMode(), EnforceReadonly: forkStrict}
			h.runs().recordStart(n, h, branch, startParams, forkEvidence)
			n.recordRuntimeStart(h, branch, startParams, "", forkEvidence)
			n.applySessionBoundaryConstraints(out.ID, n.sessionBoundaryConstraints(source.SessionID))
			if st.RemoteAgent() && n.state != nil {
				n.state.AcceptRemote(out.ID)
			}
		}
	}
	if out.Session != nil {
		if owner := n.runtimes.ownerOf(out.ID); !forkStrict && owner != nil && owner != h {
			return "", n.runtimeAway(ctx, h.label())
		}
		if _, err := n.listStartedAtGenWith(h, startGen, startCapGen, start, false, true, *out.Session, "", func(*proto.Session) { persistFork() }); err != nil {
			return "", err
		}
	} else {
		bindingFacts := func(ids []string) func() ([]string, string, bool, bool) {
			return func() ([]string, string, bool, bool) {
				rt, _, dispatch, _, conflict := n.readonlyBindingForSessionIDs(ids...)
				return ids, rt, dispatch, conflict
			}
		}
		targetIDs := n.readonlySessionIDs(h, out.ID)
		stateBindingFacts := func() ([]string, string, bool, bool) {
			ids := n.trustedSandboxSessionIDs(out.ID)
			rt, _, dispatch, _, conflict := n.readonlyBindingForSessionIDs(ids...)
			return ids, rt, dispatch, conflict
		}
		if err := n.runtimes.acceptForkID(h, out.ID, isAgyDesktopSessionID(out.ID), startGen, startCapGen, start, bindingFacts(targetIDs), stateBindingFacts, persistFork); err != nil {
			return "", err
		}
	}
	roForkOK, roForkID = true, out.ID
	return out.ID, nil
}

// forkMade lists a new branch at once: its transcript, however short, and its first message starting it.
func (n *Node) forkMade(newID, dst string) {
	n.localTranscripts.Paths().SetNow(newID, dst)
	n.mu.Lock()
	if n.forked == nil {
		n.forked = map[string]bool{}
	}
	n.forked[newID] = true // listed however short it is (scanOffline skips files under 2 KB)
	if n.freshForks == nil {
		n.freshForks = map[string]bool{}
	}
	n.freshForks[newID] = true // its first message starts it (stopped.go)
	n.mu.Unlock()
	// and so after a node restart too: the mark goes with the branch's state (#23004). An assistant conversation's
	// branch is its manager's to resume and is never taken for a stopped Agent: no mark to keep there.
	if !n.isAssistantSession(newID) && n.state != nil {
		n.state.MarkFreshFork(newID)
	}
	offlineCache.Lock()
	offlineCache.at = time.Time{} // listed at once, not with the next scan
	offlineCache.Unlock()
	n.notifySessions()
}
func forkTitle(title, first string) string {
	return runtimeextras.ForkTitle(title, first, "分支 · ")
}
func copyTranscriptUntil(src, dst, oldID, newID, uuid, title string, snapshot os.FileInfo, settledOnly bool) (bool, error) {
	whole, err := runtimeextras.CopyTranscriptUntil(src, dst, oldID, newID, uuid, title, snapshot, settledOnly)
	switch {
	case errors.Is(err, runtimeextras.ErrTranscriptChanged):
		return false, claudeTakeoverRefusal("changed")
	case errors.Is(err, runtimeextras.ErrTranscriptItemMissing):
		return false, refusal("fork_item_missing", "找不到要分支的那条消息", nil)
	case errors.Is(err, runtimeextras.ErrTranscriptTurnRunning):
		return false, refusal("fork_turn_running", i18n.Err("claude-takeover.fork_turn_running").Error(), nil)
	default:
		return whole, err
	}
}

const forkResumeReasonMax = 600

func (n *Node) assistantBusy(id string) bool {
	return n.Assistants().Status(id).Busy
}
