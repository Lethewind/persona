package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// An API purpose may pick a launcher without a gateway the manager can call (plain claude, codex, agy, or a computer's
// own launcher): each request then runs that launcher's CLI headless once on the main chat's computer, which answers
// with the final text (docs/assistant/model-config.md "Running API purposes on a launcher", #5823, #12027). The manager
// still resolves the purpose and reads the answer; the node runs the CLI with no tools and leaves no session (model.run).

// modelRunTimeout bounds a run whose caller set no deadline.
const modelRunTimeout = 2 * time.Minute

const modelRunRefreshInterval = 30 * time.Minute

func modelRunUnavailable(launcher string) error {
	return i18n.Err("assistant-models.err_run_unavailable", i18n.Args{"launcher": launcher})
}

// refreshModelRunLauncher gives the next backoff attempt a fresh directory or model catalog (#31796). An agy model
// read can start a sign-in (#18736), so failures on one launcher share a cooldown across all purposes.
func (s *Component) refreshModelRunLauncher(ctx context.Context, machine, launcher string, models bool) {
	if machine == "" || launcher == "" {
		return
	}
	st := &s.models
	st.ZshrcMu.Lock()
	defer st.ZshrcMu.Unlock()
	if st.ZshrcRefreshing {
		return // the next failure can try again without spending the cooldown
	}
	now := time.Now()
	if st.launcherRecoveryNow != nil {
		now = st.launcherRecoveryNow()
	}
	key := [2]string{machine, launcher}
	if at, ok := st.launcherRecoveryAt[key]; ok && now.Sub(at) < modelRunRefreshInterval {
		return
	}
	for pair, at := range st.launcherRecoveryAt {
		if now.Sub(at) >= modelRunRefreshInterval {
			delete(st.launcherRecoveryAt, pair)
		}
	}
	if st.launcherRecoveryAt == nil {
		st.launcherRecoveryAt = map[[2]string]time.Time{}
	}
	st.launcherRecoveryAt[key] = now
	if models {
		s.startLauncherRefreshLocked(ctx, 70*time.Second, func(ctx context.Context) {
			_, _ = s.AskLauncherModels(ctx, machine, launcher, true)
		})
		return
	}
	s.startLauncherRefreshLocked(ctx, LauncherSyncTimeout+5*time.Second, func(ctx context.Context) {
		s.ZshrcLaunchers(ctx, true, machine)
	})
}

// RunClient is the client of c, a launcher on c.ViaMachine (c.RunLauncher).
func (s *Component) RunClient(c ai.Config) *ai.Client {
	return ai.NewRun(c, func(ctx context.Context, r ai.Request) (ai.Reply, error) { return s.modelRun(ctx, c, r) })
}

// modelRun answers r with one model.run on c's computer.
func (s *Component) modelRun(ctx context.Context, c ai.Config, r ai.Request) (ai.Reply, error) {
	if r.HasImages() {
		return ai.Reply{}, ai.ErrImageInputUnsupported
	}
	if proto.IsExternalLauncher(c.RunLauncher) {
		return ai.Reply{}, i18n.Err("external-adapter.purpose_unsupported")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, modelRunTimeout)
		defer cancel()
	}
	if proto.IsAgyAccountLauncher(c.RunLauncher) {
		return s.modelRunAgyAccounts(ctx, c, r)
	}
	return s.modelRunOnce(ctx, c, r)
}

