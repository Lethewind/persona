package logicalhistorytest

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// MainHandoff is the test wire fixture matching mainchat's and logicalhistory's stored handoff JSON schema.
type MainHandoff struct {
	From              string                     `json:"from"`
	MachineID         string                     `json:"machine_id"`
	Until             time.Time                  `json:"until"`
	For               string                     `json:"for,omitempty"`
	FromEngine        string                     `json:"from_engine,omitempty"`
	NativeSessionID   string                     `json:"native_session_id,omitempty"`
	TranscriptPath    string                     `json:"transcript_path,omitempty"`
	FromLauncher      string                     `json:"from_launcher,omitempty"`
	FromModel         string                     `json:"from_model,omitempty"`
	Summary           string                     `json:"summary,omitempty"`
	SummarySource     proto.HandoffSummarySource `json:"summary_source,omitempty"`
	SummaryFallback   string                     `json:"summary_fallback,omitempty"`
	OpenTodos         string                     `json:"open_todos,omitempty"`
	WorkflowProtocols string                     `json:"workflow_protocols,omitempty"`
	Partial           bool                       `json:"partial,omitempty"`
	HistoryMissing    bool                       `json:"history_missing,omitempty"`
	Recent            []struct {
		Role string `json:"role"`
		Text string `json:"text"`
	} `json:"recent,omitempty"`
	Older []prompts.EngineHandoffTranscript `json:"older,omitempty"`
	Pick  *models.ModelPick                 `json:"pick,omitempty"`
}
