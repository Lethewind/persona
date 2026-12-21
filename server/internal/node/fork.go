package node

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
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

// forkable checks for a native fork or a local Claude transcript that the node can copy.
func (n *Node) forkable(s proto.Session) bool { return n.forkableIn(s, nil) }

// forkableIn is forkable with the session list's guest-directory memo (sessionListIn). The guest checks read the disk,
// so they run last, only for a session that could otherwise be forked: the conditions are all required, so their
// order changes no answer (#24466 asked them first, for every row of every list).
func (n *Node) forkableIn(s proto.Session, pass *codexListPass) bool {
	if !forkTarget(s) {
		return false
	}
	var ok bool
	var t string
	if s.SourceKind == proto.SourceRuntime {
		if s.Capabilities != nil && s.Capabilities.Fork {
			ok = n.assistantOrigin(s.SessionID) != originInbox
		} else {
			t = n.runtimes.transcriptOf(s.SessionID)
			ok = t != "" && (s.Agent == "" || s.Agent == "claude") && !n.runtimeAssistantIn(s.SessionID, pass) && n.claudeTranscript(t, false) != ""
		}
	} else {
		switch s.SourceKind {
		case "", proto.SourceClaudeTerminal, proto.SourceClaudeDesktop, proto.SourceClaudeBg:
		default:
			return false
		}
		if _, codex := n.codexSource(s.SessionID); codex || (s.Agent != "" && s.Agent != "claude") || !validID(s.SessionID) || n.runtimeAssistantIn(s.SessionID, pass) {
			return false
		}
		ok = n.claudeTranscript(s.SessionID, false) != ""
	}
	if !ok {
		return false
	}
	if isGuest, _, _, _, _ := n.guestSessionInfoLookup(s.SessionID, s.Cwd, false, pass); isGuest {
		return false
	}
	if t != "" {
		if isGuest, _, _, _, _ := n.guestSessionInfoLookup(t, s.Cwd, false, pass); isGuest {
			return false
		}
	}
	return true
}

func forkTarget(s proto.Session) bool {
	return !s.Starting && !s.Archived && !s.IsSubagent && !strings.Contains(s.SessionID, subagentSep) && s.Agent != "codex"
}

// clearForkCap clears Capabilities.Fork on s copy-on-write so shared capability pointers from normalizeRuntimeRows
// are never mutated.
func clearForkCap(s *proto.Session) {
	if s == nil || s.Capabilities == nil || !s.Capabilities.Fork {
		return
	}
	cp := *s.Capabilities
	cp.Fork = false
	s.Capabilities = &cp
}

