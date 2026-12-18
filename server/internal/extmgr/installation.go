package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

type Installation struct {
	host       *Manager
	provider   *extension.Extension
	epoch      uint64
	runtime    *hubExtension
	generation uint64
}

type installationHTTP struct{}

// ErrNoProvider keeps a failed bootstrap distinct from a missing contribution.
var ErrNoProvider = fmt.Errorf("no verified provider: %w", extension.ErrIdentity)

func (manager *Manager) BuiltinInstallation(ctx context.Context, id string) (Installation, error) {
	if !manager.ready(ctx) || manager.extensions == nil {
		return Installation{}, storage.ErrUnavailable
	}
	provider, epoch := manager.extensions.reg.SnapshotExactWithSettingsEpoch(id)
	slot, reason := manager.verifiedInstallation(ctx, provider, epoch)
	if reason == assistantwire.CapabilityReasonCodeModuleLoadFailed {
		return Installation{}, extension.ErrIdentity
	}
	if reason != "" {
		return Installation{}, ErrNoProvider
	}
	return slot, nil
}

// ResolveInstallation also admits disabled installations for host-owned history.
func ResolveInstallation(ctx context.Context, source any, id string) (Installation, bool) {
	host, ok := source.(interface {
		BuiltinInstallation(context.Context, string) (Installation, error)
	})
	if !ok {
		return Installation{}, false
	}
	slot, err := host.BuiltinInstallation(ctx, id)
	return slot, err == nil
}

// BindInstallation pins an adapter request to the enabled provider and its
// running process. A restart can change the process without changing the package.
func BindInstallation(ctx context.Context, source any, id string) (Installation, bool) {
	slot, ok := ResolveInstallation(ctx, source, id)
	if !ok || ctx.Err() != nil {
		return Installation{}, false
	}
	slot.runtime = slot.currentRuntime()
	if slot.runtime == nil {
		return Installation{}, false
	}
	slot.generation = slot.runtime.proc.Generation()
	return slot, true
}

// Current rechecks the original binding before the host accepts a result.
func (slot Installation) Current(ctx context.Context) bool {
	if slot.runtime == nil || ctx.Err() != nil {
		return false
	}
	live, err := slot.host.BuiltinInstallation(ctx, slot.provider.Record.ID)
	return err == nil && live.Enabled() && slot.SamePackage(live) && slot.epoch == live.epoch && slot.activeRuntime() != nil
}

// currentRuntime also admits a starting or lazy program. Readiness and
// the process generation matter once the caller needs a serving run.
func (slot Installation) currentRuntime() *hubExtension {
	if !slot.Enabled() {
		return nil
	}
	row, programs := slot.provider.Record, slot.host.extensions
	runtime := programs.runtimeAt(row.ID)
	if runtime == nil || runtime.proc == nil || !runtime.recallNotBefore.Equal(row.InstalledAt) ||
		runtime.settingsEpoch != nil && *runtime.settingsEpoch != slot.epoch ||
		!runtime.matchesSettings(programs.reg, slot.provider, slot.epoch) {
		return nil
	}
	return runtime
}

// Check the committed revision and reject an in-progress or superseded
// snapshot. An installation binding also pins the epoch at process start.
func (runtime *hubExtension) matchesSettings(reg *extension.Registry, provider *extension.Extension, epoch uint64) bool {
	return runtime.recordUpdatedAt.Equal(provider.Record.UpdatedAt) && !reg.SettingsMoved(provider.Record.ID, epoch)
}

func (slot Installation) activeRuntime() *hubExtension {
	runtime := slot.currentRuntime()
	if runtime == nil || !runtime.proc.Ready() || !slot.matchesRun(runtime) {
		return nil
	}
	return runtime
}

// Ordinary installation requests may start a lazy program. Bound requests
// must never dispatch to its successor.
func (slot Installation) matchesRun(runtime *hubExtension) bool {
	return slot.runtime == nil || slot.runtime == runtime && slot.generation != 0 && slot.generation == runtime.proc.Generation()
}

// The caller checks manager availability. Keep the reason tied to the same
// snapshot as the switch, without exposing a raw bootstrap error to clients.
func (manager *Manager) verifiedInstallation(ctx context.Context, provider *extension.Extension, epoch uint64) (Installation, assistantwire.CapabilityReasonCode) {
	switch {
	case epoch%2 != 0 || provider == nil:
		return Installation{}, assistantwire.CapabilityReasonCodeReadFailed
	case provider.Problem != "":
		return Installation{}, assistantwire.CapabilityReasonCodeModuleLoadFailed
	case !manager.extensions.reg.ContributionProvider(ctx, provider):
		return Installation{}, assistantwire.CapabilityReasonCodeOwnerUnverified
	}
	return Installation{host: manager, provider: provider, epoch: epoch}, ""
}

