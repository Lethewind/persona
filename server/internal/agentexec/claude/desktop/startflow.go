package desktop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// This file sinks the Claude Desktop *new session* orchestration that used to
// live in internal/node/claudedesktop_new.go. The node kernel keeps the
// process/state/RPC effects and implements DesktopNewPort; the orchestrator
// here owns the ordering, the deadline waits and the pure decisions, so the
// state machine can be driven with an injected clock in tests.

// DesktopLauncherName is the launcher a computer whose desktop app keeps Claude
// Code sessions offers. DesktopLauncherSource is its Source.
const (
	DesktopLauncherName   = "claude-desktop"
	DesktopLauncherSource = "claude_desktop"
)

// DesktopScratchName is the folder, beside the folders of the app's sessions,
// that a start with no folder runs in.
const DesktopScratchName = "临时会话"

// DesktopCheckMsg explains why Settings › Models' Test has no standalone
// command for this launcher.
const DesktopCheckMsg = "这个启动器在 Claude 桌面版里新开会话，用的是桌面版自己的设置，没有可以单独测试的命令。"

// DesktopOpenFailedCode is the refusal code for an app that did not open a
// session in time. DesktopOpenTimeoutMessage is its user-facing text.
const (
	DesktopOpenFailedCode     = "desktop_open_failed"
	DesktopOpenTimeoutMessage = "电脑上的 Claude 桌面版没有及时打开这个会话（它可能还在启动，或电脑在锁屏）：在电脑上打开它再发。这次没有发送。"
)

// Poll intervals for the import/open deadline loops. They are the production
// cadence; tests inject a clock/sleeper and never wait on them.
const (
	desktopImportPoll = 250 * time.Millisecond
	desktopOpenPoll   = 500 * time.Millisecond
)

// DesktopClock is the clock seam for the deadline loops. Production uses the
// wall clock; rapid/property tests supply a deterministic one.
type DesktopClock interface {
	Now() time.Time
	// Sleep waits d or returns the context error when ctx ends.
	Sleep(ctx context.Context, d time.Duration) error
}

// DesktopRealClock is the production clock.
type DesktopRealClock struct{}

// Now implements DesktopClock.
func (DesktopRealClock) Now() time.Time { return time.Now() }

// Sleep implements DesktopClock with a timer that also aborts on ctx.
func (DesktopRealClock) Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// DesktopNewRequest is the start parameters the desktop new/resume flow needs.
// Its fields are unexported so the package adds no app-exported-record; the
// node adapter builds it through the constructor and reads it via getters.
type DesktopNewRequest struct {
	launcher       string
	resume         string
	projectID      string
	cwd            string
	prompt         string
	model          string
	effort         string
	permissionMode string
	planThen       string
}

// NewDesktopNewRequest builds a start request.
func NewDesktopNewRequest(launcher, resume, projectID, cwd, prompt, model, effort, permissionMode, planThen string) DesktopNewRequest {
	return DesktopNewRequest{
		launcher:       launcher,
		resume:         resume,
		projectID:      projectID,
		cwd:            cwd,
		prompt:         prompt,
		model:          model,
		effort:         effort,
		permissionMode: permissionMode,
		planThen:       planThen,
	}
}

// Launcher returns the requested launcher name.
func (r DesktopNewRequest) Launcher() string { return r.launcher }

// Resume returns the session id to resume, "" for a new session.
func (r DesktopNewRequest) Resume() string { return r.resume }

// ProjectID returns the selected directory project id.
func (r DesktopNewRequest) ProjectID() string { return r.projectID }

// Cwd returns the requested working directory.
func (r DesktopNewRequest) Cwd() string { return r.cwd }

// Prompt returns the optional first message.
func (r DesktopNewRequest) Prompt() string { return r.prompt }

// Model returns the requested model override.
func (r DesktopNewRequest) Model() string { return r.model }

// Effort returns the requested effort override.
func (r DesktopNewRequest) Effort() string { return r.effort }

// PermissionMode returns the requested permission mode.
func (r DesktopNewRequest) PermissionMode() string { return r.permissionMode }

// PlanThen returns the mode to move to after a plan is approved.
func (r DesktopNewRequest) PlanThen() string { return r.planThen }

// DesktopNewState is the slice of node session state the desktop flow reads and
// writes. Unexported fields keep the type off the exported-record baseline.
type DesktopNewState struct {
	launcher   string
	cwd        string
	startedAt  time.Time
	importPlan bool
	planThen   string
}