// modelRunOnce is one model.run of r with c's launcher; ctx carries its deadline.
func (s *Component) modelRunOnce(ctx context.Context, c ai.Config, r ai.Request) (ai.Reply, error) {
	p := proto.ModelRunParams{Launcher: c.RunLauncher, Model: c.Model, System: r.System, Prompt: runPrompt(r.Messages)}
	if c.OrchestratorPlanner != "" || c.OrchestratorExecutor != "" {
		p.Orchestrator = (&proto.OrchestratorConfig{
			Planner:  c.OrchestratorPlanner,
			Executor: c.OrchestratorExecutor,
		}).Normalized()
	}
	p.Effort, p.EffortOptional = s.modelRunEffort(ctx, c, r)
	if judgment(ctx) != nil && r.OnEffort != nil {
		if p.EffortOptional {
			r.OnEffort("low_optional")
		} else {
			r.OnEffort(p.Effort)
		}
	}
	_, p.Configured = s.ConfiguredLauncher(ctx, c.ViaMachine, c.RunLauncher)
	d, _ := ctx.Deadline()
	p.TimeoutMS = max(time.Until(d).Milliseconds(), 1)
	raw, err := json.Marshal(p)
	if err != nil {
		return ai.Reply{}, err
	}
	var out json.RawMessage
	if s.host.DeviceLayer() == nil {
		err = devices.ErrNoMachine
	} else {
		out, err = s.host.DeviceLayer().CallNode(ctx, c.ViaMachine, proto.MethodModelRun, raw)
	}
	if err != nil {
		return ai.Reply{}, s.ModelRunErr(ctx, c, err)
	}
	var a proto.ModelRunAnswer
	if err := json.Unmarshal(out, &a); err != nil {
		return ai.Reply{}, fmt.Errorf("model.run: bad answer: %w", err)
	}
	if a.Refused {
		return ai.Reply{Model: a.Model, Usage: a.Usage}, &ai.RefusalError{StopReason: "refusal"}
	}
	if kind, words := proto.CLIErrorKind(a.Text); kind != "" {
		// The CLI ended its run normally with its own error where the answer would be (#18444). Judged here, in the
		// manager, so every computer's answer is read the same way, an un-updated node's included.
		return ai.Reply{Model: a.Model, Usage: a.Usage}, s.modelRunAnswerErr(ctx, c, kind, words, a.Text)
	}
	if strings.TrimSpace(a.Text) == "" && !a.Truncated {
		return ai.Reply{Model: a.Model, Usage: a.Usage}, errors.New("model.run: empty answer")
	}
	return ai.Reply{Text: a.Text, Truncated: a.Truncated, Model: a.Model, Usage: a.Usage}, nil
}

// ModelQuotaError: the launcher's CLI said its account has no quota left. Its text is in the user's language, as
// modelRunErr's other failures are; words are the CLI's own (they say when the quota resets), "" when it gave none
// beyond the limit itself. Unwrapping paused lets ai.IsPaused short-circuit background retries (such as done-judge).
type ModelQuotaError struct {
	text, words string
	paused      *ai.PausedError
}

func (e *ModelQuotaError) Error() string { return e.text }
func (e *ModelQuotaError) Unwrap() error { return e.paused }

// modelRateLimitError: the launcher's CLI was throttled (HTTP 429 / rate limit) without exhausting account quota.
type modelRateLimitError struct {
	text   string
	paused *ai.PausedError
}

func (e *modelRateLimitError) Error() string { return e.text }
func (e *modelRateLimitError) Unwrap() error { return e.paused }

// modelRunAnswerErr is the failure of a run whose whole answer was the CLI's error line (proto.CLIErrorKind): the
// quota used up, the account signed out, or the service's own error, which goes as the CLI wrote it.
func (s *Component) modelRunAnswerErr(ctx context.Context, c ai.Config, kind, words, line string) error {
	switch kind {
	case proto.CLIErrorQuota:
		return s.modelRunQuotaErr(ctx, c, words)
	case proto.CLIErrorSignedOut:
		return s.ModelRunErr(ctx, c, &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + c.RunLauncher + " is not logged in here"})
	}
	return errors.New("model.run: " + textfmt.Clip(textfmt.OneLine(line), 400))
}

// modelRunQuotaErr names the launcher and the computer whose quota is used up, with the CLI's words.
func (s *Component) modelRunQuotaErr(ctx context.Context, c ai.Config, words string) error {
	words = textfmt.Clip(textfmt.OneLine(words), 200)
	args := i18n.Args{"name": s.runMachineName(ctx, c), "launcher": c.RunLauncher, "reason": words}
	key := "assistant-models.err_run_quota"
	if words != "" {
		key = "assistant-models.err_run_quota_reason"
	}
	return &ModelQuotaError{
		text:   i18n.T(s.host.Lang(ctx), key, args),
		words:  words,
		paused: &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota}},
	}
}

