package devicewire

import "github.com/nwverse/persona/server/internal/wireids"

// SegmentTarget is the execution target a node reports for an assistant segment check.
type SegmentTarget struct {
	ResumeSession     string `json:"resume_session,omitempty"`
	Registered        bool   `json:"registered"`
	Engine            string `json:"engine"`
	SupervisionPolicy bool   `json:"supervision_policy"`
	Prepare           bool   `json:"prepare"`
}

// SwitchSettings is the small settings snapshot a conversation switch needs.
type SwitchSettings struct {
	MachineID              wireids.MachineID
	Main                   string
	BackgroundSupervisor   string
	Launcher               string
	MainRouteMachine       string
	CarryByReference       bool
	PromptWorkGuide        bool
	MainSupervisesOwnTasks bool
}
