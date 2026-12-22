package supervisequeue

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SetupBackoffMax caps exponential retry backoff for setup-class relay failures (e.g. launcher_missing, claude_missing).
const SetupBackoffMax = time.Hour

// ToolSetupBackoffMax caps the retry backoff of a tool-setup failure (RelayToolSetupCodes). These usually clear without
// the owner, so a message waits at most this long after the tools load again.
const ToolSetupBackoffMax = 10 * time.Minute

// An external writer can outlive many relay drains. Bound the wait after it releases the thread.
const writerBackoffMax = 5 * time.Minute

// ToolSetupNoticeAfter is how many consecutive tool-setup failures of one conversation are retried quietly before the
// owner is told that its messages are held.
const ToolSetupNoticeAfter = 3

// Startup refusals can affect the very first direct send. FailureNotNow queues
// that send as well as retrying a queued relay, even when it is not an interjection.
func retryableStartup(code string) bool {
	return code == assistantwire.CodeCodexWriterBusy || code == assistantwire.CodeAssistantStartFailed
}

// WithWriterRefusal also recognizes older nodes on relay paths that bypass logical sends.
// A bare invalid request must still take the permanent RPC error path.
func WithWriterRefusal(err error) error {
	var busErr CodedCarrier
	if errors.As(err, &busErr) {
		return err // The bus already classified the failure. Its message can quote another error.
	}
	normalized := callerror.WithStartupDelivery(err)
	if code, _ := ErrorCode(normalized); code == assistantwire.CodeCodexWriterBusy {
		return normalized
	}
	return err
}

// UsesSetupBackoff shares the conversation's retry timer for a confirmed writer refusal.
// Keep FailureNotNow so the first send queues and an earlier uncertain attempt still gets reconciled.
func UsesSetupBackoff(failure int, err error) bool {
	if failure != FailureNotNow {
		return failure == FailureSetup
	}
	code, _ := ErrorCode(err)
	return code == assistantwire.CodeCodexWriterBusy && callerror.Delivered(err) == "none"
}

// CodeSteerTimeout is the node refusal raised when an interrupt was issued but its settlement was not observed within
// the wait; the message was never written (refusal carries delivered:"none").
const CodeSteerTimeout = "steer_timeout"

// RelayBusyCodes are refusals from a conversation that cannot take a message now and will later.
var RelayBusyCodes = []string{
	assistantwire.CodeConversationBusy, "adapter_busy", assistantwire.CodeConversationCompacting,
	"runtime_away", "assistant_control_failed", "adapter_timeout", "adapter_unavailable",
	"adapter_revision_mismatch", "handover", "node_restarting", devicewire.CodeDeadline,
	// It must retry at the turn boundary, not be dropped for good.
	CodeSteerTimeout,
}

// RelayAdapterSetupCodes are external launcher adapter refusals resolved by fixing the connection setup.
var RelayAdapterSetupCodes = []string{
	"adapter_disabled", "adapter_credentials_missing", "adapter_config_conflict",
	"adapter_scope_required", "adapter_sandbox_unsupported", "adapter_probe_unsupported",
	"adapter_protocol_unsupported", "adapter_runtime_unsupported", "adapter_purpose_unsupported",
	"adapter_platform_unsupported", "adapter_target_not_found", "adapter_model_not_found",
	"adapter_inventory_invalid",
}

// RelaySetupCodes are setup-class refusals the owner resolves by fixing a launcher, runtime, computer, or pick.
var RelaySetupCodes = append([]string{
	proto.CodeClaudeMissing, proto.CodeLauncherMissing, assistantwire.CodeNoDevice,
	proto.CodeNodeOutdated, proto.CodeLauncherOutOfScope, proto.CodeLauncherOwnService,
	assistantwire.CodeLauncherOtherKind, "assistant_launcher_profile_switch", "assistant_model_unresolved",
	proto.CodeAgyNotLoggedIn, "agy_signin_timeout",
}, RelayAdapterSetupCodes...)

