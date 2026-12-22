package dispatchcontrol

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/todo/visual"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type Executor struct {
	ext             any
	store           reworkescalation.SettingStore
	readTodoRun     func(context.Context, string) (*db.TodoRun, error)
	getDispatchMode func(context.Context) (string, error)
	profile         func(context.Context) (*assistantwire.ModelProfile, error)
	routing         func(context.Context, string) (*db.ModelRoutingRow, error)
	criteria        func(string, string, string) ([]string, bool)
	handoff         func(context.Context, string, string, assistantwire.TierCandidate, string, func(context.Context) error) (string, string, error)
}

func NewExecutor(ext any, store reworkescalation.SettingStore, read func(context.Context, string) (*db.TodoRun, error), mode func(context.Context) (string, error), profile func(context.Context) (*assistantwire.ModelProfile, error), routing func(context.Context, string) (*db.ModelRoutingRow, error), criteria func(string, string, string) ([]string, bool), handoff func(context.Context, string, string, assistantwire.TierCandidate, string, func(context.Context) error) (string, string, error)) *Executor {
	return &Executor{ext, store, read, mode, profile, routing, criteria, handoff}
}

// Only a host signal can supply these fields.
type Execution struct {
	snapshot                   Snapshot
	gate                       Gate
	lease                      *Lease
	machine, session, feedback string
	isolated                   bool
}

func Observation(q Snapshot, machine, session string) Execution {
	return Execution{snapshot: q, machine: machine, session: session}
}

// checkedDispatchBrief snapshots all current requirements and decisions.
// No transcript or user input goes to the policy extension.
func (s *Executor) checkedDispatchBrief(ctx context.Context, x Execution, c Config) (string, error) {
	q := x.snapshot
	material, err := visual.ReadDecisionSnapshot(ctx, s.store, q.Todo)
	if err != nil || material.Todo() == nil || material.Todo().DoneAt != nil || material.Revision() != q.Requirements || len(material.Blockers()) != 0 || !slices.Contains(c.Projects, material.Todo().Project) {
		return "", ErrRejected
	}
	run, err := s.readTodoRun(ctx, q.Todo)
	if err != nil || run == nil || fmt.Sprintf("%d.%d", run.ReopenEpoch, run.RunEpoch) != q.Attempt {
		return "", ErrRejected
	}
	criteria, ok := s.criteria(q.Todo, x.machine, x.session)
	if !ok {
		return "", ErrRejected
	}
	items := []string{material.Title(), material.Todo().Notes}
	for _, d := range material.Decisions() {
		items = append(items, d.Question, d.Choice)
	}
	items = append(items, criteria...)
	b, err := json.Marshal(items)
	if err != nil || len(b) > 32768 {
		return "", ErrRejected
	}
	return fmt.Sprintf("Preserve every current requirement and decision in this list. Verify each item before delivery.\n%s\nReview feedback:\n%s", b, x.feedback), nil
}

// evaluateExecution receives the review line's already deduplicated signal.
// The serving path is observation only. An isolated run still uses the normal
// takeover, source, permission, workspace, persistence and launch checks.
func (s *Executor) Evaluate(ctx context.Context, x Execution, raw string, ordinary Commit) (Proposal, error) {
	q := x.snapshot
	c, err := Parse([]byte(raw))
	if err != nil || c.Mode == "off" || c.Mode == "live" && !x.isolated || q.Phase != "execution" || q.Policy != "v1" || q.Key != WithActionKey(q).Key {
		return Proposal{}, ErrRejected
	}
	profile, err := s.profile(ctx)
	if err != nil || profile == nil {
		return Proposal{}, ErrRejected
	}
	allowed := Initial(Snapshot{Kind: q.Kind}, c, profile, nil)
	if !q.Locked && (allowed.Locked || !slices.Equal(q.Routes, allowed.Routes)) {
		return Proposal{}, ErrRejected
	}
	call, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	reply, err := Advice(call, s.ext, c, q)
	if err != nil {
		return Proposal{}, err
	}
	if c.Mode == "shadow" {
		return Apply(ctx, q, reply, Gate{Mode: "shadow"}, nil)
	}
	if x.lease == nil || x.session == "" || x.machine == "" || x.gate.Lease != Digest(x.machine, x.session, q.Attempt) {
		return Proposal{}, ErrRejected
	}
	g := x.gate
	g.Mode = c.Mode
	g.Handoff = c.Handoff
	g.Wait = c.Wait
	ladder, err := reworkescalation.Load(ctx, s.store)
	if err != nil {
		return Proposal{}, err
	}
	g.Escalation = ladder.Enabled()
	return x.lease.Execute(ctx, q, reply, g, func(ctx context.Context, p Proposal, key string) (string, error) {
		now, err := s.getDispatchMode(ctx)
		if err != nil || now != raw {
			return "", ErrRejected
		}
		brief, err := s.checkedDispatchBrief(ctx, x, c)
		if err != nil {
			return "", err
		}
		if p.Action != "handoff" {
			if ordinary == nil {
				return "", ErrRejected
			}
			return g.Lease, ordinary(ctx, q, p, g, key)
		}
		latest, err := s.profile(ctx)
		if err != nil || latest == nil || Initial(Snapshot{Kind: q.Kind}, c, latest, nil).Revision != allowed.Revision {
			return "", ErrRejected
		}
		prior, err := s.routing(ctx, q.Todo)
		if err != nil || prior == nil || !prior.Active || prior.SessionID != x.session || prior.ProfileID != profile.ID || prior.Tier == "" || prior.Tier != Role(q.Kind, "", profile.Tiers) {
			return "", ErrRejected
		}
		i := slices.Index(q.Routes, q.Current)
		list := reworkescalation.TierList(profile, prior.Tier)
		if i < 0 || i != prior.Candidate || i+1 >= len(list) || list[i].Launcher != prior.Launcher || list[i].Model != prior.Model || list[i].Effort != prior.Effort {
			return "", ErrRejected
		}
		next := list[i+1]
		if next.Launcher == "" || next.Model == "" {
			return "", ErrRejected
		}
		check := func(ctx context.Context) error {
			if latest, err := s.getDispatchMode(ctx); err != nil || latest != raw {
				return ErrRejected
			}
			current, err := s.checkedDispatchBrief(ctx, x, c)
			if err != nil || current != brief {
				return ErrRejected
			}
			return nil
		}
		machine, session, err := s.handoff(ctx, q.Todo, key, next, brief, check)
		if err != nil {
			return "", err
		}
		return Digest(machine, session, q.Attempt), nil
	})
}

