package assistant

import (
	"cmp"
	"context"
	"net/http"
	"runtime/debug"

	"github.com/nwverse/persona/server/internal/assistant/bgjob"
	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// The ports the kernel's registry takes from the Service (kernel/seam; docs/server/architecture.md "Validated and
// sealed"). New makes the registry with newRegistry, the modules register through it, and New returns it sealed.

// newRegistry is the registry the Service's modules register through, kept as s.kernel: the Service answers their
// bus methods and runs their hooks through it (seam_slots.go).
func (s *Service) newRegistry() *seam.Registry {
	s.kernel = seam.NewRegistry(seamRoutes{s}, seamAccess{}, seamBodies{}, seamDefects{s})
	return s.kernel
}

// seamRoutes serves a module's routes the way New's own route calls are served (Service.serveRoute).
type seamRoutes struct{ s *Service }

func (t seamRoutes) Install(r seam.Route) { r.Accept(t) }

func (t seamRoutes) VisitRoute(pattern string, serve http.HandlerFunc) {
	t.s.serveRoute(pattern, serve)
}

// seamAccess is fullRole: a device that may do everything (RoleHeader).
type seamAccess struct{}

func (seamAccess) Full(r *http.Request) bool { return fullRole(r) }

// seamBodies is writeBodyErr: 413 for a body over the limit, else 400.
type seamBodies struct{}

func (seamBodies) Write(w http.ResponseWriter, err, bad error) { writeBodyErr(w, err, bad) }

// seamDefects logs a defect a module's route raised, with its stack, before the kernel answers it with 500.
type seamDefects struct{ s *Service }

func (d seamDefects) Report(r *http.Request, err defect.Defect) {
	d.s.logf("assistant: defect on %s: %v\n%s", r.Pattern, err, debug.Stack())
}

func (s *Service) JobStore() bgjob.Store {
	st, _ := s.store().(bgjob.Store)
	return st
}
func (s *Service) JobReady(ctx context.Context) bool {
	return s.knowledge != nil && s.knowledge.Connected() && !s.hello(ctx).Assistant.Standby
}
func (s *Service) JobCaller(ctx context.Context) bgjobwire.Caller {
	c, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	if c.machine == "" || c.conversation == "" {
		return bgjobwire.Caller{}
	}
	role := s.supervisionRoleOf(ctx, c.conversation)
	cfg := s.settings(ctx)
	if role.IsMain() && !s.sameMachine(c.machine, cfg.mainRouteMachine()) {
		return bgjobwire.Caller{}
	}
	if role.IsLeader() {
		seat, ok := s.activeSupervisor(ctx, c.conversation)
		if !ok || seat.MachineID != "" && !s.sameMachine(c.machine, seat.MachineID) {
			return bgjobwire.Caller{}
		}
	}
	background := role.IsBackground() && s.backgroundReviewerAvailable(ctx, cfg, c.conversation)
	if role.IsBackground() && (!background || !s.sameMachine(c.machine, cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID))) {
		return bgjobwire.Caller{}
	}
	r := s.callerRestrictions(ctx, s.canonical(c.machine), c.conversation)
	return bgjobwire.Caller{Session: bgjobwire.SupervisorID(c.conversation), MainSpace: s.agentCallerSpace(ctx, c.machine, c.conversation) == "", Main: role.IsMain(), Leader: role.IsLeader(), Background: background,
		Guest: r.guest || r.failed, Tainted: r.tainted || r.external || r.waking, Trusted: s.autonomousCaller(ctx, c.machine, c.conversation).Trusted()}
}
func (s *Service) JobRoute(ctx context.Context, id string) (main, parent string, private, toolAllowed bool) {
	cfg := s.settings(ctx)
	main = cfg.Main
	if id == main {
		return main, "", false, id != ""
	}
	parent = bgjob.Parent(s.supervisionChainAbove(ctx, id))
	background := id == cfg.BackgroundSupervisor && s.backgroundReviewerAvailable(ctx, cfg, id)
	seat, known := s.activeSupervisor(ctx, id)
	known = known || background
	private = !known || s.privateSeats(ctx, main)[id] || s.privateSupervisor(ctx, seat.Space)
	machine := seat.MachineID
	if background {
		machine = cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID)
	}
	toolAllowed = !private && (background || seat.IsDirection() && seat.Space == "") && s.agentCallerSpace(ctx, machine, id) == ""
	return main, parent, private, toolAllowed
}
func (s *Service) JobSignal(kind, to string, wake bgjobwire.Wake) bool {
	if kind == bgjob.Completed {
		dc.CompleteBackgroundSignal(s.runCtx(), s.store(), wake.JobID, s.logf, s.startAgentWaitSweep)
	}
	return s.signalReplacing(nil, superviseSignal{Kind: kind, Key: "bgjob:" + string(wake.JobID), To: to, BgJob: &wake})
}
func (s *Service) JobLink(_ context.Context, web, id string) string {
	return sessionLink(web, "", id, true)
}
