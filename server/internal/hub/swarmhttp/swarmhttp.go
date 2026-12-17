// Package swarmhttp serves the Hub's read-only Coding Agent Swarm Board endpoint.
// It validates query parameters, calls the node's session.swarm RPC, maps unsupported
// legacy nodes to HTTP 501, and stamps machine/session identifiers for deep-linking.
//
//persona:layer library
package swarmhttp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// CodeUnsupported is returned with HTTP 501 when an older node does not implement session.swarm.
	CodeUnsupported = "unsupported"
	callTimeout     = 30 * time.Second
)

// ErrUnsupported is the error message returned with HTTP 501 when a node lacks session.swarm.
var ErrUnsupported = errors.New("swarm board is not supported by this node")

// CallFunc matches Machine.call on the Hub.
type CallFunc func(ctx context.Context, method string, params, out any) error

// IsUnsupportedMethod reports whether err indicates the node does not recognize session.swarm.
func IsUnsupportedMethod(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return strings.HasPrefix(re.Message, "unknown method") || re.Code == "unknown_method" || re.Code == CodeUnsupported
	}
	return strings.HasPrefix(err.Error(), "unknown method")
}

// IsInvalidRequest reports whether the node rejected the request parameters as invalid.
func IsInvalidRequest(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == "invalid_request"
}

// ValidSessionID performs basic syntax validation on a path session ID before calling the node.
func ValidSessionID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	return !strings.ContainsAny(id, "/\\\x00 \t\r\n")
}

// Serve handles GET /api/v1/sessions/{mid}/{sid}/swarm after Hub auth, extension/space
// visibility, and machine/deletion guards have already run.
func Serve(w http.ResponseWriter, r *http.Request, machineID, sessionID string, call CallFunc, onErr func(http.ResponseWriter, *http.Request, error)) {
	if !ValidSessionID(sessionID) {
		apierr.Write(w, http.StatusBadRequest, errors.New("invalid session id"))
		return
	}
	q, err := proto.ParseSwarmQuery(r.URL.Query())
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()
	var board proto.SwarmBoard
	req := proto.SwarmRequest{SessionID: wireids.SessionID(sessionID), SwarmQuery: q}
	if err := call(ctx, proto.MethodSessionSwarm, req, &board); err != nil {
		if IsUnsupportedMethod(err) {
			apierr.WriteCode(w, http.StatusNotImplemented, CodeUnsupported, ErrUnsupported)
			return
		}
		if IsInvalidRequest(err) {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		onErr(w, r, err)
		return
	}
	board.StampMachine(machineID, sessionID)
	w.Header().Set("Cache-Control", "no-store")
	apierr.WriteJSON(w, board)
}
