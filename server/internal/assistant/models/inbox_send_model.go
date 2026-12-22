package models

import (
	"cmp"
	"context"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/turnerr"
)

// PrepareInboxSessionSend synchronizes an existing inbox processing session's next session.send
// params with either an explicit per-session model_pick or an updated inbox.agent model binding.
//
// Precedence and invariants:
//  1. Explicit per-session model_pick always takes precedence over inbox.agent defaults.
//     If the pick cannot be read (logical-conversation lookup or model-picks store failure),
//     delivery fails closed with that error rather than falling back to inbox.agent or detaching.
//     An explicit pick that cannot run in place on the existing session returns an explicit
//     refusal error rather than silently detaching and dropping the user's pick.
//  2. Without an explicit model_pick, when neither inbox.agent nor agent.new has a configured
//     model binding or the session already matches the resolved (launcher, model, effort),
//     params are left bare (zero unsolicited model drift).
//  3. When the resolved inbox.agent binding cannot run in place on the existing session
//     (different engine kind, runtime-vs-native boundary, or managed private profile boundary),
//     crossEngine returns true and params are untouched so the caller can detach and start fresh.
//  4. When the resolved target diverges within the same compatible execution boundary, params
//     receive launcher, model, effort, exec, model_fingerprint, and proc_fingerprint while
//     preserving permission_mode.
func (c *Component) PrepareInboxSessionSend(ctx context.Context, machine, sid string, params map[string]any) (crossEngine bool, err error) {
	if c == nil || c.host == nil || params == nil || sid == "" {
		return false, nil
	}
	pick, hasPick, err := c.ReadModelPick(ctx, machine, sid)
	if err != nil {
		return false, err
	}
	sess, sessKnown := c.host.NodeSession(machine, sid)
	if !sessKnown {
		sess, sessKnown = c.host.Session(ctx, machine, sid)
	}
	if hasPick && strings.TrimSpace(pick.Launcher) != "" {
		if sessKnown && c.inboxSessionIncompatibleInPlace(ctx, machine, sess, pick.Launcher, pick.Runtime, pick.Channel) {
			return false, c.inboxIncompatiblePickErr(ctx, machine, sid, pick)
		}
		if applyErr := c.applyInboxPickParams(ctx, machine, params, pick); applyErr != nil {
			if proto.IsExternalLauncher(pick.Launcher) {
				return false, applyErr
			}
			c.host.Logf("[%s] %s: inbox model pick could not be applied: %v; keeping current session model", machine, textfmt.Short(sid), applyErr)
		}
		return false, nil
	}
	if !sessKnown || !c.hasConfiguredInboxBinding(ctx) {
		return false, nil
	}
	resolveCtx := WithPoolMachine(ctx, machine)
	def := c.DefaultOf(PurposeAgent)
	b, resolveErr := def.resolve(resolveCtx)
	if resolveErr != nil {
		c.host.Logf("[%s] %s: inbox default model could not be resolved: %v; keeping current session model", machine, textfmt.Short(sid), resolveErr)
		return false, nil
	}
	targetLauncher, ok := strings.CutPrefix(strings.TrimSpace(b.Provider), "launcher.")
	if !ok || targetLauncher == "" || proto.IsExternalLauncher(targetLauncher) {
		return false, nil
	}
	if c.inboxSessionIncompatibleInPlace(resolveCtx, machine, sess, targetLauncher, "", "") {
		return true, nil
	}
	if c.inboxSessionMatchesBinding(resolveCtx, machine, sess, targetLauncher, b) {
		return false, nil
	}
	if applyErr := c.applyInboxDefaultParams(resolveCtx, machine, params, def); applyErr != nil {
		c.host.Logf("[%s] %s: inbox updated model could not be applied: %v; keeping current session model", machine, textfmt.Short(sid), applyErr)
	}
	return false, nil
}