// claudeTranscript is session id's own Claude transcript (<id>.jsonl), or "". look: find it when it is not known yet;
// the session list does not (it has looked for every row already, and a glob per row on every rebuild is costly).
func (n *Node) claudeTranscript(id string, look bool) string {
	var p string
	if look {
		p = n.transcriptPath(id)
	} else {
		n.mu.Lock()
		p = n.paths[id]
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
	if isGuest, _, _, _, _ := n.guestSessionInfo(id, ""); isGuest {
		return "", false, refusal("fork_unsupported", "Guest sessions cannot be forked", nil)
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
	var st sessionState
	var recorded bool
	if n.state != nil {
		st, recorded = n.state.get(id)
	}
	src := n.claudeTranscript(id, true)
	if src == "" || !n.forkable(proto.Session{SessionID: id, Agent: a.Agent, IsSubagent: st.IsSubagent}) {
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
	profile := claudeTranscriptProfile(src)
	desktop := m.surface == transcript.SurfaceDesktop || desktopEntrypoint(outside.Entrypoint)
	var desktopCwd string
	if desktop && outside.Cwd == "" && n.sessionScope == nil {
		desktopCwd = readClaudeDesktopIndex(n.home).About[id].Cwd
	}
	cwd := claudeTranscriptCwd(src, st.Cwd, outside.Cwd, m.start, m.cwd, desktopCwd)
	if isGuest, _, _, _, _ := n.guestSessionInfo(id, cwd); isGuest || n.isGuestTranscriptPath(src) {
		return "", false, refusal("fork_unsupported", "Guest sessions cannot be forked", nil)
	}
	knownProject := outside.pid != 0 || desktop
	if !n.sessionScopeAllows(cwd) || n.listBlocked(id, firstNonEmpty(cwd, st.Cwd, m.cwd)) ||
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
	if o.asideOf != "" {
		// Keep the source's execution settings without making another supervisor or following future main-chat picks.
		if n.state != nil {
			mode, effort := n.currentModes(id, m)
			n.state.put(newID, sessionState{Launcher: st.Launcher, Cwd: st.Cwd, Model: st.Model, ModelFingerprint: st.ModelFingerprint,
				ModelEffort: st.ModelEffort, ConfigDir: st.ConfigDir, Origin: originAside, OriginKnown: true, SideOf: o.asideOf,
				AppMode: mode, AppModeExplicit: mode != "", AppEffort: effort, DispatchReadonly: st.DispatchReadonly, MCPPolicy: n.forkMCPPolicy(recorded, st.MCPPolicy, st.Launcher, st.Cwd),
				StartedAt: time.Now().UTC()})
		}
		n.forkMade(newID, dst)
		return newID, midTurn, nil
	}
	// Reuse the original transcript's profile, even if the computer now starts plain Claude through another one.
	next := sessionState{Launcher: st.Launcher, Cwd: st.Cwd, Model: st.Model, ModelFingerprint: st.ModelFingerprint, ModelEffort: st.ModelEffort, Guest: st.Guest, ConfigDir: st.ConfigDir, DispatchReadonly: st.DispatchReadonly}
	if identity.IsAssistantDir(st.Cwd) || n.isAssistantSession(id) {
		next.Origin, next.OriginKnown = st.Origin, st.OriginKnown
		next.SupervisionInstructions = st.SupervisionInstructions
		next.SupervisionRole = st.SupervisionRole
		next.StyleInstructions = st.StyleInstructions
		next.FollowsSetting = st.FollowsSetting
	} else if (!live || next.Launcher == "" || next.ConfigDir != "") && cwd != "" && profile != "" {
		// A session Persona did not start (typed in one of its terminals, or elsewhere) has no launcher on record, running
		// or not: the branch takes the one the node infers for it, the launcher its row shows, with what that launcher
		// sets (a gateway, IS_SANDBOX for a root account…), so it resumes where the original ran rather than on plain
		// claude (#22976).
		launcher, _ := n.resumeLauncher(st, id, sendOpts{})
		next.Launcher, _ = terminalLauncher(launcher, newID)
		next.Cwd, next.ConfigDir = cwd, n.branchProfile(profile, st.ConfigDir)
		next.Model = firstNonEmpty(st.Model, m.model)
		next.AppMode, next.AppEffort = n.currentModes(id, m)
		next.AppModeExplicit = next.AppMode != ""
	} else if !recorded {
		next.StartedAt = time.Now().UTC()
	}
	next.MCPPolicy = n.forkMCPPolicy(recorded, st.MCPPolicy, next.Launcher, next.Cwd)
	if n.state != nil {
		n.state.put(newID, next)
	}
	n.forkMade(newID, dst)
	return newID, false, nil
}

// branchProfile is the Claude profile a branch resumes in: its transcript's (profile), named so the resume finds it
// whatever the shell's default is. Claude Code's own default (~/.claude) stays unnamed unless the original's start
// named it (recorded): named, it is a second .claude.json inside ~/.claude and, on a Mac, another keychain login, so
// the branch would start signed out or at the first-run screens (docs/lessons/agents.md, plugins from a folder).
func (n *Node) branchProfile(profile, recorded string) string {
	if recorded == "" && sameScopePath(profile, filepath.Join(n.home, ".claude")) {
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

// forkResumeReasonMax bounds the reason a failed branch start reports, in runes: a few screen lines.
const forkResumeReasonMax = 600

// startFailureReason is what a failed start said (text: its error, often the last lines of its terminal) without the
// shell's echo of Persona's own start command (the start file, the session id it is anchored by, wrapped or not) and
// repeated lines.
func startFailureReason(text, id string) string {
	var lines []string
	seen := map[string]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || seen[line] || strings.Contains(line, startScriptPrefix) || id != "" && strings.Contains(id, line) {
			continue
		}
		seen[line] = true
		lines = append(lines, line)
	}
	reason := strings.Join(lines, "\n")
	if r := []rune(reason); len(r) > forkResumeReasonMax {
		reason = string(r[:forkResumeReasonMax]) + "…"
	}
	return reason
}

// Terminal-profile forks continue with the managed terminal even when the machine's default engine is a runtime.
func (n *Node) forkTerminal(ctx context.Context, id string) (context.Context, error) {
	if st, ok := n.state.get(id); ok && st.ConfigDir != "" && n.freshFork(id) && !n.isAssistantSession(id) {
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
	if isGuest, _, _, _, _ := n.guestSessionInfo(s.SessionID, s.Cwd); isGuest {
		return "", refusal("fork_unsupported", "Guest sessions cannot be forked", nil)
	}
	if h, _, _ := n.runtimes.belongs(s.SessionID); h != nil {
		h.mu.Lock()
		caps := h.hello.Caps
		h.mu.Unlock()
		if caps.Fork {
			if !forkTarget(s) || (s.Capabilities != nil && !s.Capabilities.Fork) {
				return "", refusal("fork_unsupported", "This session cannot be forked", nil)
			}
			return n.forkOnRuntime(ctx, h, s, at)
		}
	}
	t := n.runtimes.transcriptOf(s.SessionID)
	src := ""
	if t != "" {
		src = n.claudeTranscript(t, true)
		if isGuest, _, _, _, _ := n.guestSessionInfo(t, s.Cwd); isGuest || n.isGuestTranscriptPath(src) {
			return "", refusal("fork_unsupported", "Guest sessions cannot be forked", nil)
		}
	}
	if src == "" || !n.forkable(s) {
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
		sourceState, recorded := n.state.get(s.SessionID)
		n.state.put(newID, sessionState{Launcher: s.Launcher, Cwd: s.Cwd, Model: s.Model, DispatchReadonly: sourceState.DispatchReadonly,
			MCPPolicy: n.forkMCPPolicy(recorded, sourceState.MCPPolicy, s.Launcher, s.Cwd)})
	}
	n.forkMade(newID, dst)
	return newID, nil
}

func (n *Node) forkOnRuntime(ctx context.Context, h *runtimeConn, source proto.Session, at string) (string, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return "", err
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(source.SessionID, source.Cwd); isGuest {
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
	var st sessionState
	var recorded bool
	if n.state != nil {
		st, recorded = n.state.get(source.SessionID)
	}
	assistant := n.runtimeAssistant(source.SessionID)
	params := map[string]any{"session_id": source.SessionID, "at_item_id": at, "assistant": assistant}
	if assistant {
		if env := n.assistantEnvForRuntime(h, n.runtimeAssistantCwd(source.SessionID, source.Cwd, st), source.SessionID); env != nil {
			params["env"] = env
		}
	}
	if err := n.applyAgySessionParams(ctx, h, source.SessionID, st.Launcher, params, false, true); err != nil {
		return "", err
	}
	if h.agent() == agyAgent && assistant && st.IsMain && st.Guest == nil {
		if err := n.applyRuntimeWriteProfile(ctx, h, source.SessionID, source.Cwd, st, params); err != nil {
			return "", err
		}
	}
	startGen := h.currentProfileGen()
	finishAgy := n.runtimes.agyWorkBegin(h, "session.fork", source.SessionID)
	err := h.peer.Call(ctx, "session.fork", params, &out)
	finishAgy(err, false)
	if err != nil {
		return "", err
	}
	if !runtimeIDRe.MatchString(out.ID) || out.ID == source.SessionID || out.Session != nil && out.Session.SessionID != out.ID {
		return "", errors.New("runtime returned an invalid forked session")
	}
	if _, err := n.runtimes.claimAtGen(h, out.ID, isAgyDesktopSessionID(out.ID), startGen); err != nil {
		return "", err
	}
	persistFork := func() {
		if _, gerr := n.runtimes.checkPeerGen(h, isAgyDesktopSessionID(out.ID), startGen, true); gerr != nil {
			return
		}
		if assistant || out.Session != nil && identity.IsAssistantDir(out.Session.Cwd) {
			st.Cwd = firstNonEmpty(st.Cwd, source.Cwd)
			st.Launcher = firstNonEmpty(st.Launcher, source.Launcher)
			st.Model = firstNonEmpty(st.Model, source.Model)
			if out.Session != nil {
				st.Cwd = firstNonEmpty(st.Cwd, out.Session.Cwd)
				st.Launcher = firstNonEmpty(st.Launcher, out.Session.Launcher)
			}
			if n.state != nil {
				n.state.put(out.ID, sessionState{Cwd: st.Cwd, Launcher: st.Launcher, Model: st.Model,
					ModelFingerprint: st.ModelFingerprint, ModelEffort: st.ModelEffort, AppMode: st.AppMode, AppModeExplicit: st.AppModeExplicit, AppEffort: st.AppEffort,
					DispatchReadonly: st.DispatchReadonly,
					MCPPolicy:        n.forkMCPPolicy(recorded, st.MCPPolicy, st.Launcher, st.Cwd),
					RuntimeAssistant: true, RemoteAgent: st.RemoteAgent || h.remoteAgent(), Origin: st.Origin, OriginKnown: true, StartedAt: time.Now().UTC()})
			}
		} else if !h.isDaemon() {
			branch := out.Session
			if branch == nil {
				branch = &proto.Session{SessionID: out.ID}
			}
			startParams := runtimeStartParams{
				Cwd:             firstNonEmpty(st.Cwd, source.Cwd),
				Launcher:        firstNonEmpty(st.Launcher, source.Launcher),
				Model:           firstNonEmpty(st.Model, source.Model),
				Effort:          firstNonEmpty(st.ModelEffort, source.Effort),
				PermissionMode:  st.AppMode,
				EnforceReadonly: st.DispatchReadonly,
			}
			n.recordAgyRuntimeStart(h, branch, startParams)
			n.recordRuntimeStart(h, branch, startParams, "")
			if st.RemoteAgent && n.state != nil {
				n.state.update(out.ID, func(forked *sessionState) bool {
					if forked.RemoteAgent {
						return false
					}
					forked.RemoteAgent = true
					return true
				})
			}
		}
	}
	if out.Session != nil {
		if _, err := n.listStartedAtGenWith(h, startGen, *out.Session, "", func(*proto.Session) { persistFork() }); err != nil {
			return "", err
		}
	} else {
		persistFork()
	}
	return out.ID, nil
}

// forkMade lists a new branch at once: its transcript, however short, and its first message starting it.
func (n *Node) forkMade(newID, dst string) {
	n.setPath(newID, dst)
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
		n.state.update(newID, func(v *sessionState) bool {
			v.FreshFork = true
			return true
		})
	}
	offlineCache.Lock()
	offlineCache.at = time.Time{} // listed at once, not with the next scan
	offlineCache.Unlock()
	n.notifySessions()
}

// forkTitle is the copy's name: the original's (else its first prompt, cut to 40 characters) with the Chinese "Branch · " prefix in front,
// once.
func forkTitle(title, first string) string {
	title = strings.TrimSpace(title)
	if title == "" || title == "Claude Code" {
		title = snippet(first)
		if r := []rune(title); len(r) > 40 {
			title = string(r[:40]) + "…"
		}
	}
	if title == "" {
		return ""
	}
	if strings.HasPrefix(title, "分支 · ") {
		return title
	}
	return "分支 · " + title
}

// copyTranscriptUntil writes dst (a new file) with src's complete lines, oldID's sessionId replaced by newID, up to the
// end of the turn the line with uuid is in: the line before the next prompt the user typed. An empty uuid copies every
// line. A title adds a custom-title line, the name /rename would give it. whole: the copy ran to the end of src (the
// turn may still be going on). Lines are copied as they are, only the id swapped, so nothing else in them changes.
// Input queued after the turn's last reply that nothing answered (a /rename's reminder…) is the next interaction's,
// not the branch's: the copy ends before it (queuedAfterReply).
func copyTranscriptUntil(src, dst, oldID, newID, uuid, title string, snapshot os.FileInfo, settledOnly bool) (whole bool, err error) {
	in, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return false, err
	}
	limit := info.Size()
	if snapshot != nil {
		if !os.SameFile(info, snapshot) || limit < snapshot.Size() {
			return false, claudeTakeoverRefusal("changed")
		}
		limit = snapshot.Size()
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false, err
	}
	ok := false
	defer func() {
		if !ok {
			out.Close()
			_ = os.Remove(dst)
		}
	}()
	w := bufio.NewWriterSize(out, 1<<16)
	r := bufio.NewReaderSize(io.LimitReader(in, limit), 1<<16)
	found := uuid == ""
	var offset, settled, targetEnd int64
	var hasPrompt bool
	// queued: where meta input written after the turn's last reply starts, -1 while there is none (#23005)
	queued, replied := int64(-1), false
	oldKey := regexp.MustCompile(`("sessionId"[ \t]*:[ \t]*)"` + regexp.QuoteMeta(oldID) + `"`)
	newKey := []byte(`${1}"` + newID + `"`)
	whole = true
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if !bytes.HasSuffix(line, []byte("\n")) { // the end of the file, or a line still being written
			break
		}
		var e map[string]json.RawMessage
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		prompt := (settledOnly || uuid != "") && typedPrompt(e)
		if found && uuid != "" && prompt {
			whole = false
			break // the next turn starts here
		}
		match := !found && string(e["uuid"]) == `"`+uuid+`"`
		if match {
			found = true
		}
		if settledOnly && prompt {
			if hasPrompt {
				settled = offset // Older Claude transcripts may have no explicit turn-close records.
			}
			hasPrompt = true
		}
		before := offset
		n, err := w.Write(oldKey.ReplaceAll(line, newKey))
		if err != nil {
			return false, err
		}
		offset += int64(n)
		queued, replied = queuedAfterReply(e, before, queued, replied)
		if match {
			targetEnd = offset
		}
		if settledOnly && claudeForkTurnClosed(e) {
			settled = offset
		}
	}
	if !found {
		return false, refusal("fork_item_missing", "找不到要分支的那条消息", nil)
	}
	if offset == 0 {
		return false, errors.New("the conversation is empty")
	}
	cut := offset
	if settledOnly && whole && settled < offset {
		if settled == 0 || targetEnd > settled {
			return false, refusal("fork_turn_running", i18n.Err("claude-takeover.fork_turn_running").Error(), nil)
		}
		cut, whole = settled, false
	}
	if queued > 0 && queued >= targetEnd && queued < cut {
		cut = queued
	}
	if cut < offset {
		if err := w.Flush(); err != nil {
			return false, err
		}
		if err := out.Truncate(cut); err != nil {
			return false, err
		}
		if _, err := out.Seek(cut, io.SeekStart); err != nil {
			return false, err
		}
	}
	if title != "" {
		b, _ := json.Marshal(map[string]string{"type": "custom-title", "customTitle": title, "sessionId": newID})
		if _, err := w.Write(append(b, '\n')); err != nil {
			return false, err
		}
	}
	if err := w.Flush(); err != nil {
		return false, err
	}
	if err := out.Close(); err != nil {
		return false, err
	}
	ok = true
	return whole, nil
}

// queuedAfterReply follows the copy line by line (e, written at offset at): queued is where meta input that came after
// the last reply starts (-1: none), replied whether a reply is the last thing said. A conversation copied up to such
// input ends on a user line, and Claude Code, resuming it, writes a reply of its own ("No response requested.",
// model <synthetic>) in the branch before anything the user sends there (#23005). That input (the reminder a /rename
// queued during the turn leaves, and the bookkeeping chained after it) was queued for the next interaction, which
// the branch does not have. Meta input before the reply is the prompt's context and stays; so does anything after a
// prompt or a tool's result, which a reply would answer.
func queuedAfterReply(e map[string]json.RawMessage, at, queued int64, replied bool) (int64, bool) {
	if string(e["isSidechain"]) == "true" {
		return queued, replied
	}
	switch string(e["type"]) {
	case `"assistant"`:
		return -1, true
	case `"user"`:
		if string(e["isMeta"]) != "true" {
			return -1, false
		}
		if replied && queued < 0 {
			return at, true
		}
	}
	return queued, replied
}

func claudeForkTurnClosed(e map[string]json.RawMessage) bool {
	if string(e["isSidechain"]) == "true" {
		return false
	}
	switch string(e["type"]) {
	case `"system"`:
		return string(e["subtype"]) == `"turn_duration"` || string(e["subtype"]) == `"compact_boundary"`
	case `"assistant"`:
		var message struct {
			StopReason string `json:"stop_reason"`
		}
		return json.Unmarshal(e["message"], &message) == nil && (message.StopReason == "end_turn" || message.StopReason == "stop_sequence")
	default:
		return false
	}
}

// assistantBusy: id is an assistant conversation answering right now.
func (n *Node) assistantBusy(id string) bool {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || !p.alive() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.busy
}

// typedPrompt: the transcript line is a message the user sent (a turn's start), not a tool's result, a hook's note or
// a subagent's line.
func typedPrompt(e map[string]json.RawMessage) bool {
	if string(e["type"]) != `"user"` || string(e["isMeta"]) == "true" || string(e["isSidechain"]) == "true" {
		return false
	}
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(e["message"], &m) != nil {
		return false
	}
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		return true
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(m.Content, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			return true
		}
	}
	return false
}
