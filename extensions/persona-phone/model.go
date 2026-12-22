package main

import "encoding/json"

const (
	phoneControlChannel = "phone_control"

	methodDeviceRelayDevices = "device.relay.devices"
	methodDeviceRelayCall    = "device.relay.call"
	methodDeviceRelayCancel  = "device.relay.cancel"
)

const (
	phoneControlOpDeviceState = "device_state"
	phoneControlOpObserve     = "observe"
	phoneControlOpAction      = "action"
	phoneControlOpSession     = "session"
	phoneControlOpOtpConsume  = "otp_consume"
)

const (
	relayErrorPermissionDenied     = "permission_denied"
	relayErrorInvalidParams        = "invalid_params"
	relayErrorDeviceNotFound       = "device_not_found"
	relayErrorDeviceOffline        = "device_offline"
	relayErrorDeviceDisconnected   = "device_disconnected"
	relayErrorChannelUnavailable   = "channel_unavailable"
	relayErrorControlDisabled      = "control_disabled"
	relayErrorAccessibilityOffline = "accessibility_offline"
	relayErrorBusy                 = "busy"
	relayErrorTimeout              = "timeout"
	relayErrorCancelled            = "cancelled"
	relayErrorResponseTooLarge     = "response_too_large"
)

// phoneControlMeta mirrors Android PhoneControlModels.kt buildPhoneControlRelayMeta (9 keys)
// carried inside opaque DeviceRelayDevice.Meta on channel "phone_control".
type phoneControlMeta struct {
	Manufacturer   string            `json:"manufacturer,omitempty"`
	Model          string            `json:"model,omitempty"`
	AndroidRelease string            `json:"android_release,omitempty"`
	AndroidSDK     int               `json:"android_sdk,omitempty"`
	Enabled        *bool             `json:"enabled,omitempty"`
	Ready          bool              `json:"ready"`
	Capabilities   []string          `json:"capabilities,omitempty"`
	Permissions    *permissionStatus `json:"permissions,omitempty"`
	SafetyPolicy   *safetyPolicy     `json:"safety_policy,omitempty"`
	Runtime        *deviceState      `json:"runtime,omitempty"`
}

