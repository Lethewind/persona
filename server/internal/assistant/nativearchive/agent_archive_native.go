package nativearchive

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Native archive (docs/protocol/protocol.md "session.archive"): an archive or restore the user makes in Persona
// (the root's agent_archives.go) is also asked of the tool that owns the session, with the tool's own reversible
// archive (Codex: thread/archive). Persona's archive is the source of truth and succeeds whatever the tool answers;
// what the tool did is kept per session in the setting sessions.archived.native:
//
//   - done: the tool has it as Persona does.
//   - pending: not yet (the machine offline, the agent working, Codex still open in a terminal, an error). Tried again
//     when the machine's session list comes in, backing off from nativeArchiveRetry to nativeArchiveRetryMost.
//   - unsupported: Persona's archive alone (no native capability or a refusal that time won't clear). A refusal
//     about a session's identity or absence can be tried again when the node lists evidence of a changed target.
//
// A Codex thread archived in Codex leaves the node's list; the manager's snapshot keeps showing it as archived (and
// restorable). Persona restoring it on its own, after new activity in it, is followed here too: the next list asks
// the tool to restore it (already restored is done).

const agentNativeArchivesKey = "sessions.archived.native"

// Node methods (node archive.go): SessionArchive asks the tool for its archive, SessionUnarchive for a restore.
const (
	SessionArchive        = "session.archive"         // {session_id} → {native: done|unsupported, already?, via?, reason?}
	SessionArchiveGuarded = "session.archive_guarded" // {session_id, retirement_token} → guarded retirement archive only
	SessionUnarchive      = "session.unarchive"       // the same
)

// The states of a session in its tool's archive (proto.NativeArchive.State, as View shows it), and the code of a node's
// refusal about the session's identity.
const (
	Done                          = "done"
	Pending                       = "pending"
	Unsupported                   = "unsupported"
	nativeArchiveIdentityConflict = "identity_conflict"
	nativeArchiveStaleRetirement  = "stale_retirement"
)

// codeSessionNotFound is what a node, or the runtime it asks, answers for a session it does not have (the root's
// agents_work_act.go). nativeArchiveFailed marks a failed tool attempt; retries stop after nativeArchiveMaxFailedTries.
const (
	codeSessionNotFound         = "not_found"
	nativeArchiveFailed         = "native_archive_failed"
	nativeArchiveMaxFailedTries = 10
)

var (
	// nativeArchiveCallTimeout bounds one node call (the node's own bound on a Codex command is 30 s).
	nativeArchiveCallTimeout = 40 * time.Second
	// nativeArchiveAwait is how long an archive request waits for the tool before it answers "pending".
	nativeArchiveAwait = 8 * time.Second
	// nativeArchiveRetry is the first wait before a pending one is tried again; it doubles up to nativeArchiveRetryMost.
	nativeArchiveRetry     = time.Minute
	nativeArchiveRetryMost = 30 * time.Minute
)

type agentNativeArchive struct {
	MachineID       string                `json:"machine_id"`
	SessionID       string                `json:"session_id"`
	Archived        bool                  `json:"archived"` // asked of the tool: archived, or restored
	State           string                `json:"state"`
	Error           string                `json:"error,omitempty"`
	Via             string                `json:"via,omitempty"`
	At              time.Time             `json:"at,omitzero"` // the last try
	Tries           int                   `json:"tries,omitempty"`
	Refusal         *nativeArchiveRefusal `json:"refusal,omitempty"`
	RetirementToken string                `json:"retirement_token,omitempty"`
	TokenRequired   bool                  `json:"token_required,omitempty"`
	// wish numbers the asks in this process: one made while a call was out is made after it, even the same way.
	wish uint64
	// guardDirty marks a guarded record whose upgraded guard state has not yet been durably persisted.
	guardDirty bool
}

// nativeArchiveRefusal keeps the node's last listed evidence at the time of the call. The public state is
// unsupported while the target cannot be addressed. A new wish starts with no recorded refusal.
type nativeArchiveRefusal struct {
	IdentityConflict bool      `json:"identity_conflict,omitempty"`
	Listed           bool      `json:"listed,omitempty"`
	SourceKind       string    `json:"source_kind,omitempty"`
	UpdatedAt        time.Time `json:"updated_at,omitzero"`
}

