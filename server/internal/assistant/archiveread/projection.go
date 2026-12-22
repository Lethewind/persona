package archiveread

import (
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// RowOf is the row overlayAppends for machine's session sid when records has one. It returns false unless the record
// belongs to machine.
func RowOf(machine, sid string, records map[string]Record) (proto.Session, bool) {
	rec, ok := LookupRuntimeListID(records, machine, sid)
	if !ok || rec.Session.MachineID != machine {
		return proto.Session{}, false
	}
	return Row(rec), true
}

// Row is a record's row in its machine's list: the stored identity/display snapshot with the archive marks and the
// read-only closed overlay settled onto it.
func Row(rec Record) proto.Session {
	s := rec.Session
	s.Archived = rec.Archived
	s.ArchiveChangedAt = ChangedAt(rec.ChangedAt)
	if rec.Archived {
		s.SetArchiveSource(rec.Source)
	} else {
		s.SetArchiveSource(nil)
	}
	Settle(&s)
	return s
}

// MarkSessions puts the archive's marks on list's rows, each row's from the newest record among its own id and its
// aliases (RowRecord). It returns the keys of list's rows that have a record, and of the ids their conversations went
// by that have one (proto.Session.Aliases, #8131), in list order, one per line: what the rows only the archive has
// depend on (TailKeys) besides the records. Paseo's conversations were listed under their transcripts once, and an
// archive record kept then repeated the row listed under its own id now; the record stays, and is shown again if no row
// names its id any more.
func MarkSessions(machine string, list []proto.Session, records map[string]Record, pending map[string]bool, mark uint64) string {
	var listed strings.Builder
	for i := range list {
		rec, ok := RowRecord(machine, &list[i], records, &listed)
		if !ok || list[i].Assistant {
			Settle(&list[i])
			continue
		}
		// A storage timeout must neither reveal unrelated archived rows nor hide
		// new work. The durable restore remains pending until its write succeeds.
		active := rec.Active(list[i], mark)
		restoring := false
		if len(pending) > 0 {
			restoring, _ = LookupRuntimeListID(pending, machine, SessionIDOf(list[i])) // under its archive key
		}
		list[i].Archived = rec.Archived && !restoring && !active
		list[i].ArchiveChangedAt = ChangedAt(rec.ChangedAt)
		if list[i].Archived {
			list[i].SetArchiveSource(rec.Source)
		} else {
			list[i].SetArchiveSource(nil)
		}
		OverlayClosed(&list[i], rec.ClosedAt, rec.Session.ReadOnlyReason, ArchiveBusy(list[i]))
		Settle(&list[i])
	}
	return listed.String()
}

// LookupKey finds machine/session's record under the canonical ["machine","session"] key, writing every found key to
// listed (one per line) when listed is non-nil.
func LookupKey(machine, session string, records map[string]Record, listed *strings.Builder) (Record, bool) {
	var buf [128]byte
	if len(machine)+len(session)+7 <= len(buf) {
		if key, ok := AppendRuntimeListID(buf[:0], machine, session); ok {
			r, found := records[string(key)]
			if found && listed != nil {
				listed.Write(key)
				listed.WriteByte('\n')
			}
			return r, found
		}
	}
	key := RuntimeListID(machine, session)
	r, found := records[key]
	if found && listed != nil {
		listed.WriteString(key)
		listed.WriteByte('\n')
	}
	return r, found
}

// RowRecord is the record that says whether s, listed on machine, is archived: the newest among those under its own
// id and its aliases, its own on a tie; ok false when there is none. An archive made under an id the conversation went
// by holds for the row listed now (#14395): an Antigravity CLI pane's row, closed since, or a pane's own id an archive
// was kept under before #14520. Activity in the row restores it under the row's archive key (applyArchives), and a
// record under another id stays as it was, as Paseo's do (#8131). listed, when not nil, gets the key of every record
// found, one per line, the aliases' first.
func RowRecord(machine string, s *proto.Session, records map[string]Record, listed *strings.Builder) (rec Record, ok bool) {
	for _, alias := range s.Aliases() {
		if r, found := LookupKey(machine, alias, records, listed); found {
			if !ok || r.ChangedAt.After(rec.ChangedAt) {
				rec, ok = r, true
			}
		}
	}
	if r, found := LookupKey(machine, s.SessionID, records, listed); found {
		if !ok || !rec.ChangedAt.After(r.ChangedAt) {
			rec, ok = r, true
		}
	}
	return rec, ok
}

// Archived reads the current archive publication without exposing its map to callers.
func (p *Publication) Archived(machine string, row proto.Session) bool {
	if records := p.Load(); records != nil {
		defer p.Read()()
		if rec, ok := RowRecord(machine, &row, *records, nil); ok {
			return rec.Archived
		}
	}
	return row.Archived
}

// TailKeys are the keys of machine's records that are not among listed (MarkSessions's newline-joined keys), sorted:
// stable inventories avoid needless delta/list revisions.
func TailKeys(machine string, records map[string]Record, listed string) []string {
	seen := map[string]bool{}
	for key := range strings.Lines(listed) {
		seen[strings.TrimSuffix(key, "\n")] = true
	}
	var keys []string
	for key, rec := range records {
		if !seen[key] && rec.Session.MachineID == machine {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// Tail is the keys of a machine's records its node does not list, sorted: the rows its whole list appends after the
// node's (#6836). It stays good while the record set (Records, with stable membership once published) and the listed keys that
// have a record are what it was made for: a list that changes in other rows, as on almost every push, reuses it instead
// of going through every record of the machine and sorting their keys again. Restored and Archived are keys split by
// the record's Archived flag, in Keys' order: the rows the apps see, and the ones a hub that takes them apart gets in
// fleet.archived.
// The exported name is an alias so the domain-layer rule sees an unexported record (same pattern as Record).
type Tail = tail

type tail struct {
	Records  *map[string]Record
	Listed   string
	Keys     []string
	Restored []string
	Archived []string
}

// NewTail builds the sorted tail for machine from the published record set of and the listed keys MarkSessions
// returned, splitting the keys by archive state.
func NewTail(machine string, of *map[string]Record, records map[string]Record, listed string) Tail {
	t := Tail{Records: of, Listed: listed, Keys: TailKeys(machine, records, listed)}
	t.Restored, t.Archived = SplitTail(records, t.Keys)
	return t
}

// Applied is the archive applied to a machine's list: the list's own rows with the archive's marks, and, when asked
// for, the keys of the rows only the archive has (Tail) with the records they are in. Membership is stable after publication.
// The publication lock covers close timestamps for readers outside the writer gate.
type Applied = applied

type applied struct {
	*Publication
	List     []proto.Session
	Records  map[string]Record
	Tail     []string
	Restored []string
	Archived []string
	// Of and Listed are what Tail was made for: the record set's identity and the listed keys with a record, in list
	// order.
	Of     *map[string]Record
	Listed string
}

// Whole is the machine's whole list: its own rows, then the archive's rows in Tail order. It grows List once.
// Row projections are reused only within the exact published record set.
func (a applied) Whole() []proto.Session {
	if len(a.Tail) == 0 {
		return a.List
	}
	defer a.Read()()
	return AppendArchiveRows(a.List, a.Of, a.Records, a.Tail, Row)
}

// Apart is the whole list told apart (Hello.ArchivedApart, #6836): the rows the apps see, in the order the whole list
// has them (the list's own rows, then the archive's restored rows), and the archived ones (Part). The hub's
// Hub.shown leaves exactly those out of the whole list.
func (a applied) Apart() ([]proto.Session, Part) {
	defer a.Read()()
	part := Part{Publication: a.Publication, Records: a.Records, Keys: a.Archived, Of: a.Of, Listed: a.Listed}
	shown := a.List
	for i := range a.List {
		if a.List[i].Archived && !a.List[i].Assistant {
			shown = make([]proto.Session, 0, len(a.List)-1+len(a.Restored))
			for j := range a.List {
				if a.List[j].Archived && !a.List[j].Assistant {
					part.Rows = append(part.Rows, a.List[j])
				} else {
					shown = append(shown, a.List[j])
				}
			}
			break
		}
	}
	shown = slices.Grow(shown, len(a.Restored))
	for _, key := range a.Restored {
		shown = append(shown, Row(a.Records[key]))
	}
	return shown, part
}

// Part is a machine's archived rows told apart: the rows of its node's list marked archived (Rows, in list order), and
// the keys of the archive's own archived rows (Keys, sorted), made into rows only when they are told (TellArchived).
// Of and Listed are what Keys were made for (Tail).
type Part = part

type part struct {
	*Publication
	Rows    []proto.Session
	Records map[string]Record
	Keys    []string
	Of      *map[string]Record
	Listed  string
}
