package inboxlink

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
)

// Forward is an item on its way to a task, as it was when it was picked.
type Forward struct {
	ref  ledger.Ref
	snap record.InboxItem
}

func (f Forward) Item() record.InboxItem { return f.snap }

// Forwards are the items pick accepts for a task: ones that may go to one, muted ones included, and that owner, the user, did
// not write. pick knows the tasks; it runs while the items are held.
func (l *Linker) Forwards(owner string, pick func(Subject) bool) (out []Forward) {
	l.book.Step(func(b *ledger.Step) {
		var own []string
		b.Kept(func(it *record.InboxItem) {
			if it.Mail != nil && strings.Contains(it.AccountName, "@") && !slices.Contains(own, it.AccountName) {
				own = append(own, it.AccountName)
			}
		})
		b.Kept(func(it *record.InboxItem) {
			if filedCI(it) {
				return // the PR status claim that filed it delivers it
			}
			if it.VisibilityExcluded || !it.Open() && it.NowKey() != record.NowDoneMuted || it.ExternallyRouted() || it.CommandFYI() || source.OwnWriting(it, owner, own) || !pick(l.Subject(it)) {
				return
			}
			out = append(out, Forward{ref: b.Ref(it), snap: it.SourceCopy()})
		})
	})
	return out
}

// OncePerMention leaves out a Lark mention that its other reader's row takes to the same task, or took there before, even
// if that row may no longer go: a retry must keep its message id. task is where a picked item goes, tried whether an item
// was sent to a task at a version, and allowed whether a picked item may go now; allowed runs with no lock held. While
// the receipts are not known, no Lark mention goes.
func (l *Linker) OncePerMention(picked []Forward, known bool, task func(item string) string, tried func(item, task, last string) bool, allowed func(item string) bool) []Forward {
	mentions, rows := map[string]bool{}, map[string]*record.InboxItem{}
	for _, f := range picked {
		if f.snap.Kind == record.KindMention && inboxview.LarkMentionSource(f.snap.Source) {
			mentions[f.snap.ID], rows[f.snap.ID] = true, &f.snap
		}
	}
	if len(mentions) == 0 {
		return picked
	} else if !known {
		return slices.DeleteFunc(slices.Clone(picked), func(f Forward) bool { return mentions[f.snap.ID] })
	}
	status := func(it *record.InboxItem, to string) string {
		if mark := it.TodoForward; mark != nil && mark.TodoID == to && mark.Last == it.Last {
			return mark.Status
		}
		return ""
	}
	went := func(it *record.InboxItem, to string) bool {
		s := status(it, to)
		return tried(it.ID, to, it.Last) || s != "" && s != "failed"
	}
	l.book.Step(func(b *ledger.Step) {
		b.Kept(func(it *record.InboxItem) {
			if it.Kind != record.KindMention || !inboxview.LarkMentionSource(it.Source) || mentions[it.ID] {
				return
			}
			for id := range mentions {
				if went(it, task(id)) {
					snap := it.SourceCopy()
					rows[it.ID] = &snap
					return
				}
			}
		})
	})
	copies := record.MentionCopies(rows)
	return slices.DeleteFunc(slices.Clone(picked), func(f Forward) bool {
		it, twin := &f.snap, rows[copies[f.snap.ID]]
		if twin == nil {
			return false
		}
		to, cli := task(it.ID), it.Source == "larkcli"
		if mine, theirs := went(it, to), went(twin, to); mine || theirs {
			return theirs && (!mine || !cli) // both were sent before they were known as one: one of them retries
		}
		if !mentions[twin.ID] || task(twin.ID) != to {
			return false
		}
		// Prefer a refused row for retry only while it is still eligible.
		// Otherwise prefer an open row over a muted one, then the companion.
		first := !cli
		if mine, theirs := status(it, to) == "failed", status(twin, to) == "failed"; mine != theirs {
			first = mine
		} else if it.Open() != twin.Open() {
			first = it.Open()
		}
		return !first && allowed(twin.ID)
	})
}

