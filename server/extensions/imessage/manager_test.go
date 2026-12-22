package imessage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestManagerProtocol(t *testing.T) {
	prog := ManagerProgram()
	h := exttest.Start(t, prog.Manifest, exttest.Serve(t, prog), json.RawMessage(`{"machines":["mac"]}`))
	h.Answer("machines.status", func(raw json.RawMessage) (any, error) {
		var q wire.MachinesStatusParams
		if json.Unmarshal(raw, &q) != nil || q.MachineID != "mac" {
			t.Errorf("machine request: %s", raw)
		}
		return wire.MachinesStatusResult{MachineID: "mac", Name: "Example Mac", Exists: true, Online: true, NodeOnline: true}, nil
	})
	last := time.Now().UTC().Format(time.RFC3339)
	polls := make(chan struct{}, 1)
	h.Answer("nodes.call", func(raw json.RawMessage) (any, error) {
		var q struct {
			Machine, Method string
			Params          struct{ ID, Keep, Cursor, Before, Chat string }
		}
		if json.Unmarshal(raw, &q) != nil || q.Machine != "mac" {
			t.Errorf("wrong machine: %s", raw)
		}
		if q.Method == "connector.list" {
			return json.RawMessage(`{"connectors":[{"id":"imessage","status":"ok","via":"ssh"}]}`), nil
		}
		if q.Params.ID != "imessage" || q.Params.Keep != "contacts" {
			t.Errorf("unscoped read: %s", raw)
		}
		switch q.Method {
		case "connector.chats":
			select {
			case polls <- struct{}{}:
			default:
			}
			return json.RawMessage(`{"chats":[{"id":"imessage-0123456789ab","name":"Chat","last":"` + last + `","preview":"verification code 867530"}]}`), nil
		case "connector.changes":
			if q.Params.Cursor != "17" {
				t.Errorf("lost cursor: %s", raw)
			}
			return json.RawMessage(`{"next":"19","batches":[{"source":"other","chat":{"id":"imessage-0123456789ab","name":"Chat"},"messages":[{"id":"19","kind":"message","text":"Hello"}]}]}`), nil
		case "connector.older":
			if q.Params.Chat != "imessage-0123456789ab" || q.Params.Before != "5.7" {
				t.Errorf("lost page: %s", raw)
			}
			return json.RawMessage(`{"chat":{"id":"imessage-0123456789ab"},"messages":[{"id":"17","kind":"message","text":"verification code 867530"}],"before":"4.6","more":true}`), nil
		}
		t.Errorf("unexpected read: %s", raw)
		return nil, errors.New("unknown read")
	})
	call := func(method string, p, out any) {
		t.Helper()
		if err := h.Call("connector."+method, p, out); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	p := wire.ConnectorParams{Contribution: "imessage"}
	var st wire.ConnectorStatus
	call("status", p, &st)
	if st.State != "ok" || st.Account != "Example Mac" {
		t.Fatalf("status: %+v", st)
	}
	var tools wire.ConnectorTools
	call("tools.list", p, &tools)
	if len(tools.Tools) != 3 || tools.Tools[1].Name != "imessage_read" {
		t.Fatalf("read tools: %+v", tools)
	}
	waitInboxEvent(t, h)
	var inbox wire.ConnectorCollectResult
	call("inbox.collect", p, &inbox)
	if len(inbox.Things) != 1 || inbox.Things[0].CanReply || inbox.Things[0].Thread != "imessage-0123456789ab" || !strings.Contains(inbox.Things[0].Preview, "••••") {
		t.Fatalf("inbox: %+v", inbox)
	}
	<-polls
	before := len(h.Events())
	call("machines.online", wire.ConnectorMachineParams{Contribution: ID, Machine: "other"}, nil)
	if len(h.Events()) != before {
		t.Fatal("a different Mac woke the reader")
	}
	call("machines.online", wire.ConnectorMachineParams{Contribution: ID, Machine: "mac"}, nil)
	select {
	case <-polls:
	case <-time.After(5 * time.Second):
		t.Fatal("reconnect did not wake the watcher")
	}
	var change wire.ConnectorChangedEvent
	events := h.Events()[before:]
	if len(events) != 1 || json.Unmarshal(events[0].Params, &change) != nil || change.Scope != wire.ConnectorScopeChats {
		t.Fatalf("expected only an archive refresh for the same conversation: %+v", events)
	}
	var page wire.ConnectorChangesResult
	call("archive.changes", wire.ConnectorChangesParams{Contribution: "imessage", Cursor: "17"}, &page)
	if page.Next != "19" || len(page.Batches) != 1 || page.Batches[0].Source != "" || page.Batches[0].Chat.ID != "0123456789ab" || page.Batches[0].Messages[0].Position != "19" {
		t.Fatalf("archive: %+v", page)
	}
	var catalog wire.ConnectorCatalog
	call("catalog.list", p, &catalog)
	if len(catalog.Sources) != 1 || catalog.Sources[0].ID != "imessage" || len(catalog.Sources[0].Tools) != 4 {
		t.Fatalf("catalog: %+v", catalog)
	}
	for _, tool := range catalog.Sources[0].Tools {
		if !tool.ReadOnly {
			t.Errorf("writable tool %s", tool.Name)
		}
	}
	args := json.RawMessage(`{"chat":"imessage-0123456789ab","before":"5.7"}`)
	var got wire.ConnectorCallResult
	call("catalog.call", wire.ConnectorCatalogCallParams{Contribution: "imessage", Source: "imessage", Tool: "inbox_things"}, &got)
	if !strings.Contains(got.Text, `"extra":{"started_at":"0001-01-01T00:00:00Z","rule_tier":"action"}`) {
		t.Fatalf("legacy subscription fields: %s", got.Text)
	}
	call("catalog.call", wire.ConnectorCatalogCallParams{Contribution: "imessage", Source: "imessage", Tool: "read", Args: args}, &got)
	if !strings.Contains(got.Text, `"before":"4.6"`) || !strings.Contains(got.Text, `"id":"17"`) || strings.Contains(got.Text, "867530") {
		t.Fatalf("history: %s", got.Text)
	}
	call("tools.call", wire.ConnectorCallParams{Contribution: "imessage", Name: "imessage_read", Args: args}, &got)
	if !strings.Contains(got.Text, "••••") || strings.Contains(got.Text, "867530") {
		t.Fatalf("tool: %s", got.Text)
	}
}

func waitInboxEvent(t *testing.T, h *exttest.Host) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		for _, event := range h.Events() {
			var change wire.ConnectorChangedEvent
			if event.Name == "connector.changed" && json.Unmarshal(event.Params, &change) == nil && change.Contribution == "imessage" && change.Scope == "inbox" {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("no Inbox change event")
		case <-tick.C:
		}
	}
}