// RelayToolSetupCodes are refusals from a runtime that could not load Persona's tools for the conversation and so took
// no prompt (delivered "none"): Antigravity's MCP preload timing out on session/resume (#31628). A prompt without the
// tools is never sent instead. They are retried as setup failures, with ToolSetupBackoffMax and ToolSetupNoticeAfter.
var RelayToolSetupCodes = []string{proto.CodeAgyMCPUnavailable}

// ToolSetupCode reports whether code is a tool-setup refusal (RelayToolSetupCodes).
func ToolSetupCode(code string) bool { return slices.Contains(RelayToolSetupCodes, code) }

// SetupBackoffMaxFor bounds the retry delay for conditions that can clear without the owner.
func SetupBackoffMaxFor(code string, maxCap time.Duration) time.Duration {
	if code == assistantwire.CodeCodexWriterBusy {
		return min(maxCap, writerBackoffMax)
	}
	if ToolSetupCode(code) {
		return min(maxCap, ToolSetupBackoffMax)
	}
	return maxCap
}

const codeAssistantAuthRequired = "assistant_auth_required"

func isAuthSetupCode(code string) bool {
	return proto.IsAgySignInRefusal(code) || code == codeAssistantAuthRequired
}

// SetupNoticeDue reports whether the owner is told of a setup failure with code at its fails-th consecutive failure:
// suppressed for an active writer and usage_limit (handled by usage-limit reporting), immediate for
// other launcher/auth setup failures, and from the ToolSetupNoticeAfter-th on for tools that did not load (#31628).
// Telling stays once per conversation and code (MarkSetupNotice).
func SetupNoticeDue(code string, fails int) bool {
	if code == proto.TurnErrorUsageLimit || code == assistantwire.CodeCodexWriterBusy {
		return false
	}
	return !ToolSetupCode(code) || fails >= ToolSetupNoticeAfter
}

var unavailableSignInRe = lazyre.New(`(?i)\b(?:signed out|logged out|not signed in|not logged in|(?:log|sign)[ -]?in required|please (?:sign|log)[ -]?in|invalid_grant|re-?authenticat\w*|refresh[ _-]?token\b.*\b(?:expired|revoked|invalid)|(?:expired|revoked|invalid) refresh[ _-]?token|revoked\b.*\b(?:log[ -]?in|credentials?))\b|flowName=GlifWebSignIn|/auth_success_gemini\b`)

// UnavailableSetupCode classifies an uncoded or generic "internal" pre-execution runtime refusal
// that will not recover by retrying every relayRetryGap (unknown model / model-route rejection,
// expired sign-in / auth failure, or exhausted usage limit), returning a non-empty synthetic setup
// code for exponential backoff and deduplicated SetupHeldNotice tracking.
func UnavailableSetupCode(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	low := strings.ToLower(text)
	if strings.Contains(low, "model_not_found") {
		return "assistant_model_unresolved"
	}
	f := startfailure.Classify(startfailure.ObserveLauncher(text))
	switch {
	case f.Is(startfailure.KindModelRoute()):
		return "assistant_model_unresolved"
	case f.Is(startfailure.KindSignedOut()), f.Is(startfailure.KindAuth()):
		return codeAssistantAuthRequired
	case f.Is(startfailure.KindUsageLimit()):
		return proto.TurnErrorUsageLimit
	}
	if unavailableSignInRe.MatchString(text) {
		return codeAssistantAuthRequired
	}
	return ""
}

// SetupErrorCode returns err's explicit RPC/bus code, falling back to UnavailableSetupCode when the
// failure carries no code or generic "internal".
func SetupErrorCode(err error) string {
	code, _ := ErrorCode(err)
	if code == "" || code == "internal" {
		if derived := UnavailableSetupCode(err); derived != "" {
			return derived
		}
	}
	return code
}

