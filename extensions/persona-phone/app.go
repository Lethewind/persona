package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	connectorID    = "personaphone"
	pageUI         = "persona-phone"
	deviceCacheTTL = 2 * time.Second
)

const (
	deviceStateReady        = "ready"
	deviceStateOffline      = "offline"
	deviceStateDisabled     = "control_disabled"
	deviceStateA11yDisabled = "accessibility_disabled"
	deviceStateLocked       = "locked"
	deviceStateNotReady     = "not_ready"
)

type deviceEntry struct {
	id              string
	credentialID    string
	index           int
	name            string
	manufacturer    string
	model           string
	platform        string
	androidRelease  string
	androidSDK      int
	appVersion      string
	online          bool
	enabled         bool
	ready           bool
	primary         bool
	defaultDev      bool
	protocolVersion int
	capabilities    []string
	permissions     *permissionStatus
	safetyPolicy    *safetyPolicy
	runtime         *deviceState
	connectedSince  string
	lastSeen        string
}

func (d deviceEntry) isDefault() bool {
	return d.defaultDev
}

func (d deviceEntry) stateCode() string {
	switch {
	case !d.online:
		return deviceStateOffline
	case !d.enabled:
		return deviceStateDisabled
	case d.permissions != nil && !d.permissions.Accessibility:
		return deviceStateA11yDisabled
	case d.runtime != nil && (d.runtime.DeviceLocked || d.runtime.KeyguardShowing):
		return deviceStateLocked
	case d.ready:
		return deviceStateReady
	default:
		return deviceStateNotReady
	}
}

func (d deviceEntry) controlReady() bool {
	return d.online && d.enabled && (d.permissions == nil || d.permissions.Accessibility)
}

func (d deviceEntry) hardwareSummary() string {
	var parts []string
	if d.model != "" {
		parts = append(parts, d.model)
	}
	if d.androidRelease != "" {
		if d.androidSDK > 0 {
			parts = append(parts, fmt.Sprintf("Android %s (SDK %d)", d.androidRelease, d.androidSDK))
		} else {
			parts = append(parts, "Android "+d.androidRelease)
		}
	}
	if d.appVersion != "" {
		parts = append(parts, "v"+strings.TrimPrefix(d.appVersion, "v"))
	}
	if len(parts) == 0 {
		return d.id
	}
	return strings.Join(parts, " · ")
}

func (d deviceEntry) identitySummary() string {
	hw := d.hardwareSummary()
	if d.id == "" || hw == d.id {
		return hw
	}
	return fmt.Sprintf("%s · ID: %s", hw, d.id)
}

func (d deviceEntry) label() string {
	tags := []string{fmt.Sprintf("#%d", d.index)}
	if d.defaultDev {
		tags = append(tags, "default")
	}
	if d.primary {
		tags = append(tags, "primary")
	}
	return fmt.Sprintf("%s (%s)", d.name, strings.Join(tags, ", "))
}

func (d deviceEntry) confirmLabel() string {
	var parts []string
	if d.defaultDev {
		parts = append(parts, "default")
	} else {
		parts = append(parts, fmt.Sprintf("#%d", d.index))
	}
	if d.model != "" && !strings.Contains(strings.ToLower(d.name), strings.ToLower(d.model)) {
		parts = append(parts, d.model)
	}
	if d.androidRelease != "" {
		parts = append(parts, "Android "+d.androidRelease)
	}
	if d.safetyPolicy != nil {
		otp := "OFF"
		if d.safetyPolicy.AllowNotificationOtpAutoLogin {
			otp = "ON"
		}
		pay := "OFF"
		if d.safetyPolicy.BlockRealPayment {
			pay = "ON"
		}
		parts = append(parts, fmt.Sprintf("OTP=%s, PayGate=%s", otp, pay))
	}
	return fmt.Sprintf("%s (%s)", d.name, strings.Join(parts, ", "))
}

type deviceHealth struct {
	lastOK  time.Time
	lastErr error
}

type app struct {
	mu               sync.RWMutex
	defaultWait      int
	defaultMaxSteps  int
	skipConfirmation bool
	preferredModels  []string
	defaultDevice    string
	dataDir          string
	hub              hubClient
	bridge           *phoneControlBridge
	prefs            *prefsStore
	receipts         *writeStore
	runner           *hubRunner
	health           map[string]deviceHealth
	cachedRaw        []wire.DeviceRelayDevice
	cachedAt         time.Time
	cacheTTL         time.Duration
}

type appConfig struct {
	defaultWait      int
	defaultMaxSteps  int
	skipConfirmation bool
	preferredModels  []string
	defaultDevice    string
	dataDir          string
	hub              hubClient
	bridge           *phoneControlBridge
	prefs            *prefsStore
	receipts         *writeStore
	runner           *hubRunner
	health           map[string]deviceHealth
}

func newApp() *app {
	return &app{
		defaultWait:     defaultWaitSeconds,
		defaultMaxSteps: defaultMaxSteps,
		prefs:           newPrefsStore(""),
		receipts:        newWriteStore(""),
		runner:          newHubRunner(),
		health:          map[string]deviceHealth{},
		cacheTTL:        deviceCacheTTL,
	}
}

