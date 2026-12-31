package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/analogy"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona/sdk/go/ext"
)

const tensionBriefMaxInFlight = 2

type tensionBriefState struct {
	initOnce   sync.Once
	cache      *analogy.SnapshotCache
	sem        chan struct{}
	memSampler history.MemorySampler // optional test seam
}

func (s *tensionBriefState) init() {
	s.initOnce.Do(func() {
		s.cache = &analogy.SnapshotCache{}
		s.sem = make(chan struct{}, tensionBriefMaxInFlight)
	})
}

func tensionBriefToolSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"domain", "current_fork"},
		"properties": map[string]any{
			"contribution": map[string]any{
				"type":        "string",
				"enum":        []string{memorySourceID},
				"description": "optional memory source contribution id (defaults to memory)",
			},
			"session_id": map[string]any{
				"type":        "string",
				"maxLength":   128,
				"description": "opaque session identifier for trace correlation",
			},
			"trigger": map[string]any{
				"type":        "string",
				"enum":        []string{analogy.TriggerTopicOpen, analogy.TriggerTopicShift, analogy.TriggerForkReopen},
				"default":     analogy.TriggerTopicOpen,
				"description": "discussion trigger point",
			},
			"domain": map[string]any{
				"type":        "string",
				"enum":        []string{analogy.DomainWork, analogy.DomainLife, analogy.DomainGeneral},
				"description": "decision domain (health is blocked and returns no_analogy)",
			},
			"space": map[string]any{
				"type":        "string",
				"maxLength":   128,
				"description": "optional space slug for relevance matching",
			},
			"is_owner_private_space": map[string]any{
				"type":        "boolean",
				"default":     false,
				"description": "only when true may life-domain frames participate in analogies",
			},
			"projects": map[string]any{
				"type":     "array",
				"maxItems": 8,
				"items":    map[string]any{"type": "string", "maxLength": 128},
			},
			"current_fork": map[string]any{
				"type":        "string",
				"minLength":   4,
				"maxLength":   240,
				"description": "one-sentence statement of the unresolved decision fork",
			},
			"tension_poles": map[string]any{
				"type":     "array",
				"minItems": 0,
				"maxItems": 2,
				"items":    map[string]any{"type": "string", "maxLength": 96},
			},
			"hard_constraints": map[string]any{
				"type":     "array",
				"maxItems": 5,
				"items":    map[string]any{"type": "string", "maxLength": 120},
			},
			"known_evidence_states": map[string]any{
				"type":     "array",
				"maxItems": 16,
				"items": map[string]any{
					"type":     "object",
					"required": []string{"ref", "body_state"},
					"properties": map[string]any{
						"ref": map[string]any{"type": "string", "maxLength": 160},
						"body_state": map[string]any{
							"type": "string",
							"enum": []string{
								kbsrc.BodyStateComplete,
								kbsrc.BodyStatePendingSync,
								kbsrc.BodyStateTruncated,
								kbsrc.BodyStateDeniedPermission,
								kbsrc.BodyStateRestrictedL4,
								kbsrc.BodyStateUnsupportedType,
								kbsrc.BodyStateNoMinutes,
								kbsrc.BodyStateNotFound,
								kbsrc.BodyStateTooLarge,
							},
						},
						"stale_fetched_at": map[string]any{"type": "string"},
					},
				},
			},
			"exclude_frame_ids": map[string]any{
				"type":     "array",
				"maxItems": 32,
				"items":    map[string]any{"type": "string", "maxLength": 64},
			},
			"max_bytes": map[string]any{
				"type":    "integer",
				"minimum": analogy.TensionBriefMinBytes,
				"maximum": analogy.TensionBriefMaxBytes,
				"default": analogy.TensionBriefMaxBytes,
			},
			"budget_ms": map[string]any{
				"type":    "integer",
				"minimum": analogy.MinBriefBudgetMS,
				"maximum": analogy.MaxBriefBudgetMS,
				"default": analogy.DefaultBriefBudgetMS,
			},
		},
	}
}

func (a *app) tensionBriefDataDir() string {
	if a == nil {
		return ""
	}
	if d := strings.TrimSpace(a.dataDir); d != "" {
		return d
	}
	if a.c != nil && a.c.St != nil {
		return strings.TrimSpace(a.c.St.Dir)
	}
	return ""
}

