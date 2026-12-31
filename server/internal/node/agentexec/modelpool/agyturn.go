package modelpool

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// turnCollector accumulates one session's streamed text and resolved model/effort,
// and records the first zero-tool security violation.
type turnCollector struct {
	mu            sync.Mutex
	sessionID     string
	text          strings.Builder
	activeModel   string
	thoughtLevel  string
	configPresent bool
	hasThoughtOpt bool
	thoughtValues []string
	admitted      map[toolCallKey]struct{}
	violation     error
	violationCh   chan struct{}
	violatedOnce  sync.Once
}

// toolCallKey is one tool call of one ACP session.
type toolCallKey struct{ session, call string }

func newTurnCollector() *turnCollector {
	return &turnCollector{violationCh: make(chan struct{})}
}

func (c *turnCollector) setSessionID(sid string) {
	c.mu.Lock()
	c.sessionID = sid
	c.mu.Unlock()
}

func (c *turnCollector) matchesSessionLocked(sid string) bool {
	if c.sessionID == "" {
		return false
	}
	sid = strings.TrimSpace(sid)
	return sid == "" || sid == c.sessionID
}

func (c *turnCollector) appendTextFor(sid, s string) {
	c.mu.Lock()
	if c.matchesSessionLocked(sid) {
		c.text.WriteString(s)
	}
	c.mu.Unlock()
}

func (c *turnCollector) getText() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.String()
}

func (c *turnCollector) beginModelSwitch(targetModel string) {
	c.mu.Lock()
	c.activeModel = targetModel
	c.thoughtLevel = ""
	c.configPresent = false
	c.hasThoughtOpt = false
	c.thoughtValues = nil
	c.mu.Unlock()
}

func (c *turnCollector) updateConfig(fallbackModel string, info agyConfigOptionsInfo) {
	c.mu.Lock()
	c.updateConfigLocked(fallbackModel, info)
	c.mu.Unlock()
}

func (c *turnCollector) updateConfigFor(sid, fallbackModel string, info agyConfigOptionsInfo) {
	c.mu.Lock()
	if c.matchesSessionLocked(sid) {
		c.updateConfigLocked(fallbackModel, info)
	}
	c.mu.Unlock()
}

func (c *turnCollector) updateConfigLocked(fallbackModel string, info agyConfigOptionsInfo) {
	if info.model != "" {
		c.activeModel = info.model
	} else if fallbackModel != "" {
		c.activeModel = fallbackModel
	}
	if info.present {
		c.configPresent = true
		c.hasThoughtOpt = info.hasThoughtOpt
		c.thoughtValues = slices.Clone(info.thoughtValues)
		if info.hasThoughtOpt {
			c.thoughtLevel = info.effort
		} else {
			c.thoughtLevel = ""
		}
	}
}

func (c *turnCollector) getModel() (model, effort string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeModel, c.thoughtLevel
}

func (c *turnCollector) getConfig() (model, effort string, configPresent, hasThoughtOpt bool, thoughtValues []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeModel, c.thoughtLevel, c.configPresent, c.hasThoughtOpt, slices.Clone(c.thoughtValues)
}

// admitTool remembers a tolerated tool call: its later updates may name nothing but its id.
func (c *turnCollector) admitTool(key toolCallKey) {
	if key.call == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.admitted == nil {
		c.admitted = map[toolCallKey]struct{}{}
	}
	c.admitted[key] = struct{}{}
}

func (c *turnCollector) toolAdmitted(key toolCallKey) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.admitted[key]
	return ok
}

func (c *turnCollector) failSecurity(err error) {
	c.violatedOnce.Do(func() {
		c.mu.Lock()
		c.violation = err
		c.mu.Unlock()
		close(c.violationCh)
	})
}

func (c *turnCollector) securityErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.violation
}

type agyACPConfigChoice struct {
	Value   string               `json:"value"`
	ID      string               `json:"id"`
	Options []agyACPConfigChoice `json:"options"`
}

type agyACPConfigOption struct {
	ID           string               `json:"id"`
	Category     string               `json:"category"`
	CurrentValue string               `json:"currentValue"`
	Options      []agyACPConfigChoice `json:"options"`
}

type agyConfigOptionsInfo struct {
	model         string
	effort        string
	present       bool
	hasThoughtOpt bool
	thoughtValues []string
}

