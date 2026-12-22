package curate

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/analogy"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// stanceV2HookState holds test-only hooks for deterministic RSS guard,
// wall-clock budget, and unit-cap testing on the isolated stance-v2 post-daily pass.
type stanceV2HookState struct {
	mu                      sync.Mutex
	memSampler              history.MemorySampler
	maxUnitsOverride        int
	wallClockBudgetOverride time.Duration
}

func (c *Curator) dailyStanceV2MaxUnits() int {
	if c == nil {
		return stancev2.DefaultDailyMaxUnits
	}
	c.stanceV2Hook.mu.Lock()
	maxUnits := c.stanceV2Hook.maxUnitsOverride
	c.stanceV2Hook.mu.Unlock()
	if maxUnits <= 0 {
		return stancev2.DefaultDailyMaxUnits
	}
	return maxUnits
}

func (c *Curator) dailyStanceV2WallClockBudget() time.Duration {
	if c == nil {
		return time.Duration(stancev2.DefaultDailyWallClockBudget) * time.Second
	}
	c.stanceV2Hook.mu.Lock()
	b := c.stanceV2Hook.wallClockBudgetOverride
	c.stanceV2Hook.mu.Unlock()
	if b > 0 {
		return b
	}
	return time.Duration(stancev2.DefaultDailyWallClockBudget) * time.Second
}

