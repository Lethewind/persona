package collab

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TurnTransport reaches a member: it hands the prompt over and waits for the member's one answer. It returns when the
// member answered, failed, or ctx ended; a transport that still gets the answer after ctx ended (a reply that was
// already on its way) returns it with a nil error, and the engine files it as a late reply.
type TurnTransport interface {
	DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error)
}

// TurnCanceler is a transport that can also tell a member to stop working on a turn (the owner paused, took over or
// ended the run).
type TurnCanceler interface {
	CancelTurn(ctx context.Context, member collabwire.GroupMember, permit collabwire.TurnPermit) error
}

// EndpointMux routes each turn to the transport of its member's endpoint kind.
type EndpointMux struct {
	byKind map[collabwire.BindingEndpointKind]TurnTransport
}

// NewEndpointMux routes persona_conversation, coding_a2a and ensemble_relay members to their transports; a nil
// transport leaves that kind unreachable.
func NewEndpointMux(persona, coding, ensemble TurnTransport) *EndpointMux {
	m := &EndpointMux{byKind: map[collabwire.BindingEndpointKind]TurnTransport{}}
	for kind, t := range map[collabwire.BindingEndpointKind]TurnTransport{
		collabwire.BindingEndpointKindPersonaConversation: persona,
		collabwire.BindingEndpointKindCodingA2a:           coding,
		collabwire.BindingEndpointKindEnsembleRelay:       ensemble,
	} {
		if t != nil {
			m.byKind[kind] = t
		}
	}
	return m
}

// cancelTimeout bounds the calls the executor makes after a turn's own context ended: telling a member to stop,
// filing its answer, stopping its run.
const cancelTimeout = 10 * time.Second

// ErrDispatchDenied and ErrUnreachableMember are the collabport sentinel aliases
// declared in port.go.

// DispatchTurn implements TurnTransport.
func (m *EndpointMux) DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	t := m.byKind[req.Member.Binding.EndpointKind]
	if t == nil {
		return collabwire.TurnDispatchOutput{}, fmt.Errorf("%w: %s", ErrUnreachableMember, req.Member.Binding.EndpointKind)
	}
	return t.DispatchTurn(ctx, req)
}

// CancelTurn implements TurnCanceler for the transports that can cancel.
func (m *EndpointMux) CancelTurn(ctx context.Context, member collabwire.GroupMember, permit collabwire.TurnPermit) error {
	if c, ok := m.byKind[member.Binding.EndpointKind].(TurnCanceler); ok {
		return c.CancelTurn(ctx, member, permit)
	}
	return nil
}

// Executor runs the turns the engine issues: for each turn_issued event it builds the member's context pack, hands it
// to the member through the transport, and submits the member's answer under the same single-turn permit, which is
// what hands the run on (or not). It only ever acts on events, outside the engine's lock.
//
// Guardrails it keeps (#18605): a turn exists only because someone wrote an explicit @; one turn gets one answer;
// reactions and reads issue no turns, so they never reach it; a pause, takeover or end cancels the member's work, and
// an answer that still arrives is submitted under its old epoch, which the engine files as returned_after_takeover
// without waking anyone. Group and run budgets and the per-turn time limit are checked before every dispatch.
type Executor struct {
	engine    *Engine
	transport TurnTransport
	logf      func(string, ...any)

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	inflight map[collabwire.GroupRunID]map[collabwire.GroupTurnID]*inflightTurn
	closed   bool
}

type inflightTurn struct {
	permit     collabwire.TurnPermit
	member     collabwire.GroupMember
	cancel     context.CancelFunc
	dispatched bool
	revoked    bool
}

// NewExecutor makes an executor for engine over transport; Start attaches it.
func NewExecutor(engine *Engine, transport TurnTransport, logf func(string, ...any)) *Executor {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Executor{engine: engine, transport: transport, logf: logf, ctx: ctx, cancel: cancel,
		inflight: map[collabwire.GroupRunID]map[collabwire.GroupTurnID]*inflightTurn{}}
}

// Start subscribes the executor to the engine's events.
func (x *Executor) Start() { x.engine.SubscribeEvents(x.onEvent) }

// Wait waits for every turn in flight to finish.
func (x *Executor) Wait() { x.wg.Wait() }

// Close cancels every turn in flight and waits for them; later events are ignored.
func (x *Executor) Close() {
	x.mu.Lock()
	x.closed = true
	x.mu.Unlock()
	x.cancel()
	x.wg.Wait()
}

func (x *Executor) onEvent(ev collabwire.CollabEvent) {
	switch ev.Kind {
	case collabwire.CollabEventKindTurnIssued:
		x.mu.Lock()
		if x.closed {
			x.mu.Unlock()
			return
		}
		x.wg.Add(1)
		x.mu.Unlock()
		go func() {
			defer x.wg.Done()
			x.runTurn(ev.GroupID, ev.RunID, ev.TurnID)
		}()
	case collabwire.CollabEventKindOwnerTakeover, collabwire.CollabEventKindRunStopped:
		if ev.RunID != "" {
			x.revoke(ev.RunID)
		}
	}
}

