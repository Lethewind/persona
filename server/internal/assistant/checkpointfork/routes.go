package checkpointfork

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	forkBodyLimit    = maxPrompt + (8 << 10)
	resolveBodyLimit = 64 << 10
)

// Routes registers the checkpoint list, fork, resolve and fork-state routes on handle for host.
func Routes(handle func(string, http.HandlerFunc), host Host) {
	c := Shared(host)
	handle(assistantwire.RouteSessionCheckpoints, c.checkpointsHandler)
	handle(assistantwire.RouteSessionCheckpointFork, c.forkHandler)
	handle(assistantwire.RouteSessionCheckpointForkResolve, c.resolveHandler)
	handle(assistantwire.RouteSessionCheckpointForkRead, c.readForkHandler)
}

func (c *Component) checkpointsHandler(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot list checkpoints"))
		return
	}
	mid, sid := strings.TrimSpace(r.PathValue("mid")), strings.TrimSpace(r.PathValue("sid"))
	if mid == "" || sid == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("machine_id and session_id are required"))
		return
	}
	mid = c.canonicalMachine(mid)
	var out assistantwire.CheckpointsResponse
	if err := c.host.Call(r.Context(), mid, assistantwire.DeviceCheckpointList,
		assistantwire.CheckpointListRequest{SessionID: assistantwire.CheckpointForkSessionID(sid)}, &out); err != nil {
		// A folder outside Git, gone or unknown has no checkpoints, which is no failure (#35821, #36558). Any other
		// refusal keeps its code: a Git command that could not read them is a 409 checkpoints_unreadable.
		if re, ok := errors.AsType[*rpc.Error](err); !ok || (re.Code != proto.CodeNotGit && re.Code != proto.CodeNoFolder) {
			apierr.Call(w, err)
			return
		}
		out = assistantwire.CheckpointsResponse{}
	}
	if out.Checkpoints == nil {
		out.Checkpoints = []assistantwire.CheckpointTurn{}
	}
	apierr.WriteJSON(w, out)
}

func (c *Component) forkHandler(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot fork a checkpoint"))
		return
	}
	var in assistantwire.CheckpointForkRequest
	if err := decodeJSON(w, r, &in, forkBodyLimit, true); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	out, err := c.Fork(r.Context(), r.PathValue("mid"), r.PathValue("sid"), in)
	if err != nil {
		writeError(w, err)
		return
	}
	apierr.WriteJSON(w, out)
}

func (c *Component) resolveHandler(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot resolve a fork candidate"))
		return
	}
	var in assistantwire.CheckpointForkResolveRequest
	if err := decodeJSON(w, r, &in, resolveBodyLimit, false); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	out, err := c.Resolve(r.Context(), r.PathValue("mid"), r.PathValue("sid"), in)
	if err != nil {
		writeError(w, err)
		return
	}
	apierr.WriteJSON(w, out)
}

func (c *Component) readForkHandler(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot read a fork candidate"))
		return
	}
	if rewind, _ := c.host.LabsOn(r.Context()); !rewind {
		apierr.WriteCode(w, http.StatusConflict, "workspace_checkpoint_rewind_off", errors.New("workspace checkpoint rewind is off"))
		return
	}
	rec, err := c.GetForSession(r.Context(), r.PathValue("mid"), r.PathValue("sid"))
	if err != nil {
		writeError(w, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.CheckpointForkStateResponse{Fork: rec})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64, allowEmpty bool) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if errors.Is(err, io.EOF) && allowEmpty {
		return nil
	}
	if err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("expected one JSON object")
	}
	return nil
}
