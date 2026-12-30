package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Delivery is one message taken, on its way into its conversation: its receipt, how far it came, and what came of it.
type Delivery struct {
	loop       *channelpace.DeliveryLoop
	store      AdmissionStore
	sequence   int64
	key        channelpace.BindingKey
	row        db.ChannelAdmission
	checkpoint checkpoint
	result     *result
	notice     string
	observedAt time.Time
}

type checkpoint struct {
	CheckSince    time.Time       `json:"check_since,omitzero"`
	RenewStart    bool            `json:"renew_start,omitempty"`
	LeaseIssuedAt time.Time       `json:"lease_issued_at,omitzero"`
	RouteChanged  bool            `json:"route_changed,omitempty"`
	SingleUse     bool            `json:"single_use,omitempty"`
	Turn          json.RawMessage `json:"turn,omitempty"` // as the assistant prepared it
}

// prepared is what the book reads of a checkpoint's turn.
type prepared struct {
	Run             channel.Run `json:"run"`
	TransientTarget bool        `json:"transient_target"`
	Start           *struct {
		Main        bool     `json:"main"`
		DefaultTags []string `json:"default_tags"`
	} `json:"start"`
}

type result struct {
	state  assistantwire.ChannelAdmissionState
	notice string
	run    *channel.Run
}

type deliveryRetry struct{ error }

// Turn is the turn as the assistant prepared it before it was sent, nil when it was not yet.
func (d *Delivery) Turn() json.RawMessage { return d.checkpoint.Turn }

// SingleUse reports whether the message was handed in as something that cannot be handed in again.
func (d *Delivery) SingleUse() bool { return d.checkpoint.SingleUse }

// Message is the message and the owner's action the hub handed over with it.
func (d *Delivery) Message() (m channel.Message, action string, err error) {
	var p payload
	err = json.Unmarshal(d.row.Payload, &p)
	return p.Message, p.Action, err
}

// owner is whom an answer in the message has to come from, nil where the channel cannot change hands.
func (d *Delivery) owner() *capabilitywire.Hold {
	from := botport.ChannelHold(d.key.Channel(), 0)
	if from != nil {
		var p payload
		_ = json.Unmarshal(d.row.Payload, &p) // unread, it came from nobody
		from.Tenure.Generation = p.OwnerGeneration
	}
	return from
}

// Prepared is err of a message whose turn could not be prepared, to be tried again for a while when it may pass.
func (d *Delivery) Prepared(err error) error {
	if d.checkpoint.Turn != nil || d.checkpoint.SingleUse {
		return err
	}
	var p payload
	_ = json.Unmarshal(d.row.Payload, &p)
	return channelpace.RetryPreparation(err, channelpace.ObserveSince(&d.observedAt, p.AcceptedAt))
}

// Watch has the delivery tried again as soon as machine is back.
func (d *Delivery) Watch(machine string) { d.loop.Watch(machine) }

// Dispatch is how far sending to machine came, as channelpace continues it.
func (d *Delivery) Dispatch(machine string) channelpace.DispatchState {
	return channelpace.WatchDispatch(d.loop, machine, d.checkpoint.CheckSince, d.checkpoint.RenewStart, d.checkpoint.LeaseIssuedAt)
}

// Tell has the owner told text once the message is delivered, after what they are told already.
func (d *Delivery) Tell(text string) {
	if d.notice != "" {
		text = d.notice + "\n\n" + text
	}
	d.notice = text
}

// TellOnly has the owner told text alone once the message is delivered.
func (d *Delivery) TellOnly(text string) { d.notice = text }

// checkpointAt saves c, and values with it, for a message at generation of its thread: from owner from alone, unless nil.
// The book's lock is held.
func (d *Delivery) checkpointAt(ctx context.Context, generation uint64, c checkpoint, values map[string]any, from *capabilitywire.Hold) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	next := d.row
	next.Generation, next.Checkpoint, next.Hold = generation, raw, from
	if _, err := d.write(ctx, next, values, nil); err != nil {
		return err
	}
	d.checkpoint = c
	return nil
}

func (b *Book) checkpoint(ctx context.Context, r channelpace.Binding, d *Delivery, change func(*checkpoint)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.currentLocked(r) {
		return channelpace.ErrAdmissionChanged
	}
	c := d.checkpoint
	change(&c)
	return d.checkpointAt(ctx, r.Generation(), c, nil, nil)
}

// PinTurn keeps turn, before it is sent, as what d sends from now on, with when its start's lease was issued.
func (b *Book) PinTurn(ctx context.Context, r channelpace.Binding, d *Delivery, turn json.RawMessage, leased time.Time) error {
	return b.checkpoint(ctx, r, d, func(c *checkpoint) { c.Turn, c.LeaseIssuedAt = turn, leased })
}

