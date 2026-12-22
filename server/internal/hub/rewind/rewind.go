// Package rewind answers POST /api/v1/sessions/{mid}/{sid}/rewind: it types Claude Code's /rewind into a session's
// terminal and walks its screens (node/rewind.go), or, behind the workspace_checkpoint_rewind Labs switch, rewinds the
// conversation first and then restores the turn's working tree (node/checkpointrewind).
//
//persona:layer library
package rewind

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The body is read field by field: only the named fields reach the node, so a request cannot make it press anything
// else.
//
//	{"prompt": "<the message>", "occurrence": 1, "prompts_after": 0, "restore": "conversation"|"code_and_conversation",
//	 "checkpoint_turn": 3}
//
// occurrence counts the messages with this exact text from the end (1 = the last one), prompts_after the user's
// messages that came after it (optional). checkpoint_turn (with restore code_and_conversation) chooses the atomic
// checkpoint path: the turn's checkpoint is proved to exist first, the conversation is rewound, and only then is the
// working tree restored (and a pre-restore ref written), so a conversation rewind that fails leaves every file as it
// was. Answers {"prompt", "restore", "code_restored", "input_cleared"}, plus "restored_files", "backup_ref" and
// "checkpoint_turn" on the checkpoint path; the node's refusals (dialog_open, input_draft, rewind_busy,
// rewind_unsupported, rewind_nothing, rewind_mismatch, rewind_failed, checkpoint_not_found) are 409 with their code
// and a message to show.

const (
	// MaxPrompt bounds the prompt text.
	MaxPrompt = 256 << 10
	// MaxCount bounds occurrence and prompts_after.
	MaxCount = 100000
	// The node gives up after 90 s (node/rewind.go); the hub waits a little longer to hear why.
	timeout = 100 * time.Second
	// Listing checkpoints is a read of hidden refs; restoring waits for the snapshot it writes first.
	checkpointListTimeout    = 15 * time.Second
	checkpointRestoreTimeout = 3 * time.Minute
)

// request is the rewind body.
type request struct {
	Prompt          string             `json:"prompt"`
	Occurrence      int                `json:"occurrence"`
	PromptsAfter    *int               `json:"prompts_after"`
	Restore         string             `json:"restore"`
	TargetItemID    proto.ItemID       `json:"target_item_id"`
	ExpectedHistory string             `json:"expected_history"`
	Reason          proto.RewindReason `json:"reason"`
	// CheckpointTurn is the turn whose captured working tree goes back with the conversation (the atomic
	// checkpoint path); 0 is the node's own code rewind, as before.
	CheckpointTurn int64 `json:"checkpoint_turn"`
}

// checkpoint is one entry of the node's checkpoint list.
type checkpointEntry struct {
	Turn int64 `json:"turn"`
}

// list is the node's checkpoint.list answer.
type checkpointList struct {
	Checkpoints []checkpointEntry `json:"checkpoints"`
}

// restoreResult is the node's checkpoint.restore answer.
type restoreResult struct {
	Turn       int64    `json:"turn"`
	Hash       string   `json:"hash"`
	BackupRef  string   `json:"backup_ref"`
	BackupHash string   `json:"backup_hash"`
	Restored   int      `json:"restored"`
	Removed    int      `json:"removed"`
	Files      []string `json:"files"`
}

// Port is the hub's HTTP and node access. CallNode writes its own error response and reports whether the node answered;
// onErr lets a caller replace that response when a later step fails after the node already acted.
type Port interface {
	FullDevice(ctx context.Context) bool
	PaneAddress(id string) bool
	Decode(w http.ResponseWriter, r *http.Request, dst any, limit int64) error
	CallNode(w http.ResponseWriter, r *http.Request, method string, params any, timeout time.Duration, outdated string, onErr func(error) bool) (json.RawMessage, bool)
	WriteErr(w http.ResponseWriter, status int, err error)
	WriteBodyErr(w http.ResponseWriter, err, bad error)
	WriteErrCode(w http.ResponseWriter, status int, code string, err error)
	WriteRawJSON(w http.ResponseWriter, out json.RawMessage)
	WriteJSON(w http.ResponseWriter, v any)
}

