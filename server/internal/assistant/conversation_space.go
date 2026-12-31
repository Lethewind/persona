package assistant

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/spacework/spaceretain"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"maps"
	"slices"
	"sync"
	"time"
)

// spaceOf/runSpace are the state-independent space helpers in spacework, kept as root aliases for the call sites.
func spaceOf(c proto.Session) string  { return spacework.SpaceOf(c) }
func runSpace(c proto.Session) string { return spacework.RunSpace(c) }

type conversationSpaceStore interface {
	NoteConversationSpaces(ctx context.Context, rows []db.ConversationSpace) error
	ConversationSpaces(ctx context.Context, sessions []string) (map[string]string, error)
}

type conversationDeletionsStore interface {
	ConversationDeletions(ctx context.Context, machine string, sessions []string) (map[string]json.RawMessage, error)
}

var (
	_ conversationSpaceStore     = (*db.DB)(nil)
	_ spacework.RefNoteReader    = (*db.DB)(nil)
	_ conversationDeletionsStore = (*db.DB)(nil)
)

const conversationSpaceTimeout = 5 * time.Second

type convSpaceBook struct {
	mu      sync.Mutex
	noted   map[[2]string]string
	known   map[string]string
	pending []db.ConversationSpace
	writing bool
	catalog spaceretain.Catalog
}

func (b *convSpaceBook) learnLocked(id, space string) {
	if b.known == nil {
		b.known = map[string]string{}
	}
	if was, ok := b.known[id]; !ok || was == "" {
		b.known[id] = space
	}
}

// conversationTopicNoteSpace notes the space machine's conversation id runs in: an assistant conversation's run space,
// from its row as its machine lists it (listed), or the main conversation's. False when it is neither, and nothing
// was noted.
func (s *Service) conversationTopicNoteSpace(ctx context.Context, machine, id string, row proto.Session, listed bool) bool {
	if listed && !row.LogicalPlaceholder && s.isAssistantRow(row) {
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: runSpace(row)}})
		return true
	}
	cfg := s.settings(ctx)
	if id == cfg.Main && machine == cfg.mainRouteMachine() {
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: ""}})
		return true
	}
	return false
}

func (s *Service) noteConversationSpaces(ctx context.Context, rows []db.ConversationSpace) {
	rows = slices.DeleteFunc(slices.Clone(rows), func(r db.ConversationSpace) bool {
		return r.SessionID == "" || r.MachineID == "" || !s.trackKnown(ctx, r.Space)
	})
	rank := func(space string) int { return s.trackPolicy(ctx, space).Strictness() }
	slices.SortStableFunc(rows, func(a, b db.ConversationSpace) int { return rank(b.Space) - rank(a.Space) })
	b := &s.convSpaces
	b.mu.Lock()
	var fresh []db.ConversationSpace
	for _, r := range rows {
		if was, ok := b.noted[[2]string{r.MachineID, r.SessionID}]; ok && (was == r.Space || was != "") {
			continue
		}
		fresh = append(fresh, r)
	}
	b.mu.Unlock()
	if len(fresh) == 0 {
		return
	}
	st, durable := s.store().(conversationSpaceStore)
	written := true
	if durable {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), conversationSpaceTimeout)
		defer cancel()
		if err := st.NoteConversationSpaces(ctx, fresh); err != nil {
			s.logf("conversation spaces: note %d: %v", len(fresh), err)
			written = false
		}
	}
	b.mu.Lock()
	if b.noted == nil {
		b.noted = map[[2]string]string{}
	}
	var ids []string
	for _, r := range fresh {
		if written {
			if k := [2]string{r.MachineID, r.SessionID}; b.noted[k] == "" {
				b.noted[k] = r.Space
			}
			ids = append(ids, r.SessionID)
		}
		if r.Space != "" || !durable {
			b.learnLocked(r.SessionID, r.Space)
		}
	}
	b.mu.Unlock()
	s.fleet.told.Noted(toldHost{s}, fresh)
	if written && durable {
		s.invalidateSpaceCatalog()
		s.adoptSpaceConversations(ctx, st, fresh)
	}
	s.spaceBackfillNoted(ids) // noted: no computer need list them for it any more
}

type spaceCatalogStore interface {
	SpaceConversations(context.Context) ([]db.SpaceConversation, error)
	ConversationRegistrations(context.Context, string) ([]db.SpaceConversation, error)
}

