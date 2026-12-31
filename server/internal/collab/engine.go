package collab

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/collabwire"
)

// EngineOption configures an Engine instance.
type EngineOption func(*Engine)

// EventListener and MessagingChangedSink are aliases of the collabport contract
// types in port.go, so *Engine satisfies collabport.Engine across the boundary.

// WithClock overrides the wall clock used for timestamps, TurnPermit expiry, and timeout guardrails.
func WithClock(clock func() time.Time) EngineOption {
	return func(e *Engine) {
		if clock != nil {
			e.clock = clock
		}
	}
}

// WithEventListener subscribes fn to all domain CollabEvents emitted by the Engine.
func WithEventListener(fn EventListener) EngineOption {
	return func(e *Engine) {
		if fn != nil {
			e.listeners = append(e.listeners, fn)
		}
	}
}

// WithMessagingChangedSink bridges group/message/run mutations to Persona's messaging.changed push pipeline.
func WithMessagingChangedSink(fn MessagingChangedSink) EngineOption {
	return func(e *Engine) {
		if fn != nil {
			e.messagingSinks = append(e.messagingSinks, fn)
		}
	}
}

const maxRevokedPermits = 512

type revokedPermitBook struct {
	mu      sync.RWMutex
	entries map[collabwire.GroupRunID]*collabwire.TurnPermit
	order   []collabwire.GroupRunID
}

func (b *revokedPermitBook) record(runID collabwire.GroupRunID, permit *collabwire.TurnPermit) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = make(map[collabwire.GroupRunID]*collabwire.TurnPermit)
	}
	if _, exists := b.entries[runID]; !exists {
		for len(b.order) >= maxRevokedPermits {
			evict := b.order[0]
			delete(b.entries, evict)
			b.order[0] = ""
			b.order = b.order[1:]
		}
		if cap(b.order) > 2*maxRevokedPermits {
			b.order = slices.Clone(b.order)
		}
		b.order = append(b.order, runID)
	}
	if permit == nil {
		b.entries[runID] = nil
		return
	}
	cp := *permit
	b.entries[runID] = &cp
}

func (b *revokedPermitBook) lookup(runID collabwire.GroupRunID) (*collabwire.TurnPermit, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	p, ok := b.entries[runID]
	if !ok || p == nil {
		return nil, ok
	}
	cp := *p
	return &cp, true
}

func (b *revokedPermitBook) load(entries map[collabwire.GroupRunID]*collabwire.TurnPermit, order []collabwire.GroupRunID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(entries) == 0 {
		return
	}
	b.entries = make(map[collabwire.GroupRunID]*collabwire.TurnPermit, len(entries))
	b.order = make([]collabwire.GroupRunID, 0, len(entries))
	seen := make(map[collabwire.GroupRunID]bool, len(entries))
	for _, runID := range order {
		permit, ok := entries[runID]
		if !ok || seen[runID] {
			continue
		}
		seen[runID] = true
		b.order = append(b.order, runID)
		if permit == nil {
			b.entries[runID] = nil
		} else {
			cp := *permit
			b.entries[runID] = &cp
		}
	}
	for runID, permit := range entries {
		if seen[runID] {
			continue
		}
		b.order = append(b.order, runID)
		if permit == nil {
			b.entries[runID] = nil
		} else {
			cp := *permit
			b.entries[runID] = &cp
		}
	}
}

type revokedPermitStore interface {
	RecordRevokedPermit(ctx context.Context, runID collabwire.GroupRunID, permit *collabwire.TurnPermit) error
	LoadRevokedPermits(ctx context.Context) (map[collabwire.GroupRunID]*collabwire.TurnPermit, []collabwire.GroupRunID, error)
}

// Engine coordinates virtual collaboration groups, Run.policy state machines (linear and roundtable), single-turn
// TurnPermit tokens, owner takeover epochs, and the formal OrgNode / ReportingEdge / OKR graph.
type Engine struct {
	mu               sync.RWMutex
	store            Store
	clock            func() time.Time
	seq              atomic.Uint64
	policies         map[collabwire.RunPolicyMode]PolicyKernel
	revokedPermits   revokedPermitBook
	listeners        []EventListener
	messagingSinks   []MessagingChangedSink
	pendingEvents    []collabwire.CollabEvent
	pendingMessaging []wire.MessagingChanged
	reviewRunner     ReviewRunner
	budget           collabwire.GroupBudget
	budgetUsage      map[collabwire.GroupID]collabwire.BudgetUsage // when the store keeps none (budget.go)
}

// NewEngine constructs an Engine backed by store, seeding its ID sequence from any persisted state in store.
func NewEngine(store Store, opts ...EngineOption) *Engine {
	if store == nil {
		store = NewMemoryStore()
	}
	e := &Engine{
		store:    store,
		clock:    func() time.Time { return time.Now().UTC() },
		policies: defaultPolicyRegistry(),
		budget:   collabwire.NormalizedBudget(collabwire.GroupBudget{}),
	}
	if seed := seedStoreSeq(store); seed > 0 {
		e.seq.Store(seed)
	}
	if rs, ok := store.(revokedPermitStore); ok {
		if entries, order, err := rs.LoadRevokedPermits(context.Background()); err == nil {
			e.revokedPermits.load(entries, order)
		}
	}
	for _, opt := range opts {
		if opt != nil {
			opt(e)
		}
	}
	return e
}

// SubscribeMessagingChanged registers an additional sink for wire.MessagingChanged events at runtime.
func (e *Engine) SubscribeMessagingChanged(fn MessagingChangedSink) {
	if fn == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.messagingSinks = append(e.messagingSinks, fn)
}

// SubscribeEvents registers an additional listener for structured CollabEvents at runtime.
func (e *Engine) SubscribeEvents(fn EventListener) {
	if fn == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.listeners = append(e.listeners, fn)
}

func (e *Engine) now() time.Time {
	return e.clock().UTC()
}

func (e *Engine) nextID(prefix string) string {
	n := e.seq.Add(1)
	return fmt.Sprintf("%s_%06d", prefix, n)
}

func (e *Engine) lock() func() {
	e.mu.Lock()
	return func() {
		events := e.pendingEvents
		messaging := e.pendingMessaging
		e.pendingEvents = nil
		e.pendingMessaging = nil
		var listeners []EventListener
		var sinks []MessagingChangedSink
		if len(events) > 0 {
			listeners = slices.Clone(e.listeners)
		}
		if len(events) > 0 || len(messaging) > 0 {
			sinks = slices.Clone(e.messagingSinks)
		}
		e.mu.Unlock()
		for _, ev := range events {
			for _, fn := range listeners {
				fn(ev)
			}
			if ev.GroupID != "" {
				changed := wire.MessagingChanged{
					Source:        collabwire.MessagingSourceID,
					Conversations: []string{string(ev.GroupID)},
				}
				for _, sink := range sinks {
					sink(changed)
				}
			}
		}
		for _, changed := range messaging {
			for _, sink := range sinks {
				sink(changed)
			}
		}
	}
}

func (e *Engine) emit(ev collabwire.CollabEvent) {
	e.pendingEvents = append(e.pendingEvents, ev)
}

func (e *Engine) emitMessagingChanged(changed wire.MessagingChanged) {
	e.pendingMessaging = append(e.pendingMessaging, changed)
}

// RegisterPolicyKernel installs or overrides a PolicyKernel implementation for its mode.
func (e *Engine) RegisterPolicyKernel(kernel PolicyKernel) {
	if kernel == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.policies[kernel.Mode()] = kernel
}

func (e *Engine) policyKernel(mode collabwire.RunPolicyMode) PolicyKernel {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.policies[mode]
}

// CreateGroup initializes a new virtual collaboration group with Epoch=1 and normalized DefaultPolicy.
func (e *Engine) CreateGroup(ctx context.Context, req collabwire.CreateGroupRequest) (collabwire.Group, error) {
	defer e.lock()()
	return e.createGroupLocked(ctx, req)
}

