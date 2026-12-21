package models

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- a new Agent's launcher on the computer it starts on (#2640) ----
//
// Model configuration › Agents (agent.new) is the one launcher purpose with no computer, and a model profile's tiers
// have none either: their launcher may be a ~/.zshrc function or a wrapper script only some computers have. Every new
// Agent (a task, agent_start, New Agent in the apps, a message resuming an Agent started outside Persona) is held to
// what its computer can run before the start goes out, rather than the terminal answering "command not found"
// (docs/server/launcher-health.md, "A launcher the computer doesn't have").

// StartPick is what a start's caller named itself, before a tier and Model configuration › Agents fill in the rest.
// ultracode is the tri-state the caller gave (nil: it said nothing, false: it explicitly asked for it off). agyMode is
// the same for Antigravity execution modes (nil: caller omitted it, "": caller explicitly opted out). permission
// is a task's permission mode as it stood before the launcher that runs set it (launchPick only; pickOf leaves it "").
type StartPick struct {
	Launcher, Effort, Model, Speed, Tier, Permission string  `json:"-"`
	Ultracode                                        *bool   `json:"-"`
	AgyMode                                          *string `json:"-"`
	// The caller or preset selected omp with no model before Model Settings were applied.
	ompModelDefault bool
}

// ExplicitLauncher says whether the start's launcher is a choice the caller made that fitLauncher must refuse rather
// than quietly replace: the caller named the launcher itself, or an explicit tier resolved to it. A tier a
// start-defaults policy selected for this start counts too (#12032). A launcher only the agent.new default gave has
// neither field and still gives way to one the computer has.
func (p StartPick) ExplicitLauncher() bool { return p.Launcher != "" || p.Tier != "" }

// StartFill is what a start-defaults policy filled in on one start try: a preset (which then decided the launcher,
// model, effort, tier, and with the agent it runs the permission mode its launcher sets), the policy's effort, its
// ultracode, or its agy_mode. A rule that fits but fills nothing leaves it empty, and the start is the one without the feature.
type StartFill struct {
	Preset, Effort, Ultracode, AgyMode bool `json:"-"`
}

func (f StartFill) Any() bool { return f.Preset || f.Effort || f.Ultracode || f.AgyMode }

// StartNamed is what a start try put in place of the launch resolved for its task, which the task names from then on
// (storedLaunch): launcher, the launcher (its tier goes with it) the computer has for a default it lacks (#2661) or an
// engine runs in place of the one asked (#8140); noModel, that launcher runs its own default model, not the one asked;
// effort, the effort an engine ran in place of the one asked (#8140).
type StartNamed struct {
	Launcher, NoModel, Effort bool `json:"-"`
}

