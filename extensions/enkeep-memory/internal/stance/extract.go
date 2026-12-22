package stance

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

//go:embed extract.md
var extractSystemPrompt string

//go:embed extract.schema.json
var extractSchemaBytes []byte

const (
	defaultMaxBodyRunes = 12000
	defaultMaxTokens    = 2048
	maxExistingContext  = 16
)

// Unit is one normalized input document, recording, or conversation slice
// submitted to stance extraction.
type Unit struct {
	Source           string      `json:"source"`
	Ref              string      `json:"ref"`
	Day              string      `json:"day"`
	Locator          string      `json:"locator,omitempty"`
	Title            string      `json:"title,omitempty"`
	Body             string      `json:"body"`
	HasSummaryOrBody bool        `json:"has_summary_or_body,omitempty"`
	Meta             *kbsrc.Meta `json:"meta,omitempty"`
	SpeakerStatus    string      `json:"speaker_status"`
	SpeakerVerified  bool        `json:"speaker_verified"`
	StaleFetchedAt   string      `json:"stale_fetched_at,omitempty"`
	OriginSpace      string      `json:"origin_space,omitempty"`
	Projects         []string    `json:"projects,omitempty"`
	UpdatedAt        string      `json:"updated_at,omitempty"`
	OwnerLines       []string    `json:"owner_lines,omitempty"`
	OtherLines       []string    `json:"other_lines,omitempty"`
}

// EffectiveStaleFetchedAt resolves the stale timestamp from the unit or its
// Contract 1 kbsrc.Meta completeness envelope.
func (u Unit) EffectiveStaleFetchedAt() string {
	if s := strings.TrimSpace(u.StaleFetchedAt); s != "" {
		return s
	}
	if u.Meta != nil && u.Meta.IsStale() {
		return strings.TrimSpace(u.Meta.BodyFetchedAt)
	}
	return ""
}

// IsMetadataOnly reports whether the unit should be skipped without calling the
// model or marking its ref as processed, consuming Contract 1 completeness metadata.
func (u Unit) IsMetadataOnly() bool {
	hasContent := u.HasSummaryOrBody || strings.TrimSpace(u.Body) != ""
	if u.Meta != nil {
		return u.Meta.IsMetadataOnly(hasContent)
	}
	return !hasContent
}

