package secondopinionadapt

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/isolatedreview"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	reviewFileBytes  = 64 << 10
	reviewFilesBytes = 192 << 10
	reviewInputBytes = 256 << 10
	reviewReplyBytes = 128 << 10
)

type pendingMachines interface {
	PendingMachineIDs(context.Context) ([]string, error)
}

type reviewFleet struct {
	ports.Devices
	pendingMachines
}

func ReviewFleet(devices ports.Devices, trust pendingMachines) isolatedreview.Fleet {
	if trust == nil {
		trust, _ = devices.(pendingMachines)
	}
	if devices == nil || trust == nil {
		return nil
	}
	return reviewFleet{devices, trust}
}

type ReviewScope struct {
	machine wireids.MachineID
	session wireids.SessionID
	owner   bool
	current func() bool
}

func (scope *ReviewScope) Owns(conversation string) bool {
	return scope.owner && conversation != "" && conversation == string(scope.session)
}

func (scope *ReviewScope) AllowsDecision(origin string, linked func(string, string) bool) bool {
	return scope.Owns(origin) || !scope.owner && linked(string(scope.machine), string(scope.session))
}

var (
	reviewDenied      = &rpc.Error{Code: "permission_denied", Message: "review source is not available to this caller"}
	reviewUnavailable = &rpc.Error{Code: "review_unavailable", Message: "review is unavailable"}
	reviewTooLarge    = &rpc.Error{Code: "review_budget_exceeded", Message: "review exceeds its size or token limit"}
	// reviewTruncated is a reply that reached its output limit before any review text, for example one that spent
	// its whole budget on thinking: the reviewer answered, so it is not an unavailable reviewer (#34734).
	reviewTruncated = &rpc.Error{Code: "review_truncated", Message: "review reply reached its output limit before any review text"}
)

func validInstructions(request wire.ReviewRunParams) bool {
	return len(request.Instructions) <= 8192 && strings.TrimSpace(request.Instructions) != "" && request.MaxOutputTokens >= 512 && request.MaxOutputTokens <= 16384
}

func (p *Client) RunScopedReview(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, owner bool, source wire.ReviewSource, request wire.ReviewRunParams, current func() bool) (wire.ReviewRunResult, error) {
	var empty wire.ReviewRunResult
	if p == nil || p.host == nil || machine == "" || session == "" || current == nil || !current() ||
		(source.PlanID == "") == (source.TodoID == "") || source.PlanID != "" && !owner {
		return empty, reviewDenied
	}
	if len(source.ContextFiles) > maxContextFiles || !validInstructions(request) {
		return empty, reviewTooLarge
	}
	for index, path := range source.ContextFiles {
		if !fs.ValidPath(path) || path == "." || strings.ContainsAny(path, "\x00\r\n\\:") || len(path) > 512 || slices.Contains(source.ContextFiles[:index], path) {
			return empty, reviewDenied
		}
	}
	scope := &ReviewScope{machine, session, owner, current}
	input := assistantwire.SecondOpinionRequest{Kind: assistantwire.SecondOpinionKindDecision, TodoID: wireids.TodoID(source.TodoID)}
	if source.PlanID != "" {
		input.Kind, input.PlanID = assistantwire.SecondOpinionKindPlan, assistantwire.PlanID(source.PlanID)
	}
	state, legacy := ctx.Value(callKey{}).(callState)
	if legacy {
		input.Focus = state.request.Focus
	}
	target, err := p.assembleTarget(ctx, input, scope)
	if err != nil || !current() {
		return empty, reviewDenied
	}
	if len(target.document)+len(request.Instructions) > reviewInputBytes {
		return empty, reviewTooLarge
	}
	model, ok := p.directModel(ctx)
	if !ok {
		return empty, reviewUnavailable
	}
	var files []proto.WorktreeTrackedFile
	var allowed []string
	if len(source.ContextFiles) != 0 {
		p.mu.Lock()
		budget, err := p.reviewBudgetLocked(ctx, target.direction)
		p.mu.Unlock()
		if err != nil {
			return empty, err
		}
		allowed = budget.policy.ProviderRepoAllowlist[model.binding.Provider]
		if len(allowed) == 0 || !current() {
			return empty, reviewDenied
		}
		files, err = p.trackedFiles(ctx, scope, source.ContextFiles, allowed)
		if err != nil || len(files) != len(source.ContextFiles) {
			return empty, reviewDenied
		}
	}
	total := 0
	for index, file := range files {
		total += len(file.Content)
		if len(file.Content) > reviewFileBytes || total > reviewFilesBytes {
			return empty, reviewTooLarge
		}
		digest := sha256.Sum256([]byte(file.Content))
		if file.Path != source.ContextFiles[index] || len(file.Content) != file.BytesRead || file.SHA256 != hex.EncodeToString(digest[:]) {
			return empty, reviewDenied
		}
		target.snapshot.Files = append(target.snapshot.Files, wire.ReviewFileReceipt{Path: file.Path, Sha256: file.SHA256, BytesRead: file.BytesRead, Truncated: file.Truncated})
	}
	payload := buildUserPayload(target.document, files)
	if len(payload)+len(request.Instructions) > reviewInputBytes {
		return empty, reviewTooLarge
	}
	var record receipt
	if legacy {
		record, err = p.lookup(ctx, state.request, target, model.fingerprint, state.lang)
		if err != nil {
			return empty, err
		}
		if cached := record.cached; cached != nil {
			state.receipt <- record
			text, _ := json.Marshal(map[string]any{"outcome": cached.Outcome, "summary": cached.Summary, "findings": cached.Findings, "uncovered_scope": cached.UncoveredScope})
			return wire.ReviewRunResult{Snapshot: target.snapshot, Text: string(text), Provider: cached.Provider, Model: cached.Model, Used: record.quota.Used, Limit: record.quota.Limit, ResetsAt: record.quota.ResetsAt}, nil
		}
	}
	// The cache key covers the original document and file receipts. Only the model gets the file contents.
	target.document = payload
	result, err := p.runModel(ctx, scope, target, model, allowed, request)
	if legacy && err == nil && !result.Truncated {
		record.bind(result)
		state.receipt <- record
	}
	return result, err
}

