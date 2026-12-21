package upgrade

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/secretkey"
)

const (
	installStateDir    = "controlled-upgrade"
	attemptFile        = "attempt.json"
	legacyRecoveryFile = "recovery.json"
	installFormat      = 1
)

// CandidateID identifies one selected artifact from one update source. Allocate a new one when either changes.
type CandidateID struct{ id string }

// AttemptID identifies one installation attempt. The state store allocates it when accepting the switch intent.
type AttemptID struct{ id string }

func NewCandidateID() CandidateID     { return CandidateID{newInstallID()} }
func (id CandidateID) String() string { return id.id }
func (id AttemptID) String() string   { return id.id }

// ParseAttemptID reads an ID from the installer's own pending switch record.
func ParseAttemptID(text string) (AttemptID, error) {
	if !validInstallID(text) {
		return AttemptID{}, errors.New("invalid controlled upgrade attempt ID")
	}
	return AttemptID{text}, nil
}

func newInstallID() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func validInstallID(id string) bool {
	return len(id) == 32 && strings.IndexFunc(id, func(c rune) bool {
		return !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f')
	}) == -1
}

// InstallPhase describes the current durable switch. RecoveryBlocked is the verdict on an unreadable record.
type InstallPhase struct{ name string }

const (
	noAttempt       = ""
	prepared        = "prepared"
	quiesced        = "quiesced"
	rollingBack     = "rolling_back"
	mayCommit       = "may_commit"
	committed       = "committed"
	commitUnknown   = "commit_unknown"
	recoveryBlocked = "recovery_blocked"
	resolved        = "resolved"
)

func NoAttempt() InstallPhase         { return InstallPhase{noAttempt} }
func Prepared() InstallPhase          { return InstallPhase{prepared} }
func Quiesced() InstallPhase          { return InstallPhase{quiesced} }
func RollingBack() InstallPhase       { return InstallPhase{rollingBack} }
func MayCommit() InstallPhase         { return InstallPhase{mayCommit} }
func Committed() InstallPhase         { return InstallPhase{committed} }
func CommitUnknown() InstallPhase     { return InstallPhase{commitUnknown} }
func RecoveryBlocked() InstallPhase   { return InstallPhase{recoveryBlocked} }
func (p InstallPhase) String() string { return p.name }

type RollbackVerdict struct{ kind uint8 }

func RollbackBlocked() RollbackVerdict         { return RollbackVerdict{} }
func OrdinaryRollback() RollbackVerdict        { return RollbackVerdict{1} }
func PreviousProgramRollback() RollbackVerdict { return RollbackVerdict{2} }

// rollbackReceipt is the durable direction credential for a retired attempt. It is written only when a
// pre-commit rollback claim restores the previous programs and resolves the attempt. A commit confirmation
// resolves through Resolve without a receipt, so a bare resolved phase can never be read as a rollback.
// FromPhase records the pre-fence phase the rollback started from; it must stay below the commit fence.
// The type is unexported: it is journal data, not an exported domain record.
type rollbackReceipt struct {
	AttemptID string    `json:"attempt_id"`
	FromPhase string    `json:"from_phase"`
	At        time.Time `json:"at"`
}

// preFencePhases are the phases a pre-commit rollback may start from. Crossing any of the commit-fence
// phases (may_commit, committed, commit_unknown, recovery_blocked) forbids an automatic program rollback.
var preFencePhases = map[string]bool{prepared: true, quiesced: true, rollingBack: true}

// SwitchIntent describes the material the installer retained before beginning a controlled switch.
// Database labels and paths are local recovery data.
type SwitchIntent struct {
	material installMaterial
}

func NewSwitchIntent(candidate CandidateID, backup string, databases, previousPrograms []string) (SwitchIntent, error) {
	m := installMaterial{Candidate: candidate.id, Backup: backup, Databases: slices.Clone(databases), PreviousPrograms: slices.Clone(previousPrograms)}
	if err := m.validate(); err != nil {
		return SwitchIntent{}, err
	}
	return SwitchIntent{m}, nil
}

func (i SwitchIntent) CandidateID() CandidateID { return CandidateID{i.material.Candidate} }

// WithCutover binds the old process's database selection to the one candidate that may carry it out.
func (i SwitchIntent) WithCutover(plan CutoverPlan, build int64) SwitchIntent {
	i.material.Changes, i.material.Build = slices.Clone(plan.changes), build
	return i
}