// CreateGroupWithMembers creates a group and its first members as one change: either all of it is saved, or, when
// any step or save fails, none of it is (the store's snapshot rolls back and no event goes out), so a failed write
// can never leave a group without its owner or with only some of its members.
func (e *Engine) CreateGroupWithMembers(ctx context.Context, req collabwire.CreateGroupRequest, members []collabwire.AddMemberRequest) (collabwire.Group, []collabwire.GroupMember, error) {
	defer e.lock()()
	if req.ID == "" {
		req.ID = collabwire.GroupID(e.nextID("grp"))
	}
	for i := range members {
		members[i].GroupID = req.ID
		if err := collabwire.CheckMemberFields(members[i]); err != nil {
			return collabwire.Group{}, nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
	}
	var (
		g   collabwire.Group
		out []collabwire.GroupMember
	)
	err := e.commitTurnChange(func() error {
		var err error
		if g, err = e.createGroupLocked(ctx, req); err != nil {
			return err
		}
		for _, m := range members {
			added, err := e.addMemberLocked(ctx, m)
			if err != nil {
				return err
			}
			out = append(out, added)
		}
		return nil
	})
	if err != nil {
		return collabwire.Group{}, nil, err
	}
	return g, out, nil
}

// atomicStore is a Store that can save several changes as one (MemoryStore can): fn's changes are saved together
// when it returns nil, and none of them is kept when it, or the save, fails.
type atomicStore interface {
	Atomically(fn func() error) error
}

// atomically runs fn as one change of the store when it can; a store that cannot keeps each change as it is made.
func (e *Engine) atomically(fn func() error) error {
	if as, ok := e.store.(atomicStore); ok {
		return as.Atomically(fn)
	}
	return fn()
}

func (e *Engine) createGroupLocked(ctx context.Context, req collabwire.CreateGroupRequest) (collabwire.Group, error) {
	if err := collabwire.CheckGroupFields(req.Name, req.Topic); err != nil {
		return collabwire.Group{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := collabwire.CheckRunPolicy(req.DefaultPolicy); err != nil {
		return collabwire.Group{}, fmt.Errorf("%w: %v", ErrInvalidPolicy, err)
	}
	if req.ID != "" {
		if err := collabwire.CheckGroupID(req.ID); err != nil {
			return collabwire.Group{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		return collabwire.Group{}, fmt.Errorf("%w: group name is required", ErrInvalidInput)
	}
	vis := req.Visibility
	if vis == "" {
		vis = collabwire.GroupVisibilityPrivate
	}
	if !vis.Valid() {
		return collabwire.Group{}, fmt.Errorf("%w: invalid visibility %q", ErrInvalidInput, vis)
	}
	policy := collabwire.NormalizedPolicy(req.DefaultPolicy)
	if !policy.Mode.Valid() {
		return collabwire.Group{}, fmt.Errorf("%w: unsupported run policy mode %q", ErrInvalidPolicy, policy.Mode)
	}
	id := req.ID
	if id == "" {
		id = collabwire.GroupID(e.nextID("grp"))
	}
	if _, exists, err := e.store.GetGroup(ctx, id); err != nil {
		return collabwire.Group{}, err
	} else if exists {
		return collabwire.Group{}, fmt.Errorf("%w: group %s", ErrDuplicateEntity, id)
	}
	now := e.now()
	g := collabwire.Group{
		ID:            id,
		Name:          name,
		Topic:         strings.TrimSpace(req.Topic),
		Visibility:    vis,
		Pinned:        req.Pinned,
		Muted:         req.Muted,
		DefaultPolicy: policy,
		Epoch:         1,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := e.store.PutGroup(ctx, g); err != nil {
		return collabwire.Group{}, err
	}
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindGroupCreated,
		GroupID: g.ID,
		Epoch:   g.Epoch,
		Detail:  "created group " + g.Name,
		At:      now,
	})
	return g, nil
}

// GetGroup retrieves a collaboration group by ID.
func (e *Engine) GetGroup(ctx context.Context, id collabwire.GroupID) (collabwire.Group, error) {
	g, ok, err := e.store.GetGroup(ctx, id)
	if err != nil {
		return collabwire.Group{}, err
	}
	if !ok {
		return collabwire.Group{}, fmt.Errorf("%w: group %s", ErrNotFound, id)
	}
	return g, nil
}

// ListGroups lists all collaboration groups ordered by most recent activity.
func (e *Engine) ListGroups(ctx context.Context) ([]collabwire.Group, error) {
	return e.store.ListGroups(ctx)
}

// SetGroupPinned updates the pinned flag of a collaboration group and notifies Messages tab subscribers.
func (e *Engine) SetGroupPinned(ctx context.Context, groupID collabwire.GroupID, pinned bool) (collabwire.Group, error) {
	defer e.lock()()

	g, ok, err := e.store.GetGroup(ctx, groupID)
	if err != nil {
		return collabwire.Group{}, err
	}
	if !ok {
		return collabwire.Group{}, fmt.Errorf("%w: group %s", ErrNotFound, groupID)
	}
	g.Pinned = pinned
	g.UpdatedAt = e.now()
	if err := e.store.PutGroup(ctx, g); err != nil {
		return collabwire.Group{}, err
	}
	e.emitMessagingChanged(wire.MessagingChanged{
		Source:        collabwire.MessagingSourceID,
		Conversations: []string{string(groupID)},
	})
	return g, nil
}

// AddMember registers or updates a human, Persona agent, coding agent, direction leader, or personal agent in a group.
func (e *Engine) AddMember(ctx context.Context, req collabwire.AddMemberRequest) (collabwire.GroupMember, error) {
	defer e.lock()()
	return e.addMemberLocked(ctx, req)
}

// JoinMember is the public invite operation. Only the internal membership manager can update a seat.
// Reusing an ID must not redirect an approved request or a draft that is already on screen.
func (e *Engine) JoinMember(ctx context.Context, req collabwire.AddMemberRequest) (collabwire.GroupMember, error) {
	defer e.lock()()
	if _, exists, err := e.store.GetMember(ctx, req.GroupID, req.ParticipantID); err != nil {
		return collabwire.GroupMember{}, err
	} else if exists {
		return collabwire.GroupMember{}, ErrDuplicateEntity
	}
	return e.addMemberLocked(ctx, req)
}

func (e *Engine) addMemberLocked(ctx context.Context, req collabwire.AddMemberRequest) (collabwire.GroupMember, error) {
	if err := collabwire.CheckMemberFields(req); err != nil {
		return collabwire.GroupMember{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if req.GroupID == "" || req.ParticipantID == "" || strings.TrimSpace(req.DisplayName) == "" {
		return collabwire.GroupMember{}, fmt.Errorf("%w: group_id, participant_id, and display_name are required", ErrInvalidInput)
	}
	if _, ok, err := e.store.GetGroup(ctx, req.GroupID); err != nil {
		return collabwire.GroupMember{}, err
	} else if !ok {
		return collabwire.GroupMember{}, fmt.Errorf("%w: group %s", ErrNotFound, req.GroupID)
	}
	kind := req.Kind
	if kind == "" {
		kind = collabwire.ParticipantKindPersonaAgent
	}
	if !kind.Valid() {
		return collabwire.GroupMember{}, fmt.Errorf("%w: invalid participant kind %q", ErrInvalidInput, kind)
	}
	role := req.Role
	if role == "" {
		role = collabwire.GroupMemberRoleMember
	}
	if !role.Valid() {
		return collabwire.GroupMember{}, fmt.Errorf("%w: invalid member role %q", ErrInvalidInput, role)
	}
	binding := req.Binding
	if binding.EndpointKind == "" {
		switch kind {
		case collabwire.ParticipantKindHuman:
			binding.EndpointKind = collabwire.BindingEndpointKindHumanDevice
		case collabwire.ParticipantKindCodingAgent:
			binding.EndpointKind = collabwire.BindingEndpointKindCodingA2a
		case collabwire.ParticipantKindPersonalAgent:
			binding.EndpointKind = collabwire.BindingEndpointKindEnsembleRelay
		default:
			binding.EndpointKind = collabwire.BindingEndpointKindPersonaConversation
		}
	}
	if !binding.EndpointKind.Valid() {
		return collabwire.GroupMember{}, fmt.Errorf("%w: invalid endpoint kind %q", ErrInvalidInput, binding.EndpointKind)
	}
	existing, exists, err := e.store.GetMember(ctx, req.GroupID, req.ParticipantID)
	if err != nil {
		return collabwire.GroupMember{}, err
	}
	now := e.now()
	joinedAt := now
	if exists && !existing.JoinedAt.IsZero() {
		joinedAt = existing.JoinedAt
	}
	member := collabwire.GroupMember{
		GroupID:       req.GroupID,
		ParticipantID: req.ParticipantID,
		DisplayName:   strings.TrimSpace(req.DisplayName),
		Avatar:        req.Avatar,
		Kind:          kind,
		Role:          role,
		Binding:       binding,
		JoinedAt:      joinedAt,
	}
	if err := e.store.PutMember(ctx, member); err != nil {
		return collabwire.GroupMember{}, err
	}
	if !exists {
		e.emit(collabwire.CollabEvent{
			Kind:    collabwire.CollabEventKindMemberJoined,
			GroupID: req.GroupID,
			Detail:  fmt.Sprintf("member %s (%s) joined", member.ParticipantID, member.Kind),
			At:      now,
		})
	}
	return member, nil
}

// ListMembers returns all members of groupID.
func (e *Engine) ListMembers(ctx context.Context, groupID collabwire.GroupID) ([]collabwire.GroupMember, error) {
	return e.store.ListMembers(ctx, groupID)
}

// ListRuns lists a group's runs, oldest first.
func (e *Engine) ListRuns(ctx context.Context, groupID collabwire.GroupID) ([]collabwire.GroupRun, error) {
	if _, ok, err := e.store.GetGroup(ctx, groupID); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("%w: group %s", ErrNotFound, groupID)
	}
	return e.store.ListRunsByGroup(ctx, groupID)
}

// GetRun retrieves a GroupRun by ID.
func (e *Engine) GetRun(ctx context.Context, runID collabwire.GroupRunID) (collabwire.GroupRun, error) {
	r, ok, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s", ErrNotFound, runID)
	}
	return r, nil
}

// PostMessage appends a human/member message to a group's independent log.
//
// Core invariant ("visibility does not wake agents"):
//   - Plain messages without @-mentions never wake any agent.
//   - In linear mode, explicit @-mentions schedule eligible agents serially (issuing at most ONE active TurnPermit at a
//     time), while personal agents lacking safe structured reply/non-impersonating send degrade to owner-confirmed
//     relay_draft entries.
func (e *Engine) PostMessage(ctx context.Context, req collabwire.PostMessageRequest) (collabwire.PostMessageResult, error) {
	defer e.lock()()
	return e.commitPostLocked(ctx, req, true)
}

// The owner message and its permit must survive or roll back together. Otherwise a retry could
// find the client ID of a saved message whose turn was never issued.
func (e *Engine) commitPostLocked(ctx context.Context, req collabwire.PostMessageRequest, parse bool) (out collabwire.PostMessageResult, err error) {
	err = e.commitTurnChange(func() error {
		var writeErr error
		out, writeErr = e.postMessageLocked(ctx, req, parse)
		return writeErr
	})
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	return out, nil
}

// Publish no claim, delivery or follow-up event until the matching snapshot is durable.
func (e *Engine) commitTurnChange(change func() error) error {
	events, messaging := len(e.pendingEvents), len(e.pendingMessaging)
	committed := false
	defer func() {
		if !committed {
			clear(e.pendingEvents[events:])
			clear(e.pendingMessaging[messaging:])
			e.pendingEvents = e.pendingEvents[:events]
			e.pendingMessaging = e.pendingMessaging[:messaging]
		}
	}()
	if err := e.atomically(change); err != nil {
		return err
	}
	committed = true
	return nil
}

func (e *Engine) postMessageLocked(ctx context.Context, req collabwire.PostMessageRequest, parseTextMentions bool) (collabwire.PostMessageResult, error) {
	g, ok, err := e.store.GetGroup(ctx, req.GroupID)
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	if !ok {
		return collabwire.PostMessageResult{}, fmt.Errorf("%w: group %s", ErrNotFound, req.GroupID)
	}
	sender, isMember, err := e.store.GetMember(ctx, req.GroupID, req.SenderID)
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	if !isMember {
		return collabwire.PostMessageResult{}, fmt.Errorf("%w: %s in %s", ErrNotGroupMember, req.SenderID, req.GroupID)
	}

	members, err := e.store.ListMembers(ctx, req.GroupID)
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	mentionText := ""
	if parseTextMentions {
		mentionText = req.Text
	}
	mentions := resolveMentions(mentionText, req.Mentions, members)

	now := e.now()
	msg := collabwire.GroupMessage{
		ID:           collabwire.GroupMessageID(e.nextID("msg")),
		GroupID:      req.GroupID,
		Epoch:        g.Epoch,
		Revision:     1,
		SenderID:     sender.ParticipantID,
		SenderName:   sender.DisplayName,
		SenderKind:   sender.Kind,
		Kind:         collabwire.GroupMessageKindStatement,
		Text:         req.Text,
		Mentions:     mentions,
		ReplyTo:      req.ReplyTo,
		EvidenceRefs: slices.Clone(req.EvidenceRefs),
		ClientID:     req.ClientID,
		CreatedAt:    now,
	}
	stored, dedupeHit, err := e.store.AppendMessage(ctx, msg)
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	if dedupeHit {
		if stored.SenderID != req.SenderID || stored.TurnID != "" {
			return collabwire.PostMessageResult{}, ErrDuplicateEntity
		}
		var activeRun *collabwire.GroupRun
		if g.ActiveRunID != "" {
			if r, found, err := e.store.GetRun(ctx, g.ActiveRunID); err == nil && found {
				activeRun = &r
			}
		}
		return collabwire.PostMessageResult{
			Message:   stored,
			Run:       activeRun,
			DedupeHit: true,
		}, nil
	}

	e.emit(collabwire.CollabEvent{
		Kind:      collabwire.CollabEventKindMessageAppended,
		GroupID:   g.ID,
		MessageID: stored.ID,
		Epoch:     g.Epoch,
		At:        now,
	})

	// Visibility alone never wakes agents: without mentions, return immediately.
	if len(mentions) == 0 {
		return collabwire.PostMessageResult{Message: stored}, nil
	}
	if g.ActiveRunID != "" {
		existingRun, found, err := e.store.GetRun(ctx, g.ActiveRunID)
		if err != nil {
			return collabwire.PostMessageResult{}, err
		}
		// Reconcile against any in-flight run (running linear, running roundtable, or draft_agenda/queued roundtable)
		// without spawning a parallel run or overwriting g.ActiveRunID. waiting_decision remains replaceable below.
		if found && (existingRun.Status == collabwire.GroupRunStatusRunning || existingRun.Status == collabwire.GroupRunStatusQueued) {
			if existingRun.Status == collabwire.GroupRunStatusRunning &&
				existingRun.Policy.Mode == collabwire.RunPolicyModeLinear {
				return e.reconcileLinearMentionLocked(ctx, &g, &existingRun, stored, mentions, members, now)
			}
			return collabwire.PostMessageResult{Message: stored, Run: &existingRun}, nil
		}
	}

	autonomousTargets, relayDrafts, err := e.partitionMentionTargetsLocked(ctx, g, stored.ID, mentions, members, now)
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	if len(autonomousTargets) == 0 {
		return collabwire.PostMessageResult{
			Message:     stored,
			RelayDrafts: relayDrafts,
		}, nil
	}

	policy := g.DefaultPolicy
	policy.Mode = collabwire.RunPolicyModeLinear
	policy = collabwire.NormalizedPolicy(policy)

	runID := collabwire.GroupRunID(e.nextID("run"))
	deadline := now.Add(time.Duration(policy.MaxWallClockMs) * time.Millisecond)
	firstSpeaker := autonomousTargets[0]
	restQueue := slices.Clone(autonomousTargets[1:])
	permit := e.issuePermitLocked(g.ID, runID, g.Epoch, firstSpeaker, 1, now, deadline)

	run := collabwire.GroupRun{
		ID:           runID,
		GroupID:      g.ID,
		Topic:        firstNonEmpty(g.Topic, truncateRunes(req.Text, 120)),
		Status:       collabwire.GroupRunStatusRunning,
		Policy:       policy,
		Epoch:        g.Epoch,
		CurrentRound: 1,
		CausalHops:   0,
		ActiveTurn:   &permit,
		PendingQueue: restQueue,
		StartedAt:    now,
		DeadlineAt:   deadline,
		UpdatedAt:    now,
	}
	stored.RunID = run.ID
	if err := e.store.UpdateMessage(ctx, stored); err != nil {
		return collabwire.PostMessageResult{}, err
	}
	if err := e.store.PutRun(ctx, run); err != nil {
		return collabwire.PostMessageResult{}, err
	}
	g.ActiveRunID = run.ID
	g.UpdatedAt = now
	if err := e.store.PutGroup(ctx, g); err != nil {
		return collabwire.PostMessageResult{}, err
	}

	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindRunStarted,
		GroupID: g.ID,
		RunID:   run.ID,
		Epoch:   run.Epoch,
		Detail:  "started linear run",
		At:      now,
	})
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindTurnIssued,
		GroupID: g.ID,
		RunID:   run.ID,
		TurnID:  permit.TurnID,
		Epoch:   permit.Epoch,
		Detail:  "issued linear turn to " + string(permit.SpeakerID),
		At:      now,
	})
	return collabwire.PostMessageResult{
		Message:     stored,
		Run:         &run,
		RelayDrafts: relayDrafts,
	}, nil
}

