package curate

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/readings"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/signals"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// The end of the daily pass: the correction ledger and the friction digs of the day (internal/signals, P5), their
// readings, then the exits compiled from every entry (internal/export, P6). The weekly pass picks the ledger's spot
// check. Both run with the store's lock held and never on a dry run.

// afterDaily returns an error only when the hub held the model (model.ErrPaused) past a call's wait: the day's signals or
// exits wait for the next pass, which runs the day again (what was kept is not asked again).
func (c *Curator) afterDaily(ctx context.Context, m model.Model, day string, run *store.Run, dry bool) error {
	return c.afterDailyCheckpointed(ctx, m, day, run, dry, nil)
}

// afterDailyCheckpointed is afterDaily with the day's checkpoint: the signals' replies go to Stage 4a's file and the
// exits' to Stage 4c's, and a cancel stops between the two instead of compiling exits from a half-read day.
func (c *Curator) afterDailyCheckpointed(ctx context.Context, m model.Model, day string, run *store.Run, dry bool, cp *dailyCheckpoint) error {
	if dry {
		return nil
	}
	cp.begin(DailyStageS4a)
	// With a checkpoint the signals run keeps its side ledger in the checkpoint's staged copy, reset to the day's
	// baseline on every attempt and promoted over signals.json only after the commit (promoteSignalsSide).
	sideDir := c.St.Dir
	if staged, ok := cp.stageSignalsSide(c.St.Dir); ok {
		sideDir = staged
	}
	sio := storeIOOf(ctx)
	so := signals.Options{Hub: c.Hub, Model: m, Tier: tier(c.Config().DailyTier),
		Lang: c.language(), Loc: c.Loc, Now: c.now, Dir: sideDir, Observe: c.Observe, Run: run.ID, Logf: c.logf, Workers: c.Workers,
		Unlocked: sio.do}
	if cp != nil {
		// A resumed Stage 4a reads the hub again but keeps only what the first read had (stage4a-frame.json): the
		// requests are the first ones and are answered from the checkpoint. It runs again whole, also when it had
		// finished, because what it changed in memory was dropped with the stop; its calls cost nothing then.
		if so.Frame = cp.signalsFrame(); so.Frame == nil {
			so.OnFrame = cp.writeSignalsFrame
		} else {
			run.Counts["daily_signals_framed"] = 1
		}
	}
	res, err := signals.Run(ctx, c.St.S, day, so)
	if errors.Is(err, model.ErrPaused) {
		run.Notes = append(run.Notes, "纠正台账和不顺信号：模型等闸，闸开后这一天接着跑")
		return err
	}
	if err != nil {
		c.logf("signals %s: %v", day, err)
		run.Notes = append(run.Notes, "纠正台账和不顺信号没跑完："+err.Error())
	} else {
		run.Counts["signal_user_msgs"] = res.UserMsgs
		run.Counts["signal_corrections"] = res.Corrections
		run.Counts["signal_recurrences"] = res.Recurrences
		run.Counts["signal_new_entries"] = len(res.NewEntries)
		run.Counts["signal_digs"] = res.Digs
		run.Counts["signal_segment_bytes"] = res.SegmentBytes
		run.Counts["signal_fold_bytes"] = res.FoldBytes
		run.Counts["signal_mined"] = len(res.Mined)
		if res.RefusedBatches > 0 {
			run.Counts["signals_correct_refused"] = res.RefusedBatches
		}
		if res.RefusedSkipped > 0 {
			run.Counts["signals_correct_refused_skipped"] = res.RefusedSkipped
		}
		if res.SplitCalls > 0 {
			run.Counts["signals_correct_split_calls"] = res.SplitCalls
		}
		if len(res.Refusals) > 0 {
			run.Refusals = append(run.Refusals, res.Refusals...)
		}
		for sig, n := range res.Hits {
			run.Counts["signal_hit_"+sig] = n
		}
	}
	if cerr := ctx.Err(); cerr != nil && cp != nil {
		return cerr
	}
	if err == nil && res != nil {
		cp.writeGather(dailyGather{Completed: true, FoldBytes: res.FoldBytes, SegmentBytes: res.SegmentBytes, UserMsgs: res.UserMsgs, Missing: len(res.Missing)})
	}
	cp.complete(DailyStageS4a)
	cp.begin(DailyStageS4c)
	c.readings(ctx, day, sideDir, run)
	if err := c.compileExits(ctx, m, run); err != nil {
		return err
	}
	if cerr := ctx.Err(); cerr != nil {
		return cerr // stopped: the profile summary is not written from a day that is not committed
	}
	c.refreshProfile(ctx, m, day, run)
	if cerr := ctx.Err(); cerr != nil && cp != nil {
		return cerr
	}
	cp.complete(DailyStageS4c)
	return nil
}

// refreshProfile updates profile-summary.json after each daily pass. Never fails the daily run on model errors.
func (c *Curator) refreshProfile(ctx context.Context, m model.Model, day string, run *store.Run) {
	sum, err := profile.Refresh(ctx, c.St.S, c.St.Dir, profile.Options{
		Provider: c.ProfileInput,
		Model:    m,
		Tier:     tier(c.Config().DailyTier),
		Lang:     c.language(),
		Day:      day,
		Now:      c.now,
		Logf:     c.logf,
		Write:    c.txnFileWriter(),
	})
	if err != nil {
		c.logf("profile summary %s: %v", day, err)
		run.Notes = append(run.Notes, "用户侧写汇总保存失败："+err.Error())
		return
	}
	if sum != nil {
		run.Counts["profile_covered"] = sum.CoveredCount
		run.Counts["profile_sources"] = sum.SourceCount
	}
}

