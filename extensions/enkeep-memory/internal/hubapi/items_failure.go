package hubapi

import (
	"errors"
	"net/http"
	"strings"
)

// ItemsFailure classifies failures from a session's items route. A permanent
// refusal is tied to the listed source, so the caller can retry after it changes.
// An empty reason leaves the caller's ordinary error handling in place.
func ItemsFailure(err error) (reason string, permanent bool) {
	switch {
	case errors.Is(err, ErrNoScope):
		return "permission_denied", true
	case errors.Is(err, ErrOffline):
		return "runtime_away", false
	}
	var e *apiError
	if !errors.As(err, &e) {
		return "", false
	}
	if e.Reason == "another_managers_machine" || e.Code == "other_manager" {
		return "other_manager", true
	}
	switch e.Code {
	case "private_segment", "retired", "conversation_deleted", "permission_denied":
		return e.Code, true
	case "identity_conflict", "identity_mismatch":
		return "identity_conflict", false
	case "runtime_away", "handover", "node_restarting", "node_reconnecting",
		"node_unreachable", "no_device", "machine_offline", "assistant_offline":
		return "runtime_away", false
	}
	switch e.Status {
	case http.StatusForbidden:
		return "permission_denied", true
	case http.StatusGone:
		return "conversation_deleted", true
	case http.StatusNotFound:
		// The same status covers a missing transcript and a lost history-list grant.
		return "not_found", false
	case http.StatusConflict:
		if e.Reason == "private_segment" || e.Reason == "retired" {
			return e.Reason, true
		}
		if e.Code == "bad_request" || e.Code == "" {
			// Older wire errors (including current logical refusals) carry only
			// bad_request and the localized message. Match only the exact messages.
			switch strings.TrimSpace(e.Msg) {
			case "Open this message through its conversation.",
				"请通过所属对话打开这条消息。", "このメッセージは元の会話から開いてください。":
				return "private_segment", true
			case "This session no longer runs the conversation.",
				"此会话已不再运行该对话。", "このセッションは会話を実行していません。":
				return "retired", true
			case "This conversation is temporarily unavailable.",
				"此对话暂时不可用。", "この会話は一時的に利用できません。":
				return "runtime_away", false
			}
		}
		return "conflict", false
	}
	return "", false
}
