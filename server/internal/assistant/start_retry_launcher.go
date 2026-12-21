package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A task whose agent did not start because of its launcher on that computer (the terminal cannot run it, its key or
// model route is broken, its subscription is used up) starts again on another launcher of the same computer only when
// someone says so (#10365): task_retry's launcher, or the app's "Use <launcher> instead" (POST /api/v1/todos/{id}/retry
// with {launcher, model}, hello feature task_retry_launcher). The hub never swaps a named launcher by itself; it
// suggests (PlanTask.RetryWith) and checks the one asked for before anything is reopened. The task keeps its computer,
// directory and workspace (the checkout it already made is used again), so the retry is the same task on another
// launcher, not a new one.

// retryWith is another launcher (and its model) a retry starts a task's agent with; zero: the one its plan has. by: who
// asked (user), for the start_remedy step that records the change; "" when the caller writes its own (task_retry).
// answer: the owner's answer to the startup question the last start stopped on, typed into its kept tab first, where
// the retry then starts (start_answer.go). failedAt: only the failed start that ended then is started again (the asks
// route's todo:retry@<done_at>); zero: whichever the to-do has.
type retryWith struct {
	launcher, model, by, answer string
	failedAt                    time.Time
}

// retryRefused: a retry on another launcher refused before anything changed (409, the words say why).
type retryRefused struct{ error }

func (e retryRefused) Unwrap() error { return e.error }

// retryWithMax bounds the launchers a failed task suggests.
const retryWithMax = 3

// launcherSpecificFailure: err is a failed start that another launcher on the same computer may not have: the
// terminal could not run the launcher (launcher_missing), the computer does not have the one the plan named, its health
// record kept it off a fixed computer, or its error reads as its key, its model route or its subscription's limit. A
// computer that is offline or a link that dropped is not the launcher's, nor is Claude Code missing (every Claude Code
// launcher needs it), nor the request's own refusal.
func launcherSpecificFailure(err error) bool {
	if err == nil || taskapp.TransientStartErr(err) || errors.Is(err, errMachineOffline) || models.StartRefused(err) || models.StartStalled(err) {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == proto.CodeLauncherMissing {
		return true
	}
	var m *i18n.Message
	if errors.As(err, &m) && (m.Key == "assistant-tasks.fixed_launcher_unhealthy" || m.Key == "assistant-tasks.launcher_not_on_machine") {
		return true
	}
	kind := models.CodedLauncherErrorKind(err)
	codedKind := kind != ""
	if kind == "" {
		kind = models.ClassifyLauncherError(err.Error())
	}
	switch kind {
	case models.ErrKindAuth, models.ErrKindModelRoute, models.ErrKindUsageLimit:
		return true
	case models.ErrKindTimeout:
		// A node-coded timeout for one launcher's registration (agy_start_timeout, #24107) means that launcher or
		// its runtime failed on this computer and another launcher may work; the code names the class. A timeout
		// guessed from generic wait words stays on the transient/unknown retry paths and does not suggest a switch.
		if codedKind {
			return true
		}
	}
	return false
}

// personadMissing: t's start failed because the terminal could not run the file a Persona-managed launcher starts
// through (personad itself: launcher_missing, where terminal, a path it could not run, node/shellmiss.go). Every
// managed launcher starts through the same program, so none of them is a way out until that is fixed.
func (s *Service) personadMissing(ctx context.Context, t PlanTask) bool {
	a := t.ErrorArgs
	if t.ErrorCode != proto.CodeLauncherMissing || a["where"] != "terminal" || a["kind"] != "no_such_file" && a["kind"] != "permission_denied" {
		return false
	}
	return s.managedLauncher(ctx, cmp.Or(a["launcher"], t.Launcher))
}

// ranLauncher is the launcher task t's last start ran: the one its refusal names (runPlanTaskStart adds it when the
// node's does not), else the one its plan names or the default. A tier, a start-defaults policy or the agent.new
// binding may have chosen it, and the plan keeps only what the task named itself (storedLaunch), so the plan's
// launcher alone is not what failed.
func (s *Service) ranLauncher(ctx context.Context, t PlanTask) string {
	return cmp.Or(t.ErrorArgs["launcher"], s.models().StartLauncher(ctx, t.Launcher))
}

// managedLauncher: name is a Persona-managed launcher (Settings › Models), which a node runs through personad launch.
func (s *Service) managedLauncher(ctx context.Context, name string) bool {
	return name != "" && slices.ContainsFunc(s.models().StoredLaunchers(ctx), func(l models.StoredLauncher) bool { return l.Name == name })
}

// retryLaunchers are the launchers task t, whose start on computer m just failed with err, may start again with
// there (launcherAlternatives), suggested only for a failure of its launcher (launcherSpecificFailure); t carries the
// failure's code and args.
func (s *Service) retryLaunchers(ctx context.Context, m Device, t PlanTask, err error) []string {
	if t.Readonly && t.ErrorCode == "readonly_unsupported" && t.ErrorArgs["launchers"] != "" {
		// Only the node can inspect the permission flags on local shell launchers.
		names := strings.Split(t.ErrorArgs["launchers"], ",")
		return names[:min(len(names), retryWithMax)]
	}
	if !launcherSpecificFailure(err) {
		return nil
	}
	alts := s.launcherAlternatives(ctx, m, t)
	if modelRouteFailure(err) {
		// The launcher ran, its model did not ("Unknown model ID"): the same launcher with its own default model
		// (a launcher-only task_retry, retryOn) is the first way out, whatever family it runs (agy included).
		if failed := s.ranLauncher(ctx, t); failed != "" && !slices.Contains(alts, failed) {
			alts = append([]string{failed}, alts...)
			if len(alts) > retryWithMax {
				alts = alts[:retryWithMax]
			}
		}
	}
	return alts
}

// modelRouteFailure: err is a start its launcher refused for the model it was given (errKindModelRoute).
func modelRouteFailure(err error) bool {
	kind := models.CodedLauncherErrorKind(err)
	if kind == "" {
		kind = models.ClassifyLauncherError(err.Error())
	}
	return kind == models.ErrKindModelRoute
}

// launcherAlternatives are the launchers other than t's (and except) that t may start with on m:
// ordered agy first, then Claude family (plain claude first when m has Claude Code), then other
// non-Codex launchers, with Codex only as a last-resort fallback (or kept last for runbook/ops
// tasks). Read-only tasks only receive read-only-capable launchers. Unusable launchers, an agy whose default model is
// out of quota (agyDefaultModelExhausted) and managed launchers when personad is missing in the terminal are excluded.
func (s *Service) launcherAlternatives(ctx context.Context, m Device, t PlanTask, except ...string) []string {
	failed := s.ranLauncher(ctx, t)
	list, known := s.models().LaunchersHere(models.WithUnhidden(ctx, failed), m.ID)
	var configured []ConfiguredLauncher
	if known {
		for _, l := range list {
			configured = append(configured, ConfiguredLauncher{Launcher: l})
		}
		configured = models.SessionLaunchers(configured, s.hello(ctx).Models.Launchers[m.ID])
	}
	tierDesc := ""
	if strings.TrimSpace(t.Tier) != "" {
		if p, err := s.models().ActiveTiers(ctx); err == nil && p != nil {
			if own, ok := p.LookupTier(t.Tier); ok {
				tierDesc = p.Tiers[own].Description
			}
		}
	}
	noManaged := s.personadMissing(ctx, t)
	type altCandidate struct {
		name   string
		agent  string
		source string
	}
	var candidates []altCandidate
	seen := map[string]bool{}
	add := func(name, agent, source string, managed bool) {
		if name == "" || name == failed || slices.Contains(except, name) || seen[name] || managed && noManaged {
			return
		}
		if t.Readonly && !models.ReplacementReadonlyCompatible(name, agent, source) {
			return
		}
		if _, bad := s.models().LauncherUnusable(ctx, m.ID, name); bad {
			return
		}
		if s.models().AgyDefaultModelExhausted(ctx, m.ID, name, agent) { // the start has no model: agy's default would fail again
			return
		}
		seen[name] = true
		candidates = append(candidates, altCandidate{name: name, agent: agent, source: source})
	}
	if m.ClaudeVersion != "" || slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == "claude" }) {
		add("claude", "claude", "", false)
	}
	for _, l := range configured {
		if models.StartableLauncher(l.Launcher) && !l.RemoteAgent { // agy on remote agents runs only when someone picks it
			add(l.Name, l.AgentType, l.Source, compat.Source(l.Source) == "persona")
		}
	}
	ordered := models.SelectReplacementCandidates(candidates, func(c altCandidate) (string, string) {
		return c.name, c.agent
	}, models.IsRunbookOpsTask(t.Tier, tierDesc, t.Readonly, t.Title, t.Why))
	if len(ordered) > retryWithMax {
		ordered = ordered[:retryWithMax]
	}
	out := make([]string, 0, len(ordered))
	for _, c := range ordered {
		out = append(out, c.name)
	}
	return out
}

