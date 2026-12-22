package models

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// External launchers are machine-local advertisements, never configurable defaults or
// fallback providers. Only the actual main's persisted pick, or its manager-proven clear handoff, grants scope.
func ExternalProvider(provider string) bool {
	name, ok := strings.CutPrefix(provider, "launcher.")
	return ok && proto.IsExternalLauncher(name)
}

func checkExternalPurpose(b assistantwire.ModelBinding) error {
	if ExternalProvider(b.Provider) {
		return i18n.Err("external-adapter.purpose_unsupported")
	}
	return nil
}

func externalUnavailableError(code string) error {
	// Never localize or relay arbitrary adapter diagnostics: only protocol codes.
	switch code {
	case "adapter_disabled", "adapter_scope_required", "adapter_purpose_unsupported", "adapter_runtime_unsupported",
		"adapter_platform_unsupported", "adapter_sandbox_unsupported", "adapter_target_not_found", "adapter_model_not_found",
		"adapter_protocol_unsupported", "adapter_config_conflict", "adapter_credentials_missing", "adapter_revision_mismatch",
		"adapter_timeout", "adapter_inventory_invalid", "adapter_unavailable", "adapter_probe_unsupported", "adapter_busy":
		return i18n.Err("external-adapter." + strings.TrimPrefix(code, "adapter_"))
	}
	return i18n.Err("external-adapter.target_not_found")
}

func ExternalLauncherError(l proto.Launcher) error {
	e := l.External
	if !proto.IsExternalLauncher(l.Name) || l.Source != proto.ExternalLauncherSource || e == nil ||
		e.AdapterID == "" || e.ID == "" || e.Revision == "" ||
		l.Name != proto.ExternalLauncherName(e.AdapterID, e.ID) {
		return i18n.Err("external-adapter.target_not_found")
	}
	if e.UnavailableCode != "" {
		return externalUnavailableError(e.UnavailableCode)
	}
	if e.CredentialState == "missing" {
		return i18n.Err("external-adapter.credentials_missing")
	}
	if e.CredentialState != "configured" && e.CredentialState != "unknown" {
		return i18n.Err("external-adapter.target_not_found")
	}
	if e.Engine != "claude-code" || !slices.Contains(e.Capabilities.Contexts, "main-chat") {
		return i18n.Err("external-adapter.purpose_unsupported")
	}
	if !slices.Contains(e.Capabilities.Platforms, "posix") {
		return i18n.Err("external-adapter.platform_unsupported")
	}
	if !slices.Contains(e.Capabilities.Runtimes, "cli") {
		return i18n.Err("external-adapter.runtime_unsupported")
	}
	return nil
}

func (c *Component) externalLauncherRefusal(_ context.Context, l proto.Launcher) error {
	return ExternalLauncherError(l)
}

type externalDirectoryRefresh struct {
	done  chan struct{}
	again bool
	err   error
}

func externalInventoryCode(err error) string {
	var failure *rpc.Error
	if errors.As(err, &failure) && strings.HasPrefix(failure.Code, "adapter_") {
		switch failure.Code {
		case "adapter_disabled", "adapter_timeout", "adapter_inventory_invalid", "adapter_unavailable", "adapter_protocol_unsupported",
			"adapter_config_conflict", "adapter_credentials_missing", "adapter_target_not_found", "adapter_revision_mismatch":
			return failure.Code
		}
	}
	return "adapter_target_not_found"
}

// listExternalLaunchers never asks a legacy node to interpret a new selector: the authenticated
// handshake must attest an enabled local registry before this source-only RPC is sent.
func (c *Component) listExternalLaunchers(ctx context.Context, d assistantwire.Device, refresh bool) (LauncherListing, error) {
	var res LauncherListing
	if !d.ExternalInventory {
		return res, &rpc.Error{Code: "adapter_disabled", Message: "adapter_disabled"}
	}
	if !d.Online {
		return res, &rpc.Error{Code: "adapter_target_not_found", Message: "adapter_target_not_found"}
	}
	cctx, cancel := context.WithTimeout(ctx, LauncherSyncTimeout)
	defer cancel()
	params := map[string]any{"source": proto.ExternalLauncherSource}
	if refresh {
		params["refresh"] = true
	}
	if err := c.host.Call(cctx, d.ID, assistantwire.DeviceLaunchersList, params, &res); err != nil {
		code := externalInventoryCode(err)
		return res, &rpc.Error{Code: code, Message: code}
	}
	if res.Source != proto.ExternalLauncherSource {
		return LauncherListing{}, &rpc.Error{Code: "adapter_protocol_unsupported", Message: "adapter_protocol_unsupported"}
	}
	for _, l := range res.Launchers {
		if !proto.IsExternalLauncher(l.Name) {
			return LauncherListing{}, &rpc.Error{Code: "adapter_inventory_invalid", Message: "adapter_inventory_invalid"}
		}
	}
	return res, nil
}

