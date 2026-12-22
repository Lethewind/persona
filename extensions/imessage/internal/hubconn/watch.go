package hubconn

// watch.go is the package's port of the built-in Remote.Watch/look loop
// (server/internal/modules/imessage/persona.go at the commit pinned in ../../port.json, S=7f4f1e1a3b): every
// watch interval it lists the newest conversations with contacts, keeps the Inbox things from them and reports
// the same connector.changed scopes the built-in reported — "chats" when the newest conversation moved (the hub's
// manager kicks the knowledge-base archive sync, which calls connector.archive.changes) and "inbox" when the kept
// things changed (the hub collects connector.inbox.collect). The events go out through the SDK's
// connector.changed notification (Config.Changed → ext.Hub.ConnectorChanged).
//
// The package has no local Hand-to-Persona switch: the host gate answers ErrNotHanded on content reads while the
// switch is off. A not_handed look clears the Inbox memory (inbox.go) and the loop waits the five-minute backoff
// instead of the normal two-minute poll; the refusal is swallowed exactly as the built-in swallowed a failed look
// (Remote.look returned on rows error without logging), so the loop logs nothing and keeps running.

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// How often Watch looks at the Mac for new messages (the built-in watchPoll), and the longer interval after the
// host's not_handed gate says Hand to Persona is off (the E3 slice's backoff). Both are vars so tests shorten them
// without touching production timing, as status.go does for checkOK/checkRetry.
var (
	watchPoll    = 2 * time.Minute
	watchBackoff = 5 * time.Minute
)

// Watch runs the periodic Inbox look until ctx ends. It mirrors Remote.Watch's guard (a look only while the
// connector status is ok — connector.list is ungated and reflects the Mac reader) and its interval wait. Unlike
// the built-in it has no local AI atomic: the not_handed read result is the off signal and selects watchBackoff.
func (c *Conn) Watch(ctx context.Context) {
	wait := watchPoll
	for {
		if c.Status(ctx).State == StateOK {
			if c.look(ctx, c.emitScope) {
				wait = watchBackoff
			} else {
				wait = watchPoll
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// emitScope delivers one changed scope to the hub event sink. A missing sink (unit tests driving Watch without
// Config.Changed) is a no-op; a notify failure means the hub peer is gone and the process is shutting down, so
// it is ignored — the loop must never log or die on an event send.
func (c *Conn) emitScope(scope string) {
	if c.changed != nil {
		_ = c.changed(scope)
	}
}

// look runs one inbox pass and emits the scopes exactly when Remote.look did. It returns true when the pass failed
// because the host gate refused a content read with ErrNotHanded (the Watch loop backs off); every other failure
// (offline, permission, …) returns false so the normal poll interval stays.
func (c *Conn) look(ctx context.Context, changed func(scope string)) bool {
	things, newest, err := c.rows(ctx)
	if err != nil {
		if errors.Is(err, ErrNotHanded) {
			// The host gate closed Hand to Persona: clear the Inbox memory exactly as Remote.SetAI(false) did.
			c.setHandedOff()
			return true
		}
		return false
	}
	c.inboxMu.Lock()
	moved := !newest.Equal(c.newest)
	same := slices.EqualFunc(things, c.things, func(a, b wire.ConnectorInboxThing) bool {
		return a.Thread == b.Thread && a.Last == b.Last && a.Read == b.Read && a.Done == b.Done
	})
	c.newest = newest
	c.things = things
	c.inboxMu.Unlock()
	if moved {
		changed(wire.ConnectorScopeChats)
	}
	if !same {
		changed(wire.ConnectorScopeInbox)
	}
	return false
}
