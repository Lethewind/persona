package provenance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// EnvGuardMode configures the unattended overwrite guard ("observe" default, or "enforce").
const EnvGuardMode = "PERSONA_PROVENANCE_GUARD_MODE"

var (
	ErrUnavailable    = errors.New("artifact provenance store is unavailable")
	ErrNotFound       = errors.New("artifact provenance record not found")
	ErrConflict       = errors.New("artifact provenance conflict")
	ErrDigestMismatch = errors.New("artifact provenance digest verification failed")
	ErrInvalidRequest = errors.New("invalid artifact provenance request")
)

// GuardMode resolves the active overwrite guard mode from PERSONA_PROVENANCE_GUARD_MODE.
func GuardMode() assistantwire.ProvenanceGuardMode {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(EnvGuardMode)), string(assistantwire.ProvenanceGuardEnforce)) {
		return assistantwire.ProvenanceGuardEnforce
	}
	return assistantwire.ProvenanceGuardObserve
}

// Store is the Postgres persistence subset provenance requires (*db.DB implements it).
type Store interface {
	VerifyWriterLease(context.Context) error
	AppendArtifactProvenanceVersion(context.Context, db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceVersion, error)
	LatestArtifactProvenanceVersion(context.Context, assistantwire.ProvenanceArtifactID) (assistantwire.ArtifactProvenanceVersion, error)
	GetArtifactProvenanceVersion(context.Context, assistantwire.ProvenanceArtifactID, int64) (assistantwire.ArtifactProvenanceVersion, error)
	ListArtifactProvenanceArtifacts(context.Context, db.ArtifactProvenanceFilter) ([]assistantwire.ArtifactProvenanceVersion, error)
	ListArtifactProvenanceHistory(context.Context, assistantwire.ProvenanceArtifactID, int) ([]assistantwire.ArtifactProvenanceVersion, error)
	CreateArtifactProvenanceStaged(context.Context, db.ArtifactProvenanceStageCreate) (assistantwire.ArtifactProvenanceStaged, error)
	GetArtifactProvenanceStaged(context.Context, assistantwire.ProvenanceStageID) (assistantwire.ArtifactProvenanceStaged, error)
	ListArtifactProvenanceStaged(context.Context, assistantwire.ProvenanceStageStatus, int) ([]assistantwire.ArtifactProvenanceStaged, error)
	DecideArtifactProvenanceStaged(context.Context, assistantwire.ProvenanceStageID, assistantwire.ProvenanceStageStatus, assistantwire.ProvenanceStageStatus, string) (assistantwire.ArtifactProvenanceStaged, error)
	ApproveAndAppendArtifactProvenanceStaged(context.Context, assistantwire.ProvenanceStageID, string, db.ArtifactProvenanceAppend) (assistantwire.ArtifactProvenanceStaged, assistantwire.ArtifactProvenanceVersion, error)
}

// StoreOf extracts the durable provenance store when raw supports it.
func StoreOf(raw any) (Store, bool) {
	st, ok := raw.(Store)
	return st, ok && st != nil
}

// Host is the narrow set of assistant capabilities provenance needs to serve HTTP routes,
// persist versions, restore targets, and trigger fleet skill re-sync.
type Host interface {
	platform.Routes
	Store() platform.Store
	Logf(format string, args ...any)
	MemoryOp(ctx context.Context, op map[string]any, out any) error
	RestoreSkill(ctx context.Context, scope, name, content string) error
	RestoreRulebook(ctx context.Context, slug, content string) (string, error)
	ResyncSkills(ctx context.Context)
}

type boundHost struct {
	base            platform.Base
	routes          platform.Routes
	memoryOp        func(context.Context, map[string]any, any) error
	restoreSkill    func(context.Context, string, string, string) error
	restoreRulebook func(context.Context, string, string) (string, error)
	resyncSkills    func(context.Context)
}

// NewHost binds a platform.Base and narrow restore/resync callbacks to Host.
func NewHost(
	base platform.Base,
	routes platform.Routes,
	memoryOp func(context.Context, map[string]any, any) error,
	restoreSkill func(context.Context, string, string, string) error,
	restoreRulebook func(context.Context, string, string) (string, error),
	resyncSkills func(context.Context),
) Host {
	return boundHost{
		base:            base,
		routes:          routes,
		memoryOp:        memoryOp,
		restoreSkill:    restoreSkill,
		restoreRulebook: restoreRulebook,
		resyncSkills:    resyncSkills,
	}
}