// buildStanceV2UnitsFromAdmitted uses a strict TWO-PASS construction:
//   - Pass 1: scans admitted units using lightweight counters only (zero body
//     or line string allocations) and selects only the top maxUnits candidates.
//   - Pass 2: builds stancev2.Unit ONLY for those top-N winners, immediately
//     windowing structured BodyLines to DefaultMaxBodyRunes and avoiding
//     duplicate Body / OwnerLines / OtherLines copies across Stages 3–5.
//
// Privacy defense in depth: enforces d.Shown + triage.PrivateLine on
// every line, Title, OriginSpace, and Projects before any unit leaves Stage 2.
func buildStanceV2UnitsFromAdmitted(
	day string,
	admitted []triage.Decision,
	byRef map[string]*Unit,
	maxUnits int,
	private []string,
) []stancev2.Unit {
	if len(admitted) == 0 || len(byRef) == 0 {
		return nil
	}

	type pass1Cand struct {
		dec             triage.Decision
		unit            *Unit
		ref             string
		sourceCode      string
		unitKind        string
		memberCount     int
		selfLines       int
		totalLines      int
		reportedLines   int
		speakerStatus   string
		speakerVerified bool
		score           int
		origIdx         int
	}

	// Pass 1: zero-copy lightweight scoring over all admitted units.
	scored := make([]pass1Cand, 0, len(admitted))
	for idx, d := range admitted {
		if d.Action != triage.Include && d.Action != triage.Window {
			continue
		}
		u := byRef[d.Chat]
		if u == nil {
			continue
		}
		ref := strings.TrimSpace(u.Ref)
		if ref == "" {
			continue
		}
		meta := u.Meta
		var selfLines, totalLines, reportedLines, cueHits int
		for _, ln := range u.Lines {
			if !d.Shown[ln.N] {
				continue
			}
			if triage.PrivateLine(ln.Body, private) {
				continue
			}
			if strings.TrimSpace(ln.Body) == "" {
				continue
			}
			totalLines++
			isOwnerLine, _ := classifyLineSpeaker(u, ln.N, &reportedLines)
			if isOwnerLine {
				selfLines++
				if cueHits < 5 && stancev2.HasAnchorCue(ln.Body) {
					cueHits++
				}
			}
		}
		if totalLines == 0 {
			continue
		}

		isRec := strings.HasPrefix(ref, "recordings/") || strings.EqualFold(meta.Kind, "recording")
		speakerStatus, speakerVerified := resolveSpeakerProvenance(u, isRec, selfLines, totalLines, reportedLines)

		sourceCode := strings.TrimSpace(meta.Code)
		if sourceCode == "" {
			sourceCode = sourceCodeForRef(ref, meta.Kind)
		}
		unitKind := unitKindForStanceV2(ref, meta.Kind)
		memberCount := len(meta.People)
		if len(meta.Attendees) > memberCount {
			memberCount = len(meta.Attendees)
		}

		sc := stancev2.ScoreUnitMeta(stancev2.UnitScoreMeta{
			Ref:             ref,
			Source:          sourceCode,
			UnitKind:        unitKind,
			MemberCount:     memberCount,
			OwnerLineCount:  selfLines,
			TotalLineCount:  totalLines,
			SpeakerStatus:   speakerStatus,
			SpeakerVerified: speakerVerified,
			AnchorCueHits:   cueHits,
		})
		scored = append(scored, pass1Cand{
			dec:             d,
			unit:            u,
			ref:             ref,
			sourceCode:      sourceCode,
			unitKind:        unitKind,
			memberCount:     memberCount,
			selfLines:       selfLines,
			totalLines:      totalLines,
			reportedLines:   reportedLines,
			speakerStatus:   speakerStatus,
			speakerVerified: speakerVerified,
			score:           sc,
			origIdx:         idx,
		})
	}
	if len(scored) == 0 {
		return nil
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		if scored[i].selfLines != scored[j].selfLines {
			return scored[i].selfLines > scored[j].selfLines
		}
		if scored[i].ref != scored[j].ref {
			return scored[i].ref < scored[j].ref
		}
		return scored[i].origIdx < scored[j].origIdx
	})
	limit := len(scored)
	if maxUnits > 0 && limit > maxUnits {
		limit = maxUnits
	}
	winners := scored[:limit]

	// Pass 2: materialize ONLY the top-N winners, immediately windowing BodyLines
	// to DefaultMaxBodyRunes and storing a single representation (BodyLines only;
	// Body/OwnerLines/OtherLines are derived on demand in Stage 6) so heap usage
	// across Stages 3–5 stays strictly bounded by maxUnits * DefaultMaxBodyRunes.
	out := make([]stancev2.Unit, 0, len(winners))
	for _, w := range winners {
		u := w.unit
		d := w.dec
		meta := u.Meta

		rawLines := make([]stancev2.UnitLine, 0, w.totalLines)
		hasSpeakerTags := len(u.Who) > 0
		var dummyReported int
		for _, ln := range u.Lines {
			if !d.Shown[ln.N] {
				continue
			}
			if triage.PrivateLine(ln.Body, private) {
				continue
			}
			txt := strings.TrimSpace(ln.Body)
			if txt == "" {
				continue
			}
			isOwner, isOther := classifyLineSpeaker(u, ln.N, &dummyReported)
			rawLines = append(rawLines, stancev2.UnitLine{
				N:       ln.N,
				Time:    ln.Time,
				Speaker: ln.Speaker,
				Body:    txt,
				IsOwner: isOwner,
				IsOther: isOther,
			})
		}
		winLines, _ := stancev2.WindowUnitLines(rawLines, hasSpeakerTags, stancev2.DefaultMaxBodyRunes)
		if len(winLines) == 0 {
			continue
		}
		// Clone only the surviving windowed lines so upstream Stage 2 backing buffers
		// can be reclaimed immediately once Stage 2 finishes.
		clonedLines := make([]stancev2.UnitLine, len(winLines))
		for i, wl := range winLines {
			clonedLines[i] = stancev2.UnitLine{
				N:       wl.N,
				Time:    strings.Clone(wl.Time),
				Speaker: strings.Clone(wl.Speaker),
				Body:    strings.Clone(wl.Body),
				IsOwner: wl.IsOwner,
				IsOther: wl.IsOther,
			}
		}

		uDay := strings.TrimSpace(u.Day)
		if uDay == "" {
			uDay = day
		}
		title := strings.TrimSpace(meta.Title)
		if title == "" {
			title = strings.TrimSpace(meta.Name)
		}
		if len(private) > 0 && triage.PrivateLine(title, private) {
			title = ""
		}

		originSpace := strings.TrimSpace(meta.Space)
		if len(private) > 0 && originSpace != "" && triage.PrivateLine(originSpace, private) {
			originSpace = ""
		}

		var projects []string
		if len(meta.Projects) > 0 {
			projects = make([]string, 0, len(meta.Projects))
			for _, p := range meta.Projects {
				if len(private) > 0 && triage.PrivateLine(p, private) {
					continue
				}
				if tp := strings.TrimSpace(p); tp != "" {
					projects = append(projects, strings.Clone(tp))
				}
			}
		}

		// Retain only the slim Contract 1 completeness-envelope fields.
		metaSlim := &kbsrc.Meta{
			Kind:                strings.Clone(meta.Kind),
			BodyState:           strings.Clone(meta.BodyState),
			BodyBytes:           meta.BodyBytes,
			BodyFetchedAt:       strings.Clone(meta.BodyFetchedAt),
			BodySourceUpdatedAt: strings.Clone(meta.BodySourceUpdatedAt),
			ModifiedAt:          strings.Clone(meta.ModifiedAt),
		}

		out = append(out, stancev2.Unit{
			Source:           strings.Clone(w.sourceCode),
			Ref:              strings.Clone(w.ref),
			Day:              strings.Clone(uDay),
			Title:            strings.Clone(title),
			UnitKind:         w.unitKind,
			MemberCount:      w.memberCount,
			OwnerLineCount:   w.selfLines,
			TotalLineCount:   w.totalLines,
			BodyLines:        clonedLines,
			HasSummaryOrBody: len(clonedLines) > 0,
			Meta:             metaSlim,
			SpeakerStatus:    w.speakerStatus,
			SpeakerVerified:  w.speakerVerified,
			StaleFetchedAt:   strings.Clone(strings.TrimSpace(u.StaleFetchedAt)),
			OriginSpace:      strings.Clone(originSpace),
			Projects:         projects,
		})
	}
	return out
}