// mergeLauncherSource replaces just one source. In particular, a fast external answer
// cannot turn a failed shell read into an authoritative empty ordinary directory.
func mergeLauncherSource(current, incoming []proto.Launcher, external bool) []proto.Launcher {
	out := make([]proto.Launcher, 0, len(current)+len(incoming))
	isExternal := func(l proto.Launcher) bool {
		return proto.IsExternalLauncher(l.Name) || l.Source == proto.ExternalLauncherSource
	}
	for _, l := range current {
		if isExternal(l) != external {
			out = append(out, l)
		}
	}
	for _, l := range incoming {
		if isExternal(l) == external {
			out = append(out, l)
		}
	}
	return out
}

func (s *Component) saveExternalDirectory(ctx context.Context, d assistantwire.Device, res LauncherListing, failure error) error {
	// Restore ordinary last-seen entries before the first independent source update.
	s.ZshrcLaunchersLastSeen(ctx)
	c := &s.models
	c.zshrcWrite.Lock()
	defer c.zshrcWrite.Unlock()
	c.ZshrcMu.Lock()
	seen := maps.Clone(c.Zshrc)
	c.ZshrcMu.Unlock()
	if seen == nil {
		seen = map[string][]proto.Launcher{}
		if store := s.host.Store(); store != nil {
			if _, err := store.Setting(ctx, LaunchersZshrcKey, &seen); err != nil {
				return err // never replace an ordinary snapshot that could not be read
			}
		}
		if seen == nil {
			seen = map[string][]proto.Launcher{}
		}
	}
	incoming := res.Launchers
	if failure != nil {
		incoming = nil
		for _, l := range seen[d.ID] {
			if proto.IsExternalLauncher(l.Name) && l.External != nil {
				e := *l.External
				e.UnavailableCode, e.Stale = externalInventoryCode(failure), true
				l.External = &e
				incoming = append(incoming, l)
			}
		}
	}
	seen[d.ID] = mergeLauncherSource(seen[d.ID], incoming, true)
	if store := s.host.Store(); store != nil {
		if err := store.PutSetting(ctx, LaunchersZshrcKey, seen); err != nil {
			return err
		}
	}
	c.ZshrcMu.Lock()
	c.Zshrc = seen
	c.zshrcMissAt, c.zshrcMissStore, c.zshrcMissComparable = time.Time{}, nil, false
	c.ZshrcMu.Unlock()
	return nil
}

// SyncExternalDirectory is independent of the ordinary shell refresher. Only enabled nodes
// enter it; concurrent UI reads and source events join one bounded refresh for this machine.
func (s *Component) SyncExternalDirectory(ctx context.Context, d assistantwire.Device, refresh bool) error {
	if !d.ExternalInventory {
		return nil
	}
	c := &s.models
	c.ZshrcMu.Lock()
	if pending := c.ExternalRefresh[d.ID]; pending != nil {
		if refresh {
			pending.again = true
		}
		c.ZshrcMu.Unlock()
		select {
		case <-pending.done:
			return pending.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	pending := &externalDirectoryRefresh{done: make(chan struct{})}
	if c.ExternalRefresh == nil {
		c.ExternalRefresh = map[string]*externalDirectoryRefresh{}
	}
	c.ExternalRefresh[d.ID] = pending
	c.ZshrcMu.Unlock()
	// The display snapshot can be older than the node's authenticated advertisement.
	// Reuse a live inventory already read by this request for the refresh and its save.
	var missing error
	if live, cached := devicelist.LiveContext(ctx); cached {
		ctx = live
		if !s.host.InRequestDeviceMemo(ctx) {
			ctx = s.host.WithRequestDeviceMemo(ctx)
		}
		if fresh, ok := s.host.Device(ctx, d.ID); ok {
			d = fresh
		} else {
			missing = &rpc.Error{Code: "adapter_target_not_found", Message: "adapter_target_not_found"}
		}
	}
	for {
		var res LauncherListing
		err := missing
		if err == nil {
			res, err = s.listExternalLaunchers(ctx, d, refresh)
		}
		if saveErr := s.saveExternalDirectory(ctx, d, res, err); err == nil {
			err = saveErr
		}
		c.ZshrcMu.Lock()
		if pending.again && ctx.Err() == nil {
			pending.again, refresh = false, true
			c.ZshrcMu.Unlock()
			continue
		}
		pending.err = err
		delete(c.ExternalRefresh, d.ID)
		close(pending.done)
		c.ZshrcMu.Unlock()
		return err
	}
}

func (c *Component) refreshExternalDirectory(ctx context.Context, d assistantwire.Device, refresh bool) {
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), LauncherSyncTimeout+5*time.Second)
		defer cancel()
		_ = c.SyncExternalDirectory(ctx, d, refresh)
	}()
}

