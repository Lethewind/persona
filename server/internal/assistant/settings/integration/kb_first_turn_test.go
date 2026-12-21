package integration_test

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestFirstTurnCatalogKeepsKBSearch covers the first tools/list of a Space conversation and of
// the owner's Feishu and larkx bot conversations. The bot conversations are started through
// Service.Start with their channel origin, so the origin is persisted in the store exactly as a
// real bot topic's is before its node asks for the catalog. Lark private-DM visitors and the
// over-budget eager-loading case have focused tests in assistant/larkxdm and toolfold; a
// discovery failure that returns no catalog is not simulated because it has no tools to inspect.
func TestFirstTurnCatalogKeepsKBSearch(t *testing.T) {
	ctx := t.Context()
	store := &platformtest.MemStore{}
	hub := &kbVisitorHub{trustSettingsTestHub: newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})}
	s := assistant.New(assistant.Options{Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return store },
		KB: &knowledge.Options{Dir: t.TempDir()}, Modules: []modapi.Module{}})
	t.Cleanup(s.Close) // drain background KB work before the temporary directories go
	for _, bot := range []struct{ id, ref string }{{"feishu-topic", "feishu"}, {"larkx-topic", "larkx"}} {
		if _, err := s.Start(ctx, assistant.StartParams{Text: "hello", MachineID: "server", NewSessionID: bot.id,
			Origin: assistant.OriginChannel, OriginRef: bot.ref}); err != nil {
			t.Fatalf("start %s: %v", bot.id, err)
		}
	}
	for _, tc := range []struct {
		name      string
		session   string
		callerCwd string
	}{
		{name: "space", session: "space-first-turn", callerCwd: filepath.Join(t.TempDir(), ".persona", "tracks", "qa-kb")},
		{name: "feishu-topic", session: "feishu-topic"},
		{name: "larkx-topic", session: "larkx-topic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{
				"session_id": tc.session,
				"assistant":  true,
			}
			if tc.callerCwd != "" {
				params["caller_cwd"] = tc.callerCwd
			}
			raw, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			out, handled, err := s.NodeRequest(ctx, "server", assistantwire.NodeMCPTools, raw)
			if err != nil || !handled {
				t.Fatalf("discovery: handled=%v, %v", handled, err)
			}
			body, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			var reply assistantwire.MCPToolsReply
			if err := json.Unmarshal(body, &reply); err != nil {
				t.Fatal(err)
			}
			var kb *proto.Tool
			for i := range reply.Tools {
				if reply.Tools[i].Name == "kb_search" {
					kb = &reply.Tools[i]
					break
				}
			}
			if kb == nil {
				t.Fatalf("first-turn catalog omitted kb_search (%d tools, error=%+v)", len(reply.Tools), reply.Error)
			}
			if kb.DeferLoading {
				t.Fatalf("kb_search was deferred out of the first-turn surface: %+v", kb)
			}
			if len(kb.InputSchema) == 0 {
				t.Fatal("kb_search was listed without its input schema")
			}
		})
	}
}
