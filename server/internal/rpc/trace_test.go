package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"
)

const testTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// A call carries the trace its context has (WithTrace) whichever way its line is encoded, and only a peer that
// accepts traces hands it to the handler (CallerTrace); the handler's own calls do not pass it on by themselves.
func TestTraceGoesOnlyWhereItIsAsked(t *testing.T) {
	hub, node := pipePair(t, "h", "n", func(hub, node *Peer) {
		node.AcceptTrace = true
		node.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			if got := traceOf(ctx); got != "" {
				t.Errorf("a handler's calls carry %q without WithTrace", got)
			}
			return CallerTrace(ctx), nil
		}
		hub.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			return CallerTrace(ctx), nil
		}
	})
	ctx := testTimeout(t, 5*time.Second)
	traced := WithTrace(ctx, testTraceparent)
	params := map[string]any{"a": 1}
	appended := Appended{Size: 7, Append: func(b []byte) []byte { return append(b, `{"a":1}`...) }}
	for _, c := range []struct {
		name   string
		ctx    context.Context
		method string
		params any
		want   string
	}{
		{"traced", traced, "session.send", params, testTraceparent},
		{"traced, marshaled params", traced, "session.send", Marshaled(`{"a":1}`), testTraceparent},
		{"traced, appended params", traced, "session.send", appended, testTraceparent},
		{"traced, method not plain", traced, "session.<send>", params, testTraceparent},
		{"untraced", ctx, "session.send", params, ""},
		{"invalid trace", WithTrace(ctx, "00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01"), "session.send", params, ""},
		{"trace taken back", WithTrace(traced, ""), "session.send", params, ""},
	} {
		var got string
		if err := hub.Call(c.ctx, c.method, c.params, &got); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: the node's handler saw trace %q, want %q", c.name, got, c.want)
		}
	}
	var got string
	if err := node.Call(WithTrace(ctx, testTraceparent), "hub.ping", nil, &got); err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Errorf("a peer that does not accept traces handed %q to its handler", got)
	}
}