// PermanentRPCError reports whether err is a permanent downstream RPC failure (archived thread, missing rollout,
// JSON-RPC -32600 Invalid Request, or the node's code-less invalid-session answer) that should back off
// exponentially and stop after the retry cap.
func PermanentRPCError(err error) (code string, permanent bool) {
	if err == nil || OriginUnavailable(err) {
		return "", false
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == assistantwire.CodeCodexWriterBusy {
		return "", false // A legacy writer conflict also carries the generic -32600 code.
	}
	if re != nil && re.Code == "" && strings.HasPrefix(re.Message, `invalid session id "`) {
		// The node's assistant.send refuses an id it cannot route (neither a Claude session, nor a runtime assistant
		// session it knows, nor a strict runtime session) with this plain text and no code, current and older nodes
		// alike (#33164). Without a code the class is "not now", which retried every relayRetryGap forever. It is not
		// proof on the first answer that the conversation is gone (an Antigravity companion id can be missing from the
		// node's rows for a while, stopErrSaysSessionGone), so it takes the capped backoff rather than FailureGone.
		return "session_invalid", true
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "is archived"):
		return "conversation_archived", true
	case strings.Contains(msg, "no rollout found"):
		return "rollout_missing", true
	case strings.Contains(msg, "-32600"):
		return "permanent_rpc_error", true
	default:
		return "", false
	}
}

// SetupDelay computes the capped exponential retry delay for the n-th consecutive setup-class failure:
// 1*base, 2*base, 4*base, ..., capped at max(base, maxCap). Non-positive base returns 0.
func SetupDelay(base, maxCap time.Duration, fails int) time.Duration {
	if base <= 0 {
		return 0
	}
	if maxCap < base {
		maxCap = base
	}
	if fails < 1 {
		fails = 1
	}
	d := base
	for n := 1; n < fails; n++ {
		if d >= maxCap/2 {
			return maxCap
		}
		d *= 2
	}
	return min(d, maxCap)
}

type setupEntry struct {
	code    string
	machine string
	fails   int
	until   time.Time
}

// SetupTracker tracks in-memory per-conversation exponential backoff for setup-class relay failures, and which
// conversations the owner was already pushed about for a refusal that FoldsRefusalNotice names.
// Callers synchronize access under their relay queue mutex.
type SetupTracker struct {
	entries     map[string]setupEntry
	refused     map[string]string          // conversation → the folded refusal code the owner was pushed about
	unconfirmed map[string]unconfirmedRest // conversation → its rest with messages whose delivery is unconfirmed
}

// FoldsRefusalNotice reports whether a refusal for good with code refuses every later message to the same
// conversation too, so the owner hears of it once rather than once per message (#36759): an Antigravity conversation
// made under an account or sign-in this computer no longer uses.
func FoldsRefusalNotice(code string) bool { return code == proto.CodeAgyChannelRequired }

// RefusalNoticeDue reports whether the owner is pushed about conversation conv refusing a message for good with code,
// and notes it. A code FoldsRefusalNotice names is pushed once per conversation until Clear (a message went in).
func (t *SetupTracker) RefusalNoticeDue(conv, code string) bool {
	if !FoldsRefusalNotice(code) {
		return true
	}
	if t.refused[conv] == code {
		return false
	}
	if t.refused == nil {
		t.refused = map[string]string{}
	}
	t.refused[conv] = code
	return true
}

// Record notes a setup-class failure for conversation conv on machine with setup code at now, advancing its
// consecutive count for the same code (or resetting to 1 when the code changes) and returning the new backoff delay.
func (t *SetupTracker) Record(conv, machine, code string, base, maxCap time.Duration, now time.Time) time.Duration {
	if t.entries == nil {
		t.entries = map[string]setupEntry{}
	}
	cur := t.entries[conv]
	if cur.code == code {
		cur.fails++
	} else {
		cur.code = code
		cur.fails = 1
	}
	if machine != "" {
		cur.machine = machine
	}
	delay := SetupDelay(base, maxCap, cur.fails)
	cur.until = now.Add(delay)
	t.entries[conv] = cur
	return delay
}

// Remaining returns how much setup-failure backoff remains for conv at now (0 when eligible or untracked).
func (t *SetupTracker) Remaining(conv string, now time.Time) time.Duration {
	e, ok := t.entries[conv]
	if !ok || e.until.IsZero() {
		return 0
	}
	if d := e.until.Sub(now); d > 0 {
		return d
	}
	return 0
}

