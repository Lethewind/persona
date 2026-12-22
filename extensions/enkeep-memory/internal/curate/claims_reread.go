package curate

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// claimsDailyRoundKey identifies one authoritative daily digestion round.
// Two pauses/resumes of the same day with the same prompt, ruleset and force
// flag share the same key so (unit, day) is never forgotten twice; upgrading
// the prompt or ruleset gets a fresh key.
func claimsDailyRoundKey(day, prompt, ruleset string, forced bool) string {
	key := "daily:" + claimRereadDay(day) + ":" + prompt + ":" + ruleset
	if forced {
		key += ":force"
	}
	return key
}

// claimsRevalidateRoundKey identifies one authoritative weekly revalidation
// round for ruleset.
func claimsRevalidateRoundKey(ruleset string) string {
	return "revalidate:" + ruleset
}

func claimRereadDay(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 10 {
		s = s[:10]
	}
	return s
}

func claimRereadValidDay(day string) bool {
	if len(day) != 10 {
		return false
	}
	t, err := time.Parse("2006-01-02", day)
	return err == nil && t.Format("2006-01-02") == day
}

// claimRereadToken encodes a (unit, day) pair unambiguously: day is always a
// 10-byte YYYY-MM-DD calendar date, so "<unit>@<day>" is bijective even when
// unit itself contains "@".
func claimRereadToken(unit, day string) string {
	return strings.TrimSpace(unit) + "@" + claimRereadDay(day)
}

func claimsRereadHas(st *store.State, roundKey, unit, day string) bool {
	if st == nil || roundKey == "" || len(st.ClaimsReread) == 0 {
		return false
	}
	toks := st.ClaimsReread[roundKey]
	if len(toks) == 0 {
		return false
	}
	tok := claimRereadToken(unit, day)
	i := sort.SearchStrings(toks, tok)
	return i < len(toks) && toks[i] == tok
}

func claimsRereadMark(st *store.State, roundKey, unit, day string) {
	if st == nil || roundKey == "" {
		return
	}
	tok := claimRereadToken(unit, day)
	if st.ClaimsReread == nil {
		st.ClaimsReread = map[string][]string{}
	}
	toks := st.ClaimsReread[roundKey]
	i := sort.SearchStrings(toks, tok)
	if i < len(toks) && toks[i] == tok {
		return
	}
	toks = append(toks, "")
	copy(toks[i+1:], toks[i:])
	toks[i] = tok
	st.ClaimsReread[roundKey] = toks
}

func claimsRereadUnmark(st *store.State, roundKey, unit, day string) {
	if st == nil || roundKey == "" || len(st.ClaimsReread) == 0 {
		return
	}
	toks := st.ClaimsReread[roundKey]
	if len(toks) == 0 {
		return
	}
	tok := claimRereadToken(unit, day)
	i := sort.SearchStrings(toks, tok)
	if i >= len(toks) || toks[i] != tok {
		return
	}
	toks = append(toks[:i], toks[i+1:]...)
	if len(toks) == 0 {
		delete(st.ClaimsReread, roundKey)
		if len(st.ClaimsReread) == 0 {
			st.ClaimsReread = nil
		}
		return
	}
	st.ClaimsReread[roundKey] = toks
}

func claimsRereadBackupPut(st *store.State, roundKey, unit, day, id string, slice *entry.Claims) {
	if st == nil || roundKey == "" || id == "" || slice == nil {
		return
	}
	tok := claimRereadToken(unit, day)
	if st.ClaimsRereadBackups == nil {
		st.ClaimsRereadBackups = map[string]map[string]map[string]*entry.Claims{}
	}
	byTok := st.ClaimsRereadBackups[roundKey]
	if byTok == nil {
		byTok = map[string]map[string]*entry.Claims{}
		st.ClaimsRereadBackups[roundKey] = byTok
	}
	byID := byTok[tok]
	if byID == nil {
		byID = map[string]*entry.Claims{}
		byTok[tok] = byID
	}
	if _, exists := byID[id]; !exists {
		byID[id] = slice.Clone()
	}
}

