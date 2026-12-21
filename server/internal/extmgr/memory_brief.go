package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

// Generic transport for the optional memory methods. It deliberately knows no extension id and no vertical event
// semantics: provider selection, process-generation downgrades and wire bounds live here; request construction,
// provenance and source authorization stay with later callers.
const (
	memoryMethodDefaultTimeout  = 4500 * time.Millisecond
	memoryMethodMaxTimeout      = 8000 * time.Millisecond
	memoryMethodMaxResponseByte = 32 << 10

	memoryBriefDefaultMaxBytes = 1536
	memoryBriefMinMaxBytes     = 512
	memoryBriefMaxMaxBytes     = 1536
	memoryBriefProbeFork       = "capability probe"

	memorySourceRefsMost     = 3
	memorySourceRefBytesMost = 128
	memoryFeedbackEventsMost = 32
	memoryMethodCacheMost    = 256
)

// Transport outcomes are stable English codes that callers can match with errors.Is. They never contain request or
// response content.
var (
	ErrMemoryProviderAmbiguous = errors.New("provider_ambiguous")
	ErrMemoryProviderMissing   = errors.New("provider_unavailable")
	ErrMemoryMethodUndeclared  = errors.New("method_undeclared")
	ErrMemoryMethodUnknown     = errors.New("unknown_method")
	ErrMemoryResponseTooLarge  = errors.New("response_too_large")
	ErrMemoryResponseInvalid   = errors.New("response_invalid")
	ErrMemoryRequestInvalid    = errors.New("request_invalid")
)

type memoryMethodCacheKey struct {
	extension string
	method    string
}

type memoryMethodCacheState struct {
	runtime    *hubExtension
	generation uint64
	supported  bool
	unknown    bool
}

func (t *memorySourcesTracker) cachedMethod(runtime *hubExtension, extension, method string, generation uint64) memoryMethodCacheState {
	if generation == 0 {
		return memoryMethodCacheState{}
	}
	t.methodMu.Lock()
	defer t.methodMu.Unlock()
	state := t.methodCache[memoryMethodCacheKey{extension: extension, method: method}]
	if generation == 0 || state.runtime != runtime || state.generation != generation {
		return memoryMethodCacheState{}
	}
	return state
}

func (t *memorySourcesTracker) rememberMethod(target memoryMethodTarget, method string, supported, unknown bool) {
	if target.generation == 0 {
		return
	}
	t.methodMu.Lock()
	defer t.methodMu.Unlock()
	if t.methodCache == nil {
		t.methodCache = make(map[memoryMethodCacheKey]memoryMethodCacheState)
	}
	key := memoryMethodCacheKey{extension: target.extension, method: method}
	if _, exists := t.methodCache[key]; !exists && len(t.methodCache) >= memoryMethodCacheMost {
		// The cache is only a best-effort downgrade memo. Evict one arbitrary entry rather than
		// allowing process restarts or extension churn to grow it without bound.
		for oldKey := range t.methodCache {
			delete(t.methodCache, oldKey)
			break
		}
	}
	t.methodCache[key] = memoryMethodCacheState{
		runtime: target.runtime, generation: target.generation, supported: supported, unknown: unknown,
	}
}

// rememberCurrentMethod writes only while target still identifies the current runtime and process generation.
// Test callers without a hub runtime use the injected procGeneration function and a nil runtime on both sides.
func (ps *extensions) rememberCurrentMethod(target memoryMethodTarget, method string, supported, unknown bool) {
	if ps.get(target.extension) != target.runtime {
		return
	}
	if ps.memory.procGeneration(target.runtime) != target.generation {
		return
	}
	ps.memory.rememberMethod(target, method, supported, unknown)
}

func (t *memorySourcesTracker) dropMethods(ids ...string) {
	t.methodMu.Lock()
	defer t.methodMu.Unlock()
	for key := range t.methodCache {
		if slices.Contains(ids, key.extension) {
			delete(t.methodCache, key)
		}
	}
}

type memoryMethodTarget struct {
	extension    string
	contribution string
	declared     bool
	runtime      *hubExtension
	generation   uint64
	caller       memoryCaller
}