// readings computes the period's readings (internal/readings) with the cards of the two weeks, and opens or closes
// K2 per fork type by the R4 reading (only on cards that said they are reversible).
func (c *Curator) readings(ctx context.Context, day, sideDir string, run *store.Run) {
	in := readings.Input{St: c.St.S, Dir: sideDir, Day: day, Loc: c.Loc}
	days := readings.Days(day)
	if c.Hub == nil || len(days) == 0 {
		in.CardsMissing = "no hub"
	} else {
		start, _ := time.ParseInLocation("2006-01-02", days[0], c.Loc)
		end, _ := time.ParseInLocation("2006-01-02", day, c.Loc)
		var cards []hubapi.Interaction
		var err error
		storeIOOf(ctx).do(func() {
			cards, err = c.Hub.Interactions(ctx, hubapi.InteractionsQuery{Since: start, Before: end.AddDate(0, 0, 1)})
		})
		if err != nil && !(errors.Is(err, hubapi.ErrWaitingHub) && len(cards) > 0) {
			in.CardsMissing = err.Error()
		}
		in.Cards = cards
	}
	if _, err := readings.Compute(in); err != nil {
		c.logf("readings %s: %v", day, err)
		return
	}
	if in.CardsMissing == "" {
		set := readings.DaySet(day)
		for _, ch := range readings.AutoK2(c.St.S, readings.R4Of(c.St.S, in.Cards, c.Loc, set), readings.Overturned(c.St.S, set), day) {
			run.Notes = append(run.Notes, "默认判断开关自动调整："+ch)
		}
	}
}

// compileExits writes the exits from every entry (nothing to the assistant while the first-run replay goes on).
// It returns the error only when the hub held the model (model.ErrPaused): the exits stay as they were.
func (c *Curator) compileExits(ctx context.Context, m model.Model, run *store.Run) error {
	projects := c.kbProjects(ctx)
	if err := ctx.Err(); err != nil {
		return err // stopped: the exits stay as they were
	}
	var claimsSrc *exitline.ClaimsSource
	if c.Config().ClaimsReadMode() == ClaimsReadOn && c.St != nil {
		loaded, issues, ok, lerr := store.LoadApplicabilityCorrectionsStrict(c.St.Dir)
		if !ok {
			cnt, stopped, reason := store.FormatApplicabilityLogIssues(issues, lerr)
			c.logf("exits: applicability-corrections.jsonl unreadable (issues=%d stopped=%t reason=%s); falling back to claims_read=off", cnt, stopped, reason)
		} else {
			claimsSrc = BuildClaimsSource(c.St.S, ClaimsReadOn, loaded, settle.NewApplicabilityCorrectionIndex(loaded), true, nil, nil)
			if kp := settle.KnownProjectsFromKB(projects); len(kp) > 0 {
				claimsSrc.KnownProjects = kp
			}
			if DefaultCarrierAliasAttacher != nil {
				// Static exit files read corrections by curated entry ID only, so
				// aliases intentionally use the legacy render state. If these files
				// later read carrier IDs, this must follow their rendering mode.
				DefaultCarrierAliasAttacher(claimsSrc, c.St.Dir, c.St.S, loaded, false)
			}
		}
	}
	workers := min(c.Workers, 3)
	if workers < 1 {
		workers = 1
	}
	rep, err := export.Compile(ctx, c.St.S, export.Options{Dir: c.St.Dir, Model: m, Tier: tier(c.Config().DailyTier), Lang: c.language(),
		Loc: c.Loc, Now: c.now, Hub: c.Hub, Run: run.ID, Event: func(ev entry.Event) { c.event(ev) },
		MutateEntry: c.St.MutateEntry, Logf: c.logf, Projects: projects, ClaimsSource: claimsSrc, Unlocked: storeIOOf(ctx).do,
		Workers: workers,
		Files:   c.txnFileSink()})
	if cerr := ctx.Err(); cerr != nil {
		return cerr // stopped: nothing was rendered or written (export.Compile stops before it)
	}
	if c.St.S.Exits != nil && projects != nil {
		c.St.S.Exits.Projects = entry.SealKBProjects(projects)
	}
	if errors.Is(err, model.ErrPaused) {
		run.Notes = append(run.Notes, "出口：模型等闸，这次沿用上一版，闸开后再写")
		return err
	}
	if err != nil {
		c.logf("exits %s: %v", run.Period, err)
		run.Notes = append(run.Notes, "出口没写完："+err.Error())
		return nil
	}
	if rep.Backfill {
		run.Notes = append(run.Notes, "首次回放还没完成：出口先不写给助手")
	}
	if rep.Deferred {
		run.Notes = append(run.Notes, "每轮说明块今天已经写过一次，新内容明天再写")
	}
	written := 0
	for _, f := range rep.Files {
		if f.Written {
			written++
		}
	}
	run.Counts["exit_files_written"] = written
	run.Counts["exit_rewritten"] = rep.Rewritten
	run.Counts["exit_rejected"] = len(rep.Rejected)
	run.Counts["exit_effective"] = len(rep.Effective)
	for _, w := range c.St.S.Exits.Warnings {
		run.Notes = append(run.Notes, "出口告警："+w)
	}
	return nil
}

func (c *Curator) afterWeekly(week string, days []string, run *store.Run, dry bool) {
	if dry {
		return
	}
	n := len(signals.SampleWeek(c.St.S, week, days))
	run.Counts["correction_samples"] = n
	if n > 0 {
		run.Notes = append(run.Notes, fmt.Sprintf("本周抽了 %d 条纠正判定，在核对页上看对不对", n))
	}
}

func (c *Curator) lastProjects() []entry.KBProject {
	if c.St != nil && c.St.S != nil && c.St.S.Exits != nil {
		return c.St.S.Exits.Projects
	}
	return nil
}
