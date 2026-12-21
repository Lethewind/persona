// Package extwire is what the hub and the manager say to each other about the extensions, the connectors and the
// bots (docs/extensions/extensions.md "Who owns what"): the manager (internal/extmgr, in `personad assistant`) has all of them — the
// registry with its secrets, the programs, the connectors and their credentials, mail, the Feishu and WeChat bots —
// and answers their routes; the hub relays the apps' requests to it as they are and keeps the last of what the
// manager reports for the apps (features, the extensions' parts of the API). Both import this package, neither
// imports the other. The hub's program links everything this package imports, so it imports only contracts the hub
// may link (depguard.Shared): a type built on a manager-only contract (collabwire, say) belongs in that contract or in
// extmgr, not here (cmd/persona-hub TestPersonaHubDoesNotLinkTheManager).
package extwire

import (
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
)

const webBundleConsumeCopyRoute = "POST " + webBundleRuntimePath + "/copy-refs/{ref}/consume"

// Routes are the routes the manager answers (net/http patterns): the hub relays each request on them to the manager
// over a relay stream (RelayKind), so a response streams (SSE, a WebSocket) as it did. The manager registers these
// and no others (extmgr.TestRoutesAreTheWireOnes).
var Routes = []string{
	"/api/v1/extensions",
	"/api/v1/extensions/",
	"GET /api/v1/extensions/-/discover",
	"GET " + webBundlePath,
	"POST " + webBundlePath + "/authorize",
	"POST " + webBundlePath + "/revoke",
	"GET " + webBundleRuntimePath + "/payload",
	"POST " + webBundleRuntimePath + "/actions/{action}",
	webBundleConsumeCopyRoute,
	"POST " + webBundleRuntimePath + "/queries/{query}",
	"/api/v1/extensions/-/web-shells",
	RouteThemeTokens,
	RouteWebSurfaces,
	RouteWebSurfacePayload,
	"/api/v1/admin/extensions",
	"/api/v1/admin/extensions/",
	"/api/v1/plugins",
	"/api/v1/plugins/",
	"/api/v1/connectors",
	"/api/v1/connectors/",
	"/api/v1/bots/",
	// The meeting the owner sends the Feishu meeting bot into (feature lark_meeting_join).
	"POST /api/v1/meetings/lark/join",
	"GET /api/v1/meetings/lark/join/{id}",
	"GET /api/v1/meetings/lark/upcoming",
	"POST /api/v1/meetings/lark/calendar-grant",
	// The meetings the assistant joins and books, at any provider (feature meetings_join).
	"GET /api/v1/meetings/upcoming",
	"POST /api/v1/meetings/calendar-grant",
	"POST /api/v1/meetings/join",
	"GET /api/v1/meetings/joins/{id}",
	"DELETE /api/v1/meetings/joins/{id}",
	"GET /api/v1/meetings/bookings",
	"POST /api/v1/meetings/bookings",
	"DELETE /api/v1/meetings/bookings/{id}",
	"POST /api/v1/meetings/bookings/{id}/skip",
	"GET /api/v1/meetings/rules",
	"PUT /api/v1/meetings/rules",
	"/api/v1/channels/{id}/bind",
	"/api/v1/mail/",
	"GET /api/v1/settings/inbox-twin",
	"PUT /api/v1/settings/inbox-twin",
	"GET /api/v1/settings/collab",
	"PUT /api/v1/settings/collab",
	"GET /api/v1/settings/collab/lark",
	"PUT /api/v1/settings/collab/lark",
	"/api/v1/collab/",
	"/api/v1/imessage",
	"/api/v1/imessage/",
	"/api/v1/agents",
	"/api/v1/agents/",
	// The concrete Agents patterns also let scoped devices authorize against the hub's real relay mux.
	"GET /api/v1/agents",
	"GET /api/v1/agents/accounts/{source}/{accountId}/avatar",
	"GET /api/v1/agents/sessions",
	"GET /api/v1/agents/sessions/{id}",
	"GET /api/v1/agents/sessions/{id}/messages",
	"GET /api/v1/agents/sessions/{id}/avatar",
	"POST /api/v1/agents/sessions/{id}/messages",
	"POST /api/v1/agents/sessions/{id}/read",
	"/api/v1/messaging",
	"/api/v1/messaging/",
	"/api/v1/devices/{id}/widgets",
	"/api/v1/machines/{mid}/computer",
	"/api/v1/machines/{mid}/computer/",
	"/api/v1/machines/{mid}/browser",
	"/api/v1/machines/{mid}/browser/",
	"/api/v1/machines/{mid}/iphone",
	"/api/v1/machines/{mid}/iphone/",
	"/api/v1/machines/{mid}/cloud",
	"/api/v1/machines/{mid}/cloud/",
	"/api/v1/machines/{mid}/code-intel",
	"/api/v1/machines/{mid}/code-intel/",
	"/api/v1/machines/{mid}/desktop", // a Linux desktop's VNC (#18142)
	"/api/v1/iphone",
	"/api/v1/iphone/",
	"/api/v1/error-reports",
	"/api/v1/telemetry/web", // the web app's own timings, while the manager sends telemetry (feature telemetry)
	// the apps' Sentry SDK envelopes, while a backend for them is configured (feature telemetry_sdk)
	"/api/v1/telemetry/envelope",
	"/api/v1/subscriptions",
	"/api/v1/subscriptions/",
	"/api/v1/text-lookup",
	"/api/v1/text-lookup/",
	"/api/v1/avatars/",   // AvatarsRoute
	"/api/v1/map-tiles",  // MapTilesRoute
	"/api/v1/map-tiles/", // MapTileRoute
	// A Feishu document for the native reader, read through the manager's lark-cli (feature lark_docs, #22873). A Lark
	// gateway extension that takes the lark prefix answers it instead (migratablePrefixes).
	"GET /api/v1/lark/raw/documents/read",
	// The cross-extension read-only cursor (assistantwire.AggregateCursorPath): registered only while
	// assistant.aggregate_cursor is on; an extension's token reads it with agents.read.
	"GET /api/v1/assistant/extensions/aggregate-cursor",
}

