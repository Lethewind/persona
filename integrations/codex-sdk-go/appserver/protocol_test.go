package appserver

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestIDStringDistinguishesNumericAndStringIDs(t *testing.T) {
	cases := []struct {
		name string
		id   ID
		want string
	}{
		{name: "number", id: NumberID(1), want: "n:1"},
		{name: "negative number", id: NumberID(-42), want: "n:-42"},
		{name: "numeric string 1", id: StringID("1"), want: "s:1"},
		{name: "numeric string 0", id: StringID("0"), want: "s:0"},
		{name: "negative numeric string", id: StringID("-42"), want: "s:-42"},
		{name: "decimal numeric string", id: StringID("1.5"), want: "s:1.5"},
		{name: "alpha string", id: StringID("abc"), want: "s:abc"},
		{name: "empty string", id: StringID(""), want: "s:"},
		{name: "padded raw number", id: RawID(json.RawMessage(" 7 ")), want: "n:7"},
		{name: "padded raw numeric string", id: RawID(json.RawMessage(` "7" `)), want: "s:7"},
		{name: "raw null", id: RawID(json.RawMessage("null")), want: "j:null"},
		{name: "raw object", id: RawID(json.RawMessage(`{"a":1}`)), want: `j:{"a":1}`},
		{name: "zero value", id: ID{}, want: ""},
	}
	for _, tc := range cases {
		if got := tc.id.String(); got != tc.want {
			t.Errorf("%s: ID(%s).String() = %q, want %q", tc.name, string(tc.id.Raw()), got, tc.want)
		}
	}
	if NumberID(1).String() == StringID("1").String() {
		t.Fatalf("NumberID(1) and StringID(\"1\") collided on %q", NumberID(1).String())
	}
}

func TestCallDoesNotResolveFromMatchingNumericStringID(t *testing.T) {
	tr := newScriptedTransport()
	c := NewClient(tr)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = c.Run()
	}()
	t.Cleanup(func() {
		_ = c.Close()
		<-runDone
	})

	go func() {
		reqLine := <-tr.in
		var req Request
		if err := json.Unmarshal(reqLine, &req); err != nil {
			t.Errorf("unmarshal request: %v", err)
			return
		}
		// Send a mismatched response with string ID "1" before the real numeric ID 1 response.
		tr.WriteServer([]byte(`{"jsonrpc":"2.0","id":"1","error":{"code":-32603,"message":"mismatched string id"}}`))
		tr.WriteServer(serverLine(t, Response{
			JSONRPC: JSONRPCVersion,
			ID:      req.ID,
			Result:  json.RawMessage(`{}`),
		}))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Call(ctx, MethodThreadNameSet, ThreadNameSetParams{ThreadID: "th1", Name: "ok"}, nil); err != nil {
		t.Fatalf("Call resolved from mismatched string ID \"1\" instead of numeric ID 1: %v", err)
	}
}
