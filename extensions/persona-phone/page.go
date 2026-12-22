package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	pageBatchSize             = 20
	maxOverviewPages          = 5
	maxViewTasks              = 100
	maxDetailItems            = 240
	doctorActionTimeout       = 8 * time.Second
	maxSegmentedDevices       = 5
	maxSegmentedLabel         = 12
	maxOverviewTaskItems      = 200
	phoneConnectorSettingsURL = "persona://settings/connectors/phone"
	actionOpenPhoneSettings   = "open_phone_settings"
	modelSettingsURL          = "persona://settings/extensions/persona-phone"
	actionOpenModelSettings   = "open_model_settings"
)

type pageState struct {
	Mode   string `json:"m,omitempty"`
	TaskID string `json:"t,omitempty"`
	Pages  int    `json:"p,omitempty"`
	Device string `json:"d,omitempty"`
}

func readState(r *ext.UIRequest) (pageState, error) {
	var st pageState
	if err := r.DecodeState(&st); err != nil || st.Pages < 0 || st.Pages > maxOverviewPages || len(st.TaskID) > 128 {
		return pageState{}, errors.New("invalid page state")
	}
	switch st.Mode {
	case "", "overview", "detail":
	default:
		return pageState{}, errors.New("invalid page mode")
	}
	if st.TaskID != "" && validTaskID(st.TaskID) != nil {
		return pageState{}, errors.New("invalid task_id in page state")
	}
	if st.Device != "" && !validDeviceID(st.Device) {
		return pageState{}, errors.New("invalid device id in page state")
	}
	return st, nil
}

func (a *app) render(ctx context.Context, r *ext.UIRequest) (*wire.View, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	return a.page(ctx, r, st, false)
}

func resolvePageDeviceID(devices []deviceEntry, raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if d, ok := deviceByIDFromList(devices, raw); ok {
		return d.id, true
	}
	if d, err := resolveDeviceFromList(devices, raw); err == nil {
		return d.id, true
	}
	return "", false
}

func (a *app) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	st, err := readState(r)
	if err != nil {
		return nil, err
	}
	t := textsFor(r.Locale)
	forceRefresh := false

	switch {
	case r.Action == actionOpenPhoneSettings:
		return &wire.ActionResult{OpenURL: phoneConnectorSettingsURL}, nil

	case r.Action == actionOpenModelSettings:
		return &wire.ActionResult{OpenURL: modelSettingsURL}, nil

	case r.Action == "refresh":
		forceRefresh = true

	case r.Action == "set_default" || strings.HasPrefix(r.Action, "set_default:"):
		id := strings.TrimSpace(strings.TrimPrefix(r.Action, "set_default:"))
		if r.Action == "set_default" || id == "" {
			id = strings.TrimSpace(r.Values["device"])
		}
		if id == "" {
			id = st.Device
		}
		dev, defErr := a.setDefaultDevice(ctx, id)
		if defErr != nil {
			return &wire.ActionResult{Toast: clipText(defErr.Error(), 300)}, nil
		}
		st.Device = dev.id
		st.Mode = "overview"
		st.TaskID = ""
		st.Pages = 1
		v, perr := a.page(ctx, r, st, true)
		if perr != nil {
			return nil, perr
		}
		return &wire.ActionResult{View: v, Toast: fmt.Sprintf(t.deviceDefaultFmt, dev.name)}, nil

	case r.Action == "test" || strings.HasPrefix(r.Action, "test:"):
		id := strings.TrimSpace(strings.TrimPrefix(r.Action, "test:"))
		if r.Action == "test" || id == "" {
			id = strings.TrimSpace(r.Values["device"])
		}
		if id == "" {
			id = st.Device
		}
		devices, derr := a.discoverDevices(ctx, true)
		if derr != nil {
			return &wire.ActionResult{Toast: clipText(derr.Error(), 300)}, nil
		}
		resolvedID, ok := resolvePageDeviceID(devices, id)
		if !ok {
			return &wire.ActionResult{Toast: t.deviceNotFound}, nil
		}
		dev, _ := deviceByIDFromList(devices, resolvedID)
		toast := a.testDeviceConn(ctx, dev, t)
		if st.Device == "" {
			st.Device = dev.id
		}
		v, perr := a.page(ctx, r, st, true)
		if perr != nil {
			return nil, perr
		}
		return &wire.ActionResult{View: v, Toast: clipText(toast, 300)}, nil

	case r.Action == "device" || strings.HasPrefix(r.Action, "device:"):
		rawID := strings.TrimSpace(strings.TrimPrefix(r.Action, "device:"))
		if r.Action == "device" || rawID == "" {
			rawID = strings.TrimSpace(r.Values["device"])
		}
		devices, derr := a.discoverDevices(ctx, false)
		if derr != nil {
			return nil, derr
		}
		resolvedID, ok := resolvePageDeviceID(devices, rawID)
		if !ok {
			return nil, fmt.Errorf("unknown device %q", rawID)
		}
		st.Device = resolvedID
		st.Mode = "overview"
		st.TaskID = ""
		st.Pages = 1

	case r.Action == "more":
		if st.Pages < 1 {
			st.Pages = 1
		}
		if st.Pages < maxOverviewPages {
			st.Pages++
		}
		st.Mode = "overview"

	case r.Action == "detail" || strings.HasPrefix(r.Action, "detail:"):
		var id, devID string
		if strings.HasPrefix(r.Action, "detail:") {
			rest := strings.TrimPrefix(r.Action, "detail:")
			if pDev, pID, ok := strings.Cut(rest, ":"); ok && validDeviceID(pDev) && pID != "" {
				devID = pDev
				id = pID
			} else {
				id = strings.TrimSpace(rest)
			}
		}
		if id == "" {
			id = strings.TrimSpace(r.Values["task_id"])
		}
		if devID == "" {
			devID = strings.TrimSpace(r.Values["device"])
		}
		if err := validTaskID(id); err != nil {
			return nil, err
		}
		if devID != "" {
			st.Device = devID
		}
		st.Mode, st.TaskID = "detail", id

	case r.Action == "back":
		st.Mode, st.TaskID = "overview", ""

	default:
		return nil, fmt.Errorf("unknown page action %q", r.Action)
	}

	v, err := a.page(ctx, r, st, forceRefresh)
	if err != nil {
		return nil, err
	}
	return &wire.ActionResult{View: v}, nil
}