func (a *app) snapshot() appConfig {
	a.mu.RLock()
	defer a.mu.RUnlock()
	wait := a.defaultWait
	if wait < minWaitSeconds || wait > maxWaitSeconds {
		wait = defaultWaitSeconds
	}
	maxSteps := a.defaultMaxSteps
	if maxSteps < minConfigMaxSteps || maxSteps > maxConfigMaxSteps {
		maxSteps = defaultMaxSteps
	}
	healthCopy := make(map[string]deviceHealth, len(a.health))
	for k, v := range a.health {
		healthCopy[k] = v
	}
	return appConfig{
		defaultWait:      wait,
		defaultMaxSteps:  maxSteps,
		skipConfirmation: a.skipConfirmation,
		preferredModels:  slices.Clone(a.preferredModels),
		defaultDevice:    a.defaultDevice,
		dataDir:          a.dataDir,
		hub:              a.hub,
		bridge:           a.bridge,
		prefs:            a.prefs,
		receipts:         a.receipts,
		runner:           a.runner,
		health:           healthCopy,
	}
}

func (a *app) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	var hc hubClient
	if hub != nil {
		hc = hub
	}
	return a.initWithHub(ctx, in, hc)
}

func (a *app) initWithHub(_ context.Context, in *ext.Init, hub hubClient) (map[string]any, error) {
	var cfg struct {
		DefaultDevice       string `json:"default_device"`
		DefaultWaitSeconds  int    `json:"default_wait_seconds"`
		DefaultMaxSteps     int    `json:"default_max_steps"`
		RequireConfirmation *bool  `json:"require_confirmation"`
		PreferredModels     string `json:"preferred_models"`
		HandoverTimeoutS    int    `json:"handover_timeout_s"`
	}
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	wait := cfg.DefaultWaitSeconds
	if wait == 0 {
		wait = defaultWaitSeconds
	}
	if wait < minWaitSeconds || wait > maxWaitSeconds {
		return nil, fmt.Errorf("default_wait_seconds must be between %d and %d", minWaitSeconds, maxWaitSeconds)
	}
	maxStepsCfg := cfg.DefaultMaxSteps
	if maxStepsCfg == 0 {
		maxStepsCfg = defaultMaxSteps
	}
	if maxStepsCfg < minConfigMaxSteps || maxStepsCfg > maxConfigMaxSteps {
		return nil, fmt.Errorf("default_max_steps must be between %d and %d", minConfigMaxSteps, maxConfigMaxSteps)
	}
	skipConfirmation := cfg.RequireConfirmation != nil && !*cfg.RequireConfirmation
	defaultDevice, err := validDeviceSelector(cfg.DefaultDevice)
	if err != nil {
		return nil, fmt.Errorf("default_device: %w", err)
	}
	preferredModels := parsePreferredModels(cfg.PreferredModels)
	handoverTimeoutS := cfg.HandoverTimeoutS
	if handoverTimeoutS == 0 {
		handoverTimeoutS = int(hubDefaultHandoverTimeout.Seconds())
	}
	if handoverTimeoutS < 60 || handoverTimeoutS > 900 {
		return nil, fmt.Errorf("handover_timeout_s must be between 60 and 900")
	}

	dataDir := in.Info().DataDir
	store, err := openWriteStore(dataDir)
	if err != nil {
		return nil, err
	}
	prefs, err := openPrefsStore(dataDir)
	if err != nil {
		return nil, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.defaultWait = wait
	a.defaultMaxSteps = maxStepsCfg
	a.skipConfirmation = skipConfirmation
	a.preferredModels = preferredModels
	a.defaultDevice = defaultDevice
	a.dataDir = dataDir
	a.hub = hub
	a.bridge = newPhoneControlBridge(hub)
	a.prefs = prefs
	a.receipts = store
	if a.runner == nil {
		a.runner = newHubRunner()
	}
	a.runner.setDefaultMaxSteps(maxStepsCfg)
	a.runner.setPreferredModels(preferredModels)
	a.runner.setHandoverTimeout(time.Duration(handoverTimeoutS) * time.Second)
	a.runner.setLocale(in.Hub.Locale)
	a.health = map[string]deviceHealth{}
	a.cachedRaw = nil
	a.cachedAt = time.Time{}
	if a.cacheTTL <= 0 {
		a.cacheTTL = deviceCacheTTL
	}
	return manifestContributes(), nil
}

func manifestContributes() map[string]any {
	var parsed struct {
		Contributes map[string]any `json:"contributes"`
	}
	if err := json.Unmarshal(manifest, &parsed); err != nil || len(parsed.Contributes) == 0 {
		return nil
	}
	return parsed.Contributes
}

func (a *app) invalidateDeviceCache() {
	a.mu.Lock()
	a.cachedAt = time.Time{}
	a.mu.Unlock()
}

func (a *app) recordDevice(deviceID string, err error) {
	if deviceID == "" {
		return
	}
	a.mu.Lock()
	if a.health == nil {
		a.health = map[string]deviceHealth{}
	}
	h := a.health[deviceID]
	if err == nil {
		h.lastOK = time.Now().UTC()
		h.lastErr = nil
	} else {
		h.lastErr = err
		if errors.Is(err, errDeviceDisconnected) ||
			errors.Is(err, errDeviceOffline) ||
			errors.Is(err, errControlDisabled) ||
			errors.Is(err, errDeviceNotFound) ||
			errors.Is(err, errAccessibilityOffline) {
			a.cachedAt = time.Time{}
		}
	}
	a.health[deviceID] = h
	a.mu.Unlock()
}

func effectiveDefaultSelector(cfgDefault, prefsDefault string) string {
	if s := strings.TrimSpace(cfgDefault); s != "" {
		return s
	}
	return strings.TrimSpace(prefsDefault)
}

func (a *app) effectiveDefaultSelector() string {
	a.mu.RLock()
	cfgDefault := a.defaultDevice
	prefs := a.prefs
	a.mu.RUnlock()
	prefsDefault := ""
	if prefs != nil {
		prefsDefault = prefs.DefaultDeviceID()
	}
	return effectiveDefaultSelector(cfgDefault, prefsDefault)
}

func (a *app) discoverDevices(ctx context.Context, forceRefresh bool) ([]deviceEntry, error) {
	a.mu.RLock()
	bridge := a.bridge
	cfgDefault := a.defaultDevice
	prefs := a.prefs
	ttl := a.cacheTTL
	cachedRaw := slices.Clone(a.cachedRaw)
	cachedAt := a.cachedAt
	a.mu.RUnlock()

	if bridge == nil {
		return nil, errUnavailable
	}
	prefsDefault := ""
	if prefs != nil {
		prefsDefault = prefs.DefaultDeviceID()
	}
	defaultSel := effectiveDefaultSelector(cfgDefault, prefsDefault)

	if !forceRefresh && !cachedAt.IsZero() && ttl > 0 && time.Since(cachedAt) < ttl {
		return buildDiscoveredDevices(cachedRaw, defaultSel), nil
	}

	rawDevices, err := bridge.ListDevices(ctx)
	if err != nil {
		return nil, err
	}

	a.mu.Lock()
	a.cachedRaw = slices.Clone(rawDevices)
	a.cachedAt = time.Now()
	a.mu.Unlock()

	return buildDiscoveredDevices(rawDevices, defaultSel), nil
}

func parsePhoneControlMeta(raw json.RawMessage) phoneControlMeta {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '{' {
		return phoneControlMeta{}
	}
	var m phoneControlMeta
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return phoneControlMeta{}
	}
	return m
}

func formatRelayTimestamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func buildDiscoveredDevices(raw []wire.DeviceRelayDevice, defaultDeviceID string) []deviceEntry {
	if len(raw) == 0 {
		return []deviceEntry{}
	}
	seen := make(map[string]bool, len(raw))
	out := make([]deviceEntry, 0, len(raw))
	for _, d := range raw {
		if strings.TrimSpace(d.Channel) != phoneControlChannel {
			continue
		}
		id := strings.TrimSpace(string(d.DeviceID))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		meta := parsePhoneControlMeta(json.RawMessage(d.Meta))
		name := strings.TrimSpace(d.Name)
		if name == "" {
			name = strings.TrimSpace(meta.Model)
		}
		if name == "" {
			name = id
		}
		enabled := true
		if meta.Enabled != nil {
			enabled = *meta.Enabled
		}
		entry := deviceEntry{
			id:              id,
			credentialID:    strings.TrimSpace(string(d.CredentialID)),
			index:           len(out) + 1,
			name:            name,
			manufacturer:    strings.TrimSpace(meta.Manufacturer),
			model:           strings.TrimSpace(meta.Model),
			platform:        strings.TrimSpace(d.Platform),
			androidRelease:  strings.TrimSpace(meta.AndroidRelease),
			androidSDK:      meta.AndroidSDK,
			appVersion:      strings.TrimSpace(d.AppVersion),
			online:          d.Online,
			enabled:         enabled,
			ready:           meta.Ready,
			primary:         d.Primary,
			protocolVersion: d.ProtocolVersion,
			capabilities:    slices.Clone(meta.Capabilities),
			connectedSince:  formatRelayTimestamp(d.ConnectedSince),
			lastSeen:        formatRelayTimestamp(d.LastSeen),
		}
		if meta.Permissions != nil {
			p := *meta.Permissions
			entry.permissions = &p
		}
		if meta.SafetyPolicy != nil {
			sp := *meta.SafetyPolicy
			entry.safetyPolicy = &sp
		}
		if meta.Runtime != nil {
			rt := *meta.Runtime
			entry.runtime = &rt
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return out
	}

	if defaultIdx := matchConfiguredDefaultIndex(out, defaultDeviceID); defaultIdx >= 0 && defaultIdx < len(out) {
		out[defaultIdx].defaultDev = true
		if defaultIdx > 0 {
			chosen := out[defaultIdx]
			copy(out[1:defaultIdx+1], out[0:defaultIdx])
			out[0] = chosen
			for i := range out {
				out[i].index = i + 1
			}
		}
	}
	return out
}

func matchConfiguredDefaultIndex(devices []deviceEntry, rawSelector string) int {
	sel := strings.TrimSpace(rawSelector)
	if sel == "" || len(devices) == 0 {
		return -1
	}
	for i, d := range devices {
		if d.id == sel || strings.EqualFold(d.id, sel) || (d.credentialID != "" && strings.EqualFold(d.credentialID, sel)) {
			return i
		}
	}
	exactIdx := -1
	for i, d := range devices {
		if strings.EqualFold(d.name, sel) || (d.model != "" && strings.EqualFold(d.model, sel)) {
			if exactIdx >= 0 {
				exactIdx = -2
				break
			}
			exactIdx = i
		}
	}
	if exactIdx >= 0 {
		return exactIdx
	}
	lowerSel := strings.ToLower(sel)
	subIdx := -1
	for i, d := range devices {
		if strings.Contains(strings.ToLower(d.name), lowerSel) ||
			(d.model != "" && strings.Contains(strings.ToLower(d.model), lowerSel)) {
			if subIdx >= 0 {
				subIdx = -2
				break
			}
			subIdx = i
		}
	}
	if subIdx >= 0 {
		return subIdx
	}
	return -1
}

func pickAutoDefaultIndex(devices []deviceEntry) int {
	for i, d := range devices {
		if d.primary && d.online && d.enabled && d.ready {
			return i
		}
	}
	for i, d := range devices {
		if d.primary && d.online && d.enabled {
			return i
		}
	}
	for i, d := range devices {
		if d.online && d.enabled && d.ready {
			return i
		}
	}
	for i, d := range devices {
		if d.online && d.enabled {
			return i
		}
	}
	return 0
}

func defaultDeviceFromList(devices []deviceEntry) (deviceEntry, bool) {
	for _, d := range devices {
		if d.defaultDev {
			return d, true
		}
	}
	if len(devices) > 0 {
		return devices[pickAutoDefaultIndex(devices)], true
	}
	return deviceEntry{}, false
}

func deviceByIDFromList(devices []deviceEntry, id string) (deviceEntry, bool) {
	for _, d := range devices {
		if d.id == id || (d.credentialID != "" && d.credentialID == id) {
			return d, true
		}
	}
	return deviceEntry{}, false
}

func hasDuplicateDeviceName(devices []deviceEntry, name string) bool {
	if strings.TrimSpace(name) == "" {
		return false
	}
	count := 0
	for _, d := range devices {
		if strings.EqualFold(d.name, name) {
			count++
			if count > 1 {
				return true
			}
		}
	}
	return false
}

func availableDevicesSummary(devices []deviceEntry) string {
	if len(devices) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(devices))
	for _, d := range devices {
		s := d.label()
		if d.model != "" && !strings.Contains(strings.ToLower(d.name), strings.ToLower(d.model)) {
			s += " [" + d.model + "]"
		}
		if code := d.stateCode(); code != deviceStateReady {
			s += " [" + code + "]"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", ")
}

// resolveDeviceFromList matches a selector strictly against discovered online devices.
// Explicitly named devices NEVER silently fall back to another phone when offline.
func resolveDeviceFromList(devices []deviceEntry, rawSelector string) (deviceEntry, error) {
	sel, err := validDeviceSelector(rawSelector)
	if err != nil {
		return deviceEntry{}, err
	}
	if len(devices) == 0 {
		return deviceEntry{}, errNoDevices
	}
	if sel == "" || strings.EqualFold(sel, "default") {
		if def, ok := defaultDeviceFromList(devices); ok {
			return def, nil
		}
		return deviceEntry{}, errNoDevices
	}
	if strings.EqualFold(sel, "primary") {
		for _, d := range devices {
			if d.primary {
				return d, nil
			}
		}
		if def, ok := defaultDeviceFromList(devices); ok {
			return def, nil
		}
		return deviceEntry{}, errNoDevices
	}

	// 1. Exact device_id / credential_id match
	for _, d := range devices {
		if d.id == sel || strings.EqualFold(d.id, sel) || (d.credentialID != "" && strings.EqualFold(d.credentialID, sel)) {
			return d, nil
		}
	}

	// 2. Exact case-insensitive name or model match
	var exactMatches []deviceEntry
	for _, d := range devices {
		if strings.EqualFold(d.name, sel) || (d.model != "" && strings.EqualFold(d.model, sel)) {
			exactMatches = append(exactMatches, d)
		}
	}
	if len(exactMatches) == 1 {
		return exactMatches[0], nil
	}
	if len(exactMatches) > 1 {
		return deviceEntry{}, ambiguousDeviceError(sel, exactMatches, devices)
	}

	// 3. 1-based device index
	if n, err := strconv.Atoi(sel); err == nil && n >= 1 && n <= len(devices) {
		return devices[n-1], nil
	}

	// 4. Unique case-insensitive substring match against name or model (e.g. "Alpha", "Beta")
	lowerSel := strings.ToLower(sel)
	var subMatches []deviceEntry
	for _, d := range devices {
		if strings.Contains(strings.ToLower(d.name), lowerSel) ||
			(d.model != "" && strings.Contains(strings.ToLower(d.model), lowerSel)) {
			subMatches = append(subMatches, d)
		}
	}
	if len(subMatches) == 1 {
		return subMatches[0], nil
	}
	if len(subMatches) > 1 {
		return deviceEntry{}, ambiguousDeviceError(sel, subMatches, devices)
	}

	return deviceEntry{}, fmt.Errorf(
		"%w: %q is not among online Persona Android phones; online devices: %s (match by device_id, name, model, default, or 1-based index 1..%d)",
		errDeviceNotFound, sel, availableDevicesSummary(devices), len(devices),
	)
}

func ambiguousDeviceError(sel string, matches, all []deviceEntry) error {
	labels := make([]string, 0, len(matches))
	for _, m := range matches {
		labels = append(labels, fmt.Sprintf("%s [#%d, %s]", m.name, m.index, m.id))
	}
	return fmt.Errorf(
		"%w: ambiguous device %q matches multiple devices (%s); specify device_id or 1-based index (1..%d). Online devices: %s",
		errInvalidArgument, sel, strings.Join(labels, ", "), len(all), availableDevicesSummary(all),
	)
}

const (
	routeSourceExplicit      = "explicit"
	routeSourceOrigin        = "origin"
	routeSourceDefaultDevice = "default_device"
	routeSourceOnlineFirst   = "online_first"
)

type deviceResolution struct {
	device              deviceEntry
	source              string
	defaultFallbackNote string
}

func deviceUsableForRouting(d deviceEntry, requireControllable bool) bool {
	if !d.online || !d.enabled {
		return false
	}
	if requireControllable && d.permissions != nil && !d.permissions.Accessibility {
		return false
	}
	return true
}

func pickOnlineFallbackIndex(devices []deviceEntry, requireControllable bool) int {
	if requireControllable {
		for i, d := range devices {
			if d.primary && deviceUsableForRouting(d, true) && d.ready {
				return i
			}
		}
		for i, d := range devices {
			if d.primary && deviceUsableForRouting(d, true) {
				return i
			}
		}
		for i, d := range devices {
			if deviceUsableForRouting(d, true) && d.ready {
				return i
			}
		}
		for i, d := range devices {
			if deviceUsableForRouting(d, true) {
				return i
			}
		}
	}
	return pickAutoDefaultIndex(devices)
}

// resolveDeviceSelection applies the unified 4-level device selection priority:
//  1. Explicit device selector (never falls back to another phone when unmatched)
//  2. Originating online controllable Android device (from call_context / RPC origin_device_id)
//  3. Configured default_device (exact device_id/credential_id or case-insensitive name/model match)
//  4. First ready online device in stable order
func resolveDeviceSelection(ctx context.Context, devices []deviceEntry, rawSelector, defaultSelector string, requireControllable bool) (deviceResolution, error) {
	sel, err := validDeviceSelector(rawSelector)
	if err != nil {
		return deviceResolution{}, err
	}
	if len(devices) == 0 {
		return deviceResolution{}, errNoDevices
	}

	// Priority 1: Explicit device selector
	if sel != "" && !strings.EqualFold(sel, "default") {
		dev, err := resolveDeviceFromList(devices, sel)
		if err != nil {
			return deviceResolution{}, err
		}
		return deviceResolution{device: dev, source: routeSourceExplicit}, nil
	}

	// Priority 2: Originating online controllable Android device (only when device is omitted)
	if sel == "" {
		if originID := originDeviceIDFrom(ctx); originID != "" {
			for _, d := range devices {
				if strings.EqualFold(d.id, originID) || (d.credentialID != "" && strings.EqualFold(d.credentialID, originID)) {
					if deviceUsableForRouting(d, requireControllable) {
						return deviceResolution{device: d, source: routeSourceOrigin}, nil
					}
					break
				}
			}
		}
	}

	// Priority 3: Configured default_device
	var fallbackPrefix string
	cfgDef := strings.TrimSpace(defaultSelector)
	if cfgDef != "" {
		if idx := matchConfiguredDefaultIndex(devices, cfgDef); idx >= 0 {
			d := devices[idx]
			if deviceUsableForRouting(d, requireControllable) {
				return deviceResolution{device: d, source: routeSourceDefaultDevice}, nil
			}
			fallbackPrefix = fmt.Sprintf("configured default_device %q (%s, %s) is currently %s", cfgDef, d.name, d.id, d.stateCode())
		} else {
			fallbackPrefix = fmt.Sprintf("configured default_device %q is currently offline/not connected", cfgDef)
		}
	}

	// Priority 4: First ready online device in stable order
	chosen := devices[pickOnlineFallbackIndex(devices, requireControllable)]
	note := ""
	if fallbackPrefix != "" {
		note = fmt.Sprintf("%s; fell back to online device %s (%s)", fallbackPrefix, chosen.name, chosen.id)
	}
	return deviceResolution{
		device:              chosen,
		source:              routeSourceOnlineFirst,
		defaultFallbackNote: note,
	}, nil
}

func (a *app) resolveDeviceWithMeta(ctx context.Context, rawSelector string, forceRefresh, requireControllable bool) (deviceResolution, []deviceEntry, error) {
	devices, err := a.discoverDevices(ctx, forceRefresh)
	if err != nil {
		return deviceResolution{}, nil, err
	}
	res, err := resolveDeviceSelection(ctx, devices, rawSelector, a.effectiveDefaultSelector(), requireControllable)
	if err != nil {
		return deviceResolution{}, devices, err
	}
	return res, devices, nil
}

func (a *app) resolveDevice(ctx context.Context, rawSelector string, forceRefresh bool) (deviceEntry, []deviceEntry, error) {
	res, devices, err := a.resolveDeviceWithMeta(ctx, rawSelector, forceRefresh, false)
	if err != nil {
		return deviceEntry{}, devices, err
	}
	return res.device, devices, nil
}

func (a *app) resolveControllableDeviceWithMeta(ctx context.Context, rawSelector string) (deviceResolution, error) {
	res, _, err := a.resolveDeviceWithMeta(ctx, rawSelector, false, true)
	if err != nil {
		return deviceResolution{}, err
	}
	dev := res.device
	if !dev.online {
		return deviceResolution{}, fmt.Errorf("%w: device %s is offline", errDeviceOffline, dev.label())
	}
	if !dev.enabled {
		return deviceResolution{}, fmt.Errorf(
			"%w: device %s has remote screen control turned off; enable it in Persona App › Settings › Connectors › This Phone",
			errControlDisabled, dev.label(),
		)
	}
	if dev.permissions != nil && !dev.permissions.Accessibility {
		return deviceResolution{}, fmt.Errorf(
			"%w: device %s requires Accessibility Service to be enabled in Android settings",
			errAccessibilityOffline, dev.label(),
		)
	}
	return res, nil
}

func (a *app) resolveControllableDevice(ctx context.Context, rawSelector string) (deviceEntry, error) {
	res, err := a.resolveControllableDeviceWithMeta(ctx, rawSelector)
	if err != nil {
		return deviceEntry{}, err
	}
	return res.device, nil
}

func (a *app) setDefaultDevice(ctx context.Context, id string) (deviceEntry, error) {
	devices, err := a.discoverDevices(ctx, true)
	if err != nil {
		return deviceEntry{}, err
	}
	dev, ok := deviceByIDFromList(devices, id)
	if !ok {
		return deviceEntry{}, fmt.Errorf("%w: %q", errDeviceNotFound, id)
	}
	st := a.snapshot()
	if st.prefs != nil {
		if err := st.prefs.SetDefaultDeviceID(dev.id); err != nil {
			return deviceEntry{}, err
		}
	}
	a.mu.Lock()
	a.defaultDevice = dev.id
	a.cachedAt = time.Time{}
	a.mu.Unlock()
	dev.defaultDev = true
	if st.hub != nil {
		_ = st.hub.Invalidate(pageUI)
	}
	return dev, nil
}

func summarizeNotReadyDevices(devices []deviceEntry) (shortLabel string, detail string) {
	var (
		a11yOff    bool
		locked     bool
		overlayOff bool
		notifOff   bool
	)
	for _, d := range devices {
		if !d.online || !d.enabled {
			continue
		}
		if d.permissions != nil {
			if !d.permissions.Accessibility {
				a11yOff = true
			}
			if !d.permissions.Overlay {
				overlayOff = true
			}
			if !d.permissions.NotificationListener {
				notifOff = true
			}
		}
		if d.runtime != nil && (d.runtime.DeviceLocked || d.runtime.KeyguardShowing) {
			locked = true
		}
	}
	var parts []string
	if a11yOff {
		parts = append(parts, "无障碍未开启")
	}
	if locked {
		parts = append(parts, "手机已锁屏")
	}
	if overlayOff {
		parts = append(parts, "悬浮窗未授权")
	}
	if notifOff {
		parts = append(parts, "通知验证码权限未授权")
	}
	switch {
	case a11yOff:
		shortLabel = "权限/无障碍未就绪"
	case locked:
		shortLabel = "手机已锁屏/未就绪"
	default:
		shortLabel = "权限/状态未就绪"
	}
	if len(parts) == 0 {
		detail = "手机端尚未报告就绪状态"
	} else {
		detail = strings.Join(parts, "、")
	}
	return shortLabel, detail
}

func (a *app) status(ctx context.Context) map[string]any {
	statusCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	devices, err := a.discoverDevices(statusCtx, false)
	if err != nil {
		state := wire.ConnectorStateError
		guide := []string{
			"在「设置 › 扩展 › Persona 手机操控 › 手机操控控制台」刷新在线手机并测试连通。",
		}
		out := map[string]any{
			"state":   state,
			"account": "Persona 手机操控",
			"error":   clipText(err.Error(), 200),
			"guide":   guide,
		}
		if errors.Is(err, errPermissionDenied) {
			out["state"] = wire.ConnectorStateNoPermission
			out["missing_scopes"] = []string{"device.relay:phone_control"}
			out["guide"] = []string{
				"请在「设置 › 扩展 › Persona 手机操控」中批准 device.relay:phone_control 与 models 权限。",
			}
		}
		return out
	}

	if len(devices) == 0 {
		return map[string]any{
			"state":   wire.ConnectorStateOk,
			"account": "Persona 手机操控 · 暂无在线手机（暂离线/待连接）",
			"via":     "Hub 加密中继 · 当前 0 台在线",
			"guide": []string{
				"当前暂无在线安卓手机（可能息屏切网短暂离线，或手机端尚未开启远程操控开关）；只读诊断与历史任务工具仍可正常调用。",
				"在对应安卓手机的 Persona App 进入「设置 › 连接器 › 这台手机」，确认已联网并开启「远程屏幕操控」及无障碍权限。",
				"在「设置 › 扩展 › Persona 手机操控 › 手机操控控制台」管理在线手机、切换默认设备与测试连通。",
			},
		}
	}

	var (
		onlineCount  int
		readyCount   int
		enabledCount int
		names        []string
	)
	for _, d := range devices {
		names = append(names, d.name)
		if d.online {
			onlineCount++
			if d.enabled {
				enabledCount++
				if d.stateCode() == deviceStateReady {
					readyCount++
				}
			}
		}
	}

	var account string
	if len(devices) == 1 {
		d := devices[0]
		if d.model != "" && !strings.Contains(strings.ToLower(d.name), strings.ToLower(d.model)) {
			account = fmt.Sprintf("Persona Phone · %s (%s)", d.name, d.model)
		} else {
			account = fmt.Sprintf("Persona Phone · %s", d.name)
		}
	} else {
		account = fmt.Sprintf("Persona Phone (%s)", clipText(strings.Join(names, ", "), 120))
	}

	if onlineCount == 0 {
		return map[string]any{
			"state":   wire.ConnectorStateOk,
			"account": fmt.Sprintf("%s · 暂离线（0/%d 在线）", account, len(devices)),
			"via":     "Hub 加密中继 · 手机暂离线",
			"guide": []string{
				"已发现手机记录但当前均暂离线（可能息屏切网或 App 未在后台运行）；只读诊断与历史任务工具仍可正常调用。",
				"请检查手机网络并打开 Persona App，或在「设置 › 连接器 › 这台手机」检查连接状态。",
				"在「设置 › 扩展 › Persona 手机操控 › 手机操控控制台」刷新在线手机并测试连通。",
			},
		}
	}

	if enabledCount == 0 {
		return map[string]any{
			"state":   wire.ConnectorStateOk,
			"account": fmt.Sprintf("%s · 远程操控开关未开启", account),
			"via":     "Hub 加密中继 · 远程操控开关关闭",
			"guide": []string{
				"手机已在线连接 Hub，但手机端「远程屏幕操控」总开关处于关闭状态；只读诊断与历史任务工具仍可正常调用。",
				"在对应安卓手机的 Persona App 进入「设置 › 连接器 › 这台手机」，先开启「远程屏幕操控」总开关。",
				"在「设置 › 扩展 › Persona 手机操控 › 手机操控控制台」查看在线手机与测试连通。",
			},
		}
	}

	st := a.snapshot()
	var (
		latestOK      time.Time
		healthyCount  int
		firstErr      error
		firstErrLabel string
	)
	for _, d := range devices {
		if !d.online || !d.enabled {
			continue
		}
		h := st.health[d.id]
		if h.lastOK.After(latestOK) {
			latestOK = h.lastOK
		}
		if h.lastErr == nil {
			healthyCount++
		} else if firstErr == nil {
			firstErr = h.lastErr
			firstErrLabel = d.label()
		}
	}

	out := map[string]any{"state": wire.ConnectorStateOk, "account": account}
	if !latestOK.IsZero() {
		out["last_sync"] = latestOK
	}
	if readyCount == 0 {
		shortLabel, detail := summarizeNotReadyDevices(devices)
		out["account"] = fmt.Sprintf("%s · %s", account, shortLabel)
		out["via"] = "Hub 加密中继 · 手机未就绪"
		out["guide"] = []string{
			fmt.Sprintf("手机已在线但尚未就绪（%s）；可调用 personaphone_doctor 查看具体缺项。", detail),
			"在对应安卓手机的「设置 › 连接器 › 这台手机」检查无障碍、悬浮窗与通知权限，并解锁手机屏幕。",
			"在「设置 › 扩展 › Persona 手机操控 › 手机操控控制台」点击「测试连通（Doctor）」验证。",
		}
		return out
	}
	if healthyCount == 0 && firstErr != nil {
		msg := firstErr.Error()
		if len(devices) > 1 && firstErrLabel != "" {
			msg = firstErrLabel + ": " + msg
		}
		switch {
		case errors.Is(firstErr, errPermissionDenied):
			out["state"] = wire.ConnectorStateNoPermission
			out["error"] = clipText(msg, 200)
			out["missing_scopes"] = []string{"device.relay:phone_control"}
			out["guide"] = []string{
				"请在「设置 › 扩展 › Persona 手机操控」中批准 device.relay:phone_control 与 models 权限。",
			}
		case errors.Is(firstErr, errRateLimited):
			out["state"] = wire.ConnectorStateRateLimited
			out["error"] = clipText(msg, 200)
		default:
			// Keep state=ok for transient per-device probe errors so diagnostics (doctor/list_devices)
			// and task history queries are never locked out by Hub's connector gate.
			out["account"] = fmt.Sprintf("%s · 最近探测异常（可用 Doctor 复测）", account)
			out["via"] = "Hub 加密中继 · 最近探测异常"
			out["guide"] = []string{
				"最近一次手机探测失败：" + clipText(msg, 180),
				"可调用 personaphone_doctor 复测，或在「设置 › 扩展 › Persona 手机操控 › 手机操控控制台」刷新状态。",
			}
		}
	}
	if defSel := a.effectiveDefaultSelector(); defSel != "" && matchConfiguredDefaultIndex(devices, defSel) < 0 {
		notice := fmt.Sprintf("已配置的默认操控设备「%s」当前离线，未指定 device 时将自动回退至在线首位设备。", defSel)
		if existing, ok := out["guide"].([]string); ok {
			out["guide"] = append(existing, notice)
		} else {
			out["guide"] = []string{notice}
		}
	}
	return out
}

type originConversationIDKey struct{}
type originDeviceIDKey struct{}

func withOriginDeviceID(ctx context.Context, id string) context.Context {
	id = strings.TrimSpace(id)
	if id == "" || !validDeviceID(id) {
		return ctx
	}
	return context.WithValue(ctx, originDeviceIDKey{}, id)
}

func originDeviceIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(originDeviceIDKey{}).(string)
	return strings.TrimSpace(v)
}

