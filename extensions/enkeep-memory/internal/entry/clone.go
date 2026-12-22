package entry

import "slices"

// Gen returns the in-memory Copy-on-Write generation marker of e.
func (e *Entry) Gen() uint64 {
	if e == nil {
		return 0
	}
	return e.gen
}

// SetGen sets the in-memory Copy-on-Write generation marker of e.
func (e *Entry) SetGen(g uint64) {
	if e == nil {
		return
	}
	e.gen = g
}

// Clone returns a pure in-memory deep copy of e with zero JSON serialization and zero shared mutable slices or
// pointers. The returned copy starts at generation 0; callers publishing or mutating under CoW assign its generation.
func (e *Entry) Clone() *Entry {
	if e == nil {
		return nil
	}
	cp := *e
	cp.gen = 0
	if e.Situations != nil {
		cp.Situations = slices.Clone(e.Situations)
	}
	if e.Commitment != nil {
		cm := *e.Commitment
		cp.Commitment = &cm
	}
	if e.Vt != nil {
		// ValidTime holds only strings, so a struct copy is a full deep copy.
		vt := *e.Vt
		cp.Vt = &vt
	}
	if e.Categories != nil {
		cp.Categories = slices.Clone(e.Categories)
	}
	if e.CatsRemoved != nil {
		cp.CatsRemoved = slices.Clone(e.CatsRemoved)
	}
	if e.Scopes != nil {
		cp.Scopes = slices.Clone(e.Scopes)
	}
	if e.Evidence != nil {
		cp.Evidence = slices.Clone(e.Evidence)
	}
	if e.Members != nil {
		cp.Members = slices.Clone(e.Members)
	}
	if e.Counters != nil {
		cp.Counters = slices.Clone(e.Counters)
	}
	if e.ActiveDays != nil {
		cp.ActiveDays = slices.Clone(e.ActiveDays)
	}
	if e.Kinds != nil {
		cp.Kinds = slices.Clone(e.Kinds)
	}
	if e.Seed != nil {
		sd := *e.Seed
		cp.Seed = &sd
	}
	if e.User != nil {
		u := *e.User
		cp.User = &u
	}
	if e.Verdicts != nil {
		cp.Verdicts = slices.Clone(e.Verdicts)
	}
	if e.Export != nil {
		ex := *e.Export
		cp.Export = &ex
	}
	if e.Flags != nil {
		cp.Flags = slices.Clone(e.Flags)
	}
	if e.Leverage != nil {
		lv := *e.Leverage
		cp.Leverage = &lv
	}
	if e.ObservedSceneTypes != nil {
		cp.ObservedSceneTypes = slices.Clone(e.ObservedSceneTypes)
	}
	if e.ObservedUserWeeks != nil {
		cp.ObservedUserWeeks = slices.Clone(e.ObservedUserWeeks)
	}
	if e.MemberSummary != nil {
		cp.MemberSummary = e.MemberSummary.Clone()
	}
	if e.Claims != nil {
		cp.Claims = e.Claims.Clone()
	}
	return &cp
}
