package settle

import (
	"strings"
)

// This file implements applicability correction replay. It is the pure,
// append-order state machine behind ComputeApplicability: correction events
// are replayed in log order with revocation chains resolved first, mirroring
// the tombstone replay in settle.go (buildTombstoneState) rather than
// accumulating independent slices. The JSONL line format, validation, and
// codec live alongside this file in applicability_log.go, while on-disk
// persistence and locking live in internal/store; this type is the
// deterministic input ComputeApplicability folds.

// CorrectionDimension selects which applicability dimension a correction
// event targets. Every correction must name one dimension; events without an
// explicit dimension are inferred from their target fields (Place -> place,
// Actor -> actor, an All event with no target defaults to place).
type CorrectionDimension string

const (
	// CorrectionDimensionPlace targets the where dimension.
	CorrectionDimensionPlace CorrectionDimension = "place"
	// CorrectionDimensionActor targets the who-is-doing dimension.
	CorrectionDimensionActor CorrectionDimension = "actor"
)

// ApplicabilityCorrectionType is the kind of one applicability correction.
type ApplicabilityCorrectionType string

const (
	// ApplicabilityNotHere is the user's "this is not said/applicable here"
	// correction: the target joins the active exclusion set.
	ApplicabilityNotHere ApplicabilityCorrectionType = "not_applicable_here"
	// ApplicabilityHereToo is the user's "this applies here too" correction:
	// the target joins the active growth/allowed set and lifts a prior
	// exclusion for the same target.
	ApplicabilityHereToo ApplicabilityCorrectionType = "applies_here_too"
	// ApplicabilityRevoke cancels an earlier correction identified by
	// Revokes. A revoke only affects events that precede it; a revoke that is
	// itself revoked by a later effective revoke does not take effect.
	ApplicabilityRevoke ApplicabilityCorrectionType = "revoke_applicability"
)

// ApplicabilityCorrection is one correction event for one entry.
type ApplicabilityCorrection struct {
	ID   string                      `json:"id"`
	At   string                      `json:"at,omitempty"`
	Type ApplicabilityCorrectionType `json:"type"`
	// Dimension is the targeted dimension. Empty means infer from Place/Actor.
	Dimension CorrectionDimension `json:"dimension,omitempty"`
	// Revokes is the ID of an earlier event a Revoke event cancels.
	Revokes string `json:"revokes,omitempty"`
	// Place is the place-dimension target (a node on the place line).
	Place *Place `json:"place,omitempty"`
	// Actor is the actor-dimension target.
	Actor ActorRole `json:"actor,omitempty"`
	// All targets the whole dimension (every place or every actor).
	All bool `json:"all,omitempty"`
	// DirectUser marks the line as the user's own direct statement (C1-grade
	// evidence). Only a direct global "it is the same everywhere" widening
	// raises the dimension value to unlimited; a low-grade global widening is
	// recorded as basis only.
	DirectUser bool `json:"direct_user,omitempty"`
}

// widenedPlaceRecord keeps the active widened place along with the event
// metadata needed to emit deterministic provenance citations.
type widenedPlaceRecord struct {
	place Place
	at    string
	id    string
}

// correctionState is the folded active effect of a correction log. Maps are
// keyed by canonical coordinates/roles so same-target overrides collapse
// deterministically; slices are emitted sorted by the caller.
type correctionState struct {
	placeExcluded       map[string]Place
	placeWidened        map[string]widenedPlaceRecord
	placeExcludeAll     bool
	placeUnlimited      bool
	placeHasEmptySystem bool

	actorExcluded   map[ActorRole]bool
	actorWidened    map[ActorRole]bool
	actorExcludeAll bool
	actorUnlimited  bool

	// basis carries deterministic audit codes from low-grade/ignored events.
	basis []string
}

// cleanPlace normalizes the system key (lower-cased) and trims display
// whitespace on the remaining coordinates while preserving their casing.
func cleanPlace(p Place) Place {
	return Place{
		System:  normCoord(p.System),
		Space:   strings.TrimSpace(p.Space),
		Project: strings.TrimSpace(p.Project),
		Task:    strings.TrimSpace(p.Task),
	}
}