// Handler is the route handler.
func Handler(d Port) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !d.FullDevice(r.Context()) {
			d.WriteErr(w, http.StatusForbidden, errors.New("rewinding a session needs a full device"))
			return
		}
		sid := r.PathValue("sid")
		if d.PaneAddress(sid) {
			d.WriteErr(w, http.StatusBadRequest, errors.New("a terminal opened by pane is not a session"))
			return
		}
		var body request
		if err := d.Decode(w, r, &body, MaxPrompt+8<<10); err != nil {
			d.WriteBodyErr(w, err, errors.New("bad request body"))
			return
		}
		hasTargetID := strings.TrimSpace(string(body.TargetItemID)) != ""
		switch {
		case !hasTargetID && (strings.TrimSpace(body.Prompt) == "" || len(body.Prompt) > MaxPrompt):
			d.WriteErr(w, http.StatusBadRequest, errors.New("prompt or target_item_id is required"))
			return
		case len(body.Prompt) > MaxPrompt:
			d.WriteErr(w, http.StatusBadRequest, errors.New("prompt is too long"))
			return
		case hasTargetID && len(body.TargetItemID) > 512:
			d.WriteErr(w, http.StatusBadRequest, errors.New("target_item_id is too long"))
			return
		case !hasTargetID && (body.Occurrence < 1 || body.Occurrence > MaxCount):
			d.WriteErr(w, http.StatusBadRequest, errors.New("occurrence is required"))
			return
		case body.Occurrence < 0 || body.Occurrence > MaxCount:
			d.WriteErr(w, http.StatusBadRequest, errors.New("occurrence is out of range"))
			return
		case body.PromptsAfter != nil && (*body.PromptsAfter < 0 || *body.PromptsAfter > MaxCount):
			d.WriteErr(w, http.StatusBadRequest, errors.New("prompts_after is out of range"))
			return
		case body.Restore != "conversation" && body.Restore != "code_and_conversation":
			d.WriteErr(w, http.StatusBadRequest, errors.New("restore is conversation or code_and_conversation"))
			return
		case !body.Reason.Valid():
			d.WriteErr(w, http.StatusBadRequest, errors.New("reason must be rewind or edit"))
			return
		case len(body.ExpectedHistory) > 512:
			d.WriteErr(w, http.StatusBadRequest, errors.New("expected_history is too long"))
			return
		case body.CheckpointTurn < 0 || body.CheckpointTurn > MaxCount:
			d.WriteErr(w, http.StatusBadRequest, errors.New("checkpoint_turn is out of range"))
			return
		case body.CheckpointTurn > 0 && body.Restore != "code_and_conversation":
			d.WriteErr(w, http.StatusBadRequest, errors.New("checkpoint_turn goes with code_and_conversation"))
			return
		}
		if body.CheckpointTurn > 0 {
			checkpoint(d, w, r, sid, body)
			return
		}
		out, ok := d.CallNode(w, r, assistantwire.DeviceSessionRewind, nodeParams(sid, body), timeout, "hub-rewind.outdated", nil)
		if !ok {
			return
		}
		if len(out) == 0 {
			out = json.RawMessage(`{}`)
		}
		d.WriteRawJSON(w, out)
	}
}

