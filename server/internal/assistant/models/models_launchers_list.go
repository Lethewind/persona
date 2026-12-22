package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// LauncherListing is a node's launchers.list: the launchers, and the shell and rc file they came from ("" from an
// older node).
type LauncherListing struct {
	Source      string           `json:"source,omitempty"`
	Launchers   []proto.Launcher `json:"launchers"`
	HostRuntime bool             `json:"host_runtime,omitempty"`
	Shell       string           `json:"shell"`
	RCFile      string           `json:"rc_file"`
}

// ListLaunchers asks one online machine for its list, giving it launcherSyncTimeout in total.
// Ordinary lists never load external sources; those use their own handshake-gated, source-scoped RPC.
func (c *Component) ListLaunchers(ctx context.Context, d assistantwire.Device, refresh ...bool) (LauncherListing, error) {
	return c.ListLaunchersWith(ctx, d, launcherlist.ReadIn("").WithRefresh(len(refresh) > 0 && refresh[0]))
}

func (c *Component) ListLaunchersWith(ctx context.Context, d assistantwire.Device, opts launcherlist.ReadOpts) (LauncherListing, error) {
	if !d.Online {
		return LauncherListing{}, apierr.ErrOffline
	}
	cctx, cancel := launcherlist.WithBudget(ctx, LauncherSyncTimeout, LauncherSyncTimeout)
	defer cancel()
	var res LauncherListing
	var err error
	if opts.Refresh() {
		// Retry starts a real scan. Reserve part of the same budget for the last node snapshot if the scan is slow
		// or fails. Execution recovery uses machineLaunchersOn and requires a successful scan.
		rctx, stop := context.WithTimeout(cctx, LauncherSyncTimeout-min(PickerSlack(), LauncherSyncTimeout/2))
		err = c.CachedLauncherList(rctx, d.ID, launcherlist.ReadIn("").WithRefresh(true), &res)
		stop()
		var held LauncherListing
		if err != nil && cctx.Err() == nil &&
			c.host.Call(cctx, d.ID, assistantwire.DeviceLaunchersList, map[string]any{"cache_only": true}, &held) == nil && len(held.Launchers) > 0 {
			return held, nil
		}
	} else {
		err = c.CachedLauncherList(cctx, d.ID, opts, &res)
	}
	if err != nil && cctx.Err() != nil && ctx.Err() == nil {
		err = context.DeadlineExceeded
	}
	return res, err
}

// launcherSyncState names why a machine's list did not come: offline, timeout, or error with the reason.
func launcherSyncState(ctx context.Context, err error) (state, reason string) {
	switch {
	case errors.Is(err, apierr.ErrOffline):
		return "offline", ""
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return "timeout", ""
	}
	return "error", textfmt.Clip(strings.TrimSpace(err.Error()), 300)
}

// ConfiguredLauncher is machine's hub.json launcher name (machines[].launchers, in the hello): a wrapper the node may
// not list, the agent the user said it runs. The node runs a launcher it does not list only when it is vouched for
// like this (configured, node runnableLauncher).
func (c *Component) ConfiguredLauncher(ctx context.Context, machine, name string) (assistantwire.ConfiguredLauncher, bool) {
	if proto.IsExternalLauncher(name) {
		return assistantwire.ConfiguredLauncher{}, false
	}
	for _, l := range c.host.Hello(ctx).Models.Launchers[machine] {
		if l.Name == name {
			return l, true
		}
	}
	return assistantwire.ConfiguredLauncher{}, false
}

// launcherParams are a node launcher method's params for name on machine: configured (and its agent_type) when
// hub.json names it there.
func (c *Component) launcherParams(ctx context.Context, machine, name string, params map[string]any) map[string]any {
	params["name"] = name
	if l, ok := c.ConfiguredLauncher(ctx, machine, name); ok {
		params["configured"] = true
		if l.AgentType != "" {
			params["agent_type"] = l.AgentType
		}
	}
	return params
}

// MachineSource: a launcher a machine defines itself, a ~/.zshrc function or alias ("zshrc") or a wrapper script on
// its PATH ("path", node/pathlaunchers.go); its page shows its text and what a probe found.
func MachineSource(source string) bool { return source == "zshrc" || source == "path" }

// listedRCLauncher: Settings › Model providers lists l from a computer's list. A runtime's launcher without model
// configuration (DSH, node/runtimes.go) is not.
func listedRCLauncher(l proto.Launcher) bool {
	return !proto.IsExternalLauncher(l.Name) && l.Source != proto.ExternalLauncherSource &&
		(l.Source == "" || MachineSource(l.Source) || l.Agent == "agy" || l.Agent == "omp")
}

// LauncherViews is the whole list: managed first (newest last), then ~/.zshrc ones by name; hidden ones flagged.
func (c *Component) LauncherViews(ctx context.Context) []LauncherView {
	return c.launcherViewsOf(ctx, c.ZshrcLaunchers(ctx, false))
}

func (c *Component) launcherViewsOf(ctx context.Context, zshrc []ZshrcLaunchers) []LauncherView {
	_, draft := ctx.Value(ManagedSnapshotKey{}).([]StoredLauncher)
	_, snapshot := inheritanceSnapshotFrom(ctx)
	return c.launcherViewsFrom(ctx, zshrc, c.StoredLaunchers(ctx), !draft && !snapshot)
}

func (c *Component) LauncherViewsFrom(ctx context.Context, zshrc []ZshrcLaunchers, stored []StoredLauncher) []LauncherView {
	return c.launcherViewsFrom(ctx, zshrc, stored, false)
}