// InboxSessionEngineCompatible reports whether a candidate closed twin session can be reused
// for a new inbox item under the current inbox.agent binding. Closed sessions with an explicit
// per-session model_pick or an incompatible engine/runtime/managed-profile boundary are skipped;
// errors reading model picks fail closed so an unreadable pick book never authorizes reuse.
func (c *Component) InboxSessionEngineCompatible(ctx context.Context, machine string, sess proto.Session) (bool, error) {
	if c == nil || c.host == nil {
		return true, nil
	}
	if sess.SessionID != "" {
		_, hasPick, err := c.ReadModelPick(ctx, machine, sess.SessionID)
		if err != nil {
			return false, err
		}
		if hasPick {
			return false, nil
		}
	}
	if !c.hasConfiguredInboxBinding(ctx) {
		return true, nil
	}
	resolveCtx := WithPoolMachine(ctx, machine)
	b, err := c.DefaultOf(PurposeAgent).resolve(resolveCtx)
	if err != nil {
		return true, nil
	}
	targetLauncher, ok := strings.CutPrefix(strings.TrimSpace(b.Provider), "launcher.")
	if !ok || targetLauncher == "" || proto.IsExternalLauncher(targetLauncher) {
		return true, nil
	}
	return !c.inboxSessionIncompatibleInPlace(resolveCtx, machine, sess, targetLauncher, "", ""), nil
}

func (c *Component) inboxIncompatiblePickErr(ctx context.Context, machine, sid string, pick ModelPick) error {
	if err := c.OtherKindPick(ctx, machine, sid, pick.Launcher); err != nil {
		return err
	}
	if err := c.StalePickRefusal(ctx, machine, sid, pick, c.host.Lang(ctx)); err != nil {
		return err
	}
	return &rpc.Error{
		Code:    assistantwire.CodeLauncherOtherKind,
		Message: "explicit conversation model pick requires a new session",
	}
}

func (c *Component) hasConfiguredInboxBinding(ctx context.Context) bool {
	if c.PurposeLaunchPool(ctx, PurposeAgent) != "" {
		return true
	}
	for _, id := range []string{PurposeAgent, "agent.new"} {
		rec, err := c.ModelRecord(ctx, id)
		if err != nil {
			continue
		}
		if rec.Binding.Provider != "" || rec.Binding.Model != "" || rec.Binding.Effort != "" ||
			!rec.Binding.Orchestrator.Empty() || rec.Pool != "" || len(rec.FallbackList()) > 0 {
			return true
		}
	}
	return false
}

func (c *Component) inboxSessionEngine(ctx context.Context, machine string, sess proto.Session) string {
	if kind := AssistantKind(strings.TrimSpace(sess.Agent)); kind != "" {
		return kind
	}
	if launcher := strings.TrimSpace(sess.Launcher); launcher != "" {
		return AssistantKind(c.LauncherAgent(WithUnhidden(ctx, launcher), machine, launcher))
	}
	return ""
}

// inboxSessionIncompatibleInPlace reports whether switching sess on machine to targetLauncher
// requires starting a fresh session rather than sending in place: cross-engine switches,
// runtime-vs-native CLI mismatches, and Claude managed private profile boundaries.
func (c *Component) inboxSessionIncompatibleInPlace(ctx context.Context, machine string, sess proto.Session, targetLauncher, targetRuntime, targetChannel string) bool {
	targetLauncher = strings.TrimSpace(targetLauncher)
	if targetLauncher == "" {
		return false
	}
	sessEngine := c.inboxSessionEngine(ctx, machine, sess)
	targetEngine := AssistantKind(c.LauncherAgent(WithUnhidden(ctx, targetLauncher), machine, targetLauncher))
	if sessEngine != "" && targetEngine != "" && sessEngine != targetEngine {
		return true
	}
	curLauncher := strings.TrimSpace(sess.Launcher)
	targetRuntimeSrc := c.LauncherRuntimeSource(WithUnhidden(ctx, targetLauncher), machine, targetLauncher)
	if sess.SourceKind == proto.SourceRuntime {
		if curLauncher != "" && curLauncher != targetLauncher {
			return true
		}
		if curLauncher == "" && targetRuntimeSrc == "" {
			return true
		}
	} else if curLauncher == "" && targetRuntimeSrc != "" {
		return true
	} else if curLauncher != "" && curLauncher != targetLauncher {
		curRuntimeSrc := c.LauncherRuntimeSource(WithUnhidden(ctx, curLauncher), machine, curLauncher)
		if curRuntimeSrc != targetRuntimeSrc {
			return true
		}
		from := ModelPick{Launcher: curLauncher}
		to := ModelPick{Launcher: targetLauncher, Runtime: targetRuntime, Channel: targetChannel}
		if c.LeavesPrivateProfile(ctx, from, to) {
			return true
		}
	}
	return false
}