// Reserve is entered only by the manager's private checked handoff path.
// No field from a posted owner request enables it.
func (s *Executor) Reserve(ctx context.Context, h assistantwire.TodoContextHandoff, check func(context.Context) error) (context.Context, error) {
	st, ok := s.store.(interface {
		DispatchRequirements(context.Context, string) (string, error)
		ReserveDispatch(context.Context, string, string, string, string, string, string, db.TodoRun) (context.Context, error)
	})
	if !ok || check == nil || h.BriefRevision == "" {
		return ctx, ErrRejected
	}
	todo := string(h.TodoID)
	run, err := s.readTodoRun(ctx, todo)
	if err != nil || run == nil {
		return ctx, ErrRejected
	}
	requirements, err := st.DispatchRequirements(ctx, todo)
	if err != nil {
		return ctx, err
	}
	if err := check(ctx); err != nil {
		return ctx, err
	}
	return st.ReserveDispatch(ctx, todo, string(h.ID), string(h.SourceMachine), string(h.SourceSession), h.BriefRevision, requirements, *run)
}

func Recover(ctx context.Context, store any, h *assistantwire.TodoContextHandoff) error {
	st, ok := store.(interface {
		RecoverDispatch(context.Context, string, string, string, string) error
	})
	if !ok {
		return ErrRejected
	}
	return st.RecoverDispatch(ctx, string(h.TodoID), string(h.ID), string(h.TargetMachine), string(h.TargetSession))
}

// HandoffTarget validates the checked owner-handoff result and returns the
// canonical target machine/session. A rejected or incomplete handoff is ErrRejected.
func HandoffTarget(h *assistantwire.TodoContextHandoff, err error) (string, string, error) {
	if err != nil {
		return "", "", err
	}
	if h == nil || h.DeliveryStatus != "accepted" || h.TargetSession == "" || h.TargetMachine == "" {
		return "", "", ErrRejected
	}
	return string(h.TargetMachine), string(h.TargetSession), nil
}

// NeedsRecover reports whether a dispatch-checked handoff hit an existing
// non-accepted but targeted row that recovery can reconcile.
func NeedsRecover(dispatchCheck func(context.Context) error, claimOK bool, h *assistantwire.TodoContextHandoff) bool {
	return dispatchCheck != nil && claimOK && h != nil && h.DeliveryStatus != "accepted" && h.TargetSession != ""
}

// RecoveredHandoff recovers an existing dispatch handoff row and re-reads it
// by operation. Unavailable is true when recovery succeeded but the row could
// not be re-read (the host answers 503); otherwise a non-nil error is a
// recovery failure (409).
func RecoveredHandoff(ctx context.Context, store any, existing *assistantwire.TodoContextHandoff, get func(context.Context, string, string) (*assistantwire.TodoContextHandoff, error), todoID, op string) (h *assistantwire.TodoContextHandoff, unavailable bool, err error) {
	if err = Recover(ctx, store, existing); err != nil {
		return nil, false, err
	}
	if h, err = get(ctx, todoID, op); err != nil || h == nil {
		return nil, true, ErrRejected
	}
	return h, false, nil
}
