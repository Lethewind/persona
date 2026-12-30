// Package devicecontrol classifies device-control approval cards (computer, browser, and iPhone
// tools) against the owner's six decision classes and enforces the execution gate for
// supervisor-routed approvals. Ordinary device control is execution, not one of the owner's six
// classes, so it climbs the escalation chain rather than pushing to the owner's phone; only
// operations touching password managers, keychain or system password prompts, secret fills, outward
// sends, money, or deletion stay with the owner.
//
//persona:layer library
package devicecontrol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
)

// passwordSecretBundleIDs identifies password managers, Keychain Access, and macOS password/Touch ID authorization
// prompts that expose or collect owner credentials. Notification banners (UserNotificationCenter) are excluded here:
// operating them is already refused by protectedapps, while read-only computer_state stays non-owner execution.
var passwordSecretBundleIDs = map[string]bool{
	"com.apple.keychainaccess":              true,
	"com.apple.passwords":                   true,
	"com.1password.1password":               true,
	"com.agilebits.onepassword7":            true,
	"com.bitwarden.desktop":                 true,
	"com.lastpass.lastpass":                 true,
	"com.dashlane.dashlane":                 true,
	"org.keepassxc.keepassxc":               true,
	"in.sinew.enpass-desktop":               true,
	"com.apple.securityagent":               true,
	"com.apple.localauthentication.uiagent": true,
}

var passwordSecretAppNames = []string{
	"keychain access", "passwords", "1password", "bitwarden", "lastpass",
	"dashlane", "keepassxc", "enpass", "securityagent", "coreautha",
	// i18n-ignore: macOS localized app names matched against target app metadata
	"钥匙串访问", "密码",
}

// passwordScriptMarkers identify browser or computer scripts that reference secret hand-off tokens, password managers,
// or HTML/accessibility password input fields.
var passwordScriptMarkers = []string{
	"op://",
	"1password",
	"keychain",
	"bitwarden",
	"lastpass",
	"keepassxc",
	"dashlane",
	"enpass",
	`type="password"`,
	`type='password'`,
	"type=password",
	"current-password",
	"new-password",
	"one-time-code",
	"secure_text_field",
	"axsecuretextfield",
}

// passwordTypeAttrRe matches CSS attribute selectors, JS comparisons, and object/attribute assignments that specify
// type=password with optional whitespace or comparison/attribute-match operators.
var passwordTypeAttrRe = lazyre.New(`\btype\s*(?:===?|==|[~|^$*]?=|:)\s*['"]?password\b`)

// IsTool reports whether tool is one of Persona's built-in device-control approval tools.
func IsTool(tool string) bool {
	switch tool {
	case "computer_state", "computer_run", "browser_run", "browser_fetch_download", "iphone_do":
		return true
	default:
		return false
	}
}

// IsReadOnlyTool reports whether tool is a strictly read-only device inspection tool (computer_state).
func IsReadOnlyTool(tool string) bool {
	return tool == "computer_state"
}

// IsPasswordOrSecretApp reports whether bundleID or name identifies a password manager, Keychain Access, or a system
// password/Touch ID authorization prompt.
func IsPasswordOrSecretApp(bundleID, name string) bool {
	return isPasswordOrSecretToken(bundleID) || isPasswordOrSecretToken(name)
}

func isPasswordOrSecretToken(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return false
	}
	if passwordSecretBundleIDs[s] {
		return true
	}
	if after, ok := strings.CutPrefix(s, "name:"); ok {
		s = strings.TrimSpace(after)
		if s == "" {
			return false
		}
		if passwordSecretBundleIDs[s] {
			return true
		}
	}
	s = strings.TrimSpace(strings.TrimSuffix(s, ".app"))
	return slices.Contains(passwordSecretAppNames, s) || strings.HasPrefix(s, "1password ")
}

