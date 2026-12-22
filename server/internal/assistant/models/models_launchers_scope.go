package models

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launcherkey"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A Persona-managed provider's device scope (docs/integrations/launchers.md "Device scope and on-demand delivery"):
// which computers it runs on (share, scope_machines), when its secrets travel (delivery), whether a computer whose
// harness has a usable service of its own takes it (own_service), and a key for one computer (launchers.machine_keys).
// A computer in scope is named the provider without its secrets (launchers.catalog) and asks for them when it needs
// them (launchers.pull, answered here for the connection's machine). The scope is the boundary: a computer outside it
// gets nothing of the provider, does not list it, and no start runs it there.

const (
	ShareAll      = launcherkey.ShareAll
	ShareSelected = launcherkey.ShareSelected
	ShareNone     = launcherkey.ShareNone
)

// The node methods of the scope (docs/protocol/protocol.md "hub ↔ node").
const (
	// DeviceLaunchersCatalog: {launchers: [proto.ManagedLauncher]} → {ok}: the providers in the machine's scope, the
	// ones it pulls without their secrets (withheld). An older node answers unknown method: it gets launchers.managed.
	DeviceLaunchersCatalog = "launchers.catalog"
	// DeviceLaunchersOwnService: {agent} → proto.OwnServiceState.
	DeviceLaunchersOwnService = "launchers.own_service"
	// NodeLaunchersPull is the node's request: {name, own_service?} → {launcher: proto.ManagedLauncher}.
	NodeLaunchersPull = "launchers.pull"
	// NodeAgentsDefault is the node's request for Model Settings › Agents as pi can use it there: {} →
	// {launcher?, model?, effort?} (docs/integrations/pi.md "Persona's model providers").
	NodeAgentsDefault = "launchers.agents_default"
)

type MachineKey = assistantwire.LauncherMachineKey

// share is the provider's scope as it reads: a record from before scopes is every computer.
func (l StoredLauncher) share() string {
	if l.Share == "" {
		return ShareAll
	}
	return l.Share
}

func (l StoredLauncher) delivery() string {
	if l.Delivery == "" {
		return proto.DeliveryPush
	}
	return l.Delivery
}

func (l StoredLauncher) ownService() string {
	if l.OwnService == "" {
		return proto.OwnServiceUse
	}
	return l.OwnService
}

// SavedRev changes when the provider is saved (a key for one computer too: that saves it), and when a logical
// alias resolves to different delivered model fields. Catalog syncs that keep the same resolution keep the same Rev.
func (l StoredLauncher) SavedRev() string {
	rev := strconv.FormatInt(l.Updated.UnixNano(), 36)
	resolved, err := resolveLauncherFamilyAliases(l)
	if err != nil {
		return rev + ".unresolved"
	}
	before := [8]string{l.Model, l.SmallModel, l.SubagentModel, l.CustomModel, l.OpusModel, l.SonnetModel, l.HaikuModel, l.FableModel}
	after := [8]string{resolved.Model, resolved.SmallModel, resolved.SubagentModel, resolved.CustomModel,
		resolved.OpusModel, resolved.SonnetModel, resolved.HaikuModel, resolved.FableModel}
	if before == after {
		return rev
	}
	raw, _ := json.Marshal(after)
	sum := sha256.Sum256(raw)
	return rev + "." + hex.EncodeToString(sum[:12])
}

// ProcRevFor is proto.ManagedLauncher.ProcRev: l as stored (its sealed secrets, keySealed the key machine uses) without
// its model list and save times, so a change of the models alone leaves it.
func (l StoredLauncher) ProcRevFor(keySealed string) string {
	l.Models, l.Rev, l.ProcRev, l.Created, l.Updated, l.KeySealed = nil, "", "", time.Time{}, time.Time{}, keySealed
	l.GatewayCatalog = nil
	raw, _ := json.Marshal(l)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:12])
}