// Fingerprint computes a deterministic content fingerprint for idempotent
// incremental processing. If a stale or metadata-only item later gains fresh
// content, its fingerprint changes and it becomes eligible again.
func Fingerprint(u Unit) string {
	h := sha256.New()
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	write(PromptVersion)
	write(strings.TrimSpace(u.Source))
	write(strings.TrimSpace(u.Ref))
	write(strings.TrimSpace(u.Day))
	write(normalizeSpeakerStatus(u.SpeakerStatus))
	write(u.EffectiveStaleFetchedAt())
	write(strings.TrimSpace(u.Title))
	write(strings.TrimSpace(u.Body))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// RejectedCandidate pairs an unaccepted candidate with its gate rejection reason.
type RejectedCandidate struct {
	Candidate Candidate    `json:"candidate"`
	Reason    RejectReason `json:"reason"`
}

// ExtractResult holds the verified output of extracting a single Unit.
type ExtractResult struct {
	Records             []Record            `json:"records,omitempty"`
	Rejected            []RejectedCandidate `json:"rejected,omitempty"`
	SkippedMetadataOnly bool                `json:"skipped_metadata_only,omitempty"`
	Model               string              `json:"model,omitempty"`
	InTokens            int                 `json:"in_tokens,omitempty"`
	OutTokens           int                 `json:"out_tokens,omitempty"`
}

type extractInputPayload struct {
	Unit            extractUnitView       `json:"unit"`
	ExistingRecords []existingRecordBrief `json:"existing_records,omitempty"`
}

type extractUnitView struct {
	Source          string   `json:"source"`
	Ref             string   `json:"ref"`
	Day             string   `json:"day"`
	Title           string   `json:"title,omitempty"`
	SpeakerStatus   string   `json:"speaker_status"`
	SpeakerVerified bool     `json:"speaker_verified"`
	StaleFetchedAt  string   `json:"stale_fetched_at,omitempty"`
	OriginSpace     string   `json:"origin_space,omitempty"`
	Projects        []string `json:"projects,omitempty"`
	Body            string   `json:"body"`
}

type existingRecordBrief struct {
	ID            string   `json:"id"`
	Layer         string   `json:"layer"`
	Domain        string   `json:"domain"`
	Topic         string   `json:"topic"`
	Projects      []string `json:"projects,omitempty"`
	StanceSummary string   `json:"stance_summary"`
	Status        string   `json:"status"`
}

// extractCandidate restricts JSON decoding strictly to the schema fields so
// a model reply can never inject forged source_refs, where, updated_at, or
// origin_space values even on unvalidated invalid_output / CLI fallback paths.
type extractCandidate struct {
	Layer                  string   `json:"layer"`
	Domain                 string   `json:"domain"`
	Topic                  string   `json:"topic"`
	TopicAliases           []string `json:"topic_aliases,omitempty"`
	Projects               []string `json:"projects,omitempty"`
	Entities               []string `json:"entities,omitempty"`
	StanceSummary          string   `json:"stance_summary"`
	ReasoningPrinciple     string   `json:"reasoning_principle,omitempty"`
	Counterexample         string   `json:"counterexample,omitempty"`
	Quote                  string   `json:"quote,omitempty"`
	Locator                string   `json:"locator,omitempty"`
	Confidence             string   `json:"confidence,omitempty"`
	Supersedes             string   `json:"supersedes,omitempty"`
	IsAssistantInstruction bool     `json:"is_assistant_instruction,omitempty"`
}

func (ec extractCandidate) toCandidate() Candidate {
	return Candidate{
		Layer:                  ec.Layer,
		Domain:                 ec.Domain,
		Topic:                  ec.Topic,
		TopicAliases:           ec.TopicAliases,
		Projects:               ec.Projects,
		Entities:               ec.Entities,
		StanceSummary:          ec.StanceSummary,
		ReasoningPrinciple:     ec.ReasoningPrinciple,
		Counterexample:         ec.Counterexample,
		Quote:                  ec.Quote,
		Locator:                ec.Locator,
		Confidence:             ec.Confidence,
		Supersedes:             ec.Supersedes,
		IsAssistantInstruction: ec.IsAssistantInstruction,
	}
}

type extractOutputPayload struct {
	Candidates []extractCandidate `json:"candidates"`
}

// ExtractUnit extracts and validates stance/domain_principle records from a
// single unit using a filtered non-GPT model route with StrictModels=true and
// post-response model verification.
func ExtractUnit(ctx context.Context, m model.Model, rt *model.Route, u Unit, existing []*Record) (ExtractResult, error) {
	if u.IsMetadataOnly() {
		return ExtractResult{SkippedMetadataOnly: true}, nil
	}
	if strings.TrimSpace(u.Body) == "" {
		return ExtractResult{SkippedMetadataOnly: true}, nil
	}
	if m == nil {
		return ExtractResult{}, model.ErrUnavailable
	}
	if rt == nil {
		return ExtractResult{}, ErrNoAllowedModel
	}

	body := truncateRunes(strings.TrimSpace(u.Body), defaultMaxBodyRunes)
	spkCtx := speakerContextForUnit(u, body)
	payload := extractInputPayload{
		Unit: extractUnitView{
			Source:          spkCtx.Source,
			Ref:             spkCtx.Ref,
			Day:             spkCtx.Day,
			Title:           strings.TrimSpace(u.Title),
			SpeakerStatus:   spkCtx.SpeakerStatus,
			SpeakerVerified: spkCtx.SpeakerVerified,
			StaleFetchedAt:  spkCtx.StaleFetchedAt,
			OriginSpace:     spkCtx.OriginSpace,
			Projects:        spkCtx.Projects,
			Body:            body,
		},
		ExistingRecords: selectExistingContext(existing, spkCtx.Projects),
	}
	userJSON, err := json.Marshal(payload)
	if err != nil {
		return ExtractResult{}, fmt.Errorf("marshal stance extract input: %w", err)
	}

	timeout := rt.Timeout
	if timeout <= 0 {
		timeout = 180
	}
	req := model.Request{
		Step:         "stance",
		Tier:         model.Small,
		System:       extractSystemPrompt,
		User:         string(userJSON),
		MaxTokens:    defaultMaxTokens,
		Schema:       json.RawMessage(extractSchemaBytes),
		Timeout:      timeout,
		StrictModels: true,
		CacheSystem:  true,
	}

	estTokens := model.Estimate(req)
	chain, err := RouteChainForEstimate(rt, estTokens)
	if err != nil {
		return ExtractResult{}, err
	}
	chain, _, err = SanitizeNoGPTModels(chain)
	if err != nil {
		return ExtractResult{}, err
	}
	req.Models = chain

	resp, err := m.Complete(ctx, req)
	if err != nil {
		return ExtractResult{}, err
	}
	// Post-response assertion: discard any answer produced by a forbidden
	// or out-of-chain model so unauthorized output can never enter stances-state.json.
	// Explicit offline model.File replay (-model-dir) is permitted when it returns
	// its fixed "file" marker; all Hub/CLI/Pi models must match chain strictly.
	isFileReplay := false
	switch m.(type) {
	case model.File, *model.File:
		isFileReplay = strings.EqualFold(strings.TrimSpace(resp.Model), "file")
	}
	if !isFileReplay && !ModelMatchesAllowedChain(resp.Model, chain) {
		return ExtractResult{}, fmt.Errorf("%w: response model %q is outside allowed chain %v",
			ErrNoAllowedModel, resp.Model, chain)
	}

	out, err := parseExtractOutput(resp.Text)
	if err != nil {
		return ExtractResult{
			Model:     resp.Model,
			InTokens:  resp.InTokens,
			OutTokens: resp.OutTokens,
		}, fmt.Errorf("%w: %v", model.ErrUnreadableOutput, err)
	}

	res := ExtractResult{
		Model:     resp.Model,
		InTokens:  resp.InTokens,
		OutTokens: resp.OutTokens,
	}
	for _, rawCand := range out.Candidates {
		cand := rawCand.toCandidate()
		rec, reason := ValidateAndClassify(cand, spkCtx)
		if reason != RejectNone {
			res.Rejected = append(res.Rejected, RejectedCandidate{
				Candidate: cand,
				Reason:    reason,
			})
			continue
		}
		res.Records = append(res.Records, rec)
	}
	return res, nil
}

func speakerContextForUnit(u Unit, body string) SpeakerContext {
	status := normalizeSpeakerStatus(u.SpeakerStatus)
	if status == "" {
		if u.SpeakerVerified {
			status = SpeakerVerifiedSelf
		} else {
			status = SpeakerUnverifiedRecap
		}
	}
	verified := status == SpeakerVerifiedSelf && u.SpeakerVerified
	if status == SpeakerVerifiedSelf && !u.SpeakerVerified {
		status = SpeakerUnverifiedRecap
		verified = false
	}
	return SpeakerContext{
		Source:          strings.TrimSpace(u.Source),
		Ref:             strings.TrimSpace(u.Ref),
		Day:             strings.TrimSpace(u.Day),
		Locator:         strings.TrimSpace(u.Locator),
		SpeakerStatus:   status,
		SpeakerVerified: verified,
		StaleFetchedAt:  u.EffectiveStaleFetchedAt(),
		OriginSpace:     strings.TrimSpace(u.OriginSpace),
		Projects:        mergeUniqueSortedLowerStrings(nil, u.Projects),
		UpdatedAt:       strings.TrimSpace(u.UpdatedAt),
		OwnerLines:      u.OwnerLines,
		OtherLines:      u.OtherLines,
		UnitBody:        body,
	}
}

func selectExistingContext(existing []*Record, unitProjects []string) []existingRecordBrief {
	if len(existing) == 0 {
		return nil
	}
	projSet := make(map[string]bool, len(unitProjects))
	for _, p := range unitProjects {
		projSet[strings.ToLower(strings.TrimSpace(p))] = true
	}
	var prioritized, rest []existingRecordBrief
	for _, r := range existing {
		if r == nil || (r.Status != StatusActive && r.Status != StatusTentativeUnverified) {
			continue
		}
		brief := existingRecordBrief{
			ID:            r.ID,
			Layer:         r.Layer,
			Domain:        r.Domain,
			Topic:         r.Topic,
			Projects:      r.Projects,
			StanceSummary: r.StanceSummary,
			Status:        r.Status,
		}
		matched := false
		for _, p := range r.Projects {
			if projSet[strings.ToLower(p)] {
				matched = true
				break
			}
		}
		if matched {
			prioritized = append(prioritized, brief)
		} else {
			rest = append(rest, brief)
		}
	}
	out := append(prioritized, rest...)
	if len(out) > maxExistingContext {
		out = out[:maxExistingContext]
	}
	return out
}

func parseExtractOutput(raw string) (extractOutputPayload, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return extractOutputPayload{}, errors.New("empty model response")
	}
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
		if idx := strings.LastIndex(s, "```"); idx >= 0 {
			s = s[:idx]
		}
		s = strings.TrimSpace(s)
	}
	if !strings.HasPrefix(s, "{") {
		start := strings.IndexByte(s, '{')
		end := strings.LastIndexByte(s, '}')
		if start >= 0 && end > start {
			s = s[start : end+1]
		}
	}
	var out extractOutputPayload
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return extractOutputPayload{}, err
	}
	return out, nil
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes])
}