// correctionDimension resolves the explicit dimension (case-insensitively), or
// infers it from the event's target fields when Dimension is empty
// (compatibility with callers that omit Dimension). A non-empty unrecognized
// Dimension returns ("", false) so the event is ignored rather than defaulting
// to a place exclusion.
func correctionDimension(e ApplicabilityCorrection) (CorrectionDimension, bool) {
	if raw := normCoord(string(e.Dimension)); raw != "" {
		switch raw {
		case string(CorrectionDimensionPlace):
			return CorrectionDimensionPlace, true
		case string(CorrectionDimensionActor):
			return CorrectionDimensionActor, true
		default:
			return "", false
		}
	}
	if normalizeActorRole(e.Actor) != "" {
		return CorrectionDimensionActor, true
	}
	return CorrectionDimensionPlace, true
}

func normalizeCorrectionType(t ApplicabilityCorrectionType) ApplicabilityCorrectionType {
	return ApplicabilityCorrectionType(normCoord(string(t)))
}

// resolveRevokedIndices returns the slice indices of events whose effects are
// cancelled by an effective Revoke. The scan runs backwards so revoke chains
// (revoke of a revoke) resolve in the right order: a Revoke whose own index is
// revoked when reached has been cancelled by a later effective Revoke and
// therefore does not cancel its own target. A Revoke only cancels targets whose
// events strictly precede it in the log.
func resolveRevokedIndices(events []ApplicabilityCorrection) map[int]bool {
	if len(events) == 0 {
		return nil
	}
	hasRevoke := false
	for i := range events {
		if normalizeCorrectionType(events[i].Type) == ApplicabilityRevoke {
			hasRevoke = true
			break
		}
	}
	if !hasRevoke {
		return nil
	}
	indicesByID := make(map[string][]int, len(events))
	for i, e := range events {
		if id := strings.TrimSpace(e.ID); id != "" {
			indicesByID[id] = append(indicesByID[id], i)
		}
	}
	revoked := map[int]bool{}
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if normalizeCorrectionType(e.Type) != ApplicabilityRevoke {
			continue
		}
		if revoked[i] {
			// This revoke was itself cancelled by a later effective revoke.
			continue
		}
		target := strings.TrimSpace(e.Revokes)
		if target == "" {
			continue
		}
		for _, ti := range indicesByID[target] {
			if ti < i {
				revoked[ti] = true
			}
		}
	}
	return revoked
}

