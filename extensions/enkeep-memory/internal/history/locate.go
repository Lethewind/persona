package history

import (
	"context"
	"errors"
	"strings"
	"time"
)

// IncrementalUnchangedStop is the number of consecutive unchanged days strictly older
// than the prior watermark day required before an incremental rescan stops early (once
// the chat's total message-count delta since priorWM is accounted for).
const IncrementalUnchangedStop = 2

// DayClassification is the result of comparing a scanned day's fingerprint with the latest
// record in history/dayfp/YYYY-MM.jsonl.
type DayClassification string

const (
	// DayUnchanged: the day was seen before with the same line count and text hash.
	DayUnchanged DayClassification = "unchanged"
	// DayNew: no prior fingerprint record for (chat, day) (first sight, including bootstrap).
	DayNew DayClassification = "new_day"
	// DayAppended: a prior fingerprint exists but the content hash/lines changed.
	DayAppended DayClassification = "appended"
)

// CoveredFunc reports whether a (chat, day) was already digested by the existing pipeline
// (the app wires it to a once-per-run set built from Store.RangeDone matching daily Done
// records' Chat/Day). Bootstrap days that are already covered get a fingerprint record but
// are not enqueued, so first enablement never re-queues the recent period the daily lane
// already processed.
type CoveredFunc func(chatRef, day string) (bool, error)

// ChatLocateResult is the per-chat outcome of the prev-chain walk. WM is the watermark
// state the caller should persist for this chat: an advanced Scanned record on full
// completion, a resume checkpoint when the budget truncated the walk, or the prior
// watermark unchanged for a chain gap / missing start.
type ChatLocateResult struct {
	Chat      string
	StartDay  string
	DaysScan  int
	BytesRead int

	NewDays        int
	AppendedDays   int
	UnchangedDays  int
	BootstrapSkip  int
	CurrentSkipped int
	Enqueued       int
	Superseded     int

	// Complete is true when the walk finished cleanly against the current meta snapshot
	// (either reaching the oldest day or early-stopping during an incremental rescan) and
	// every fingerprint/queue write for the chat is durable.
	Complete bool
	// EarlyStopped is true when an incremental rescan stopped before page.Prev == "" after
	// crossing priorWM.LastAt's day, accounting for the total message-count delta, and
	// observing IncrementalUnchangedStop consecutive unchanged days.
	EarlyStopped bool
	// EarlyStopDeltaMismatch is true when an incremental walk crossed priorWM.LastAt's day
	// and observed IncrementalUnchangedStop consecutive unchanged days without the raw
	// message-count delta reconciling before the walk ended.
	EarlyStopDeltaMismatch bool
	// EarlyStopUnreconciled is true when the delta and unchanged-day conditions matched but
	// the prior full-chain raw-count reconciliation had not succeeded.
	EarlyStopUnreconciled bool
	// SnapshotMoved is true when the chain finished against an older scan snapshot while
	// current meta already moved at the top: the old snapshot is watermarked as scanned but
	// Complete stays false so the caller keeps the dirty hint and the next round covers the
	// new top.
	SnapshotMoved bool
	// Truncated is true when the run budget stopped the walk with chain remaining; WM then
	// carries ResumeDay for the next round.
	Truncated bool
	// StartMissing is true when the resolved start day has no KB day file.
	StartMissing bool
	// ChainGap is true when a prev link points at a day that cannot be read; the chain
	// cannot be proven fully scanned, so the watermark must not advance.
	ChainGap bool

	// WM is the watermark record to save for the chat.
	WM ChatWatermark
}