// NewDesktopNewState builds the state written for a new desktop session.
func NewDesktopNewState(launcher, cwd string, startedAt time.Time, importPlan bool, planThen string) DesktopNewState {
	return DesktopNewState{launcher: launcher, cwd: cwd, startedAt: startedAt, importPlan: importPlan, planThen: planThen}
}

// Launcher returns the persisted launcher.
func (s DesktopNewState) Launcher() string { return s.launcher }

// Cwd returns the persisted working directory.
func (s DesktopNewState) Cwd() string { return s.cwd }

// StartedAt returns when the session started.
func (s DesktopNewState) StartedAt() time.Time { return s.startedAt }

// ImportPlan reports whether the import must be stamped plan mode.
func (s DesktopNewState) ImportPlan() bool { return s.importPlan }

// PlanThen returns the post-plan mode.
func (s DesktopNewState) PlanThen() string { return s.planThen }

// DesktopLiveClaude is the minimal live-Claude fact the plan-readiness check
// needs; the node adapter maps its richer process type into this.
type DesktopLiveClaude struct {
	sessionID  string
	entrypoint string
	pid        int
}

// NewDesktopLiveClaude builds a live-Claude fact.
func NewDesktopLiveClaude(sessionID, entrypoint string, pid int) DesktopLiveClaude {
	return DesktopLiveClaude{sessionID: sessionID, entrypoint: entrypoint, pid: pid}
}

// SessionID returns the live session id.
func (c DesktopLiveClaude) SessionID() string { return c.sessionID }

// Entrypoint returns the process entrypoint.
func (c DesktopLiveClaude) Entrypoint() string { return c.entrypoint }

// PID returns the process id.
func (c DesktopLiveClaude) PID() int { return c.pid }

// DesktopNewPort is the node capability surface the new/resume/import flow
// depends on. The node package supplies the thin adapter over *Node and the
// package-level test knobs.
type DesktopNewPort interface {
	DesktopExecDeps

	// Environment and index.
	Home() string
	Scoped() bool
	OpensEnabled() bool
	Dirs(home string) []string
	Index() ClaudeDesktopIndex

	// Clock and timing knobs (read live so white-box tests can shorten them).
	Clock() DesktopClock
	ImportTimeout() time.Duration
	FirstSendTimeout() time.Duration

	// Session state.
	StateLoaded(ctx context.Context) error
	StateGet(id string) (DesktopNewState, bool)
	StatePut(id string, state DesktopNewState)
	// UpdatePlanState applies the pure plan transition inside the node's
	// state update and reports whether anything changed.
	UpdatePlanState(id, askedThen string) bool
	ResolvePlanThen(mode, then string) string

	// Paths, ids and transcript.
	NewID() string
	TranscriptPath(id string) string
	ExpandHome(path string) string
	RealPath(path string) string

	// Native effects.
	SeedSession(ctx context.Context, claude, dir, id, title string) error
	OpenLink(ctx context.Context, link string) error
	StampMode(path, mode string) error
	BeforeDispatch(ctx context.Context, id string) error
	RecordLaunchSession(ctx context.Context, id string) error

	// Model/mode bookkeeping and delivery.
	NoteModel(id, model, from string)
	NoteModes(id, mode, effort string)
	QueueSettings(id, model, effort string)
	Send(ctx context.Context, id, text string) error
	NotifySessions()

	// Validation and capability facts.
	ValidID(id string) bool
	ValidModel(id string) bool
	ValidateModes(mode, effort string) error
	Capabilities(canSend bool) *proto.SessionCapabilities

	// Plan readiness facts.
	PluginReady() bool
	PluginInstalled(dir string) bool
	LiveClaudes() []DesktopLiveClaude
	PermissionsCapable(id string, pid int) bool

	// Error construction stays in the node adapter (rpc/refusal payloads).
	Refusal(code, message string) error
	ReadonlyUnsupported() error
	PeerCommandRefusal() error
	CreatedError(s *proto.Session, cause error, firstMessageAttempted bool) error

	// Logging.
	Logf(format string, args ...any)
}

// DesktopNewFlow runs the desktop new/resume/import state machine.
type DesktopNewFlow struct {
	port  DesktopNewPort
	clock DesktopClock
}

