package source

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// Begin starts a round: scoped for one that recovers named activities only. captures says whether arrivals go to the
// routing outbox, and states how the ends of things outside settle other items. The caller holds the rounds.
func (d *Desk) Begin(scoped, captures bool, states EntityStates) {
	d.Capture(captures, states)
	d.aside(func(b *Pass) { b.Begin(scoped) })
}

// Gather takes together what a round's sources changed: what the user muted is filed, releases of one thing become one
// item, and merged items follow their members. A replay keeps to what it recovers. The round goes on.
func (d *Desk) Gather(r assistantwire.InboxRound, changed []ledger.Ref, now time.Time) []ledger.Ref {
	var out []ledger.Ref
	d.aside(func(b *Pass) {
		items := itemsOf(b, changed)
		round := b.Round()
		round.SetSources(r.Names)
		if r.Replay {
			for _, src := range r.Sources {
				for _, thing := range src.Things {
					b.Each(func(it *record.InboxItem) {
						if it.Open() && it.Source == src.ID && sameTrust(it, src.Trusted) && it.Connector != nil && it.ActivityThread() == inboxcontext.ActivityThread(thing.Kind, thing.Thread, thing.URL, thing.Tags) && it.HoldsLast(thing.Last) {
							round.Select(it.ID)
						}
					})
				}
			}
		} else {
			b.Forget()
		}
		items = append(items, b.Retake(items, now)...)
		if !r.Replay {
			// Normal merge maintenance may change rows outside an explicit recovery's selection.
			items = b.Follow(b.CorrelateReleases(items, now), now)
		}
		// Settle alias-only writes before the step ends so that a rollback preserves owner actions during routing. Rows
		// also in items can still be updated after routing and settle with the rest of the round.
		b.SettleSilent(items)
		out = refsOf(b, items)
	})
	return out
}

// Move identifies one activity even if ordinary polling advances its row.
type Move struct{ id, last string }

func NewMove(id, last string) Move { return Move{id: id, last: last} }

func (m Move) ID() string   { return m.id }
func (m Move) Last() string { return m.last }

// Collected is what a round comes to: what it saves, the new items that wait for the model, newest first, and what a
// replay recovered.
type Collected struct {
	changed, silent, waiting []ledger.Ref
	writes                   []*ledger.Write
	recovered                []Move
	round                    *ledger.Round
}

func (c Collected) Changed() []ledger.Ref   { return c.changed }
func (c Collected) Silent() []ledger.Ref    { return c.silent }
func (c Collected) Writes() []*ledger.Write { return c.writes }
func (c Collected) Waiting() []ledger.Ref   { return c.waiting }
func (c Collected) Recovered() []Move       { return c.recovered }
func (c Collected) Round() *ledger.Round    { return c.round }

// Finish lets in the round's new items that need no model and ends the round. The caller saves what it comes to.
func (d *Desk) Finish(changed []ledger.Ref, states EntityStates, now time.Time) (c Collected) {
	d.aside(func(b *Pass) {
		var items, waiting []*record.InboxItem
		c.round = b.Round()
		items, waiting = b.LetIn(itemsOf(b, changed), now)
		if !b.Scoped() && len(c.round.Staged()) > 0 {
			var admitted []*record.InboxItem
			for _, it := range items {
				if c.round.Started(it.ID) {
					admitted = append(admitted, it)
				}
			}
			for _, it := range b.EndEntitiesOf(admitted, nil, now, true, states) {
				if !slices.Contains(items, it) {
					items = append(items, it)
				}
			}
		}
		for _, it := range items {
			if it.Open() && it.Tier != "" && it.Tiered() && !it.Handled() {
				b.RoundWrite(it)
				b.ApplyPolicy(it)
			}
		}
		var silent []*record.InboxItem
		silent, c.writes = b.Saves(items)
		for id := range c.round.Selection() {
			if it := b.Item(id); it != nil && it.Open() { // the mute pass may have filed a selected item
				c.recovered = append(c.recovered, Move{id, it.Last})
			}
		}
		c.changed = refsOf(b, items)
		c.waiting = refsOf(b, waiting)
		c.silent = refsOf(b, silent)
		b.End()
	})
	d.EndRound()
	return c
}

// LetIn files a round's new items: muted ones (done at once) and ones with nothing to triage (a connector's rule decided,
// or no text to read) enter the list now; the others, newest first, wait for the model and leave changed.
func (b *Pass) LetIn(changed []*record.InboxItem, now time.Time) (kept, waiting []*record.InboxItem) {
	round := b.Round()
	for _, it := range changed {
		if !round.Started(it.ID) {
			kept = append(kept, it)
		}
	}
	// Keep collection order when a provider and its mirror share a receipt.
	for _, r := range round.Staged() {
		it := b.Of(r)
		if m := b.Muted(it); m != nil {
			b.RoundWrite(it)
			b.FileMuted(it, now, m)
		} else if round.WaitsFrom(it.ID) != "" && it.TriagedAt != it.Last && it.Context != "" {
			waiting = append(waiting, it)
			continue
		}
		b.Publish(it)
		kept = append(kept, it)
	}
	sort.Slice(waiting, func(i, j int) bool { return waiting[i].UpdatedAt.After(waiting[j].UpdatedAt) })
	return kept, waiting
}