// phoneControlRelayPayload mirrors Android PhoneControlCall.fromRelayPayload (op, idempotency_key, args)
// carried inside opaque DeviceRelayCallParams.Payload on channel "phone_control".
type phoneControlRelayPayload struct {
	Op             string          `json:"op"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	Args           json.RawMessage `json:"args"`
}

// safetyPolicy mirrors the phone-side read-only safety gate policy (SINGLE_APP_BRIDGE_DESIGN.md §1.2-§1.4).
type safetyPolicy struct {
	AllowNotificationOtpAutoLogin  bool `json:"allow_notification_otp_auto_login"`
	BlockRealPayment               bool `json:"block_real_payment"`
	AllowNormalActionsDirectly     bool `json:"allow_normal_actions_directly"`
	RequirePhoneForBiometricOrCapt bool `json:"require_phone_for_biometric_or_captcha"`
}

type permissionStatus struct {
	Accessibility              bool `json:"accessibility"`
	NotificationListener       bool `json:"notification_listener"`
	Overlay                    bool `json:"overlay"`
	ScreenCapture              bool `json:"screen_capture"`
	BatteryOptimizationIgnored bool `json:"battery_optimization_ignored"`
}

type deviceState struct {
	Interactive           bool   `json:"interactive"`
	KeyguardShowing       bool   `json:"keyguard_showing"`
	DeviceLocked          bool   `json:"device_locked"`
	Secure                bool   `json:"secure"`
	HelperAvailable       bool   `json:"helper_available"`
	UserUnlocked          bool   `json:"user_unlocked"`
	Ready                 bool   `json:"ready"`
	VirtualDisplayActive  bool   `json:"virtual_display_active,omitempty"`
	VirtualDisplayBackend string `json:"virtual_display_backend,omitempty"`
	VirtualDisplayReady   bool   `json:"virtual_display_ready,omitempty"`
	WirelessAdbPaired     bool   `json:"wireless_adb_paired,omitempty"`
	ShizukuReady          bool   `json:"shizuku_ready,omitempty"`
	OverlayActive         bool   `json:"overlay_active,omitempty"`
	ResidentConnection    bool   `json:"resident_connection,omitempty"`
}

// deviceResponse mirrors device.relay.call(channel="phone_control", payload.op="device_state") result.
type deviceResponse struct {
	Status         string               `json:"status"`
	Ready          bool                 `json:"ready"`
	Message        string               `json:"message,omitempty"`
	Device         *deviceState         `json:"device,omitempty"`
	Permissions    *permissionStatus    `json:"permissions,omitempty"`
	SafetyPolicy   *safetyPolicy        `json:"safety_policy,omitempty"`
	ActiveTaskID   string               `json:"active_task_id,omitempty"`
	OverlayControl *overlayControlState `json:"overlay_control,omitempty"`
}

type overlayControlState struct {
	TaskID            string `json:"task_id,omitempty"`
	Paused            bool   `json:"paused"`
	TakeoverRequested bool   `json:"takeover_requested"`
	StopRequested     bool   `json:"stop_requested"`
	ResumedFromPhone  bool   `json:"resumed_from_phone"`
	HandoverPhase     string `json:"handover_phase,omitempty"`
	UserCancelled     bool   `json:"user_cancelled,omitempty"`
}

// screenObserveRequest mirrors device.relay.call(channel="phone_control", payload.op="observe") args.
type screenObserveRequest struct {
	TaskID            string `json:"task_id,omitempty"`
	Step              int    `json:"step,omitempty"`
	Narration         string `json:"narration,omitempty"`
	IncludeScreenshot bool   `json:"include_screenshot"`
	ScreenshotMaxEdge int    `json:"screenshot_max_edge,omitempty"`
	ScreenshotQuality int    `json:"screenshot_quality,omitempty"`
	IncludeOtpMeta    bool   `json:"include_otp_meta"`
	AppHint           string `json:"app_hint,omitempty"`
	SinceMs           int64  `json:"since_ms,omitempty"`
}

type screenElement struct {
	Ref         string   `json:"ref"`
	Role        string   `json:"role"`
	Name        string   `json:"name"`
	CenterX     int      `json:"center_x"`
	CenterY     int      `json:"center_y"`
	Bounds      []int    `json:"bounds"`
	ResourceID  string   `json:"resource_id,omitempty"`
	Clickable   bool     `json:"clickable"`
	Editable    bool     `json:"editable"`
	Scrollable  bool     `json:"scrollable"`
	Focused     bool     `json:"focused"`
	Secret      bool     `json:"secret"`
	Placeholder string   `json:"placeholder,omitempty"`
	States      []string `json:"states,omitempty"`
}

// screenOtpMeta carries redacted OTP metadata during observe (raw OTP code stays on phone).
type screenOtpMeta struct {
	Available       bool   `json:"available"`
	OtpID           string `json:"otp_id,omitempty"`
	PackageName     string `json:"package_name,omitempty"`
	Sender          string `json:"sender,omitempty"`
	PostedAtMs      int64  `json:"posted_at_ms,omitempty"`
	RedactedPreview string `json:"redacted_preview,omitempty"`
}

// screenOtpInfo carries an OTP payload returned by otp_consume or read_verification_code.
type screenOtpInfo struct {
	Available       bool   `json:"available"`
	OtpID           string `json:"otp_id,omitempty"`
	Code            string `json:"code,omitempty"`
	Sender          string `json:"sender,omitempty"`
	PackageName     string `json:"package_name,omitempty"`
	PostedAtMs      int64  `json:"posted_at_ms,omitempty"`
	RedactedPreview string `json:"redacted_preview,omitempty"`
}

type screenScreenshot struct {
	MimeType   string  `json:"mime_type"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	ScaleX     float64 `json:"scale_x"`
	ScaleY     float64 `json:"scale_y"`
	Bytes      int     `json:"bytes"`
	DataBase64 string  `json:"data_base64"`
}

type screenGateInfo struct {
	Gated      bool   `json:"gated"`
	WaitingFor string `json:"waiting_for,omitempty"`
	Reason     string `json:"reason,omitempty"`
	App        string `json:"app,omitempty"`
}