// ReadMachineKeys is every provider's keys for single computers; a failed read fails the operation.
func (c *Component) ReadMachineKeys(ctx context.Context) ([]MachineKey, error) {
	st := c.host.Store()
	if st == nil {
		return nil, i18n.Err("assistant-models.err_no_database")
	}
	var list []MachineKey
	if _, err := st.Setting(ctx, LaunchersMachineKeysKey, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// withKeyMachines fills the managed views' key_machines: the computers with a key of their own (a failed read: none),
// and the keys that are references (withKeyReferences). Only Settings › Model providers shows them; Model
// configuration does not read the setting.
func (c *Component) withKeyMachines(ctx context.Context, views []LauncherView) []LauncherView {
	var list []MachineKey
	if st := c.host.Store(); st != nil {
		_, _ = MemoSetting(ctx, st, LaunchersMachineKeysKey, &list)
	}
	c.withKeyReferences(ctx, views, list)
	for i := range views {
		if views[i].Source != "persona" {
			continue
		}
		for _, k := range list {
			if k.Launcher == views[i].Name {
				views[i].KeyMachines = append(views[i].KeyMachines, k.Machine)
			}
		}
	}
	return views
}

// inScopeList: machine is one of ids (as the devices know it: an id another one absorbed counts).
func (c *Component) inScopeList(ids []string, machine string) bool {
	return slices.ContainsFunc(ids, func(id string) bool { return id == machine || c.host.SameMachine(id, machine) })
}

// ScopeReason is why provider l may not run on machine by its scope ("" when it may): the key of its message.
// Trust (a computer waiting to be confirmed) is the caller's.
func (c *Component) ScopeReason(l StoredLauncher, machine string) string {
	switch l.Share {
	case ShareNone:
		return "err_scope_none"
	case ShareSelected:
		if !c.inScopeList(l.ScopeMachines, machine) {
			return "err_scope_machine"
		}
	}
	if c.deliveredBaseFor(l, machine).Loopback != "" {
		return "err_scope_loopback" // only a loopback address that computer cannot reach (models_launchers_baseurl.go)
	}
	return ""
}

// scopeText is the words of a refusal for provider l on machine in language lang.
func (c *Component) scopeText(ctx context.Context, lang i18n.Lang, key string, l StoredLauncher, machine string, more ...i18n.Args) string {
	name := machine
	if d, ok := c.host.Device(ctx, machine); ok && d.Name != "" {
		name = d.Name
	}
	args := i18n.Args{"provider": cmp.Or(l.DisplayName, l.Name), "machine": name}
	if key == "err_scope_loopback" {
		args["url"] = shownBase(c.deliveredBaseFor(l, machine).Loopback)
	}
	for _, m := range more {
		for k, v := range m {
			args[k] = v
		}
	}
	return i18n.T(lang, "assistant-models_launchers."+key, args)
}

// ManagedNamed is the stored provider by name; false for any other launcher.
func (c *Component) ManagedNamed(ctx context.Context, name string) (StoredLauncher, bool) {
	if name == "" {
		return StoredLauncher{}, false
	}
	for _, l := range c.StoredLaunchers(ctx) {
		if l.Name == name {
			return l, true
		}
	}
	return StoredLauncher{}, false
}

// LauncherScopeErr refuses launcher name on machine when it is a Persona-managed provider out of the computer's scope,
// or one that skips a computer with its own service where the node said it has one (known only from what was asked
// before: the node's own pull is the last word). nil for every other launcher.
func (c *Component) LauncherScopeErr(ctx context.Context, machine, name string) error {
	l, ok := c.ManagedNamed(ctx, name)
	if !ok {
		return nil
	}
	return c.managedLauncherScopeErr(ctx, machine, l)
}

func (c *Component) managedLauncherScopeErr(ctx context.Context, machine string, l StoredLauncher) error {
	if machine == "" {
		return nil
	}
	if key := c.ScopeReason(l, machine); key != "" {
		return &rpc.Error{Code: proto.CodeLauncherOutOfScope, Message: c.scopeText(ctx, c.host.Lang(ctx), key, l, machine)}
	}
	if l.SkipsOwnService() {
		if st, ok := c.OwnServiceCached(machine, l.AgentType()); ok && st.Known && st.Own {
			return c.ownServiceErr(ctx, c.host.Lang(ctx), l, machine)
		}
	}
	return nil
}

func (c *Component) ownServiceErr(ctx context.Context, lang i18n.Lang, l StoredLauncher, machine string) error {
	return &rpc.Error{Code: proto.CodeLauncherOwnService,
		Message: c.scopeText(ctx, lang, "err_own_service", l, machine, i18n.Args{"harness": harnessName(l.AgentType())})}
}

// harnessName is how an agent CLI is called in the messages.
func harnessName(agent string) string {
	switch agent {
	case "codex":
		return "Codex"
	case "agy":
		return "Antigravity"
	case "omp":
		return "Oh My Pi"
	}
	return "Claude Code"
}

// StartScopeMethods are the node calls that run a launcher (params' launcher): a scope refuses them (service.go call).
var StartScopeMethods = map[string]bool{assistantwire.DeviceSessionStart: true, assistantwire.DeviceAssistantSend: true, assistantwire.DeviceAssistantWarm: true, assistantwire.DeviceSessionSend: true}

// ---- the computers' own service ----

// OwnSeen is a machine's answer for one harness and when it came.
type OwnSeen struct {
	St proto.OwnServiceState `json:"-"`
	At time.Time             `json:"-"`
}

// PickerDiscoveryDeadline limits optional own-service probes to the time left after the Assistant picker reads the node.
type PickerDiscoveryDeadline struct{}

var (
	OwnServiceFresh = 10 * time.Minute
	ownServiceRetry = time.Minute
	ownServiceWait  = 8 * time.Second
)

func (c *Component) OwnServiceCached(machine, agent string) (proto.OwnServiceState, bool) {
	m := &c.models
	m.OwnMu.Lock()
	defer m.OwnMu.Unlock()
	seen, ok := m.Own[machine+"/"+agent]
	if !ok {
		return proto.OwnServiceState{}, false
	}
	fresh := OwnServiceFresh
	if !seen.St.Known {
		fresh = ownServiceRetry
	}
	return seen.St, time.Since(seen.At) < fresh
}

// OwnService asks machine's node whether agent's harness has a usable service of its own there (cached; an older node
// or one that does not answer: unknown). A picker that runs out of time before a full probe keeps the last answer.
func (c *Component) OwnService(ctx context.Context, machine, agent string) proto.OwnServiceState {
	previous, fresh := c.OwnServiceCached(machine, agent)
	if fresh {
		return previous
	}
	if previous.Agent == "" {
		previous.Agent = agent
	}
	st := proto.OwnServiceState{Agent: agent}
	wait := ownServiceWait
	if deadline, ok := ctx.Value(PickerDiscoveryDeadline{}).(time.Time); ok {
		wait = min(wait, time.Until(deadline))
		if wait <= 0 {
			return previous
		}
	}
	cctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := c.host.Call(cctx, machine, DeviceLaunchersOwnService, map[string]any{"agent": agent}, &st); err != nil {
		if wait < ownServiceWait && cctx.Err() != nil {
			return previous // a picker giving up early must not replace or renew the cached answer
		}
		st = proto.OwnServiceState{Agent: agent}
	}
	m := &c.models
	m.OwnMu.Lock()
	if m.Own == nil {
		m.Own = map[string]OwnSeen{}
	}
	m.Own[machine+"/"+agent] = OwnSeen{St: st, At: time.Now()}
	m.OwnMu.Unlock()
	return st
}

// UsableOn: provider l may be listed on machine's pickers (its scope, and its own-service rule as the node says).
func (c *Component) UsableOn(ctx context.Context, l StoredLauncher, machine string) bool {
	_, snapshot := inheritanceSnapshotFrom(ctx)
	return c.usableOnAsking(ctx, l, machine, !snapshot)
}

// usableOnAsking is usableOn; with ask false its own-service rule goes by what machine's node said before only
// (ownServiceCached) and the node is not asked: an answer missing or out of date counts as no service of its own, as
// one the node does not give does. A status that asks no node reads it so (mainChatOffers).
func (c *Component) usableOnAsking(ctx context.Context, l StoredLauncher, machine string, ask bool) bool {
	if c.ScopeReason(l, machine) != "" {
		return false
	}
	if l.SkipsOwnService() {
		st, fresh := c.OwnServiceCached(machine, l.AgentType())
		if !fresh {
			st = proto.OwnServiceState{}
			if ask {
				st = c.OwnService(ctx, machine, l.AgentType())
			}
		}
		if st.Known && st.Own {
			return false
		}
	}
	return true
}

// AgentsDefault answers a node's launchers.agents_default: the provider and model Model Settings › Agents names, when
// that is a Persona-managed provider pi can use and machine (the connection's) is in its scope; empty otherwise, and
// pi keeps its own choice. Names only: the key still goes through launchers.pull.
func (c *Component) AgentsDefault(ctx context.Context, machine string) map[string]any {
	b, err := c.ResolveModel(ctx, "agent.new")
	if err != nil {
		return map[string]any{}
	}
	name, ok := strings.CutPrefix(b.Provider, "launcher.")
	if !ok {
		return map[string]any{}
	}
	l, ok := c.ManagedNamed(ctx, name)
	if !ok || l.PiAPI() == "" || c.ScopeReason(l, machine) != "" {
		return map[string]any{}
	}
	out := map[string]any{"launcher": name}
	if b.Model != "" && proto.ValidModelID(b.Model) {
		out["model"] = b.Model
	}
	if b.Effort != "" {
		out["effort"] = b.Effort
	}
	return out
}

// ---- what the nodes get ----

// openFor is the provider with its secrets for machine: that computer's own key over the provider's.
func (c *Component) openFor(ctx context.Context, l StoredLauncher, keys []MachineKey, machine string) (proto.ManagedLauncher, error) {
	l, err := resolveLauncherFamilyAliases(l)
	if err != nil {
		return l.ManagedLauncher, err
	}
	m, err := c.OpenStoredLauncher(l)
	if err != nil {
		return m, err
	}
	// A channel's own key opens as the channel's, the same for every computer and asking no provider; a reference
	// resolves here, for this computer (launcher_secrets.go); one that does not refuses with its words.
	if m.APIKey, err = c.OpenManagedKey(ctx, l, c.keySealedFor(l, keys, machine), machine); err != nil {
		return m, err
	}
	c.deliveredBaseFor(l, machine).apply(&m)
	m.Rev = l.SavedRev()
	return m, nil
}

func (c *Component) keySealedFor(l StoredLauncher, keys []MachineKey, machine string) string {
	return launcherkey.Sealed(l.KeySealed, l.Name, machine, keys, c.host.SameMachine)
}

// NodeLaunchersFor is what machine is told: the providers in its scope without their secrets (catalog), and, for a
// node from before the catalog, the same with them (legacy: not those that skip a computer known to have its own
// service). A provider whose secrets do not open is left out of legacy (err says which went wrong).
func (c *Component) NodeLaunchersFor(ctx context.Context, stored []StoredLauncher, keys []MachineKey, machine string) (catalog, legacy []proto.ManagedLauncher, err error) {
	catalog, legacy = []proto.ManagedLauncher{}, []proto.ManagedLauncher{}
	for _, l := range stored {
		if l.Kind == proto.KindFallback || (l.Kind == "api" && !MessagesAPI(l.API)) {
			continue
		}
		rev := l.SavedRev()
		resolved, e := resolveLauncherFamilyAliases(l)
		if e != nil {
			err = e
			continue
		}
		if key := c.ScopeReason(l, machine); key != "" {
			if key == "err_scope_loopback" {
				c.host.Logf("launchers: %s is not given to %s: its only address there, %s, is loopback (set its remote_base_url)",
					l.Name, machine, shownBase(c.deliveredBaseFor(l, machine).Loopback))
			}
			continue
		}
		pub := resolved.ManagedLauncher
		pub.BaseURL, pub.Rev, pub.ProcRev = pub.LaunchBaseURL(), rev, l.ProcRevFor(c.keySealedFor(l, keys, machine))
		c.deliveredBaseFor(l, machine).apply(&pub)
		catalog = append(catalog, pub.Public())
		if l.SkipsOwnService() {
			if st, ok := c.OwnServiceCached(machine, l.AgentType()); ok && st.Known && st.Own {
				continue
			}
		}
		if _, ok := c.KeyReference(c.keySealedFor(l, keys, machine)); ok {
			// A node from before the catalog would be handed the value at every connection, used or not: a key that
			// is a reference goes only to a node that pulls it.
			continue
		}
		full, e := c.openFor(ctx, l, keys, machine)
		if e != nil {
			err = e
			continue
		}
		full.Rev = ""
		legacy = append(legacy, full)
	}
	return catalog, legacy, err
}

// IsUnknownMethod: a node from before the method.
func IsUnknownMethod(err error) bool {
	return err != nil && strings.Contains(err.Error(), "unknown method")
}

// giveNodeLaunchers tells one online machine its providers: the catalog, or launchers.managed for an older node.
func (c *Component) giveNodeLaunchers(ctx context.Context, machine string, stored []StoredLauncher, keys []MachineKey) {
	catalog, legacy, err := c.NodeLaunchersFor(ctx, stored, keys, machine)
	if err != nil {
		c.host.Logf("launchers: %s: prepare provider configuration: %v", machine, err)
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err = c.host.Call(cctx, machine, DeviceLaunchersCatalog, map[string]any{"launchers": catalog}, nil)
	if IsUnknownMethod(err) {
		err = c.host.Call(cctx, machine, assistantwire.DeviceLaunchersManaged, map[string]any{"launchers": legacy}, nil)
	}
	if err != nil {
		c.host.Logf("launchers: give %s its providers: %v", machine, err)
	}
}

// ---- the node's pull ----

// PullLauncher answers a node's launchers.pull: provider name with its secrets for the connection's machine, when it
// is in that computer's scope and, for one that skips a computer with its own service, the node says it has none.
func (c *Component) PullLauncher(ctx context.Context, machine string, params json.RawMessage) (any, error) {
	var p struct {
		Name       string                 `json:"name"`
		OwnService *proto.OwnServiceState `json:"own_service"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	lang := c.host.Lang(ctx)
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(stored, func(l StoredLauncher) bool { return l.Name == p.Name })
	if i < 0 || stored[i].Kind == proto.KindFallback || (stored[i].Kind == "api" && !MessagesAPI(stored[i].API)) {
		return nil, &rpc.Error{Code: proto.CodeLauncherOutOfScope, Message: i18n.T(lang, "assistant-models_launchers.err_pull_unknown", i18n.Args{"provider": p.Name})}
	}
	l := stored[i]
	if key := c.ScopeReason(l, machine); key != "" {
		return nil, &rpc.Error{Code: proto.CodeLauncherOutOfScope, Message: c.scopeText(ctx, lang, key, l, machine)}
	}
	if p.OwnService != nil && p.OwnService.Known {
		c.models.OwnMu.Lock()
		if c.models.Own == nil {
			c.models.Own = map[string]OwnSeen{}
		}
		c.models.Own[machine+"/"+l.AgentType()] = OwnSeen{St: *p.OwnService, At: time.Now()}
		c.models.OwnMu.Unlock()
	}
	if l.SkipsOwnService() && p.OwnService != nil && p.OwnService.Known && p.OwnService.Own {
		return nil, c.ownServiceErr(ctx, lang, l, machine)
	}
	keys, err := c.ReadMachineKeys(ctx)
	if err != nil {
		return nil, err
	}
	full, err := c.openFor(ctx, l, keys, machine)
	if _, ref := c.KeyReference(c.keySealedFor(l, keys, machine)); err != nil && ref {
		return nil, &rpc.Error{Code: proto.CodeLauncherKeyUnresolved, Message: i18n.Localize(err, lang)}
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"launcher": full}, nil
}

// ---- what a save takes ----

// scopeInput are the scope fields of POST / PUT /api/v1/launchers (left out keeps what is stored).
type scopeInput struct {
	Share         *string            `json:"share"`
	ScopeMachines *[]string          `json:"scope_machines"`
	Delivery      *string            `json:"delivery"`
	OwnService    *string            `json:"own_service"`
	MachineKeys   map[string]*string `json:"machine_keys"` // machine → key; "" (or null) removes it
	// MachineKeyReferences: machine → a reference in place of its key (launcher_secrets.go); "" (or null) removes it.
	MachineKeyReferences map[string]*string `json:"machine_key_references"`
	// RemoteBaseURL is the Base URL computers other than the hub's own get (models_launchers_baseurl.go); "" removes
	// it. MachineBaseURLs: machine → its own Base URL over both; "" (or null) removes it.
	RemoteBaseURL   *string            `json:"remote_base_url"`
	MachineBaseURLs map[string]*string `json:"machine_base_urls"`
}

var errScopeEmpty = i18n.Err("assistant-models_launchers.err_scope_empty")

// checkScope: the values are known ones, and the machines named are the user's (when the list can be read).
func (c *Component) checkScope(ctx context.Context, in scopeInput) error {
	if in.Share != nil && !slices.Contains([]string{ShareAll, ShareSelected, ShareNone}, *in.Share) {
		return i18n.Err("assistant-models_launchers.err_share")
	}
	if in.Delivery != nil && *in.Delivery != proto.DeliveryOnDemand && *in.Delivery != proto.DeliveryPush {
		return i18n.Err("assistant-models_launchers.err_delivery")
	}
	if in.OwnService != nil && *in.OwnService != proto.OwnServiceSkip && *in.OwnService != proto.OwnServiceUse {
		return i18n.Err("assistant-models_launchers.err_own_service_value")
	}
	if in.RemoteBaseURL != nil && strings.TrimSpace(*in.RemoteBaseURL) != "" {
		if err := checkGateway(*in.RemoteBaseURL); err != nil {
			return err
		}
	}
	for _, base := range in.MachineBaseURLs {
		if base != nil && strings.TrimSpace(*base) != "" {
			if err := checkGateway(*base); err != nil {
				return err
			}
		}
	}
	named := []string{}
	for m := range in.MachineBaseURLs {
		named = append(named, m)
	}
	if in.ScopeMachines != nil {
		named = append(named, *in.ScopeMachines...)
	}
	for m := range in.MachineKeys {
		named = append(named, m)
	}
	for m := range in.MachineKeyReferences {
		named = append(named, m)
	}
	if len(named) == 0 {
		return nil
	}
	devices := c.host.DeviceList(ctx)
	if len(devices) == 0 {
		return nil // the hub does not answer: not the request's fault
	}
	for _, id := range named {
		if !slices.ContainsFunc(devices, func(d assistantwire.Device) bool { return d.ID == id || c.host.SameMachine(d.ID, id) }) {
			return i18n.Err("assistant-models_launchers.err_scope_unknown_machine", i18n.Args{"machine": strconv.Quote(id)})
		}
	}
	return nil
}

// applyScope writes the scope fields given into l; a new provider (isNew) takes the defaults for what is left out:
// every computer, on demand, skipping computers with their own service unless it is assigned to purposes right away
// or is a direct API connection (picked for what the manager calls itself, not to fill a computer's gap).
func (in scopeInput) applyScope(l *StoredLauncher, isNew, assigned bool) error {
	if isNew {
		l.Share, l.Delivery, l.OwnService = ShareAll, proto.DeliveryOnDemand, proto.OwnServiceSkip
		if assigned || l.Kind == "api" {
			l.OwnService = proto.OwnServiceUse
		}
	}
	explicit := in.Share != nil || in.ScopeMachines != nil || in.Delivery != nil || in.OwnService != nil
	if explicit && l.Share == "" { // a record from before scopes becomes explicit as it read
		l.Share, l.Delivery, l.OwnService = ShareAll, l.delivery(), l.ownService()
	}
	if in.Share != nil {
		l.Share = *in.Share
	}
	if in.ScopeMachines != nil {
		var ids []string
		for _, id := range *in.ScopeMachines {
			if id = strings.TrimSpace(id); id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		l.ScopeMachines = ids
	}
	if in.Delivery != nil {
		l.Delivery = *in.Delivery
	}
	if in.OwnService != nil {
		l.OwnService = *in.OwnService
	}
	if in.RemoteBaseURL != nil {
		l.RemoteBaseURL = strings.TrimRight(strings.TrimSpace(*in.RemoteBaseURL), "/")
	}
	if len(in.MachineBaseURLs) > 0 {
		l.MachineBaseURLs = maps.Clone(l.MachineBaseURLs) // l may share the stored record's map
	}
	for m, base := range in.MachineBaseURLs {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if base == nil || strings.TrimSpace(*base) == "" {
			delete(l.MachineBaseURLs, m)
			continue
		}
		if l.MachineBaseURLs == nil {
			l.MachineBaseURLs = map[string]string{}
		}
		l.MachineBaseURLs[m] = strings.TrimRight(strings.TrimSpace(*base), "/")
	}
	if len(l.MachineBaseURLs) == 0 {
		l.MachineBaseURLs = nil
	}
	if l.Share == ShareSelected && len(l.ScopeMachines) == 0 {
		return errScopeEmpty
	}
	return nil
}

// withMachineKeys is keys with provider name's changes from in sealed in (nil when there are none): keys, and
// references (refs, checked and sealed in sealedRefs by sealKeyReferences).
func (c *Component) withMachineKeys(keys []MachineKey, name string, in, refs map[string]*string, sealedRefs map[string]string) ([]MachineKey, bool, error) {
	if len(in) == 0 && len(refs) == 0 {
		return keys, false, nil
	}
	out := slices.Clone(keys)
	drop := func(machine string) {
		out = slices.DeleteFunc(out, func(k MachineKey) bool { return k.Launcher == name && k.Machine == machine })
	}
	for machine, v := range in {
		if !keyGiven(v) && keyGiven(refs[machine]) {
			continue // the reference below takes its place
		}
		drop(machine)
		if !keyGiven(v) {
			continue
		}
		sealed, err := c.SealKey(strings.TrimSpace(*v))
		if err != nil {
			return nil, false, err
		}
		out = append(out, MachineKey{Launcher: name, Machine: machine, KeySealed: sealed})
	}
	for machine, v := range refs {
		if keyGiven(in[machine]) {
			continue // check() refused both; a key given wins
		}
		drop(machine)
		if sealed := sealedRefs[machine]; keyGiven(v) && sealed != "" {
			out = append(out, MachineKey{Launcher: name, Machine: machine, KeySealed: sealed})
		}
	}
	return out, true, nil
}

// withoutMachineKeys is keys without provider name's.
func withoutMachineKeys(keys []MachineKey, name string) []MachineKey {
	return slices.DeleteFunc(slices.Clone(keys), func(k MachineKey) bool { return k.Launcher == name })
}

// purposeScopeStatus is Model configuration's word for a launcher purpose bound to machine whose provider is out of
// that computer's scope ("" when it is not).
func (c *Component) purposeScopeStatus(ctx context.Context, lang i18n.Lang, provider, machine string) string {
	name, ok := strings.CutPrefix(provider, "launcher.")
	if !ok || machine == "" {
		return ""
	}
	l, ok := c.ManagedNamed(ctx, name)
	if !ok {
		return ""
	}
	if key := c.ScopeReason(l, machine); key != "" {
		return c.scopeText(ctx, lang, key, l, machine)
	}
	if l.SkipsOwnService() {
		if st, ok := c.OwnServiceCached(machine, l.AgentType()); ok && st.Known && st.Own {
			var re *rpc.Error
			if errors.As(c.ownServiceErr(ctx, lang, l, machine), &re) {
				return re.Message
			}
		}
	}
	return ""
}
