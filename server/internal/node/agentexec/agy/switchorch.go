package agy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Live model/effort switching orchestration for running Antigravity CLI
// terminal sessions (#14870). The node root keeps the catalog cache, Node
// state and locking; this file holds the algorithm that reads those ports and
// drives the pane command/poll loop.

// SwitchOrchEntry is the alias shape of one discovered model's effort metadata.
type SwitchOrchEntry = switchOrchEntry

type switchOrchEntry struct {
	Efforts       []string
	DefaultEffort string
}

// SwitchOrchPendingModel is the alias shape of a model override waiting for
// the transcript to settle.
type SwitchOrchPendingModel = switchOrchPendingModel

type switchOrchPendingModel struct {
	Model string
	From  string
	At    time.Time
}

// SwitchOrchMode is the alias shape of the agy-relevant fields of the node's
// session mode record; other mode fields stay in the root.
type SwitchOrchMode = switchOrchMode

type switchOrchMode struct {
	Mode        string
	Effort      string
	EffortAt    time.Time
	EffortModel string
	Model       *SwitchOrchPendingModel
	// ClearAwaited reports that the root must drop the mode's awaited marker
	// after a non-empty model switch.
	ClearAwaited bool
}

// SwitchOrchDeps is the alias of the narrow node-local port the switch
// orchestration needs. Every field is a function or value the root binds;
// mutable Node state stays behind the closures.
type SwitchOrchDeps = switchOrchDeps

type switchOrchDeps struct {
	AgyAgent    string
	HasNode     bool
	HasRuntimes bool
	Home        string
	PendingTTL  time.Duration

	// Candidates mirrors the root's transcriptindex-backed model candidate rule.
	Candidates func(models ...string) []string

	Fingerprint    func(launcher string) string
	CachedModels   func(key string) ([]proto.AgentModel, bool)
	RuntimeCatalog func(name, model string) (SwitchOrchEntry, bool)

	GlobalLock   func()
	GlobalUnlock func()
	GlobalGet    func(key string) (SwitchOrchEntry, bool)
	GlobalPut    func(key string, entry SwitchOrchEntry)

	ShownModel         func(id, fromTranscript string) string
	StateLauncherModel func(id string) (launcher, model string)
	StateAppMode       func(id string) string
	Mode               func(id string) (SwitchOrchMode, bool)
	Agents             func() []host.Agent

	Conversation        func(id, pane string) string
	RuntimeModel        func(conversation string) (string, bool)
	TranscriptMetaModel func(conversation string) string

	SwitchingRefusal func(id string) error
	TakeWrites       func(id string) func()
	Agent            func(id string) (host.Agent, bool)
	WorkSentRecent   func(pane string, now time.Time) bool
	CheckPane        func(ctx context.Context, pane, agent, kind string) error
	StartNotice      func(text string) bool
	BusyRefusal      func() error
	DraftRefusal     func() error
	UnreadBoxRefusal func() error
	ModesUnsupported func() error
	NoPaneForModes   func(id string) error

	HostPrompt      func(ctx context.Context, pane, cmd string) error
	DeliveryRefusal func(err error) error
	Uncertain       func(err error) error
	TypeInput       func(pane, cmd string)
	Sleep           func(ctx context.Context) bool
	ReadPane        func(ctx context.Context, pane, source string, lines int) (string, error)
	SendKeys        func(ctx context.Context, pane, keys string) error

	NoteSwitch         func(id, model, from, effortModel, effort string, setEffort bool)
	RuntimeModelEffort func(launcher, model, effort string) (string, string)
	NotifySessions     func()
	NoteModes          func(id, mode, effort string)
	PrevEffort         func(id string) string
}