func inboxSessionRunningModel(sess proto.Session) string {
	if sess.RequestedModel != nil {
		return strings.TrimSpace(*sess.RequestedModel)
	}
	return strings.TrimSpace(sess.Model)
}

func (c *Component) inboxSessionMatchesBinding(ctx context.Context, machine string, sess proto.Session, targetLauncher string, b assistantwire.ModelBinding) bool {
	if !b.Orchestrator.Empty() {
		return false
	}
	rawModel, rawEffort := strings.TrimSpace(b.Model), strings.TrimSpace(b.Effort)
	targetModel, targetEffort, foldedEffort := rawModel, rawEffort, ""
	if rawModel != "" {
		targetModel, targetEffort = c.normalizeAgyVariantOn(ctx, machine, targetLauncher, "", rawModel, rawEffort)
		if targetEffort == "" && rawEffort != "" && !strings.EqualFold(targetModel, rawModel) {
			foldedEffort = rawEffort
		}
	}
	curLauncher := strings.TrimSpace(sess.Launcher)
	launcherMatches := curLauncher == targetLauncher ||
		(curLauncher == "" && targetLauncher == "claude" && targetModel == "" && targetEffort == "" && rawEffort == "")
	if !launcherMatches {
		return false
	}
	running := inboxSessionRunningModel(sess)
	if targetModel != "" {
		if !strings.EqualFold(running, targetModel) {
			if targetEffort == "" || !c.launcherIsAgy(ctx, machine, targetLauncher, "") {
				return false
			}
			effModel := EffectiveRequestedModel("agy", running, &proto.ModelPick{
				Launcher: targetLauncher, Model: targetModel, Effort: targetEffort,
			})
			if !strings.EqualFold(running, effModel) {
				return false
			}
			foldedEffort = targetEffort
			targetEffort = ""
		}
	} else if sess.RequestedModel != nil && strings.TrimSpace(*sess.RequestedModel) != "" {
		return false
	}
	curEffort := strings.TrimSpace(sess.Effort)
	if targetEffort != "" {
		return strings.EqualFold(curEffort, targetEffort)
	}
	if foldedEffort != "" {
		return curEffort == "" || strings.EqualFold(curEffort, foldedEffort)
	}
	// When the binding specifies no explicit effort (rawEffort == ""), an implicit runtime
	// default (such as Claude "auto"/"medium" or an AGY folded model's intrinsic effort)
	// does not represent config drift.
	return true
}

func (c *Component) applyInboxPickParams(ctx context.Context, machine string, params map[string]any, pick ModelPick) error {
	p := maps.Clone(params)
	hadMachine := false
	if _, ok := p["machine_id"]; ok {
		hadMachine = true
	} else if machine != "" {
		p["machine_id"] = machine
	}
	err := PreservePermissionMode(p, func() error {
		return c.ApplyPickFor(ctx, PurposeAgent, p, pick)
	})
	if err != nil {
		return err
	}
	delete(p, "launch")
	if !hadMachine {
		delete(p, "machine_id")
	}
	maps.Copy(params, p)
	return nil
}

func (c *Component) applyInboxDefaultParams(ctx context.Context, machine string, params map[string]any, def *Default) error {
	p := maps.Clone(params)
	hadMachine := false
	if _, ok := p["machine_id"]; ok {
		hadMachine = true
	} else if machine != "" {
		p["machine_id"] = machine
	}
	err := PreservePermissionMode(p, func() error {
		return def.Apply(ctx, p)
	})
	if err != nil {
		return err
	}
	delete(p, "launch")
	if !hadMachine {
		delete(p, "machine_id")
	}
	maps.Copy(params, p)
	return nil
}