// LocateChat walks one chat's day chain with incremental early-stop enabled for already-
// scanned chats. It resumes from priorWM.ResumeDay when a previous round truncated the
// walk; otherwise it starts at meta.LastAt's day and walks kb.day prev links newest-to-
// oldest, fingerprinting every day, classifying against the run's monthly DayFPCache,
// applying first-boot coverage bootstrap and enqueuing new/changed (chat, day) pairs
// (superseding older fingerprints of the same day).
//
// For an already-scanned chat whose meta moved, incremental early-stop terminates once the
// walk has crossed priorWM.LastAt's calendar day, accumulated message-count deltas across
// new/appended days match the total meta.Messages delta since priorWM, and observed
// IncrementalUnchangedStop consecutive unchanged days strictly before the watermark day.
// Budget truncation persists a resume checkpoint (never advancing Messages/LastAt).
// Write ordering per changed day: the queue envelope (with supersede) is made durable
// first, then the new fingerprint record is appended; a crash between the two self-heals
// on retry via the fingerprint classification and idempotent/superseding queue operations.
func LocateChat(
	ctx context.Context,
	reader KBReader,
	queue *TypedQueue,
	cfg DiscoverConfig,
	meta KBMeta,
	priorWM ChatWatermark,
	covered CoveredFunc,
	budget *RunBudget,
	fp *DayFPCache,
	batchID string,
	now time.Time,
) (*ChatLocateResult, error) {
	return locateChat(ctx, reader, queue, cfg, meta, priorWM, covered, budget, fp, batchID, now, false)
}

// LocateChatFull walks one chat's entire prev chain with incremental early-stop disabled,
// used by periodic full-chain reconciliation to detect in-place edits whose message count
// and last_at did not change.
func LocateChatFull(
	ctx context.Context,
	reader KBReader,
	queue *TypedQueue,
	cfg DiscoverConfig,
	meta KBMeta,
	priorWM ChatWatermark,
	covered CoveredFunc,
	budget *RunBudget,
	fp *DayFPCache,
	batchID string,
	now time.Time,
) (*ChatLocateResult, error) {
	return locateChat(ctx, reader, queue, cfg, meta, priorWM, covered, budget, fp, batchID, now, true)
}