// SwitchOrchRecordCatalog caches discovered `agy models` effort metadata. It
// mirrors the node's historical recordAgyModelCatalog exactly.
func SwitchOrchRecordCatalog(models []proto.AgentModel, d SwitchOrchDeps) bool {
	if len(models) == 0 {
		return false
	}
	d.GlobalLock()
	defer d.GlobalUnlock()
	changed := false
	put := func(key string, entry switchOrchEntry) {
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" {
			return
		}
		prev, ok := d.GlobalGet(key)
		if ok && prev.DefaultEffort == entry.DefaultEffort && slices.Equal(prev.Efforts, entry.Efforts) {
			return
		}
		d.GlobalPut(key, switchOrchEntry{
			Efforts:       slices.Clone(entry.Efforts),
			DefaultEffort: entry.DefaultEffort,
		})
		changed = true
	}
	for _, m := range models {
		entry := switchOrchEntry{Efforts: m.Efforts, DefaultEffort: m.DefaultEffort}
		put(m.ID, entry)
		if proto.IsOrchestratorModelID(m.ID) {
			continue
		}
		if base, _, ok := proto.SplitModelEffortSuffix(proto.TrimModelWindow(m.ID)); ok {
			if _, exists := d.GlobalGet(strings.ToLower(base)); !exists && len(m.Efforts) > 0 {
				put(base, switchOrchEntry{Efforts: m.Efforts})
			}
		}
	}
	return changed
}

// SwitchOrchLookupCatalog finds a model's effort metadata in a catalog row set;
// found is true even when the matched entry advertises no efforts.
func SwitchOrchLookupCatalog(models []proto.AgentModel, model string, candidates []string) (SwitchOrchEntry, bool) {
	for _, c := range candidates {
		target := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if target == "" {
			continue
		}
		for _, m := range models {
			id := strings.ToLower(strings.TrimSpace(m.ID))
			if id == target {
				return SwitchOrchEntry{Efforts: slices.Clone(m.Efforts), DefaultEffort: m.DefaultEffort}, true
			}
		}
	}
	for _, c := range candidates {
		target := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if target == "" {
			continue
		}
		for _, m := range models {
			base, _, ok := proto.SplitModelEffortSuffix(proto.TrimModelWindow(m.ID))
			if ok && strings.EqualFold(base, target) {
				return SwitchOrchEntry{Efforts: slices.Clone(m.Efforts)}, true
			}
		}
	}
	return SwitchOrchEntry{}, false
}

// SwitchOrchCatalogFor looks up a model's effort metadata without blocking on
// CLI execution: launcher cache, runtime catalog, then the global CLI cache.
func SwitchOrchCatalogFor(d SwitchOrchDeps, launcher, model string) (SwitchOrchEntry, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return SwitchOrchEntry{}, false
	}
	if d.HasNode {
		name := launcherNameOr(d.AgyAgent, launcher)
		key := launcherCacheKey(d, name)
		if models, ok := d.CachedModels(key); ok && len(models) > 0 {
			if entry, found := SwitchOrchLookupCatalog(models, model, d.Candidates(model)); found {
				return entry, true
			}
		}
		if d.HasRuntimes {
			if entry, found := d.RuntimeCatalog(name, model); found {
				return entry, true
			}
		}
	}
	d.GlobalLock()
	var entry SwitchOrchEntry
	var found bool
	for _, c := range d.Candidates(model) {
		key := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if key == "" {
			continue
		}
		if hit, ok := d.GlobalGet(key); ok {
			entry = SwitchOrchEntry{Efforts: slices.Clone(hit.Efforts), DefaultEffort: hit.DefaultEffort}
			found = true
			break
		}
	}
	d.GlobalUnlock()
	if found {
		return entry, true
	}
	if d.HasNode && d.HasRuntimes {
		return d.RuntimeCatalog(d.AgyAgent, model)
	}
	return SwitchOrchEntry{}, false
}

func launcherNameOr(agyAgent, launcher string) string {
	if name := strings.TrimSpace(launcher); name != "" {
		return name
	}
	return agyAgent
}

func launcherCacheKey(d SwitchOrchDeps, name string) string {
	return d.Home + "\x00" + name + "\x00" + d.AgyAgent + "\x00" + d.Fingerprint(name)
}

// SwitchOrchShownEffort reports the live effort override still valid for the
// active model and transcript.
func SwitchOrchShownEffort(m SwitchOrchMode, activeModel, fromTranscript string, ttl time.Duration) string {
	if m.Effort == "" || time.Since(m.EffortAt) > ttl {
		return ""
	}
	if m.EffortModel != "" {
		if activeModel == "" || SameModel(activeModel, m.EffortModel) {
			return m.Effort
		}
		return ""
	}
	if m.Model == nil || fromTranscript == m.Model.From || SameModel(fromTranscript, m.Model.Model) {
		return m.Effort
	}
	return ""
}