// PinDispatch keeps how far sending turn came.
func (b *Book) PinDispatch(ctx context.Context, r channelpace.Binding, d *Delivery, turn json.RawMessage, state channelpace.DispatchState) error {
	return b.checkpoint(ctx, r, d, func(c *checkpoint) {
		c.Turn = turn
		c.CheckSince, c.RenewStart, c.LeaseIssuedAt = state.Checkpoint()
	})
}

// PinSingleUse keeps that the message is handed in now as something that cannot be handed in again.
func (b *Book) PinSingleUse(ctx context.Context, r channelpace.Binding, d *Delivery) error {
	return b.checkpoint(ctx, r, d, func(c *checkpoint) { c.SingleUse = true })
}

// Leased is when the lease of the turn's start was issued.
func (d *Delivery) Leased() time.Time { return d.checkpoint.LeaseIssuedAt }

// write says whether the store acknowledged the outcome (including a refused CAS or a known rollback). After a lost
// reply, a nil error means the receipt confirms delivery, not that a tag proposal is still current.
func (d *Delivery) write(ctx context.Context, next db.ChannelAdmission, values map[string]any, expected map[string]int64) (bool, error) {
	saved, err := d.store.UpdateChannelAdmission(ctx, next, values, expected)
	acknowledged := err == nil
	if err != nil {
		if errors.Is(err, capabilitywire.ErrNotOwner) {
			return true, err // trying again changes nothing
		}
		if _, rollback := errors.AsType[*db.SettingsRollbackError](err); rollback {
			return true, deliveryRetry{err}
		}
		// Check a lost COMMIT response before applying another transition or
		// letting the in-memory projection fall behind its committed generation.
		check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		row, readErr := d.store.ChannelAdmission(check, next.Seq)
		cancel()
		if readErr != nil || row.Revision != next.Revision+1 || row.State != next.State ||
			row.Generation != next.Generation || !bytes.Equal(row.Checkpoint, next.Checkpoint) {
			return false, deliveryRetry{err}
		}
		saved = true
	}
	if !saved {
		return true, channelpace.ErrAdmissionChanged
	}
	next.Revision, next.Hold = next.Revision+1, nil // the next write is not this owner's
	d.row = next
	return acknowledged, nil
}

func (b *Book) deliver(ctx context.Context, d *Delivery) error {
	read, cancel := context.WithTimeout(ctx, 10*time.Second)
	row, err := d.store.ChannelAdmission(read, d.sequence)
	cancel()
	if err != nil {
		return err
	}
	if row.State != assistantwire.ChannelAccepted {
		// A lost COMMIT and failed receipt read can leave the books fenced. A terminal
		// receipt needs no dispatch, but must still restore its durable reply owner.
		b.mu.Lock()
		defer b.mu.Unlock()
		b.loadPrefsLocked(ctx)
		if !b.loaded || b.settlement != nil {
			return channelpace.ErrStateUnread
		}
		return nil
	}
	// Keep an already executed run on retry, but not the old checkpoint's default tags:
	// a group rename can advance the receipt while its node call or COMMIT is in flight.
	if d.result == nil || row.Revision != d.row.Revision {
		d.checkpoint = checkpoint{}
		if len(row.Checkpoint) > 0 {
			if err := json.Unmarshal(row.Checkpoint, &d.checkpoint); err != nil {
				return err
			}
		}
	}
	d.row = row
	r, current, sameChannel, err := b.bindingOf(ctx, d)
	if err != nil {
		return err
	}
	if !current {
		d.result = &result{state: assistantwire.ChannelFailed}
		if sameChannel {
			d.result.notice = i18n.T(b.host.BotLang(ctx), "http-status.unavailable")
		}
	}
	if d.result == nil {
		if err := b.execute(ctx, r, d); err != nil {
			return err
		}
		// /new can have advanced the generation while executing this receipt.
		r = r.At(max(r.Generation(), d.row.Generation))
	}
	return b.finish(ctx, r, d)
}

func (b *Book) bindingOf(ctx context.Context, d *Delivery) (r channelpace.Binding, current, sameChannel bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadPrefsLocked(ctx)
	b.loadStateLocked(ctx)
	if !b.loaded || !b.stLoaded {
		return r, false, false, channelpace.ErrStateUnread
	}
	r = channelpace.NewBinding(d.key.Channel(), string(d.key.Topic()), d.key.Generation(), d.row.Generation, d.row.IdleTTL)
	// A queued /new is itself an ordered barrier. Inputs behind it take the
	// generation at their head until they have pinned an execution checkpoint.
	topic, exists := b.topicLocked(r)
	if len(d.row.Checkpoint) == 0 && exists && topic.Generation >= r.Generation() {
		r = r.At(topic.Generation)
	}
	return r, b.currentLocked(r), b.bindings.Generation(r.Channel()) == r.ChannelGeneration(), nil
}

