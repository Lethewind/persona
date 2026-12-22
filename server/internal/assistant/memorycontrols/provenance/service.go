package provenance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// EnvGuardMode configures the unattended overwrite guard ("observe" default, or "enforce").
const EnvGuardMode = "PERSONA_PROVENANCE_GUARD_MODE"

// DeleteTombstoneNote marks a memory_file provenance version as an explicit deletion tombstone
// (distinct from a valid 0-byte empty file written via PUT/PATCH).
const DeleteTombstoneNote = "deleted:owner_tombstone"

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
	if !ok || st == nil {
		return nil, false
	}
	rv := reflect.ValueOf(st)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		if rv.IsNil() {
			return nil, false
		}
	}
	return st, true
}

// Host is the narrow set of assistant capabilities provenance needs to serve HTTP routes,
// persist versions, restore targets, and trigger fleet skill re-sync.
type Host interface {
	platform.Base
	platform.Routes
	MemoryOp(ctx context.Context, op map[string]any, out any) error
	ResolveMemoryTarget(ctx context.Context, machine, space string) (resolvedMachine, cwd string, err error)
	RestoreSkill(ctx context.Context, machine wireids.MachineID, scope, name, content string) error
	RestoreRulebook(ctx context.Context, slug, content string) (string, error)
	ResyncSkills(ctx context.Context)
}

type boundHost struct {
	platform.Base
	routes              platform.Routes
	memoryOp            func(context.Context, map[string]any, any) error
	resolveMemoryTarget func(context.Context, string, string) (string, string, error)
	restoreSkill        func(context.Context, wireids.MachineID, string, string, string) error
	restoreRulebook     func(context.Context, string, string) (string, error)
	resyncSkills        func(context.Context)
}

// NewHost binds a platform.Base and narrow restore/resync callbacks to Host.
func NewHost(
	base platform.Base,
	routes platform.Routes,
	memoryOp func(context.Context, map[string]any, any) error,
	resolveMemoryTarget func(context.Context, string, string) (string, string, error),
	restoreSkill func(context.Context, wireids.MachineID, string, string, string) error,
	restoreRulebook func(context.Context, string, string) (string, error),
	resyncSkills func(context.Context),
) Host {
	return boundHost{
		Base:                base,
		routes:              routes,
		memoryOp:            memoryOp,
		resolveMemoryTarget: resolveMemoryTarget,
		restoreSkill:        restoreSkill,
		restoreRulebook:     restoreRulebook,
		resyncSkills:        resyncSkills,
	}
}

func (h boundHost) Store() platform.Store {
	if h.Base == nil {
		return nil
	}
	return h.Base.Store()
}

func (h boundHost) Logf(format string, args ...any) {
	if h.Base != nil {
		h.Base.Logf(format, args...)
	}
}

func (h boundHost) MemoryOp(ctx context.Context, op map[string]any, out any) error {
	if h.memoryOp == nil {
		return ErrUnavailable
	}
	return h.memoryOp(ctx, op, out)
}

func (h boundHost) ResolveMemoryTarget(ctx context.Context, machine, space string) (string, string, error) {
	if h.resolveMemoryTarget == nil {
		return strings.TrimSpace(machine), "", nil
	}
	return h.resolveMemoryTarget(ctx, machine, space)
}

