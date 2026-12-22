package app

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/stats"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/weigh"
)

// What the extension keeps in its data directory (store's file names).

// versionEntry is one revision in the local version log: what changed and how.
type versionEntry struct {
	Revision   int64     `json:"revision"`
	At         time.Time `json:"at"`
	How        string    `json:"how"` // save, edit, proposal, bindings, rollback, retire, outside
	Summary    string    `json:"summary"`
	ApprovalID string    `json:"approval_id,omitempty"`
	Cards      []cardRef `json:"cards,omitempty"`
}

type cardRef struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version int64  `json:"version"`
}

// maxVersions bounds the local log (the hub keeps every revision; the log only adds the why).
const maxVersions = 50

// pendingSave is a proposal waiting for the owner's answer on the phone.
type pendingSave struct {
	ApprovalID string    `json:"approval_id"`
	At         time.Time `json:"at"`
	Base       int64     `json:"base"`
	How        string    `json:"how"`
	Summary    string    `json:"summary"`
	Drafts     []string  `json:"drafts,omitempty"`
	Proposals  []string  `json:"proposals,omitempty"`
	Status     string    `json:"status"` // pending, applied, declined, expired, failed
	Revision   int64     `json:"revision,omitempty"`
	Reason     string    `json:"reason,omitempty"`
}

// watermarks are how far the scans have read.
type watermarks struct {
	// Assistant is each conversation's last owner message read.
	Assistant map[string]time.Time `json:"assistant,omitempty"`
	// Chats is each chat's newest day read.
	Chats      map[string]string `json:"chats,omitempty"`
	FirstScan  time.Time         `json:"first_scan,omitzero"`
	LastScan   time.Time         `json:"last_scan,omitzero"`
	LastWeekly time.Time         `json:"last_weekly,omitzero"`
}

// toOwnerEvidence is "to me"'s classified statements (scrubbed), kept for the weekly count.
type toOwnerEvidence struct {
	Items []weigh.Item `json:"items"`
}

// maxEvidenceItems bounds the kept statements (the newest stay).
const maxEvidenceItems = 3000

// asOwnerEvidence is one outward card's sample (scrubbed, from its own setting only) and its measurements.
type asOwnerEvidence struct {
	Lines    []stats.Line             `json:"lines"`
	Profiles map[string]stats.Profile `json:"profiles,omitempty"`
}

// maxSampleLines bounds the sample the model reads and the evidence kept.
const maxSampleLines = 300

// holdLine is one of the owner's real lines held out of the drafting for the blind test (scrubbed).
type holdLine struct {
	Text    string `json:"text"`
	Prev    string `json:"prev,omitempty"`
	Kind    string `json:"kind"`
	Setting string `json:"setting,omitempty"`
	Lang    string `json:"lang"`
	Date    string `json:"date"`
}

type holdout struct {
	Lines []holdLine `json:"lines"`
}

// maxHoldout is how many lines the blind test can use per setting.
const maxHoldout = 10

// proposal is a weekly proposal: one rule new evidence supports that the card does not have.
type proposal struct {
	ID         string     `json:"id"`
	Card       string     `json:"card"` // to_owner, as_owner_casual or as_owner_formal
	Kind       string     `json:"kind"` // add or change
	Rule       cards.Rule `json:"rule"`
	Replaces   string     `json:"replaces,omitempty"`
	Key        string     `json:"key"`
	Created    time.Time  `json:"created"`
	Status     string     `json:"status"` // pending, accepted (waiting for the phone), applied, declined
	Decided    time.Time  `json:"decided,omitzero"`
	ApprovalID string     `json:"approval_id,omitempty"`
	// LongTerm marks a proposal backed by an explicit long-term instruction: it comes back even within 30 days of a
	// decline.
	LongTerm bool `json:"long_term,omitempty"`
}

type proposals struct {
	Items []proposal `json:"items"`
}

// declineQuiet is how long a declined proposal stays quiet.
const declineQuiet = 30 * 24 * time.Hour

// scanReport is the last scan's record, for the tools and the page.
type scanReport struct {
	Started  time.Time      `json:"started"`
	Finished time.Time      `json:"finished,omitzero"`
	Months   int            `json:"months"`
	Phase    string         `json:"phase"`
	Error    string         `json:"error,omitempty"`
	Counts   map[string]int `json:"counts"`
	Input    int            `json:"input_tokens"`
	Output   int            `json:"output_tokens"`
	Cards    []string       `json:"cards"`
}

func (r *scanReport) count(key string, n int) {
	if r.Counts == nil {
		r.Counts = map[string]int{}
	}
	r.Counts[key] += n
}

// blindTest is one blind test: the items in the order shown and which are real.
type blindTest struct {
	ID      string      `json:"id"`
	Created time.Time   `json:"created"`
	Setting string      `json:"setting"` // the outward card's setting: familiar or formal
	Items   []blindItem `json:"items"`
}

type blindItem struct {
	Text string `json:"text"`
	Real bool   `json:"real"`
}

func loadDraft(st *store.Store, key string) (*cards.Draft, error) {
	var d cards.Draft
	if err := st.Load(store.Card(key), &d); err != nil {
		return nil, err
	}
	if d.Key == "" {
		return nil, nil
	}
	return &d, nil
}

func loadVersions(st *store.Store) []versionEntry {
	var v []versionEntry
	_ = st.Load(store.Versions, &v)
	return v
}

func loadPending(st *store.Store) []pendingSave {
	var v []pendingSave
	_ = st.Load(store.Pending, &v)
	return v
}

func loadWatermarks(st *store.Store) watermarks {
	var w watermarks
	_ = st.Load(store.Watermarks, &w)
	if w.Assistant == nil {
		w.Assistant = map[string]time.Time{}
	}
	if w.Chats == nil {
		w.Chats = map[string]string{}
	}
	return w
}

func loadProposals(st *store.Store) proposals {
	var p proposals
	_ = st.Load(store.Proposals, &p)
	return p
}
