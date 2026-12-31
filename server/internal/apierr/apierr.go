// Package apierr writes the JSON bodies of the hub's HTTP API (docs/protocol/protocol.md "Error body"): a result, or an error with a
// stable code. It is shared by the hub and the services whose requests the hub relays (internal/assistant), so an
// error reads the same whichever of them answered.
package apierr

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"syscall"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrOffline: the machine a call was for has no connection to the hub.
var ErrOffline = errors.New("machine is offline")

// ErrReconnecting: the connection to the machine's node just dropped and is reconnecting; nothing was sent.
// It matches ErrOffline (errors.Is) so callers that only separate unsent offline failures from in-flight drops keep
// treating it as nothing sent, while API responses distinguish a transient reconnect from an offline computer.
var ErrReconnecting error = reconnectingError{}

type reconnectingError struct{}

func (reconnectingError) Error() string        { return "machine connection is reconnecting" }
func (reconnectingError) Is(target error) bool { return target == ErrOffline }

// WriteJSON writes v as the response.
func WriteJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// WriteNotFoundOrConflict maps a missing object and an already-settled object to their usual API statuses.
func WriteNotFoundOrConflict(w http.ResponseWriter, err, notFound, conflict error) {
	switch {
	case errors.Is(err, notFound):
		Write(w, http.StatusNotFound, err)
	case errors.Is(err, conflict):
		Write(w, http.StatusConflict, err)
	default:
		Write(w, http.StatusInternalServerError, err)
	}
}

// Write writes err with the code its status stands for.
func Write(w http.ResponseWriter, status int, err error) {
	WriteCode(w, status, "", err)
}

// WriteCode preserves error for old clients and adds a stable machine-readable code.
// An i18n.Message reads in the request's language (docs/protocol/i18n.md "Protocol").
func WriteCode(w http.ResponseWriter, status int, code string, err error) {
	WriteBody(w, status, CodeBody(w, status, code, err))
}

// WriteProtocolConflict writes a compatibility boundary rejection (app_too_old/hub_too_old) with
// the stable code/error contract plus the two protocol floors a client or operator needs to act:
// the minimum client protocol this hub accepts and the protocol this hub speaks.
func WriteProtocolConflict(w http.ResponseWriter, code string, err error) {
	body := CodeBody(w, http.StatusConflict, code, err)
	body["min_client_protocol"] = proto.MinClientProtocol
	body["hub_protocol"] = proto.Protocol
	WriteBody(w, http.StatusConflict, body)
}

// CodeBody is the body WriteCode writes, for a caller that adds to it (a to-do's write says delivered on every
// refusal).
func CodeBody(w http.ResponseWriter, status int, code string, err error) map[string]any {
	l := i18n.OfWriter(w)
	body := LocalizedBody(status, code, err, l)
	if l != "" {
		// Only exact standard status text is ours to translate; arbitrary server/node details remain untouched.
		if key, ok := standardStatusKeys[status]; ok && err.Error() == http.StatusText(status) {
			body["error"] = i18n.T(l, key)
		}
	}
	return body
}

var standardStatusKeys = map[int]string{
	http.StatusBadRequest:            "http-status.bad_request",
	http.StatusUnauthorized:          "http-status.unauthorized",
	http.StatusForbidden:             "http-status.forbidden",
	http.StatusNotFound:              "http-status.not_found",
	http.StatusMethodNotAllowed:      "http-status.method_not_allowed",
	http.StatusRequestTimeout:        "http-status.timeout",
	http.StatusConflict:              "http-status.conflict",
	http.StatusGone:                  "http-status.gone",
	http.StatusRequestEntityTooLarge: "http-status.too_large",
	http.StatusTooManyRequests:       "http-status.rate_limited",
	http.StatusInternalServerError:   "http-status.internal",
	http.StatusBadGateway:            "http-status.bad_gateway",
	http.StatusServiceUnavailable:    "http-status.unavailable",
	http.StatusGatewayTimeout:        "http-status.timeout",
}

// WriteBody writes body, an error, with status, and notes it on w (NoteError).
func WriteBody(w http.ResponseWriter, status int, body map[string]any) {
	NoteError(w, status, body)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// ErrorNoter is a ResponseWriter that takes note of the error bodies written to it with WriteBody: the hub's request
// log says a server error's code and words from them (#14490). A body passed on as bytes, such as another service's
// answer through a reverse proxy, is never noted.
type ErrorNoter interface {
	NoteError(status int, body map[string]any)
}

// MachineNamer is a ResponseWriter carrying the display name of the computer a request targets.
type MachineNamer interface {
	MachineName() string
}

type machineWriter struct {
	http.ResponseWriter
	name string
}

func (w machineWriter) MachineName() string         { return w.name }
func (w machineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// WithMachine attaches a target computer's display name to w so apierr.Call, CallStatusBody and
// AttachMachineUserMessage can include it in machine_name and user_message without breaking ResponseWriter unwrapping.
func WithMachine(w http.ResponseWriter, name string) http.ResponseWriter {
	name = strings.TrimSpace(name)
	if w == nil || name == "" {
		return w
	}
	return machineWriter{ResponseWriter: w, name: name}
}

func machineOfWriter(w http.ResponseWriter) string {
	for range 16 {
		if w == nil {
			return ""
		}
		if m, ok := w.(MachineNamer); ok {
			if name := strings.TrimSpace(m.MachineName()); name != "" {
				return name
			}
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return ""
		}
		w = u.Unwrap()
	}
	return ""
}

// AttachMachineUserMessage populates user_message (and machine_name when w names a computer) on body in w's language,
// using namedKey (with {machine}) when a computer display name is known and genericKey otherwise.
func AttachMachineUserMessage(w http.ResponseWriter, body map[string]any, namedKey, genericKey string) {
	if body == nil {
		return
	}
	machine := machineOfWriter(w)
	if machine == "" {
		machine, _ = body["machine_name"].(string)
	}
	if machine != "" {
		if cur, _ := body["machine_name"].(string); cur == "" {
			body["machine_name"] = machine
		}
	}
	if cur, _ := body["user_message"].(string); cur != "" {
		return
	}
	l := i18n.OfWriter(w)
	if machine != "" && namedKey != "" {
		body["user_message"] = i18n.T(l, namedKey, i18n.Args{"machine": machine})
		return
	}
	if genericKey != "" {
		body["user_message"] = i18n.T(l, genericKey)
	}
}

// NoteError tells the first writer in w's Unwrap chain that takes note of errors (ErrorNoter) that body goes out with
// status. For a body the caller built itself and writes as bytes; WriteBody notes its own.
func NoteError(w http.ResponseWriter, status int, body map[string]any) {
	for range 16 {
		if n, ok := w.(ErrorNoter); ok {
			n.NoteError(status, body)
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

func Body(status int, code string, err error) map[string]any {
	if code == "" {
		code = StatusCode(status)
		if status >= 500 && code != "timeout" {
			code = NodeCode(err)
		}
	}
	body := map[string]any{"error": err.Error(), "code": code}
	switch code {
	case "search_changed":
		body["retryable"] = true
	case proto.CodeStaleRoute:
		body["retryable"], body["delivered"] = true, "none"
	case proto.CodeDuplicateOp, proto.CodeStaleInteraction:
		body["retryable"], body["delivered"] = false, "none"
	case "conversation_deleted", "conversation_protected", "conversation_busy":
		body["retryable"], body["delivered"] = false, "none"
	case "invalid_token", "forbidden", "bad_request", "not_found", "method_not_allowed", "gone", proto.CodeMachineFileBoundary, proto.CodeBotBlocked:
		body["retryable"] = false
	case "approval_stale", "approval_not_applied", "approval_cancelled", "terminal_unreadable":
		body["retryable"], body["delivered"] = false, "none"
	case "input_draft", "dialog_open", "prompt_changed":
		body["retryable"], body["delivered"] = false, "none"
	case "node_reconnecting", proto.CodeNodeUpdating:
		body["retryable"], body["delivered"] = true, "none"
	case proto.CodeCodexNotLoggedIn, proto.CodeCodexInvalidConfigModel, "codex_default_model_unavailable": // refused before anything was typed; fixing Codex auth, config.toml, or launcher catalog/model clears it
		body["retryable"], body["delivered"] = false, "none"
	case proto.CodeClaudeNotLoggedIn, proto.CodeClaudeMissing: // the pre-start `claude auth status` gate or missing CLI refused before anything ran (#22966)
		body["retryable"], body["delivered"] = false, "none"
	case proto.CodeAgyNotLoggedIn: // Antigravity refused start or session/resume before execution because sign-in is required (#33481)
		body["retryable"], body["delivered"] = false, "none"
	case proto.CodeAgyChannelRequired, proto.CodeAgyChannelMismatch: // Antigravity refused resume before execution because the conversation's channel or sign-in changed (#36259)
		body["retryable"], body["delivered"] = false, "none"
	case proto.CodeModelNotOffered: // refused before starting because the fixed channel does not offer the requested model
		body["retryable"], body["delivered"] = false, "none"
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		body["delivered"] = "none"
	}
	if errors.Is(err, ErrOffline) || errors.Is(err, rpc.ErrSuspended) {
		body["retryable"], body["delivered"] = true, "none"
	}
	return body
}

func StatusCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "invalid_token"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "timeout"
	case http.StatusConflict:
		return "conflict"
	case http.StatusGone:
		return "gone"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusTooManyRequests:
		return "rate_limited"
	default:
		return "internal"
	}
}

func NodeCode(err error) string {
	var ne net.Error
	var re *rpc.Error
	switch {
	case errors.Is(err, ErrReconnecting), errors.Is(err, rpc.ErrSuspended):
		return "node_reconnecting"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.Is(err, ErrOffline), errors.Is(err, rpc.ErrClosed),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, io.ErrClosedPipe), errors.Is(err, io.ErrShortWrite),
		errors.Is(err, net.ErrClosed), errors.Is(err, syscall.EPIPE),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.ECONNABORTED),
		errors.As(err, &ne):
		return "node_unreachable"
	case errors.As(err, &re):
		if re.Code == "deadline" || re.Code == "timeout" || re.Code == "node_rpc_timeout" {
			return "timeout"
		}
		// RPC loses the Go error type; recognize canonical transport messages from older hops.
		switch re.Message {
		case context.DeadlineExceeded.Error():
			return "timeout"
		case ErrReconnecting.Error(), rpc.ErrSuspended.Error():
			return "node_reconnecting"
		case ErrOffline.Error(), rpc.ErrClosed.Error(), io.EOF.Error(), io.ErrUnexpectedEOF.Error(), net.ErrClosed.Error():
			return "node_unreachable"
		}
	}
	return "internal"
}

// StatusClientClosedRequest is the de facto status (nginx's 499) for a request whose client gave up before the
// answer (page navigation, app backgrounding, connection close). It is not an HTTP standard status but is the hub's
// established client-cancel marker (see internal/hub callErr/readCallErr). The decision that the *HTTP client* left
// must be made from the request context (r.Context().Err()), not from the error type alone: hub-internal
// cancellations can surface as context.Canceled while the caller is still connected (#19729 review).
const StatusClientClosedRequest = 499

func callStatus(err error) int {
	status := http.StatusBadGateway
	if errors.Is(err, ErrOffline) || errors.Is(err, ErrReconnecting) || errors.Is(err, rpc.ErrSuspended) {
		status = http.StatusServiceUnavailable
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		if re.Code != "" {
			switch re.Code {
			case "conversation_deleted":
				status = http.StatusGone
			case proto.CodeNotFound: // no such session or file there: the client asked for something that is not (#9551)
				status = http.StatusNotFound
			case proto.CodeMachineFileBoundary, proto.CodeBotBlocked:
				status = http.StatusForbidden
			case "conversation_protected", proto.CodeDirectoryMissing, proto.CodeDirectoryUnavailable:
				status = http.StatusBadRequest
			case "internal", "node_unreachable", "node_closed", "timeout", "delivery_unknown":
				status = http.StatusBadGateway
			case "node_reconnecting", "machine_offline", "no_device", proto.CodeTerminalNotReady, proto.CodeNodeUpdating: // reconnecting, offline, the new tab would not take the start command, or a read while the computer updates: nothing ran
				status = http.StatusServiceUnavailable
			case "deadline":
				status = http.StatusGatewayTimeout
			default:
				status = http.StatusConflict
			}
		} else if re.Message == ErrReconnecting.Error() || re.Message == rpc.ErrSuspended.Error() {
			status = http.StatusServiceUnavailable
		}
	}
	return status
}

// Call writes the error of a call that went to a machine's node (or further): offline or reconnecting is 503, a
// session or file the node says is not there (not_found) 404, any other refusal the node coded 409 with its details,
// anything else 502.
func Call(w http.ResponseWriter, err error) {
	CallStatus(w, callStatus(err), err)
}

// IsNodeBusyRefusal reports whether code is one of the 7 transient node/runtime busy refusal codes
// that reject a send before delivery and can be retried once the target settles.
func IsNodeBusyRefusal(code string) bool {
	switch code {
	case "busy", "conversation_busy", "compacting", "adapter_busy", "runtime_away", "handover", "node_restarting":
		return true
	}
	return false
}

func isMidFlightDisconnect(err error, re *rpc.Error) bool {
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	if errors.Is(err, rpc.ErrClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) || errors.Is(err, io.ErrShortWrite) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) ||
		errors.As(err, &ne) {
		return true
	}
	if re != nil && re.Code == "" {
		switch re.Message {
		case rpc.ErrClosed.Error(), io.EOF.Error(), io.ErrUnexpectedEOF.Error(), net.ErrClosed.Error():
			return true
		}
	}
	return false
}

