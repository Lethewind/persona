//go:build !assistant_shard || assistant_conversation

package topics

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The topics' test host for the tests that moved here from the root's conversation_topics_integration_test.go
// (#7891). They read and change a board through the topics' HTTP routes and read its source items, which the tests
// that moved with tp1Host (host_tp1_test.go) do not, so tp2Host is tp1Host with the answers those reads take and the
// root's ServeHTTP over the routes the component served. Every Host method neither answers stays nil: a test that
// reaches one panics instead of reading a made-up answer. Each copy names the root code it copies.

// tp2Host is tp1Host with the answers the routes and the source reads take.
type tp2Host struct {
	*tp1Host
	// leaders are the root settings' Leaders, whose boards outlive their conversations as the main conversation's
	// does (Persistent): "lead-chat" as historyFixtureWithHub sets it, none on a storeless Service, which has no
	// settings.
	leaders []string
}

// useTP2 puts the component s of a tp1 fixture on a tp2Host over the fixture's host f and serves the topics' routes
// there, as the root Service serves them once it is built. Its history reads are the logical history's on
// logicalHistoryHostTP2, and the runtime rt answers a source item's read too, as the root's historyFixtureWithHub has
// it answer (rt nil: the fixture has no runtime).
func useTP2(s *Component, f *tp1Host, rt *historyRuntimeTP1) *tp2Host {
	h := &tp2Host{tp1Host: f}
	f.history = logicalhistory.New(logicalHistoryHostTP2{logicalHistoryHostTP1{FakeBase: f.FakeBase}}, nil)
	if rt != nil {
		f.answerNode("session.item", rt.itemTP2)
	}
	s.host = h
	s.Routes()
	return h
}

// conversationTopicIntegrationFixtureTP2 is conversationTopicIntegrationFixtureTP1 (the root's
// conversationTopicIntegrationFixture) on a tp2Host, with the leader "lead-chat" of the root's settings.
func conversationTopicIntegrationFixtureTP2(t *testing.T) (*Component, *tp2Host, *db.DB, *historyRuntimeTP1, *conversationTopicIntegrationModelTP1) {
	t.Helper()
	s, f, d, rt, model := conversationTopicIntegrationFixtureTP1(t)
	h := useTP2(s, f, rt)
	h.mu.Lock()
	h.leaders = []string{"lead-chat"}
	h.mu.Unlock()
	return s, h, d, rt, model
}

// newStorelessServiceTP2 is newStorelessServiceTP1 (the root's newStorelessService) on a tp2Host with no leader.
func newStorelessServiceTP2(t *testing.T, h *tp1Host) *Component {
	t.Helper()
	s := newStorelessServiceTP1(t, h)
	useTP2(s, h, nil)
	return s
}

// itemTP2 answers a source item's read (session.item), as the root's historyFixtureWithHub has its runtime answer it
// (testkit_conversation_test.go): the item with that id, its full size unset, or an error when the runtime is offline
// or has no such item.
func (rt *historyRuntimeTP1) itemTP2(_ string, raw json.RawMessage) (any, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.offline {
		return nil, errors.New("fake runtime is offline")
	}
	var p durablehistory.Params
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	for _, it := range rt.items {
		if it.ID == p.ItemID {
			it.FullSize = 0
			return it, nil
		}
	}
	return nil, errors.New("fake source item not found")
}

// ServeHTTP is the root Service's ServeHTTP (service.go) for these tests: the routes the component served. The root
// first refuses a deleted conversation's paths, and none here is deleted, and reads an extension's request as its
// reader, and these requests come from no extension.
func (h *tp2Host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := http.NewServeMux()
	for _, pattern := range h.Patterns() {
		mux.HandleFunc(pattern, h.Route(pattern))
	}
	mux.ServeHTTP(w, r)
}

// roleScopedTP2 is the root's roleScoped (handler.go): the role header of a scoped device, which may
// not do everything a full device may (requestrole.Full).
const roleScopedTP2 = "scoped"

// routesTP2 is the handler of s's routes: its host's ServeHTTP.
func routesTP2(s *Component) http.Handler { return s.host.(http.Handler) }

