// Package swarmboard serves the Persona Assistant read-only Swarm Board endpoint
// (GET /api/v1/assistant/conversations/{id}/swarm) and normalizes logical multi-segment
// Swarm Board replies so worker deep-links target the active execution machine while the
// coordinator preserves the public logical conversation identity.
//
//persona:layer application
package swarmboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// CodeUnsupported is returned with HTTP 501 when an older node does not implement session.swarm.
	CodeUnsupported = "unsupported"
	callTimeout     = 30 * time.Second
)

var (
	// ErrUnsupported is the error returned with HTTP 501 when a node lacks session.swarm.
	ErrUnsupported        = errors.New("swarm board is not supported by this node")
	errNoSuchConversation = i18n.Err("hub-deleted_sessions.unknown")
)

// Host is the narrow port the Swarm Board route needs from assistant.Service.
type Host interface {
	ValidConversationID(id string) bool
	HiddenFromExtension(ctx context.Context, id string) bool
	ResolveSwarmConversationMachine(ctx context.Context, id string) (machineID string, ok bool, err error)
	ReadSwarmBoard(ctx context.Context, machineID string, req proto.SwarmRequest) (proto.SwarmBoard, error)
	WriteSwarmJSON(ctx context.Context, w http.ResponseWriter, id string, value any)
}

func isRestrictedRole(r *http.Request) bool {
	role := r.Header.Get(assistantwire.RoleHeader)
	return role == "extension" || role == "readonly" || role == "scoped"
}

func isUnsupportedMethod(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return strings.HasPrefix(re.Message, "unknown method") || re.Code == "unknown_method" || re.Code == CodeUnsupported
	}
	return strings.HasPrefix(err.Error(), "unknown method")
}

func isInvalidRequest(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == "invalid_request"
}

func writeCallErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrConversationDeleted):
		apierr.WriteCode(w, http.StatusGone, "conversation_deleted", i18n.Err("assistant-conversation_delete.deleted"))
	case isUnsupportedMethod(err):
		apierr.WriteCode(w, http.StatusNotImplemented, CodeUnsupported, ErrUnsupported)
	case isInvalidRequest(err):
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		apierr.Call(w, err)
	}
}

// RegisterRoutes mounts GET /api/v1/assistant/conversations/{id}/swarm on the assistant mux.
func RegisterRoutes(handle func(string, http.HandlerFunc), host Host) {
	handle(assistantwire.RouteConversationSwarm, func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !host.ValidConversationID(id) {
			apierr.Write(w, http.StatusBadRequest, errors.New("invalid conversation id"))
			return
		}
		q, err := proto.ParseSwarmQuery(r.URL.Query())
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		ctx := r.Context()
		if isRestrictedRole(r) && host.HiddenFromExtension(ctx, id) {
			apierr.Write(w, http.StatusNotFound, errNoSuchConversation)
			return
		}
		machineID, ok, err := host.ResolveSwarmConversationMachine(ctx, id)
		if err != nil {
			writeCallErr(w, err)
			return
		}
		if !ok || machineID == "" {
			apierr.Write(w, http.StatusNotFound, errNoSuchConversation)
			return
		}
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		board, err := host.ReadSwarmBoard(callCtx, machineID, proto.SwarmRequest{SessionID: wireids.SessionID(id), SwarmQuery: q})
		if err != nil {
			writeCallErr(w, err)
			return
		}
		board.StampMachine(machineID, id)
		w.Header().Set("Cache-Control", "no-store")
		host.WriteSwarmJSON(ctx, w, id, board)
	})
}

// RewriteLogicalBoard stamps the active execution machine onto worker sub-sessions while keeping
// the public logical root identity on the board and coordinator member (never leaking private
// segment session IDs to clients).
func RewriteLogicalBoard(raw json.RawMessage, rootMachineID, rootSessionID, activeMachineID, activeSessionID string) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var board proto.SwarmBoard
	if err := json.Unmarshal(raw, &board); err != nil {
		return raw
	}
	if activeMachineID != "" {
		board.MachineID = wireids.MachineID(activeMachineID)
	} else if board.MachineID == "" {
		board.MachineID = wireids.MachineID(rootMachineID)
	}
	if rootSessionID != "" {
		board.SessionID = wireids.SessionID(rootSessionID)
	}
	activeSID := wireids.SessionID(activeSessionID)
	for i := range board.Members {
		sid := board.Members[i].SessionID
		if sid == "" {
			continue
		}
		if activeSID != "" && sid == activeSID {
			if rootSessionID != "" {
				board.Members[i].SessionID = wireids.SessionID(rootSessionID)
			}
			if rootMachineID != "" {
				board.Members[i].MachineID = wireids.MachineID(rootMachineID)
			}
			continue
		}
		if board.Members[i].MachineID == "" && activeMachineID != "" {
			board.Members[i].MachineID = wireids.MachineID(activeMachineID)
		}
	}
	board.StampMachine(string(board.MachineID), string(board.SessionID))
	out, err := json.Marshal(board)
	if err != nil {
		return raw
	}
	return out
}
