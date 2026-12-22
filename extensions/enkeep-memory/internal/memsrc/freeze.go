package memsrc

// Frozen resident-set publication. The self-card surface first block is published
// at most once per natural day (after the daily pass). Within the same day the
// frozen snapshot is reused even when minor entries, atlas counts or rule metadata
// fluctuate; a core-slot C0 (confirm) or C1 (correct) correction breaks the
// freeze immediately so the corrected projection reaches every exit well
// inside the 12-minute correction-penetration budget (10-minute fast path +
// 1-minute Hub cache).
//
// The decision logic is a pure state machine (FreezeLedger.EvaluateWithClaims) so the
// cadence and the C0/C1 break are fully unit-testable; the ledger and the
// frozen wire entries are persisted as small 0600 sidecars in the state
// directory so a process restart keeps the same-day freeze. Missing sidecars
// mean "never published" and never error.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
)

const (
	// FreezeStateFile is the freeze ledger sidecar in the state directory.
	FreezeStateFile = "resident-freeze.json"
	// FrozenSurfaceFile stores the frozen self-card surface wire entries for same-day reuse.
	FrozenSurfaceFile = "resident-freeze-surface.json"
	// FreezeSchema is the ledger schema tag.
	FreezeSchema = "enkeep-resident-freeze/1"
	// FrozenSurfaceSchema is the frozen surface sidecar schema tag.
	FrozenSurfaceSchema = "enkeep-resident-freeze-surface/1"
)

// Freeze decision reasons (structured output for telemetry/tests).
const (
	FreezeReasonInitial          = "initial"                  // never published
	FreezeReasonDailyRollover    = "daily_rollover"           // new natural day
	FreezeReasonCoreCorrection   = "core_correction"          // C0/C1 core correction event seq advanced
	FreezeReasonCoreChange       = "core_slot_change"         // core signature changed without a new log event
	FreezeReasonClaimsChange     = "claims_read_change"       // effective claims_read mode switched between off/shadow and on
	FreezeReasonClaimsCorrection = "claims_correction_change" // applicability-corrections.jsonl version changed under claims_read=on
	FreezeReasonFrozenSameDay    = "frozen_same_day"          // reuse the frozen snapshot
)

// FreezeLedger is the persisted freeze state.
type FreezeLedger struct {
	Schema                  string `json:"schema"`
	FrozenDay               string `json:"frozen_day"`            // YYYY-MM-DD of the frozen publication
	FrozenCoreSig           string `json:"frozen_core_sig"`       // CoreSlotSignature at publish
	FrozenCorrectionSeq     int    `json:"frozen_correction_seq"` // core correction-log event count at publish
	FrozenClaimsMode        string `json:"frozen_claims_mode,omitempty"`
	FrozenClaimsCorrVersion string `json:"frozen_claims_corr_version,omitempty"`
	FrozenSurfaceHash       string `json:"frozen_surface_hash,omitempty"`
	PublishedAt             string `json:"published_at"` // RFC3339 UTC
	PublishCount            int    `json:"publish_count"`
	LastReason              string `json:"last_reason,omitempty"`
}

// normalizeFreezeClaims canonicalizes claims_read inputs for the durable
// same-day freeze key. Both "off" and "shadow" normalize to ("", "") so the
// freeze key stays identical to pre-claims ledgers and upgrading triggers zero
// spurious same-day re-freeze under off or shadow.
func normalizeFreezeClaims(claimsMode, corrVersion string) (string, string) {
	if exitline.NormalizeClaimsRead(claimsMode) != exitline.ClaimsReadOn {
		return "", ""
	}
	return exitline.ClaimsReadOn, strings.TrimSpace(corrVersion)
}

// FreezeDecision is the pure gate result.
type FreezeDecision struct {
	Publish bool   `json:"publish"`
	Reason  string `json:"reason"`
}