func (c *Component) launcherViewsFrom(ctx context.Context, zshrc []ZshrcLaunchers, stored []StoredLauncher, syncModels bool) []LauncherView {
	var out []LauncherView
	checkedMachines := []string{}
	agyAssistantMachines := []string{}
	agyCompanionMachines := []string{}
	agyInboxMachines := []string{}
	agyGuestMachines := []string{}
	for _, m := range zshrc {
		hasOwnCatalog := false
		hasAgyAssistant := false
		hasAgyCompanion := false
		hasAgyInbox := false
		hasAgyGuest := false
		for _, l := range m.Launchers {
			src := cmp.Or(compat.Source(l.Source), "zshrc")
			if src != "persona" && src != "builtin" {
				hasOwnCatalog = true
			}
			if l.Agent == "agy" {
				if l.BuiltinCompanion || src == proto.HostAgy {
					hasAgyCompanion = true
				}
				if l.Assistant {
					hasAgyAssistant = true
					if l.BuiltinCompanion && l.InboxPolicy {
						hasAgyInbox = true
					}
					if l.GuestIsolation {
						hasAgyGuest = true
					}
				}
			}
		}
		if hasOwnCatalog && !slices.Contains(checkedMachines, m.MachineID) {
			checkedMachines = append(checkedMachines, m.MachineID)
		}
		if hasAgyAssistant && !slices.Contains(agyAssistantMachines, m.MachineID) {
			agyAssistantMachines = append(agyAssistantMachines, m.MachineID)
		}
		if hasAgyCompanion && !slices.Contains(agyCompanionMachines, m.MachineID) {
			agyCompanionMachines = append(agyCompanionMachines, m.MachineID)
		}
		if hasAgyInbox && !slices.Contains(agyInboxMachines, m.MachineID) {
			agyInboxMachines = append(agyInboxMachines, m.MachineID)
		}
		if hasAgyGuest && !slices.Contains(agyGuestMachines, m.MachineID) {
			agyGuestMachines = append(agyGuestMachines, m.MachineID)
		}
	}
	managed := map[string]bool{}
	bindings := sync.OnceValue(func() map[string][]string { return c.gatewayModelBindings(ctx) })
	for _, l := range stored {
		managed[l.Name] = true
		var state assistantwire.GatewayModelSyncState
		if syncModels {
			l, state = c.gatewayModelSnapshot(ctx, l, false, false)
		}
		v := c.gatewayLauncherView(l, state, bindings)
		if l.Kind != "api" && l.Kind != proto.KindFallback {
			switch l.Agent {
			case "omp":
				v.assistantMachines = []string{}
				v.inboxMachines = []string{}
				v.guestMachines = []string{}
			case "agy":
				v.assistantCheckedMachines = slices.Clone(checkedMachines)
				v.assistantMachines = slices.Clone(agyAssistantMachines)
				v.companionMachines = slices.Clone(agyCompanionMachines)
				// Managed agy is fail-closed for inbox.agent and meeting.room: it requires a scanned machine whose
				// verified runtime explicitly advertises InboxPolicy / GuestIsolation.
				v.inboxMachines = slices.Clone(agyInboxMachines)
				v.guestMachines = slices.Clone(agyGuestMachines)
			case "", "claude", "codex", "traex":
				// Built-in/managed Claude, Codex, and TRAE CLI launchers are inbox-compatible within their device scope.
			default:
				v.inboxMachines = []string{}
				v.guestMachines = []string{}
			}
		}
		out = append(out, v)
	}
	hidden := c.HiddenLaunchers(ctx)
	byName := map[string]*LauncherView{}
	unrestrictedModes := map[string]bool{}
	var names []string
	for _, m := range zshrc {
		for _, l := range m.Launchers {
			if managed[l.Name] || l.Name == "claude" || !listedRCLauncher(l) || !c.IsDiscoveredAllowed(ctx, m.MachineID, l) {
				continue
			}
			v := byName[l.Name]
			if v == nil {
				src := "zshrc"
				if l.Source != "" {
					src = l.Source
				}
				v = &LauncherView{Name: l.Name, DisplayName: l.DisplayName, Source: src, Agent: l.Agent, BaseURL: l.BaseURL, Model: l.Model, Hidden: slices.Contains(hidden, l.Name), PermissionModes: l.PermissionModes, builtinCompanion: l.BuiltinCompanion, ModelRunMachines: []string{}, assistantMachines: []string{}, inboxMachines: []string{}, guestMachines: []string{}}
				byName[l.Name] = v
				names = append(names, l.Name)
				if l.PermissionModes == 0 {
					unrestrictedModes[l.Name] = true
				}
			} else {
				if v.DisplayName == "" && l.DisplayName != "" {
					v.DisplayName = l.DisplayName
				}
				if l.PermissionModes == 0 {
					unrestrictedModes[l.Name] = true
					v.PermissionModes = 0
				} else if !unrestrictedModes[l.Name] {
					v.PermissionModes |= l.PermissionModes
				}
			}
			v.Machines = append(v.Machines, m.MachineID)
			if l.BuiltinCompanion {
				v.builtinCompanion = true
			}
			agent := viewAgent(LauncherView{Name: l.Name, Agent: l.Agent})
			// agy on remote agents runs only in a terminal pane; the node refuses model requests through it. ModelRun: the
			// node answers model.run for this runtime launcher with its own CLI, an external agy companion on its own agy
			// sign-in too (#28936).
			if modelRunLauncherSupported(l) && !slices.Contains(v.ModelRunMachines, m.MachineID) {
				v.ModelRunMachines = append(v.ModelRunMachines, m.MachineID)
			}
			if l.Assistant && !slices.Contains(v.assistantMachines, m.MachineID) {
				v.assistantMachines = append(v.assistantMachines, m.MachineID)
			}
			if inboxLauncherCompatible(l, agent) && !slices.Contains(v.inboxMachines, m.MachineID) {
				v.inboxMachines = append(v.inboxMachines, m.MachineID)
			}
			if guestIsolatedLauncher(l) && !slices.Contains(v.guestMachines, m.MachineID) {
				v.guestMachines = append(v.guestMachines, m.MachineID)
			}
			if rc := cmp.Or(m.Sync.RCFile, defaultRCFile); v.Source == "zshrc" && !slices.Contains(v.RCFiles, rc) {
				v.RCFiles = append(v.RCFiles, rc)
			}
			if m.Sync.State != "" && m.Sync.State != "ok" {
				v.Stale = append(v.Stale, m.MachineID) // the machine's last list: it is offline or did not answer now
			}
		}
	}
	sort.Strings(names)
	cursorMode := ""
	for _, n := range names {
		v := *byName[n]
		if v.Agent == "cursor" {
			if cursorMode == "" {
				cursorMode = c.CursorDefaultPermissionMode(ctx)
			}
			v.DefaultPermissionMode = cursorMode
		}
		out = append(out, v)
	}
	return out
}

// builtinClaude is the plain `claude` of every machine that has Claude Code (the default launcher, “Claude Code
// default” in Model Configuration; assistant.launcher "claude"): one view, its machines and their versions. ok false
// when no machine is known to have it, or a provider added in Persona took the name.
func (c *Component) builtinClaude(ctx context.Context, zshrc []ZshrcLaunchers) (LauncherView, bool) {
	if slices.ContainsFunc(c.StoredLaunchers(ctx), func(l StoredLauncher) bool { return l.Name == "claude" }) {
		return LauncherView{}, false
	}
	// hidden like an rc-file launcher (#4384): out of the pickers, shown under Hidden to restore
	v := LauncherView{Name: "claude", Source: "builtin", Versions: map[string]string{}, Hidden: slices.Contains(c.HiddenLaunchers(ctx), "claude")}
	for _, m := range zshrc {
		listed := slices.ContainsFunc(m.Launchers, func(l proto.Launcher) bool { return l.Name == "claude" })
		if m.ClaudeVersion == "" && !listed {
			continue
		}
		v.Machines = append(v.Machines, m.MachineID)
		if m.ClaudeVersion != "" {
			v.Versions[m.MachineID] = m.ClaudeVersion
		}
		if m.Sync.State != "" && m.Sync.State != "ok" {
			v.Stale = append(v.Stale, m.MachineID)
		}
	}
	return v, len(v.Machines) > 0
}

