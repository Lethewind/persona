package claude

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// bgTmuxEnv is tmux's own process variable: "<socket>,<server pid>,<session index>".
const bgTmuxEnv = "TMUX"

// bgDesktopEntrypoint reports a Claude Code desktop-app launcher entrypoint.
func bgDesktopEntrypoint(entrypoint string) bool {
	return strings.HasPrefix(entrypoint, "claude-desktop")
}

// bgGlobEscapes escape glob metacharacters in a literal path fragment.
var (
	bgGlobEscapes        = strings.NewReplacer(`\`, `\\`, "[", `\[`, "*", `\*`, "?", `\?`)
	bgWindowsGlobEscapes = strings.NewReplacer("[", "[[]", "*", "[*]", "?", "[?]")
)

// bgLiteralGlobPath escapes glob metacharacters in path so a glob pattern treats
// it literally, matching the node runtime's platform-specific behaviour.
func bgLiteralGlobPath(path string) string {
	if runtime.GOOS == "windows" {
		return bgWindowsGlobEscapes.Replace(path)
	}
	return bgGlobEscapes.Replace(path)
}

// bgArgsPermissionMode returns the starting permission mode passed before "--"
// in a claude process's arguments, or "". Explicit --permission-mode takes
// precedence over --dangerously-skip-permissions; --allow-dangerously-skip-
// permissions only enables bypass in the shift+tab cycle and does not imply
// starting in bypassPermissions.
func bgArgsPermissionMode(args []string) string {
	mode := ""
	skip := false
	for i, a := range args {
		switch {
		case a == "--":
			if mode != "" {
				return mode
			}
			if skip {
				return proto.ModeBypass
			}
			return ""
		case a == "--dangerously-skip-permissions":
			skip = true
		case strings.HasPrefix(a, "--permission-mode="):
			mode = strings.TrimPrefix(a, "--permission-mode=")
		case a == "--permission-mode" && i+1 < len(args):
			mode = args[i+1]
		}
	}
	if mode != "" {
		return mode
	}
	if skip {
		return proto.ModeBypass
	}
	return ""
}

// bgSettingsArg is the last --settings in args, "" for none: Claude Code keeps
// only the last one.
func bgSettingsArg(args []string) string {
	arg, _ := bgSettingsArgIndex(args)
	return arg
}

// bgSettingsArgIndex gives the last settings value and the argument holding it,
// before any prompt separator.
func bgSettingsArgIndex(args []string) (string, int) {
	s, index := "", -1
	for i, a := range args {
		if a == "--" {
			break
		}
		if a == "--settings" && i+1 < len(args) {
			s, index = args[i+1], i+1
		} else if v, ok := strings.CutPrefix(a, "--settings="); ok {
			s, index = v, i
		}
	}
	return s, index
}

// OutsideSource is the source a live claude outside Persona's panes lists under,
// "" for one the node leaves alone. See the node package doc for the placement
// rules. grace is the test-overridable pane grace injected per call.
func (f *BgFlow) OutsideSource(c BgProc, grace, forget time.Duration) string {
	switch {
	case c.spare || c.parkedJobID != "" || !nodeclient.ValidSessionID(c.sessionID):
		return ""
	case c.kind == "bg":
		return proto.SourceClaudeBg
	case c.kind != "" && c.kind != "interactive":
		return ""
	case bgDesktopEntrypoint(c.entrypoint):
		return proto.SourceClaudeDesktop
	case c.entrypoint == "cli" && !f.ClaudeInPane(c, grace, forget):
		return proto.SourceClaudeTerminal
	}
	return ""
}

// OutsideClaude is the live claude outside Persona's panes that has id open,
// ok false when none has.
func (f *BgFlow) OutsideClaude(id string, grace, forget time.Duration) (BgProc, bool) {
	if !nodeclient.ValidSessionID(id) {
		return BgProc{}, false
	}
	for _, c := range f.h.LiveClaudes() {
		if c.sessionID == id && (f.OutsideSource(c, grace, forget) != "" || f.appSpare && DesktopAppSpare(c)) {
			return c, true
		}
	}
	return BgProc{}, false
}

// DesktopAppSpare reports a warm claude the desktop app started (its entrypoint) and has not run a turn in yet. For a
// session the app owns it is that session's own claude in the app, not one open elsewhere (#37657); a terminal's or a
// program's spare is not.
func DesktopAppSpare(c BgProc) bool {
	return c.spare && c.parkedJobID == "" && bgDesktopEntrypoint(c.entrypoint)
}

// DesktopAppSparePID is the pid of the desktop app's own warm claude for session id (DesktopAppSpare), 0 when none:
// the one claude the app's send path for a session the app owns does not take for one open elsewhere (#37657).
func (f *BgFlow) DesktopAppSparePID(id string) int {
	for _, c := range f.h.LiveClaudes() {
		if c.sessionID == id && c.pid > 0 && DesktopAppSpare(c) {
			return c.pid
		}
	}
	return 0
}

// OutsidePane is the tmux pane an outside claude runs in, "" when none.
func (f *BgFlow) OutsidePane(c BgProc) string {
	socket := ""
	if env := f.h.PaneEnvOfPID(c.pid); env != nil {
		socket = termhost.TmuxSocket(env[bgTmuxEnv])
	}
	return termhost.TmuxPaneOf(c.tmux, socket)
}

// ClaudeInPane reports whether the claude runs in a pane an enabled engine lists.
// A pane variable alone is not enough; the short grace keeps a freshly started
// claude on its engine's row until the engine reports it. The grace/forget
// durations are node-owned knobs injected per call.
func (f *BgFlow) ClaudeInPane(c BgProc, grace, forget time.Duration) bool {
	refs := f.h.EnginePaneRefs(f.h.PaneEnvOfPID(c.pid))
	if len(refs) == 0 {
		return false
	}
	if f.h.ClaudeAgentInRefs(refs) {
		return true
	}
	return f.h.GraceObserve(c.pid, c.procStart, time.Now(), grace, forget)
}

// LiveClaudePane returns a readable terminal pane hosting claude c, or "".
// Persona-managed panes only match an interactive CLI Claude that owns the pane.
func (f *BgFlow) LiveClaudePane(c BgProc, id string) string {
	if pane := f.OutsidePane(c); pane != "" {
		return pane
	}
	if c.entrypoint != "cli" {
		return ""
	}
	canRead := func(pane string) bool {
		if pane == "" {
			return false
		}
		return f.h.HostPaneReadable(pane)
	}
	paneOwnedBy := func(pane string) bool {
		if ap, isClaude, ok := f.h.AgentPane(id); ok && isClaude && ap == pane {
			return true
		}
		if owner := f.h.PaneCaller(pane); owner == id {
			return true
		} else if owner != "" {
			pid := f.h.PanePID(pane)
			return c.pid > 0 && pid == c.pid
		}
		return true
	}
	if c.pid > 0 {
		for _, pane := range f.h.PanesOfPID(c.pid) {
			if canRead(pane) && paneOwnedBy(pane) {
				return pane
			}
		}
	}
	if ap, isClaude, ok := f.h.AgentPane(id); ok && isClaude && canRead(ap) {
		return ap
	}
	return ""
}

// DrivenClaudePane is the pane of an enabled engine whose live claude has the
// session id open and Persona can type into. It applies start-time ownership
// verification for a lagging pane row and prefers the last pane then the
// current agent row.
func (f *BgFlow) DrivenClaudePane(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	var refs []string
	pids := map[string]int{}
	otherLive := map[string]bool{}
	add := func(pid int) {
		for _, ref := range f.h.EnginePaneRefs(f.h.PaneEnvOfPID(pid)) {
			refs = append(refs, ref)
			pids[ref] = pid
		}
	}
	for _, c := range f.h.LiveClaudes() {
		if c.kind == "bg" || c.spare || c.pid <= 0 {
			continue
		}
		if c.sessionID == id {
			add(c.pid)
		} else if c.sessionID != "" {
			for _, ref := range f.h.EnginePaneRefs(f.h.PaneEnvOfPID(c.pid)) {
				otherLive[ref] = true
			}
		}
	}
	if len(refs) == 0 {
		if proc := f.h.FindLiveClaudeBySessionID(id); proc.pid > 0 {
			add(proc.pid)
		}
	}
	enabled := make([]string, 0, len(refs))
	for _, ref := range refs {
		kind := host.ParsePane(ref).Kind
		if kind != "" && f.h.HostKindEnabled(kind) {
			enabled = append(enabled, ref)
		}
	}
	if len(enabled) == 0 {
		return "", false
	}
	last := f.h.LastPane(id)
	current, otherSession, otherRuntime := f.h.PaneAgentMaps(id)
	for ref := range otherRuntime {
		otherLive[ref] = true
	}
	filtered := make([]string, 0, len(enabled))
	for _, ref := range enabled {
		if otherLive[ref] {
			continue
		}
		if otherSession[ref] {
			// Only a start-time-verified session file can supersede a lagging pane row.
			live, ok := f.h.LiveClaudeForPID(pids[ref])
			if !ok || live.sessionID != id || f.h.ClaudeFileStart(live.procStart) == "" {
				continue
			}
		}
		filtered = append(filtered, ref)
	}
	if len(filtered) == 0 {
		return "", false
	}
	for _, ref := range filtered {
		if ref == last {
			return ref, true
		}
	}
	for _, ref := range filtered {
		if current[ref] {
			return ref, true
		}
	}
	return filtered[0], true
}

// SettingsDefaultMode reads permissions.defaultMode from Claude Code's effective
// settings hierarchy, returning only a known mode or "" and respecting
// disableBypassPermissionsMode. The file reads and map decoding stay behind the
// host so the untyped settings map stays in the node adapter.
func (f *BgFlow) SettingsDefaultMode(args []string, cwd, configDir, home string) string {
	var files []string
	files = append(files, f.h.ManagedSettingsFiles()...)
	for _, dirs := range f.h.ManagedSettingsDirs() {
		for _, d := range dirs {
			if ents, err := os.ReadDir(d); err == nil {
				for _, e := range ents {
					if strings.HasSuffix(e.Name(), ".json") {
						files = append(files, filepath.Join(d, e.Name()))
					}
				}
			}
		}
	}
	if s := bgSettingsArg(args); s != "" {
		files = append(files, s)
	}
	if cwd != "" {
		files = append(files, filepath.Join(cwd, ".claude", "settings.local.json"), filepath.Join(cwd, ".claude", "settings.json"))
	}
	if configDir != "" {
		files = append(files, filepath.Join(configDir, "settings.json"))
	}
	mode := ""
	bypassDisabled := false
	modes := proto.PermissionModes
	for _, file := range files {
		defaultMode, disableBypass, err := f.h.ReadSettingsMode(file, cwd, home)
		if err != nil {
			continue
		}
		if strings.TrimSpace(disableBypass) == "disable" {
			bypassDisabled = true
		}
		if mode == "" {
			if m := strings.TrimSpace(defaultMode); m != "" && slices.Contains(modes, m) {
				mode = m
			}
		}
	}
	if mode == proto.ModeBypass && bypassDisabled {
		return ""
	}
	return mode
}

// PeerSessionModeAt reads the current permission mode: a live footer is freshest,
// then the newest transcript copy, then argv/settings evidence.
func (f *BgFlow) PeerSessionModeAt(ctx context.Context, c BgProc, id string) string {
	mode := ""
	var modeAt time.Time
	if pane := f.LiveClaudePane(c, id); pane != "" {
		readCtx := ctx
		var cancel context.CancelFunc
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			readCtx, cancel = context.WithTimeout(ctx, 2*time.Second)
		}
		text, err := f.h.ReadVisiblePane(readCtx, pane)
		if cancel != nil {
			cancel()
		}
		if err == nil {
			mode = f.h.TuiMode(text)
			if mode == "" && f.h.TuiPromptingScreen(text) {
				return "default"
			}
		}
	}
	if mode == "" {
		configDir := filepath.Dir(c.dir)
		matches, _ := filepath.Glob(filepath.Join(bgLiteralGlobPath(configDir), "projects", "*", id+".jsonl"))
		var path string
		var newest os.FileInfo
		for _, m := range matches {
			if st, err := os.Stat(m); err == nil && (newest == nil || st.ModTime().After(newest.ModTime())) {
				path, newest = m, st
			}
		}
		if newest != nil {
			mv := f.h.MetaNow(path, newest)
			mode, modeAt = mv.Mode(), mv.ModeAt()
			if mode == "" || mv.ModeFromHead() {
				if scanned, scannedAt := f.h.LastTranscriptPermissionMode(path, newest.Size()); scanned != "" {
					mode, modeAt = scanned, scannedAt
				}
			}
		}
		if c.pid > 0 && (mode == "" || (c.startedAt > 0 && !modeAt.IsZero() && modeAt.UnixMilli() < c.startedAt)) {
			if args, err := f.h.ProcessArgv(c.pid); err == nil {
				if argMode := bgArgsPermissionMode(args); argMode != "" {
					mode = argMode
				} else if cfgMode := f.SettingsDefaultMode(args, c.cwd, configDir, f.h.Home()); cfgMode != "" {
					mode = cfgMode
				}
			}
		}
	}
	return mode
}

// PeerSessionClassAt also accepts plan mode for owner delivery when the
// destination can switch to bypass.
func (f *BgFlow) PeerSessionClassAt(ctx context.Context, c BgProc, id string) string {
	mode := f.PeerSessionModeAt(ctx, c, id)
	if mode == "plan" && f.h.CanBypass(c.pid) {
		return peer.ModeBypass
	}
	return f.h.PermissionClass(mode)
}

// PeerAttest is the from-mode the node states for a message to session id.
func (f *BgFlow) PeerAttest(ctx context.Context, c BgProc, id string) string {
	if f.h.HasOwnerDelivery(ctx) {
		if f.PeerSessionClassAt(ctx, c, id) == peer.ModeBypass {
			return peer.ModeBypass
		}
		return ""
	}
	return f.h.SourceDeliveryMode(ctx)
}

// The process registry has already checked the PID and its start marker where
// available. A launcher name or a recent transcript alone cannot prove activity.
func (c BgProc) busyCLI() bool {
	return c.pid > 0 && c.status == "busy" && c.entrypoint == "cli" && (c.kind == "interactive" || c.kind == "") &&
		!c.spare && c.parkedJobID == "" && nodeclient.ValidSessionID(c.sessionID)
}

// A custom launcher may leave a pane with no usable host status. Match both
// session and pane before trusting the CLI, and leave explicit decisions alone.
func (f *BgFlow) recoverPaneActivity(rows []proto.Session, procs []BgProc) {
	pending := make(map[string]*proto.Session)
	for i := range rows {
		s := &rows[i]
		if s.Agent == "claude" && s.PaneID != "" && s.SourceKind == "" && !s.Starting && !s.Assistant &&
			(s.Status == proto.StatusOffline || s.Status == proto.StatusUnknown || s.Status == "") {
			pending[s.SessionID] = s
		}
	}
	for _, c := range procs {
		s := pending[c.sessionID]
		if s != nil && c.busyCLI() && slices.Contains(f.h.EnginePaneRefs(f.h.PaneEnvOfPID(c.pid)), s.PaneID) {
			s.Status = proto.StatusWorking
			// The pane projection omitted queued prompts while the host status
			// was uncertain. Reuse the list pass and keep the same revision.
			if s.Rev > 0 {
				path := f.h.TranscriptPathIn(s.SessionID)
				if st, err := f.h.PassStat(path); err == nil && st.Size() == s.Rev {
					s.Queued = f.h.Meta(path, st).Queue()
				}
			}
			delete(pending, c.sessionID)
		}
	}
}

// ClaudeInPane suppresses an outside row even if the host has lost the
// session binding. Keep the busy session visible without claiming that pane.
func (f *BgFlow) unplacedBusyCLI(c BgProc) bool {
	if !c.busyCLI() {
		return false
	}
	refs := f.h.EnginePaneRefs(f.h.PaneEnvOfPID(c.pid))
	if len(refs) == 0 {
		return false
	}
	last := f.h.LastPane(c.sessionID)
	return f.h.ClaudeAgentInRefs(refs) || (last != "" && slices.Contains(refs, last) && f.h.HostKindEnabled(host.ParsePane(last).Kind))
}

// SessionsIn lists live claudes outside Persona's panes that are not in seen,
// including placeholders before their first transcript: background sessions, the
// desktop app's and sessions in other terminals. The field-heavy metadata
// effects (quickMeta, the node pass and the desktop index) stay behind BgHost;
// the per-session status, capability and attention decisions live here.
// It also reconciles existing pane rows and returns read-only rows for busy sessions with a lost binding.
func (f *BgFlow) SessionsIn(procs []BgProc, rows []proto.Session, seen map[string]bool, livePanes map[string]bool, grace, forget time.Duration) []proto.Session {
	if len(procs) == 0 {
		f.h.SetOutsideListed(nil)
		return nil
	}
	f.recoverPaneActivity(rows, procs)
	var out []proto.Session
	listed := map[string]bool{}
	var desktop BgDesktopIndex // read once, when a desktop session is listed
	projects := map[string]string{}
	for _, c := range procs {
		id := c.sessionID
		if _, exists := listed[id]; seen[id] || exists {
			continue // a pane lists it (and a cli claude's environment is not read for nothing)
		}
		if sess := f.h.ClaudeProcHerdrSession(c); f.h.HerdrSessionBlocked(sess) && !f.h.IsAssistantSessionIn(id) && !f.h.KeptSessions()[id] {
			f.h.NoteHerdrSessionID(id, sess)
			continue
		}
		source := f.OutsideSource(c, grace, forget)
		if source == "" && !f.unplacedBusyCLI(c) {
			continue
		}
		p := f.h.TranscriptPathIn(id)
		mv := f.h.ZeroMeta()
		var updatedAt time.Time
		var rev int64
		if c.statusUpdatedAt > 0 {
			updatedAt = time.UnixMilli(c.statusUpdatedAt).UTC()
		} else if c.startedAt > 0 {
			updatedAt = time.UnixMilli(c.startedAt).UTC()
		}
		if p != "" {
			st, err := f.h.PassStat(p)
			if err == nil {
				mv = f.h.Meta(p, st)
				updatedAt, rev = f.h.LastUsed(mv, st), st.Size()
			} else if !os.IsNotExist(err) {
				continue
			}
		}
		status, ok := mapStatus(c.status)
		if !ok {
			status = proto.StatusUnknown
		}
		desktopArchived := false
		if source == proto.SourceClaudeDesktop {
			if desktop == nil {
				desktop = f.h.ReadDesktopIndex()
			}
			desktopArchived = desktop.Archived(id)
			if desktopArchived {
				if status == proto.StatusDone {
					status = proto.StatusIdle
				}
			} else if status == proto.StatusIdle && f.h.DesktopTurnUnread(id, desktop) {
				// Its last turn ended while nobody looked: Unread until it is seen.
				status = proto.StatusDone
			}
		}
		// Its turn ended on the app's end-of-turn question to the owner, marked blocked.
		endAsk := ""
		if p != "" && source == proto.SourceClaudeDesktop && !desktopArchived && (status == proto.StatusIdle || status == proto.StatusDone) {
			if endAsk = EndOfTurnAsk(p); endAsk != "" {
				status = proto.StatusBlocked
			}
		}
		title, model, surface := "", "", ""
		if mv != nil {
			title, model, surface = mv.Title(), mv.Model(), mv.Surface()
		}
		s := proto.Session{
			SessionID: id, Cwd: c.cwd, Status: status, Agent: "claude", Title: title, SourceKind: source,
			Model: f.h.ShownModel(id, model), LastText: f.h.Snippet(metaLastText(mv)), UpdatedAt: updatedAt, Rev: rev, AgentSurface: surface,
		}
		if source == "" {
			// An empty source denotes a writable legacy terminal to consumers.
			s.SourceKind = proto.SourceClaudeTerminal
			s.ReadOnlyReason = proto.ReadOnlyClaudeUnbound
			s.Capabilities = &proto.SessionCapabilities{Read: true, Modes: proto.CanModes(false), QueueEdit: proto.Bool(false), QueueSendNow: proto.Bool(false)}
			f.h.DecorateIn(&s)
			out = append(out, s)
			listed[id] = false // deduplicate without advertising an outside delivery route
			continue
		}
		listed[id] = true
		s.Capabilities, s.ReadOnlyReason = OutsideCapabilities(c)
		if f.h.CcPluginInput(id, c.pid) {
			if s.Capabilities == nil {
				s.Capabilities = &proto.SessionCapabilities{Read: true}
			}
			s.Capabilities.Send = true
			s.Capabilities.PluginInput = true // the owner's messages go in as their input
			s.ReadOnlyReason = ""
			if f.h.CcPluginSettingsCapable(id, c.pid) {
				s.Capabilities.Model = proto.Bool(true)
				s.Efforts = slices.Clone(proto.EffortLevels)
			}
		}
		if s.Capabilities != nil && c.status == "busy" && f.h.CcPluginsInterruptCapable(id, c.pid) {
			s.Capabilities.Interrupt = true
		}
		pluginPerms := f.h.CcPluginPermissionsCapable(id, c.pid)
		pluginPassedOver := f.h.CcPluginClassicPassedOver(id, c.pid)
		if s.Capabilities != nil && pluginPerms {
			s.Capabilities.Approve = true
		}
		// A claude in a tmux pane says where it runs and no hooks of Persona's run there: the pane's screen is what its
		// approval shows on, so it gets that screen and the keys into it.
		if pane := f.OutsidePane(c); pane != "" {
			s.PaneID = pane
			if s.Capabilities == nil {
				s.Capabilities = &proto.SessionCapabilities{Read: true}
			}
			s.Capabilities.Terminal = true
			s.Capabilities.Send = true
			s.Capabilities.Approve = true
			s.Capabilities.Interrupt = true
			s.Capabilities.PluginInput = false // this pane, not the plugin, carries the owner's input
			s.Capabilities.Model = proto.Bool(true)
			s.Capabilities.Modes = proto.CanModes(true)
			s.Capabilities.QueueEdit, s.Capabilities.QueueSendNow = proto.Bool(true), proto.Bool(true)
			s.Efforts = slices.Clone(proto.EffortLevels)
			s.ReadOnlyReason = ""
			livePanes[pane] = true // its dialog read is kept while the claude lives
			// Its own status file says waiting when a dialog has the keyboard, but a build that does not.
			if status == proto.StatusIdle || status == proto.StatusDone || status == proto.StatusUnknown {
				if head := f.h.DialogOn(id, pane); head != "" {
					s.Status, s.AttentionReason = proto.StatusBlocked, head
				}
			} else if status == proto.StatusBlocked {
				s.AttentionReason = f.h.DialogOn(id, pane)
			}
		}
		if endAsk != "" && s.AttentionReason == "" {
			s.AttentionReason = endAsk
		}
		if desktopArchived && !s.Assistant && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) {
			f.h.SettleDownstreamArchived(&s)
		}
		hasActiveCard := f.h.ActiveAsk(id) || f.h.HasActivePermission(id)
		hasPublishedAsk := s.Capabilities != nil && s.Capabilities.Send && s.PaneID == "" && f.h.HasOutsideAsk(id)
		// Reconcile the pane-less held records before deriving the card capability.
		if s.PaneID == "" && f.h.HeldHasRecords(id) {
			f.h.ReconcileHeld(id, c)
		}
		hasReadOnlyHeld := s.PaneID == "" && f.h.HeldHasConfirmed(id, time.Now())
		if hasActiveCard || hasPublishedAsk || hasReadOnlyHeld {
			if s.Capabilities == nil {
				s.Capabilities = &proto.SessionCapabilities{Read: true}
			}
			s.Capabilities.Approve = true
		}
		if status == proto.StatusBlocked && s.AttentionReason == "" && !hasActiveCard {
			if pluginPassedOver {
				s.AttentionReason = proto.AttentionClaudePluginPassedOver
			} else if source == proto.SourceClaudeDesktop && pluginPerms {
				s.AttentionReason = proto.AttentionClaudeDesktopComputer
			} else {
				s.AttentionReason = proto.AttentionClaudeComputer
			}
			if !pluginPerms && s.Capabilities != nil && s.Capabilities.Send && s.PaneID == "" && (hasPublishedAsk || f.h.PendingOutsideAsk(c)) {
				s.AttentionReason = proto.AttentionClaudeAnswer
				s.Capabilities.Approve = true
			}
		}
		if s.Cwd == "" && mv != nil {
			s.Cwd = mv.Cwd()
		}
		// The transcript's title first, then a chosen name, then the first message.
		if s.Title == "" && c.nameSource != "derived" {
			s.Title = c.name
		}
		f.h.Untitled(&s, mv)
		if s.Title == "" {
			s.Title = c.name
		}
		if mv != nil {
			f.h.SetSessionContext(&s, mv)
			f.h.OrcaNote(id, mv.First(), p) // a worker Orca dispatched
		}
		if mv != nil && (mv.AgentIntroduced() || (desktop != nil && desktop.Scheduled(id)) ||
			(transcript.ClaudeOneShot(c.entrypoint) && source != proto.SourceClaudeDesktop)) {
			s.SetAgentIntroduced(true)
		}
		if c.pid > 0 {
			if env := f.h.PaneEnvOfPID(c.pid); env != nil && (s.ContextTokens > 0 || !s.AgentIntroduced()) {
				if s.ContextTokens > 0 {
					f.h.SetClaudeProcessWindow(&s, env)
				}
				if !s.AgentIntroduced() && f.h.AgentIntroducedByEnv(env, "claude", id) {
					s.SetAgentIntroduced(true)
				}
			}
		}
		if mv != nil {
			s.ModelFallback = mv.ModelFallback()
			f.h.MetaPutActivity(&s, mv)
		}
		var level string
		var observedAt time.Time
		if source == proto.SourceClaudeDesktop {
			if observed, atMS, pid := f.h.ObservedEffort(id); pid != 0 && pid == c.pid {
				level, observedAt = observed, time.UnixMilli(atMS)
			}
		}
		if mv != nil {
			s.PermissionMode, s.Effort = f.h.CurrentModesWithEffort(id, mv, level, observedAt)
			f.h.MetaTurnErrSet(&s, mv)
			if status == proto.StatusWorking || status == proto.StatusBlocked {
				s.Queued = mv.Queue()
			}
			s.WokeByTask = mv.Wake()
			f.h.SetBackground(&s, mv)
		}
		f.h.SetBackgroundWait(&s)
		if mv != nil {
			s.Loop, s.Goal, s.Plan = mv.Loop(), mv.Goal(), mv.Plan()
		}
		s.Subagents = f.h.SubagentsInPass(id)
		if source == proto.SourceClaudeDesktop && desktop != nil {
			f.h.DecorateClaudeDesktop(&s, desktop, projects)
		}
		f.h.DecorateIn(&s)
		out = append(out, s)
	}
	f.h.SetOutsideListed(listed)
	return out
}

// mapStatus is the sink-side copy of the status file mapping; the node adapter
// also owns the shared map for its other call sites, and MapStatus is the
// injection used by the orchestrator. This helper keeps the projection's
// lookup total for the rapid tests.
func mapStatus(raw string) (string, bool) {
	switch raw {
	case "busy":
		return proto.StatusWorking, true
	case "idle", "shell":
		return proto.StatusIdle, true
	case "waiting":
		return proto.StatusBlocked, true
	default:
		return "", false
	}
}

func metaLastText(mv BgMetaView) string {
	if mv == nil {
		return ""
	}
	return mv.LastText()
}