func (h boundHost) Store() platform.Store {
	if h.base == nil {
		return nil
	}
	return h.base.Store()
}

func (h boundHost) Logf(format string, args ...any) {
	if h.base != nil {
		h.base.Logf(format, args...)
	}
}

func (h boundHost) MemoryOp(ctx context.Context, op map[string]any, out any) error {
	if h.memoryOp == nil {
		return ErrUnavailable
	}
	return h.memoryOp(ctx, op, out)
}

func (h boundHost) RestoreSkill(ctx context.Context, scope, name, content string) error {
	if h.restoreSkill == nil {
		return ErrUnavailable
	}
	return h.restoreSkill(ctx, scope, name, content)
}

func (h boundHost) RestoreRulebook(ctx context.Context, slug, content string) (string, error) {
	if h.restoreRulebook == nil {
		return "", ErrUnavailable
	}
	return h.restoreRulebook(ctx, slug, content)
}

func (h boundHost) ResyncSkills(ctx context.Context) {
	if h.resyncSkills != nil {
		h.resyncSkills(ctx)
	}
}

type skillResyncer interface {
	ResyncAgentSkills(context.Context)
}

type manifestInvalidator interface {
	InvalidateCapabilityManifest(string)
}

// ResyncFleetSkills triggers an agent-skill re-sync on ext and invalidates cached capability
// manifests on devs across all known machines.
func ResyncFleetSkills(ctx context.Context, ext any, devs any, machines []assistantwire.Device) {
	if r, ok := ext.(skillResyncer); ok && r != nil {
		r.ResyncAgentSkills(ctx)
	}
	if inv, ok := devs.(manifestInvalidator); ok && inv != nil {
		for _, m := range machines {
			if m.ID != "" {
				inv.InvalidateCapabilityManifest(m.ID)
			}
		}
	}
}

// WriteRequest describes one artifact mutation evaluated by the overwrite guard or recorded in provenance.
type WriteRequest struct {
	artifactKey assistantwire.ProvenanceArtifactID
	category    assistantwire.ArtifactKind
	scope       string
	name        string
	origin      assistantwire.ProvenanceSource
	author      string
	machine     wireids.MachineID
	sessionRef  string
	lineage     assistantwire.ProvenanceLineageID
	content     string
	reason      string
	note        string
}

// NewWriteRequest constructs a normalized WriteRequest with a canonical ArtifactID.
func NewWriteRequest(kind assistantwire.ArtifactKind, scope, name string, source assistantwire.ProvenanceSource, content string) WriteRequest {
	s := normalizeScope(scope)
	n := strings.TrimSpace(name)
	return WriteRequest{
		artifactKey: assistantwire.BuildProvenanceArtifactID(kind, s, n),
		category:    kind,
		scope:       s,
		name:        n,
		origin:      source,
		content:     content,
	}
}

func (r WriteRequest) WithArtifactID(id assistantwire.ProvenanceArtifactID) WriteRequest {
	if strings.TrimSpace(string(id)) != "" {
		r.artifactKey = assistantwire.ProvenanceArtifactID(strings.TrimSpace(string(id)))
	}
	return r
}

func (r WriteRequest) WithAuthor(author string) WriteRequest {
	r.author = strings.TrimSpace(author)
	return r
}

func (r WriteRequest) WithMachine(machine wireids.MachineID) WriteRequest {
	r.machine = wireids.MachineID(strings.TrimSpace(string(machine)))
	return r
}

func (r WriteRequest) WithSessionRef(ref string) WriteRequest {
	r.sessionRef = strings.TrimSpace(ref)
	return r
}

func (r WriteRequest) WithLineage(lineage assistantwire.ProvenanceLineageID) WriteRequest {
	r.lineage = assistantwire.ProvenanceLineageID(strings.TrimSpace(string(lineage)))
	return r
}

func (r WriteRequest) WithReason(reason string) WriteRequest {
	r.reason = strings.TrimSpace(reason)
	return r
}

func (r WriteRequest) WithNote(note string) WriteRequest {
	r.note = strings.TrimSpace(note)
	return r
}

// ArtifactID returns the canonical artifact identifier.
func (r WriteRequest) ArtifactID() assistantwire.ProvenanceArtifactID { return r.artifactKey }