func classifyLineSpeaker(u *Unit, lineN int, reportedLines *int) (isOwnerLine, isExplicitOther bool) {
	who := ""
	if u.Who != nil {
		who = strings.TrimSpace(u.Who[lineN])
	}
	auth := entry.SpeakerAuthority("")
	if u.WhoAuthority != nil {
		auth = u.WhoAuthority[lineN]
	}
	if who == entry.WhoSelf {
		if auth == entry.AuthReportedByOther {
			*reportedLines++
			return false, true
		}
		if auth != entry.AuthAIInferred && auth != entry.AuthAutomatedDispatch {
			return true, false
		}
		return false, false
	}
	if auth == entry.AuthReportedByOther {
		*reportedLines++
		return false, true
	}
	if who != "" {
		return false, true
	}
	return false, false
}

func resolveSpeakerProvenance(u *Unit, isRec bool, selfLines, totalLines, reportedLines int) (string, bool) {
	if u.SelfOff != "" {
		return stancev2.AuthUnverifiedRecap, false
	}
	if selfLines > 0 {
		return stancev2.AuthVerifiedSelf, true
	}
	if reportedLines > 0 {
		return stancev2.AuthReported, false
	}
	if !isRec && totalLines > 0 && u.OwnerRecently && len(u.Who) == 0 {
		return stancev2.AuthUnverifiedRecap, false
	}
	return stancev2.AuthUnverifiedRecap, false
}

func unitKindForStanceV2(ref, metaKind string) string {
	switch {
	case strings.HasPrefix(ref, "recordings/"), strings.EqualFold(metaKind, "recording"):
		return "recording"
	case strings.HasPrefix(ref, "docs/"), strings.EqualFold(metaKind, "doc"), strings.EqualFold(metaKind, "document"):
		return "doc"
	case strings.HasPrefix(ref, "spaces/"), strings.EqualFold(metaKind, "space"):
		return "space_note"
	case strings.HasPrefix(ref, "mail/"), strings.EqualFold(metaKind, "mail"):
		return "mail"
	case strings.EqualFold(metaKind, "dm"):
		return "dm"
	default:
		return "group"
	}
}

