package serve

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/github/internal/proto"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type catalogRecallFake struct {
	fake
	recallCalls int
	recallErr   error
	recallRef   string
	doResult    connector.WriteResult
}

func (f *catalogRecallFake) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions, connector.CapCatalog, connector.CapRecall},
		Unlisted:     []string{"github_ci_snapshot_v1"},
		Autolinks:    []string{"#"},
		VisibleWrites: []connector.VisibleWrite{{
			Action: "github_comment", Audience: "human_external", Format: "markdown", VisibleTextFields: []string{"body"},
		}},
	}
}

func (f *catalogRecallFake) CatalogTools() []proto.Tool {
	return []proto.Tool{{Name: "github_search", Description: "Search", InputSchema: json.RawMessage(`{"type":"object"}`)}}
}

func (f *catalogRecallFake) CatalogCall(_ context.Context, tool string, _ json.RawMessage) (string, error) {
	if tool == "bad" {
		return "", connector.ErrUnknownCatalogTool
	}
	return "ran " + tool, nil
}

func (f *catalogRecallFake) CanRecall(action string) bool { return action == "github_comment" }

func (f *catalogRecallFake) Actions() []proto.Tool { return nil }

func (f *catalogRecallFake) Describe(context.Context, string, json.RawMessage) (connector.Action, string, error) {
	return connector.Action{}, "", nil
}

func (f *catalogRecallFake) Do(context.Context, string, json.RawMessage) (connector.WriteResult, error) {
	return f.doResult, nil
}

func (f *catalogRecallFake) Recall(_ context.Context, _ string, messageRef string, _ json.RawMessage) error {
	f.recallCalls++
	f.recallRef = messageRef
	return f.recallErr
}