func (r *nativeArchiveRefusal) clearedBy(row proto.Session, listed bool) bool {
	if !listed || row.Assistant || row.IsDeleted() || row.SourceKind == nativeArchiveIdentityConflict {
		return false
	}
	if r.IdentityConflict {
		// The node persists blocked IDs across connections. A different explicit source is evidence to ask again.
		return row.SourceKind != "" && row.SourceKind != r.SourceKind
	}
	return !r.Listed || row.SourceKind != r.SourceKind || row.UpdatedAt.After(r.UpdatedAt)
}

// Book is what the native archive keeps in memory: the records as read and changed since, the wishes made before
// they were read, and the workers that run. The root's Service holds one (its agentNative field); the zero Book is
// ready.
type Book struct {
	mu      sync.Mutex
	saveMu  sync.Mutex
	loaded  bool
	records map[string]agentNativeArchive
	// intents are archives / restores asked for before the records are read (they win over what was read).
	intents map[string]agentNativeArchive
	running map[string]chan struct{} // session key → closed when its worker ends
	kicked  map[string]bool          // session key → a wakeup coalesced while a worker was already running
	wishes  uint64
}

// Wanted asks the tool that owns s for archived (Persona's archive just changed): in the background, at
// once. Called once Persona's own state is saved (noteAgentArchive).
func (c *Component) Wanted(s proto.Session, archived bool) {
	c.WantedWithToken(s, archived, "")
}

// WantedWithToken asks the tool that owns s for archived, binding automatic retirement archives to an opaque
// companion retirement token so replacement profiles or renewed sessions are never archived.
func (c *Component) WantedWithToken(s proto.Session, archived bool, retirementToken string) {
	c.wanted(s, archived, retirementToken, archived && strings.TrimSpace(retirementToken) != "")
}

// WantedWithGuard asks the tool for archived, enforcing a companion retirement token when tokenRequired is true.
func (c *Component) WantedWithGuard(s proto.Session, archived bool, retirementToken string, tokenRequired bool) {
	c.wanted(s, archived, retirementToken, archived && tokenRequired)
}

// WantedGuarded records a token-required automatic Desktop archive. When retirementToken is empty, it settles
// immediately to Unsupported without contacting the node so an unguarded SID-only archive is never dispatched.
func (c *Component) WantedGuarded(s proto.Session, retirementToken string) {
	c.wanted(s, true, retirementToken, true)
}

func (c *Component) wanted(s proto.Session, archived bool, retirementToken string, tokenRequired bool) {
	key := archiveread.RuntimeListID(s.MachineID, s.SessionID)
	rec := agentNativeArchive{MachineID: s.MachineID, SessionID: s.SessionID, Archived: archived, State: Pending}
	if archived {
		rec.RetirementToken = strings.TrimSpace(retirementToken)
		rec.TokenRequired = tokenRequired || rec.RetirementToken != ""
		rec.guardDirty = rec.TokenRequired
	}
	b := c.book
	b.mu.Lock()
	b.wishes++
	rec.wish = b.wishes
	if b.loaded {
		b.records = maps.Clone(b.records)
		b.records[key] = rec
	} else {
		if b.intents == nil {
			b.intents = map[string]agentNativeArchive{}
		}
		b.intents[key] = rec
	}
	b.mu.Unlock()
	c.nativeArchiveKick(key)
}

// Asked says whether the tool was last asked to archive key's session (whatever it answered); true
// while the records are not read yet, since asking the tool to restore what it has not archived is harmless.
func (c *Component) Asked(key string) bool {
	b := c.book
	b.mu.Lock()
	defer b.mu.Unlock()
	if rec, ok := b.intents[key]; ok {
		return rec.Archived
	}
	if !b.loaded {
		return true
	}
	rec, ok := b.records[key]
	return ok && rec.Archived
}

