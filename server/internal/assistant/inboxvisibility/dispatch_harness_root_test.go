package inboxvisibility_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxvisibility"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type policyExtensions struct {
	calls     []string
	results   map[string]proto.ToolResult
	afterCall func()
	sources   map[string]string
}

type visibilityResultHub struct {
	t    *testing.T
	comp *inboxvisibility.Component
	host *inboxvisibility.TestHost
	ext  *policyExtensions
}

func inboxVisibilityResultHub(t *testing.T, tool, raw string, cfg *assistantwire.InboxVisibilityConfig) (*visibilityResultHub, *policyExtensions) {
	t.Helper()
	comp, host := inboxvisibility.NewTestFake(t, cfg)
	source := "lark"
	if strings.HasPrefix(tool, "larkcli_") {
		source = "larkcli"
	}
	host.Sources()[tool] = source
	host.Preflight()[tool] = true
	ext := &policyExtensions{
		results: map[string]proto.ToolResult{tool: proto.TextResult(raw, false)},
		sources: host.Sources(),
	}
	h := &visibilityResultHub{t: t, comp: comp, host: host, ext: ext}
	h.setConfig(func(c *assistantwire.InboxConfig) {
		c.Agent.ReadProfile = "source_only"
		c.Agent.ConnectorTools = []string{tool}
		c.Visibility = cfg
	})
	return h, ext
}

func (h *visibilityResultHub) setConfig(change func(*assistantwire.InboxConfig)) {
	cfg := h.host.Config()
	change(&cfg)
	h.host.SetConfig(cfg)
}

func (h *visibilityResultHub) call(name string, args json.RawMessage) proto.ToolResult {
	ctx := h.t.Context()
	if result, refused := h.comp.ToolRefusal(ctx, "server", "s1", "inbox", name, args); refused {
		return result
	}
	h.ext.calls = append(h.ext.calls, name)
	if h.ext.afterCall != nil {
		h.ext.afterCall()
	}
	return h.comp.ToolResult(ctx, "server", "s1", "inbox", name, args, h.ext.results[name])
}

func visibilityToolText(result proto.ToolResult) string {
	if len(result.Content) == 0 {
		return ""
	}
	return result.Content[0].Text
}