func collectAgyConfigChoiceValues(choices []agyACPConfigChoice, out []string) []string {
	for _, ch := range choices {
		if v := strings.TrimSpace(cmp.Or(ch.Value, ch.ID)); v != "" {
			out = append(out, v)
		}
		if len(ch.Options) > 0 {
			out = collectAgyConfigChoiceValues(ch.Options, out)
		}
	}
	return out
}

func extractAgyConfigOptions(opts []agyACPConfigOption) agyConfigOptionsInfo {
	if len(opts) == 0 {
		return agyConfigOptionsInfo{}
	}
	info := agyConfigOptionsInfo{present: true}
	for _, opt := range opts {
		if opt.Category == "model" || opt.ID == "model" {
			if opt.CurrentValue != "" {
				info.model = opt.CurrentValue
			}
		} else if opt.ID == "thought_level" || opt.Category == "thought_level" {
			info.hasThoughtOpt = true
			if opt.CurrentValue != "" {
				info.effort = opt.CurrentValue
			}
			info.thoughtValues = collectAgyConfigChoiceValues(opt.Options, info.thoughtValues)
		}
	}
	return info
}

type agyACPUsage struct {
	InputTokens       int `json:"inputTokens"`
	OutputTokens      int `json:"outputTokens"`
	CachedReadTokens  int `json:"cachedReadTokens"`
	CachedWriteTokens int `json:"cachedWriteTokens"`
	CacheReadTokens   int `json:"cacheReadTokens"`
	CacheWriteTokens  int `json:"cacheWriteTokens"`
}

func mapAgyACPUsage(u *agyACPUsage) aiwire.Usage {
	if u == nil {
		return aiwire.Usage{}
	}
	return MapACPUsageValues(u.InputTokens, u.OutputTokens, u.CachedReadTokens, u.CachedWriteTokens, u.CacheReadTokens, u.CacheWriteTokens)
}

// agyModelEffort extracts the trailing effort tier from a suffixed agy model ID, or "" if none.
func agyModelEffort(model string) string {
	_, level, _ := proto.SplitModelEffortSuffix(proto.TrimModelWindow(model))
	return level
}

func (w *AgyWorker) summarize(s string) string {
	if w.text != nil {
		return w.text.SummarizeOutput(s)
	}
	return defaultOutputSanitizer{}.SummarizeOutput(s)
}

func (w *AgyWorker) redactClip(s string, n int) string {
	if w.text != nil {
		return w.text.RedactAndClip(s, n)
	}
	return defaultOutputSanitizer{}.RedactAndClip(s, n)
}

