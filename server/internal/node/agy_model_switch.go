package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Live model and effort switching on running Antigravity CLI (agy) terminal sessions (#14870).
//
// Terminal agy sessions accept `/model <id>` and `/effort <level>` directly in the TUI.
// Unlike Claude Code, agy echoes only `> /model` or `> /effort` without the argument, so
// confirmation compares newly printed transcript lines against the pre-command screen snapshot.

type agyCatalogEntry struct {
	efforts       []string
	defaultEffort string
}

var agyModelCatalogCache = struct {
	sync.Mutex
	byID map[string]agyCatalogEntry
}{byID: map[string]agyCatalogEntry{}}

// recordAgyModelCatalog caches discovered `agy models` effort metadata so live terminal
// agy sessions can advertise supported efforts without spawning a subprocess per list call.
func recordAgyModelCatalog(models []proto.AgentModel) bool {
	if len(models) == 0 {
		return false
	}
	agyModelCatalogCache.Lock()
	defer agyModelCatalogCache.Unlock()
	changed := false
	put := func(key string, entry agyCatalogEntry) {
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" {
			return
		}
		prev, ok := agyModelCatalogCache.byID[key]
		if ok && prev.defaultEffort == entry.defaultEffort && slices.Equal(prev.efforts, entry.efforts) {
			return
		}
		agyModelCatalogCache.byID[key] = agyCatalogEntry{
			efforts:       slices.Clone(entry.efforts),
			defaultEffort: entry.defaultEffort,
		}
		changed = true
	}
	for _, m := range models {
		entry := agyCatalogEntry{efforts: m.Efforts, defaultEffort: m.DefaultEffort}
		put(m.ID, entry)
		if proto.IsOrchestratorModelID(m.ID) {
			continue
		}
		if base, _, ok := proto.SplitModelEffortSuffix(proto.TrimModelWindow(m.ID)); ok {
			if _, exists := agyModelCatalogCache.byID[strings.ToLower(base)]; !exists && len(m.Efforts) > 0 {
				put(base, agyCatalogEntry{efforts: m.Efforts})
			}
		}
	}
	return changed
}

func lookupAgyCatalogEntry(models []proto.AgentModel, model string) (agyCatalogEntry, bool) {
	candidates := agyModelCandidates(model)
	for _, c := range candidates {
		target := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if target == "" {
			continue
		}
		for _, m := range models {
			id := strings.ToLower(strings.TrimSpace(m.ID))
			if id == target {
				return agyCatalogEntry{efforts: slices.Clone(m.Efforts), defaultEffort: m.DefaultEffort}, true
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
				return agyCatalogEntry{efforts: slices.Clone(m.Efforts)}, true
			}
		}
	}
	return agyCatalogEntry{}, false
}

// agyCatalogFor looks up a model's discovered effort metadata without blocking on CLI execution.
func (n *Node) agyCatalogFor(launcher, model string) (agyCatalogEntry, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return agyCatalogEntry{}, false
	}
	if n != nil {
		name := cmp.Or(strings.TrimSpace(launcher), agyAgent)
		key := n.home + "\x00" + name + "\x00" + agyAgent + "\x00" + n.catalogFingerprint(name)
		launcherModelsCache.Lock()
		cached, ok := launcherModelsCache.got[key]
		launcherModelsCache.Unlock()
		if ok && len(cached.Models) > 0 {
			if entry, found := lookupAgyCatalogEntry(cached.Models, model); found {
				return entry, true
			}
		}
		if n.runtimes != nil {
			if entry, found := n.agyRuntimeCatalogLookup(name, model); found {
				return entry, true
			}
		}
	}
	agyModelCatalogCache.Lock()
	for _, c := range agyModelCandidates(model) {
		key := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if key == "" {
			continue
		}
		if entry, ok := agyModelCatalogCache.byID[key]; ok {
			agyModelCatalogCache.Unlock()
			return agyCatalogEntry{efforts: slices.Clone(entry.efforts), defaultEffort: entry.defaultEffort}, true
		}
	}
	agyModelCatalogCache.Unlock()
	if n != nil && n.runtimes != nil {
		return n.agyRuntimeCatalogLookup(agyAgent, model)
	}
	return agyCatalogEntry{}, false
}

