package clientop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/hubttft"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var reservedSendFields = []string{
	"creation_id", "incarnation", "caller", "submission", "share_authority", "skill_owner",
	"owner_subject", "owner_approval_handled", "launcher_note", "todo_creation_id", "share_mode",
	"share_delegation", "relay_from", "relay_from_machine", "relay_from_runtime",
	"clear_content_taint", "content_taint", "visitor", "relay_from_session", "recover_owner_input", "hub_input_at",
}

// StripReservedSendFields removes internal hub/manager/share metadata fields case-insensitively so
// neither HTTP callers nor direct internal callers can spoof them into downstream Go struct unmarshals.
func StripReservedSendFields(p map[string]any) {
	for k := range p {
		for _, reserved := range reservedSendFields {
			if strings.EqualFold(k, reserved) {
				delete(p, k)
				break
			}
		}
	}
}

// ValidateSendControls validates optional client-supplied control fields on a hub send request (`steer`,
// `migrate_auth_mode`) case-insensitively to match downstream Go struct unmarshaling, rejecting duplicate
// case-variant keys, canonicalizing valid keys and values in place, and returning (status, code, i18nKey)
// on failure. Explicit native sign-in migration (`migrate_auth_mode`) is only permitted for owner
// full-device sends (#36259).
func ValidateSendControls(p map[string]any, allowMigrate bool) (status int, code, i18nKey string) {
	steerKeys := collectFoldedKeys(p, "steer")
	if len(steerKeys) > 1 {
		return http.StatusBadRequest, "invalid_steer", "hub-send.invalid_steer"
	}
	if len(steerKeys) == 1 {
		k := steerKeys[0]
		v, ok := p[k].(bool)
		if !ok {
			return http.StatusBadRequest, "invalid_steer", "hub-send.invalid_steer"
		}
		if k != "steer" {
			delete(p, k)
			p["steer"] = v
		}
	}
	migrateKeys := collectFoldedKeys(p, "migrate_auth_mode")
	if len(migrateKeys) > 1 {
		return http.StatusBadRequest, "invalid_migrate_auth_mode", "hub-send.invalid_migrate_auth_mode"
	}
	if len(migrateKeys) == 1 {
		k := migrateKeys[0]
		raw := p[k]
		if raw == nil {
			delete(p, k)
			return 0, "", ""
		}
		mode, ok := raw.(string)
		if !ok {
			return http.StatusBadRequest, "invalid_migrate_auth_mode", "hub-send.invalid_migrate_auth_mode"
		}
		trimmed := strings.TrimSpace(mode)
		if trimmed == "" {
			delete(p, k)
			return 0, "", ""
		}
		canonical, valid := proto.CanonicalAgyNativeAuthMode(trimmed)
		if !valid {
			return http.StatusBadRequest, "invalid_migrate_auth_mode", "hub-send.invalid_migrate_auth_mode"
		}
		if !allowMigrate {
			return http.StatusForbidden, "forbidden", "hub-send.migrate_forbidden"
		}
		if k != "migrate_auth_mode" {
			delete(p, k)
		}
		p["migrate_auth_mode"] = canonical
	}
	return 0, "", ""
}

func collectFoldedKeys(p map[string]any, target string) []string {
	var keys []string
	for k := range p {
		if strings.EqualFold(k, target) {
			keys = append(keys, k)
		}
	}
	return keys
}

// KeepableConflictCode reports whether a 409 send refusal should be handed to assistant.keep_undelivered so the
// owner's message is retained safely rather than dropped on the floor (busy, compacting, or Antigravity sign-in
// required; #10194, #33481).
func KeepableConflictCode(status int, code string) bool {
	if status != http.StatusConflict {
		return false
	}
	return apierr.IsNodeBusyRefusal(code) || proto.IsAgySignInRefusal(code)
}

// KeepLauncher extracts the launcher name from a refused send's JSON error body, falling back to the kept message's
// own launcher param when present.
func KeepLauncher(errBody []byte, msg map[string]any) string {
	if len(errBody) > 0 {
		var detail struct {
			Launcher string `json:"launcher"`
		}
		if json.Unmarshal(errBody, &detail) == nil {
			if l := strings.TrimSpace(detail.Launcher); l != "" {
				return l
			}
		}
	}
	if l, _ := msg["launcher"].(string); strings.TrimSpace(l) != "" {
		return strings.TrimSpace(l)
	}
	return ""
}

