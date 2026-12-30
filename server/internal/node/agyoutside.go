package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

// An agy in a terminal no engine runs (Warp, Terminal…) holds its conversation's presence lock, and no pane the node
// knows runs it (agypresence.go). Holder discovery, language-server selection, and TTL caching live in
// server/internal/node/agentexec/agy/agyinput/outside.go; this file adapts Node's process/listener hooks and RPC routing.

type agyOutsideCache = agyinput.OutsideCache

// Variables so tests can stand in for the process table, environments, and listeners.
var (
	agyServerToken = agyinput.ReadServerToken
	agyListProcs   = listProcs
	agyListeners   = agyProcListeners
)

func agyOutsidePorts() agyinput.OutsideHoldersPorts {
	return agyinput.OutsideHoldersPorts{
		Agent:   agyAgent,
		SelfPID: os.Getpid(),
		ListProcs: func(ctx context.Context) (map[int]agyinput.OutsideProc, error) {
			procs, err := agyListProcs(ctx)
			if err != nil {
				return nil, err
			}
			out := make(map[int]agyinput.OutsideProc, len(procs))
			for pid, p := range procs {
				out[pid] = agyinput.OutsideProc{PPID: p.ppid, Cmd: p.cmd}
			}
			return out, nil
		},
		ServerToken: agyServerToken,
		PresenceOf:  agyPresenceOf,
		BrainOpen:   func() (map[string][]int, bool) { return panebind.CachedBrainOpen(agyBrainOpen) },
	}
}

func agyOutsideHolders(ctx context.Context) map[string]agyinput.OutsideHolder {
	return agyinput.OutsideHolders(ctx, agyOutsidePorts())
}

// agyOutsideReachable says, for the session list, whether a message to conversation can go to the agy in a terminal
// that holds it (a scan at most agyinput.OutsideListTTL old; the send checks again).
func (n *Node) agyOutsideReachable(conversation string) bool {
	return n.agyOutside.Reachable(conversation, time.Now(), agyinput.OutsideListTTL, panebind.ProbeTimeout, agyOutsideHolders)
}

// agyOutsideLS is the language server of the agy in a terminal that holds conversation now, when it was started with a
// token of its own: the loopback address its own process serves it on, and that token.
func agyOutsideLS(ctx context.Context, conversation string) (agyLS, bool) {
	return agyinput.OutsideLS(ctx, conversation, agyOutsidePorts(), func(ctx context.Context, pid int) []agyinput.OutsideListener {
		raw := agyListeners(ctx, pid)
		out := make([]agyinput.OutsideListener, len(raw))
		for i, l := range raw {
			out[i] = agyinput.OutsideListener{PID: l.pid, Addr: l.addr, Port: l.port}
		}
		return out
	}, loopbackAddress, nil)
}

// agyOutsideCall sends a message to, or interrupts, a conversation an agy in a terminal no engine runs has open (above).
// Not handled when that agy has no token the node can read: the caller refuses as before. A held message the manager
// sends again (session.send_unseen) is answered as the companion's own rows answer it (runtimes_calls.go): delivered
// when its line is seen, else unconfirmed, for the person to decide; it never goes twice. Without a token it is refused
// as a first send is, with the way to make the terminal reachable.
func (n *Node) agyOutsideCall(ctx context.Context, method, id string, params json.RawMessage, msg paneMessage) (any, error, bool) {
	if method != "session.send" && method != proto.MethodSessionSendUnseen && method != "session.interrupt" && method != "session.modes" {
		return nil, nil, false
	}
	conversation, ok := agyConversationID(id)
	if !ok {
		return nil, nil, false
	}
	if method == "session.modes" { // reaches its language server but has no remote mode switch (#40108)
		ctx, cancel := context.WithTimeout(ctx, agyInputSendWait)
		defer cancel()
		if _, ok := agyOutsideHolders(ctx)[conversation]; !ok {
			return nil, nil, false
		}
		return nil, refusal(proto.CodeAgyModelInTerminal, i18n.T(i18n.Default, "rpc-errors.agy_model_in_terminal"), nil), true
	}
	if method == "session.send" {
		unlock := n.execution().Writes().Take(id)
		defer unlock()
	}
	ctx, cancel := context.WithTimeout(ctx, agyInputSendWait)
	defer cancel()
	ls, ok := agyOutsideLS(ctx, conversation)
	if !ok {
		return nil, nil, false
	}
	if n.agyCompanionDriving(conversation) { // as agyTerminalDirect: never into the companion's own turn
		return nil, refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered"), map[string]any{"reason": "agy_acp_active"}), true
	}
	if method == proto.MethodSessionSendUnseen {
		var opts sendOpts
		_ = json.Unmarshal(params, &opts)
		if n.checkEcho(ctx, id, opts.ClientMsgID).state == proto.EchoSeen {
			return map[string]any{"ok": true}, nil, true
		}
		return nil, echoUnconfirmed(), true
	}
	if method == "session.interrupt" {
		err := agyOutsideError(ls.CancelCascadeInvocation(ctx, conversation))
		return okResult(err), err, true
	}
	var opts sendOpts
	_ = json.Unmarshal(params, &opts)
	if err := opts.checkTerminalCompact(ctx); err != nil {
		return nil, err, true
	}
	send := func() error {
		text := msg.Text
		if len(msg.Images) > 0 {
			paths, err := n.saveImages(msg.Images)
			if err != nil {
				return err
			}
			text = n.attachSavedImages(text, paths, msg.Images)
		}
		// A terminal outside the companion only exposes cancel and send.
		if opts.Steer && !n.steerBlocked(id) {
			root := n.agyRootKnownFor(conversation)
			status, _, err := agySummaryStatusFn(ctx, root, conversation)
			if err == nil && (status == "CASCADE_RUN_STATUS_RUNNING" || status == "RUNNING") {
				err := interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
					return false, ls.CancelCascadeInvocation(ctx, conversation)
				}, func(ctx context.Context) bool {
					return agySummaryIdle(ctx, root, conversation)
				})
				if err != nil {
					return err
				}
			}
		}
		return agyOutsideError(ls.SendCascadeMessage(ctx, conversation, text))
	}
	after := echoAfter{seq: n.hubWatches().Cursor(id), in: transcriptindex.EchoInRuntime} // the companion's row shows agy's line
	if err := n.sendWithEcho(id, opts.ClientMsgID, msg.Text, len(msg.Images), after, msg.Source, nil, send); err != nil {
		return nil, err, true
	}
	n.notifySessionsSoon()
	return map[string]any{"ok": true}, nil, true
}

// agyOutsideError says a language server's failure as a send refusal: maybe delivered when the request went out and no
// answer came back, else not delivered.
func agyOutsideError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errAgyUnconfirmed):
		return uncertain(err)
	default:
		return refusal(notDelivered, i18n.T(i18n.Default, "rpc-errors.not_delivered"), map[string]any{"reason": err.Error()})
	}
}

// agyProcListeners are the TCP ports pid listens on.
func agyProcListeners(ctx context.Context, pid int) []listener {
	if runtime.GOOS == "linux" {
		return procfsListeners("/proc", []int{pid})
	}
	ls, _ := lsofListeners(ctx, []int{pid})
	return ls
}