func (a *app) testDeviceConn(ctx context.Context, dev deviceEntry, t *texts) string {
	if !dev.online {
		return fmt.Sprintf(t.testFailFmt, dev.name, t.offline)
	}
	if !dev.enabled {
		return fmt.Sprintf(t.testDisabledFmt, dev.name)
	}
	st := a.snapshot()
	if st.bridge == nil {
		return fmt.Sprintf(t.testFailFmt, dev.name, t.deviceUnavailable)
	}
	probeCtx, cancel := context.WithTimeout(ctx, doctorActionTimeout)
	defer cancel()
	ds, err := st.bridge.DeviceState(probeCtx, dev.id)
	a.recordDevice(dev.id, err)
	if err != nil {
		return fmt.Sprintf(t.testFailFmt, dev.name, err.Error())
	}
	phoneStatus := t.ready
	switch {
	case ds.Permissions != nil && !ds.Permissions.Accessibility:
		phoneStatus = t.helperOffline
	case ds.Device != nil && !ds.Device.HelperAvailable:
		phoneStatus = t.helperOffline
	case ds.Device != nil && ds.Device.DeviceLocked:
		phoneStatus = t.locked
	case !ds.Ready:
		phoneStatus = t.notReady
	}
	return fmt.Sprintf(t.testOKFmt, dev.name, phoneStatus)
}

func selectPageDevice(devices []deviceEntry, requestedID string) (deviceEntry, bool) {
	if len(devices) == 0 {
		return deviceEntry{}, false
	}
	if requestedID != "" {
		if d, ok := deviceByIDFromList(devices, requestedID); ok {
			return d, true
		}
	}
	if def, ok := defaultDeviceFromList(devices); ok {
		return def, true
	}
	return devices[0], true
}

func (a *app) page(ctx context.Context, r *ext.UIRequest, st pageState, forceRefresh bool) (*wire.View, error) {
	t := textsFor(r.Locale)
	snap := a.snapshot()

	if st.Mode == "detail" && st.TaskID != "" {
		return a.taskDetailView(ctx, r, st, snap, t)
	}

	devices, err := a.discoverDevices(ctx, forceRefresh)
	if err != nil {
		if errors.Is(err, errPermissionDenied) {
			return emptyActionView(t.title, "phone-no-perm", t.noPermissionTitle, t.noPermissionDetail, t.refreshDiscovery), nil
		}
		return emptyActionView(t.title, "phone-discover-err", t.discoverErrorTitle, clipText(err.Error(), 800), t.refreshDiscovery), nil
	}

	sel, ok := selectPageDevice(devices, st.Device)
	if !ok {
		if isAndroidPlatform(r.Platform) {
			return emptyActionView(
				t.title, "phone-empty", t.noDevicesTitle, t.noDevicesDetail, t.refreshDiscovery,
				openPhoneSettingsButton(t),
			), nil
		}
		return emptyActionView(t.title, "phone-empty", t.noDevicesTitle, t.noDevicesDetail, t.refreshDiscovery), nil
	}

	st.Device = sel.id
	return a.overviewView(ctx, r, st, snap, devices, sel, t)
}

func isAndroidPlatform(platform string) bool {
	return strings.EqualFold(strings.TrimSpace(platform), "android")
}