// memoryMethodTargets lists enabled, running contributions. src.On already covers enablement, installation health and
// the contribution switch; a non-nil caller adds the running-process requirement.
func (ps *extensions) memoryMethodTargets(provider, method string) ([]memoryMethodTarget, error) {
	if ps == nil || ps.reg == nil {
		return nil, ErrMemoryProviderMissing
	}
	var targets []memoryMethodTarget
	for _, src := range ps.reg.MemorySources() {
		if !src.On {
			continue
		}
		if provider != "" && src.Extension != provider {
			continue
		}
		hp := ps.get(src.Extension)
		var caller memoryCaller
		if ps.memory.caller != nil {
			caller = ps.memory.caller(src.Extension)
		} else if hp != nil && hp.proc != nil && hp.proc.Ready() {
			caller = hp.proc
		}
		if caller == nil {
			continue
		}
		targets = append(targets, memoryMethodTarget{
			extension: src.Extension, contribution: src.Contribution,
			declared: src.SupportsMethod(method), runtime: hp, generation: ps.memory.procGeneration(hp), caller: caller,
		})
	}
	if provider != "" && len(targets) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrMemoryProviderMissing, provider)
	}
	return targets, nil
}

// selectMemoryMethodTarget fail-closes when more than one running provider could receive data. For feedback, only
// explicit declarations are eligible. For the read-only brief, one declared provider wins; with none declared, a
// single running provider may be probed with non-sensitive content, while several candidates remain ambiguous.
func selectMemoryMethodTarget(targets []memoryMethodTarget, provider, method string, requireDeclared bool) (memoryMethodTarget, error) {
	if provider != "" {
		if len(targets) != 1 {
			return memoryMethodTarget{}, fmt.Errorf("%w: %d matching providers", ErrMemoryProviderAmbiguous, len(targets))
		}
		if requireDeclared && !targets[0].declared {
			return memoryMethodTarget{}, fmt.Errorf("%w: %s did not declare %s", ErrMemoryMethodUndeclared, targets[0].extension, method)
		}
		return targets[0], nil
	}
	var declared []memoryMethodTarget
	for _, target := range targets {
		if target.declared {
			declared = append(declared, target)
		}
	}
	if len(declared) > 1 {
		return memoryMethodTarget{}, fmt.Errorf("%w: %d declared providers", ErrMemoryProviderAmbiguous, len(declared))
	}
	if len(declared) == 1 {
		return declared[0], nil
	}
	if requireDeclared {
		return memoryMethodTarget{}, fmt.Errorf("%w: no provider declared %s", ErrMemoryMethodUndeclared, method)
	}
	if len(targets) > 1 {
		return memoryMethodTarget{}, fmt.Errorf("%w: %d undeclared providers", ErrMemoryProviderAmbiguous, len(targets))
	}
	if len(targets) == 1 {
		return targets[0], nil
	}
	return memoryMethodTarget{}, ErrMemoryProviderMissing
}

func memoryMethodTimeout(budgetMS int) time.Duration {
	timeout := memoryMethodDefaultTimeout
	if budgetMS > 0 {
		timeout = time.Duration(budgetMS) * time.Millisecond
	}
	if timeout > memoryMethodMaxTimeout {
		timeout = memoryMethodMaxTimeout
	}
	if timeout < time.Millisecond {
		timeout = time.Millisecond
	}
	return timeout
}

func memoryBriefMaxBytes(value int) int {
	if value == 0 {
		return memoryBriefDefaultMaxBytes
	}
	if value < memoryBriefMinMaxBytes {
		return memoryBriefMinMaxBytes
	}
	if value > memoryBriefMaxMaxBytes {
		return memoryBriefMaxMaxBytes
	}
	return value
}

func memoryBriefProbe(contribution string, timeout time.Duration) wire.MemoryTensionBriefParams {
	return wire.MemoryTensionBriefParams{
		Contribution: contribution,
		Trigger:      "topic_open",
		Domain:       "general",
		CurrentFork:  memoryBriefProbeFork,
		MaxBytes:     memoryBriefMinMaxBytes,
		BudgetMs:     int(timeout / time.Millisecond),
	}
}

