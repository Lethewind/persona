// Package hubconn is the hub side of the official imessage package (nwverse/persona#16271, slice T16271-E2): the
// connector-protocol program the hub starts with no argument. It keeps the built-in Remote's status vocabulary and
// Chinese words (ported from persona server/internal/modules/imessage/remote.go at the commit pinned in
// ../../port.json), asks the picked Mac's reader only through the hub's nodes.call with connector.list, resolves the
// Mac's display name from the hub's machines API, and runs the same 5-minute / 1-minute check loop.
//
// This slice implements connector.status and connector.machines.online. The content methods (chats, older, changes,
// search), the Inbox/archive/events consumers and the tools/catalog answers arrive in E3 and E4; every other
// connector method is unknown_method until then, exactly as the slice plan says.
package hubconn

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/ext"
)

// Why the Mac could not be asked, after mapping the hub's nodes.call error codes back to the same sentinels the
// built-in manager's imessageCall produced (persona server/internal/extmgr/imessage.go at S). ErrNoPermission and
// ErrNoChat are the reader contract's own sentinels from internal/imessagewire, so the hub and the ported reader
// share one identity.
var (
	// ErrOffline: the picked Mac's node connection is down (nodes.call code "offline").
	ErrOffline = errors.New("the Mac is offline")
	// ErrNodeTooOld: the Mac's node does not know the connector call (code unknown_method, or a node error whose
	// message starts "unknown method"); the built-in maps both to the "update personad" state.
	ErrNodeTooOld = errors.New("the Mac's personad is too old")
	// ErrNotHanded: the host's Hand-to-Persona gate withholds content reads. Status reads are not content reads and
	// connector.list is never gated, so a status check must leave the last status untouched when this comes back.
	ErrNotHanded = errors.New("Hand to Persona is not on")
	// ErrReaderNotRunning: the imessage reader program is not answering on the Mac (node code "not_running").
	ErrReaderNotRunning = errors.New("the Messages reader program is not running on the Mac")
	// ErrNotSwitchedOn: the hub refuses the nodes.call because the connector is not set up / switched on for that
	// machine (code permission_denied). The package shows the same pick-a-Mac setup state as no Mac.
	ErrNotSwitchedOn = errors.New("the Messages connector is not switched on for this Mac")
)

// NodeCaller asks a method of the imessage program on one Mac through the hub's nodes.call: machine is the hub's
// machine id, method the connector-protocol name ("connector.list"), params the call parameters and out the decoded
// result. Tests inject a fake; production uses HubNodeCaller.
type NodeCaller func(ctx context.Context, machine, method string, params, out any) error

// HubNodeCaller is the production NodeCaller over the extension protocol's hub handle: the same call shape
// extensions/onepassword uses for its computer program, then the wire-code mapping the built-in manager applied to
// the node's errors.
func HubNodeCaller(hub *ext.Hub) NodeCaller {
	return func(ctx context.Context, machine, method string, params, out any) error {
		err := hub.Call(ctx, "nodes.call", map[string]any{
			"machine": machine,
			"method":  method,
			"params":  params,
		}, out)
		return MapNodeError(err)
	}
}

// MapNodeError maps a nodes.call failure (an *ext.Error carrying the hub's or the node's wire code, or a plain
// transport error) to the sentinel errors Status.explain classifies. The code table is the one the E2 slice spec
// fixes; the "unknown method" message prefix is the compatibility path for an older node whose error carries no
// code, as in the built-in imessageCall. Unknown errors are wrapped without adding words, so the status sentence
// keeps the underlying message (the parity golden's plain failure).
func MapNodeError(err error) error {
	if err == nil {
		return nil
	}
	var coded *ext.Error
	if errors.As(err, &coded) {
		switch coded.Code {
		case "offline":
			return ErrOffline
		case "unknown_method":
			return ErrNodeTooOld
		case "no_permission":
			return imessagewire.ErrNoPermission
		case "no_chat":
			return imessagewire.ErrNoChat
		case "not_handed":
			return ErrNotHanded
		case "not_running":
			return ErrReaderNotRunning
		case "permission_denied":
			return ErrNotSwitchedOn
		}
		if strings.HasPrefix(coded.Message, "unknown method") {
			return ErrNodeTooOld
		}
	}
	return fmt.Errorf("%w", err)
}