// SwitchOrchPaneControls populates live model, effort and permission controls
// on a terminal agy row.
func SwitchOrchPaneControls(d SwitchOrchDeps, s *proto.Session, id string) {
	if s == nil {
		return
	}
	fromTranscript := s.Model
	s.Model = d.ShownModel(id, fromTranscript)

	stLauncher, stModel := d.StateLauncherModel(id)
	activeModel := firstNonEmpty(s.Model, stModel)
	m, hasModes := d.Mode(id)
	s.PermissionMode = firstNonEmpty(m.Mode, s.PermissionMode)
	// terminalModesRow pre-populates s.Effort using Claude's unconditional mode rule; recompute it for agy panes
	// so expired overrides and TUI model switches cannot leak stale effort values.
	s.Effort = ""
	if hasModes {
		s.Effort = SwitchOrchShownEffort(m, activeModel, fromTranscript, d.PendingTTL)
	}
	if s.Effort == "" {
		if e := ModelEffort(activeModel); e != "" {
			s.Effort = e
		}
	}

	if s.Capabilities == nil || !s.Capabilities.Send {
		return
	}
	s.Capabilities.Model = proto.Bool(true)
	s.Capabilities.Modes = proto.CanModes(s.PermissionMode != proto.ModeBypass)
	s.Capabilities.PermissionModes = 0
	if *s.Capabilities.Modes {
		s.Capabilities.PermissionModes = proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan)
	}

	if entry, ok := SwitchOrchCatalogFor(d, firstNonEmpty(s.Launcher, stLauncher), activeModel); ok && len(entry.Efforts) > 0 {
		s.Efforts = entry.Efforts
		if s.Effort == "" && entry.DefaultEffort != "" {
			s.Effort = entry.DefaultEffort
		}
	}
}

// SwitchOrchHasLivePane reports whether any non-terminal agy agent row exists.
func SwitchOrchHasLivePane(d SwitchOrchDeps) bool {
	for _, a := range d.Agents() {
		if a.Agent == d.AgyAgent && a.PaneID != "" && a.AgentStatus != proto.StatusOffline && a.AgentStatus != proto.StatusInterrupted {
			return true
		}
	}
	return false
}

// SwitchOrchTranscriptModel resolves the model agy is writing: a runtime row
// for the conversation, else the parsed transcript metadata.
func SwitchOrchTranscriptModel(d SwitchOrchDeps, id, pane string) string {
	conversation := d.Conversation(id, pane)
	if conversation == "" {
		return ""
	}
	if model, ok := d.RuntimeModel(d.AgyAgent + "-" + conversation); ok && model != "" {
		return model
	}
	return d.TranscriptMetaModel(conversation)
}

// SwitchOrchNoteSwitch records a model/effort switch in the mode record.
func SwitchOrchNoteSwitch(m *SwitchOrchMode, model, from, effortModel, effort string, setEffort bool, now time.Time, ttl time.Duration) {
	if model != "" {
		m.Model = &SwitchOrchPendingModel{Model: model, From: from, At: now}
		m.ClearAwaited = true
	} else if m.Model != nil && (m.Model.From != from || time.Since(m.Model.At) > ttl) {
		m.Model = nil
	}
	if setEffort {
		if effort == "" {
			m.Effort, m.EffortAt, m.EffortModel = "", time.Time{}, ""
		} else {
			m.Effort, m.EffortAt, m.EffortModel = effort, now, strings.TrimSpace(proto.TrimModelWindow(effortModel))
		}
	}
}