// KeptRoutes are GET routes whose last answer the hub keeps and gives while the manager is away, so the apps keep
// drawing what the extensions put in them (their UI, themes, widgets, shortcuts, prompts) until it is back.
var KeptRoutes = []string{
	"/api/v1/extensions",
	"/api/v1/extensions/-/ui",
	"/api/v1/extensions/-/themes",
	"/api/v1/extensions/-/prompts",
	"/api/v1/extensions/-/widgets",
	"/api/v1/extensions/-/shortcuts",
	"/api/v1/extensions/-/triage-templates",
	"/api/v1/extensions/-/web-shells",
	"/api/v1/extensions/-/notification-categories",
}

// Headers the hub sets on a relayed request: who asked, as its auth found it. Any the client sent are dropped.
const (
	HeaderHub            = "X-Persona-Hub"
	HeaderClient         = "X-Persona-Client"      // sanitized client platform/version ("web/1", "ios-app/3.0+400", …)
	HeaderUIPlatform     = "X-Persona-UI-Platform" // the platform in the hub's kept UI list key
	HeaderUICapabilities = "X-Persona-UI-Capabilities"
	HeaderDevice         = "X-Persona-Device"          // the device token's id ("" for the master token)
	HeaderDeviceName     = "X-Persona-Device-Name"     // its name
	HeaderRole           = wire.HeaderRole             // full | answer | extension | … (the Go SDK has it too)
	HeaderPaired         = "X-Persona-Paired"          // "1": a pairing token, not one of the user's own signed-in apps
	HeaderExtension      = "X-Persona-Extension"       // an extension token's extension
	HeaderScopes         = "X-Persona-Scopes"          // its scopes, comma-separated
	HeaderOwner          = "X-Persona-Owner"           // "1": the master token over loopback (installing runs code here)
	HeaderAdmin          = "X-Persona-Admin"           // "1": a signed-in admin session (the admin UI's routes)
	HeaderRemote         = "X-Persona-Remote"          // the caller's address
	HeaderLoopbackOrigin = "X-Persona-Loopback-Origin" // loopback http://<host>:<port> origin, set only by the hub for local plaintext requests
	HeaderLang           = wire.HeaderLang             // the language the hub would answer it in
	// HeaderVoiceOriginDevice is sent by a voice extension on a live user-spoken delegation (POST .../messages or
	// POST /api/v1/assistant/conversations) to name the paired user device on the active voice WebSocket. The hub
	// strips it before relaying and accepts it only after verifying an active live voice /ws for that paired device.
	HeaderVoiceOriginDevice = "X-Persona-Voice-Origin-Device"
)