func openPhoneSettingsButton(t *texts) wire.Component {
	return wire.Component{
		Type:   wire.ComponentButton,
		Key:    "btn-open-phone-settings",
		Title:  t.openPhoneSettingsBtn,
		Action: &wire.Action{ID: actionOpenPhoneSettings},
	}
}

func normalizedViewerDeviceID(r *ext.UIRequest) string {
	if r == nil {
		return ""
	}
	id := strings.TrimSpace(string(r.ViewerDeviceID))
	if id == "" || !validDeviceID(id) {
		return ""
	}
	return id
}

func isViewerDevice(d deviceEntry, viewerID string) bool {
	if viewerID == "" {
		return false
	}
	if d.id == viewerID || strings.EqualFold(d.id, viewerID) {
		return true
	}
	return d.credentialID != "" && (d.credentialID == viewerID || strings.EqualFold(d.credentialID, viewerID))
}

func deviceRowTitle(d deviceEntry, isThisPhone bool, t *texts) string {
	var tags []string
	if isThisPhone {
		tags = append(tags, t.thisPhoneTag)
	}
	if d.defaultDev {
		tags = append(tags, t.defaultTag)
	} else if d.primary {
		tags = append(tags, t.primaryTag)
	}
	if len(tags) == 0 {
		return d.name
	}
	return fmt.Sprintf("%s · %s", d.name, strings.Join(tags, " · "))
}

func deviceHeaderTitle(sel deviceEntry, isThisPhone bool, t *texts) string {
	var tags []string
	if isThisPhone {
		tags = append(tags, t.thisPhoneTag)
	}
	if sel.defaultDev {
		tags = append(tags, t.defaultTag)
	}
	if len(tags) == 0 {
		return sel.name
	}
	return fmt.Sprintf("%s (%s)", sel.name, strings.Join(tags, " · "))
}

func emptyActionView(title, key, emptyTitle, detail, btnTitle string, extraButtons ...wire.Component) *wire.View {
	items := make([]wire.Component, 0, 1+len(extraButtons))
	items = append(items, wire.Component{
		Type:   wire.ComponentEmpty,
		Key:    key,
		Title:  emptyTitle,
		Detail: detail,
		Icon:   wire.NavIconExtension,
		Button: &wire.EmptyButton{
			Title:  btnTitle,
			Action: wire.Action{ID: "refresh"},
		},
	})
	items = append(items, extraButtons...)
	return &wire.View{
		Title:        title,
		RefreshAfter: 30,
		Sections: []wire.Section{{
			Items: items,
		}},
	}
}

func segmentedChoiceTitle(d deviceEntry, devices []deviceEntry) string {
	label := d.name
	if hasDuplicateDeviceName(devices, d.name) {
		suffix := " #" + strconv.Itoa(d.index)
		maxBase := maxSegmentedLabel - utf8.RuneCountInString(suffix)
		if utf8.RuneCountInString(label) > maxBase {
			label = clipText(label, maxBase)
		}
		label += suffix
	}
	return clipText(label, maxSegmentedLabel)
}

func deviceStatusBadge(d deviceEntry, t *texts) wire.Badge {
	switch d.stateCode() {
	case deviceStateOffline:
		return wire.Badge{Text: t.offline, Tone: wire.ToneDanger}
	case deviceStateDisabled:
		return wire.Badge{Text: t.shellOff, Tone: wire.ToneCaution}
	case deviceStateA11yDisabled:
		return wire.Badge{Text: t.helperOffline, Tone: wire.ToneDanger}
	case deviceStateLocked:
		return wire.Badge{Text: t.locked, Tone: wire.ToneCaution}
	case deviceStateReady:
		return wire.Badge{Text: t.ready, Tone: wire.TonePositive}
	default:
		return wire.Badge{Text: t.notReady, Tone: wire.ToneCaution}
	}
}

func deviceRowActions(d deviceEntry, t *texts) []wire.RowAction {
	acts := []wire.RowAction{
		{Title: t.rowTest, Icon: wire.NavIconRefresh, Action: wire.Action{ID: "test:" + d.id}},
	}
	if !d.defaultDev {
		acts = append(acts, wire.RowAction{
			Title:  t.rowSetDefault,
			Icon:   wire.NavIconStar,
			Action: wire.Action{ID: "set_default:" + d.id},
		})
	}
	return acts
}