// runMachineName is c's computer as the user named it, its id when the name cannot be read.
func (s *Component) runMachineName(ctx context.Context, c ai.Config) string {
	if ctx.Err() == nil { // the display name is cosmetic; do not make another RPC with an expired context
		if d, ok := s.host.Device(ctx, c.ViaMachine); ok && d.Name != "" {
			return d.Name
		}
	}
	return c.ViaMachine
}

// modelRunEffort resolves the CLI reasoning effort for one model.run call and whether that effort is a best-effort
// lowering (EffortOptional) that the node may skip if the active model does not support it.
// For Antigravity (agy), Request.DisableThinking and "off"/"none" map to agy's lowest thinking tier ("low", optional)
// unless the resolved model ID is an Orchestrator model, carries a conflicting effort suffix (such as "-medium" or
// "-high"), or is known from the launcher's model catalog to have NoEffort or omit "low".
// Non-agy launchers keep their existing effort forwarding unchanged ("off"/"none" and Codex-only levels on non-Codex
// launchers omit Effort to defer to the launcher's own default).
func (s *Component) modelRunEffort(ctx context.Context, c ai.Config, r ai.Request) (string, bool) {
	effectiveModel := c.Model
	if effectiveModel == "" {
		effectiveModel = s.runLauncherDefaultModel(ctx, c.ViaMachine, c.RunLauncher)
	}
	if proto.IsOrchestratorModelID(c.Model) || proto.IsOrchestratorModelID(effectiveModel) ||
		c.OrchestratorPlanner != "" || c.OrchestratorExecutor != "" {
		return "", false
	}
	agent := s.runLauncherAgent(ctx, c.ViaMachine, c.RunLauncher)
	if agent == "agy" && (r.DisableThinking || isThinkingOffEffort(c.ReasoningEffort)) {
		if me := agyModelEffortSuffix(effectiveModel); me != "" && !strings.EqualFold(me, "low") {
			return "", false
		}
		if s.modelRejectsLowEffort(ctx, c.ViaMachine, c.RunLauncher, effectiveModel) {
			return "", false
		}
		return "low", true
	}
	if slices.Contains(proto.EffortLevels, c.ReasoningEffort) ||
		(slices.Contains(proto.CodexEffortLevels, c.ReasoningEffort) && agent == "codex") {
		return c.ReasoningEffort, false
	}
	return "", false
}

// runLauncherDefaultModel resolves the launcher's configured default model following runLauncherAgent's precedence:
// configuredLauncher (hub.json), storedLaunchers (managed), then zshrcLaunchers (shell wrappers only — excluding the
// built-in/runtime agy companion whose advertised model reflects local settings.json rather than a fixed CLI flag).
func (c *Component) runLauncherDefaultModel(ctx context.Context, machine, name string) string {
	if l, ok := c.ConfiguredLauncher(ctx, machine, name); ok && l.Model != "" {
		return l.Model
	}
	for _, l := range c.StoredLaunchers(ctx) {
		if l.Name == name && l.Model != "" {
			return l.Model
		}
	}
	if machine != "" {
		for _, m := range c.ZshrcLaunchers(ctx, false) {
			if m.MachineID != machine {
				continue
			}
			for _, l := range m.Launchers {
				if l.Name == name && l.Source != "agy" && !l.BuiltinCompanion && l.Model != "" {
					return l.Model
				}
			}
		}
	}
	return ""
}

