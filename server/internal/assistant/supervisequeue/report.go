package supervisequeue

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const ReadonlyStopKey = "readonly-stop:"

// Worker reports and decision notes share the same rate limits.
const (
	WorkerReportLimit  = 10
	WorkerReportWindow = 10 * time.Minute
)

func CriteriaWords(list []string) string {
	if len(list) == 0 {
		return "not set (judge by what the task is for; set it with task_scope)"
	}
	return strconv.Quote(strings.Join(list, "; "))
}

// ReportID keeps the original queue slot stable for a prepared leader request.
// A successor group retains its own slot across checkpoint, retry and compaction.
func ReportID(todo, report, key, association, generation string, normalize func(string) string) string {
	id := todo + "|report:" + report
	switch {
	case strings.HasPrefix(key, "promise:"), strings.HasPrefix(key, "wait-until-dialog@"):
		id = todo + "|" + key
	case strings.HasPrefix(key, ReadonlyStopKey):
		id += "@readonly-stop"
	case association != "":
		id += "@delivery-association:" + normalize(association)
	case strings.HasPrefix(key, "missing-delivery-pr:"):
		id += "@missing-delivery-pr"
	}
	return reportSlot(id, generation)
}

func reportSlot(base, generation string) string {
	if generation == "" {
		return base
	}
	return base + "@after:" + generation
}

// ReportGeneration walks past immutable members of earlier batches. A retry
// keeps its own slot, and the first unbound successor can absorb new detail.
func ReportGeneration(todo, base, key string, lookup func(string) (string, bool)) string {
	var generation string
	for {
		id := reportSlot(base, generation)
		previous, bound := lookup(id)
		if !bound || previous == key {
			return generation
		}
		_, generation = EventFingerprint(todo, id, previous)
	}
}

// BoundReport also covers the gap between committing a member receipt and
// removing its pending row. An unreadable history cannot authorize a merge.
func BoundReport[F any](store reportStore, name string, open OpenReceipts, todo, id, key string, observed time.Time, read func(F) (string, string, time.Time)) bool {
	var history map[string]F
	if store != nil {
		if _, err := store.Setting(context.Background(), name, &history); err != nil {
			return true
		}
	}
	_, _, since := read(history[AssignmentSlot(todo)])
	return open.HoldsMember(todo, id, key, since) || MemberDelivered(history, todo, id, key, observed, since, read)
}

func JoinReportDetail(previous, next string) string {
	if previous == "" || previous == next {
		return next
	}
	return textfmt.ClipMiddle(previous+"\n—\n"+next, 3000)
}

func ReportFeedID(receiptKey string) string {
	return fmt.Sprintf("feed_report_%x", sha256.Sum256([]byte(receiptKey)))
}

func ReadonlyStopText(lang i18n.Lang, input assistantwire.ReadonlyStopDetails) string {
	details := assistantwire.NewReadonlyStopDetails(string(input.Tool), string(input.Reason))
	tool := string(details.Tool)
	if details.Tool == assistantwire.ReadonlyStopToolUnknown {
		tool = i18n.T(lang, "node-dispatch-readonly.unknown_tool")
	}
	reason := i18n.T(lang, "node-dispatch-readonly.category_"+string(details.Reason))
	return i18n.T(lang, "node-dispatch-readonly.supervisor_alert", i18n.Args{"tool": tool, "reason": reason})
}

// DigestDue selects the first deliverable signal from a batch.
type DigestDue struct{ next time.Time }

func (d *DigestDue) Add(at, notBefore, cooldown, batchUntil time.Time, immediate bool) {
	if notBefore.After(at) {
		at = notBefore
	}
	if !immediate {
		if cooldown.After(at) {
			at = cooldown
		}
		if batchUntil.After(at) {
			at = batchUntil
		}
	}
	if d.next.IsZero() || at.Before(d.next) {
		d.next = at
	}
}

func (d DigestDue) Wait(now time.Time) (time.Duration, bool) {
	if d.next.IsZero() {
		return 0, false
	}
	return max(0, d.next.Sub(now)), true
}

// FoldReportTime keeps the latest occurrence time when multiple reports share a queue slot.
// The original key supplies the time for older entries without a saved occurrence time.
func FoldReportTime(oldKey, newKey string, oldLatest, newLatest time.Time) time.Time {
	if oldKey == newKey {
		return laterReportTime(oldLatest, newLatest)
	}
	at := reportTime(newKey, newLatest)
	if at.IsZero() {
		return newLatest
	}
	return laterReportTime(reportTime(oldKey, oldLatest), at)
}