// NewDesktopNewFlow builds the flow for a node adapter.
func NewDesktopNewFlow(port DesktopNewPort) *DesktopNewFlow {
	return &DesktopNewFlow{port: port, clock: port.Clock()}
}

// SetClock overrides the clock (tests only).
func (f *DesktopNewFlow) SetClock(c DesktopClock) { f.clock = c }

// PlanTransition is the pure resume plan-state transition. The asked-then is
// already resolved through the node's permission table. It returns the new
// plan flag, the merged PlanThen and whether the persisted row changed.
func DesktopNewPlanTransition(currentPlan bool, currentThen, askedThen string) (plan bool, then string, changed bool) {
	then = cmpOr(askedThen, currentThen)
	changed = !currentPlan || currentThen != then
	return true, then, changed
}

// cmpOr is a local cmp.Or to keep imports minimal and the helper obvious.
func cmpOr(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// ProjectSelectionIssue classifies a project id the desktop import cannot
// honor. It returns "" when the selection is allowed, otherwise the refusal
// code and message. The classification is the verified resume protocol: the
// transcript is imported by id and no native environment selector exists.
func DesktopNewProjectSelectionIssue(projectID string) (code, message string) {
	if projectID == "" || strings.HasPrefix(projectID, "claude-project:") {
		return "", ""
	}
	if root, ok := strings.CutPrefix(projectID, projectSpace); ok && filepath.IsAbs(root) {
		return "", ""
	}
	if strings.HasPrefix(projectID, "claude-environment:") {
		return "claude_desktop_project_unsupported", "Claude Desktop cannot guarantee that this import uses the selected named environment. Clear the project selection to continue with a directory-based desktop session."
	}
	return "claude_desktop_project_unsupported", "The selected project is not a supported Claude Desktop directory project."
}

// CheckProject verifies a session directory is inside the selected directory
// project. It returns the refusal code/message when not.
func DesktopNewCheckProject(projectID, cwd, home string, resolveReal func(string) string) (code, message string, bad bool) {
	if code, message = DesktopNewProjectSelectionIssue(projectID); code != "" {
		return code, message, true
	}
	if projectID == "" {
		return "", "", false
	}
	root, legacy := strings.CutPrefix(projectID, "claude-project:")
	if !legacy {
		root = strings.TrimPrefix(projectID, projectSpace)
	}
	cwd = proto.ExpandHome(cwd, home)
	if !filepath.IsAbs(root) || !filepath.IsAbs(cwd) ||
		!pathWithin(folderKey(resolveReal(filepath.Clean(cwd))), folderKey(resolveReal(filepath.Clean(root)))) {
		return "claude_desktop_project_mismatch", "The session directory is outside the selected Claude Desktop directory project.", true
	}
	return "", "", false
}

// KeepsSessions reports whether the desktop app keeps Claude Code sessions on
// this computer (its index directory is present) and background opening is
// enabled. dirs are the platform data directories.
func DesktopNewKeepsSessions(opens bool, dirs []string) bool {
	if !opens {
		return false
	}
	for _, dir := range dirs {
		if st, err := os.Stat(filepath.Join(dir, "claude-code-sessions")); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

// WithLauncher returns the launcher list with the desktop app's launcher after
// it when the app keeps sessions and the CLI that writes them is found. A
// launcher of the login shell's with the same name is left as it is.
func DesktopNewWithLauncher(list []proto.Launcher, keeps bool, executableFound bool, alreadyPresent bool) (out []proto.Launcher, added bool) {
	if !keeps || alreadyPresent {
		return list, false
	}
	if !executableFound {
		return list, false
	}
	return append(slices.Clone(list), proto.Launcher{
		Name: DesktopLauncherName, Source: DesktopLauncherSource, Agent: "claude", DisplayName: "Claude Desktop",
	}), true
}

// StartDir resolves the directory a new desktop session runs in: dir (~
// expanded), made when absent but its parent exists; with none, the scratch
// folder. It mirrors the node original's filesystem errors verbatim.
func DesktopNewStartDir(dir, home, scratch string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		if err := os.MkdirAll(scratch, 0o755); err != nil {
			return "", fmt.Errorf("建不了临时会话的文件夹 %s：%v", scratch, err)
		}
		return scratch, nil
	}
	dir = filepath.Clean(proto.ExpandHome(dir, home))
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("directory %s does not exist: an absolute path is required", dir)
	}
	if st, err := os.Stat(dir); err == nil {
		if !st.IsDir() {
			return "", fmt.Errorf("%s is not a directory", dir)
		}
		return dir, nil
	}
	switch err := os.Mkdir(dir, 0o755); {
	case errors.Is(err, fs.ErrNotExist): // the folder it goes in is not there either
		return "", fmt.Errorf("directory %s does not exist", dir)
	case err != nil && !errors.Is(err, fs.ErrExist):
		return "", fmt.Errorf("建不了文件夹 %s：%v", dir, err)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	return dir, nil
}

// ScratchDir chooses the scratch folder beside the folder that holds most of
// the app's sessions' folders, falling back to ~/Documents then home.
func DesktopNewScratchDir(home string, about map[string]ClaudeDesktopAbout) string {
	count := map[string]int{}
	for _, a := range about {
		if a.Cwd == "" {
			continue
		}
		count[filepath.Dir(a.Cwd)]++ // the scratch folder's own sessions count for the folder it is in
	}
	best := ""
	for dir, c := range count {
		if filepath.Dir(dir) == dir {
			continue
		}
		if best == "" || c > count[best] || c == count[best] && dir < best {
			best = dir
		}
	}
	if best == "" {
		best = home
		if st, err := os.Stat(filepath.Join(home, "Documents")); err == nil && st.IsDir() {
			best = filepath.Join(home, "Documents")
		}
	}
	return filepath.Join(best, DesktopScratchName)
}

// AwaitIndex polls has until it reports true or the timeout/ctx expires. The
// ordering matches the node original: check once, check the deadline, then
// wait one poll interval. It is clock-injectable for deterministic tests.
func DesktopNewAwaitIndex(ctx context.Context, timeout, interval time.Duration, clock DesktopClock, has func() bool) bool {
	deadline := clock.Now().Add(timeout)
	for {
		if has() {
			return true
		}
		if clock.Now().After(deadline) {
			return false
		}
		if err := clock.Sleep(ctx, interval); err != nil {
			return false
		}
	}
}

// PlanReady reports whether plan mode can be imported: a current plugin
// enabled in Desktop's config directory, or a live Desktop plugin advertising
// permission approval for the session being resumed (any Desktop session for a
// new start).
func (f *DesktopNewFlow) PlanReady(id string) bool {
	if f.port.PluginReady() && f.port.PluginInstalled(filepath.Join(f.port.Home(), ".claude")) {
		return true
	}
	for _, c := range f.port.LiveClaudes() {
		if (id == "" || id == c.SessionID()) && DesktopEntrypoint(c.Entrypoint()) && f.port.PermissionsCapable(c.SessionID(), c.PID()) {
			return true
		}
	}
	return false
}

// DesktopEntrypoint reports whether an entrypoint is the Claude desktop app.
func DesktopEntrypoint(entrypoint string) bool {
	return strings.HasPrefix(entrypoint, "claude-desktop")
}

// NewSession runs the new-desktop-session creation flow.
func (f *DesktopNewFlow) NewSession(ctx context.Context, p DesktopNewRequest) (*proto.Session, error) {
	if f.port.Scoped() {
		return nil, f.port.Refusal("desktop_scope_unavailable", "Desktop sessions are unavailable in a scoped node.")
	}
	if code, message, bad := DesktopNewCheckProject(p.ProjectID(), p.Cwd(), f.port.Home(), f.port.RealPath); bad {
		return nil, f.port.Refusal(code, message)
	}
	if !DesktopNewKeepsSessions(f.port.OpensEnabled(), f.port.Dirs(f.port.Home())) {
		return nil, errors.New("这台电脑上没有 Claude 桌面版的 Code 会话，不能在桌面版里新开会话，这次没有发送。")
	}
	if p.PermissionMode() == "plan" && !f.PlanReady("") {
		return nil, f.port.ReadonlyUnsupported()
	}
	if strings.HasPrefix(strings.TrimSpace(p.Prompt()), "/") {
		return nil, f.port.PeerCommandRefusal() // the first message goes to the inbox, which runs no commands
	}
	model := strings.TrimSpace(p.Model())
	if model != "" && !f.port.ValidModel(model) {
		return nil, fmt.Errorf("invalid model %q", p.Model())
	}
	if err := f.port.ValidateModes("", p.Effort()); err != nil {
		return nil, err
	}
	claude, err := DesktopModelsExecutable(f.port.Home(), f.port)
	if err != nil {
		return nil, fmt.Errorf("没找到 Claude Code（claude 命令），不能在桌面版里新开会话：%v", err)
	}
	scratch := DesktopNewScratchDir(f.port.Home(), f.port.Index().About)
	dir, err := DesktopNewStartDir(p.Cwd(), f.port.Home(), scratch)
	if err != nil {
		return nil, err
	}
	id, title := f.port.NewID(), PlaceholderTitle(dir)
	s := &proto.Session{SessionID: id, Cwd: dir, Title: title, Agent: "claude", Status: proto.StatusIdle,
		Model: model, Effort: p.Effort(), StartedByPersona: true, SourceKind: proto.SourceClaudeDesktop,
		Capabilities: f.port.Capabilities(f.port.OpensEnabled()), UpdatedAt: f.clock.Now().UTC()}
	if err := f.port.BeforeDispatch(ctx, id); err != nil {
		return nil, err
	}
	seedErr := f.port.SeedSession(ctx, claude, dir, id, title)
	path := f.port.TranscriptPath(id)
	if seedErr != nil && path == "" {
		return nil, fmt.Errorf("Claude Code 没能写出新会话：%v", seedErr)
	}
	plan := p.PermissionMode() == proto.ModePlan
	f.port.StatePut(id, NewDesktopNewState(DesktopLauncherName, dir, s.UpdatedAt, plan, f.port.ResolvePlanThen(p.PermissionMode(), p.PlanThen())))
	if err := f.port.RecordLaunchSession(ctx, id); err != nil {
		return nil, err
	}
	if path == "" {
		return s, f.port.CreatedError(s, fmt.Errorf("Claude Code 没有写出会话 %s", id), false)
	}
	if !plan {
		if err := f.port.StampMode(path, StartMode(p.PermissionMode())); err != nil {
			f.port.Logf("new desktop session %s: permission mode not written: %v", id, err)
		}
	}
	if model != "" {
		f.port.NoteModel(id, model, "")
	}
	if p.Effort() != "" {
		f.port.NoteModes(id, "", p.Effort())
	}
	if model != "" || p.Effort() != "" {
		f.port.QueueSettings(id, model, p.Effort())
	}
	if seedErr != nil {
		// Keep the requested settings even when recovery sends directly to the retained session.
		return s, f.port.CreatedError(s, seedErr, false)
	}
	if err := f.EnsureImport(ctx, id); err != nil {
		return s, f.port.CreatedError(s, err, false)
	}
	f.port.Logf("new desktop session %s in %s: imported by the app", id, dir)
	if strings.TrimSpace(p.Prompt()) != "" {
		if err := f.FirstMessage(ctx, id, p.Prompt()); err != nil {
			return s, f.port.CreatedError(s, err, true)
		}
	}
	f.port.NotifySessions()
	return s, nil
}

// EnsureImport retries only the native import for this exact transcript. It
// never creates a transcript or turn.
func (f *DesktopNewFlow) EnsureImport(ctx context.Context, id string) error {
	if f.port.Scoped() || !f.port.ValidID(id) {
		return f.port.Refusal("desktop_scope_unavailable", "This node cannot import the desktop session.")
	}
	index := f.port.Index()
	if !index.Named[id] && (index.Deleted[id] || index.DeletedFromEntry[id]) {
		return f.port.Refusal("desktop_session_unavailable", "The desktop session was deleted; create a new session in the desktop app.")
	}
	if visible, known := index.Visible[id]; known && !visible {
		return f.port.Refusal("desktop_session_unavailable", "The desktop session was archived or replaced; open its current session in the desktop app.")
	}
	if len(index.Earlier[id]) > 0 {
		return f.port.Refusal("desktop_session_unavailable", "The desktop session was replaced; open its current session in the desktop app.")
	}
	if index.About[id].Local != "" {
		return nil
	}
	if state, _ := f.port.StateGet(id); state.ImportPlan() {
		if err := f.port.StampMode(f.port.TranscriptPath(id), proto.ModePlan); err != nil {
			return fmt.Errorf("could not set Claude Desktop plan mode: %w", err)
		}
	}
	if err := f.port.OpenLink(ctx, "claude://resume?session="+id); err != nil {
		return f.port.Refusal(DesktopOpenFailedCode, DesktopOpenTimeoutMessage)
	}
	if !f.AwaitImport(ctx, id) {
		f.port.Logf("desktop session %s: the app did not import it within %s", id, f.port.ImportTimeout())
		return f.port.Refusal(DesktopOpenFailedCode, DesktopOpenTimeoutMessage)
	}
	return nil
}

// AwaitImport waits for the app's index to list session id.
func (f *DesktopNewFlow) AwaitImport(ctx context.Context, id string) bool {
	return DesktopNewAwaitIndex(ctx, f.port.ImportTimeout(), desktopImportPoll, f.clock, func() bool {
		return f.port.Index().About[id].Local != ""
	})
}

// ResumeSession recovers an interrupted native creation, including a blank
// session whose setup needs retrying.
func (f *DesktopNewFlow) ResumeSession(ctx context.Context, p DesktopNewRequest) (*proto.Session, error) {
	if f.port.Scoped() || !f.port.ValidID(p.Resume()) {
		return nil, f.port.Refusal("desktop_scope_unavailable", "This node cannot resume the desktop session.")
	}
	if code, message := DesktopNewProjectSelectionIssue(p.ProjectID()); code != "" {
		return nil, f.port.Refusal(code, message)
	}
	if p.PermissionMode() == "plan" && !f.PlanReady(p.Resume()) {
		return nil, f.port.ReadonlyUnsupported()
	}
	model := strings.TrimSpace(p.Model())
	if model != "" && !f.port.ValidModel(model) {
		return nil, fmt.Errorf("invalid model %q", p.Model())
	}
	if err := f.port.ValidateModes("", p.Effort()); err != nil {
		return nil, err
	}
	if err := f.port.StateLoaded(ctx); err != nil {
		return nil, err
	}
	state, known := f.port.StateGet(p.Resume())
	about := f.port.Index().About[p.Resume()]
	if (!known || state.Launcher() != DesktopLauncherName) && about.Local == "" {
		return nil, f.port.Refusal("desktop_session_unknown", "The requested session is not a known Claude desktop session.")
	}
	s := &proto.Session{SessionID: p.Resume(), Cwd: cmpOr(about.Cwd, state.Cwd()), Title: about.Title, Agent: "claude",
		Status: proto.StatusIdle, Model: model, Effort: p.Effort(), StartedByPersona: known, SourceKind: proto.SourceClaudeDesktop,
		Capabilities: f.port.Capabilities(f.port.OpensEnabled()), UpdatedAt: f.clock.Now().UTC()}
	if code, message, bad := DesktopNewCheckProject(p.ProjectID(), s.Cwd, f.port.Home(), f.port.RealPath); bad {
		return nil, f.port.Refusal(code, message)
	}
	if known && state.Launcher() == DesktopLauncherName && about.Local == "" {
		// A failed seed can leave its transcript before newDesktopSession stamps the requested import mode.
		if p.PermissionMode() == proto.ModePlan {
			f.port.UpdatePlanState(p.Resume(), f.port.ResolvePlanThen(p.PermissionMode(), p.PlanThen()))
		} else if path := f.port.TranscriptPath(p.Resume()); !state.ImportPlan() && path != "" {
			if err := f.port.StampMode(path, StartMode(p.PermissionMode())); err != nil {
				f.port.Logf("resume desktop session %s: permission mode not written: %v", p.Resume(), err)
			}
		}
	}
	if model != "" {
		f.port.NoteModel(p.Resume(), model, "")
	}
	if p.Effort() != "" {
		f.port.NoteModes(p.Resume(), "", p.Effort())
	}
	if model != "" || p.Effort() != "" {
		f.port.QueueSettings(p.Resume(), model, p.Effort())
	}
	if err := f.EnsureImport(ctx, p.Resume()); err != nil {
		return s, f.port.CreatedError(s, err, false)
	}
	if strings.TrimSpace(p.Prompt()) != "" {
		if err := f.FirstMessage(ctx, p.Resume(), p.Prompt()); err != nil {
			return s, f.port.CreatedError(s, err, true)
		}
	}
	return s, nil
}

// FirstMessage reports delivery before the creation request is acknowledged.
func (f *DesktopNewFlow) FirstMessage(ctx context.Context, id, text string) error {
	ctx, cancel := context.WithTimeout(ctx, f.port.FirstSendTimeout())
	defer cancel()
	if err := f.port.Send(ctx, id, text); err != nil {
		f.port.Logf("new desktop session %s: the first message did not go in: %v", id, err)
		return err
	}
	f.port.Logf("new desktop session %s: the first message went in", id)
	return nil
}