// modelRejectsLowEffort reports whether the known catalog metadata for (machine, launcher, model) explicitly marks
// model as taking no effort (NoEffort / Orchestrator) or restricts efforts to a non-empty list excluding "low".
func (c *Component) modelRejectsLowEffort(ctx context.Context, machine, launcher, model string) bool {
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	trimmed := strings.TrimSpace(proto.TrimModelWindow(model))
	matchesID := func(candidate string) bool {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			return false
		}
		return strings.EqualFold(candidate, model) || strings.EqualFold(strings.TrimSpace(proto.TrimModelWindow(candidate)), trimmed)
	}
	for _, l := range c.StoredLaunchers(ctx) {
		if l.Name != launcher {
			continue
		}
		for _, m := range l.Models {
			if !matchesID(m.ID) {
				continue
			}
			if m.NoEffort {
				return true
			}
			if len(m.Efforts) > 0 && !containsEffortFold(m.Efforts, "low") {
				return true
			}
			if len(m.AllEfforts) > 0 && !containsEffortFold(m.AllEfforts, "low") {
				return true
			}
		}
	}
	for _, m := range c.cachedLauncherModelRows(ctx, machine, launcher) {
		matched := matchesID(m.ID) || matchesID(m.Resolved) || slices.ContainsFunc(m.Aliases, matchesID)
		if !matched {
			continue
		}
		if m.Orchestrator != nil {
			return true
		}
		if len(m.Efforts) > 0 && !containsEffortFold(m.Efforts, "low") {
			return true
		}
		if len(m.EffortModels) > 0 {
			hasLow := false
			for k := range m.EffortModels {
				if strings.EqualFold(k, "low") {
					hasLow = true
					break
				}
			}
			if !hasLow {
				return true
			}
		}
	}
	return false
}

func containsEffortFold(list []string, want string) bool {
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), want) {
			return true
		}
	}
	return false
}

func isThinkingOffEffort(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "off", "none":
		return true
	default:
		return false
	}
}

// agyModelEffortSuffix extracts the trailing effort tier from a suffixed agy model ID, or "" if none.
// Mirrors node.agyModelEffort so model.run never emits a conflicting effort alongside a suffixed model ID.
func agyModelEffortSuffix(model string) string {
	trimmed := strings.TrimSpace(proto.TrimModelWindow(model))
	lower := strings.ToLower(trimmed)
	for _, level := range proto.EffortLevels {
		if strings.HasSuffix(lower, "-"+level) && len(trimmed) > len(level)+1 {
			return level
		}
	}
	return ""
}

// runLauncherAgent resolves the CLI agent behind launcher name on machine for model.run effort filtering.
func (c *Component) runLauncherAgent(ctx context.Context, machine, name string) string {
	if l, ok := c.ConfiguredLauncher(ctx, machine, name); ok {
		if agent := cmp.Or(l.AgentType, l.Agent); agent != "" {
			return agent
		}
	}
	for _, l := range c.StoredLaunchers(ctx) {
		if l.Name == name {
			return l.AgentType()
		}
	}
	if machine != "" {
		for _, m := range c.ZshrcLaunchers(ctx, false) {
			if m.MachineID != machine {
				continue
			}
			for _, l := range m.Launchers {
				if l.Name == name {
					return viewAgent(LauncherView{Name: l.Name, Agent: l.Agent})
				}
			}
		}
	}
	for _, v := range c.LauncherViews(ctx) {
		if v.Name == name {
			return viewAgent(v)
		}
	}
	return viewAgent(LauncherView{Name: name})
}

// runPrompt is the conversation as the CLI reads it: a single user turn as it is, several as one transcript.
func runPrompt(turns []ai.Message) string {
	if len(turns) == 1 && turns[0].Role == ai.RoleUser {
		return turns[0].Content
	}
	in := make([]prompts.LauncherRunTurn, len(turns))
	for i, t := range turns {
		in[i] = prompts.LauncherRunTurn{Assistant: t.Role == ai.RoleAssistant, Text: t.Content}
	}
	return prompts.RenderLauncherRunInput(in)
}