// CopyBool is a copy of an optional switch, so the copy and the original never change together.
func CopyBool(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

// CopyString is a copy of an optional string override, so the copy and the original never change together.
func CopyString(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	return &v
}

// PickOf is the caller's own pick in a start's params.
func PickOf(params map[string]any) StartPick {
	l, _ := params["launcher"].(string)
	e, _ := params["effort"].(string)
	m, _ := params["model"].(string)
	t, _ := params["tier"].(string)
	v, _ := params["speed"].(string)
	pm, _ := params["permission_mode"].(string)
	u, _ := params["ultracode"].(*bool)
	return StartPick{Launcher: strings.TrimSpace(l), Effort: strings.TrimSpace(e),
		Model: strings.TrimSpace(m), Speed: strings.TrimSpace(v), Tier: strings.TrimSpace(t), Permission: strings.TrimSpace(pm), Ultracode: u}
}

// StartAgent is what a start's launcher runs on the computer it starts on (fitLauncher): the agent type (claude, codex,
// a runtime's own such as paseo; "" when the computer's list does not say), and whether that agent asks for approval
// unless its runtime's switch is on, which a start in bypassPermissions turns on (proto.Launcher.AutoAccept: Paseo's
// Auto Accept).
type StartAgent struct {
	Agent           string                  `json:"-"`
	Snapshot        string                  `json:"-"` // the explicitly known kind for a to-do link; agent's compatibility defaults are not evidence
	Source          string                  `json:"-"` // the selected launcher's provenance, retained through fitting and health detours
	AutoAccept      bool                    `json:"-"`
	PermissionModes proto.PermissionModeSet `json:"-"`
}

// LauncherStartAgent is what launcher l runs.
func LauncherStartAgent(l assistantwire.ConfiguredLauncher) StartAgent {
	return StartAgent{Agent: l.AgentType, Source: l.Source, AutoAccept: l.AutoAccept, PermissionModes: l.PermissionModes}
}

func (a StartAgent) SupportsPermissionMode(mode string) bool {
	return PermissionModeSupported(a.Agent, a.PermissionModes, mode)
}

// launcherKindSnapshot is the kind the launcher metadata actually names, before sessionLaunchers applies its Claude
// compatibility default to an arbitrary wrapper. Explicit hub configuration wins over the node's answer, as it does
// for the start itself. Recognized built-in names are evidence; a guessed wrapper type is not.
func launcherKindSnapshot(discovered, overrides []assistantwire.ConfiguredLauncher, name string) string {
	kind := ""
	for _, l := range discovered {
		if l.Name == name {
			kind = cmp.Or(l.AgentType, l.Agent)
			break
		}
	}
	for _, l := range overrides {
		if l.Name == name && l.AgentType != "" && l.Source != proto.ExternalLauncherSource && !proto.IsExternalLauncher(l.Name) {
			kind = l.AgentType
		}
	}
	if kind == "" {
		// The descriptor table is the single source of recognized built-in
		// names (canonical names and aliases); an unknown wrapper stays unproven.
		if d, ok := agentdesc.DescriptorForFamily(name); ok {
			kind = string(d.Identity.Family)
		}
	}
	return kind
}

// ConfiguredStartAgentLookup applies hub overrides and compatibility defaults once for an inventory, then resolves
// names without another machine read. Both the real fit and candidate previews use this same metadata.
func ConfiguredStartAgentLookup(discovered, overrides []assistantwire.ConfiguredLauncher) func(string) StartAgent {
	configured := SessionLaunchers(discovered, overrides)
	return func(name string) StartAgent {
		for _, l := range configured {
			if l.Name == name {
				a := LauncherStartAgent(l)
				a.Snapshot = launcherKindSnapshot(discovered, overrides, name)
				return a
			}
		}
		return StartAgent{}
	}
}

// AllowAll: the Agents Persona itself starts on the launcher (agent_start, a planned task, a read-only one too) run with
// Allow all, bypassPermissions: Claude Code's, and, by the owner's decision (#8141), those whose approval is a switch
// Allow all turns on (Paseo's providers with Auto Accept: Grok and its other ACP providers, OpenCode), which otherwise
// ask for every tool and leave a card the assistant never answers, and the Antigravity CLI (agy), whose worker would
// otherwise stop at its own approval prompt in the pane (--dangerously-skip-permissions, node/workagent.go). Codex keeps
// its sandbox, on Paseo as in a terminal: its tasks take the settled mode (tasks_permission.go). A start a person makes
// (New Agent) keeps the mode they chose.
func (a StartAgent) AllowAll() bool { return a.Agent == "claude" || a.Agent == "agy" || a.AutoAccept }

// AllowAllOver: a task's mode gives way to Allow all, always on Claude Code and an Auto Accept provider (their planned
// tasks run in it), only when it has none on agy, whose start runs in the mode it names (node/workagent.go).
func (a StartAgent) AllowAllOver(mode string) bool {
	return a.AllowAll() && (a.Agent != "agy" || mode == "")
}

// FitLauncher delegates to the single unified launch.Resolve pipeline (resolveLaunch).
func (c *Component) FitLauncher(ctx context.Context, m assistantwire.Device, own StartPick, params map[string]any) (note string, agent StartAgent, err error) {
	ctx = WithLauncherStartRead(ctx)
	if !m.Online && !m.Reachable {
		m.Online = true
	}
	str := func(k string) string { v, _ := params[k].(string); return strings.TrimSpace(v) }
	draft := assistantwire.LaunchDraftInput{
		Machine: m.ID, Host: str("host"), Preset: own.Tier, Launcher: own.Launcher,
		Model: own.Model, Effort: own.Effort, Speed: own.Speed, LegacyPermissionMode: own.Permission,
	}
	var defs *assistantwire.LaunchDefaultsInput
	if !own.ExplicitLauncher() && str("launcher") != "" {
		defs = &assistantwire.LaunchDefaultsInput{
			Launcher: str("launcher"), Model: str("model"), Effort: str("effort"), Speed: str("speed"), Capability: str("permission_mode"),
		}
	}
	req := LaunchResolveReq{
		Draft: draft, DraftFn: launchadapt.DraftFromAgentStart, Target: &m, OutAgent: &agent,
		SpaceDefaults: defs, SkipModelDefaults: defs != nil, RequireLauncher: params["require_launcher"] == true,
		AllowUnlistedMachine: true, Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	resolved, _, err := c.ResolveLaunch(ctx, req)
	if err != nil {
		return "", StartAgent{}, err
	}
	c.ApplyResolvedToParams(ctx, resolved, params)
	return FormatLaunchNotices(resolved, c.host.Lang(ctx)), agent, nil
}

// RetrySourceAgent identifies what ran on the original machine. A failed
// launcher can still identify its runtime and permission policy. This lookup
// does not decide whether the source or destination is healthy enough to start.
func (c *Component) RetrySourceAgent(ctx context.Context, machine, launcher string) StartAgent {
	if launcher == "" || proto.IsExternalLauncher(launcher) {
		return StartAgent{}
	}
	list, known := c.LaunchersHere(WithUnhidden(WithLauncherStartRead(ctx), launcher), machine)
	source := c.resolvedStartAgent(ctx, machine, list, known, assistantwire.ResolvedLaunchWire{LegacyLauncher: launcher})
	// An unavailable inventory still leaves the canonical built-in names
	// identifiable. Keep overrides and discovered runtimes ahead of that hint.
	source.Agent = cmp.Or(source.Agent, source.Snapshot, viewAgent(LauncherView{Name: launcher}))
	return source
}

// LastSeenAgent is what launcher name runs on machine by the last launcher list the hub saw there (the persisted
// snapshot, zshrcLaunchersLastSeen), with hub.json's launchers applied, for a start whose live list could not be read
// (a slow or busy computer). Without it a Claude wrapper such as a relay script counted as an unknown agent: its task
// fell back to the computer's Claude default mode, and when that read timed out too, to "default", so the Agent
// stopped on its first Bash approval. Nothing when the snapshot does not name it: nothing is guessed.
func (c *Component) LastSeenAgent(ctx context.Context, machine, name string) StartAgent {
	if name == "" {
		return StartAgent{}
	}
	seen, _ := c.ZshrcLaunchersLastSeen(ctx)
	overrides := c.host.Hello(ctx).Models.Launchers[machine]
	for _, z := range seen {
		if z.MachineID != machine {
			continue
		}
		var configured []assistantwire.ConfiguredLauncher
		for _, l := range z.Launchers {
			if l.Name == name {
				configured = append(configured, assistantwire.ConfiguredLauncher{Launcher: l})
			}
		}
		if len(configured) == 0 {
			break
		}
		for _, l := range SessionLaunchers(configured, overrides) {
			if l.Name == name {
				a := LauncherStartAgent(l)
				a.Snapshot = launcherKindSnapshot(configured, overrides, name)
				return a
			}
		}
	}
	if name == "agy" {
		return StartAgent{Agent: "agy", Snapshot: "agy"}
	}
	return StartAgent{}
}

// LaunchersHere is what machine can start: machineLaunchers (its own launchers but the hidden ones, and the managed
// ones) and those hub.json names for it (a wrapper the node may not list, configuredLauncher). known false when its
// list can't be read, or the answer names none of its own: a node that read its shell lists plain claude at least
// (node mergeLaunchers), so such an answer is no list. The hub-added built-in is not evidence of a readable list.
func (c *Component) LaunchersHere(ctx context.Context, machine string) (list []proto.Launcher, known bool) {
	if memo := TaskViewMemoFrom(ctx); memo != nil && ctx.Value(launcherRefreshKey{}) != true {
		list = memo.here.read(taskViewCatalogKeyFor(ctx, machine, ""), func() []proto.Launcher {
			found, _ := c.readLaunchersHere(ctx, machine)
			return found
		})
		return list, list != nil
	}
	return c.readLaunchersHere(ctx, machine)
}

func (s *Component) readLaunchersHere(ctx context.Context, machine string) (list []proto.Launcher, known bool) {
	cctx, cancel := launcherlist.WithBudget(ctx, 10*time.Second, LauncherSyncTimeout)
	defer cancel()
	list, err := s.MachineLaunchers(cctx, machine)
	if err != nil || !slices.ContainsFunc(list, func(l proto.Launcher) bool {
		source := compat.Source(l.Source)
		return source != "persona" && source != "builtin"
	}) {
		return nil, false
	}
	for _, c := range s.host.Hello(ctx).Models.Launchers[machine] {
		if c.Name != "" && !proto.IsExternalLauncher(c.Name) && c.Source != proto.ExternalLauncherSource &&
			!slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == c.Name }) {
			list = append(list, c.Launcher)
		}
	}
	return list, true
}

