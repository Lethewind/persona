package settings

import (
	"maps"

	"github.com/nwverse/persona/server/internal/toolfold"
)

// MCPToolSettings holds the effective saved preferences that affect MCP discovery.
type MCPToolSettings struct {
	toolFolding, loadAllTools, workGuide, dashboards          bool
	ownerReplyApproval, waitUntil, externalDeploymentWaits    bool
	machine, main, mainMachine, background, backgroundMachine string
	leaders                                                   map[string]struct{}
	toolStartup, toolDiscovery, skillSummary, skillItem       int
}

// WithBudgets records the effective tool and pinned skill budget values, so a change rotates the discovery cursor.
func (s MCPToolSettings) WithBudgets(toolStartup, toolDiscovery, skillSummary, skillItem int) MCPToolSettings {
	s.toolStartup, s.toolDiscovery, s.skillSummary, s.skillItem = toolStartup, toolDiscovery, skillSummary, skillItem
	return s
}

// NewMCPToolSettings applies the catalog defaults and captures the roles that can affect discovery.
func NewMCPToolSettings(toolFolding, loadAllTools, workGuide, dashboards, ownerReplyApproval *bool,
	waitUntil, externalDeploy bool, machine, main, mainMachine, background, backgroundMachine string, leaders []string) MCPToolSettings {
	if main == "" {
		mainMachine = ""
	}
	if background == "" {
		backgroundMachine = ""
	}
	leaderSet := make(map[string]struct{}, len(leaders))
	for _, leader := range leaders {
		if leader != "" && leader != main {
			leaderSet[leader] = struct{}{}
		}
	}
	return MCPToolSettings{
		// MCP tool folding (#23568) defaults tool_folding on for an unset switch; the change projection must use the same
		// resolution as Service.ToolFoldingOn so the default-on -> explicit-false rollback rotates the discovery cursor.
		toolFolding: toolfold.ToolFoldingEnabled(toolFolding), loadAllTools: BoolOn(loadAllTools), workGuide: workGuide == nil || *workGuide,
		dashboards: BoolOn(dashboards), ownerReplyApproval: BoolOn(ownerReplyApproval),
		waitUntil: waitUntil, externalDeploymentWaits: waitUntil && externalDeploy,
		machine: machine, main: main, mainMachine: mainMachine,
		background: background, backgroundMachine: backgroundMachine, leaders: leaderSet,
	}
}

// Changed reports whether the saved change can alter a tool list or its loading marks.
func (s MCPToolSettings) Changed(next MCPToolSettings) bool {
	return s.toolFolding != next.toolFolding || s.loadAllTools != next.loadAllTools || s.workGuide != next.workGuide ||
		s.dashboards != next.dashboards || s.ownerReplyApproval != next.ownerReplyApproval ||
		s.waitUntil != next.waitUntil || s.externalDeploymentWaits != next.externalDeploymentWaits || s.machine != next.machine ||
		s.main != next.main || s.mainMachine != next.mainMachine || s.background != next.background ||
		s.backgroundMachine != next.backgroundMachine || !maps.Equal(s.leaders, next.leaders) ||
		s.toolStartup != next.toolStartup || s.toolDiscovery != next.toolDiscovery ||
		s.skillSummary != next.skillSummary || s.skillItem != next.skillItem
}