// StaleParkedReport reports whether the current park review already covers the report.
// Questions and delivery-association failures follow their own checks.
func StaleParkedReport(key string, latest, parkedAt time.Time, needsSeparateCheck, progressed bool) bool {
	if parkedAt.IsZero() || needsSeparateCheck || progressed {
		return false
	}
	at := reportTime(key, latest)
	return !at.IsZero() && !at.After(parkedAt)
}

func reportTime(key string, latest time.Time) time.Time {
	if !latest.IsZero() {
		return latest
	}
	at, _ := time.Parse(time.RFC3339Nano, key)
	return at
}

func laterReportTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// JoinReportEvidence appends distinct evidence to the older report's evidence up to the queue's limit.
func JoinReportEvidence(old, next []string) []string {
	evidence := slices.Clone(old)
	for _, item := range next {
		if !slices.Contains(evidence, item) && len(evidence) < 12 {
			evidence = append(evidence, item)
		}
	}
	return evidence
}

// ReportRate counts each session's recent reports. Its zero value is ready to use.
type ReportRate struct {
	mu   sync.Mutex
	seen map[[2]string][]time.Time
}

// Allow records a report at now if the session has made fewer than limit reports in the window.
func (r *ReportRate) Allow(machine, session string, now time.Time, limit int, window time.Duration) bool {
	ok, _ := r.AllowRetry(machine, session, now, limit, window)
	return ok
}

// AllowRetry records a report at now if the session has made fewer than limit reports in the window.
// When rejected, retryAfter is the remaining duration until the oldest active timestamp expires.
func (r *ReportRate) AllowRetry(machine, session string, now time.Time, limit int, window time.Duration) (bool, time.Duration) {
	if limit <= 0 {
		return false, max(window, time.Second)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[[2]string][]time.Time{}
	}
	key := [2]string{machine, session}
	kept := r.seen[key][:0]
	for _, at := range r.seen[key] {
		if now.Sub(at) < window {
			kept = append(kept, at)
		}
	}
	if len(kept) >= limit {
		r.seen[key] = kept
		oldest := kept[0]
		for _, at := range kept[1:] {
			if at.Before(oldest) {
				oldest = at
			}
		}
		retry := window - now.Sub(oldest)
		if window > 0 && retry > window {
			retry = window
		}
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}
	kept = append(kept, now)
	slices.SortFunc(kept, time.Time.Compare)
	r.seen[key] = kept
	for other, list := range r.seen {
		if other != key && (len(list) == 0 || now.Sub(list[len(list)-1]) >= window) {
			delete(r.seen, other)
		}
	}
	return true, 0
}

// Release removes one recorded timestamp matching at for machine/session, used when a report is rejected after reservation.
func (r *ReportRate) Release(machine, session string, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := [2]string{machine, session}
	list := r.seen[key]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Equal(at) {
			list = append(list[:i], list[i+1:]...)
			if len(list) == 0 {
				delete(r.seen, key)
			} else {
				r.seen[key] = list
			}
			return
		}
	}
}

// RetryAfterSeconds rounds a positive retry duration up to whole seconds (at least 1).
func RetryAfterSeconds(d time.Duration) int {
	if d <= time.Second {
		return 1
	}
	return int((d + time.Second - 1) / time.Second)
}

// NewReportRateLimitError marks a rate-limited report_to_supervisor call with its retry metadata.
func NewReportRateLimitError(limit int, window time.Duration, retryAfter int) ReportRateLimitError {
	return ReportRateLimitError{limit: limit, window: window, retryAfter: retryAfter}
}

// ReportRateLimitError marks a rate-limited report_to_supervisor call so callers receive structured retry metadata.
type ReportRateLimitError struct {
	limit      int
	window     time.Duration
	retryAfter int
}

func (e ReportRateLimitError) Error() string {
	return fmt.Sprintf("too many reports: at most %d in %d minutes; put what is left into one report later (retry in %ds)",
		e.limit, int(e.window.Minutes()), max(1, e.retryAfter))
}

// RetryAfterSeconds is how long the agent should wait before reporting again.
func (e ReportRateLimitError) RetryAfterSeconds() int {
	return e.retryAfter
}

// FormatReportArgsError keeps the hub entry point for contract-level argument guidance.
func FormatReportArgsError(err error) error {
	return assistantwire.FormatWorkerReportArgsError(err)
}
