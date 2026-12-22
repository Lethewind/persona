package approvaldurable

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type drQuarantineCard struct {
	ix         proto.Interaction
	prepared   *Prepared
	claimed    bool
	resolution *proto.Resolution
	endedBy    string
	resolved   chan struct{}
	done       chan proto.Resolution
	expired    bool
}

func (c *drQuarantineCard) IxPtr() *proto.Interaction         { return &c.ix }
func (c *drQuarantineCard) Prepared() *Prepared               { return c.prepared }
func (c *drQuarantineCard) Claimed() bool                     { return c.claimed }
func (c *drQuarantineCard) SetClaimed(v bool)                 { c.claimed = v }
func (c *drQuarantineCard) Orphaned() bool                    { return false }
func (c *drQuarantineCard) HandedToOwner() bool               { return false }
func (c *drQuarantineCard) Resolution() *proto.Resolution     { return c.resolution }
func (c *drQuarantineCard) SetResolution(r *proto.Resolution) { c.resolution = r }
func (c *drQuarantineCard) Resolved() chan struct{}           { return c.resolved }
func (c *drQuarantineCard) SetResolved(ch chan struct{})      { c.resolved = ch }
func (c *drQuarantineCard) Done() chan proto.Resolution       { return c.done }
func (c *drQuarantineCard) EndedBy() string                   { return c.endedBy }
func (c *drQuarantineCard) SetEndedBy(by string)              { c.endedBy = by }
func (c *drQuarantineCard) Expired() bool                     { return c.expired }
func (c *drQuarantineCard) SetExpired(v bool)                 { c.expired = v }
func (c *drQuarantineCard) SetAnswered(_, _ string)           {}

type drQuarantineResolvePort struct {
	ClarifyPort
	base    platform.Base
	mu      sync.Mutex
	durable *Component
	card    *drQuarantineCard
}

func (p *drQuarantineResolvePort) Hello(ctx context.Context) assistantwire.Hello {
	return p.base.Hello(ctx)
}
func (p *drQuarantineResolvePort) FleetLock()   { p.mu.Lock() }
func (p *drQuarantineResolvePort) FleetUnlock() { p.mu.Unlock() }
func (p *drQuarantineResolvePort) CardCurrent(card ClarifyCard) bool {
	c, ok := card.(*drQuarantineCard)
	return ok && c == p.card
}
func (p *drQuarantineResolvePort) PersistentOwnerProposal(proto.Interaction) bool        { return false }
func (p *drQuarantineResolvePort) ClearCardNotice(string, time.Time)                     {}
func (p *drQuarantineResolvePort) RecordEndBy(string, string, string, *proto.Resolution) {}
func (p *drQuarantineResolvePort) RecordEndOccurrenceStrictBy(proto.Interaction, string, string, *proto.Resolution) error {
	return nil
}
func (p *drQuarantineResolvePort) ChannelsEnded(proto.Interaction, *proto.Resolution) {}
func (p *drQuarantineResolvePort) CardBurstResolved(context.Context, proto.Interaction, proto.Resolution, string) {
}
func (p *drQuarantineResolvePort) InteractionResolvedSoon(context.Context, proto.Interaction, proto.Resolution, string) {
}
func (p *drQuarantineResolvePort) FinishPending(ClarifyCard) {}
func (p *drQuarantineResolvePort) Durable() *Component       { return p.durable }
func (p *drQuarantineResolvePort) AlreadyAnswered(id, status string, _ proto.Resolution) error {
	return errors.New("already answered " + id + ":" + status)
}
func (p *drQuarantineResolvePort) TerminalError(n TerminalNotice) error { return n.Msg }
func (p *drQuarantineResolvePort) JournalApplying(context.Context, proto.Interaction) error {
	return nil
}
func (p *drQuarantineResolvePort) KeepAlways(proto.Interaction, proto.Resolution) {}
func (p *drQuarantineResolvePort) JournalFinished(context.Context, proto.Interaction, string, string, bool) {
}
func (p *drQuarantineResolvePort) JournalAborted(context.Context, proto.Interaction) {}
func (p *drQuarantineResolvePort) EndPreparedIf(card ClarifyCard, status, reason, text string, guard func(*Prepared) bool) bool {
	return ResolveFlow{}.EndPreparedIfBy(p, card, status, reason, text, guard, "")
}
func (p *drQuarantineResolvePort) DispatchConversationScheduled(context.Context, string, string) bool {
	return false
}