func (s *Service) invalidateSpaceCatalog() { s.convSpaces.catalog.Invalidate() }

func (s *Service) spaceCatalog(ctx context.Context) (rows []db.SpaceConversation, ok bool) {
	st, available := s.store().(spaceCatalogStore)
	if !available {
		return nil, true // in-memory stores have no catalog, not a failed read
	}
	return s.convSpaces.catalog.Rows(ctx, st, s.logf)
}

func (s *Service) spaceKeepRefs(ctx context.Context) ([]SessionRef, bool) {
	rows, ok := s.spaceCatalog(ctx)
	if !ok {
		return nil, false
	}
	if len(rows) == 0 {
		return nil, true
	}
	selected := spaceretain.Select(rows, func(row db.SpaceConversation) bool { return row.Archived || row.Deleted })
	return spaceretain.Refs(selected, s.canonical), true
}

func (s *Service) projectSpaceRows(rows []db.SpaceConversation, includeArchived bool) []proto.Session {
	if !includeArchived {
		rows = slices.DeleteFunc(slices.Clone(rows), func(row db.SpaceConversation) bool { return row.Archived })
	}
	return spaceretain.Sessions(rows, s.canonical)
}
func (s *Service) registeredSpaceSessions(ctx context.Context, includeArchived bool) []proto.Session {
	rows, _ := s.spaceCatalog(ctx)
	if len(rows) == 0 {
		return nil
	}
	return s.projectSpaceRows(rows, includeArchived)
}
func (s *Service) lookupRegisteredConversations(ctx context.Context, id string) []proto.Session {
	st, ok := s.store().(spaceCatalogStore)
	if !ok || id == "" {
		return nil
	}
	rows, err := st.ConversationRegistrations(ctx, id)
	if err != nil {
		s.logf("conversation spaces: lookup %q: %v", id, err)
		return nil
	}
	return s.projectSpaceRows(rows, true)
}

func (s *Service) adoptSyncedSpaceConversation(ctx context.Context, store any, machine string, c proto.Session) {
	if _, index := s.logicalHistory().LogicalIndexCached(); index != nil {
		if current := index[[2]string{s.canonical(machine), c.SessionID}]; current != nil {
			return
		}
	}
	space := s.notedSpaces(ctx, []string{c.SessionID})[c.SessionID]
	if space == "" {
		return
	}
	s.adoptSpaceConversations(ctx, store, []db.ConversationSpace{{MachineID: machine, SessionID: c.SessionID, Space: space}})
}

func (s *Service) adoptSpaceConversations(ctx context.Context, store any, rows []db.ConversationSpace) {
	launcher := s.settings(ctx).Launcher
	spaceretain.Adopt(ctx, store, rows, func() string { return randomHex(16) }, func(machine, session string) (string, string) {
		if row, known := s.historySession(ctx, machine, session); known {
			if agent := proto.SessionEngineAgent(row); models.AssistantKind(agent) != "" {
				return proto.AssistantExecutionIdentity(agent, row.SourceKind, row.SourceInstanceID, row.Launcher), row.Launcher
			}
		}
		machine = s.canonical(machine)
		agent := s.models().LauncherAgent(ctx, machine, launcher)
		if models.AssistantKind(agent) == "" {
			agent = "claude"
		}
		return proto.AssistantExecutionIdentity(agent, "", "", launcher), ""
	}, s.physicalAliases, s.logf, s.logicalHistory().LogicalChanged)
}

func (s *Service) listedSpace(c proto.Session) (string, bool) {
	if c.SessionID == "" || c.IsDeleted() || !s.isAssistantRow(c) {
		return "", false
	}
	if s.logicalHistory().IsLogicalOfflineRow(c) && c.Space == "" && c.Cwd == "" {
		return "", false
	}
	return runSpace(c), true
}

func (s *Service) isAssistantSpaceMachine(cfg Settings, machine string) bool {
	for _, m := range spaceBackfillMachines(cfg) {
		if s.sameMachine(machine, m) {
			return true
		}
	}
	return false
}

func (s *Service) spaceMachineAllowed(ctx context.Context, cfg Settings, machine, id string) bool {
	if s.isAssistantSpaceMachine(cfg, machine) {
		return true
	}
	if m := s.originMachines(ctx, []string{id})[id]; m != "" {
		return s.sameMachine(machine, m)
	}
	return false
}