func (n *Node) agyRuntimeCatalogLookup(name, model string) (agyCatalogEntry, bool) {
	h := n.runtimes.launcherRuntime(name)
	res, ok := launcherModelsOf(h, name)
	if !ok || (res.Agent != "" && res.Agent != agyAgent) || len(res.Models) == 0 {
		return agyCatalogEntry{}, false
	}
	if name == agyAgent && (n.isBuiltinAgyRuntime(h) || h.localAgyRuntime()) {
		return lookupAgyCatalogEntry(agy.NormalizePaneModels(res.Models), model)
	}
	return lookupAgyCatalogEntry(res.Models, model)
}

// agyModelEffort extracts the trailing effort tier from a suffixed agy model ID, or "" if none.
func agyModelEffort(model string) string { return agy.ModelEffort(model) }

func (n *Node) agyCatalogModels(launcher string) []proto.AgentModel {
	if n == nil {
		return nil
	}
	name := cmp.Or(strings.TrimSpace(launcher), agyAgent)
	key := n.home + "\x00" + name + "\x00" + agyAgent + "\x00" + n.catalogFingerprint(name)
	launcherModelsCache.Lock()
	cached, ok := launcherModelsCache.got[key]
	launcherModelsCache.Unlock()
	if ok && len(cached.Models) > 0 {
		return cached.Models
	}
	if n.runtimes != nil {
		if res, ok := launcherModelsOf(n.runtimes.launcherRuntime(name), name); ok && (res.Agent == "" || res.Agent == agyAgent) && len(res.Models) > 0 {
			return res.Models
		}
		if name != agyAgent {
			if res, ok := launcherModelsOf(n.runtimes.launcherRuntime(agyAgent), agyAgent); ok && len(res.Models) > 0 {
				return res.Models
			}
		}
	}
	return nil
}

// agyRuntimeModelEffort uses the companion's concrete rows. Older companions
// without a catalog can only resolve a model that already carries a suffix.
func (n *Node) agyRuntimeModelEffort(launcher, model, effort string) (string, string) {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" {
		return model, effort
	}
	if rows := n.agyCatalogModels(launcher); len(rows) > 0 {
		match := proto.ResolveCatalogModelEffort(rows, model, effort, proto.CatalogResolveOptions{AllowDefaultEffort: true})
		if match.Matched {
			return match.ConcreteModel, match.WireEffort
		}
	} else if resolved, ok := proto.ResolveEffortVariantModel(model, effort); ok {
		return resolved, ""
	}
	return model, effort
}

func agySameModel(a, b string) bool { return agy.SameModel(a, b) }

func agyShownEffort(m sessionModes, activeModel, fromTranscript string) string {
	if m.Effort == "" || time.Since(m.EffortAt) > pendingModelTTL {
		return ""
	}
	if m.agyEffortModel != "" {
		if activeModel == "" || agySameModel(activeModel, m.agyEffortModel) {
			return m.Effort
		}
		return ""
	}
	if m.Model == nil || fromTranscript == m.Model.From || agySameModel(fromTranscript, m.Model.Model) {
		return m.Effort
	}
	return ""
}