// Hub → manager.
const (
	// MethodAuthorize: Authorize → Authorized. An extension's token on one of the hub's own routes: the manager made
	// the token and says whose it is and whether its scopes open the route.
	MethodAuthorize = "extensions.authorize"
	// EventEmit: Emit, one-way: something the hub saw that the extensions subscribe to (agent.finished, agent.needs_you,
	// agent.changed).
	EventEmit = "extensions.emit"
	// EventErrorReports: ErrorReports, one-way: the hub's own errors (its log's error lines, panics it recovered),
	// sent only while the report's features have error_reports; the manager scrubs them like the apps' and gives
	// them to the extensions (docs/extensions/extensions.md "Error reports").
	EventErrorReports = "extensions.error_reports"
	// MethodHubCall: HubCall → the answer: what the hub's own features ask of the manager's (Hub*).
	MethodHubCall = "extensions.hub_call"
)

var (
	AuthorizeMethod = buswire.Method[Authorize, Authorized]{Name: MethodAuthorize}
	HubCallMethod   = buswire.Method[HubCall, HubCallResult]{Name: MethodHubCall}
)

// What the hub's own features ask of the manager (HubCall.Method).
const (
	// HubGitHubLogin: {} → {login}: the GitHub connector's signed-in login (the persona tiers).
	HubGitHubLogin = "github_login"
	// HubExtensionAuthLoopbackCallback: LoopbackAuthCallbackParams → LoopbackAuthCallbackResult.
	HubExtensionAuthLoopbackCallback = "extension_auth_loopback_callback"
)

// Manager → hub.
const (
	// EventReport: Report, one-way: what the hub shows of the extensions while it relays (and after, while the
	// manager is away). Whole each time.
	EventReport = "extensions.report"
	// EventLooksGone: LooksGone, one-way: an extension with looks was removed (after the report without them): a
	// chosen look of its that no one gives now goes back to the default.
	EventLooksGone = "extensions.looks_gone"
	// MethodAppCall is app.call (assistantwire.AppCall) with these apps.
)

// The hub's apps the manager calls (assistantwire.AppCall.AppID / Method).
const (
	AppHub = "hub"
	// HubPushBackground: {payload, devices} → {}: a silent push to those devices (an extension's widget).
	HubPushBackground = "push.background"
)

// Authorize is MethodAuthorize's params: the token's hash, and the route the request is for (its pattern on the
// hub's mux, its method and its escaped path: the one the hub relays, so the check is made on the route the request
// reaches).
type Authorize struct {
	Hash    string `json:"hash"`
	Pattern string `json:"pattern"`
	Method  string `json:"method"`
	Path    string `json:"path"`
}

// Authorized is MethodAuthorize's answer. OK false with Extension set: a live token without the scope (Scope says
// which); Extension "": no such token.
type Authorized struct {
	NotifyInstallation string   `json:"notify_installation,omitempty"`
	OK                 bool     `json:"ok"`
	Extension          string   `json:"extension,omitempty"`
	Name               string   `json:"name,omitempty"`
	Scopes             []string `json:"scopes,omitempty"`
	Scope              string   `json:"scope,omitempty"`
	// Owner is the token's Assistant's current trust verdict, if reported.
	Owner OwnerVerdict `json:"owner,omitzero"`
}

// OwnerVerdict retains all three states of the optional JSON owner boolean.
type OwnerVerdict uint8

const (
	OwnerUnreported OwnerVerdict = iota // a legacy reply or an unknown token
	OwnerThirdParty                     // owner: false
	OwnerConfirmed                      // owner: true
)