// MemoryTensionBrief calls one selected memory source's read-only brief method. An undeclared provider first receives
// a generic request containing no session, space, project, fork, pole, constraint or evidence data. UnknownMethod is
// remembered for that process generation and never retried within it.
func (h *Manager) MemoryTensionBrief(ctx context.Context, provider string, params wire.MemoryTensionBriefParams) (wire.MemoryTensionBriefResult, error) {
	var zero wire.MemoryTensionBriefResult
	if h == nil || h.extensions == nil {
		return zero, ErrMemoryProviderMissing
	}
	targets, err := h.extensions.memoryMethodTargets(provider, extension.MemorySourceTensionBriefMethod)
	if err != nil {
		return zero, err
	}
	target, err := selectMemoryMethodTarget(targets, provider, extension.MemorySourceTensionBriefMethod, false)
	if err != nil {
		return zero, err
	}
	cached := h.extensions.memory.cachedMethod(target.runtime, target.extension, extwire.MethodMemoryTensionBrief, target.generation)
	if cached.unknown {
		return zero, fmt.Errorf("%w: %s", ErrMemoryMethodUnknown, target.extension)
	}
	timeout := memoryMethodTimeout(params.BudgetMs)
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	maxBytes := memoryBriefMaxBytes(params.MaxBytes)
	params.Contribution = target.contribution
	params.BudgetMs = memoryMethodRemainingMS(callCtx)
	params.MaxBytes = maxBytes

	if !target.declared && !cached.supported {
		probe := memoryBriefProbe(target.contribution, time.Duration(params.BudgetMs)*time.Millisecond)
		raw, callErr := callMemoryMethodRaw(callCtx, target, extwire.MemoryTensionBriefRawMethod, probe, timeout)
		if callErr != nil {
			if errors.Is(callErr, ErrMemoryMethodUnknown) {
				h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryTensionBrief, false, true)
			}
			return zero, callErr
		}
		if _, parseErr := parseMemoryTensionBrief(raw, memoryBriefMinMaxBytes); parseErr != nil {
			return zero, parseErr
		}
		h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryTensionBrief, true, false)
	}

	// The probe and real request share callCtx's single deadline. Report only the time left so the program never
	// plans around a fresh full budget after a slow probe.
	params.BudgetMs = memoryMethodRemainingMS(callCtx)
	raw, err := callMemoryMethodRaw(callCtx, target, extwire.MemoryTensionBriefRawMethod, params, timeout)
	if err != nil {
		if errors.Is(err, ErrMemoryMethodUnknown) {
			h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryTensionBrief, false, true)
		}
		return zero, err
	}
	result, err := parseMemoryTensionBrief(raw, maxBytes)
	if err == nil {
		h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryTensionBrief, true, false)
	}
	return result, err
}

func memoryMethodRemainingMS(ctx context.Context) int {
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < time.Millisecond {
			return 1
		}
		return int(remaining / time.Millisecond)
	}
	return int(memoryMethodDefaultTimeout / time.Millisecond)
}

// MemoryLedgerFeedback sends one delayed batch only to a provider that explicitly declared ledger_feedback (or was
// previously confirmed for this process generation by a successful call). It performs no capability probe with real
// events and never retries a rejected batch here.
func (h *Manager) MemoryLedgerFeedback(ctx context.Context, provider string, params wire.MemoryLedgerFeedbackParams) (wire.MemoryLedgerFeedbackResult, error) {
	var zero wire.MemoryLedgerFeedbackResult
	if h == nil || h.extensions == nil {
		return zero, ErrMemoryProviderMissing
	}
	if len(params.BatchID) < 8 || len(params.BatchID) > 128 {
		return zero, fmt.Errorf("%w: batch_id must be 8 to 128 bytes", ErrMemoryRequestInvalid)
	}
	if len(params.Events) == 0 || len(params.Events) > memoryFeedbackEventsMost {
		return zero, fmt.Errorf("%w: events must contain 1 to %d items", ErrMemoryRequestInvalid, memoryFeedbackEventsMost)
	}
	targets, err := h.extensions.memoryMethodTargets(provider, extension.MemorySourceLedgerFeedbackMethod)
	if err != nil {
		return zero, err
	}
	target, err := selectMemoryMethodTarget(targets, provider, extension.MemorySourceLedgerFeedbackMethod, true)
	if err != nil {
		return zero, err
	}
	cached := h.extensions.memory.cachedMethod(target.runtime, target.extension, extwire.MethodMemoryLedgerFeedback, target.generation)
	if cached.unknown {
		return zero, fmt.Errorf("%w: %s", ErrMemoryMethodUnknown, target.extension)
	}
	if !target.declared && !cached.supported {
		return zero, fmt.Errorf("%w: %s did not declare ledger_feedback", ErrMemoryMethodUndeclared, target.extension)
	}
	params.Contribution = target.contribution
	timeout := memoryMethodDefaultTimeout
	raw, err := callMemoryMethodRaw(ctx, target, extwire.MemoryLedgerFeedbackRawMethod, params, timeout)
	if err != nil {
		if errors.Is(err, ErrMemoryMethodUnknown) {
			h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryLedgerFeedback, false, true)
		}
		return zero, err
	}
	result, err := parseMemoryLedgerFeedback(raw, params.BatchID)
	if err == nil {
		h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryLedgerFeedback, true, false)
	}
	return result, err
}

