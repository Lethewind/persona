package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/netproxy"
	"github.com/nwverse/persona/server/internal/proto"
	"golang.org/x/net/http/httpguts"
)

// ---- the app's API ----

type LauncherInput struct {
	Kind                   string                  `json:"kind"`
	Agent                  string                  `json:"agent"`
	API                    string                  `json:"api"`
	Name                   string                  `json:"name"`
	Fallbacks              *[]proto.FallbackTarget `json:"fallbacks"`
	BaseURL                string                  `json:"base_url"`
	Model                  string                  `json:"model"`
	SmallModel             string                  `json:"small_model"`
	SubagentModel          string                  `json:"subagent_model"`
	CustomModel            string                  `json:"custom_model"`
	CustomModelName        string                  `json:"custom_model_name"`
	CustomModelDescription string                  `json:"custom_model_description"`
	Args                   []string                `json:"args"`
	APIKey                 *string                 `json:"api_key"` // nil or "" on an update keeps the key
	// Local and Program are a launcher that is the computer's own CLI (models_launchers_local.go); nil (an app from
	// before them) keeps what is stored.
	Local   *bool   `json:"local"`
	Program *string `json:"program"`
	// APIKeyReference is a reference to a provider extension's secret in place of the key (launcher_secrets.go); nil
	// or "" keeps the key, and a key given later replaces it.
	APIKeyReference *string `json:"api_key_reference"`
	Auth            string  `json:"auth"` // api_key (x-api-key, the default) or bearer (Authorization: Bearer)
	// Preset is the provider it is added from (GET /api/v1/launchers/presets): what is left empty is filled in, the
	// name too (POST only).
	Preset string `json:"preset,omitempty"`
	// DisplayName is the name shown, any language; nil on an update keeps it; empty on a provider the hub names from a preset is the preset's name.
	DisplayName *string `json:"display_name"`
	// DefaultPermissionMode (PUT on a Cursor launcher): the default permission mode for new Cursor sessions.
	DefaultPermissionMode *string `json:"default_permission_mode,omitempty"`
	// Assign (POST only): the categories (assistant, agent.new) to put on the new provider, each only while it is
	// still at its default (docs/assistant/onboarding.md 5.4).
	Assign []string `json:"assign,omitempty"`

	// #2455's fields (proto.ManagedLauncher). Each is a pointer: left out (an app from before them) keeps what is
	// stored on an update. Headers "" clears them; like the key they are sealed and never sent back.
	Models        *[]proto.ProviderModel `json:"models"`
	OpusModel     *string                `json:"opus_model"`
	SonnetModel   *string                `json:"sonnet_model"`
	HaikuModel    *string                `json:"haiku_model"`
	FableModel    *string                `json:"fable_model"`
	SubagentForce *bool                  `json:"subagent_force"`
	Headers       *string                `json:"headers"`
	Env           *string                `json:"env"` // one NAME=value a line (#5953); "" clears it; sealed like Headers
	Proxy         *string                `json:"proxy"`
	ProxyChanged  bool                   `json:"proxy_changed,omitempty"`
	NoProxy       *string                `json:"no_proxy"`
	TimeoutMS     *int                   `json:"timeout_ms"`
	CompactWindow *int                   `json:"compact_window"`
	MaxContext    *int                   `json:"max_context"`

	CodexProvider *proto.CodexProviderOptions `json:"codex_provider,omitempty"`
	// DisableOneMillionSuffix opts out of the node's automatic "[1m]" marker for a relay whose catalog uses bare IDs.
	DisableOneMillionSuffix *bool   `json:"disable_one_million_suffix"`
	Effort                  *string `json:"effort"`
	// ViaMachine (kind api): the computer that sends its requests (models_via.go); nil keeps it, "" this manager.
	ViaMachine *string `json:"via_machine"`

	// The device scope (models_launchers_scope.go); left out keeps what is stored.
	scopeInput

	// keyRefSealed and machineRefsSealed are the references above, checked and sealed (sealKeyReferences).
	keyRefSealed      string
	machineRefsSealed map[string]string
	// modelsNamed: for each of Models, whether the body named any of reportedKeys for it (false or null too), as the
	// web does and older apps never do (keepReported).
	modelsNamed []bool
	// modelsReportedModelNamed: for each of Models, whether the body explicitly named "reported_model" (including ""
	// to clear it), so older clients that omit the key keep the stored value while newer clients can clear or edit it.
	modelsReportedModelNamed []bool
}

// UnmarshalJSON decodes the body as usual and notes which models name a field of a gateway's report (modelsNamed)
// or explicitly name "reported_model" (modelsReportedModelNamed).
func (in *LauncherInput) UnmarshalJSON(b []byte) error {
	type plain LauncherInput
	if err := json.Unmarshal(b, (*plain)(in)); err != nil {
		return err
	}
	var raw struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	in.modelsNamed = nil
	in.modelsReportedModelNamed = nil
	if json.Unmarshal(b, &raw) == nil {
		for _, m := range raw.Models {
			named := false // the keys as encoding/json matches them, in any case
			reportedNamed := false
			for k := range m {
				named = named || slices.ContainsFunc(reportedKeys, func(r string) bool { return strings.EqualFold(k, r) })
				reportedNamed = reportedNamed || strings.EqualFold(k, "reported_model")
			}
			in.modelsNamed = append(in.modelsNamed, named)
			in.modelsReportedModelNamed = append(in.modelsReportedModelNamed, reportedNamed)
		}
	}
	return nil
}

// hasManagedPayload reports whether the decoded PUT body carries any managed-provider field beyond
// Name and DefaultPermissionMode, so legacy Cursor PUT requests carrying only removed fields
// (such as assistant_enabled) can be ignored cleanly without treating them as managed-provider edits.
func (in LauncherInput) hasManagedPayload() bool {
	in.Name = ""
	in.DefaultPermissionMode = nil
	in.modelsNamed = nil
	in.modelsReportedModelNamed = nil
	return !reflect.ValueOf(in).IsZero()
}

