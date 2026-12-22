package daemonalert

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// ProfileField is the assistant profile's JSON field; SettingKey is the persona_settings catalog key.
	ProfileField = "daemon_alert_targets"
	SettingKey   = "assistant." + ProfileField

	SourceDefault = "local-daemon"

	KeyMost    = 128
	TitleMost  = 200
	SourceMost = 64
	StateMost  = 64
	BodyMost   = 4000

	// PairMax and GlobalMax bound accepted alerts in RateWindow: per (source, target), and for the whole manager.
	PairMax    = 3
	GlobalMax  = 10
	RateWindow = 10 * time.Minute

	// Cooldown suppresses the same delivered (target, source, key) until its severity escalates.
	Cooldown = 10 * time.Minute

	// QueueMost is the number of daemon alerts that may wait for one target, across all sources.
	QueueMost = 5
)

var conversationIDRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

func invalid(code, reason string) *assistantwire.DaemonAlertRejection {
	return &assistantwire.DaemonAlertRejection{Status: assistantwire.DaemonAlertInvalid, Code: code, Reason: reason}
}

func failed(code, reason string) *assistantwire.DaemonAlertRejection {
	return &assistantwire.DaemonAlertRejection{Status: assistantwire.DaemonAlertFailed, Code: code, Reason: reason}
}

func unavailable(code, reason string) *assistantwire.DaemonAlertRejection {
	return &assistantwire.DaemonAlertRejection{Status: assistantwire.DaemonAlertUnavailable, Code: code, Reason: reason}
}

// Failed exposes a deterministic business rejection to the assistant adapter.
func Failed(code, reason string) *assistantwire.DaemonAlertRejection { return failed(code, reason) }

// Unavailable exposes a relay/state-read unavailability to the assistant adapter.
func Unavailable(code, reason string) *assistantwire.DaemonAlertRejection {
	return unavailable(code, reason)
}

// CheckRequest validates and normalizes a node request. It never creates or resolves a conversation.
func CheckRequest(in assistantwire.DaemonAlertRequest) (assistantwire.DaemonAlertObservation, *assistantwire.DaemonAlertRejection) {
	a := assistantwire.DaemonAlertObservation{
		ConversationID: wireids.ConversationID(strings.TrimSpace(in.ConversationID.String())),
		Key:            keptwatch.Title(in.Key),
		Title:          keptwatch.Title(in.Title),
		Severity:       strings.TrimSpace(in.Severity),
		Source:         keptwatch.Title(in.Source),
		Body:           keptwatch.Text(in.Body),
		State:          keptwatch.Title(in.State),
	}
	if a.ConversationID == "" {
		return assistantwire.DaemonAlertObservation{}, invalid("conversation_id_required", "exactly one non-empty conversation id is required")
	}
	if !conversationIDRe.MatchString(a.ConversationID.String()) {
		return assistantwire.DaemonAlertObservation{}, invalid("conversation_id_invalid", "conversation id has invalid characters or is longer than 128 characters")
	}
	if a.Key == "" {
		return assistantwire.DaemonAlertObservation{}, invalid("key_required", "--key is required and must be non-empty")
	}
	if utf8.RuneCountInString(a.Key) > KeyMost {
		return assistantwire.DaemonAlertObservation{}, invalid("key_too_long", fmt.Sprintf("key exceeds %d characters", KeyMost))
	}
	if a.Title == "" {
		return assistantwire.DaemonAlertObservation{}, invalid("title_required", "--title is required and must be non-empty")
	}
	if utf8.RuneCountInString(a.Title) > TitleMost {
		return assistantwire.DaemonAlertObservation{}, invalid("title_too_long", fmt.Sprintf("title exceeds %d characters", TitleMost))
	}
	if a.Source == "" {
		a.Source = SourceDefault
	}
	if utf8.RuneCountInString(a.Source) > SourceMost {
		return assistantwire.DaemonAlertObservation{}, invalid("source_too_long", fmt.Sprintf("source exceeds %d characters", SourceMost))
	}
	if utf8.RuneCountInString(a.State) > StateMost {
		return assistantwire.DaemonAlertObservation{}, invalid("state_too_long", fmt.Sprintf("state exceeds %d characters", StateMost))
	}
	if utf8.RuneCountInString(a.Body) > BodyMost {
		return assistantwire.DaemonAlertObservation{}, invalid("body_too_long", fmt.Sprintf("body exceeds %d characters", BodyMost))
	}
	switch a.Severity {
	case "":
		a.Severity = string(assistantwire.DaemonAlertWarning)
	case string(assistantwire.DaemonAlertWarning), string(assistantwire.DaemonAlertCritical):
	default:
		return assistantwire.DaemonAlertObservation{}, invalid("severity_invalid", "severity must be warning or critical")
	}
	return a, nil
}