// Awaited waits a little for the tool (at most nativeArchiveAwait, within ctx) for the archive request's
// answer; nil when nothing was asked.
func (c *Component) Awaited(ctx context.Context, machine, session string) *proto.NativeArchive {
	key := archiveread.RuntimeListID(machine, session)
	b := c.book
	b.mu.Lock()
	done := b.running[key]
	b.mu.Unlock()
	if done != nil {
		t := time.NewTimer(nativeArchiveAwait)
		select {
		case <-done:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
	}
	return c.View(machine, session)
}

// View is what the archived list shows of the tool's archive; nil when it was never asked.
func (c *Component) View(machine, session string) *proto.NativeArchive {
	key := archiveread.RuntimeListID(machine, session)
	b := c.book
	b.mu.Lock()
	defer b.mu.Unlock()
	rec, ok := b.intents[key]
	if !ok {
		rec, ok = b.records[key]
	}
	if !ok {
		return nil
	}
	return &proto.NativeArchive{Archived: rec.Archived, State: rec.State, Error: rec.Error}
}

// nativeArchiveKick starts key's worker unless one runs (it reads the latest wish when it is done).
func (c *Component) nativeArchiveKick(key string) {
	b := c.book
	b.mu.Lock()
	if b.running == nil {
		b.running = map[string]chan struct{}{}
	}
	if b.running[key] != nil {
		if b.kicked == nil {
			b.kicked = map[string]bool{}
		}
		b.kicked[key] = true
		b.mu.Unlock()
		return
	}
	done := make(chan struct{})
	b.running[key] = done
	b.mu.Unlock()
	go c.nativeArchiveRun(key, done)
}

// nativeArchiveRun brings the tool to the latest wish for key.
func (c *Component) nativeArchiveRun(key string, done chan struct{}) {
	b := c.book
	for {
		var ran agentNativeArchive
		for range 4 {
			b.mu.Lock()
			if rec, ok := b.intents[key]; ok {
				ran = rec
			} else {
				ran = b.records[key]
			}
			b.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), nativeArchiveCallTimeout)
			again := c.nativeArchiveOnce(ctx, key)
			cancel()
			if !again {
				break
			}
		}
		// Check for a fresh wish, a concurrent guard upgrade, or a newly recorded refusal cleared by a list update.
		rerun := false
		var checkedRefusal *nativeArchiveRefusal
		for {
			b.mu.Lock()
			rec, ok := b.intents[key]
			if !ok {
				rec = b.records[key]
			}
			kicked := b.kicked[key]
			delete(b.kicked, key)
			if !rec.sameWishIdentity(ran) && (rec.guardDirty || (rec.State == Pending && rec.At.IsZero())) {
				b.mu.Unlock()
				rerun = true
				break
			}
			if rec.Refusal != nil && (rec.Refusal != ran.Refusal && rec.Refusal != checkedRefusal || kicked) {
				b.mu.Unlock()
				if c.nativeArchiveRefusalCleared(rec) {
					rerun = true
					break
				}
				checkedRefusal = rec.Refusal
				continue
			}
			delete(b.running, key)
			delete(b.kicked, key)
			b.mu.Unlock()
			close(done)
			return
		}
		if rerun {
			continue
		}
	}
}

func (c *Component) personaRequiresToken(persona PersonaArchives, key string, rec agentNativeArchive) bool {
	if !rec.Archived || persona == nil {
		return false
	}
	p, archived, personaOnly, ok := persona.Lookup(key)
	if !ok || !archived || !personaOnly {
		return false
	}
	if p.SessionID == "" {
		p.SessionID = rec.SessionID
	}
	return idleclose.RequiresDesktopRetirementToken(p)
}

func (c *Component) maybeDesktopNeedsGuardCheck(rec agentNativeArchive) bool {
	if !rec.Archived || rec.TokenRequired || rec.RetirementToken != "" {
		return false
	}
	if idleclose.RequiresDesktopRetirementToken(proto.Session{SessionID: rec.SessionID}) {
		return true
	}
	row, listed := c.nativeArchiveSession(rec)
	return listed && idleclose.RequiresDesktopRetirementToken(row)
}

func (rec agentNativeArchive) sameWishIdentity(other agentNativeArchive) bool {
	return rec.wish == other.wish &&
		rec.Archived == other.Archived &&
		rec.TokenRequired == other.TokenRequired &&
		rec.RetirementToken == other.RetirementToken &&
		rec.MachineID == other.MachineID &&
		rec.SessionID == other.SessionID
}