// LauncherWithoutInventory recognizes built-ins and managed launchers whose scope permits the destination.
// Other launchers need the destination's inventory to establish what they run.
func (c *Component) LauncherWithoutInventory(ctx context.Context, machine, name string) (StartAgent, error) {
	if name == "" || name == "claude" {
		return StartAgent{Agent: "claude", Snapshot: "claude"}, nil
	}
	if proto.IsExternalLauncher(name) {
		return StartAgent{}, nil
	}
	l, ok := c.ManagedNamed(ctx, name)
	if !ok {
		return StartAgent{}, nil
	}
	if err := c.managedLauncherScopeErr(ctx, machine, l); err != nil {
		return StartAgent{}, err
	}
	agent := l.AgentType()
	return StartAgent{Agent: agent, Snapshot: agent, Source: "persona"}, nil
}

// launchersWithinScope removes stale or colliding inventory names that a start would refuse.
func (c *Component) launchersWithinScope(ctx context.Context, machine string, list []proto.Launcher) []proto.Launcher {
	ctx = WithManagedSnapshot(ctx, c.StoredLaunchers(ctx))
	return slices.DeleteFunc(list, func(l proto.Launcher) bool {
		return c.LauncherScopeErr(ctx, machine, l.Name) != nil
	})
}

// preferredReplacementKind resolves the explicit agent family ("claude", "agy", "codex", ...) of a default launcher
// from managed metadata, hub launcher overrides, persisted last-seen launcher snapshots, or canonical built-in names.
// Unknown custom wrappers without agent metadata return "" so launcherInsteadForFamily keeps generic replacement order
// instead of assuming Claude.
func (c *Component) preferredReplacementKind(ctx context.Context, machine, name string) string {
	if name == "" {
		return ""
	}
	if name == ClaudeDesktopLauncher {
		return "claude"
	}
	if managed, ok := c.ManagedNamed(ctx, name); ok {
		return ReplacementAgentKind(name, managed.AgentType())
	}
	for _, l := range c.host.Hello(ctx).Models.Launchers[machine] {
		if l.Name == name && l.AgentType != "" && l.Source != proto.ExternalLauncherSource && !proto.IsExternalLauncher(l.Name) {
			return ReplacementAgentKind(name, l.AgentType)
		}
	}
	if last := c.LastSeenAgent(ctx, machine, name); last.Snapshot != "" {
		return ReplacementAgentKind(name, last.Snapshot)
	}
	if seen, _ := c.ZshrcLaunchersLastSeen(ctx); len(seen) > 0 {
		for _, z := range seen {
			for _, l := range z.Launchers {
				if l.Name == name && l.Agent != "" {
					return ReplacementAgentKind(name, l.Agent)
				}
			}
		}
	}
	return ReplacementAgentKind(name, "")
}