// checkEffort: a thinking level Claude Code takes (CLAUDE_CODE_EFFORT_LEVEL), or none. whose is the error's key
// (err_effort_<whose>: default, model, model_default), model the model it names.
func checkEffort(whose, model, e string) error {
	if e == "" || slices.Contains(proto.EffortLevels, e) {
		return nil
	}
	return i18n.Err("assistant-models_launchers.err_effort_"+whose, i18n.Args{"model": model, "effort": strconv.Quote(e), "levels": strings.Join(proto.EffortLevels, " / ")})
}

// checkGateway is a gateway's base URL: http(s), a host, nothing that carries a credential.
func checkGateway(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return i18n.Err("assistant-models_launchers.err_base_url")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return i18n.Err("assistant-models_launchers.err_base_url_parts")
	}
	return nil
}

// reservedHeaders are credentials or protocol fields owned by the request builders. User-Agent remains intentionally
// configurable; all other arbitrary HTTP field names follow the standard token and value rules.
var reservedHeaders = map[string]bool{
	"host": true, "content-length": true, "content-type": true, "authorization": true, "x-api-key": true,
	"anthropic-version": true, "accept": true, "accept-encoding": true, "connection": true, "transfer-encoding": true,
	"proxy-authorization": true, "trailer": true, "upgrade": true,
}

// checkHeaders: one "Name: value" a line (ANTHROPIC_CUSTOM_HEADERS); the error never quotes a value.
func checkHeaders(raw string) error {
	for i, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			return i18n.Err("assistant-models_launchers.err_header_line", i18n.Args{"line": i + 1})
		}
		if reservedHeaders[strings.ToLower(name)] {
			return i18n.Err("assistant-models_launchers.err_header_reserved", i18n.Args{"name": name})
		}
	}
	return nil
}

// envLimit is how many NAME=value lines a provider's env takes (checkEnv).
const envLimit = 50