// screenObserveResponse mirrors device.relay.call(channel="phone_control", payload.op="observe") result.
type screenObserveResponse struct {
	SnapshotID              string              `json:"snapshot_id"`
	DisplayID               int                 `json:"display_id"`
	Width                   int                 `json:"width"`
	Height                  int                 `json:"height"`
	TopPackage              string              `json:"top_package,omitempty"`
	UsingVirtualDisplay     bool                `json:"using_virtual_display"`
	HasPasswordField        bool                `json:"has_password_field"`
	ImeVisible              *bool               `json:"ime_visible,omitempty"`
	ImeBounds               [][]int             `json:"ime_bounds,omitempty"` // display pixels, [left, top, right, bottom) per IME window
	WindowDiagnostics       string              `json:"window_diagnostics,omitempty"`
	HandoverMode            string              `json:"handover_mode,omitempty"`
	UIHash                  int64               `json:"ui_hash"`
	PromptSummary           string              `json:"prompt_summary"`
	Elements                []screenElement     `json:"elements"`
	VisibleTexts            []string            `json:"visible_texts"`
	SafetyPolicy            safetyPolicy        `json:"safety_policy"`
	OtpAllowed              bool                `json:"otp_allowed"`
	OtpMeta                 *screenOtpMeta      `json:"otp_meta,omitempty"`
	Otp                     *screenOtpInfo      `json:"otp,omitempty"`
	Screenshot              *screenScreenshot   `json:"screenshot,omitempty"`
	ScreenshotOmittedReason string              `json:"screenshot_omitted_reason,omitempty"`
	ScreenshotRedacted      bool                `json:"screenshot_redacted,omitempty"` // the phone covered a verification code on it
	ScreenGate              *screenGateInfo     `json:"screen_gate,omitempty"`
	OverlayControl          overlayControlState `json:"overlay_control"`
}

func (o screenObserveResponse) effectiveOtpMeta() *screenOtpMeta {
	if o.OtpMeta != nil && o.OtpMeta.Available {
		return o.OtpMeta
	}
	if o.Otp != nil && o.Otp.Available {
		return &screenOtpMeta{
			Available:       true,
			OtpID:           o.Otp.OtpID,
			PackageName:     o.Otp.PackageName,
			Sender:          o.Otp.Sender,
			PostedAtMs:      o.Otp.PostedAtMs,
			RedactedPreview: o.Otp.RedactedPreview,
		}
	}
	return nil
}

// screenActionRequest mirrors device.relay.call(channel="phone_control", payload.op="action") args.
type screenActionRequest struct {
	TaskID     string         `json:"task_id,omitempty"`
	Step       int            `json:"step,omitempty"`
	Narration  string         `json:"narration,omitempty"`
	SnapshotID string         `json:"snapshot_id,omitempty"`
	Action     string         `json:"action"`
	Params     map[string]any `json:"params"`
}

type launchableAppInfo struct {
	PackageName string `json:"package_name"`
	Label       string `json:"label"`
}

// screenActionResponse mirrors device.relay.call(channel="phone_control", payload.op="action") result.
type screenActionResponse struct {
	OK               bool                `json:"ok"`
	Gated            bool                `json:"gated"`
	WaitingFor       string              `json:"waiting_for,omitempty"`
	Reason           string              `json:"reason,omitempty"`
	App              string              `json:"app,omitempty"`
	Detail           string              `json:"detail,omitempty"`
	Error            string              `json:"error,omitempty"`
	UIChanged        bool                `json:"ui_changed,omitempty"`
	CancelledOnPhone bool                `json:"cancelled_on_phone,omitempty"`
	PausedOnPhone    bool                `json:"paused_on_phone,omitempty"`
	Apps             []launchableAppInfo `json:"apps,omitempty"`
	Otp              *screenOtpInfo      `json:"otp,omitempty"`
	OverlayControl   overlayControlState `json:"overlay_control"`
}

// screenSessionRequest mirrors device.relay.call(channel="phone_control", payload.op="session") args.
type screenSessionRequest struct {
	TaskID             string `json:"task_id"`
	Status             string `json:"status,omitempty"`
	Step               int    `json:"step,omitempty"`
	Summary            string `json:"summary,omitempty"`
	WaitingFor         string `json:"waiting_for,omitempty"`
	ClearFlags         bool   `json:"clear_flags,omitempty"`
	RequiresForeground *bool  `json:"requires_foreground,omitempty"`
	HandoverHint       string `json:"handover_hint,omitempty"`
	HandoverTimeoutS   int    `json:"handover_timeout_s,omitempty"`
	App                string `json:"app,omitempty"`
}

// screenSessionResponse mirrors device.relay.call(channel="phone_control", payload.op="session") result.
type screenSessionResponse struct {
	TaskID         string              `json:"task_id,omitempty"`
	OverlayControl overlayControlState `json:"overlay_control"`
}

// otpConsumeRequest mirrors device.relay.call(channel="phone_control", payload.op="otp_consume") args.
type otpConsumeRequest struct {
	OtpID    string `json:"otp_id,omitempty"`
	AppHint  string `json:"app_hint,omitempty"`
	SinceMs  int64  `json:"since_ms,omitempty"`
	WindowMs int64  `json:"window_ms,omitempty"`
	Consume  bool   `json:"consume"`
}