// launcherSyncList is every machine's sync state, in the machines' order (the ones asked).
func launcherSyncList(zshrc []ZshrcLaunchers) []LauncherSync {
	out := []LauncherSync{}
	for _, m := range zshrc {
		if m.Sync.State != "" {
			out = append(out, m.Sync)
		}
	}
	return out
}

// MachineLaunchers is what a machine can start (the pickers: new chat, the assistant's model): its own launchers
// (the node's list) but the hidden ones, its reported built-in claude, then the managed ones.
func (c *Component) MachineLaunchers(ctx context.Context, machine string) ([]proto.Launcher, error) {
	list, _, _, err := c.MachineLaunchersOn(ctx, machine, "")
	return list, err
}

// machineLaunchersOn is machineLaunchers for a new Agent's start in host (its engine host; "": the machine's own list,
// which Settings and the main chat read, the assistant running on the command line). hostRuntime: the node answered
// that every start there goes to an engine runtime that runs only its own launchers (#8140, Paseo): the list is its
// providers and what starts elsewhere whatever the host. A provider kept in Persona and plain claude are not added
// then (the engine would run one of its own in their place), and one named like an engine provider is that provider;
// only a managed Antigravity launcher, which its own runtime runs on any host, still is.
type MachineLauncherListing struct {
	Launchers   []proto.LauncherEnvelope `json:"launchers"`
	HostRuntime bool                     `json:"host_runtime"`
}

type launcherRefreshKey struct{}

// WithLauncherRefresh asks the node to replace its shell-launcher snapshot (kept 10 minutes, node/launchers.go). It is
// used only for bounded recovery of a specific Assistant launcher, not ordinary picker loads.
func WithLauncherRefresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, launcherRefreshKey{}, true)
}

type launcherStartReadKey struct{}

// WithLauncherStartRead marks the launcher reads of a start's fit (fitLauncher): a read failure the cache remembers
// (launcherlist.FailureTTL) is not taken as the list, so a computer that answers again by the start is asked (#22385).
// Views keep the remembered failure and do not wait on a failing computer.
func WithLauncherStartRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, launcherStartReadKey{}, true)
}

// known distinguishes an explicit node list (including []) from a missing/null catalog on an older node.
func (c *Component) MachineLaunchersOn(ctx context.Context, machine, host string) (list []proto.Launcher, hostRuntime, known bool, err error) {
	res, err := c.machineLauncherListing(ctx, machine, host)
	if err != nil {
		return nil, false, false, err
	}
	list, hostRuntime = c.MachineLaunchersFrom(ctx, machine, res, true)
	return list, hostRuntime, res.Launchers != nil, nil
}

func (c *Component) machineLauncherListing(ctx context.Context, machine, host string) (MachineLauncherListing, error) {
	var res MachineLauncherListing
	refresh, _ := ctx.Value(launcherRefreshKey{}).(bool)
	start, _ := ctx.Value(launcherStartReadKey{}).(bool)
	err := c.readMachineLauncherListing(ctx, machine, launcherlist.ReadIn(host).WithRefresh(refresh).WithRetryFailed(start), &res)
	return res, err
}

// MachineLaunchersFrom is machine's list from res, its node's answer. ask: a provider's own-service rule may ask the
// node as the pickers do (usableOn); false goes by what it said before only (usableOnAsking), for a status that asks no
// node.
func (c *Component) MachineLaunchersFrom(ctx context.Context, machine string, res MachineLauncherListing, ask bool) ([]proto.Launcher, bool) {
	d, _ := c.host.Device(ctx, machine)
	hidden := c.HiddenLaunchers(ctx)
	// Only the providers in this computer's scope: one out of it is not named to the node, whose own launcher by
	// that name (if any) is what runs there.
	managed := slices.DeleteFunc(slices.Clone(c.StoredLaunchers(ctx)), func(m StoredLauncher) bool {
		return proto.IsExternalLauncher(m.Name) || !c.usableOnAsking(ctx, m, machine, ask)
	})
	if res.HostRuntime {
		managed = slices.DeleteFunc(managed, func(m StoredLauncher) bool { return m.Agent != "agy" })
	}
	out := make([]proto.Launcher, 0, len(res.Launchers)+len(managed))
	for _, envelope := range res.Launchers {
		l := proto.Launcher(envelope)
		if (proto.IsExternalLauncher(l.Name) || l.Source == proto.ExternalLauncherSource) && !d.ExternalInventory {
			continue // a historical snapshot never replaces the current node's enabled-source handshake
		}
		if l.Source == "persona" || slices.Contains(hidden, l.Name) || slices.ContainsFunc(managed, func(m StoredLauncher) bool { return m.Name == l.Name }) {
			continue
		}
		l.Source = compat.Source(l.Source)
		if l.Source == "" { // a runtime's launcher (node/runtimes.go) keeps its own source, e.g. "dsh"
			l.Source = "zshrc"
		}
		if !c.IsDiscoveredAllowed(ctx, machine, l) {
			continue
		}
		out = append(out, l)
	}
	// A node that starts its own Codex launchers with no first message starts a managed one so too (they share
	// codex-start, node/codex_waiting.go); an older node's Codex starts all need it.
	codexOptional := slices.ContainsFunc(res.Launchers, func(l proto.LauncherEnvelope) bool { return l.Agent == "codex" && l.PromptOptional })
	// Likewise in a pane the user picked (Run Agent Here, #5504): the same start, which keeps that pane when it fails.
	codexHere := slices.ContainsFunc(res.Launchers, func(l proto.LauncherEnvelope) bool { return l.Agent == "codex" && l.RunHere })
	// The node leaves plain claude out when its shell has another Claude launcher. devices.list's version is the
	// same installation signal used by the built-in provider and Agent-start fallback, and works with older nodes.
	if !res.HostRuntime && d.ClaudeVersion != "" && !slices.Contains(hidden, "claude") &&
		!slices.ContainsFunc(out, func(l proto.Launcher) bool { return l.Name == "claude" }) {
		out = append(out, proto.Launcher{Name: "claude", Source: "builtin", DisplayName: "Claude Code"})
	}
	hasAgy := func(pred func(proto.LauncherEnvelope) bool) bool {
		return slices.ContainsFunc(res.Launchers, func(l proto.LauncherEnvelope) bool { return l.Agent == "agy" && pred(l) })
	}
	agyAssistant := hasAgy(func(l proto.LauncherEnvelope) bool { return l.Assistant })
	agyPolicy := hasAgy(func(l proto.LauncherEnvelope) bool { return l.Assistant && l.SupervisionPolicy })
	agyBuiltin := hasAgy(func(l proto.LauncherEnvelope) bool { return l.Assistant && l.BuiltinCompanion })
	agyInboxPolicy := hasAgy(func(l proto.LauncherEnvelope) bool { return l.Assistant && l.BuiltinCompanion && l.InboxPolicy })
	agyGuestIsolation := hasAgy(func(l proto.LauncherEnvelope) bool { return l.Assistant && l.GuestIsolation })
	agyEnforceReadonly := !res.HostRuntime && hasAgy(func(l proto.LauncherEnvelope) bool { return l.EnforceReadonly })
	agyHere := hasAgy(func(l proto.LauncherEnvelope) bool { return l.RunHere })
	for _, m := range managed {
		if m.Kind == "api" || m.Kind == proto.KindFallback {
			continue
		}
		out = append(out, proto.Launcher{Name: m.Name, BaseURL: m.BaseURL, Model: m.Model, Source: "persona", Agent: m.Agent,
			ReadonlyUnsupported: m.Agent == "codex" && slices.ContainsFunc(res.Launchers, func(l proto.LauncherEnvelope) bool {
				return l.Name == m.Name && l.ReadonlyUnsupported
			}),
			Assistant: m.Agent == "agy" && agyAssistant, SupervisionPolicy: m.Agent == "agy" && agyPolicy,
			BuiltinCompanion: m.Agent == "agy" && agyBuiltin, InboxPolicy: m.Agent == "agy" && agyInboxPolicy,
			GuestIsolation: m.Agent == "agy" && agyGuestIsolation, EnforceReadonly: m.Agent == "agy" && agyEnforceReadonly,
			PromptOptional: m.Agent == "codex" && codexOptional,
			RunHere:        (m.Agent == "codex" && codexHere) || (m.Agent == "agy" && agyHere), Pi: m.PiAPI() != ""})
	}
	return out, res.HostRuntime
}