func (i SwitchIntent) Cutover() CutoverPlan { return CutoverPlan{slices.Clone(i.material.Changes)} }

func (i SwitchIntent) IsCutoverBuild(build int64) bool {
	return i.material.Build > 0 && i.material.Build == build
}

// RecoveryMaterial is the local backup location, affected database labels and saved previous program paths.
func (i SwitchIntent) RecoveryMaterial() (string, []string, []string) {
	return i.material.Backup, slices.Clone(i.material.Databases), slices.Clone(i.material.PreviousPrograms)
}

type installMaterial struct {
	Candidate        string           `json:"candidate_id"`
	Backup           string           `json:"backup"`
	Databases        []string         `json:"databases"`
	PreviousPrograms []string         `json:"previous_programs"`
	Changes          []databaseChange `json:"cutover,omitempty"`
	Build            int64            `json:"candidate_build,omitempty"`
	Manager          *managerProgram  `json:"standalone_manager,omitempty"`
}

func (m installMaterial) validate() error {
	if !validInstallID(m.Candidate) || !filepath.IsAbs(m.Backup) || len(m.Databases) == 0 || len(m.PreviousPrograms) == 0 {
		return errors.New("switch intent requires a candidate ID, absolute backup path, database labels and previous program paths")
	}
	for _, db := range m.Databases {
		if strings.TrimSpace(db) == "" {
			return errors.New("switch intent requires nonempty database labels")
		}
	}
	for _, path := range m.PreviousPrograms {
		if !filepath.IsAbs(path) {
			return errors.New("switch intent requires absolute previous program paths")
		}
	}
	if len(m.Changes) != 0 && m.Build <= 0 {
		return errors.New("a database cutover must name the candidate build")
	}
	if m.Manager != nil && (len(m.Changes) != 1 || m.Changes[0].Part != "manager" || !m.Manager.valid()) {
		return errors.New("invalid standalone Manager cutover")
	}
	return nil
}

type installRecord struct {
	Version   int    `json:"version"`
	AttemptID string `json:"attempt_id"`
	Phase     string `json:"phase"`
	installMaterial
	Reason    string           `json:"block_reason,omitempty"`
	NextSteps []string         `json:"next_steps,omitempty"`
	Rollback  *rollbackReceipt `json:"rollback,omitempty"`
}

func (r installRecord) rollbackVerdict() RollbackVerdict {
	switch r.Phase {
	case noAttempt, resolved:
		return OrdinaryRollback()
	case prepared, quiesced, rollingBack:
		return PreviousProgramRollback()
	default:
		return RollbackBlocked()
	}
}

// InstallStatus is a snapshot for startup and inspection. ClaimRollback reserves the right to actually roll back.
type InstallStatus struct {
	record           installRecord
	resolvedAttempt  AttemptID
	resolvedRollback *rollbackReceipt
}

func (s InstallStatus) AttemptID() AttemptID     { return AttemptID{s.record.AttemptID} }
func (s InstallStatus) CandidateID() CandidateID { return CandidateID{s.record.Candidate} }
func (s InstallStatus) Phase() InstallPhase      { return InstallPhase{s.record.Phase} }
func (s InstallStatus) Intent() SwitchIntent     { return SwitchIntent{s.record.installMaterial} }

// BlocksRollback reports whether the recorded phase denies a program rollback. A caller still needs a claim.
func (s InstallStatus) BlocksRollback() bool { return s.record.rollbackVerdict() == RollbackBlocked() }

// Resolved identifies the retired attempt without treating it as active.
func (s InstallStatus) Resolved(id AttemptID) bool {
	return id != (AttemptID{}) && s.resolvedAttempt == id
}

// RetiredPreCommitRollback reports whether id is the same retired attempt and ended through a completed
// pre-commit rollback whose receipt started from a phase below the commit fence. A commit confirmation that
// reached resolved through Resolve carries no receipt and is rejected, so the caller can never infer rollback
// direction from the bare resolved phase.
func (s InstallStatus) RetiredPreCommitRollback(id AttemptID) bool {
	if id == (AttemptID{}) || s.resolvedAttempt != id || s.resolvedRollback == nil {
		return false
	}
	r := s.resolvedRollback
	return r.AttemptID == id.String() && preFencePhases[r.FromPhase]
}

