package larkgate

import "testing"

func TestCommandFamily(t *testing.T) {
	g := Classifier{}
	for _, tc := range []struct {
		method, path string
		want         string
	}{
		// Shortcut and generated CLI commands take the first command word as the family.
		{"CLI", "/base/+record-batch-create", "lark-cli:base"},
		{"CLI", "/base/+record-list", "lark-cli:base"},
		{"CLI", "/docx/+get", "lark-cli:docx"},
		{"CLI", "/docs/+fetch", "lark-cli:docs"},
		{"CLI", "/calendar/+rsvp", "lark-cli:calendar"},
		{"CLI", "/drive/files/delete", "lark-cli:drive"},
		{"CLI", "/wiki/+move", "lark-cli:wiki"},
		{"CLI", "/im/+messages-send", "lark-cli:im"},
		{"CLI", "/im/+chat-search", "lark-cli:im"},
		{"CLI", "/im/messages/create", "lark-cli:im"},
		{"CLI", "/mail/+messages-send", "lark-cli:mail"},
		{"CLI", "/task/+create", "lark-cli:task"},
		// The raw api escape hatch lands in the same domain family.
		{"POST", "/open-apis/im/v1/messages", "lark-cli:im"},
		{"GET", "/open-apis/base/v1/apps/b1/tables", "lark-cli:base"},
		{"POST", "/open-apis/drive/v1/files/root_folder/create", "lark-cli:drive"},
		{"GET", "/im/v1/chats", "lark-cli:im"},
		// Unparseable routes never get a grantable family.
		{"CLI", "/", "lark-cli:unknown"},
		{"POST", "/", "lark-cli:unknown"},
	} {
		if got := g.CommandFamily(tc.method, tc.path); got != tc.want {
			t.Errorf("CommandFamily(%q, %q) = %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestIsMessageSend(t *testing.T) {
	g := Classifier{}
	send := []struct {
		method, path string
	}{
		{"CLI", "/im/+messages-send"},
		{"CLI", "/im/+messages-reply"},
		{"CLI", "/im/+messages-forward"},
		{"CLI", "/im/+send-dm"},
		{"CLI", "/im/+reply-message"},
		{"CLI", "/im/messages/create"},
		{"CLI", "/im/messages/reply"},
		{"CLI", "/im/messages/send"},
		{"CLI", "/im/messages/forward"},
		{"CLI", "/im/messages/merge_forward"},
		{"CLI", "/im/messages/urgent"},
		{"CLI", "/im/messages/om_123/reply"},
		{"CLI", "/im/threads/forward"},
		{"POST", "/open-apis/im/v1/messages"},
		{"POST", "/im/v1/messages"},
		{"POST", "/open-apis/im/v1/batch_messages"},
		{"POST", "/open-apis/im/v1/messages/om_123/reply"},
		{"POST", "/open-apis/im/v1/messages/om_123/forward"},
	}
	for _, tc := range send {
		if !g.IsMessageSend(tc.method, tc.path) {
			t.Errorf("IsMessageSend(%q, %q) = false, want true", tc.method, tc.path)
		}
	}
}

func TestIsNotMessageSend(t *testing.T) {
	g := Classifier{}
	notSend := []struct {
		method, path string
	}{
		// Reads and non-send writes in every family the user wants to grant by family.
		{"CLI", "/im/+chat-messages-list"},
		{"CLI", "/im/+messages-search"},
		{"CLI", "/im/+messages-mget"},
		{"CLI", "/im/+chat-search"},
		{"CLI", "/im/+chat-create"},
		{"CLI", "/im/+chat-update"},
		{"CLI", "/im/+pin-create"},
		{"CLI", "/im/reactions/list"},
		{"CLI", "/base/+record-batch-create"},
		{"CLI", "/base/+record-list"},
		{"CLI", "/docx/+get"},
		{"CLI", "/docs/+create"},
		{"CLI", "/calendar/+rsvp"},
		{"CLI", "/calendar/events/list"},
		{"CLI", "/drive/files/list"},
		{"CLI", "/wiki/+node-list"},
		{"CLI", "/task/+create"},
		// Mail and comments are outbound but not IM message sends; the family layer treats them
		// by their own domain, and the generic outbound boundary still confirms them as before.
		{"CLI", "/mail/+messages-send"},
		{"CLI", "/drive/files/comments/create"},
		// Raw API non-message routes.
		{"GET", "/open-apis/im/v1/chats"},
		{"POST", "/open-apis/im/v1/chats"},
		{"GET", "/open-apis/base/v1/apps"},
		{"POST", "/open-apis/drive/v1/files"},
	}
	for _, tc := range notSend {
		if g.IsMessageSend(tc.method, tc.path) {
			t.Errorf("IsMessageSend(%q, %q) = true, want false", tc.method, tc.path)
		}
	}
}

func TestIsMessageSendCoversOpenAPIThreadForwardAndMessageV4(t *testing.T) {
	g := Classifier{}
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{"POST", "/open-apis/im/v1/threads/omt_123/forward", true},
		{"POST", "/im/v1/threads/omt_123/forward", true},
		{"POST", "/open-apis/im/v1/threads/omt_123/forward?receive_id_type=chat_id", true},
		{"POST", "/open-apis/message/v4/send", true},
		{"POST", "/open-apis/message/v4/batch_send", true},
		{"POST", "/message/v4/send", true},
		{"POST", "/message/v4/batch_send", true},
		{"GET", "/open-apis/im/v1/threads/omt_123/forward", false},
		{"GET", "/open-apis/message/v4/batch_send", false},
	} {
		if got := g.IsMessageSend(tc.method, tc.path); got != tc.want {
			t.Errorf("IsMessageSend(%q, %q) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
		if got := g.IsOutboundEmit(tc.method, tc.path); got != tc.want {
			t.Errorf("IsOutboundEmit(%q, %q) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}
