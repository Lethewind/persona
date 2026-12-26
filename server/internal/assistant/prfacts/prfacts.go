package prfacts

import (
	"slices"
	"time"
)

// PollHistory keeps the newest eligible PRs and rotates the last slot through
// the rest. Round zero is the usual newest-first sample for non-poll callers.
func PollHistory(history []string, limit int, round uint64, eligible func(string) bool) []string {
	if limit <= 0 {
		return nil
	}
	var urls []string
	for _, url := range slices.Backward(history) {
		if eligible(url) {
			urls = append(urls, url)
			if round == 0 && len(urls) == limit {
				break
			}
		}
	}
	if len(urls) <= limit {
		return urls
	}
	tail := urls[limit-1:]
	tail[0] = tail[round%uint64(len(tail))]
	return urls[:limit]
}

// FinalLookWindow is how long a closed task's own PRs and repository links stay followed
// for one post-close status-only read and retry of failed reads.
const FinalLookWindow = 24 * time.Hour

// DatedMerge resolves merged_at for an observed PR state against previously stored facts.
// The forge's merge time (mergedAt or terminalAt) wins. Without one, a merge first seen now
// is dated by checkedAt, while an already-merged record keeps whatever merged_at it had
// (including nil for legacy merged records predating the field).
func DatedMerge(state string, mergedAt *time.Time, terminalAt, checkedAt time.Time, prevState string, prevMergedAt *time.Time) *time.Time {
	if state != "merged" {
		return nil
	}
	if mergedAt != nil {
		at := mergedAt.UTC()
		return &at
	}
	if !terminalAt.IsZero() {
		at := terminalAt.UTC()
		return &at
	}
	if prevState == "merged" {
		if prevMergedAt == nil {
			return nil
		}
		at := prevMergedAt.UTC()
		return &at
	}
	at := checkedAt
	return &at
}

// StillFollowed reports whether a task's PRs and repository links should still be followed at now:
// open tasks, or non-cancelled tasks closed less than FinalLookWindow ago.
func StillFollowed(doneAt *time.Time, cancelled bool, now time.Time) bool {
	return doneAt == nil || !cancelled && now.Sub(*doneAt) < FinalLookWindow
}

// MergedRecord is one saved PR fact checked by CountMergedSince.
type MergedRecord struct {
	url      string
	state    string
	mergedAt *time.Time
}

// NewMergedRecord constructs a MergedRecord for window counting.
func NewMergedRecord(url, state string, mergedAt *time.Time) MergedRecord {
	return MergedRecord{url: url, state: state, mergedAt: mergedAt}
}

// CountMergedSince counts unique normalized PR URLs whose state is "merged" and whose
// merged_at lies in (since, now]. Undated legacy merged records are omitted.
func CountMergedSince(records []MergedRecord, since, now time.Time, normalize func(string) string) int {
	merged := map[string]bool{}
	for _, r := range records {
		if r.state == "merged" && r.mergedAt != nil && r.mergedAt.After(since) && !r.mergedAt.After(now) {
			key := r.url
			if normalize != nil {
				key = normalize(key)
			}
			merged[key] = true
		}
	}
	return len(merged)
}
