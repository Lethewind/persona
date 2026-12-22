package ledger

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// VersionsFile is the append-only entity version ledger beside ledger-state.json.
//
// Each line is one EntityVersion. Lines are only ever appended: a later wording, status or scope of the same entity
// is a new line whose ValidFrom is the day it took effect, never a rewrite of an earlier line and never a back-dated
// ValidFrom. SupersededAt of an earlier version is derived on load from the next version of the same entity, so the
// state as of any day D is the set of versions with ValidFrom < D and (SupersededAt == "" or SupersededAt >= D).
const VersionsFile = "entity-versions.jsonl"

// Entity kinds recorded in VersionsFile.
const (
	EntityLedgerRule    = "ledger_rule"
	EntityPortraitClaim = "portrait_claim"
)

// maxVersionLine bounds one JSONL line when loading (a version carries a rule's wording and a small provenance).
const maxVersionLine = 1 << 20

// VersionProv is the provenance snapshot of a version on its ValidFrom day.
type VersionProv struct {
	ISOWeeks   int      `json:"iso_weeks"`
	SceneTypes []string `json:"scene_types,omitempty"`
	QuoteCnt   int      `json:"quote_cnt"`
	ViolCnt    int      `json:"viol_cnt"`
	ViolDays   []string `json:"viol_days,omitempty"`
}

// EntityVersion is one immutable version of a ledger rule or portrait claim.
type EntityVersion struct {
	VersionID    string      `json:"version_id"`
	EntityKind   string      `json:"entity_kind"` // ledger_rule | portrait_claim
	EntityID     string      `json:"entity_id"`
	ValidFrom    string      `json:"valid_from"`              // YYYY-MM-DD: the day it took effect, never back-dated
	SupersededAt string      `json:"superseded_at,omitempty"` // derived on load from the next version
	Status       string      `json:"status"`
	HardReason   string      `json:"hard_reason,omitempty"`
	Origin       string      `json:"origin"`
	Scope        string      `json:"scope"`
	MemoryClass  string      `json:"memory_class"`
	PermPolarity string      `json:"permission_polarity"`
	Text         string      `json:"text"`
	Actionable   string      `json:"actionable_text,omitempty"`
	Exception    string      `json:"exception,omitempty"`
	ProvSnapshot VersionProv `json:"prov_snapshot"`
	CreatedByRun string      `json:"created_by_run,omitempty"`
}

// VersionIDOf is the deterministic ASCII ID of a version: the same entity, day and content always hash to the same
// ID, so appending the same version twice is a no-op (AppendVersions skips known IDs).
func VersionIDOf(v EntityVersion) string {
	h := sha256.New()
	for _, s := range []string{v.EntityKind, v.EntityID, dayPrefix(v.ValidFrom), v.Status, v.HardReason, v.Origin, v.Scope,
		v.PermPolarity, v.Text, v.Actionable, v.Exception} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return "ev-" + hex.EncodeToString(h.Sum(nil))[:16]
}

// VersionOfRule snapshots r as a version valid from validFrom (YYYY-MM-DD), with provenance from st when given.
func VersionOfRule(r *LedgerRule, st *store.State, validFrom, run string) EntityVersion {
	v := EntityVersion{
		EntityKind:   EntityLedgerRule,
		EntityID:     r.ID,
		ValidFrom:    dayPrefix(validFrom),
		Status:       string(r.Status),
		HardReason:   r.HardReason,
		Origin:       r.Origin,
		Scope:        normalizeScope(r.Scope),
		MemoryClass:  string(RuleMemoryClassV06(r, st)),
		PermPolarity: EffectivePermissionPolarity(r),
		Text:         strings.TrimSpace(r.Text),
		Exception:    strings.TrimSpace(r.Exception),
		CreatedByRun: run,
	}
	if UsesV07Provenance(r) && st != nil {
		p := CollectRuleProvenanceV07(r, st)
		v.ProvSnapshot = VersionProv{ISOWeeks: len(p.UserWeeks), SceneTypes: p.SceneTypes, QuoteCnt: p.Quotes}
	} else {
		p := CollectRuleProvenance(r, st)
		v.ProvSnapshot = VersionProv{ISOWeeks: len(p.UserWeeks), SceneTypes: p.SceneTypes, QuoteCnt: p.NonS6UserQuotes}
	}
	v.ProvSnapshot.ViolCnt = EffectiveViolationCount(r)
	v.ProvSnapshot.ViolDays = append([]string(nil), r.ViolationDays...)
	v.VersionID = VersionIDOf(v)
	return v
}