// reconcileLinearMentionLocked merges a new @-mention message into an already-running linear run without spawning a
// parallel run, overwriting g.ActiveRunID, resetting CausalHops/ping-pong/wall-clock guardrails, or issuing a second
// concurrent TurnPermit.
func (e *Engine) reconcileLinearMentionLocked(
	ctx context.Context,
	g *collabwire.Group,
	run *collabwire.GroupRun,
	stored collabwire.GroupMessage,
	mentions []collabwire.ParticipantID,
	members []collabwire.GroupMember,
	now time.Time,
) (collabwire.PostMessageResult, error) {
	if !run.DeadlineAt.IsZero() && now.After(run.DeadlineAt) {
		if err := e.stopRunWithReasonLocked(ctx, g, run, collabwire.RunStopReasonTimeoutGuardrail, now); err != nil {
			return collabwire.PostMessageResult{}, err
		}
		return collabwire.PostMessageResult{Message: stored, Run: run}, nil
	}

	stored.RunID = run.ID
	if err := e.store.UpdateMessage(ctx, stored); err != nil {
		return collabwire.PostMessageResult{}, err
	}

	autonomousTargets, relayDrafts, err := e.partitionMentionTargetsLocked(ctx, *g, stored.ID, mentions, members, now)
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	if len(autonomousTargets) == 0 {
		return collabwire.PostMessageResult{
			Message:     stored,
			Run:         run,
			RelayDrafts: relayDrafts,
		}, nil
	}

	if stored.SenderKind != collabwire.ParticipantKindHuman {
		run.CausalHops++
		if run.Policy.MaxAutoHandoffs > 0 && run.CausalHops > run.Policy.MaxAutoHandoffs {
			if err := e.stopRunWithReasonLocked(ctx, g, run, collabwire.RunStopReasonCausalBudgetExhausted, now); err != nil {
				return collabwire.PostMessageResult{}, err
			}
			return collabwire.PostMessageResult{Message: stored, Run: run, RelayDrafts: relayDrafts}, nil
		}
		runMessages, err := e.listRunMessagesLocked(ctx, g.ID, run.ID)
		if err != nil {
			return collabwire.PostMessageResult{}, err
		}
		for _, target := range autonomousTargets {
			if run.Policy.MaxPingPongPerPair > 0 &&
				countConsecutivePairPingPongs(runMessages, target) >= run.Policy.MaxPingPongPerPair {
				if err := e.stopRunWithReasonLocked(ctx, g, run, collabwire.RunStopReasonPingPongGuardrail, now); err != nil {
					return collabwire.PostMessageResult{}, err
				}
				return collabwire.PostMessageResult{Message: stored, Run: run, RelayDrafts: relayDrafts}, nil
			}
		}
	}

	changed := false
	for _, target := range autonomousTargets {
		if run.ActiveTurn != nil && run.ActiveTurn.SpeakerID == target {
			continue
		}
		if !slices.Contains(run.PendingQueue, target) {
			run.PendingQueue = append(run.PendingQueue, target)
			changed = true
		}
	}
	var issuedPermit *collabwire.TurnPermit
	if run.ActiveTurn == nil && len(run.PendingQueue) > 0 {
		nextSpeaker := run.PendingQueue[0]
		run.PendingQueue = slices.Clone(run.PendingQueue[1:])
		permit := e.issuePermitLocked(g.ID, run.ID, run.Epoch, nextSpeaker, run.CurrentRound, now, run.DeadlineAt)
		run.ActiveTurn = &permit
		issuedPermit = &permit
		changed = true
	}
	if changed {
		run.UpdatedAt = now
		if err := e.store.PutRun(ctx, *run); err != nil {
			return collabwire.PostMessageResult{}, err
		}
	}
	if issuedPermit != nil {
		e.emit(collabwire.CollabEvent{
			Kind:    collabwire.CollabEventKindTurnIssued,
			GroupID: g.ID,
			RunID:   run.ID,
			TurnID:  issuedPermit.TurnID,
			Epoch:   issuedPermit.Epoch,
			Detail:  "issued linear turn to " + string(issuedPermit.SpeakerID),
			At:      now,
		})
	}
	return collabwire.PostMessageResult{
		Message:     stored,
		Run:         run,
		RelayDrafts: relayDrafts,
	}, nil
}

// SubmitTurn processes an agent or participant turn authorized by a single-turn TurnPermit
// (group_id + run_id + epoch + turn_id):
//   - Duplicate (run_id, epoch, turn_id) replays return the cached SubmitTurnResult (0 duplicate turns).
//   - Turns carrying a stale epoch after an owner Takeover are quarantined with ReturnedAfterTakeover=true and never
//     advance the run (0 post-takeover advances).
//   - Linear handoffs enforce max_auto_handoffs, max_ping_pong_per_pair, and max_wall_clock_ms guardrails.
func (e *Engine) SubmitTurn(ctx context.Context, req collabwire.SubmitTurnRequest) (collabwire.SubmitTurnResult, error) {
	defer e.lock()()
	var result collabwire.SubmitTurnResult
	var submitErr error
	err := e.commitTurnChange(func() error {
		result, submitErr = e.submitTurnLocked(ctx, req)
		if errors.Is(submitErr, ErrGuardrailTripped) {
			return nil // the timeout transition itself must be durable
		}
		return submitErr
	})
	if err != nil {
		return collabwire.SubmitTurnResult{}, err
	}
	return result, submitErr
}

