package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// errStoreRead is what unreadStore answers a read with.
var errStoreRead = errors.New("logicalhistory test: the read reached the store")

// unreadStore is the logical store the navigation tests hand a read: reading a conversation from it fails with
// errStoreRead, so a request a read should have refused first comes back as that error, not as a refusal.
type unreadStore struct{ ports.LogicalConversationStore }

func (unreadStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, errStoreRead
}

// Call answers both navigation reads itself, and each refuses a request it cannot serve before it reads a segment: one
// that does not parse, is not valid or names a frozen end (the read works the segments' ends out itself) with
// bad_request, and one for a history the conversation no longer has with the history-changed error. The fake Host
// reads no source and the store fails any read, so an answer here can only come from those checks.
func TestNavigationRefusesARequestBeforeItReads(t *testing.T) {
	c := New(fakeHost{platformtest.NewBase(t)}, nil)
	conv := &db.LogicalConversation{MachineID: "server", SessionID: "main-chat", History: "h2"}
	call := func(method, raw string) error {
		_, err := c.Call(t.Context(), unreadStore{}, conv, method, json.RawMessage(raw))
		return err
	}
	// A request each read serves reaches the store, so the checks below are what refuses the others.
	for _, tc := range []struct{ method, raw string }{
		{proto.MethodSessionInputPreviews, `{"session_id":"main-chat","positions":[{"id":"u1","seq":1}]}`},
		{proto.MethodSessionItemsWindow, `{"session_id":"main-chat","from_seq":1,"through_seq":2}`},
	} {
		if err := call(tc.method, tc.raw); !errors.Is(err, errStoreRead) {
			t.Fatalf("a valid %s on a conversation with no segments: %v, want the store's read", tc.method, err)
		}
	}
	for _, tc := range []struct{ method, raw string }{
		{proto.MethodSessionInputPreviews, `{`},
		{proto.MethodSessionInputPreviews, `{"session_id":"main-chat","positions":[]}`},
		{proto.MethodSessionInputPreviews, `{"session_id":"main-chat","positions":[{"id":"u1","seq":1}],"before_seq":5}`},
		{proto.MethodSessionItemsWindow, `{`},
		{proto.MethodSessionItemsWindow, `{"session_id":"main-chat","from_seq":3,"through_seq":2}`},
		{proto.MethodSessionItemsWindow, `{"session_id":"main-chat","from_seq":1,"through_seq":2,"before_seq":5}`},
	} {
		var refusal *rpc.Error
		if err := call(tc.method, tc.raw); !errors.As(err, &refusal) || refusal.Code != assistantwire.CodeBadRequest {
			t.Errorf("%s %s: %v, want a bad_request refusal", tc.method, tc.raw, err)
		}
	}
	for _, tc := range []struct{ method, raw string }{
		{proto.MethodSessionInputPreviews, `{"session_id":"main-chat","positions":[{"id":"u1","seq":1}],"history":"h1"}`},
		{proto.MethodSessionItemsWindow, `{"session_id":"main-chat","from_seq":1,"through_seq":2,"history":"h1"}`},
	} {
		if err := call(tc.method, tc.raw); !errors.Is(err, db.ErrConversationHistoryChanged) {
			t.Errorf("%s for history h1 of h2: %v, want the history-changed error", tc.method, err)
		}
	}
}
