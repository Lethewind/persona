package assistantwire

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// Owner-only HTTP routes for artifact provenance versioning, unattended overwrite staging, and rollback.
const (
	RouteProvenanceList         = "GET /api/v1/assistant/provenance"
	RouteProvenanceHistory      = "GET /api/v1/assistant/provenance/{id}/history"
	RouteProvenanceRollback     = "POST /api/v1/assistant/provenance/{id}/rollback"
	RouteProvenanceStagedList   = "GET /api/v1/assistant/provenance/staged"
	RouteProvenanceStageApprove = "POST /api/v1/assistant/provenance/staged/{id}/approve"
	RouteProvenanceStageReject  = "POST /api/v1/assistant/provenance/staged/{id}/reject"
)

var provenanceRoutes = []string{
	RouteProvenanceList,
	RouteProvenanceHistory,
	RouteProvenanceRollback,
	RouteProvenanceStagedList,
	RouteProvenanceStageApprove,
	RouteProvenanceStageReject,
}

func init() { Routes = append(Routes, provenanceRoutes...) }

// ProvenanceArtifactID identifies one versioned artifact (memory file, shared skill, rulebook, or lesson).
type ProvenanceArtifactID string

// ProvenanceStageID identifies one staged automated write awaiting owner review.
type ProvenanceStageID string

// ProvenanceLineageID links a provenance record to its causal lineage when present.
type ProvenanceLineageID string

// ArtifactKind identifies the artifact family stored in provenance history.
type ArtifactKind string

const (
	ArtifactKindMemoryFile    ArtifactKind = "memory_file"
	ArtifactKindSharedSkill   ArtifactKind = "shared_skill"
	ArtifactKindRulebook      ArtifactKind = "rulebook"
	ArtifactKindProjectLesson ArtifactKind = "project_lesson"
)

// Valid reports whether k is one of the defined artifact kinds.
func (k ArtifactKind) Valid() bool {
	switch k {
	case ArtifactKindMemoryFile, ArtifactKindSharedSkill, ArtifactKindRulebook, ArtifactKindProjectLesson:
		return true
	default:
		return false
	}
}

// ProvenanceSource identifies who originated an artifact version or staged write.
type ProvenanceSource string

const (
	ProvenanceSourceOwnerManual    ProvenanceSource = "owner_manual"
	ProvenanceSourceAutomatedRetro ProvenanceSource = "automated_retro"
	ProvenanceSourceSkillSync      ProvenanceSource = "skill_sync"
	ProvenanceSourceAgentProposal  ProvenanceSource = "agent_proposal"
	ProvenanceSourceOwnerRollback  ProvenanceSource = "owner_rollback"
)

// Valid reports whether s is a supported provenance source.
func (s ProvenanceSource) Valid() bool {
	switch s {
	case ProvenanceSourceOwnerManual, ProvenanceSourceAutomatedRetro, ProvenanceSourceSkillSync,
		ProvenanceSourceAgentProposal, ProvenanceSourceOwnerRollback:
		return true
	default:
		return false
	}
}

// IsOwner reports whether s represents an explicit owner-authored write or rollback.
func (s ProvenanceSource) IsOwner() bool {
	return s == ProvenanceSourceOwnerManual || s == ProvenanceSourceOwnerRollback
}

// IsStagedSource reports whether s is an automated/unattended source eligible for overwrite guarding.
func (s ProvenanceSource) IsStagedSource() bool {
	return s == ProvenanceSourceAutomatedRetro || s == ProvenanceSourceAgentProposal || s == ProvenanceSourceSkillSync
}

// ProvenanceStageStatus tracks the lifecycle state of a staged overwrite proposal.
type ProvenanceStageStatus string

const (
	ProvenanceStagePending  ProvenanceStageStatus = "pending"
	ProvenanceStageApproved ProvenanceStageStatus = "approved"
	ProvenanceStageRejected ProvenanceStageStatus = "rejected"
)

// Valid reports whether s is a supported staged status.
func (s ProvenanceStageStatus) Valid() bool {
	switch s {
	case ProvenanceStagePending, ProvenanceStageApproved, ProvenanceStageRejected:
		return true
	default:
		return false
	}
}

// ProvenanceGuardMode controls whether automated writes over owner-pinned artifacts observe or enforce staging.
type ProvenanceGuardMode string

const (
	ProvenanceGuardObserve ProvenanceGuardMode = "observe"
	ProvenanceGuardEnforce ProvenanceGuardMode = "enforce"
)

// Valid reports whether m is a supported provenance guard mode.
func (m ProvenanceGuardMode) Valid() bool {
	return m == ProvenanceGuardObserve || m == ProvenanceGuardEnforce
}

