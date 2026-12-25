// Package lcuconfirm maps an LCU (amontlabs/lcu) MCP elicitation onto the permission and question cards Persona
// already shows, and maps the user's answer (or an eligible autonomous assistant approval on non-redline cards) back.
// High-risk, credential/form, URL, unknown-schema, sensitive-app, or non-autonomous assistant answers always cancel.
package lcuconfirm

import (
	"encoding/json"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
)

// Kinds of elicitation the bridge knows. Anything else is "other": the user still sees a card, and allowing it
// does not become an accept, because the schema was not one the card can fill in.
const (
	KindNative = "native_app"
	KindOrigin = "browser_origin"
	KindURL    = "url"
	KindForm   = "form"
	KindEnum   = "enum"
	KindFields = "fields"
	KindOther  = "other"
)

// native choice values, the ones the original runtime's elicitation understands (LCU adapters/client.mjs).
const (
	choiceOnce    = "once"
	choiceSession = "session"
	choiceAlways  = "always"
	choiceDecline = "decline"
)

type parsed struct {
	kind       string
	message    string
	appName    string
	appID      string
	scopes     []string // persist scopes the runtime offered, "session" and "always" only
	risk       string
	warning    string
	origin     string
	url        string
	enumKey    string
	enumVals   []string
	enumChoice string // only a validated default or the sole option
	fields     []proto.Field
	fieldTypes map[string]string
}

// NativeApp is the app a native-app elicitation asks about, its name and bundle id as the runtime gave them; ok is
// false for any other kind.
func NativeApp(params json.RawMessage) (name, id string, ok bool) {
	p := parse(params)
	return p.appName, p.appID, p.kind == KindNative
}

// Origin is the validated http(s) origin a browser-origin elicitation asks about; ok is false for any other kind.
func Origin(params json.RawMessage) (string, bool) {
	p := parse(params)
	return p.origin, p.kind == KindOrigin && p.origin != ""
}

// AutonomousEligible reports whether params describes a non-redline elicitation that may be answered autonomously.
// High-risk requests, URL/other/field-form schemas, password/keychain/system-settings/authorization-prompt/Persona
// native apps, and prompts mentioning physical unlock/disarm or credential/secure-text entry are always ineligible.
func AutonomousEligible(params json.RawMessage) bool {
	return autonomousEligible(parse(params))
}

var sensitivePromptWordRe = lazyre.New(`\b(unlock|unlocking|unlocked|disarm|disarming|disarmed|deadbolt|door\s+lock|smart\s+lock|front\s+door|garage\s+door|physical\s+lock|passcode|passphrase|keychain|one-time\s+code|2fa|two-factor|totp|credential|credentials|password|secret\s+form|axsecuretextfield|secure_text_field)\b`)

var sensitivePromptSubstrings = []string{
	"op://",
	`type="password"`,
	`type='password'`,
	"type=password",
	// i18n-ignore: localized redline keywords matched against runtime elicitation text
	"解锁", "门锁", "智能锁", "开锁", "撤防", "安防", "物理锁", "密码", "口令", "凭据", "钥匙串", "验证码", "双重认证", "二次验证",
}

func autonomousEligible(p parsed) bool {
	switch p.kind {
	case KindNative, KindOrigin, KindForm, KindEnum:
	default:
		return false
	}
	if strings.EqualFold(strings.TrimSpace(p.risk), "high") {
		return false
	}
	if hasSensitivePromptText(p.message) || hasSensitivePromptText(p.warning) {
		return false
	}
	if p.kind == KindEnum {
		if hasSensitivePromptText(p.enumKey) {
			return false
		}
		for _, v := range p.enumVals {
			if hasSensitivePromptText(v) {
				return false
			}
		}
	}
	if p.kind == KindNative && isRestrictedNativeApp(p.appID, p.appName) {
		return false
	}
	return true
}

