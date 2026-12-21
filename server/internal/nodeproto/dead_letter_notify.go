package nodeproto

// Closed rejection families for a dead-lettered worker report alert.
// Kept in nodeproto so nodeclient, node and hub share the exact wire vocabulary
// without coupling hub to nodeclient.
const (
	DeadLetterClassDeliveryPR  = "delivery_pr"
	DeadLetterClassCriterionPR = "criterion_pr_artifact"
	DeadLetterClassOther       = "other"
)

const deadLetterIDMax = 128

// DeadLetterTodoID names the task associated with a dead-lettered worker report.
type DeadLetterTodoID string

// DeadLetterReportID names the rejected worker report record.
type DeadLetterReportID string

// DeadLetterNotify carries the minimal closed rejection class and identifiers
// of a dead-lettered worker report so the hub can render the owner-facing alert
// in each recipient's language (falling back to the account language) instead
// of the headless node's terminal locale. It never carries report content,
// rejection reasons, URLs or local paths.
type DeadLetterNotify struct {
	Class    string             `json:"class"`
	TodoID   DeadLetterTodoID   `json:"todo_id,omitempty"`
	ReportID DeadLetterReportID `json:"report_id,omitempty"`
}

// Valid reports whether d uses a known rejection class and safe, bounded IDs.
func (d *DeadLetterNotify) Valid() bool {
	if d == nil {
		return false
	}
	switch d.Class {
	case DeadLetterClassDeliveryPR, DeadLetterClassCriterionPR, DeadLetterClassOther:
	default:
		return false
	}
	return validDeadLetterID(string(d.TodoID)) && validDeadLetterID(string(d.ReportID))
}

func validDeadLetterID(id string) bool {
	if id == "" {
		return true
	}
	if len(id) > deadLetterIDMax {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] <= 0x20 || id[i] >= 0x7f {
			return false
		}
	}
	return true
}