// conversationTopicHTTPTP2 is the root's conversationTopicHTTP (conversation_topics_integration_test.go): one request
// to the routes, served as the root serves it.
func conversationTopicHTTPTP2(t *testing.T, s *Component, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	routesTP2(s).ServeHTTP(w, r)
	return w
}

// waitForConditionTP2 is the root's waitForCondition (testkit_todo_test.go).
func waitForConditionTP2(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", desc)
		case <-ticker.C:
			if cond() {
				return
			}
		}
	}
}

// ConversationLink names no assistant, as for a Service a test builds without Options.ID.
func (h *tp2Host) ConversationLink(session, machine string) string {
	return deeplink.ConversationOf(session, machine, "")
}

// IsGuest is the root's isGuest (guest.go), whose guest marks these fixtures never set: no session here is a guest's.
func (h *tp2Host) IsGuest(context.Context, string, string) bool { return false }

// IsBackgroundSession is the root's isBackgroundSession (supervise_round.go). These fixtures set no background
// supervisor and fork none, so no conversation here is a background one.
func (h *tp2Host) IsBackgroundSession(context.Context, string) bool { return false }

// WithRequestDeviceMemo is the root's withRequestDeviceMemo (devices_list_cache.go), which gives ctx a memo of the
// device list and the settings for the request. Only the root's own reads of the device list and the settings use
// those, and this host makes neither, so ctx is the same here.
func (h *tp2Host) WithRequestDeviceMemo(ctx context.Context) context.Context { return ctx }

// RequestMachine is the root's conversationTopicRequestMachine (conversation_topics_todo_routes.go), its
// directionMachine with the settings these tests have: the main conversation runs on the settings' MachineID (no
// MainMachineID is set), no background supervisor and no direction names a machine, and the fake has one machine, so
// the machine that lists the conversation and the settings' fallback are both that machine.
func (h *tp2Host) RequestMachine(context.Context, string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.machine
}

// Persistent is the root's conversationTopicBoardPersistent (conversation_topics_todo_routes.go) with the settings
// these tests have: the main conversation's board on its route machine (the settings' MachineID), and a leader's on
// the machine its direction names, which is that machine here too (RequestMachine).
func (h *tp2Host) Persistent(_ context.Context, machine, id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if id == "" || machine == "" {
		return false
	}
	if id == h.main {
		return machine == h.machine
	}
	if slices.Contains(h.leaders, id) {
		return machine == h.machine
	}
	return false
}

// TodoViews is the root's conversationTopicTodoViews (conversation_topics_todo_routes.go) for boards whose topics link
// no to-do: no view. A topic that links one needs the root's to-do state, so a test that has one stops here instead.
func (h *tp2Host) TodoViews(_ context.Context, rows []db.AssistantConversationTopicRow) map[string]assistantwire.ConversationTopicTodoProjection {
	for _, topic := range rows {
		if topic.DeletedAt == nil && topic.TodoID != "" {
			panic("tp2Host: the views of linked to-dos need the root's to-do state")
		}
	}
	return map[string]assistantwire.ConversationTopicTodoProjection{}
}

// LogicalFullItem is the root's logicalFullItem (logicalhistory_wire.go): the logical history component's full item,
// over the host's node.
func (h *tp2Host) LogicalFullItem(ctx context.Context, c *db.LogicalConversation, method string, p durablehistory.Params) (json.RawMessage, error) {
	return h.history.FullItem(ctx, c, method, p)
}

// logicalHistoryHostTP2 is logicalHistoryHostTP1 with the root's refusal: a history read whose source has no
// generation yet is refused as the root refuses it.
type logicalHistoryHostTP2 struct{ logicalHistoryHostTP1 }

// Refusal is the root's logicalRefusal (logical_calls.go), which makes the refusal HistoryNotReady reads.
func (logicalHistoryHostTP2) Refusal(ctx context.Context, code string) error {
	wire := assistantwire.CodeBadRequest
	if code == "busy" {
		wire = assistantwire.CodeConversationBusy
	}
	return &logicalRefusalErrorTP1{
		code: code,
		rpc:  &rpc.Error{Code: wire, Message: i18n.T(i18n.From(ctx), "assistant-conversation_segments."+code), Data: json.RawMessage(`{"delivered":"none"}`)},
	}
}