func trimEnvLine(line string) string {
	return strings.TrimFunc(line, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
}

// CheckEnv: one NAME=value a line ("export " before it is fine), NAME a shell variable's name; a line starting with #
// is a comment. The rules of the node's envLine (node/launcherenv.go) and the web's envProblem. The error never quotes
// a line: a value may be a secret.
func CheckEnv(raw string) error {
	lines := 0
	for i, line := range strings.Split(raw, "\n") {
		line = trimEnvLine(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines++
		name, _, ok := strings.Cut(exportPrefix.ReplaceAllString(line, ""), "=")
		if !ok || !envName.MatchString(strings.TrimSpace(name)) || strings.ContainsRune(line, 0) {
			return i18n.Err("assistant-models_launchers.err_env_line", i18n.Args{"line": i + 1})
		}
		if lines > envLimit {
			return i18n.Err("assistant-models_launchers.err_env_limit")
		}
	}
	return nil
}

var exportPrefix = lazyre.New(`^export\s+`)

var envName = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)

// checkModelFields are the sub-agent and custom model fields, checked for every launcher that launches Claude Code.
func (in LauncherInput) checkModelFields() error {
	for _, v := range []struct{ name, value string }{{"err_subagent_model_long", in.SubagentModel}, {"err_custom_model_long", in.CustomModel}} {
		if len(strings.TrimSpace(v.value)) > 200 {
			return i18n.Err("assistant-models_launchers." + v.name)
		}
	}
	if in.CustomModelName == "" && in.CustomModelDescription != "" {
		return i18n.Err("assistant-models_launchers.err_custom_model_name")
	}
	return nil
}

func (in LauncherInput) CheckProvider() error {
	if in.Models != nil {
		seen := map[string]bool{}
		for _, m := range *in.Models {
			id := strings.TrimSpace(m.ID)
			if id == "" {
				return i18n.Err("assistant-models_launchers.err_model_no_id")
			}
			if seen[id] {
				return i18n.Err("assistant-models_launchers.err_model_duplicate", i18n.Args{"model": id})
			}
			seen[id] = true
			if m.ContextWindow < 0 {
				return i18n.Err("assistant-models_launchers.err_model_context_negative", i18n.Args{"model": id})
			}
			if m.MaxOutputTokens < 0 {
				return i18n.Err("assistant-models_launchers.err_model_output_negative", i18n.Args{"model": id})
			}
			for _, e := range m.Efforts {
				if e == "" {
					return i18n.Err("assistant-models_launchers.err_model_effort_empty", i18n.Args{"model": id})
				}
				if err := checkEffort("model", id, e); err != nil {
					return err
				}
			}
			if err := checkEffort("model_default", id, m.DefaultEffort); err != nil {
				return err
			}
			if m.DefaultEffort != "" && len(m.Efforts) > 0 && !slices.Contains(m.Efforts, m.DefaultEffort) {
				return i18n.Err("assistant-models_launchers.err_model_default_effort_unlisted", i18n.Args{"model": id})
			}
			if err := checkReportedModel(id, m.ReportedModel); err != nil {
				return err
			}
		}
	}
	if in.Effort != nil {
		if err := checkEffort("default", "", *in.Effort); err != nil {
			return err
		}
	}
	for _, v := range []struct {
		key   string
		value *int
	}{{"err_timeout_negative", in.TimeoutMS}, {"err_compact_window_negative", in.CompactWindow}, {"err_max_context_negative", in.MaxContext}} {
		if v.value != nil && *v.value < 0 {
			return i18n.Err("assistant-models_launchers." + v.key)
		}
	}
	if in.Headers != nil {
		if err := checkHeaders(*in.Headers); err != nil {
			return err
		}
	}
	if in.Env != nil {
		if err := CheckEnv(*in.Env); err != nil {
			return err
		}
	}
	for _, v := range []*string{in.OpusModel, in.SonnetModel, in.HaikuModel, in.FableModel} {
		if v != nil && len(strings.TrimSpace(*v)) > 200 {
			return i18n.Err("assistant-models_launchers.err_tier_model_long")
		}
	}
	if in.Proxy != nil {
		if err := checkProxyURL(*in.Proxy); err != nil {
			return err
		}
	}
	return nil
}

// applyProvider writes the #2455 fields given into s (headers apart: they are sealed by the caller).
func (in LauncherInput) applyProvider(s *StoredLauncher) {
	str := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	num := func(dst *int, v *int) {
		if v != nil {
			*dst = *v
		}
	}
	if in.Models != nil {
		var models []proto.ProviderModel
		saved := savedProviderModels(*s)
		for i, m := range *in.Models {
			m.ID, m.Name = strings.TrimSpace(m.ID), strings.TrimSpace(m.Name)
			m.ReportedModel = strings.TrimSpace(m.ReportedModel)
			reportedNamed := i < len(in.modelsReportedModelNamed) && in.modelsReportedModelNamed[i]
			if m.ReportedModel == "" && !reportedNamed {
				m.ReportedModel = saved[m.ID].ReportedModel
			}
			m.Manual = m.Manual || saved[m.ID].Manual
			models = append(models, keepReported(m, s.Models, i < len(in.modelsNamed) && in.modelsNamed[i]))
		}
		s.Models = models
	}
	str(&s.OpusModel, in.OpusModel)
	str(&s.SonnetModel, in.SonnetModel)
	str(&s.HaikuModel, in.HaikuModel)
	str(&s.FableModel, in.FableModel)
	str(&s.Proxy, in.Proxy)
	str(&s.NoProxy, in.NoProxy)
	str(&s.Effort, in.Effort)
	num(&s.TimeoutMS, in.TimeoutMS)
	num(&s.CompactWindow, in.CompactWindow)
	num(&s.MaxContext, in.MaxContext)
	if in.DisableOneMillionSuffix != nil {
		s.DisableOneMillionSuffix = *in.DisableOneMillionSuffix
	}
	if in.SubagentForce != nil {
		s.SubagentForce = *in.SubagentForce
	}
	// thinking levels in the words this provider's agent or API takes, kept with the models or not: the kind or agent
	// may have changed
	vocab := ProviderEffortVocab(s.Kind, s.AgentType())
	s.Models = slices.Clone(s.Models) // an update's are the stored record's until now
	for i := range s.Models {
		s.Models[i] = SettleSavedEfforts(s.Models[i], vocab)
	}
}

var errNoPreset = i18n.Err("assistant-models_launchers.err_no_preset")

// maxDisplayName is how long a provider's display name may be, in characters (err_display_name).
const maxDisplayName = 64

// gatewayHost is the host of a provider's Base URL, lower case; "" without one.
func gatewayHost(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// onlyHost says whether a bypass list names host and nothing else, as iOS reads No Proxy back.
func onlyHost(list, host string) bool {
	hosts := strings.FieldsFunc(strings.ToLower(list), func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	return host != "" && len(hosts) == 1 && hosts[0] == host
}

// followGatewayHostChange keeps a bypass list that named only the old gateway's host attached to the new address.
// An explicit empty or broader list is left alone. The same calculation is used by SaveLauncher and draft probes.
func followGatewayHostChange(noProxy, nextBase, previousBase string, changed bool) string {
	if changed && nextBase != previousBase && onlyHost(noProxy, gatewayHost(previousBase)) {
		return gatewayHost(nextBase)
	}
	return noProxy
}

func (in LauncherInput) Check() error {
	if proto.IsExternalLauncher(in.Name) {
		return i18n.Err("external-adapter.purpose_unsupported")
	}
	if in.CodexProvider != nil && (in.Agent != "codex" || in.Kind == "api" || in.local() || !in.CodexProvider.RemoteCompaction.Valid()) {
		return i18n.Err("assistant-models_launchers.err_codex_provider")
	}
	if in.local() && in.Kind != proto.KindFallback {
		if in.Fallbacks != nil && len(*in.Fallbacks) > 0 {
			return fallback.ErrUnsupportedFields
		}
		return in.checkLocal()
	}
	if in.Program != nil && strings.TrimSpace(*in.Program) != "" {
		return i18n.Err("assistant-models_launchers.err_program_local")
	}
	if in.Kind == proto.KindFallback {
		if !managedLauncherName.MatchString(in.Name) || slices.Contains(ReservedLauncherNames, in.Name) {
			return i18n.Err("assistant-models_launchers.err_name")
		}
		if in.DisplayName != nil {
			if d := strings.TrimSpace(*in.DisplayName); utf8.RuneCountInString(d) > maxDisplayName || strings.IndexFunc(d, unicode.IsControl) >= 0 {
				return i18n.Err("assistant-models_launchers.err_display_name")
			}
		}
		if in.hasNonFallbackFields() {
			return fallback.ErrUnsupportedFields
		}
		if in.Fallbacks != nil {
			return fallback.ValidateTargets(in.Name, *in.Fallbacks)
		}
		return nil
	}
	if in.Fallbacks != nil && len(*in.Fallbacks) > 0 {
		return fallback.ErrUnsupportedFields
	}
	if in.Kind != "" && in.Kind != "api" && in.Kind != "launcher" {
		return i18n.Err("assistant-models_launchers.err_kind")
	}
	if in.Agent != "" && in.Agent != "claude" && in.Agent != "codex" && in.Agent != "agy" && in.Agent != "omp" {
		return i18n.Err("assistant-models_launchers.err_kind")
	}
	if in.API != "" && in.API != "messages" && in.API != "responses" && in.API != "chat" {
		return i18n.Err("assistant-models_launchers.err_api")
	}
	if in.Kind != "api" && in.API == "chat" {
		return i18n.Err("assistant-models_launchers.err_chat_launcher")
	}
	if in.Kind != "api" && (in.Agent == "" || in.Agent == "claude") && in.API == "responses" {
		return i18n.Err("assistant-models_launchers.err_claude_messages")
	}
	if in.Auth != "" && in.Auth != "api_key" && in.Auth != "bearer" {
		return i18n.Err("assistant-models_launchers.err_auth")
	}
	if keyGiven(in.APIKey) && keyGiven(in.APIKeyReference) {
		return i18n.Err("assistant-models_launchers.err_key_value_or_reference")
	}
	for m, ref := range in.MachineKeyReferences {
		if keyGiven(ref) && keyGiven(in.MachineKeys[m]) {
			return i18n.Err("assistant-models_launchers.err_key_value_or_reference")
		}
	}
	if in.Kind == "api" && (len(in.Args) != 0 || in.SmallModel != "" || in.SubagentModel != "" || in.CustomModel != "") {
		return i18n.Err("assistant-models_launchers.err_api_launch_fields")
	}
	if err := in.checkModelFields(); err != nil {
		return err
	}
	if !managedLauncherName.MatchString(in.Name) || slices.Contains(ReservedLauncherNames, in.Name) {
		return i18n.Err("assistant-models_launchers.err_name")
	}
	if in.DisplayName != nil {
		if d := strings.TrimSpace(*in.DisplayName); utf8.RuneCountInString(d) > maxDisplayName || strings.IndexFunc(d, unicode.IsControl) >= 0 {
			return i18n.Err("assistant-models_launchers.err_display_name")
		}
	}
	if strings.TrimSpace(in.BaseURL) != "" || in.Kind == "api" || in.Agent == "" || in.Agent == "claude" {
		if err := checkGateway(in.BaseURL); err != nil {
			return err
		}
	}
	if err := in.CheckProvider(); err != nil {
		return err
	}
	if strings.TrimSpace(in.Model) == "" {
		return i18n.Err("assistant-models_launchers.err_model_required")
	}
	for _, a := range in.Args {
		if !strings.HasPrefix(a, "-") {
			return i18n.Err("assistant-models_launchers.err_arg_dash", i18n.Args{"arg": strconv.Quote(a)})
		}
	}
	return nil
}

var (
	errChatProtocolChange = i18n.Err("assistant-models_launchers.err_chat_protocol_change")
	ErrProxy              = i18n.Err("assistant-models_launchers.err_proxy")
	ErrProxyCredentials   = i18n.Err("assistant-models_launchers.err_proxy_credentials")
	ErrViaProxy           = i18n.Err("assistant-models_launchers.err_via_proxy")
	errChatLaunchSettings = i18n.Err("assistant-models_launchers.err_chat_launch_settings")
	errRuntimeHeaders     = i18n.Err("assistant-models_launchers.err_runtime_headers")
	errLocalChange        = i18n.Err("assistant-models_launchers.err_local_change")
)

// checkProxyURL applies the saved proxy rules without echoing any part of the URL. Proxy values are returned by the
// provider API and therefore cannot carry user information; credentials use the provider's sealed secret storage.
func checkProxyURL(raw string) error {
	u, err := parseRuntimeProxyURL(raw)
	if err != nil {
		return ErrProxy
	}
	if u == nil {
		return nil
	}
	if u.User != nil {
		return ErrProxyCredentials
	}
	return nil
}

// parseRuntimeProxyURL validates the proxy authority and port without imposing the persisted-provider credential
// rule. It accepts userinfo only for legacy in-memory/runtime configuration; callers that save or project provider
// settings use checkProxyURL and never return it to a client.
func parseRuntimeProxyURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || !slices.Contains([]string{"http", "https", "socks5", "socks5h"}, u.Scheme) {
		return nil, ErrProxy
	}
	if _, err := netproxy.DialAddress(u); err != nil {
		return nil, ErrProxy
	}
	return u, nil
}

// safeProxyForView hides legacy userinfo while preserving the rest of a historical value. Save routes recognize an
// unchanged echo or an explicit preservation marker; explicit replacements validate the effective record and an
// empty value clears the credentials.
func safeProxyForView(raw string) string {
	return stripProxyUserinfo(raw)
}

// stripProxyUserinfo removes everything before the final '@' in the authority. It also handles historical values
// without a URL scheme, for which net/url does not populate Userinfo.
func stripProxyUserinfo(raw string) string {
	raw = strings.TrimSpace(raw)
	start := 0
	if scheme := proxySchemeStart(raw); scheme >= 0 {
		start = scheme
	}
	for start < len(raw) && raw[start] == '/' {
		start++
	}
	end := len(raw)
	if i := strings.IndexAny(raw[start:], "/?#"); i >= 0 {
		end = start + i
	}
	authority := raw[start:end]
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		return raw[:start] + authority[at+1:] + raw[end:]
	}
	return raw
}

// proxySchemeStart recognizes a leading scheme-like prefix, including a malformed one whose userinfo still needs
// redaction. A :// later in a path or query must not move the authority start and hide its userinfo.
func proxySchemeStart(raw string) int {
	if i := strings.Index(raw, "://"); i >= 0 && !strings.ContainsAny(raw[:i], "/?#") {
		// Treat both valid and malformed leading schemes (1http, http_bad, or an empty scheme) as the start of the
		// authority. A :// later in a path or query must not hide userinfo in the actual leading authority.
		return i + 3
	}
	return 0
}

// checkAPITransport validates routing settings for the manager's direct HTTP calls. Custom headers are carried by the
// same client on test, discovery and inference; launcher transport settings remain available to the node.
func checkAPITransport(_, _, proxy, noProxy string, _ bool) error {
	if strings.TrimSpace(proxy) != "" || strings.TrimSpace(noProxy) != "" {
		if _, err := launcherProxyTransport(proxy, noProxy); err != nil {
			return ErrProxy
		}
	}
	return nil
}

// checkViaProxy refuses routing options that the node's model.http transport cannot apply on the manager's behalf.
// The node still follows its own process environment; these fields must not be silently dropped at this boundary.
func checkViaProxy(via, proxy, noProxy string) error {
	if strings.TrimSpace(via) != "" && (strings.TrimSpace(proxy) != "" || strings.TrimSpace(noProxy) != "") {
		return ErrViaProxy
	}
	return nil
}

// checkVia: only a direct API connection sends through a computer, and only through one of this manager's: another
// manager's machines are not its to call (hub ownership.go).
func (c *Component) checkVia(in LauncherInput) error {
	id := ""
	if in.ViaMachine != nil {
		id = strings.TrimSpace(*in.ViaMachine)
	}
	if id == "" {
		return nil
	}
	if in.Kind != "api" {
		return i18n.Err("assistant-models_launchers.err_via_kind")
	}
	if c.host.DeviceLayer() == nil || !c.host.DeviceLayer().Has(id) {
		return ErrViaMachine(id)
	}
	return nil
}

func ErrViaMachine(id string) error {
	return i18n.Err("assistant-models_launchers.err_via_machine", i18n.Args{"machine": strconv.Quote(id)})
}

// SaveLauncher stores in (over old on an update) and tells the nodes.
func (c *Component) SaveLauncher(ctx context.Context, in LauncherInput, old *StoredLauncher) (StoredLauncher, error) {
	if proto.IsExternalLauncher(in.Name) {
		return StoredLauncher{}, i18n.Err("external-adapter.purpose_unsupported")
	}
	c.models.Mu.Lock()
	locked := true
	defer func() {
		if locked {
			c.models.Mu.Unlock()
		}
	}()
	list, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return StoredLauncher{}, err
	}
	if old == nil && slices.ContainsFunc(list, func(l StoredLauncher) bool { return l.Name == in.Name }) {
		return StoredLauncher{}, i18n.Err("assistant-models_launchers.err_name_taken", i18n.Args{"name": in.Name})
	}
	// Refresh the stored object under the same lock as profile switches: omitted fields keep today's values.
	if old != nil {
		i := slices.IndexFunc(list, func(l StoredLauncher) bool { return l.Name == in.Name })
		if i < 0 {
			return StoredLauncher{}, i18n.Err("assistant-models_launchers.err_not_managed")
		}
		old = &list[i]
		if old.ChannelAlias != "" {
			return StoredLauncher{}, errChannelAlias(*old)
		}
		if old.API == "chat" && in.API != "chat" {
			return StoredLauncher{}, errChatProtocolChange
		}
		if (old.Kind == proto.KindFallback) != (in.Kind == proto.KindFallback) {
			return StoredLauncher{}, fallback.ErrKindChange
		}
		if in.Local != nil && *in.Local != old.Local {
			return StoredLauncher{}, errLocalChange
		}
	}
	if in.Kind == proto.KindFallback {
		return c.saveFallbackLauncherLocked(ctx, in, old, list)
	}
	if in.Kind == "api" || in.API == "chat" {
		var proxy, noProxy string
		hasHeaders := false
		if old != nil {
			proxy, noProxy, hasHeaders = old.Proxy, old.NoProxy, old.HeadersSealed != ""
		}
		proxyProvided := in.Proxy != nil
		proxyEchoedMask := old != nil && old.Proxy != "" && proxyProvided &&
			*in.Proxy == safeProxyForView(old.Proxy)
		proxyPreserved := old != nil && old.Proxy != "" && (!proxyProvided || proxyEchoedMask && !in.ProxyChanged)
		if proxyPreserved {
			proxy = old.Proxy
			// applyProvider must not write the echoed mask over the retained historical value, including for direct
			// SaveLauncher callers that did not pass through the HTTP route's normalization.
			in.Proxy = nil
		} else if proxyProvided {
			proxy = *in.Proxy
		}
		if in.NoProxy != nil {
			noProxy = *in.NoProxy
		}
		if in.Headers != nil {
			hasHeaders = strings.TrimSpace(*in.Headers) != ""
		}
		if proxyProvided && (in.ProxyChanged || !proxyEchoedMask) {
			if err := checkProxyURL(proxy); err != nil {
				return StoredLauncher{}, err
			}
		}
		transportProxy := proxy
		if proxyPreserved {
			// A preserved legacy proxy is not a newly supplied transport value. Still validate other newly supplied
			// routing fields such as no_proxy without requiring the historical proxy to match today's URL spelling.
			transportProxy = ""
		}
		if err := checkAPITransport(in.Kind, in.API, transportProxy, noProxy, hasHeaders); err != nil {
			return StoredLauncher{}, err
		}
	}
	now := time.Now().UTC()
	l := StoredLauncher{Created: now, Updated: now}
	var prevReported map[string]string
	if old != nil {
		l = *old
		l.Updated = now
		prevReported = launcherReportedModels(*old)
	}
	l.Name, l.BaseURL, l.Model, l.SmallModel = in.Name, strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"),
		strings.TrimSpace(in.Model), strings.TrimSpace(in.SmallModel)
	l.SubagentModel, l.CustomModel = strings.TrimSpace(in.SubagentModel), strings.TrimSpace(in.CustomModel)
	l.CustomModelName, l.CustomModelDescription = strings.TrimSpace(in.CustomModelName), strings.TrimSpace(in.CustomModelDescription)
	l.Kind, l.API = in.Kind, in.API
	switch {
	case in.Kind == "api" || in.Agent == "claude":
		l.Agent = ""
	case in.Agent != "":
		l.Agent = in.Agent
	} // no agent in the request (an app without it): an update keeps what is stored
	// Stored as the agent reaches it (the address Test connection called): a pasted ".../v1" would run as /v1/v1/messages.
	l.BaseURL = l.LaunchBaseURL()
	l.Args = in.Args
	if l.AgentType() != "codex" {
		l.CodexProvider = proto.CodexProviderOptions{}
	} else if in.CodexProvider != nil {
		l.CodexProvider = *in.CodexProvider
	}
	if in.Local != nil {
		l.Local = *in.Local
	}
	if in.Program != nil {
		l.Program = strings.TrimSpace(*in.Program)
	}
	if in.Preset != "" {
		l.Preset = in.Preset
	}
	if in.DisplayName != nil {
		l.DisplayName = strings.TrimSpace(*in.DisplayName)
	}
	switch {
	case in.API == "responses" || in.API == "chat": // always goes as Bearer: nothing to keep
		l.Auth = ""
	case in.Auth == "bearer":
		l.Auth = in.Auth
	case in.Auth == "api_key":
		l.Auth = ""
	} // no auth in the request (an app from before it): a change keeps what is stored
	if in.APIKey != nil && strings.TrimSpace(*in.APIKey) != "" {
		sealed, err := c.SealKey(strings.TrimSpace(*in.APIKey))
		if err != nil {
			return l, err
		}
		l.KeySealed = sealed
	}
	if in.keyRefSealed != "" {
		l.KeySealed = in.keyRefSealed
	}
	in.applyProvider(&l)
	if in.ViaMachine != nil {
		l.ViaMachine = strings.TrimSpace(*in.ViaMachine)
	}
	if l.Local {
		l.Auth = ""
	}
	if l.Kind != "api" {
		l.ViaMachine = "" // only a direct API connection's requests are the manager's to send
	}
	if err := checkViaProxy(l.ViaMachine, l.Proxy, l.NoProxy); err != nil {
		return StoredLauncher{}, err
	}
	// A bypass list that is the gateway's host alone (iOS's Proxy › No Proxy) follows the gateway to a new address: the
	// web form and an import send it back as it was, and the old host would leave the new gateway on the proxy (#6238).
	if old != nil {
		l.NoProxy = followGatewayHostChange(l.NoProxy, l.BaseURL, old.BaseURL, true)
	}
	// An omitted or echoed-mask proxy keeps the stored record, including legacy userinfo. Explicit replacements
	// were validated in CheckProvider and applyProvider; direct SaveLauncher callers still get the final gate.
	if in.Proxy != nil {
		if err := checkProxyURL(l.Proxy); err != nil {
			return StoredLauncher{}, err
		}
	}
	if in.Headers != nil { // left out keeps them, "" clears them
		l.HeadersSealed = ""
		if hd := strings.TrimSpace(*in.Headers); hd != "" {
			sealed, err := c.SealKey(hd)
			if err != nil {
				return l, err
			}
			l.HeadersSealed = sealed
		}
	}
	if l.Kind != "api" && l.HeadersSealed != "" && !l.CustomHeadersSupported() {
		return StoredLauncher{}, errRuntimeHeaders
	}
	if in.Env != nil { // left out keeps it, "" clears it
		l.EnvSealed = ""
		if env := strings.TrimSpace(*in.Env); env != "" {
			sealed, err := c.SealKey(env)
			if err != nil {
				return l, err
			}
			l.EnvSealed = sealed
		}
	}
	if l.API == "chat" && (l.EnvSealed != "" || l.TimeoutMS != 0 || l.CompactWindow != 0 || l.MaxContext != 0 ||
		l.OpusModel != "" || l.SonnetModel != "" || l.HaikuModel != "" || l.FableModel != "" || l.SubagentForce) {
		return StoredLauncher{}, errChatLaunchSettings
	}
	if err := in.applyScope(&l, old == nil, len(in.Assign) > 0); err != nil {
		return StoredLauncher{}, err
	}
	keys, err := c.ReadMachineKeys(ctx)
	if err != nil {
		return StoredLauncher{}, err
	}
	newKeys, _, err := c.withMachineKeys(keys, l.Name, in.MachineKeys, in.MachineKeyReferences, in.machineRefsSealed)
	if err != nil {
		return StoredLauncher{}, err
	}
	if l.Kind == "api" && l.KeySealed == "" {
		// ViaMachine routes the manager's calls only. A shared default can also reach future computers.
		if l.Share == ShareSelected {
			for _, machine := range l.ScopeMachines {
				d := c.deliveredBaseFor(l, machine)
				if d.Loopback == "" && checkGatewayKey(cmp.Or(d.URL, l.BaseURL), c.keySealedFor(l, newKeys, machine)) != nil {
					return StoredLauncher{}, errGatewayKeyRequired
				}
			}
		} else if checkGatewayKey(l.BaseURL, "") != nil || l.RemoteBaseURL != "" && checkGatewayKey(l.RemoteBaseURL, "") != nil {
			return StoredLauncher{}, errGatewayKeyRequired
		}
		// An empty route uses the global key even when the hub's node has its own.
		if l.ViaMachine == "" {
			base, err := c.directBase(ctx, l, "")
			if err != nil || checkGatewayKey(base, "") != nil {
				return StoredLauncher{}, errGatewayKeyRequired
			}
		}
		for machine, base := range l.MachineBaseURLs {
			if err := checkGatewayKey(base, c.keySealedFor(l, newKeys, machine)); err != nil {
				return StoredLauncher{}, err
			}
		}
	}
	if old != nil && (in.Models != nil && !reflect.DeepEqual(old.Models, l.Models) ||
		savedSlotChangedUnlisted(*old, l) ||
		gatewayDiscoveryConnection(*old) != gatewayDiscoveryConnection(l) || !slices.Equal(keys, newKeys)) {
		// An explicit catalog edit, a newly configured slot model absent from the stale catalog,
		// or a connection change starts from the snapshot the user just saved.
		l.GatewayCatalog = nil
	}
	l.APIKey, l.Headers, l.HasHeaders, l.Env, l.HasEnv = "", "", false, "", false // only ever stored sealed
	l.Withheld, l.Rev = false, ""
	var migrated migratedTierAliases
	if old != nil && l.API == "chat" {
		// This save can change the fallback provider. Clone so old still points at the pre-save list.
		candidate := slices.Clone(list)
		if i := slices.IndexFunc(candidate, func(x StoredLauncher) bool { return x.Name == l.Name }); i >= 0 {
			candidate[i] = l
		} else {
			candidate = append(candidate, l)
		}
		migrated, err = c.migrateTierAliases(ctx, candidate, *old, &l)
		if err != nil {
			return StoredLauncher{}, err
		}
	}
	if i := slices.IndexFunc(list, func(x StoredLauncher) bool { return x.Name == l.Name }); i >= 0 {
		list[i] = l
	} else {
		list = append(list, l)
	}
	if err := c.storeManagedWithKeys(ctx, list, keys, newKeys, migrated.settings); err != nil {
		return l, err
	}
	reportedChanged := !maps.Equal(prevReported, launcherReportedModels(l))
	if canSyncGatewayModels(l) || old != nil && canSyncGatewayModels(*old) {
		c.invalidateGatewayModelRows(l.Name)
	}
	if migrated.profileChanged || reportedChanged {
		c.models.Mu.Unlock()
		locked = false
	}
	if migrated.profileChanged {
		c.host.ProfileChanged(ctx)
		c.ProfileEvent(ctx, migrated.active)
	}
	if reportedChanged {
		c.notifyReportedModelsChanged(ctx, l.Name)
	}
	return l, nil
}