func locateChat(
	ctx context.Context,
	reader KBReader,
	queue *TypedQueue,
	cfg DiscoverConfig,
	meta KBMeta,
	priorWM ChatWatermark,
	covered CoveredFunc,
	budget *RunBudget,
	fp *DayFPCache,
	batchID string,
	now time.Time,
	fullScan bool,
) (*ChatLocateResult, error) {
	res := &ChatLocateResult{Chat: meta.ID, WM: priorWM}
	nowRFC := now.UTC().Format(time.RFC3339Nano)
	loc := cfg.DayLoc
	if loc == nil {
		loc = time.UTC
	}

	// Preserve the prior full-scan baseline across incremental early-stops and resumed
	// walks; legacy Scanned watermarks without FullScannedAt fall back to CheckedAt.
	priorFullScannedAt := strings.TrimSpace(priorWM.FullScannedAt)
	if priorFullScannedAt == "" && priorWM.Scanned {
		priorFullScannedAt = strings.TrimSpace(priorWM.CheckedAt)
	}

	// A chat with no messages and no last_at has no day chain to walk; treat it as
	// fully scanned with a zero-value watermark instead of reading today and looping on
	// StartMissing forever.
	if meta.Messages == 0 && meta.LastAt.IsZero() {
		res.Complete = true
		res.WM = ChatWatermark{
			Source:           meta.Source,
			CheckedAt:        nowRFC,
			Scanned:          true,
			FullScannedAt:    nowRFC,
			FullCountMatched: true,
		}
		return res, nil
	}

	// Decide the walk start. A valid resume checkpoint is ALWAYS honored: the interrupted
	// scan was walking toward older days and its snapshot (ScanMessages/ScanLastAt) is the
	// chain being covered. Re-checking current meta here and restarting from the newest top
	// would re-walk the recent budget window every night for an active long chat (a chat
	// gaining one message per day would never reach its older history). Meta movement at the
	// top is handled at chain completion (see below): the finished old snapshot is
	// watermarked and the new top is picked up on the next round.
	scanMessages := meta.Messages
	scanLastAt := formatInstant(meta.LastAt)
	var observedDelta int64
	var scanRawMessages int64
	effectiveFullScan := fullScan || priorWM.ResumeFullScan
	day := ""
	if priorWM.ResumeDay != "" && ValidDay(priorWM.ResumeDay) {
		day = priorWM.ResumeDay
		scanMessages = priorWM.ScanMessages
		scanLastAt = priorWM.ScanLastAt
		observedDelta = priorWM.ScanAccountedDelta
		scanRawMessages = priorWM.ScanRawMessages
	} else {
		start := meta.LastAt.In(loc)
		if start.IsZero() {
			start = cfg.Now.In(loc)
			if start.IsZero() {
				start = now.In(loc)
			}
		}
		day = start.Format(DayLayout)
	}
	res.StartDay = day
	if !ValidDay(day) {
		return res, errors.New("history: invalid start day " + day)
	}

	// Incremental early-stop is active only when this is not a full-chain reconcile pass
	// and a prior completed scan established a watermark calendar day.
	wmDay := ""
	if !effectiveFullScan && (priorWM.Scanned || priorWM.ResumeDay != "") {
		if wmTime, ok := parseWatermarkTime(priorWM.LastAt); ok {
			wmDay = wmTime.In(loc).Format(DayLayout)
		}
	}
	expectedDelta := scanMessages - priorWM.Messages
	consecutiveUnchangedAfterWM := 0
	disableEarlyStop := false
	sawDeltaMismatch := false
	// An empty horizon keeps its historical meaning ("nothing is classified as history")
	// and the legacy enqueue behavior. When a horizon is set, current-era days belong to the
	// online lane: record their fingerprints and advance the watermark without adding
	// queue items that the history executor would never consume.
	horizonSet := validHorizon(cfg.Horizon)
	sawUnreconciled := false
	buildResumeWM := func(nextDay string) ChatWatermark {
		return ChatWatermark{
			Source:             meta.Source,
			CheckedAt:          nowRFC,
			Messages:           priorWM.Messages,
			LastAt:             priorWM.LastAt,
			Scanned:            false,
			FullScannedAt:      priorFullScannedAt,
			ResumeDay:          nextDay,
			ResumeFullScan:     effectiveFullScan || disableEarlyStop,
			ScanMessages:       scanMessages,
			ScanLastAt:         scanLastAt,
			ScanAccountedDelta: observedDelta,
			FullCountMatched:   priorWM.FullCountMatched,
			ScanRawMessages:    scanRawMessages,
		}
	}

	visited := map[string]bool{}
	var resumeNext string
	for day != "" {
		if err := ctx.Err(); err != nil {
			if res.DaysScan > 0 {
				res.Truncated = true
				res.WM = buildResumeWM(day)
			}
			return res, err
		}
		if !ValidDay(day) {
			res.ChainGap = true
			return res, nil
		}
		if visited[day] {
			// Defensive: a malformed prev chain must not loop forever.
			res.ChainGap = true
			return res, nil
		}
		visited[day] = true

		if !budget.DayAllowed() {
			// `day` itself is the next unread day: persist it as the resume point.
			resumeNext = day
			res.Truncated = true
			budget.Truncated = true
			break
		}

		page, err := reader.ReadDay(ctx, meta.ID, day)
		if err != nil {
			if errors.Is(err, ErrDayNotFound) {
				if res.DaysScan == 0 && priorWM.ResumeDay == "" {
					res.StartMissing = true
					return res, nil
				}
				res.ChainGap = true
				return res, nil
			}
			if (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil) && res.DaysScan > 0 {
				res.Truncated = true
				res.WM = buildResumeWM(day)
			}
			return res, err
		}

		lines := CanonicalDayLines(page.Messages)
		fpRec := FingerprintDay(meta.ID, day, lines, now)
		fpRec.Msgs = len(page.Messages)
		scanRawMessages += int64(fpRec.Msgs)
		budget.Days++
		budget.Bytes += fpRec.Bytes
		res.DaysScan++
		res.BytesRead += fpRec.Bytes

		prev, hadPrev, err := fp.Latest(meta.ID, day)
		if err != nil {
			return res, err
		}

		class := DayNew
		if hadPrev {
			if prev.Fingerprint == fpRec.Fingerprint && prev.Lines == fpRec.Lines {
				class = DayUnchanged
			} else {
				class = DayAppended
			}
		}

		switch class {
		case DayUnchanged:
			res.UnchangedDays++
			if prev.Msgs > 0 && fpRec.Msgs != prev.Msgs {
				// Text lines did not change, but raw message count moved (e.g. an empty-text
				// image/sticker message was added): account for the raw delta and refresh
				// Msgs without re-enqueuing unchanged text.
				observedDelta += int64(fpRec.Msgs - prev.Msgs)
				consecutiveUnchangedAfterWM = 0
				if err := fp.Append(fpRec); err != nil {
					return res, err
				}
			} else if prev.Msgs == 0 && fpRec.Msgs != fpRec.Lines {
				// A legacy fingerprint has no raw count to delta against. Refill Msgs and
				// disable early-stop for this walk instead of treating the day as accounted.
				disableEarlyStop = true
				consecutiveUnchangedAfterWM = 0
				if err := fp.Append(fpRec); err != nil {
					return res, err
				}
			} else if wmDay != "" && day < wmDay {
				consecutiveUnchangedAfterWM++
			}
		case DayNew:
			res.NewDays++
			observedDelta += int64(fpRec.Msgs)
			consecutiveUnchangedAfterWM = 0
			if horizonSet && eraForDay(day, cfg.Horizon) != EraHistory {
				res.CurrentSkipped++
				if err := fp.Append(fpRec); err != nil {
					return res, err
				}
				break
			}
			coveredDay := false
			if covered != nil {
				coveredDay, err = covered(meta.ID, day)
				if err != nil {
					return res, err
				}
			}
			if coveredDay {
				// First fingerprint for an already-digested day: record the fingerprint so
				// future scans compare, but do not queue it (bootstrap self-heal).
				res.BootstrapSkip++
				if err := fp.Append(fpRec); err != nil {
					return res, err
				}
				break
			}
			added, superseded, err := enqueueDay(queue, meta, day, fpRec, cfg, batchID, now)
			if err != nil {
				return res, err
			}
			if err := fp.Append(fpRec); err != nil {
				return res, err
			}
			if added {
				res.Enqueued++
			}
			res.Superseded += superseded
		case DayAppended:
			res.AppendedDays++
			if prev.Msgs > 0 {
				observedDelta += int64(fpRec.Msgs - prev.Msgs)
			} else {
				// Legacy fingerprint record written before Msgs existed: disable early-stop
				// for this walk so the full chain is checked safely.
				disableEarlyStop = true
			}
			consecutiveUnchangedAfterWM = 0
			if horizonSet && eraForDay(day, cfg.Horizon) != EraHistory {
				res.CurrentSkipped++
				if err := fp.Append(fpRec); err != nil {
					return res, err
				}
				break
			}
			// Changed content on a previously seen day always re-enters the queue with
			// supersession of the older pending fingerprint; the history executor's Done-key cache makes
			// unchanged units zero-model anyway.
			added, superseded, err := enqueueDay(queue, meta, day, fpRec, cfg, batchID, now)
			if err != nil {
				return res, err
			}
			if err := fp.Append(fpRec); err != nil {
				return res, err
			}
			if added {
				res.Enqueued++
			}
			res.Superseded += superseded
		}

		if page.Prev == "" {
			res.Complete = true
			break
		}
		// Early-stop only once strictly past the prior watermark day, consecutive unchanged
		// days reach IncrementalUnchangedStop, the cumulative raw message-count delta accounts
		// for meta growth, and a previous full-chain walk reconciled raw totals with meta.
		if wmDay != "" && !disableEarlyStop && day < wmDay && consecutiveUnchangedAfterWM >= IncrementalUnchangedStop {
			if observedDelta == expectedDelta {
				if priorWM.FullCountMatched {
					res.EarlyStopped = true
					res.Complete = true
					break
				}
				sawUnreconciled = true
			} else {
				sawDeltaMismatch = true
			}
		}
		day = page.Prev
	}
	res.EarlyStopDeltaMismatch = sawDeltaMismatch && !res.EarlyStopped
	res.EarlyStopUnreconciled = sawUnreconciled && !res.EarlyStopped

	if res.Truncated {
		// Never advance Messages/LastAt: keep the last committed watermark values and store
		// the resume checkpoint plus the scan snapshot for next round.
		res.WM = buildResumeWM(resumeNext)
		return res, nil
	}
	if res.ChainGap || res.StartMissing {
		// Keep the prior watermark untouched; the caller retains the dirty hint.
		res.WM = priorWM
		return res, nil
	}

	fullScannedAt := priorFullScannedAt
	fullCountMatched := priorWM.FullCountMatched
	if !res.EarlyStopped {
		fullScannedAt = nowRFC
		fullCountMatched = scanRawMessages == scanMessages
	}

	// The walk finished (either reaching the oldest day or early-stopping once the delta
	// was accounted for). If current meta still matches the scan snapshot, advance the
	// watermark and clear resume state.
	snapshotCurrent := meta.Messages == scanMessages && SameInstant(meta.LastAt, scanLastAt)
	if snapshotCurrent {
		res.Complete = true
		res.WM = ChatWatermark{
			Source:           meta.Source,
			CheckedAt:        nowRFC,
			Messages:         meta.Messages,
			LastAt:           formatInstant(meta.LastAt),
			Scanned:          true,
			FullScannedAt:    fullScannedAt,
			FullCountMatched: fullCountMatched,
		}
		return res, nil
	}

	// Meta moved at the top while the old chain was being scanned across rounds (for example
	// the active chat gained a new day each night). Persist the COMPLETED OLD SNAPSHOT as
	// scanned so the finished old chain is not re-walked, but report Complete=false: the
	// caller keeps the dirty hint and does not consume it; the next round sees the
	// count/last-at mismatch and re-walks the new top segment (which resumes again if its
	// own budget truncates). Never advance to the unverified new meta here.
	res.SnapshotMoved = true
	res.Complete = false
	res.WM = ChatWatermark{
		Source:           meta.Source,
		CheckedAt:        nowRFC,
		Messages:         scanMessages,
		LastAt:           scanLastAt,
		Scanned:          true,
		FullScannedAt:    fullScannedAt,
		FullCountMatched: fullCountMatched,
	}
	return res, nil
}

// enqueueDay builds the typed envelope and performs superseding idempotent enqueue. It
// reports whether a new queue event was appended and how many older pending items for the
// same (chat, day) were superseded.
func enqueueDay(queue *TypedQueue, meta KBMeta, day string, fp DayFingerprint, cfg DiscoverConfig, batchID string, now time.Time) (added bool, superseded int, err error) {
	item := QueueItem{
		Chat:        meta.ID,
		Day:         day,
		Fingerprint: fp.Fingerprint,
		Era:         eraForDay(day, cfg.Horizon),
		Source:      meta.Source,
		EnqueuedAt:  now.UTC().Format(time.RFC3339Nano),
		Batch:       batchID,
		Kind:        QueueKindEnqueued,
	}
	return queue.EnqueueSuperseding(item)
}

// eraForDay classifies a day against the configured horizon; see IsHistoryDay.
func eraForDay(day, horizon string) string {
	if IsHistoryDay(day, horizon) {
		return EraHistory
	}
	return EraCurrent
}
