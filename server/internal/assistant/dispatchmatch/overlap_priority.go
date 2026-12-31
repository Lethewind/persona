package dispatchmatch

import "github.com/nwverse/persona/server/internal/wireids"

// OverlapCandidatePriority keeps the first confirmed candidate, or all suspected candidates while
// preferring an uncovered one over an early covered candidate. Indexes refer to the ordered candidates.
type OverlapCandidatePriority struct {
	confirmed      int
	primary        int
	primaryCovered bool
	candidates     []int
	ids            []wireids.TodoID
}

// NewOverlapCandidatePriority starts with no candidate.
func NewOverlapCandidatePriority() OverlapCandidatePriority {
	return OverlapCandidatePriority{confirmed: -1, primary: -1}
}

// Add records one suspected candidate and promotes it when it is the first uncovered candidate after a
// covered primary. Later candidates remain available as additional separation requirements.
func (p *OverlapCandidatePriority) Add(candidate int, id wireids.TodoID, covered bool) {
	if p.confirmed >= 0 {
		return
	}
	if p.primary < 0 || !covered && p.primaryCovered {
		p.primary, p.primaryCovered = candidate, covered
	}
	p.candidates = append(p.candidates, candidate)
	p.ids = append(p.ids, id)
}

// Confirm records the first confirmed candidate and freezes suspected-candidate accumulation.
func (p *OverlapCandidatePriority) Confirm(candidate int) {
	if p.confirmed < 0 {
		p.confirmed = candidate
		p.primary = -1
		p.candidates = nil
		p.ids = nil
	}
}

// Winner returns the selected index and whether it is a confirmed overlap.
func (p OverlapCandidatePriority) Winner() (index int, confirmed, ok bool) {
	if p.confirmed >= 0 {
		return p.confirmed, true, true
	}
	return p.primary, false, p.primary >= 0
}

// Additional returns every other suspected candidate index in encounter order.
func (p OverlapCandidatePriority) Additional() []int {
	if p.confirmed >= 0 || p.primary < 0 {
		return nil
	}
	out := make([]int, 0, len(p.candidates)-1)
	for _, candidate := range p.candidates {
		if candidate != p.primary {
			out = append(out, candidate)
		}
	}
	return out
}

// AdditionalIDs returns every other suspected to-do ID in encounter order.
func (p OverlapCandidatePriority) AdditionalIDs() []wireids.TodoID {
	indexes := p.Additional()
	out := make([]wireids.TodoID, 0, len(indexes))
	for _, index := range indexes {
		for i, candidate := range p.candidates {
			if candidate == index {
				out = append(out, p.ids[i])
				break
			}
		}
	}
	return out
}