// ModelRunErr says what went wrong in the user's language: the computer offline or gone, the CLI not logged in there,
// no answer in time, its quota used up. The node's other errors (an old node, what the CLI printed) go as they are.
func (s *Component) ModelRunErr(ctx context.Context, c ai.Config, err error) error {
	if errors.Is(err, devices.ErrNoMachine) {
		return ErrViaMachine(c.ViaMachine)
	}
	args := i18n.Args{"name": s.runMachineName(ctx, c), "launcher": c.RunLauncher}
	var re *rpc.Error
	switch {
	case errors.Is(err, apierr.ErrOffline), errors.Is(err, rpc.ErrClosed):
		return errors.New(i18n.T(s.host.Lang(ctx), "assistant-models.err_run_offline", args))
	case errors.As(err, &re) && re.Code == proto.CodeModelRunLoggedOut:
		return errors.New(i18n.T(s.host.Lang(ctx), "assistant-models.err_run_logged_out", args))
	case errors.As(err, &re) && re.Code == proto.CodeModelRunQuota:
		return s.modelRunQuotaErr(ctx, c, strings.TrimPrefix(re.Message, "model.run: "))
	case errors.As(err, &re) && re.Code == proto.CodeModelRunRateLimit:
		return &modelRateLimitError{
			text:   textfmt.Clip(textfmt.OneLine(cmp.Or(re.Message, err.Error())), 400),
			paused: &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonBusy}},
		}
	case errors.As(err, &re) && re.Code == proto.CodeModelRunTimeout, errors.Is(err, context.DeadlineExceeded):
		if !errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("%w (%w)", err, context.DeadlineExceeded) // keep the shared model.run timeout gate
		}
		return fmt.Errorf("%s: %w", i18n.T(s.host.Lang(ctx), "assistant-models.err_run_timeout", args), err)
	}
	if strings.Contains(strings.ToLower(err.Error()), "unknown model id") {
		s.refreshModelRunLauncher(ctx, c.ViaMachine, c.RunLauncher, true)
		return fmt.Errorf("%s: %w", i18n.Localize(modelRunUnavailable(c.RunLauncher), s.host.Lang(ctx)), err)
	}
	// Claude Code and Codex fail a run that hit a usage limit or rate limit, with the CLI's line as the node's error
	// (including from an un-updated node before CodeModelRunQuota / CodeModelRunRateLimit).
	if _, words, ok := strings.Cut(err.Error(), "model.run: "); ok {
		if assistantwire.UsageLimitText(words) || modelRunQuotaWords(words) {
			return s.modelRunQuotaErr(ctx, c, words)
		}
		if modelRunRateLimitWords(words) {
			return &modelRateLimitError{
				text:   textfmt.Clip(textfmt.OneLine(err.Error()), 400),
				paused: &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonBusy}},
			}
		}
	}
	return err
}

var (
	modelRunStatus429 = lazyre.New(`\b429\b`)
	modelRunClient4xx = lazyre.New(`\b4(?:0[0-9]|1[0-9]|2[0-8]|[3-9][0-9])\b`)
)

func modelRunQuotaWords(words string) bool {
	low := strings.ToLower(strings.TrimSpace(words))
	for _, needle := range []string{
		"usage_limit",
		"usage limit",
		"insufficient_quota",
		"account_quota_exhausted",
		"quota_exhausted",
		"exceeded your current quota",
		"credit_balance_exhausted",
		"spend_limit_exceeded",
		"budget_exhausted",
		"billing_hard_limit",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	if modelRunClient4xx.MatchString(low) && !modelRunStatus429.MatchString(low) {
		return false
	}
	return strings.Contains(low, "quota") && !strings.Contains(low, "disk quota")
}

func modelRunRateLimitWords(words string) bool {
	low := strings.ToLower(strings.TrimSpace(words))
	if modelRunClient4xx.MatchString(low) && !modelRunStatus429.MatchString(low) {
		return false
	}
	if rateLimited.MatchString(words) {
		return true
	}
	return strings.Contains(low, "rate_limit") ||
		strings.Contains(low, "rate limit") ||
		strings.Contains(low, "too many requests") ||
		strings.Contains(low, "slow_down")
}