func selectedDeviceActionButtons(sel deviceEntry, platform string, t *texts) []wire.Component {
	btns := make([]wire.Component, 0, 4)
	if isAndroidPlatform(platform) {
		btns = append(btns, openPhoneSettingsButton(t))
	}
	btns = append(btns, wire.Component{
		Type:   wire.ComponentButton,
		Key:    "btn-test",
		Title:  t.testConnBtn,
		Action: &wire.Action{ID: "test:" + sel.id},
	})
	if !sel.defaultDev {
		btns = append(btns, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "btn-set-default",
			Title:  t.setDefaultBtn,
			Action: &wire.Action{ID: "set_default:" + sel.id},
		})
	}
	btns = append(btns, wire.Component{
		Type:   wire.ComponentButton,
		Key:    "btn-refresh",
		Title:  t.refreshDiscovery,
		Action: &wire.Action{ID: "refresh"},
	})
	return btns
}

func (a *app) overviewView(ctx context.Context, r *ext.UIRequest, st pageState, snap appConfig, devices []deviceEntry, sel deviceEntry, t *texts) (*wire.View, error) {
	if st.Pages < 1 {
		st.Pages = 1
	}
	st.Mode = "overview"
	st.TaskID = ""

	var sections []wire.Section
	v6 := r.UIVersion == 0 || r.UIVersion >= 6

	if len(devices) >= 2 && len(devices) <= maxSegmentedDevices && (r.UIVersion == 0 || r.UIVersion >= 2) {
		choices := make([]wire.Choice, 0, len(devices))
		for _, d := range devices {
			choices = append(choices, wire.Choice{Value: d.id, Title: segmentedChoiceTitle(d, devices)})
		}
		sections = append(sections, wire.Section{
			Items: []wire.Component{{
				Type:    wire.ComponentSegmented,
				Key:     "device-picker",
				Name:    "device",
				Value:   sel.id,
				Choices: choices,
				Action:  &wire.Action{ID: "device"},
			}},
		})
	}

	viewerID := normalizedViewerDeviceID(r)
	devItems := make([]wire.Component, 0, len(devices))
	for _, d := range devices {
		rowTitle := deviceRowTitle(d, isViewerDevice(d, viewerID), t)
		badge := deviceStatusBadge(d, t)
		row := wire.Component{
			Type:     wire.ComponentRow,
			Key:      "dev-" + d.id,
			Title:    clipText(rowTitle, 1800),
			Subtitle: clipText(d.identitySummary(), 1800),
			Badge:    &badge,
			Action:   &wire.Action{ID: "device:" + d.id, Values: map[string]string{"device": d.id}},
		}
		if v6 {
			row.Actions = deviceRowActions(d, t)
		}
		if d.id == sel.id {
			row.Value = t.viewing
		}
		devItems = append(devItems, row)
	}
	sections = append(sections, wire.Section{
		Title:  t.devices,
		Footer: t.transportNote,
		Items:  devItems,
	})

	// Live probe selected device via device.relay.call(channel="phone_control", op="device_state") when shell is enabled
	var (
		liveState *deviceResponse
		liveErr   error
	)
	if sel.online && sel.enabled && snap.bridge != nil {
		probeCtx, cancel := context.WithTimeout(ctx, doctorActionTimeout)
		ds, derr := snap.bridge.DeviceState(probeCtx, sel.id)
		cancel()
		a.recordDevice(sel.id, derr)
		if derr == nil {
			liveState = &ds
		} else {
			liveErr = derr
		}
	}

	connTitle := fmt.Sprintf("%s · %s", t.connection, sel.name)
	headerTitle := deviceHeaderTitle(sel, isViewerDevice(sel, viewerID), t)
	shellBadge := wire.Badge{Text: t.shellOff, Tone: wire.ToneCaution}
	if sel.enabled {
		shellBadge = wire.Badge{Text: t.shellOn, Tone: wire.TonePositive}
	}
	if !sel.online {
		shellBadge = wire.Badge{Text: t.offline, Tone: wire.ToneDanger}
	}

	connItems := []wire.Component{
		{
			Type:     wire.ComponentRow,
			Key:      "conn-status",
			Title:    clipText(headerTitle, 1800),
			Subtitle: clipText(sel.identitySummary(), 1800),
			Badge:    &shellBadge,
		},
		shellSummaryRow(sel, liveState, t),
	}
	rtForVD := sel.runtime
	if liveState != nil && liveState.Device != nil {
		rtForVD = liveState.Device
	}
	if rtForVD != nil {
		connItems = append(connItems, virtualDisplaySummaryRow(*rtForVD, t))
	}

	perms := sel.permissions
	if liveState != nil && liveState.Permissions != nil {
		perms = liveState.Permissions
	}
	if perms != nil {
		connItems = append(connItems, permissionsSummaryRow(*perms, t))
	}

	policy := sel.safetyPolicy
	if liveState != nil && liveState.SafetyPolicy != nil {
		policy = liveState.SafetyPolicy
	}
	if policy != nil {
		connItems = append(connItems, safetyPolicySummaryRow(*policy, t))
	}

	if guidance := deviceGuidanceText(sel, liveState, t); guidance != "" {
		connItems = append(connItems, wire.Component{
			Type:  wire.ComponentText,
			Key:   "conn-guidance",
			Text:  clipText(guidance, 1800),
			Style: wire.TextStyleSecondary,
		})
	}
	if liveErr != nil {
		connItems = append(connItems, wire.Component{
			Type:  wire.ComponentText,
			Key:   "conn-error",
			Text:  clipText(liveErr.Error(), 1800),
			Style: wire.TextStyleSecondary,
		})
	}
	if len(sel.capabilities) > 0 {
		connItems = append(connItems, wire.Component{
			Type:  wire.ComponentText,
			Key:   "device-caps",
			Text:  clipText(t.capabilitiesPrefix+strings.Join(sel.capabilities, ", "), 1800),
			Style: wire.TextStyleSecondary,
		})
	}
	connItems = append(connItems, selectedDeviceActionButtons(sel, r.Platform, t)...)
	sections = append(sections, wire.Section{
		Title:  connTitle,
		Footer: phoneBoundaryHint(r.Platform, len(devices), t),
		Items:  connItems,
	})

	tasksTitle := fmt.Sprintf("%s · %s", t.recentTasks, sel.name)
	taskBudget := max(20, min(maxViewTasks, maxOverviewTaskItems-len(devices)))
	desiredCount := min(st.Pages*pageBatchSize, taskBudget)
	var tasks []remoteTask
	hasMore := false
	if snap.runner != nil {
		res := snap.runner.listForDevice(sel.id, desiredCount, "")
		tasks = res.Tasks
		hasMore = res.NextBefore != "" && len(tasks) < taskBudget && st.Pages < maxOverviewPages
	}
	taskSection := wire.Section{Title: tasksTitle}
	if len(tasks) == 0 {
		taskSection.Items = []wire.Component{{Type: wire.ComponentEmpty, Key: "tasks-empty", Title: t.noTasks}}
	} else {
		loc := loadLocation(r.TZ)
		seen := make(map[string]bool, len(tasks))
		for _, item := range tasks {
			if item.TaskID == "" || seen[item.TaskID] {
				continue
			}
			seen[item.TaskID] = true
			goal := strings.TrimSpace(item.Goal)
			if goal == "" {
				goal = t.noGoal
			}
			badge := statusBadge(item.Status, t)
			taskSection.Items = append(taskSection.Items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "task-" + item.TaskID,
				Title:    clipText(goal, 1800),
				Subtitle: clipText(formatTaskSubtitle(item, loc), 1800),
				Badge:    &badge,
				Action:   &wire.Action{ID: "detail:" + sel.id + ":" + item.TaskID, Values: map[string]string{"task_id": item.TaskID, "device": sel.id}},
			})
		}
		if hasMore {
			taskSection.More = &wire.More{Title: t.more, Action: wire.Action{ID: "more"}}
		}
	}
	sections = append(sections, taskSection)
	sections = append(sections, extensionPolicySection(snap, devices, t))

	return &wire.View{Title: t.title, State: ext.EncodeState(st), RefreshAfter: 30, Sections: sections}, nil
}