// runDailyStanceV2PostPassUnlocked handles the Stage 6 post-commit stance-v2
// shadow pass outside c.St.Lock(), resolving its own directory/config/route
// independently of legacy stance_layer so daily.go carries only a single-line call.
func (c *Curator) runDailyStanceV2PostPassUnlocked(
	ctx context.Context,
	day, mode string,
	units []stancev2.Unit,
) {
	if c == nil || c.St == nil || len(units) == 0 {
		return
	}
	dir := strings.TrimSpace(c.St.Dir)
	if dir == "" {
		return
	}
	cfg := c.Config()
	rt, routeErr := c.resolveStanceRoute()
	if routeErr != nil {
		c.logf("daily %s stance_v2 pass skipped (mode=%s): %v", day, mode, routeErr)
		if rel, lerr := stancev2.AcquireFileLock(dir); lerr == nil {
			metric := stancev2.DailyMetric{
				Day:        day,
				RecordedAt: c.now().UTC().Format(time.RFC3339),
				Mode:       mode,
				Errors:     1,
			}
			// Only count ForbiddenGPTBlocked when the route error is
			// specifically ErrNoAllowedModel (non-GPT filter / empty allowed chain).
			if errors.Is(routeErr, stance.ErrNoAllowedModel) {
				metric.ForbiddenGPTBlocked = 1
			}
			_ = stancev2.AppendDailyMetricLocked(dir, metric)
			rel()
		}
		// Deterministic analogy lifecycle reconciliation requires zero model calls.
		retFrames, retRulers := c.reconcileAnalogyLifecycleUnlocked(day, dir, mode)
		if retFrames > 0 || retRulers > 0 {
			c.logf("daily %s analogy lifecycle reconcile (mode=%s): frames_retired=%d rulers_retired=%d",
				day, mode, retFrames, retRulers)
		}
		return
	}
	start := c.now()
	rep, err := c.runDailyStanceV2PassUnlocked(ctx, day, dir, mode, units, c.Model, rt, cfg)
	if err != nil {
		c.logf("daily %s stance_v2 pass error (mode=%s): %v", day, mode, err)
	}
	if rep.ExchangeEvents > 0 || rep.GateRejected > 0 || rep.Yielded || rep.SilentSupersedeBlocked > 0 {
		c.logf("daily %s stance_v2 pass (mode=%s): scanned=%d attempted=%d events=%d short_rebut=%d other_blocked=%d ai_blocked=%d privacy_blocked=%d contested=%d silent_blocked=%d yielded=%v(%s)",
			day, mode, rep.UnitsScanned, rep.UnitsAttempted, rep.ExchangeEvents, rep.ShortRebuttalAccepted,
			rep.DualTrackOtherBlocked, rep.AIRuleBlocked, rep.PrivacyBlocked, rep.LinkerContested, rep.SilentSupersedeBlocked,
			rep.Yielded, rep.YieldReason)
	}
	// Run deterministic Frame/Ruler lifecycle reconciliation BEFORE yield/budget
	// checks so strict audits remain aligned even when the stance-v2 pass yielded.
	retFrames, retRulers := c.reconcileAnalogyLifecycleUnlocked(day, dir, mode)

	if mode != StanceV2Off && !rep.Yielded && ctx.Err() == nil {
		remBudget := c.dailyStanceV2WallClockBudget() - c.now().Sub(start)
		if remBudget > 0 {
			anRep, anErr := c.runDailyAnalogyPassUnlocked(ctx, day, dir, mode, c.Model, rt, cfg, remBudget)
			if anErr != nil {
				c.logf("daily %s analogy pass error (mode=%s): %v", day, mode, anErr)
			}
			totalRetF := retFrames + anRep.FramesRetired
			totalRetR := retRulers + anRep.RulersRetired
			if anRep.FramesAccepted > 0 || anRep.RulersInduced > 0 || totalRetF > 0 || totalRetR > 0 || anRep.BoilerplateRejected > 0 || anRep.EntityLeakBlocked > 0 || anRep.HealthDomainBlocked > 0 || anRep.Yielded {
				c.logf("daily %s analogy pass (mode=%s): scanned=%d attempted=%d frames=%d frames_retired=%d boilerplate_rej=%d entity_blocked=%d health_blocked=%d rulers_induced=%d rulers_retired=%d rulers_active=%d/%dB yielded=%v(%s)",
					day, mode, anRep.PositionsScanned, anRep.PositionsAttempted, anRep.FramesAccepted, totalRetF,
					anRep.BoilerplateRejected, anRep.EntityLeakBlocked, anRep.HealthDomainBlocked,
					anRep.RulersInduced, totalRetR, anRep.RulersActive, anRep.RulersActiveBytes, anRep.Yielded, anRep.YieldReason)
			}
		} else if retFrames > 0 || retRulers > 0 {
			c.logf("daily %s analogy lifecycle reconcile (mode=%s): frames_retired=%d rulers_retired=%d",
				day, mode, retFrames, retRulers)
		}
	} else if retFrames > 0 || retRulers > 0 {
		c.logf("daily %s analogy lifecycle reconcile (mode=%s): frames_retired=%d rulers_retired=%d",
			day, mode, retFrames, retRulers)
	}
}