// PickerLaunchers is what machine can start, as New Agent's picker lists it: machineLaunchers with hub.json's
// launchers for it applied (sessionLaunchers).
func (c *Component) PickerLaunchers(ctx context.Context, machine string) ([]assistantwire.ConfiguredLauncher, error) {
	return c.PickerLaunchersOn(ctx, machine, "")
}

// PickerLaunchersOn is pickerLaunchers for a new Agent's start in host (machineLaunchersOn).
func (c *Component) PickerLaunchersOn(ctx context.Context, machine, host string) ([]assistantwire.ConfiguredLauncher, error) {
	ls, _, err := c.PickerLaunchersKnown(ctx, machine, host)
	return ls, err
}

func (c *Component) PickerLaunchersKnown(ctx context.Context, machine, host string) ([]assistantwire.ConfiguredLauncher, bool, error) {
	if memo := TaskViewMemoFrom(ctx); memo != nil && ctx.Value(launcherRefreshKey{}) != true {
		picker := memo.pickers.read(taskViewCatalogKeyFor(ctx, machine, host), func() *taskViewPicker {
			list, known, err := c.readPickerLaunchers(ctx, machine, host)
			if err != nil {
				return nil
			}
			return &taskViewPicker{list: list, known: known}
		})
		if picker == nil {
			return nil, false, errTaskViewCatalogUnavailable
		}
		return picker.list, picker.known, nil
	}
	return c.readPickerLaunchers(ctx, machine, host)
}

func (c *Component) readPickerLaunchers(ctx context.Context, machine, host string) ([]assistantwire.ConfiguredLauncher, bool, error) {
	if snapshot, ok := inheritanceSnapshotFrom(ctx); ok {
		seen := snapshot.on(machine)
		return c.pickerLaunchersSeen(ctx, machine, seen, false), seen != nil, nil
	}
	ls, _, known, err := c.MachineLaunchersOn(ctx, machine, host)
	if err != nil {
		return nil, false, err
	}
	return c.pickerLaunchersFrom(ctx, machine, ls), known, nil
}

func (c *Component) pickerLaunchersFrom(ctx context.Context, machine string, ls []proto.Launcher) []assistantwire.ConfiguredLauncher {
	discovered := make([]assistantwire.ConfiguredLauncher, 0, len(ls))
	var counts map[string]int
	if slices.ContainsFunc(ls, func(launcher proto.Launcher) bool { return launcher.ProfileID != "" }) {
		counts = make(map[string]int)
		active, _ := c.host.NodeSessionsWhere(machine, proto.ActiveAgySession)
		for _, session := range active {
			counts[session.Launcher]++
		}
	}
	for _, l := range ls {
		if proto.IsAgyAccountLauncher(l.Name) {
			l.ActiveSessions = counts[l.Name]
		}
		discovered = append(discovered, assistantwire.ConfiguredLauncher{Launcher: l})
	}
	return SessionLaunchers(discovered, c.host.Hello(ctx).Models.Launchers[machine])
}

// AssistantPickerLaunchers bounds live shell discovery to the launcher sync deadline. If the shell is slow to start,
// what the node already holds (its runtimes connected now included), the machine's last known shell launchers and
// scoped Persona providers can still populate the main chat's menu, including providers that cannot run here and why.
func (c *Component) AssistantPickerLaunchers(ctx context.Context, d assistantwire.Device, refresh bool, lang i18n.Lang) (picker, fits []assistantwire.ConfiguredLauncher, unavailable []UnavailableLauncher, err error) {
	var syncErr error
	if d.ExternalInventory {
		picker, err = c.externalPickerLaunchers(ctx, d, refresh)
		if err != nil {
			return nil, nil, nil, err
		}
	} else {
		var listing LauncherListing
		listing, syncErr = c.ListLaunchers(ctx, d, refresh)
		if syncErr != nil {
			if ctx.Err() != nil || apierr.NodeCode(syncErr) != "timeout" {
				return nil, nil, nil, syncErr
			}
			// cache_only: the node's last scan and its runtimes connected now (a refresh asked it already). Saved runtimes are
			// not proof of a connection; last-seen shell launchers fill in only when the node names none, which approximates
			// "no scan yet" (a scan would drop a removed alias, but one that found no shell launcher lets them back too).
			if !refresh { // listing is empty: the read failed
				cctx, cancel := context.WithTimeout(ctx, PickerSlack())
				_ = c.host.Call(cctx, d.ID, assistantwire.DeviceLaunchersList, map[string]any{"cache_only": true}, &listing)
				cancel()
			}
			shell := func(l proto.Launcher) bool { return l.Source == "" || MachineSource(l.Source) }
			lastSeen, _ := c.ZshrcLaunchersLastSeen(ctx)
			if i := slices.IndexFunc(lastSeen, func(m ZshrcLaunchers) bool { return m.MachineID == d.ID }); i >= 0 && !slices.ContainsFunc(listing.Launchers, shell) {
				for _, l := range lastSeen[i].Launchers {
					if shell(l) && !slices.ContainsFunc(listing.Launchers, func(h proto.Launcher) bool { return h.Name == l.Name }) {
						listing.Launchers = append(listing.Launchers, l)
					}
				}
			}
		}
		picker = c.pickerLaunchersSeen(ctx, d.ID, listing.Launchers, true) // no engine host: never a host runtime
	}
	fits, err = c.AssistantLaunchersOf(ctx, d.ID, picker)
	if err != nil {
		return nil, nil, nil, err
	}
	unavailable = c.mainChatUnavailable(ctx, d.ID, picker, fits, lang)
	if len(fits) == 0 && len(unavailable) == 0 {
		err = syncErr
	}
	return picker, fits, unavailable, err
}