func phoneBoundaryHint(platform string, deviceCount int, t *texts) string {
	if isAndroidPlatform(platform) {
		if deviceCount > 1 {
			return fmt.Sprintf(t.androidMultiPhoneHintFmt, deviceCount)
		}
		return t.androidSinglePhoneHint
	}
	return t.remoteViewerPhoneHint
}

func extensionPolicySection(snap appConfig, devices []deviceEntry, t *texts) wire.Section {
	badge := wire.Badge{Text: t.extConfirmOnBadge, Tone: wire.TonePositive}
	detail := t.extConfirmOnDetail
	if snap.skipConfirmation {
		badge = wire.Badge{Text: t.extConfirmOffBadge, Tone: wire.ToneCaution}
		detail = t.extConfirmOffDetail
	}
	modelDetail := t.extModelDefault
	if len(snap.preferredModels) > 0 {
		modelDetail = fmt.Sprintf(t.extModelPreferredFmt, strings.Join(snap.preferredModels, ", "))
	}
	prefsDefault := ""
	if snap.prefs != nil {
		prefsDefault = snap.prefs.DefaultDeviceID()
	}
	defSel := effectiveDefaultSelector(snap.defaultDevice, prefsDefault)
	defBadge := wire.Badge{Text: t.extDefaultAutoBadge, Tone: wire.ToneNeutral}
	defDetail := t.extDefaultAutoDetail
	if defSel != "" {
		if idx := matchConfiguredDefaultIndex(devices, defSel); idx >= 0 {
			defBadge = wire.Badge{Text: t.extDefaultSetBadge, Tone: wire.TonePositive}
			defDetail = fmt.Sprintf(t.extDefaultMatchedDetailFmt, devices[idx].name, devices[idx].id)
		} else {
			defBadge = wire.Badge{Text: t.extDefaultOfflineBadge, Tone: wire.ToneCaution}
			defDetail = fmt.Sprintf(t.extDefaultOfflineDetailFmt, defSel)
		}
	}
	return wire.Section{
		Title:  t.extPolicySection,
		Footer: fmt.Sprintf(t.extPolicyFooterFmt, snap.defaultWait, snap.defaultMaxSteps),
		Items: []wire.Component{
			{
				Type:     wire.ComponentRow,
				Key:      "ext-default-device",
				Title:    t.extDefaultDeviceRow,
				Subtitle: clipText(defDetail, 1800),
				Badge:    &defBadge,
			},
			{
				Type:     wire.ComponentRow,
				Key:      "ext-model-policy",
				Title:    t.extModelRow,
				Subtitle: modelDetail,
				Action:   &wire.Action{ID: actionOpenModelSettings},
			},
			{
				Type:   wire.ComponentButton,
				Key:    "btn-open-model-settings",
				Title:  t.openModelSettingsBtn,
				Action: &wire.Action{ID: actionOpenModelSettings},
			},
			{
				Type:     wire.ComponentRow,
				Key:      "ext-confirm-policy",
				Title:    t.extConfirmRow,
				Subtitle: detail,
				Badge:    &badge,
			},
		},
	}
}