func claimsRereadBackupTake(st *store.State, roundKey, unit, day string) map[string]*entry.Claims {
	if st == nil || roundKey == "" || len(st.ClaimsRereadBackups) == 0 {
		return nil
	}
	byTok := st.ClaimsRereadBackups[roundKey]
	if len(byTok) == 0 {
		return nil
	}
	tok := claimRereadToken(unit, day)
	byID := byTok[tok]
	delete(byTok, tok)
	if len(byTok) == 0 {
		delete(st.ClaimsRereadBackups, roundKey)
		if len(st.ClaimsRereadBackups) == 0 {
			st.ClaimsRereadBackups = nil
		}
	}
	return byID
}

func claimsRereadBackupHas(st *store.State, roundKey, unit, day string) bool {
	if st == nil || roundKey == "" || len(st.ClaimsRereadBackups) == 0 {
		return false
	}
	byTok := st.ClaimsRereadBackups[roundKey]
	if len(byTok) == 0 {
		return false
	}
	_, ok := byTok[claimRereadToken(unit, day)]
	return ok
}

func claimsRereadBackupDelete(st *store.State, roundKey, unit, day string) {
	_ = claimsRereadBackupTake(st, roundKey, unit, day)
}

func claimsRereadBackupClear(st *store.State, roundKey string) {
	if st == nil || len(st.ClaimsRereadBackups) == 0 {
		return
	}
	delete(st.ClaimsRereadBackups, roundKey)
	if len(st.ClaimsRereadBackups) == 0 {
		st.ClaimsRereadBackups = nil
	}
}

func claimsRereadBackupClearDay(st *store.State, day string) {
	claimsRereadBackupClearPrefix(st, "daily:"+claimRereadDay(day)+":")
}

func claimsRereadBackupClearPrefix(st *store.State, prefix string) {
	if st == nil || len(st.ClaimsRereadBackups) == 0 {
		return
	}
	for k := range st.ClaimsRereadBackups {
		if strings.HasPrefix(k, prefix) {
			delete(st.ClaimsRereadBackups, k)
		}
	}
	if len(st.ClaimsRereadBackups) == 0 {
		st.ClaimsRereadBackups = nil
	}
}

// claimsRereadPruneOtherDayRounds drops stale round markers and backups for the
// same day belonging to a superseded prompt, ruleset, or force-flag key while
// preserving keepRoundKey for same-round checkpoint resume.
func claimsRereadPruneOtherDayRounds(st *store.State, day, keepRoundKey string) {
	if st == nil {
		return
	}
	prefix := "daily:" + claimRereadDay(day) + ":"
	if len(st.ClaimsReread) > 0 {
		for k := range st.ClaimsReread {
			if k != keepRoundKey && strings.HasPrefix(k, prefix) {
				delete(st.ClaimsReread, k)
			}
		}
		if len(st.ClaimsReread) == 0 {
			st.ClaimsReread = nil
		}
	}
	if len(st.ClaimsRereadBackups) > 0 {
		for k := range st.ClaimsRereadBackups {
			if k != keepRoundKey && strings.HasPrefix(k, prefix) {
				delete(st.ClaimsRereadBackups, k)
			}
		}
		if len(st.ClaimsRereadBackups) == 0 {
			st.ClaimsRereadBackups = nil
		}
	}
}

func claimsRereadClear(st *store.State, roundKey string) {
	if st == nil || len(st.ClaimsReread) == 0 {
		return
	}
	delete(st.ClaimsReread, roundKey)
	if len(st.ClaimsReread) == 0 {
		st.ClaimsReread = nil
	}
}

func claimsRereadClearDay(st *store.State, day string) {
	claimsRereadClearPrefix(st, "daily:"+claimRereadDay(day)+":")
}

func claimsRereadClearPrefix(st *store.State, prefix string) {
	if st == nil || len(st.ClaimsReread) == 0 {
		return
	}
	for k := range st.ClaimsReread {
		if strings.HasPrefix(k, prefix) {
			delete(st.ClaimsReread, k)
		}
	}
	if len(st.ClaimsReread) == 0 {
		st.ClaimsReread = nil
	}
}

func splitClaimRereadToken(tok string) (unit, day string, ok bool) {
	if len(tok) <= 11 || tok[len(tok)-11] != '@' {
		return "", "", false
	}
	unit = tok[:len(tok)-11]
	day = tok[len(tok)-10:]
	if unit == "" || !claimRereadValidDay(day) {
		return "", "", false
	}
	return unit, day, true
}

// claimUnitIndex is an ephemeral reverse index mapping a unit reference to the
// entry IDs that currently hold sightings for that unit (optionally restricted
// to a single targetDay for daily passes). It is built once when a pass starts
// and dropped when the pass finishes or pauses.
type claimUnitIndex struct {
	byUnit map[string]map[string]struct{}
}