// revoke cancels any turn in flight on runID, and tells any already-dispatched member to stop.
func (x *Executor) revoke(runID collabwire.GroupRunID) {
	type target struct {
		turn       *inflightTurn
		cancelTurn bool
	}
	var targets []target
	x.mu.Lock()
	for _, t := range x.inflight[runID] {
		if t.revoked {
			continue
		}
		t.revoked = true
		targets = append(targets, target{turn: t, cancelTurn: t.dispatched})
	}
	x.mu.Unlock()
	for _, tg := range targets {
		if tg.cancelTurn {
			if c, ok := x.transport.(TurnCanceler); ok {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(x.ctx), cancelTimeout)
				if err := c.CancelTurn(ctx, tg.turn.member, tg.turn.permit); err != nil {
					x.logf("collab: cancelling turn %s of %s: %v", tg.turn.permit.TurnID, tg.turn.member.ParticipantID, err)
				}
				cancel()
			}
		}
		tg.turn.cancel()
	}
}

func (x *Executor) runTurn(groupID collabwire.GroupID, runID collabwire.GroupRunID, turnID collabwire.GroupTurnID) {
	ctx := x.ctx
	run, err := x.engine.GetRun(ctx, runID)
	if err != nil || run.GroupID != groupID || run.ActiveTurn == nil || run.ActiveTurn.TurnID != turnID {
		return // the turn moved on before it could be dispatched
	}
	permit := *run.ActiveTurn
	member, ok, err := x.engine.store.GetMember(ctx, groupID, permit.SpeakerID)
	if err != nil || !ok {
		x.abandon(permit, collabwire.RunStopReasonDispatchFailed, "member left the group")
		return
	}
	if member.Kind == collabwire.ParticipantKindHuman || requiresOwnerDraftRelay(member) {
		return // people answer for themselves; draft-relay members go through the owner
	}
	budget, err := x.engine.TurnBudgetFor(ctx, permit)
	if err != nil {
		x.abandon(permit, collabwire.RunStopReasonDispatchFailed, "could not read budget")
		return
	}
	if !budget.Allowed {
		x.abandon(permit, collabwire.RunStopReasonCausalBudgetExhausted, "group budget exhausted")
		return
	}
	pack, err := x.engine.BuildTurnContext(ctx, permit)
	if err != nil {
		x.abandon(permit, collabwire.RunStopReasonDispatchFailed, "could not build context")
		return // AbandonTurn ignores revoked permits
	}
	members, err := x.engine.ListMembers(ctx, groupID)
	if err != nil {
		x.abandon(permit, collabwire.RunStopReasonDispatchFailed, "could not read seats")
		return
	}
	g, err := x.engine.GetGroup(ctx, groupID)
	if err != nil || g.ActiveRunID != runID || g.Epoch != permit.Epoch {
		x.abandon(permit, collabwire.RunStopReasonDispatchInterrupted, "group changed")
		return
	}
	prompt := RenderTurnPrompt(g, member, members, pack)

	turnCtx, cancel := context.WithDeadline(ctx, budget.Deadline)
	defer cancel()
	t := &inflightTurn{permit: permit, member: member, cancel: cancel}
	if !x.track(t) {
		return
	}
	defer x.untrack(t)

	out, err := x.transport.DispatchTurn(turnCtx, collabwire.TurnDispatchRequest{Permit: permit, Member: member, Context: pack, Prompt: prompt})
	x.mu.Lock()
	t.dispatched = false
	revoked := t.revoked
	x.mu.Unlock()

	text := strings.TrimSpace(out.Text)
	if !revoked && errors.Is(turnCtx.Err(), context.DeadlineExceeded) {
		err = context.DeadlineExceeded
	}
	if err != nil {
		if revoked || x.ctx.Err() != nil {
			return // the owner stopped it: nothing to file
		}
		reason := collabwire.RunStopReasonDispatchFailed
		if errors.Is(err, context.DeadlineExceeded) {
			reason = collabwire.RunStopReasonTimeoutGuardrail
		} else if errors.Is(err, ErrDispatchDenied) {
			reason = collabwire.RunStopReasonDispatchDenied
		}
		x.logf("collab: turn %s of %s: %v", permit.TurnID, member.ParticipantID, err)
		x.abandon(permit, reason, err.Error())
		return
	}
	if text == "" {
		x.abandon(permit, collabwire.RunStopReasonDispatchFailed, "empty answer")
		return
	}
	tokens := out.Tokens
	if tokens <= 0 {
		tokens = EstimateTokens(prompt) + EstimateTokens(text)
	}
	submitCtx, submitCancel := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
	defer submitCancel()
	res, err := x.engine.SubmitTurn(submitCtx, collabwire.SubmitTurnRequest{
		Permit:       permit,
		Text:         text,
		EvidenceRefs: out.EvidenceRefs,
		Tokens:       tokens,
		ClientID:     wireids.ClientMsgID("turn:" + string(permit.TurnID)),
	})
	if err != nil {
		x.logf("collab: submitting turn %s of %s: %v", permit.TurnID, member.ParticipantID, err)
		x.abandon(permit, collabwire.RunStopReasonDispatchFailed, "could not save answer")
		return
	}
	if res.Quarantined {
		x.logf("collab: turn %s of %s answered after the owner took over; filed as a late reply", permit.TurnID, member.ParticipantID)
	}
}

