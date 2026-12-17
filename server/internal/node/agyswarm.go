package node

import (
	"context"
	"encoding/json"
	"os"

	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const agySwarmMembersPath = ".system_generated/swarm/members.json"

type agySwarmWorker = proto.SwarmWorker

func (h *runtimeConn) agyDataDir() string {
	if h == nil {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.daemon != "" || h.hello.Caps.RemoteAgent {
		return ""
	}
	return agyswarm.CleanDataDir(h.hello.DataDir)
}

func (n *Node) agyRuntimeConversation(h *runtimeConn, sessionID string) (conv, prefix string, ok bool) {
	if h == nil || h.isDaemon() || h.remoteAgent() {
		return "", "", false
	}
	h.mu.Lock()
	mapped := h.agyConversations[sessionID]
	h.mu.Unlock()
	if mapped != "" && validID(mapped) {
		return mapped, "", true
	}
	if h.agent() != agyAgent && !h.agyCompanion() {
		return "", "", false
	}
	return agyswarm.ExtractConversationID(sessionID, h.id())
}

func (n *Node) agyAnyConversationID(id string) (string, bool) {
	if conv, ok := agyConversationID(id); ok {
		return conv, true
	}
	if h := n.runtimes.ownerOf(id); h != nil {
		if conv, _, ok := n.agyRuntimeConversation(h, id); ok {
			return conv, true
		}
	}
	if conv, _, ok := agyswarm.ExtractConversationID(id, ""); ok && agyHasConversation(n.agyRootFor(conv), conv) {
		return conv, true
	}
	return "", false
}

func (n *Node) agySwarmInfoFor(rootDir, conversation string) ([]agySwarmWorker, *proto.SwarmSummary) {
	return agyswarm.ReadInfo(func(conv string) (*os.Root, error) { return agyBrain(rootDir, conv) }, conversation)
}

func (n *Node) agySwarmWorkers(conversation string) []agySwarmWorker {
	return agyswarm.ReadWorkers(func(conv string) (*os.Root, error) { return agyBrain(n.agyRootFor(conv), conv) }, conversation)
}

func (n *Node) agySwarmBoardFor(h *runtimeConn, sessionID, conversation, prefix, rootDir string, q proto.SwarmQuery) proto.SwarmBoard {
	if prefix == "" && rootDir != "" {
		prefix = n.agyPrefixForRoot(rootDir)
	}
	var hasSession func(string) bool
	if h != nil {
		hasSession = func(id string) bool { _, ok := h.row(id); return ok }
	}
	return agyswarm.ReadBoard(func(conv string) (*os.Root, error) { return agyBrain(rootDir, conv) }, conversation, sessionID, q, func(workerConv string) string {
		return agyswarm.ResolveWorkerSession(conversation, sessionID, prefix, rootDir, workerConv, hasSession)
	})
}

func (n *Node) runtimeSessionSwarm(_ context.Context, h *runtimeConn, sessionID string, raw json.RawMessage) (proto.SwarmBoard, error) {
	q, err := agyswarm.ParseRPCQuery(raw)
	if err != nil {
		return proto.SwarmBoard{}, err
	}
	conv, prefix, ok := n.agyRuntimeConversation(h, sessionID)
	if !ok {
		return proto.EmptySwarmBoard(sessionID), nil
	}
	return n.agySwarmBoardFor(h, sessionID, conv, prefix, n.agyRootForRuntime(h, conv), q), nil
}

func (n *Node) sessionSwarm(_ context.Context, sessionID string, raw json.RawMessage) (proto.SwarmBoard, error) {
	q, err := agyswarm.ParseRPCQuery(raw)
	if err != nil {
		return proto.SwarmBoard{}, err
	}
	if a, ok := n.agent(sessionID); ok && a.Agent == agyAgent && a.PaneID != "" {
		conv := n.agyConversation(sessionID, a.PaneID)
		if conv == "" {
			return proto.EmptySwarmBoard(sessionID), nil
		}
		return n.agySwarmBoardFor(nil, sessionID, conv, "", n.agyRootFor(conv), q), nil
	}
	if conv, prefix, ok := agyswarm.ExtractConversationID(sessionID, ""); ok {
		if root := n.agyRootFor(conv); agyHasConversation(root, conv) {
			return n.agySwarmBoardFor(nil, sessionID, conv, prefix, root, q), nil
		}
	}
	if n.hasOwnSession(sessionID) || n.knownSession(sessionID) || n.isAssistantSession(sessionID) || n.startingSession(sessionID) {
		return proto.EmptySwarmBoard(sessionID), nil
	}
	return proto.SwarmBoard{}, &rpc.Error{Code: codeNotFound, Message: "session not found"}
}

func (n *Node) hasLocalAgyConversation(sessionID string) bool {
	conv, _, ok := agyswarm.ExtractConversationID(sessionID, "")
	return ok && agyHasConversation(n.agyRootFor(conv), conv)
}