// nativeArchiveOnce makes one call for key's wish; true when another wish came in meanwhile.
func (c *Component) nativeArchiveOnce(ctx context.Context, key string) bool {
	if err := c.load(ctx); err != nil {
		c.host.Logf("native archive: %v", err)
		return false
	}
	b := c.book
	var rec agentNativeArchive
	for {
		b.mu.Lock()
		cur, ok := b.records[key]
		b.mu.Unlock()
		if !ok {
			return false
		}
		rec = cur
		if !c.maybeDesktopNeedsGuardCheck(rec) {
			break
		}
		persona := c.host.PersonaArchives()
		if persona == nil {
			c.host.Logf("native archive %s/%s: persona archive snapshot unavailable; deferring desktop guard check", rec.MachineID, rec.SessionID)
			return false
		}
		if !c.personaRequiresToken(persona, key, rec) {
			break
		}
		b.mu.Lock()
		latest, exists := b.records[key]
		if !exists {
			b.mu.Unlock()
			return false
		}
		if !latest.sameWishIdentity(rec) {
			b.mu.Unlock()
			continue
		}
		latest.TokenRequired = true
		latest.Refusal = nil
		latest.guardDirty = true
		records := maps.Clone(b.records)
		records[key] = latest
		b.records = records
		rec = latest
		b.mu.Unlock()
		break
	}
	guarded := rec.Archived && (rec.TokenRequired || rec.RetirementToken != "")
	missingGuardToken := guarded && rec.RetirementToken == "" && rec.State != Unsupported
	bypassSchedule := rec.guardDirty || missingGuardToken
	if !bypassSchedule && !rec.retryDue(time.Now()) && rec.Refusal == nil {
		return false
	}
	row, listed := c.nativeArchiveSession(rec)
	if !bypassSchedule && rec.Refusal != nil && !rec.Refusal.clearedBy(row, listed) {
		return false
	}
	if guarded && rec.RetirementToken == "" {
		next := rec
		next.At, next.Error, next.Refusal = time.Now().UTC(), "missing retirement token", nil
		next.State, next.Tries, next.guardDirty = Unsupported, 0, false
		b.mu.Lock()
		cur, ok := b.records[key]
		if !ok || !cur.sameWishIdentity(rec) {
			b.mu.Unlock()
			return ok
		}
		records := maps.Clone(b.records)
		records[key] = next
		b.records = records
		b.mu.Unlock()
		if err := c.saveNativeArchives(ctx); err != nil {
			b.mu.Lock()
			if cur, ok := b.records[key]; ok && cur.wish == rec.wish {
				cur.guardDirty = true
				records := maps.Clone(b.records)
				records[key] = cur
				b.records = records
			}
			b.mu.Unlock()
			c.host.Logf("save native archive guard: %v", err)
		}
		return false
	}
	if guarded && (rec.guardDirty || rec.At.IsZero()) {
		if err := c.saveNativeArchives(ctx); err != nil {
			c.host.Logf("save native archive guard: %v", err)
			return false
		}
		b.mu.Lock()
		cur, ok := b.records[key]
		if !ok || !cur.sameWishIdentity(rec) {
			b.mu.Unlock()
			return ok
		}
		if cur.guardDirty {
			cur.guardDirty = false
			records := maps.Clone(b.records)
			records[key] = cur
			b.records = records
		}
		rec = cur
		b.mu.Unlock()
	} else {
		b.mu.Lock()
		cur, ok := b.records[key]
		b.mu.Unlock()
		if !ok || !cur.sameWishIdentity(rec) {
			return ok
		}
	}
	method := SessionUnarchive
	if rec.Archived {
		if guarded {
			method = SessionArchiveGuarded
		} else {
			method = SessionArchive
		}
	}
	var res struct {
		Native string `json:"native"`
		Via    string `json:"via"`
		Reason string `json:"reason"`
	}
	callParams := map[string]any{"session_id": rec.SessionID}
	if guarded {
		callParams["retirement_token"] = rec.RetirementToken
	}
	err := c.host.NodeCall(ctx, rec.MachineID, method, callParams, &res)
	next := rec
	next.At, next.Error, next.Refusal = time.Now().UTC(), "", nil
	var re *rpc.Error
	errors.As(err, &re)
	switch {
	case err == nil && res.Native == Done:
		next.State, next.Via, next.Tries = Done, res.Via, 0
	case err == nil:
		next.State, next.Error, next.Tries = Unsupported, res.Reason, 0
	case re != nil && strings.HasPrefix(re.Message, "unknown method"): // a node older than native archive
		next.State, next.Error, next.Tries = Unsupported, "", 0
	case re != nil && guarded && (re.Code == nativeArchiveStaleRetirement || re.Code == "not_retirable" ||
		re.Code == nativeArchiveIdentityConflict || re.Code == codeSessionNotFound || re.Code == proto.CodeResumeUnknown ||
		re.Code == "unsupported" || re.Code == "bad_request" || re.Code == "invalid_params"):
		next.State, next.Error, next.Tries = Unsupported, err.Error(), 0
	case re != nil && (re.Code == nativeArchiveIdentityConflict || re.Code == codeSessionNotFound || re.Code == proto.CodeResumeUnknown):
		next.State, next.Error, next.Tries = Unsupported, err.Error(), 0
		next.Refusal = &nativeArchiveRefusal{
			IdentityConflict: re.Code == nativeArchiveIdentityConflict,
			Listed:           listed,
			SourceKind:       row.SourceKind,
			UpdatedAt:        row.UpdatedAt,
		}
	case re != nil && (re.Code == "unsupported" || re.Code == "bad_request" || re.Code == nativeArchiveStaleRetirement ||
		re.Code == "" && re.Message == fmt.Sprintf("invalid session id %q", rec.SessionID)):
		next.State, next.Error, next.Tries = Unsupported, err.Error(), 0
	case re != nil && re.Code == nativeArchiveFailed && rec.Tries+1 >= nativeArchiveMaxFailedTries:
		next.State, next.Error, next.Tries = Unsupported, err.Error(), 0
		next.Refusal = &nativeArchiveRefusal{
			Listed:     listed,
			SourceKind: row.SourceKind,
			UpdatedAt:  row.UpdatedAt,
		}
	default:
		next.State, next.Error = Pending, err.Error()
		next.Tries++
	}
	b.mu.Lock()
	cur, ok := b.records[key]
	if !ok || !cur.sameWishIdentity(rec) || !cur.At.Equal(rec.At) || cur.State != rec.State {
		b.mu.Unlock()
		return ok // the user changed it meanwhile: the latest wish is made next
	}
	records := maps.Clone(b.records)
	records[key] = next
	b.records = records
	b.mu.Unlock()
	if err := c.saveNativeArchives(ctx); err != nil {
		c.host.Logf("save native archive: %v", err)
	}
	if next.Archived && next.State == Done {
		c.host.RecordSessionSeenAt(ctx, rec.MachineID, rec.SessionID, row.UpdatedAt)
		if listed && row.SessionID != "" && row.SessionID != rec.SessionID {
			c.host.RecordSessionSeenAt(ctx, rec.MachineID, row.SessionID, row.UpdatedAt)
		}
	}
	if next.State == Pending {
		c.host.Logf("native archive %s/%s (%s): %s; tried again later", rec.MachineID, rec.SessionID, method, next.Error)
	} else if err != nil && next.Error != "" {
		c.host.Logf("native archive %s/%s (%s): refused: %s", rec.MachineID, rec.SessionID, method, next.Error)
	}
	return false
}