// LauncherInstead is the launcher a default m does not have gives way to:
// Antigravity (agy) first when m offers it, then Claude Code (plain claude first
// when m has it), then other non-Codex startable launchers, with Codex as a last-resort
// fallback, and plain claude when none is listed.
func LauncherInstead(m assistantwire.Device, list []proto.Launcher) string {
	return LauncherInsteadForFamily(m, list, "")
}

// LauncherInsteadForFamily prefers a startable launcher of preferredKind (when known and present on m) before falling
// back to the generic launcherInstead order (agy > Claude family > other non-Codex > Codex).
func LauncherInsteadForFamily(m assistantwire.Device, list []proto.Launcher, preferredKind string) string {
	var candidates []proto.Launcher
	hasPlainClaude := m.ClaudeVersion != "" || slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == "claude" })
	if hasPlainClaude {
		candidates = append(candidates, proto.Launcher{Name: "claude", Agent: "claude"})
	}
	for _, l := range list {
		if !StartableLauncher(l) || l.RemoteAgent || l.IsAgyProfile() {
			continue
		}
		if l.Name == "claude" && hasPlainClaude {
			continue
		}
		candidates = append(candidates, l)
	}
	if len(candidates) == 0 {
		return "claude"
	}
	if preferredKind != "" {
		for _, c := range candidates {
			if ReplacementAgentKind(c.Name, c.Agent) == preferredKind {
				return c.Name
			}
		}
	}
	ordered := SelectReplacementCandidates(candidates, func(l proto.Launcher) (string, string) {
		return l.Name, l.Agent
	}, false)
	return ordered[0].Name
}

// StartableLauncher: l starts an agent with a prompt: one of the machine's own, a managed one, or the Antigravity
// companion (healthLaunchers). Desktop apps and external adapters stay explicit picks only.
func StartableLauncher(l proto.Launcher) bool {
	src := compat.Source(l.Source)
	return l.Name != "" && !proto.IsExternalLauncher(l.Name) && l.Source != proto.ExternalLauncherSource &&
		(l.Source == "" || MachineSource(l.Source) || src == "persona" || src == proto.HostAgy || l.IsAgyProfile())
}

// LauncherNamesOn are the names a refusal lists: plain claude first when m has Claude Code, then its list's.
func LauncherNamesOn(m assistantwire.Device, list []proto.Launcher) []string {
	var names []string
	if m.ClaudeVersion != "" {
		names = append(names, "claude")
	}
	for _, l := range list {
		if l.Name != "" && !slices.Contains(names, l.Name) {
			names = append(names, l.Name)
		}
	}
	if len(names) == 0 {
		names = append(names, "claude")
	}
	return names
}