func (e *Engine) submitTurnLocked(ctx context.Context, req collabwire.SubmitTurnRequest) (collabwire.SubmitTurnResult, error) {
	p := req.Permit
	if p.GroupID == "" || p.RunID == "" || p.TurnID == "" || p.SpeakerID == "" {
		return collabwire.SubmitTurnResult{}, fmt.Errorf("%w: incomplete turn permit", ErrInvalidInput)
	}

	g, ok, err := e.store.GetGroup(ctx, p.GroupID)
	if err != nil {
		return collabwire.SubmitTurnResult{}, err
	}
	if !ok {
		return collabwire.SubmitTurnResult{}, fmt.Errorf("%w: group %s", ErrNotFound, p.GroupID)
	}
	run, ok, err := e.store.GetRun(ctx, p.RunID)
	if err != nil {
		return collabwire.SubmitTurnResult{}, err
	}
	if !ok {
		return collabwire.SubmitTurnResult{}, fmt.Errorf("%w: run %s", ErrNotFound, p.RunID)
	}
	if run.GroupID != g.ID {
		return collabwire.SubmitTurnResult{}, fmt.Errorf("%w: run %s does not belong to group %s", ErrNotFound, p.RunID, p.GroupID)
	}
	speaker, isMember, err := e.store.GetMember(ctx, p.GroupID, p.SpeakerID)
	if err != nil {
		return collabwire.SubmitTurnResult{}, err
	}
	if !isMember {
		return collabwire.SubmitTurnResult{}, fmt.Errorf("%w: %s in %s", ErrNotGroupMember, p.SpeakerID, p.GroupID)
	}
	if speaker.Role == collabwire.GroupMemberRoleObserver {
		return collabwire.SubmitTurnResult{}, ErrUnauthorizedSpeaker
	}
	if cached, found, err := e.store.LookupTurnOutcome(ctx, p.RunID, p.Epoch, p.TurnID); err != nil {
		return collabwire.SubmitTurnResult{}, err
	} else if found {
		if cached.Message.GroupID != g.ID || cached.Message.SenderID != p.SpeakerID {
			return collabwire.SubmitTurnResult{}, ErrUnauthorizedSpeaker
		}
		cached.DedupeHit = true
		return cached, nil
	}

	now := e.now()

	// Post-takeover / stale-epoch quarantine (#18605 section 2.1): late remote replies land in the collapsed
	// "returned after takeover" area without advancing the run.
	if run.StopReason == collabwire.RunStopReasonOwnerTakeover && p.Epoch > 0 && p.Epoch < run.Epoch {
		revoked, tracked := e.revokedPermits.lookup(run.ID)
		if !tracked || revoked == nil {
			return collabwire.SubmitTurnResult{}, ErrStaleTurnPermit
		}
		if !collabwire.PermitMatches(*revoked, p) {
			if revoked.SpeakerID != p.SpeakerID {
				return collabwire.SubmitTurnResult{}, ErrUnauthorizedSpeaker
			}
			return collabwire.SubmitTurnResult{}, ErrStaleTurnPermit
		}
		lateMsg := collabwire.GroupMessage{
			ID:                    collabwire.GroupMessageID(e.nextID("msg")),
			GroupID:               g.ID,
			RunID:                 run.ID,
			TurnID:                p.TurnID,
			Round:                 p.Round,
			Epoch:                 p.Epoch,
			Revision:              1,
			SenderID:              speaker.ParticipantID,
			SenderName:            speaker.DisplayName,
			SenderKind:            speaker.Kind,
			Kind:                  collabwire.GroupMessageKindStatement,
			Text:                  req.Text,
			ReplyTo:               req.ReplyTo,
			EvidenceRefs:          slices.Clone(req.EvidenceRefs),
			ReturnedAfterTakeover: true,
			ClientID:              req.ClientID,
			CreatedAt:             now,
		}
		storedLate, _, err := e.store.AppendMessage(ctx, lateMsg)
		if err != nil {
			return collabwire.SubmitTurnResult{}, err
		}
		res := collabwire.SubmitTurnResult{
			Message:     storedLate,
			Run:         run,
			Quarantined: true,
		}
		if err := e.store.RecordTurnOutcome(ctx, p, res); err != nil {
			return collabwire.SubmitTurnResult{}, err
		}
		e.emit(collabwire.CollabEvent{
			Kind:      collabwire.CollabEventKindLateReplyQuarantined,
			GroupID:   g.ID,
			RunID:     run.ID,
			TurnID:    p.TurnID,
			MessageID: storedLate.ID,
			Epoch:     g.Epoch,
			Detail:    "quarantined late turn after owner takeover",
			At:        now,
		})
		return res, nil
	}

	if run.Status != collabwire.GroupRunStatusRunning || run.ActiveTurn == nil {
		return collabwire.SubmitTurnResult{}, ErrStaleTurnPermit
	}
	if !collabwire.PermitMatches(*run.ActiveTurn, p) {
		if run.ActiveTurn.SpeakerID != p.SpeakerID {
			return collabwire.SubmitTurnResult{}, ErrUnauthorizedSpeaker
		}
		return collabwire.SubmitTurnResult{}, ErrStaleTurnPermit
	}

	// Wall-clock timeout guardrail check before accepting the turn.
	if (!run.DeadlineAt.IsZero() && now.After(run.DeadlineAt)) || (!run.ActiveTurn.ExpiresAt.IsZero() && now.After(run.ActiveTurn.ExpiresAt)) {
		run.Status = collabwire.GroupRunStatusStopped
		run.StopReason = collabwire.RunStopReasonTimeoutGuardrail
		run.ActiveTurn = nil
		run.PendingQueue = nil
		run.UpdatedAt = now
		if err := e.store.PutRun(ctx, run); err != nil {
			return collabwire.SubmitTurnResult{}, err
		}
		if g.ActiveRunID == run.ID {
			g.ActiveRunID = ""
			g.UpdatedAt = now
			_ = e.store.PutGroup(ctx, g)
		}
		e.emit(collabwire.CollabEvent{
			Kind:    collabwire.CollabEventKindRunStopped,
			GroupID: g.ID,
			RunID:   run.ID,
			Epoch:   run.Epoch,
			Detail:  string(collabwire.RunStopReasonTimeoutGuardrail),
			At:      now,
		})
		return collabwire.SubmitTurnResult{Run: run}, fmt.Errorf("%w: %s", ErrGuardrailTripped, collabwire.RunStopReasonTimeoutGuardrail)
	}

	members, err := e.store.ListMembers(ctx, g.ID)
	if err != nil {
		return collabwire.SubmitTurnResult{}, err
	}
	mentions := resolveMentions(req.Text, req.Mentions, members)
	// Self-mentions do not hand off to oneself.
	mentions = slices.DeleteFunc(mentions, func(id collabwire.ParticipantID) bool {
		return id == speaker.ParticipantID
	})

	msgKind := collabwire.GroupMessageKindStatement
	if run.Policy.Mode == collabwire.RunPolicyModeLinear && len(mentions) > 0 {
		msgKind = collabwire.GroupMessageKindHandoff
	}

	msg := collabwire.GroupMessage{
		ID:           collabwire.GroupMessageID(e.nextID("msg")),
		GroupID:      g.ID,
		RunID:        run.ID,
		TurnID:       p.TurnID,
		Round:        run.CurrentRound,
		Epoch:        run.Epoch,
		Revision:     1,
		SenderID:     speaker.ParticipantID,
		SenderName:   speaker.DisplayName,
		SenderKind:   speaker.Kind,
		Kind:         msgKind,
		Text:         req.Text,
		Mentions:     mentions,
		ReplyTo:      req.ReplyTo,
		EvidenceRefs: slices.Clone(req.EvidenceRefs),
		ClientID:     req.ClientID,
		CreatedAt:    now,
	}
	storedMsg, duplicate, err := e.store.AppendMessage(ctx, msg)
	if err != nil {
		return collabwire.SubmitTurnResult{}, err
	}
	if duplicate && (storedMsg.SenderID != p.SpeakerID || storedMsg.RunID != p.RunID || storedMsg.TurnID != p.TurnID) {
		return collabwire.SubmitTurnResult{}, ErrDuplicateEntity
	}
	e.emit(collabwire.CollabEvent{
		Kind:      collabwire.CollabEventKindMessageAppended,
		GroupID:   g.ID,
		RunID:     run.ID,
		TurnID:    p.TurnID,
		MessageID: storedMsg.ID,
		Epoch:     run.Epoch,
		At:        now,
	})

	// The group budget (budget.go): the answer is kept, but a group or run over budget hands nothing on.
	tokens := req.Tokens
	if tokens <= 0 {
		tokens = EstimateTokens(req.Text)
	}
	if over, err := e.chargeBudgetLocked(ctx, g.ID, run.ID, tokens, now); err != nil {
		return collabwire.SubmitTurnResult{}, err
	} else if over {
		if err := e.stopRunWithReasonLocked(ctx, &g, &run, collabwire.RunStopReasonCausalBudgetExhausted, now); err != nil {
			return collabwire.SubmitTurnResult{}, err
		}
		res := collabwire.SubmitTurnResult{Message: storedMsg, Run: run}
		if err := e.store.RecordTurnOutcome(ctx, p, res); err != nil {
			return collabwire.SubmitTurnResult{}, err
		}
		return res, nil
	}

	var relayDrafts []collabwire.GroupMessage
	switch run.Policy.Mode {
	case collabwire.RunPolicyModeLinear:
		relayDrafts, err = e.advanceLinearAfterTurnLocked(ctx, &g, &run, storedMsg, mentions, members, now)
		if err != nil {
			return collabwire.SubmitTurnResult{}, err
		}
	case collabwire.RunPolicyModeRoundtable:
		if err := e.advanceRoundtableAfterStatementLocked(ctx, &g, &run, storedMsg.ID, now); err != nil {
			return collabwire.SubmitTurnResult{}, err
		}
	default:
		kernel := e.policies[run.Policy.Mode]
		if kernel != nil {
			run = kernel.Reduce(run, storedMsg, members)
		}
		if len(run.PendingQueue) > 0 {
			nxt := run.PendingQueue[0]
			run.PendingQueue = slices.Clone(run.PendingQueue[1:])
			nextPermit := e.issuePermitLocked(g.ID, run.ID, run.Epoch, nxt, run.CurrentRound, now, run.DeadlineAt)
			run.ActiveTurn = &nextPermit
		} else {
			run.ActiveTurn = nil
			run.Status = collabwire.GroupRunStatusConverged
			run.StopReason = collabwire.RunStopReasonCompleted
			g.ActiveRunID = ""
		}
		run.UpdatedAt = now
		if err := e.store.PutRun(ctx, run); err != nil {
			return collabwire.SubmitTurnResult{}, err
		}
		g.UpdatedAt = now
		if err := e.store.PutGroup(ctx, g); err != nil {
			return collabwire.SubmitTurnResult{}, err
		}
	}

	res := collabwire.SubmitTurnResult{
		Message:     storedMsg,
		Run:         run,
		RelayDrafts: relayDrafts,
	}
	if err := e.store.RecordTurnOutcome(ctx, p, res); err != nil {
		return collabwire.SubmitTurnResult{}, err
	}
	return res, nil
}

func (e *Engine) advanceLinearAfterTurnLocked(
	ctx context.Context,
	g *collabwire.Group,
	run *collabwire.GroupRun,
	storedMsg collabwire.GroupMessage,
	mentions []collabwire.ParticipantID,
	members []collabwire.GroupMember,
	now time.Time,
) ([]collabwire.GroupMessage, error) {
	var relayDrafts []collabwire.GroupMessage
	if len(mentions) > 0 {
		var autoTargets []collabwire.ParticipantID
		var err error
		autoTargets, relayDrafts, err = e.partitionMentionTargetsLocked(ctx, *g, storedMsg.ID, mentions, members, now)
		if err != nil {
			return nil, err
		}
		if len(autoTargets) > 0 {
			run.CausalHops++
			if run.Policy.MaxAutoHandoffs > 0 && run.CausalHops > run.Policy.MaxAutoHandoffs {
				return relayDrafts, e.stopRunWithReasonLocked(ctx, g, run, collabwire.RunStopReasonCausalBudgetExhausted, now)
			}
			runMessages, err := e.listRunMessagesLocked(ctx, g.ID, run.ID)
			if err != nil {
				return nil, err
			}
			for _, target := range autoTargets {
				if run.Policy.MaxPingPongPerPair > 0 &&
					countConsecutivePairPingPongs(runMessages, target) >= run.Policy.MaxPingPongPerPair {
					return relayDrafts, e.stopRunWithReasonLocked(ctx, g, run, collabwire.RunStopReasonPingPongGuardrail, now)
				}
				if !slices.Contains(run.PendingQueue, target) {
					run.PendingQueue = append(run.PendingQueue, target)
				}
			}
		}
	}

	if len(run.PendingQueue) == 0 {
		run.ActiveTurn = nil
		run.Status = collabwire.GroupRunStatusConverged
		run.StopReason = collabwire.RunStopReasonCompleted
		run.UpdatedAt = now
		if err := e.store.PutRun(ctx, *run); err != nil {
			return nil, err
		}
		g.ActiveRunID = ""
		g.UpdatedAt = now
		if err := e.store.PutGroup(ctx, *g); err != nil {
			return nil, err
		}
		e.emit(collabwire.CollabEvent{
			Kind:    collabwire.CollabEventKindRunStopped,
			GroupID: g.ID,
			RunID:   run.ID,
			Epoch:   run.Epoch,
			Detail:  string(collabwire.RunStopReasonCompleted),
			At:      now,
		})
		return relayDrafts, nil
	}

	nextSpeaker := run.PendingQueue[0]
	run.PendingQueue = slices.Clone(run.PendingQueue[1:])
	nextPermit := e.issuePermitLocked(g.ID, run.ID, run.Epoch, nextSpeaker, run.CurrentRound, now, run.DeadlineAt)
	run.ActiveTurn = &nextPermit
	run.UpdatedAt = now
	if err := e.store.PutRun(ctx, *run); err != nil {
		return nil, err
	}
	g.UpdatedAt = now
	if err := e.store.PutGroup(ctx, *g); err != nil {
		return nil, err
	}
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindTurnIssued,
		GroupID: g.ID,
		RunID:   run.ID,
		TurnID:  nextPermit.TurnID,
		Epoch:   nextPermit.Epoch,
		Detail:  "issued linear handoff turn to " + string(nextSpeaker),
		At:      now,
	})
	return relayDrafts, nil
}

func (e *Engine) stopRunWithReasonLocked(ctx context.Context, g *collabwire.Group, run *collabwire.GroupRun, reason collabwire.RunStopReason, now time.Time) error {
	run.ActiveTurn = nil
	run.PendingQueue = nil
	run.Status = collabwire.GroupRunStatusStopped
	run.StopReason = reason
	run.UpdatedAt = now
	if err := e.store.PutRun(ctx, *run); err != nil {
		return err
	}
	if g.ActiveRunID == run.ID {
		g.ActiveRunID = ""
		g.UpdatedAt = now
		if err := e.store.PutGroup(ctx, *g); err != nil {
			return err
		}
	}
	sysMsg := collabwire.GroupMessage{
		ID:         collabwire.GroupMessageID(e.nextID("msg")),
		GroupID:    g.ID,
		RunID:      run.ID,
		Round:      run.CurrentRound,
		Epoch:      run.Epoch,
		Revision:   1,
		SenderID:   "system",
		SenderName: "Collab Guardrail",
		SenderKind: collabwire.ParticipantKindPersonaAgent,
		Kind:       collabwire.GroupMessageKindSystem,
		Text:       fmt.Sprintf("Run halted by guardrail: %s", reason),
		CreatedAt:  now,
	}
	if _, _, err := e.store.AppendMessage(ctx, sysMsg); err != nil {
		return err
	}
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindRunStopped,
		GroupID: g.ID,
		RunID:   run.ID,
		Epoch:   run.Epoch,
		Detail:  string(reason),
		At:      now,
	})
	return nil
}

// StartRoundtable creates a chaired roundtable GroupRun in draft_agenda state (or advances immediately to confirmed ->
// statements when AutoConfirm is true).
func (e *Engine) StartRoundtable(ctx context.Context, req collabwire.StartRoundtableRequest) (collabwire.GroupRun, error) {
	defer e.lock()()
	var run collabwire.GroupRun
	err := e.commitTurnChange(func() error {
		var err error
		run, err = e.startRoundtableLocked(ctx, req)
		return err
	})
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	return run, nil
}