func (a *app) tensionBriefNow() func() time.Time {
	if a != nil && a.c != nil && a.c.Now != nil {
		return a.c.Now
	}
	return time.Now
}

func (a *app) tensionBriefRoute(cfg curate.Config) *model.Route {
	if a != nil {
		if rt := a.currentRoute(); rt != nil {
			return rt
		}
	}
	return cfg.Route()
}

func (a *app) memoryTensionBrief(ctx context.Context, raw json.RawMessage) (any, error) {
	var p analogy.TensionBriefRequest
	if err := strictDecode(raw, &p); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	if p.Contribution != memorySourceID {
		return nil, ext.NoContribution(p.Contribution)
	}
	if err := analogy.ValidateAndNormalizeTensionBriefRequest(&p); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	a.observeHubSpaceDomain(p.Space, p.Domain, false)
	res, err := a.execTensionBrief(ctx, p)
	if err != nil {
		return nil, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	return &res.Response, nil
}

func (a *app) tensionBriefTool(ctx context.Context, raw json.RawMessage) (string, error) {
	var p analogy.TensionBriefRequest
	if err := strictDecode(raw, &p); err != nil {
		return "", err
	}
	if strings.TrimSpace(p.Contribution) == "" {
		p.Contribution = memorySourceID
	} else if p.Contribution != memorySourceID {
		return "", ext.NoContribution(p.Contribution)
	}
	if err := analogy.ValidateAndNormalizeTensionBriefRequest(&p); err != nil {
		return "", err
	}
	res, err := a.execTensionBrief(ctx, p)
	if err != nil {
		return "", err
	}
	return string(res.RawJSON), nil
}

func (a *app) execTensionBrief(ctx context.Context, req analogy.TensionBriefRequest) (analogy.TensionBriefRunResult, error) {
	cfg := curate.Defaults()
	if a != nil && a.c != nil {
		cfg = a.cfg()
	}
	mode := cfg.EffectiveStanceV2Mode()
	nowFn := a.tensionBriefNow()

	// When stance_v2_mode == "off", return disabled immediately with ZERO model calls and ZERO disk writes.
	if mode == curate.StanceV2Off {
		now := nowFn().UTC()
		resp := analogy.TensionBriefResponse{
			SchemaVersion:   analogy.TensionBriefSchemaVersion,
			Mode:            curate.StanceV2Off,
			Status:          analogy.BriefStatusNoAnalogy,
			NoAnalogyReason: analogy.NoAnalogyShadowHoldout,
			TraceID:         analogy.DeterministicTraceID(now, req.SessionID, req.Domain, req.CurrentFork),
			Fork:            req.CurrentFork,
			EvidenceGaps:    analogy.BuildEvidenceGaps(req.KnownEvidenceStates),
			Analogies:       []analogy.GatedAnalogy{},
			Warnings:        []string{"stance_v2_mode_off"},
		}
		raw, err := analogy.AssembleTensionBrief(&resp, req.MaxBytes)
		if err != nil {
			return analogy.TensionBriefRunResult{}, err
		}
		return analogy.TensionBriefRunResult{Response: resp, RawJSON: raw}, nil
	}

	a.tensionBrief.init()

	// Capture entry timestamp t0 and hard deadline before semaphore wait so queued
	// time is deducted from budget_ms and counted in trace latency_ms.
	if req.BudgetMS < analogy.MinBriefBudgetMS {
		req.BudgetMS = analogy.DefaultBriefBudgetMS
	} else if req.BudgetMS > analogy.MaxBriefBudgetMS {
		req.BudgetMS = analogy.MaxBriefBudgetMS
	}
	t0 := nowFn().UTC()
	budget := time.Duration(req.BudgetMS) * time.Millisecond
	deadline := t0.Add(budget)
	dir := a.tensionBriefDataDir()

	degradeSaturated := func(warn string) (analogy.TensionBriefRunResult, error) {
		resp := analogy.TensionBriefResponse{
			SchemaVersion: analogy.TensionBriefSchemaVersion,
			Mode:          mode,
			Status:        analogy.BriefStatusDegraded,
			TraceID:       analogy.DeterministicTraceID(t0, req.SessionID, req.Domain, req.CurrentFork),
			Fork:          req.CurrentFork,
			EvidenceGaps:  analogy.BuildEvidenceGaps(req.KnownEvidenceStates),
			Analogies:     []analogy.GatedAnalogy{},
			Warnings:      []string{warn},
		}
		raw, err := analogy.AssembleTensionBrief(&resp, req.MaxBytes)
		if err != nil {
			return analogy.TensionBriefRunResult{}, err
		}
		tr := analogy.AnalogyTraceRecord{
			TraceID:           resp.TraceID,
			RecordedAt:        t0.Format(time.RFC3339),
			Day:               t0.Format("2006-01-02"),
			SessionHash:       analogy.HashSessionID(req.SessionID),
			Trigger:           req.Trigger,
			Mode:              mode,
			Domain:            req.Domain,
			Status:            resp.Status,
			Stage:             "none",
			EvidenceGapsCount: len(resp.EvidenceGaps),
			Bytes:             resp.Bytes,
			SummaryFieldLeak:  analogy.HasForbiddenSummaryKey(raw),
			LatencyMS:         max(int64(0), nowFn().UTC().Sub(t0).Milliseconds()),
			Warnings:          append([]string(nil), resp.Warnings...),
		}
		if dir != "" {
			_, _ = analogy.AppendTraceNonBlocking(dir, tr)
		}
		return analogy.TensionBriefRunResult{Response: resp, RawJSON: raw, Trace: tr}, nil
	}

	// Bound concurrent online tension_brief calls to tensionBriefMaxInFlight (2).
	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	waitCtx, cancel := context.WithTimeout(baseCtx, budget)
	defer cancel()

	select {
	case a.tensionBrief.sem <- struct{}{}:
		defer func() { <-a.tensionBrief.sem }()
	case <-waitCtx.Done():
		warn := "analogy_concurrency_saturated"
		if baseCtx.Err() != nil {
			warn = "analogy_context_canceled"
		}
		return degradeSaturated(warn)
	}

	// Deduct semaphore wait from budget_ms; if remaining budget is below the minimum
	// call threshold, degrade immediately without calling the model and record trace.
	if deadline.Sub(nowFn().UTC()) < analogy.MinRemainingCallBudget {
		return degradeSaturated("analogy_concurrency_saturated")
	}

	var mdl model.Model
	if a != nil && a.c != nil {
		mdl = a.c.Model
	}
	rt := a.tensionBriefRoute(cfg)
	yieldMiB := memguard.ResolveYieldThreshold(memguard.YieldProfileStance, 0)
	memGuard := history.NewMemoryGuard(yieldMiB, a.tensionBrief.memSampler)

	return analogy.RunTensionBrief(ctx, dir, mdl, rt, req, analogy.EngineOptions{
		Mode:            mode,
		PrivateKeywords: cfg.PrivateKeywords,
		MemoryGuard:     memGuard,
		Cache:           a.tensionBrief.cache,
		Now:             nowFn,
		StartTime:       t0,
		Deadline:        deadline,
		PersistTrace:    dir != "",
	})
}

func (a *app) memoryLedgerFeedback(ctx context.Context, raw json.RawMessage) (any, error) {
	doneWrite := a.beginWrite()
	defer doneWrite()
	var p analogy.LedgerFeedbackRequest
	if err := strictDecode(raw, &p); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: err.Error()}
	}
	if p.Contribution != memorySourceID {
		return nil, ext.NoContribution(p.Contribution)
	}
	if err := analogy.ValidateLedgerFeedbackRequest(&p); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: err.Error()}
	}

	cfg := curate.Defaults()
	if a != nil && a.c != nil {
		cfg = a.cfg()
	}
	mode := cfg.EffectiveStanceV2Mode()
	if mode == curate.StanceV2Off {
		resp := analogy.RejectAllFeedbackModeOff(p)
		return &resp, nil
	}

	dir := a.tensionBriefDataDir()
	res, err := analogy.ApplyLedgerFeedback(ctx, dir, mode, p, analogy.FeedbackOptions{
		PrivateKeywords: cfg.PrivateKeywords,
		Now:             a.tensionBriefNow(),
	})
	if err != nil {
		return nil, &ext.Error{Code: "internal", Message: err.Error()}
	}
	return &res, nil
}