// The trace goes between the method and params, so a peer from before it never takes the line through its fast path
// (which would read the trace as part of params) and encoding/json skips it; this side reads it back from the slow path.
func TestTracedLineOlderPeersIgnore(t *testing.T) {
	p := New("h", nil)
	line, err := p.prepareCall("h1", "session.send", testTraceparent, map[string]any{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"h1","method":"session.send","trace":"` + testTraceparent + `","params":{"a":1}}` + "\n"
	if string(line) != want {
		t.Fatalf("line %s, want %s", line, want)
	}
	body := bytes.TrimSuffix(line, []byte("\n"))
	for _, verified := range []bool{false, true} {
		if kind, _, _, _ := canonicalEnvelope(body, verified); kind != envUnknown {
			t.Errorf("fast path (verified %v) took a traced line as %v", verified, kind)
		}
	}
	var old struct {
		ID     string          `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(body, &old); err != nil || old.ID != "h1" || old.Method != "session.send" || string(old.Params) != `{"a":1}` {
		t.Errorf("an older envelope read %+v, %v", old, err)
	}
	for _, owned := range []bool{false, true} {
		var d envelopeDecoder
		var m message
		if err := d.decodeEnvelope(bytes.Clone(body), owned, false, &m); err != nil {
			t.Fatal(err)
		}
		if m.ID != "h1" || m.Method != "session.send" || m.Trace != testTraceparent || string(m.Params) != `{"a":1}` {
			t.Errorf("owned %v: decoded %+v", owned, m)
		}
	}
	untraced, err := p.prepareCall("h2", "session.send", "", map[string]any{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	if string(untraced) != `{"id":"h2","method":"session.send","params":{"a":1}}`+"\n" {
		t.Errorf("an untraced call changed: %s", untraced)
	}
}

func TestValidTraceparent(t *testing.T) {
	for s, want := range map[string]bool{
		testTraceparent: true,
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00":  true,  // not sampled: still a valid parent
		"01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01":  false, // another version
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01":  false, // no trace id
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01":  false, // no span id
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00F067AA0BA902B7-01":  false, // uppercase
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-0g":  false,
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7":     false,
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-": false,
		"00-4bf92f3577b34da6a3ce929d0e0e4736_00f067aa0ba902b7-01":  false,
		`00-4bf92f3577b34da6a3ce929d0e0e47"6-00f067aa0ba902b7-01`:  false,
		"": false,
	} {
		if got := validTraceparent(s); got != want {
			t.Errorf("validTraceparent(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestLineagePropagationAndOwnedDecode(t *testing.T) {
	const lin LineageID = "lin_4bf92f3577b34da6"
	hub, node := pipePair(t, "h", "n", func(hub, node *Peer) {
		node.AcceptTrace = true
		node.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			if got := lineageOf(ctx); got != "" {
				t.Errorf("handler outbound calls carry lineage %q without WithLineage", got)
			}
			return map[string]string{"trace": CallerTrace(ctx), "lineage": string(CallerLineage(ctx))}, nil
		}
		hub.OnRequest = func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			return string(CallerLineage(ctx)), nil
		}
	})
	ctx := testTimeout(t, 5*time.Second)
	withBoth := WithLineage(WithTrace(ctx, testTraceparent), lin)
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		params  any
		wantTP  string
		wantLin string
	}{
		{"trace and lineage", withBoth, map[string]any{"a": 1}, testTraceparent, string(lin)},
		{"lineage only", WithLineage(ctx, lin), Marshaled(`{"a":1}`), "", string(lin)},
		{"lineage invalid dropped", WithLineage(ctx, LineageID("bad\nlineage")), map[string]any{"a": 1}, "", ""},
		{"IfUnset preserves explicit", WithLineageIfUnset(WithTraceIfUnset(withBoth, "00-11111111111111111111111111111111-1111111111111111-01"), "lin_other"), map[string]any{"a": 1}, testTraceparent, string(lin)},
		{"IfUnset fills when empty", WithLineageIfUnset(WithTraceIfUnset(ctx, testTraceparent), lin), map[string]any{"a": 1}, testTraceparent, string(lin)},
	} {
		var got map[string]string
		if err := hub.Call(tc.ctx, "session.send", tc.params, &got); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got["trace"] != tc.wantTP || got["lineage"] != tc.wantLin {
			t.Errorf("%s: got %+v, want trace=%q lineage=%q", tc.name, got, tc.wantTP, tc.wantLin)
		}
	}
	// Peer without AcceptTrace ignores incoming lineage_id.
	var refused string
	if err := node.Call(withBoth, "hub.ping", nil, &refused); err != nil {
		t.Fatal(err)
	}
	if refused != "" {
		t.Errorf("peer with AcceptTrace=false handed lineage %q to handler", refused)
	}

	// Verify wire placement before params, older peer ignoring, and unmarshalOwned preserving Lineage.
	p := New("h", nil)
	line, err := p.prepareCallWithLineage("h1", "session.send", testTraceparent, lin, map[string]any{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"h1","method":"session.send","trace":"` + testTraceparent + `","lineage_id":"` + string(lin) + `","params":{"a":1}}` + "\n"
	if string(line) != want {
		t.Fatalf("line = %s, want %s", line, want)
	}
	body := bytes.TrimSuffix(line, []byte("\n"))
	if kind, _, _, _ := canonicalEnvelope(body, true); kind != envUnknown {
		t.Fatalf("fast path must skip line with lineage_id, got %v", kind)
	}
	for _, owned := range []bool{false, true} {
		var d envelopeDecoder
		var m message
		if err := d.decodeEnvelope(bytes.Clone(body), owned, false, &m); err != nil {
			t.Fatal(err)
		}
		if m.Trace != testTraceparent || m.Lineage != lin || string(m.Params) != `{"a":1}` {
			t.Errorf("owned=%v decoded %+v", owned, m)
		}
	}
}

func TestEventContextPropagation(t *testing.T) {
	const lin LineageID = "lin_event_1234"
	gotCh := make(chan [3]string, 2)
	hub, node := pipePair(t, "h", "n", func(hub, node *Peer) {
		node.AcceptTrace = true
		node.OnEventContext = func(ctx context.Context, event string, _ json.RawMessage) {
			gotCh <- [3]string{event, CallerTrace(ctx), string(CallerLineage(ctx))}
		}
	})
	_ = node
	ctx := testTimeout(t, 5*time.Second)
	if err := hub.NotifyContext(WithLineage(WithTrace(ctx, testTraceparent), lin), "ws.broadcast", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	if err := hub.Notify("ws.broadcast", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	first := <-gotCh
	if first != [3]string{"ws.broadcast", testTraceparent, string(lin)} {
		t.Fatalf("traced event = %+v", first)
	}
	second := <-gotCh
	if second != [3]string{"ws.broadcast", "", ""} {
		t.Fatalf("untraced event = %+v", second)
	}
}
