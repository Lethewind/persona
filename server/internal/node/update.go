package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
)

// SetUpdater is used by the resident's Node factory, never by a stdio node.
func (n *Node) SetUpdater(updater *nodeupdate.Manager) { n.updater = updater }

func (n *Node) handleUpdate(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == nodeproto.MethodUpdateCheckIdle {
		return n.switching.Check(ctx, params, n.uid, n.verifySwitchIdle)
	}
	if method == nodeproto.MethodUpdateTriggerBundle {
		return n.handleTriggerBundleUpdate(ctx, params)
	}
	if ok, reason := n.updater.Capability(); !ok {
		return nil, fmt.Errorf("node update unavailable: %s", reason)
	}
	switch method {
	case "node.update.begin":
		var p proto.NodeUpdateBeginParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return n.updater.Begin(p)
	case "node.update.chunk":
		// Bound the base64 payload before decoding an untrusted allocation.
		if len(params) > 2*nodeupdate.MaxChunk+1024 {
			return nil, fmt.Errorf("node chunk exceeds limit")
		}
		var p proto.NodeUpdateChunkParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return n.updater.Chunk(p)
	case "node.update.commit":
		var p proto.NodeUpdateCommitParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if p.HandoffGraceSeconds != nil && (*p.HandoffGraceSeconds < 0 || *p.HandoffGraceSeconds > proto.MaxNodeUpdateHandoffGraceSeconds) {
			return nil, fmt.Errorf("handoff_grace_seconds must be between 0 and %d", proto.MaxNodeUpdateHandoffGraceSeconds)
		}
		// Every session is held by a detached session host and handed over at the exit, so the commit never waits for
		// busy conversations or refuses with node_update_busy. The runner inventory transaction still binds the update
		// to its conversations for node.update.confirm accounting (runnerHandoverConfirmable).
		hot := n.announcesHotUpdate()
		result, err := n.updater.Commit(ctx, p.ID, nil)
		if err == nil && hot {
			if err := recordHotCommit(n.dir, p.ID, n.updater.PendingTarget(p.ID), n.Version); err != nil {
				n.logf("node update: runner inventory for %s: %v", p.ID, err)
			}
		}
		if err == nil && p.HandoffGraceSeconds != nil {
			n.reload.SetGrace(time.Duration(*p.HandoffGraceSeconds) * time.Second)
		}
		return result, err
	case "node.update.abort":
		var p proto.NodeUpdateAbortParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, n.updater.Abort(p.ID)
	case "node.update.confirm":
		var p proto.NodeUpdateConfirmParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		// A hot update is confirmed only once every runner it counted is accounted for (runner_handover.go).
		if err := runnerHandoverConfirmable(p.Version); err != nil {
			return nil, err
		}
		if err := n.updater.Confirm(p.Version); err != nil {
			return nil, err
		}
		runnerHandoverConfirmed(p.Version)
		return map[string]bool{"ok": true}, nil
	default:
		return nil, fmt.Errorf("unknown node update method %q", method)
	}
}

// updateResponseWritten is the node connection's rpc.Peer.LineWritten when it can update itself: told of each line once
// all of it is written, it observes the accepted commit's answer reaching the transport, rather than guessing a delay or
// restarting from inside a request handler.
func updateResponseWritten(responseWritten func(string)) func([]byte) {
	return func(b []byte) {
		if !bytes.Contains(b, []byte(`"accepted":true`)) {
			return
		}
		var response struct {
			ID     string                       `json:"id"`
			Result proto.NodeUpdateCommitResult `json:"result"`
			Error  json.RawMessage              `json:"error"`
		}
		if json.Unmarshal(b, &response) == nil && response.ID != "" && len(response.Error) == 0 && response.Result.Accepted {
			responseWritten(response.Result.ID)
		}
	}
}
