package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// RouteConversationBranch serves read-only historical branch snapshots on demand (#18238).
const RouteConversationBranch = "GET /api/v1/assistant/conversations/{mid}/{sid}/branches/{branch_id}"

// RouteSessionCheckpoints lists a session's turn checkpoints for the Rewind menu (Labs: workspace_checkpoint_rewind).
// The manager asks the computer's node; the hub relays this route like the others.
const RouteSessionCheckpoints = "GET /api/v1/sessions/{mid}/{sid}/checkpoints"

// RouteSessionContextDetail reads the current segment on demand.
const RouteSessionContextDetail = "GET /api/v1/sessions/{mid}/{sid}/context-detail"

// Node RPC methods invoked by the Assistant Manager for conversation rewind and history branches (#18238).
const (
	DeviceSessionRewind        = "session.rewind"
	DeviceSessionItem          = "session.item"
	DeviceSessionBranches      = "session.branches"
	DeviceSessionBranchSubtree = "session.branch_subtree"
	// DeviceCheckpointList lists a session's turn checkpoints (refs/persona/checkpoints/<session>/<turn>); the
	// pre-check of an atomic code-and-conversation rewind and the rewind menu's source.
	DeviceCheckpointList = "checkpoint.list"
	// DeviceCheckpointRestore puts the working tree back to one turn's checkpoint after its conversation was
	// rewound, writing a pre-restore safety ref first (node/checkpoint.go).
	DeviceCheckpointRestore = "checkpoint.restore"
)

// CheckpointTurn is one turn the node captured.
type CheckpointTurn struct {
	Turn      int64     `json:"turn"`
	Ref       string    `json:"ref"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
	Changed   int       `json:"changed"`
}

// CheckpointsResponse is GET /api/v1/sessions/{mid}/{sid}/checkpoints.
type CheckpointsResponse struct {
	Checkpoints []CheckpointTurn `json:"checkpoints"`
}

func init() {
	Routes = append(Routes, RouteConversationBranch, RouteSessionCheckpoints, RouteSessionContextDetail)
}

// ConversationBranchResponse is the wire response for GET /api/v1/assistant/conversations/{mid}/{sid}/branches/{branch_id}.
type ConversationBranchResponse struct {
	BranchID           proto.BranchID      `json:"branch_id"`
	GroupID            proto.BranchGroupID `json:"group_id"`
	AnchorItemID       proto.ItemID        `json:"anchor_item_id"`
	ReplacedItemID     proto.ItemID        `json:"replaced_item_id"`
	SupersededByItemID proto.ItemID        `json:"superseded_by_item_id,omitempty"`
	VersionIndex       int                 `json:"version_index"`
	Total              int                 `json:"total,omitempty"`
	ReturnVersionIndex int                 `json:"return_version_index,omitempty"`
	Kind               proto.BranchKind    `json:"kind"`
	Source             proto.BranchSource  `json:"source"`
	ReadOnly           bool                `json:"read_only"`
	Partial            bool                `json:"partial"`
	ItemCount          int                 `json:"item_count"`
	CreatedAt          time.Time           `json:"created_at,omitzero"`
	Items              []proto.Item        `json:"items"`
	Feed               []FeedItem          `json:"feed"`
}