// externalPickerLaunchers combines the ordinary last-seen snapshot with the independently
// loaded source. A slow or failed login shell never holds an enabled external directory.
func (s *Component) externalPickerLaunchers(ctx context.Context, d assistantwire.Device, refresh bool) ([]assistantwire.ConfiguredLauncher, error) {
	s.RefreshZshrcLaunchers(ctx, d.ID)
	if err := s.SyncExternalDirectory(ctx, d, refresh); err != nil {
		return nil, err
	}
	c := &s.models
	c.ZshrcMu.Lock()
	known := slices.Clone(c.Zshrc[d.ID])
	c.ZshrcMu.Unlock()
	return s.pickerLaunchersSeen(ctx, d.ID, known, true), nil
}

// ExternalTarget reads this computer's advertisement, without a global provider view or
// hub-configured overrides. Missing, disabled and unreadable sources all fail closed.
func (c *Component) ExternalTarget(ctx context.Context, machine, name string) (*proto.ExternalLauncher, error) {
	ctx, _ = devicelist.LiveContext(ctx)
	d, ok := c.host.Device(ctx, machine)
	if !ok {
		return nil, i18n.Err("external-adapter.target_not_found")
	}
	res, err := c.listExternalLaunchers(ctx, d, false)
	if err != nil {
		return nil, externalUnavailableError(externalInventoryCode(err))
	}
	if proto.IsExternalLauncher(name) && !slices.ContainsFunc(res.Launchers, func(l proto.Launcher) bool { return l.Name == name }) {
		// A missing cold target gets one bounded source-only refresh, never a shell or host inventory read.
		res, err = c.listExternalLaunchers(ctx, d, true)
		if err != nil {
			return nil, externalUnavailableError(externalInventoryCode(err))
		}
	}
	for _, l := range res.Launchers {
		if l.Name == name {
			if err := c.externalLauncherRefusal(ctx, l); err != nil {
				return nil, err
			}
			return l.External, nil
		}
	}
	return nil, i18n.Err("external-adapter.target_not_found")
}

// externalLauncherAgent derives the agent kind only from the validated machine-local source,
// never from shell discovery, a configured override or a launcher's cached model metadata.
func (c *Component) externalLauncherAgent(ctx context.Context, machine, name string) (string, error) {
	e, err := c.ExternalTarget(ctx, machine, name)
	if err != nil {
		return "", err
	}
	if e.Engine != "claude-code" {
		return "", i18n.Err("external-adapter.purpose_unsupported")
	}
	return "claude", nil
}

func ExternalModel(e *proto.ExternalLauncher, model string) (string, error) {
	for _, m := range e.Models {
		if proto.ValidModelID(m.ID) && (model != "" && m.ID == model || model == "" && m.Default) {
			return m.ID, nil
		}
	}
	return "", i18n.Err("external-adapter.model_not_found")
}

func (c *Component) ResolveExternalPick(ctx context.Context, sid string, pick ModelPick) (ModelPick, error) {
	if !c.host.ExternalScope(ctx, pick.MachineID, sid) && !c.host.ExternalStartScope(ctx, pick.MachineID, sid, pick) {
		return pick, i18n.Err("external-adapter.scope_required")
	}
	e, err := c.ExternalTarget(ctx, pick.MachineID, pick.Launcher)
	if err != nil {
		return pick, err
	}
	// An external default is a selection made now, not a future directory default.
	// Persist its exact raw ID so later inventory changes cannot silently switch it.
	pick.Model, err = ExternalModel(e, pick.Model)
	return pick, err
}

type ExternalPickKey struct{}

type ExternalPickScope struct {
	Pick      ModelPick               `json:"-"`
	Execution proto.ExternalExecution `json:"-"`
}