// Fails returns the consecutive setup-failure count currently tracked for conv.
func (t *SetupTracker) Fails(conv string) int { return t.entries[conv].fails }

// Code returns the active setup failure code tracked for conv, or "".
func (t *SetupTracker) Code(conv string) string { return t.entries[conv].code }

// Machine returns the machine ID recorded for conv's active setup failure, or "".
func (t *SetupTracker) Machine(conv string) string { return t.entries[conv].machine }

// Len returns how many conversations currently have tracked setup-failure backoff state.
func (t *SetupTracker) Len() int { return len(t.entries) }

// Clear removes setup-failure backoff state for conv and reports whether an entry existed. It also forgets the folded
// refusal conv was pushed about: after a message went in, a new refusal is news again.
func (t *SetupTracker) Clear(conv string) bool {
	delete(t.refused, conv)
	if _, ok := t.entries[conv]; !ok {
		return false
	}
	delete(t.entries, conv)
	return true
}

// Conversations returns the sorted list of conversation IDs with tracked setup-failure state.
func (t *SetupTracker) Conversations() []string {
	if len(t.entries) == 0 {
		return nil
	}
	out := make([]string, 0, len(t.entries))
	for conv := range t.entries {
		out = append(out, conv)
	}
	slices.Sort(out)
	return out
}

// ClearMatching removes tracked setup-failure entries for which match(conv, machine) is true and returns
// the sorted conversation IDs cleared along with their recorded machine IDs (parallel slice). named is the one
// conversation a change was about, or "" for a broad change (a profile, the machines or a machine's launchers read
// again). A broad change cannot establish that a thread writer has exited or the runtime can load its tools.
// Recurring fleet updates would reset their delay and retry at once (#34104). Keep the bounded timer instead.
func (t *SetupTracker) ClearMatching(named string, match func(conv, machine string) bool) (convs, machines []string) {
	if len(t.entries) == 0 {
		return nil, nil
	}
	for conv, e := range t.entries {
		if conv != named && (ToolSetupCode(e.code) || e.code == assistantwire.CodeCodexWriterBusy) {
			continue
		}
		if match(conv, e.machine) {
			convs = append(convs, conv)
		}
	}
	slices.Sort(convs)
	machines = make([]string, len(convs))
	for i, conv := range convs {
		machines[i] = t.entries[conv].machine
		delete(t.entries, conv)
	}
	return convs, machines
}

// SetupNoticeRecorded reports whether the owner has already been notified for (conv, code).
func SetupNoticeRecorded(notified map[string][]string, conv, code string) bool {
	return code != "" && slices.Contains(notified[conv], code)
}

// MarkSetupNotice records that the owner has been notified for (conv, code), returning the updated map and
// whether a new entry was added.
func MarkSetupNotice(notified map[string][]string, conv, code string) (map[string][]string, bool) {
	if conv == "" || code == "" || slices.Contains(notified[conv], code) {
		return notified, false
	}
	next := maps.Clone(notified)
	if next == nil {
		next = map[string][]string{}
	}
	next[conv] = append(slices.Clone(next[conv]), code)
	return next, true
}

// ClearSetupNotice removes all recorded setup notices for conv (e.g. after a successful delivery or launcher pick change).
func ClearSetupNotice(notified map[string][]string, conv string) (map[string][]string, bool) {
	if conv == "" || len(notified[conv]) == 0 {
		return notified, false
	}
	next := maps.Clone(notified)
	delete(next, conv)
	if len(next) == 0 {
		return nil, true
	}
	return next, true
}

