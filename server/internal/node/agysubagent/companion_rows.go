package agysubagent

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// DecodeCompanionRows reads the private fields of a runtime session list.
// The node supplies its session ID validation and task normalization rules.
// Missing ACP activity is distinct from an explicit inactive report.
func DecodeCompanionRows(params json.RawMessage, validID func(string) bool,
	normalize func([]proto.BackgroundTask) []proto.BackgroundTask,
) (background map[string][]proto.BackgroundTask, native, acpActive map[string]bool, acpPIDs map[string]int) {
	var push struct {
		Sessions []struct {
			ID        string                 `json:"session_id"`
			Tasks     []proto.BackgroundTask `json:"agy_pane_background"`
			Native    bool                   `json:"agy_native"`
			ACPActive *bool                  `json:"agy_acp_active"`
			ACPPID    int                    `json:"agy_acp_pid"`
		} `json:"sessions"`
	}
	if json.Unmarshal(params, &push) != nil {
		return nil, nil, nil, nil
	}
	for _, row := range push.Sessions {
		if !validID(row.ID) {
			continue
		}
		if len(row.Tasks) > 0 {
			if background == nil {
				background = make(map[string][]proto.BackgroundTask)
			}
			background[row.ID] = normalize(row.Tasks)
		}
		if row.ACPPID > 0 {
			if acpPIDs == nil {
				acpPIDs = make(map[string]int)
			}
			acpPIDs[row.ID] = row.ACPPID
		}
		if row.ACPActive != nil {
			if acpActive == nil {
				acpActive = make(map[string]bool)
			}
			acpActive[row.ID] = *row.ACPActive
		}
		if row.Native {
			if native == nil {
				native = make(map[string]bool)
			}
			native[row.ID] = true
		}
	}
	return background, native, acpActive, acpPIDs
}
