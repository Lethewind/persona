package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Check again calls op.authorize even when vault metadata is already warm, then clears and refreshes the page from
// the newly authorized node. This is the restart/recovery path; it must not be inferred from cache context.
func TestPageRefreshAuthorizesEvenWithWarmCache(t *testing.T) {
	cli := newFakeCLI()
	a, _ := onComputer(t, cli)
	if _, err := call(t, a, "onepassword_vaults", `{}`); err != nil {
		t.Fatal(err)
	}

	original := a.nodes
	var methods []string
	a.nodes = func(ctx context.Context, machine, method string, params, out any) error {
		methods = append(methods, method)
		return original(ctx, machine, method, params, out)
	}

	res, err := a.page().Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: uiConnection, Action: "refresh", Locale: "en",
	}})
	if err != nil || res.View == nil {
		t.Fatalf("refresh: %v %v", res, err)
	}
	if len(methods) == 0 || methods[0] != "op.authorize" {
		t.Fatalf("first node method = %v, want op.authorize", methods)
	}
	authorizeCalls := 0
	for _, method := range methods {
		if method == "op.authorize" {
			authorizeCalls++
		}
	}
	if authorizeCalls != 1 {
		t.Fatalf("op.authorize calls = %d in %v, want 1", authorizeCalls, methods)
	}
	if text := viewText(res.View); !strings.Contains(text, `"title":"Connected"`) || !strings.Contains(text, `"title":"Dev"`) {
		t.Fatalf("authorized refresh did not render connected vaults: %s", text)
	}
}

// An awaiting_approval answer renders explicit desktop-approval guidance and the same Check again retry action,
// without falling through to another metadata read.
func TestPageRefreshAwaitingApprovalView(t *testing.T) {
	a := newApp(fakeConnect(&fakeOP{}))
	a.machine = "m1"
	a.nodes = func(_ context.Context, _, method string, _, out any) error {
		if method != "op.authorize" {
			t.Fatalf("awaiting page called %s after authorize", method)
		}
		raw, _ := json.Marshal(authorizeResult{
			State: authStateAwaitingApproval, Code: codeLocked, Reason: "prompt_timeout", Prompt: true,
		})
		return json.Unmarshal(raw, out)
	}

	res, err := a.page().Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: uiConnection, Action: "refresh", Locale: "en",
	}})
	if err != nil || res.View == nil {
		t.Fatalf("refresh: %v %v", res, err)
	}
	text := viewText(res.View)
	for _, want := range []string{
		textsFor("en").opAwaitingApproval,
		textsFor("en").opAwaitingApprovalGuide,
		`"id":"refresh"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("awaiting view misses %q: %s", want, text)
		}
	}
}