// pickerLaunchersSeen is pickerLaunchers from seen, machine's own launchers as last seen, without asking its node for
// them: the same rule (machineLaunchersFrom: a Persona-managed provider in the computer's scope takes the place of its
// own launcher by that name, a hidden one is left out), then hub.json's launchers for it (sessionLaunchers). ask is
// machineLaunchersFrom's: false asks the node nothing at all.
func (c *Component) pickerLaunchersSeen(ctx context.Context, machine string, seen []proto.Launcher, ask bool) []assistantwire.ConfiguredLauncher {
	res := MachineLauncherListing{}
	for _, l := range seen {
		res.Launchers = append(res.Launchers, proto.LauncherEnvelope(l))
	}
	list, _ := c.MachineLaunchersFrom(ctx, machine, res, ask)
	return c.pickerLaunchersFrom(ctx, machine, list)
}

// AssistantLaunchers are the machine's launchers backed by a provider the main conversation supports.
func (c *Component) AssistantLaunchers(ctx context.Context, machine string) ([]assistantwire.ConfiguredLauncher, error) {
	picker, err := c.PickerLaunchers(ctx, machine)
	if err != nil {
		return nil, err
	}
	return c.AssistantLaunchersOf(ctx, machine, picker)
}

// assistantProviders are the launcher names whose current, merged configuration supports the main conversation on
// machine. picker is the node's current list; managed and direct Messages providers are added from their stored records.
func (c *Component) assistantProviders(ctx context.Context, machine string, picker []assistantwire.ConfiguredLauncher) (map[string]bool, error) {
	return c.purposeProviders(ctx, machine, "assistant", picker)
}

// purposeProviders returns the launcher names on machine whose current, merged configuration satisfies purposeID.
func (c *Component) purposeProviders(ctx context.Context, machine, purposeID string, picker []assistantwire.ConfiguredLauncher) (map[string]bool, error) {
	p, err := c.ModelPurposeDef(ctx, purposeID)
	if err != nil {
		return nil, err
	}
	p.MachineID = machine
	stored := c.StoredLaunchers(ctx)
	current := slices.Clone(picker)
	agyAssistant := picker == nil || slices.ContainsFunc(picker, func(l assistantwire.ConfiguredLauncher) bool {
		return cmp.Or(l.AgentType, l.Agent) == "agy" && l.Assistant
	})
	agyBuiltin := picker != nil && slices.ContainsFunc(picker, func(l assistantwire.ConfiguredLauncher) bool {
		return cmp.Or(l.AgentType, l.Agent) == "agy" && l.Assistant && l.BuiltinCompanion
	})
	agyInboxPolicy := picker != nil && slices.ContainsFunc(picker, func(l assistantwire.ConfiguredLauncher) bool {
		return cmp.Or(l.AgentType, l.Agent) == "agy" && l.Assistant && l.BuiltinCompanion && l.InboxPolicy
	})
	agyGuestIsolation := picker != nil && slices.ContainsFunc(picker, func(l assistantwire.ConfiguredLauncher) bool {
		return cmp.Or(l.AgentType, l.Agent) == "agy" && l.Assistant && l.GuestIsolation
	})
	for _, managed := range stored {
		if !slices.ContainsFunc(current, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == managed.Name }) {
			current = append(current, assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{
				Name: managed.Name, BaseURL: managed.BaseURL, Model: managed.Model, Source: "persona", Agent: managed.Agent,
				Assistant:        managed.Agent == "agy" && agyAssistant,
				BuiltinCompanion: managed.Agent == "agy" && agyBuiltin,
				InboxPolicy:      managed.Agent == "agy" && agyInboxPolicy,
				GuestIsolation:   managed.Agent == "agy" && agyGuestIsolation,
			}})
		}
	}
	current = SessionLaunchers(current, c.host.Hello(ctx).Models.Launchers[machine])
	hidden := c.HiddenLaunchers(ctx)
	allowed := map[string]bool{}
	for _, l := range current {
		if l.Name == "" || slices.Contains(hidden, l.Name) && compat.Source(l.Source) != "persona" {
			continue
		}
		if c.ModelLauncherCompatible(p, l, stored) {
			allowed[l.Name] = true
		}
	}
	return allowed, nil
}

// AssistantLaunchersOf is assistantLaunchers from the machine's picker list (pickerLaunchers).
func (c *Component) AssistantLaunchersOf(ctx context.Context, machine string, picker []assistantwire.ConfiguredLauncher) ([]assistantwire.ConfiguredLauncher, error) {
	return c.purposeLaunchersOf(ctx, machine, "assistant", picker)
}

// inboxLaunchersOf filters picker to launchers that satisfy inbox.agent (origin:inbox) on machine.
func (c *Component) inboxLaunchersOf(ctx context.Context, machine string, picker []assistantwire.ConfiguredLauncher) ([]assistantwire.ConfiguredLauncher, error) {
	return c.purposeLaunchersOf(ctx, machine, PurposeAgent, picker)
}

func (c *Component) purposeLaunchersOf(ctx context.Context, machine, purposeID string, picker []assistantwire.ConfiguredLauncher) ([]assistantwire.ConfiguredLauncher, error) {
	ctx = WithSettingsMemo(ctx)
	allowed, err := c.purposeProviders(ctx, machine, purposeID, picker)
	if err != nil {
		return nil, err
	}
	stored := c.StoredLaunchers(ctx)
	out := []assistantwire.ConfiguredLauncher{}
	seen := map[string]bool{}
	for _, l := range picker {
		if allowed[l.Name] {
			out = append(out, l)
			seen[l.Name] = true
		}
	}
	// Ordinary Agent lists omit direct API providers; Messages providers are already sent to nodes as launchers.
	for _, l := range stored {
		if l.Kind == "api" && allowed[l.Name] && !seen[l.Name] && c.UsableOn(ctx, l, machine) {
			out = append(out, assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{Name: l.Name, BaseURL: l.BaseURL, Model: l.Model, Source: "persona"}, AgentType: "claude"})
		}
	}
	return out, nil
}

// LauncherHasModel: whether the launcher offers model (its id or what an alias resolves to), from its list as it was
// a few minutes ago at most, or the user typed it for this launcher and machine before (models_custom.go). Unknown (an
// agent with no list, a failed call) counts as yes.
func (c *Component) LauncherHasModel(ctx context.Context, machine, launcher, model string) bool {
	_, ok := c.ResolveLauncherModel(ctx, machine, launcher, model)
	return ok
}