func callMemoryMethodRaw[P any](ctx context.Context, target memoryMethodTarget, method buswire.Method[P, json.RawMessage], params P, timeout time.Duration) (json.RawMessage, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := buswire.Call(cctx, target.caller, method, params)
	if err != nil {
		switch {
		case buswire.IsUnknownMethodErr(err):
			return nil, fmt.Errorf("%w: %s: %v", ErrMemoryMethodUnknown, target.extension, err)
		case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(cctx.Err(), context.DeadlineExceeded):
			return nil, fmt.Errorf("memory method timeout after %s: %w", timeout, context.DeadlineExceeded)
		case ctx.Err() != nil:
			return nil, fmt.Errorf("memory method canceled: %w", ctx.Err())
		default:
			return nil, fmt.Errorf("memory method call: %w", err)
		}
	}
	if len(raw) > memoryMethodMaxResponseByte {
		return nil, fmt.Errorf("%w: %d bytes over %d", ErrMemoryResponseTooLarge, len(raw), memoryMethodMaxResponseByte)
	}
	return raw, nil
}

func decodeMemoryMethod(raw []byte, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%w: expected one JSON object", ErrMemoryResponseInvalid)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%w: %v", ErrMemoryResponseInvalid, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: trailing JSON value", ErrMemoryResponseInvalid)
	}
	return nil
}

func parseMemoryTensionBrief(raw []byte, maxBytes int) (wire.MemoryTensionBriefResult, error) {
	var result wire.MemoryTensionBriefResult
	if len(raw) > maxBytes {
		return result, fmt.Errorf("%w: %d bytes over max_bytes %d", ErrMemoryResponseTooLarge, len(raw), maxBytes)
	}
	if err := decodeMemoryMethod(raw, &result); err != nil {
		return result, err
	}
	// A missing analogies field and null both decode to nil; the wire contract requires an array, including an empty
	// one for off and no-analogy responses.
	if result.Analogies == nil {
		return result, fmt.Errorf("%w: analogies array is required", ErrMemoryResponseInvalid)
	}
	for i, analogy := range result.Analogies {
		if len(analogy.SourceRefs) > memorySourceRefsMost {
			return result, fmt.Errorf("%w: analogies[%d].source_refs has more than %d items", ErrMemoryResponseInvalid, i, memorySourceRefsMost)
		}
		for _, ref := range analogy.SourceRefs {
			if len(ref) > memorySourceRefBytesMost {
				return result, fmt.Errorf("%w: analogies[%d].source_refs exceeds %d UTF-8 bytes", ErrMemoryResponseInvalid, i, memorySourceRefBytesMost)
			}
		}
	}
	return result, nil
}

func parseMemoryLedgerFeedback(raw []byte, batchID wire.MemoryBatchID) (wire.MemoryLedgerFeedbackResult, error) {
	var result wire.MemoryLedgerFeedbackResult
	if err := decodeMemoryMethod(raw, &result); err != nil {
		return result, err
	}
	if result.BatchID == "" || result.BatchID != batchID {
		return result, fmt.Errorf("%w: receipt batch_id does not match the request", ErrMemoryResponseInvalid)
	}
	if result.Accepted < 0 || result.Deduped < 0 {
		return result, fmt.Errorf("%w: negative receipt count", ErrMemoryResponseInvalid)
	}
	return result, nil
}
