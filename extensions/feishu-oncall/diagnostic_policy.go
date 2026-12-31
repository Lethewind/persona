package main

import "strings"

const (
	modeMain       = "主 Agent 取证"
	modeTools      = "子 Agent 专用只读工具"
	modeNormal     = "子 Agent 普通权限"
	diagnosticTool = "feishuoncall_diagnose"
)

// This is a task_plan fragment for the supervisor. Only Persona grants access.
type evidencePlan struct {
	Machine     string              `json:"machine_id,omitempty"`
	Mode        string              `json:"mode"`
	Readonly    bool                `json:"readonly"`
	ReadScopes  map[string][]string `json:"read_scopes,omitempty"`
	Instruction string              `json:"instruction"`
}

func (c extConfig) diagnosticEnabled() bool {
	return c.EvidenceMode == modeMain || c.EvidenceMode == modeTools
}

func (c extConfig) evidencePlan() evidencePlan {
	p := c.basePlan()
	p.Machine = c.machine()
	if p.Machine != "" {
		p.Instruction = "Use only feishuoncall_diagnose for evidence. Delegate only on machine_id and bind with that ID. On disconnection wait for the same machine. No fallback. Keep grants private to the bound worker. "
	}
	return p
}

func (c extConfig) basePlan() evidencePlan {
	switch c.EvidenceMode {
	case modeMain:
		return evidencePlan{Mode: modeMain, Readonly: true, Instruction: "Use feishuoncall_diagnose or an authorized read-only CLI. Share this run’s sanitized summary only. Never assign an empty task. "}
	case modeTools:
		return evidencePlan{Mode: modeTools, Readonly: true, ReadScopes: map[string][]string{"tools": {diagnosticTool}}, Instruction: "Persona MCP: give the grant only to the bound read-only worker. On unknown tool stop immediately, report kind=\"blocked\", never guess aliases or retry approval. "}
	case modeNormal:
		return evidencePlan{Mode: modeNormal, Readonly: false, Instruction: "Use readonly=false with Persona permissions and approvals. Queries only. Without a sandbox, read-only behavior depends on instructions. "}
	default:
		return evidencePlan{Readonly: true, Instruction: "Invalid evidence mode. Stop and report the configuration error."}
	}
}

func (m parsedOncallMeta) evidenceBlocked(trigger string) bool {
	if m.Kind == "blocked" {
		return true
	}
	if m.Kind != "clarification" || len(m.LogIDs)+len(extractLogIDs(trigger)) == 0 {
		return false
	}
	// A successful Read of a playbook is not evidence of a successful log query.
	failed := false
	for _, tool := range m.Tools {
		switch strings.ToLower(tool.Name) {
		case "bash", "shell", "exec_command", "run_command", diagnosticTool:
			if tool.Status == "ok" {
				return false
			}
			failed = failed || tool.Status == "error"
		}
	}
	return failed
}