func hasSensitivePromptText(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	skel := protectedapps.AppNameSkeleton(text)
	if sensitivePromptWordRe.MatchString(skel) {
		return true
	}
	lower := strings.ToLower(text)
	for _, sub := range sensitivePromptSubstrings {
		if strings.Contains(skel, sub) || strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

func isRestrictedNativeApp(appID, appName string) bool {
	if strings.TrimSpace(appID) == "" && strings.TrimSpace(appName) == "" {
		return true
	}
	if protectedapps.IsProtectedOrVaultApp(appID, appName) {
		return true
	}
	for _, raw := range []string{appID, appName} {
		tok := normalizeAppToken(raw)
		if tok == "" {
			continue
		}
		if protectedapps.IsProtectedOrVaultApp(tok, tok) || strings.HasPrefix(tok, "1password ") || isPersonaAppToken(tok) {
			return true
		}
	}
	return false
}

func normalizeAppToken(s string) string {
	s = protectedapps.AppNameSkeleton(s)
	if s == "" {
		return ""
	}
	if after, ok := strings.CutPrefix(s, "name:"); ok {
		s = strings.TrimSpace(after)
	}
	return strings.TrimSpace(strings.TrimSuffix(s, ".app"))
}

func isPersonaAppToken(s string) bool {
	return s == "persona" || s == "persona link" || strings.HasSuffix(s, ".persona") || strings.HasSuffix(s, ".persona-link")
}

// Decline is the elicitation result that refuses the request without a card (an app never operated, #4336).
func Decline() map[string]any { return decline() }

// Kind is the elicitation's kind for a log line (never the message).
func Kind(params json.RawMessage) string { return parse(params).kind }

// Card is the interaction the phone and the web already know how to show. The hub fills in its id, machine,
// session and expiry. A native-app request that offers both "this session" and "always" is a question, because
// the permission card has one "always" button; every other confirmation is a permission card, the same one as
// app approval and "ask before acting".
func Card(params json.RawMessage) proto.Interaction {
	return card(parse(params))
}

func card(p parsed) proto.Interaction {
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "操控电脑", SessionTitle: "Persona", Summary: summary(p)}
	if p.warning != "" {
		ix.Reason = rewrite(p.warning)
	}
	switch {
	case p.kind == KindNative && has(p.scopes, choiceSession) && has(p.scopes, choiceAlways):
		ix.Kind = proto.IxQuestion
		ix.Questions = []proto.Question{{
			Question: ix.Summary,
			Header:   "操控电脑",
			Options: []proto.QuestionOption{
				{Label: "允许一次", Description: "只这一次"},
				{Label: "本会话允许", Description: "这个对话里不再问这个 App"},
				{Label: "一直允许", Description: "以后在这台 Mac 上不再问"},
				{Label: "拒绝"},
			},
		}}
	case p.kind == KindNative && has(p.scopes, choiceAlways):
		ix.AlwaysLabel = "一直允许" + quoted(p.appName)
	case p.kind == KindNative && has(p.scopes, choiceSession):
		ix.AlwaysLabel = "本会话允许" + quoted(p.appName)
	case p.kind == KindEnum:
		ix.Kind = proto.IxQuestion
		opts := make([]proto.QuestionOption, 0, len(p.enumVals)+1)
		for _, v := range p.enumVals {
			opts = append(opts, proto.QuestionOption{Label: v})
		}
		opts = append(opts, proto.QuestionOption{Label: "拒绝"})
		ix.Questions = []proto.Question{{Question: ix.Summary, Header: "操控电脑", Options: opts}}
	case p.kind == KindFields:
		ix.Fields = p.fields
	}
	return ix
}

// Answer is the MCP elicitation result for what the user (or an eligible autonomous assistant) did with the card.
// A dismissal, cancellation, unknown choice, unreadable schema, non-autonomous assistant resolution, or any redline
// elicitation under assistant control cancels: the runtime then refuses the action.
func Answer(params json.RawMessage, res proto.Resolution) map[string]any {
	if res.Dismiss || res.Cancel {
		return cancel()
	}
	p := parse(params)
	autonomous := res.AnsweredBy == proto.AnsweredByAssistant
	if autonomous {
		if res.Reason != "autonomous" || res.Remembered || res.Late || !autonomousEligible(p) {
			return cancel()
		}
	}
	switch p.kind {
	case KindNative:
		return nativeAnswer(p, res, autonomous)
	case KindEnum:
		return enumAnswer(p, res)
	case KindOrigin, KindForm:
		if allow, ok := allowed(res); ok {
			if allow {
				return accept(nil)
			}
			return decline()
		}
		return cancel()
	case KindURL:
		if allow, ok := allowed(res); ok {
			if allow {
				return map[string]any{"action": "accept"}
			}
			return decline()
		}
		return cancel()
	case KindFields:
		if allow, ok := allowed(res); ok {
			if !allow {
				return decline()
			}
			content := map[string]any{}
			for _, f := range p.fields {
				v := strings.TrimSpace(res.Values[f.Key])
				if v == "" && !f.Optional {
					return cancel()
				}
				if v != "" {
					typed, ok := parseFieldValue(p.fieldTypes[f.Key], v)
					if !ok {
						return cancel()
					}
					content[f.Key] = typed
				}
			}
			return accept(content)
		}
		return cancel()
	default:
		// Shown, and refused even if the card was allowed: the schema was not one a card can answer.
		if allow, ok := allowed(res); ok && !allow {
			return decline()
		}
		return cancel()
	}
}

func nativeAnswer(p parsed, res proto.Resolution, autonomous bool) map[string]any {
	if p.kind == KindNative && has(p.scopes, choiceSession) && has(p.scopes, choiceAlways) {
		if autonomous && len(res.Answers) != 0 && choiceLabel(res) != "允许一次" {
			return cancel()
		}
		if autonomous && len(res.Answers) == 0 && res.Allow != nil && *res.Allow {
			return accept(map[string]any{})
		}
		switch choiceLabel(res) {
		case "允许一次":
			return accept(map[string]any{})
		case "本会话允许":
			return acceptPersist(choiceSession)
		case "一直允许":
			return acceptPersist(choiceAlways)
		case "拒绝":
			return decline()
		default:
			return cancel()
		}
	}
	allow, ok := allowed(res)
	if !ok {
		return cancel()
	}
	if !allow {
		return decline()
	}
	if !autonomous && res.Always && has(p.scopes, choiceAlways) {
		return acceptPersist(choiceAlways)
	}
	if !autonomous && res.Always && has(p.scopes, choiceSession) {
		return acceptPersist(choiceSession)
	}
	// "Allow", autonomous decisions, and "always" when the runtime did not offer a longer scope: once, with no persist.
	return accept(map[string]any{})
}

func enumAnswer(p parsed, res proto.Resolution) map[string]any {
	if res.AnsweredBy == proto.AnsweredByAssistant && len(res.Answers) == 0 && res.Allow != nil && *res.Allow && p.enumChoice != "" {
		return accept(map[string]any{p.enumKey: p.enumChoice})
	}
	label := choiceLabel(res)
	if label == "" || label == "拒绝" {
		if label == "拒绝" {
			return decline()
		}
		return cancel()
	}
	for _, v := range p.enumVals {
		if v == label {
			return accept(map[string]any{p.enumKey: v})
		}
	}
	return cancel()
}

func choiceLabel(res proto.Resolution) string {
	if len(res.Answers) != 1 {
		return ""
	}
	for _, v := range res.Answers {
		return strings.TrimSpace(v)
	}
	return ""
}

func allowed(res proto.Resolution) (bool, bool) {
	if res.Allow == nil {
		return false, false
	}
	return *res.Allow, true
}

func accept(content map[string]any) map[string]any {
	if content == nil {
		content = map[string]any{}
	}
	return map[string]any{"action": "accept", "content": content}
}

func acceptPersist(scope string) map[string]any {
	return map[string]any{"action": "accept", "content": map[string]any{}, "_meta": map[string]any{"persist": scope}}
}

func decline() map[string]any { return map[string]any{"action": "decline"} }

func cancel() map[string]any { return map[string]any{"action": "cancel"} }

func summary(p parsed) string {
	msg := rewrite(p.message)
	switch p.kind {
	case KindNative:
		name := p.appName
		if name == "" {
			name = p.appID
		}
		if name != "" {
			msg = "允许操控" + quoted(name) + "？\n" + msg
		}
	case KindOrigin:
		msg = "允许浏览器访问 " + p.origin + "？\n" + msg
	case KindURL:
		if p.url != "" {
			msg = msg + "\n" + p.url
		}
	case KindOther:
		if msg == "" {
			msg = "电脑上的操控请求发来一项手机上还不能填写的确认。"
		}
		msg += "\n点允许也会取消这次请求。"
	}
	if p.risk == "high" {
		msg = "高风险。\n" + msg
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		msg = "允许这次操控电脑？"
	}
	return msg
}

// rewrite is the display text only. The runtime's warning is written for its own product.
func rewrite(s string) string {
	s = strings.ReplaceAll(s, "ChatGPT", "助手")
	return strings.TrimSpace(s)
}

func quoted(name string) string {
	if name == "" {
		return ""
	}
	return "「" + name + "」"
}

func has(ss []string, s string) bool {
	for _, v := range ss {
		if v == s {
			return true
		}
	}
	return false
}

func parse(raw json.RawMessage) parsed {
	var in struct {
		Mode            string          `json:"mode"`
		Message         string          `json:"message"`
		URL             string          `json:"url"`
		RequestedSchema json.RawMessage `json:"requestedSchema"`
		Meta            json.RawMessage `json:"_meta"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &in) != nil {
		return parsed{kind: KindOther}
	}
	meta := map[string]json.RawMessage{}
	_ = json.Unmarshal(in.Meta, &meta)
	risk, warning := parseMetaRiskWarning(meta)
	if in.Mode == "url" {
		if u, ok := validHTTPURL(in.URL); ok {
			return parsed{kind: KindURL, message: in.Message, url: u, risk: risk, warning: warning}
		}
		return parsed{kind: KindOther, message: in.Message, risk: risk, warning: warning}
	}
	if isOriginRequest(meta) {
		if origin, ok := exactOrigin(meta); ok {
			return parsed{kind: KindOrigin, message: in.Message, origin: origin, risk: risk, warning: warning}
		}
		return parsed{kind: KindOther, message: in.Message, risk: risk, warning: warning}
	}
	if n, ok := native(in.Mode, in.Message, in.RequestedSchema, meta); ok {
		return n
	}
	p := schemaCard(in.Mode, in.Message, in.RequestedSchema)
	p.risk, p.warning = risk, warning
	return p
}

func parseMetaRiskWarning(meta map[string]json.RawMessage) (risk, warning string) {
	var subtitle string
	_ = json.Unmarshal(meta["riskLevel"], &risk)
	_ = json.Unmarshal(meta["warningSubtitle"], &warning)
	_ = json.Unmarshal(meta["subtitle"], &subtitle)
	if strings.TrimSpace(warning) == "" {
		warning = subtitle
	}
	return strings.TrimSpace(risk), strings.TrimSpace(warning)
}

func isOriginRequest(meta map[string]json.RawMessage) bool {
	var tool string
	return json.Unmarshal(meta["tool_name"], &tool) == nil && tool == "access_browser_origin"
}

func exactOrigin(meta map[string]json.RawMessage) (string, bool) {
	if !isOriginRequest(meta) {
		return "", false
	}
	var origin string
	if json.Unmarshal(meta["origin"], &origin) != nil {
		return "", false
	}
	origin = strings.TrimSpace(origin)
	if origin == "" || hasUnsafeDisplayRune(origin) || strings.Count(origin, "://") != 1 {
		return "", false
	}
	rest := origin[strings.Index(origin, "://")+3:]
	if rest == "" || strings.ContainsAny(rest, "@/?#\\") {
		return "", false
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Opaque != "" || u.User != nil ||
		u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || !validHTTPPort(u.Port()) ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return origin, true
}

func validHTTPURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || hasUnsafeDisplayRune(raw) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Opaque != "" || u.User != nil ||
		strings.Contains(u.Host, "@") || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || !validHTTPPort(u.Port()) {
		return "", false
	}
	return raw, true
}

func validHTTPPort(portStr string) bool {
	if portStr == "" {
		return true
	}
	port, err := strconv.Atoi(portStr)
	return err == nil && port >= 1 && port <= 65535 && strconv.Itoa(port) == portStr
}

func hasUnsafeDisplayRune(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '\u061c' || r == '\u200e' || r == '\u200f' ||
			(r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069') {
			return true
		}
	}
	return false
}

func native(mode, message string, schema json.RawMessage, meta map[string]json.RawMessage) (parsed, bool) {
	var kind, connector string
	_ = json.Unmarshal(meta["codex_approval_kind"], &kind)
	_ = json.Unmarshal(meta["connector_id"], &connector)
	if mode != "form" || strings.TrimSpace(message) == "" || kind != "mcp_tool_call" || connector != "computer-use" {
		return parsed{}, false
	}
	var sch struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if json.Unmarshal(schema, &sch) != nil || sch.Type != "object" || sch.Properties == nil || len(sch.Properties) != 0 || len(sch.Required) != 0 {
		return parsed{}, false
	}
	var toolParams struct {
		App string `json:"app"`
	}
	if json.Unmarshal(meta["tool_params"], &toolParams) != nil || strings.TrimSpace(toolParams.App) == "" {
		return parsed{}, false
	}
	var persist []string
	_ = json.Unmarshal(meta["persist"], &persist)
	scopes := []string{}
	for _, s := range persist {
		if s == choiceSession || s == choiceAlways {
			scopes = append(scopes, s)
		}
	}
	var risk, warning, subtitle string
	_ = json.Unmarshal(meta["riskLevel"], &risk)
	_ = json.Unmarshal(meta["warningSubtitle"], &warning)
	_ = json.Unmarshal(meta["subtitle"], &subtitle)
	if strings.TrimSpace(warning) == "" {
		warning = subtitle
	}
	name := strings.TrimSpace(toolParams.App)
	var display []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if json.Unmarshal(meta["tool_params_display"], &display) == nil {
		for _, d := range display {
			if d.Name == "app" && strings.TrimSpace(d.Value) != "" {
				name = strings.TrimSpace(d.Value)
			}
		}
	}
	return parsed{
		kind: KindNative, message: message, appName: name, appID: toolParams.App,
		scopes: scopes, risk: strings.TrimSpace(risk), warning: strings.TrimSpace(warning),
	}, true
}

func schemaCard(mode, message string, schema json.RawMessage) parsed {
	p := parsed{kind: KindOther, message: message}
	if mode != "form" || strings.TrimSpace(message) == "" {
		return p
	}
	var sch struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if len(schema) == 0 || json.Unmarshal(schema, &sch) != nil || sch.Type != "object" {
		return p
	}
	required := make(map[string]bool, len(sch.Required))
	for _, k := range sch.Required {
		if _, ok := sch.Properties[k]; !ok {
			return p
		}
		required[k] = true
	}
	if len(sch.Properties) == 0 {
		p.kind = KindForm
		return p
	}
	if len(sch.Properties) == 1 {
		for key, raw := range sch.Properties {
			var prop struct {
				Type    string          `json:"type"`
				Enum    json.RawMessage `json:"enum"`
				Default json.RawMessage `json:"default"`
				Const   json.RawMessage `json:"const"`
			}
			if json.Unmarshal(raw, &prop) != nil {
				return p
			}
			if len(prop.Const) > 0 {
				return p
			}
			if len(prop.Enum) > 0 {
				var vals []string
				if prop.Type != "string" || json.Unmarshal(prop.Enum, &vals) != nil || !validEnumOptions(vals) {
					return p
				}
				p.kind, p.enumKey, p.enumVals = KindEnum, key, vals
				var def string
				if len(vals) == 1 {
					p.enumChoice = vals[0]
				} else if json.Unmarshal(prop.Default, &def) == nil && slices.Contains(vals, def) {
					p.enumChoice = def
				}
				return p
			}
		}
	}
	keys := make([]string, 0, len(sch.Properties))
	for key := range sch.Properties {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	fields := make([]proto.Field, 0, len(keys))
	fieldTypes := make(map[string]string, len(keys))
	for _, key := range keys {
		raw := sch.Properties[key]
		var prop struct {
			Type        string          `json:"type"`
			Title       string          `json:"title"`
			Description string          `json:"description"`
			Enum        json.RawMessage `json:"enum"`
			Const       json.RawMessage `json:"const"`
		}
		if json.Unmarshal(raw, &prop) != nil || len(prop.Enum) > 0 || len(prop.Const) > 0 {
			return p
		}
		switch prop.Type {
		case "string", "number", "integer", "boolean":
		default:
			return p
		}
		label := prop.Title
		if label == "" {
			label = prop.Description
		}
		if label == "" {
			label = key
		}
		fields = append(fields, proto.Field{Key: key, Label: label, Optional: !required[key], Secret: strings.Contains(strings.ToLower(key), "password")})
		fieldTypes[key] = prop.Type
	}
	p.kind, p.fields, p.fieldTypes = KindFields, fields, fieldTypes
	return p
}

func validEnumOptions(vals []string) bool {
	if len(vals) == 0 {
		return false
	}
	seen := make(map[string]bool, len(vals))
	for _, v := range vals {
		if v == "" || strings.TrimSpace(v) != v || v == "拒绝" || seen[v] {
			return false
		}
		seen[v] = true
	}
	return true
}

func parseFieldValue(typ, v string) (any, bool) {
	switch typ {
	case "string":
		return v, true
	case "integer":
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil
	case "number":
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, false
		}
		return n, true
	case "boolean":
		switch {
		case strings.EqualFold(v, "true"):
			return true, true
		case strings.EqualFold(v, "false"):
			return false, true
		default:
			return nil, false
		}
	default:
		return nil, false
	}
}