func newClaimUnitIndex() *claimUnitIndex {
	return &claimUnitIndex{byUnit: map[string]map[string]struct{}{}}
}

func (idx *claimUnitIndex) Add(id string, c *entry.Claims) {
	if idx == nil || id == "" || c == nil {
		return
	}
	for _, u := range c.Units() {
		idx.AddUnit(id, u)
	}
}

func (idx *claimUnitIndex) AddForDay(id string, c *entry.Claims, day string) {
	if idx == nil || id == "" || c == nil {
		return
	}
	for _, u := range c.UnitsOnDay(day) {
		idx.AddUnit(id, u)
	}
}

func (idx *claimUnitIndex) AddUnit(id, unit string) {
	if idx == nil || id == "" {
		return
	}
	unit = strings.TrimSpace(unit)
	if unit == "" {
		return
	}
	if idx.byUnit == nil {
		idx.byUnit = map[string]map[string]struct{}{}
	}
	set := idx.byUnit[unit]
	if set == nil {
		set = map[string]struct{}{}
		idx.byUnit[unit] = set
	}
	set[id] = struct{}{}
}

func (idx *claimUnitIndex) RemoveUnit(id, unit string) {
	if idx == nil || idx.byUnit == nil {
		return
	}
	unit = strings.TrimSpace(unit)
	set := idx.byUnit[unit]
	if set == nil {
		return
	}
	delete(set, id)
	if len(set) == 0 {
		delete(idx.byUnit, unit)
	}
}