// savedSlotChangedUnlisted reports whether a save moved any configured model slot to a new model ID that
// old's cached gateway catalog does not list, so a stale snapshot never blocks a newly deployed gateway model.
func savedSlotChangedUnlisted(old, next StoredLauncher) bool {
	if old.GatewayCatalog == nil || len(old.GatewayCatalog.Models) == 0 {
		return false
	}
	pairs := [][2]string{
		{old.Model, next.Model},
		{old.SmallModel, next.SmallModel},
		{old.SubagentModel, next.SubagentModel},
		{old.CustomModel, next.CustomModel},
		{old.OpusModel, next.OpusModel},
		{old.SonnetModel, next.SonnetModel},
		{old.HaikuModel, next.HaikuModel},
		{old.FableModel, next.FableModel},
	}
	for _, p := range pairs {
		after := strings.TrimSpace(p[1])
		if after == "" || after == strings.TrimSpace(p[0]) {
			continue
		}
		if _, unlisted := UnlistedGatewayModel(old, after); unlisted {
			return true
		}
	}
	return false
}

// storeManagedLaunchers commits the complete raw snapshot under models.mu and publishes it when its
// node credentials can be opened. An unrelated corrupt credential defers publication without discarding
// readable records or preventing repair. A post-commit read failure cannot clear the nodes' providers.
func (c *Component) storeManagedLaunchers(ctx context.Context, list []StoredLauncher) error {
	return c.storeManagedAnd(ctx, list, nil)
}

