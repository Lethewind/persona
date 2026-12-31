package models

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	errChannelNotExtension = errors.New("channel is not backed by an extension")
	errExtensionChannel    = errors.New("extension channel unavailable")
)

func (c *Component) listExtensionModelChannels(ctx context.Context, params assistantwire.PluginsModelChannelsParams) (assistantwire.PluginsModelChannelsResult, error) {
	var res assistantwire.PluginsModelChannelsResult
	if err := c.host.AppCall(ctx, assistantwire.AppPlugins, assistantwire.PluginsModelChannels, params, &res); err != nil {
		return assistantwire.PluginsModelChannelsResult{}, err
	}
	if res.Channels == nil {
		res.Channels = []assistantwire.ExtensionModelChannelDescriptor{}
	}
	return res, nil
}

func strictChannelURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" &&
		u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

func sanitizeChannelSyncError(raw string) proto.ChannelSyncFailure {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	for _, marker := range []string{"Bearer ", "bearer ", "x-api-key:", "X-Api-Key:", "sk-"} {
		if idx := strings.Index(s, marker); idx >= 0 {
			s = strings.TrimSpace(s[:idx]) + " [redacted]"
		}
	}
	runes := []rune(s)
	if len(runes) > 200 {
		return proto.ChannelSyncFailure(string(runes[:199]) + "…")
	}
	return proto.ChannelSyncFailure(s)
}