func (a *app) taskDetailView(_ context.Context, r *ext.UIRequest, st pageState, snap appConfig, t *texts) (*wire.View, error) {
	var (
		task       remoteTask
		found      bool
		deviceName = st.Device
	)
	if snap.runner != nil {
		if mt := snap.runner.find(st.Device, st.TaskID); mt != nil {
			mt.mu.Lock()
			task = mt.snapshotLocked()
			deviceName = firstNonEmpty(mt.deviceName, mt.deviceID)
			mt.mu.Unlock()
			found = true
		} else if mt := snap.runner.find("", st.TaskID); mt != nil {
			mt.mu.Lock()
			task = mt.snapshotLocked()
			deviceName = firstNonEmpty(mt.deviceName, mt.deviceID)
			mt.mu.Unlock()
			found = true
		}
	}
	viewTitle := t.taskDetail
	if deviceName != "" {
		viewTitle = clipText(fmt.Sprintf("%s · %s", t.taskDetail, deviceName), 200)
	}
	if !found {
		return &wire.View{
			Title: viewTitle,
			State: ext.EncodeState(st),
			Sections: []wire.Section{{
				Title: viewTitle,
				Items: []wire.Component{
					{Type: wire.ComponentText, Key: "detail-missing", Text: errNotFound.Error(), Style: wire.TextStyleSecondary},
					{Type: wire.ComponentButton, Key: "btn-detail-refresh", Title: t.refresh, Action: &wire.Action{ID: "refresh"}},
					{Type: wire.ComponentButton, Key: "btn-detail-back", Title: t.back, Action: &wire.Action{ID: "back"}},
				},
			}},
		}, nil
	}

	loc := loadLocation(r.TZ)
	badge := statusBadge(task.Status, t)
	headItems := []wire.Component{
		{
			Type:     wire.ComponentRow,
			Key:      "detail-status",
			Title:    clipText(fmt.Sprintf(t.taskMetaFmt, task.TaskID, task.Conversation), 1800),
			Subtitle: formatTimestamp(task.StartedAtMs, loc),
			Badge:    &badge,
		},
		{Type: wire.ComponentButton, Key: "btn-detail-refresh", Title: t.refresh, Action: &wire.Action{ID: "refresh"}},
		{Type: wire.ComponentButton, Key: "btn-detail-back", Title: t.back, Action: &wire.Action{ID: "back"}},
	}

	sections := []wire.Section{{Title: viewTitle, Items: headItems}}
	used := len(headItems)
	addTextSection := func(prefix, title, body string) {
		body = strings.TrimSpace(body)
		if body == "" || used >= maxDetailItems {
			return
		}
		items := textComponents(prefix, body, maxDetailItems-used)
		used += len(items)
		sections = append(sections, wire.Section{Title: title, Items: items})
	}

	addTextSection("goal", t.goalLabel, task.Goal)
	if task.Progress != "" {
		prog := task.Progress
		if task.Step != nil {
			prog = fmt.Sprintf("#%d · %s", *task.Step, prog)
		}
		addTextSection("prog", t.progressLabel, prog)
	}
	if task.Question != "" {
		q := task.Question
		if len(task.Options) > 0 {
			q += "\n" + strings.Join(task.Options, " / ")
		}
		addTextSection("quest", t.questionLabel, q)
	}
	if task.Note != "" {
		addTextSection("note", t.noteLabel, task.Note)
	}
	if task.Answer != "" {
		ans := task.Answer
		if task.Verified != nil {
			if *task.Verified {
				ans = "[" + t.verifiedYes + "]\n" + ans
			} else {
				ans = "[" + t.verifiedNo + "]\n" + ans
			}
		}
		addTextSection("ans", t.answerLabel, ans)
	}
	if task.Reason != "" || task.Message != "" {
		parts := []string{}
		if task.Reason != "" {
			parts = append(parts, task.Reason)
		}
		if task.Message != "" && task.Message != task.Reason {
			parts = append(parts, task.Message)
		}
		addTextSection("reason", t.reasonLabel, strings.Join(parts, "\n"))
	}
	if len(task.Steers) > 0 {
		lines := make([]string, 0, len(task.Steers))
		for _, s := range task.Steers {
			lines = append(lines, s.MessageID+" · "+s.State)
		}
		addTextSection("steers", t.steersLabel, strings.Join(lines, "\n"))
	}

	return &wire.View{Title: viewTitle, State: ext.EncodeState(st), RefreshAfter: 30, Sections: sections}, nil
}