func (idx *claimUnitIndex) Candidates(unit string) []string {
	if idx == nil || idx.byUnit == nil {
		return nil
	}
	set := idx.byUnit[strings.TrimSpace(unit)]
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (idx *claimUnitIndex) Reset() {
	if idx != nil {
		idx.byUnit = nil
	}
}

// claimsBank abstracts read/write access to per-entry Claims stores across
// hot and cold entries so the day re-read contract works independently of
// storage tier layout.
type claimsBank interface {
	// RangeClaims visits every entry (hot and cold) that has a non-nil Claims store.
	RangeClaims(fn func(id string, c *entry.Claims) error) error
	// LoadClaims returns the mutable Claims store for entry id, faulting it in
	// from cold storage when needed. Returns (nil, nil) if absent.
	LoadClaims(id string) (*entry.Claims, error)
	// AfterForget runs immediately after ForgetDay mutates entry id's Claims.
	AfterForget(id, unit, day string, c *entry.Claims) error
	// RestoreBackup merges a backed-up pre-forget Claims slice back into entry id
	// when a multi-part unit encounters a partial model refusal.
	RestoreBackup(id string, slice *entry.Claims) error
}

// claimsRereadPass enforces the authoritative day re-read contract for one pass:
//  1. Forget existing sightings of (unit, day) across all entries before inserting
//     new sightings from the re-read.
//  2. Perform that forget-first step at most once per (unit, day) within a round,
//     persisting progress on store.State.ClaimsReread for checkpoint resume.
//  3. Handle nightly overrides of daytime fast-path writes through the same path.
//  4. Locate every entry holding (unit, day), including entries omitted by the
//     new extraction and entries sitting in the cold tier.
type prevAuthEpochRec struct {
	persisted uint64
	mem       uint64
}

type claimsRereadPass struct {
	st            *store.State
	roundKey      string
	targetDay     string // when non-empty, idx contains only entries touching targetDay
	bank          claimsBank
	idx           *claimUnitIndex
	roundEpoch    uint64
	activeUnit    string
	activeDay     string
	prevAuthEpoch map[string]prevAuthEpochRec
}

func newClaimsRereadPass(st *store.State, roundKey, targetDay string, bank claimsBank) (*claimsRereadPass, error) {
	if bank == nil {
		return nil, errors.New("claims reread: nil bank")
	}
	targetDay = claimRereadDay(targetDay)
	if targetDay != "" && !claimRereadValidDay(targetDay) {
		return nil, errors.New("claims reread: invalid target day")
	}
	idx := newClaimUnitIndex()
	err := bank.RangeClaims(func(id string, c *entry.Claims) error {
		if c == nil {
			return nil
		}
		if targetDay != "" {
			idx.AddForDay(id, c, targetDay)
		} else {
			idx.Add(id, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &claimsRereadPass{
		st:        st,
		roundKey:  roundKey,
		targetDay: targetDay,
		bank:      bank,
		idx:       idx,
	}, nil
}

// ForgetUnitDayOnce executes the forget-first half of an authoritative re-read
// for (unit, day) at most once in the current round. It returns didForget=false
// when (unit, day) was already forgotten earlier in this round (including before
// a checkpoint restart). Even when zero existing entries held (unit, day), the
// marker is still recorded so a later batch/part of the same unit in this round
// will not wipe sightings inserted by earlier parts.
func (p *claimsRereadPass) ForgetUnitDayOnce(unit, day string) (didForget bool, affected []string, err error) {
	if p == nil || p.bank == nil {
		return false, nil, errors.New("claims reread: uninitialized pass")
	}
	unit = strings.TrimSpace(unit)
	day = claimRereadDay(day)
	if unit == "" || !claimRereadValidDay(day) {
		return false, nil, errors.New("claims reread: invalid unit or day")
	}
	if claimsRereadHas(p.st, p.roundKey, unit, day) {
		return false, nil, nil
	}
	if p.activeUnit == "" {
		p.activeUnit = unit
		p.activeDay = day
	}

	var candidates []string
	if p.targetDay != "" && day != p.targetDay {
		candidates, err = scanClaimsBankUnitDay(p.bank, unit, day)
		if err != nil {
			return false, nil, err
		}
	} else {
		candidates = p.idx.Candidates(unit)
	}

	for _, id := range candidates {
		c, err := p.bank.LoadClaims(id)
		if err != nil {
			return false, affected, err
		}
		if c == nil || !c.HasUnitDay(unit, day) {
			continue
		}
		if slice := entry.RestrictClaimsToUnitDay(c, unit, day); slice != nil {
			claimsRereadBackupPut(p.st, p.roundKey, unit, day, id, slice)
		}
		changed, err := c.ForgetDay(unit, day)
		if err != nil {
			if errors.Is(err, entry.ErrClaimsVersion) {
				// Never rewrite a store of an unknown future version.
				continue
			}
			return false, affected, err
		}
		if !changed {
			continue
		}
		if err := p.bank.AfterForget(id, unit, day, c); err != nil {
			return false, affected, err
		}
		affected = append(affected, id)
		if p.targetDay != "" {
			if !c.HasUnitDay(unit, p.targetDay) {
				p.idx.RemoveUnit(id, unit)
			}
		} else if !c.HasUnit(unit) {
			p.idx.RemoveUnit(id, unit)
		}
	}

	claimsRereadMark(p.st, p.roundKey, unit, day)
	return true, affected, nil
}

// SetActiveUnit marks (unit, day) as the unit currently being digested so
// mid-round legacy freezes only write partial-refusal backups for the active
// unit and never emit late backups for already-committed units.
func (p *claimsRereadPass) SetActiveUnit(unit, day string) {
	if p == nil {
		return
	}
	p.activeUnit = strings.TrimSpace(unit)
	p.activeDay = claimRereadDay(day)
}

func (p *claimsRereadPass) ClearActiveUnit() {
	if p == nil {
		return
	}
	p.activeUnit = ""
	p.activeDay = ""
}

// ForgetMarkedInClaims calls ForgetDay on cl for every (unit, day) pair already
// marked forgotten in this round that appears in cl. When a legacy entry
// (Claims == nil) is frozen mid-round after ForgetUnitDayOnce already ran for
// that (unit, day), this ensures the newly frozen legacy group does not retain
// sightings already forgotten in the current authoritative pass. Pre-forget
// slices are backed up strictly for the currently active unit so already-committed
// units never accumulate late backups.
func (p *claimsRereadPass) ForgetMarkedInClaims(id string, cl *entry.Claims) {
	if p == nil || p.st == nil || p.roundKey == "" || cl == nil {
		return
	}
	toks := p.st.ClaimsReread[p.roundKey]
	if len(toks) == 0 {
		return
	}
	for _, tok := range toks {
		unit, day, ok := splitClaimRereadToken(tok)
		if !ok || !cl.HasUnitDay(unit, day) {
			continue
		}
		if p.activeUnit == unit && p.activeDay == day {
			if slice := entry.RestrictClaimsToUnitDay(cl, unit, day); slice != nil {
				claimsRereadBackupPut(p.st, p.roundKey, unit, day, id, slice)
			}
		}
		_, _ = cl.ForgetDay(unit, day)
	}
}

// RegisterFrozen indexes a mid-round frozen or merged Claims store so a later
// ForgetUnitDayOnce in the same pass finds id even though id held Claims == nil
// when the pass started.
func (p *claimsRereadPass) RegisterFrozen(id string, cl *entry.Claims) {
	if p == nil || p.idx == nil || id == "" || cl == nil {
		return
	}
	if p.targetDay != "" {
		p.idx.AddForDay(id, cl, p.targetDay)
	} else {
		p.idx.Add(id, cl)
	}
}

// CommitUnit drops the temporary pre-forget backup for (unit, day) once all
// parts of the unit have finished without a model refusal.
func (p *claimsRereadPass) CommitUnit(unit, day string) {
	if p == nil {
		return
	}
	unit = strings.TrimSpace(unit)
	day = claimRereadDay(day)
	if unit == "" || !claimRereadValidDay(day) {
		return
	}
	claimsRereadBackupDelete(p.st, p.roundKey, unit, day)
	if p.activeUnit == unit && p.activeDay == day {
		p.activeUnit = ""
		p.activeDay = ""
	}
}

// RestorePartialRefusal merges all backed-up pre-forget claim slices for
// (unit, day) back into their entries and clears the round's forgotten marker
// for (unit, day) so partial model refusals never cause net claim loss and a
// later full rerun performs forget-then-insert cleanly.
func (p *claimsRereadPass) RestorePartialRefusal(unit, day string) error {
	if p == nil || p.bank == nil {
		return nil
	}
	unit = strings.TrimSpace(unit)
	day = claimRereadDay(day)
	if unit == "" || !claimRereadValidDay(day) {
		return nil
	}
	backups := claimsRereadBackupTake(p.st, p.roundKey, unit, day)
	if len(backups) > 0 {
		ids := make([]string, 0, len(backups))
		for id := range backups {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			slice := backups[id]
			if slice == nil {
				continue
			}
			if err := p.bank.RestoreBackup(id, slice); err != nil {
				return err
			}
			p.RegisterFrozen(id, slice)
		}
	}
	claimsRereadUnmark(p.st, p.roundKey, unit, day)
	if p.activeUnit == unit && p.activeDay == day {
		p.activeUnit = ""
		p.activeDay = ""
	}
	return nil
}

// RecordObserved updates the in-memory index after a new sighting is inserted
// during the round.
func (p *claimsRereadPass) RecordObserved(id, unit, day string) {
	if p == nil || p.idx == nil {
		return
	}
	day = claimRereadDay(day)
	if p.targetDay != "" && day != p.targetDay {
		return
	}
	p.idx.AddUnit(id, unit)
}

// Finish clears the round marker from state and releases the in-memory index.
// Call this only when the round completes normally.
func (p *claimsRereadPass) Finish() {
	if p == nil {
		return
	}
	if p.targetDay != "" && strings.HasPrefix(p.roundKey, "daily:") {
		claimsRereadClearDay(p.st, p.targetDay)
		claimsRereadBackupClearDay(p.st, p.targetDay)
	} else {
		claimsRereadClear(p.st, p.roundKey)
		claimsRereadBackupClear(p.st, p.roundKey)
	}
	p.ClearActiveUnit()
	p.prevAuthEpoch = nil
	p.idx.Reset()
}

// Release frees the in-memory index while preserving store.State.ClaimsReread
// so a later checkpoint resume remembers which (unit, day) pairs were already
// forgotten.
func (p *claimsRereadPass) Release() {
	if p == nil {
		return
	}
	p.ClearActiveUnit()
	p.prevAuthEpoch = nil
	p.idx.Reset()
}

// scanClaimsBankUnitDay finds every entry holding (unit, day) by scanning the
// entire bank. Used as a fallback when querying outside targetDay and as the
// reference oracle in parity tests against claimUnitIndex.
func scanClaimsBankUnitDay(bank claimsBank, unit, day string) ([]string, error) {
	unit = strings.TrimSpace(unit)
	day = claimRereadDay(day)
	if unit == "" || !claimRereadValidDay(day) {
		return nil, nil
	}
	var out []string
	err := bank.RangeClaims(func(id string, c *entry.Claims) error {
		if c != nil && c.HasUnitDay(unit, day) {
			out = append(out, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}