// checkpoint is the atomic code-and-conversation rewind: the checkpoint is proved to exist before anything moves,
// the conversation is rewound first, and the working tree is restored only once that succeeded. A failed or
// unsupported conversation rewind therefore touches no file.
func checkpoint(d Port, w http.ResponseWriter, r *http.Request, sid string, body request) {
	// 1. The target exists, before the conversation or a single file moves.
	listOut, ok := d.CallNode(w, r, assistantwire.DeviceCheckpointList, map[string]any{"session_id": sid}, checkpointListTimeout, "hub-rewind.checkpoints_outdated",
		func(err error) bool { // a folder outside Git, gone or unknown has no checkpoint, as for a turn without one (#35821, #36558)
			if re, ok := errors.AsType[*rpc.Error](err); !ok || (re.Code != proto.CodeNotGit && re.Code != proto.CodeNoFolder) {
				return false
			}
			d.WriteErrCode(w, http.StatusConflict, "checkpoint_not_found", errors.New("no checkpoint was captured for that turn"))
			return true
		})
	if !ok {
		return
	}
	var list checkpointList
	if err := json.Unmarshal(listOut, &list); err != nil {
		d.WriteErr(w, http.StatusBadGateway, err)
		return
	}
	found := false
	for _, cp := range list.Checkpoints {
		if cp.Turn == body.CheckpointTurn {
			found = true
			break
		}
	}
	if !found {
		d.WriteErrCode(w, http.StatusConflict, "checkpoint_not_found", errors.New("no checkpoint was captured for that turn"))
		return
	}

	// 2. The conversation. Its refusals reach the app as they always have; nothing on disk has changed yet.
	params := conversationParams(sid, body)
	convOut, ok := d.CallNode(w, r, assistantwire.DeviceSessionRewind, params, timeout, "hub-rewind.outdated", nil)
	if !ok {
		return
	}

	// 3. The files, with the pre-restore snapshot written on the node first.
	restoreOut, ok := d.CallNode(w, r, assistantwire.DeviceCheckpointRestore,
		map[string]any{"session_id": sid, "turn": body.CheckpointTurn}, checkpointRestoreTimeout, "hub-rewind.checkpoints_outdated",
		func(err error) bool {
			// The conversation is already rewound; say that clearly rather than implying nothing happened.
			d.WriteErrCode(w, http.StatusConflict, "checkpoint_restore_failed",
				errors.New("the conversation was rewound, but the working tree could not be restored: "+err.Error()))
			return true
		})
	if !ok {
		return
	}
	var res restoreResult
	if err := json.Unmarshal(restoreOut, &res); err != nil {
		d.WriteErr(w, http.StatusBadGateway, err)
		return
	}
	out := map[string]any{"restore": body.Restore, "checkpoint_turn": res.Turn, "checkpoint_hash": res.Hash,
		"backup_ref": res.BackupRef, "backup_hash": res.BackupHash,
		"restored_count": res.Restored, "removed_count": res.Removed, "restored_files": res.Files,
		"restored": res.Restored + res.Removed, "code_restored": res.Restored+res.Removed > 0,
		"conversation_rewound": true}
	if len(convOut) > 0 {
		var convMap map[string]any
		if json.Unmarshal(convOut, &convMap) == nil {
			for k, v := range convMap {
				if _, mine := out[k]; !mine {
					out[k] = v
				}
			}
		}
	}
	d.WriteJSON(w, out)
}

// nodeParams is the generic session.rewind request: only fields the app sent.
func nodeParams(sid string, body request) map[string]any {
	params := conversationParams(sid, body)
	params["restore"] = body.Restore
	return params
}

// conversationParams is the checkpoint path's session.rewind request: only fields the app sent, always
// conversation-only.
func conversationParams(sid string, body request) map[string]any {
	params := map[string]any{"session_id": sid, "restore": "conversation"}
	if body.Prompt != "" {
		params["prompt"] = body.Prompt
	}
	if body.Occurrence > 0 {
		params["occurrence"] = body.Occurrence
	}
	if body.PromptsAfter != nil {
		params["prompts_after"] = *body.PromptsAfter
	}
	if tid := strings.TrimSpace(string(body.TargetItemID)); tid != "" {
		params["target_item_id"] = tid
	}
	if body.ExpectedHistory != "" {
		params["expected_history"] = body.ExpectedHistory
	}
	if body.Reason != "" {
		params["reason"] = string(body.Reason)
	}
	return params
}