func deviceGuidanceText(sel deviceEntry, live *deviceResponse, t *texts) string {
	switch {
	case !sel.online:
		return t.offlineGuidance
	case !sel.enabled:
		return t.disabledGuidance
	}
	isReady := sel.stateCode() == deviceStateReady
	if live != nil {
		isReady = live.Ready && (live.Permissions == nil || live.Permissions.Accessibility) && (live.Device == nil || (!live.Device.DeviceLocked && !live.Device.KeyguardShowing && live.Device.HelperAvailable))
	}
	if isReady {
		return ""
	}
	missing := missingReadinessItems(sel, live)
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf(t.notReadyGuidanceFmt, strings.Join(missing, "、"))
}

func shellSummaryRow(sel deviceEntry, live *deviceResponse, t *texts) wire.Component {
	row := wire.Component{Type: wire.ComponentRow, Key: "device-shell", Title: t.shellRow}
	if !sel.enabled {
		row.Badge = &wire.Badge{Text: t.shellOff, Tone: wire.ToneCaution}
		row.Subtitle = t.readOnlyPhoneHint
		return row
	}
	rt := sel.runtime
	if live != nil && live.Device != nil {
		rt = live.Device
	}
	badge := deviceStatusBadge(sel, t)
	if live != nil {
		switch {
		case live.Permissions != nil && !live.Permissions.Accessibility:
			badge = wire.Badge{Text: t.helperOffline, Tone: wire.ToneDanger}
		case live.Device != nil && !live.Device.HelperAvailable:
			badge = wire.Badge{Text: t.helperOffline, Tone: wire.ToneDanger}
		case live.Device != nil && live.Device.DeviceLocked:
			badge = wire.Badge{Text: t.locked, Tone: wire.ToneCaution}
		case live.Ready:
			badge = wire.Badge{Text: t.ready, Tone: wire.TonePositive}
		default:
			badge = wire.Badge{Text: t.notReady, Tone: wire.ToneCaution}
		}
	}
	row.Badge = &badge
	if rt != nil {
		row.Subtitle = fmt.Sprintf("interactive=%t · locked=%t · overlay=%t · resident=%t",
			rt.Interactive, rt.DeviceLocked, rt.OverlayActive, rt.ResidentConnection)
	} else {
		row.Subtitle = t.shellOn
	}
	return row
}

func virtualDisplaySummaryRow(rt deviceState, t *texts) wire.Component {
	badge := wire.Badge{Text: t.vdInactiveBadge, Tone: wire.ToneNeutral}
	switch {
	case rt.VirtualDisplayReady && strings.EqualFold(rt.VirtualDisplayBackend, "wireless_adb"):
		badge = wire.Badge{Text: t.vdReadyWirelessBadge, Tone: wire.TonePositive}
	case rt.VirtualDisplayReady && strings.EqualFold(rt.VirtualDisplayBackend, "shizuku"):
		badge = wire.Badge{Text: t.vdReadyShizukuBadge, Tone: wire.TonePositive}
	case rt.VirtualDisplayReady:
		badge = wire.Badge{Text: t.vdReadyBadge, Tone: wire.TonePositive}
	case rt.WirelessAdbPaired:
		badge = wire.Badge{Text: t.vdPairedReconnectBadge, Tone: wire.ToneCaution}
	}
	return wire.Component{
		Type:     wire.ComponentRow,
		Key:      "device-virtual-display",
		Title:    t.vdRow,
		Subtitle: fmt.Sprintf(t.vdSubtitleFmt, rt.VirtualDisplayActive, rt.WirelessAdbPaired, rt.ShizukuReady),
		Badge:    &badge,
	}
}

func onOff(v bool, t *texts) string {
	if v {
		return t.onWord
	}
	return t.offWord
}

