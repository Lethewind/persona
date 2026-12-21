package node

import (
	"bufio"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/dialogwire"
)

// The Claude Code peer-inbox wire, socket dial and transcript confirmation
// core live in the execution-domain package agentexec/claude/peer. This file
// keeps the node call sites and white-box tests stable through thin aliases and
// wrappers; the node-specific owner-delivery and prompt-language context are
// resolved here.
type (
	claudePeer = peer.Peer
	peerVoice  = peer.Voice
	errPeer    = peer.SendError
)

const (
	peerProtocol      = peer.Protocol
	peerLineMax       = peer.LineMax
	peerKeyMax        = peer.KeyMax
	peerSender        = peer.Sender
	peerTag           = peer.Tag
	peerModeBypass    = peer.ModeBypass
	peerModePrompting = peer.ModePrompting

	peerNext = peer.Next
	peerNow  = peer.Now

	peerUnsupported = peer.CodeUnsupported
	peerUnreachable = peer.CodeUnreachable
	peerTooLong     = peer.CodeTooLong
	peerUnconfirmed = peer.CodeUnconfirmed
	peerHeld        = peer.CodeHeld
	peerCommand     = peer.CodeCommand

	peerNoInboxMsg     = peer.MsgNoInbox
	peerProtocolMsg    = peer.MsgProtocol
	peerPlatformMsg    = peer.MsgPlatform
	peerKeyMsg         = peer.MsgKey
	peerUnreachMsg     = peer.MsgUnreach
	peerTooLongMsg     = peer.MsgTooLong
	peerWriteBrokeMsg  = peer.MsgWriteBroke
	peerUnconfirmedMsg = peer.MsgUnconfirmed
	peerHeldMsg        = peer.MsgHeld
	peerCommandMsg     = peer.MsgCommand

	peerHeldNoticePrefix = peer.HeldNoticePrefix
	peerScanMax          = peer.ScanMax
	peerAuthRequired     = peer.AuthRequired
)

// peerConfirmWait is how long a send waits for the session to write that it took the message. It stays in node so
// the white-box fake-inbox tests can shorten it.
var peerConfirmWait = 6 * time.Second

func peerVoiceOf(ctx context.Context, exePaths ...string) peerVoice {
	if ownerDeliveryOf(ctx) != nil {
		return peer.NewVoice(true, "", "", "", "")
	}
	held := peer.RelayFromOf(ctx)
	return peer.NewVoice(false, held.From, peer.RelayMachineOf(ctx), held.FromSession, peer.QuotedExecutable(exePaths...))
}

func withRelayFrom(ctx context.Context, from dialogwire.HeldSend, machine string) context.Context {
	return peer.WithRelayFrom(ctx, from, machine)
}

func relayFromOf(ctx context.Context) dialogwire.HeldSend { return peer.RelayFromOf(ctx) }

// peerOf is c's inbox, ok false when its file names none.
func peerOf(c claudeProc) (claudePeer, bool) {
	return peer.NewPeer(c.pid, c.MessagingSocketPath, c.PeerProtocol, c.dir)
}

func peerSend(ctx context.Context, p claudePeer, sessionID, text string) error {
	return peer.Send(ctx, p, sessionID, text, agentPromptLanguage(ctx))
}

func peerSendAt(ctx context.Context, p claudePeer, sessionID, text, priority string) error {
	return peer.SendAt(ctx, p, sessionID, text, priority, agentPromptLanguage(ctx))
}

func peerMessage(sessionID, text string) ([]byte, error) {
	return peer.Message(sessionID, text)
}

func peerMessageAt(sessionID, text, priority, fromMode string) ([]byte, error) {
	return peer.MessageAt(sessionID, text, priority, fromMode)
}

func marshalNoEscape(v any) ([]byte, error) { return peer.MarshalNoEscape(v) }

var peerPipeRe = peer.PipeRe

func peerKeyName(pid int, socket string) string { return peer.KeyName(pid, socket) }

func peerToken(p claudePeer) (string, error) { return peer.Token(p) }

func peerReachable(p claudePeer) bool { return peer.Reachable(p) }

func peerTaken(ctx context.Context, find func() string, offset int64, text string, wait time.Duration) bool {
	return peer.Taken(ctx, find, offset, text, wait)
}

func peerNeedle(text string) string { return peer.Needle(text) }

func peerSeen(path string, offset int64, needle string) bool { return peer.Seen(path, offset, needle) }

func peerHeldSeen(path string, offset int64) bool { return peer.HeldSeen(path, offset) }

func peerHeldNotice(path string, offset int64) (dialogwire.HeldCause, bool) {
	return peer.HeldNotice(path, offset)
}

func peerLine(br *bufio.Reader) ([]byte, error) { return peer.Line(br) }

func peerPathUsable(socket string) bool { return peer.PathUsable(socket) }

func peerInboxExists(socket string) bool { return peer.InboxExists(socket) }
