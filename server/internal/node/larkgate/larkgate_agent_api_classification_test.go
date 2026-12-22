package larkgate

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentAPIWriteGETClassificationMatchesAgentAPI(t *testing.T) {
	g := proxiedGate("http://example.invalid")
	g.PathPrefix = "/agent/v1"
	for _, route := range []struct{ pattern, concrete string }{
		{"/conversations/*/qr-code", "/conversations/feed-1/qr-code"},
		{"/calendar/event/*/share-link", "/calendar/event/event-1/share-link"},
		{"/contacts/my-link", "/contacts/my-link"},
		{"/documents/share/password", "/documents/share/password"},
		{"/links/open", "/links/open"},
		{"/meetings/participants/*/audio", "/meetings/participants/person-1/audio"},
		{"/maintenance/export", "/maintenance/export"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			if larkGateRead(g, larkCall{Method: method, Path: route.concrete}) {
				t.Errorf("%s %s was treated as an ordinary read", method, route.concrete)
			}
		}
	}
	if !larkGateRead(g, larkCall{Method: http.MethodGet, Path: "/conversations/feed-1/messages"}) {
		t.Fatal("an ordinary Agent API GET became a write")
	}
	g.Rules = []proto.LarkRule{{Method: "*", Path: "**", Action: "confirm"}}
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{g}}
	if got := larkDecision(cfg, larkCall{Gate: 0, Method: http.MethodGet, Path: "/links/open"}); got != "confirm" {
		t.Fatalf("a generic read catch-all let the special write GET through: %q", got)
	}
	if got := larkDecision(cfg, larkCall{Gate: 0, Method: http.MethodGet, Path: "/conversations/feed-1/messages"}); got != "allow" {
		t.Fatalf("an ordinary GET no longer uses the read default: %q", got)
	}
	g.Rules = []proto.LarkRule{
		{Method: http.MethodGet, Path: "**", Action: "allow"},
		{Method: "*", Path: "**", Action: "confirm"},
	}
	cfg.Gates[0] = g
	if got := larkDecision(cfg, larkCall{Gate: 0, Method: http.MethodGet, Path: "/links/open"}); got != "confirm" {
		t.Fatalf("a generic read allow authorized a special write GET: %q", got)
	}
	if got := larkDecision(cfg, larkCall{Gate: 0, Method: http.MethodGet, Path: "/conversations/feed-1/messages"}); got != "allow" {
		t.Fatalf("the generic read allow no longer covers an ordinary GET: %q", got)
	}
	g.Rules = []proto.LarkRule{{Method: http.MethodGet, Path: "/links/open", Action: "allow"}}
	cfg.Gates[0] = g
	special := larkCall{Gate: 0, Method: http.MethodGet, Path: "/links/open"}
	if got := larkDecision(cfg, special); got != "allow" {
		t.Fatalf("an explicit owner allow for the exact special route was ignored: %q", got)
	}
	if summary := larkSummary(cfg.Gates, []larkCall{special}); !strings.Contains(summary, "写操作") || strings.Contains(summary, "读操作") {
		t.Fatalf("the special GET card was labelled as a read: %q", summary)
	}
	ordinary := g
	ordinary.PathPrefix = "/api/v1"
	if !larkGateRead(ordinary, larkCall{Method: http.MethodGet, Path: "/links/open"}) {
		t.Fatal("a same-path third-party gate inherited Agent API's classification")
	}
}