func (v OwnerVerdict) MarshalJSON() ([]byte, error) {
	switch v {
	case OwnerUnreported:
		return []byte("null"), nil
	case OwnerThirdParty:
		return []byte("false"), nil
	case OwnerConfirmed:
		return []byte("true"), nil
	default:
		return nil, fmt.Errorf("invalid extension owner verdict %d", v)
	}
}

func (v *OwnerVerdict) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "null":
		*v = OwnerUnreported
	case "false":
		*v = OwnerThirdParty
	case "true":
		*v = OwnerConfirmed
	default:
		return fmt.Errorf("extension owner verdict must be a boolean")
	}
	return nil
}

// Emit is EventEmit's params.
type Emit struct {
	Event  string          `json:"event"`
	Params json.RawMessage `json:"params"`
}

// WebTelemetry is POST /api/v1/telemetry/web's body: the web app's own timings, numbers only (internal/telemetry's
// WebMeasure says which names and ranges it records), or its own spans (internal/telemetry's WebSpans says which it
// sends). {"spans": []} only asks for the trace ratio.
type WebTelemetry struct {
	Measures []WebMeasure `json:"measures"`
	Spans    []WebSpan    `json:"spans,omitempty"`
}

// WebSpan is one of the web app's spans (docs/web/web.md "Telemetry"): its W3C trace id (32 lowercase hex), span id and
// parent's span id (16), its kind ("page", "op", "http", "long_frame", "net" or "probe") and name, its start in Unix
// milliseconds and its length in milliseconds, how it ended ("ok", "failed", "timeout", "hidden" or "cancelled"), and
// its attributes, each a string or a number.
type WebSpan struct {
	TraceID  WebTraceID    `json:"trace_id"`
	SpanID   WebSpanID     `json:"span_id"`
	ParentID WebSpanID     `json:"parent_id,omitempty"`
	Kind     WebSpanKind   `json:"kind"`
	Name     string        `json:"name"`
	Start    float64       `json:"start"`
	Duration float64       `json:"duration"`
	Status   WebSpanStatus `json:"status,omitempty"`
	Attrs    WebSpanAttrs  `json:"attrs,omitempty"`
}

// WebMeasure is one of them: "ttfb", "dom_ready", "load", "lcp", "inp" or "long_frame" in milliseconds, or "cls",
// the cumulative layout shift in thousandths.
type WebMeasure struct {
	Name  string `json:"name"`
	Value int64  `json:"value"`
}

// WebSpanKind is what a web span measured: a page view, an operation, a request, a long animation frame, the page's
// link (net: the connection changed, an offline stretch, a dropped socket until it was back, a retried request), or the
// page's layout probe (one forced layout and the page's counts, once a minute).
type WebSpanKind string

const (
	WebSpanPage      WebSpanKind = "page"
	WebSpanOp        WebSpanKind = "op"
	WebSpanHTTP      WebSpanKind = "http"
	WebSpanLongFrame WebSpanKind = "long_frame"
	WebSpanNet       WebSpanKind = "net"
	WebSpanProbe     WebSpanKind = "probe"
)

// Valid says whether k is one of the six.
func (k WebSpanKind) Valid() bool {
	switch k {
	case WebSpanPage, WebSpanOp, WebSpanHTTP, WebSpanLongFrame, WebSpanNet, WebSpanProbe:
		return true
	}
	return false
}

// WebSpanStatus is how a web span ended; "" when the page did not say.
type WebSpanStatus string

const (
	WebSpanOK        WebSpanStatus = "ok"
	WebSpanFailed    WebSpanStatus = "failed"
	WebSpanTimeout   WebSpanStatus = "timeout"
	WebSpanHidden    WebSpanStatus = "hidden"
	WebSpanCancelled WebSpanStatus = "cancelled"
)

// Valid says whether s is one of the five.
func (s WebSpanStatus) Valid() bool {
	switch s {
	case WebSpanOK, WebSpanFailed, WebSpanTimeout, WebSpanHidden, WebSpanCancelled:
		return true
	}
	return false
}

