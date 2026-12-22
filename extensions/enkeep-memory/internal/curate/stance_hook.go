package curate

import (
	"context"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

const defaultDailyStanceMaxUnits = 64

// stancesSnapCache memoizes the immutable stance export slice in Publish()
// keyed by stances-state.json metadata (size, mtime, inode) so serving paths
// never touch disk or live maps, and unchanged files incur only a single os.Stat.
type stancesSnapCache struct {
	mu      sync.Mutex
	inited  bool
	dir     string
	exists  bool
	size    int64
	modNano int64
	ino     uint64
	gen     uint64
	views   []entry.StanceExportView
	// test-only memory sampler hook for deterministic RSS guard tests.
	memSampler history.MemorySampler
	// test-only daily unit cap override (0 uses defaultDailyStanceMaxUnits).
	maxUnitsOverride int
}

// buildStancesSnapshotLocked builds or reuses the immutable StanceExportView
// slice under the store lock during Publish(). It loads stances-state.json ONLY
// when stance_layer is "on"; both "off" and "shadow" return (nil, 0) with zero
// disk I/O so shadow runs never publish stances or allocate serving heap.
func (c *Curator) buildStancesSnapshotLocked() ([]entry.StanceExportView, uint64) {
	if c == nil || c.St == nil {
		return nil, 0
	}
	if c.Config().StanceLayerMode() != StanceLayerOn {
		return nil, 0
	}
	dir := strings.TrimSpace(c.St.Dir)
	if dir == "" {
		return nil, 0
	}
	size, modNano, ino, exists := stance.Stat(dir)

	c.stancesSnap.mu.Lock()
	defer c.stancesSnap.mu.Unlock()

	if c.stancesSnap.inited &&
		c.stancesSnap.dir == dir &&
		c.stancesSnap.exists == exists &&
		c.stancesSnap.size == size &&
		c.stancesSnap.modNano == modNano &&
		c.stancesSnap.ino == ino {
		return c.stancesSnap.views, c.stancesSnap.gen
	}

	var views []entry.StanceExportView
	if exists {
		st, err := stance.Load(dir)
		if err != nil {
			c.logf("enkeep-memory: load stances-state.json for snapshot failed: %v", err)
			// Keep previously published immutable views if available rather than dropping them on transient error.
			if c.stancesSnap.inited && c.stancesSnap.dir == dir {
				return c.stancesSnap.views, c.stancesSnap.gen
			}
			return nil, 0
		}
		views = stance.ExportViews(st)
	}
	c.stancesSnap.inited = true
	c.stancesSnap.dir = dir
	c.stancesSnap.exists = exists
	c.stancesSnap.size = size
	c.stancesSnap.modNano = modNano
	c.stancesSnap.ino = ino
	c.stancesSnap.gen++
	c.stancesSnap.views = views
	return views, c.stancesSnap.gen
}

// StancesSnapshot returns the immutable stance export slice and generation
// captured on the current published Live snapshot. Serving paths read only
// this published snapshot and never touch stances-state.json or live maps.
func (c *Curator) StancesSnapshot() ([]entry.StanceExportView, uint64) {
	if c == nil || c.Live == nil {
		return nil, 0
	}
	if snap := c.Live.Snapshot(); snap != nil {
		return snap.Stances, snap.StancesGen
	}
	return nil, 0
}

// resolveStanceRoute builds a filtered non-GPT model.Route strictly from the
// configured route. It fails closed with stance.ErrNoAllowedModel when no route
// is configured or no allowed non-GPT model remains after filtering (never
// silently falling back to a hardcoded model list or legacy hub default).
func (c *Curator) resolveStanceRoute() (*model.Route, error) {
	cfg := c.Config()
	rt := cfg.Route()
	if rt == nil {
		return nil, stance.ErrNoAllowedModel
	}
	rt.Logf = c.Logf
	return stance.SanitizeNoGPTRoute(rt)
}

// dailyStanceMaxUnits returns the effective per-day stance unit cap (64 by
// default, overridable in tests).
func (c *Curator) dailyStanceMaxUnits() int {
	if c == nil {
		return defaultDailyStanceMaxUnits
	}
	c.stancesSnap.mu.Lock()
	maxUnits := c.stancesSnap.maxUnitsOverride
	c.stancesSnap.mu.Unlock()
	if maxUnits <= 0 {
		return defaultDailyStanceMaxUnits
	}
	return maxUnits
}

// buildStanceUnitsFromAdmitted converts ONLY triage-admitted daily units
// (triage.Include / triage.Window) into stance.Unit inputs while respecting
// d.Shown line filtering, Contract 1 completeness metadata (IsMetadataOnly /
// IsStale), and speaker verifiability provenance (both OwnerLines and OtherLines).
// When maxUnits > 0, collection stops once maxUnits non-empty units are built
// so excess bodies are never retained in heap across Stage 3/4.
// Blocked chats/senders, privacy-keyword units, bulk mail, noise, and non-intersect
// units are never passed to stance extraction. The private keywords are applied
// again per line here as defense in depth, so an incorrectly shown line can never
// reach Body, OwnerLines, or OtherLines even if upstream admission regresses.
func buildStanceUnitsFromAdmitted(day string, admitted []triage.Decision, byRef map[string]*Unit, maxUnits int, private []string) []stance.Unit {
	if len(admitted) == 0 || len(byRef) == 0 {
		return nil
	}
	capHint := len(admitted)
	if maxUnits > 0 && capHint > maxUnits {
		capHint = maxUnits
	}
	out := make([]stance.Unit, 0, capHint)
	for _, d := range admitted {
		if maxUnits > 0 && len(out) >= maxUnits {
			break
		}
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
		var bodyBuf strings.Builder
		var selfLines, totalLines, reportedLines int
		var ownerLines, otherLines []string
		for _, ln := range u.Lines {
			if !d.Shown[ln.N] {
				continue
			}
			// Defense in depth: never copy a privacy-matched line into the
			// stance body or either speaker-attributed line list, even when
			// upstream mistakenly marks it as shown.
			if triage.PrivateLine(ln.Body, private) {
				continue
			}
			txt := strings.TrimSpace(ln.Body)
			if txt == "" {
				continue
			}
			totalLines++
			isOwnerLine := false
			isExplicitOther := false
			who := ""
			if u.Who != nil {
				who = strings.TrimSpace(u.Who[ln.N])
			}
			auth := entry.SpeakerAuthority("")
			if u.WhoAuthority != nil {
				auth = u.WhoAuthority[ln.N]
			}
			if who == entry.WhoSelf {
				if auth == entry.AuthReportedByOther {
					reportedLines++
					isExplicitOther = true
					otherLines = append(otherLines, strings.Clone(txt))
				} else if auth != entry.AuthAIInferred && auth != entry.AuthAutomatedDispatch {
					selfLines++
					isOwnerLine = true
					ownerLines = append(ownerLines, strings.Clone(txt))
				}
			} else if auth == entry.AuthReportedByOther {
				reportedLines++
				isExplicitOther = true
				otherLines = append(otherLines, strings.Clone(txt))
			} else if who != "" {
				// Explicit non-self speaker resolved on a diarized/multi-speaker unit.
				isExplicitOther = true
				otherLines = append(otherLines, strings.Clone(txt))
			}
			if bodyBuf.Len() > 0 {
				bodyBuf.WriteByte('\n')
			}
			if len(u.Who) > 0 {
				if isOwnerLine {
					bodyBuf.WriteString("[OWNER] ")
				} else if isExplicitOther {
					bodyBuf.WriteString("[OTHER] ")
				}
			}
			if ln.Time != "" {
				bodyBuf.WriteString(ln.Time)
				bodyBuf.WriteByte(' ')
			}
			if ln.Speaker != "" {
				bodyBuf.WriteString(ln.Speaker)
				bodyBuf.WriteString(": ")
			}
			bodyBuf.WriteString(txt)
		}

		body := bodyBuf.String()
		if strings.TrimSpace(body) == "" {
			continue
		}
		isRec := strings.HasPrefix(ref, "recordings/") || strings.EqualFold(meta.Kind, "recording")

		// Determine speaker epistemic provenance conservatively:
		// never mark unattributed recaps or reported speech as verified_self.
		speakerStatus := stance.SpeakerUnverifiedRecap
		speakerVerified := false
		if u.SelfOff != "" {
			speakerStatus = stance.SpeakerUnverifiedRecap
			speakerVerified = false
		} else if selfLines > 0 {
			speakerStatus = stance.SpeakerVerifiedSelf
			speakerVerified = true
		} else if reportedLines > 0 {
			speakerStatus = stance.SpeakerReported
			speakerVerified = false
		} else if !isRec && totalLines > 0 && u.OwnerRecently && len(u.Who) == 0 {
			speakerStatus = stance.SpeakerUnverifiedRecap
			speakerVerified = false
		}

		uDay := strings.TrimSpace(u.Day)
		if uDay == "" {
			uDay = day
		}
		sourceCode := strings.TrimSpace(meta.Code)
		if sourceCode == "" {
			sourceCode = sourceCodeForRef(ref, meta.Kind)
		}
		title := strings.TrimSpace(meta.Title)
		if title == "" {
			title = strings.TrimSpace(meta.Name)
		}
		// The title is kept in the day's checkpoint and sent with the unit: a private one is left out, as the
		// unit's lines are.
		title = privateSafeName(title, private)
		// Retain only the Contract 1 completeness-envelope fields consumed by
		// stance (IsMetadataOnly / IsStale / BodyFetchedAt) so heavy member,
		// alias, or pinned slices on kbsrc.Meta are never retained across
		// Stage 3/4/5 and the post-commit reclaim boundary.
		metaSlim := &kbsrc.Meta{
			BodyState:           strings.Clone(meta.BodyState),
			BodyBytes:           meta.BodyBytes,
			BodyFetchedAt:       strings.Clone(meta.BodyFetchedAt),
			BodySourceUpdatedAt: strings.Clone(meta.BodySourceUpdatedAt),
			ModifiedAt:          strings.Clone(meta.ModifiedAt),
		}
		var projects []string
		if len(meta.Projects) > 0 {
			projects = make([]string, len(meta.Projects))
			for i, p := range meta.Projects {
				projects[i] = strings.Clone(p)
			}
		}
		out = append(out, stance.Unit{
			Source:           strings.Clone(sourceCode),
			Ref:              strings.Clone(ref),
			Day:              strings.Clone(uDay),
			Title:            strings.Clone(title),
			Body:             body,
			HasSummaryOrBody: strings.TrimSpace(body) != "",
			Meta:             metaSlim,
			SpeakerStatus:    speakerStatus,
			SpeakerVerified:  speakerVerified,
			StaleFetchedAt:   strings.Clone(strings.TrimSpace(u.StaleFetchedAt)),
			OriginSpace:      strings.Clone(strings.TrimSpace(meta.Space)),
			Projects:         projects,
			OwnerLines:       ownerLines,
			OtherLines:       otherLines,
		})
	}
	return out
}

func sourceCodeForRef(ref, kind string) string {
	switch {
	case strings.HasPrefix(ref, "recordings/"), strings.EqualFold(kind, "recording"):
		return "S11"
	case strings.HasPrefix(ref, "docs/"), strings.EqualFold(kind, "doc"), strings.EqualFold(kind, "document"):
		return "docs"
	case strings.HasPrefix(ref, "mail/"), strings.EqualFold(kind, "mail"):
		return "S8"
	case strings.HasPrefix(ref, "spaces/"), strings.EqualFold(kind, "space"):
		return "space_note"
	case strings.HasPrefix(ref, "chats/"):
		return "S2"
	default:
		return "S1"
	}
}

// runDailyStancePassUnlocked runs incremental stance extraction AFTER
// commitTwoPhaseLocked, OUTSIDE c.St.Lock() and OUTSIDE stances-state.lock
// during model calls, bounded by BackgroundPaused, MemoryGuard, ModelGate, and
// a per-day unit cap, then merges atomically under <dir>/stances-state.lock.
// When usage is non-nil, model calls are wrapped in model.Metered so token
// accounting can be flushed into St.S.Usage under a brief post-pass lock
// without touching run.Counts.
func (c *Curator) runDailyStancePassUnlocked(
	ctx context.Context,
	day, dir string,
	sUnits []stance.Unit,
	rawModel model.Model,
	rt *model.Route,
	cfg Config,
	usage *bufferedUsage,
) (stance.BatchReport, error) {
	if c == nil || rawModel == nil || rt == nil || dir == "" || len(sUnits) == 0 {
		return stance.BatchReport{}, nil
	}
	_ = cfg
	// Daily stance extraction runs sequentially over a small post-commit slice,
	// decoupled from history_lane's heavier backfill concurrency and yield line.
	gate := history.NewModelGate(1, history.DefaultExecRPM, c.now, nil)

	c.stancesSnap.mu.Lock()
	sampler := c.stancesSnap.memSampler
	c.stancesSnap.mu.Unlock()
	maxUnits := c.dailyStanceMaxUnits()
	yieldMiB := memguard.ResolveYieldThreshold(memguard.YieldProfileStance, 0)
	memGuard := history.NewMemoryGuard(yieldMiB, sampler)

	m := rawModel
	if usage != nil {
		m = &model.Metered{Model: rawModel, Usage: usage, Day: day}
	}

	rep, _, err := stance.ApplyUnitsLocked(ctx, dir, m, rt, sUnits, stance.RunOptions{
		Day:           day,
		SkipProcessed: true,
		DryRun:        false,
		MaxUnits:      maxUnits,
		Gate:          gate,
		MemoryGuard:   memGuard,
		YieldFunc:     c.BackgroundPaused,
		Logf:          c.Logf,
	})
	return rep, err
}