// agyPaneControls populates live model, effort and permission controls on a terminal agy row.
func (n *Node) agyPaneControls(s *proto.Session, id string) {
	if s == nil {
		return
	}
	fromTranscript := s.Model
	s.Model = n.shownModel(id, fromTranscript)

	var stLauncher, stModel string
	if n.state != nil {
		if st, ok := n.state.get(id); ok {
			stLauncher, stModel = st.Launcher, st.Model
		}
	}
	activeModel := cmp.Or(s.Model, stModel)
	n.mu.Lock()
	m, hasModes := n.modes[id]
	n.mu.Unlock()
	s.PermissionMode = cmp.Or(m.Mode, s.PermissionMode)
	// terminalModesRow pre-populates s.Effort using Claude's unconditional mode rule; recompute it for agy panes
	// so expired overrides and TUI model switches cannot leak stale effort values.
	s.Effort = ""
	if hasModes {
		s.Effort = agyShownEffort(m, activeModel, fromTranscript)
	}
	if s.Effort == "" {
		if e := agyModelEffort(activeModel); e != "" {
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

	if entry, ok := n.agyCatalogFor(cmp.Or(s.Launcher, stLauncher), activeModel); ok && len(entry.efforts) > 0 {
		s.Efforts = entry.efforts
		if s.Effort == "" && entry.defaultEffort != "" {
			s.Effort = entry.defaultEffort
		}
	}
}

func (n *Node) hasLiveAgyPane() bool {
	if n == nil {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, a := range n.agents {
		if a.Agent == agyAgent && a.PaneID != "" && a.AgentStatus != proto.StatusOffline && a.AgentStatus != proto.StatusInterrupted {
			return true
		}
	}
	return false
}

// agyModelCommand builds `/model <model>` after validating model against proto.ValidModelID.
func agyModelCommand(model string) (string, error) { return agy.ModelCommand(model) }

// agyEffortCommand builds `/effort <effort>` for agy's native effort levels (low..max).
func agyEffortCommand(effort string) (string, error) { return agy.EffortCommand(effort) }

// agySwitchUnconfirmed indicates that the agy terminal screen showed neither confirmation nor rejection.
type agySwitchUnconfirmed = agy.SwitchUnconfirmed

// agyHasDraft reports whether agy's input box currently contains unsent user text.
func agyHasDraft(text string) bool { return agy.HasDraft(text) }

// agyScreenDelta returns the lines newly appended in after relative to before, tolerating terminal scroll.
func agyScreenDelta(before, after string) string { return agy.ScreenDelta(before, after) }

// agyPickerOpen reports whether an interactive agy model/effort picker is currently open.
func agyPickerOpen(text string) bool { return agy.PickerOpen(text) }

// agyModelOutcome checks newly printed agy output after `/model <model>`.
func agyModelOutcome(delta, model string) error { return agy.ModelOutcome(delta, model) }

// agyEffortOutcome checks newly printed agy output after `/effort <effort>`.
func agyEffortOutcome(delta, effort string) error { return agy.EffortOutcome(delta, effort) }

func (n *Node) agyTranscriptModel(id, pane string) string {
	conversation := n.agyConversation(id, pane)
	if conversation == "" {
		return ""
	}
	if runtimeRow, _, ok := n.runtimes.rowOf(agyAgent + "-" + conversation); ok && runtimeRow.Model != "" {
		return runtimeRow.Model
	}
	if u, ok := n.agyTranscriptMeta(conversation); ok {
		return u.Model()
	}
	return ""
}

func (n *Node) noteAgySwitch(id, model, from, effortModel, effort string, setEffort bool) {
	now := time.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	if model != "" {
		m.Model = &pendingModel{Model: model, From: from, At: now}
		m.Awaited = nil
	} else if m.Model != nil && (m.Model.From != from || time.Since(m.Model.At) > pendingModelTTL) {
		m.Model = nil
	}
	if setEffort {
		if effort == "" {
			m.Effort, m.EffortAt, m.agyEffortModel = "", time.Time{}, ""
		} else {
			m.Effort, m.EffortAt, m.agyEffortModel = effort, now, strings.TrimSpace(proto.TrimModelWindow(effortModel))
		}
	}
	n.modes[id] = m
}

func (n *Node) runAgySwitchCommand(ctx context.Context, pane, cmd, before string, check func(delta string) error) (string, error) {
	if err := n.hostPrompt(ctx, pane, cmd); err != nil {
		if r := deliveryRefusal(err); r != nil {
			return before, r
		}
		return before, uncertain(err)
	}
	n.execution().Input().Typed(pane, cmd)
	last := before
	var lastErr error
	for range 15 {
		if ctx.Err() != nil {
			return last, ctx.Err()
		}
		if !sleepCtx(ctx, modelLook) {
			return last, ctx.Err()
		}
		s, err := n.readPane(ctx, pane, "visible", 60)
		if err != nil {
			if ctx.Err() != nil {
				return last, ctx.Err()
			}
			continue
		}
		last = s
		if agyPickerOpen(s) {
			_ = n.sendKeys(ctx, pane, "escape")
			return s, fmt.Errorf("Antigravity CLI opened an interactive picker instead of applying %q; cancelled", cmd)
		}
		err = check(agyScreenDelta(before, s))
		if err == nil {
			return s, nil
		}
		lastErr = err
		var unconfirmed agySwitchUnconfirmed
		if !errors.As(err, &unconfirmed) {
			return s, err
		}
	}
	if lastErr != nil {
		return last, lastErr
	}
	return last, check(agyScreenDelta(before, last))
}

func (n *Node) agyPaneModesCall(ctx context.Context, id string, a host.Agent, params json.RawMessage) error {
	var p struct {
		Model          string                    `json:"model"`
		PermissionMode string                    `json:"permission_mode"`
		Effort         string                    `json:"effort"`
		Orchestrator   *proto.OrchestratorConfig `json:"orchestrator"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return err
	}
	if err := p.Orchestrator.Validate(); err != nil {
		return refusal("invalid_orchestrator_model", err.Error(), nil)
	}
	if !p.Orchestrator.Empty() {
		return refusal("orchestrator_override_unsupported", "Live Antigravity terminal sessions do not support per-session Orchestrator Planner/Executor changes; configure defaults in Antigravity Settings (~/.gemini/antigravity-cli/settings.json) or start a new terminal session", nil)
	}
	return n.setAgyPaneModes(ctx, id, a, p.Model, p.PermissionMode, p.Effort)
}

func (n *Node) agyPanePermissionModeState(id string) string {
	var stMode string
	if n.state != nil {
		if st, ok := n.state.get(id); ok {
			stMode = st.AppMode
		}
	}
	n.mu.Lock()
	m := n.modes[id]
	n.mu.Unlock()
	return cmp.Or(m.Mode, stMode)
}

// setAgyPaneModes switches model, effort or permission mode on a live terminal agy session.
func (n *Node) setAgyPaneModes(ctx context.Context, id string, a host.Agent, model, mode, effort string) error {
	model = strings.TrimSpace(model)
	mode = strings.TrimSpace(mode)
	effort = strings.TrimSpace(effort)

	if mode != "" && (mode != proto.ModeDefault && mode != proto.ModePlan || n.agyPanePermissionModeState(id) == proto.ModeBypass) {
		return refusal(proto.CodeModesUnsupported, i18n.T(i18n.Default, "rpc-errors.modes_unsupported"), nil)
	}
	if model == "" && effort == "" && mode == "" {
		return nil
	}

	var modelCmd, effortCmd string
	var err error
	if model != "" {
		if modelCmd, err = agyModelCommand(model); err != nil {
			return err
		}
	}
	if effort != "" {
		if effortCmd, err = agyEffortCommand(effort); err != nil {
			return err
		}
	}
	if err := n.switchingRefusal(id); err != nil {
		return err
	}

	defer n.execution().Writes().Take(id)()

	live, ok := n.agent(id)
	if !ok || live.Agent != agyAgent || live.PaneID == "" || live.AgentStatus == proto.StatusOffline || live.AgentStatus == proto.StatusInterrupted {
		return n.noPaneForModes(id)
	}
	if live.AgentStatus == proto.StatusWorking || live.AgentStatus == proto.StatusBlocked || n.workSent.recent(live.PaneID, time.Now()) {
		return refusal(notDelivered, "Agent is busy; wait for the current turn to finish before switching model or effort", nil)
	}
	if err := n.checkPane(ctx, live.PaneID, agyAgent, ""); err != nil {
		return err
	}
	before, err := n.readPane(ctx, live.PaneID, "visible", 60)
	if err != nil {
		return unreadBoxRefusal()
	}
	if agyHasDraft(before) && agyPanePermissionMode(before) == "" {
		return refusal(screen.InputDraft, "Terminal input box has an unsent draft; clear it before switching model or effort", nil)
	}

	var launcher, stModel string
	if n.state != nil {
		if st, ok := n.state.get(id); ok {
			launcher, stModel = st.Launcher, st.Model
		}
	}
	fromTranscript := n.agyTranscriptModel(id, live.PaneID)
	curModel := cmp.Or(n.shownModel(id, fromTranscript), stModel)
	targetModel := cmp.Or(model, curModel)

	if effort != "" && targetModel != "" {
		if entry, found := n.agyCatalogFor(launcher, targetModel); found {
			if len(entry.efforts) == 0 {
				return fmt.Errorf("Antigravity model %q does not support reasoning effort", targetModel)
			}
			if !slices.Contains(entry.efforts, effort) {
				return fmt.Errorf("Antigravity model %q does not support effort %q (available: %s)", targetModel, effort, strings.Join(entry.efforts, ", "))
			}
		}
	}

	screenNow := before
	if model != "" {
		screenNow, err = n.runAgySwitchCommand(ctx, live.PaneID, modelCmd, screenNow, func(delta string) error {
			return agyModelOutcome(delta, model)
		})
		if err != nil {
			return err
		}
		reconciledEffort := n.reconcileAgyEffort(id, launcher, model)
		n.noteAgySwitch(id, model, fromTranscript, model, reconciledEffort, true)
		if effort != "" && agyModelEffort(model) == effort {
			effort = ""
		}
	}

	if effort != "" {
		if _, err := n.runAgySwitchCommand(ctx, live.PaneID, effortCmd, screenNow, func(delta string) error {
			return agyEffortOutcome(delta, effort)
		}); err != nil {
			if model != "" {
				n.notifySessions()
			}
			return err
		}
		active := cmp.Or(model, curModel)
		nextModel, effortModel := "", active
		if active != "" {
			if variant, _ := n.agyRuntimeModelEffort(launcher, active, effort); variant != active {
				nextModel = variant
				effortModel = variant
			}
		}
		n.noteAgySwitch(id, nextModel, fromTranscript, effortModel, effort, true)
	}

	defer n.notifySessions()
	if mode != "" {
		if err := n.setAgyPermissionMode(ctx, live.PaneID, mode); err != nil {
			return err
		}
		n.noteModes(id, mode, "")
	}
	return nil
}

// The CLI puts its cycle-mode hints inside the composer. Inspect only that box.
func agyPanePermissionMode(text string) string {
	if agyStartNotice(text) || screen.Choosing(text) {
		return ""
	}
	return agy.PanePermissionMode(text)
}

func (n *Node) setAgyPermissionMode(ctx context.Context, pane, want string) error {
	for step := range 6 {
		text, err := n.readPane(ctx, pane, "visible", 60)
		if err != nil {
			return err
		}
		current := agyPanePermissionMode(text)
		if current == want {
			return nil
		}
		if current == "" || step == 5 {
			break
		}
		if err := n.sendKeys(ctx, pane, "shift+tab"); err != nil {
			return err
		}
		if !sleepCtx(ctx, modelLook) {
			return ctx.Err()
		}
	}
	return agy.NewSwitchUnconfirmed("permission mode", want)
}

// reconcileAgyEffort computes the effective effort after switching to model: a suffixed variant
// selects its own tier; an unsuffixed model keeps the previous effort only if supported.
func (n *Node) reconcileAgyEffort(id, launcher, model string) string {
	if proto.IsOrchestratorModelID(model) {
		return ""
	}
	if e := agyModelEffort(model); e != "" {
		return e
	}
	entry, found := n.agyCatalogFor(launcher, model)
	if found {
		if len(entry.efforts) == 0 {
			return ""
		}
		if entry.defaultEffort != "" {
			return entry.defaultEffort
		}
	}
	n.mu.Lock()
	prev := n.modes[id].Effort
	n.mu.Unlock()
	if prev != "" && (!found || slices.Contains(entry.efforts, prev)) {
		return prev
	}
	return ""
}
