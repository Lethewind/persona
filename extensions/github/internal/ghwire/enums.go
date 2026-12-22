package ghwire

// ThreadState is shared by archived chats, their checkpoints and Inbox rows.
// CI notifications have no issue or pull request state.
type ThreadState string

const (
	ThreadOpen   ThreadState = "open"
	ThreadClosed ThreadState = "closed"
	ThreadMerged ThreadState = "merged"
)

func (s ThreadState) Valid() bool {
	return s == ThreadOpen || s == ThreadClosed || s == ThreadMerged
}

type ArchiveChatKind string

const (
	ArchiveIssue       ArchiveChatKind = "issue"
	ArchivePullRequest ArchiveChatKind = "pr"
)

func (k ArchiveChatKind) Valid() bool { return k == ArchiveIssue || k == ArchivePullRequest }

type ArchiveMessageType string

const (
	ArchiveText   ArchiveMessageType = "TEXT"
	ArchiveSystem ArchiveMessageType = "SYSTEM"
)

func (t ArchiveMessageType) Valid() bool { return t == ArchiveText || t == ArchiveSystem }

// SubjectType names the GitHub subjects known to the connector. JSON decoding
// preserves unfamiliar subjects so the notification rules can still read them.
type SubjectType string

const (
	SubjectIssue       SubjectType = "Issue"
	SubjectPullRequest SubjectType = "PullRequest"
	SubjectCheckSuite  SubjectType = "CheckSuite"
	SubjectRelease     SubjectType = "Release"
	SubjectDiscussion  SubjectType = "Discussion"
)

func (t SubjectType) Valid() bool {
	switch t {
	case SubjectIssue, SubjectPullRequest, SubjectCheckSuite, SubjectRelease, SubjectDiscussion:
		return true
	}
	return false
}

type InboxKind string

const (
	InboxReviewRequested InboxKind = "review_requested"
	InboxMention         InboxKind = "mention"
	InboxTeamMention     InboxKind = "team_mention"
	InboxAssign          InboxKind = "assign"
	InboxAuthor          InboxKind = "author"
	InboxCIFailed        InboxKind = "ci_failed"
)

func (k InboxKind) Valid() bool {
	switch k {
	case InboxReviewRequested, InboxMention, InboxTeamMention, InboxAssign, InboxAuthor, InboxCIFailed:
		return true
	}
	return false
}

// ReviewState is the state returned by the pull request reviews endpoint.
type ReviewState string

const (
	ReviewApproved         ReviewState = "APPROVED"
	ReviewChangesRequested ReviewState = "CHANGES_REQUESTED"
	ReviewCommented        ReviewState = "COMMENTED"
	ReviewDismissed        ReviewState = "DISMISSED"
	ReviewPending          ReviewState = "PENDING"
)

func (s ReviewState) Valid() bool {
	switch s {
	case ReviewApproved, ReviewChangesRequested, ReviewCommented, ReviewDismissed, ReviewPending:
		return true
	}
	return false
}