func permissionsSummaryRow(p permissionStatus, t *texts) wire.Component {
	tone := wire.TonePositive
	badge := t.ready
	if !p.Accessibility {
		tone = wire.ToneDanger
		badge = t.helperOffline
	} else if !p.NotificationListener || !p.Overlay {
		tone = wire.ToneCaution
		badge = t.notReady
	}
	return wire.Component{
		Type:  wire.ComponentRow,
		Key:   "device-perms",
		Title: t.permissionsRow,
		Subtitle: fmt.Sprintf("%s:%s · %s:%s · %s:%s · %s:%s",
			t.permA11y, onOff(p.Accessibility, t),
			t.permNotif, onOff(p.NotificationListener, t),
			t.permOverlay, onOff(p.Overlay, t),
			t.permBatt, onOff(p.BatteryOptimizationIgnored, t),
		),
		Badge: &wire.Badge{Text: badge, Tone: tone},
	}
}

func safetyPolicySummaryRow(p safetyPolicy, t *texts) wire.Component {
	badgeText := t.otpOnPayOn
	tone := wire.TonePositive
	switch {
	case p.AllowNotificationOtpAutoLogin && !p.BlockRealPayment:
		badgeText = t.otpOnPayOff
		tone = wire.ToneCaution
	case !p.AllowNotificationOtpAutoLogin && p.BlockRealPayment:
		badgeText = t.otpOffPayOn
		tone = wire.ToneNeutral
	case !p.AllowNotificationOtpAutoLogin && !p.BlockRealPayment:
		badgeText = t.otpOffPayOff
		tone = wire.ToneCaution
	}
	return wire.Component{
		Type:     wire.ComponentRow,
		Key:      "device-safety",
		Title:    t.safetyRow,
		Subtitle: fmt.Sprintf(t.safetyReadOnlySubtitleFmt, onOff(p.AllowNotificationOtpAutoLogin, t), onOff(p.BlockRealPayment, t)),
		Badge:    &wire.Badge{Text: badgeText, Tone: tone},
	}
}

func statusBadge(status string, t *texts) wire.Badge {
	switch status {
	case "done":
		return wire.Badge{Text: t.statusDone, Tone: wire.TonePositive}
	case "running":
		return wire.Badge{Text: t.statusRunning, Tone: wire.ToneNeutral}
	case "starting":
		return wire.Badge{Text: t.statusStarting, Tone: wire.ToneNeutral}
	case "queued":
		return wire.Badge{Text: t.statusQueued, Tone: wire.ToneNeutral}
	case "paused":
		return wire.Badge{Text: t.statusPaused, Tone: wire.ToneCaution}
	case "waiting_for_answer":
		return wire.Badge{Text: t.statusWaitAnswer, Tone: wire.ToneCaution}
	case "waiting_on_phone":
		return wire.Badge{Text: t.statusWaitPhone, Tone: wire.ToneCaution}
	case "failed":
		return wire.Badge{Text: t.statusFailed, Tone: wire.ToneDanger}
	case "cancelled":
		return wire.Badge{Text: t.statusCancelled, Tone: wire.ToneDanger}
	default:
		if status == "" {
			status = "unknown"
		}
		return wire.Badge{Text: clipText(status, 40), Tone: wire.ToneNeutral}
	}
}

func formatTaskSubtitle(item remoteTask, loc *time.Location) string {
	parts := []string{}
	if ts := formatTimestamp(item.StartedAtMs, loc); ts != "" {
		parts = append(parts, ts)
	}
	summary := firstNonEmpty(item.Answer, item.Question, item.Progress, item.Reason, item.Message, item.Note)
	if summary != "" {
		summary = strings.ReplaceAll(strings.TrimSpace(summary), "\n", " ")
		parts = append(parts, clipText(summary, 240))
	}
	return strings.Join(parts, " · ")
}

func formatTimestamp(ms int64, loc *time.Location) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).In(loc).Format("2006-01-02 15:04")
}

func loadLocation(tz string) *time.Location {
	if tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.UTC
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func textComponents(prefix, text string, limit int) []wire.Component {
	if limit <= 0 {
		return nil
	}
	var out []wire.Component
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		r := []rune(line)
		for len(r) > 0 {
			n := min(len(r), 1800)
			out = append(out, wire.Component{
				Type: wire.ComponentText,
				Key:  fmt.Sprintf("%s-%d", prefix, len(out)),
				Text: string(r[:n]),
			})
			r = r[n:]
			if len(out) >= limit {
				out[len(out)-1].Text = clipText(out[len(out)-1].Text, 1700) + " […]"
				return out
			}
		}
	}
	if len(out) == 0 {
		out = append(out, wire.Component{
			Type:  wire.ComponentText,
			Key:   prefix + "-empty",
			Text:  " ",
			Style: wire.TextStyleSecondary,
		})
	}
	return out
}