// errNoSettingsBatch: the store writes one setting at a time, so storeManagedAnd wrote nothing.
var errNoSettingsBatch = errors.New("the store cannot write several settings in one transaction")

// storeManagedAnd is storeManagedLaunchers that also writes more (other settings) in the same transaction: all of it
// or nothing. A store that cannot is errNoSettingsBatch, nothing written.
func (c *Component) storeManagedAnd(ctx context.Context, list []StoredLauncher, more map[string]any) error {
	keys, err := c.ReadMachineKeys(ctx)
	if err != nil {
		return err
	}
	// a provider's keys for single computers go with it
	kept := slices.DeleteFunc(slices.Clone(keys), func(k MachineKey) bool {
		return !slices.ContainsFunc(list, func(l StoredLauncher) bool { return l.Name == k.Launcher })
	})
	return c.storeManagedWithKeys(ctx, list, keys, kept, more)
}

// storeManagedWithKeys is storeManagedAnd with the computers' keys as they are to be (old: as read).
func (c *Component) storeManagedWithKeys(ctx context.Context, list []StoredLauncher, old, keys []MachineKey, more map[string]any) error {
	_, publicationErr := c.NodeLaunchers(list)
	if publicationErr == nil {
		for _, k := range keys {
			if _, err := c.OpenKey(k.KeySealed); err != nil {
				publicationErr = i18n.Err("assistant-models.err_key_decrypt")
				break
			}
		}
	}
	if keys == nil {
		keys = []MachineKey{}
	}
	if len(more) > 0 {
		batch, ok := c.host.Store().(interface {
			PutSettings(context.Context, map[string]any) error
		})
		if !ok {
			return errNoSettingsBatch
		}
		writes := maps.Clone(more)
		writes[LaunchersManagedKey] = persistedLaunchers(list)
		if !slices.Equal(old, keys) {
			writes[LaunchersMachineKeysKey] = keys
		}
		if err := batch.PutSettings(ctx, writes); err != nil {
			return err
		}
		c.onSettingsWritten(writes)
	} else {
		if !slices.Equal(old, keys) {
			if err := c.PutSetting(ctx, LaunchersMachineKeysKey, keys); err != nil {
				return err
			}
		}
		if err := c.PutSetting(ctx, LaunchersManagedKey, persistedLaunchers(list)); err != nil {
			return err
		}
	}
	c.InvalidateLauncherListCache("")
	c.retainLauncherSecrets(ctx, list, keys) // a key that changed or went is not kept any more (launcher_secrets.go)
	if publicationErr != nil {
		c.host.Logf("launchers: saved providers; node publication deferred: %v", publicationErr)
		return nil
	}
	c.pushNodeLaunchers(ctx, "", list, keys)
	return nil
}