// WebSpanAttrs are a web span's attributes by name, each a JSON string or number: which of them leave, and with what
// values, is internal/telemetry's allowlist (testdata/allowlist.txt).
type WebSpanAttrs map[string]json.RawMessage

// WebTraceID is a W3C trace id as the web app writes one: 32 lowercase hex characters, not all zeros.
type WebTraceID string

// WebSpanID is a W3C span id as the web app writes one: 16 lowercase hex characters, not all zeros.
type WebSpanID string

// WebTelemetryReply is its answer: whether the manager sends telemetry, how many of the measures or spans it recorded,
// the share of its operations the page traces (the ratio the server's own sampler keeps a trace it starts at), and
// whether this device sent more spans this minute than the manager takes.
type WebTelemetryReply struct {
	Enabled    bool    `json:"enabled"`
	Recorded   int     `json:"recorded"`
	TraceRatio float64 `json:"trace_ratio"`
	Throttled  bool    `json:"throttled,omitempty"`
}

// ErrorReports is EventErrorReports' params.
type ErrorReports struct {
	Reports []wire.ErrorReport `json:"reports"`
}

// HubCall is MethodHubCall's params.
type HubCall struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// HubCallResult is the JSON reply selected by HubCall.Method. Each nested method
// keeps its own result shape and the bus carries it without an extra envelope.
type HubCallResult json.RawMessage

func (r HubCallResult) MarshalJSON() ([]byte, error) {
	return json.RawMessage(r).MarshalJSON()
}

func (r *HubCallResult) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(r).UnmarshalJSON(data)
}

// Report is EventReport's params.
type Report struct {
	// Features are the extensions' features the apps see beside the hub's (hello, health).
	Features []string `json:"features,omitempty"`
	// APIs are the parts of the app's API under /api/v1/<prefix>/ the running extensions serve.
	APIs []APIPrefix `json:"apis,omitempty"`
	// Machines are what the hub shows on each machine of the built-in extensions (cua, ego).
	Machines map[string]MachineExtras `json:"machines,omitempty"`
	// ScreenKeepAwake: a Mac whose screen the app watches stays awake meanwhile (the plugin cua's setting).
	ScreenKeepAwake bool `json:"screen_keep_awake,omitempty"`
	// Looks are the looks of the extensions that are on (docs/extensions/extensions.md "Avatars"), with their files: the hub serves
	// them as persona packages beside its own.
	Looks []LookPackage `json:"looks,omitempty"`
	// WebShells are lightweight descriptors of enabled extensions' static Web/Desktop shells (docs/extensions/extensions.md "Web shells", #15396).
	// File bytes stay out of Report to remain well below bus.MaxMessage; the hub fetches a bundle on demand via HubWebShellBundle.
	WebShells []WebShellRef `json:"web_shells,omitempty"`
	// BotIdentities identify enabled bots for cross-manager conflict warnings. Never include credentials.
	BotIdentities []BotIdentity `json:"bot_identities,omitempty"`
	// EventsDeclared: APIs carry the types each extension declares for api.broadcast (APIPrefix.Events), and the hub
	// passes the manager's messages of those types only. An older manager's report has none: the hub cannot tell its
	// extensions' types, and passes any type but its own from it.
	EventsDeclared bool `json:"events_declared,omitempty"`
	// PushGradingDeclared: PushGradingExtensions lists every enabled, compatible extension on this manager currently
	// granted the push.grading scope. The hub prunes any stored push grading layer of this manager whose extension is
	// absent, so disabling, uninstalling or dropping the scope restores the owner's settings. Older managers omit this
	// flag and their layers are left untouched across rolling upgrades.
	PushGradingDeclared   bool     `json:"push_grading_declared,omitempty"`
	PushGradingExtensions []string `json:"push_grading_extensions,omitempty"`
	// Modules are the approved installed extensions that supply a module (modapi.ExtensionModules, #16254), each
	// with whether it supplies module.<id> now. The hub reads them from the default manager only, while it is connected
	// and its hello carries the modules marker: On adds module.<id> to the features, !On removes the built-in module's
	// flag of the same id (the installed provider decides). An older manager sends none, and an older hub ignores them.
	Modules []ModuleProvider `json:"modules,omitempty"`
	// InboxAgentPrefixesDeclared: InboxAgentPrefixes lists the active trigger prefixes configured on this manager's
	// Lark extension (empty falls back to "/agent"). InboxAgentPrefixesUnreadable means extension settings could not
	// be loaded or parsed, so restricted inbox replies targeting this manager fail closed. Older managers omit
	// InboxAgentPrefixesDeclared and fall back to "/agent" at the hub.
	InboxAgentPrefixesDeclared   bool     `json:"inbox_agent_prefixes_declared,omitempty"`
	InboxAgentPrefixes           []string `json:"inbox_agent_prefixes,omitempty"`
	InboxAgentPrefixesUnreadable bool     `json:"inbox_agent_prefixes_unreadable,omitempty"`
	// NotifyCategoriesDeclared: NotifyCategories lists every enabled extension's declared notification categories
	// (contributes.notification_categories, #13402) with the owner's current contribution switch and the category's
	// priority, titles in the manager's default language. The hub resolves POST /api/v1/notify's `category` against
	// the report of the caller's manager: a switched-off category is muted, and the priority is the alert's default
	// push level. An older manager omits both fields, so the hub checks categories neither and accepts them as today.
	NotifyCategoriesDeclared bool                     `json:"notify_categories_declared,omitempty"`
	NotifyCategories         []ExtensionAlertCategory `json:"notify_categories,omitempty"`
	// VoiceExtensionsDeclared: VoiceExtensions lists every enabled extension on this manager whose kind is "voice"
	// (built-in voice, hub.json voice, or installed voice package). The hub uses this list so only genuine voice
	// extensions can track live voice WebSocket calls and attribute voice-delegated turns to the live paired device.
	// Older managers omit VoiceExtensionsDeclared and fall back to matching only "voice".
	VoiceExtensionsDeclared bool     `json:"voice_extensions_declared,omitempty"`
	VoiceExtensions         []string `json:"voice_extensions,omitempty"`
}

