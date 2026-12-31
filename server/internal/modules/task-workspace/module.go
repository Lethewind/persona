// Package taskworkspace serves the workspace for people coordinating multiple Agent tasks.
//
//persona:layer application
package taskworkspace

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module contributes the Task Workspace board, configuration, orchestration, governance and probes.
type Module struct{}

func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("task-workspace: module.json: " + err.Error())
	}
	return info
}

func (m Module) Register(h modapi.Host) error {
	tasks, todos := h.Tasks(), h.Todos()
	feature := m.Info().Feature
	routes := []struct {
		pattern string
		handle  http.HandlerFunc
	}{
		{"GET " + modapi.TaskWorkspacePath + "/board", boardHandler(todos, h.Logf)},
		{"GET " + modapi.TaskWorkspacePath + "/history", historyHandler(todos, h.Logf)},
		{"GET " + modapi.TaskWorkspacePath + "/health", func(w http.ResponseWriter, _ *http.Request) {
			if tasks == nil || todos == nil || !tasks.FleetReady() || !todos.InventoryLoaded() {
				http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}},
		{"GET " + modapi.TaskWorkspacePath + "/capabilities", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode([]string{feature}); err != nil {
				h.Logf("write capabilities: %v", err)
			}
		}},
	}
	for _, r := range routes {
		if err := h.AddHubRoute(r.pattern, ownerRoute(r.handle)); err != nil {
			return err
		}
	}
	var config modapi.WorkspaceConfigPort
	var orchestration modapi.WorkspaceOrchestrationPort
	var governance modapi.WorkspaceGovernancePort
	if todos != nil {
		config = todos.WorkspaceConfig()
		orchestration = todos.WorkspaceOrchestration()
		governance = todos.WorkspaceGovernance()
	}
	if err := addWorkspaceRoutes(h, config, config, configRoutes(config)); err != nil {
		return err
	}
	if err := addWorkspaceRoutes(h, config, orchestration, orchestrationRoutes(orchestration)); err != nil {
		return err
	}
	if err := addWorkspaceRoutes(h, config, governance, governanceRoutes(governance)); err != nil {
		return err
	}
	// The OKR write/collection feature is retired: the four record collections stay frozen and only the read board
	// route/tool remain. The direction port supplies tenure resolution; the lead authority guards the read tool.
	okr := newOKRStore(h.Records())
	if config != nil {
		okr.directions = config
		if authority, ok := config.(modapi.WorkspaceLeadAuthority); ok {
			okr.lead = authority
		}
	}
	if err := addWorkspaceRoutes(h, config, okr, okrRoutes(okr)); err != nil {
		return err
	}
	var tools []modapi.MCPTool
	if config != nil {
		tools = workspaceTools(config, h.Prompts())
	}
	if orchestration != nil {
		tools = append(tools, orchestrationTools(orchestration, h.Prompts())...)
	}
	if governance != nil {
		tools = append(tools, governanceTools(governance, h.Prompts())...)
	}
	if prompts := h.Prompts(); prompts != nil { // nil in registration-only tests (modapi.Host)
		tools = append(tools, okrTools(okr, prompts)...)
	}
	for _, tool := range tools {
		if err := h.AddMCPTool(tool); err != nil {
			return err
		}
	}
	if err := h.AddSetting(ownerWordsTriageSetting(h.Prompts())); err != nil {
		return err
	}
	if err := h.AddSetting(ownerWordsTriageEverySetting(h.Prompts())); err != nil {
		return err
	}
	// The module owns the loop. Each check reads the current opt-in and interval (docs/assistant/owner-utterances.md
	// "Triage").
	words := h.OwnerUtterances()
	if words != nil {
		if err := h.AddBackgroundJob(ownerWordsTriageJob, words.RunOwnerUtteranceTriage); err != nil {
			return err
		}
	}
	if err := registerProgress(h, words, config); err != nil {
		return err
	}
	return registerWindow(h, words, config, todos)
}

// ownerWordsTriageJob is the background job that runs the triage of the owner's words.
const ownerWordsTriageJob = "owner-words-triage"

// roleHeader is the hub-relayed caller role header (matches assistantwire.RoleHeader;
// task-workspace reaches Persona only through modapi).
const roleHeader = "X-Persona-Role"

// fullRole reports whether the request carries either no caller role header (in-process callers) or a single
// trimmed "full" role value across canonical and non-canonical header keys.
func fullRole(r *http.Request) bool {
	var total int
	var value string
	for k, vals := range r.Header {
		if !strings.EqualFold(k, roleHeader) {
			continue
		}
		total += len(vals)
		if total > 1 {
			return false
		}
		if len(vals) == 1 {
			value = vals[0]
		}
	}
	return total == 0 || strings.TrimSpace(value) == "full"
}

func ownerRoute(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		next(w, r)
	}
}