// RunTurn executes one model.run turn over the warm worker's session: session/new,
// two-stage slash-command guard, per-session model/effort, session/prompt and
// session/close plus per-session disk cleanup. The return values mirror the node
// caller's contract: fallback asks for a cold rerun; keep/counted describe pool
// retention; err is the surfaced model.run error.
func (w *AgyWorker) RunTurn(
	ctx context.Context,
	p proto.ModelRunParams,
	timedOut error,
	onCommands func([]string),
) (ans proto.ModelRunAnswer, fallback bool, keep bool, counted bool, err error) {
	turn := newTurnCollector()
	w.mu.Lock()
	w.turn = turn
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		if w.turn == turn {
			w.turn = nil
		}
		w.mu.Unlock()
	}()

	// 1. session/new with mcpServers: [] and per-session native systemPrompt.append.
	newParams := acpNewSessionParams{
		CWD:        w.wsDir,
		MCPServers: []any{},
	}
	if p.System != "" {
		newParams.Meta = &acpNewSessionMeta{
			Antigravity: acpAntigravityMeta{
				SystemPrompt: acpSystemPromptMeta{
					Append: p.System,
				},
			},
		}
	}
	newRaw, newRPCErr, newErr := w.Call(ctx, "session/new", newParams, turn.violationCh)
	if secErr := turn.securityErr(); secErr != nil {
		return proto.ModelRunAnswer{}, false, false, false, fmt.Errorf("model.run: %s", secErr.Error())
	}
	if newErr != nil {
		if AgyTimeout(ctx, newErr) {
			return proto.ModelRunAnswer{}, false, false, false, timedOut
		}
		return proto.ModelRunAnswer{}, false, false, false, w.transportError(p.Launcher, newErr)
	}
	if newRPCErr != nil {
		return proto.ModelRunAnswer{}, false, false, false, w.acpRPCError(p.Launcher, newRPCErr)
	}

	var newRes struct {
		SessionID string `json:"sessionId"`
		Models    *struct {
			CurrentModelID string `json:"currentModelId"`
		} `json:"models"`
		ConfigOptions []agyACPConfigOption `json:"configOptions"`
	}
	if err := json.Unmarshal(newRaw, &newRes); err != nil || strings.TrimSpace(newRes.SessionID) == "" {
		return proto.ModelRunAnswer{}, false, false, false, errors.New("model.run: agy session/new returned empty sessionId")
	}
	sid := strings.TrimSpace(newRes.SessionID)
	turn.setSessionID(sid)

	newModel := ""
	if newRes.Models != nil && newRes.Models.CurrentModelID != "" {
		newModel = newRes.Models.CurrentModelID
	}
	newInfo := extractAgyConfigOptions(newRes.ConfigOptions)
	if newModel != "" {
		newInfo.model = newModel
	}
	turn.updateConfig(newModel, newInfo)

	// 2. Guardrail ② Stage 2 check: if prompt contains '/', inspect any commands learned during session/new
	// (including newly pushed available_commands_update) BEFORE sending session/prompt.
	if strings.Contains(p.Prompt, "/") {
		if !w.hasCommands() {
			timer := time.NewTimer(agyWarmCommandsProbeWait)
			select {
			case <-w.commandsReady:
				timer.Stop()
			case <-w.stdoutDone:
				timer.Stop()
			case <-ctx.Done():
				timer.Stop()
				return proto.ModelRunAnswer{}, false, false, false, timedOut
			case <-timer.C:
			}
		}
		if dyn := w.SnapshotDynamicCommands(); len(dyn) > 0 && onCommands != nil {
			onCommands(dyn)
		}
		if PromptMatchesSlashCommand(p.Prompt, w.allSlashCommands()) {
			closeOK := w.closeAndCleanSession(sid)
			return proto.ModelRunAnswer{}, true, closeOK && turn.securityErr() == nil, closeOK, nil
		}
	} else if dyn := w.SnapshotDynamicCommands(); len(dyn) > 0 && onCommands != nil {
		onCommands(dyn)
	}

	// 3. Apply explicit Model / Effort for this session.
	if p.Model != "" {
		turn.beginModelSwitch(p.Model)
		resRaw, rpcErr, callErr := w.Call(ctx, "session/set_model", acpSetModelParams{
			SessionID: sid,
			ModelID:   p.Model,
		}, turn.violationCh)
		if secErr := turn.securityErr(); secErr != nil {
			return proto.ModelRunAnswer{}, false, false, false, fmt.Errorf("model.run: %s", secErr.Error())
		}
		if callErr != nil {
			if AgyTimeout(ctx, callErr) {
				return proto.ModelRunAnswer{}, false, false, false, timedOut
			}
			return proto.ModelRunAnswer{}, false, false, false, w.transportError(p.Launcher, callErr)
		}
		if rpcErr != nil {
			return proto.ModelRunAnswer{}, false, false, false, w.acpRPCError(p.Launcher, rpcErr)
		}
		var setRes struct {
			ConfigOptions []agyACPConfigOption `json:"configOptions"`
		}
		if len(resRaw) > 0 && json.Unmarshal(resRaw, &setRes) == nil {
			if info := extractAgyConfigOptions(setRes.ConfigOptions); info.present {
				turn.updateConfig(p.Model, info)
			}
		}
	}

	if p.Effort != "" {
		curModel, curEffort, configPresent, hasThoughtOpt, thoughtValues := turn.getConfig()
		suffixedMatch := p.Model != "" && strings.EqualFold(agyModelEffort(p.Model), p.Effort)
		alreadyAtEffort := curEffort != "" && strings.EqualFold(curEffort, p.Effort)
		optionalSkip := false
		if p.EffortOptional {
			optionalSkip = proto.IsOrchestratorModelID(curModel) ||
				(configPresent && (!hasThoughtOpt || (len(thoughtValues) > 0 && !ContainsEffortFold(thoughtValues, p.Effort))))
		}
		if !optionalSkip && !alreadyAtEffort && (!suffixedMatch || (curEffort != "" && !strings.EqualFold(curEffort, p.Effort))) {
			resRaw, rpcErr, callErr := w.Call(ctx, "session/set_config_option", acpSetConfigOptionParams{
				SessionID: sid,
				ConfigID:  "thought_level",
				Value:     p.Effort,
			}, turn.violationCh)
			if secErr := turn.securityErr(); secErr != nil {
				return proto.ModelRunAnswer{}, false, false, false, fmt.Errorf("model.run: %s", secErr.Error())
			}
			if callErr != nil {
				if AgyTimeout(ctx, callErr) {
					return proto.ModelRunAnswer{}, false, false, false, timedOut
				}
				return proto.ModelRunAnswer{}, false, false, false, w.transportError(p.Launcher, callErr)
			}
			if rpcErr != nil {
				if !(p.EffortOptional && AgyThoughtLevelUnsupported(rpcErr.Code(), rpcErr.Message(), rpcErr.Data())) {
					return proto.ModelRunAnswer{}, false, false, false, w.acpRPCError(p.Launcher, rpcErr)
				}
			} else {
				var setRes struct {
					ConfigOptions []agyACPConfigOption `json:"configOptions"`
				}
				if len(resRaw) > 0 && json.Unmarshal(resRaw, &setRes) == nil {
					if info := extractAgyConfigOptions(setRes.ConfigOptions); info.present {
						turn.updateConfig("", info)
					}
				}
			}
		}
	}

	// Re-check dynamic commands in case available_commands_update arrived during set_model/set_config_option.
	if strings.Contains(p.Prompt, "/") {
		if dyn := w.SnapshotDynamicCommands(); len(dyn) > 0 && onCommands != nil {
			onCommands(dyn)
		}
		if PromptMatchesSlashCommand(p.Prompt, w.allSlashCommands()) {
			closeOK := w.closeAndCleanSession(sid)
			return proto.ModelRunAnswer{}, true, closeOK && turn.securityErr() == nil, closeOK, nil
		}
	}

	// 4. session/prompt.
	promptRaw, promptRPCErr, promptErr := w.Call(ctx, "session/prompt", acpPromptParams{
		SessionID: sid,
		Prompt: []acpPromptPart{
			{Type: "text", Text: p.Prompt},
		},
	}, turn.violationCh)
	if secErr := turn.securityErr(); secErr != nil {
		return proto.ModelRunAnswer{}, false, false, false, fmt.Errorf("model.run: %s", secErr.Error())
	}
	if promptErr != nil {
		if AgyTimeout(ctx, promptErr) {
			// Guardrail ⑤: send best-effort session/cancel with a short bounded write deadline before tearing down.
			cancelCtx, cancelWrite := context.WithTimeout(context.Background(), agyWarmControlWriteWait)
			_ = w.notify(cancelCtx, "session/cancel", acpSessionIDParams{SessionID: sid})
			cancelWrite()
			return proto.ModelRunAnswer{}, false, false, false, timedOut
		}
		return proto.ModelRunAnswer{}, false, false, false, w.transportError(p.Launcher, promptErr)
	}
	if promptRPCErr != nil {
		return proto.ModelRunAnswer{}, false, false, false, w.acpRPCError(p.Launcher, promptRPCErr)
	}

	var promptRes struct {
		StopReason string       `json:"stopReason"`
		Usage      *agyACPUsage `json:"usage"`
	}
	if len(promptRaw) > 0 {
		_ = json.Unmarshal(promptRaw, &promptRes)
	}
	if !AgyNormalStopReason(promptRes.StopReason) {
		return proto.ModelRunAnswer{}, false, false, false, fmt.Errorf("model.run: agy ended with stopReason %q", promptRes.StopReason)
	}

	// 5. Guardrail ③: close session and immediately delete per-session disk artifacts.
	closeOK := w.closeAndCleanSession(sid)
	if secErr := turn.securityErr(); secErr != nil {
		return proto.ModelRunAnswer{}, false, false, false, fmt.Errorf("model.run: %s", secErr.Error())
	}

	finalModel, finalEffort := turn.getModel()
	if finalModel != "" && finalEffort != "" && agyModelEffort(finalModel) == "" && strings.EqualFold(p.Model, finalModel+"-"+finalEffort) {
		finalModel = p.Model
	}
	ans = proto.ModelRunAnswer{
		Text:      strings.TrimSuffix(turn.getText(), "\n"),
		Model:     cmp.Or(p.Model, finalModel),
		Usage:     mapAgyACPUsage(promptRes.Usage),
		Truncated: promptRes.StopReason == "max_tokens",
		Refused:   promptRes.StopReason == "refusal",
	}
	if p.Model == "" && finalModel != "" {
		ans.Model = finalModel
	} else if finalModel != "" && p.Model != "" {
		// Preserve reported model when agy resolves an unsuffixed base model to a concrete variant, or when p.Model was explicit.
		if agyModelEffort(finalModel) != "" {
			ans.Model = finalModel
		}
	}
	// A refusal is returned as a structured Refused answer so callers map it to ai.ErrRefused, and its worker is
	// evicted immediately rather than reused (#22224).
	if ans.Refused {
		return ans, false, false, true, nil
	}
	zeroUsage := promptRes.Usage == nil || ans.Usage == (aiwire.Usage{})
	if strings.TrimSpace(ans.Text) == "" {
		if zeroUsage {
			// A poisoned warm worker commonly ends a turn with empty text and nil/zero usage: evict it immediately
			// and fall back to a clean cold run (unless the caller's deadline has already expired).
			if ctx.Err() != nil {
				return proto.ModelRunAnswer{}, false, false, false, timedOut
			}
			return proto.ModelRunAnswer{}, true, false, false, nil
		}
		if ans.Truncated {
			// The model exhausted max_tokens (e.g. during reasoning) before emitting visible text; propagate
			// Truncated so ai.Client.JSONRequest can retry with more room.
			return ans, false, closeOK, true, nil
		}
		// Non-zero usage with empty text on a non-truncated turn: never report result=ok with empty text, and evict
		// the worker in case its session/stream state is degraded.
		return proto.ModelRunAnswer{}, false, false, true, errors.New("model.run: agy returned empty response")
	}
	// An answer that is a CLI error line/sentinel is returned so the manager classifies it uniformly, but its worker
	// is never reused (#17860, #22224).
	cliErrKind, _ := proto.CLIErrorKind(ans.Text)
	return ans, false, closeOK && cliErrKind == "", true, nil
}