// GuardDecision reports whether an automated write may proceed directly or was staged in enforce mode.
type GuardDecision struct {
	allowed     bool
	wouldBlock  bool
	baseVersion int64
	baseDigest  string
	staged      assistantwire.ArtifactProvenanceStaged
}

func (d GuardDecision) Allowed() bool                                  { return d.allowed }
func (d GuardDecision) WouldBlock() bool                               { return d.wouldBlock }
func (d GuardDecision) BaseVersion() int64                             { return d.baseVersion }
func (d GuardDecision) BaseDigest() string                             { return d.baseDigest }
func (d GuardDecision) Staged() assistantwire.ArtifactProvenanceStaged { return d.staged }

// GuardAutomatedWrite checks whether an automated write targets an owner-pinned artifact.
// In observe mode it allows the write and logs a structured would_block warning.
// In enforce mode it blocks the direct write and persists a pending staged proposal.
func GuardAutomatedWrite(ctx context.Context, store Store, req WriteRequest, logf func(string, ...any)) (GuardDecision, error) {
	return guardAutomatedWriteMode(ctx, store, req, GuardMode(), logf)
}

func guardAutomatedWriteMode(
	ctx context.Context,
	store Store,
	req WriteRequest,
	mode assistantwire.ProvenanceGuardMode,
	logf func(string, ...any),
) (GuardDecision, error) {
	if store == nil || !req.origin.IsStagedSource() {
		return GuardDecision{allowed: true}, nil
	}
	latest, err := store.LatestArtifactProvenanceVersion(ctx, req.artifactKey)
	if errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return GuardDecision{allowed: true}, nil
	}
	if err != nil {
		return GuardDecision{}, err
	}
	if !latest.PinnedOwner && !latest.Source.IsOwner() {
		return GuardDecision{allowed: true, baseVersion: latest.Version, baseDigest: latest.ContentDigest}, nil
	}
	if mode == assistantwire.ProvenanceGuardEnforce {
		reason := req.reason
		if reason == "" {
			reason = "blocked automated overwrite of owner-pinned artifact"
		}
		staged, err := store.CreateArtifactProvenanceStaged(ctx, db.ArtifactProvenanceStageCreate{
			ArtifactID:      req.artifactKey,
			ArtifactKind:    req.category,
			Scope:           req.scope,
			Name:            req.name,
			Source:          req.origin,
			BaseVersion:     latest.Version,
			BaseDigest:      latest.ContentDigest,
			ProposedContent: req.content,
			Author:          req.author,
			MachineID:       req.machine,
			SessionRef:      req.sessionRef,
			LineageID:       req.lineage,
			Reason:          reason,
		})
		if err != nil {
			return GuardDecision{}, err
		}
		if logf != nil {
			logf("provenance guard blocked artifact=%s kind=%s base_version=%d source=%s stage=%s mode=enforce",
				req.artifactKey, req.category, latest.Version, req.origin, staged.StageID)
		}
		return GuardDecision{
			allowed:     false,
			wouldBlock:  true,
			baseVersion: latest.Version,
			baseDigest:  latest.ContentDigest,
			staged:      staged,
		}, nil
	}
	if logf != nil {
		logf("provenance guard would_block artifact=%s kind=%s base_version=%d source=%s mode=observe",
			req.artifactKey, req.category, latest.Version, req.origin)
	}
	return GuardDecision{
		allowed:     true,
		wouldBlock:  true,
		baseVersion: latest.Version,
		baseDigest:  latest.ContentDigest,
	}, nil
}

// RecordVersion appends an immutable version snapshot for req when store is non-nil.
func RecordVersion(ctx context.Context, store Store, req WriteRequest) (assistantwire.ArtifactProvenanceVersion, error) {
	if store == nil {
		return assistantwire.ArtifactProvenanceVersion{}, nil
	}
	return store.AppendArtifactProvenanceVersion(ctx, db.ArtifactProvenanceAppend{
		ArtifactID:   req.artifactKey,
		ArtifactKind: req.category,
		Scope:        req.scope,
		Name:         req.name,
		Source:       req.origin,
		PinnedOwner:  req.origin.IsOwner(),
		Author:       req.author,
		MachineID:    req.machine,
		SessionRef:   req.sessionRef,
		LineageID:    req.lineage,
		ContentText:  req.content,
		Note:         req.note,
	})
}

