package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCommandGateGenericConfirmCatchAllIgnoresSlashSpelling(t *testing.T) {
	cfg := proto.AssistantLark{Gates: []proto.CommandGate{exampleGate("http://example.test")}}
	for _, pattern := range []string{"**", "/**", "**/", "/**/"} {
		cfg.Gates[0].Rules = []proto.LarkRule{{Method: "*", Path: pattern, Action: "confirm"}}
		if got := LarkDecision(cfg, LarkCall{Gate: 0, Method: "GET", Path: "/messages/2002"}); got != "allow" {
			t.Fatalf("catch-all %q: got %q, want allow", pattern, got)
		}
	}
}
