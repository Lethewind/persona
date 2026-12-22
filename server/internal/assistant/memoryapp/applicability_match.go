package memoryapp

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// SystemPersona is the current Hub's system coordinate. A place block that
// names another system only matches there: two systems have no common ancestor.
const SystemPersona = "persona"

// ExtensionEntryIDPrefix is the prefix the assembler adds to a memory
// extension's local entry id. The journal and its read API use the local id
// without it, as memory.entries does.
const ExtensionEntryIDPrefix = "memory-extension:"

// Place levels in CurrentPlace's coordinate array.
const (
	PlaceSystem = iota
	PlaceSpace
	PlaceProject
	PlaceTask
)

// Place relation values. They are untyped constants so this library adds no
// named primitive type to the assistant component ratchet.
const (
	placeConflict = iota
	placeUnknown
	placeEqual
	placeAncestor
	placeDescendant
)

// placeNode is one normalized position on the wide-to-narrow line. root marks
// a system-level node (the main conversation or an explicit system ref),
// unlocated a same-system non-main session with no known lower coordinate,
// and systemUnknown a node whose system is empty.
type placeNode struct {
	coords        [4]string
	root          bool
	unlocated     bool
	systemUnknown bool
}

// CurrentPlace normalizes the facts the Hub knows for one assembly: system,
// space slug, project/workspace slug and task/session id. Empty levels are
// unknown, not a conflict by themselves.
func CurrentPlace(system, space, project, task string) [4]string {
	return [4]string{placeCoord(system), placeCoord(space), placeCoord(project), placeCoord(task)}
}

// Allows reports whether an extension entry carrying the optional triple is
// eligible for the current assembly. A nil block imposes no condition. The
// switch lives in the caller: when it is off the caller does not call here.
//
// The governing rule is that exclusion needs evidence. A proven disjoint
// place, a listed actor role that is known and absent, a future start, an
// elapsed end date or a closed referenced to-do hides the entry. Missing or
// uncomparable facts fail open and carry it; "unstated" never narrows.
func Allows(where *proto.AssistantEntryWhere, who *proto.AssistantEntryWho, when *proto.AssistantEntryWhen,
	place [4]string, main bool, role string, now time.Time, todoClosed func(string) bool) bool {
	return whereAllows(where, place, main) && whoAllows(who, role) && whenAllows(when, now, todoClosed)
}

// whereAllows resolves excluded and reincluded by the deepest place covering
// the current session: the nearest correction wins, and at equal depth the
// exclusion does. Only when a strictly deeper reincluded node wins do the
// excluded nodes stop applying; a limited block's positive places still run.
func whereAllows(w *proto.AssistantEntryWhere, place [4]string, main bool) bool {
	if w == nil {
		return true
	}
	maxExcl, maxReinc := -1, -1
	for _, x := range w.Excluded {
		maxExcl = max(maxExcl, placeCoverDepth(x, place, main))
	}
	for _, r := range w.Reincluded {
		maxReinc = max(maxReinc, placeCoverDepth(r, place, main))
	}
	if maxExcl >= 0 && maxExcl >= maxReinc {
		return false
	}
	session := sessionPlaceNode(place, main)
	if w.Mode != proto.AssistantEntryApplicabilityLimited || len(w.Places) == 0 {
		return true
	}
	matched, indeterminate := false, false
	for _, p := range w.Places {
		switch placeCompare(referencePlaceNode(p, place[PlaceSystem]), session) {
		case placeEqual, placeAncestor, placeDescendant:
			matched = true
		case placeUnknown:
			indeterminate = true
		}
		if matched {
			break
		}
	}
	// No proven line match but at least one uncomparable coordinate: carry
	// rather than treating missing evidence as a mismatch.
	return matched || indeterminate
}

// placeCoverDepth is how specifically ref covers the current session:
// PlaceSystem(0) through PlaceTask(3), or -1 when it does not cover it. Main
// is the system root, so only a same-system ref or an explicit main-space /
// main-session name covers it; ordinary lower refs do not.
func placeCoverDepth(ref proto.AssistantEntryPlace, place [4]string, main bool) int {
	if main {
		if ref.Kind == proto.AssistantEntryPlaceSystem {
			if system := place[PlaceSystem]; system != "" && placeCoord(string(ref.ID)) == system {
				return PlaceSystem
			}
			return -1
		}
		if mainExplicitlyNames(ref, place, main) {
			switch ref.Kind {
			case proto.AssistantEntryPlaceSpace:
				return PlaceSpace
			case proto.AssistantEntryPlaceTask:
				return PlaceTask
			}
		}
		return -1
	}
	session := sessionPlaceNode(place, false)
	rn := referencePlaceNode(ref, place[PlaceSystem])
	switch placeCompare(rn, session) {
	case placeEqual, placeAncestor:
		return finestPlaceLevel(rn.coords)
	}
	return -1
}