func (x *Executor) track(t *inflightTurn) bool {
	permit, runID := t.permit, t.permit.RunID
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		return false
	}
	// Reserve through the outcome commit. An event replay while approval is pending or while the
	// receipt is being saved must never issue a second outbound request.
	if x.inflight[runID][permit.TurnID] != nil {
		x.mu.Unlock()
		return false
	}
	if x.inflight[runID] == nil {
		x.inflight[runID] = map[collabwire.GroupTurnID]*inflightTurn{}
	}
	x.inflight[runID][permit.TurnID] = t
	x.mu.Unlock()
	// Re-verify the permit after registering in x.inflight: any takeover or stop that ran before registration
	// already updated the run in the engine, and any that runs after registration marks t.revoked under x.mu.
	curRun, err := x.engine.GetRun(x.ctx, runID)
	if err != nil || curRun.GroupID != permit.GroupID || curRun.ActiveTurn == nil || !collabwire.PermitMatches(*curRun.ActiveTurn, permit) {
		x.untrack(t)
		return false
	}
	x.mu.Lock()
	if x.closed || t.revoked {
		x.mu.Unlock()
		x.untrack(t)
		return false
	}
	t.dispatched = true
	x.mu.Unlock()

	return true
}

func (x *Executor) untrack(t *inflightTurn) {
	x.mu.Lock()
	defer x.mu.Unlock()
	p := t.permit
	if turns := x.inflight[p.RunID]; turns != nil && turns[p.TurnID] == t {
		delete(turns, p.TurnID)
		if len(turns) == 0 {
			delete(x.inflight, p.RunID)
		}
	}
}

func (x *Executor) abandon(permit collabwire.TurnPermit, reason collabwire.RunStopReason, why string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(x.ctx), cancelTimeout)
	defer cancel()
	if stopped, err := x.engine.AbandonTurn(ctx, permit, reason); err != nil {
		x.logf("collab: stopping run %s after turn %s (%s): %v", permit.RunID, permit.TurnID, why, err)
	} else if stopped {
		x.logf("collab: stopped run %s after turn %s: %s", permit.RunID, permit.TurnID, why)
	}
}

// RenderTurnPrompt is the prompt a member gets for its turn: the group, its seat, the run and turn, and the group's
// own recent messages with where each came from. Nothing from outside the group goes in.
func RenderTurnPrompt(g collabwire.Group, member collabwire.GroupMember, members []collabwire.GroupMember, pack collabwire.TurnContextPack) string {
	names := map[collabwire.ParticipantID]string{}
	var ids []string
	for _, m := range members {
		names[m.ParticipantID] = m.DisplayName
		if m.ParticipantID != member.ParticipantID && m.Kind != collabwire.ParticipantKindHuman && m.Role != collabwire.GroupMemberRoleObserver {
			ids = append(ids, string(m.ParticipantID))
		}
	}
	slices.Sort(ids)
	line := func(m collabwire.GroupMessage) prompts.CollabTurnLine {
		sender := m.SenderName
		if sender == "" {
			sender = names[m.SenderID]
		}
		l := prompts.CollabTurnLine{ID: string(m.ID), Revision: max(1, m.Revision), RunID: string(m.RunID), Sender: sender, Text: m.Text}
		// Only the annotations on the current revision: an older revision's do not carry over.
		for _, a := range collabwire.ActiveAnnotationsForRevision(m) {
			by := names[a.ActorID]
			if by == "" {
				by = string(a.ActorID)
			}
			l.Notes = append(l.Notes, prompts.CollabTurnNote{ID: string(a.ID), Kind: string(a.Kind), By: by, Text: a.Text})
		}
		return l
	}
	t := prompts.CollabTurn{
		GroupName:   pack.GroupName,
		Topic:       pack.Topic,
		SpeakerName: member.DisplayName,
		Role:        string(member.Role),
		RunID:       string(pack.Permit.RunID),
		Round:       pack.Permit.Round,
		TurnID:      string(pack.Permit.TurnID),
		Agenda:      pack.Agenda,
		Evidence:    pack.EvidenceRefs,
		Members:     ids,
	}
	if t.GroupName == "" {
		t.GroupName = g.Name
	}
	if pack.ReferencedMessage != nil {
		l := line(*pack.ReferencedMessage)
		t.Referenced = &l
	}
	for _, m := range pack.RecentMessages {
		if m.Kind == collabwire.GroupMessageKindRelayDraft {
			continue
		}
		t.Messages = append(t.Messages, line(m))
	}
	return prompts.RenderCollabTurn(t)
}