// execute sends the message and sets what came of it; an error: it is delivered again.
func (b *Book) execute(ctx context.Context, r channelpace.Binding, d *Delivery) error {
	call, cancel := context.WithTimeout(ctx, 3*time.Minute)
	run, err := b.host.Execute(call, r, d)
	cancel()
	if ctx.Err() != nil {
		return ctx.Err() // shutdown leaves the last committed checkpoint for the next process
	}
	if retry, ok := errors.AsType[*channelpace.Retry](err); ok {
		return retry.Cause()
	}
	if retry, ok := errors.AsType[deliveryRetry](err); ok {
		return retry.error
	}
	if errors.Is(err, channelpace.ErrAdmissionChanged) {
		return err
	}
	d.result = &result{state: assistantwire.ChannelDelivered, run: run, notice: d.notice}
	if err == nil {
		return nil
	}
	b.host.Logf("channels: admission %d: %v", d.sequence, err)
	d.result.state = assistantwire.ChannelFailed
	if d.result.notice != "" {
		return nil
	}
	lang := b.host.BotLang(ctx)
	if errors.Is(err, channelpace.Unconfirmed{}) {
		d.result.notice = i18n.T(lang, "hub-assistant_channels.send_in_doubt")
	} else {
		d.result.notice = channelpace.FailureNotice(lang, err)
	}
	return nil
}

func (b *Book) finish(ctx context.Context, r channelpace.Binding, d *Delivery) error {
	turn, err := d.prepared()
	if err != nil {
		return err
	}
	run, folded, err := b.commit(ctx, r, d, turn)
	if err != nil {
		// The old watchers were detached under the book lock. Stop them outside it:
		// a progress write can hold its own lock while calling back into the book.
		for _, f := range folded {
			f.Stop()
		}
		return err
	}
	if run != nil {
		b.follow(run, folded)
		if turn != nil && turn.Start != nil && len(turn.Start.DefaultTags) > 0 {
			b.host.Tagged(ctx)
		}
	}
	if d.result.notice != "" {
		// A failed outbound notice remains retriable with the same provider ref.
		noticeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		channelpace.SweepNotices(noticeCtx, &admitting{b: b, st: d.store})
	}
	return nil
}

func (d *Delivery) prepared() (*prepared, error) {
	if len(d.checkpoint.Turn) == 0 {
		return nil, nil
	}
	var turn prepared
	if err := json.Unmarshal(d.checkpoint.Turn, &turn); err != nil {
		return nil, err
	}
	return &turn, nil
}