// nativeArchiveSession reads the physical node's cached list, without the manager's archive or logical overlays.
func (c *Component) nativeArchiveSession(rec agentNativeArchive) (proto.Session, bool) {
	return c.host.PhysicalSession(rec.MachineID, rec.SessionID)
}

func (c *Component) nativeArchiveRefusalCleared(rec agentNativeArchive) bool {
	if rec.Refusal == nil {
		return false
	}
	row, listed := c.nativeArchiveSession(rec)
	return rec.Refusal.clearedBy(row, listed)
}

// load reads the records from the store once; the wishes made before win over what was read.
func (c *Component) load(ctx context.Context) error {
	b := c.book
	b.mu.Lock()
	loaded := b.loaded
	b.mu.Unlock()
	if loaded {
		return nil
	}
	store := c.host.Store()
	if store == nil {
		return errors.New("no database")
	}
	records := map[string]agentNativeArchive{}
	if _, err := store.Setting(ctx, agentNativeArchivesKey, &records); err != nil {
		return err
	}
	if records == nil {
		records = map[string]agentNativeArchive{}
	}
	var persona PersonaArchives
	for key, rec := range records {
		if !c.maybeDesktopNeedsGuardCheck(rec) {
			continue
		}
		if persona == nil {
			persona = c.host.PersonaArchives()
		}
		if c.personaRequiresToken(persona, key, rec) {
			rec.TokenRequired = true
			rec.Refusal = nil
			rec.guardDirty = true
			records[key] = rec
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.loaded {
		return nil
	}
	maps.Copy(records, b.intents)
	b.records, b.intents, b.loaded = records, nil, true
	return nil
}

// saveNativeArchives writes the records as they are now, serialized across workers so an older
// snapshot cannot overwrite a newer guarded save.
func (c *Component) saveNativeArchives(ctx context.Context) error {
	store := c.host.Store()
	if store == nil {
		return errors.New("no database")
	}
	b := c.book
	b.saveMu.Lock()
	defer b.saveMu.Unlock()
	b.mu.Lock()
	records := maps.Clone(b.records)
	b.mu.Unlock()
	return store.PutSetting(ctx, agentNativeArchivesKey, records)
}

// Listed follows machine's new session list: Persona restored a session on new activity, a pending
// try is due, or the node has new evidence about a refused session.
func (c *Component) Listed(machine string) {
	b := c.book
	b.mu.Lock()
	loaded, records := b.loaded, b.records
	var unread []string // wishes whose records could not be read yet (the database was away)
	var unreadSet map[string]bool
	for key, rec := range b.intents {
		if rec.MachineID == machine {
			unread = append(unread, key)
			if unreadSet == nil {
				unreadSet = map[string]bool{}
			}
			unreadSet[key] = true
		}
	}
	b.mu.Unlock()
	if !loaded {
		if c.host.Store() != nil {
			ctx, cancel := context.WithTimeout(context.Background(), nativeArchiveCallTimeout)
			err := c.load(ctx)
			cancel()
			if err == nil {
				b.mu.Lock()
				loaded, records = b.loaded, b.records
				b.mu.Unlock()
			} else {
				c.host.Logf("native archive: %v", err)
			}
		}
		for _, key := range unread {
			c.nativeArchiveKick(key)
		}
		if !loaded {
			return
		}
	}
	var persona PersonaArchives
	personaRead := false
	getPersona := func() PersonaArchives {
		if !personaRead {
			persona = c.host.PersonaArchives() // read once for the whole list
			personaRead = true
		}
		return persona
	}
	now := time.Now()
	for key, rec := range records {
		if rec.MachineID != machine || unreadSet[key] {
			continue
		}
		pArchives := getPersona()
		// Persona restored it after new activity. An automatic archive is Persona's alone: the tool keeps what it was
		// last asked (#25036). CAS on rec.wish so reconciliation never overwrites a concurrent guarded retirement wish.
		if pArchives != nil {
			if p, archived, personaOnly, ok := pArchives.Lookup(key); ok && archived != rec.Archived && !personaOnly {
				c.reconcileFromPersona(key, p, archived, rec.wish)
				continue
			}
		}
		if rec.Archived && rec.RetirementToken == "" && (!rec.TokenRequired || rec.State != Unsupported) && c.personaRequiresToken(pArchives, key, rec) {
			b.mu.Lock()
			if cur, exists := b.records[key]; exists && cur.wish == rec.wish && cur.Archived && !cur.TokenRequired {
				cur.TokenRequired = true
				cur.Refusal = nil
				cur.guardDirty = true
				b.records = maps.Clone(b.records)
				b.records[key] = cur
			}
			b.mu.Unlock()
			c.nativeArchiveKick(key)
			continue
		}
		if rec.guardDirty || (rec.Archived && rec.TokenRequired && rec.RetirementToken == "" && rec.State != Unsupported) || rec.retryDue(now) || c.nativeArchiveRefusalCleared(rec) {
			c.nativeArchiveKick(key)
		}
	}
}

func (c *Component) reconcileFromPersona(key string, s proto.Session, archived bool, expectWish uint64) {
	b := c.book
	b.mu.Lock()
	cur, ok := b.records[key]
	if !ok || cur.wish != expectWish || cur.Archived == archived || (archived && cur.TokenRequired) {
		b.mu.Unlock()
		return
	}
	b.wishes++
	b.records = maps.Clone(b.records)
	b.records[key] = agentNativeArchive{MachineID: s.MachineID, SessionID: s.SessionID, Archived: archived, State: Pending, wish: b.wishes}
	b.mu.Unlock()
	c.nativeArchiveKick(key)
}

func (rec agentNativeArchive) retryDue(now time.Time) bool {
	return rec.State == Pending && (rec.At.IsZero() || now.Sub(rec.At) >= nativeArchiveBackoff(rec.Tries))
}

func nativeArchiveBackoff(tries int) time.Duration {
	d := nativeArchiveRetry
	for i := 1; i < tries && d < nativeArchiveRetryMost; i++ {
		d *= 2
	}
	return min(d, nativeArchiveRetryMost)
}
