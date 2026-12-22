package main

// Generic managed-rulebook batch job queue rooted at <dataDir>/rulebook-jobs/{pending,done,failed}.
//
// An administrator with filesystem access to the extension data directory may drop a JSON job file
// (<= 2 MiB, atomically renamed into pending/ so half-written .tmp files are ignored) to run
// idempotent batch import, upsert, retire, list, or render operations directly through the
// extension's active Hub JSON-RPC connection (assistant.entries.write / assistant.entries.withdraw)
// using the full rulebook curation engine (credential interception, three-tier dedup, hard line/byte
// budget validation, optimistic-lock retry, and cache invalidation).
//
// Every write still enforces Hub server-side authorization: the live assistant.entries.write grant,
// managed-rulebook E8 isolation, and writers.roles. When caller_session is omitted and the target
// rulebook authorizes role "main", the extension resolves the main conversation ID via its granted
// assistant.read RPC (assistant.conversations) and Hub stamps the entry as by="enkeep", trust="agent"
// (never forging owner user_verbatim provenance).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	rulebookJobsDir         = "rulebook-jobs"
	rulebookJobsPending     = "pending"
	rulebookJobsDone        = "done"
	rulebookJobsFailed      = "failed"
	rulebookJobMaxBytes     = 2 << 20 // 2 MiB
	rulebookJobMaxOps       = 500
	rulebookJobMaxImport    = 500
	rulebookJobPollInterval = 5 * time.Second
	rulebookJobOpTimeout    = 2 * time.Minute
)

var safeJobIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,95}$`)

type rulebookJobOp struct {
	Op             string                `json:"op"`
	Rulebook       string                `json:"rulebook,omitempty"`
	CallerSession  string                `json:"caller_session,omitempty"`
	DryRun         bool                  `json:"dry_run,omitempty"`
	SkipLLM        *bool                 `json:"skip_llm,omitempty"`
	Config         *rulebook.Config      `json:"config,omitempty"`
	Items          []rulebook.ImportItem `json:"items,omitempty"`
	Key            string                `json:"key,omitempty"`
	Group          string                `json:"group,omitempty"`
	Text           string                `json:"text,omitempty"`
	CompactText    string                `json:"compact_text,omitempty"`
	Priority       int                   `json:"priority,omitempty"`
	Quote          string                `json:"quote,omitempty"`
	ProvenanceNote string                `json:"provenance_note,omitempty"`
	ExpiresAt      string                `json:"expires_at,omitempty"`
	ReviewBy       string                `json:"review_by,omitempty"`
	UntilCondition string                `json:"until_condition,omitempty"`
	Supersedes     string                `json:"supersedes,omitempty"`
	ReplaceIDs     []string              `json:"replace_ids,omitempty"`
	SupersedeNote  string                `json:"supersede_note,omitempty"`
	ExtID          string                `json:"ext_id,omitempty"`
	IDs            []string              `json:"ids,omitempty"`
	Keys           []string              `json:"keys,omitempty"`
	Reason         string                `json:"reason,omitempty"`
	MarkWrong      bool                  `json:"mark_wrong,omitempty"`
	Status         string                `json:"status,omitempty"`
	Query          string                `json:"query,omitempty"`
	ReviewDue      bool                  `json:"review_due,omitempty"`
	ExpiringDays   int                   `json:"expiring_days,omitempty"`
	IncludeHistory bool                  `json:"include_history,omitempty"`
}

type rulebookJobSpec struct {
	JobID          string                `json:"job_id,omitempty"`
	Rulebook       string                `json:"rulebook,omitempty"`
	CallerSession  string                `json:"caller_session,omitempty"`
	StopOnError    bool                  `json:"stop_on_error,omitempty"`
	Ops            []rulebookJobOp       `json:"ops,omitempty"`
	Op             string                `json:"op,omitempty"`
	DryRun         bool                  `json:"dry_run,omitempty"`
	SkipLLM        *bool                 `json:"skip_llm,omitempty"`
	Config         *rulebook.Config      `json:"config,omitempty"`
	Items          []rulebook.ImportItem `json:"items,omitempty"`
	Key            string                `json:"key,omitempty"`
	Group          string                `json:"group,omitempty"`
	Text           string                `json:"text,omitempty"`
	CompactText    string                `json:"compact_text,omitempty"`
	Priority       int                   `json:"priority,omitempty"`
	Quote          string                `json:"quote,omitempty"`
	ProvenanceNote string                `json:"provenance_note,omitempty"`
	ExpiresAt      string                `json:"expires_at,omitempty"`
	ReviewBy       string                `json:"review_by,omitempty"`
	UntilCondition string                `json:"until_condition,omitempty"`
	Supersedes     string                `json:"supersedes,omitempty"`
	ReplaceIDs     []string              `json:"replace_ids,omitempty"`
	SupersedeNote  string                `json:"supersede_note,omitempty"`
	ExtID          string                `json:"ext_id,omitempty"`
	IDs            []string              `json:"ids,omitempty"`
	Keys           []string              `json:"keys,omitempty"`
	Reason         string                `json:"reason,omitempty"`
	MarkWrong      bool                  `json:"mark_wrong,omitempty"`
	Status         string                `json:"status,omitempty"`
	Query          string                `json:"query,omitempty"`
	ReviewDue      bool                  `json:"review_due,omitempty"`
	ExpiringDays   int                   `json:"expiring_days,omitempty"`
	IncludeHistory bool                  `json:"include_history,omitempty"`
}

func (s rulebookJobSpec) singleOp() rulebookJobOp {
	return rulebookJobOp{
		Op:             s.Op,
		Rulebook:       s.Rulebook,
		CallerSession:  s.CallerSession,
		DryRun:         s.DryRun,
		SkipLLM:        s.SkipLLM,
		Config:         s.Config,
		Items:          s.Items,
		Key:            s.Key,
		Group:          s.Group,
		Text:           s.Text,
		CompactText:    s.CompactText,
		Priority:       s.Priority,
		Quote:          s.Quote,
		ProvenanceNote: s.ProvenanceNote,
		ExpiresAt:      s.ExpiresAt,
		ReviewBy:       s.ReviewBy,
		UntilCondition: s.UntilCondition,
		Supersedes:     s.Supersedes,
		ReplaceIDs:     s.ReplaceIDs,
		SupersedeNote:  s.SupersedeNote,
		ExtID:          s.ExtID,
		IDs:            s.IDs,
		Keys:           s.Keys,
		Reason:         s.Reason,
		MarkWrong:      s.MarkWrong,
		Status:         s.Status,
		Query:          s.Query,
		ReviewDue:      s.ReviewDue,
		ExpiringDays:   s.ExpiringDays,
		IncludeHistory: s.IncludeHistory,
	}
}

type rulebookJobOpResult struct {
	Index    int                    `json:"index"`
	Op       string                 `json:"op"`
	Rulebook string                 `json:"rulebook,omitempty"`
	OK       bool                   `json:"ok"`
	Action   string                 `json:"action,omitempty"`
	Error    string                 `json:"error,omitempty"`
	Import   *rulebook.ImportReport `json:"import,omitempty"`
	Upsert   *rulebook.UpsertResult `json:"upsert,omitempty"`
	Retire   *rulebook.RetireResult `json:"retire,omitempty"`
	List     *rulebook.ListResult   `json:"list,omitempty"`
	Render   *rulebook.RenderResult `json:"render,omitempty"`
}

type rulebookJobResult struct {
	JobID      string                `json:"job_id"`
	SourceFile string                `json:"source_file"`
	Status     string                `json:"status"` // "ok" | "failed"
	StartedAt  string                `json:"started_at"`
	FinishedAt string                `json:"finished_at"`
	Ops        []rulebookJobOpResult `json:"ops,omitempty"`
	Error      string                `json:"error,omitempty"`
}

func (a *app) rulebookJobsRoot() string {
	if a == nil {
		return ""
	}
	base := strings.TrimSpace(a.dataDir)
	if base == "" && a.c != nil && a.c.St != nil {
		base = strings.TrimSpace(a.c.St.Dir)
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, rulebookJobsDir)
}

// startRulebookJobWorker launches the lightweight polling goroutine for dataDir/rulebook-jobs/pending/.
// It waits briefly after startup so extension initialize finishes before issuing any Hub RPCs, then
// polls every rulebookJobPollInterval (5s) until ctx is canceled or Close() is called.
func (a *app) startRulebookJobWorker(ctx context.Context) {
	if a == nil || a.readOnly || a.member {
		return
	}
	root := a.rulebookJobsRoot()
	if root == "" {
		return
	}
	a.rbJobsMu.Lock()
	a.rbJobsCtx = ctx
	if a.rbJobsClosed || a.rbJobsCancel != nil || a.isDraining() {
		a.rbJobsMu.Unlock()
		return
	}
	wctx, cancel := context.WithCancel(ctx)
	a.rbJobsGen++
	myGen := a.rbJobsGen
	a.rbJobsCancel = cancel
	interval := a.rbJobsInterval
	if interval <= 0 {
		interval = rulebookJobPollInterval
	}
	a.rbJobsWG.Add(1)
	a.drain.activeRBJobs.Add(1)
	a.rbJobsMu.Unlock()

	go func() {
		defer func() {
			cancel()
			a.rbJobsMu.Lock()
			if a.rbJobsGen == myGen {
				a.rbJobsCancel = nil
			}
			a.rbJobsMu.Unlock()
			a.drain.activeRBJobs.Add(-1)
			a.rbJobsWG.Done()
		}()
		initDelay := min(interval, time.Second)
		timer := time.NewTimer(initDelay)
		select {
		case <-wctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		a.processRulebookJobsOnce(wctx)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-wctx.Done():
				return
			case <-ticker.C:
				a.processRulebookJobsOnce(wctx)
			}
		}
	}()
}

// processRulebookJobsOnce performs a single lightweight scan of rulebook-jobs/pending/ and executes any
// eligible .json job files in sorted filename order.
func (a *app) processRulebookJobsOnce(ctx context.Context) int {
	if a == nil || a.readOnly || ctx.Err() != nil {
		return 0
	}
	root := a.rulebookJobsRoot()
	if root == "" {
		return 0
	}
	pendingDir := filepath.Join(root, rulebookJobsPending)
	entries, err := os.ReadDir(pendingDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			a.logf("enkeep-memory: rulebook-jobs read pending dir: %v", err)
		}
		return 0
	}
	var names []string
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !isEligibleRulebookJobFile(name) {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return 0
	}
	sort.Strings(names)

	a.rbJobsExecMu.Lock()
	defer a.rbJobsExecMu.Unlock()

	processed := 0
	for _, name := range names {
		if ctx.Err() != nil {
			break
		}
		if a.executeRulebookJobFile(ctx, root, name) {
			processed++
		}
	}
	return processed
}

func isEligibleRulebookJobFile(name string) bool {
	if name == "" || filepath.Base(name) != name {
		return false
	}
	if strings.HasPrefix(name, ".") {
		return false
	}
	low := strings.ToLower(name)
	if strings.HasPrefix(low, ".tmp") || strings.HasSuffix(low, ".tmp") {
		return false
	}
	return strings.HasSuffix(low, ".json")
}

func sanitizeJobID(raw, fallbackFile string) string {
	raw = strings.TrimSpace(raw)
	if safeJobIDPattern.MatchString(raw) {
		return raw
	}
	stem := strings.TrimSuffix(filepath.Base(fallbackFile), filepath.Ext(fallbackFile))
	var b strings.Builder
	for _, r := range stem {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 96 {
			break
		}
	}
	cleaned := strings.TrimLeft(b.String(), "._-")
	if !safeJobIDPattern.MatchString(cleaned) {
		return "job"
	}
	return cleaned
}

func (a *app) executeRulebookJobFile(ctx context.Context, root, name string) bool {
	pendingPath := filepath.Join(root, rulebookJobsPending, name)
	fi, err := os.Lstat(pendingPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		a.logf("enkeep-memory: rulebook-jobs stat %s: %v", name, err)
		return false
	}

	started := time.Now().UTC()
	res := rulebookJobResult{
		JobID:      sanitizeJobID("", name),
		SourceFile: name,
		Status:     "failed",
		StartedAt:  started.Format(time.RFC3339),
	}

	finalize := func() bool {
		res.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		destSub := rulebookJobsDone
		if res.Status != "ok" {
			destSub = rulebookJobsFailed
		}
		destDir := filepath.Join(root, destSub)
		if mkErr := os.MkdirAll(destDir, 0o700); mkErr != nil {
			a.logf("enkeep-memory: rulebook-jobs mkdir %s: %v", destSub, mkErr)
			return false
		}
		payload, mErr := json.MarshalIndent(res, "", "  ")
		if mErr != nil {
			a.logf("enkeep-memory: rulebook-jobs marshal result for %s: %v", name, mErr)
			return false
		}
		payload = append(payload, '\n')
		resultPath := filepath.Join(destDir, res.JobID+".result.json")
		if wErr := writeFileAtomicMode(resultPath, payload, 0o600); wErr != nil {
			a.logf("enkeep-memory: rulebook-jobs write result %s: %v", resultPath, wErr)
			return false
		}
		archivedPath := filepath.Join(destDir, name)
		if rErr := os.Rename(pendingPath, archivedPath); rErr != nil {
			a.logf("enkeep-memory: rulebook-jobs archive %s -> %s: %v", pendingPath, archivedPath, rErr)
			return false
		}
		a.logf("enkeep-memory: rulebook-job %s (%s) finished with status=%s ops=%d", res.JobID, name, res.Status, len(res.Ops))
		return true
	}

	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		res.Error = "job entry must be a regular file (symlinks and special files are rejected)"
		return finalize()
	}
	if fi.Size() > rulebookJobMaxBytes {
		res.Error = fmt.Sprintf("job file size %d exceeds %d byte limit", fi.Size(), rulebookJobMaxBytes)
		return finalize()
	}
	raw, readErr := readRegularFileBounded(pendingPath, rulebookJobMaxBytes)
	if readErr != nil {
		res.Error = readErr.Error()
		return finalize()
	}
	var spec rulebookJobSpec
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		res.Error = fmt.Sprintf("decode job JSON: %v", err)
		return finalize()
	}
	res.JobID = sanitizeJobID(spec.JobID, name)

	ops, err := expandRulebookJobOps(spec)
	if err != nil {
		res.Error = err.Error()
		return finalize()
	}

	jobCtx, cancel := context.WithTimeout(ctx, rulebookJobOpTimeout)
	defer cancel()

	svc := a.rulebookService()
	var cachedMainSession string
	allOK := true
	anyWrite := false
	res.Ops = make([]rulebookJobOpResult, 0, len(ops))
	for i, op := range ops {
		opRes, wrote := a.runRulebookJobOp(jobCtx, svc, i, op, &cachedMainSession)
		if wrote {
			anyWrite = true
		}
		res.Ops = append(res.Ops, opRes)
		if !opRes.OK {
			allOK = false
			if spec.StopOnError {
				break
			}
		}
	}
	if allOK {
		res.Status = "ok"
	} else if res.Error == "" {
		failedCount := 0
		for _, op := range res.Ops {
			if !op.OK {
				failedCount++
			}
		}
		res.Error = fmt.Sprintf("%d of %d operation(s) failed", failedCount, len(res.Ops))
	}
	if anyWrite && a.hub != nil {
		_ = a.hub.Invalidate("enkeep-memory")
		_ = a.hub.Invalidate("enkeep-memory-today")
	}
	return finalize()
}

func readRegularFileBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open job file: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat job file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("job file is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read job file: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("job file exceeds %d byte limit", limit)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("job file is empty")
	}
	return data, nil
}

func expandRulebookJobOps(spec rulebookJobSpec) ([]rulebookJobOp, error) {
	if len(spec.Ops) == 0 {
		if strings.TrimSpace(spec.Op) == "" {
			return nil, errors.New("job requires op or non-empty ops[]")
		}
		return []rulebookJobOp{spec.singleOp()}, nil
	}
	if strings.TrimSpace(spec.Op) != "" {
		return nil, errors.New("job cannot specify both top-level op and ops[]")
	}
	if len(spec.Ops) > rulebookJobMaxOps {
		return nil, fmt.Errorf("job has %d ops (maximum %d)", len(spec.Ops), rulebookJobMaxOps)
	}
	ops := make([]rulebookJobOp, len(spec.Ops))
	for i, op := range spec.Ops {
		if strings.TrimSpace(op.Rulebook) == "" {
			op.Rulebook = spec.Rulebook
		}
		if strings.TrimSpace(op.CallerSession) == "" {
			op.CallerSession = spec.CallerSession
		}
		ops[i] = op
	}
	return ops, nil
}

func (a *app) runRulebookJobOp(ctx context.Context, svc *rulebook.Service, idx int, op rulebookJobOp, cachedMain *string) (rulebookJobOpResult, bool) {
	kind := strings.ToLower(strings.TrimSpace(op.Op))
	slug := strings.TrimSpace(op.Rulebook)
	out := rulebookJobOpResult{
		Index:    idx,
		Op:       kind,
		Rulebook: slug,
	}
	if !rulebook.ValidSlug(slug) {
		out.Error = fmt.Sprintf("invalid rulebook slug %q", op.Rulebook)
		return out, false
	}

	resolveSession := func() (string, error) {
		if s := strings.TrimSpace(op.CallerSession); s != "" {
			return s, nil
		}
		return a.resolveRulebookJobCallerSession(ctx, svc, slug, cachedMain)
	}

	switch kind {
	case "import":
		if len(op.Items) == 0 {
			out.Error = "import op requires at least one item"
			return out, false
		}
		if len(op.Items) > rulebookJobMaxImport {
			out.Error = fmt.Sprintf("import op has %d items (maximum %d)", len(op.Items), rulebookJobMaxImport)
			return out, false
		}
		skipLLM := true
		if op.SkipLLM != nil {
			skipLLM = *op.SkipLLM
		}
		var callerSession string
		if !op.DryRun {
			var err error
			callerSession, err = resolveSession()
			if err != nil {
				out.Error = formatRulebookErr(err).Error()
				return out, false
			}
		}
		spec := rulebook.ImportSpec{
			Rulebook: slug,
			Config:   op.Config,
			Items:    op.Items,
		}
		report, err := svc.Import(ctx, spec, rulebook.ImportOptions{
			Rulebook:      slug,
			DryRun:        op.DryRun,
			SkipLLM:       skipLLM,
			CallerSession: callerSession,
		})
		if report != nil {
			out.Import = report
		}
		if !op.DryRun {
			a.invalidateRulebookCache(slug)
		}
		if err != nil {
			out.Error = formatRulebookErr(err).Error()
			return out, !op.DryRun
		}
		if report != nil && report.Failed > 0 {
			out.Error = fmt.Sprintf("import completed with %d failed item(s)", report.Failed)
			return out, !op.DryRun
		}
		out.OK = true
		if op.DryRun {
			out.Action = rulebook.ActionDryRun
		} else {
			out.Action = "imported"
		}
		return out, !op.DryRun

	case "upsert":
		skipLLM := true
		if op.SkipLLM != nil {
			skipLLM = *op.SkipLLM
		}
		var callerSession string
		if !op.DryRun {
			var err error
			callerSession, err = resolveSession()
			if err != nil {
				out.Error = formatRulebookErr(err).Error()
				return out, false
			}
		}
		res, err := svc.Upsert(ctx, rulebook.UpsertRequest{
			Rulebook:       slug,
			Key:            strings.TrimSpace(op.Key),
			Group:          strings.TrimSpace(op.Group),
			Text:           strings.TrimSpace(op.Text),
			CompactText:    strings.TrimSpace(op.CompactText),
			Priority:       op.Priority,
			Quote:          strings.TrimSpace(op.Quote),
			ProvenanceNote: strings.TrimSpace(op.ProvenanceNote),
			ExpiresAt:      strings.TrimSpace(op.ExpiresAt),
			ReviewBy:       strings.TrimSpace(op.ReviewBy),
			UntilCondition: strings.TrimSpace(op.UntilCondition),
			Supersedes:     strings.TrimSpace(op.Supersedes),
			ReplaceIDs:     op.ReplaceIDs,
			SupersedeNote:  strings.TrimSpace(op.SupersedeNote),
			ExtID:          strings.TrimSpace(op.ExtID),
			DryRun:         op.DryRun,
			SkipLLM:        skipLLM,
			CallerSession:  callerSession,
		})
		if res.Action != "" || res.Budget.MaxLines > 0 {
			cp := res
			out.Upsert = &cp
			out.Action = res.Action
		}
		if !op.DryRun && err == nil {
			a.invalidateRulebookCache(slug)
		}
		if err != nil {
			out.Error = formatRulebookErr(err).Error()
			return out, false
		}
		out.OK = true
		return out, !op.DryRun && res.Action != rulebook.ActionNoop

	case "retire":
		var callerSession string
		if !op.DryRun {
			var err error
			callerSession, err = resolveSession()
			if err != nil {
				out.Error = formatRulebookErr(err).Error()
				return out, false
			}
		}
		res, err := svc.Retire(ctx, rulebook.RetireRequest{
			Rulebook:      slug,
			IDs:           op.IDs,
			Keys:          op.Keys,
			Reason:        strings.TrimSpace(op.Reason),
			MarkWrong:     op.MarkWrong,
			DryRun:        op.DryRun,
			CallerSession: callerSession,
		})
		if !op.DryRun && err == nil {
			a.invalidateRulebookCache(slug)
		}
		if err != nil {
			out.Error = formatRulebookErr(err).Error()
			return out, false
		}
		cp := res
		out.Retire = &cp
		out.OK = true
		if op.DryRun {
			out.Action = rulebook.ActionDryRun
		} else {
			out.Action = res.Status
		}
		return out, !op.DryRun && len(res.Retired) > 0

	case "list":
		res, err := svc.List(ctx, rulebook.ListOptions{
			Rulebook:      slug,
			Status:        strings.TrimSpace(op.Status),
			Group:         strings.TrimSpace(op.Group),
			Query:         strings.TrimSpace(op.Query),
			ReviewDueOnly: op.ReviewDue,
			ExpiringDays:  op.ExpiringDays,
			BypassCache:   true,
		})
		if err != nil {
			out.Error = formatRulebookErr(err).Error()
			return out, false
		}
		cp := res
		out.List = &cp
		out.OK = true
		out.Action = "listed"
		return out, false

	case "render":
		a.invalidateRulebookCache(slug)
		res, err := svc.Render(ctx, slug, op.IncludeHistory)
		if err != nil {
			out.Error = formatRulebookErr(err).Error()
			return out, false
		}
		cp := res
		out.Render = &cp
		out.OK = true
		out.Action = "rendered"
		return out, false

	default:
		out.Error = fmt.Sprintf("unsupported op %q (must be import, upsert, retire, list, or render)", op.Op)
		return out, false
	}
}

func (a *app) resolveRulebookJobCallerSession(ctx context.Context, svc *rulebook.Service, slug string, cachedMain *string) (string, error) {
	rbs, err := svc.ListRulebooks(ctx)
	if err != nil {
		return "", err
	}
	var cfg *rulebook.Config
	for i := range rbs {
		if strings.TrimSpace(rbs[i].Slug) == slug {
			cp := rbs[i]
			cfg = &cp
			break
		}
	}
	if cfg == nil {
		return "", fmt.Errorf("%w: %q", rulebook.ErrRulebookNotFound, slug)
	}
	if !slices.Contains(cfg.Writers.Roles, "main") {
		return "", fmt.Errorf("rulebook %q does not authorize \"main\" in writers.roles; specify caller_session explicitly", slug)
	}
	if cachedMain != nil && strings.TrimSpace(*cachedMain) != "" {
		return strings.TrimSpace(*cachedMain), nil
	}
	session, err := a.resolveMainSession(ctx)
	if err != nil {
		return "", err
	}
	if cachedMain != nil {
		*cachedMain = session
	}
	return session, nil
}

func (a *app) resolveMainSession(ctx context.Context) (string, error) {
	if a.mainSessionResolver != nil {
		return a.mainSessionResolver(ctx)
	}
	if a.hub == nil {
		return "", rulebook.ErrClientUnavailable
	}
	p := wire.AssistantConversationsParams{
		Since: "1970-01-01T00:00:00Z",
		Limit: 200,
	}
	for page := 0; page < 25; page++ {
		var r wire.AssistantConversationsResult
		if err := a.hub.Call(ctx, "assistant.conversations", p, &r); err != nil {
			return "", fmt.Errorf("resolve main conversation via assistant.conversations: %w", err)
		}
		for _, c := range r.Items {
			if c.Main && strings.TrimSpace(c.ID) != "" {
				return strings.TrimSpace(c.ID), nil
			}
		}
		if r.NextOffset == nil || *r.NextOffset <= p.Offset {
			break
		}
		p.Offset = *r.NextOffset
	}
	return "", errors.New("main conversation not found via assistant.conversations")
}

func writeFileAtomicMode(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".rbjob-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