// reconcileAnalogyLifecycleUnlocked performs deterministic Frame/Ruler
// retirement reconciliation when <dir>/analogy/ already exists and
// positions.json physically exists on disk (skipping if positions.json is
// missing to guard against accidental deletion retiring all active Frames).
func (c *Curator) reconcileAnalogyLifecycleUnlocked(day, dir, mode string) (int, int) {
	if c == nil || dir == "" || mode == StanceV2Off || !analogy.HasStoreDir(dir) {
		return 0, 0
	}
	posSnap, posExists, err := stancev2.LoadPositionsWithExistence(dir)
	if err != nil {
		c.logf("daily %s analogy lifecycle reconcile load positions error (mode=%s): %v", day, mode, err)
		return 0, 0
	}
	if !posExists || posSnap == nil {
		c.logf("daily %s analogy lifecycle reconcile skipped (mode=%s): positions.json missing", day, mode)
		return 0, 0
	}
	retF, retR, err := analogy.ReconcileLifecycleUnlocked(dir, posSnap.Positions, c.now())
	if err != nil {
		c.logf("daily %s analogy lifecycle reconcile error (mode=%s): %v", day, mode, err)
		return 0, 0
	}
	return retF, retR
}

// runDailyAnalogyPassUnlocked sequentially derives de-entitized Frames from
// held stance-v2 positions and incrementally maintains Rulers OUTSIDE c.St.Lock()
// and OUTSIDE analogy.lock during model calls, bounded by the remaining wall-clock
// budget, BackgroundPaused, MemoryGuard (YieldProfileStance), and ModelGate.
func (c *Curator) runDailyAnalogyPassUnlocked(
	ctx context.Context,
	day, dir, mode string,
	rawModel model.Model,
	rt *model.Route,
	cfg Config,
	remainingBudget time.Duration,
) (analogy.DerivationReport, error) {
	if c == nil || rawModel == nil || rt == nil || dir == "" || mode == StanceV2Off || remainingBudget <= 0 {
		return analogy.DerivationReport{}, nil
	}
	cleanRoute, err := stance.SanitizeNoGPTRoute(rt)
	if err != nil {
		return analogy.DerivationReport{ForbiddenGPTBlocked: 1}, err
	}
	posSnap, posExists, err := stancev2.LoadPositionsWithExistence(dir)
	if err != nil {
		return analogy.DerivationReport{Errors: 1}, err
	}
	if !posExists || posSnap == nil || (len(posSnap.Positions) == 0 && !analogy.HasStoreDir(dir)) {
		return analogy.DerivationReport{}, nil
	}

	gate := history.NewModelGate(1, history.DefaultExecRPM, c.now, nil)
	c.stanceV2Hook.mu.Lock()
	sampler := c.stanceV2Hook.memSampler
	c.stanceV2Hook.mu.Unlock()
	yieldMiB := memguard.ResolveYieldThreshold(memguard.YieldProfileStance, 0)
	memGuard := history.NewMemoryGuard(yieldMiB, sampler)

	return analogy.RunDailyDerivationUnlocked(ctx, dir, rawModel, cleanRoute, posSnap.Positions, analogy.DerivationOptions{
		Day:             day,
		Mode:            mode,
		MaxPositions:    analogy.DefaultMaxPositionsPerPass,
		WallClockBudget: remainingBudget,
		PrivateKeywords: cfg.PrivateKeywords,
		Gate:            gate,
		MemoryGuard:     memGuard,
		YieldFunc:       c.BackgroundPaused,
		Now:             c.now,
		Logf:            c.Logf,
	})
}