// RunOptions controls batch extraction into a stance.State.
type RunOptions struct {
	Day           string // optional YYYY-MM-DD recorded in State.LastRun
	SkipProcessed bool
	DryRun        bool
	MaxUnits      int // optional cap on attempted units per run (0: unlimited)
	Gate          *history.ModelGate
	MemoryGuard   *history.MemoryGuard
	YieldFunc     func() bool
	Logf          func(string, ...any)
}

// BatchReport summarizes an incremental or backfill batch extraction run.
type BatchReport struct {
	Scanned             int                  `json:"scanned"`
	SkippedMetadataOnly int                  `json:"skipped_metadata_only"`
	SkippedProcessed    int                  `json:"skipped_processed"`
	Attempted           int                  `json:"attempted"`
	Extracted           int                  `json:"extracted"`
	Inserted            int                  `json:"inserted"`
	Updated             int                  `json:"updated"`
	Superseded          int                  `json:"superseded"`
	Unchanged           int                  `json:"unchanged"`
	Rejected            int                  `json:"rejected"`
	RejectBreakdown     map[RejectReason]int `json:"reject_breakdown,omitempty"`
	Errors              int                  `json:"errors"`
	Yielded             bool                 `json:"yielded,omitempty"`
	YieldReason         string               `json:"yield_reason,omitempty"`
	PeakMemoryMiB       int64                `json:"peak_memory_mib,omitempty"`
	InTokens            int                  `json:"in_tokens,omitempty"`
	OutTokens           int                  `json:"out_tokens,omitempty"`
	StateDirty          bool                 `json:"state_dirty"`
}