// replayApplicabilityCorrections folds the active events in append order.
// Later events override earlier ones in the same dimension:
//   - a concrete HereToo lifts prior NotHere exclusions at the same target or
//     any target covered by it, and joins the active widened set;
//   - a concrete NotHere removes prior HereToo widens at the same target or any
//     target covered by it, and joins the active exclusion set;
//   - a direct global HereToo clears prior ExcludeAll and local exclusions and
//     sets Unlimited;
//   - a global NotHere clears prior Unlimited, local widens, and local
//     exclusions, and sets ExcludeAll so no contradictory Unlimited+ExcludeAll
//     state can ever be produced.
func replayApplicabilityCorrections(events []ApplicabilityCorrection) correctionState {
	if len(events) == 0 {
		return correctionState{}
	}
	var st correctionState
	revoked := resolveRevokedIndices(events)

	for i, e := range events {
		if revoked[i] {
			continue
		}
		typ := normalizeCorrectionType(e.Type)
		if typ == ApplicabilityRevoke {
			// Revocation effects are resolved by resolveRevokedIndices; the
			// revoke event itself has no scope transition.
			continue
		}
		dim, ok := correctionDimension(e)
		if !ok {
			// An explicit but unrecognized dimension must not default
			// to place or actor; ignore the event and record the basis trace.
			st.basis = append(st.basis, "correction_dimension_unknown")
			continue
		}
		switch typ {
		case ApplicabilityNotHere:
			if dim == CorrectionDimensionActor {
				if e.All {
					st.actorExcludeAll = true
					st.actorUnlimited = false
					st.actorWidened = nil
					st.actorExcluded = nil
					continue
				}
				if r := normalizeActorRole(e.Actor); r != "" {
					if !isKnownActorRole(r) {
						st.basis = append(st.basis, "actor_correction_role_unknown")
						continue
					}
					if st.actorExcluded == nil {
						st.actorExcluded = map[ActorRole]bool{}
					}
					st.actorExcluded[r] = true
					delete(st.actorWidened, r)
				}
				continue
			}
			if e.All {
				st.placeExcludeAll = true
				st.placeUnlimited = false
				st.placeWidened = nil
				st.placeExcluded = nil
				continue
			}
			if e.Place != nil {
				p := cleanPlace(*e.Place)
				k := placeKey(p)
				if st.placeExcluded == nil {
					st.placeExcluded = map[string]Place{}
				}
				st.placeExcluded[k] = p
				delete(st.placeWidened, k)
				if len(st.placeWidened) > 0 {
					pn := explicitPlaceNode(p)
					for wk, wr := range st.placeWidened {
						if placeCovers(pn, explicitPlaceNode(wr.place)) {
							delete(st.placeWidened, wk)
						}
					}
				}
			}

		case ApplicabilityHereToo:
			if dim == CorrectionDimensionActor {
				if e.All {
					if e.DirectUser {
						st.actorUnlimited = true
						st.actorExcludeAll = false
						st.actorExcluded = nil
					} else {
						st.basis = append(st.basis, "actor_global_here_too_not_direct")
					}
					continue
				}
				if r := normalizeActorRole(e.Actor); r != "" {
					if !isKnownActorRole(r) {
						st.basis = append(st.basis, "actor_correction_role_unknown")
						continue
					}
					delete(st.actorExcluded, r)
					if st.actorWidened == nil {
						st.actorWidened = map[ActorRole]bool{}
					}
					st.actorWidened[r] = true
				}
				continue
			}
			if e.All {
				if e.DirectUser {
					st.placeUnlimited = true
					st.placeExcludeAll = false
					st.placeExcluded = nil
				} else {
					st.basis = append(st.basis, "place_global_here_too_not_direct")
				}
				continue
			}
			if e.Place != nil {
				p := cleanPlace(*e.Place)
				k := placeKey(p)
				delete(st.placeExcluded, k)
				if len(st.placeExcluded) > 0 {
					pn := explicitPlaceNode(p)
					for ek, ep := range st.placeExcluded {
						if placeCovers(pn, explicitPlaceNode(ep)) {
							delete(st.placeExcluded, ek)
						}
					}
				}
				if st.placeWidened == nil {
					st.placeWidened = map[string]widenedPlaceRecord{}
				}
				st.placeWidened[k] = widenedPlaceRecord{
					place: p,
					at:    strings.TrimSpace(e.At),
					id:    strings.TrimSpace(e.ID),
				}
			}
		}
	}

	for _, p := range st.placeExcluded {
		if normCoord(p.System) == "" {
			st.placeHasEmptySystem = true
			break
		}
	}
	if !st.placeHasEmptySystem {
		for _, wr := range st.placeWidened {
			if normCoord(wr.place.System) == "" {
				st.placeHasEmptySystem = true
				break
			}
		}
	}

	if len(st.basis) > 0 {
		st.basis = sortedUniqueStrings(st.basis)
	}
	return st
}

func placeMapValues(m map[string]Place) []Place {
	if len(m) == 0 {
		return nil
	}
	out := make([]Place, 0, len(m))
	for _, p := range m {
		out = append(out, p)
	}
	return out
}

func widenedPlaceValues(m map[string]widenedPlaceRecord) []Place {
	if len(m) == 0 {
		return nil
	}
	out := make([]Place, 0, len(m))
	for _, wr := range m {
		out = append(out, wr.place)
	}
	return out
}

func widenedPlaceCitations(m map[string]widenedPlaceRecord) []Citation {
	if len(m) == 0 {
		return nil
	}
	out := make([]Citation, 0, len(m))
	for _, wr := range m {
		if placeEmpty(wr.place) {
			continue
		}
		day := wr.at
		if len(day) >= 10 && day[4] == '-' && day[7] == '-' {
			day = day[:10]
		}
		ref := ""
		if wr.id != "" {
			ref = SourceCorrection + "/" + wr.id
		}
		out = append(out, Citation{
			System: normCoord(wr.place.System),
			Place:  wr.place,
			Day:    day,
			Source: SourceCorrection,
			Ref:    ref,
		})
	}
	return out
}

func actorMapKeys(m map[ActorRole]bool) []ActorRole {
	if len(m) == 0 {
		return nil
	}
	out := make([]ActorRole, 0, len(m))
	for r := range m {
		out = append(out, r)
	}
	return out
}