// runDailyStanceV2PassUnlocked runs sequential stance-v2 extraction and
// decoupled linking OUTSIDE c.St.Lock() and OUTSIDE stance-v2.lock during model
// calls, bounded by BackgroundPaused, MemoryGuard (YieldProfileStance),
// ModelGate, wall-clock budget, and per-day unit quota.
func (c *Curator) runDailyStanceV2PassUnlocked(
	ctx context.Context,
	day, dir, mode string,
	units []stancev2.Unit,
	rawModel model.Model,
	rt *model.Route,
	cfg Config,
) (stancev2.BatchReport, error) {
	if c == nil || rawModel == nil || rt == nil || dir == "" || len(units) == 0 {
		return stancev2.BatchReport{}, nil
	}
	cleanRoute, err := stance.SanitizeNoGPTRoute(rt)
	if err != nil {
		return stancev2.BatchReport{ForbiddenGPTBlocked: 1}, err
	}
	gate := history.NewModelGate(1, history.DefaultExecRPM, c.now, nil)

	c.stanceV2Hook.mu.Lock()
	sampler := c.stanceV2Hook.memSampler
	c.stanceV2Hook.mu.Unlock()
	maxUnits := c.dailyStanceV2MaxUnits()
	wallBudget := c.dailyStanceV2WallClockBudget()
	yieldMiB := memguard.ResolveYieldThreshold(memguard.YieldProfileStance, 0)
	memGuard := history.NewMemoryGuard(yieldMiB, sampler)

	return stancev2.ApplyUnitsUnlocked(ctx, dir, rawModel, cleanRoute, units, stancev2.RunOptions{
		Day:             day,
		Mode:            mode,
		SkipProcessed:   true,
		DryRun:          false,
		MaxUnits:        maxUnits,
		WallClockBudget: wallBudget,
		PrivateKeywords: cfg.PrivateKeywords,
		Gate:            gate,
		MemoryGuard:     memGuard,
		YieldFunc:       c.BackgroundPaused,
		Now:             c.now,
		Logf:            c.Logf,
	})
}

// forgetStanceV2Sidecar removes forgotten source prefixes from <dir>/stance-shadow-v2/
// under stance-v2.lock without ever acquiring c.St.Lock().
func forgetStanceV2Sidecar(dir string, prefixes []string) (int, error) {
	if strings.TrimSpace(dir) == "" || len(prefixes) == 0 {
		return 0, nil
	}
	return stancev2.ForgetSourcePrefixes(dir, prefixes)
}

// forgetAnalogySidecar removes forgotten source prefixes from <dir>/analogy/
// under analogy.lock without ever acquiring c.St.Lock().
func forgetAnalogySidecar(dir string, prefixes []string) (int, error) {
	if strings.TrimSpace(dir) == "" || len(prefixes) == 0 {
		return 0, nil
	}
	return analogy.ForgetSourcePrefixes(dir, prefixes)
}