func (e *Engine) startRoundtableLocked(ctx context.Context, req collabwire.StartRoundtableRequest) (collabwire.GroupRun, error) {

	g, ok, err := e.store.GetGroup(ctx, req.GroupID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok {
		return collabwire.GroupRun{}, fmt.Errorf("%w: group %s", ErrNotFound, req.GroupID)
	}
	if g.ActiveRunID != "" {
		existingRun, found, err := e.store.GetRun(ctx, g.ActiveRunID)
		if err != nil {
			return collabwire.GroupRun{}, err
		}
		if found && (existingRun.Status == collabwire.GroupRunStatusRunning || existingRun.Status == collabwire.GroupRunStatusQueued) {
			return collabwire.GroupRun{}, fmt.Errorf("%w: group %s already has active run %s (%s)",
				ErrInvalidTransition, g.ID, existingRun.ID, existingRun.Status)
		}
	}
	members, err := e.store.ListMembers(ctx, g.ID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	policy := mergePolicyWithGroupDefaults(g.DefaultPolicy, req.Policy)
	policy.Mode = collabwire.RunPolicyModeRoundtable
	policy = collabwire.NormalizedPolicy(policy)
	if policy.ChairID == "" {
		for _, m := range members {
			if m.Role == collabwire.GroupMemberRoleChair {
				policy.ChairID = m.ParticipantID
				break
			}
		}
	}
	if policy.ChairID == "" {
		return collabwire.GroupRun{}, fmt.Errorf("%w: roundtable policy requires chair_id or a member with role=chair", ErrInvalidPolicy)
	}
	if _, hasChair, err := e.store.GetMember(ctx, g.ID, policy.ChairID); err != nil {
		return collabwire.GroupRun{}, err
	} else if !hasChair {
		return collabwire.GroupRun{}, fmt.Errorf("%w: chair %s is not a member of %s", ErrNotGroupMember, policy.ChairID, g.ID)
	}

	now := e.now()
	runID := collabwire.GroupRunID(e.nextID("run"))
	deadline := now.Add(time.Duration(policy.MaxWallClockMs) * time.Millisecond)
	run := collabwire.GroupRun{
		ID:              runID,
		GroupID:         g.ID,
		Topic:           firstNonEmpty(strings.TrimSpace(req.Topic), g.Topic),
		Status:          collabwire.GroupRunStatusQueued,
		RoundtablePhase: collabwire.RoundtablePhaseDraftAgenda,
		Policy:          policy,
		Epoch:           g.Epoch,
		CurrentRound:    0,
		Agenda:          slices.Clone(req.Agenda),
		StartedAt:       now,
		DeadlineAt:      deadline,
		UpdatedAt:       now,
	}
	if req.AutoConfirm {
		if err := e.confirmRoundtableLocked(ctx, &g, &run, members, now); err != nil {
			return collabwire.GroupRun{}, err
		}
	} else {
		if err := e.store.PutRun(ctx, run); err != nil {
			return collabwire.GroupRun{}, err
		}
		g.ActiveRunID = run.ID
		g.UpdatedAt = now
		if err := e.store.PutGroup(ctx, g); err != nil {
			return collabwire.GroupRun{}, err
		}
		e.emit(collabwire.CollabEvent{
			Kind:    collabwire.CollabEventKindRunStarted,
			GroupID: g.ID,
			RunID:   run.ID,
			Epoch:   run.Epoch,
			Detail:  "roundtable created in draft_agenda",
			At:      now,
		})
	}
	return run, nil
}

// ConfirmRoundtableAgenda transitions a roundtable run from draft_agenda -> confirmed -> statements and issues Round 1's
// first single-turn TurnPermit.
func (e *Engine) ConfirmRoundtableAgenda(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, agenda []string) (collabwire.GroupRun, error) {
	defer e.lock()()
	var run collabwire.GroupRun
	var confirmErr error
	err := e.commitTurnChange(func() error {
		run, confirmErr = e.confirmRoundtableAgendaLocked(ctx, groupID, runID, actorID, agenda)
		if errors.Is(confirmErr, ErrGuardrailTripped) {
			return nil // the timeout transition itself must be durable
		}
		return confirmErr
	})
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	return run, confirmErr
}

func (e *Engine) confirmRoundtableAgendaLocked(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, agenda []string) (collabwire.GroupRun, error) {

	g, ok, err := e.store.GetGroup(ctx, groupID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok {
		return collabwire.GroupRun{}, fmt.Errorf("%w: group %s", ErrNotFound, groupID)
	}
	run, ok, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s", ErrNotFound, runID)
	}
	if run.GroupID != g.ID {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s does not belong to group %s", ErrNotFound, runID, groupID)
	}
	if run.Policy.Mode != collabwire.RunPolicyModeRoundtable {
		return collabwire.GroupRun{}, fmt.Errorf("%w: ConfirmRoundtableAgenda applies only to roundtable runs", ErrInvalidPolicy)
	}
	if run.Status != collabwire.GroupRunStatusQueued ||
		run.StopReason != "" ||
		run.RoundtablePhase != collabwire.RoundtablePhaseDraftAgenda ||
		g.ActiveRunID != run.ID {
		return collabwire.GroupRun{}, fmt.Errorf("%w: cannot confirm agenda for run %s (status=%s, phase=%s, stop_reason=%s, active_run=%s)",
			ErrInvalidTransition, run.ID, run.Status, run.RoundtablePhase, run.StopReason, g.ActiveRunID)
	}
	actor, isMember, err := e.store.GetMember(ctx, groupID, actorID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !isMember || (actorID != run.Policy.ChairID && actor.Role != collabwire.GroupMemberRoleOwner && actor.Role != collabwire.GroupMemberRoleChair) {
		return collabwire.GroupRun{}, ErrUnauthorizedSpeaker
	}
	now := e.now()
	if !run.DeadlineAt.IsZero() && now.After(run.DeadlineAt) {
		if err := e.stopRunWithReasonLocked(ctx, &g, &run, collabwire.RunStopReasonTimeoutGuardrail, now); err != nil {
			return collabwire.GroupRun{}, err
		}
		return run, fmt.Errorf("%w: %s", ErrGuardrailTripped, collabwire.RunStopReasonTimeoutGuardrail)
	}
	if len(agenda) > 0 {
		run.Agenda = slices.Clone(agenda)
	}
	members, err := e.store.ListMembers(ctx, groupID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if err := e.confirmRoundtableLocked(ctx, &g, &run, members, now); err != nil {
		return collabwire.GroupRun{}, err
	}
	return run, nil
}

func (e *Engine) confirmRoundtableLocked(ctx context.Context, g *collabwire.Group, run *collabwire.GroupRun, members []collabwire.GroupMember, now time.Time) error {
	kernel := e.policies[collabwire.RunPolicyModeRoundtable]
	order := kernel.Schedule(*run, members, run.Policy.ParticipantOrder)
	if len(order) == 0 {
		return fmt.Errorf("%w: roundtable requires at least one eligible non-observer speaker", ErrInvalidPolicy)
	}
	run.Status = collabwire.GroupRunStatusRunning
	run.RoundtablePhase = collabwire.RoundtablePhaseStatements
	run.CurrentRound = 1
	first := order[0]
	run.PendingQueue = slices.Clone(order[1:])
	permit := e.issuePermitLocked(g.ID, run.ID, run.Epoch, first, 1, now, run.DeadlineAt)
	run.ActiveTurn = &permit
	run.UpdatedAt = now
	if err := e.store.PutRun(ctx, *run); err != nil {
		return err
	}
	g.ActiveRunID = run.ID
	g.UpdatedAt = now
	if err := e.store.PutGroup(ctx, *g); err != nil {
		return err
	}
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindPhaseChanged,
		GroupID: g.ID,
		RunID:   run.ID,
		Epoch:   run.Epoch,
		Detail:  string(collabwire.RoundtablePhaseConfirmed),
		At:      now,
	})
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindPhaseChanged,
		GroupID: g.ID,
		RunID:   run.ID,
		Epoch:   run.Epoch,
		Detail:  string(collabwire.RoundtablePhaseStatements),
		At:      now,
	})
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindTurnIssued,
		GroupID: g.ID,
		RunID:   run.ID,
		TurnID:  permit.TurnID,
		Epoch:   permit.Epoch,
		Detail:  "issued round 1 turn to " + string(first),
		At:      now,
	})
	return nil
}

// advanceRoundtableAfterStatementLocked goes on after statement. The event that ends a round names the statement that
// ended it, so a listener that reads it late still learns which round it was.
func (e *Engine) advanceRoundtableAfterStatementLocked(ctx context.Context, g *collabwire.Group, run *collabwire.GroupRun, statement collabwire.GroupMessageID, now time.Time) error {
	if len(run.PendingQueue) > 0 {
		nxt := run.PendingQueue[0]
		run.PendingQueue = slices.Clone(run.PendingQueue[1:])
		permit := e.issuePermitLocked(g.ID, run.ID, run.Epoch, nxt, run.CurrentRound, now, run.DeadlineAt)
		run.ActiveTurn = &permit
		run.UpdatedAt = now
		if err := e.store.PutRun(ctx, *run); err != nil {
			return err
		}
		g.UpdatedAt = now
		if err := e.store.PutGroup(ctx, *g); err != nil {
			return err
		}
		e.emit(collabwire.CollabEvent{
			Kind:    collabwire.CollabEventKindTurnIssued,
			GroupID: g.ID,
			RunID:   run.ID,
			TurnID:  permit.TurnID,
			Epoch:   permit.Epoch,
			Detail:  fmt.Sprintf("issued round %d turn to %s", run.CurrentRound, nxt),
			At:      now,
		})
		return nil
	}
	// All round speakers have delivered statements -> open feedback_window for reactions & annotations.
	run.ActiveTurn = nil
	run.RoundtablePhase = collabwire.RoundtablePhaseFeedbackWindow
	run.UpdatedAt = now
	if err := e.store.PutRun(ctx, *run); err != nil {
		return err
	}
	g.UpdatedAt = now
	if err := e.store.PutGroup(ctx, *g); err != nil {
		return err
	}
	e.emit(collabwire.CollabEvent{
		Kind:      collabwire.CollabEventKindPhaseChanged,
		GroupID:   g.ID,
		RunID:     run.ID,
		MessageID: statement,
		Epoch:     run.Epoch,
		Detail:    string(collabwire.RoundtablePhaseFeedbackWindow),
		At:        now,
	})
	return nil
}

// ChairEvaluate executes the chair_eval phase of a roundtable run (#18605 section 2.2):
//   - Verifies chair role (which grants room scheduling & synthesis only, never todo supervision).
//   - Tallies new evidence in the round and collects all current-revision objection annotations into MinorityObjections.
//   - Stops boundedly on convergence, max_rounds, two consecutive rounds with no new evidence, or timeout, distinguishing
//     recommendation (closed) from waiting_decision (owner-reserved decision boundary).
func (e *Engine) ChairEvaluate(ctx context.Context, req collabwire.ChairDecisionRequest) (collabwire.GroupRun, error) {
	defer e.lock()()
	return e.chairEvaluateLocked(ctx, req, "")
}

