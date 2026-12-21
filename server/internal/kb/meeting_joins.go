package kb

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A meeting a connected app lists once per join (#28748). Feishu's meeting history keeps an entry each time someone
// joins: leaving and joining again, or joining from a second device, gives one meeting two `meetings` items, with ids
// and start times of their own. A recording carries one imported meeting, the one starting closest to it
// (writers.matchCalendar), and the Meetings list shows that one as the recording's row (#8872); the meeting's other
// entries would stay rows of their own beside it. Two ways tell that entries are one meeting:
//
//   - The connector says so. An entry that names its meeting (the Lark extension's canonical key and alias
//     "feishu_meeting:<meetingId>") is merged into the stored entry of that meeting when it comes in (IngestItems,
//     items_canonical.go), so its joins are one item. Entries stored apart before they carried the name, or each
//     under its own ID when the name reached them later, still share it, and every entry but one leaves the list
//     (sameMeeting): with no recording, the latest stays; when a recording carries one of them, its row stands for
//     the others, wherever they start.
//   - A recording. Entries that do not name their meeting cannot be told apart when they are imported without
//     merging two meetings in a row that share a title. A recording can: it was running all along, so every entry of
//     that title from that app starting within it is one of its joins.
//
// Every reader that shows meetings as entries leaves the folded ones out, from the one set meetingFold reads: List
// (the apps' list and its tags, the stats, kb.list, kb.recent, kb_list, and Find's entries), the searches
// (searcher.scanAll and collectTiered, through foldedMeetingFiles), a title kb_get resolves (resolveItemID) and the
// recording module's calendar items (CalendarItem.Folded, for the all-day recap's meetings; its matching reads them
// all, as before). A folded entry stays
// stored and readable by its id, and RecordingsAt names the recordings whose row stands for it.

// meetingFold is the imported meetings folded into another row, by stored ID (SafeID): for each, the recordings whose
// row stands for it, none when another entry of its meeting stands for it (folds says whether an entry is folded).
type meetingFold map[string][]recordingwire.ID

// folds reports whether the entry stored under id is folded into another row; false on a nil fold.
func (f meetingFold) folds(id string) bool {
	_, ok := f[SafeID(id)]
	return ok
}

// add folds the entry stored under id (SafeID) into the rows of recs, each once; with none, into another entry's row.
func (f meetingFold) add(id string, recs ...recordingwire.ID) {
	have := f[id]
	for _, r := range recs {
		if !slices.Contains(have, r) {
			have = append(have, r)
		}
	}
	f[id] = have
}

// meetingFold reads the fold from meetings (the stored `meetings` items) and the recordings. An entry is folded when
// another entry of the same meeting, by the name its connector gives it, stands for it (sameMeeting), or into a
// recording's row when it is another entry of the meeting the recording carries as its imported meeting, from the
// same app (Source), with the same title, starting in the window the recording was matched in
// (recordingwire.MatchWindow). A recurring meeting's other occurrences share the title, not the window or the name,
// and stay; an entry a recording carries as its own imported meeting is never folded, so every recording keeps the
// row it stands for. Read from what is stored each time, so entries imported before this, or after the recording was
// matched, fold too. Nil when none are.
//
// Each item's ID is made safe once, each app-and-title group is sorted by start, and each recording looks its window
// up in its group by binary search: a long recurring series costs a sort, not every recording times every occurrence.
func (e *Engine) meetingFold(meetings []*Item) meetingFold {
	recs := e.Store.recordingWindows()
	carried := map[string][]recordingwire.ID{} // a carried item's recordings, by stored ID
	for _, r := range recs {
		id := SafeID(string(r.ImportedMeeting.ID))
		carried[id] = append(carried[id], r.ID)
	}
	fold := meetingFold{}
	fold.addNamed(meetings, carried)
	if len(recs) > 0 {
		fold.addJoins(meetings, recs, carried)
	}
	if len(fold) == 0 {
		return nil
	}
	return fold
}

// addNamed folds every entry of a meeting its connector names (sameMeeting) but one: with no recording carrying one
// of them, the latest stays; when recordings do, their rows stand for every entry none of them carries.
func (f meetingFold) addNamed(meetings []*Item, carried map[string][]recordingwire.ID) {
	for _, group := range sameMeeting(meetings) {
		var stands []recordingwire.ID
		for _, it := range group {
			stands = append(stands, carried[SafeID(it.ID)]...)
		}
		for i, it := range group {
			if id := SafeID(it.ID); carried[id] == nil && (i > 0 || len(stands) > 0) {
				f.add(id, stands...)
			}
		}
	}
}

// addJoins folds into each recording's row the other entries of the meeting it carries: the same app and title,
// starting in its match window, not carried by a recording themselves.
func (f meetingFold) addJoins(meetings []*Item, recs []*Recording, carried map[string][]recordingwire.ID) {
	type meeting struct{ source, title string }
	type entry struct {
		id string
		at time.Time
	}
	carrier := map[string]meeting{} // a carried item's group, by stored ID
	groups := map[meeting][]entry{}
	for _, it := range meetings {
		id, k := SafeID(it.ID), meeting{it.Source, strings.TrimSpace(it.Title)}
		switch {
		case k.title == "":
		case carried[id] != nil:
			carrier[id] = k
		case !it.At.IsZero():
			groups[k] = append(groups[k], entry{id, it.At})
		}
	}
	for _, g := range groups {
		slices.SortFunc(g, func(a, b entry) int { return a.at.Compare(b.at) })
	}
	for _, r := range recs {
		k, ok := carrier[SafeID(string(r.ImportedMeeting.ID))]
		from, to, inTime := recordingwire.MatchWindow(r)
		if !ok || !inTime {
			continue
		}
		g := groups[k]
		i, _ := slices.BinarySearchFunc(g, from, func(x entry, t time.Time) int { return x.at.Compare(t) })
		for ; i < len(g) && g[i].at.Before(to); i++ {
			f.add(g[i].id, r.ID)
		}
	}
}

// sameMeeting groups the titled meetings entries that name one meeting: two entries are one meeting when a name of
// one (its ID, canonical key or an alias) is a name of the other, the names IngestItems merges canonical items by
// (itemTokens), joined transitively. Only groups of two or more come back, each latest first (by At; then by stored
// ID, so the same entry stays whatever order the store lists them in). An entry without a canonical key or an alias
// is in a group only when another entry lists its ID as an alias.
func sameMeeting(meetings []*Item) [][]*Item {
	var named []*Item
	for _, it := range meetings {
		if strings.TrimSpace(it.Title) != "" {
			named = append(named, it)
		}
	}
	parent := make([]int, len(named))
	for i := range parent {
		parent[i] = i
	}
	root := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	owner := map[string]int{} // a name, made safe, to the first entry that has it
	linked := false
	for i, it := range named {
		for _, n := range append([]string{it.ID, it.CanonicalKey}, it.Aliases...) {
			if n = SafeID(n); n == "" {
				continue
			}
			if j, ok := owner[n]; !ok {
				owner[n] = i
			} else if a, b := root(i), root(j); a != b {
				parent[a], linked = b, true
			}
		}
	}
	if !linked {
		return nil
	}
	byRoot := map[int][]*Item{}
	for i, it := range named {
		r := root(i)
		byRoot[r] = append(byRoot[r], it)
	}
	var out [][]*Item
	for _, g := range byRoot {
		if len(g) < 2 {
			continue
		}
		slices.SortFunc(g, func(a, b *Item) int {
			if c := b.At.Compare(a.At); c != 0 {
				return c
			}
			return strings.Compare(SafeID(a.ID), SafeID(b.ID))
		})
		out = append(out, g)
	}
	return out
}

// recordingWindows are the recordings that carry an imported meeting, with what the fold reads of them: their id,
// start, end and imported meeting, from meta.json alone (as an upload's undo journal has it), not the room's
// meeting.json Recordings reads too.
func (s *Store) recordingWindows() []*Recording {
	var out []*Recording
	for _, id := range s.IDs(KindRecording) {
		if strings.HasPrefix(id, ".") {
			continue
		}
		var r Recording
		if ok, err := s.readEntityJSON(KindRecording, id, &r); !ok || err != nil {
			continue
		}
		if m := r.ImportedMeeting; m != nil && m.Kind == recordingwire.MeetingRefMeetings {
			out = append(out, &r)
		}
	}
	return out
}

// foldedMeetingFiles reports whether a file of the data dir (rel, slash-separated) is a folded meeting's item: the
// searches pass over it as List leaves it out. The fold is read once, when the first meetings file is asked about, so
// a search that reaches none pays nothing; safe to ask from several goroutines.
func (e *Engine) foldedMeetingFiles() func(rel string) bool {
	fold := sync.OnceValue(func() meetingFold { return e.meetingFold(e.Store.Items(KindMeeting)) })
	return func(rel string) bool {
		kind, id, ok := entryOf(rel)
		return ok && kind == KindMeeting && fold().folds(id)
	}
}

// RecordingsAt are the recordings matched to calendar item kind/id (meetings or events; id as stored, or as the source
// gave it, made safe the way it is stored): as their calendar item, their imported meeting (#8872), or, for a meeting
// its app listed once per join, as the recording whose row stands for that entry too (#28748). kb_get names them under
// the item, as what holds its minutes.
func (e *Engine) RecordingsAt(kind, id string) []*Recording {
	id = SafeID(id)
	var folded []recordingwire.ID
	if kind == KindMeeting {
		folded = e.meetingFold(e.Store.Items(KindMeeting))[id]
	}
	names := func(ref *recordingwire.MeetingRef) bool {
		return ref != nil && ref.Kind == recordingwire.MeetingRefKind(kind) && SafeID(string(ref.ID)) == id
	}
	var out []*Recording
	for _, r := range e.Store.Recordings() {
		if names(r.Meeting) || names(r.ImportedMeeting) || slices.Contains(folded, r.ID) {
			out = append(out, r)
		}
	}
	return out
}
