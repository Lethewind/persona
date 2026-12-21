package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// claudeTakeovers is the token -> plan handoff book; its mutex, expiry and
// one-shot semantics live in agentexec/claude.TakeoverBook.
type claudeTakeovers = claude.TakeoverBook[claudeTakeoverPlan]

type claudeTakeoverSource struct {
	path    string
	file    os.FileInfo
	desktop bool
	resume  resumed
}

type claudeTakeoverPlan struct {
	source claudeTakeoverSource
	writer claudeTakeoverWriter
}

func claudeTakeoverRefusal(key string) error {
	return refusal("claude_takeover_"+key, i18n.Err("claude-takeover."+key).Error(), nil)
}

// The session row is an availability hint. The node checks the transcript and live writer again on both requests.
func (n *Node) claudeTakeoverRow(s *proto.Session) {
	if !s.CanFork || s.Assistant || s.Agent != "claude" || n.freshFork(s.SessionID) {
		return
	}
	state := proto.ClaudeTakeover{CanResume: true}
	switch s.SourceKind {
	case proto.SourceClaudeTerminal:
		state.Running = true
		if !canStopClaudeWriter {
			state.CanResume, state.Reason = false, proto.ClaudeTakeoverUnavailable
		}
	case proto.SourceClaudeDesktop:
		state.Running = s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted
		state.CanResume, state.Reason = false, proto.ClaudeTakeoverDesktop
	case proto.SourceClaudeBg:
		state.Running, state.CanResume, state.Reason = true, false, proto.ClaudeTakeoverUnavailable
	case "":
		if s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted {
			return
		}
	default:
		return
	}
	if _, err := n.takeoverHost(context.Background()); err != nil {
		return
	}
	if s.Capabilities == nil {
		// An offline row not marked stopped has legacy capabilities; keep those intact.
		return
	}
	caps := *s.Capabilities
	caps.ClaudeTakeover = &state
	s.Capabilities = &caps
}

func claudeTranscriptProfile(path string) string { return claude.TranscriptProfile(path) }

// Claude looks up --resume in the project directory of the original working directory. A later shell cd is not enough.
func claudeTranscriptCwd(path string, dirs ...string) string {
	return claude.TranscriptCwd(path, dirs, claudeProjectName)
}

func (n *Node) claudeTakeoverSource(id string) (claudeTakeoverSource, error) {
	if !validID(id) || n.codexBlocked(id) || n.isAssistantSession(id) || n.freshFork(id) {
		return claudeTakeoverSource{}, claudeTakeoverRefusal("unsupported")
	}
	if _, live := n.agent(id); live {
		return claudeTakeoverSource{}, claudeTakeoverRefusal("unsupported")
	}
	if _, _, runtime := n.runtimes.belongs(id); runtime || n.runtimes.unlistedTranscripts()[id] {
		return claudeTakeoverSource{}, claudeTakeoverRefusal("unsupported")
	}
	st, _ := n.state.get(id)
	path := n.claudeTranscript(id, true)
	if st.IsSubagent || path == "" || !n.forkable(proto.Session{SessionID: id, Agent: "claude"}) {
		return claudeTakeoverSource{}, claudeTakeoverRefusal("unsupported")
	}
	profile := claudeTranscriptProfile(path)
	file, err := os.Lstat(path)
	if err != nil || !file.Mode().IsRegular() || file.Size() == 0 || profile == "" {
		return claudeTakeoverSource{}, claudeTakeoverRefusal("unsupported")
	}
	m := n.meta(path, file)
	cwd := claudeTranscriptCwd(path, st.Cwd, m.start, m.cwd)
	if cwd == "" || identity.IsAssistantDir(cwd) || !n.sessionScopeAllows(cwd) || n.listBlocked(id, cwd) {
		return claudeTakeoverSource{}, claudeTakeoverRefusal("unsupported")
	}
	var indexed bool
	if n.sessionScope == nil {
		_, indexed = readClaudeDesktopIndex(n.home).About[id]
	}
	launcher, execution := n.resumeLauncher(st, id, sendOpts{})
	execution.Model = firstNonEmpty(execution.Model, m.model)
	execution.Source, execution.ConfigDir, execution.PlanThen, execution.EnforceReadonly = st.ModelSource, profile, st.PlanThen, st.DispatchReadonly
	mode, effort := n.currentModes(id, m)
	return claudeTakeoverSource{path: path, file: file, desktop: indexed || m.surface == transcript.SurfaceDesktop || isDesktopLauncher(launcher),
		resume: resumed{cwd: cwd, launcher: launcher, mode: mode, effort: effort, tab: m.title, execution: execution}}, nil
}