// ResolveLauncherModel is model as the launcher's own spelling, and whether the launcher offers it at all. An unknown
// list (an agent with no list, a failed call) counts as yes and keeps model. An exact id passes as it is; a transcript
// echo the gateway rewrote — routed under a prefix, or with/without the 1M marker — folds to the declared id (or stays,
// as a remembered typed id). A model in no list and no remembered id is not offered: ok false.
func (c *Component) ResolveLauncherModel(ctx context.Context, machine, launcher, model string) (string, bool) {
	set := c.LauncherModelSet(ctx, machine, launcher)
	if set == nil {
		return model, true
	}
	if set[model] {
		return model, true
	}
	declared := c.declaredLauncherModels(ctx, machine, launcher)
	base := proto.TrimModelWindow(model)
	for _, d := range declared {
		if strings.EqualFold(base, proto.TrimModelWindow(d)) || proto.SameLauncherModel(model, d) {
			if c.isCustomModel(ctx, machine, launcher, model) {
				return model, true
			}
			return d, true
		}
	}
	if norm := proto.NormalizeSessionModel(model, declared); norm != model && set[norm] {
		return norm, true
	}
	if c.isCustomModel(ctx, machine, launcher, model) {
		return model, true
	}
	// Keep the logical base until the caller supplies the requested effort.
	rows := c.cachedLauncherModelRows(ctx, machine, launcher)
	if match := proto.ResolveCatalogModelEffort(rows, model, "", proto.CatalogResolveOptions{AllowDefaultEffort: true, AllowAliasMatch: true}); match.Matched {
		return model, true
	}
	return "", false
}

// declaredLauncherModels is every id the launcher declared in its cached list (ids, resolved ids, folded aliases). The
// list is read through launcherModelSet first, so it is there; unknown is nil.
func (s *Component) declaredLauncherModels(ctx context.Context, machine, launcher string) []string {
	key := launcherModelCacheKey(ctx, machine, launcher)
	c := &s.models
	c.CacheMu.Lock()
	if c.CacheAt != nil && time.Since(c.CacheAt[key]) < 5*time.Minute {
		out := c.declared[key]
		c.CacheMu.Unlock()
		return out
	}
	c.CacheMu.Unlock()
	s.LauncherModelSet(ctx, machine, launcher)
	c.CacheMu.Lock()
	defer c.CacheMu.Unlock()
	return c.declared[key]
}

// LauncherModelSet is the launcher's own /model list on machine (ids and what aliases resolve to), as it was a few
// minutes ago at most; nil when it is not known (an agent with no list, a failed call).
func (s *Component) LauncherModelSet(ctx context.Context, machine, launcher string) map[string]bool {
	key := launcherModelCacheKey(ctx, machine, launcher)
	c := &s.models
	started := time.Now()
	c.CacheMu.Lock()
	if c.CacheAt != nil && time.Since(c.CacheAt[key]) < 5*time.Minute {
		set := c.Have[key]
		c.CacheMu.Unlock()
		return set
	}
	c.CacheMu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := s.AskLauncherModels(cctx, machine, launcher, false)
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	declared := make([]string, 0, len(res.Models)*2)
	aliases := map[string]string{}
	defaultModel := ""
	for _, x := range res.Models {
		set[x.ID] = true
		declared = append(declared, x.ID)
		if x.Resolved != "" {
			set[x.Resolved] = true
			declared = append(declared, x.Resolved)
			aliases[x.ID] = x.Resolved
		}
		// a folded row's other spellings (oneRowPerModel) stand for the model it runs
		for _, a := range x.Aliases {
			set[a] = true
			declared = append(declared, a)
			if a != cmp.Or(x.Resolved, x.ID) {
				aliases[a] = cmp.Or(x.Resolved, x.ID)
			}
		}
		if x.Default && defaultModel == "" {
			defaultModel = x.ID
			if x.Resolved != "" {
				defaultModel = x.Resolved
			}
		}
	}
	if len(set) == 0 {
		return nil
	}
	c.CacheMu.Lock()
	if c.modelRowsChanged.After(started) {
		c.CacheMu.Unlock()
		return set
	}
	if c.CacheAt == nil {
		c.CacheAt, c.Have = map[string]time.Time{}, map[string]map[string]bool{}
	}
	if c.declared == nil {
		c.declared = map[string][]string{}
	}
	if c.aliases == nil {
		c.aliases, c.defaults = map[string]map[string]string{}, map[string]string{}
	}
	c.CacheAt[key], c.Have[key], c.declared[key] = time.Now(), set, declared
	c.aliases[key], c.defaults[key] = aliases, defaultModel
	c.CacheMu.Unlock()
	return set
}

// LauncherModelResolution reads the alias and default relationships alongside launcherModelSet's cached ids. A failed
// or empty model read is unknown, not proof that a reply from another model belongs to this binding.
func (s *Component) LauncherModelResolution(ctx context.Context, machine, launcher string) (map[string]string, string) {
	key := launcherModelCacheKey(ctx, machine, launcher)
	c := &s.models
	c.CacheMu.Lock()
	if c.CacheAt != nil && time.Since(c.CacheAt[key]) < 5*time.Minute {
		aliases, defaultModel := c.aliases[key], c.defaults[key]
		c.CacheMu.Unlock()
		return aliases, defaultModel
	}
	c.CacheMu.Unlock()
	if set := s.LauncherModelSet(ctx, machine, launcher); set == nil {
		return nil, ""
	}
	c.CacheMu.Lock()
	defer c.CacheMu.Unlock()
	return c.aliases[key], c.defaults[key]
}