// otpConsumeResponse mirrors device.relay.call(channel="phone_control", payload.op="otp_consume") result.
// Accepts both nested "otp" object and flat top-level OTP fields.
type otpConsumeResponse struct {
	OK              bool           `json:"ok"`
	Gated           bool           `json:"gated"`
	WaitingFor      string         `json:"waiting_for,omitempty"`
	Reason          string         `json:"reason,omitempty"`
	Error           string         `json:"error,omitempty"`
	Otp             *screenOtpInfo `json:"otp,omitempty"`
	Available       bool           `json:"available,omitempty"`
	OtpID           string         `json:"otp_id,omitempty"`
	Code            string         `json:"code,omitempty"`
	Sender          string         `json:"sender,omitempty"`
	PackageName     string         `json:"package_name,omitempty"`
	PostedAtMs      int64          `json:"posted_at_ms,omitempty"`
	RedactedPreview string         `json:"redacted_preview,omitempty"`
}

func (r otpConsumeResponse) resolvedOtp() *screenOtpInfo {
	if r.Otp != nil && (r.Otp.Available || r.Otp.Code != "") {
		return r.Otp
	}
	if r.Available || r.Code != "" {
		return &screenOtpInfo{
			Available:       r.Available || r.Code != "",
			OtpID:           r.OtpID,
			Code:            r.Code,
			Sender:          r.Sender,
			PackageName:     r.PackageName,
			PostedAtMs:      r.PostedAtMs,
			RedactedPreview: r.RedactedPreview,
		}
	}
	return nil
}

// remoteTask represents a Hub-hosted phone automation task managed by hubRunner.
type remoteTask struct {
	TaskID           string        `json:"task_id"`
	Status           string        `json:"status"`
	Conversation     string        `json:"conversation"`
	Goal             string        `json:"goal"`
	StartedAtMs      int64         `json:"started_at_ms"`
	RunID            string        `json:"run_id,omitempty"`
	Step             *int          `json:"step,omitempty"`
	Progress         string        `json:"progress,omitempty"`
	WaitingFor       string        `json:"waiting_for,omitempty"`
	HandoverPhase    string        `json:"handover_phase,omitempty"`
	HandoverMode     string        `json:"handover_mode,omitempty"`
	App              string        `json:"app,omitempty"`
	Question         string        `json:"question,omitempty"`
	Options          []string      `json:"options,omitempty"`
	Note             string        `json:"note,omitempty"`
	Reason           string        `json:"reason,omitempty"`
	Message          string        `json:"message,omitempty"`
	Answer           string        `json:"answer,omitempty"`
	Verified         *bool         `json:"verified,omitempty"`
	VerificationNote string        `json:"verification_note,omitempty"`
	Unconfirmed      []string      `json:"unconfirmed,omitempty"`
	FailureKind      string        `json:"failure_kind,omitempty"`
	Answerable       bool          `json:"answerable"`
	Steers           []remoteSteer `json:"steers,omitempty"`
	Changed          *bool         `json:"changed,omitempty"`
	ModelMode        string        `json:"model_mode,omitempty"`
}

type remoteSteer struct {
	MessageID string `json:"message_id"`
	State     string `json:"state"`
}

type taskListResponse struct {
	Tasks      []remoteTask `json:"tasks"`
	NextBefore string       `json:"next_before,omitempty"`
}

type answerResponse struct {
	TaskID   string `json:"task_id"`
	Accepted bool   `json:"accepted"`
}

type steerResponse struct {
	TaskID    string `json:"task_id"`
	MessageID string `json:"message_id"`
	Accepted  bool   `json:"accepted"`
}

type cancelResponse struct {
	TaskID   string `json:"task_id"`
	Accepted bool   `json:"accepted"`
	Status   string `json:"status,omitempty"`
}

type exportRecord struct {
	ExportFormat        int               `json:"exportFormat"`
	Partial             bool              `json:"partial"`
	IncludesScreenshots bool              `json:"includesScreenshots"`
	TaskID              string            `json:"task_id"`
	ConversationID      string            `json:"conversation_id"`
	RunID               string            `json:"run_id"`
	Run                 json.RawMessage   `json:"run"`
	Events              []json.RawMessage `json:"events"`
}

func isTerminalStatus(status string) bool {
	return status == "done" || status == "failed" || status == "cancelled"
}