// ParseBusyRefusal decodes a 409 conversation_busy body's structured reason and background-task blocker metadata.
// Both are empty when the refusal carries no such detail.
func ParseBusyRefusal(code string, body []byte) (reason assistantwire.BusyReason, blocker proto.UndeliveredBlocker, tasks []proto.BlockingBackgroundTask, count int) {
	if code != assistantwire.CodeConversationBusy || len(body) == 0 {
		return "", "", nil, 0
	}
	var detail struct {
		Reason               assistantwire.BusyReason       `json:"reason"`
		BackgroundTasks      []proto.BlockingBackgroundTask `json:"background_tasks"`
		BackgroundTasksCount int                            `json:"background_tasks_count"`
	}
	if json.Unmarshal(body, &detail) != nil {
		return "", "", nil, 0
	}
	if detail.Reason == assistantwire.BusyReasonBackgroundTasks {
		return detail.Reason, proto.UndeliveredBlockerBackgroundTasks, detail.BackgroundTasks, max(detail.BackgroundTasksCount, len(detail.BackgroundTasks))
	}
	return detail.Reason, "", nil, 0
}

// switchSendWait is how long the hub waits for a message carrying out a launcher switch: the node's checks before the
// quit take at most a minute and the rest at most five (node/sessionexec/switchflow ProbeWait, Budget); a
// switch to the other engine also builds its handoff before the quit and takes five and a half minutes after it
// (acrossBudget there, #5054).
const switchSendWait = 8 * time.Minute

// SendWait is how long the hub waits for the node to take message p to session s (as listed; zero when not): 90
// seconds; 5 minutes for one that is starting or not running (a resume, node's claudeStartWait, #1396); switchSendWait
// for the user's message that carries out a switch to another launcher (apply_switch): it quits the agent and starts
// it again, and brings it back on its own launcher when that fails. Decided by the request, not the cached row, which
// may not show a switch picked a moment ago. A live terminal Claude send may resume on an updated provider too.
func SendWait(p map[string]any, s proto.Session) time.Duration {
	if apply, _ := p["apply_switch"].(bool); apply {
		return switchSendWait
	}
	if s.Starting || s.Status == proto.StatusOffline {
		return 5 * time.Minute
	}
	if s.CanRefreshTerminalLauncher() {
		return proto.LauncherRefreshSendWait
	}
	return 90 * time.Second
}

