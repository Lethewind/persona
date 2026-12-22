package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type knowledgeFolderTestHub struct {
	Hub         Hub
	remoteCalls int
	offline     bool
}

func (h *knowledgeFolderTestHub) deviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case devicewire.KnowledgeSearch, devicewire.KnowledgeRead:
		h.remoteCalls++
	default:
		return h.Hub.DeviceCall(ctx, call)
	}
	if call.Device != "notes-node" {
		panic("knowledge call reached the wrong machine")
	}
	if h.offline {
		return nil, apierr.ErrOffline
	}
	if call.Method == devicewire.KnowledgeSearch {
		var request devicewire.KnowledgeSearchRequest
		if err := json.Unmarshal(call.Params, &request); err != nil {
			return nil, err
		}
		if request.Path != "~/notes" || request.Query != "synthesis" || !slices.Equal(request.ExcludeDirs, []string{"private"}) {
			panic("knowledge call did not use the configured policy")
		}
		return json.RawMessage(`{"paths":["reference.md"]}`), nil
	}
	return json.RawMessage(`{"text":"synthetic notes"}`), nil
}

func TestRemoteKnowledgeTools(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub()
	configFile := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(configFile, []byte(`{"kb":{"remote_folders":[{"name":"notes","machine":"notes-node","path":"~/notes","exclude_dirs":["private"]}]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := readOwnConfig(configFile)
	if err != nil {
		t.Fatal(err)
	}
	f.hello = cfg.Over(f.hello)
	h := &knowledgeFolderTestHub{Hub: f}
	st := &memStore{}
	s := withSettings(t, f, New(Options{Hub: &hubOver{Hub: f, deviceCall: h.deviceCall}, Devices: newFleetDevs(), Store: func() Store { return st }, Logf: testLogf(t), KB: &knowledge.Options{Dir: t.TempDir()}}))
	t.Cleanup(s.knowledge.End)
	for _, assistant := range []bool{true, false} {
		tools := s.mcpTools(ctx, assistant)
		for _, name := range []string{knowledge.FolderSearchTool, knowledge.FolderReadTool} {
			if !slices.ContainsFunc(tools, func(tool proto.Tool) bool { return tool.Name == name }) {
				t.Fatalf("assistant=%v: missing %s", assistant, name)
			}
		}
	}
	call := func(session, tool string, assistant bool, args json.RawMessage) proto.ToolResult {
		t.Helper()
		return privacyRequest(t, s, "mac", "mcp.call", map[string]any{"name": tool, "args": args, "session_id": session, "assistant": assistant}).(proto.ToolResult)
	}
	search := json.RawMessage(`{"source":"notes","query":"synthesis","path":"~/outside"}`)
	finishStart := s.beginAssistantStartSpace("mac", "", "")
	if got := call("", knowledge.FolderSearchTool, true, search); got.IsError || !strings.Contains(got.Content[0].Text, "reference.md") {
		t.Fatalf("assistant search: %+v", got)
	}
	finishStart()
	read := json.RawMessage(`{"source":"notes","path":"reference.md"}`)
	if got := call("", knowledge.FolderReadTool, false, read); got.IsError || !strings.Contains(got.Content[0].Text, "synthetic notes") {
		t.Fatalf("Agent read: %+v", got)
	}
	if err := s.guestSet(ctx, "mac", "guest", []string{knowledge.FolderReadTool}); err != nil {
		t.Fatal(err)
	}
	if got := call("guest", knowledge.FolderReadTool, false, read); !got.IsError {
		t.Fatal("guest could read the folder")
	}
	if _, err := s.runTool(withOutwardReader(ctx), "", "", knowledge.FolderReadTool, read); err == nil {
		t.Fatal("outward conversation could read the folder")
	}
	if h.remoteCalls != 2 {
		t.Fatalf("expected two node calls, got %d", h.remoteCalls)
	}
	h.offline = true
	if got := call("", knowledge.FolderSearchTool, false, search); !got.IsError || !strings.Contains(got.Content[0].Text, "unreachable") {
		t.Fatalf("offline search: %+v", got)
	}
}
