package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func (c *Component) TaskModelBaseline(ctx context.Context, machine string) (assistantwire.ModelBinding, error) {
	b, err := c.host.Models().ResolveModel(ctx, "assistant")
	if err != nil {
		return b, err
	}
	return c.TaskModelOn(ctx, machine, b)
}

// TaskModelOn projects the inherited binding onto the execution machine. A local alias on another computer is a
// different provider even when its name matches Main chat's. The caller applies any explicit task choice afterward.
func (c *Component) TaskModelOn(ctx context.Context, machine string, b assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	if machine == "" || machine == c.host.SettingsMachineID(ctx) {
		return b, nil
	}
	name := strings.TrimPrefix(b.Provider, "launcher.")
	if managed, ok := c.host.Models().ManagedNamed(ctx, name); ok && c.host.Models().UsableOn(ctx, managed, machine) {
		return b, nil // a managed provider retains its identity across computers in its scope
	}
	local := assistantwire.ModelBinding{Provider: b.Provider}
	r := c.host.Models().MainChatFitState(ctx, machine, name, false)
	wait, fallbacks := c.host.Models().LauncherRecovery(ctx, machine, name)
	// A task view can use today's fallback as soon as discovery answers (#22219).
	recovered := r.Fit == models.MainChatGone && r.Transient && wait > 0 && models.TaskViewMemoFrom(ctx) == nil
	if recovered {
		r = c.host.Models().WaitMainChatLauncher(ctx, machine, name, wait)
	}
	if ctx.Err() != nil {
		return local, ctx.Err()
	}
	if r.Fit == models.MainChatFits {
		return local, nil
	}
	if !recovered && r.Launchers == nil && r.DiscoveryErr == nil {
		// A managed provider outside this machine's scope has no picker snapshot and is not a transient shell miss.
		r.Launchers, r.DiscoveryErr = c.host.Models().AssistantLaunchers(ctx, machine)
	}
	if r.DiscoveryErr != nil {
		return local, nil // unknown discovery is not proof that an exact launcher is absent
	}
	d, _ := c.host.Device(ctx, machine)
	kind := c.host.Models().MainChatLauncherKind(ctx, c.host.SettingsMachineID(ctx), name)
	if replacement := c.host.Models().MainChatInstead(ctx, d, name, kind, r.Launchers, fallbacks); replacement != "" {
		local.Provider = models.LauncherProvider(replacement)
		return local, nil
	}
	// An inherited launcher is still the user's resolved backend. Never replace it with an arbitrary local default;
	// normal validation reports the authoritative unavailable configuration when no explicit substitute fits.
	return local, nil
}

// recoverTaskLauncher applies Main chat's launcher recovery to an admitted task on the assistant's own computer.
// Keep the inherited binding if its launcher returns. A configured substitute runs with its own defaults;
// otherwise normal task validation still decides whether the original binding can run.
func (c *Component) recoverTaskLauncher(ctx context.Context, machine string, b assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	name := strings.TrimPrefix(b.Provider, "launcher.")
	r := c.host.Models().MainChatFitState(ctx, machine, name, false)
	if r.Fit == models.MainChatFits && !r.Verified && r.DiscoveryErr == nil {
		// Unlike a conversation turn, a task treats a successfully read catalog without the launcher as absence.
		if picker, fits, known := c.taskLauncherCatalog(ctx, machine, name); known && !slices.ContainsFunc(picker, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == name }) {
			r = models.MainChatFitResult{Fit: models.MainChatGone, Transient: true, Launchers: fits}
		}
	}
	if r.Fit != models.MainChatGone || r.DiscoveryErr != nil {
		return b, nil // present, refused for another reason, or unknown: normal validation decides
	}
	wait, fallbacks := c.host.Models().LauncherRecovery(ctx, machine, name)
	if deadline, ok := ctx.Deadline(); ok {
		// Leave time for launch validation and dispatch in the same run context.
		const dispatchReserve = 15 * time.Second
		wait = min(wait, time.Until(deadline)-dispatchReserve)
	}
	refresh := r.Transient && wait > 0
	if refresh {
		r = c.host.Models().WaitMainChatLauncher(ctx, machine, name, wait)
	}
	if err := ctx.Err(); err != nil {
		return b, err
	}
	if r.Fit != models.MainChatGone || r.DiscoveryErr != nil {
		return b, nil
	}
	if !refresh && r.Launchers == nil {
		r.Launchers, r.DiscoveryErr = c.host.Models().AssistantLaunchers(ctx, machine)
		if r.DiscoveryErr != nil {
			return b, nil
		}
	}
	d, _ := c.host.Device(ctx, machine)
	kind := c.host.Models().MainChatLauncherKind(ctx, machine, name)
	if replacement := c.host.Models().MainChatInstead(ctx, d, name, kind, r.Launchers, fallbacks); replacement != "" {
		return assistantwire.ModelBinding{Provider: models.LauncherProvider(replacement), PermissionMode: b.PermissionMode}, nil
	}
	return b, nil
}