type artifactLockEntry struct {
	mu   sync.Mutex
	refs int
}

// Service orchestrates provenance queries, overwrite guard enforcement, staged approvals, and rollback.
type Service struct {
	host   Host
	modeFn func() assistantwire.ProvenanceGuardMode
	mu     sync.Mutex
	locks  map[assistantwire.ProvenanceArtifactID]*artifactLockEntry
}

// New creates a Service backed by host.
func New(host Host) *Service {
	return &Service{
		host:   host,
		modeFn: GuardMode,
		locks:  map[assistantwire.ProvenanceArtifactID]*artifactLockEntry{},
	}
}

// WithGuardMode overrides the guard mode lookup (intended for deterministic tests).
func (s *Service) WithGuardMode(fn func() assistantwire.ProvenanceGuardMode) *Service {
	if fn != nil {
		s.modeFn = fn
	}
	return s
}

func (s *Service) guardMode() assistantwire.ProvenanceGuardMode {
	if s.modeFn != nil {
		return s.modeFn()
	}
	return GuardMode()
}

func (s *Service) store() Store {
	if s.host == nil {
		return nil
	}
	st, _ := StoreOf(s.host.Store())
	return st
}

func (s *Service) lockArtifact(id assistantwire.ProvenanceArtifactID) func() {
	s.mu.Lock()
	if s.locks == nil {
		s.locks = map[assistantwire.ProvenanceArtifactID]*artifactLockEntry{}
	}
	entry := s.locks[id]
	if entry == nil {
		entry = &artifactLockEntry{}
		s.locks[id] = entry
	}
	entry.refs++
	s.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.mu.Lock()
		entry.refs--
		if entry.refs == 0 && s.locks[id] == entry {
			delete(s.locks, id)
		}
		s.mu.Unlock()
	}
}

func validateTextParam(val string, maxLen int, required bool) error {
	if strings.ContainsRune(val, 0) {
		return ErrInvalidRequest
	}
	if required && val == "" {
		return ErrInvalidRequest
	}
	if len(val) > maxLen {
		return ErrInvalidRequest
	}
	return nil
}

// List returns the latest version summary of all tracked artifacts matching filter.
func (s *Service) List(ctx context.Context, filter db.ArtifactProvenanceFilter) (assistantwire.ProvenanceListResponse, error) {
	st := s.store()
	if st == nil {
		return assistantwire.ProvenanceListResponse{}, ErrUnavailable
	}
	if err := validateTextParam(strings.TrimSpace(filter.Scope), 256, false); err != nil {
		return assistantwire.ProvenanceListResponse{}, err
	}
	if err := validateTextParam(strings.TrimSpace(filter.Name), 256, false); err != nil {
		return assistantwire.ProvenanceListResponse{}, err
	}
	items, err := st.ListArtifactProvenanceArtifacts(ctx, filter)
	if err != nil {
		return assistantwire.ProvenanceListResponse{}, err
	}
	if items == nil {
		items = []assistantwire.ArtifactProvenanceVersion{}
	}
	return assistantwire.ProvenanceListResponse{GuardMode: s.guardMode(), Items: items}, nil
}

// History returns the append-only version history for artifactID, newest first.
func (s *Service) History(ctx context.Context, artifactID assistantwire.ProvenanceArtifactID, limit int) (assistantwire.ProvenanceHistoryResponse, error) {
	st := s.store()
	if st == nil {
		return assistantwire.ProvenanceHistoryResponse{}, ErrUnavailable
	}
	id := assistantwire.ProvenanceArtifactID(strings.TrimSpace(string(artifactID)))
	if err := validateTextParam(string(id), 256, true); err != nil {
		return assistantwire.ProvenanceHistoryResponse{}, err
	}
	versions, err := st.ListArtifactProvenanceHistory(ctx, id, limit)
	if err != nil {
		return assistantwire.ProvenanceHistoryResponse{}, err
	}
	if len(versions) == 0 {
		return assistantwire.ProvenanceHistoryResponse{}, ErrNotFound
	}
	return assistantwire.ProvenanceHistoryResponse{ArtifactID: id, GuardMode: s.guardMode(), Versions: versions}, nil
}