// InstallState is the pre-database-open journal for one installation. Hub and its built-in Manager use the
// same install home. A standalone Manager uses its own. Every writer takes the same on-disk directory lock.
type InstallState struct {
	home string
	dir  string
	lang i18n.Lang
}

func InstallStateAt(home string) InstallState {
	return InstallState{home, filepath.Join(home, installStateDir), i18n.En}
}

// InLanguage sets the recovery checklist language from configuration available before database startup.
func (s InstallState) InLanguage(lang i18n.Lang) InstallState {
	if i18n.Valid(lang) {
		s.lang = lang
	}
	return s
}

func (s InstallState) path(name string) string { return filepath.Join(s.dir, name) }

// DiagnosticPath names the private attempt record or an orphaned checklist from an earlier installer.
func (s InstallState) DiagnosticPath() string {
	path := s.path(attemptFile)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		legacy := s.path(legacyRecoveryFile)
		if _, err := os.Lstat(legacy); err == nil {
			return legacy
		}
	}
	return path
}

var (
	ErrInstallState      = errors.New("controlled upgrade requires local recovery")
	ErrInstallTransition = errors.New("controlled upgrade attempt or phase no longer matches")
)

// Inspect reads the atomically replaced journal without acquiring a writer's lock or changing any files.
func (s InstallState) Inspect() (InstallStatus, error) {
	exists, err := s.journalExists()
	if err != nil {
		return InstallStatus{record: installRecord{Phase: recoveryBlocked}}, err
	}
	if !exists {
		return InstallStatus{}, nil
	}
	r, err := s.loadAttempt()
	if err != nil {
		r.Phase = recoveryBlocked
		return InstallStatus{record: r}, err
	}
	if r.Phase == resolved {
		return InstallStatus{resolvedAttempt: AttemptID{r.AttemptID}, resolvedRollback: r.Rollback}, nil
	}
	return InstallStatus{record: r}, nil
}

// CheckRollback reads the current verdict before a supervisor claims its pending record.
// RollbackPrograms must still claim the attempt because the verdict may change after this read.
func (s InstallState) CheckRollback(expected string) error {
	status, err := s.Inspect()
	if err != nil || status.AttemptID().String() != expected || status.BlocksRollback() {
		return errors.Join(ErrInstallState, err)
	}
	return nil
}

// Begin records the intended switch before any candidate can acquire commit permission.
func (s InstallState) Begin(intent SwitchIntent) (AttemptID, error) {
	return s.begin(intent, nil)
}

// BeginCutover binds the supervisor's pending record before publishing the switch intent. The installer may
// replace its programs only after this succeeds. A crash before the intent leaves the previous programs in place.
func (s InstallState) BeginCutover(intent SwitchIntent, savePending func(AttemptID) error) (AttemptID, error) {
	return s.begin(intent, savePending)
}

func (s InstallState) begin(intent SwitchIntent, savePending func(AttemptID) error) (AttemptID, error) {
	if err := intent.material.validate(); err != nil {
		return AttemptID{}, err
	}
	unlock, err := s.lock(true)
	if err != nil {
		return AttemptID{}, err
	}
	defer unlock()
	if r, err := s.loadAttempt(); err != nil {
		return AttemptID{}, err
	} else if r.Phase != noAttempt && r.Phase != resolved {
		return AttemptID{}, ErrInstallTransition
	}
	r := installRecord{Version: installFormat, AttemptID: newInstallID(), installMaterial: intent.material}
	if savePending != nil {
		if err := savePending(AttemptID{r.AttemptID}); err != nil {
			return AttemptID{}, err
		}
	}
	// A cut before the intent leaves no attempt.
	if err := s.savePhase(r, prepared); err != nil {
		return AttemptID{}, err
	}
	return AttemptID{r.AttemptID}, nil
}

// ClaimRollback durably excludes commit for this attempt before the caller restores the previous program.
// Repeating the same claim resumes pre-commit rollback after a crash. A caller holding a stale ID gets no grant.
func (s InstallState) ClaimRollback(expected AttemptID) (RollbackVerdict, error) {
	return s.claimRollback(expected, nil)
}