// keyGiven: a key or reference that is there (nil and blank are not).
func keyGiven(v *string) bool { return v != nil && strings.TrimSpace(*v) != "" }

func (in LauncherInput) hasNonFallbackFields() bool {
	return in.Agent != "" || in.API != "" || strings.TrimSpace(in.BaseURL) != "" || strings.TrimSpace(in.Model) != "" ||
		in.SmallModel != "" || in.SubagentModel != "" || in.CustomModel != "" || in.CustomModelName != "" ||
		in.CustomModelDescription != "" || len(in.Args) > 0 || keyGiven(in.APIKey) || keyGiven(in.APIKeyReference) ||
		in.Auth != "" || in.Preset != "" || in.DefaultPermissionMode != nil || in.Models != nil ||
		in.OpusModel != nil || in.SonnetModel != nil || in.HaikuModel != nil || in.FableModel != nil ||
		in.SubagentForce != nil || in.Headers != nil || in.Env != nil || in.Proxy != nil || in.NoProxy != nil ||
		in.TimeoutMS != nil || in.CompactWindow != nil || in.MaxContext != nil ||
		in.CodexProvider != nil || in.DisableOneMillionSuffix != nil || in.Effort != nil ||
		(in.ViaMachine != nil && strings.TrimSpace(*in.ViaMachine) != "") || in.Share != nil ||
		in.ScopeMachines != nil || in.Delivery != nil || in.OwnService != nil ||
		len(in.MachineKeys) > 0 || len(in.MachineKeyReferences) > 0 || in.Local != nil || in.Program != nil
}