// ListStaged lists staged automated writes, optionally filtered by status.
func (s *Service) ListStaged(ctx context.Context, status assistantwire.ProvenanceStageStatus, limit int) (assistantwire.ProvenanceStagedListResponse, error) {
	st := s.store()
	if st == nil {
		return assistantwire.ProvenanceStagedListResponse{}, ErrUnavailable
	}
	if status != "" && !status.Valid() {
		return assistantwire.ProvenanceStagedListResponse{}, ErrInvalidRequest
	}
	items, err := st.ListArtifactProvenanceStaged(ctx, status, limit)
	if err != nil {
		return assistantwire.ProvenanceStagedListResponse{}, err
	}
	if items == nil {
		items = []assistantwire.ArtifactProvenanceStaged{}
	}
	return assistantwire.ProvenanceStagedListResponse{GuardMode: s.guardMode(), Items: items}, nil
}

// Rollback verifies the manager writer lease, restores target_version to the live target first
// (and triggers skill re-sync when applicable), and only after target restoration succeeds appends
// a new owner_rollback version under optimistic CAS.
func (s *Service) Rollback(ctx context.Context, artifactID assistantwire.ProvenanceArtifactID, req assistantwire.ProvenanceRollbackRequest) (assistantwire.ProvenanceRollbackResponse, error) {
	st := s.store()
	if st == nil {
		return assistantwire.ProvenanceRollbackResponse{}, ErrUnavailable
	}
	id := assistantwire.ProvenanceArtifactID(strings.TrimSpace(string(artifactID)))
	if err := validateTextParam(string(id), 256, true); err != nil || req.ExpectedVersion <= 0 || req.TargetVersion <= 0 {
		return assistantwire.ProvenanceRollbackResponse{}, ErrInvalidRequest
	}
	note := strings.TrimSpace(req.Note)
	if err := validateTextParam(note, 1024, false); err != nil {
		return assistantwire.ProvenanceRollbackResponse{}, err
	}
	unlock := s.lockArtifact(id)
	defer unlock()

	if err := st.VerifyWriterLease(ctx); err != nil {
		return assistantwire.ProvenanceRollbackResponse{}, err
	}
	latest, err := st.LatestArtifactProvenanceVersion(ctx, id)
	if errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return assistantwire.ProvenanceRollbackResponse{}, ErrNotFound
	}
	if err != nil {
		return assistantwire.ProvenanceRollbackResponse{}, err
	}
	if latest.Version != req.ExpectedVersion {
		return assistantwire.ProvenanceRollbackResponse{}, ErrConflict
	}
	target, err := st.GetArtifactProvenanceVersion(ctx, id, req.TargetVersion)
	if errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return assistantwire.ProvenanceRollbackResponse{}, ErrNotFound
	}
	if err != nil {
		return assistantwire.ProvenanceRollbackResponse{}, err
	}
	if db.ArtifactContentDigest(target.ContentText) != target.ContentDigest {
		return assistantwire.ProvenanceRollbackResponse{}, ErrDigestMismatch
	}
	appliedContent, err := s.applyTarget(ctx, target.ArtifactKind, target.Scope, target.Name, target.ContentText)
	if err != nil {
		return assistantwire.ProvenanceRollbackResponse{}, err
	}
	resynced := false
	if target.ArtifactKind == assistantwire.ArtifactKindSharedSkill {
		s.host.ResyncSkills(ctx)
		resynced = true
	}
	if note == "" {
		note = "owner rollback"
	}
	appended, err := st.AppendArtifactProvenanceVersion(ctx, db.ArtifactProvenanceAppend{
		ArtifactID:          id,
		ArtifactKind:        target.ArtifactKind,
		Scope:               target.Scope,
		Name:                target.Name,
		Source:              assistantwire.ProvenanceSourceOwnerRollback,
		PinnedOwner:         true,
		Author:              "owner",
		MachineID:           target.MachineID,
		ContentDigest:       db.ArtifactContentDigest(appliedContent),
		ContentText:         appliedContent,
		RestoredFromVersion: target.Version,
		Note:                note,
		ExpectedVersion:     req.ExpectedVersion,
	})
	if errors.Is(err, db.ErrArtifactVersionConflict) {
		return assistantwire.ProvenanceRollbackResponse{}, ErrConflict
	}
	if err != nil {
		return assistantwire.ProvenanceRollbackResponse{}, err
	}
	return assistantwire.ProvenanceRollbackResponse{Version: appended, Resynced: resynced}, nil
}