func TestDRQuarantineRefusesApprovalBeforeTerminalOrClaim(t *testing.T) {
	h, st := storedHost(t)
	h.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: true, DRQuarantine: true}})
	c := New(h)

	created := time.Now().UTC().Truncate(time.Microsecond)
	ix, d := sendCard(t, "ix-dr-gate", created, created.Add(time.Hour))
	saved, ok := c.Persist(t.Context(), ix, approvalops.Operation{Durable: d})
	if !ok || saved == nil {
		t.Fatal("persist failed")
	}

	// 1. Direct Component.Claim refuses BEFORE ClaimPreparedApprovalExecution mutates row state.
	err := c.Claim(t.Context(), ix, saved)
	var re *rpc.Error
	if !errors.Is(err, ErrDRQuarantined) || !errors.As(err, &re) || re.Code != assistantwire.CodeDRQuarantined {
		t.Fatalf("Claim under DR quarantine: got %v, want ErrDRQuarantined", err)
	}
	if row := st.rows[ix.ID]; row.state != db.PreparedApprovalPending {
		t.Fatalf("prepared approval row must stay pending under DR quarantine, got %q", row.state)
	}

	// 2. ResolvePreparedAnswerAt refuses Allow BEFORE setting card.Claimed, a.Terminal, or claiming DB row.
	applyCalls := 0
	card := &drQuarantineCard{
		ix: ix,
		prepared: &Prepared{
			Op: approvalops.Operation{
				Durable: saved,
				Apply: func(context.Context, proto.Resolution) (string, error) {
					applyCalls++
					return "sent", nil
				},
			},
			Durable: saved,
			Caller:  t.Context(),
		},
	}
	port := &drQuarantineResolvePort{base: h, durable: c, card: card}
	var flow ResolveFlow
	err = flow.ResolvePreparedAnswerAt(port, t.Context(), card, allow(), false, false, func(proto.Interaction) bool { return true })
	if !errors.Is(err, ErrDRQuarantined) {
		t.Fatalf("ResolvePreparedAnswerAt under DR quarantine: got %v, want ErrDRQuarantined", err)
	}
	if card.Claimed() || card.prepared.Terminal || applyCalls != 0 {
		t.Fatalf("card must remain unclaimed and non-terminal under DR quarantine: claimed=%t terminal=%t applyCalls=%d",
			card.Claimed(), card.prepared.Terminal, applyCalls)
	}
	if row := st.rows[ix.ID]; row.state != db.PreparedApprovalPending {
		t.Fatalf("DB row must remain pending after quarantined ResolvePreparedAnswerAt, got %q", row.state)
	}

	// 3. Once DR quarantine clears, the exact same card can be allowed, claimed, and executed cleanly.
	h.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: false, DRQuarantine: false}})
	if err := flow.ResolvePreparedAnswerAt(port, t.Context(), card, allow(), false, false, func(proto.Interaction) bool { return true }); err != nil {
		t.Fatalf("ResolvePreparedAnswerAt after unquarantine failed: %v", err)
	}
	if applyCalls != 1 || !card.prepared.Terminal || st.rows[ix.ID].state != db.PreparedApprovalCompleted {
		t.Fatalf("post-unquarantine approval did not complete cleanly: applyCalls=%d terminal=%t state=%q",
			applyCalls, card.prepared.Terminal, st.rows[ix.ID].state)
	}
}

func TestOneShotPreparedDeadlineElapsedRefusesAllowAndNeverDetaches(t *testing.T) {
	h, _ := storedHost(t)
	h.SetHello(assistantwire.Hello{})
	c := New(h)

	past := time.Now().UTC().Add(-time.Second)
	applyCalls := 0
	card := &drQuarantineCard{
		ix: proto.Interaction{
			ID: "ix-oneshot-expired", Kind: proto.IxPermission, ToolName: "persona_settings",
			CreatedAt: past.Add(-time.Minute), ExpiresAt: past,
		},
		prepared: &Prepared{
			OneShot:          true,
			Caller:           t.Context(),
			Release:          make(chan struct{}),
			Deliveries:       map[string]ClarifyDelivery{},
			DecisionDeadline: past,
			Op: approvalops.Operation{
				Apply: func(context.Context, proto.Resolution) (string, error) {
					applyCalls++
					return "applied", nil
				},
			},
		},
		done: make(chan proto.Resolution, 1),
	}
	port := &drQuarantineResolvePort{base: h, durable: c, card: card}

	var cf ClarifyFlow
	if cf.DetachPreparedGen(port, card, 0, true) {
		t.Fatal("one-shot prepared card must never detach into waiting window")
	}

	yes := true
	var rf ResolveFlow
	err := rf.ResolvePreparedAnswerAt(port, t.Context(), card, proto.Resolution{Allow: &yes}, false, false, func(proto.Interaction) bool { return true })
	if !errors.Is(err, ErrNotPending) {
		t.Fatalf("expired one-shot Allow err = %v, want ErrNotPending", err)
	}
	if applyCalls != 0 {
		t.Fatalf("expired one-shot Allow called Apply %d times, want 0", applyCalls)
	}
	if !card.Expired() || card.Prepared().FinalStatus != "expired" {
		t.Fatalf("expired one-shot card state: expired=%v finalStatus=%q, want true / expired", card.Expired(), card.Prepared().FinalStatus)
	}
}