// SwitchOrchRunCommand types an agy slash command and polls the pane until
// check accepts the newly printed transcript, the picker opens, or the command
// is refused.
func SwitchOrchRunCommand(d SwitchOrchDeps, ctx context.Context, pane, cmd, before string, check func(delta string) error) (string, error) {
	if err := d.HostPrompt(ctx, pane, cmd); err != nil {
		if r := d.DeliveryRefusal(err); r != nil {
			return before, r
		}
		return before, d.Uncertain(err)
	}
	d.TypeInput(pane, cmd)
	last := before
	var lastErr error
	for range 15 {
		if ctx.Err() != nil {
			return last, ctx.Err()
		}
		if !d.Sleep(ctx) {
			return last, ctx.Err()
		}
		s, err := d.ReadPane(ctx, pane, "visible", 60)
		if err != nil {
			if ctx.Err() != nil {
				return last, ctx.Err()
			}
			continue
		}
		last = s
		if PickerOpen(s) {
			_ = d.SendKeys(ctx, pane, "escape")
			return s, fmt.Errorf("Antigravity CLI opened an interactive picker instead of applying %q; cancelled", cmd)
		}
		err = check(ScreenDelta(before, s))
		if err == nil {
			return s, nil
		}
		lastErr = err
		var unconfirmed switchUnconfirmed
		if !errors.As(err, &unconfirmed) {
			return s, err
		}
	}
	if lastErr != nil {
		return last, lastErr
	}
	return last, check(ScreenDelta(before, last))
}

// SwitchOrchPanePermissionMode reads the cycle-mode hint from the composer
// box unless a start notice or chooser screen is showing.
func SwitchOrchPanePermissionMode(text string, startNotice func(string) bool) string {
	if startNotice(text) || screen.Choosing(text) {
		return ""
	}
	return PanePermissionMode(text)
}

// SwitchOrchPermissionModeState returns the live mode override or the
// persisted state mode.
func SwitchOrchPermissionModeState(d SwitchOrchDeps, id string) string {
	stMode := d.StateAppMode(id)
	m, _ := d.Mode(id)
	return firstNonEmpty(m.Mode, stMode)
}

// SwitchOrchSetPaneModes switches model, effort or permission mode on a live
// terminal agy session.
func SwitchOrchSetPaneModes(d SwitchOrchDeps, ctx context.Context, id, model, mode, effort string) error {
	model = strings.TrimSpace(model)
	mode = strings.TrimSpace(mode)
	effort = strings.TrimSpace(effort)

	if mode != "" && (mode != proto.ModeDefault && mode != proto.ModePlan || SwitchOrchPermissionModeState(d, id) == proto.ModeBypass) {
		return d.ModesUnsupported()
	}
	if model == "" && effort == "" && mode == "" {
		return nil
	}

	var modelCmd, effortCmd string
	var err error
	if model != "" {
		if modelCmd, err = ModelCommand(model); err != nil {
			return err
		}
	}
	if effort != "" {
		if effortCmd, err = EffortCommand(effort); err != nil {
			return err
		}
	}
	if err := d.SwitchingRefusal(id); err != nil {
		return err
	}

	defer d.TakeWrites(id)()

	live, ok := d.Agent(id)
	if !ok || live.Agent != d.AgyAgent || live.PaneID == "" || live.AgentStatus == proto.StatusOffline || live.AgentStatus == proto.StatusInterrupted {
		return d.NoPaneForModes(id)
	}
	if live.AgentStatus == proto.StatusWorking || live.AgentStatus == proto.StatusBlocked || d.WorkSentRecent(live.PaneID, time.Now()) {
		return d.BusyRefusal()
	}
	if err := d.CheckPane(ctx, live.PaneID, d.AgyAgent, ""); err != nil {
		return err
	}
	before, err := d.ReadPane(ctx, live.PaneID, "visible", 60)
	if err != nil {
		return d.UnreadBoxRefusal()
	}
	if HasDraft(before) && SwitchOrchPanePermissionMode(before, d.StartNotice) == "" {
		return d.DraftRefusal()
	}

	stLauncher, stModel := d.StateLauncherModel(id)
	fromTranscript := SwitchOrchTranscriptModel(d, id, live.PaneID)
	curModel := firstNonEmpty(d.ShownModel(id, fromTranscript), stModel)
	targetModel := firstNonEmpty(model, curModel)

	if effort != "" && targetModel != "" {
		if entry, found := SwitchOrchCatalogFor(d, stLauncher, targetModel); found {
			if len(entry.Efforts) == 0 {
				return fmt.Errorf("Antigravity model %q does not support reasoning effort", targetModel)
			}
			if !slices.Contains(entry.Efforts, effort) {
				return fmt.Errorf("Antigravity model %q does not support effort %q (available: %s)", targetModel, effort, strings.Join(entry.Efforts, ", "))
			}
		}
	}

	screenNow := before
	if model != "" {
		screenNow, err = SwitchOrchRunCommand(d, ctx, live.PaneID, modelCmd, screenNow, func(delta string) error {
			return ModelOutcome(delta, model)
		})
		if err != nil {
			return err
		}
		reconciledEffort := SwitchOrchReconcileEffort(d, id, stLauncher, model)
		d.NoteSwitch(id, model, fromTranscript, model, reconciledEffort, true)
		if effort != "" && ModelEffort(model) == effort {
			effort = ""
		}
	}

	if effort != "" {
		if _, err := SwitchOrchRunCommand(d, ctx, live.PaneID, effortCmd, screenNow, func(delta string) error {
			return EffortOutcome(delta, effort)
		}); err != nil {
			if model != "" {
				d.NotifySessions()
			}
			return err
		}
		active := firstNonEmpty(model, curModel)
		nextModel, effortModel := "", active
		if active != "" {
			if variant, _ := d.RuntimeModelEffort(stLauncher, active, effort); variant != active {
				nextModel = variant
				effortModel = variant
			}
		}
		d.NoteSwitch(id, nextModel, fromTranscript, effortModel, effort, true)
	}

	defer d.NotifySessions()
	if mode != "" {
		if err := SwitchOrchSetPermissionMode(d, ctx, live.PaneID, mode); err != nil {
			return err
		}
		d.NoteModes(id, mode, "")
	}
	return nil
}