// BuildProvenanceArtifactID builds a canonical, slash-free identifier suitable for URL path segments and CLI arguments.
func BuildProvenanceArtifactID(kind ArtifactKind, scope, name string) ProvenanceArtifactID {
	s := strings.TrimSpace(scope)
	if s == "" {
		s = "default"
	}
	n := strings.TrimSpace(name)
	return ProvenanceArtifactID(string(kind) + ":" + encodeProvenanceSegment(s) + ":" + encodeProvenanceSegment(n))
}

func encodeProvenanceSegment(s string) string {
	r := strings.NewReplacer("~", "~t", "/", "~s", ":", "~c", " ", "~_", "?", "~q", "#", "~h", "%", "~p")
	return r.Replace(s)
}

func encodeScopeValue(s string) string {
	r := strings.NewReplacer("~", "~t", ",", "~m", "=", "~e", "/", "~s", ":", "~c", " ", "~_", "?", "~q", "#", "~h", "%", "~p")
	return r.Replace(s)
}

func decodeScopeValue(s string) string {
	if !strings.ContainsRune(s, '~') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '~' && i+1 < len(s) {
			switch s[i+1] {
			case 't':
				b.WriteByte('~')
			case 'm':
				b.WriteByte(',')
			case 'e':
				b.WriteByte('=')
			case 's':
				b.WriteByte('/')
			case 'c':
				b.WriteByte(':')
			case '_':
				b.WriteByte(' ')
			case 'q':
				b.WriteByte('?')
			case 'h':
				b.WriteByte('#')
			case 'p':
				b.WriteByte('%')
			default:
				b.WriteByte(s[i])
				continue
			}
			i++
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func shortScopeHash(s string, nBytes int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:nBytes])
}

// MachineArtifactScope builds a canonical, compact, URL-safe scope string for machine-local
// artifacts (memory_file and shared_skill). When cwd is non-empty, a short SHA-256 suffix
// distinguishes distinct directories on the same machine while keeping scope and artifact_id
// compact and well under 256 bytes. Global artifacts such as rulebooks keep scope "" ("default").
func MachineArtifactScope(machineID wireids.MachineID, cwd, space string) string {
	m := strings.TrimSpace(string(machineID))
	c := strings.TrimSpace(cwd)
	sp := strings.TrimSpace(space)
	if m == "" {
		if c == "" {
			if sp == "" {
				return "default"
			}
			if sp == "default" || strings.HasPrefix(sp, "machine=") || strings.HasPrefix(sp, "space=") || strings.HasPrefix(sp, "cwd=") {
				return "space=" + encodeScopeValue(sp)
			}
			return sp
		}
		if sp == "" {
			return "cwd=" + shortScopeHash(c, 6)
		}
		return "space=" + encodeScopeValue(sp) + ",cwd=" + shortScopeHash(c, 6)
	}
	encM := encodeScopeValue(m)
	if len(encodeProvenanceSegment(encM)) > 48 {
		encM = "~x" + shortScopeHash(m, 16)
	}
	var b strings.Builder
	b.WriteString("machine=")
	b.WriteString(encM)
	if sp != "" {
		b.WriteString(",space=")
		b.WriteString(encodeScopeValue(sp))
	}
	if c != "" {
		b.WriteString(",cwd=")
		b.WriteString(shortScopeHash(c, 6))
	}
	return b.String()
}

// ParseMachineArtifactScope decodes a scope built by MachineArtifactScope (or a legacy plain space scope).
// For machine-scoped scopes whose machine segment was hash-compacted (encoded segment > 48 bytes),
// machineScoped is true and machineID is empty so callers fall back to the version's stored MachineID column.
func ParseMachineArtifactScope(scope string) (machineID wireids.MachineID, space, cwdHash string, machineScoped bool) {
	s := strings.TrimSpace(scope)
	if s == "" || s == "default" {
		return "", "", "", false
	}
	if !strings.HasPrefix(s, "machine=") && !strings.HasPrefix(s, "space=") && !strings.HasPrefix(s, "cwd=") {
		return "", s, "", false
	}
	for part := range strings.SplitSeq(s, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch k {
		case "machine":
			machineScoped = true
			if !strings.HasPrefix(v, "~x") {
				machineID = wireids.MachineID(decodeScopeValue(v))
			}
		case "space":
			space = decodeScopeValue(v)
		case "cwd":
			cwdHash = v
		}
	}
	return machineID, space, cwdHash, machineScoped
}