type stagedUnitResult struct {
	Ref     string
	FP      string
	Records []Record
}

// ApplyUnits runs ExtractUnit over units sequentially against an in-memory st
// (used by unit tests or callers managing their own locking) and upserts verified
// records into st.
func ApplyUnits(ctx context.Context, st *State, m model.Model, rt *model.Route, units []Unit, opts RunOptions) (BatchReport, error) {
	if st == nil {
		return BatchReport{}, errors.New("stance state is nil")
	}
	if st.ProcessedRefs == nil {
		st.ProcessedRefs = make(map[string]string)
	}
	staged, rep, err := extractBatchUnlocked(ctx, st, m, rt, units, opts)
	if !opts.DryRun && len(staged) > 0 {
		applyStagedResults(st, staged, &rep, opts.Logf)
	}
	return rep, err
}

// ApplyUnitsLocked runs all slow model extraction calls OUTSIDE the cross-process
// file lock, then acquires <dir>/stances-state.lock to reload the latest on-disk
// State, merge all extracted records and ProcessedRefs idempotently, and save
// atomically. This prevents lost updates when daemon daily passes and CLI
// stance-backfill run concurrently.
func ApplyUnitsLocked(ctx context.Context, dir string, m model.Model, rt *model.Route, units []Unit, opts RunOptions) (BatchReport, *State, error) {
	if rt == nil {
		return BatchReport{}, nil, ErrNoAllowedModel
	}
	cleanRoute, err := SanitizeNoGPTRoute(rt)
	if err != nil {
		return BatchReport{}, nil, err
	}
	snapshot, err := Load(dir)
	if err != nil {
		return BatchReport{}, nil, err
	}
	staged, rep, extractErr := extractBatchUnlocked(ctx, snapshot, m, cleanRoute, units, opts)
	shouldRecordRun := !opts.DryRun && (len(staged) > 0 || rep.Yielded || rep.Scanned > 0)
	if !shouldRecordRun {
		return rep, snapshot, extractErr
	}
	var finalState *State
	lockErr := WithLock(dir, func(fresh *State) (bool, error) {
		applyStagedResults(fresh, staged, &rep, opts.Logf)
		if rep.StateDirty || rep.Yielded {
			fresh.LastRun = &RunSummary{
				Day:                 strings.TrimSpace(opts.Day),
				At:                  time.Now().UTC().Format(time.RFC3339),
				Scanned:             rep.Scanned,
				Attempted:           rep.Attempted,
				Extracted:           rep.Extracted,
				Inserted:            rep.Inserted,
				Updated:             rep.Updated,
				Superseded:          rep.Superseded,
				Rejected:            rep.Rejected,
				SkippedMetadataOnly: rep.SkippedMetadataOnly,
				Yielded:             rep.Yielded,
				YieldReason:         rep.YieldReason,
				InTokens:            rep.InTokens,
				OutTokens:           rep.OutTokens,
			}
			rep.StateDirty = true
		}
		finalState = fresh
		return rep.StateDirty, nil
	})
	if lockErr != nil {
		if extractErr == nil {
			extractErr = lockErr
		}
		return rep, snapshot, extractErr
	}
	return rep, finalState, extractErr
}