func (p *Client) runModel(ctx context.Context, scope *ReviewScope, target reviewTarget, model reviewModel, allowed []string, request wire.ReviewRunParams) (wire.ReviewRunResult, error) {
	var empty wire.ReviewRunResult
	current := scope.current
	binding, cfg := model.binding, model.cfg
	result, err := p.reserveReview(ctx, target.direction, binding.Provider, allowed, current)
	if err != nil {
		return empty, err
	}
	reviewer := isolatedreview.NewAPIReviewer(p.host.Fleet(), func(context.Context) (ai.Config, error) {
		if !current() {
			return ai.Config{}, reviewDenied
		}
		return cfg, nil
	}, p.host.AIClient)
	reply, err := reviewer.Review(ctx, assistantwire.IsolatedReviewRequest{
		System: request.Instructions, User: target.document, BoundOutput: true,
		// An unknown model limit (common behind relays) keeps the extension's budget; only a reported smaller
		// limit lowers it (#34734).
		MaxTokens: min(request.MaxOutputTokens, isolatedreview.DynamicMaxTokens(cfg, request.MaxOutputTokens, 16384)),
	})
	if !current() {
		return empty, reviewDenied
	}
	if err == nil && strings.TrimSpace(reply.Text) == "" && reply.Truncated {
		return empty, reviewTruncated
	}
	if err != nil || strings.TrimSpace(reply.Text) == "" {
		return empty, reviewUnavailable
	}
	if len(reply.Text) > reviewReplyBytes {
		return empty, reviewTooLarge
	}
	result.Snapshot, result.Text, result.Truncated = target.snapshot, reply.Text, reply.Truncated
	result.Provider, result.Model = binding.Provider, cmp.Or(reply.Model, cfg.Model, binding.Model)
	p.host.RecordWorkEvent(ctx, db.WorkEvent{At: p.now(), MachineID: string(scope.machine), SessionID: string(scope.session), Kind: "review_completed",
		Detail: map[string]any{"kind": target.snapshot.Kind, "content_hash": target.snapshot.ContentHash, "file_count": len(target.snapshot.Files), "truncated": reply.Truncated}})
	return result, nil
}

type reviewBudget struct {
	policy assistantwire.SecondOpinionPolicy
	key    string
	reset  time.Time
	quotas map[string]int
}

func (p *Client) reviewBudgetLocked(ctx context.Context, direction assistantwire.SecondOpinionDirectionID) (reviewBudget, error) {
	var budget reviewBudget
	found, err := p.setting(ctx, PolicySettingKey, &budget.policy)
	if err != nil || found && (budget.policy.DailyLimit < minDailyLimit || budget.policy.DailyLimit > maxDailyLimit) {
		return budget, reviewUnavailable
	}
	if !found {
		budget.policy = defaultPolicy()
	}
	now, loc := p.now(), p.loc(ctx)
	budget.key, budget.reset = quotaBucket(direction, now, loc)
	found, err = p.setting(ctx, quotaSettingKey, &budget.quotas)
	if err != nil || found && (budget.quotas == nil || budget.quotas[budget.key] < 0) {
		return budget, reviewUnavailable
	}
	if budget.quotas[budget.key] >= budget.policy.DailyLimit {
		return budget, &rpc.Error{Code: "review_quota_exceeded", Message: "daily review limit reached"}
	}
	budget.quotas = recentQuotas(budget.quotas, now, loc)
	return budget, nil
}

func (p *Client) reserveReview(ctx context.Context, direction assistantwire.SecondOpinionDirectionID, provider string, allowed []string, current func() bool) (wire.ReviewRunResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var result wire.ReviewRunResult
	budget, err := p.reviewBudgetLocked(ctx, direction)
	if err != nil {
		return result, err
	}
	if len(allowed) != 0 && !slices.Equal(allowed, budget.policy.ProviderRepoAllowlist[provider]) {
		return result, reviewDenied
	}
	if !current() || ctx.Err() != nil {
		return result, reviewDenied
	}
	budget.quotas[budget.key]++
	if err := p.putSetting(ctx, quotaSettingKey, budget.quotas); err != nil {
		return result, reviewUnavailable
	}
	result.Used, result.Limit, result.ResetsAt = budget.quotas[budget.key], budget.policy.DailyLimit, budget.reset
	return result, nil
}