func (s InstallState) claimRollback(expected AttemptID, restore func() error) (RollbackVerdict, error) {
	unlock, err := s.lock(false)
	if err != nil {
		return RollbackBlocked(), err
	}
	var r installRecord
	if unlock != nil {
		defer func() {
			if unlock != nil {
				unlock()
			}
		}()
		if r, err = s.loadAttempt(); err != nil {
			return RollbackBlocked(), err
		}
		if r.Phase == resolved {
			r = installRecord{}
		}
	}
	if expected.id != r.AttemptID {
		return RollbackBlocked(), ErrInstallTransition
	}
	verdict := r.rollbackVerdict()
	if verdict == RollbackBlocked() {
		return verdict, nil
	}
	if r.Phase == prepared || r.Phase == quiesced {
		if err := s.savePhase(r, rollingBack); err != nil {
			return RollbackBlocked(), err
		}
	}
	if restore == nil {
		return verdict, nil
	}
	if verdict == OrdinaryRollback() && unlock != nil {
		unlock()
		unlock = nil
	}
	if err := restore(); err != nil {
		return verdict, err
	}
	if verdict == PreviousProgramRollback() {
		// Record the direction credential in the same locked write that retires the attempt. The
		// phase read here is the pre-fence phase the claim resumed from (the earlier transition to
		// rolling_back mutated only its by-value copy).
		r.Rollback = &rollbackReceipt{AttemptID: r.AttemptID, FromPhase: r.Phase, At: time.Now()}
		return verdict, s.savePhase(r, resolved)
	}
	return verdict, nil
}

// RollbackPrograms claims the rollback before replacing any program. A failed restore keeps the claim and
// the recovery material so the same attempt can resume it.
func (s InstallState) RollbackPrograms(expected string, restore func() error) error {
	var id AttemptID
	if expected != "" {
		var err error
		id, err = ParseAttemptID(expected)
		if err != nil {
			return ErrInstallState
		}
	}
	// Keep the claim locked until the programs have been restored. Concurrent supervisors can never rewrite
	// the same program preimages or retire the same attempt underneath each other.
	verdict, err := s.claimRollback(id, restore)
	if verdict == RollbackBlocked() {
		return errors.Join(ErrInstallState, err)
	}
	return err
}

// MarkMayCommit grants commit permission exactly once, after the attempt and its recovery details are durable.
// Every error means the caller must refrain from starting the database transaction.
func (s InstallState) MarkMayCommit(id AttemptID) error {
	return s.transition(id, mayCommit, prepared)
}

// MarkQuiesced records that the previous process finished its shutdown writes and closed its database.
func (s InstallState) MarkQuiesced(id AttemptID) error {
	return s.transition(id, quiesced, prepared)
}

// Compare the complete intent after waiting for the journal lock. A supervisor
// may have claimed rollback or rewritten the record while the dump was running.
func (s InstallState) markCutoverMayCommit(ctx context.Context, expected InstallStatus) error {
	return s.withAttempt(expected.AttemptID(), func(r installRecord) error {
		if r.Phase != quiesced || !reflect.DeepEqual(r.installMaterial, expected.record.installMaterial) {
			return ErrInstallTransition
		}
		if err := checkCommitBudget(ctx); err != nil {
			return err
		}
		return s.savePhase(r, mayCommit)
	})
}

// RecordCommitted records proof that the controlled database work committed.
func (s InstallState) RecordCommitted(id AttemptID) error {
	return s.transition(id, committed, mayCommit, commitUnknown, committed)
}

// RecordCommitUnknown retains the rollback fence when the database outcome could not be proved.
func (s InstallState) RecordCommitUnknown(id AttemptID) error {
	return s.transition(id, commitUnknown, mayCommit, commitUnknown)
}

// RecordManagerStartupFailure retains a committed Manager attempt that could not be confirmed by its supervisor.
func (s InstallState) RecordManagerStartupFailure(id AttemptID) error {
	return s.transition(id, recoveryBlocked, committed)
}

// Resolve retires an attempt after the installer confirms that the compatible program is serving, or after it
// confirms the completion of a claimed pre-commit rollback. Evidence for either belongs to the installation entry point.
func (s InstallState) Resolve(id AttemptID) error {
	return s.transition(id, resolved, committed, rollingBack)
}

func (s InstallState) transition(id AttemptID, next string, allowed ...string) error {
	return s.withAttempt(id, func(r installRecord) error {
		if !slices.Contains(allowed, r.Phase) {
			return ErrInstallTransition
		}
		if (next == quiesced && len(r.Changes) == 0) || (next == mayCommit && len(r.Changes) != 0) {
			return ErrInstallTransition
		}
		if next == recoveryBlocked && r.Manager == nil {
			return ErrInstallTransition
		}
		return s.savePhase(r, next)
	})
}