func (c *Component) saveFallbackLauncherLocked(ctx context.Context, in LauncherInput, old *StoredLauncher, list []StoredLauncher) (StoredLauncher, error) {
	now := time.Now().UTC()
	l := StoredLauncher{Created: now, Updated: now}
	if old != nil {
		l = *old
		l.Updated = now
	}
	l.Name, l.Kind = in.Name, proto.KindFallback
	if in.DisplayName != nil {
		l.DisplayName = strings.TrimSpace(*in.DisplayName)
	}
	if in.Fallbacks != nil {
		l.Fallbacks = fallback.NormalizeTargets(*in.Fallbacks)
	}
	if err := fallback.ValidateTargets(l.Name, l.Fallbacks); err != nil {
		return StoredLauncher{}, err
	}
	candidate := slices.Clone(list)
	if i := slices.IndexFunc(candidate, func(x StoredLauncher) bool { return x.Name == l.Name }); i >= 0 {
		candidate[i] = l
	} else {
		candidate = append(candidate, l)
	}
	managedCand := managedLaunchersOf(candidate)
	if err := fallback.ValidateGraph(managedCand); err != nil {
		return StoredLauncher{}, err
	}
	candCtx := WithManagedSnapshot(ctx, candidate)
	candProviders := c.ModelProviders(candCtx)
	for _, t := range l.Fallbacks {
		if strings.HasPrefix(t.Provider, "legacy.") {
			if c.legacyModelConfig(candCtx, t.Provider).BaseURL == "" {
				return StoredLauncher{}, fallback.InvalidTarget()
			}
			continue
		}
		ln, ok := strings.CutPrefix(t.Provider, "launcher.")
		if !ok || ln == "" {
			return StoredLauncher{}, fallback.InvalidTarget()
		}
		if !slices.ContainsFunc(candidate, func(x StoredLauncher) bool { return x.Name == ln }) &&
			!slices.ContainsFunc(candProviders, func(p ModelProvider) bool { return p.ID == t.Provider }) {
			return StoredLauncher{}, fallback.InvalidTarget()
		}
	}
	if old != nil {
		if err := c.checkFallbackEditImpactLocked(candCtx, l.Name, candidate, managedCand, candProviders); err != nil {
			return StoredLauncher{}, err
		}
	}
	if err := c.storeManagedLaunchers(ctx, candidate); err != nil {
		return l, err
	}
	return l, nil
}