// AskLauncherModels is machine's node's /model list of launcher name (node/launcher_models.go), with the models of
// the plugin gateway behind it, one row per model (oneRowPerModel). A Claude Code row no one gave levels (not Claude
// Code, not the provider's saved models) takes the catalog's for its model (catalogClaudeEfforts), unless the provider
// explicitly declared it takes no effort (NoEffort); a typed one keeps none, as the apps offer every level for it.
// Each row's price is its model's reference price (modelPrice: the catalog's, else OpenRouter's list).
func (s *Component) AskLauncherModels(ctx context.Context, machine, name string, refresh bool) (proto.LauncherModels, error) {
	started := time.Now()
	res, err := s.LauncherModelRows(ctx, machine, name, refresh)
	if err != nil {
		return res, err
	}
	l, managed := s.ManagedNamed(ctx, name)
	if res.Agent == "" && managed && l.AgentType() == "agy" {
		res.Agent = "agy"
	}
	if managed && canSyncGatewayModels(l) && (res.Agent == "" || res.Agent == l.AgentType()) {
		l, _ = s.gatewayModelSnapshot(ctx, l, false, false)
		if l.GatewayCatalog != nil {
			if bindings := s.gatewayModelBindings(ctx); bindings != nil {
				catalogRows, _ := reconcileGatewayCatalog(l, bindings[l.Name])
				// Usage surfaces (chat/new-Agent picker) offer only the checked selection, enriched from the
				// catalog, plus models currently bound to a purpose or a tier slot. The full catalog stays in
				// LauncherView.CatalogModels for the settings browser (#25509 conflated the two).
				l.Models = offeredGatewayModels(l, catalogRows, bindings[l.Name])
				res = gatewayLauncherModelRows(res, l)
			} else {
				l.GatewayCatalog = nil // the active bindings could not be read; keep the old list for this read
			}
		}
	} else {
		l.GatewayCatalog = nil
	}
	// Antigravity accepts only its own concrete IDs. Channel aliases also carry
	// gateway recommendations, which cannot add to or rename the runtime rows.
	if res.Agent != "agy" {
		res = s.oneRowPerModel(ctx, name, s.presetModels(ctx, machine, name, res, l, managed))
	}
	res = s.ApplyChannelModelEdges(ctx, name, res)
	claude := res.Agent == "" || res.Agent == "claude"
	var saved map[string]proto.ProviderModel
	if claude && !proto.IsExternalLauncher(name) {
		if managed && (l.Kind != "api" || MessagesAPI(l.API)) {
			saved = savedProviderModels(l)
		}
	}
	for i, m := range res.Models {
		res.Models[i].ResolvedOffered = false // only used with the node's original rows for legacy sessions
		id := m.ID
		if m.Resolved != "" {
			id = m.Resolved
		}
		res.Models[i].Price = s.modelPrice(id)
		if claude && len(m.Efforts) == 0 && !m.Custom && !savedModelForEffort(saved, m).NoEffort {
			res.Models[i].Efforts = catalogClaudeEfforts(id)
		}
	}
	res.ModelPolicy = s.launcherModelPolicy(ctx, name, l, managed, res)
	// Older nodes may omit effort_rule / effort_options on Cursor catalogs; backfill them here so clients do not need
	// per-agent rules while rolling upgrades are in flight.
	if res.Agent == "cursor" {
		if res.EffortRule == "" {
			res.EffortRule = proto.EffortRuleListed
		}
		for i, m := range res.Models {
			if !m.Custom && len(m.EffortOptions) == 0 && len(m.Efforts) > 0 {
				opts := make([]proto.ModelEffortOption, 0, len(m.Efforts))
				for _, level := range m.Efforts {
					opts = append(opts, proto.ModelEffortOption{ID: proto.EffortID(level), Model: m.EffortModels[level]})
				}
				res.Models[i].EffortOptions = opts
			}
		}
	}
	s.cacheLauncherModelRows(ctx, machine, name, res.Models, started)
	s.cacheLauncherLocalDefault(ctx, machine, name, res.Agent, res.LocalDefault)
	return res, nil
}

// launcherModelPolicy returns whether name accepts only listed models ("fixed") or any model ID ("passthrough").
func (s *Component) launcherModelPolicy(ctx context.Context, name string, l StoredLauncher, managed bool, res proto.LauncherModels) proto.ModelPolicyMode {
	if res.Locked != "" || proto.IsExternalLauncher(name) {
		return proto.ModelPolicyFixed
	}
	if managed {
		agent := cmp.Or(res.Agent, l.AgentType())
		if agent != "claude" && agent != "codex" {
			return proto.ModelPolicyFixed
		}
		chName := cmp.Or(l.ChannelAlias, l.Channel, l.Name)
		if catalog, ok := s.channelCatalog(ctx); ok {
			if i := slices.IndexFunc(catalog, func(c StoredChannel) bool { return c.Name == chName }); i >= 0 {
				return proto.EffectiveModelPolicy(catalog[i].ModelPolicy, catalog[i].Models)
			}
		}
		p := managedProtocol(l.ManagedLauncher, MergeRuntimeCaps(BuiltinRuntimeCaps(), nil))
		return proto.EffectiveModelPolicy(nil, channelModels(l.Models, p))
	}
	if res.Agent != "" && res.Agent != "claude" && res.Agent != "codex" {
		return proto.ModelPolicyFixed
	}
	return proto.ModelPolicyPassthrough
}

const launcherModelRowsTTL = 30 * time.Minute

func (s *Component) CacheLauncherModelRows(ctx context.Context, machine, launcher string, models []proto.AgentModel) {
	s.cacheLauncherModelRows(ctx, machine, launcher, models, time.Now())
}

func (s *Component) cacheLauncherModelRows(ctx context.Context, machine, launcher string, models []proto.AgentModel, started time.Time) {
	if machine == "" || launcher == "" || len(models) == 0 {
		return
	}
	copied := make([]proto.AgentModel, 0, len(models))
	for _, m := range models {
		if m.Custom || m.ID == "" {
			continue
		}
		m.Efforts = slices.Clone(m.Efforts)
		m.EffortOptions = slices.Clone(m.EffortOptions)
		copied = append(copied, m)
	}
	if len(copied) == 0 {
		return
	}
	key := launcherModelCacheKey(ctx, machine, launcher)
	c := &s.models
	c.CacheMu.Lock()
	if c.modelRowsChanged.After(started) {
		c.CacheMu.Unlock()
		return
	}
	if c.Rows == nil {
		c.Rows, c.RowsAt = map[string][]proto.AgentModel{}, map[string]time.Time{}
	}
	c.Rows[key], c.RowsAt[key] = copied, time.Now()
	c.CacheMu.Unlock()
}

func (s *Component) invalidateGatewayModelRows(name string) {
	c := &s.models
	c.CacheMu.Lock()
	defer c.CacheMu.Unlock()
	c.modelRowsChanged = time.Now()
	match := func(key string) bool {
		_, rest, _ := strings.Cut(key, "\x00")
		launcher, _, _ := strings.Cut(rest, "\x00")
		return launcher == name
	}
	for key := range c.CacheAt {
		if match(key) {
			delete(c.CacheAt, key)
			delete(c.Have, key)
			delete(c.declared, key)
			delete(c.aliases, key)
			delete(c.defaults, key)
		}
	}
	for key := range c.RowsAt {
		if match(key) {
			delete(c.RowsAt, key)
			delete(c.Rows, key)
		}
	}
}

// cachedLauncherModelRows returns previously fetched model rows for machine/launcher without calling any node.
func (s *Component) cachedLauncherModelRows(ctx context.Context, machine, launcher string) []proto.AgentModel {
	if machine == "" || launcher == "" {
		return nil
	}
	keys := []string{launcherModelCacheKey(ctx, machine, launcher)}
	base := machine + "\x00" + launcher
	if purpose := launcherPurpose(ctx); purpose != "" {
		keys = append(keys, base)
	} else {
		keys = append(keys, base+"\x00assistant")
	}
	c := &s.models
	c.CacheMu.Lock()
	defer c.CacheMu.Unlock()
	if c.Rows == nil || c.RowsAt == nil {
		return nil
	}
	for _, k := range keys {
		if at, ok := c.RowsAt[k]; ok && time.Since(at) < launcherModelRowsTTL && len(c.Rows[k]) > 0 {
			return slices.Clone(c.Rows[k])
		}
	}
	return nil
}