func (h boundHost) RestoreSkill(ctx context.Context, machine wireids.MachineID, scope, name, content string) error {
	if h.restoreSkill == nil {
		return ErrUnavailable
	}
	return h.restoreSkill(ctx, machine, scope, name, content)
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

// ResolveMemoryTarget validates space, locates the target machine (explicit or defaultMachine),
// and returns its device ID and resolved memory cwd without issuing a node RPC.
func ResolveMemoryTarget(
	ctx context.Context,
	base platform.Base,
	explicitMachine, defaultMachine, space string,
	trackKnown func(context.Context, string) bool,
	spaceCwd func(context.Context, assistantwire.Device, string) string,
	errNoMachine, errOffline error,
	badReq func(error, ...i18n.Lang) error,
) (string, string, error) {
	explicit := strings.TrimSpace(explicitMachine)
	machine := explicit
	if machine == "" {
		machine = strings.TrimSpace(defaultMachine)
	}
	d, ok := base.Device(ctx, machine)
	if !ok {
		if explicit != "" {
			return "", "", assistantwire.ErrNoDevice
		}
		return "", "", errNoMachine
	}
	if !trackKnown(ctx, space) {
		return "", "", badReq(fmt.Errorf("space %q: not a registered space", space))
	}
	cwd := spaceCwd(ctx, d, space)
	if cwd == "" {
		return "", "", errOffline
	}
	return d.ID, cwd, nil
}

// RunMemoryOp resolves the target machine (optional op["machine_id"], else defaultMachine)
// and memory cwd for op, then dispatches DeviceAssistantMemory to that node.
func RunMemoryOp(
	ctx context.Context,
	base platform.Base,
	op map[string]any,
	out any,
	defaultMachine string,
	trackKnown func(context.Context, string) bool,
	spaceCwd func(context.Context, assistantwire.Device, string) string,
	errNoMachine, errOffline error,
	badReq func(error, ...i18n.Lang) error,
) error {
	explicitMachine, _ := op["machine_id"].(string)
	delete(op, "machine_id")
	space, _ := op["space"].(string)
	delete(op, "space")
	machine, cwd, err := ResolveMemoryTarget(ctx, base, explicitMachine, defaultMachine, space, trackKnown, spaceCwd, errNoMachine, errOffline, badReq)
	if err != nil {
		return err
	}
	op["cwd"] = cwd
	return base.Call(ctx, machine, assistantwire.DeviceAssistantMemory, op, out)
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

// WithDeleteTombstone marks req as an explicit deletion tombstone (distinct from a 0-byte empty file).
func (r WriteRequest) WithDeleteTombstone(detail string) WriteRequest {
	d := strings.TrimSpace(detail)
	if d == "" {
		r.note = DeleteTombstoneNote
		return r
	}
	r.note = DeleteTombstoneNote + ": " + d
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

// GuardAutomatedWrite acquires the per-artifact lock for store and evaluates whether an automated
// write targets an owner-pinned artifact. Callers already holding LockArtifact must call
// GuardAutomatedWriteLocked instead to avoid re-entrant deadlock.
func GuardAutomatedWrite(ctx context.Context, store Store, req WriteRequest, logf func(string, ...any)) (GuardDecision, error) {
	if store == nil || !req.origin.IsStagedSource() {
		return GuardDecision{allowed: true}, nil
	}
	unlock := LockArtifact(store, req.artifactKey)
	defer unlock()
	return GuardAutomatedWriteLocked(ctx, store, req, logf)
}

// GuardAutomatedWriteLocked evaluates the overwrite guard assuming the caller already holds LockArtifact(store, req.ArtifactID()).
func GuardAutomatedWriteLocked(ctx context.Context, store Store, req WriteRequest, logf func(string, ...any)) (GuardDecision, error) {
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

// RecordVersion acquires the per-artifact lock for store and appends an immutable version snapshot.
// Callers already holding LockArtifact must call RecordVersionLocked instead to avoid re-entrant deadlock.
func RecordVersion(ctx context.Context, store Store, req WriteRequest) (assistantwire.ArtifactProvenanceVersion, error) {
	if store == nil {
		return assistantwire.ArtifactProvenanceVersion{}, nil
	}
	unlock := LockArtifact(store, req.artifactKey)
	defer unlock()
	return RecordVersionLocked(ctx, store, req)
}

// RecordVersionLocked appends an immutable version snapshot assuming the caller already holds LockArtifact(store, req.ArtifactID()).
func RecordVersionLocked(ctx context.Context, store Store, req WriteRequest) (assistantwire.ArtifactProvenanceVersion, error) {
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

type artifactLockKey struct {
	store any
	id    assistantwire.ProvenanceArtifactID
}

type artifactLockEntry struct {
	mu   sync.Mutex
	refs int
}

type artifactLockTable struct {
	mu    sync.Mutex
	locks map[artifactLockKey]*artifactLockEntry
}

var sharedArtifactLocks artifactLockTable

func (t *artifactLockTable) lock(storeKey any, id assistantwire.ProvenanceArtifactID) func() {
	key := artifactLockKey{store: storeKey, id: id}
	t.mu.Lock()
	if t.locks == nil {
		t.locks = map[artifactLockKey]*artifactLockEntry{}
	}
	entry := t.locks[key]
	if entry == nil {
		entry = &artifactLockEntry{}
		t.locks[key] = entry
	}
	entry.refs++
	t.mu.Unlock()

	entry.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()
			t.mu.Lock()
			entry.refs--
			if entry.refs == 0 && t.locks[key] == entry {
				delete(t.locks, key)
			}
			t.mu.Unlock()
		})
	}
}

func storeKeyOf(store Store) any {
	if store == nil {
		return nil
	}
	rv := reflect.ValueOf(store)
	if !rv.IsValid() {
		return nil
	}
	if rv.Comparable() {
		return store
	}
	return rv.Type()
}

// LockArtifact acquires the in-process per-artifact mutex scoped to store so Rollback, ApproveStaged,
// RejectStaged, HTTP memory writes, MemoryDream, Rulebooks, and SkillImport serialize cleanly per artifact_id.
func LockArtifact(store Store, id assistantwire.ProvenanceArtifactID) func() {
	return sharedArtifactLocks.lock(storeKeyOf(store), id)
}

// WithArtifactLock executes fn while holding the per-artifact lock for (store, id).
// When store is nil, fn runs directly without blocking.
func WithArtifactLock(store Store, id assistantwire.ProvenanceArtifactID, fn func() error) error {
	if store == nil {
		return fn()
	}
	unlock := LockArtifact(store, id)
	defer unlock()
	return fn()
}

// Service orchestrates provenance queries, overwrite guard enforcement, staged approvals, and rollback.
type Service struct {
	host   Host
	modeFn func() assistantwire.ProvenanceGuardMode
}

// New creates a Service backed by host.
func New(host Host) *Service {
	return &Service{
		host:   host,
		modeFn: GuardMode,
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

// LockArtifact acquires the per-artifact mutex shared across this service's store and all sibling components.
func (s *Service) LockArtifact(id assistantwire.ProvenanceArtifactID) func() {
	return s.lockArtifact(id)
}

// WithArtifactLock executes fn while holding this service's per-artifact mutex for id.
func (s *Service) WithArtifactLock(id assistantwire.ProvenanceArtifactID, fn func() error) error {
	unlock := s.lockArtifact(id)
	defer unlock()
	return fn()
}

func (s *Service) lockArtifact(id assistantwire.ProvenanceArtifactID) func() {
	if st := s.store(); st != nil {
		return LockArtifact(st, id)
	}
	return sharedArtifactLocks.lock(s, id)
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
	targetIsTombstone := isDeleteTombstone(target.ArtifactKind, target.ContentText, target.Note)
	if !targetIsTombstone && isDeleteTombstoneNote(note) {
		return assistantwire.ProvenanceRollbackResponse{}, ErrInvalidRequest
	}
	if targetIsTombstone {
		if note == "" {
			note = DeleteTombstoneNote
		} else if !isDeleteTombstoneNote(note) {
			note = DeleteTombstoneNote + ": " + note
			if len(note) > 1024 {
				return assistantwire.ProvenanceRollbackResponse{}, ErrInvalidRequest
			}
		}
	} else if note == "" {
		note = "owner rollback"
	}
	appliedContent, err := s.applyTarget(ctx, target.ArtifactKind, target.MachineID, target.Scope, target.Name, target.ContentText, target.Note)
	if err != nil {
		return assistantwire.ProvenanceRollbackResponse{}, err
	}
	appended, err := st.AppendArtifactProvenanceVersion(ctx, db.ArtifactProvenanceAppend{
		ArtifactID:          id,
		ArtifactKind:        target.ArtifactKind,
		Scope:               target.Scope,
		Name:                target.Name,
		Source:              assistantwire.ProvenanceSourceOwnerRollback,
		PinnedOwner:         true,
		Author:              "owner",
		MachineID:           targetMachineForArtifact(target.MachineID, target.Scope),
		ContentDigest:       db.ArtifactContentDigest(appliedContent),
		ContentText:         appliedContent,
		RestoredFromVersion: target.Version,
		Note:                note,
		ExpectedVersion:     req.ExpectedVersion,
	})
	if errors.Is(err, db.ErrArtifactVersionConflict) {
		s.compensateTarget(ctx, st, latest)
		return assistantwire.ProvenanceRollbackResponse{}, ErrConflict
	}
	if err != nil {
		return assistantwire.ProvenanceRollbackResponse{}, err
	}
	resynced := false
	if target.ArtifactKind == assistantwire.ArtifactKindSharedSkill {
		s.host.ResyncSkills(ctx)
		resynced = true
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
	if isDeleteTombstoneNote(note) {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrInvalidRequest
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
	latest, lerr := st.LatestArtifactProvenanceVersion(ctx, staged.ArtifactID)
	hasLatest := false
	if lerr == nil {
		hasLatest = true
	} else if !errors.Is(lerr, db.ErrArtifactProvenanceNotFound) {
		return assistantwire.ProvenanceStageDecisionResponse{}, lerr
	}
	if staged.BaseVersion > 0 {
		if !hasLatest || latest.Version != staged.BaseVersion || (staged.BaseDigest != "" && latest.ContentDigest != staged.BaseDigest) {
			return assistantwire.ProvenanceStageDecisionResponse{}, ErrConflict
		}
	}
	appliedContent, err := s.applyTarget(ctx, staged.ArtifactKind, staged.MachineID, staged.Scope, staged.Name, staged.ProposedContent, "")
	if err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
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
		MachineID:       targetMachineForArtifact(staged.MachineID, staged.Scope),
		SessionRef:      staged.SessionRef,
		LineageID:       staged.LineageID,
		ContentDigest:   db.ArtifactContentDigest(appliedContent),
		ContentText:     appliedContent,
		Note:            note,
		ExpectedVersion: staged.BaseVersion,
	})
	if errors.Is(err, db.ErrArtifactStagedAlreadyDecided) || errors.Is(err, db.ErrArtifactVersionConflict) {
		fallback := latest
		if !hasLatest {
			fallback = assistantwire.ArtifactProvenanceVersion{ArtifactID: staged.ArtifactID}
		}
		s.compensateTarget(ctx, st, fallback)
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrConflict
	}
	if errors.Is(err, db.ErrArtifactProvenanceNotFound) {
		return assistantwire.ProvenanceStageDecisionResponse{}, ErrNotFound
	}
	if err != nil {
		return assistantwire.ProvenanceStageDecisionResponse{}, err
	}
	if staged.ArtifactKind == assistantwire.ArtifactKindSharedSkill {
		s.host.ResyncSkills(ctx)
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

func (s *Service) ensureDreamIndex(ctx context.Context, machine wireids.MachineID, scope string) error {
	space := spaceForScope(scope)
	var listed struct {
		Files []struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"files"`
	}
	listOp := map[string]any{
		"op":    "list",
		"names": []string{"MEMORY.md"},
		"space": space,
	}
	if machine != "" {
		listOp["machine_id"] = string(machine)
	}
	if err := s.host.MemoryOp(ctx, listOp, &listed); err != nil {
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
	writeOp := map[string]any{
		"op":      "write",
		"name":    "MEMORY.md",
		"content": updated,
		"space":   space,
	}
	if machine != "" {
		writeOp["machine_id"] = string(machine)
	}
	return s.host.MemoryOp(ctx, writeOp, nil)
}

func (s *Service) applyTarget(ctx context.Context, kind assistantwire.ArtifactKind, machineID wireids.MachineID, scope, name, content, note string) (string, error) {
	switch kind {
	case assistantwire.ArtifactKindMemoryFile:
		targetMachine := targetMachineForArtifact(machineID, scope)
		_, space, wantCwdHash, scoped := assistantwire.ParseMachineArtifactScope(scope)
		if scoped && targetMachine == "" {
			return "", ErrInvalidRequest
		}
		resolvedMachine, resolvedCwd, err := s.host.ResolveMemoryTarget(ctx, string(targetMachine), space)
		if err != nil {
			return "", err
		}
		if targetMachine != "" && resolvedMachine != "" && resolvedMachine != string(targetMachine) {
			return "", ErrConflict
		}
		if scoped && wantCwdHash != "" && resolvedMachine != "" && resolvedCwd != "" {
			if assistantwire.MachineArtifactScope(wireids.MachineID(resolvedMachine), resolvedCwd, space) != scope {
				return "", ErrConflict
			}
		}
		execMachine := targetMachine
		if execMachine == "" {
			execMachine = wireids.MachineID(resolvedMachine)
		}
		if isDeleteTombstone(kind, content, note) {
			op := map[string]any{
				"op":    "delete",
				"name":  name,
				"space": space,
			}
			if execMachine != "" {
				op["machine_id"] = string(execMachine)
			}
			if err := s.host.MemoryOp(ctx, op, nil); err != nil {
				return "", err
			}
			return "", nil
		}
		if name == "dreaming.md" && space == "" {
			if err := s.ensureDreamIndex(ctx, execMachine, scope); err != nil {
				return "", err
			}
		}
		op := map[string]any{
			"op":      "write",
			"name":    name,
			"content": content,
			"space":   space,
		}
		if execMachine != "" {
			op["machine_id"] = string(execMachine)
		}
		if err := s.host.MemoryOp(ctx, op, nil); err != nil {
			return "", err
		}
		return content, nil
	case assistantwire.ArtifactKindSharedSkill:
		targetMachine := targetMachineForArtifact(machineID, scope)
		_, _, _, scoped := assistantwire.ParseMachineArtifactScope(scope)
		if scoped && targetMachine == "" {
			return "", ErrInvalidRequest
		}
		if strings.TrimSpace(content) == "" {
			return "", fmt.Errorf("%w: cannot restore empty shared_skill tombstone version", ErrInvalidRequest)
		}
		if err := s.host.RestoreSkill(ctx, targetMachine, scope, name, content); err != nil {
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

// compensateTarget re-reads the latest committed version from st (falling back to fallback only if
// the read fails) and restores live state to that authoritative version after an unexpected external
// CAS conflict so neither the rejected write nor a stale pre-conflict snapshot clobbers the winner.
func (s *Service) compensateTarget(ctx context.Context, st Store, fallback assistantwire.ArtifactProvenanceVersion) {
	compCtx := ctx
	if compCtx.Err() != nil {
		var cancel context.CancelFunc
		compCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
	}
	prev := fallback
	if st != nil && fallback.ArtifactID != "" {
		if cur, err := st.LatestArtifactProvenanceVersion(compCtx, fallback.ArtifactID); err == nil {
			prev = cur
		} else if !errors.Is(err, db.ErrArtifactProvenanceNotFound) {
			s.host.Logf("provenance: read latest for compensation %s: %v; falling back to v%d", fallback.ArtifactID, err, fallback.Version)
		}
	}
	if prev.Version == 0 || prev.ArtifactKind == assistantwire.ArtifactKindProjectLesson {
		return
	}
	if (prev.ArtifactKind == assistantwire.ArtifactKindSharedSkill || prev.ArtifactKind == assistantwire.ArtifactKindRulebook) &&
		strings.TrimSpace(prev.ContentText) == "" {
		return
	}
	if prev.ContentDigest != "" && db.ArtifactContentDigest(prev.ContentText) != prev.ContentDigest {
		s.host.Logf("provenance: skipping compensation for %s v%d: digest mismatch", prev.ArtifactID, prev.Version)
		return
	}
	if _, err := s.applyTarget(compCtx, prev.ArtifactKind, prev.MachineID, prev.Scope, prev.Name, prev.ContentText, prev.Note); err != nil {
		s.host.Logf("provenance: compensate %s to v%d after conflict: %v", prev.ArtifactID, prev.Version, err)
		return
	}
	if prev.ArtifactKind == assistantwire.ArtifactKindSharedSkill {
		s.host.ResyncSkills(compCtx)
	}
}

func isDeleteTombstoneNote(note string) bool {
	n := strings.TrimSpace(note)
	return n == DeleteTombstoneNote || strings.HasPrefix(n, DeleteTombstoneNote+":")
}

func isDeleteTombstone(kind assistantwire.ArtifactKind, content, note string) bool {
	return kind == assistantwire.ArtifactKindMemoryFile && content == "" && isDeleteTombstoneNote(note)
}

func targetMachineForArtifact(recorded wireids.MachineID, scope string) wireids.MachineID {
	if m := wireids.MachineID(strings.TrimSpace(string(recorded))); m != "" {
		return m
	}
	if m, _, _, ok := assistantwire.ParseMachineArtifactScope(scope); ok && m != "" {
		return m
	}
	return ""
}

func normalizeScope(scope string) string {
	s := strings.TrimSpace(scope)
	if s == "" {
		return "default"
	}
	return s
}

func spaceForScope(scope string) string {
	_, sp, _, _ := assistantwire.ParseMachineArtifactScope(scope)
	return sp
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
