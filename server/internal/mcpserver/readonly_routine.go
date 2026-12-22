package mcpserver

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func codexReadonlyRoutine() bool {
	return os.Getenv(assistantwire.CodexReadonlyRoutineEnv) == "1"
}

// Keep the manager's visibility decisions, including an empty catalog.
// Advertise permitted results directly even when the ordinary catalog is
// folded. The generic dispatcher cannot be trusted on a per-argument basis.
func narrowRoutineCatalog(res *assistantwire.MCPLocalToolsReply) {
	res.SOTASurface = false
	res.HideWorkSearch = true
	allowed := assistantwire.CodexReadonlyRoutineTools()
	res.Tools = slices.DeleteFunc(res.Tools, func(t proto.Tool) bool {
		return !slices.Contains(allowed, t.Name)
	})
	for i := range res.Tools {
		res.Tools[i].DeferLoading = false
	}
}

// Check the actual call as well as the advertisement. The manager still
// validates the current run key, caller, visibility and business permissions.
func readonlyRoutineCall(name string, args json.RawMessage) json.RawMessage {
	if !slices.Contains(assistantwire.CodexReadonlyRoutineTools(), name) {
		return nil
	}
	if name != "kb_update" {
		return args
	}
	// A routine may append a project timeline entry, not edit the project.
	var entry struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Log    string `json:"log"`
		OpID   string `json:"op_id,omitempty"`
		Create bool   `json:"create"`
	}
	if jsonv2.Unmarshal(args, &entry, jsonv2.RejectUnknownMembers(true)) != nil || entry.Create ||
		entry.Kind != "projects" || strings.TrimSpace(entry.ID) == "" || strings.TrimSpace(entry.Log) == "" {
		return nil
	}
	// Explicit create=false requires an existing project under the store lock.
	out, _ := json.Marshal(entry)
	return out
}
