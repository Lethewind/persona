package entry

import "slices"

// StancePlaceRef mirrors the closed wire MemoryPlaceRef schema (kind/id/name)
// without importing internal/settle so internal/entry remains dependency-free.
type StancePlaceRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// StanceWhereView is the read-only applicability location projection for an
// exported stance or domain principle, aligned to the closed MemoryWhere schema.
type StanceWhereView struct {
	Mode       string           `json:"mode"`
	Places     []StancePlaceRef `json:"places,omitempty"`
	Excluded   []StancePlaceRef `json:"excluded,omitempty"`
	Reincluded []StancePlaceRef `json:"reincluded,omitempty"`
}

// Clone returns a deep copy of w.
func (w *StanceWhereView) Clone() *StanceWhereView {
	if w == nil {
		return nil
	}
	return &StanceWhereView{
		Mode:       w.Mode,
		Places:     slices.Clone(w.Places),
		Excluded:   slices.Clone(w.Excluded),
		Reincluded: slices.Clone(w.Reincluded),
	}
}

// StanceExportView is the immutable read-only projection of a stance or domain
// principle record handed from Curator.Publish() / Live.Snapshot().Stances to
// memsrc so memsrc never imports internal/stance or touches stances-state.json.
type StanceExportView struct {
	ID              string           `json:"id"`
	Layer           string           `json:"layer"`    // "stance" | "domain_principle"
	Domain          string           `json:"domain"`   // "work" | "life" | "health" | "general"
	Topic           string           `json:"topic"`    // canonical topic
	Text            string           `json:"text"`     // compact rendered wire text
	Subjects        []string         `json:"subjects"` // topic + aliases + project:<slug> + entities + track:<domain>
	Rank            int              `json:"rank"`     // recall rank in [860, 940]
	Status          string           `json:"status"`   // wire status ("active")
	Supersedes      string           `json:"supersedes,omitempty"`
	OriginSpace     string           `json:"origin_space,omitempty"`
	Where           *StanceWhereView `json:"where,omitempty"`
	Executors       []string         `json:"executors,omitempty"`
	ValidFrom       string           `json:"valid_from,omitempty"`
	SourceRef       string           `json:"source_ref,omitempty"`
	UpdatedAt       string           `json:"updated_at,omitempty"`
	SpeakerVerified bool             `json:"speaker_verified"`
	Confidence      string           `json:"confidence,omitempty"`
	RecordStatus    string           `json:"record_status,omitempty"` // "active" | "tentative_unverified"
}

// Clone returns a deep copy of v safe for immutable snapshot sharing.
func (v StanceExportView) Clone() StanceExportView {
	v.Subjects = slices.Clone(v.Subjects)
	v.Where = v.Where.Clone()
	v.Executors = slices.Clone(v.Executors)
	return v
}
