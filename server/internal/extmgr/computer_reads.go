package extmgr

// One computer_run reads the Mac several times before anything is done on it: which app a pid or window is, which apps
// are known, and protectedapps' check. Until this, each of those read the same list again, with the same arguments,
// and each read is a round trip to the Mac (list_windows {}, then list_apps {}, then list_windows {} and list_apps {}
// once more, for one step). screenReads lets the reads of one computer_run that are the same share one answer.
//
// What may be shared is narrow, on purpose:
//
//   - Only reads before something is done: one "epoch" is the time between two events that may change the screen, a
//     card the user answered and a step sent to the Mac. Each starts a new epoch, and an epoch's reads are its own
//     (protectedapps' "look again" after a card, and before each step of steps run one at a time, stay real reads).
//   - Only the same call: the key is the tool and its arguments, so a window list read for one app is not used for
//     another's, nor for all windows.
//   - Only what was read: a read that failed, or answered nothing, is not kept, and is asked again.
//
// The reads are for one computer_run: a screenReads is made at its start and is kept by no one after it.

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// screenReads is the screen as one computer_run read it, each read once an epoch.
type screenReads struct {
	h *Manager
	m *Machine
	// kept is what was read this epoch, by tool and arguments.
	kept map[string]*proto.ComputerResult
}

// newScreenReads is the reads of one computer_run's calls on m.
func newScreenReads(h *Manager, m *Machine) *screenReads {
	return &screenReads{h: h, m: m, kept: map[string]*proto.ComputerResult{}}
}

// callAs is computerCall under session (a Cua Driver session label) for a read of the screen (list_apps,
// list_windows), once more when the read is one made because the Mac may have changed: the answer of the same read
// this epoch when there was one, else Cua Driver's, kept (as what was read last) for the ones after it when it
// answered. Reads under another session label are not shared: what Cua Driver answers under one label is not
// assumed for another.
func (r *screenReads) callAs(ctx context.Context, session, conversation, tool string, args map[string]any, onceMore bool) (*proto.ComputerResult, error) {
	if tool != "list_apps" && tool != "list_windows" {
		return r.h.computerCall(ctx, r.m, session, conversation, tool, args) // not a read of the screen
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return r.h.computerCall(ctx, r.m, session, conversation, tool, args) // cannot be keyed: asked each time
	}
	key := session + "\x00" + conversation + "\x00" + tool + string(raw)
	if res, ok := r.kept[key]; ok && !onceMore {
		return res, nil
	}
	res, err := r.h.computerCall(ctx, r.m, session, conversation, tool, args)
	if err != nil || res == nil || len(res.Output) == 0 {
		return res, err // not kept: a read that failed is asked again next time
	}
	r.kept[key] = res
	return res, nil
}

// newEpoch forgets what was read: something may have changed on the screen since.
func (r *screenReads) newEpoch() {
	if r == nil {
		return
	}
	r.kept = map[string]*proto.ComputerResult{}
}

// readsKey has the screenReads of the computer_run ctx is in.
type readsKey struct{}

// with is ctx with r as its computer_run's reads.
func (r *screenReads) with(ctx context.Context) context.Context {
	return context.WithValue(ctx, readsKey{}, r)
}

// readScreen is Cua Driver's answer to one read of m's screen under session (a Cua Driver session label): the answer
// of the same read before it in this epoch when ctx is in a computer_run (computer_reads.go), else Cua Driver's own.
func (h *Manager) readScreen(ctx context.Context, m *Machine, session, conversation, tool string, args map[string]any) (*proto.ComputerResult, error) {
	if r, ok := ctx.Value(readsKey{}).(*screenReads); ok && r != nil && r.m == m {
		return r.callAs(ctx, session, conversation, tool, args, false)
	}
	return h.computerCall(ctx, m, session, conversation, tool, args)
}

// readScreenAgain is readScreen for a read made because the screen may have changed since the one before it (a pid
// the app list lacked, which app is frontmost): always Cua Driver's, never what was read before.
func (h *Manager) readScreenAgain(ctx context.Context, m *Machine, session, conversation, tool string, args map[string]any) (*proto.ComputerResult, error) {
	if r, ok := ctx.Value(readsKey{}).(*screenReads); ok && r != nil && r.m == m {
		return r.callAs(ctx, session, conversation, tool, args, true)
	}
	return h.computerCall(ctx, m, session, conversation, tool, args)
}