// ComputerDecisionClass returns the owner DecisionClass for a computer_state or computer_run call when it touches a
// password manager, Keychain Access, a system password prompt, or password/secret fields; empty string otherwise.
func ComputerDecisionClass(tool string, bundleIDs, appNames []string, args json.RawMessage) proto.DecisionClass {
	for i := 0; i < len(bundleIDs) || i < len(appNames); i++ {
		var id, name string
		if i < len(bundleIDs) {
			id = bundleIDs[i]
		}
		if i < len(appNames) {
			name = appNames[i]
		}
		if IsPasswordOrSecretApp(id, name) {
			return proto.DecisionInPerson
		}
	}
	if fields := rawJSONFields(args); fields != nil {
		apps := rawStringFields(fields, "app")
		for _, app := range apps {
			if app != "" && IsPasswordOrSecretApp(app, app) {
				return proto.DecisionInPerson
			}
		}
		if tool == "computer_run" {
			for _, script := range rawStringFields(fields, "script") {
				if script == "" {
					continue
				}
				scriptApps, _ := protectedapps.ScriptApps(script)
				for _, a := range scriptApps {
					if IsPasswordOrSecretApp(a, a) {
						return proto.DecisionInPerson
					}
				}
				if scriptTouchesPasswordOrSecret(script) {
					return proto.DecisionInPerson
				}
			}
			for _, steps := range rawValueFields(fields, "steps") {
				if len(steps) == 0 {
					continue
				}
				if len(apps) == 0 {
					stepApps, _ := protectedapps.StepsApps("", steps)
					for _, a := range stepApps {
						if IsPasswordOrSecretApp(a, a) {
							return proto.DecisionInPerson
						}
					}
				} else {
					for _, app := range apps {
						stepApps, _ := protectedapps.StepsApps(app, steps)
						for _, a := range stepApps {
							if IsPasswordOrSecretApp(a, a) {
								return proto.DecisionInPerson
							}
						}
					}
				}
				if jsonTouchesPasswordOrSecret(steps) {
					return proto.DecisionInPerson
				}
			}
		}
	}
	return ""
}

// BrowserScriptDecisionClass returns DecisionInPerson when a browser_run script touches secret references, password
// managers, or password input fields; empty string otherwise.
func BrowserScriptDecisionClass(script string) proto.DecisionClass {
	if scriptTouchesPasswordOrSecret(script) {
		return proto.DecisionInPerson
	}
	return ""
}

// IPhoneApprovalDecisionClass maps structured iPhone approval metadata to its highest-priority owner DecisionClass.
// Ordinary confirm/unchecked steps outside password managers return "" so they route through the escalation chain.
func IPhoneApprovalDecisionClass(a *proto.IPhoneApproval) proto.DecisionClass {
	if a == nil {
		return ""
	}
	var class proto.DecisionClass
	if IsPasswordOrSecretApp(a.App.BundleID, a.App.Name) {
		class = proto.HigherDecisionClass(class, proto.DecisionInPerson)
	}
	if a.Target != nil && strings.EqualFold(strings.TrimSpace(a.Target.Role), "secure_text_field") {
		class = proto.HigherDecisionClass(class, proto.DecisionInPerson)
	}
	for _, need := range a.Needs {
		switch need {
		case "password":
			class = proto.HigherDecisionClass(class, proto.DecisionInPerson)
		case "delete":
			class = proto.HigherDecisionClass(class, proto.DecisionIrreversible)
		case "payment":
			class = proto.HigherDecisionClass(class, proto.DecisionMoney)
		case "send_message":
			class = proto.HigherDecisionClass(class, proto.DecisionOutward)
		}
	}
	return class
}