// ExtractMissingLauncher extracts the missing launcher name from err (preferring rpc.Error.Data.launcher,
// then common shell/start error patterns, and finally "Claude Code" for claude_missing).
func ExtractMissingLauncher(err error, code string) string {
	var re *rpc.Error
	if errors.As(err, &re) && len(re.Data) > 0 {
		var d struct {
			Launcher string `json:"launcher"`
		}
		if json.Unmarshal(re.Data, &d) == nil {
			if proto.IsAgySignInRefusal(code) {
				return proto.SignInLauncher(d.Launcher, "Antigravity")
			}
			if l := strings.TrimSpace(d.Launcher); l != "" {
				return l
			}
		}
	}
	if proto.IsAgySignInRefusal(code) {
		return "Antigravity"
	}
	if err != nil {
		msg := err.Error()
		if idx := strings.Index(msg, "command not found:"); idx >= 0 {
			rest := strings.TrimSpace(msg[idx+len("command not found:"):])
			if fields := strings.Fields(rest); len(fields) > 0 {
				return strings.TrimRight(fields[0], ",.;)")
			}
		}
		if idx := strings.Index(msg, ": command not found"); idx > 0 {
			prefix := strings.TrimSpace(msg[:idx])
			if sep := strings.LastIndexAny(prefix, ": \t\n"); sep >= 0 {
				prefix = strings.TrimSpace(prefix[sep+1:])
			}
			if prefix != "" {
				return prefix
			}
		}
		if idx := strings.Index(msg, " did not start"); idx > 0 {
			cand := strings.TrimSpace(msg[:idx])
			if sep := strings.LastIndex(cand, ": "); sep >= 0 {
				cand = strings.TrimSpace(cand[sep+2:])
			}
			if cand != "" && !strings.ContainsAny(cand, " \t\n") {
				return cand
			}
		}
		if idx := strings.Index(msg, "launcher "); idx >= 0 {
			rest := msg[idx+len("launcher "):]
			if end := strings.Index(rest, " is not on "); end > 0 {
				if cand := strings.TrimSpace(rest[:end]); cand != "" {
					return cand
				}
			}
		}
	}
	if code == proto.CodeClaudeMissing {
		return "Claude Code"
	}
	return ""
}

// SetupHeldNotice builds the one-time owner notification telling the owner that messages to convName are held
// until its launcher or setup is fixed, naming the conversation and missing launcher when known.
func SetupHeldNotice(lang i18n.Lang, machine, conv, convName, code, launcher string) assistantwire.Notification {
	title := i18n.T(lang, "assistant-conversations.relay_setup_held_title")
	body := i18n.T(lang, "assistant-conversations.relay_setup_held_generic", i18n.Args{"conversation": convName})
	if code == InputUnconfirmed {
		title = i18n.T(lang, "assistant-conversations.input_unconfirmed_title")
		body = i18n.T(lang, "assistant-conversations.input_unconfirmed", i18n.Args{"conversation": convName})
	} else if ToolSetupCode(code) {
		// The launcher is there; its tools did not load. Nothing for the owner to fix first: delivery resumes by itself.
		title = i18n.T(lang, "assistant-conversations.relay_tools_held_title")
		body = i18n.T(lang, "assistant-conversations.relay_tools_held", i18n.Args{"conversation": convName})
	} else if isAuthSetupCode(code) {
		title = i18n.T(lang, "assistant-conversations.relay_auth_held_title")
		if trimmed := proto.SignInLauncher(launcher); trimmed != "" {
			body = i18n.T(lang, "assistant-conversations.relay_auth_held_launcher", i18n.Args{
				"conversation": convName,
				"launcher":     trimmed,
			})
		} else if proto.IsAgySignInRefusal(code) {
			body = i18n.T(lang, "assistant-conversations.relay_auth_held_generic", i18n.Args{"conversation": convName})
		} else {
			body = i18n.T(lang, "assistant-conversations.relay_auth_held_any", i18n.Args{"conversation": convName})
		}
	} else if strings.TrimSpace(launcher) != "" {
		body = i18n.T(lang, "assistant-conversations.relay_setup_held_launcher", i18n.Args{
			"conversation": convName,
			"launcher":     strings.TrimSpace(launcher),
		})
	}
	sum := sha256.Sum256([]byte(conv + "\x00" + code))
	return assistantwire.Notification{
		ID:         "relay_setup_" + hex.EncodeToString(sum[:8]),
		DeviceID:   machine,
		SessionID:  conv,
		RelatedKey: "relay.setup." + conv + "." + code,
		Level:      assistantwire.LevelP1,
		Title:      title,
		Body:       body,
	}
}