// Stands says whether the item is still what was picked. A muted one goes only to a task that waits for it.
func (l *Linker) Stands(f Forward, waited bool) (ok bool) {
	l.book.Step(func(b *ledger.Step) {
		it := b.Of(f.ref)
		ok = it != nil && b.Item(f.snap.ID) == it && it.Last == f.snap.Last && !it.ExternallyRouted() && !it.CommandFYI() &&
			!it.VisibilityExcluded && (f.snap.Open() && it.Open() || waited && f.snap.NowKey() == record.NowDoneMuted && it.NowKey() == record.NowDoneMuted)
	})
	return ok
}

// Reached records the supervisor cursor after a forward was already delivered (to the bound Agent, or already to the
// supervisor fallback) but its record could not be saved: the supervisor route must not send the same message again,
// while the forward record itself is retried.
func (l *Linker) Reached(f Forward, todoID string) {
	l.book.Step(func(b *ledger.Step) {
		it := b.Of(f.ref)
		if it != nil && b.Item(f.snap.ID) == it && it.Last == f.snap.Last && it.Agent != nil && it.Agent.TodoID == todoID {
			it.Agent.SignalUpTo(it.Count, it.Last)
		}
	})
}

// Forwarded records on the item where it went. committed: it arrived, and exact: by a link rather than a judgement.
// It returns nil when the item is gone, or failed again as before.
func (l *Linker) Forwarded(f Forward, to record.InboxTodoForward, committed, exact, failed bool) (w *ledger.Write) {
	l.book.Step(func(b *ledger.Step) {
		it := b.Of(f.ref)
		if it == nil || b.Item(f.snap.ID) != it {
			return
		}
		if was := it.TodoForward; !committed && was != nil && was.TodoID == to.TodoID && was.Status == to.Status && was.Reason == to.Reason && was.Last == to.Last {
			return
		}
		w = ledger.BeginWrite(it)
		it.TodoForward = &to
		if it.Agent == nil {
			it.Agent = &record.InboxAgent{State: record.AgentSkipped}
		}
		if it.Agent.TodoID == "" || committed && it.Agent.TaskMatchOf != "" && exact {
			link(it, to.TodoID)
		}
		if failed {
			it.Tier = record.TierAction
		}
		// Avoid duplicate supervision signal if assistant.inbox_signals is also enabled for this committed delivery.
		if committed && it.Agent.TodoID == to.TodoID && to.Last != "" {
			it.Agent.SignalUpTo(it.Count, to.Last)
		}
		b.Settle(w)
	})
	return w
}

// ForwardPerTask pairs mention copies independently for each recipient. Keep
// the original match for the live check and dispatch, including its peers.
func ForwardPerTask[M any](l *Linker, owner string, receipts *ForwardLedger, known bool, match func(Subject) []M, task func(M) string, allowed func(Forward, M) bool, send func(Forward, M)) {
	matches := map[string][]M{}
	picked := l.Forwards(owner, func(it Subject) bool {
		matches[it.ID()] = match(it)
		return len(matches[it.ID()]) != 0
	})
	byItem := make(map[string]Forward, len(picked))
	type batch struct {
		items []Forward
		byID  map[string]M
	}
	var order []string
	tasks := map[string]*batch{}
	for _, f := range picked {
		byItem[f.snap.ID] = f
		for _, m := range matches[f.snap.ID] {
			id := task(m)
			if tasks[id] == nil {
				order = append(order, id)
				tasks[id] = &batch{byID: map[string]M{}}
			}
			b := tasks[id]
			b.items = append(b.items, f)
			b.byID[f.snap.ID] = m
		}
	}
	for _, id := range order {
		b := tasks[id]
		for _, f := range l.OncePerMention(b.items, known, func(string) string { return id }, func(item, task, last string) bool {
			return receipts.Tried(ForwardKey(item, task), last)
		}, func(item string) bool {
			if allowed(byItem[item], b.byID[item]) {
				return true
			}
			// Its copy will go instead. Do not offer both if eligibility
			// changes again before dispatch.
			delete(b.byID, item)
			return false
		}) {
			if m, ok := b.byID[f.snap.ID]; ok {
				send(f, m)
			}
		}
	}
}