func (e *Engine) chairEvaluateLocked(ctx context.Context, req collabwire.ChairDecisionRequest, turnID collabwire.GroupTurnID) (collabwire.GroupRun, error) {

	g, ok, err := e.store.GetGroup(ctx, req.GroupID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok {
		return collabwire.GroupRun{}, fmt.Errorf("%w: group %s", ErrNotFound, req.GroupID)
	}
	run, ok, err := e.store.GetRun(ctx, req.RunID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s", ErrNotFound, req.RunID)
	}
	if run.GroupID != g.ID {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s does not belong to group %s", ErrNotFound, req.RunID, req.GroupID)
	}
	if run.Policy.Mode != collabwire.RunPolicyModeRoundtable {
		return collabwire.GroupRun{}, fmt.Errorf("%w: ChairEvaluate applies only to roundtable runs", ErrInvalidPolicy)
	}
	if run.Status != collabwire.GroupRunStatusRunning || run.StopReason != "" || g.ActiveRunID != run.ID {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s is %s (active_run=%s)", ErrInvalidTransition, run.ID, run.Status, g.ActiveRunID)
	}
	if run.ActiveTurn != nil && (run.ActiveTurn.TurnID != turnID || run.ActiveTurn.SpeakerID != req.ChairID) {
		return collabwire.GroupRun{}, ErrStaleTurnPermit
	}
	if run.RoundtablePhase != collabwire.RoundtablePhaseFeedbackWindow &&
		!(run.RoundtablePhase == collabwire.RoundtablePhaseStatements && run.ActiveTurn == nil) {
		return collabwire.GroupRun{}, fmt.Errorf("%w: chair evaluation requires feedback_window (got %s)", ErrInvalidTransition, run.RoundtablePhase)
	}

	chairMember, isMember, err := e.store.GetMember(ctx, g.ID, req.ChairID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !isMember || (req.ChairID != run.Policy.ChairID && chairMember.Role != collabwire.GroupMemberRoleChair && chairMember.Role != collabwire.GroupMemberRoleOwner) {
		return collabwire.GroupRun{}, ErrUnauthorizedSpeaker
	}

	now := e.now()
	run = afterOwnerWait(run, now)
	if !run.DeadlineAt.IsZero() && now.After(run.DeadlineAt) {
		if err := e.stopRunWithReasonLocked(ctx, &g, &run, collabwire.RunStopReasonTimeoutGuardrail, now); err != nil {
			return collabwire.GroupRun{}, err
		}
		return run, fmt.Errorf("%w: %s", ErrGuardrailTripped, collabwire.RunStopReasonTimeoutGuardrail)
	}

	runMsgs, err := e.listRunMessagesLocked(ctx, g.ID, run.ID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	newEvidence := countRoundEvidence(runMsgs, run.CurrentRound)
	if newEvidence == 0 {
		run.ConsecutiveNoEvidenceRounds++
	} else {
		run.ConsecutiveNoEvidenceRounds = 0
	}
	minorityObjections := collectMinorityObjections(runMsgs)

	shouldForceStop := false
	var forcedReason collabwire.RunStopReason
	if !req.Converged {
		if run.Policy.MaxRounds > 0 && run.CurrentRound >= run.Policy.MaxRounds {
			shouldForceStop = true
			forcedReason = collabwire.RunStopReasonMaxRoundsReached
		} else if run.Policy.MaxNoEvidenceRounds > 0 && run.ConsecutiveNoEvidenceRounds >= run.Policy.MaxNoEvidenceRounds {
			shouldForceStop = true
			forcedReason = collabwire.RunStopReasonNoNewEvidence
		}
	}

	var nextOrder []collabwire.ParticipantID
	if !req.Converged && !shouldForceStop {
		members, err := e.store.ListMembers(ctx, g.ID)
		if err != nil {
			return collabwire.GroupRun{}, err
		}
		kernel := e.policies[collabwire.RunPolicyModeRoundtable]
		nextOrder = kernel.Schedule(run, members, req.NextSpeakerOrder)
		if len(nextOrder) == 0 {
			return collabwire.GroupRun{}, fmt.Errorf("%w: no eligible speakers for next round", ErrInvalidPolicy)
		}
	}

	var chairMsgID collabwire.GroupMessageID
	if strings.TrimSpace(req.Summary) != "" {
		chairMsg := collabwire.GroupMessage{
			ID:         collabwire.GroupMessageID(e.nextID("msg")),
			GroupID:    g.ID,
			RunID:      run.ID,
			TurnID:     turnID,
			Round:      run.CurrentRound,
			Epoch:      run.Epoch,
			Revision:   1,
			SenderID:   chairMember.ParticipantID,
			SenderName: chairMember.DisplayName,
			SenderKind: chairMember.Kind,
			Kind:       collabwire.GroupMessageKindChairSummary,
			Text:       strings.TrimSpace(req.Summary),
			CreatedAt:  now,
		}
		storedChairMsg, _, err := e.store.AppendMessage(ctx, chairMsg)
		if err != nil {
			return collabwire.GroupRun{}, err
		}
		chairMsgID = storedChairMsg.ID
	}

	saveDecision := func() error {
		run.UpdatedAt = now
		if err := e.store.PutRun(ctx, run); err != nil {
			return err
		}
		g.UpdatedAt = now
		if err := e.store.PutGroup(ctx, g); err != nil {
			return err
		}
		e.emit(collabwire.CollabEvent{
			Kind:    collabwire.CollabEventKindPhaseChanged,
			GroupID: g.ID,
			RunID:   run.ID,
			Epoch:   run.Epoch,
			Detail:  string(collabwire.RoundtablePhaseChairEval),
			At:      now,
		})
		if chairMsgID != "" {
			e.emit(collabwire.CollabEvent{
				Kind:      collabwire.CollabEventKindMessageAppended,
				GroupID:   g.ID,
				RunID:     run.ID,
				MessageID: chairMsgID,
				Epoch:     run.Epoch,
				At:        now,
			})
		}
		return nil
	}

	if req.Converged || shouldForceStop {
		summaryText := strings.TrimSpace(req.Summary)
		if summaryText == "" {
			summaryText = fmt.Sprintf("Roundtable concluded at round %d.", run.CurrentRound)
		}
		// Invariant: chair synthesis is always a recommendation, never self-approved todo acceptance (#18605 section 2.2).
		run.Resolution = &collabwire.RunResolution{
			Kind:               collabwire.ResolutionKindRecommendation,
			Summary:            summaryText,
			ChairID:            req.ChairID,
			MinorityObjections: minorityObjections,
			ProposedTodoIds:    slices.Clone(req.ProposedTodoIDs),
			ProposedCardRef:    req.ProposedCardRef,
			CreatedAt:          now,
		}
		run.ActiveTurn = nil
		run.PendingQueue = nil

		if req.RequiresOwnerDecision {
			run.Status = collabwire.GroupRunStatusWaitingDecision
			run.RoundtablePhase = collabwire.RoundtablePhaseWaitingDecision
			run.StopReason = collabwire.RunStopReasonWaitingOwnerDecision
		} else if req.Converged {
			run.Status = collabwire.GroupRunStatusConverged
			run.RoundtablePhase = collabwire.RoundtablePhaseClosed
			run.StopReason = collabwire.RunStopReasonConverged
			g.ActiveRunID = ""
		} else {
			run.Status = collabwire.GroupRunStatusStopped
			run.RoundtablePhase = collabwire.RoundtablePhaseClosed
			run.StopReason = forcedReason
			g.ActiveRunID = ""
		}
		if err := saveDecision(); err != nil {
			return collabwire.GroupRun{}, err
		}
		e.emit(collabwire.CollabEvent{
			Kind:    collabwire.CollabEventKindPhaseChanged,
			GroupID: g.ID,
			RunID:   run.ID,
			Epoch:   run.Epoch,
			Detail:  string(collabwire.RoundtablePhaseSynthesize),
			At:      now,
		})
		e.emit(collabwire.CollabEvent{
			Kind:    collabwire.CollabEventKindRunStopped,
			GroupID: g.ID,
			RunID:   run.ID,
			Epoch:   run.Epoch,
			Detail:  string(run.StopReason),
			At:      now,
		})
		return run, nil
	}

	// Advance to next_round -> statements with divergence-driven speaker ordering.
	run.CurrentRound++
	run.RoundtablePhase = collabwire.RoundtablePhaseStatements
	first := nextOrder[0]
	run.PendingQueue = slices.Clone(nextOrder[1:])
	permit := e.issuePermitLocked(g.ID, run.ID, run.Epoch, first, run.CurrentRound, now, run.DeadlineAt)
	run.ActiveTurn = &permit
	if err := saveDecision(); err != nil {
		return collabwire.GroupRun{}, err
	}
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindPhaseChanged,
		GroupID: g.ID,
		RunID:   run.ID,
		Epoch:   run.Epoch,
		Detail:  string(collabwire.RoundtablePhaseNextRound),
		At:      now,
	})
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindPhaseChanged,
		GroupID: g.ID,
		RunID:   run.ID,
		Epoch:   run.Epoch,
		Detail:  string(collabwire.RoundtablePhaseStatements),
		At:      now,
	})
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindTurnIssued,
		GroupID: g.ID,
		RunID:   run.ID,
		TurnID:  permit.TurnID,
		Epoch:   permit.Epoch,
		Detail:  fmt.Sprintf("issued round %d turn to %s", run.CurrentRound, first),
		At:      now,
	})
	return run, nil
}

// Takeover immediately increments the group's epoch, revokes any active TurnPermit and queued handoffs, and pauses the
// active run (#18605 section 2.1). Subsequent late replies from the old epoch are quarantined without advancing state.
func (e *Engine) Takeover(ctx context.Context, groupID collabwire.GroupID, actorID collabwire.ParticipantID, reason string) (collabwire.Group, *collabwire.GroupRun, error) {
	defer e.lock()()
	return e.takeoverLocked(ctx, groupID, "", actorID, "Owner took over the conversation", reason, collabwire.GroupRunStatusPaused)
}

// PauseRun pauses the group's active run runID as a takeover does: the epoch goes up, the active turn and the queue
// are revoked, and a reply to the revoked turn lands in the collapsed "returned after takeover" area without waking
// the next member. A new explicit @ starts a new run.
func (e *Engine) PauseRun(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, reason string) (collabwire.Group, *collabwire.GroupRun, error) {
	defer e.lock()()
	return e.takeoverLocked(ctx, groupID, runID, actorID, "Owner paused the run", reason, collabwire.GroupRunStatusPaused)
}

// EndRun ends the group's active run runID for good, with the same epoch bump and late-reply quarantine as a pause.
func (e *Engine) EndRun(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, reason string) (collabwire.Group, *collabwire.GroupRun, error) {
	defer e.lock()()
	return e.takeoverLocked(ctx, groupID, runID, actorID, "Owner ended the run", reason, collabwire.GroupRunStatusStopped)
}

// InterruptDeliveries retires uncertain deliveries before accepting work after a restart or re-enable.
// A pending confirmation is never a durable grant. Replaying an issued turn could send twice.
// Leave manual feedback, drafts and unrelated waiting decisions alone.
func (e *Engine) InterruptDeliveries(ctx context.Context) error {
	defer e.lock()()
	groups, err := e.store.ListGroups(ctx)
	if err != nil {
		return err
	}
	for _, group := range groups {
		if group.ActiveRunID == "" {
			continue
		}
		run, found, err := e.store.GetRun(ctx, group.ActiveRunID)
		if err != nil {
			return err
		}
		if !found || run.GroupID != group.ID || run.Status != collabwire.GroupRunStatusRunning || run.ActiveTurn == nil {
			continue
		}
		if err := e.commitTurnChange(func() error {
			return e.stopRunWithReasonLocked(ctx, &group, &run, collabwire.RunStopReasonDispatchInterrupted, e.now())
		}); err != nil {
			return err
		}
	}
	return nil
}

// AbandonTurn stops the run whose active turn is permit, with reason, when its member could not answer (it failed,
// or ran out of time or budget). A permit that is no longer the active one changes nothing.
func (e *Engine) AbandonTurn(ctx context.Context, permit collabwire.TurnPermit, reason collabwire.RunStopReason) (bool, error) {
	defer e.lock()()
	g, ok, err := e.store.GetGroup(ctx, permit.GroupID)
	if err != nil || !ok {
		return false, err
	}
	run, ok, err := e.store.GetRun(ctx, permit.RunID)
	if err != nil || !ok {
		return false, err
	}
	if run.GroupID != g.ID || run.Status != collabwire.GroupRunStatusRunning || run.ActiveTurn == nil || !collabwire.PermitMatches(*run.ActiveTurn, permit) {
		return false, nil
	}
	err = e.commitTurnChange(func() error {
		return e.stopRunWithReasonLocked(ctx, &g, &run, reason, e.now())
	})
	return err == nil, err
}

// takeoverLocked saves the epoch bump, the revoked permit and the stopped run as one change: a save that fails, or a
// crash, leaves the run exactly as it was, never paused inside a group that still calls it active. The permit joins the
// in-memory book only once it is saved, so a takeover that failed revokes nothing.
func (e *Engine) takeoverLocked(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, what, reason string, status collabwire.GroupRunStatus) (collabwire.Group, *collabwire.GroupRun, error) {
	var (
		g       collabwire.Group
		run     *collabwire.GroupRun
		revoked *collabwire.TurnPermit
	)
	if err := e.commitTurnChange(func() error {
		var err error
		g, run, revoked, err = e.applyTakeoverLocked(ctx, groupID, runID, actorID, what, reason, status)
		return err
	}); err != nil {
		return collabwire.Group{}, nil, err
	}
	if run != nil {
		e.revokedPermits.record(run.ID, revoked)
	}
	return g, run, nil
}