// ArtifactProvenanceVersion is one immutable append-only snapshot of a tracked artifact.
type ArtifactProvenanceVersion struct {
	ArtifactID          ProvenanceArtifactID `json:"artifact_id"`
	Version             int64                `json:"version"`
	ArtifactKind        ArtifactKind         `json:"artifact_kind"`
	Scope               string               `json:"scope,omitempty"`
	Name                string               `json:"name"`
	Source              ProvenanceSource     `json:"source"`
	PinnedOwner         bool                 `json:"pinned_owner"`
	Author              string               `json:"author,omitempty"`
	MachineID           wireids.MachineID    `json:"machine_id,omitempty"`
	SessionRef          string               `json:"session_ref,omitempty"`
	LineageID           ProvenanceLineageID  `json:"lineage_id,omitempty"`
	PrevDigest          string               `json:"prev_digest,omitempty"`
	ContentDigest       string               `json:"content_digest"`
	ContentText         string               `json:"content_text,omitempty"`
	ContentBytes        int64                `json:"content_bytes"`
	RestoredFromVersion int64                `json:"restored_from_version,omitempty"`
	Note                string               `json:"note,omitempty"`
	CreatedAt           time.Time            `json:"created_at,omitzero"`
}

// ArtifactProvenanceStaged is one automated write intercepted by the overwrite guard in enforce mode.
type ArtifactProvenanceStaged struct {
	StageID         ProvenanceStageID     `json:"stage_id"`
	ArtifactID      ProvenanceArtifactID  `json:"artifact_id"`
	ArtifactKind    ArtifactKind          `json:"artifact_kind"`
	Scope           string                `json:"scope,omitempty"`
	Name            string                `json:"name"`
	Source          ProvenanceSource      `json:"source"`
	BaseVersion     int64                 `json:"base_version"`
	BaseDigest      string                `json:"base_digest,omitempty"`
	ProposedDigest  string                `json:"proposed_digest"`
	ProposedContent string                `json:"proposed_content,omitempty"`
	Author          string                `json:"author,omitempty"`
	MachineID       wireids.MachineID     `json:"machine_id,omitempty"`
	SessionRef      string                `json:"session_ref,omitempty"`
	LineageID       ProvenanceLineageID   `json:"lineage_id,omitempty"`
	Reason          string                `json:"reason,omitempty"`
	Status          ProvenanceStageStatus `json:"status"`
	DecidedBy       string                `json:"decided_by,omitempty"`
	CreatedAt       time.Time             `json:"created_at,omitzero"`
	DecidedAt       time.Time             `json:"decided_at,omitzero"`
}

// ProvenanceListResponse is returned by GET /api/v1/assistant/provenance.
type ProvenanceListResponse struct {
	GuardMode ProvenanceGuardMode         `json:"guard_mode"`
	Items     []ArtifactProvenanceVersion `json:"items"`
}

// ProvenanceHistoryResponse is returned by GET /api/v1/assistant/provenance/{id}/history.
type ProvenanceHistoryResponse struct {
	ArtifactID ProvenanceArtifactID        `json:"artifact_id"`
	GuardMode  ProvenanceGuardMode         `json:"guard_mode"`
	Versions   []ArtifactProvenanceVersion `json:"versions"`
}

// ProvenanceRollbackRequest is the body for POST /api/v1/assistant/provenance/{id}/rollback.
type ProvenanceRollbackRequest struct {
	ExpectedVersion int64  `json:"expected_version"`
	TargetVersion   int64  `json:"target_version"`
	Note            string `json:"note,omitempty"`
}

// ProvenanceRollbackResponse is returned by POST /api/v1/assistant/provenance/{id}/rollback.
type ProvenanceRollbackResponse struct {
	Version  ArtifactProvenanceVersion `json:"version"`
	Resynced bool                      `json:"resynced,omitempty"`
}

// ProvenanceStagedListResponse is returned by GET /api/v1/assistant/provenance/staged.
type ProvenanceStagedListResponse struct {
	GuardMode ProvenanceGuardMode        `json:"guard_mode"`
	Items     []ArtifactProvenanceStaged `json:"items"`
}

// ProvenanceStageDecisionRequest is the optional body for staged approve/reject endpoints.
type ProvenanceStageDecisionRequest struct {
	DecidedBy string `json:"decided_by,omitempty"`
	Note      string `json:"note,omitempty"`
}

// ProvenanceStageDecisionResponse is returned by staged approve/reject endpoints.
type ProvenanceStageDecisionResponse struct {
	Staged  ArtifactProvenanceStaged   `json:"staged"`
	Applied *ArtifactProvenanceVersion `json:"applied,omitempty"`
}