func (s *Service) conversationSpacesListed(machine string, list []proto.Session) {
	if machine == "" {
		return
	}
	type listedEntry struct {
		sess  proto.Session
		space string
	}
	var entries []listedEntry
	for _, c := range list {
		if space, ok := s.listedSpace(c); ok {
			entries = append(entries, listedEntry{sess: c, space: space})
		}
	}
	if len(entries) == 0 {
		return
	}
	ctx := s.runCtx()
	trustedMachine := s.isAssistantSpaceMachine(s.settings(ctx), machine)
	var far map[string]string
	if !trustedMachine {
		var needOrigin []string
		for _, e := range entries {
			if s.trackPolicy(ctx, e.space) != sceneuse.StrictPolicy() {
				needOrigin = append(needOrigin, e.sess.SessionID)
			}
		}
		if len(needOrigin) > 0 {
			far = s.originMachines(ctx, needOrigin)
		}
	}
	accepted := make([]listedEntry, 0, len(entries))
	for _, e := range entries {
		if trustedMachine || s.trackPolicy(ctx, e.space) == sceneuse.StrictPolicy() || s.sameMachine(machine, far[e.sess.SessionID]) {
			accepted = append(accepted, e)
		}
	}
	if len(accepted) == 0 {
		return
	}
	var rows []db.ConversationSpace
	var already []string // noted before: one the backfill keeps listed is done with
	backfill := s.spaceFill.active.Load()
	if backfill {
		listed := make([]proto.Session, len(accepted))
		for i, e := range accepted {
			listed[i] = e.sess
		}
		s.spaceBackfillListed(listed) // listed: never given up, whether or not its note is written now
	}
	b := &s.convSpaces
	b.mu.Lock()
	for _, e := range accepted {
		c, space := e.sess, e.space
		if was, seen := b.noted[[2]string{machine, c.SessionID}]; seen && (was == space || was != "") {
			if backfill {
				already = append(already, c.SessionID)
			}
			continue // the usual list: nothing new, nothing to copy
		}
		rows = append(rows, db.ConversationSpace{MachineID: machine, SessionID: c.SessionID, Space: space})
	}
	if len(rows) == 0 {
		b.mu.Unlock()
		s.spaceBackfillNoted(already)
		return
	}
	defer s.spaceBackfillNoted(already)
	if _, durable := s.store().(conversationSpaceStore); !durable {
		b.mu.Unlock()
		s.noteConversationSpaces(context.Background(), rows) // the book alone: nothing to wait for
		return
	}
	for _, r := range rows {
		if r.Space != "" {
			b.learnLocked(r.SessionID, r.Space)
		}
	}
	b.pending = append(b.pending, rows...)
	start := !b.writing
	b.writing = true
	b.mu.Unlock()
	s.fleet.told.Learned(toldHost{s}, rows)
	if start {
		go s.writeListedSpaces()
	}
}

func (s *Service) writeListedSpaces() {
	b := &s.convSpaces
	for {
		b.mu.Lock()
		rows := b.pending
		b.pending = nil
		if len(rows) == 0 {
			b.writing = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		s.noteConversationSpaces(s.runCtx(), rows)
	}
}

func (s *Service) listedSpacesWritten() bool {
	b := &s.convSpaces
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.writing
}

func (s *Service) notedSpaces(ctx context.Context, ids []string) map[string]string {
	out, err := s.readNotedSpaces(ctx, ids)
	if err != nil {
		s.logf("conversation spaces: read %d: %v", len(ids), err)
	}
	return out
}

func (s *Service) readNotedSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	reader, _ := s.store().(spacework.NoteReader)
	return spacework.Notes(ctx, ids, &s.convSpaces.known, &s.convSpaces.mu, reader)
}

// notedRefSpaces reads exact (machine, session) notes: the pair book first, one batch DB read for misses; it returns the read error so ResolveHandoffs fails closed rather than treating a failed read as no note.
func (s *Service) notedRefSpaces(ctx context.Context, refs [][2]string) (map[[2]string]string, error) {
	reader, _ := s.store().(spacework.RefNoteReader)
	out, err := spacework.RefNotes(ctx, refs, &s.convSpaces.noted, &s.convSpaces.mu, reader)
	if err != nil {
		s.logf("conversation spaces: read %d refs: %v", len(refs), err)
	}
	return out, err
}