// ExternalPickContext can only be made from the manager's kept selection and routing.
// Neither a request's external/source/is_main nor a carried prewarm pick is authority.
func (c *Component) ExternalPickContext(ctx context.Context, machine, sid string, pick ModelPick) (context.Context, error) {
	kept, ok := c.ModelPickOf(ctx, machine, sid)
	if !ok || kept != pick || !c.host.ExternalScope(ctx, machine, sid) && !c.host.ExternalStartScope(ctx, machine, sid, pick) {
		return ctx, i18n.Err("external-adapter.scope_required")
	}
	if pick.Model == "" {
		return ctx, i18n.Err("external-adapter.model_not_found")
	}
	e, err := c.ExternalTarget(ctx, machine, pick.Launcher)
	if err != nil {
		return ctx, err
	}
	if _, err := ExternalModel(e, pick.Model); err != nil {
		return ctx, err
	}
	scope := ExternalPickScope{Pick: pick, Execution: proto.ExternalExecution{
		Scope: proto.ExternalMainChatScope, SessionID: sid,
		AdapterID: e.AdapterID, TargetID: e.ID, Revision: e.Revision,
	}}
	return context.WithValue(ctx, ExternalPickKey{}, scope), nil
}

// applyExternalScope runs at the final model boundary. The directory revision is
// deliberately outside ModelBinding and its fingerprint: refreshing a recipe must not
// restart a live process. The node pins the actual recipe until that process ends.
func (c *Component) applyExternalScope(ctx context.Context, id string, params map[string]any, b assistantwire.ModelBinding) error {
	scope, ok := ctx.Value(ExternalPickKey{}).(ExternalPickScope)
	starting := ok && c.host.ExternalStartScope(ctx, scope.Pick.MachineID, scope.Execution.SessionID, scope.Pick)
	if !ok || (id != "assistant" && id != PurposeMain) || LauncherProvider(scope.Pick.Launcher) != b.Provider || scope.Pick.Model != b.Model ||
		!c.host.ExternalScope(ctx, scope.Pick.MachineID, scope.Execution.SessionID) && !starting {
		return i18n.Err("external-adapter.scope_required")
	}
	kept, persisted := c.ModelPickOf(ctx, scope.Pick.MachineID, scope.Execution.SessionID)
	if !persisted || kept != scope.Pick {
		return i18n.Err("external-adapter.scope_required")
	}
	if raw, present := params["runtime"]; present {
		if runtime, ok := raw.(string); !ok || runtime != "" && runtime != "cli" {
			return i18n.Err("external-adapter.runtime_unsupported")
		}
		delete(params, "runtime")
	}
	if _, guest := params["guest"]; guest {
		return i18n.Err("external-adapter.scope_required")
	}
	if sid, _ := params["new_session_id"].(string); starting && sid != scope.Execution.SessionID || !starting && sid != "" {
		return i18n.Err("external-adapter.scope_required")
	}
	binding := scope.Execution
	params["external"], params["is_main"], params["launch"] = &binding, true, "headless"
	if starting {
		delete(params, "session_id") // new_session_id starts, rather than resumes, the manager-reserved conversation
	} else {
		params["session_id"] = binding.SessionID
	}
	return nil
}

// externalLauncherSet reads only the existing snapshot, outside health's lock. A
// historical health record cannot turn a known external source into a repair agent.
func (s *Component) externalLauncherSet(machine string) map[string]bool {
	c := &s.models
	c.ZshrcMu.Lock()
	defer c.ZshrcMu.Unlock()
	var names map[string]bool
	for _, l := range c.Zshrc[machine] {
		if proto.IsExternalLauncher(l.Name) || l.Source == proto.ExternalLauncherSource {
			if names == nil {
				names = map[string]bool{}
			}
			names[l.Name] = true
		}
	}
	return names
}

// LaunchersChanged consumes the generic node event without blocking its read loop.
// Model caches are machine-scoped; the existing snapshot refresher owns persistence.
func (s *Component) LaunchersChanged(machine string) {
	s.InvalidateLauncherListCache(machine)
	c := &s.models
	c.CacheMu.Lock()
	for key := range c.CacheAt {
		if strings.HasPrefix(key, machine+"\x00") {
			delete(c.CacheAt, key)
			delete(c.Have, key)
		}
	}
	for key := range c.RowsAt {
		if strings.HasPrefix(key, machine+"\x00") {
			delete(c.RowsAt, key)
			delete(c.Rows, key)
		}
	}
	c.CacheMu.Unlock()
	c.ZshrcMu.Lock()
	if c.ZshrcRefreshing {
		c.ZshrcRefreshAgain = true
	}
	c.ZshrcMu.Unlock()
	if s.host.Standalone() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), LauncherSyncTimeout+5*time.Second)
		defer cancel()
		ctx = s.host.WithRequestDeviceMemo(ctx)
		if d, ok := s.host.Device(ctx, machine); ok && d.ExternalInventory {
			_ = s.SyncExternalDirectory(ctx, d, true)
		}
	}()
	s.RefreshZshrcLaunchers(context.Background(), machine)
}