func (n *Node) prepareClaudeTakeover(ctx context.Context, id string) (*proto.ClaudeTakeoverPlan, error) {
	if err := n.state.loaded(ctx); err != nil {
		return nil, err
	}
	src, err := n.claudeTakeoverSource(id)
	if err != nil {
		return nil, err
	}
	writer, err := n.claudeTakeoverWriter(id, src.resume.execution.ConfigDir)
	desktop := src.desktop || claude.IsDesktopEntrypoint(writer.Entrypoint())
	canStop := canStopClaudeTakeoverWriter(writer)
	hostAvailable := true
	if !desktop && !(err != nil || writer.PID() != 0 && !canStop) {
		if _, hostErr := n.takeoverHost(ctx); hostErr != nil {
			hostAvailable = false
		}
	}
	state := claude.PrepareTakeoverState(writer.PID(), err, canStop, desktop, hostAvailable)
	p := &proto.ClaudeTakeoverPlan{ClaudeTakeover: state}
	if !state.CanResume {
		return p, nil
	}
	fillClaudeTakeoverResume(writer, &src.resume)
	p.Token = newUUID()
	n.claudeTakeovers.Put(p.Token, id, claudeTakeoverPlan{source: src, writer: writer}, time.Now(), takeoverPlanTTL)
	return p, nil
}

