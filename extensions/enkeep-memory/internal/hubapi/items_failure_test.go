package hubapi

import (
	"fmt"
	"testing"
)

func TestItemsFailure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		reason    string
		permanent bool
	}{
		{"structured segment refusal", &apiError{Status: 409, Code: "private_segment"}, "private_segment", true},
		{"structured refusal reason", &apiError{Status: 409, Code: "bad_request", Reason: "private_segment"}, "private_segment", true},
		{"legacy segment refusal in English", &apiError{Status: 409, Code: "bad_request", Msg: "Open this message through its conversation."}, "private_segment", true},
		{"legacy segment refusal in Chinese", &apiError{Status: 409, Code: "bad_request", Msg: "请通过所属对话打开这条消息。"}, "private_segment", true},
		{"legacy segment refusal in Japanese", &apiError{Status: 409, Code: "bad_request", Msg: "このメッセージは元の会話から開いてください。"}, "private_segment", true},
		{"retired segment", &apiError{Status: 409, Code: "retired"}, "retired", true},
		{"missing scope", fmt.Errorf("items: %w", ErrNoScope), "permission_denied", true},
		{"other manager", &apiError{Status: 403, Code: "other_manager"}, "other_manager", true},
		{"known other owner", &apiError{Status: 409, Code: "no_device", Reason: "another_managers_machine"}, "other_manager", true},
		{"unknown owner", &apiError{Status: 409, Code: "no_device"}, "runtime_away", false},
		{"deleted", &apiError{Status: 410, Code: "conversation_deleted"}, "conversation_deleted", true},
		{"missing transcript or grant", &apiError{Status: 404, Code: "not_found"}, "not_found", false},
		{"route absent", errNoRoute, "", false},
		{"identity conflict", &apiError{Status: 409, Code: "identity_conflict"}, "identity_conflict", false},
		{"identity mismatch", &apiError{Status: 409, Code: "identity_mismatch"}, "identity_conflict", false},
		{"runtime away", &apiError{Status: 409, Code: "runtime_away"}, "runtime_away", false},
		{"legacy temporary refusal", &apiError{Status: 409, Code: "bad_request", Msg: "This conversation is temporarily unavailable."}, "runtime_away", false},
		{"unrecognized conflict", &apiError{Status: 409, Code: "bad_request", Msg: "a different refusal"}, "conflict", false},
		{"unrecognized gateway error", &apiError{Status: 502}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if reason, permanent := ItemsFailure(tc.err); reason != tc.reason || permanent != tc.permanent {
				t.Fatalf("ItemsFailure = %q, %t, want %q, %t", reason, permanent, tc.reason, tc.permanent)
			}
		})
	}
}