// ModuleID is a module's id (module.<id> is its flag).
type ModuleID string

// ModuleProvider is one approved installed extension's module in Report.Modules.
type ModuleProvider struct {
	// ID is the module's id (and the extension's).
	ID ModuleID `json:"id"`
	// On: the extension is enabled, every contribution the module needs is on, and the modules setting leaves it on.
	On bool `json:"on"`
}

// BotIdentity is a platform's stable identifier, not a display name or an authentication token.
type BotIdentity struct {
	Kind string `json:"kind"` // feishu or wechat
	ID   string `json:"id"`   // Feishu app ID or the bound WeChat user's ID
}

// LookPackage is one extension's look: the manifest's item and the files it names (SVGs cleaned).
type LookPackage struct {
	Extension     string            `json:"extension"`
	ExtensionName string            `json:"extension_name"`
	Version       string            `json:"version"`
	Item          json.RawMessage   `json:"item"`
	Files         map[string][]byte `json:"files"`
}

// WebShellRef is one extension's validated static Web/Desktop shell descriptor (metadata + content digest only).
type WebShellRef struct {
	Extension     string            `json:"extension"`
	ExtensionName string            `json:"extension_name"`
	Version       string            `json:"version"`
	Item          wire.WebShellItem `json:"item"`
	Digest        string            `json:"digest"`
}

// WebShellBundle is HubWebShellBundle's answer: the validated static files of one web shell.
type WebShellBundle struct {
	Extension     string            `json:"extension"`
	ExtensionName string            `json:"extension_name"`
	Version       string            `json:"version"`
	Item          wire.WebShellItem `json:"item"`
	Digest        string            `json:"digest"`
	Files         map[string][]byte `json:"files"`
}

// WebShellView is an installed Web/Desktop shell entry as Web Settings lists it.
type WebShellView struct {
	Extension     string          `json:"extension"`
	ExtensionName string          `json:"extension_name"`
	Version       string          `json:"version"`
	ID            wire.WebShellID `json:"id"`
	Key           string          `json:"key"`
	Name          string          `json:"name"`
	Description   string          `json:"description,omitempty"`
	Manager       string          `json:"manager,omitempty"`
}