// ApproveStaged verifies a pending staged write, checks writer-lease validity and base-version freshness,
// applies it to the live target first, and atomically marks it approved while appending the resulting version.
func (s *Service) ApproveStaged(ctx context.Context, stageID assistantwire.ProvenanceStageID, req assistantwire.ProvenanceStageDecisionRequest) (assistantwire.ProvenanceStageDecisionResponse, error) {
	st := s.store()
	if st == nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrUnavailable
	}
	id := assistantwire.ProvenanceStageID(strings.TrimSpace(string(stageID)))
	if err := validateTextParam(string(id), 128, true); err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	decidedBy := strings.TrimSpace(req.DecidedBy)
	if err := validateTextParam(decidedBy, 256, false); err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	note := strings.TrimSpace(req.Note)
	if err := validateTextParam(note, 1024, false); err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	staged, err := st.GetArtifactProvenanceStaged(ctx, id)
	if errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrNotFound
	}
	if err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	if err := validateTextParam(string(staged.ArtifactID), 256, true); err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	unlock := s.lockArtifact(staged.ArtifactID)
	defer unlock()

	staged, err = st.GetArtifactProvenanceStaged(ctx, id)
	if errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrNotFound
	}
	if err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	if staged.Status != assistantwire.ProvenanceStagePending {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrConflict
	}
	if db.ArtifactContentDigest(staged.ProposedContent) != staged.ProposedDigest {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrDigestMismatch
	}
	if err := st.VerifyWriterLease(ctx); err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	if staged.BaseVersion > 0 {
		latest, lerr := st.LatestArtifactProvenanceVersion(ctx, staged.ArtifactID)
		if errors.Is(lerr, db.ErrArtifactProvenanceNotFound) {
			return assistantwire.ProvenanceStageDecisionResponse{}, ErrConflict
		}
		if lerr != nil {
			return assistantwire.ProvenanceStageDecisionResponse{}, lerr
		}
		if latest.Version != staged.BaseVersion || (staged.BaseDigest != "" && latest.ContentDigest != staged.BaseDigest) {
			return assistantwire.ProvenanceStageDecisionResponse{}, ErrConflict
		}
	}
	appliedContent, err := s.applyTarget(ctx, staged.ArtifactKind, staged.Scope, staged.Name, staged.ProposedContent)
	if err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	if staged.ArtifactKind == assistantwire.ArtifactKindSharedSkill {
		s.host.ResyncSkills(ctx)
	}
	if decidedBy == "" {
		decidedBy = "owner"
	}
	if note == "" {
		note = "approved staged " + string(id)
	}
	decided, appended, err := st.ApproveAndAppendArtifactProvenanceStaged(ctx, id, decidedBy, db.ArtifactProvenanceAppend{
		ArtifactID:      staged.ArtifactID,
		ArtifactKind:    staged.ArtifactKind,
		Scope:           staged.Scope,
		Name:            staged.Name,
		Source:          staged.Source,
		PinnedOwner:     false,
		Author:          staged.Author,
		MachineID:       staged.MachineID,
		SessionRef:      staged.SessionRef,
		LineageID:       staged.LineageID,
		ContentDigest:   db.ArtifactContentDigest(appliedContent),
		ContentText:     appliedContent,
		Note:            note,
		ExpectedVersion: staged.BaseVersion,
	})
	if errors.Is(err, db.ErrArtifactStagedAlreadyDecided) || errors.Is(err, db.ErrArtifactVersionConflict) {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrConflict
	}
	if errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrNotFound
	}
	if err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	return assistantwire.ProvenanceStageDecisionResponse{Staged: decided, Applied: &appended}, nil
}

// RejectStaged transitions a pending staged write to rejected without touching any disk or node target.
func (s *Service) RejectStaged(ctx context.Context, stageID assistantwire.ProvenanceStageID, req assistantwire.ProvenanceStageDecisionRequest) (assistantwire.ProvenanceStageDecisionResponse, error) {
	st := s.store()
	if st == nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrUnavailable
	}
	id := assistantwire.ProvenanceStageID(strings.TrimSpace(string(stageID)))
	if err := validateTextParam(string(id), 128, true); err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	decidedBy := strings.TrimSpace(req.DecidedBy)
	if err := validateTextParam(decidedBy, 256, false); err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	if err := validateTextParam(strings.TrimSpace(req.Note), 1024, false); err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	staged, err := st.GetArtifactProvenanceStaged(ctx, id)
	if errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrNotFound
	}
	if err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	if err := validateTextParam(string(staged.ArtifactID), 256, true); err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	unlock := s.lockArtifact(staged.ArtifactID)
	defer unlock()

	if decidedBy == "" {
		decidedBy = "owner"
	}
	decided, err := st.DecideArtifactProvenanceStaged(ctx, id, assistantwire.ProvenanceStagePending, assistantwire.ProvenanceStageRejected, decidedBy)
	if errors.Is(err, db.ErrArtifactStagedAlreadyDecided) {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrConflict
	}
	if errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrNotFound
	}
	if err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	return assistantwire.ProvenanceStageDecisionResponse{Staged: decided}, nil
}