// applyTakeoverLocked makes takeoverLocked's changes in the store and also returns the permit it revoked, if any.
func (e *Engine) applyTakeoverLocked(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, what, reason string, status collabwire.GroupRunStatus) (collabwire.Group, *collabwire.GroupRun, *collabwire.TurnPermit, error) {
	g, ok, err := e.store.GetGroup(ctx, groupID)
	if err != nil {
		return collabwire.Group{}, nil, nil, err
	}
	if !ok {
		return collabwire.Group{}, nil, nil, fmt.Errorf("%w: group %s", ErrNotFound, groupID)
	}
	actor, isMember, err := e.store.GetMember(ctx, groupID, actorID)
	if err != nil {
		return collabwire.Group{}, nil, nil, err
	}
	if !isMember || actor.Role != collabwire.GroupMemberRoleOwner {
		return collabwire.Group{}, nil, nil, ErrUnauthorizedSpeaker
	}
	if runID != "" && g.ActiveRunID != runID {
		return collabwire.Group{}, nil, nil, fmt.Errorf("%w: run %s is not the group's active run", ErrInvalidTransition, runID)
	}

	now := e.now()
	g.Epoch++
	var (
		pausedRun     *collabwire.GroupRun
		revokedPermit *collabwire.TurnPermit
	)
	if g.ActiveRunID != "" {
		r, found, err := e.store.GetRun(ctx, g.ActiveRunID)
		if err != nil {
			return collabwire.Group{}, nil, nil, err
		}
		if found {
			if r.ActiveTurn != nil {
				cp := *r.ActiveTurn
				revokedPermit = &cp
			}
			r.Epoch = g.Epoch
			r.ActiveTurn = nil
			r.PendingQueue = nil
			r.Status = status
			r.StopReason = collabwire.RunStopReasonOwnerTakeover
			r.UpdatedAt = now
			if err := e.store.PutRun(ctx, r); err != nil {
				return collabwire.Group{}, nil, nil, err
			}
			pausedRun = &r
		}
		g.ActiveRunID = ""
	}
	if pausedRun != nil {
		if rs, ok := e.store.(revokedPermitStore); ok {
			if err := rs.RecordRevokedPermit(ctx, pausedRun.ID, revokedPermit); err != nil {
				return collabwire.Group{}, nil, nil, err
			}
		}
	}
	g.UpdatedAt = now
	if err := e.store.PutGroup(ctx, g); err != nil {
		return collabwire.Group{}, nil, nil, err
	}

	note := what
	if strings.TrimSpace(reason) != "" {
		note += ": " + strings.TrimSpace(reason)
	}
	sysMsg := collabwire.GroupMessage{
		ID:         collabwire.GroupMessageID(e.nextID("msg")),
		GroupID:    g.ID,
		Epoch:      g.Epoch,
		Revision:   1,
		SenderID:   actor.ParticipantID,
		SenderName: actor.DisplayName,
		SenderKind: actor.Kind,
		Kind:       collabwire.GroupMessageKindSystem,
		Text:       note,
		CreatedAt:  now,
	}
	if pausedRun != nil {
		sysMsg.RunID = pausedRun.ID
	}
	if _, _, err := e.store.AppendMessage(ctx, sysMsg); err != nil {
		return collabwire.Group{}, nil, nil, err
	}

	var takenRunID collabwire.GroupRunID
	if pausedRun != nil {
		takenRunID = pausedRun.ID
	}
	e.emit(collabwire.CollabEvent{
		Kind:    collabwire.CollabEventKindOwnerTakeover,
		GroupID: g.ID,
		RunID:   takenRunID,
		Epoch:   g.Epoch,
		Detail:  note,
		At:      now,
	})
	return g, pausedRun, revokedPermit, nil
}

// EditMessage updates a message's text. Substantive text edits increment Revision and snapshot the prior text into
// EditHistory so reactions pinned to earlier revisions never migrate silently across edits (#18605 section 2.2).
func (e *Engine) EditMessage(ctx context.Context, req collabwire.EditMessageRequest) (collabwire.GroupMessage, error) {
	defer e.lock()()

	m, ok, err := e.store.GetMessage(ctx, req.GroupID, req.MessageID)
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	if !ok {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: message %s", ErrNotFound, req.MessageID)
	}
	if m.SenderID != req.ActorID {
		return collabwire.GroupMessage{}, ErrUnauthorizedSpeaker
	}
	if strings.TrimSpace(m.Text) == strings.TrimSpace(req.NewText) {
		return m, nil
	}
	now := e.now()
	m.EditHistory = append(m.EditHistory, collabwire.GroupMessageEdit{
		Revision: m.Revision,
		Text:     m.Text,
		EditedAt: now,
	})
	m.Revision++
	m.Text = req.NewText
	m.EditedAt = now
	if err := e.store.UpdateMessage(ctx, m); err != nil {
		return collabwire.GroupMessage{}, err
	}
	e.emit(collabwire.CollabEvent{
		Kind:      collabwire.CollabEventKindMessageAppended,
		GroupID:   m.GroupID,
		RunID:     m.RunID,
		MessageID: m.ID,
		Detail:    fmt.Sprintf("edited message to revision %d", m.Revision),
		At:        now,
	})
	return m, nil
}

// ToggleReaction adds or removes a revision-pinned reaction on m.Revision without waking any agent or issuing a turn.
func (e *Engine) ToggleReaction(ctx context.Context, req collabwire.ToggleReactionRequest) (collabwire.GroupMessage, error) {
	defer e.lock()()

	if strings.TrimSpace(req.Key) == "" {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: reaction key is required", ErrInvalidInput)
	}
	if _, isMember, err := e.store.GetMember(ctx, req.GroupID, req.ActorID); err != nil {
		return collabwire.GroupMessage{}, err
	} else if !isMember {
		return collabwire.GroupMessage{}, ErrNotGroupMember
	}
	m, ok, err := e.store.GetMessage(ctx, req.GroupID, req.MessageID)
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	if !ok {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: message %s", ErrNotFound, req.MessageID)
	}

	now := e.now()
	if req.Remove {
		m.Reactions = slices.DeleteFunc(m.Reactions, func(r collabwire.MessageReaction) bool {
			return r.ActorID == req.ActorID && r.Key == req.Key && r.TargetRevision == m.Revision
		})
	} else {
		already := slices.ContainsFunc(m.Reactions, func(r collabwire.MessageReaction) bool {
			return r.ActorID == req.ActorID && r.Key == req.Key && r.TargetRevision == m.Revision
		})
		if !already {
			m.Reactions = append(m.Reactions, collabwire.MessageReaction{
				ActorID:        req.ActorID,
				Key:            req.Key,
				TargetRevision: m.Revision,
				CreatedAt:      now,
			})
		}
	}
	if err := e.store.UpdateMessage(ctx, m); err != nil {
		return collabwire.GroupMessage{}, err
	}
	e.emit(collabwire.CollabEvent{
		Kind:      collabwire.CollabEventKindReactionUpdated,
		GroupID:   m.GroupID,
		MessageID: m.ID,
		At:        now,
	})
	return m, nil
}

// AddAnnotation attaches a revision-anchored inline annotation (comment, critique, evidence, objection) to a message
// without waking agents in linear mode.
func (e *Engine) AddAnnotation(ctx context.Context, req collabwire.AddAnnotationRequest) (collabwire.GroupMessage, error) {
	defer e.lock()()

	if strings.TrimSpace(req.Text) == "" || !req.Kind.Valid() {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: valid annotation kind and text are required", ErrInvalidInput)
	}
	if _, isMember, err := e.store.GetMember(ctx, req.GroupID, req.ActorID); err != nil {
		return collabwire.GroupMessage{}, err
	} else if !isMember {
		return collabwire.GroupMessage{}, ErrNotGroupMember
	}
	m, ok, err := e.store.GetMessage(ctx, req.GroupID, req.MessageID)
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	if !ok {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: message %s", ErrNotFound, req.MessageID)
	}
	targetRev := req.TargetRevision
	if targetRev <= 0 {
		targetRev = m.Revision
	}
	if targetRev > m.Revision {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: target_revision %d exceeds message revision %d", ErrInvalidInput, targetRev, m.Revision)
	}
	now := e.now()
	ann := collabwire.MessageAnnotation{
		ID:             collabwire.AnnotationID(e.nextID("ann")),
		ActorID:        req.ActorID,
		Kind:           req.Kind,
		TargetRevision: targetRev,
		BlockID:        req.BlockID,
		QuoteHash:      req.QuoteHash,
		Text:           strings.TrimSpace(req.Text),
		CreatedAt:      now,
	}
	m.Annotations = append(m.Annotations, ann)
	if err := e.store.UpdateMessage(ctx, m); err != nil {
		return collabwire.GroupMessage{}, err
	}
	e.emit(collabwire.CollabEvent{
		Kind:      collabwire.CollabEventKindAnnotationAdded,
		GroupID:   m.GroupID,
		RunID:     m.RunID,
		MessageID: m.ID,
		Detail:    string(req.Kind),
		At:        now,
	})
	return m, nil
}

// RequestAuthorRevision sends message req.MessageID back to the member who wrote it (#18605, "annotate and send
// back"). Only the group's owner asks, only for a message an answering Agent wrote, and only when no run is in flight:
// it is the owner's explicit @ of the author, posted as a reply to the message, so the author's turn gets the message
// at its current revision and the annotations on that revision (older revisions' do not carry over) as its referenced
// context. It wakes the author and nobody else.
func (e *Engine) RequestAuthorRevision(ctx context.Context, req collabwire.AuthorRevisionRequest) (collabwire.PostMessageResult, error) {
	defer e.lock()()
	author, m, err := e.revisionAuthorLocked(ctx, req)
	if err != nil {
		return collabwire.PostMessageResult{}, err
	}
	if strings.TrimSpace(req.Text) == "" {
		return collabwire.PostMessageResult{}, fmt.Errorf("%w: a revision request needs text", ErrInvalidInput)
	}
	return e.commitPostLocked(ctx, collabwire.PostMessageRequest{
		GroupID:      req.GroupID,
		SenderID:     req.ActorID,
		Text:         req.Text,
		Mentions:     []collabwire.ParticipantID{author.ParticipantID},
		ReplyTo:      m.ID,
		EvidenceRefs: []string{fmt.Sprintf("%s@%d", m.ID, max(1, m.Revision))},
		ClientID:     req.ClientID,
	}, false)
}

// RevisionAuthor is the member a revision request for req.MessageID would go to, with the checks RequestAuthorRevision
// makes: the owner asks, an answering Agent wrote the message, and no run is in flight.
func (e *Engine) RevisionAuthor(ctx context.Context, req collabwire.AuthorRevisionRequest) (collabwire.GroupMember, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	author, _, err := e.revisionAuthorLocked(ctx, req)
	return author, err
}

