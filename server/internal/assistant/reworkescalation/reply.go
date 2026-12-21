package reworkescalation

import "fmt"

// ReviewAgainNote ends every rework reply: the supervisor is told where its next look comes from. It is moved out of
// the assistant root package so the root's OnlyShrinks line budget stays neutral while the ladder wiring lands.
// i18n-ignore: Preserve the supervision message label in the model-facing reply contract.
const ReviewAgainNote = "When the agent stops again you get a 督办 message to review it again."

// SentNote describes the escalation action in the rework tool receipt so TopOwner handoffs are preserved
// authoritatively in the transcript rather than disguised as an internal model switch (R9-03).
func SentNote(action string) string {
	if action == TopOwner {
		return "handed to the owner (waits for the user)"
	}
	return "started on the next model candidate"
}

// Reply renders the supervisor's tool result after a rework round was delivered (or escalated). It is a pure move of
// the root's former inline formatting so the exact words stay stable.
func Reply(round, cap, maxTotal int, sent, kind string, stalled int, modelLed bool) string {
	if modelLed {
		roiNote := ""
		if round >= cap {
			roiNote = fmt.Sprintf(" Note: this task is now on rework round %d/%d; evaluate ROI before requesting another rework.", round, maxTotal)
		}
		return fmt.Sprintf("Rework round %d of %d is %s. ", round, maxTotal, sent) + ReviewAgainNote + roiNote
	}
	if IsStalledKind(kind) && round == stalled {
		return fmt.Sprintf("Rework round %d of %d is %s. ", round, cap, sent) + ReviewAgainNote
	}
	if kind != "" {
		return fmt.Sprintf("Rework round %d of %d (%s; stalled/low-ROI %d of %d) is %s. ", round,
			maxTotal, kind, stalled, cap, sent) + ReviewAgainNote
	}
	return fmt.Sprintf("Rework round %d of %d (stalled/low-ROI %d of %d) is %s. ", round,
		maxTotal, stalled, cap, sent) + ReviewAgainNote
}

// IsStalledKind mirrors taskapp.IsStalledReworkKind without importing the root-facing task package: external input
// and substantive new requirements do not count as stalled churn.
func IsStalledKind(kind string) bool {
	return kind != "external_input" && kind != "substantive_new"
}

// LeaderReply renders the task-leader agent's tool result after sending a worker rework. Moved from the root
// task_leader.go to keep the root OnlyShrinks line budget neutral.
func LeaderReply(round, cap, maxTotal int, sent, kind string, stalled int, modelLed bool) string {
	if modelLed && round > cap {
		return fmt.Sprintf("Rework round %d of %d: %s. Its next stop comes back to you as a supervision message.", round, maxTotal, sent)
	}
	if IsStalledKind(kind) && round == stalled {
		return fmt.Sprintf("Rework round %d of %d: %s. Its next stop comes back to you as a supervision message.", round, cap, sent)
	}
	if kind != "" {
		return fmt.Sprintf("Rework round %d of %d (%s; stalled/low-ROI %d of %d): %s. Its next stop comes back to you as a supervision message.",
			round, maxTotal, kind, stalled, cap, sent)
	}
	return fmt.Sprintf("Rework round %d of %d (stalled/low-ROI %d of %d): %s. Its next stop comes back to you as a supervision message.",
		round, maxTotal, stalled, cap, sent)
}