// commit saves the outcome of d in one transaction with the run that waits for its answer, its reply anchor, the
// binding of its thread or channel and a new conversation's default tags. With an error, folded are the runs whose
// watchers have to stop.
func (b *Book) commit(ctx context.Context, r channelpace.Binding, d *Delivery, turn *prepared) (*channel.Run, []Folded, error) {
	starts := turn != nil && turn.Start != nil && !turn.Start.Main
	delivered := d.result.state == assistantwire.ChannelDelivered && d.result.run != nil
	saveTarget := !r.IsThread() && starts && !turn.TransientTarget
	if saveTarget && delivered {
		b.routing.Lock()
		defer b.routing.Unlock()
	}
	var defaults []string
	tags := b.host.DefaultTags()
	if delivered && starts && len(turn.Start.DefaultTags) > 0 {
		defaults = turn.Start.DefaultTags
		tags.Lock()
		defer tags.Unlock()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded || !b.stLoaded {
		return nil, nil, channelpace.ErrStateUnread
	}
	next := d.row
	next.Generation = r.Generation()
	next.State, next.Notice, next.Checkpoint = d.result.state, d.result.notice, nil
	if !b.currentLocked(r) {
		next.State = assistantwire.ChannelFailed
		if b.bindings.Generation(r.Channel()) != r.ChannelGeneration() {
			next.Notice = ""
		}
	}
	write, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if next.State != assistantwire.ChannelDelivered || d.result.run == nil {
		_, err := d.write(write, next, nil, nil)
		return nil, nil, err
	}

	// Folding changes the staged run. Keep the dispatch result for a retry.
	staged := *d.result.run
	run := &staged
	st := b.st
	runs, old := channelpace.FoldRuns(run, b.st.Runs, b.marks.Answering)
	st.Runs = runs
	if turn != nil {
		st.ChannelAnchor = st.ChannelAnchor.With(b.host.Canonical(run.MachineID), run.SessionID, assistantwire.ChannelAnchor{
			Contribution: run.Channel, ReplyTo: turn.Run.ReplyTo, ChatID: assistantwire.ChannelChatID(turn.Run.Ext["chat_id"]),
			TopicID: assistantwire.ChannelTopicID(turn.Run.Ext["topic_id"]), Private: channel.PrivateReply(turn.Run.Ext), Sequence: next.Seq,
		})
	}
	values := map[string]any{StateKey: st}
	var all map[string]*prefs
	if r.IsThread() && (turn == nil || !turn.TransientTarget) {
		p, _ := b.boundLocked(r, run.MachineID, run.SessionID)
		all = b.prefsWithLocked(r.Channel(), p)
	} else if saveTarget {
		p := b.prefsOfLocked(r.Channel())
		p.Target = &channel.Target{Kind: channel.TargetConversation, MachineID: run.MachineID, SessionID: run.SessionID}
		all = b.prefsWithLocked(r.Channel(), p)
	}
	if all != nil {
		values[Key] = all
	}
	var gone []Folded // detached although the write failed
	save := func(expected map[string]int64, records convtags.Records) (bool, error) {
		if records != nil {
			values[convtags.BookKey] = records
		}
		// Keep the pre-write revision so a recovery read can wait even for a COMMIT
		// still in flight. Every delivered run writes this row, with or without tags.
		before := int64(-1)
		if rs, ok := d.store.(settings.RevisionStore); ok {
			var err error
			before, _, err = rs.SettingWithRevision(write, StateKey, new(struct{}))
			if err != nil {
				return true, err // no write attempted
			}
		}
		ack, err := d.write(write, next, values, expected)
		if !ack && err != nil {
			// Neither the old owners nor the staged replacement can answer before storage
			// decides. Keep unrelated live pointers; never union folded owners back in.
			owners := map[string]struct{}{run.ID: {}}
			for _, o := range old {
				owners[o.ID] = struct{}{}
			}
			b.settlement = &settlement{before: before, owners: owners}
			b.loaded, b.stLoaded = false, false
			b.st.Runs = st.Runs[:len(st.Runs)-1] // unchanged owners, without the proposed run
			gone = b.detachLocked(old)
		}
		return ack, err
	}
	var err error
	if len(defaults) > 0 {
		err = tags.CommitDefaults(write, d.store, run, defaults, save)
		if refusal, ok := errors.AsType[*rpc.Error](err); ok && refusal.Code == "conversation_deleted" {
			// A tombstone is permanent. Retire only the receipt; none of the proposed
			// tags, channel binding or reply ownership may escape this path, even on retry.
			d.result = &result{state: assistantwire.ChannelFailed, notice: refusal.Message}
			next.State, next.Notice = d.result.state, d.result.notice
			_, err = d.write(write, next, nil, nil)
			return nil, nil, err
		}
	} else {
		_, err = save(nil, nil)
	}
	if err != nil {
		return nil, gone, err
	}
	newConversation := len(st.ChannelAnchor) > len(b.st.ChannelAnchor)
	b.st = st
	if newConversation {
		b.host.RepliesChanged()
	}
	if all != nil {
		b.prefs = all
	}
	return run, b.detachLocked(old), nil
}

// Unbound drops everything channel id waits on: it was unbound.
func (b *Book) Unbound(id string) error {
	gone, err := b.forget(id)
	if err != nil {
		return err
	}
	if gone {
		b.host.RepliesChanged()
	}
	b.host.Changed()
	return nil
}

// forget saves the state without channel id under the lock and only then has it in memory; it reports whether a
// conversation lost its reply anchor.
func (b *Book) forget(id string) (anchorGone bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(context.Background())
	if !b.stLoaded {
		return false, channelpace.ErrStateUnread
	}
	st := b.st
	st.Runs, st.Asks, st.ChannelAnchor, anchorGone = channelpace.ForgetPlan(b.st.Runs, b.st.Asks, b.st.ChannelAnchor, id)
	st.WorkReceipts = st.WorkReceipts.Without(id)
	if store := b.host.ChannelStore(); store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), channelpace.ForgetTimeout)
		defer cancel()
		if q, ok := store.(AdmissionStore); ok {
			err = q.CancelChannelAdmissions(ctx, id, map[string]any{StateKey: st})
		} else {
			err = store.PutSetting(ctx, StateKey, st)
		}
		if err != nil {
			return false, err
		}
	}
	b.st = st
	b.bindings.Invalidate(id)
	b.marks.ForgetEnded(id, nil)
	b.forgetListLocked()
	return anchorGone, nil
}

// StopRuns drops the runs channel r's messages wait for on session, which /stop ended.
func (b *Book) StopRuns(r channelpace.Binding, session string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.currentLocked(r) {
		return channelpace.ErrAdmissionChanged
	}
	b.st.Runs = channelpace.RemoveMatchingRuns(slices.Clone(b.st.Runs), r.Channel(), session)
	_ = b.saveStateLocked()
	return nil
}
