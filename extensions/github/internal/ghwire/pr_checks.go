package ghwire

type CheckStatus string

const (
	CheckQueued    CheckStatus = "queued"
	CheckRunning   CheckStatus = "in_progress"
	CheckCompleted CheckStatus = "completed"
	CheckWaiting   CheckStatus = "waiting"
	CheckRequested CheckStatus = "requested"
	CheckPending   CheckStatus = "pending"
)

func (s CheckStatus) Valid() bool {
	switch s {
	case CheckQueued, CheckRunning, CheckCompleted, CheckWaiting, CheckRequested, CheckPending:
		return true
	}
	return false
}

type CommitState string

const (
	CommitPending CommitState = "pending"
	CommitSuccess CommitState = "success"
	CommitFailure CommitState = "failure"
	CommitError   CommitState = "error"
)

func (s CommitState) Valid() bool {
	return s == CommitPending || s == CommitSuccess || s == CommitFailure || s == CommitError
}

// SnapshotV1 omits job logs and all other untrusted REST fields. Both lists
// must be present, including when a commit has no checks.
type SnapshotV1 struct {
	Version   int              `json:"version"`
	Host      string           `json:"host"`
	Repo      string           `json:"repo"`
	Number    int              `json:"number"`
	Head      string           `json:"head"`
	HeadAfter string           `json:"head_after"`
	Complete  bool             `json:"complete"`
	CheckRuns []SnapshotRun    `json:"check_runs"`
	Statuses  []SnapshotStatus `json:"statuses"`
}

type SnapshotRun struct {
	ID         int64       `json:"id"`
	Name       string      `json:"name"`
	Status     CheckStatus `json:"status"`
	Conclusion string      `json:"conclusion"`
}

type SnapshotStatus struct {
	Context string      `json:"context"`
	State   CommitState `json:"state"`
}