const (
	// switchOrchModeKeys is how many shift+tab presses one change of mode takes at most.
	switchOrchModeKeys = 5
	// switchOrchModeUnseen is how many looks one change of mode spends on a prompt line its last key has not
	// changed yet: 16 s at the node's 200 ms, as long as Claude Code's terminal gets (modelpool's tuiModeUnseen).
	switchOrchModeUnseen = 80
)

// SwitchOrchSetPermissionMode cycles the composer's permission mode until the
// screen shows the wanted mode or the keys run out. A key goes in only once the
// effect of the one before it was seen: a screen that did not change is no
// reason to press again.
func SwitchOrchSetPermissionMode(d SwitchOrchDeps, ctx context.Context, pane, want string) error {
	before, unseen := "", switchOrchModeUnseen
	for keys := 0; ; {
		text, err := d.ReadPane(ctx, pane, "visible", 60)
		if err != nil {
			return err
		}
		current := SwitchOrchPanePermissionMode(text, d.StartNotice)
		if current == want {
			return nil
		}
		if current == "" {
			break
		}
		// The prompt line and not the mode: several modes read as "other".
		if prompt := composerPromptLine(text); keys == 0 || prompt != before {
			if keys == switchOrchModeKeys {
				break
			}
			if err := d.SendKeys(ctx, pane, "shift+tab"); err != nil {
				return err
			}
			before = prompt
			keys++
		} else if unseen--; unseen < 0 {
			break
		}
		if !d.Sleep(ctx) {
			return ctx.Err()
		}
	}
	return NewSwitchUnconfirmed("permission mode", want)
}

// SwitchOrchReconcileEffort computes the effective effort after switching to
// model: a suffixed variant selects its own tier; an unsuffixed model keeps
// the previous effort only if supported.
func SwitchOrchReconcileEffort(d SwitchOrchDeps, id, launcher, model string) string {
	if proto.IsOrchestratorModelID(model) {
		return ""
	}
	if e := ModelEffort(model); e != "" {
		return e
	}
	entry, found := SwitchOrchCatalogFor(d, launcher, model)
	if found {
		if len(entry.Efforts) == 0 {
			return ""
		}
		if entry.DefaultEffort != "" {
			return entry.DefaultEffort
		}
	}
	prev := d.PrevEffort(id)
	if prev != "" && (!found || slices.Contains(entry.Efforts, prev)) {
		return prev
	}
	return ""
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