func extractBatchUnlocked(ctx context.Context, snap *State, m model.Model, rt *model.Route, units []Unit, opts RunOptions) ([]stagedUnitResult, BatchReport, error) {
	var rep BatchReport
	if rt == nil {
		return nil, rep, ErrNoAllowedModel
	}
	cleanRoute, err := SanitizeNoGPTRoute(rt)
	if err != nil {
		return nil, rep, err
	}

	// Keep an in-batch working copy of active records so multi-unit batches can
	// see earlier records from the same batch without mutating snap before commit.
	batchActive := snap.ActiveRecords()
	batchProcessed := make(map[string]string, len(snap.ProcessedRefs))
	for k, v := range snap.ProcessedRefs {
		batchProcessed[k] = v
	}

	var staged []stagedUnitResult
	for _, u := range units {
		if ctx.Err() != nil {
			return staged, rep, ctx.Err()
		}
		if opts.YieldFunc != nil && opts.YieldFunc() {
			rep.Yielded = true
			rep.YieldReason = "yield_signal"
			break
		}
		if opts.MemoryGuard != nil {
			shouldYield, miB := opts.MemoryGuard.ShouldYield()
			if miB > rep.PeakMemoryMiB {
				rep.PeakMemoryMiB = miB
			}
			if shouldYield {
				rep.Yielded = true
				rep.YieldReason = fmt.Sprintf("memory_pressure:%dMiB>%dMiB", miB, opts.MemoryGuard.Threshold())
				break
			}
		}
		if opts.MaxUnits > 0 && rep.Attempted >= opts.MaxUnits {
			rep.Yielded = true
			rep.YieldReason = fmt.Sprintf("unit_cap:%d", opts.MaxUnits)
			break
		}

		rep.Scanned++
		if u.IsMetadataOnly() {
			rep.SkippedMetadataOnly++
			continue
		}
		fp := Fingerprint(u)
		if opts.SkipProcessed && u.Ref != "" && batchProcessed[u.Ref] == fp {
			rep.SkippedProcessed++
			continue
		}

		var release func()
		if opts.Gate != nil {
			rel, gerr := opts.Gate.Acquire(ctx)
			if gerr != nil {
				return staged, rep, gerr
			}
			release = rel
		}

		rep.Attempted++
		res, xerr := ExtractUnit(ctx, m, cleanRoute, u, batchActive)
		if release != nil {
			release()
		}
		if xerr != nil {
			rep.Errors++
			if opts.Logf != nil {
				opts.Logf("enkeep-memory: stance extract ref=%s failed: %v", u.Ref, xerr)
			}
			if errors.Is(xerr, model.ErrUnavailable) || errors.Is(xerr, ErrNoAllowedModel) {
				return staged, rep, xerr
			}
			continue
		}

		rep.InTokens += res.InTokens
		rep.OutTokens += res.OutTokens
		if res.SkippedMetadataOnly {
			rep.SkippedMetadataOnly++
			continue
		}
		for _, rej := range res.Rejected {
			rep.Rejected++
			if rep.RejectBreakdown == nil {
				rep.RejectBreakdown = make(map[RejectReason]int)
			}
			rep.RejectBreakdown[rej.Reason]++
		}
		rep.Extracted += len(res.Records)
		for i := range res.Records {
			cp := res.Records[i].Clone()
			batchActive = append(batchActive, &cp)
		}
		if u.Ref != "" {
			batchProcessed[u.Ref] = fp
		}
		staged = append(staged, stagedUnitResult{
			Ref:     u.Ref,
			FP:      fp,
			Records: res.Records,
		})
	}
	return staged, rep, nil
}

func applyStagedResults(st *State, staged []stagedUnitResult, rep *BatchReport, logf func(string, ...any)) {
	if st.ProcessedRefs == nil {
		st.ProcessedRefs = make(map[string]string)
	}
	for _, item := range staged {
		for _, rec := range item.Records {
			action, uerr := st.Upsert(rec)
			if uerr != nil {
				rep.Errors++
				if logf != nil {
					logf("enkeep-memory: stance upsert id=%s failed: %v", rec.ID, uerr)
				}
				continue
			}
			switch action {
			case "inserted":
				rep.Inserted++
				rep.StateDirty = true
			case "updated":
				rep.Updated++
				rep.StateDirty = true
			case "superseded":
				rep.Superseded++
				rep.StateDirty = true
			case "unchanged":
				rep.Unchanged++
			}
		}
		if item.Ref != "" && st.ProcessedRefs[item.Ref] != item.FP {
			st.ProcessedRefs[item.Ref] = item.FP
			rep.StateDirty = true
		}
	}
}