func inboxUpstreamDiagnostic(class string) (assistantwire.PurposeFailureKind, string) {
	switch class {
	case turnerr.UpstreamNoAccount:
		return assistantwire.PurposeFailureUpstream, "503 no_account: no eligible upstream account"
	case turnerr.UpstreamOverloaded:
		return assistantwire.PurposeFailureRateLimit, "529 overloaded: upstream model service overloaded"
	case turnerr.UpstreamRateLimit:
		return assistantwire.PurposeFailureRateLimit, "429 rate_limit: upstream rate limit or quota reached"
	default:
		return "", ""
	}
}

// RecordInboxSessionUpstreamFailure records a classified upstream failure (503 no_account,
// 529 overloaded, 429 rate limit) observed on an inbox processing session turn into purpose
// and launcher/capacity/channel health diagnostics. Fail-open and non-blocking.
func (c *Component) RecordInboxSessionUpstreamFailure(ctx context.Context, machine string, sess proto.Session, at time.Time) {
	if c == nil || c.host == nil {
		return
	}
	class := turnerr.ClassifySessionUpstreamError(sess)
	if class == turnerr.UpstreamNone {
		return
	}
	rawText, _ := turnerr.LatestTurnError(sess)
	turnAt := sess.UpdatedAt.UTC()
	if turnAt.IsZero() {
		turnAt = at.UTC()
	}
	dedup := ""
	if sess.SessionID != "" {
		if !sess.UpdatedAt.IsZero() {
			dedup = "session:" + sess.SessionID + "@" + sess.UpdatedAt.UTC().Format(time.RFC3339Nano)
		} else {
			dedup = "session:" + sess.SessionID + ":" + class
		}
	}
	c.recordInboxUpstreamFailure(ctx, machine, sess.Launcher, cmp.Or(inboxSessionRunningModel(sess), sess.Model),
		sess.Agent, sess.QuotaScope(), sess.SessionID, class, rawText, HealthSourceSession, dedup, turnAt, at)
}

type inboxStartAttemptKey struct{}

// InboxStartAttempt tracks the concrete (launcher, model) and optional half-open probe lease
// actually committed by ApplyModelBinding for an in-flight inbox.agent start so failure
// attribution and probe release match the true attempted target without TOCTOU drift.
type InboxStartAttempt struct {
	mu         sync.Mutex
	recorded   bool
	launcher   string
	model      string
	probeKey   PurposeHealthKey
	probeToken uint64
}

// BeginInboxStart binds machine and a per-attempt target observer into ctx for a fresh
// inbox.agent start. Call FinishInboxStartFailure if the start fails.
func (c *Component) BeginInboxStart(ctx context.Context, machine string) (context.Context, *InboxStartAttempt) {
	attempt := &InboxStartAttempt{}
	startCtx := WithPoolMachine(ctx, strings.TrimSpace(machine))
	startCtx = context.WithValue(startCtx, inboxStartAttemptKey{}, attempt)
	return startCtx, attempt
}

func (c *Component) recordInboxStartAttempt(ctx context.Context, launcher, model string, probeKey PurposeHealthKey, probeToken uint64) {
	attempt, _ := ctx.Value(inboxStartAttemptKey{}).(*InboxStartAttempt)
	if attempt == nil {
		return
	}
	var oldKey PurposeHealthKey
	var oldToken uint64
	attempt.mu.Lock()
	if attempt.probeToken != 0 && (attempt.probeToken != probeToken || attempt.probeKey != probeKey) {
		oldKey, oldToken = attempt.probeKey, attempt.probeToken
	}
	attempt.recorded = true
	attempt.launcher = strings.TrimSpace(launcher)
	attempt.model = strings.TrimSpace(model)
	attempt.probeKey = probeKey
	attempt.probeToken = probeToken
	attempt.mu.Unlock()
	if oldToken != 0 {
		c.purposeHealth.ReleaseProbe(oldKey, oldToken)
	}
}