// retryOn makes task t, whose start failed on computer m, start again with another launcher (with.launcher, and
// with.model or that launcher's default), checked before anything changes: the launcher runs on m (fitLauncher: one
// m's list lacks is refused with the ones it has), is not one a health record says cannot run there now (a terminal
// record excepted: only a real start clears it, as an explicit retry on a fixed computer goes back to it), holds a
// read-only task read-only. A managed one is taken even after the terminal could not run personad itself: it is only
// left out of the suggestions (launcherAlternatives), since the owner may have fixed the terminal (or the node, which
// now hands terminals the home's spelling of its program) since that record. t keeps its
// computer, directory and workspace; its tier goes (it named the launcher before), and so does a start-defaults
// policy's pick (the task names the launcher now). Its permission mode stays when the launcher runs the same agent
// as the one that failed (a Codex task in plan mode stays in plan mode), and is settled again for another agent or
// when it was what Allow all made it; its why says what changed. No launcher is a bare retry and changes nothing here.
// A launcher-only override always selects that launcher's native model default, even when it is the plan's launcher.
func (s *Service) rememberRetryFrom(ctx context.Context, t *PlanTask, m Device, launcher string) {
	a := s.models().RetrySourceAgent(ctx, m.ID, launcher)
	t.RetryFromAgent, t.RetryFromAllowAll = a.Agent, a.AllowAll()
}

