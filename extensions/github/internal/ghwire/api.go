// Package wire describes GitHub REST data and the read tools' JSON inputs.
//
//persona:layer contract
package ghwire

import (
	"strings"
	"time"
)

type WorkflowStatus string

type WorkflowRun struct {
	Name       string         `json:"name"`
	Status     WorkflowStatus `json:"status"`
	Conclusion string         `json:"conclusion"`
	UpdatedAt  time.Time      `json:"updated_at"`
}

// ReadArgs is a decoded read request. SearchPath includes the query and result
// limit, and Comments already distinguishes a zero limit from an omitted one.
type ReadArgs struct {
	SearchPath string
	Code       bool
	Repo       string
	Number     int
	Comments   int
	Path       string
	Ref        string
}

// Keep the REST type names used in JSON decoder errors. These aliases let the
// connector and the standalone tools decode the same payloads directly.
type (
	User     = user
	Issue    = issue
	CodeHit  = codeHit
	Comment  = comment
	Remark   = remark
	PullInfo = pullInfo
	DiffFile = diffFile
	CheckRun = checkRun
)

type user struct {
	Login     string `json:"login"`
	Type      string `json:"type"` // User | Bot
	AvatarURL string `json:"avatar_url"`
}

func (u user) String() string {
	if u.Login == "" {
		return "(deleted user)"
	}
	return u.Login
}

func (u user) IsBot() bool { return u.Type == "Bot" || strings.HasSuffix(u.Login, "[bot]") }

type issue struct {
	Number      int                     `json:"number"`
	Title       string                  `json:"title"`
	State       string                  `json:"state"`
	User        User                    `json:"user"`
	Body        string                  `json:"body"`
	HTMLURL     string                  `json:"html_url"`
	RepoURL     string                  `json:"repository_url"`
	CreatedAt   time.Time               `json:"created_at"`
	UpdatedAt   time.Time               `json:"updated_at"`
	ClosedAt    *time.Time              `json:"closed_at"`
	Comments    int                     `json:"comments"`
	Draft       bool                    `json:"draft"`
	Labels      []struct{ Name string } `json:"labels"`
	Assignees   []User                  `json:"assignees"`
	PullRequest *struct {
		MergedAt *time.Time `json:"merged_at"`
	} `json:"pull_request"`
}

// Repo is "owner/name" of a search result (its repository_url ends with it).
func (it issue) Repo() string {
	parts := strings.Split(it.RepoURL, "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

func (it issue) DisplayState() string {
	switch {
	case it.PullRequest != nil && it.PullRequest.MergedAt != nil:
		return "merged"
	case it.Draft && it.State == "open":
		return "draft"
	}
	return it.State
}

// codeHit is one file a code search found.
type codeHit struct {
	Path       string `json:"path"`
	HTMLURL    string `json:"html_url"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

type comment struct {
	User      User      `json:"user"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	// reviews
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// remark is a comment or a review as github_read lists it, with its id and link.
type remark struct {
	ID      int64  `json:"id"`
	HTMLURL string `json:"html_url"`
	comment
	Review bool `json:"-"`
}

// At is when it was written (a review: submitted).
func (n remark) At() time.Time {
	if n.Review {
		return n.SubmittedAt
	}
	return n.CreatedAt
}

// pullInfo is what a pull request adds to its issue.
type pullInfo struct {
	Head struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state"`
	Additions      int    `json:"additions"`
	Deletions      int    `json:"deletions"`
	ChangedFiles   int    `json:"changed_files"`
	Reviewers      []User `json:"requested_reviewers"`
	Teams          []struct {
		Slug string `json:"slug"`
	} `json:"requested_teams"`
}

// diffFile is one file a pull request changes.
type diffFile struct {
	Filename  string `json:"filename"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Patch     string `json:"patch"`
	Previous  string `json:"previous_filename"`
}

// checkRun is one check of a commit.
type checkRun struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	HTMLURL     string     `json:"html_url"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	App         struct {
		Slug string `json:"slug"`
	} `json:"app"`
	Output struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}

func (r checkRun) DisplayState() string {
	if r.Status == "completed" {
		return r.Conclusion
	}
	return r.Status
}

func (r checkRun) Failed() bool {
	switch r.Conclusion {
	case "failure", "timed_out", "startup_failure", "action_required":
		return true
	}
	return false
}

// JobLog is the end of a failed Actions job's log, or why it could not be read.
type JobLog struct {
	Tail string
	Err  error `json:"-"`
}

// DisplayName marks automated authors in archived messages and Inbox rows.
func (u user) DisplayName() string {
	if u.IsBot() {
		return u.String() + " (bot)"
	}
	return u.String()
}