// OwnerDecisionClass derives the structural owner DecisionClass of device-control interaction ix, or "" when it is
// ordinary non-owner device execution.
func OwnerDecisionClass(ix proto.Interaction) proto.DecisionClass {
	if ix.DecisionClass.Valid() {
		return ix.DecisionClass
	}
	if ix.Secret || len(ix.Fields) > 0 || ix.Kind == proto.IxElicitation {
		return proto.DecisionInPerson
	}
	if ix.OutwardWrite {
		return proto.DecisionOutward
	}
	switch ix.ToolName {
	case "computer_state", "computer_run":
		return ComputerDecisionClass(ix.ToolName, nil, nil, ix.ToolInput)
	case "browser_run":
		if fields := rawJSONFields(ix.ToolInput); fields != nil {
			var class proto.DecisionClass
			for _, script := range rawStringFields(fields, "script") {
				if script != "" {
					class = proto.HigherDecisionClass(class, BrowserScriptDecisionClass(script))
				}
			}
			return class
		}
	case "iphone_do":
		if fields := rawJSONFields(ix.ToolInput); fields != nil {
			var class proto.DecisionClass
			for _, appRaw := range rawValueFields(fields, "app") {
				if appFields := rawJSONFields(appRaw); appFields != nil {
					for _, id := range rawStringFields(appFields, "bundle_id") {
						class = proto.HigherDecisionClass(class, IPhoneApprovalDecisionClass(&proto.IPhoneApproval{
							App: proto.IPhoneApp{BundleID: id},
						}))
					}
					for _, name := range rawStringFields(appFields, "name") {
						class = proto.HigherDecisionClass(class, IPhoneApprovalDecisionClass(&proto.IPhoneApproval{
							App: proto.IPhoneApp{Name: name},
						}))
					}
				}
			}
			for _, targetRaw := range rawValueFields(fields, "target") {
				if targetFields := rawJSONFields(targetRaw); targetFields != nil {
					for _, role := range rawStringFields(targetFields, "role") {
						class = proto.HigherDecisionClass(class, IPhoneApprovalDecisionClass(&proto.IPhoneApproval{
							Target: &proto.IPhoneElementRef{Role: role},
						}))
					}
				}
			}
			if needs := rawStringSliceFields(fields, "needs"); len(needs) > 0 {
				class = proto.HigherDecisionClass(class, IPhoneApprovalDecisionClass(&proto.IPhoneApproval{
					Needs: needs,
				}))
			}
			return class
		}
	}
	return ""
}

// EligibleForSupervisor reports whether ix is a non-owner device-control approval card that may be decided along the
// supervision escalation chain instead of being pushed to the owner's phone.
func EligibleForSupervisor(ix proto.Interaction) bool {
	return ix.Kind == proto.IxPermission &&
		IsTool(ix.ToolName) &&
		!ix.Secret && !ix.Private && len(ix.Fields) == 0 && ix.Elicitation == nil &&
		!ix.OutwardWrite && !ix.DecisionClass.Valid() && !ix.OwnerProposal && ix.ApprovalBatchID == "" &&
		!OwnerDecisionClass(ix).Valid()
}

// SupervisorAllowed accepts a fresh, explicit supervisor Allow resolution for an eligible non-owner device-control
// approval card. Expiry, cancellation, dismissal, late answers, remembered grants, and owner-six-class cards are
// always rejected.
func SupervisorAllowed(ix proto.Interaction, r proto.Resolution, now time.Time) bool {
	return EligibleForSupervisor(ix) &&
		now.Before(ix.ExpiresAt) &&
		r.AnsweredBy == proto.AnsweredByAssistant &&
		r.Allow != nil && *r.Allow &&
		!r.Cancel && !r.Dismiss && !r.Late && !r.Remembered
}

// SupervisorDenied reports whether r is a fresh explicit denial by a supervisor on the escalation chain.
func SupervisorDenied(r proto.Resolution) bool {
	return r.AnsweredBy == proto.AnsweredByAssistant &&
		r.Allow != nil && !*r.Allow &&
		!r.Cancel && !r.Dismiss && !r.Late
}

// OwnerRefusalRequired returns the reason why device-control interaction ix must be allowed only by the owner, or ""
// when a supervisor on the escalation chain may allow it. For read-only computer_state, generic risk-word heuristics
// on UI query arguments do not override the structural password/secret boundary; mutating device-control tools keep
// both structural checks and userApprovalReason.
func OwnerRefusalRequired(ix proto.Interaction, userApprovalReason string) string {
	if !IsTool(ix.ToolName) {
		return userApprovalReason
	}
	if class := OwnerDecisionClass(ix); class.Valid() {
		return "requires the owner's own confirmation (" + string(class) + ")"
	}
	if ix.OwnerProposal || ix.ApprovalBatchID != "" {
		return "is an owner action"
	}
	if IsReadOnlyTool(ix.ToolName) {
		return ""
	}
	return userApprovalReason
}