// FreshOfficial distinguishes a verified independent package from the
// built-in or its verified successor. The zero Installation is neither.
func (slot Installation) FreshOfficial() bool {
	return slot.InstalledPackage() && !slot.provider.Record.BuiltinPredecessor
}

// InstalledPackage includes verified handoffs as well as independent installations.
func (slot Installation) InstalledPackage() bool {
	return slot.provider != nil && slot.provider.Record.Source == extension.SourceInstalled
}

// ArchiveGeneration fences dormant reads to the verified installation.
// Without a provider the host can still find an unbundled built-in.
func (slot Installation) ArchiveGeneration() *time.Time {
	if slot.provider == nil {
		return nil
	}
	installed := slot.provider.Record.InstalledAt
	return &installed
}

func (slot Installation) Enabled() bool { return slot.provider != nil && slot.provider.Record.Enabled }

func (manager *Manager) SwitchModuleAlias(ctx context.Context, change assistantwire.ModuleSwitchUpdate, actor string) error {
	if manager == nil || !manager.isModuleAlias(change.Module) || !change.State.Valid() {
		return extension.ErrIdentity
	}
	slot, err := manager.BuiltinInstallation(ctx, change.Module)
	if err != nil {
		return err
	}
	return slot.SetEnabled(ctx, change.State == assistantwire.ModuleSwitchStateEnabled, actor)
}

func (manager *Manager) ReplaceModuleAliases(ctx context.Context, approved extension.BuiltinSwitches, changes map[string]bool, actor string, commit extension.BuiltinSwitchCommit) error {
	if !manager.Available() || manager.extensions == nil || manager.extensions.loadFailed.Load() {
		return errAssistantOffline
	}
	for id := range changes {
		if !manager.isModuleAlias(id) {
			return extension.ErrIdentity
		}
	}
	if err := manager.extensions.reg.ReplaceBuiltinSwitches(ctx, approved, changes, actor, commit); err != nil {
		return err
	}
	for _, id := range manager.opts.BuiltinModuleAliases {
		if changes[id] {
			manager.aliasEnabled(ctx, id)
		}
	}
	return nil
}

// OffersAPI checks the effective manifest after the owner's switches.
func (slot Installation) OffersAPI(id string) bool {
	return slot.Enabled() && slot.provider.Manifest != nil && slices.Contains(slot.provider.Manifest.Items("api"), id)
}

// BindAPI scopes work using an active API contribution to its current process.
func (slot Installation) BindAPI(ctx context.Context, id string) (context.Context, context.CancelFunc, bool) {
	if !slot.OffersAPI(id) {
		return nil, nil, false
	}
	runtime := slot.activeRuntime()
	if runtime == nil {
		return nil, nil, false
	}
	return runtime.proc.BindRun(ctx)
}

func (slot Installation) SetEnabled(ctx context.Context, enabled bool, actor string) error {
	programs := slot.host.extensions
	if err := programs.reg.SetBuiltinEnabled(ctx, slot.provider.Record, enabled, actor); err != nil || !enabled {
		return err
	}
	slot.host.aliasEnabled(ctx, slot.provider.Record.ID)
	return nil
}

func (manager *Manager) aliasEnabled(ctx context.Context, id string) {
	if manager.waitForAlias(ctx, id) && manager.opts.ModuleAliasesChanged != nil {
		manager.opts.ModuleAliasesChanged()
	}
}

func (manager *Manager) waitForAlias(ctx context.Context, id string) bool {
	runtime := manager.extensions.runtimeAt(id)
	if runtime == nil || runtime.proc == nil || !runtime.proc.Spec().Startup {
		return false
	}
	ready, cancel := context.WithTimeout(ctx, host.ReadyWithin)
	defer cancel()
	return runtime.proc.Wait(ready) == nil
}

func (slot Installation) Archive(ctx context.Context, key string, reference func([]byte) (string, int, error)) ([]byte, error) {
	row := slot.provider.Record
	backend, ok := slot.host.store.(interface {
		DormantBuiltinStorage(context.Context, extension.Record) (json.RawMessage, error)
	})
	if !ok || !row.TrustedBuiltin() || row.Enabled || !row.Granted.Storage.Allows(key) || slot.host.extensions.reg.SettingsMoved(row.ID, slot.epoch) {
		return nil, storage.ErrDenied
	}
	raw, err := backend.DormantBuiltinStorage(ctx, row)
	if err != nil || raw == nil {
		return nil, err
	}
	state, err := loadBusinessStorage(raw)
	if err != nil {
		return nil, err
	}
	return state.ReadArchive(row.Granted.Storage, key, reference)
}