// NodeSendError maps a node or transport send error to its HTTP status and JSON body for routes (such as inbox
// suggestion confirmation) that forward to a node after domain-specific checks.
func NodeSendError(w http.ResponseWriter, err error) (int, map[string]any) {
	l := i18n.OfWriter(w)
	var re *rpc.Error
	hasRPC := errors.As(err, &re)
	var data map[string]any
	if hasRPC && len(re.Data) > 0 {
		_ = json.Unmarshal(re.Data, &data)
	}
	setLocalized := func(body map[string]any, key string, args ...i18n.Args) {
		orig, _ := body["error"].(string)
		var a i18n.Args
		if len(args) > 0 {
			a = args[0]
		}
		text := i18n.T(l, key, a)
		body["error"] = text
		if _, hasDetail := body["detail"]; !hasDetail && orig != "" && orig != text {
			body["detail"] = orig
		}
	}
	refreshUserMessage := func(status int, code string, src error, body map[string]any) {
		delete(body, "user_message")
		attachCallUserMessage(l, machineOfWriter(w), status, code, src, body)
	}
	isReconnecting := errors.Is(err, ErrReconnecting) || errors.Is(err, rpc.ErrSuspended) ||
		hasRPC && re.Code == "node_reconnecting" ||
		hasRPC && re.Code == "" && (re.Message == ErrReconnecting.Error() || re.Message == rpc.ErrSuspended.Error())
	isOffline := errors.Is(err, ErrOffline) || hasRPC && (re.Code == "machine_offline" || re.Code == "no_device") ||
		hasRPC && re.Code == "" && re.Message == ErrOffline.Error() ||
		(errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)) && NodeCode(err) == "node_unreachable"
	switch {
	case (isReconnecting || isOffline) && HasInDoubtEvidence(err):
		status := callStatus(err)
		body := CallStatusBody(w, status, err)
		body["delivered"], body["retryable"] = "unknown", false
		return status, body
	case isReconnecting:
		status := http.StatusServiceUnavailable
		body := CallStatusBody(w, status, err)
		body["code"], body["delivered"], body["retryable"] = "node_reconnecting", "none", true
		setLocalized(body, "rpc-errors.reconnecting")
		refreshUserMessage(status, "node_reconnecting", ErrReconnecting, body)
		return status, body

	case isOffline:
		status := http.StatusServiceUnavailable
		body := CallStatusBody(w, status, err)
		body["code"], body["delivered"], body["retryable"] = "node_unreachable", "none", true
		setLocalized(body, "rpc-errors.offline")
		refreshUserMessage(status, "node_unreachable", ErrOffline, body)
		return status, body

	case hasRPC && IsNodeBusyRefusal(re.Code):
		status := http.StatusConflict
		body := CallStatusBody(w, status, err)
		if HasInDoubtEvidence(err) {
			body["delivered"], body["retryable"] = "unknown", false
		} else {
			body["delivered"], body["retryable"] = "none", true
			if r, ok := data["retryable"].(bool); ok {
				body["retryable"] = r
			}
		}
		if reason, _ := body["reason"].(string); bridgeReasonKeys[reason] != "" {
			detail, _ := body["detail"].(string)
			setLocalized(body, bridgeReasonKeys[reason], i18n.Args{"detail": detail})
		} else {
			switch re.Code {
			case "busy", "conversation_busy":
				if reason, _ := body["reason"].(string); reason == "switching" {
					setLocalized(body, "assistant-conversation_segments.switching")
				} else if reason == "background_tasks" && strings.TrimSpace(re.Message) != "" {
					body["error"] = re.Message
				} else {
					setLocalized(body, "assistant-conversation_segments.busy")
				}
			case "compacting":
				setLocalized(body, "assistant-start.compacting")
			case "adapter_busy":
				setLocalized(body, "external-adapter.busy")
			case "runtime_away", "handover", "node_restarting":
				setLocalized(body, "assistant-conversation_segments.unavailable")
			}
		}
		return status, body

	case hasRPC && re.Code == proto.CodeNotFound:
		status := http.StatusNotFound
		body := CallStatusBody(w, status, err)
		body["delivered"], body["retryable"] = "none", false
		key := "http-status.not_found"
		if reason, _ := body["reason"].(string); notFoundKeys[reason] != "" {
			key = notFoundKeys[reason]
		}
		setLocalized(body, key)
		return status, body

	case hasRPC && re.Code == "conversation_deleted":
		status := http.StatusGone
		body := CallStatusBody(w, status, err)
		body["code"], body["delivered"], body["retryable"] = "conversation_deleted", "none", false
		setLocalized(body, "http-status.gone")
		return status, body

	case hasRPC && re.Code == "node_closed", isMidFlightDisconnect(err, re):
		status := http.StatusBadGateway
		body := CallStatusBody(w, status, err)
		body["code"], body["delivered"], body["retryable"] = "node_unreachable", "unknown", false
		setLocalized(body, "rpc-errors.unreachable")
		refreshUserMessage(status, "node_unreachable", rpc.ErrClosed, body)
		return status, body

	case hasRPC && re.Code != "":
		status := callStatus(err)
		return status, CallStatusBody(w, status, err)

	default:
		return http.StatusBadGateway, CodeBody(w, http.StatusBadGateway, "", err)
	}
}

// WriteStartUnavailable handles a reconnect or a timeout proven to precede dispatch.
// An unanswered in-flight start must keep its own delivery outcome.
func WriteStartUnavailable(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, ErrReconnecting) && !(errors.Is(err, rpc.ErrNotSent) && NodeCode(err) == "timeout") {
		return false
	}
	if HasInDoubtEvidence(err) {
		return false
	}
	status, body := NodeSendError(w, err)
	WriteBody(w, status, body)
	return true
}

// CallStatus writes err, a node call's error, as Call does but with status: for a route whose clients already read
// Call's status as something else (a to-do's accept, where every app takes a 409 for "already handled", #7343).
func CallStatus(w http.ResponseWriter, status int, err error) {
	WriteBody(w, status, CallStatusBody(w, status, err))
}

// CallStatusBody is the body CallStatus writes, for a caller that adds to it (a to-do's answer says delivered on
// every refusal).
func CallStatusBody(w http.ResponseWriter, status int, err error) map[string]any {
	return CallStatusBodyFor(i18n.OfWriter(w), machineOfWriter(w), status, err)
}

// CallBodyFor builds the body Call would write with an explicit language and computer name.
func CallBodyFor(lang i18n.Lang, machine string, err error) map[string]any {
	return CallStatusBodyFor(lang, machine, callStatus(err), err)
}