// mainExplicitlyNames covers the two ways a flat place ref can name the main
// conversation below the system root: the main-space alias (or the
// conversation's actual known space slug) and the main session/task id.
// An ordinary lower project/space ref does not cover the main root. It is
// shared by excluded and reincluded so the two are symmetric.
func mainExplicitlyNames(x proto.AssistantEntryPlace, place [4]string, main bool) bool {
	if !main {
		return false
	}
	id := placeCoord(string(x.ID))
	switch x.Kind {
	case proto.AssistantEntryPlaceSpace:
		return id == "main" || (place[PlaceSpace] != "" && id == place[PlaceSpace])
	case proto.AssistantEntryPlaceTask:
		return place[PlaceTask] != "" && id == place[PlaceTask]
	}
	return false
}

// whoAllows checks a limited actor list. An empty list, an unknown current
// role and any/unstated modes fail open, exactly like unknown place facts.
func whoAllows(w *proto.AssistantEntryWho, role string) bool {
	if w == nil || w.Mode != proto.AssistantEntryApplicabilityLimited || len(w.Executors) == 0 {
		return true
	}
	role = placeCoord(role)
	if !slices.Contains([]string{"main", "leader", "worker", "background"}, role) {
		return true
	}
	return slices.Contains(w.Executors, role)
}

// whenAllows checks the entry's own start/end bounds. Dates may have year,
// month or day precision: a start period begins at its first day and an end
// period ends after its last day, so 2026-12 covers every December day.
// An unresolved to-do ref is an open end and does not hide the entry.
func whenAllows(w *proto.AssistantEntryWhen, now time.Time, todoClosed func(string) bool) bool {
	if w == nil || now.IsZero() {
		return true
	}
	day := now.Format("2006-01-02")
	if date := strings.TrimSpace(w.Start); date != "" && dateShapeOK(date) && day[:len(date)] < date {
		return false
	}
	if w.End == nil {
		return true
	}
	if date := strings.TrimSpace(w.End.Date); date != "" && dateShapeOK(date) && day[:len(date)] > date {
		return false
	}
	if w.End.Event == "todo_closed" && todoClosed != nil && todoClosed(strings.TrimSpace(w.End.Ref)) {
		return false
	}
	return true
}

// dateShapeOK reports whether s is one of the three accepted prefix shapes.
// The boundary already calendar-validates dates; this keeps a malformed value
// on the fail-open path rather than slicing past its length.
func dateShapeOK(s string) bool {
	switch len(s) {
	case 4, 7, 10:
		return whenDatePattern.MatchString(s)
	}
	return false
}