func TestCatalogMethodsAndMetadata(t *testing.T) {
	f := &catalogRecallFake{}
	s := &server{c: f}
	got, err := call(t, s, MCatalog, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	catalog := got.(wire.ConnectorCatalog)
	if len(catalog.Sources) != 1 || catalog.Sources[0].ID != "github" || len(catalog.Sources[0].Tools) != 1 {
		t.Fatalf("catalog %+v", catalog)
	}
	tool := catalog.Sources[0].Tools[0]
	if tool.Name != "search" || !tool.ReadOnly || tool.Description != "Search" {
		t.Fatalf("catalog tool %+v", tool)
	}
	if got, err := call(t, s, MCatalogDo, `{"source":"github","tool":"search","args":{"query":"x"}}`); err != nil || got.(CallResult).Text != "ran search" {
		t.Fatalf("catalog.call: %+v %v", got, err)
	}
	for _, params := range []string{`{"source":"other","tool":"search"}`, `{"source":"github","tool":"bad"}`} {
		_, err := call(t, s, MCatalogDo, params)
		var e *ext.Error
		if !errors.As(err, &e) || e.Code != wire.ErrorCodeNoContribution {
			t.Errorf("%s: %v", params, err)
		}
	}

	m := ManifestOf(f)
	item := ItemOf(m)
	if len(item.VisibleWrites) != 1 || item.VisibleWrites[0].Action != "github_comment" || len(item.Autolinks) != 1 || item.Autolinks[0] != "#" {
		t.Fatalf("item metadata %+v", item)
	}
	proxy := m.Of()
	if len(proxy.VisibleWrites) != 1 || len(proxy.Autolinks) != 1 {
		t.Fatalf("proxy metadata %+v", proxy)
	}
}

func TestRecallMethodsMapOutcomesAndDeduplicateRequestIDs(t *testing.T) {
	f := &catalogRecallFake{}
	s := &server{c: f}
	got, err := call(t, s, MRecallCan, `{"action":"github_comment"}`)
	if err != nil || !got.(wire.ConnectorRecallCanResult).Can {
		t.Fatalf("recall.can: %+v %v", got, err)
	}
	params := `{"request_id":"recall-1","action":"github_comment","message_ref":"9001","target":{"ref":"o/r#1"}}`
	for range 2 {
		got, err = call(t, s, MRecallDo, params)
		if err != nil {
			t.Fatal(err)
		}
		result := got.(wire.ConnectorRecallDoResult)
		if result.Status != wire.ConnectorRecallOutcomeDone {
			t.Fatalf("recall result %+v", result)
		}
	}
	if f.recallCalls != 1 {
		t.Fatalf("the same recall request id ran %d times", f.recallCalls)
	}
	if _, err := call(t, s, MRecallDo, `{"action":"github_comment"}`); err == nil {
		t.Fatal("recall.do without a request_id was accepted")
	}

	for i, tc := range []struct {
		err  error
		want string
	}{
		{connector.ErrRecallCannot, wire.ConnectorRecallOutcomeNotRecallable},
		{connector.ErrRecallUnknown, wire.ConnectorRecallOutcomeUnknown},
		{connector.ErrRecallUnavailable, wire.ConnectorRecallOutcomeUnavailable},
		{errors.New("refused"), wire.ConnectorRecallOutcomeRefused},
	} {
		requestID := "outcome-" + strconv.Itoa(i)
		params := `{"request_id":"` + requestID + `","action":"github_comment","message_ref":"1"}`
		f.recallErr = tc.err
		before := f.recallCalls
		got, err = call(t, s, MRecallDo, params)
		if err != nil || got.(wire.ConnectorRecallDoResult).Status != tc.want {
			t.Errorf("%v: %+v %v, want %s", tc.err, got, err, tc.want)
		}
		if f.recallCalls != before+1 {
			t.Fatalf("%s did not run", tc.want)
		}

		// The same stable request id is an explicit retry after a failure, not a replay of it.
		f.recallErr = nil
		got, err = call(t, s, MRecallDo, params)
		if err != nil || got.(wire.ConnectorRecallDoResult).Status != wire.ConnectorRecallOutcomeDone {
			t.Fatalf("retry after %s: %+v %v", tc.want, got, err)
		}
		if f.recallCalls != before+2 {
			t.Fatalf("%s failure was cached; calls=%d, want %d", tc.want, f.recallCalls, before+2)
		}
		if _, err = call(t, s, MRecallDo, params); err != nil || f.recallCalls != before+2 {
			t.Fatalf("successful recall was not replayed: %v, calls=%d", err, f.recallCalls)
		}
	}
}

func TestActionDoMessageRefReachesRecall(t *testing.T) {
	f := &catalogRecallFake{doResult: connector.WriteResult{Text: "comment posted", MessageRef: "9001"}}
	s := &server{c: f}
	got, err := call(t, s, MDo, `{"request_id":"write-1","name":"github_comment","args":{"repo":"o/r","number":12,"body":"ok"}}`)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var action wire.ConnectorCallResult
	if err := json.Unmarshal(encoded, &action); err != nil {
		t.Fatal(err)
	}
	if action.MessageRef != "9001" {
		t.Fatalf("actions.do returned %q, want the comment id: %s", action.MessageRef, encoded)
	}

	params, _ := json.Marshal(wire.ConnectorRecallDoParams{
		RequestID: "recall-after-write", Action: "github_comment", MessageRef: action.MessageRef,
	})
	if _, err := call(t, s, MRecallDo, string(params)); err != nil {
		t.Fatal(err)
	}
	if f.recallCalls != 1 || f.recallRef != "9001" {
		t.Fatalf("recall calls=%d ref=%q, want one call for 9001", f.recallCalls, f.recallRef)
	}
}

func TestCacheRecallResultOnlyForKnownGone(t *testing.T) {
	for _, status := range wire.ConnectorRecallOutcomes {
		want := status == wire.ConnectorRecallOutcomeDone || status == wire.ConnectorRecallOutcomeAlreadyRecalled
		if got := cacheRecallResult(wire.ConnectorRecallDoResult{Status: status}, nil); got != want {
			t.Errorf("%s cached=%v, want %v", status, got, want)
		}
	}
	if cacheRecallResult(wire.ConnectorRecallDoResult{Status: wire.ConnectorRecallOutcomeDone}, errors.New("transport")) {
		t.Fatal("a transport error must not enter the completed-result cache")
	}
}