type spaceTold struct {
	space  string
	known  bool
	spaces []string // every linked space of a machine/session ref; the blocker judges all, hidden wins (#35958)
}

func (s *Service) conversationSpaces(ctx context.Context, ids []string) map[string]spaceTold {
	out := make(map[string]spaceTold, len(ids))
	plain := map[string]bool{}
	handoffs := map[string][2]string{}
	for _, c := range ids {
		if _, ok := out[c]; ok || plain[c] {
			continue
		}
		if c == "" {
			out[c] = spaceTold{known: true}
			continue
		}
		if machine, sid, ok := parseLeaderRef(c); ok { // resolve the composite ref on its own machine
			handoffs[c] = [2]string{s.canonical(machine), sid}
			continue
		}
		plain[c] = true
	}
	for c, h := range spacework.ResolveHandoffs(ctx, handoffs, s.notedRefSpaces, s.leaderSpaces) {
		out[c] = spaceTold{space: h.Space(), known: h.Known(), spaces: h.Spaces()}
	}
	if len(plain) == 0 {
		return out
	}
	rest := make([]string, 0, len(plain))
	for c := range plain {
		rest = append(rest, c)
	}
	slices.Sort(rest)
	noted := s.notedSpaces(ctx, rest)
	rest = slices.DeleteFunc(rest, func(c string) bool {
		space, ok := noted[c]
		if ok {
			out[c] = spaceTold{space: space, known: true}
		}
		return ok
	})
	if len(rest) == 0 {
		return out
	}
	set := s.settings(ctx)
	told := func(id string, l proto.Session) bool {
		switch {
		case out[id].known && out[id].space != "": // a row of a space under the id: whatever else is listed
		case runSpace(l) != "":
			out[id] = spaceTold{space: runSpace(l), known: true}
		case s.isAssistantRow(l) && !(s.logicalHistory().IsLogicalOfflineRow(l) && l.Space == "" && l.Cwd == ""):
			out[id] = spaceTold{space: spaceOf(l), known: true}
		default:
			return false
		}
		return true
	}
	listed := func(machine string, want map[string]bool) error {
		list, err := s.todoRunSessions(ctx, machine, want)
		for _, l := range list {
			if want[l.SessionID] {
				told(l.SessionID, l)
			}
		}
		return err
	}
	wanted := func(ids []string) map[string]bool {
		want := make(map[string]bool, len(ids))
		for _, c := range ids {
			want[c] = true
		}
		return want
	}
	listErr := listed(set.MachineID, wanted(rest))
	rest = slices.DeleteFunc(rest, func(c string) bool { return out[c].known })
	if listErr != nil {
		rest = slices.DeleteFunc(rest, func(c string) bool {
			l, ok := s.session(ctx, set.MachineID, c)
			return ok && told(c, l)
		})
	}
	far := s.originMachines(ctx, rest)
	if len(rest) > 0 {
		byMachine := map[string][]string{}
		for c, m := range far {
			if m != set.MachineID {
				byMachine[m] = append(byMachine[m], c)
			}
		}
		for _, m := range slices.Sorted(maps.Keys(byMachine)) {
			_ = listed(m, wanted(byMachine[m])) // one that cannot be read tells none
		}
		rest = slices.DeleteFunc(rest, func(c string) bool { return out[c].known })
	}
	if routed := set.mainRouteMachine(); routed != set.MachineID && slices.Contains(rest, set.Main) {
		if c, ok := s.session(ctx, routed, set.Main); ok && told(set.Main, c) {
			rest = slices.DeleteFunc(rest, func(c string) bool { return c == set.Main })
		}
	}
	deleted := s.deletedConversationsOf(ctx, set.MachineID, rest, far)
	for _, c := range rest {
		if row, ok := deleted[c]; ok {
			out[c] = spaceTold{space: row.Space, known: true}
		} else {
			out[c] = spaceTold{}
		}
	}
	return out
}

func (s *Service) deletedConversationsOf(ctx context.Context, machine string, ids []string, far map[string]string) map[string]deletedConversation {
	if rows, ok := cachedDeletedConversationsFor(s, ctx, machine, ids, far); ok {
		return rows
	}
	store, _ := s.store().(conversationDeletionsStore)
	return spacework.CollectDeleted(ctx, machine, ids, far, store, s.deletedConversation, s.logf)
}