// extensionSpecHash computes a deterministic SHA-256 hash of a normalized extension channel spec so unchanged refreshes
// do not churn channel revisions, rollback points or node catalog pushes.
func extensionSpecHash(spec assistantwire.ExtensionChannelSpec) string {
	canon := struct {
		DisplayName    string                                       `json:"display_name,omitempty"`
		BaseURL        string                                       `json:"base_url"`
		Auth           string                                       `json:"auth,omitempty"`
		Endpoints      []proto.ChannelEndpoint                      `json:"endpoints"`
		ModelPolicy    *proto.ModelPolicy                           `json:"model_policy,omitempty"`
		Models         []proto.ChannelModel                         `json:"models,omitempty"`
		Quota          *proto.ChannelQuota                          `json:"quota,omitempty"`
		DefaultAliases []assistantwire.ExtensionChannelDefaultAlias `json:"default_aliases,omitempty"`
	}{
		DisplayName:    spec.DisplayName,
		BaseURL:        spec.BaseURL,
		Auth:           spec.Auth,
		Endpoints:      spec.Endpoints,
		ModelPolicy:    spec.ModelPolicy,
		Models:         spec.Models,
		Quota:          spec.Quota,
		DefaultAliases: spec.DefaultAliases,
	}
	raw, _ := json.Marshal(canon)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func normalizeExtensionSpec(spec assistantwire.ExtensionChannelSpec) assistantwire.ExtensionChannelSpec {
	spec.ETag = strings.TrimSpace(spec.ETag)
	spec.DisplayName = strings.TrimSpace(spec.DisplayName)
	spec.BaseURL = strings.TrimSpace(spec.BaseURL)
	spec.Auth = strings.TrimSpace(spec.Auth)
	spec.Endpoints = slices.Clone(spec.Endpoints)
	for i := range spec.Endpoints {
		spec.Endpoints[i].Protocol = proto.WireProtocol(strings.TrimSpace(string(spec.Endpoints[i].Protocol)))
		spec.Endpoints[i].BaseURL = strings.TrimSpace(spec.Endpoints[i].BaseURL)
	}
	if spec.ModelPolicy != nil {
		p := *spec.ModelPolicy
		p.DiscoveredAt = time.Time{}
		if p.Discover != nil {
			d := *p.Discover
			d.Path = strings.TrimSpace(d.Path)
			d.Protocol = proto.WireProtocol(strings.TrimSpace(string(d.Protocol)))
			d.Refresh = strings.TrimSpace(d.Refresh)
			p.Discover = &d
		}
		spec.ModelPolicy = &p
	}
	if spec.Quota != nil {
		q := proto.ChannelQuota{
			Source:   strings.TrimSpace(spec.Quota.Source),
			Provider: strings.TrimSpace(spec.Quota.Provider),
		}
		spec.Quota = &q
	}
	spec.Models = slices.Clone(spec.Models)
	spec.DefaultAliases = slices.Clone(spec.DefaultAliases)
	return spec
}

func validateExtensionChannelSpec(channelName string, spec assistantwire.ExtensionChannelSpec) error {
	if !strictChannelURL(spec.BaseURL) {
		return errors.New("invalid base_url: must be http(s) without userinfo, query or fragment")
	}
	if len(spec.Endpoints) == 0 || len(spec.Endpoints) > maxChannelEndpoints {
		return errors.New("invalid endpoints: must list 1 to 8 endpoints")
	}
	for _, ep := range spec.Endpoints {
		if ep.BaseURL != "" && !strictChannelURL(ep.BaseURL) {
			return errors.New("invalid endpoint base_url: must be http(s) without userinfo, query or fragment")
		}
	}
	if len(spec.Models) > maxChannelModels {
		return errors.New("invalid models: exceeds maximum count")
	}
	checkCfg := proto.ChannelConfig{
		Name:        channelName,
		DisplayName: spec.DisplayName,
		BaseURL:     spec.BaseURL,
		Auth:        spec.Auth,
		Endpoints:   spec.Endpoints,
		Models:      spec.Models,
		ModelPolicy: spec.ModelPolicy,
		Quota:       spec.Quota,
	}
	if err := checkChannel(checkCfg, true); err != nil {
		return err
	}
	for _, da := range spec.DefaultAliases {
		if strings.TrimSpace(da.Name) == "" || len(da.Name) > 80 || !managedLauncherName.MatchString(da.Name) {
			return errors.New("invalid default_aliases: invalid alias name")
		}
		if (da.Runtime == "" && da.API == "") || (da.Runtime != "" && da.API != "") {
			return errors.New("invalid default_aliases: each alias must target either runtime or api")
		}
		if da.API != "" && !slices.Contains([]string{"messages", "responses", "chat"}, da.API) {
			return errors.New("invalid default_aliases: unsupported api slot")
		}
	}
	return nil
}

// mergeExtensionChannelSpec merges plugin-authoritative fields into c while strictly preserving user/Hub-owned
// credentials, operational settings, manual model overrides, and existing alias slots/tuning parameters.
func mergeExtensionChannelSpec(
	c *StoredChannel,
	desc assistantwire.ExtensionModelChannelDescriptor,
	spec assistantwire.ExtensionChannelSpec,
	isNew bool,
) {
	spec = normalizeExtensionSpec(spec)
	c.DisplayName = cmp.Or(spec.DisplayName, desc.Name, c.DisplayName)
	c.BaseURL = spec.BaseURL
	c.Endpoints = slices.Clone(spec.Endpoints)
	if spec.Auth != "" {
		c.Auth = spec.Auth
	}
	if spec.ModelPolicy != nil {
		policy := *spec.ModelPolicy
		if c.ModelPolicy != nil {
			policy.DiscoveredAt = c.ModelPolicy.DiscoveredAt
		}
		c.ModelPolicy = &policy
	} else {
		c.ModelPolicy = nil
	}
	if spec.Quota != nil {
		q := *spec.Quota
		c.Quota = &q
	} else {
		c.Quota = nil
	}

	if isNew {
		c.Models = slices.Clone(spec.Models)
		c.DiscoveredModels = slices.Clone(spec.Models)
	} else {
		// As a refresh does: a model the owner removed stays out while the extension lists it.
		removedIDs, removed := c.ownerRemoved(spec.Models)
		merged, manual := mergeOwnedDiscovery(c.Models, c.DiscoveredModels, withoutRemoved(spec.Models, removed), c.DiscoveryManual)
		c.Models = merged
		c.DiscoveredModels = slices.Clone(spec.Models)
		c.DiscoveryManual = manual
		c.DiscoveryRemoved = removedIDs
	}

	// Existing alias slots keep their legacy names and launch tuning (small_model, compact_window, args).
	// Only add default aliases for protocol/runtime slots not already present.
	for _, da := range spec.DefaultAliases {
		alias := ChannelAliasName{
			Runtime:       da.Runtime,
			API:           da.API,
			Name:          da.Name,
			Model:         da.Model,
			Effort:        da.Effort,
			SmallModel:    da.SmallModel,
			CompactWindow: da.CompactWindow,
			Args:          slices.Clone(da.Args),
		}
		if slices.ContainsFunc(c.AliasNames, alias.sameSlot) {
			continue
		}
		c.AliasNames = append(c.AliasNames, alias)
	}
}

func degradedReasonFromAvailability(avail assistantwire.ExtensionChannelAvailability) proto.ChannelDegradedReason {
	switch avail {
	case assistantwire.ExtensionChannelDisabled:
		return proto.ChannelDegradedExtensionDisabled
	case assistantwire.ExtensionChannelStopped:
		return proto.ChannelDegradedExtensionStopped
	case assistantwire.ExtensionChannelCrashed:
		return proto.ChannelDegradedExtensionCrashed
	case assistantwire.ExtensionChannelUpgradeFailed:
		return proto.ChannelDegradedUpgradeFailed
	case assistantwire.ExtensionChannelRPCTimeout:
		return proto.ChannelDegradedRPCTimeout
	case assistantwire.ExtensionChannelUnconfigured:
		return proto.ChannelDegradedUnconfigured
	case assistantwire.ExtensionChannelRemoved:
		return proto.ChannelDegradedExtensionRemoved
	default:
		return proto.ChannelDegradedInvalidSpec
	}
}

func degradedReasonFromEvent(ev assistantwire.ExtensionChannelLifecycleEvent) (proto.ChannelDegradedReason, bool) {
	switch ev {
	case assistantwire.ExtensionChannelEventDisabled:
		return proto.ChannelDegradedExtensionDisabled, true
	case assistantwire.ExtensionChannelEventRemoved:
		return proto.ChannelDegradedExtensionRemoved, true
	case assistantwire.ExtensionChannelEventProcessCrashed:
		return proto.ChannelDegradedExtensionCrashed, true
	case assistantwire.ExtensionChannelEventProcessStopped:
		return proto.ChannelDegradedExtensionStopped, true
	case assistantwire.ExtensionChannelEventUpgradeFailed:
		return proto.ChannelDegradedUpgradeFailed, true
	default:
		return "", false
	}
}

func (c *Component) persistChannelCatalogMetadata(ctx context.Context, catalog []StoredChannel) error {
	st := c.host.Store()
	if st == nil {
		return nil
	}
	if catalog == nil {
		catalog = []StoredChannel{}
	}
	if err := st.PutSetting(ctx, ExecChannelsKey, catalog); err != nil {
		return err
	}
	c.execChannels.Set(catalog)
	return nil
}

// AdoptExtensionChannel activates or adopts an extension-backed live channel, optionally folding legacy launchers.
func (s *Component) AdoptExtensionChannel(ctx context.Context, name string, req assistantwire.AdoptExtensionChannelRequest) error {
	name = strings.TrimSpace(name)
	extID := wireids.ExtensionID(strings.TrimSpace(req.ExtensionID.String()))
	contribID := proto.ChannelContributionID(strings.TrimSpace(req.ContributionID.String()))
	if extID == "" || contribID == "" {
		return i18n.Err("assistant-execution.err_channel_field", i18n.Args{"channel": name, "field": "extension"})
	}
	if len(name) > 64 || !managedLauncherName.MatchString(name) {
		return i18n.Err("assistant-execution.err_channel_name", i18n.Args{"name": name})
	}

	res, err := s.listExtensionModelChannels(ctx, assistantwire.PluginsModelChannelsParams{
		Extension:    extID,
		Contribution: contribID,
		Channel:      name,
		IncludeSpecs: true,
	})
	if err != nil {
		return err
	}
	var desc *assistantwire.ExtensionModelChannelDescriptor
	for i := range res.Channels {
		if res.Channels[i].Extension == extID && res.Channels[i].Contribution == contribID {
			desc = &res.Channels[i]
			break
		}
	}
	if desc == nil {
		return i18n.Err("assistant-execution.err_extension_channel_unavailable", i18n.Args{"channel": name, "reason": "not_found"})
	}
	if desc.Availability != assistantwire.ExtensionChannelAvailable || desc.Spec == nil {
		return i18n.Err("assistant-execution.err_extension_channel_unavailable", i18n.Args{"channel": name, "reason": cmp.Or(desc.Detail, string(desc.Availability))})
	}
	spec := normalizeExtensionSpec(*desc.Spec)
	if err := validateExtensionChannelSpec(name, spec); err != nil {
		return err
	}

	now := time.Now().UTC()
	keyIn := proto.ChannelConfig{
		Name:             name,
		APIKey:           strings.TrimSpace(req.APIKey),
		APIKeyReference:  strings.TrimSpace(req.APIKeyReference),
		ReplaceLaunchers: req.ReplaceLaunchers,
	}
	key, err := s.readChannelKeyInput(ctx, keyIn, now)
	if err != nil {
		return err
	}
	foldedKeys := s.readFoldedKeys(ctx, keyIn)
	caps := s.RuntimeCaps(ctx)

	s.models.Mu.Lock()
	defer s.models.Mu.Unlock()
	r, err := s.readChannelRecords(ctx)
	if err != nil {
		return err
	}
	if req.Revision != nil && *req.Revision != r.state.Revision {
		return ErrChannelRevision
	}
	idx := slices.IndexFunc(r.catalog, func(c StoredChannel) bool { return c.Name == name })
	if idx < 0 && len(r.catalog) >= maxChannels {
		return i18n.Err("assistant-execution.err_channel_field", i18n.Args{"channel": name, "field": "channels"})
	}

	var c StoredChannel
	isNew := idx < 0
	if isNew {
		c = StoredChannel{Name: name, Created: now, Updated: now}
	} else {
		c = r.catalog[idx].upgradeLegacy(caps)
		c.AliasNames = slices.Clone(c.AliasNames)
		c.Updated = now
	}

	mergeExtensionChannelSpec(&c, *desc, spec, isNew)

	if share := strings.TrimSpace(req.Share); share != "" {
		c.Share = share
		c.ScopeMachines = slices.Clone(req.ScopeMachines)
	}
	if delivery := strings.TrimSpace(req.Delivery); delivery != "" {
		c.Delivery = delivery
	}
	if proxy := strings.TrimSpace(req.Proxy); proxy != "" {
		c.Proxy = proxy
	}
	if noProxy := strings.TrimSpace(req.NoProxy); noProxy != "" {
		c.NoProxy = noProxy
	}

	var removed []StoredLauncher
	var folded []ChannelAliasName
	for _, lname := range req.ReplaceLaunchers {
		j := slices.IndexFunc(r.owned, func(l StoredLauncher) bool { return l.Name == lname })
		if j < 0 {
			return i18n.Err("assistant-execution.err_replace", i18n.Args{"launcher": lname, "channel": name})
		}
		l := r.owned[j]
		if err := c.foldLauncher(l, req.ReplaceSlots[lname], caps, folded); err != nil {
			return err
		}
		folded = append(folded, c.AliasNames[len(c.AliasNames)-1])
		removed = append(removed, l)
		if fk, ok := foldedKeys[lname]; ok && c.KeySealed == "" && fk.was == l.KeySealed {
			k, err := s.sealChannelKey(fk.value, "", channelCredential{Source: ChannelKeyReference, Provider: fk.provider}, now)
			if err != nil {
				return err
			}
			c.KeySealed, c.KeyReferenceSealed, c.Credential = k.keySealed, l.KeySealed, &k.credential
		} else if c.KeySealed == "" && l.KeySealed != "" {
			c.KeySealed, c.KeyReferenceSealed, c.Credential = l.KeySealed, "", s.foldedCredential(l.KeySealed, now)
		}
		if c.HeadersSealed == "" {
			c.HeadersSealed = l.HeadersSealed
		}
		if strings.TrimSpace(req.Share) == "" && c.Share == "" {
			c.Share, c.ScopeMachines = l.share(), slices.Clone(l.ScopeMachines)
		}
		c.Auth, c.Proxy, c.NoProxy = cmp.Or(c.Auth, l.Auth), cmp.Or(c.Proxy, l.Proxy), cmp.Or(c.NoProxy, l.NoProxy)
		c.Delivery = cmp.Or(c.Delivery, l.Delivery)
	}
	if key != nil {
		cred := key.credential
		c.KeySealed, c.KeyReferenceSealed, c.Credential = key.keySealed, key.referenceSealed, &cred
	}
	if headers := strings.TrimSpace(req.Headers); headers != "" {
		if c.HeadersSealed, err = s.SealKey(headers); err != nil {
			return err
		}
	}
	c.Share, c.Delivery = cmp.Or(c.Share, ShareAll), cmp.Or(c.Delivery, proto.DeliveryOnDemand)
	if err := checkChannel(c.View(caps), true); err != nil {
		return err
	}
	if err := checkStoredChannelProxy(c); err != nil {
		return err
	}
	if err := s.checkChannelRuns(c, r, caps, req.ReplaceLaunchers); err != nil {
		return err
	}

	c.Extension = &channelExtensionBinding{
		ExtensionID:     extID,
		ContributionID:  contribID,
		Mode:            proto.ChannelExtensionLive,
		SnapshotVersion: desc.Version,
		SnapshotHash:    extensionSpecHash(spec),
		SnapshotETag:    spec.ETag,
		LastSyncedAt:    now,
		HealthState:     proto.ChannelExtensionHealthLive,
	}

	r.point(now, "adopt", c.Name, removed, nil)
	r.owned = slices.DeleteFunc(r.owned, func(l StoredLauncher) bool { return slices.Contains(req.ReplaceLaunchers, l.Name) })
	r.catalog = slices.Clone(r.catalog)
	if idx >= 0 {
		r.catalog[idx] = c
	} else {
		r.catalog = append(r.catalog, c)
	}
	slices.SortFunc(r.catalog, func(a, b StoredChannel) int { return strings.Compare(a.Name, b.Name) })
	return s.storeChannelRecords(ctx, r)
}

// SyncExtensionChannel explicitly syncs one live extension-backed channel now.
// When the extension is unavailable or returns an invalid spec, the previous snapshot stays active and the channel
// transitions to cached_degraded rather than losing its configuration.
func (s *Component) SyncExtensionChannel(ctx context.Context, name string, revision *int64) (changed bool, health proto.ChannelExtensionHealthState, err error) {
	catalog, err := s.ReadChannelCatalog(ctx)
	if err != nil {
		return false, "", err
	}
	idx := slices.IndexFunc(catalog, func(c StoredChannel) bool { return c.Name == name })
	if idx < 0 {
		return false, "", errChannelNotFound
	}
	ext := catalog[idx].Extension
	if ext == nil || ext.Mode != proto.ChannelExtensionLive {
		return false, "", errChannelNotExtension
	}
	key := ext.ExtensionID.String() + "/" + ext.ContributionID.String()
	known := map[string]string{}
	if ext.SnapshotETag != "" {
		known[key] = ext.SnapshotETag
	}
	res, callErr := s.listExtensionModelChannels(ctx, assistantwire.PluginsModelChannelsParams{
		Extension:    ext.ExtensionID,
		Contribution: ext.ContributionID,
		Channel:      name,
		KnownETags:   known,
		IncludeSpecs: true,
	})
	var desc *assistantwire.ExtensionModelChannelDescriptor
	if callErr == nil {
		for i := range res.Channels {
			if res.Channels[i].Extension == ext.ExtensionID && (res.Channels[i].Contribution == "" || res.Channels[i].Contribution == ext.ContributionID) {
				desc = &res.Channels[i]
				break
			}
		}
	}
	return s.applyExtensionSyncResult(ctx, name, revision, desc, callErr)
}

// detachExtensionChannel converts an extension-backed channel to manual management while keeping all config, keys and aliases.
func (s *Component) detachExtensionChannel(ctx context.Context, name string, revision *int64) error {
	s.models.Mu.Lock()
	defer s.models.Mu.Unlock()
	r, err := s.readChannelRecords(ctx)
	if err != nil {
		return err
	}
	if revision != nil && *revision != r.state.Revision {
		return ErrChannelRevision
	}
	idx := slices.IndexFunc(r.catalog, func(c StoredChannel) bool { return c.Name == name })
	if idx < 0 {
		return errChannelNotFound
	}
	if r.catalog[idx].Extension == nil {
		return errChannelNotExtension
	}
	now := time.Now().UTC()
	c := r.catalog[idx]
	ext := cloneChannelExtensionBinding(c.Extension)
	ext.Mode = proto.ChannelExtensionDetached
	ext.HealthState = ""
	ext.DegradedReason = ""
	ext.DegradedSince = time.Time{}
	ext.LastError = ""
	c.Extension = ext
	c.Updated = now
	r.point(now, "detach", name, nil, nil)
	r.catalog = slices.Clone(r.catalog)
	r.catalog[idx] = c
	return s.storeChannelRecords(ctx, r)
}

// SyncExtensionChannels handles lifecycle or push change events from extmgr for all live channels bound to p.Extension.
func (s *Component) SyncExtensionChannels(ctx context.Context, p assistantwire.ModelsExtensionChannelsChangedParams) (buswire.None, error) {
	catalog, err := s.ReadChannelCatalog(ctx)
	if err != nil {
		return buswire.None{}, err
	}
	var targets []StoredChannel
	for _, c := range catalog {
		if c.Extension == nil || c.Extension.Mode != proto.ChannelExtensionLive || c.Extension.ExtensionID != p.Extension {
			continue
		}
		if p.Contribution != "" && c.Extension.ContributionID != p.Contribution {
			continue
		}
		targets = append(targets, c)
	}
	if len(targets) == 0 {
		return buswire.None{}, nil
	}

	// Offline/failure lifecycle events directly mark live channels cached_degraded without disturbing the running snapshot.
	if reason, degraded := degradedReasonFromEvent(p.Event); degraded {
		for _, t := range targets {
			if err := s.markChannelExtensionDegraded(ctx, t.Name, reason, p.Reason); err != nil {
				s.host.Logf("execution: mark channel %s degraded (%s): %v", t.Name, reason, err)
			}
		}
		return buswire.None{}, nil
	}

	known := map[string]string{}
	for _, t := range targets {
		if t.Extension.SnapshotETag != "" {
			known[t.Extension.ExtensionID.String()+"/"+t.Extension.ContributionID.String()] = t.Extension.SnapshotETag
		}
	}
	res, callErr := s.listExtensionModelChannels(ctx, assistantwire.PluginsModelChannelsParams{
		Extension:    p.Extension,
		Contribution: p.Contribution,
		KnownETags:   known,
		IncludeSpecs: true,
	})
	for _, t := range targets {
		var desc *assistantwire.ExtensionModelChannelDescriptor
		if callErr == nil {
			for i := range res.Channels {
				if res.Channels[i].Extension == t.Extension.ExtensionID &&
					(res.Channels[i].Contribution == "" || res.Channels[i].Contribution == t.Extension.ContributionID) {
					desc = &res.Channels[i]
					break
				}
			}
		}
		if _, _, err := s.applyExtensionSyncResult(ctx, t.Name, nil, desc, callErr); err != nil {
			s.host.Logf("execution: sync channel %s from extension %s: %v", t.Name, p.Extension, err)
		}
	}
	return buswire.None{}, nil
}

func (s *Component) markChannelExtensionDegraded(ctx context.Context, name string, reason proto.ChannelDegradedReason, detail string) error {
	s.models.Mu.Lock()
	defer s.models.Mu.Unlock()
	catalog, err := s.ReadChannelCatalog(ctx)
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(catalog, func(c StoredChannel) bool { return c.Name == name })
	if idx < 0 {
		return nil
	}
	c := catalog[idx]
	if c.Extension == nil || c.Extension.Mode != proto.ChannelExtensionLive {
		return nil
	}
	ext := cloneChannelExtensionBinding(c.Extension)
	now := time.Now().UTC()
	if ext.HealthState != proto.ChannelExtensionHealthCachedDegraded || ext.DegradedSince.IsZero() {
		ext.DegradedSince = now
	}
	ext.HealthState = proto.ChannelExtensionHealthCachedDegraded
	ext.DegradedReason = reason
	ext.LastError = sanitizeChannelSyncError(detail)
	c.Extension = ext
	catalog = slices.Clone(catalog)
	catalog[idx] = c
	return s.persistChannelCatalogMetadata(ctx, catalog)
}

func (s *Component) applyExtensionSyncResult(
	ctx context.Context,
	name string,
	revision *int64,
	desc *assistantwire.ExtensionModelChannelDescriptor,
	callErr error,
) (changed bool, health proto.ChannelExtensionHealthState, err error) {
	caps := s.RuntimeCaps(ctx)
	s.models.Mu.Lock()
	defer s.models.Mu.Unlock()
	r, err := s.readChannelRecords(ctx)
	if err != nil {
		return false, "", err
	}
	if revision != nil && *revision != r.state.Revision {
		return false, "", ErrChannelRevision
	}
	idx := slices.IndexFunc(r.catalog, func(c StoredChannel) bool { return c.Name == name })
	if idx < 0 {
		return false, "", errChannelNotFound
	}
	c := r.catalog[idx]
	if c.Extension == nil || c.Extension.Mode != proto.ChannelExtensionLive {
		return false, "", errChannelNotExtension
	}
	now := time.Now().UTC()
	degrade := func(reason proto.ChannelDegradedReason, detail string) (bool, proto.ChannelExtensionHealthState, error) {
		ext := cloneChannelExtensionBinding(c.Extension)
		if ext.HealthState != proto.ChannelExtensionHealthCachedDegraded || ext.DegradedSince.IsZero() {
			ext.DegradedSince = now
		}
		ext.HealthState = proto.ChannelExtensionHealthCachedDegraded
		ext.DegradedReason = reason
		ext.LastError = sanitizeChannelSyncError(detail)
		c.Extension = ext
		catalog := slices.Clone(r.catalog)
		catalog[idx] = c
		if perr := s.persistChannelCatalogMetadata(ctx, catalog); perr != nil {
			return false, "", perr
		}
		return false, proto.ChannelExtensionHealthCachedDegraded, nil
	}

	if callErr != nil {
		return degrade(proto.ChannelDegradedRPCTimeout, callErr.Error())
	}
	if desc == nil {
		return degrade(proto.ChannelDegradedExtensionRemoved, "extension contribution not found")
	}
	if desc.Availability == assistantwire.ExtensionChannelUnchanged {
		ext := cloneChannelExtensionBinding(c.Extension)
		ext.SnapshotVersion = cmp.Or(desc.Version, ext.SnapshotVersion)
		ext.LastSyncedAt = now
		ext.HealthState = proto.ChannelExtensionHealthLive
		ext.DegradedReason = ""
		ext.DegradedSince = time.Time{}
		ext.LastError = ""
		c.Extension = ext
		catalog := slices.Clone(r.catalog)
		catalog[idx] = c
		if perr := s.persistChannelCatalogMetadata(ctx, catalog); perr != nil {
			return false, "", perr
		}
		return false, proto.ChannelExtensionHealthLive, nil
	}
	if desc.Availability != assistantwire.ExtensionChannelAvailable || desc.Spec == nil {
		return degrade(degradedReasonFromAvailability(desc.Availability), cmp.Or(desc.Detail, string(desc.Availability)))
	}

	spec := normalizeExtensionSpec(*desc.Spec)
	if verr := validateExtensionChannelSpec(c.Name, spec); verr != nil {
		return degrade(proto.ChannelDegradedInvalidSpec, verr.Error())
	}
	nextHash := extensionSpecHash(spec)

	candidate := c.upgradeLegacy(caps)
	candidate.AliasNames = slices.Clone(candidate.AliasNames)
	mergeExtensionChannelSpec(&candidate, *desc, spec, false)
	if verr := checkChannel(candidate.View(caps), true); verr != nil {
		return degrade(proto.ChannelDegradedInvalidSpec, verr.Error())
	}
	if verr := checkStoredChannelProxy(candidate); verr != nil {
		return degrade(proto.ChannelDegradedInvalidSpec, verr.Error())
	}
	if verr := s.checkChannelRuns(candidate, r, caps, nil); verr != nil {
		return degrade(proto.ChannelDegradedInvalidSpec, verr.Error())
	}

	ext := cloneChannelExtensionBinding(c.Extension)
	ext.SnapshotVersion = cmp.Or(desc.Version, ext.SnapshotVersion)
	ext.SnapshotETag = spec.ETag
	ext.LastSyncedAt = now
	ext.HealthState = proto.ChannelExtensionHealthLive
	ext.DegradedReason = ""
	ext.DegradedSince = time.Time{}
	ext.LastError = ""

	if ext.SnapshotHash == nextHash {
		c.Extension = ext
		catalog := slices.Clone(r.catalog)
		catalog[idx] = c
		if perr := s.persistChannelCatalogMetadata(ctx, catalog); perr != nil {
			return false, "", perr
		}
		return false, proto.ChannelExtensionHealthLive, nil
	}

	ext.SnapshotHash = nextHash
	candidate.Extension = ext
	candidate.Updated = now
	r.point(now, "sync", candidate.Name, nil, nil)
	r.catalog = slices.Clone(r.catalog)
	r.catalog[idx] = candidate
	if serr := s.storeChannelRecords(ctx, r); serr != nil {
		return false, "", serr
	}
	return true, proto.ChannelExtensionHealthLive, nil
}