func (slot Installation) Dispatch(out http.ResponseWriter, req *http.Request, path string) error {
	return slot.dispatch(out, req, path)
}

func (slot *Installation) dispatch(out http.ResponseWriter, req *http.Request, path string) error {
	forward, err := slot.host.installationRequest(req, path)
	if err != nil {
		return err
	}
	row, programs := slot.provider.Record, slot.host.extensions
	unlock := programs.lockRuntime(row.ID)
	runtime := slot.currentRuntime()
	if runtime == nil || runtime.proxy == nil {
		unlock()
		return storage.ErrStale
	}
	lazy := runtime.proc.Spec().OnHTTP
	if lazy {
		unlock()
	}
	endHTTP, err := runtime.proc.BeginHTTP(forward.Context())
	if !lazy {
		unlock()
	}
	if err != nil {
		return err
	}
	defer endHTTP()
	ctx, cancel := context.WithTimeout(forward.Context(), host.ReadyWithin)
	defer cancel()
	if err := runtime.proc.Wait(ctx); err != nil {
		return err
	}
	// An installation can be resolved during startup. Capture the first
	// serving generation on this call's copy, never replace an existing one.
	if slot.runtime != nil && slot.generation == 0 {
		slot.generation = runtime.proc.Generation()
	}
	if programs.runtimeAt(row.ID) != runtime || programs.reg.SettingsMoved(row.ID, slot.epoch) || !slot.matchesRun(runtime) {
		return storage.ErrStale
	}
	slot.host.setCallerHeaders(forward)
	runtime.serveExtensionHTTP(out, forward)
	return nil
}

func (manager *Manager) installationRequest(req *http.Request, path string) (*http.Request, error) {
	caller, trusted := req.Context().Value(principalKey{}).(principal)
	if !trusted {
		caller = principalFrom(req)
		caller.ID = req.Header.Get(assistantwire.DeviceIDHeader)
	}
	if caller.Role != roleFull && caller.Role != roleAnswer && caller.Role != roleExtension {
		return nil, extension.ErrIdentity
	}
	if caller.Extension != "" {
		caller.Role = roleExtension
	}
	if caller.Role != roleExtension && strings.HasPrefix(caller.ID, "extension:") {
		return nil, extension.ErrIdentity
	}
	if caller.Role != roleFull && req.Method != http.MethodGet && req.Method != http.MethodHead {
		return nil, extension.ErrIdentity
	}
	ctx := context.WithValue(withPrincipal(req.Context(), caller), installationHTTP{}, true)
	forward := req.Clone(ctx)
	forward.URL = &url.URL{Path: path}
	forward.RequestURI = path
	lang := manager.requestLang(forward)
	forward.Header = make(http.Header)
	forward.Header.Set("Content-Type", "application/json")
	forward.Header.Set("Accept-Language", string(lang))
	if condition := req.Header.Get("If-Match"); condition != "" {
		forward.Header.Set("If-Match", condition)
	}
	forward.Trailer = nil
	return forward, nil
}

// answerStatusError is an extension's non-OK answer to CallJSON.
type answerStatusError struct{ status int }

func (failure answerStatusError) Error() string {
	return fmt.Sprintf("extension request failed: %d", failure.status)
}

// AnswerStatus reports the HTTP status of an extension's non-OK answer to CallJSON, so an adapter can tell apart
// the failures its extension distinguishes. It reports false for every other error.
func AnswerStatus(err error) (int, bool) {
	var failure answerStatusError
	if errors.As(err, &failure) {
		return failure.status, true
	}
	return 0, false
}

func (slot Installation) CallJSON(ctx context.Context, method, path string, data json.RawMessage, condition string, result any) (string, error) {
	// Only this host-created request may originate without a relayed role.
	// Keep an existing manager principal, including its restrictions.
	if _, ok := ctx.Value(principalKey{}).(principal); !ok {
		ctx = withPrincipal(ctx, principal{Role: roleFull})
	}
	req, err := http.NewRequestWithContext(ctx, method, path, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("If-Match", condition)
	answer := &bufferedAnswer{header: make(http.Header)}
	if err := slot.dispatch(answer, req, path); err != nil {
		return "", err
	}
	if answer.status == http.StatusConflict {
		return "", extension.ErrSettingsMoved
	}
	if answer.over {
		return "", fmt.Errorf("extension request failed: %d", answer.status)
	}
	if answer.status != http.StatusOK {
		return "", answerStatusError{answer.status}
	}
	err = json.Unmarshal(answer.body.Bytes(), result)
	if slot.runtime != nil && !slot.Current(ctx) {
		return "", extension.ErrSettingsMoved
	}
	return answer.header.Get("ETag"), err
}