// LauncherModelRows reads the target node's rows before the picker merges gateway models, routes and aliases.
func (c *Component) LauncherModelRows(ctx context.Context, machine, name string, refresh bool) (proto.LauncherModels, error) {
	var res proto.LauncherModels
	params := map[string]any{"refresh": refresh}
	if purpose := launcherPurpose(ctx); purpose != "" {
		params["purpose"] = purpose
	}
	if host, _ := ctx.Value(LauncherModelHostKey{}).(string); host != "" {
		params["host"] = host
	}
	if err := c.host.Call(ctx, machine, assistantwire.DeviceLaunchersModels, c.launcherParams(ctx, machine, name, params), &res); err != nil {
		return res, err
	}
	if res.Models == nil {
		res.Models = []proto.AgentModel{}
	}
	return res, nil
}

// ApplyChannelModelEdges filters a managed channel alias's model rows against the channel's declared protocol edges
// for the launcher's runtime (or direct API protocol) and stamps bridged rows with their EdgeTier. Models whose
// declared edges share no protocol with the runtime cannot run on that combination and are dropped; default and
// user-typed custom entries are always preserved.
func (s *Component) ApplyChannelModelEdges(ctx context.Context, name string, res proto.LauncherModels) proto.LauncherModels {
	if proto.IsExternalLauncher(name) || len(res.Models) == 0 {
		return res
	}
	l, ok := s.ManagedNamed(ctx, name)
	if !ok || l.ChannelAlias == "" {
		return res
	}
	channels, ok := s.channelCatalog(ctx)
	if !ok {
		return res
	}
	idx := slices.IndexFunc(channels, func(c StoredChannel) bool { return c.Name == l.ChannelAlias })
	if idx < 0 || len(channels[idx].Models) == 0 {
		return res
	}
	caps := s.RuntimeCaps(ctx)
	var rc proto.RuntimeCapability
	if l.Kind == "api" {
		p := managedProtocol(l.ManagedLauncher, caps)
		if p == "" {
			return res
		}
		rc = proto.RuntimeCapability{Protocols: []proto.WireProtocol{p}}
		if fam := protocolNativeFamily(p); fam != "" {
			rc.Families = []string{fam}
		}
	} else {
		var found bool
		rc, found = caps[l.AgentType()]
		if !found || len(rc.Protocols) == 0 {
			return res
		}
	}
	ch := channels[idx].upgradeLegacy(caps).supply()
	out := make([]proto.AgentModel, 0, len(res.Models))
	for _, m := range res.Models {
		cm, listed := findListedChannelModel(ch, m)
		if listed && !m.Custom {
			m.OwnedBy = cm.OwnedBy
		}
		if m.Default || m.Custom || m.ID == "" || strings.EqualFold(m.ID, "default") {
			out = append(out, m)
			continue
		}
		if !listed {
			if len(rc.Families) > 0 {
				if fam := proto.ModelFamily(proto.ChannelModel{}, cmp.Or(m.Resolved, m.ID)); fam != "" && !slices.Contains(rc.Families, fam) {
					m.EdgeTier = proto.EdgeBridgedExperimental
				}
			}
			out = append(out, m)
			continue
		}
		edge, ok := bestEdge(rc, ch, cm)
		if !ok {
			continue
		}
		tier := edge.Tier
		if len(cm.Edges) == 0 && len(rc.Families) > 0 && tier.Rank() < proto.EdgeBridgedExperimental.Rank() {
			if fam := proto.ModelFamily(cm, cm.Canonical); fam != "" && !slices.Contains(rc.Families, fam) {
				tier = proto.EdgeBridgedExperimental
			}
		}
		if tier == proto.EdgeBridgedStable || tier == proto.EdgeBridgedExperimental {
			m.EdgeTier = tier
		}
		out = append(out, m)
	}
	res.Models = out
	return res
}

func findListedChannelModel(ch proto.ChannelSupply, m proto.AgentModel) (proto.ChannelModel, bool) {
	check := func(raw string) (proto.ChannelModel, bool) {
		if raw == "" {
			return proto.ChannelModel{}, false
		}
		if cm, _, ok := FindModel(ch, raw); ok {
			return cm, true
		}
		if base, cut := strings.CutSuffix(raw, "[1m]"); cut && base != "" {
			if cm, _, ok := FindModel(ch, base); ok {
				return cm, true
			}
		}
		return proto.ChannelModel{}, false
	}
	if cm, ok := check(m.Resolved); ok {
		return cm, true
	}
	if cm, ok := check(m.ID); ok {
		return cm, true
	}
	for _, a := range m.Aliases {
		if cm, ok := check(a); ok {
			return cm, true
		}
	}
	return proto.ChannelModel{}, false
}

// CachedLauncherList reads machine's launchers.list through the cache (assistant/launcherlist): shared by machine and
// host, a stale answer while it refreshes, a recent failure at once; explicit refreshes and bypass reads ask the node.
func (c *Component) CachedLauncherList(ctx context.Context, machine string, opts launcherlist.ReadOpts, out any) error {
	return c.models.LauncherLists.Read(c.host.WithoutRequestDeviceMemo(ctx), launcherListHost{c}, machine, opts, out)
}

// launcherListHost is the launcher list cache's Host.
type launcherListHost struct{ s *Component }

func (h launcherListHost) Canonical(machine string) string { return h.s.host.Canonical(machine) }
func (h launcherListHost) ConnectedAt(machine string) time.Time {
	return h.s.DeviceConnectedAt(machine)
}
func (h launcherListHost) SyncTimeout() time.Duration { return LauncherSyncTimeout }
func (h launcherListHost) Fetch(ctx context.Context, machine, host string, refresh bool) (json.RawMessage, error) {
	asked := time.Now().UTC() // the computer answers no earlier: the account it names was signed in after this
	raw, err := h.s.fetchLauncherListRaw(ctx, machine, host, refresh)
	if err == nil && host == "" {
		var res MachineLauncherListing
		if json.Unmarshal(raw, &res) == nil {
			h.s.forgetPreviousAgyAccountQuota(ctx, machine, res.Launchers, asked)
		}
	}
	return raw, err
}

func (c *Component) InvalidateLauncherListCache(machine string) {
	c.models.LauncherLists.Invalidate(machine)
	if machine != "" {
		if canon := c.host.Canonical(machine); canon != "" && canon != machine {
			c.models.LauncherLists.Invalidate(canon)
		}
		if phys := c.host.PhysicalDeviceLayer(); phys != nil {
			if canon := phys.Canonical(machine); canon != "" && canon != machine {
				c.models.LauncherLists.Invalidate(canon)
			}
		}
	}
}

func (c *Component) DeviceConnectedAt(machine string) time.Time {
	if c.host.DeviceLayer() == nil {
		return time.Time{}
	}
	return c.host.DeviceLayer().ConnectedAt(machine)
}

func (c *Component) fetchLauncherListRaw(ctx context.Context, machine, host string, refresh bool) (json.RawMessage, error) {
	params := map[string]any{}
	if refresh {
		params["refresh"] = true
	}
	if host != "" {
		params["host"] = host
	}
	var raw json.RawMessage
	if err := c.host.Call(ctx, machine, assistantwire.DeviceLaunchersList, params, &raw); err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	return raw, nil
}