// recoverUnlistedTaskDefault keeps an inherited scheduled run off a default its gateway no longer lists. It uses the
// default role's existing healthy candidate order. An explicit task model or provider override never takes this path.
func (c *Component) recoverUnlistedTaskDefault(ctx context.Context, machine string, b assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	if strings.TrimSpace(b.Model) != "" {
		return b, nil
	}
	name, ok := strings.CutPrefix(b.Provider, "launcher.")
	if !ok || name == "" {
		return b, nil
	}
	managed, ok := c.host.Models().ManagedNamed(ctx, name)
	if !ok || managed.Kind == proto.KindFallback {
		return b, nil // composite providers apply the same check inside their ordered target chain
	}
	model, unlisted := models.UnlistedGatewayModel(managed, "")
	if !unlisted {
		return b, nil
	}
	for _, candidate := range c.FallbackLaunchers(ctx, "", machine) {
		if candidate.Provider == b.Provider && candidate.Model == "" {
			continue // the same withdrawn default, not a substitute
		}
		candidate.PermissionMode = b.PermissionMode
		return candidate, nil
	}
	return b, i18n.Err("assistant-model_profiles.err_tier_model_not_listed", i18n.Args{
		"launcher": i18n.Verbatim(name), "model": i18n.Verbatim(model),
	})
}

// Compare the binding even when the selected computer cannot report a launcher identity.
func (c *Component) taskExecutionFingerprints(ctx context.Context, machine string, b assistantwire.ModelBinding) (binding, observed string) {
	prefix := c.host.Models().ModelBindingFingerprint(ctx, b) + "\x00" + machine + "\x00"
	fingerprint := func(identity models.TaskLauncherIdentity) string {
		raw, _ := json.Marshal(identity)
		sum := sha256.Sum256(append([]byte(prefix), raw...))
		return hex.EncodeToString(sum[:])
	}
	binding = fingerprint(models.TaskLauncherIdentity{}) // also the digest older tasks stored when the catalog was unknown
	name := strings.TrimPrefix(b.Provider, "launcher.")
	if identity := c.taskObservedLauncher(ctx, machine, name); identity != nil {
		return binding, fingerprint(*identity)
	}
	return binding, ""
}

func (c *Component) taskObservedLauncher(ctx context.Context, machine, name string) *models.TaskLauncherIdentity {
	if memo := models.TaskViewMemoFrom(ctx); memo != nil {
		return memo.Identity(machine, name, func() *models.TaskLauncherIdentity {
			return c.readTaskObservedLauncher(ctx, machine, name)
		})
	}
	return c.readTaskObservedLauncher(ctx, machine, name)
}

func (c *Component) readTaskObservedLauncher(ctx context.Context, machine, name string) *models.TaskLauncherIdentity {
	if list, known := c.host.Models().LaunchersHere(models.WithUnhidden(ctx, name), machine); known {
		for _, l := range list {
			if l.Name == name {
				return &models.TaskLauncherIdentity{Agent: l.Agent, Source: proto.CanonicalLauncherSource(l.Source), BaseURL: l.BaseURL, Model: l.Model}
			}
		}
	}
	return nil
}