// Authorize applies the allowlist and every destination guard. It is fail-closed: missing facts, an unknown Space
// lookup, a missing session or an inactive/non-direction record all reject.
func Authorize(a assistantwire.DaemonAlertObservation, mainID wireids.ConversationID, allowed []string, t assistantwire.DaemonAlertTarget) *assistantwire.DaemonAlertRejection {
	id := a.ConversationID.String()
	if id == "main" || (mainID != "" && id == mainID.String()) {
		return failed("main_not_allowed", "the main conversation cannot receive daemon alerts")
	}
	if !Whitelisted(id, allowed) {
		return failed("not_whitelisted", "this conversation is not in assistant.daemon_alert_targets")
	}
	if !t.Found || t.Machine == "" {
		return failed("target_not_found", "active conversation not found")
	}
	if !t.Assistant || t.Pane || t.Deleted || t.Archived {
		return failed("target_not_eligible", "conversation is not an active assistant direction")
	}
	if t.Guest || t.Background || t.Room || t.Aside || t.Outside || t.PlaceholderInactive {
		return failed("target_not_eligible", "conversation kind cannot receive daemon alerts")
	}
	if !t.SpaceKnown || t.Space {
		return failed("target_not_eligible", "Space conversations cannot receive daemon alerts")
	}
	if !t.DirectionSupervisor {
		return failed("target_not_eligible", "target is not an active direction supervisor")
	}
	return nil
}

// Whitelisted reports whether id is exactly listed. There is no wildcard, prefix or "allow all" value.
func Whitelisted(id string, allowed []string) bool {
	for _, entry := range allowed {
		if strings.TrimSpace(entry) == id {
			return true
		}
	}
	return false
}

// NormalizeTargets trims, de-duplicates and sorts no entries: profile order is preserved. Empty values are dropped.
func NormalizeTargets(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, raw := range in {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// ParseTargetsValue accepts a JSON string array (the profile shape), a JSON string, or comma/newline separated ids
// from the settings tool. It rejects invalid ids instead of silently keeping a typo that would deny or misroute alerts.
func ParseTargetsValue(raw json.RawMessage) ([]string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == `""` || trimmed == "[]" {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return checkedTargets(list)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return nil, fmt.Errorf("value must be a JSON array of conversation ids or a comma-separated string")
	}
	parts := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' || r == ' ' || r == '\t' })
	return checkedTargets(parts)
}

// CheckTargets validates and normalizes profile-provided conversation ids without changing their order.
func CheckTargets(in []string) ([]string, error) { return checkedTargets(in) }

func checkedTargets(in []string) ([]string, error) {
	out := NormalizeTargets(in)
	for _, id := range out {
		if !conversationIDRe.MatchString(id) {
			return nil, fmt.Errorf("invalid conversation id %q", id)
		}
	}
	return out, nil
}

// FormatTargets is the settings tool's readable value.
func FormatTargets(in []string) string { return strings.Join(NormalizeTargets(in), ", ") }