// FinishInboxStartFailure consumes the observed inbox.agent start attempt when Start fails:
//   - If ApplyModelBinding never ran (e.g. prepareSpace failed before model selection), it is a
//     no-op so no model is misattributed.
//   - For non-definite classified upstream errors (503 no_account, 529 overloaded, 429 rate_limit),
//     it attributes the failure to the exact (launcher, model) committed by ApplyModelBinding.
//   - If a half-open probe lease was acquired and remains active (non-upstream error, definite
//     refusal, cancellation, or unconsumed probe), it immediately releases the lease.
func (c *Component) FinishInboxStartFailure(ctx context.Context, machine, startID string, attempt *InboxStartAttempt, definite bool, err error, at time.Time) {
	if c == nil || c.host == nil || attempt == nil {
		return
	}
	attempt.mu.Lock()
	recorded := attempt.recorded
	launcher := attempt.launcher
	model := attempt.model
	probeKey := attempt.probeKey
	probeToken := attempt.probeToken
	attempt.recorded = false
	attempt.launcher = ""
	attempt.model = ""
	attempt.probeKey = PurposeHealthKey{}
	attempt.probeToken = 0
	attempt.mu.Unlock()
	if !recorded {
		return
	}
	if err != nil && !definite && turnerr.ClassifyUpstreamError("", "", strings.TrimSpace(err.Error())) != turnerr.UpstreamNone {
		targetModel := model
		if probeToken != 0 && probeKey.Provider == LauncherProvider(launcher) && probeKey.Model != "" &&
			(targetModel == "" || proto.SameLauncherModel(probeKey.Model, targetModel)) {
			targetModel = probeKey.Model
		}
		c.RecordInboxStartUpstreamFailureFor(ctx, machine, startID, launcher, targetModel, err, at)
	}
	if probeToken != 0 {
		c.purposeHealth.ReleaseProbe(probeKey, probeToken)
	}
}

func (c *Component) peekInboxStartTarget(ctx context.Context, machine string) (launcher, model string) {
	if c == nil || c.host == nil {
		return "", ""
	}
	resolveCtx := context.WithValue(WithPoolMachine(ctx, strings.TrimSpace(machine)), InboxAssistantFitKey{}, true)
	b, err := c.DefaultOf(PurposeAgent).resolve(resolveCtx)
	if err != nil {
		b, err = c.ResolveModel(resolveCtx, PurposeAgent)
		if err != nil {
			return "", ""
		}
	}
	name, ok := strings.CutPrefix(strings.TrimSpace(b.Provider), "launcher.")
	if !ok || name == "" {
		return "", ""
	}
	return name, strings.TrimSpace(b.Model)
}

func (c *Component) activeInboxStartProbe() (launcher, model string, ok bool) {
	b := &c.purposeHealth
	b.Mu.Lock()
	defer b.Mu.Unlock()
	now := b.clock()
	var bestKey PurposeHealthKey
	var bestAt time.Time
	for k, e := range b.Entries {
		if k.Purpose != PurposeAgent || e == nil || e.State != assistantwire.PurposeCircuitHalfOpen || !e.Probing {
			continue
		}
		if !e.probeStartedAt.IsZero() && now.Sub(e.probeStartedAt) >= b.probeDurationFor(e) {
			continue
		}
		if !ok || e.probeStartedAt.After(bestAt) || (e.probeStartedAt.Equal(bestAt) && purposeHealthKeyLess(k, bestKey)) {
			bestKey, bestAt, ok = k, e.probeStartedAt, true
		}
	}
	if !ok {
		return "", "", false
	}
	name, isL := strings.CutPrefix(strings.TrimSpace(bestKey.Provider), "launcher.")
	if !isL || name == "" {
		return "", "", false
	}
	return name, strings.TrimSpace(bestKey.Model), true
}

// RecordInboxStartUpstreamFailure records a classified upstream failure observed while starting
// an inbox processing session into purpose and launcher/capacity/channel health diagnostics.
// Fail-open and non-blocking.
func (c *Component) RecordInboxStartUpstreamFailure(ctx context.Context, machine, startID string, err error, at time.Time) {
	c.RecordInboxStartUpstreamFailureFor(ctx, machine, startID, "", "", err, at)
}