func placeCoord(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// sessionPlaceNode projects the receiving conversation's facts. Main is the
// top of the current system's line and ignores its own space slug for positive
// geometry; a non-main session with no lower coordinate is unlocated, which
// never proves a conflict with a same-system concrete place.
func sessionPlaceNode(place [4]string, main bool) placeNode {
	n := placeNode{coords: place}
	if place[PlaceSystem] == "" {
		n.systemUnknown = true
		return n
	}
	if main {
		n.root = true
		n.coords = [4]string{place[PlaceSystem], "", "", ""}
		return n
	}
	if place[PlaceSpace] == "" && place[PlaceProject] == "" && place[PlaceTask] == "" {
		n.unlocated = true
	}
	return n
}

// referencePlaceNode projects one flat wire ref. A system ref names the
// system root; lower refs are read inside the current system because the flat
// block carries no system on each of them. A caller that needs to mark an
// external origin sends an explicit system ref.
func referencePlaceNode(p proto.AssistantEntryPlace, currentSystem string) placeNode {
	n := placeNode{}
	id := placeCoord(string(p.ID))
	switch p.Kind {
	case proto.AssistantEntryPlaceSystem:
		n.coords[PlaceSystem] = id
		n.root = true
	case proto.AssistantEntryPlaceSpace:
		n.coords = [4]string{placeCoord(currentSystem), id, "", ""}
	case proto.AssistantEntryPlaceProject:
		n.coords = [4]string{placeCoord(currentSystem), "", id, ""}
	case proto.AssistantEntryPlaceTask:
		n.coords = [4]string{placeCoord(currentSystem), "", "", id}
	default:
		n.systemUnknown = true
	}
	if n.coords[PlaceSystem] == "" {
		n.systemUnknown = true
	}
	if p.Kind == proto.AssistantEntryPlaceSystem && id == "" {
		n.systemUnknown = true
	}
	return n
}

// placeCompare is the geometry shared by positive matching and exclusions.
// Two different systems conflict. Within one system, a root covers every
// lower node, an unlocated node is indeterminate, and two concrete nodes
// conflict when a level both name differs. Otherwise the finest known level
// decides ancestor/descendant coverage, bridging a missing middle level only
// when the ancestor's own coordinate matches.
func placeCompare(a, b placeNode) int {
	if a.systemUnknown || b.systemUnknown {
		return placeUnknown
	}
	if a.coords[PlaceSystem] != b.coords[PlaceSystem] {
		return placeConflict
	}
	if a.root && b.root {
		return placeEqual
	}
	if a.root {
		return placeAncestor
	}
	if b.root {
		return placeDescendant
	}
	if a.unlocated || b.unlocated {
		return placeUnknown
	}
	for i := PlaceSpace; i <= PlaceTask; i++ {
		if a.coords[i] != "" && b.coords[i] != "" && a.coords[i] != b.coords[i] {
			return placeConflict
		}
	}
	la, lb := finestPlaceLevel(a.coords), finestPlaceLevel(b.coords)
	if la <= PlaceSystem || lb <= PlaceSystem {
		return placeUnknown
	}
	aCoversB := la <= lb && b.coords[la] == a.coords[la]
	bCoversA := lb <= la && a.coords[lb] == b.coords[lb]
	switch {
	case aCoversB && bCoversA:
		return placeEqual
	case aCoversB:
		return placeAncestor
	case bCoversA:
		return placeDescendant
	default:
		return placeUnknown
	}
}

func finestPlaceLevel(c [4]string) int {
	for i := PlaceTask; i >= PlaceSpace; i-- {
		if c[i] != "" {
			return i
		}
	}
	return PlaceSystem
}

// Located requires positive evidence for limited standing rules and scoped
// recall. A missing coordinate, or main being an ancestor, is not evidence.
// Resolve exclusions across all bindings before considering any positive hit.
func Located(w *proto.AssistantEntryWhere, place [4]string, main bool, projects []string) bool {
	return located(w, place, main, projects, false)
}

func located(w *proto.AssistantEntryWhere, place [4]string, main bool, projects []string, standing bool) bool {
	if w == nil {
		return true
	}
	depth := func(refs []proto.AssistantEntryPlace, positive bool) int {
		best := -1
		for _, ref := range refs {
			// A task alone cannot authorize standing context for its whole session.
			if positive && standing && ref.Kind == proto.AssistantEntryPlaceTask {
				continue
			}
			if ref.Kind == proto.AssistantEntryPlaceProject && slices.ContainsFunc(projects, func(p string) bool { return placeCoord(p) == placeCoord(string(ref.ID)) }) {
				best = max(best, PlaceProject)
			} else {
				best = max(best, placeCoverDepth(ref, place, main))
			}
		}
		return best
	}
	if ex := depth(w.Excluded, false); ex >= 0 && ex >= depth(w.Reincluded, false) {
		return false
	}
	return w.Mode != proto.AssistantEntryApplicabilityLimited || depth(w.Places, true) >= 0
}

// Applicable keeps the legacy indeterminate-place policy for unscoped, on-demand reads.
func (s Scene) Applicable(e proto.AssistantEntry, strict, check bool, place [4]string, main bool, role string, now time.Time, closed func(string) bool) bool {
	if !strings.HasPrefix(string(e.ID), ExtensionEntryIDPrefix) {
		return true
	}
	if strict || s.params.Space != "" || len(s.params.Projects) > 0 {
		if !located(e.Where, place, main, s.params.Projects, strict && !s.taskContext) {
			return false
		}
		return !check || whoAllows(e.Who, role) && whenAllows(e.When, now, closed)
	}
	return EntryApplicable(e, check, place, main, role, now, closed)
}