// EvaluateWithClaims decides whether the resident surface must be (re)published
// now, honoring effective claims_read mode and (when on) the applicability
// correction log version:
//   - under off and shadow, claims fields are normalized to empty so the freeze
//     key is identical to pre-claims ledgers (upgrade never triggers re-freeze);
//   - switching between off/shadow and on on the same day breaks the freeze
//     immediately (FreezeReasonClaimsChange);
//   - appending an applicability correction while on breaks the freeze
//     immediately (FreezeReasonClaimsCorrection).
func (l *FreezeLedger) EvaluateWithClaims(day, coreSig string, correctionSeq int, claimsMode, claimsCorrVersion string) FreezeDecision {
	if l == nil || strings.TrimSpace(l.FrozenDay) == "" {
		return FreezeDecision{Publish: true, Reason: FreezeReasonInitial}
	}
	if day != l.FrozenDay {
		return FreezeDecision{Publish: true, Reason: FreezeReasonDailyRollover}
	}
	if correctionSeq > l.FrozenCorrectionSeq {
		return FreezeDecision{Publish: true, Reason: FreezeReasonCoreCorrection}
	}
	if coreSig != "" && coreSig != l.FrozenCoreSig {
		return FreezeDecision{Publish: true, Reason: FreezeReasonCoreChange}
	}
	effMode, effVer := normalizeFreezeClaims(claimsMode, claimsCorrVersion)
	prevMode, prevVer := normalizeFreezeClaims(l.FrozenClaimsMode, l.FrozenClaimsCorrVersion)
	if effMode != prevMode {
		return FreezeDecision{Publish: true, Reason: FreezeReasonClaimsChange}
	}
	if effMode == exitline.ClaimsReadOn && effVer != prevVer {
		return FreezeDecision{Publish: true, Reason: FreezeReasonClaimsCorrection}
	}
	return FreezeDecision{Publish: false, Reason: FreezeReasonFrozenSameDay}
}

// CommitWithClaims records a publication including normalized claims_read
// metadata (empty under off/shadow so JSON output stays identical to main).
func (l *FreezeLedger) CommitWithClaims(day, coreSig, surfaceHash, nowRFC string, correctionSeq int, reason, claimsMode, claimsCorrVersion string) {
	effMode, effVer := normalizeFreezeClaims(claimsMode, claimsCorrVersion)
	l.Schema = FreezeSchema
	l.FrozenDay = day
	l.FrozenCoreSig = coreSig
	l.FrozenCorrectionSeq = correctionSeq
	l.FrozenClaimsMode = effMode
	l.FrozenClaimsCorrVersion = effVer
	l.FrozenSurfaceHash = surfaceHash
	l.PublishedAt = nowRFC
	l.PublishCount++
	l.LastReason = reason
}

// FreezeLedgerPath returns the ledger sidecar path for dir.
func FreezeLedgerPath(dir string) string { return filepath.Join(dir, FreezeStateFile) }

// LoadFreezeLedger reads the ledger sidecar. A missing file returns an empty
// ledger (initial state, nil error); a corrupt file is an error so the caller
// can log and fall back to a fresh publish rather than silently breaking the
// cadence invariant.
func LoadFreezeLedger(dir string) (*FreezeLedger, error) {
	raw, err := os.ReadFile(FreezeLedgerPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return &FreezeLedger{}, nil
	}
	if err != nil {
		return nil, err
	}
	l := &FreezeLedger{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, l); err != nil {
			return nil, fmt.Errorf("parse %s: %w", FreezeStateFile, err)
		}
	}
	return l, nil
}

// SaveFreezeLedger atomically writes the ledger with 0600 permissions.
func SaveFreezeLedger(dir string, l *FreezeLedger) error {
	if l == nil {
		return nil
	}
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic0600(FreezeLedgerPath(dir), b)
}

// FrozenSurface is the persisted frozen self-card surface wire entries for same-day reuse.
type FrozenSurface struct {
	Schema  string  `json:"schema"`
	Day     string  `json:"day"`
	Entries []Entry `json:"entries"`
}

// FrozenSurfacePath returns the frozen-surface sidecar path for dir.
func FrozenSurfacePath(dir string) string { return filepath.Join(dir, FrozenSurfaceFile) }

// LoadFrozenSurface reads the frozen entries. A missing file returns nil, nil.
func LoadFrozenSurface(dir string) (*FrozenSurface, error) {
	raw, err := os.ReadFile(FrozenSurfacePath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	fs := &FrozenSurface{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, fs); err != nil {
			return nil, fmt.Errorf("parse %s: %w", FrozenSurfaceFile, err)
		}
	}
	return fs, nil
}

// SaveFrozenSurface atomically writes the frozen entries with 0600 permissions.
func SaveFrozenSurface(dir string, fs *FrozenSurface) error {
	if fs == nil {
		return nil
	}
	fs.Schema = FrozenSurfaceSchema
	b, err := json.MarshalIndent(fs, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic0600(FrozenSurfacePath(dir), b)
}

// writeFileAtomic0600 writes b to path via a temp file + rename, creating
// parent directories and forcing 0600 on the final file.
func writeFileAtomic0600(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