func (c *Component) checkFallbackEditImpactLocked(candCtx context.Context, name string, candidate []StoredLauncher, managedCand []proto.ManagedLauncher, candProviders []ModelProvider) error {
	affected := fallback.TransitiveDependents(managedCand, name)
	checked := map[string]bool{}
	var roomHere []assistantwire.ConfiguredLauncher
	roomLoaded := false
	checkPurpose := func(id string) error {
		if checked[id] {
			return nil
		}
		checked[id] = true
		eff, err := c.ResolveModel(candCtx, id)
		if err != nil {
			return err
		}
		if !affected[eff.Provider] {
			return nil
		}
		p, err := c.ModelPurposeDef(candCtx, id)
		if err != nil {
			return err
		}
		var rh []assistantwire.ConfiguredLauncher
		if p.ID == kb.PurposeMeetingRoom {
			if !roomLoaded {
				roomHere = c.roomLaunchers(candCtx, p.MachineID, "", false)
				roomLoaded = true
			}
			rh = roomHere
		}
		if !slices.Contains(c.purposeProviderIDs(p, candProviders, candidate, rh), eff.Provider) {
			return fallback.InvalidEdit(i18n.Err("assistant-models.err_provider_unsupported"))
		}
		if id == "inbox.triage" || TriageOperation(id) {
			if err := c.requireUsableTriage(candCtx, eff); err != nil {
				return err
			}
		}
		return nil
	}
	ids := slices.Clone(ModelConfigIDs)
	for _, x := range c.ModelExtensions(candCtx) {
		ids = append(ids, assistantwire.ExtensionPurposePrefix+x.StorageKey())
	}
	for _, id := range ids {
		if err := checkPurpose(id); err != nil {
			return err
		}
	}
	for _, mp := range ModelPurposes {
		if OwnModelRecord(mp.ID) {
			if err := checkPurpose(mp.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