// CallStatusBodyFor builds a call error body without an HTTP response writer, for example for a stored receipt.
func CallStatusBodyFor(lang i18n.Lang, machine string, status int, err error) map[string]any {
	machine = strings.TrimSpace(machine)
	code := NodeCode(err)
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" {
		code = re.Code
	}
	// Older nodes can include provider diagnostics in both the message and data.
	// Keep the original wire code and delivery evidence, but forward only safe sign-in fields.
	if re != nil && proto.IsAgySignInRefusal(code) {
		var data struct {
			Launcher  string `json:"launcher"`
			Delivered string `json:"delivered"`
		}
		_ = json.Unmarshal(re.Data, &data)
		body := map[string]any{"code": code, "retryable": false, "delivered": "none"}
		if data.Delivered == "unknown" || data.Delivered == "yes" {
			body["delivered"] = data.Delivered
		}
		if launcher := proto.SignInLauncher(data.Launcher); launcher != "" {
			body["launcher"] = launcher
		}
		if machine != "" {
			body["machine_name"] = machine
		}
		body["error"] = Sentence(lang, proto.CodeAgyNotLoggedIn, body)
		return body
	}
	body := Body(status, code, err)
	// delivered stays what the node said (sendsafe.go): the iOS app treats "unknown" as "maybe typed" and stops
	// retrying by itself, so a bare timeout must not claim it. Newer clients read code (timeout, node_unreachable).
	if re != nil {
		// Keep refusal details flat for existing clients, including draft and clearable.
		var data map[string]any
		if json.Unmarshal(re.Data, &data) == nil {
			for key, value := range data {
				if key == "retryable" {
					if _, ok := value.(bool); !ok {
						continue
					}
				}
				if key == "delivered" && value != "none" && value != "unknown" && value != "yes" {
					continue
				}
				body[key] = value
			}
		}
		if re.Code != "" || len(re.Data) > 0 {
			body["error"] = re.Message
		}
		body["code"] = code
		if hubWords(code) {
			explain(body, code, re.Message, lang)
		}
	}
	if re != nil && code == "assistant_control_failed" {
		// The SDK's reason must stay visible in clients that show only the summary.
		body["error"] = i18n.T(lang, "apierr-apierr.assistant_control_failed", i18n.Args{"reason": re.Message})
		if _, hasDetail := body["detail"]; !hasDetail {
			body["detail"] = re.Message
		}
	} else if re != nil && code == proto.CodeNotFound && lang != "" {
		// What the node says is not there (#9551): a summary in the request's language, its words (which session,
		// which file) the detail. Only here: the hub's own 404s keep the words they wrote.
		if _, hasDetail := body["detail"]; !hasDetail {
			body["detail"] = re.Message
		}
		key := "http-status.not_found"
		if reason, _ := body["reason"].(string); notFoundKeys[reason] != "" {
			key = notFoundKeys[reason]
		}
		body["error"] = i18n.T(lang, key)
	} else if !hubWords(code) {
		localizeFailure(body, status, err, lang)
	}
	attachCallUserMessage(lang, machine, status, code, err, body)
	return body
}

var modesMachineUserKeys = map[string]string{
	proto.CodeModesNotRunning:        "apierr-apierr.modes_not_running_machine",
	proto.CodeModesOnComputer:        "apierr-apierr.modes_on_computer_machine",
	proto.CodeModesProcessUnknown:    "apierr-apierr.modes_process_unknown_machine",
	proto.CodeModesBypassUnavailable: "apierr-apierr.modes_bypass_unavailable_machine",
	proto.CodeModesNoComposer:        "apierr-apierr.modes_no_composer_machine",
	proto.CodeModesTUIFailed:         "apierr-apierr.modes_tui_failed_machine",
}

func attachCallUserMessage(lang i18n.Lang, machine string, status int, code string, err error, body map[string]any) {
	if machine == "" {
		machine, _ = body["machine_name"].(string)
	}
	if cur, _ := body["user_message"].(string); cur != "" {
		if machine != "" {
			if existing, _ := body["machine_name"].(string); existing == "" {
				body["machine_name"] = machine
			}
		}
		return
	}
	msg := callUserMessage(lang, status, code, err, body, machine)
	if msg == "" {
		return
	}
	if machine != "" {
		if existing, _ := body["machine_name"].(string); existing == "" {
			body["machine_name"] = machine
		}
	}
	body["user_message"] = msg
}

func callUserMessage(l i18n.Lang, status int, code string, err error, body map[string]any, machine string) string {
	// Computer-named mode refusals (409) carry a user-facing explanation naming the computer.
	if machine != "" && body["partial"] != true {
		if key := modesMachineUserKeys[code]; key != "" {
			return i18n.T(l, key, i18n.Args{"machine": machine})
		}
	}
	if key := readonlyModesKey(code, body); key != "" { // the phone apps drop any other text of a 409
		return i18n.T(l, key)
	}
	if status < 500 {
		return ""
	}
	base := ""
	switch {
	case body["partial"] == true:
		base = "apierr-apierr.computer_partial_failed"
	case code == "node_reconnecting" || errors.Is(err, ErrReconnecting) || errors.Is(err, rpc.ErrSuspended):
		base = "apierr-apierr.computer_reconnecting"
	case code == proto.CodeNodeUpdating:
		base = "apierr-apierr.computer_updating"
	case errors.Is(err, ErrOffline) || code == "machine_offline" || code == "no_device" || (code == "node_unreachable" && body["delivered"] == "none"):
		base = "apierr-apierr.computer_offline"
	case code == "node_unreachable" || code == "node_closed":
		base = "apierr-apierr.computer_unreachable"
	case code == "timeout" || code == "deadline":
		base = "apierr-apierr.computer_timeout"
	case code == "delivery_unknown" || body["delivered"] == "unknown":
		base = "apierr-apierr.computer_delivery_unknown"
	case code == proto.CodeTerminalNotReady:
		base = "apierr-apierr.computer_terminal_not_ready"
	default:
		base = "apierr-apierr.computer_failed"
	}
	if machine != "" {
		return i18n.T(l, base, i18n.Args{"machine": machine})
	}
	return i18n.T(l, base+"_here")
}

// LocalizedBody preserves all machine-readable outcome fields while translating a known failure summary.
func LocalizedBody(status int, code string, err error, l i18n.Lang) map[string]any {
	body := Body(status, code, err)
	localizeFailure(body, status, err, l)
	return body
}