// LoadVersions reads every version in dir's VersionsFile (a missing file is none). A torn last line, left by a crash
// in the middle of an append, is skipped; any other unreadable line is an error. SupersededAt is derived per entity.
func LoadVersions(dir string) ([]EntityVersion, error) {
	f, err := os.Open(filepath.Join(dir, VersionsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []EntityVersion
	br := bufio.NewReaderSize(f, 64*1024)
	var pendingErr error
	for {
		line, rerr := store.ReadLineBounded(br, maxVersionLine)
		line = bytes.TrimSpace(line)
		if len(line) > 0 {
			if pendingErr != nil {
				return nil, pendingErr
			}
			var v EntityVersion
			if err := json.Unmarshal(line, &v); err != nil {
				pendingErr = err // fatal unless it is the last line
			} else {
				out = append(out, v)
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				return nil, rerr
			}
			break
		}
	}
	return DeriveSuperseded(out), nil
}

// DeriveSuperseded sets SupersededAt of every version that a later version of the same entity replaced (the later
// one's ValidFrom); versions are ordered by entity, ValidFrom, then file order.
func DeriveSuperseded(vs []EntityVersion) []EntityVersion {
	type ix struct {
		i   int
		day string
	}
	by := map[string][]ix{}
	for i, v := range vs {
		k := v.EntityKind + "|" + v.EntityID
		by[k] = append(by[k], ix{i, dayPrefix(v.ValidFrom)})
	}
	for _, list := range by {
		sort.SliceStable(list, func(a, b int) bool { return list[a].day < list[b].day })
		for n := 0; n+1 < len(list); n++ {
			if vs[list[n].i].SupersededAt == "" {
				vs[list[n].i].SupersededAt = list[n+1].day
			}
		}
	}
	return vs
}

// VersionsAsOf returns, per entity, the version in force the day before day: ValidFrom < day and
// (SupersededAt == "" or SupersededAt >= day). Nothing first valid on day or later is ever visible.
func VersionsAsOf(vs []EntityVersion, day string) map[string]EntityVersion {
	d := dayPrefix(day)
	out := map[string]EntityVersion{}
	for _, v := range vs {
		from := dayPrefix(v.ValidFrom)
		if from == "" || from >= d {
			continue
		}
		if v.SupersededAt != "" && dayPrefix(v.SupersededAt) < d {
			continue
		}
		k := v.EntityKind + "|" + v.EntityID
		if cur, ok := out[k]; !ok || dayPrefix(cur.ValidFrom) <= from {
			out[k] = v
		}
	}
	return out
}

// AppendVersions appends the versions not yet in dir's VersionsFile (by VersionID), each as one line, through one
// O_APPEND write and fsync (file mode 0600). It returns how many it appended; known versions are skipped, so a
// second run appends nothing. A torn last line left by a crashed append (no trailing newline) is cut first, so the
// new lines never fuse with it.
func AppendVersions(dir string, vs []EntityVersion) (int, error) {
	if len(vs) == 0 {
		return 0, nil
	}
	known, err := LoadVersions(dir)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for _, v := range known {
		seen[v.VersionID] = true
	}
	var buf bytes.Buffer
	n := 0
	for _, v := range vs {
		if v.VersionID == "" {
			v.VersionID = VersionIDOf(v)
		}
		if seen[v.VersionID] {
			continue
		}
		seen[v.VersionID] = true
		v.SupersededAt = "" // derived on load, never stored
		b, err := json.Marshal(v)
		if err != nil {
			return 0, err
		}
		buf.Write(b)
		buf.WriteByte('\n')
		n++
	}
	if n == 0 {
		return 0, nil
	}
	path := filepath.Join(dir, VersionsFile)
	if err := dropTornTail(path); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return 0, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return 0, err
	}
	return n, f.Close()
}

// dropTornTail truncates path after its last newline when the file does not end with one (a crashed append). A
// missing or empty file is left alone.
func dropTornTail(path string) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || len(b) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	if b[len(b)-1] == '\n' {
		return nil
	}
	return os.Truncate(path, int64(bytes.LastIndexByte(b, '\n')+1))
}
