package modapi

import (
	"context"
	"fmt"
)

// personalTodoExtensionScopeKey marks a PersonalTodoPort call made on behalf of an extension
// token. The hub has already authenticated the token and checked todos.read, and the module route
// sets the marker from the canonical X-Persona-Role header when its value is the extension role.
// The key is unexported so only this contract package sets and reads it.
type personalTodoExtensionScopeKey struct{}

// WithPersonalTodoExtensionScope marks ctx as an extension-scoped read of the personal to-dos.
// The core port applies the same "Never shown to extensions" hide-space filter as GET /api/v1/todos.
func WithPersonalTodoExtensionScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, personalTodoExtensionScopeKey{}, true)
}

// PersonalTodoExtensionScope reports whether ctx carries the extension visibility scope. A false
// result means an owner/full-role or in-process call, which sees every personal to-do unchanged.
func PersonalTodoExtensionScope(ctx context.Context) bool {
	scoped, _ := ctx.Value(personalTodoExtensionScopeKey{}).(bool)
	return scoped
}

// PersonalTodoIDs returns the stable ledger ids of items in order, for verdict reads and linked-task lookups.
func PersonalTodoIDs(items []PersonalTodo) []string {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = string(item.ID)
	}
	return ids
}

// PersonalTodoHandoffRef is the precise identity of one hand-off destination: a session on one computer. A bare
// session id is not unique across machines, so the machine half is part of the type rather than a concatenated string
// a caller could confuse with a bare id. The value is comparable and keys maps; the zero value names no ref.
type PersonalTodoHandoffRef struct {
	machine string
	session string
}

// NewPersonalTodoHandoffRef builds a ref from both identity halves. It returns false when either half is empty; such a
// receipt cannot be proven visible and is removed fail-closed.
func NewPersonalTodoHandoffRef(machineID, sessionID string) (PersonalTodoHandoffRef, bool) {
	if machineID == "" || sessionID == "" {
		return PersonalTodoHandoffRef{}, false
	}
	return PersonalTodoHandoffRef{machine: machineID, session: sessionID}, true
}

// MachineID is the computer the destination session runs on.
func (r PersonalTodoHandoffRef) MachineID() string { return r.machine }

// SessionID is the destination session on that computer.
func (r PersonalTodoHandoffRef) SessionID() string { return r.session }

// String is the machine/session composite the core's conversation-space engine keys. It is the only place the two
// halves are joined; callers outside the core boundary keep the typed value.
func (r PersonalTodoHandoffRef) String() string { return r.machine + "/" + r.session }

// PersonalTodoVisibility is the HideFromExtensions verdict the canonical to-do ledger told for one
// personal item. The core adapts its own closed verdict set to this type through an explicit switch;
// no numeric order is shared across packages.
type PersonalTodoVisibility uint8

const (
	// PersonalTodoShown: nothing of the item's history is in a space hidden from extensions.
	PersonalTodoShown PersonalTodoVisibility = iota
	// PersonalTodoUntold: the verdict cannot be told yet (an unlisted conversation or run). The
	// item is not exposed and the read fails closed rather than guessing.
	PersonalTodoUntold
	// PersonalTodoHidden: the item's history holds, or may hold, a hidden space's words. It is
	// omitted from the extension's collection.
	PersonalTodoHidden
)

// FilterPersonalTodosForExtension applies extension visibility verdicts to a List result. Verdicts
// are keyed by the item's string id as explicit PersonalTodoVisibility values. It keeps only
// deterministically Shown items and omits Hidden ones. A store-wide verdict error (storeErr, for
// example the store cannot read FeedConversations), an Untold verdict, an unknown verdict, or an
// item with no verdict fails closed with ErrPersonalTodoUnavailable, so the route answers 503.
//
// ScheduleOnly rows are discarded by the list projection and never exposed to extensions, so they
// are skipped here without requiring a verdict: one that could not be told must not turn the whole
// collection into a 503 for a row the caller never receives.
//
// The personal-todos collection has no partial marker, unlike GET /api/v1/todos (which returns
// partial=true and leaves untold rows out so a mirror keeps its copy). Silently dropping an
// undecidable item here could let an extension mirror mistake the gap for a deletion, so the whole
// read fails closed and is retried once the verdict can be told.
func FilterPersonalTodosForExtension(items []PersonalTodo, verdicts map[string]PersonalTodoVisibility, storeErr error) ([]PersonalTodo, error) {
	if storeErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrPersonalTodoUnavailable, storeErr)
	}
	out := make([]PersonalTodo, 0, len(items))
	for _, item := range items {
		if item.ScheduleOnly {
			continue
		}
		verdict, decided := verdicts[string(item.ID)]
		if !decided {
			return nil, ErrPersonalTodoUnavailable
		}
		switch verdict {
		case PersonalTodoShown:
			out = append(out, item)
		case PersonalTodoHidden:
			// Omitted from the extension's collection.
		default:
			// PersonalTodoUntold or an unknown verdict: fail closed.
			return nil, ErrPersonalTodoUnavailable
		}
	}
	return out, nil
}

