package settle

import (
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// ActorRole is the "who is doing" value of the actor dimension (design 3.2):
// the main conversation, a direction supervisor, a dispatched worker
// assistant, or a background/scheduled session.
type ActorRole string

const (
	// ActorMain is the user's main conversation (the top layer of the place
	// line for the where dimension as well).
	ActorMain ActorRole = "main"
	// ActorLeader is a direction/supervisor session bound to a direction.
	ActorLeader ActorRole = "leader"
	// ActorWorker is a dispatched or coding assistant doing a task.
	ActorWorker ActorRole = "worker"
	// ActorBackground is a scheduled, patrol or batch session.
	ActorBackground ActorRole = "background"
)

// SessionFacts are the deterministic facts of the session at assembly time.
// The caller (the future Hub/extension wiring) supplies them from the session
// context; this package never discovers them itself.
type SessionFacts struct {
	// Place is the current session's coordinate path on the place line.
	Place Place `json:"place"`
	// MainConversation marks the user's main dialogue. The main conversation is
	// checked against the system only (its space slug, e.g. a configured "main"
	// space, does not conflict with business spaces).
	MainConversation bool `json:"main_conversation,omitempty"`
	// Actor is who is doing in the current session. Empty or unrecognized
	// values (outside main/leader/worker/background) are treated as unknown; an
	// actor-limited or actor-excluded entry is then shown with
	// ActorUnverified=true instead of being hidden.
	Actor ActorRole `json:"actor,omitempty"`
	// Now is the deterministic current moment at one of the locked
	// precisions: "YYYY", "YYYY-MM" or "YYYY-MM-DD".
	Now string `json:"now"`
}

// HideReason is the machine-readable reason a MatchResult is not shown.
type HideReason string

const (
	// HidePlaceMismatch is a positive place constraint with no line match.
	HidePlaceMismatch HideReason = "place_mismatch"
	// HidePlaceCorrected hits an active "not applicable here" correction.
	HidePlaceCorrected HideReason = "place_corrected"
	// HideActorMismatch is an actor constraint that excludes the current actor.
	HideActorMismatch HideReason = "actor_mismatch"
	// HideActorCorrected hits an active actor exclusion correction.
	HideActorCorrected HideReason = "actor_corrected"
	// HideExpired is a time bound (date interval or resolved to-do close).
	HideExpired HideReason = "expired"
	// HideUserRejected marks an entry whose supporting members were marked wrong
	// or deleted by the user.
	HideUserRejected HideReason = "user_rejected"
)

// CiteReason values explain the citation-tail decision for a shown result.
const (
	// CiteReasonEvidencedHere means the unstated-reach entry has a UsedAt
	// place on the current session's line at the session position or above
	// it, so the locality is already evidenced and no tail note is appended.
	CiteReasonEvidencedHere = "evidenced_here"
	// CiteReasonUnstatedOrigin means the reach was never stated and no
	// UsedAt place wraps the current session; the source note is returned.
	CiteReasonUnstatedOrigin = "unstated_origin"
)

// MatchResult is the pure matching outcome for one entry against one session.
// When Shown is false Reason carries the fixed-precedence exclusion cause and
// Detail a deterministic English explanation for audits/tests. When Shown is
// true Cite/CiteReason/CitationNote describe the line-tail provenance
// decision; Citations are always returned (a defensive copy) for the assembly
// layer to render localized provenance (the library returns structured results
// and leaves user-facing copy to the assembly layer). PlaceUnverified and
// ActorUnverified mark session facts or entry coordinates that were too
// incomplete to verify a constraint or exclusion while still carrying the entry.
type MatchResult struct {
	Shown           bool       `json:"shown"`
	Reason          HideReason `json:"reason,omitempty"`
	Detail          string     `json:"detail,omitempty"`
	Cite            bool       `json:"cite"`
	CiteReason      string     `json:"cite_reason,omitempty"`
	CitationNote    string     `json:"citation_note,omitempty"`
	Citations       []Citation `json:"citations"`
	PlaceUnverified bool       `json:"place_unverified,omitempty"`
	ActorUnverified bool       `json:"actor_unverified,omitempty"`
}

// Match checks the three computed readings against the current session facts
// under the governing principle: exclusion needs evidence, removing a
// citation needs evidence, and unknown facts neither exclude nor suppress.
// All place-line decisions (exclusions, positive constraints, citation
// suppression, and unverified marking) delegate exclusively to the geometry
// primitives in applicability_place.go.
//
// Evaluation order: place correction exclusions, positive place constraint,
// actor corrections and constraint, time expiry, then the per-session
// citation-tail decision. The first hard failure is reported.
func Match(a Applicability, f SessionFacts) MatchResult {
	return matchApplicability(a, f, true)
}

func matchApplicability(a Applicability, f SessionFacts, renderNote bool) MatchResult {
	r := MatchResult{Shown: true, Citations: cloneCitations(a.Citations)}
	actor := normalizeActorRole(f.Actor)
	if actor != "" && !isKnownActorRole(actor) {
		// An unrecognized session actor role (outside the four locked roles
		// main/leader/worker/background) is treated as unknown/empty so it
		// carries with ActorUnverified rather than hiding as actor_mismatch.
		actor = ""
	}

	sessNode := sessionPlaceNode(f)
	sessSysUnknown := sessNode.kind == placeKindSystemUnknown

	placeUnverified := a.Place.SystemUnknown || sessSysUnknown
	actorUnverified := false

	// --- Place correction exclusions (hard evidence) ---
	if a.Place.ExcludeAll {
		lifted := false
		unknownLift := false
		for _, w := range a.Place.WidenedTo {
			wn := explicitPlaceNode(w)
			// Use placeSameLine (the same predicate as LimitedTo) so
			// "exclude all, then applies here at project B" agrees with a
			// project-B limited entry in the main conversation.
			if placeSameLine(wn, sessNode) {
				lifted = true
				break
			}
			if placeIndeterminate(wn, sessNode) {
				unknownLift = true
			}
		}
		if !lifted {
			if unknownLift {
				placeUnverified = true
			} else {
				return hiddenResult(r, HidePlaceCorrected,
					"corrected as not applicable at every place")
			}
		}
	}
	for _, x := range a.Place.NotApplicableAt {
		xn := explicitPlaceNode(x)
		switch {
		case placeCovers(xn, sessNode):
			lifted, unknownLift := widenedLiftsExclusion(xn, a.Place.WidenedTo, sessNode)
			if lifted {
				continue
			}
			if unknownLift {
				placeUnverified = true
				continue
			}
			return hiddenResult(r, HidePlaceCorrected,
				"corrected as not applicable at "+placeLabel(x))
		case placeIndeterminate(xn, sessNode):
			// Indeterminate place relation: cannot verify whether the exclusion
			// covers this session (e.g. coarse session, missing layer, empty system).
			placeUnverified = true
		}
	}

	// --- Positive place constraint ---
	if a.Place.Value == TriLimited && len(a.Place.LimitedTo) > 0 {
		matched := false
		unknown := false
		for _, c := range a.Place.LimitedTo {
			cn := explicitPlaceNode(c)
			if placeSameLine(cn, sessNode) {
				matched = true
				break
			}
			if placeIndeterminate(cn, sessNode) {
				unknown = true
			}
		}
		if !matched {
			if unknown {
				// Same system without conflict (missing session/constraint
				// layer or coarse session) or unknown system -> carry + mark.
				placeUnverified = true
			} else {
				return hiddenResult(r, HidePlaceMismatch,
					"current place "+placeLabel(f.Place)+" is not on the entry's limited place line")
			}
		}
	}

	// --- Actor dimension ---
	if a.Actor.ExcludeAll {
		switch {
		case len(a.Actor.WidenedTo) == 0:
			return hiddenResult(r, HideActorCorrected,
				"corrected as not applicable for every actor")
		case actor == "":
			actorUnverified = true
		case !roleIn(actor, a.Actor.WidenedTo):
			return hiddenResult(r, HideActorCorrected,
				"corrected as not applicable for every actor")
		}
	}
	if len(a.Actor.Excluded) > 0 {
		switch {
		case actor == "":
			// Session actor unknown: cannot verify exclusion; carry and mark
			// instead of silently ignoring.
			actorUnverified = true
		case roleIn(actor, a.Actor.Excluded):
			return hiddenResult(r, HideActorCorrected,
				"corrected as not applicable for actor "+string(actor))
		}
	}
	if a.Actor.Value == TriLimited && len(a.Actor.LimitedTo) > 0 {
		switch {
		case actor == "":
			// Session actor unknown: carry and mark, never hide.
			actorUnverified = true
		case !roleIn(actor, a.Actor.LimitedTo):
			return hiddenResult(r, HideActorMismatch,
				"current actor "+actorLabel(actor)+" is outside the limited actors ["+rolesLabel(a.Actor.LimitedTo)+"]")
		}
	}

	// --- Time dimension (reuses the locked half-open primitive) ---
	if active, why := timeDimensionActive(a.Time, f.Now); !active {
		return hiddenResult(r, HideExpired, why)
	}

	// --- Citation tail for the unstated place reach, per session ---
	if a.Place.Value == TriUnstated && (len(a.Citations) > 0 || len(a.Place.UsedAt) > 0) {
		if citationEvidencedHere(a.Place, sessNode) {
			r.Cite = false
			r.CiteReason = CiteReasonEvidencedHere
			r.CitationNote = ""
		} else {
			r.Cite = true
			r.CiteReason = CiteReasonUnstatedOrigin
			if len(a.Citations) > 0 {
				if renderNote {
					r.CitationNote = RenderCitationNote(a.Citations)
				}
			} else {
				synth := citationsFromPlaces(a.Place.UsedAt)
				r.Citations = synth
				if renderNote {
					r.CitationNote = RenderCitationNote(synth)
				}
			}
		}
	}

	r.PlaceUnverified = placeUnverified
	r.ActorUnverified = actorUnverified
	return r
}

// matchApplicabilityPrecomputed evaluates a against a pre-normalized session
// using precomputed placeNodes from pg, avoiding repeated normCoord,
// mainRootSystemSet, and (when needCitations is false) cloneCitations work.
func matchApplicabilityPrecomputed(
	a Applicability,
	pg *precomputedGroup,
	f SessionFacts,
	sessNode placeNode,
	actor ActorRole,
	evalCite bool,
	needCitations bool,
	renderNote bool,
) MatchResult {
	var r MatchResult
	r.Shown = true
	if needCitations {
		r.Citations = cloneCitations(a.Citations)
	}
	sessSysUnknown := sessNode.kind == placeKindSystemUnknown

	placeUnverified := a.Place.SystemUnknown || sessSysUnknown
	actorUnverified := false

	// --- Place correction exclusions (hard evidence) ---
	if a.Place.ExcludeAll {
		lifted := false
		unknownLift := false
		for _, wn := range pg.widenedTo {
			if placeSameLine(wn, sessNode) {
				lifted = true
				break
			}
			if placeIndeterminate(wn, sessNode) {
				unknownLift = true
			}
		}
		if !lifted {
			if unknownLift {
				placeUnverified = true
			} else {
				return hiddenResult(r, HidePlaceCorrected,
					"corrected as not applicable at every place")
			}
		}
	}
	for i, xn := range pg.notApplicableAt {
		switch {
		case placeCovers(xn, sessNode):
			lifted, unknownLift := widenedLiftsExclusionNodes(xn, pg.widenedTo, sessNode)
			if lifted {
				continue
			}
			if unknownLift {
				placeUnverified = true
				continue
			}
			return hiddenResult(r, HidePlaceCorrected,
				"corrected as not applicable at "+placeLabel(a.Place.NotApplicableAt[i]))
		case placeIndeterminate(xn, sessNode):
			placeUnverified = true
		}
	}

	// --- Positive place constraint ---
	if a.Place.Value == TriLimited && len(pg.limitedTo) > 0 {
		matched := false
		unknown := false
		for _, cn := range pg.limitedTo {
			if placeSameLine(cn, sessNode) {
				matched = true
				break
			}
			if placeIndeterminate(cn, sessNode) {
				unknown = true
			}
		}
		if !matched {
			if unknown {
				placeUnverified = true
			} else {
				return hiddenResult(r, HidePlaceMismatch,
					"current place "+placeLabel(f.Place)+" is not on the entry's limited place line")
			}
		}
	}

	// --- Actor dimension ---
	if a.Actor.ExcludeAll {
		switch {
		case len(a.Actor.WidenedTo) == 0:
			return hiddenResult(r, HideActorCorrected,
				"corrected as not applicable for every actor")
		case actor == "":
			actorUnverified = true
		case !roleIn(actor, a.Actor.WidenedTo):
			return hiddenResult(r, HideActorCorrected,
				"corrected as not applicable for every actor")
		}
	}
	if len(a.Actor.Excluded) > 0 {
		switch {
		case actor == "":
			actorUnverified = true
		case roleIn(actor, a.Actor.Excluded):
			return hiddenResult(r, HideActorCorrected,
				"corrected as not applicable for actor "+string(actor))
		}
	}
	if a.Actor.Value == TriLimited && len(a.Actor.LimitedTo) > 0 {
		switch {
		case actor == "":
			actorUnverified = true
		case !roleIn(actor, a.Actor.LimitedTo):
			return hiddenResult(r, HideActorMismatch,
				"current actor "+actorLabel(actor)+" is outside the limited actors ["+rolesLabel(a.Actor.LimitedTo)+"]")
		}
	}

	// --- Time dimension (reuses the locked half-open primitive) ---
	if active, why := timeDimensionActive(a.Time, f.Now); !active {
		return hiddenResult(r, HideExpired, why)
	}

	// --- Citation tail for the unstated place reach, per session ---
	if evalCite && a.Place.Value == TriUnstated && (len(a.Citations) > 0 || len(pg.usedAt) > 0) {
		if citationEvidencedHereNodes(pg.usedAt, sessNode) {
			r.Cite = false
			r.CiteReason = CiteReasonEvidencedHere
			r.CitationNote = ""
		} else {
			r.Cite = true
			r.CiteReason = CiteReasonUnstatedOrigin
			if len(a.Citations) > 0 {
				if renderNote {
					r.CitationNote = RenderCitationNote(a.Citations)
				}
			} else if needCitations || renderNote {
				synth := citationsFromPlaces(a.Place.UsedAt)
				r.Citations = synth
				if renderNote {
					r.CitationNote = RenderCitationNote(synth)
				}
			}
		}
	}

	r.PlaceUnverified = placeUnverified
	r.ActorUnverified = actorUnverified
	return r
}

// widenedLiftsExclusionNodes is widenedLiftsExclusion operating on precomputed
// explicit placeNodes.
func widenedLiftsExclusionNodes(xn placeNode, widened []placeNode, sessNode placeNode) (lifted bool, unknownLift bool) {
	for _, wn := range widened {
		if placeCompare(xn, wn) != placeRelAncestor {
			continue
		}
		if placeCovers(wn, sessNode) {
			return true, false
		}
		if placeIndeterminate(wn, sessNode) {
			unknownLift = true
		}
	}
	return false, unknownLift
}

func citationEvidencedHereNodes(usedAt []placeNode, sessNode placeNode) bool {
	for _, un := range usedAt {
		if placeCovers(un, sessNode) {
			return true
		}
	}
	return false
}

// widenedLiftsExclusion checks whether an active narrower widening in widened
// overrides exclusion xn for sessNode. By the correction-replay invariant, any
// w remaining in WidenedTo with placeCompare(xn, wn) == placeRelAncestor was
// appended strictly after xn (an earlier w would have been removed when xn was
// replayed).
func widenedLiftsExclusion(xn placeNode, widened []Place, sessNode placeNode) (lifted bool, unknownLift bool) {
	for _, w := range widened {
		wn := explicitPlaceNode(w)
		if placeCompare(xn, wn) != placeRelAncestor {
			continue
		}
		if placeCovers(wn, sessNode) {
			return true, false
		}
		if placeIndeterminate(wn, sessNode) {
			unknownLift = true
		}
	}
	return false, unknownLift
}

func hiddenResult(r MatchResult, reason HideReason, detail string) MatchResult {
	r.Shown = false
	r.Reason = reason
	r.Detail = detail
	r.Cite = false
	r.CiteReason = ""
	r.CitationNote = ""
	r.PlaceUnverified = false
	r.ActorUnverified = false
	return r
}

func cloneCitations(cs []Citation) []Citation {
	if len(cs) == 0 {
		return []Citation{}
	}
	out := make([]Citation, len(cs))
	copy(out, cs)
	return out
}

// mainRootPersonaOnly is a package-private, strictly read-only shared map for
// the common single-system Persona main-root case so hot folding avoids
// per-group map allocations. Callers of mainRootSystemSet MUST treat the
// returned map as immutable (read-only lookup only; never assign or delete).
var mainRootPersonaOnly = map[string]bool{SystemPersona: true}

// mainRootSystemSet returns a read-only lookup set for systems. The returned
// map may alias mainRootPersonaOnly and MUST NOT be mutated by callers.
func mainRootSystemSet(systems []string) map[string]bool {
	if len(systems) == 0 {
		return nil
	}
	if len(systems) == 1 && normCoord(systems[0]) == SystemPersona {
		return mainRootPersonaOnly
	}
	out := make(map[string]bool, len(systems))
	for _, s := range systems {
		if k := normCoord(s); k != "" {
			out[k] = true
		}
	}
	return out
}

// citationEvidencedHere implements the per-session citation suppression rule:
// a UsedAt origin covers the current session iff placeCovers(usedNode, sessNode)
// holds. True main-conversation origins (recorded in MainRootSystems) project
// to placeKindSystemRoot and wrap all same-system sessions; unlocated non-main
// origins and bare seed origins project to placeKindUnlocated and cover
// nothing. Empty-system nodes never suppress citations.
func citationEvidencedHere(pa PlaceApplicability, sessNode placeNode) bool {
	mainRoots := mainRootSystemSet(pa.MainRootSystems)
	for _, u := range pa.UsedAt {
		if placeCovers(usedPlaceNode(u, mainRoots), sessNode) {
			return true
		}
	}
	return false
}

// citationsFromPlaces synthesizes structured citations from UsedAt when a
// caller constructs Applicability with UsedAt populated and empty Citations.
func citationsFromPlaces(ps []Place) []Citation {
	out := make([]Citation, 0, len(ps))
	for _, p := range ps {
		if placeEmpty(p) {
			continue
		}
		out = append(out, Citation{
			System: normCoord(p.System),
			Place:  cleanPlace(p),
		})
	}
	return out
}

// timeDimensionActive evaluates the time reading at now. The date interval and
// the resolved to-do close reference both go through the single locked
// settle.Valid half-open primitive; an unresolved to-do reference is an
// open end and never expires.
func timeDimensionActive(t TimeApplicability, now string) (bool, string) {
	tp := TimePoint(strings.TrimSpace(now))
	if t.Vt != nil && !Valid(t.Vt, tp) {
		return false, "the entry's valid-time interval does not cover " + string(tp)
	}
	if t.TodoEnd != nil && strings.TrimSpace(t.TodoEnd.ResolvedAt) != "" {
		end := &entry.ValidTime{T: strings.TrimSpace(t.TodoEnd.ResolvedAt)}
		if !Valid(end, tp) {
			return false, "the referenced to-do " + t.TodoEnd.TodoID + " closed on " + t.TodoEnd.ResolvedAt
		}
	}
	return true, ""
}

// RenderCitationNote renders the deterministic English line-tail provenance
// note from citations (evidence rows, uncovered seed origins, and active
// "applies here too" correction places). It deduplicates identical coordinate
// paths and sorts the rendered parts; the structured Citations and Place.UsedAt
// remain the source of truth for localized rendering by the assembly layer.
func RenderCitationNote(cs []Citation) string {
	parts := make([]string, 0, len(cs))
	seen := map[string]bool{}
	for _, c := range cs {
		fields := make([]string, 0, 6)
		if sys := normCoord(c.System); sys != "" {
			fields = append(fields, sys)
		} else {
			fields = append(fields, SystemUnknown)
		}
		if sp := strings.TrimSpace(c.Place.Space); sp != "" {
			fields = append(fields, sp)
		}
		if pr := strings.TrimSpace(c.Place.Project); pr != "" {
			fields = append(fields, pr)
		}
		ref := strings.TrimSpace(c.Ref)
		if tk := strings.TrimSpace(c.Place.Task); tk != "" && !strings.EqualFold(tk, ref) {
			fields = append(fields, tk)
		}
		if day := strings.TrimSpace(c.Day); day != "" {
			fields = append(fields, day)
		}
		if ref != "" {
			fields = append(fields, ref)
		}
		s := strings.Join(fields, " / ")
		if seen[s] {
			continue
		}
		seen[s] = true
		parts = append(parts, s)
	}
	sort.Strings(parts)
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, "; ") + ")"
}

func roleIn(r ActorRole, set []ActorRole) bool {
	for _, x := range set {
		if x == r {
			return true
		}
	}
	return false
}

func actorLabel(r ActorRole) string {
	if strings.TrimSpace(string(r)) == "" {
		return "unspecified"
	}
	return string(r)
}

func rolesLabel(rs []ActorRole) string {
	parts := make([]string, 0, len(rs))
	for _, r := range rs {
		parts = append(parts, string(r))
	}
	return strings.Join(parts, ",")
}

func placeLabel(p Place) string {
	parts := make([]string, 0, 4)
	if p.System != "" {
		parts = append(parts, "system="+p.System)
	}
	if p.Space != "" {
		parts = append(parts, "space="+p.Space)
	}
	if p.Project != "" {
		parts = append(parts, "project="+p.Project)
	}
	if p.Task != "" {
		parts = append(parts, "task="+p.Task)
	}
	if len(parts) == 0 {
		return "root"
	}
	return strings.Join(parts, ", ")
}