// SentSession is the session a delivered send's answer (status, body) names besides the one it went to: the thread a
// waiting Codex's first message began (node/codex_waiting_shim.go), which carries that row on from then on.
func SentSession(status int, body []byte) (proto.Session, bool) {
	var reply struct {
		Session *proto.Session `json:"session"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &reply) != nil || reply.Session == nil || reply.Session.SessionID == "" {
		return proto.Session{}, false
	}
	return *reply.Session, true
}

// ConvergeSendResult classifies a buffered send response into its message send state,
// ensures timeout/unconfirmed failures carry delivered:"unknown", and reports whether
// the in-memory dedupe key can safely be forgotten (only when confirmed unreached).
func ConvergeSendResult(status int, body []byte) (proto.MessageSendStatus, []byte, bool) {
	var out struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(body, &out)
	switch {
	case status == http.StatusOK:
		return proto.MessageSendDelivered, body, false
	case status == http.StatusAccepted && out.Delivered == "later":
		return proto.MessageSendKept, body, false
	case out.Delivered == "unknown":
		return proto.MessageSendUnknown, body, false
	case out.Delivered == "yes":
		return proto.MessageSendUnknown, body, false
	case out.Delivered == "none":
		return proto.MessageSendFailed, body, true
	case out.Delivered == "" && status >= http.StatusBadRequest && status < http.StatusInternalServerError && status != http.StatusRequestTimeout:
		return proto.MessageSendFailed, body, true
	default:
		return proto.MessageSendUnknown, ensureDeliveredUnknown(body), false
	}
}

func ensureDeliveredUnknown(body []byte) []byte {
	var obj map[string]any
	if len(body) > 0 && json.Unmarshal(body, &obj) == nil && obj != nil {
		for k, v := range obj {
			if strings.EqualFold(k, "delivered") {
				if s, ok := v.(string); ok && s != "" {
					return body
				}
			}
		}
		for k := range obj {
			if k != "delivered" && strings.EqualFold(k, "delivered") {
				delete(obj, k)
			}
		}
		obj["delivered"] = "unknown"
		if b, err := json.Marshal(obj); err == nil {
			return append(b, '\n')
		}
		return body
	}
	return []byte(`{"code":"delivery_unknown","delivered":"unknown","error":"delivery outcome unknown"}` + "\n")
}

// WithoutControls drops what acts on a terminal rather than being read: line breaks and tabs stay.
func WithoutControls(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsControl(c) && c != '\n' && c != '\t' {
			return -1
		}
		return c
	}, s)
}

func SendReturnedQueued(out json.RawMessage) bool {
	if len(out) == 0 {
		return false
	}
	var flag struct {
		Queued bool `json:"queued"`
	}
	return json.Unmarshal(out, &flag) == nil && flag.Queued
}

// ResumesWithoutLauncher: a message to this session resumes it (it is not running) and nothing on its machine says
// which launcher it ran with (started outside Persona, no launcher matches its base URL and model). The node would
// fall back to plain claude, which may not be signed in there (node/sendsafe.go resumeLauncher).
func ResumesWithoutLauncher(s proto.Session) bool {
	return s.Status == proto.StatusOffline && s.Launcher == "" && !s.Assistant && s.SourceKind == "" &&
		(s.Agent == "" || s.Agent == "claude")
}

// KeepableMessage is the app's message as it came, for keepUndelivered: what a later send runs SendParams on again.
func KeepableMessage(ctx context.Context, p map[string]any, human bool) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"text", "images", "launcher", "model", "effort", "client_msg_id"} {
		if v, ok := p[k]; ok {
			out[k] = v
		}
	}
	// Keep the original hub receipt across automatic redelivery.
	if timing := hubttft.TimingOf(ctx); human && timing != nil {
		out["hub_input_at"] = timing.Start().UTC()
	}
	if raw, ok := p["migrate_auth_mode"].(string); ok {
		if mode, valid := proto.CanonicalAgyNativeAuthMode(raw); valid {
			out["migrate_auth_mode"] = mode
		}
	}
	return out
}

// RecoverOwnerInput attaches the same identity and time to immediate delivery.
func RecoverOwnerInput(p, asSent map[string]any) {
	p["recover_owner_input"] = true
	if at, ok := asSent["hub_input_at"]; ok {
		p["hub_input_at"] = at
	}
}

// InterruptParams replaces caller metadata with the hub's own receipt.
func InterruptParams(p map[string]any, sid string, received time.Time) {
	p["session_id"], p["interactive"] = sid, true
	for k := range p {
		if strings.EqualFold(k, "hub_input_at") {
			delete(p, k)
		}
	}
	p["hub_input_at"] = received
}

// LaterBody is the answer to a message its manager keeps to send later; kept is nil for a retry answered from the
// send record (the row's undelivered list says the rest).
func LaterBody(kept *proto.UndeliveredMessage) (int, []byte) {
	out := map[string]any{"delivered": db.SendStateLater}
	if kept != nil {
		out["undelivered"] = kept
	}
	b, _ := json.Marshal(out)
	return http.StatusAccepted, append(b, '\n')
}

// HeldBody is the answer to a message the machine's manager holds (devicewire.CodeHeld): LaterBody with the held
// message as its row shows it.
func HeldBody(err error) (int, []byte) {
	var held devicewire.HeldAnswer
	var re *rpc.Error
	if errors.As(err, &re) {
		_ = json.Unmarshal(re.Data, &held)
	}
	return LaterBody(held.Undelivered)
}

// SendOutcome reads a node call's error: what may have reached the terminal.
func SendOutcome(err error) string {
	if err == nil {
		return db.SendStateDelivered
	}
	if errors.Is(err, rpc.ErrDropped) {
		return db.SendStateUnknown
	}
	var completed interface{ SessionWriteCompleted() bool }
	if errors.As(err, &completed) && completed.SessionWriteCompleted() {
		return db.SendStateUnknown
	}
	var re *rpc.Error
	notSent := errors.Is(err, apierr.ErrOffline) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)
	if errors.As(err, &re) { // the node answered: it marks failures after typing began
		if re.Code == devicewire.CodeHeld {
			if parseDeliveryMeta(re).Delivered == db.SendStateUnknown {
				return db.SendStateUnknown
			}
			return ""
		}
		if apierr.HasInDoubtEvidence(err) {
			return db.SendStateUnknown
		}
		if (re.Code == devicewire.CodeDeadline || re.Code == rpc.CodeLimitExceeded) && !notSent && parseDeliveryMeta(re).Delivered != "none" {
			return db.SendStateUnknown
		}
		if re.Code == devicewire.CodeNodeClosed {
			return ""
		}
		return ""
	}
	if notSent {
		return ""
	}
	// No answer (the connection closed, the deadline passed): the node had the request and may have typed it.
	return db.SendStateUnknown
}

// RPCCodeOf returns the JSON-RPC error code carried by err, or "" when err is not an *rpc.Error.
func RPCCodeOf(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// ErrorCodeOf returns the JSON "code" field of an error response body, or "" when absent.
func ErrorCodeOf(body []byte) string {
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &e)
	return e.Code
}