type connectorCallContext struct {
	OriginDeviceID string `json:"origin_device_id,omitempty"`
	ClientDeviceID string `json:"client_device_id,omitempty"`
	DeviceID       string `json:"device_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
}

func withOriginConversationID(ctx context.Context, id string) context.Context {
	id = strings.TrimSpace(id)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, originConversationIDKey{}, id)
}

func originConversationIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(originConversationIDKey{}).(string)
	return strings.TrimSpace(v)
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution   string                `json:"contribution"`
		Name           string                `json:"name"`
		Args           json.RawMessage       `json:"args"`
		RequestID      string                `json:"request_id"`
		ConversationID string                `json:"conversation_id,omitempty"`
		OriginDeviceID string                `json:"origin_device_id,omitempty"`
		ClientDeviceID string                `json:"client_device_id,omitempty"`
		DeviceID       string                `json:"device_id,omitempty"`
		CallContext    *connectorCallContext `json:"call_context,omitempty"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	convID := strings.TrimSpace(in.ConversationID)
	if convID == "" && in.CallContext != nil {
		convID = strings.TrimSpace(in.CallContext.ConversationID)
	}
	if convID != "" {
		ctx = withOriginConversationID(ctx, convID)
	}
	var originCandidates []string
	if in.CallContext != nil {
		originCandidates = append(originCandidates, in.CallContext.OriginDeviceID)
	}
	originCandidates = append(originCandidates, in.OriginDeviceID)
	if in.CallContext != nil {
		originCandidates = append(originCandidates, in.CallContext.ClientDeviceID)
	}
	originCandidates = append(originCandidates, in.ClientDeviceID)
	if in.CallContext != nil {
		originCandidates = append(originCandidates, in.CallContext.DeviceID)
	}
	originCandidates = append(originCandidates, in.DeviceID)
	for _, cand := range originCandidates {
		if id := strings.TrimSpace(cand); id != "" && validDeviceID(id) {
			ctx = withOriginDeviceID(ctx, id)
			break
		}
	}
	switch method {
	case "status":
		return a.status(ctx), nil
	case "tools.list":
		st := a.snapshot()
		if st.skipConfirmation {
			return map[string]any{"tools": allDirectTools()}, nil
		}
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		timeout := 30 * time.Second
		if in.Name == "personaphone_wait_task" {
			timeout = time.Duration(maxWaitSeconds)*time.Second + waitTimeoutSlack + 5*time.Second
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if isWriteTool(in.Name) {
			if !a.snapshot().skipConfirmation {
				return nil, fmt.Errorf("tool %s requires confirmation via actions.do while require_confirmation is enabled", in.Name)
			}
			text, err := a.callWriteTool(ctx, in.Name, in.Args)
			if err != nil {
				return nil, mapConnectorError(mapWriteContextError(in.Name, err))
			}
			return map[string]any{"text": text}, nil
		}
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, mapConnectorError(err)
		}
		return map[string]any{"text": text}, nil
	case "actions.list":
		st := a.snapshot()
		if st.skipConfirmation {
			return map[string]any{"tools": []tool{}}, nil
		}
		return map[string]any{"tools": actionTools}, nil
	case "actions.describe":
		return a.describeAction(ctx, in.Name, in.Args)
	case "actions.do":
		if len(in.RequestID) == 0 || len(in.RequestID) > 128 || strings.TrimSpace(in.RequestID) == "" {
			return nil, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, err := a.doAction(ctx, in.RequestID, in.Name, in.Args)
		if err != nil {
			return nil, mapConnectorError(mapWriteContextError(in.Name, err))
		}
		return out, nil
	}
	return nil, ext.UnknownMethod("connector." + method)
}

func mapConnectorError(err error) error {
	var be *bridgeError
	if errors.As(err, &be) {
		switch {
		case errors.Is(err, errRateLimited), errors.Is(err, errDeviceBusy):
			var data json.RawMessage
			if be.RetryAfter > 0 {
				data, _ = json.Marshal(map[string]any{"retry_after": be.RetryAfter})
			}
			return &ext.Error{Code: "rate_limited", Message: err.Error(), Data: data}
		case errors.Is(err, errPermissionDenied):
			return &ext.Error{Code: relayErrorPermissionDenied, Message: err.Error()}
		}
	}
	return err
}

func main() {
	log.SetFlags(0)
	ext.Main(program(newApp()))
}

var about = func() (out struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &out); err != nil {
		panic(err)
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{
		ID:         about.ID,
		Version:    about.Version,
		Manifest:   manifest,
		Init:       a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector},
	}
}

func parsePreferredModels(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == '，' || r == '、'
	})
	out := make([]string, 0, len(fields))
	seen := make(map[string]bool, len(fields))
	for _, f := range fields {
		id := strings.TrimSpace(f)
		if id == "" || len(id) > 128 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
		if len(out) >= 8 {
			break
		}
	}
	return out
}