func (w *AgyWorker) transportError(launcher string, callErr error) error {
	stderr := w.stderrText()
	if IsAgyLoggedOut(stderr) {
		return &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + launcher + " is not logged in here"}
	}
	msg := w.summarize(cmp.Or(stderr, callErr.Error()))
	if msg == "" {
		msg = w.redactClip(callErr.Error(), 400)
	}
	return errors.New("model.run: " + msg)
}

// ACPRPCError formats a JSON-RPC error into the model.run error shape, mapping
// auth failures to CodeModelRunLoggedOut and enriching generic messages with the
// error data detail. summarize is the node-owned checkOutput policy.
func ACPRPCError(launcher string, e *RPCError, summarize func(string) string) error {
	if summarize == nil {
		summarize = func(s string) string { return defaultOutputSanitizer{}.SummarizeOutput(s) }
	}
	if AgyAuthError(e.Code(), e.Message(), e.Data()) {
		return &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + launcher + " is not logged in here"}
	}
	rawMsg := e.Error()
	if e != nil {
		if detail := AgyRPCErrorDetail(e.Data()); detail != "" && !strings.Contains(strings.ToLower(rawMsg), strings.ToLower(detail)) {
			if rawMsg == "" || strings.EqualFold(strings.TrimSpace(rawMsg), "internal error") {
				rawMsg = detail
			} else {
				rawMsg = rawMsg + ": " + detail
			}
		}
	}
	msg := summarize(textfmt.StripTerminalEscapes(rawMsg))
	if msg == "" {
		msg = fmt.Sprintf("ACP error %d", e.Code())
	}
	return errors.New("model.run: " + msg)
}

func (w *AgyWorker) acpRPCError(launcher string, e *RPCError) error {
	return ACPRPCError(launcher, e, w.summarize)
}
