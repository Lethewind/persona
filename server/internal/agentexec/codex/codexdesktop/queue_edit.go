package codexdesktop

// EditSelection is the pure index decision behind a queue edit/withdraw.
//
// keep lists the original 0-based indices that remain, in their current order,
// and expected is the pre-edit text of every entry. Exactly one entry is removed
// (len(keep) == len(expected)-1). The edit must not reorder messages.
type EditSelection struct {
	target int // index in the pre-edit queue of the entry to withdraw
}

// PlanEdit validates the keep/expected shape and ordering and returns the index
// of the single entry to delete. ok is false when the request is unsupported.
func PlanEdit(keep []int, expected []string) (EditSelection, bool) {
	if keep == nil || len(expected) == 0 || len(keep) != len(expected)-1 {
		return EditSelection{}, false
	}
	target := len(keep)
	for i, index := range keep {
		if index == i+1 && target == len(keep) {
			target = i
		}
		if (i < target && index != i) || (i >= target && index != i+1) {
			return EditSelection{}, false
		}
	}
	return EditSelection{target: target}, true
}

// VerifyEditEntries checks the live queue still matches the projected texts and
// the chosen target is a safe text-only withdrawal. It returns false (queue
// changed) when the snapshot drifted.
func VerifyEditEntries(entries []QueueItem, expected []string, target int) (changed bool, unsupported bool) {
	if len(entries) != len(expected) {
		return true, false
	}
	entry := entries[target]
	for i, queued := range entries {
		if queued.Text() != expected[i] || (i != target && queued.Text() == entry.Text()) {
			return true, false
		}
	}
	if entry.ID() == "" || entry.Text() == "" || !entry.TextOnly() {
		return false, true
	}
	return false, false
}

// RemainingEditTexts projects the kept original texts after an edit.
func RemainingEditTexts(expected []string, keep []int) []string {
	remaining := make([]string, 0, len(keep))
	for _, idx := range keep {
		remaining = append(remaining, expected[idx])
	}
	return remaining
}