// FilterLinkedTasksForExtension applies the same verdict boundary to the Core tasks linked to
// personal to-dos. Hidden linked tasks are omitted individually (their parent is already shown);
// an Untold, unknown or missing verdict, or a verdict-store error, fails the whole read closed
// with ErrPersonalTodoUnavailable because a linked task's id/title/phase are the same kind of
// hidden-space disclosure as the parent's.
func FilterLinkedTasksForExtension(tasks []PersonalTodoLinkedTask, verdicts map[string]PersonalTodoVisibility, storeErr error) ([]PersonalTodoLinkedTask, error) {
	if storeErr != nil {
		return nil, fmt.Errorf("%w: %w", ErrPersonalTodoUnavailable, storeErr)
	}
	out := make([]PersonalTodoLinkedTask, 0, len(tasks))
	for _, task := range tasks {
		verdict, decided := verdicts[string(task.ID)]
		if !decided {
			return nil, ErrPersonalTodoUnavailable
		}
		switch verdict {
		case PersonalTodoShown:
			out = append(out, task)
		case PersonalTodoHidden:
			// Omitted with the parent's other hidden associations.
		default:
			return nil, ErrPersonalTodoUnavailable
		}
	}
	return out, nil
}

// FilterPersonalTodoHandoffs keeps only hand-off receipts whose destination was positively told as
// outside a space hidden from extensions. visible is keyed by PersonalTodoHandoffRef and contains
// exactly the refs the core could prove visible; a hidden destination, a destination whose space
// cannot be told, or one with no machine/session ref is removed fail-closed. Handoff receipts carry
// the target conversation's machine id, session id and title, so nothing of an unproven target may
// reach an extension. The owner/full-role path does not call this filter.
func FilterPersonalTodoHandoffs(handoffs []PersonalTodoHandoff, visible map[PersonalTodoHandoffRef]bool) []PersonalTodoHandoff {
	if len(handoffs) == 0 {
		return handoffs
	}
	out := make([]PersonalTodoHandoff, 0, len(handoffs))
	for _, handoff := range handoffs {
		// A session id is only unique on one computer, so the proof key is the typed machine/session
		// composite; a receipt missing either half cannot be proven and is removed fail-closed.
		if ref, ok := NewPersonalTodoHandoffRef(handoff.MachineID, handoff.SessionID); ok && visible[ref] {
			out = append(out, handoff)
		}
	}
	return out
}

// FilterExtensionList applies the whole extension visibility boundary to a projected List after
// linked tasks were attached: parent items first (ScheduleOnly rows skipped), then the linked
// tasks of survivors under the same verdict map, then hand-off receipts against the conversation
// block map. verdicts is the assistant boundary's explicit mapping of the ledger's closed verdict
// set and blocked is the conversation-space engine's hidden/undecidable session map. An untold,
// unknown or missing verdict, or a verdict-store error, fails the read closed with
// ErrPersonalTodoUnavailable; hidden associations and unproven hand-off targets are dropped.
func FilterExtensionList(items []PersonalTodo, verdicts map[string]PersonalTodoVisibility, storeErr error, blocked map[PersonalTodoHandoffRef]bool) ([]PersonalTodo, error) {
	items, err := FilterPersonalTodosForExtension(items, verdicts, storeErr)
	if err != nil {
		return nil, err
	}
	for i := range items {
		linked, err := FilterLinkedTasksForExtension(items[i].LinkedTasks, verdicts, storeErr)
		if err != nil {
			return nil, err
		}
		items[i].LinkedTasks = linked
	}
	refs := VisiblePersonalTodoHandoffRefs(items, blocked)
	for i := range items {
		items[i].Handoffs = FilterPersonalTodoHandoffs(items[i].Handoffs, refs)
	}
	return items, nil
}