// LocalizeErrorJSON re-translates a stored JSON error body into l using its machine-readable code/reason/partial
// fields without modifying any other fields (used when replaying stored client_ops receipts under another language).
func LocalizeErrorJSON(l i18n.Lang, body []byte) []byte {
	if l == "" || len(body) == 0 {
		return body
	}
	var m map[string]any
	if json.Unmarshal(body, &m) != nil || m == nil {
		return body
	}
	code, _ := m["code"].(string)
	if code == "" {
		return body
	}
	var key string
	var args i18n.Args
	changed := false
	if m["partial"] == true {
		switch code {
		case "not_delivered":
			if reason, _ := m["reason"].(string); reason == "terminal_finished" {
				key = "rpc-errors.modes_partial_terminal_finished"
			} else {
				key = "rpc-errors.modes_partial_not_delivered"
			}
		case "dialog_open":
			key = "rpc-errors.modes_partial_dialog_open"
		case proto.CodeNodeOutdated:
			key = "rpc-errors.modes_partial_node_outdated"
		case proto.CodeModesBypassUnavailable:
			key = "rpc-errors.modes_bypass_unavailable"
		default:
			key = "rpc-errors.modes_partial_failed"
		}
	} else {
		switch code {
		case "not_delivered":
			if m["delivered"] != "unknown" {
				reason, _ := m["reason"].(string)
				key = notDeliveredKeys[reason]
			}
		case "dialog_open":
			key, args = dialogOpenWords(m)
		case "engine_missing":
			key, args = engineMissingWords(l, m)
		case proto.MachineUnhealthy:
			if p, ok := machineProblemOf(m); ok {
				key, args = machineProblemWords(p)
			}
		case proto.CodeAgyChannelRequired:
			if translated := Sentence(l, proto.CodeAgyChannelRequired, m); translated != "" {
				if cur, _ := m["error"].(string); cur != translated {
					m["error"] = translated
					changed = true
				}
			}
		case proto.CodeAgyChannelMismatch:
			key = "rpc-errors.agy_channel_mismatch"
		case "node_reconnecting":
			key = "rpc-errors.reconnecting"
		case proto.CodeNodeUpdating:
			key = "rpc-errors.updating"
		case "delivery_unknown":
			key = "rpc-errors.in_doubt"
			if reason, _ := m["reason"].(string); reason == "guide_retry_refused" {
				dialog, _ := m["dialog"].(string)
				retryCode, _ := m["retry_code"].(string)
				if dialog != "" && retryCode != "" {
					key = "rpc-errors.guide_retry_refused"
					args = i18n.Args{"dialog": dialog, "retry_code": retryCode}
				}
			}
		}
	}
	if key != "" {
		translated := i18n.T(l, key, args)
		if cur, _ := m["error"].(string); cur != translated {
			m["error"] = translated
			changed = true
		}
	}
	if curUM, _ := m["user_message"].(string); curUM != "" {
		machine, _ := m["machine_name"].(string)
		nextUM := ""
		if code == "assistant_offline" {
			if machine != "" {
				nextUM = i18n.T(l, "apierr-apierr.manager_offline_machine", i18n.Args{"machine": machine})
			} else {
				nextUM = i18n.T(l, "apierr-apierr.manager_offline")
			}
		} else {
			statusHint := 502
			if _, ok := modesMachineUserKeys[code]; ok && m["partial"] != true {
				statusHint = http.StatusConflict
			}
			nextUM = callUserMessage(l, statusHint, code, nil, m, machine)
		}
		if nextUM != "" && nextUM != curUM {
			m["user_message"] = nextUM
			changed = true
		}
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

var rpcFailureKeys = map[string]string{
	proto.CodeBotBlocked:           "rpc-errors.bot_blocked",
	"rewind_busy":                  "rpc-errors.rewind_busy",
	"rewind_unsupported":           "rpc-errors.rewind_unsupported",
	"rewind_mismatch":              "rpc-errors.rewind_mismatch",
	"rewind_nothing":               "rpc-errors.rewind_nothing",
	"rewind_failed":                "rpc-errors.rewind_failed",
	proto.CodeRewindBeforeCompact:  "rpc-errors.rewind_before_compact",
	proto.CodeRewindRetiredSegment: "rpc-errors.rewind_retired_segment",
	proto.CodeNotLoaded:            "rpc-errors.not_loaded", // a read that would start an agent its engine let go (Paseo, #8132)
	"skill_unavailable":            "rpc-errors.skill_unavailable",
	"timeout":                      "rpc-errors.timeout",
	"node_reconnecting":            "rpc-errors.reconnecting",
	proto.CodeNodeUpdating:         "rpc-errors.updating", // a read while Persona updates the computer (devices deploy_reads.go, #35788)
	"node_unreachable":             "rpc-errors.unreachable",
	"data_dir_too_long":            "rpc-errors.data_dir_too_long", // no directory holds the runner's socket names (node/assistant_runner.go)
	"internal":                     "rpc-errors.failed",
	"input_draft":                  "rpc-errors.input_draft",
	proto.CodeTurnOverBackground:   "rpc-errors.turn_over_background", // a Stop that found the turn over (#10828)
	"dialog_open":                  "rpc-errors.dialog_open",
	// an owner's message to an Agent with older messages held for it (devices held.go, #10661)
	"held_ahead":      "rpc-errors.held_ahead",
	"held_not_kept":   "rpc-errors.held_not_kept",
	"held_full":       "rpc-errors.held_full",
	"held_start_full": "rpc-errors.held_start_full",
	// the first message to a Codex opened with no first message (node/codex_waiting.go, #4961)
	"codex_not_ready":                 "rpc-errors.codex_not_ready",
	"codex_first_text":                "rpc-errors.codex_first_text",
	"codex_first_unconfirmed":         "rpc-errors.codex_first_unconfirmed",
	"codex_waiting":                   "rpc-errors.codex_waiting",
	"codex_compact_busy":              "rpc-errors.codex_compact_busy", // a /compact while its app-server runs a turn (node/codex_remote_compact.go, #10188)
	"codex_writer_busy":               "rpc-errors.codex_writer_busy",
	"codex_no_box":                    "rpc-errors.codex_no_box",
	"codex_no_box_here":               "rpc-errors.codex_no_box_here", // the same in a pane the user picked (#5504)
	"prompt_changed":                  "rpc-errors.prompt_changed",
	"attach_busy":                     "rpc-errors.attach_busy",
	proto.CodeTerminalNotReady:        "rpc-errors.terminal_not_ready",
	proto.CodeForkResumeFailed:        "rpc-errors.fork_resume_failed",         // a branch's first message that could not start it (node/fork.go, #22976)
	proto.CodeCodexNotLoggedIn:        "rpc-errors.codex_not_logged_in",        // a start that met Codex's sign-in screen (node/codex_start.go)
	proto.CodeCodexInvalidConfigModel: "rpc-errors.codex_invalid_config_model", // invalid model in ~/.codex/config.toml (node/codex_models_cache.go)
	proto.CodeClaudeNotLoggedIn:       "rpc-errors.claude_not_logged_in",       // a terminal Claude start whose probe authoritatively reported signed-out (node/claude_start_signin.go, #22966)
	proto.CodeAgyNotLoggedIn:          "rpc-errors.agy_not_logged_in",          // Antigravity start or session/resume refused before execution as signed out (#33481)
	// a message to a signed-out Cursor, refused before it reached Cursor (node/agentexec/cursor AssistantError)
	"cursor_acp_auth_required": "rpc-errors.assistant_cursor_signed_out",
	// a start that named the Antigravity companion while it is not connected (node/starthost.go, #13447)
	proto.CodeAgyCompanionOffline: "rpc-errors.agy_companion_offline",
	// Antigravity startup refusals (#21106): pool at capacity, upgrade drain, cold-start gate timeout, compat mismatch
	proto.CodeAgyPoolFull:         "rpc-errors.agy_pool_full",
	proto.CodeAgyUpgrading:        "rpc-errors.agy_upgrading",
	proto.CodeAgyColdStartTimeout: "rpc-errors.agy_cold_start_timeout",
	// Post-dispatch registration timeout (#24107); the _reason template appends the bridge's deterministic last_error.
	proto.CodeAgyStartTimeout:    "rpc-errors.agy_start_timeout",
	proto.CodeAgyIncompatible:    "rpc-errors.agy_incompatible",
	proto.CodeAgyMCPUnavailable:  "rpc-errors.agy_mcp_unavailable",
	proto.CodeAgyChannelRequired: "rpc-errors.agy_channel_required",
	proto.CodeAgyChannelMismatch: "rpc-errors.agy_channel_mismatch",
	// Per-session Antigravity role overrides are checked before the prompt.
	proto.CodeOrchestratorOverrideUnsupported: "rpc-errors.orchestrator_override_unsupported",
	// Exclusive task workspace concurrency refusals (#21106)
	proto.CodeWorkspaceStartInFlight: "rpc-errors.workspace_start_in_flight",
	proto.CodeWorkspaceSessionActive: "rpc-errors.workspace_session_active",
	// a start's new tab stopped on its shell (node/shellsettle.go, #2570)
	proto.CodeShellWaiting:      "rpc-errors.shell_waiting",
	proto.CodeStartLineRejected: "rpc-errors.start_line_rejected",
	"start_tab_gone":            "rpc-errors.start_tab_gone", // the app's answer to its question (node/startcontinue.go, #10365)
	"start_not_waiting":         "rpc-errors.start_not_waiting",
	"choice_not_offered":        "rpc-errors.choice_not_offered",
	proto.CodeSecretEnvGone:     "rpc-errors.secret_env_gone", // a hand-off's values went with the start that took them
	"node_outdated":             "rpc-errors.node_outdated",
	// A private-profile switch is refused before any message reaches the CLI.
	"assistant_launcher_profile_switch":  "rpc-errors.assistant_launcher_profile_switch",
	"assistant_model_unresolved":         "rpc-errors.assistant_model_unresolved",
	"codex_default_model_unavailable":    "rpc-errors.codex_default_model_unavailable",
	"assistant_service_tier_start_only":  "rpc-errors.assistant_service_tier_start_only",
	"assistant_service_tier_unsupported": "rpc-errors.assistant_service_tier_unsupported",
	"assistant_service_tier_refused":     "rpc-errors.assistant_service_tier_refused",
	"agent_speed_unsupported":            "rpc-errors.agent_speed_unsupported",
	"agent_speed_start_only":             "rpc-errors.agent_speed_start_only",
	"agent_speed_model":                  "rpc-errors.agent_speed_model",
	"session_speed_unsupported":          "rpc-errors.session_speed_unsupported",
	"session_speed_refused":              "rpc-errors.session_speed_refused",
	"session_speed_unconfirmed":          "rpc-errors.session_speed_unconfirmed",
	"agent_speed_invalid":                "rpc-errors.agent_speed_invalid",
	"readonly_unsupported":               "rpc-errors.readonly_unsupported",
	"assistant_supervision_runtime":      "rpc-errors.assistant_supervision_runtime",
	"assistant_supervision_account":      "rpc-errors.assistant_supervision_account",
	// a start whose engine runs only its own launchers and has none of the launcher's kind (#8140); the engine's own
	// words, naming the launcher, stay in detail
	proto.CodeLauncherKindMissing:  "rpc-errors.launcher_kind_missing",
	proto.CodeLauncherIncompatible: "rpc-errors.launcher_incompatible",
	"assistant_in_doubt":           "rpc-errors.in_doubt",
	"delivery_unknown":             "rpc-errors.in_doubt",
	// queued messages sent now (#6088)
	"nothing_queued":             "rpc-errors.nothing_queued",
	"send_now_unsupported":       "rpc-errors.send_now_unsupported",
	"send_now_input_unsupported": "rpc-errors.send_now_input_unsupported", // #44285: a queued item has input steer cannot forward
	"send_now_unrecognized":      "rpc-errors.send_now_unrecognized",      // #2467
	"send_now_in_doubt":          "rpc-errors.in_doubt",
	// a T3 Code thread's held queue sent now (node/t3codebridge_queue.go, #30129)
	"t3code_send_now_unmovable": "rpc-errors.t3code_send_now_unmovable",
	"t3code_send_now_unchecked": "rpc-errors.t3code_send_now_unchecked",
	"t3code_send_now_access":    "rpc-errors.t3code_send_now_access",
	// queued messages edited where no pane takes the keys: a Claude in its desktop app, a background one (#12789)
	"queue_edit_unsupported":             "rpc-errors.queue_edit_unsupported",
	"queue_reconciled":                   "rpc-errors.queue_reconciled",
	"queue_text_ambiguous":               "rpc-errors.queue_text_ambiguous",
	"queue_edit_in_doubt":                "rpc-errors.queue_edit_in_doubt",
	"queue_attachment_identity_required": "rpc-errors.queue_attachment_identity_required",
	// a new agent's worktree (#6115)
	"not_a_repository":  "rpc-errors.not_a_repository",
	"not_our_worktree":  "rpc-errors.not_our_worktree",
	"worktree_in_use":   "rpc-errors.worktree_in_use",
	"worktree_dirty":    "rpc-errors.worktree_dirty",
	"worktree_unmerged": "rpc-errors.worktree_unmerged",
	// a preview's server with no terminal engine to run in (node/preview_launch.go)
	"preview_no_terminal": "rpc-errors.preview_no_terminal",
	// a space to rename that no engine of the computer lists any more (node/rename.go)
	"space_gone": "rpc-errors.space_gone",
	// a Claude session outside Persona's terminals, through its peer inbox (node/claudepeer.go)
	"peer_unsupported": "rpc-errors.peer_unsupported",
	"peer_unreachable": "rpc-errors.peer_unreachable",
	"peer_too_long":    "rpc-errors.peer_too_long",
	"peer_unconfirmed": "rpc-errors.peer_unconfirmed",
	"peer_held":        "rpc-errors.peer_held", // a bypass permissions session holds it for approval at the computer
	"peer_command":     "rpc-errors.peer_command",
	// a desktop app session nothing runs, which the app did not open in time (node/claudedesktop_open.go)
	"desktop_open_failed": "rpc-errors.desktop_open_failed",
	// the node menus' Git ▸ Pull / Push / Fetch and the Git pane's Pull (#1888); the *_failed ones carry git's words
	"no_directory":        "rpc-errors.no_directory",
	"detached_head":       "rpc-errors.detached_head",
	"no_upstream":         "rpc-errors.no_upstream",
	"uncommitted_changes": "rpc-errors.uncommitted_changes",
	"not_fast_forward":    "rpc-errors.not_fast_forward",
	"push_rejected":       "rpc-errors.push_rejected",
	"pull_failed":         "rpc-errors.pull_failed",
	"push_failed":         "rpc-errors.push_failed",
	"fetch_failed":        "rpc-errors.fetch_failed",
	// session.modes (node/modes.go, #1843)
	proto.CodeModesOnComputer:        "rpc-errors.modes_on_computer",
	proto.CodeModesNotRunning:        "rpc-errors.modes_not_running",
	proto.CodeModesUnsupported:       "rpc-errors.modes_unsupported",
	proto.CodeModesProcessUnknown:    "rpc-errors.modes_process_unknown",
	proto.CodeModesBypassUnavailable: "rpc-errors.modes_bypass_unavailable",
	proto.CodeModesNoComposer:        "rpc-errors.modes_no_composer",
	proto.CodeModesTUIFailed:         "rpc-errors.modes_tui_failed",
	proto.CodeEffortChangePending:    "rpc-errors.effort_change_pending",
	// session.modes on a Codex on the terminal route (node/codex_terminal_modes.go, #12572); the refusal is Codex's words
	proto.CodeModesCodexVersion:     "rpc-errors.modes_codex_version",
	proto.CodeModesCodexNoRollout:   "rpc-errors.modes_codex_no_rollout",
	proto.CodeModesCodexRefused:     "rpc-errors.modes_codex_refused",
	proto.CodeModesCodexUnconfirmed: "rpc-errors.modes_codex_unconfirmed",
	// a message to a stopped agent: read-only, its terminal page's Resume brings it back (node stopped.go, #4754)
	"agent_stopped":      "rpc-errors.agent_stopped",
	"resume_not_allowed": "rpc-errors.resume_not_allowed",
	"stop_not_saved":     "rpc-errors.stop_not_saved",
	"omp_options":        "rpc-errors.omp_options",
	// a call that would drive an agy conversation an agy in a terminal has open (node/agypresence.go, #13603)
	"agy_in_terminal": "rpc-errors.agy_in_terminal",
	// session.modes for an Antigravity conversation in a wrapped external-terminal agy (node/agyoutside.go)
	proto.CodeAgyModelInTerminal: "rpc-errors.agy_model_in_terminal",
	// a message to an omp session the node cannot resume: no usable session file (node/ompresume.go)
	"omp_resume_unknown": "rpc-errors.omp_resume_unknown",
	// a resume Orca does not carry out from the phone: an omp session's (node/ompresume.go), and an older node's refusal of
	// every agent but Claude Code (#17044)
	"orca_resume": "rpc-errors.orca_resume",
	// a launcher resume of a pi, Cursor or agy session (node/control.go)
	"work_agent_resume": "rpc-errors.work_agent_resume",
	// a message to a session whose last pane is still open with its agent not in front (node/sendsafe.go notRunningRefusal)
	"agent_not_in_front": "rpc-errors.agent_not_in_front",
	// a resume of a conversation the computer has nothing of (node/control.go resumeKnown, #10941)
	proto.CodeResumeUnknown: "rpc-errors.resume_unknown",
	// a call a stopped omp has nothing to answer with: rename, interrupt, modes, queue, close (node/ompcalls.go)
	"omp_stopped": "rpc-errors.omp_stopped",
	// a start in a directory whose name can't be typed into a terminal (node/hostorca_launch.go)
	proto.CodeDirectoryUntypable:   "rpc-errors.directory_untypable",
	proto.CodeDirectoryMissing:     "rpc-errors.directory_missing",
	proto.CodeDirectoryUnavailable: "rpc-errors.directory_unavailable",
	// a running Agent's switch to another launcher, picked and carried out by the next message (node/sessionexec/switchflow/launcher.go)
	proto.CodeSwitchStale:           "rpc-errors.switch_stale",
	proto.CodeSwitchPickModel:       "rpc-errors.switch_pick_model",
	proto.CodeSwitchUnderWay:        "rpc-errors.switch_under_way",
	proto.CodeSwitchUnsupported:     "rpc-errors.switch_unsupported",
	proto.CodeSwitchLauncherMissing: "rpc-errors.switch_launcher_missing",
	proto.CodeSwitchOtherAgent:      "rpc-errors.switch_other_agent",
	proto.CodeSwitchModelLocked:     "rpc-errors.switch_model_locked",
	proto.CodeSwitchConfigDir:       "rpc-errors.switch_config_dir",
	proto.CodeSwitchNotStopped:      "rpc-errors.switch_not_stopped",
	proto.CodeSwitchFailed:          "rpc-errors.switch_failed",
	proto.CodeSwitchFailedStopped:   "rpc-errors.switch_failed_stopped",
	proto.CodeSwitchBusy:            "rpc-errors.switch_busy",
	proto.CodeClearUnsupported:      "rpc-errors.clear_unsupported",
	proto.CodeClearBusy:             "rpc-errors.clear_busy",
	proto.CodeClearNotStopped:       "rpc-errors.clear_not_stopped",
	proto.CodeClearFailed:           "rpc-errors.clear_failed",
	proto.CodeClearFailedStopped:    "rpc-errors.clear_failed_stopped",
	// a start Orca could not place: no project open there, or the chosen workspace gone (node/hostorca_launch.go)
	"orca_not_registered":        "rpc-errors.orca_not_registered",
	"orca_workspace_unavailable": "rpc-errors.orca_workspace_unavailable",
	// a resume of a session another app's runtime owns, an Orca chat's (node/control.go)
	"runtime_session": "rpc-errors.runtime_session",
	// Orca's Codex launch settings a stock Codex start would follow (node/codex_orca_launch_defaults.go); reasonKeys words
	// each case, this one an older node's refusal without a reason
	"codex_launch_preferences": "rpc-errors.codex_launch_preferences",
	// the terminal browser's actions and a start's new tab (node/panes.go, panes_actions.go, retire.go newTab): the
	// engine's own words, data detail, in the summary
	"terminal_open_failed":    "rpc-errors.terminal_open_failed",
	"home_space_unavailable":  "rpc-errors.home_space_unavailable", // panes.home on an engine without one (node/panes_home.go)
	"home_space_rename":       "rpc-errors.home_space_rename",      // a rename of the home space (node/hostherdr_launch.go)
	"tab_close_failed":        "rpc-errors.tab_close_failed",
	"pane_close_failed":       "rpc-errors.pane_close_failed",
	"pane_split_failed":       "rpc-errors.pane_split_failed",
	"tab_name_invalid":        "rpc-errors.tab_name_invalid",
	"tab_gone":                "rpc-errors.tab_gone",
	"pane_gone":               "rpc-errors.pane_gone",
	"pane_has_agent":          "rpc-errors.pane_has_agent",
	"pane_not_at_prompt":      "rpc-errors.pane_not_at_prompt",
	"pane_directory_unknown":  "rpc-errors.pane_directory_unknown",
	"pane_foreground_unknown": "rpc-errors.pane_foreground_unknown",
	// a Close of an Agent that runs in no terminal of the computer and is not one Persona started (node/control.go)
	"close_not_in_terminal": "rpc-errors.close_not_in_terminal",
}

// reasonKeys word a refusal whose code covers several cases by its data reason (the Orca paths', #17057): a close of a
// stopped Agent whose terminal changed (agent_busy, which also stands for other refusals with words of their own), Orca's
// Codex launch settings, a session that is not running for a known reason, a capability the computer's engine lacks.
// The data's detail, engine (an id, named by proto.EngineNames), seconds, program and max fill the words (reasonArgs).
var reasonKeys = map[string]map[string]string{
	"agent_busy": {"terminal_changed": "rpc-errors.agent_busy_terminal_changed"},
	// an Antigravity send whose Persona tools did not load because agy could not reach Google (#31745)
	proto.CodeAgyMCPUnavailable: {"google_unreachable": "rpc-errors.agy_google_unreachable"},
	// a model or thinking effort change (each effort is a model variant) while Antigravity replies (#37054)
	"busy": {"agy_turn_running": "assistant-conversation_segments.agy_turn_running"},
	"codex_launch_preferences": {
		"unreadable": "rpc-errors.codex_launch_preferences_unreadable",
		"custom":     "rpc-errors.codex_launch_preferences_custom",
		"shell":      "rpc-errors.codex_launch_preferences_shell",
		"quoting":    "rpc-errors.codex_launch_preferences_quoting",
	},
	// a start refused for what the wrapper script behind codex does (node/codex_start.go codexWrapperRefusal, #40293)
	"codex_launcher":       codexWrapperKeys,
	"codex_resume":         {"wrapper_resume": "node-codex-start.wrapper_resume"},
	"readonly_unsupported": codexWrapperKeys,
	"not_running": {
		"directory_gone": "rpc-errors.not_running_directory_gone",
		"resume_timeout": "rpc-errors.not_running_resume_timeout",
		"agent_exited":   "rpc-errors.not_running_agent_exited",
	},
	"pane_foreground_unknown": {"unreadable": "rpc-errors.pane_foreground_unreadable"},
	"unsupported":             {"engine_unsupported": "rpc-errors.engine_unsupported", "terminal_unsupported": "rpc-errors.terminal_unsupported"},
	proto.CodeModesUnsupported: {
		"session_modes_unavailable": "rpc-errors.session_modes_unavailable",
		// a permission change of an Antigravity Desktop conversation (integrations/antigravity/src/desktop-permissions.ts)
		"desktop_modes_outdated":    "rpc-errors.desktop_modes_outdated",
		"desktop_modes_managed":     "rpc-errors.desktop_modes_managed",
		"desktop_modes_not_applied": "rpc-errors.desktop_modes_not_applied",
	},
	proto.CodeLauncherIncompatible: {
		"agy_companion_launcher_unsupported":      "rpc-errors.agy_companion_launcher_unsupported",
		"assistant_agent_switch_new_conversation": "rpc-errors.assistant_agent_switch_new_conversation",
		"inbox_launcher_unsupported":              "rpc-errors.inbox_launcher_unsupported",
		"runtime_launcher_switch_unsupported":     "rpc-errors.runtime_launcher_switch_unsupported",
	},
}

// codexWrapperKeys word why Codex is not started through a wrapper script, naming it (data script, "~/bin/codex:3").
var codexWrapperKeys = map[string]string{
	"wrapper_remote":      "node-codex-start.wrapper_remote",
	"wrapper_arguments":   "node-codex-start.wrapper_arguments",
	"wrapper_lookup":      "node-codex-start.wrapper_lookup",
	"wrapper_unreadable":  "node-codex-start.wrapper_unreadable",
	"wrapper_permissions": "node-codex-start.wrapper_permissions",
	"wrapper_unverified":  "node-codex-start.wrapper_unverified",
	"wrapper_hook":        "node-codex-start.wrapper_hook",
}

// readonlyModesKey words the refusal of a permission change of a session dispatched read-only (#46122); "" for any other.
// A partial change says first what did change.
func readonlyModesKey(code string, data map[string]any) string {
	if code != proto.CodeModesUnsupported || data["dispatch_readonly"] != true || data["partial"] == true {
		return ""
	}
	return "rpc-errors.session_modes_readonly"
}

// reasonKey is the key reasonKeys words a refusal by, its code and data reason; "" for any other. A stopped Agent's
// terminal that holds something else names it (occupant: agent, command or shell, node/close_occupant.go, #22965).
func reasonKey(code string, data map[string]any) string {
	reason, _ := data["reason"].(string)
	if key := readonlyModesKey(code, data); key != "" {
		return key
	}
	if code == "agent_busy" && reason == "terminal_changed" {
		switch occupant, _ := data["occupant"].(string); occupant {
		case "agent":
			if working, _ := data["working"].(bool); working {
				return "rpc-errors.agent_busy_terminal_agent_working"
			}
			return "rpc-errors.agent_busy_terminal_agent"
		case "command", "shell":
			return "rpc-errors.agent_busy_terminal_" + occupant
		}
	}
	return reasonKeys[code][reason]
}

// reasonArgs are the arguments a refusal's data gives its words: detail (the engine's or Orca's own words), engine (its
// name), seconds, program, max, what a stopped Agent's terminal holds now (its title and folder), and a wrapper script.
func reasonArgs(data map[string]any) i18n.Args {
	args := i18n.Args{}
	for _, k := range []string{"detail", "program", "title", "folder", "script"} {
		if s, _ := data[k].(string); s != "" {
			args[k] = s
		}
	}
	if engine, _ := data["engine"].(string); engine != "" {
		args["engine"] = cmp.Or(proto.EngineNames[engine], engine)
	}
	for _, k := range []string{"seconds", "max"} {
		if n, ok := data[k].(float64); ok {
			args[k] = n
		}
	}
	return args
}

// notFoundKeys word a node's or runtime's not_found by why its session can't be read (data.reason,
// node/transcript_files.go readErr, #11388, #17176). One without a known reason (an older node, a runtime's own
// answer, a missing file) keeps the plain summary.
var notFoundKeys = map[string]string{
	proto.NotFoundNoTranscript:      "apierr-apierr.session_no_transcript",
	proto.NotFoundUnknownSession:    "apierr-apierr.session_unknown",
	proto.NotFoundSessionUnreadable: "apierr-apierr.session_unreadable",
}

// bridgeReasonKeys word bridge refusals by reason, including T3 Code queue recovery. Orca is not
// running, turned the request down, may or may not have done it, or no longer has the chat; a chat it closed takes no
// mode change; a permission mode the chat's provider does not take, or that this Orca changes only in its own apps; an
// Orca that cannot rename chats; a chat Orca can't open for that provider on the computer, its chat runtime not
// installed there or for a reason in Orca's words, naming the provider (data program, node/orcabridge_start.go
// orcaStartErr, #17684); a waiting message that cannot be changed any more, the queue being another than the app showed
// or the message with the agent already (#41192).
var bridgeReasonKeys = map[string]string{
	"t3code_queue_recovery":           "rpc-errors.t3code_queue_recovery",
	"t3code_queue_recovery_truncated": "rpc-errors.t3code_queue_recovery_truncated",

	"orca_away":                 "rpc-errors.orca_away",
	"orca_away_page":            "rpc-errors.orca_away_page", // an inline visual asked for meanwhile (#41194)
	"orca_refused":              "rpc-errors.orca_refused",
	"orca_unknown":              "rpc-errors.orca_unknown",
	"orca_session_gone":         "rpc-errors.orca_session_gone",
	"orca_closed":               "rpc-errors.orca_closed",
	"orca_mode_unsupported":     "rpc-errors.orca_mode_unsupported",
	"orca_mode_in_orca":         "rpc-errors.orca_mode_in_orca",
	"orca_rename_unsupported":   "rpc-errors.orca_rename_unsupported",
	"orca_start_unsupported":    "rpc-errors.orca_start_unsupported",
	"orca_start_folder":         "rpc-errors.orca_start_folder",
	"orca_start_launcher":       "rpc-errors.orca_start_launcher",
	"orca_chat_runtime_missing": "rpc-errors.orca_chat_runtime_missing",
	"orca_chat_unavailable":     "rpc-errors.orca_chat_unavailable",
	"orca_unsupported":          "rpc-errors.orca_unsupported", // a call the bridge does not take (#17057)
	"orca_queue_changed":        "rpc-errors.orca_queue_changed",
	"orca_queue_taken":          "rpc-errors.orca_queue_taken",
	"queue_changed":             "rpc-errors.orca_queue_changed", // the same words for any agent's queue
	"queue_taken":               "rpc-errors.orca_queue_taken",
	// a rewind with the files (#41193): refused with nothing changed, or done without them
	"orca_rewind_no_checkpoint": "rpc-errors.orca_rewind_no_checkpoint",
	"orca_rewind_not_git":       "rpc-errors.orca_rewind_not_git",
	"orca_rewind_folder_busy":   "rpc-errors.orca_rewind_folder_busy",
	"orca_rewind_files_failed":  "rpc-errors.orca_rewind_files_failed",
	"orca_rewind_files_partly":  "rpc-errors.orca_rewind_files_partly",
}

// openElsewhereKeys word the node's open_elsewhere refusal by where the session is open (node/openelsewhere.go
// whereOpen). One without a known where (an older node, an Agent runtime's own refusal) keeps its words.
var openElsewhereKeys = map[string]string{
	"desktop":     "rpc-errors.open_elsewhere_desktop",
	"terminal":    "rpc-errors.open_elsewhere_terminal",
	"program":     "rpc-errors.open_elsewhere_program",
	"other":       "rpc-errors.open_elsewhere_other",
	"agents_list": "rpc-errors.open_elsewhere_agents_list",
}

// engineMissingKeys word the node's engine_missing refusal by why its engine could not take the start (data reason,
// node/orcaengine.go orcaMissing, #17037), naming the engine (data engine). One without both (an older node, a
// refusal about the machine's whole engine set) keeps its words.
var engineMissingKeys = map[string]string{
	"not_running":   "rpc-errors.engine_not_running",
	"not_installed": "rpc-errors.engine_not_installed",
	"incompatible":  "rpc-errors.engine_incompatible",
	// the start's engine did not answer (node/control.go workspaceFor), and herdr's autostart failed too; a stopped
	// session's resume with no engine to open it in (node/pi.go); a start naming an engine the computer does not turn on
	// (node/starthost.go) (#17057)
	"unavailable":        "rpc-errors.engine_unavailable",
	"start_failed":       "rpc-errors.engine_start_failed",
	"resume_unavailable": "rpc-errors.engine_resume_unavailable",
	"not_enabled":        "rpc-errors.engine_not_enabled",
	// the classic herdr server answered but its pane layout was stale (pane_not_found on the start path) and the
	// node's one-shot resync+recycle recovery could not restore it (#19711); the words tell the owner to restart
	// herdr on the computer.
	"herdr_degraded": "rpc-errors.engine_herdr_degraded",
}

// engineNoneReason is engine_missing's reason on a computer that turns on no engine at all (node/engine.go
// noEngineRefusal): there is no engine to name.
const engineNoneReason = "none"

// engineSwitchKeys word an engine_missing refusal that also names the other engines the computer has (data
// available, node/control.go workspaceFor, #31300): those engines and where to switch to one, instead of only
// installing the missing one.
var engineSwitchKeys = map[string]string{
	"unavailable":  "rpc-errors.engine_unavailable_switch",
	"start_failed": "rpc-errors.engine_start_failed_switch",
}

// engineMissingWords is the key and arguments, in l, of an engine_missing refusal whose data says which engine and
// why (engineMissingKeys), and which other engines the computer has (engineSwitchKeys), or that there is none
// (engineNoneReason); "" for one that does not.
func engineMissingWords(l i18n.Lang, data map[string]any) (string, i18n.Args) {
	engine, _ := data["engine"].(string)
	reason, _ := data["reason"].(string)
	if reason == engineNoneReason {
		return "rpc-errors.engine_none", nil
	}
	name := proto.EngineNames[engine]
	if name == "" || engineMissingKeys[reason] == "" {
		return "", nil
	}
	if others := otherEngineNames(data["available"], engine); len(others) > 0 && engineSwitchKeys[reason] != "" {
		return engineSwitchKeys[reason], i18n.Args{"engine": name,
			"available": strings.Join(others, i18n.T(l, "rpc-errors.engine_list_separator"))}
	}
	return engineMissingKeys[reason], i18n.Args{"engine": name}
}

// otherEngineNames are the names of the engines an engine_missing refusal's data available lists, other than the
// refused engine; ones this hub does not know are left out (a newer node).
func otherEngineNames(available any, refused string) []string {
	list, _ := available.([]any)
	var names []string
	for _, v := range list {
		id, _ := v.(string)
		if name := proto.EngineNames[id]; name != "" && id != refused && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// notDeliveredKeys word the node's generic not_delivered refusal by reason (node/sendsafe.go deliveryRefusal), and a
// screen the node could not read before typing (screen_unreadable, #17057); specific refusals that carry their own
// recovery instructions (a cut dialog, a botmux probe failure) omit reason and keep their own words.
var notDeliveredKeys = map[string]string{
	"agy_eligibility":   "rpc-errors.agy_eligibility",
	"terminal_refused":  "rpc-errors.not_delivered",
	"terminal_finished": "rpc-errors.not_delivered_finished",
	"screen_unreadable": "rpc-errors.not_delivered_screen_unreadable",
	// botmux's 403 on a send as the owner (node/sendsafe.go botmuxOwnerRefusedError).
	"botmux_owner_unresolved": "rpc-errors.not_delivered_botmux_owner_unresolved",
	"botmux_owner_mismatch":   "rpc-errors.not_delivered_botmux_owner_mismatch",
	"botmux_owner_refused":    "rpc-errors.not_delivered_botmux_owner_refused",
}

func localizeFailure(body map[string]any, status int, err error, l i18n.Lang) {
	if l == "" {
		return
	}
	original, _ := body["error"].(string)
	localized := i18n.Localize(err, l)
	// A typed structured error owns its summary; do not replace it with a generic transport message.
	if _, ok := err.(interface{ Text(i18n.Lang) string }); ok || localized != err.Error() {
		body["error"] = localized
		return
	}
	code, _ := body["code"].(string)
	if code == proto.MachineUnhealthy { // a start the node refused for a machine problem (#20496): its numbers, in l
		if p, ok := machineProblemOf(body); ok {
			body["error"] = MachineProblemText(l, p)
			return
		}
	}
	key := rpcFailureKeys[code]
	args := i18n.Args{"reason": original}
	if code == "send_now_unrecognized" && body["reason"] == "codex_head_changed" {
		key = "rpc-errors.codex_head_changed"
	}
	if code == "send_now_in_doubt" {
		switch body["reason"] {
		case "codex_queue_pending":
			key = "rpc-errors.codex_queue_pending"
		case "codex_queue_departed":
			key = "rpc-errors.codex_queue_departed"
		case "codex_queue_web":
			key = "rpc-errors.codex_queue_web"
		}
	}
	if code == "queue_edit_in_doubt" {
		if pos, ok := body["position"].(string); ok && pos != "" {
			args["position"] = pos
			if _, ok := body["queue"]; !ok {
				key = "rpc-errors.codex_move_in_doubt"
			}
		}
	}
	if code == proto.CodeNodeOutdated && body["reason"] == nodeproto.SessionClear {
		if machine, _ := body["machine_name"].(string); machine != "" {
			key, args["machine"] = "rpc-errors.session_clear_node_outdated", machine
		}
	}
	for k, v := range reasonArgs(body) { // what a refusal's words name: the engine's words, the engine, a program (#17057)
		args[k] = v
	}
	if code == proto.CodeCodexInvalidConfigModel {
		if model, _ := body["model"].(string); model != "" {
			args["model"] = model
			if sug, _ := body["suggestion"].(string); sug != "" {
				args["suggestion"] = sug
				key = "apierr-apierr.codex_invalid_config_model_suggest"
			} else {
				key = "apierr-apierr.codex_invalid_config_model"
			}
		}
	}
	if code == "assistant_model_unresolved" {
		model, _ := body["model"].(string)
		launcher, _ := body["launcher"].(string)
		if model != "" && launcher != "" {
			args["model"], args["launcher"] = model, launcher
		} else {
			key = ""
		}
	}
	if code == "codex_default_model_unavailable" {
		if launcher, _ := body["launcher"].(string); launcher != "" {
			args["launcher"] = launcher
		} else {
			key = ""
		}
	}
	if code == "assistant_supervision_runtime" {
		var names []string
		if values, ok := body["launchers"].([]any); ok {
			for _, v := range values {
				if name, ok := v.(string); ok && name != "" {
					names = append(names, name)
				}
			}
		}
		label := strings.Join(names, ", ")
		if label == "" {
			label = i18n.T(l, "rpc-errors.assistant_supervision_none")
		}
		args["launchers"] = label
	}
	if code == "codex_no_box" || code == "codex_no_box_here" {
		var re *rpc.Error
		var detail struct {
			Seconds float64 `json:"seconds"`
		}
		if errors.As(err, &re) && json.Unmarshal(re.Data, &detail) == nil && detail.Seconds > 0 {
			args["seconds"] = detail.Seconds
			if code == "codex_no_box_here" {
				key = "node-codex-start.no_box_here"
			} else {
				key = "node-codex-start.no_box"
			}
		}
	}
	if code == "open_elsewhere" {
		where, _ := body["where"].(string)
		key = openElsewhereKeys[where]
	}
	if code == "engine_missing" {
		if k, a := engineMissingWords(l, body); k != "" {
			key = k
			maps.Copy(args, a) // the engine, and the other engines the computer has (#31300)
		}
	}
	if code == "not_running" {
		// Only the node's refusal that names the engine (node/sendsafe.go notRunningRefusal, #17044): not_running's other
		// words (a runtime's, a resume that never came up) stay as the node wrote them.
		reason, _ := body["reason"].(string)
		engine, _ := body["engine"].(string)
		if reason == proto.NotRunningEngine && engine != "" {
			key, args["engine"] = "rpc-errors.not_running_engine", engine
		}
	}
	if k := reasonKey(code, body); k != "" {
		key = k
	}
	if body["partial"] == true {
		switch code {
		case "not_delivered":
			if reason, _ := body["reason"].(string); reason == "terminal_finished" {
				key = "rpc-errors.modes_partial_terminal_finished"
			} else {
				key = "rpc-errors.modes_partial_not_delivered"
			}
		case "dialog_open":
			key = "rpc-errors.modes_partial_dialog_open"
		case proto.CodeNodeOutdated:
			key = "rpc-errors.modes_partial_node_outdated"
		case proto.CodeModesBypassUnavailable:
			key = "rpc-errors.modes_bypass_unavailable"
		default:
			key = "rpc-errors.modes_partial_failed"
		}
	} else if code == "dialog_open" {
		key, args = dialogOpenWords(body)
	} else if code == "not_delivered" && body["delivered"] != "unknown" {
		reason, _ := body["reason"].(string)
		key = notDeliveredKeys[reason]
	} else if code == "delivery_unknown" {
		if reason, _ := body["reason"].(string); reason == "guide_retry_refused" {
			dialog, _ := body["dialog"].(string)
			retryCode, _ := body["retry_code"].(string)
			if dialog != "" && retryCode != "" {
				key = "rpc-errors.guide_retry_refused"
				args["dialog"], args["retry_code"] = dialog, retryCode
			}
		}
	}
	// A bridge's refusal under a generic code (runtime_away, refused, unknown, session_gone) words its reason; Orca's own
	// words, when it gave any, are the detail (node/orcabridge.go orcaChatErr).
	if reason, _ := body["reason"].(string); bridgeReasonKeys[reason] != "" {
		key = bridgeReasonKeys[reason]
		detail, _ := body["detail"].(string)
		args["detail"] = detail
	}
	if code == "node_reconnecting" || errors.Is(err, ErrReconnecting) || errors.Is(err, rpc.ErrSuspended) {
		key = "rpc-errors.reconnecting"
	} else if errors.Is(err, ErrOffline) {
		key = "rpc-errors.offline"
	}
	var syntax *json.SyntaxError
	var wrongType *json.UnmarshalTypeError
	if status == http.StatusBadRequest && (errors.As(err, &syntax) || errors.As(err, &wrongType) || errors.Is(err, io.EOF)) {
		key = "http-status.bad_request"
	}
	if key == "" {
		return
	}
	// a summary that names {reason} carries the original words (git's, for a failed pull or push)
	body["error"] = i18n.T(l, key, args)
	switch code {
	case "assistant_launcher_profile_switch", "assistant_model_unresolved", "codex_default_model_unavailable", "assistant_service_tier_start_only", "assistant_service_tier_unsupported", "assistant_service_tier_refused":
		// The native diagnostic is not a person-facing instruction; the stable, translated refusal says what to do.
		return
	}
	if _, hasDetail := body["detail"]; !hasDetail && original != body["error"] {
		body["detail"] = original
	}
}

// RPCText localizes only canonical transport strings after a stream has lost the typed error.
func RPCText(l i18n.Lang, text string) string {
	if l == "" {
		return text
	}
	var key string
	switch text {
	case ErrReconnecting.Error(), rpc.ErrSuspended.Error():
		key = "rpc-errors.reconnecting"
	case ErrOffline.Error():
		key = "rpc-errors.offline"
	case context.DeadlineExceeded.Error():
		key = "rpc-errors.timeout"
	case rpc.ErrClosed.Error(), io.EOF.Error(), io.ErrUnexpectedEOF.Error(), net.ErrClosed.Error():
		key = "rpc-errors.unreachable"
	}
	if key != "" {
		return i18n.T(l, key)
	}
	return i18n.InboxText(l, text)
}

// codeActions are the refusals whose words the hub writes itself, wherever they came from (the assistant, a node),
// with what a client offers to fix each (docs/assistant/onboarding.md 4.6, 5.2).
var codeActions = map[string]string{
	proto.CodeNoMachine:        "add_computer",
	proto.CodeMachinePending:   "confirm_computer",
	proto.CodeClaudeMissing:    "install_claude",
	proto.CodeLauncherMissing:  "connect_model",
	proto.TurnErrorNotLoggedIn: "connect_model",
}

// wordedWithoutAction are refusals the hub also words itself, naming the machine, but with nothing for a client to
// offer: the fix is on that computer (Codex's sign-in, node/codex_start.go; Claude's sign-in, node/claude_start_signin.go;
// invalid config.toml model, node/codex_models_cache.go).
var wordedWithoutAction = map[string]bool{
	proto.CodeDirectoryMissing:        true,
	proto.CodeDirectoryUnavailable:    true,
	proto.CodeCodexNotLoggedIn:        true,
	proto.CodeCodexInvalidConfigModel: true,
	proto.CodeClaudeNotLoggedIn:       true,
	proto.CodeAgyNotLoggedIn:          true,
	proto.CodeAgyChannelRequired:      true,
	// Resolve the role mismatch in the chat or in Antigravity settings.
	proto.CodeOrchestratorOverrideUnsupported: true,
	// Post-dispatch agy registration timeout (#24107): the hub words the accurate sentence (with last_error when the
	// bridge has a reason); the recovery is the task's retry / launcher switch, not a structured HTTP action.
	proto.CodeAgyStartTimeout: true,
	// Fixed channel does not offer the explicitly requested model; available_models lists what it offers.
	proto.CodeModelNotOffered: true,
}

// hubWords is whether the hub writes code's words itself (codeActions, wordedWithoutAction) instead of passing on
// the caller's.
func hubWords(code string) bool {
	_, ok := codeActions[code]
	return ok || wordedWithoutAction[code]
}

// OnMachine is err naming the machine (its display name) it was refused on, when it is one of the refusals the hub
// words itself and does not name one yet: what the sentence says instead of "this computer". Anything else is err.
func OnMachine(err error, name string) error {
	var re *rpc.Error
	if name == "" || !errors.As(err, &re) {
		return err
	}
	if !hubWords(re.Code) {
		return err
	}
	data := map[string]any{}
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &data) != nil {
		return err
	}
	if data == nil {
		data = map[string]any{}
	}
	if n, _ := data["machine_name"].(string); n != "" {
		return err
	}
	data["machine_name"] = name
	raw, merr := json.Marshal(data)
	if merr != nil {
		return err
	}
	return &rpc.Error{Code: re.Code, Message: re.Message, Data: raw}
}

// explain makes body say code's refusal in plain words in l (none: the default language): error is the sentence for
// people, detail what the caller wrote (the shell's own words: only for the "Details"), action what to do unless the caller
// said (Action), summary a short line for a row when there is one (Summary). The caller's data may name the machine
// (machine_name, OnMachine; else the text says "this computer"), the launcher, and where it failed (Sentence).
func explain(body map[string]any, code, message string, l i18n.Lang) {
	body["error"] = Sentence(l, code, body)
	if d, _ := body["detail"].(string); d == "" {
		body["detail"] = message
	}
	if a, _ := body["action"].(string); a == "" {
		if a := Action(code, body); a != "" { // wordedWithoutAction: nothing for a client to offer
			body["action"] = a
		}
	}
	if s := Summary(l, code, body); s != "" {
		body["summary"] = s
	}
}

// ActionSwitchLauncher: start with another launcher of the same computer (a task's "Use <launcher> instead", the
// launcher picker), for a launcher the new terminal tab could not run (#10365).
const ActionSwitchLauncher = "switch_launcher"

// ActionSwitchSignIn: explicitly confirm migrating a native Antigravity conversation to the computer's current
// sign-in mode (OAuth <-> Gemini API key) via migrate_auth_mode (#36259).
const ActionSwitchSignIn = "switch_sign_in"

func isAgyNativeAuthMode(mode string) bool {
	return mode == proto.AgyAuthModeOAuth || mode == proto.AgyAuthModeGeminiAPIKey
}

func agySignInMigratable(data map[string]any) bool {
	if data == nil {
		return false
	}
	reason, _ := data["reason"].(string)
	saved, _ := data["saved_auth_mode"].(string)
	current, _ := data["current_auth_mode"].(string)
	migratable, _ := data["migratable"].(bool)
	return reason == "sign_in_changed" && migratable && isAgyNativeAuthMode(saved) && isAgyNativeAuthMode(current) && saved != current
}

func agySignInLabel(l i18n.Lang, mode string) string {
	switch mode {
	case proto.AgyAuthModeOAuth:
		return i18n.T(l, "apierr-apierr.agy_auth_mode_oauth")
	case proto.AgyAuthModeGeminiAPIKey:
		return i18n.T(l, "apierr-apierr.agy_auth_mode_gemini_api_key")
	default:
		return i18n.T(l, "apierr-apierr.agy_auth_mode_other")
	}
}

// Action is what a client offers to fix code's refusal (codeActions), by its data: a launcher the new terminal tab
// could not run (launcher_missing, where "terminal") is the terminal's, not a model to connect: the way out is another
// launcher of that computer (switch_launcher), as Persona-managed launchers are already connected providers (#10365).
func Action(code string, data map[string]any) string {
	if where, _ := data["where"].(string); code == proto.CodeLauncherMissing && where == "terminal" {
		return ActionSwitchLauncher
	}
	if code == proto.CodeAgyChannelRequired && agySignInMigratable(data) {
		return ActionSwitchSignIn
	}
	return codeActions[code]
}

// Summary is code's refusal in a short line in l, for a list row whose details carry Sentence; "" when it has none:
// a launcher the new terminal tab could not run, naming it and the computer (machine_name, else "this computer").
func Summary(l i18n.Lang, code string, data map[string]any) string {
	where, _ := data["where"].(string)
	if code != proto.CodeLauncherMissing || where != "terminal" {
		return ""
	}
	machine, _ := data["machine_name"].(string)
	launcher, _ := data["launcher"].(string)
	key := "apierr-apierr.launcher_missing_terminal_short"
	if machine == "" {
		key += "_here"
	}
	return i18n.T(l, key, i18n.Args{"machine": machine, "launcher": launcher})
}

// Sentence is the plain words in l of code, one of the refusals the hub words itself ("" for any other): a start refused
// on its request with nothing to name as it is, and codeActions' by their
// data: machine_name (else "this computer"), launcher, and of a start the new tab's shell could not run (where
// "terminal", node/shellmiss.go) what it could not run (missing, kind), that shell (pane_shell) and the shell and rc
// file the launchers are listed in (launcher_shell, rc_file). What a 409 says, and a session's start_error.
func Sentence(l i18n.Lang, code string, data map[string]any) string {
	if code == "codex_launcher" || code == "codex_resume" || code == "readonly_unsupported" {
		if k := reasonKey(code, data); k != "" {
			return i18n.T(l, k, reasonArgs(data))
		}
	}
	switch code {
	case "readonly_unsupported", proto.CodeDirectoryUntypable, proto.CodeDirectoryMissing, proto.CodeDirectoryUnavailable, "omp_options", proto.CodeAgyCompanionOffline,
		proto.CodeAgyPoolFull, proto.CodeAgyUpgrading, proto.CodeAgyColdStartTimeout, proto.CodeAgyIncompatible,
		proto.CodeOrchestratorOverrideUnsupported,
		proto.CodeWorkspaceStartInFlight, proto.CodeWorkspaceSessionActive: // refusal needs no request parameters
		return i18n.T(l, rpcFailureKeys[code])
	}
	if code == proto.CodeAgyStartTimeout {
		// A post-dispatch timeout (#24107): the sentence states that a tab was opened and the command typed, so it must
		// not reuse agy_companion_offline's "nothing was started". When the agy bridge recorded a deterministic reason
		// (e.g. the embedded runtime package is missing), the reason-bearing template renders that data instead of the
		// node diagnostic being dropped by re-wording.
		reason, _ := data["last_error"].(string)
		key := rpcFailureKeys[code]
		if reason != "" && i18n.Has(key+"_reason") {
			return i18n.T(l, key+"_reason", i18n.Args{"last_error": reason})
		}
		return i18n.T(l, key)
	}
	if code == proto.CodeAgyChannelRequired {
		machine, _ := data["machine_name"].(string)
		reason, _ := data["reason"].(string)
		if reason == "sign_in_changed" {
			saved, _ := data["saved_auth_mode"].(string)
			current, _ := data["current_auth_mode"].(string)
			key := "apierr-apierr.agy_sign_in_changed"
			if machine == "" {
				key += "_here"
			}
			return i18n.T(l, key, i18n.Args{
				"machine":         machine,
				"saved_sign_in":   agySignInLabel(l, saved),
				"current_sign_in": agySignInLabel(l, current),
			})
		}
		key := "apierr-apierr.agy_channel_required"
		if machine == "" {
			key += "_here"
		}
		return i18n.T(l, key, i18n.Args{"machine": machine})
	}
	if code == proto.CodeAgyMCPUnavailable {
		if k := reasonKey(code, data); k != "" {
			return i18n.T(l, k)
		}
		return i18n.T(l, rpcFailureKeys[code])
	}
	if code == proto.CodeModelNotOffered {
		model, _ := data["model"].(string)
		launcher, _ := data["launcher"].(string)
		var available []string
		switch raw := data["available_models"].(type) {
		case []string:
			available = raw
		case []any:
			for _, v := range raw {
				if s, ok := v.(string); ok && s != "" {
					available = append(available, s)
				}
			}
		}
		if len(available) > 0 {
			return i18n.T(l, "apierr-apierr.model_not_offered_available", i18n.Args{
				"launcher": launcher, "model": model, "models": strings.Join(available, ", "),
			})
		}
		return i18n.T(l, "apierr-apierr.model_not_offered", i18n.Args{
			"launcher": launcher, "model": model,
		})
	}
	if code == proto.CodeCodexInvalidConfigModel {
		model, _ := data["model"].(string)
		suggestion, _ := data["suggestion"].(string)
		if model != "" {
			if suggestion != "" {
				return i18n.T(l, "apierr-apierr.codex_invalid_config_model_suggest", i18n.Args{"model": model, "suggestion": suggestion})
			}
			return i18n.T(l, "apierr-apierr.codex_invalid_config_model", i18n.Args{"model": model})
		}
		return i18n.T(l, rpcFailureKeys[code])
	}
	// a start's new tab (node/shellsettle.go, #2570), the Codex in it on its sign-in screen (node/codex_start.go),
	// or a terminal Claude start refused by the pre-start auth probe (node/claude_start_signin.go, #22966)
	if code == proto.CodeShellWaiting || code == proto.CodeStartLineRejected ||
		code == proto.CodeCodexNotLoggedIn || code == proto.CodeClaudeNotLoggedIn || code == proto.CodeAgyNotLoggedIn {
		machine, _ := data["machine_name"].(string)
		line, _ := data["line"].(string)
		launcher, _ := data["launcher"].(string)
		if code == proto.CodeAgyNotLoggedIn && strings.TrimSpace(launcher) == "" {
			launcher = "Antigravity"
		}
		key := "apierr-apierr." + code
		if machine == "" {
			key += "_here"
		}
		return i18n.T(l, key, i18n.Args{"machine": machine, "line": line, "launcher": launcher})
	}
	if _, ok := codeActions[code]; !ok {
		return ""
	}
	arg := func(k string) string { s, _ := data[k].(string); return s }
	key := "apierr-apierr." + code
	if arg("where") == "terminal" {
		v := key + "_terminal"
		if k := arg("kind"); (k == "no_such_file" || k == "permission_denied") && i18n.Has(v+"_path") {
			v += "_path" // a path the shell could not run (a managed launcher's personad)
		}
		if i18n.Has(v) {
			key = v
		}
	}
	if arg("program") != "" && i18n.Has(key+"_program") {
		key += "_program" // a local launcher whose program is not there or cannot be run
	}
	if arg("machine_name") == "" && i18n.Has(key+"_here") {
		key += "_here" // "this computer"
	}
	pane := arg("pane_shell")
	if pane == "" && arg("where") == "terminal" { // the node could not tell which shell the tab runs
		pane = i18n.T(l, "apierr-apierr.terminal_default_shell")
	}
	return i18n.T(l, key, i18n.Args{"machine": arg("machine_name"), "launcher": arg("launcher"), "missing": arg("missing"),
		"pane_shell": pane, "launcher_shell": arg("launcher_shell"), "rc_file": arg("rc_file"), "program": arg("program")})
}

// Reason is the failure in an error body read back from another hub or service: the original text when the summary
// was localized (localizeFailure moves it to detail), so a reason travels across hops instead of the generic summary.
func Reason(b []byte) string {
	var e struct {
		Error  string          `json:"error"`
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(b, &e) != nil {
		return ""
	}
	var detail string
	if json.Unmarshal(e.Detail, &detail) == nil && detail != "" {
		return detail
	}
	return e.Error
}

// Describe is an error body read back for a person with no "Details" to open (the command line): the summary and,
// when the summary was localized or explained away from it, the cause after it (#5728).
func Describe(b []byte) string {
	var e struct {
		Error  string          `json:"error"`
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(b, &e) != nil {
		return ""
	}
	var detail string
	if json.Unmarshal(e.Detail, &detail) != nil || detail == "" || detail == e.Error {
		return e.Error
	}
	if e.Error == "" {
		return detail
	}
	return e.Error + "：" + detail
}
