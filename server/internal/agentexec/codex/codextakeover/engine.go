package codextakeover

import (
	"context"
	"os"
	"runtime"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Prepare runs the prepare half of the takeover handoff: resolve and authorize
// the source, build the capability row, enumerate writers and continuation,
// then store a one-shot TTL plan through Store. All effects are in ports.
func Prepare(ctx context.Context, id string, p TakeoverPorts, store PlanStore) (Plan, error) {
	src, ok := p.Source(id)
	if !ok {
		return Plan{}, p.Refusal("unsupported")
	}
	_, hostErr := p.Host(ctx)
	hasShared := p.HasShared(src.Home)
	canResumeTarget := hostErr == nil || hasShared
	if !canResumeTarget && !p.CanContinue(ctx) {
		return Plan{}, hostErr
	}
	transcriptPath := src.Path
	cwd := ""
	if transcriptPath != "" {
		metaCwd, err := p.StatMeta(transcriptPath)
		if err != nil {
			return Plan{}, err
		}
		cwd = metaCwd
	} else if appCwd, hasAppRow := p.AppThread(src); hasAppRow {
		_ = p.RefreshAppHistory(id)
		transcriptPath = p.AppHistoryPath(src)
		cwd = appCwd
	}
	if transcriptPath == "" || cwd == "" {
		return Plan{}, p.Refusal("unsupported")
	}
	state := p.Row(id, src, transcriptPath)
	if state == nil {
		return Plan{}, p.Refusal("unsupported")
	}
	writers, err := p.Writers(src)
	if err != nil {
		state.CanResume, state.Reason = false, "unavailable"
	}
	state.Running = len(writers) > 0
	if !state.Running && p.WriterLockHeld(src) {
		state.Running = true
		state.CanResume, state.Reason = false, "unavailable"
	}
	if state.AppOwned && (state.Running || p.TurnRunning(src) || p.RemoteConnecting(src.Home)) {
		state.CanResume, state.Reason = false, "unavailable"
	}
	if state.Running && (runtime.GOOS == "windows" || p.LiveCannotQuit(id)) {
		state.CanResume, state.Reason = false, "unavailable"
	}
	if state.Running && state.CanResume && !p.StopPreconfigured() {
		if _, err := p.PrepareQuit(ctx, writers[0]); err != nil {
			state.CanResume, state.Reason = false, "unavailable"
		}
	}
	continuation, err := p.Continuation(transcriptPath)
	if err != nil {
		return Plan{}, err
	}
	now := p.Now()
	plan := NewPlan(*state, p.NewToken(), cwd, transcriptPath, continuation, id, src, writers, now.Add(p.TTL))
	store.Put(plan, now, p.TTL)
	return plan, nil
}

// Commit validates and executes the prepare→commit handoff. It returns the
// resumed session (or a cold-activate session) through the ports.
func Commit(ctx context.Context, id, token string, confirm bool, p TakeoverPorts, store PlanStore) (any, error) {
	plan, ok := store.Consume(token)
	if !ok || plan.ID() != id || p.Now().After(plan.Expires()) {
		return nil, p.Refusal("expired")
	}
	if !plan.CanResume {
		if plan.Reason == "app_running" {
			return nil, p.Refusal("app_running")
		}
		return nil, p.Refusal("continue_only")
	}
	if plan.AppOwned && !confirm {
		return nil, p.Refusal("app_confirmation_required")
	}
	if plan.Running && !confirm {
		return nil, p.Refusal("confirmation_required")
	}
	src, ok := p.Source(id)
	if !ok || src != plan.Source() || src.Path == "" || !p.SourceMatches(id, src) {
		return nil, p.Refusal("changed")
	}
	desktopConflict := func() bool { return p.DesktopConflict(src) }
	if desktopConflict() {
		return nil, p.Refusal("writer_busy")
	}
	hostCtx, hostErr := p.Host(ctx)
	var sharedRemote any
	if hostErr != nil {
		sharedRemote = p.SharedRemote(src.Home)
		if sharedRemote == nil {
			return nil, hostErr
		}
	}
	if plan.AppOwned {
		if p.RemoteConnecting(src.Home) {
			return nil, p.Refusal("writer_busy")
		}
		appRunning, complete := p.AppRunningNow(src.Home)
		if appRunning {
			return nil, p.Refusal("app_running")
		}
		if !complete {
			return nil, p.Refusal("unavailable")
		}
		if _, err := os.Stat(src.Path); err != nil {
			return nil, p.Refusal("changed")
		}
		if p.TurnRunning(src) {
			return nil, p.Refusal("writer_busy")
		}
	}
	current, err := p.Writers(src)
	if err != nil || !slices.Equal(current, plan.Writers()) {
		return nil, p.Refusal("changed")
	}
	var argv []string
	if hostErr == nil {
		// Prove that a shared entry can be used before interrupting the old terminal.
		argv, err = p.SharedArgv(hostCtx, src)
		if err != nil {
			return nil, err
		}
		if src.Thread != id && src.Home != "" && !p.HasLeadingEnvArg(argv, "CODEX_HOME") {
			argv = append([]string{"CODEX_HOME=" + src.Home}, argv...)
		}
		if plan.AppOwned {
			appRunning, complete := p.AppRunningNow(src.Home)
			if appRunning {
				return nil, p.Refusal("app_running")
			}
			if !complete {
				return nil, p.Refusal("unavailable")
			}
		}
		// Daemon startup may take a while. Never signal a replacement writer with an old confirmation.
		if current, err = p.Writers(src); err != nil || !slices.Equal(current, plan.Writers()) {
			return nil, p.Refusal("changed")
		}
	}
	for _, writer := range current {
		if !confirm {
			return nil, p.Refusal("confirmation_required")
		}
		if err := p.StopWriter(ctx, writer); err != nil {
			return nil, err
		}
	}
	if current, err = p.Writers(src); err != nil || len(current) != 0 {
		return nil, p.Refusal("writer_busy")
	}
	if p.WriterLockHeld(src) || desktopConflict() {
		return nil, p.Refusal("writer_busy")
	}
	if err := p.SettledTranscript(ctx, src.Path); err != nil {
		return nil, err
	}
	if current, err = p.Writers(src); err != nil || len(current) != 0 || p.WriterLockHeld(src) || desktopConflict() {
		return nil, p.Refusal("writer_busy")
	}
	if err := p.RestoreArchived(ctx, id); err != nil {
		return nil, err
	}
	if moved := p.CodexPath(id); moved != "" {
		src.Path = moved
	}
	if hostErr != nil {
		// No terminal engine launcher is available: cold-activate directly on the shared app-server.
		if err := p.ColdResume(ctx, sharedRemote, id, src, plan.Cwd); err != nil {
			return nil, err
		}
		if s := p.ColdSession(id); s != nil {
			return s, nil
		}
		return p.ColdFallbackSession(id, src.Thread, plan.Cwd, p.RemoteSpecID(sharedRemote)), nil
	}
	launch, err := p.LauncherFor(p.StartKind(hostCtx))
	if err != nil {
		return nil, err
	}
	ws, err := p.WorkspaceFor(hostCtx, launch, plan.Cwd)
	if err != nil {
		return nil, err
	}
	argv = p.HomeArgv(argv, src.Home)
	// A new tab is intentional: do not adopt or type into the source terminal.
	st := SessionState{Launcher: "codex", Cwd: plan.Cwd}
	if err := p.ResumeCodex(hostCtx, launch, id, st, argv, "", ws, p.ResumeTabName(id)); err != nil {
		return nil, err
	}
	pane, ok := p.AgentPane(id)
	if !ok {
		return nil, p.Refusal("writer_busy")
	}
	// A running TUI is not yet a usable resumed thread: the requested folder may
	// still need its trust dialog answered before the remote app-server loads it.
	if err := p.WaitTakeover(hostCtx, id, pane); err != nil {
		return nil, err
	}
	st.Pane = pane
	p.PutState(id, st)
	return p.SessionFor(id), nil
}

// Expired reports whether the plan deadline has passed at now (strict After,
// matching the node's time.Now().After(p.expires) check).
func Expired(p Plan, now time.Time) bool { return now.After(p.Expires()) }

// PlanStore is the one-shot token book the node's codexTakeovers plans map
// satisfies. Consume deletes the token so a confirmation authorizes one attempt.
type PlanStore interface {
	Put(plan Plan, now time.Time, ttl time.Duration)
	Consume(token string) (Plan, bool)
}

var _ = proto.StatusDone