func (e *Engine) revisionAuthorLocked(ctx context.Context, req collabwire.AuthorRevisionRequest) (collabwire.GroupMember, collabwire.GroupMessage, error) {
	g, ok, err := e.store.GetGroup(ctx, req.GroupID)
	if err != nil {
		return collabwire.GroupMember{}, collabwire.GroupMessage{}, err
	}
	if !ok {
		return collabwire.GroupMember{}, collabwire.GroupMessage{}, fmt.Errorf("%w: group %s", ErrNotFound, req.GroupID)
	}
	actor, isMember, err := e.store.GetMember(ctx, req.GroupID, req.ActorID)
	if err != nil {
		return collabwire.GroupMember{}, collabwire.GroupMessage{}, err
	}
	if !isMember || actor.Role != collabwire.GroupMemberRoleOwner {
		return collabwire.GroupMember{}, collabwire.GroupMessage{}, ErrUnauthorizedSpeaker
	}
	m, ok, err := e.store.GetMessage(ctx, req.GroupID, req.MessageID)
	if err != nil {
		return collabwire.GroupMember{}, collabwire.GroupMessage{}, err
	}
	if !ok || m.ReturnedAfterTakeover || m.Kind == collabwire.GroupMessageKindSystem || m.Kind == collabwire.GroupMessageKindRelayDraft {
		return collabwire.GroupMember{}, collabwire.GroupMessage{}, fmt.Errorf("%w: message %s", ErrNotFound, req.MessageID)
	}
	author, isMember, err := e.store.GetMember(ctx, req.GroupID, m.SenderID)
	if err != nil {
		return collabwire.GroupMember{}, collabwire.GroupMessage{}, err
	}
	if !isMember || !isAutonomousAgent(author) {
		return collabwire.GroupMember{}, collabwire.GroupMessage{}, fmt.Errorf("%w: %s does not answer in this group", ErrInvalidInput, m.SenderID)
	}
	if g.ActiveRunID != "" {
		if r, found, err := e.store.GetRun(ctx, g.ActiveRunID); err != nil {
			return collabwire.GroupMember{}, collabwire.GroupMessage{}, err
		} else if found && (r.Status == collabwire.GroupRunStatusRunning || r.Status == collabwire.GroupRunStatusQueued) {
			return collabwire.GroupMember{}, collabwire.GroupMessage{}, fmt.Errorf("%w: run %s is still in flight", ErrInvalidTransition, r.ID)
		}
	}
	return author, m, nil
}

// MarkGroupRead records a participant's read position in a group without triggering any agent wakeups.
func (e *Engine) MarkGroupRead(ctx context.Context, groupID collabwire.GroupID, participantID collabwire.ParticipantID, position int64) error {
	if _, ok, err := e.store.GetGroup(ctx, groupID); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("%w: group %s", ErrNotFound, groupID)
	}
	return e.store.SetReadPosition(ctx, groupID, participantID, position)
}

// BuildTurnContext constructs the audience-filtered context pack for an active TurnPermit without exposing private 1:1
// transcripts outside the group.
func (e *Engine) BuildTurnContext(ctx context.Context, permit collabwire.TurnPermit) (collabwire.TurnContextPack, error) {
	g, ok, err := e.store.GetGroup(ctx, permit.GroupID)
	if err != nil {
		return collabwire.TurnContextPack{}, err
	}
	if !ok {
		return collabwire.TurnContextPack{}, fmt.Errorf("%w: group %s", ErrNotFound, permit.GroupID)
	}
	run, ok, err := e.store.GetRun(ctx, permit.RunID)
	if err != nil {
		return collabwire.TurnContextPack{}, err
	}
	if !ok {
		return collabwire.TurnContextPack{}, fmt.Errorf("%w: run %s", ErrNotFound, permit.RunID)
	}
	if run.GroupID != g.ID {
		return collabwire.TurnContextPack{}, fmt.Errorf("%w: run %s does not belong to group %s", ErrNotFound, permit.RunID, permit.GroupID)
	}
	if run.ActiveTurn == nil || !collabwire.PermitMatches(*run.ActiveTurn, permit) {
		return collabwire.TurnContextPack{}, ErrStaleTurnPermit
	}
	msgs, _, _, err := e.store.ListMessages(ctx, g.ID, 0, 0, 100)
	if err != nil {
		return collabwire.TurnContextPack{}, err
	}
	kernel := e.policyKernel(run.Policy.Mode)
	if kernel == nil {
		return buildScopedTurnContext(g, run, permit, msgs), nil
	}
	return kernel.BuildContext(g, run, permit, msgs), nil
}

// Message is one message of a group.
func (e *Engine) Message(ctx context.Context, groupID collabwire.GroupID, msgID collabwire.GroupMessageID) (collabwire.GroupMessage, error) {
	m, ok, err := e.store.GetMessage(ctx, groupID, msgID)
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	if !ok {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: message %s", ErrNotFound, msgID)
	}
	return m, nil
}

// ListGroupMessages reads paginated messages from a group's independent log.
func (e *Engine) ListGroupMessages(ctx context.Context, groupID collabwire.GroupID, beforePos, afterPos int64, limit int) ([]collabwire.GroupMessage, bool, bool, error) {
	if _, ok, err := e.store.GetGroup(ctx, groupID); err != nil {
		return nil, false, false, err
	} else if !ok {
		return nil, false, false, fmt.Errorf("%w: group %s", ErrNotFound, groupID)
	}
	return e.store.ListMessages(ctx, groupID, beforePos, afterPos, limit)
}

func (e *Engine) listAllMessages(ctx context.Context, groupID collabwire.GroupID) ([]collabwire.GroupMessage, error) {
	const pageSize = 256
	var chunks [][]collabwire.GroupMessage
	var beforePos int64
	total := 0
	for {
		page, hasOlder, _, err := e.store.ListMessages(ctx, groupID, beforePos, 0, pageSize)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		chunks = append(chunks, page)
		total += len(page)
		if !hasOlder || (beforePos > 0 && page[0].Position >= beforePos) {
			break
		}
		beforePos = page[0].Position
	}
	all := make([]collabwire.GroupMessage, 0, total)
	for i := len(chunks) - 1; i >= 0; i-- {
		all = append(all, chunks[i]...)
	}
	return all, nil
}

func (e *Engine) issuePermitLocked(groupID collabwire.GroupID, runID collabwire.GroupRunID, epoch int, speakerID collabwire.ParticipantID, round int, now, deadline time.Time) collabwire.TurnPermit {
	return collabwire.TurnPermit{
		GroupID:   groupID,
		RunID:     runID,
		Epoch:     epoch,
		TurnID:    collabwire.GroupTurnID(e.nextID("turn")),
		SpeakerID: speakerID,
		Round:     max(1, round),
		IssuedAt:  now,
		ExpiresAt: deadline,
	}
}

func (e *Engine) partitionMentionTargetsLocked(
	ctx context.Context,
	g collabwire.Group,
	triggerMsgID collabwire.GroupMessageID,
	mentions []collabwire.ParticipantID,
	members []collabwire.GroupMember,
	now time.Time,
) ([]collabwire.ParticipantID, []collabwire.GroupMessage, error) {
	byID := map[collabwire.ParticipantID]collabwire.GroupMember{}
	for _, m := range members {
		byID[m.ParticipantID] = m
	}
	var (
		autonomous []collabwire.ParticipantID
		drafts     []collabwire.GroupMessage
	)
	for _, id := range mentions {
		m, ok := byID[id]
		if !ok || m.Kind == collabwire.ParticipantKindHuman || m.Role == collabwire.GroupMemberRoleObserver {
			continue
		}
		if requiresOwnerDraftRelay(m) {
			draft := collabwire.GroupMessage{
				ID:         collabwire.GroupMessageID(e.nextID("msg")),
				GroupID:    g.ID,
				Epoch:      g.Epoch,
				Revision:   1,
				SenderID:   m.ParticipantID,
				SenderName: m.DisplayName,
				SenderKind: m.Kind,
				Kind:       collabwire.GroupMessageKindRelayDraft,
				ReplyTo:    triggerMsgID,
				Text:       fmt.Sprintf("Draft relay required: confirm before forwarding group context to %s.", m.DisplayName),
				CreatedAt:  now,
			}
			storedDraft, _, err := e.store.AppendMessage(ctx, draft)
			if err != nil {
				return nil, nil, err
			}
			drafts = append(drafts, storedDraft)
			continue
		}
		if !slices.Contains(autonomous, id) {
			autonomous = append(autonomous, id)
		}
	}
	return autonomous, drafts, nil
}

func (e *Engine) listRunMessagesLocked(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID) ([]collabwire.GroupMessage, error) {
	all, err := e.listAllMessages(ctx, groupID)
	if err != nil {
		return nil, err
	}
	var out []collabwire.GroupMessage
	for _, m := range all {
		if m.RunID == runID {
			out = append(out, m)
		}
	}
	return out, nil
}

func resolveMentions(text string, explicit []collabwire.ParticipantID, members []collabwire.GroupMember) []collabwire.ParticipantID {
	var out []collabwire.ParticipantID
	byID := map[collabwire.ParticipantID]bool{}
	for _, m := range members {
		byID[m.ParticipantID] = true
	}
	for _, id := range explicit {
		if byID[id] && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	// add takes in whom tok mentions, and reports whether it mentions anyone.
	add := func(tok string) bool {
		raw, ok := strings.CutPrefix(tok, "@")
		if !ok || raw == "" {
			return false
		}
		id := collabwire.ParticipantID(raw)
		if byID[id] && !slices.Contains(out, id) {
			out = append(out, id)
			return true
		}
		found := byID[id]
		for _, m := range members {
			if strings.EqualFold(m.DisplayName, raw) {
				found = true
				if !slices.Contains(out, m.ParticipantID) {
					out = append(out, m.ParticipantID)
				}
			}
		}
		return found
	}
	for _, tok := range strings.Fields(text) {
		if add(strings.TrimRight(tok, asciiMentionEnd)) {
			continue
		}
		// Chinese and Japanese put no space around their punctuation, and an answer may emphasize the mention.
		for _, part := range strings.FieldsFunc(tok, isFullWidthStop) {
			part = strings.TrimRight(strings.TrimLeft(part, "*"), asciiMentionEnd+"*")
			if i := strings.IndexAny(part, fullWidthMentionEnd); i > 0 && !add(part) {
				part = strings.TrimRight(part[:i], asciiMentionEnd+"*")
			}
			add(part)
		}
	}
	return out
}

// What may stand right after a mention, besides the full-width stops. A mention right after an opening bracket or quote,
// or right before a closing quote, names nobody in either width.
const (
	asciiMentionEnd     = ",.:;!?)]}"
	fullWidthMentionEnd = "\uff08\uff09\u3010\u3011\u300c\u300e\u300a" // brackets, and quotes that open
)

// isFullWidthStop reports whether r is the punctuation that ends a clause in Chinese or Japanese text.
func isFullWidthStop(r rune) bool {
	switch r {
	case '\uff0c', '\u3002', '\uff1a', '\uff1b', '\uff01', '\uff1f', '\u3001':
		return true
	}
	return false
}

func countRoundEvidence(runMsgs []collabwire.GroupMessage, round int) int {
	total := 0
	for _, m := range runMsgs {
		if m.ReturnedAfterTakeover {
			continue
		}
		if m.Round == round {
			total += len(m.EvidenceRefs)
		}
		for _, ann := range collabwire.ActiveAnnotationsForRevision(m) {
			if ann.Kind == collabwire.AnnotationKindEvidence && m.Round == round {
				total++
			}
		}
	}
	return total
}

func collectMinorityObjections(runMsgs []collabwire.GroupMessage) []string {
	var out []string
	for _, m := range runMsgs {
		if m.ReturnedAfterTakeover {
			continue
		}
		for _, ann := range collabwire.ActiveAnnotationsForRevision(m) {
			if ann.Kind == collabwire.AnnotationKindObjection {
				entry := fmt.Sprintf("%s: %s", ann.ActorID, ann.Text)
				if !slices.Contains(out, entry) {
					out = append(out, entry)
				}
			}
		}
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes])
}

func mergePolicyWithGroupDefaults(base, override collabwire.RunPolicy) collabwire.RunPolicy {
	out := base
	if override.Mode != "" {
		out.Mode = override.Mode
	}
	if override.ChairID != "" {
		out.ChairID = override.ChairID
	}
	if override.MaxAutoHandoffs > 0 {
		out.MaxAutoHandoffs = override.MaxAutoHandoffs
	}
	if override.MaxPingPongPerPair > 0 {
		out.MaxPingPongPerPair = override.MaxPingPongPerPair
	}
	if override.MaxRounds > 0 {
		out.MaxRounds = override.MaxRounds
	}
	if override.MaxNoEvidenceRounds > 0 {
		out.MaxNoEvidenceRounds = override.MaxNoEvidenceRounds
	}
	if override.MaxWallClockMs > 0 {
		out.MaxWallClockMs = override.MaxWallClockMs
	}
	if len(override.ParticipantOrder) > 0 {
		out.ParticipantOrder = slices.Clone(override.ParticipantOrder)
	}
	return out
}
