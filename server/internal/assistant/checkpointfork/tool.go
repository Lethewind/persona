package checkpointfork

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type toolArgs struct {
	Action          assistantwire.CheckpointForkAction    `json:"action"`
	MachineID       assistantwire.CheckpointForkMachineID `json:"machine_id,omitempty"`
	SessionID       assistantwire.CheckpointForkSessionID `json:"session_id,omitempty"`
	ForkID          assistantwire.CheckpointForkID        `json:"fork_id,omitempty"`
	Turn            int64                                 `json:"turn,omitempty"`
	Role            assistantwire.CollaborationRoleSlug   `json:"role,omitempty"`
	Prompt          string                                `json:"prompt,omitempty"`
	Branch          string                                `json:"branch,omitempty"`
	Title           string                                `json:"title,omitempty"`
	ParentTodoID    assistantwire.CheckpointForkTodoID    `json:"parent_todo_id,omitempty"`
	DiscardSiblings bool                                  `json:"discard_siblings,omitempty"`
}

type toolResult struct {
	Fork      assistantwire.CheckpointFork   `json:"fork"`
	Session   *proto.Session                 `json:"session,omitempty"`
	Discarded []assistantwire.CheckpointFork `json:"discarded,omitempty"`
}

// Tool runs the workspace_fork tool action (fork, adopt or discard) for the calling conversation.
func (c *Component) Tool(ctx context.Context, machine, session string, raw json.RawMessage) (string, error) {
	if rewind, _ := c.host.LabsOn(ctx); !rewind {
		return "", newAPIError(http.StatusConflict, "workspace_checkpoint_rewind_off", errors.New("workspace checkpoint rewind is off"))
	}
	if tool, _ := c.host.Forks(ctx, machine, session); !tool {
		return "", errors.New("workspace_fork is only available in Main and Direction conversations")
	}
	var args toolArgs
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return "", errors.New("invalid workspace_fork arguments: " + err.Error())
	}
	if !args.Action.Valid() {
		return "", errors.New("action must be fork, adopt or discard")
	}
	targetMachine := strings.TrimSpace(string(args.MachineID))
	if targetMachine == "" {
		targetMachine = strings.TrimSpace(machine)
	}
	switch args.Action {
	case assistantwire.CheckpointForkActionFork:
		sourceSession := strings.TrimSpace(string(args.SessionID))
		if sourceSession == "" {
			sourceSession = strings.TrimSpace(session)
		}
		if sourceSession == "" {
			return "", errors.New("session_id is required to fork a checkpoint")
		}
		resp, err := c.Fork(ctx, targetMachine, sourceSession, assistantwire.CheckpointForkRequest{
			Turn: args.Turn, Role: args.Role, Prompt: args.Prompt, Branch: args.Branch, Title: args.Title,
			ParentTodoID: args.ParentTodoID,
		})
		if err != nil {
			return "", err
		}
		result := toolResult{Fork: resp.Fork}
		if resp.Session.SessionID != "" {
			row := resp.Session
			result.Session = &row
		}
		encoded, err := json.Marshal(result)
		return string(encoded), err
	case assistantwire.CheckpointForkActionAdopt, assistantwire.CheckpointForkActionDiscard:
		candidateSession := strings.TrimSpace(string(args.SessionID))
		forkID := strings.TrimSpace(string(args.ForkID))
		if candidateSession == "" && forkID == "" {
			return "", errors.New("fork_id or candidate session_id is required")
		}
		resolveAction := assistantwire.CheckpointForkResolveAdopt
		if args.Action == assistantwire.CheckpointForkActionDiscard {
			resolveAction = assistantwire.CheckpointForkResolveDiscard
		}
		resp, err := c.Resolve(ctx, targetMachine, candidateSession, assistantwire.CheckpointForkResolveRequest{
			Action: resolveAction, ForkID: args.ForkID, ParentTodoID: args.ParentTodoID, DiscardSiblings: args.DiscardSiblings,
		})
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(toolResult{Fork: resp.Fork, Discarded: resp.Discarded})
		return string(encoded), err
	default:
		return "", errors.New("action must be fork, adopt or discard")
	}
}
