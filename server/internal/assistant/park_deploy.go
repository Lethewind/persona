package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/deployverify"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/repository"
)

type parkDeployment = deployverify.Target
type parkDeploymentObservation = deployverify.Observation
type parkDeploymentAdmission = deployverify.WaitAdmission

func (s *Service) externalDeploymentVerifier(ctx context.Context) deployverify.Verifier {
	if settings, ok := s.savedSettings(ctx); ok && deployverify.Enabled(settings.ExternalDeployVerifiers) {
		verifier, _ := s.ext.(deployverify.Verifier)
		return verifier
	}
	return nil
}

func parkedDeployment(p *TaskReview) (parkDeployment, bool) {
	if p == nil || p.Handoff != nil || p.WaitingOn != parkExternalEvent || p.Evidence == nil || p.Evidence.Deploy == nil {
		return parkDeployment{}, false
	}
	d := *p.Evidence.Deploy
	return d, deployverify.ValidTarget(d)
}

func (s *Service) forwardDeploymentSkipToWait(ctx context.Context, it *InboxItem, t Todo, url string) (todoForwardDelivery, bool) {
	p := todoParking(t)
	d, bound := parkedDeployment(p)
	if !bound || !d.Local() || p.AgentWait == nil || it.Connector == nil ||
		!inboxcontext.DeploymentWaitMatches(normalizePRKey(it.Connector.URL), normalizePRKey(url), string(it.Connector.HeadOID), d.Commit, it.UpdatedAt, p.At) {
		return todoForwardDelivery{}, false
	}
	identity, link, err := repository.ParseTaskLink(it.Connector.URL)
	if err != nil || link.Kind != "pull_request" || !strings.EqualFold(identity.Path, d.Repository) {
		return todoForwardDelivery{}, false
	}
	prs, err := s.todoDeliveryPRs(ctx, t)
	if err != nil {
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}, true
	}
	if !slices.ContainsFunc(prs, func(pr string) bool { return normalizePRKey(pr) == normalizePRKey(url) }) {
		return todoForwardDelivery{}, false
	}
	if hub, err := s.runningHubCommit(ctx); err == nil {
		list := s.deployedListFor(hub)
		if strings.EqualFold(hub, d.Commit) || list != nil && strings.EqualFold(list.Repository(), d.Repository) && list.Contains(d.Commit) {
			return todoForwardDelivery{}, false
		}
	}
	worker := p.AgentWait
	_, changed, err := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		return taskOpen(cur) && !cur.AgentAborted(worker.Machine, worker.Session)
	}, func(v *Supervision) bool {
		cur := v.parking()
		if cur == nil || !cur.At.Equal(p.At) || cur.AgentWait == nil || cur.AgentWait.identity() != worker.identity() ||
			cur.AgentWait.Outcome != "" || !cur.DeployObservation.CheckedAt.IsZero() {
			return false
		}
		cur.AgentWait.Outcome = agentWaitOutcomeDeploySkipped
		cur.AgentWait.Failure = clip(it.Context, 3500)
		return true
	})
	if err != nil {
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}, true
	}
	if changed {
		s.startAgentWaitSweep(ctx, time.Now())
	}
	return todoForwardDelivery{
		status: TodoForwardQueued, machineID: worker.Machine, sessionID: worker.Session,
		clientMsgID: waitUntilMessageID(t.ID, p), commitLedger: true,
	}, changed
}

func (s *Service) sweepParkDeployments(now time.Time, hub string) {
	s.tasks.turns.judging.RunTimeout(context.Background(), "", 30*time.Second, func(ctx context.Context) {
		verifier := s.externalDeploymentVerifier(ctx)
		if hub == "" && verifier == nil || s.ensureTodosLoaded(ctx) != nil {
			return
		}
		s.todos.mu.RLock()
		var tasks []Todo
		for _, t := range s.todos.todos {
			if d, ok := parkedDeployment(todoParking(*t)); ok && taskOpen(*t) && (d.Local() && hub != "" || !d.Local() && verifier != nil) {
				tasks = append(tasks, copyTodoLocked(t))
			}
		}
		s.todos.mu.RUnlock()
		if len(tasks) == 0 {
			return
		}
		manifest := s.deployedListFor(hub)
		results := map[parkDeployment]parkDeploymentObservation{}
		for _, t := range tasks {
			if ctx.Err() != nil {
				return
			}
			held := todoParking(t)
			d, _ := parkedDeployment(held)
			o, checked := results[d]
			if !checked {
				if d.Local() {
					if !s.parkReadDue("deploy|"+d.Commit+"|"+hub, now) {
						continue
					}
					o = deployverify.LocalWait(ctx, d, hub, manifest, s.forge().Contains, s.runningHubCommit)
				} else {
					o = s.deploy.external.Wait(ctx, verifier, d, now)
				}
				results[d] = o
			}
			if o.HasBuild() && (d.Local() || s.externalDeploymentVerifier(ctx) != nil) {
				o.CheckedAt = time.Now().UTC()
				s.applyParkDeployment(ctx, t.ID, held, d, o)
			}
		}
	})
}

func (s *Service) applyParkDeployment(ctx context.Context, id string, held *TaskReview, d parkDeployment, o parkDeploymentObservation) {
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	v, changed, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		p := v.parking()
		current, bound := parkedDeployment(p)
		t, ok := s.todoNow(id)
		if !ok || !taskOpen(t) || !bound || current != d || !p.At.Equal(held.At) || o.CheckedAt.Before(p.At) ||
			!d.Local() && (p.WatchStopped || !p.Until.IsZero() && !o.CheckedAt.Before(p.Until)) {
			return false
		}
		p.DeployObservation = o
		v.State = reviewPending
		return true
	})
	if err != nil {
		s.logf("task %s: record deployed wait: %v", id, err)
	}
	if changed {
		s.signal(superviseSignal{Todo: id, Kind: sigReview, Key: reviewKey(&v), ParkWake: true})
	}
}

func (v *Supervision) parkDeploymentDetail() string {
	if v == nil || v.State != reviewPending || v.PendingSince == nil || len(v.Reviews) == 0 {
		return ""
	}
	p := &v.Reviews[len(v.Reviews)-1]
	d, bound := parkedDeployment(p)
	o := p.DeployObservation
	if !bound || !o.HasBuild() || !o.PendingSince.Equal(v.PendingSince.Truncate(time.Microsecond)) {
		return ""
	}
	return deployverify.ObservationDetail(o, d)
}