// SaveSynthetic runs scoped admission outside the item lock before settling the
// round. The caller holds the round until the publication receipt is durable.
func (d *Desk) SaveSynthetic(ctx context.Context, from string, thing connector.InboxThing, captures bool,
	admit func(context.Context, []ledger.Ref)) ([]*record.InboxItem, error) {
	changed := d.Synthetic(from, thing, captures)
	admit(ctx, changed)
	changed, writes := d.FinishSynthetic(changed, thing.At)
	if failed := d.book.SaveSynthetic(ctx, changed, writes); len(failed) != 0 {
		return nil, errors.New("synthetic Inbox item could not be saved")
	}
	return d.book.SavedItems(changed, nil), nil
}

// Synthetic starts a round of one thing Persona itself found. This already-tiered activity skips model admission,
// including on an extension; mutes and rollback stay, scoped to it.
func (d *Desk) Synthetic(from string, thing connector.InboxThing, captures bool) (changed []ledger.Ref) {
	d.Begin(true, captures, EntityStates{})
	d.aside(func(b *Pass) {
		items := b.ApplyConnector(from, d.Said(from), []connector.InboxThing{thing}, thing.At, false)
		for _, it := range items {
			b.Round().Select(it.ID)
		}
		items = append(items, b.Retake(nil, thing.At)...)
		changed = refsOf(b, items)
	})
	return changed
}

// FinishSynthetic ends such a round: its item enters as it was found, whatever the user's policies say of its source.
func (d *Desk) FinishSynthetic(changed []ledger.Ref, now time.Time) (kept []ledger.Ref, writes []*ledger.Write) {
	d.aside(func(b *Pass) {
		items, _ := b.LetIn(itemsOf(b, changed), now)
		writes = b.Saved(items)
		kept = refsOf(b, items)
		b.End()
	})
	d.EndRound()
	return kept, writes
}

// FollowsDue reports whether one of the items waits for the end of something outside that is to be looked at now.
func (d *Desk) FollowsDue(items []ledger.Ref, now time.Time) (due bool) {
	d.aside(func(b *Pass) {
		due = slices.ContainsFunc(items, func(r ledger.Ref) bool {
			it := b.Of(r)
			return it != nil && it.Open() && it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetExternalEntity &&
				(it.Follow.Due || it.Follow.CheckAt != nil && !it.Follow.CheckAt.After(now))
		})
	})
	return due
}

// Recorded reports whether an item has id, one the running round started too.
func (d *Desk) Recorded(id string) (there bool) {
	d.aside(func(b *Pass) { there = b.Has(id) })
	return there
}

// BotMentions are copies of the open items that hand a mention of the user's bot over, those among only (all when empty).
func (d *Desk) BotMentions(only []string) []record.InboxItem {
	return d.copies(func(it *record.InboxItem) bool {
		if !((len(only) == 0 || slices.Contains(only, it.ID)) && it.FromTrustedSource() && it.Kind == "bot_handoff" && it.Open() && it.Context != "") {
			return false
		}
		// A user merge with another source appends that source's text to Context; automatic handoff must not forward
		// it. ReplyPolicySourceSet also keeps the foreign source after Undo, when the merged text is still retained.
		// Such mixed items stay in the inbox and remain available to an explicit manual handoff.
		for _, source := range record.ReplyPolicySourceSet(it) {
			if source != it.Source {
				return false
			}
		}
		return true
	})
}

// AtMessage are the ids of a source's items of thread whose newest message is last.
func (d *Desk) AtMessage(source, thread, last string) (ids []string) {
	d.aside(func(b *Pass) {
		b.Kept(func(it *record.InboxItem) {
			if it.Source == source && it.Connector != nil && it.Connector.Thread == thread && it.Last == last {
				ids = append(ids, it.ID)
			}
		})
	})
	return ids
}

// copies are copies of the items the Inbox has that pick accepts, by id. pick only reads.
func (d *Desk) copies(pick func(*record.InboxItem) bool) (out []record.InboxItem) {
	d.aside(func(b *Pass) {
		b.Kept(func(it *record.InboxItem) {
			if pick(it) {
				out = append(out, it.SourceCopy())
			}
		})
	})
	slices.SortFunc(out, func(a, b record.InboxItem) int { return strings.Compare(a.ID, b.ID) })
	return out
}