func (s InstallState) withAttempt(id AttemptID, fn func(installRecord) error) error {
	unlock, err := s.lock(false)
	if err != nil {
		return err
	}
	if unlock == nil {
		return ErrInstallTransition
	}
	defer unlock()
	r, err := s.loadAttempt()
	if err != nil {
		return err
	}
	if id.id == "" || id.id != r.AttemptID {
		return ErrInstallTransition
	}
	return fn(r)
}

// Record only the failed operation alongside the recovery material. Receipt
// history stays in PostgreSQL, and SQL errors can contain private row data.
func (s InstallState) recordCutoverFailure(id AttemptID, operation string) error {
	return s.withAttempt(id, func(r installRecord) error {
		if r.Phase != mayCommit && r.Phase != commitUnknown {
			return ErrInstallTransition
		}
		return s.saveDiagnostic(r, commitUnknown, commitUnknown+": "+operation)
	})
}

func (s InstallState) savePhase(r installRecord, next string) error {
	return s.saveDiagnostic(r, next, recoveryReason(next))
}

func (s InstallState) saveDiagnostic(r installRecord, next, reason string) error {
	r.Phase = next
	r.Reason = reason
	r.NextSteps = nil
	if r.Reason != "" {
		r.NextSteps = []string{
			i18n.T(s.lang, "upgrade-recovery.preserve"),
			i18n.T(s.lang, "upgrade-recovery.verify"),
			i18n.T(s.lang, "upgrade-recovery.restore"),
			i18n.T(s.lang, "upgrade-recovery.locate"),
		}
	}
	return writeInstallJSON(s.path(attemptFile), r)
}

func recoveryReason(phase string) string {
	switch phase {
	case mayCommit, committed, commitUnknown:
		return phase
	case recoveryBlocked:
		return "manager_startup_failed"
	default:
		return ""
	}
}

func (s InstallState) lock(create bool) (func(), error) {
	if create {
		if err := os.Mkdir(s.dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		// Sync the installation directory as well, so the journal directory survives a power cut.
		if err := secretkey.SyncDir(s.home); err != nil {
			return nil, err
		}
	}
	exists, err := s.journalExists()
	if err == nil && !exists && create {
		err = ErrInstallState
	}
	if err != nil || !exists {
		return nil, err
	}
	unlock, err := managerconf.LockDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("%w: lock journal: %v", ErrInstallState, err)
	}
	return unlock, nil
}

func (s InstallState) journalExists() (bool, error) {
	info, err := os.Lstat(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.IsDir() {
		return false, fmt.Errorf("%w: cannot open journal directory %q: %v", ErrInstallState, s.dir, err)
	}
	return true, nil
}

func (s InstallState) loadAttempt() (installRecord, error) {
	var r installRecord
	path := s.path(attemptFile)
	err := readInstallJSON(path, &r)
	if err == nil {
		if r.Version == installFormat && validInstallID(r.AttemptID) && r.installMaterial.validate() == nil &&
			r.Phase != noAttempt && (r.rollbackVerdict() != RollbackBlocked() || recoveryReason(r.Phase) != "") {
			return r, nil
		}
		err = errors.New("unknown or invalid attempt format")
	}
	// A legacy checklist still fences rollback if its authoritative attempt was lost or damaged.
	legacy := s.path(legacyRecoveryFile)
	var record installRecord
	legacyErr := readInstallJSON(legacy, &record)
	if errors.Is(err, os.ErrNotExist) {
		if errors.Is(legacyErr, os.ErrNotExist) {
			return installRecord{}, nil
		}
		if legacyErr != nil {
			return installRecord{}, fmt.Errorf("%w: %s: %v", ErrInstallState, legacy, legacyErr)
		}
	}
	if legacyErr == nil {
		if record.Version != installFormat || !validInstallID(record.AttemptID) || record.installMaterial.validate() != nil {
			record = installRecord{}
		}
		return record, fmt.Errorf("%w: %s: %v (see %s)", ErrInstallState, path, err, legacy)
	}
	return installRecord{}, fmt.Errorf("%w: %s: %v", ErrInstallState, path, err)
}

func readInstallJSON(path string, v any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("installation record is not a regular file")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeInstallJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := managerconf.WriteFileAtomic(path, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return secretkey.SyncDir(filepath.Dir(path))
}