func (n *Node) commitClaudeTakeover(ctx context.Context, id, token string, confirmed bool) (*proto.Session, error) {
	if !confirmed {
		return nil, claudeTakeoverRefusal("confirmation_required")
	}
	defer n.execution().Recovery().Take(id)()
	// The book removes an id-matching token at once (one confirmation, one
	// attempt) and reports expiry for a missing, mismatched or stale plan.
	p, ok := n.claudeTakeovers.Take(token, id, time.Now())
	if !ok {
		return nil, claudeTakeoverRefusal("expired")
	}
	defer n.resumeTurn(ctx, id)()
	src, err := n.claudeTakeoverSource(id)
	if err != nil {
		return nil, claudeTakeoverRefusal("changed")
	}
	if claude.CommitSourceChanged(src.desktop, src.path, os.SameFile(src.file, p.source.file),
		src.resume.cwd, p.source.path, p.source.resume.cwd) {
		return nil, claudeTakeoverRefusal("changed")
	}
	// Keep the launcher's identity even if the original exited after preparation and its environment is gone.
	r := src.resume
	r.launcher, r.mode, r.execution.Model = claude.MergeTakeoverResume(
		r.launcher, r.mode, r.execution.Model,
		p.source.resume.launcher, p.source.resume.mode, p.source.resume.execution.Model)
	r.execution.RequireClaudeHooks = true
	hostCtx, err := n.checkClaudeTakeoverStart(ctx, id, r)
	if err != nil {
		return nil, err
	}
	// Host and launcher checks can block. Only a writer from the confirmed plan may still be stopped now.
	launch, err := n.launcherFor(n.startKind(hostCtx))
	if err != nil {
		return nil, err
	}
	r.workspaceID, err = n.workspaceFor(hostCtx, launch, r.cwd)
	if err != nil {
		return nil, err
	}
	writer, err := n.claudeTakeoverWriter(id, r.execution.ConfigDir)
	refusal, stop := claude.CommitWriterVerdict(writer.PID(), p.writer.PID(), err,
		canStopClaudeTakeoverWriter(writer), goneClaudeTakeoverWriter(p.writer), writer == p.writer)
	if refusal != "" {
		return nil, claudeTakeoverRefusal(refusal)
	}
	if stop {
		if err := stopClaudeTakeoverWriter(writer, ctx, id, r.execution.ConfigDir); err != nil {
			return nil, err
		}
	}
	if err := settledTakeoverTranscript(ctx, src.path, claudeTakeoverRefusal("fork_only")); err != nil {
		return nil, err
	}
	writer, err = n.claudeTakeoverWriter(id, r.execution.ConfigDir)
	if !claude.WriterClearedAfterStop(err, writer.PID()) {
		return nil, claudeTakeoverRefusal("fork_only")
	}
	file, err := os.Lstat(src.path)
	if err != nil || !os.SameFile(file, src.file) {
		return nil, claudeTakeoverRefusal("changed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Use the regular managed start path, including its final openElsewhere check and readiness probe.
	return n.start(hostCtx, r.cwd, r.launcher, "", id, r.workspaceID, r.mode, r.effort, r.tab, "", "claude", r.execution)
}

func (n *Node) claudeTakeoverWriter(id, profile string) (claudeTakeoverWriter, error) {
	writer, err := claudeWriterIn(id, profile)
	if err != nil {
		return writer, err
	}
	if _, live := n.agent(id); live {
		return writer, claudeTakeoverRefusal("changed")
	}
	for _, other := range n.liveClaudes() {
		if other.SessionID == id && other.pid != writer.PID() {
			return writer, claudeTakeoverRefusal("fork_only")
		}
	}
	return writer, nil
}

func (n *Node) checkClaudeTakeoverStart(ctx context.Context, id string, r resumed) (context.Context, error) {
	ctx, err := n.takeoverHost(n.withResumeHost(ctx, id))
	if err != nil {
		return ctx, claudeTakeoverRefusal("fork_only")
	}
	if _, _, err := n.checkStart(r.cwd, r.launcher, id, r.mode, r.effort, "claude"); err != nil {
		return ctx, claudeTakeoverRefusal("fork_only")
	}
	if _, err := n.readyManagedLauncher(ctx, r.launcher); err != nil {
		return ctx, claudeTakeoverRefusal("fork_only")
	}
	if _, codex := n.codexLauncher(ctx, r.launcher); codex || !n.canLoadClaudeTakeoverHooks(ctx) {
		return ctx, claudeTakeoverRefusal("fork_only")
	}
	if r.execution.Model != "" {
		if agent, err := n.launcherModelCheck(ctx, r.launcher, r.execution.Model); err != nil || agent != "claude" {
			return ctx, claudeTakeoverRefusal("fork_only")
		}
	}
	if err := n.checkPinnedClaudeProfile(ctx, r.launcher, r.execution.ConfigDir); err != nil {
		return ctx, err
	}
	return ctx, nil
}

func (n *Node) canLoadClaudeTakeoverHooks(ctx context.Context) bool {
	_, err := os.Stat(filepath.Join(n.hooksPlugin("claude"), "hooks", "hooks.json"))
	return err == nil && n.claudeLoadsPlugins(ctx)
}

// A wrapper that pins another profile would otherwise override the launch's environment assignment.
func (n *Node) checkPinnedClaudeProfile(ctx context.Context, launcher, profile string) error {
	if m, managed := n.managedLauncher(launcher); managed {
		if d, set := providerEnv(m, "", "", false)["CLAUDE_CONFIG_DIR"]; set && !sameScopePath(proto.ExpandHome(d, n.home), profile) {
			return claudeTakeoverRefusal("fork_only")
		}
	} else if launcher != "claude" {
		p, err := n.launcherProbe(ctx, launcher)
		if err != nil && !errors.Is(err, errProbeUnseen) {
			return err
		}
		if d, set := p.Env["CLAUDE_CONFIG_DIR"]; set && !sameScopePath(proto.ExpandHome(d, n.home), profile) {
			return claudeTakeoverRefusal("fork_only")
		}
		for _, key := range p.Unset {
			if key == "CLAUDE_CONFIG_DIR" && !sameScopePath(filepath.Join(n.home, ".claude"), profile) {
				return claudeTakeoverRefusal("fork_only")
			}
		}
	}
	return nil
}

func (n *Node) claudeTakeoverCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var p struct {
		SessionID   string `json:"session_id"`
		Token       string `json:"token"`
		ConfirmStop bool   `json:"confirm_stop"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	if method == proto.ClaudeTakeoverPrepare {
		return n.prepareClaudeTakeover(ctx, p.SessionID)
	}
	s, err := n.commitClaudeTakeover(ctx, p.SessionID, p.Token, p.ConfirmStop)
	return map[string]any{"session": s}, err
}