// RecordInboxStartUpstreamFailureFor records a classified upstream failure observed while starting
// an inbox processing session, attributing it to the concrete attempted (launcher, model) when
// supplied (so a failing backup candidate cools down instead of misattributing to the primary).
func (c *Component) RecordInboxStartUpstreamFailureFor(ctx context.Context, machine, startID, launcher, model string, err error, at time.Time) {
	if c == nil || c.host == nil || err == nil {
		return
	}
	rawText := strings.TrimSpace(err.Error())
	class := turnerr.ClassifyUpstreamError("", "", rawText)
	if class == turnerr.UpstreamNone {
		return
	}
	paceSession := "inbox-start"
	if startID = strings.TrimSpace(startID); startID != "" {
		paceSession = "inbox-start:" + startID
	}
	c.recordInboxUpstreamFailure(ctx, machine, launcher, model, "", "", paceSession, class, rawText, HealthSourceStart, "", at, at)
}

func (c *Component) recordInboxUpstreamFailure(
	ctx context.Context,
	machine, launcher, model, agent, scope, sid, class, rawText, source, dedupKey string,
	turnAt, now time.Time,
) {
	purposeKind, summary := inboxUpstreamDiagnostic(class)
	if purposeKind == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if turnAt.IsZero() {
		turnAt = now
	} else {
		turnAt = turnAt.UTC()
	}
	machine = strings.TrimSpace(machine)
	if machine == "" {
		machine = c.host.Settings(ctx).machineID
	}
	launcher = strings.TrimSpace(launcher)
	model = strings.TrimSpace(model)
	agent = strings.TrimSpace(agent)
	if launcher == "" {
		if source == HealthSourceStart {
			if pLauncher, pModel, ok := c.activeInboxStartProbe(); ok {
				launcher = pLauncher
				if model == "" {
					model = pModel
				}
			} else if pLauncher, pModel := c.peekInboxStartTarget(ctx, machine); pLauncher != "" {
				launcher = pLauncher
				if model == "" {
					model = pModel
				}
			}
		} else {
			sessEngine := AssistantKind(agent)
			if b, err := c.ResolveModel(WithPoolMachine(ctx, machine), PurposeAgent); err == nil {
				if name, ok := strings.CutPrefix(strings.TrimSpace(b.Provider), "launcher."); ok && name != "" {
					resolvedEngine := AssistantKind(c.LauncherAgent(WithUnhidden(ctx, name), machine, name))
					if source != HealthSourceSession || sessEngine == "" || resolvedEngine == "" || resolvedEngine == sessEngine {
						launcher = name
						if model == "" {
							model = strings.TrimSpace(b.Model)
						}
					}
				}
			}
			if launcher == "" && sessEngine != "" {
				launcher = sessEngine
			}
		}
	}
	if launcher == "" {
		return
	}
	if agent == "" {
		agent = c.LauncherAgent(WithUnhidden(ctx, launcher), machine, launcher)
	}
	recorded := c.purposeHealth.RecordObservedFailure(
		PurposeHealthKey{Purpose: PurposeAgent, Provider: LauncherProvider(launcher), Model: model},
		purposeKind, summary, dedupKey, turnAt, c.host.Logf,
	)
	if dedupKey != "" && !recorded {
		return
	}
	if proto.IsExternalLauncher(launcher) {
		return
	}
	switch class {
	case turnerr.UpstreamNoAccount:
		if machine != "" {
			if source == HealthSourceSession {
				if cur, found := c.LauncherHealth(ctx, machine, launcher); found && !turnAt.After(cur.CheckedAt) {
					return
				}
			}
			c.RecordHealth(ctx, machine, launcher, HealthResult{
				Err: summary, Agent: agent, Model: model, Scope: scope,
				Source: source, Kind: ErrKindUpstream, At: turnAt,
			})
		}
	case turnerr.UpstreamOverloaded:
		if machine != "" && model != "" {
			c.RecordModelCapacityCooldownAt(ctx, machine, launcher, scope, model, sid, summary, turnAt, now)
		}
	case turnerr.UpstreamRateLimit:
		key := c.ChannelPaceKey(ctx, machine, launcher, scope, model)
		hint := transcript.ProviderRetryAfter(rawText, now)
		c.ratePace.RecordRateLimit(key, cmp.Or(sid, "inbox-start"), turnAt, hint, nil, now)
	}
}