// WebShellsResponse is the JSON answer of GET /api/v1/extensions/-/web-shells.
type WebShellsResponse struct {
	WebShells []WebShellView `json:"web_shells"`
}

// APIPrefix is one extension's part of the API. Receipts: the sends under it the hub keeps a receipt for, as for its
// own (GET /api/v1/ops/{id}).
type APIPrefix struct {
	Prefix   string       `json:"prefix"`
	Routes   []string     `json:"routes,omitempty"`
	Receipts []APIReceipt `json:"receipts,omitempty"`
	// Events are the types its api.broadcast sends the apps: the hub passes on a manager's message of such a type
	// (besides the managers' own types) only from the manager whose extension declares it.
	Events []string `json:"events,omitempty"`
}

// MachineExtras is one machine's computer (Cua), browser (ego), paired iPhones' (iphone) and Linux desktop state, nil
// when not on.
type MachineExtras struct {
	Computer json.RawMessage `json:"computer,omitempty"`
	Browser  json.RawMessage `json:"browser,omitempty"`
	IPhone   json.RawMessage `json:"iphone,omitempty"`
	// Desktop: a Linux or Windows computer's VNC, while the screen-share module is on.
	Desktop *proto.Desktop `json:"desktop,omitempty"`
	// ScreenPort: the computer's screen may be opened (the plugin cua or ego is on for it, or it is a Linux or Windows
	// computer whose loopback VNC answered while the screen-share module is on).
	ScreenPort bool `json:"screen_port,omitempty"`
}

// Setting is one of the manager's persona_settings entries (HubSettingsList).
type Setting struct {
	Key     string   `json:"key"`
	Title   string   `json:"title"`
	About   string   `json:"about"`
	Value   string   `json:"value,omitempty"`
	Actions []string `json:"actions"`
}

// More of what the hub asks of the manager (HubCall.Method).
const (
	// HubSettingsList: {} → {settings: [Setting]}: the manager's persona_settings entries (mail, sources' rules).
	HubSettingsList = "settings.list"
	// HubSettingsTool: {machine_id, session_id, arguments} → {text}: persona_settings on one of them (the card is the
	// hub's: the manager asks HubWaitInteraction).
	HubSettingsTool = "settings.tool"
	// HubClarificationTake: {proof} → ClarificationProof: consume a one-time,
	// card/text/conversation-bound channel clarification proof before session.send_once.
	HubClarificationTake = "approval_clarification.take"
	// HubKBArchives, … see the routes.
	// HubAudit: Audit → {}: a request of an extension's token the hub refused, for that extension's audit in its manager
	// (plugin_audit). The manager takes the actions below only.
	HubAudit = "audit"
	// HubWebShellBundle: {extension, id} → WebShellBundle: read one validated web shell's static bundle on demand.
	HubWebShellBundle = "web_shell.bundle"
)

// What the hub records with HubAudit (Audit.Action).
const (
	// AuditPermissionModeRefused: {machine_id, session_id, reason}: a permission mode change it may not make (not a
	// conversation it opened, without agents.permission_mode, or with more than the permission mode).
	AuditPermissionModeRefused = "permission_mode_refused"
	// AuditTerminalControlRefused: {route, path}: a request with terminal control characters, which an extension may
	// not send (hub's terminal_controls.go).
	AuditTerminalControlRefused = "terminal_control_refused"
	// AuditSecretHandoffRefused: {interaction_id, machine_id, session_id, role, reason, device_name?}: an approval of a
	// hand-off card from a device or client that may not give one (hub's secret_handoff.go). Extension is a provider
	// the card hands a value from and Actor who tried ("device:<id>", "extension:<id>", "hub token"); the card's
	// variables, references and values are not in it.
	AuditSecretHandoffRefused = "secret_handoff_approve_refused"
)

// Audit is HubAudit's params: what extension Extension's token was refused, or (AuditSecretHandoffRefused) whose
// approval of a card handing over a value of provider Extension was. Detail holds ids and reasons only.
type Audit struct {
	Extension string         `json:"extension"`
	Action    string         `json:"action"`
	Actor     string         `json:"actor,omitempty"`
	Detail    map[string]any `json:"detail,omitempty"`
}