func TestManagerAdmission(t *testing.T) {
	for _, init := range []string{
		strings.Replace(selected, "imessage", "other", 1),
		strings.Replace(selected, `"mac"`, `"mac","second"`, 1),
		strings.Replace(selected, `"mac"`, `" "`, 1),
		`{"active":{"connectors":[]},` + selected[1:],
		`{"granted":{"network":["example.com"]},` + selected[1:],
		`{"secrets":{"key":"example"},` + selected[1:],
	} {
		if _, err := connect(t, ManagerProgram())("initialize", init); err == nil || err.Code != wire.ErrorCodePermissionDenied {
			t.Errorf("admission %s: %v", init, err)
		}
	}
}

func TestManagerHostDenialKeepsCheckpoint(t *testing.T) {
	r := NewRemote("mac", "Mac", func(context.Context, string, any, any) error {
		return &ext.Error{Code: "not_handed", Message: "sharing off"}
	})
	batches, next, more, err := r.Changes(t.Context(), "17", 30)
	if !errors.Is(err, ErrNotHanded) || len(batches) != 0 || next != "17" || more {
		t.Fatalf("denied: %+v %q %t %v", batches, next, more, err)
	}
}

func TestManagerRefusesIdentityAndWrites(t *testing.T) {
	call := connect(t, ManagerProgram())
	if _, err := call("initialize", selected); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, params string }{
		{"archive.changes", `"source":"other"`}, {"archive.changes", `"machine":"other"`},
		{"catalog.call", `"source":"other","tool":"read"`}, {"catalog.call", `"source":"imessage","tool":"send"`},
		{"tools.call", `"name":"imessage_send"`}, {"inbox.reply", `"text":"hello"`}, {"actions.do", `"name":"send"`}, {"outbound.send", `"text":"hello"`},
	} {
		if out, err := call("connector."+tc.method, `{"contribution":"imessage",`+tc.params+`}`); err == nil || len(out) != 0 {
			t.Errorf("allowed %s %s: %s", tc.method, tc.params, out)
		}
	}
	if _, err := call("connector.status", `{"contribution":"other"}`); err == nil || err.Code != wire.ErrorCodeNoContribution {
		t.Fatalf("foreign contribution: %v", err)
	}
}

