package modelswitch

import "time"

// ModePick is the app-picked model shown until transcript evidence moves on.
type modePick struct {
	Model string
	From  string
	At    time.Time
}

// ModePick is the exported alias of modePick.
type ModePick = modePick

// AwaitedSwitch is a typed /model switch awaiting transcript confirmation.
type awaitedSwitch struct {
	Model   string
	From    string
	Path    string
	Offset  int64
	Checked int64
	At      time.Time
}

// AwaitedSwitch is the exported alias of awaitedSwitch.
type AwaitedSwitch = awaitedSwitch

// AwaitedDecision is the pure outcome of advancing one awaited switch. It is an
// untyped int so the application package adds no named-primitive record.
type AwaitedDecision = int

const (
	// AwaitedUnchanged keeps the current awaited record and check cursor.
	AwaitedUnchanged AwaitedDecision = iota
	// AwaitedPromote records the switch as the active pick.
	AwaitedPromote
	// AwaitedDrop expires the switch.
	AwaitedDrop
	// AwaitedAdvance persists the new scan cursor.
	AwaitedAdvance
)

// AdvanceAwaitedDecision decides how one awaited switch moves given the stat
// size, whether the transcript tail was read, and whether the switch record was
// found. The caller performs the file read and owns the mutable mode book.
func AdvanceAwaitedDecision(a *AwaitedSwitch, now time.Time, size int64, read, recorded bool) (decision AwaitedDecision, checked int64, pick *ModePick) {
	checked = a.Checked
	expired := now.Sub(a.At) > AwaitedModelTTL
	if !expired {
		if size == a.Checked {
			return AwaitedUnchanged, checked, nil
		}
		if !read {
			if size-a.Offset <= ModelRecordMost {
				return AwaitedUnchanged, checked, nil
			}
			expired = true
		} else if recorded {
			return AwaitedPromote, size, &ModePick{Model: a.Model, From: a.From, At: now}
		}
	}
	if expired {
		return AwaitedDrop, size, nil
	}
	return AwaitedAdvance, size, nil
}

// ShownModelDecision decides the model the session list shows from the active
// pick, the transcript model at switch time, its age, and the latest transcript
// model-evidence time. It is pure; the caller supplies current time.
func ShownModelDecision(pick *ModePick, fromTranscript string, now, transcriptModelAt time.Time) string {
	if pick == nil {
		return fromTranscript
	}
	if fromTranscript != pick.From || now.Sub(pick.At) > PendingModelTTL {
		return fromTranscript
	}
	if transcriptModelAt.After(pick.At) {
		return fromTranscript
	}
	return pick.Model
}