func (s *Service) retryOn(ctx context.Context, t *PlanTask, m Device, with retryWith) error {
	name, model := strings.TrimSpace(with.launcher), strings.TrimSpace(with.model)
	from := s.ranLauncher(ctx, *t)
	s.rememberRetryFrom(ctx, t, m, from)
	if name == "" {
		if model != "" {
			return planInvalid{i18n.Err("assistant-tasks.retry_model_without_launcher")}
		}
		return nil
	}
	// Compared with what the failed start ran (ranLauncher), not with the plan's launcher: a task whose tier or
	// start-defaults policy chose the launcher names none itself, and kept so, it would start on that one again.
	if name == t.Launcher && t.Tier == "" && model == "" && t.Model == "" {
		t.LauncherDefaultModel = true
		// The plan name can differ from the launcher the failed try actually ran (a policy/tier pick): returning to
		// the plan launcher is still a switch and must shed the old engine's binding and resolution snapshot.
		if models.SwitchingRetryLauncher(from, name) {
			t.Effort, t.Speed, t.Runtime, t.Channel, t.Host, t.Resolved = "", "", "", "", "", nil
		}
		return nil
	}
	machine := firstNonEmpty(m.Name, m.ID)
	alternatives := func() string {
		return cmp.Or(strings.Join(s.launcherAlternatives(ctx, m, *t, name), ", "), "—")
	}
	// A switch to another launcher does not inherit the failed launcher's
	// effort, speed, runtime/channel pin or host: each belongs to the old engine
	// and makes the replacement refuse the start as incompatible. Same-launcher
	// retries keep them. Compute before resolving so the preflight draft does
	// not carry the old host into the replacement pair.
	effort, speed, runtime, channel, host := models.RetrySwitchBinding(
		t.Effort, t.Speed, t.Runtime, t.Channel, t.Host, from, name)
	resolved, _, err := s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
		Draft:   assistantwire.LaunchDraftInput{Machine: m.ID, Host: host, Launcher: name, Model: model, ReadonlyWork: t.Readonly, LegacyPermissionMode: t.Permission, Todo: t.TodoID},
		DraftFn: launchadapt.DraftFromTaskPlan, SkipModelDefaults: model == "", FailClosedReadonly: true, Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}.WithPlacementHealth())
	if err != nil {
		if lr, ok := errors.AsType[*assistantwire.LaunchRefusalError](err); ok && lr.Code == assistantwire.LaunchFailInvalid {
			return planInvalid{err}
		}
		return retryRefused{err}
	}
	if r, bad := s.models().LauncherUnusableNowFor(ctx, m.ID, name, model); bad && r.Kind != models.ErrKindNotInTerminal && name != from {
		return retryRefused{i18n.Err("assistant-tasks.retry_launcher_unusable", i18n.Args{
			"launcher": name, "machine": machine, "reason": r.Error, "launchers": alternatives()})}
	}
	agent := models.StartAgent{Agent: resolved.Runtime, AutoAccept: resolved.Runtime == "claude"}
	if l, ok := s.models().ManagedNamed(ctx, name); ok {
		agent.Source, agent.AutoAccept = "persona", agent.AutoAccept || l.AgentType() == "claude"
	}
	t.Resolved = nil
	t.Launcher, t.Model, t.Tier = name, model, ""
	t.LauncherDefaultModel = model == ""
	t.Effort, t.Speed, t.Runtime, t.Channel, t.Host = effort, speed, runtime, channel, host
	modes := models.StartTakesModes(agent.Agent)
	if !models.StartTakesEffort(agent.Agent) {
		t.Effort = ""
	}
	if !t.preservePermission {
		if agent.AllowAll() {
			t.Permission = "bypassPermissions"
		} else {
			// Settled again, as task_plan settles it, only for another agent than the one that failed, or when the
			// mode is what Allow all gave that one (Claude Code's, Auto Accept's): the same agent keeps the task's own.
			if t.RetryFromAgent != agent.Agent || t.RetryFromAllowAll {
				t.Permission = ""
			}
			t.normalizeReadonlyPermission(readonlyModeOf(s.settings(ctx)))
			if t.Permission == "" && modes {
				t.Permission = s.taskPermission(ctx, t.Machine, nil)
			}
		}
	}
	t.RetryWith = nil
	if name != from {
		t.noteWhy(i18n.T(s.lang(ctx), "assistant-tasks.retried_on_launcher", i18n.Args{"to": name, "from": from, "machine": machine}))
		s.logf("task %s: retrying its start on %s with launcher %s instead of %s", t.TodoID, m.ID, name, from)
	}
	return nil
}