const dreamIndexEntry = "- [User preferences and corrections](dreaming.md) — Background summary of stable preferences and corrections"

func (s *Service) ensureDreamIndex(ctx context.Context, scope string) error {
	var listed struct {
		Files []struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"files"`
	}
	if err := s.host.MemoryOp(ctx, map[string]any{
		"op":    "list",
		"names": []string{"MEMORY.md"},
		"space": spaceForScope(scope),
	}, &listed); err != nil {
		return err
	}
	var current string
	for _, f := range listed.Files {
		if f.Name == "MEMORY.md" {
			current = f.Content
			break
		}
	}
	if strings.Contains(current, "(dreaming.md)") {
		return nil
	}
	updated := strings.TrimRight(current, "\r\n")
	if updated != "" {
		updated += "\n"
	}
	updated += dreamIndexEntry + "\n"
	if len(updated) > 24<<10 {
		return nil
	}
	return s.host.MemoryOp(ctx, map[string]any{
		"op":      "write",
		"name":    "MEMORY.md",
		"content": updated,
		"space":   spaceForScope(scope),
	}, nil)
}

func (s *Service) applyTarget(ctx context.Context, kind assistantwire.ArtifactKind, scope, name, content string) (string, error) {
	switch kind {
	case assistantwire.ArtifactKindMemoryFile:
		if content == "" {
			if err := s.host.MemoryOp(ctx, map[string]any{
				"op":    "delete",
				"name":  name,
				"space": spaceForScope(scope),
			}, nil); err != nil {
				return "", err
			}
			return "", nil
		}
		if name == "dreaming.md" && spaceForScope(scope) == "" {
			if err := s.ensureDreamIndex(ctx, scope); err != nil {
				return "", err
			}
		}
		if err := s.host.MemoryOp(ctx, map[string]any{
			"op":      "write",
			"name":    name,
			"content": content,
			"space":   spaceForScope(scope),
		}, nil); err != nil {
			return "", err
		}
		return content, nil
	case assistantwire.ArtifactKindSharedSkill:
		if strings.TrimSpace(content) == "" {
			return "", fmt.Errorf("%w: cannot restore empty shared_skill tombstone version", ErrInvalidRequest)
		}
		if err := s.host.RestoreSkill(ctx, scope, name, content); err != nil {
			return "", err
		}
		return content, nil
	case assistantwire.ArtifactKindRulebook:
		if strings.TrimSpace(content) == "" {
			return "", fmt.Errorf("%w: cannot restore empty rulebook snapshot", ErrInvalidRequest)
		}
		return s.host.RestoreRulebook(ctx, name, content)
	case assistantwire.ArtifactKindProjectLesson:
		return "", fmt.Errorf("%w: project_lesson target restore is not supported", ErrInvalidRequest)
	default:
		return "", ErrInvalidRequest
	}
}

func normalizeScope(scope string) string {
	s := strings.TrimSpace(scope)
	if s == "" {
		return "default"
	}
	return s
}

func spaceForScope(scope string) string {
	s := strings.TrimSpace(scope)
	if s == "" || s == "default" {
		return ""
	}
	return s
}

func isOfflineError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, apierr.ErrReconnecting) ||
		errors.Is(err, assistantwire.ErrNoDevice) || errors.Is(err, rpc.ErrNotSent) ||
		errors.Is(err, rpc.ErrClosed) || errors.Is(err, rpc.ErrSuspended) {
		return true
	}
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == assistantwire.CodeMachineOffline || re.Code == assistantwire.CodeNoDevice || re.Code == proto.CodeNoMachine) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "offline") || strings.Contains(msg, "no machine") || strings.Contains(msg, "no assistant machine")
}