func TestReaderRevocationBeforeHistoryCacheWrite(t *testing.T) {
	r := NewRemote("mac", "Example Mac", func(_ context.Context, _ string, _, out any) error {
		return json.Unmarshal([]byte(`{"messages":[{"id":"17","kind":"message","text":"hello"}]}`), out)
	})
	r.SetZone(func() *time.Location { r.SetAI(false); r.SetAI(true); return time.UTC })
	if text := r.context(t.Context(), "imessage-000000000001", "19"); text != "" || len(r.contexts) != 0 {
		t.Fatal("a transcript from a retired read survived re-authorization")
	}
}

func TestManagerMachinesOnlineStartsWatchAfterOfflineStatus(t *testing.T) {
	prog := ManagerProgram()
	h := exttest.Start(t, prog.Manifest, exttest.Serve(t, prog), json.RawMessage(`{"machines":["mac"]}`))
	h.Answer("machines.status", func(raw json.RawMessage) (any, error) {
		return wire.MachinesStatusResult{MachineID: "mac", Name: "Example Mac", Exists: true, Online: true, NodeOnline: true}, nil
	})
	var online atomic.Bool
	last := time.Now().UTC().Format(time.RFC3339)
	h.Answer("nodes.call", func(raw json.RawMessage) (any, error) {
		var q struct {
			Machine, Method string
		}
		if json.Unmarshal(raw, &q) != nil || q.Machine != "mac" {
			t.Errorf("wrong machine: %s", raw)
		}
		if !online.Load() {
			return nil, &ext.Error{Code: "offline", Message: "offline"}
		}
		switch q.Method {
		case "connector.list":
			return json.RawMessage(`{"connectors":[{"id":"imessage","status":"ok","via":"ssh"}]}`), nil
		case "connector.chats":
			return json.RawMessage(`{"chats":[{"id":"imessage-0123456789ab","name":"Chat","last":"` + last + `","preview":"hello"}]}`), nil
		}
		t.Errorf("unexpected read: %s", raw)
		return nil, errors.New("unknown read")
	})

	p := wire.ConnectorParams{Contribution: ID}
	var st wire.ConnectorStatus
	if err := h.Call("connector.status", p, &st); err != nil {
		t.Fatalf("initial status: %v", err)
	}
	if st.State != wire.ConnectorStateError {
		t.Fatalf("initial status state = %q, want %q", st.State, wire.ConnectorStateError)
	}

	online.Store(true)
	if err := h.Call("connector.machines.online", wire.ConnectorMachineParams{Contribution: ID, Machine: "mac"}, nil); err != nil {
		t.Fatalf("machines.online: %v", err)
	}
	waitInboxEvent(t, h)

	var inbox wire.ConnectorCollectResult
	if err := h.Call("connector.inbox.collect", p, &inbox); err != nil {
		t.Fatalf("inbox.collect: %v", err)
	}
	if len(inbox.Things) != 1 || inbox.Things[0].Thread != "imessage-0123456789ab" {
		t.Fatalf("inbox after reconnect: %+v", inbox)
	}
}