func scriptTouchesPasswordOrSecret(s string) bool {
	lower := strings.ToLower(s)
	for _, marker := range passwordScriptMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return passwordTypeAttrRe.MatchString(lower)
}

func jsonTouchesPasswordOrSecret(raw json.RawMessage) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	hit, err := scanJSONValue(dec, false, false)
	if err != nil {
		return scriptTouchesPasswordOrSecret(string(raw))
	}
	if hit {
		return true
	}
	if _, err := dec.Token(); err != io.EOF {
		return scriptTouchesPasswordOrSecret(string(raw))
	}
	return false
}

func scanJSONValue(dec *json.Decoder, appKey, scriptKey bool) (bool, error) {
	tok, err := dec.Token()
	if err != nil {
		return false, err
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '[':
			for dec.More() {
				hit, err := scanJSONValue(dec, false, false)
				if err != nil {
					return false, err
				}
				if hit {
					return true, nil
				}
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim(']') {
				return false, errors.New("malformed json array")
			}
			return false, nil
		case '{':
			for dec.More() {
				kTok, err := dec.Token()
				if err != nil {
					return false, err
				}
				key, ok := kTok.(string)
				if !ok {
					return false, errors.New("malformed json object key")
				}
				if scriptTouchesPasswordOrSecret(key) {
					return true, nil
				}
				isAppKey := strings.EqualFold(key, "app") ||
					strings.EqualFold(key, "app_name") ||
					strings.EqualFold(key, "bundle_id") ||
					strings.EqualFold(key, "name")
				isScriptKey := strings.EqualFold(key, "script")
				hit, err := scanJSONValue(dec, isAppKey, isScriptKey)
				if err != nil {
					return false, err
				}
				if hit {
					return true, nil
				}
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim('}') {
				return false, errors.New("malformed json object")
			}
			return false, nil
		default:
			return false, errors.New("unexpected json delimiter")
		}
	case string:
		if appKey && IsPasswordOrSecretApp(v, v) {
			return true, nil
		}
		if scriptKey {
			scriptApps, _ := protectedapps.ScriptApps(v)
			for _, a := range scriptApps {
				if IsPasswordOrSecretApp(a, a) {
					return true, nil
				}
			}
		}
		return scriptTouchesPasswordOrSecret(v), nil
	default:
		return false, nil
	}
}

type rawField struct {
	key string
	val json.RawMessage
}

// rawJSONFields decodes a JSON object into an ordered list of raw key/value pairs,
// preserving duplicate keys (both exact-case and case-folded) so security checks
// can inspect every matching field rather than letting a map overwrite earlier entries.
func rawJSONFields(raw json.RawMessage) []rawField {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil
	}
	var fields []rawField
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil
		}
		key, ok := kTok.(string)
		if !ok {
			return nil
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil
		}
		fields = append(fields, rawField{key: key, val: val})
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil
	}
	return fields
}

func rawValueFields(fields []rawField, key string) []json.RawMessage {
	var out []json.RawMessage
	for _, f := range fields {
		if strings.EqualFold(f.key, key) {
			out = append(out, f.val)
		}
	}
	return out
}

func rawStringFields(fields []rawField, key string) []string {
	var out []string
	for _, f := range fields {
		if !strings.EqualFold(f.key, key) {
			continue
		}
		var s string
		if json.Unmarshal(f.val, &s) == nil {
			out = append(out, s)
		}
	}
	return out
}

func rawStringSliceFields(fields []rawField, key string) []string {
	var out []string
	for _, f := range fields {
		if !strings.EqualFold(f.key, key) {
			continue
		}
		var elems []json.RawMessage
		if json.Unmarshal(f.val, &elems) != nil {
			continue
		}
		for _, elem := range elems {
			var s string
			if json.Unmarshal(elem, &s) == nil {
				out = append(out, s)
			}
		}
	}
	return out
}