// PersonalTodoLinkedTaskIDSet flattens the linked-task ids returned by the store into the set the
// Core task read model is queried with.
func PersonalTodoLinkedTaskIDSet(links map[string][]string) map[string]bool {
	ids := make(map[string]bool)
	for _, linked := range links {
		for _, id := range linked {
			ids[id] = true
		}
	}
	return ids
}

// PersonalTodoVerdictIDs returns the ids one extension verdict read must decide: every non-ScheduleOnly
// parent item plus every linked Core task projected onto the items. ScheduleOnly parents are discarded
// by the list route and never exposed, so they need no verdict (an undecidable one must not 503 the list).
func PersonalTodoVerdictIDs(items []PersonalTodo) []string {
	seen := map[string]bool{}
	ids := make([]string, 0, len(items)*2)
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, item := range items {
		if item.ScheduleOnly {
			continue
		}
		add(string(item.ID))
		for _, task := range item.LinkedTasks {
			add(string(task.ID))
		}
	}
	return ids
}

// PersonalTodoHandoffRefs returns the distinct machine/session refs of the items' hand-off destinations, the precise
// identity the core classifies with its conversation-space engine. A bare session id is not unique across computers,
// so the machine half is mandatory and the result is the typed PersonalTodoHandoffRef.
func PersonalTodoHandoffRefs(items []PersonalTodo) []PersonalTodoHandoffRef {
	seen := map[PersonalTodoHandoffRef]bool{}
	var out []PersonalTodoHandoffRef
	for _, item := range items {
		for _, h := range item.Handoffs {
			ref, ok := NewPersonalTodoHandoffRef(h.MachineID, h.SessionID)
			if ok && !seen[ref] {
				seen[ref] = true
				out = append(out, ref)
			}
		}
	}
	return out
}

// PersonalTodoHandoffKeys renders refs as the engine's "machine/session" composite keys, in order.
func PersonalTodoHandoffKeys(refs []PersonalTodoHandoffRef) []string {
	keys := make([]string, len(refs))
	for i, ref := range refs {
		keys[i] = ref.String()
	}
	return keys
}

// HandoffBlockedRefs adapts the engine's composite-string verdict map to the typed ref set. The engine keys each ref
// by PersonalTodoHandoffRef.String; presence (true hidden, false untold) blocks, so only matching keys are carried.
func HandoffBlockedRefs(refs []PersonalTodoHandoffRef, unshown map[string]bool) map[PersonalTodoHandoffRef]bool {
	out := make(map[PersonalTodoHandoffRef]bool, len(unshown))
	for _, ref := range refs {
		if hidden, ok := unshown[ref.String()]; ok {
			out[ref] = hidden
		}
	}
	return out
}

// PersonalTodoHandoffBlocked resolves an extension list's typed refs through the engine's composite-key verdict.
func PersonalTodoHandoffBlocked(ctx context.Context, items []PersonalTodo, unshown func(context.Context, []string) map[string]bool) map[PersonalTodoHandoffRef]bool {
	refs := PersonalTodoHandoffRefs(items)
	return HandoffBlockedRefs(refs, unshown(ctx, PersonalTodoHandoffKeys(refs)))
}

// VisiblePersonalTodoHandoffRefs builds the machine/session ref set that is positively visible from the core's
// conversation-space verdict map, itself keyed by the same typed ref. The map keys every ref the engine could not
// prove visible: a known-hidden space carries true and an unknowable space carries false. Either way the key's
// presence blocks the receipt (the bool value is the hidden/untold distinction only); only a ref absent from the map
// is proven outside a hidden space and is kept. A receipt without both identity halves is never proven and is omitted.
func VisiblePersonalTodoHandoffRefs(items []PersonalTodo, unshown map[PersonalTodoHandoffRef]bool) map[PersonalTodoHandoffRef]bool {
	visible := map[PersonalTodoHandoffRef]bool{}
	for _, item := range items {
		for _, h := range item.Handoffs {
			ref, ok := NewPersonalTodoHandoffRef(h.MachineID, h.SessionID)
			if !ok {
				continue
			}
			if _, blocked := unshown[ref]; !blocked {
				visible[ref] = true
			}
		}
	}
	return visible
}