// More of the hub's apps the manager calls.
const (
	// HubPushLocalized: {payloads: {lang: payload}} → {}: a push to every device in its language. A device whose language
	// has no payload gets the fallback's (en), else the default's (zh-Hans), else the first by code; none at all is an error.
	HubPushLocalized = "push.localized"
	// HubMailTargets: {} → {targets}: the languages the devices want mail translated into.
	HubMailTargets = "push.mail_targets"
	// HubTokenRevoked: {hash} → {}: the manager dropped its extension token of that hash (Authorize's): the hub ends at
	// once what the token has open through it (the calls and WebSockets on the relay streams to the manager), as for a
	// revoked device.
	HubTokenRevoked = "extensions.token_revoked"
	// HubMachinesPairLink: {extension, request} → wire.MachinesPairLinkResult: creates a pending link computer (or
	// re-issues a pairing code for an existing pending one) and returns a one-time persona://link?... URL.
	HubMachinesPairLink = "machines.pair_link"
	// HubMachinesStatus: {extension, request} → wire.MachinesStatusResult: returns the current connection and
	// confirmation status of a computer.
	HubMachinesStatus = "machines.status"
	// HubDeviceRelayDevices: {extension, request} → wire.DeviceRelayDevicesResult: lists online paired
	// full-access devices advertising a named relay channel over /api/v1/ws.
	HubDeviceRelayDevices = "device.relay.devices"
	// HubDeviceRelayCall: {extension, request} → wire.DeviceRelayCallResult: relays an opaque JSON payload
	// to one specific paired device on a named channel without cross-device fallback.
	HubDeviceRelayCall = "device.relay.call"
	// HubDeviceRelayCancel: {extension, request} → wire.DeviceRelayCancelResult: cancels an in-flight relay
	// call owned by the calling extension.
	HubDeviceRelayCancel = "device.relay.cancel"
	// HubViewLinkMint: {ttl_seconds?} → {token, expires_at}: mints a short-lived read-only view link token
	// (jv_...) for owner-only private channel links; cannot be exchanged for a permanent credential.
	HubViewLinkMint = "auth.view_link"
	// HubMachinesExec: {extension, request} → wire.MachinesExecResult: executes a confirmed command on an online,
	// confirmed computer owned by the calling manager (#16741).
	HubMachinesExec = "machines.exec"
)

// MethodAccept: {id} → {}: the hub holds a request for the manager (a relayed route): it dials the relay with the id.
const MethodAccept = "extensions.accept"

var AcceptMethod = buswire.Method[Accept, buswire.None]{Name: MethodAccept}

// RelayID identifies the pending extension relay.
type RelayID string

// Accept is the request to take a pending extension relay.
type Accept struct {
	ID RelayID `json:"id"`
}

// LooksGone is EventLooksGone's params: the removed extension's looks' ids.
type LooksGone struct {
	IDs []string `json:"ids"`
}

// MessagingEventType names a manager push about a messaging source (docs/extensions/extension-messaging.md).
type MessagingEventType string

// EventMessagingChanged tells the apps to read GET /api/v1/messaging again: a source's settings or conversations
// changed.
const EventMessagingChanged MessagingEventType = "messaging"

// MessagingChangedEvent is the messaging push the manager broadcasts; on the wire
// {"type":"messaging","source":...,"conversations":[...],"settings_changed"?}, the same shape an extension source
// pushes.
type MessagingChangedEvent struct {
	Type            MessagingEventType `json:"type"`
	Source          string             `json:"source"`
	Conversations   []string           `json:"conversations"`
	SettingsChanged bool               `json:"settings_changed,omitempty"`
}

// The collaboration routes' results (GET /api/v1/collab/groups and the rest) are collabwire's (GroupsResult,
// MemberResult, RunResult, RelayResult), not this package's: the hub links everything extwire imports, and collabwire
// is not a package the hub may link (cmd/persona-hub TestPersonaHubDoesNotLinkTheManager). Put a new collaboration
// result in collabwire or extmgr.
