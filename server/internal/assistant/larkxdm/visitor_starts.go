package larkxdm

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A start a visitor's tree makes (a conversation, an Agent, a scheduled run, a child of any of them) runs under the
// session id the hub gives it, kept in a book of its own as that visitor's before its computer is asked; a start that
// cannot be kept so is not made (KeepStart), and one a node answers under another id is kept under that one too, or
// stopped, unless that id names a session the hub knows, when the start is refused with nothing kept (KeepAnswer).
// The book keeps each id for good: an id the hub gives names no other session, so nothing is guessed of the sessions a
// computer lists, and none of the owner's is ever read as a visitor's.

const startsKey = "assistant.larkx_dm_visitor_starts"

// ownersKey keeps the owner's book (ownerBook): what KeepAnswer goes by of the owner's starts and of the ids starts are
// given, saved as it changes, so a manager that restarts while an owner's start is under way still knows it is.
const ownersKey = "assistant.larkx_dm_owner_starts"

type visitorStarts struct {
	mu     sync.Mutex
	loaded bool
	book   map[string]string // the root of the visitor's tree, by session id
	read   bool              // the owner's book was read (readOwners)
	ownerBook
}

// ownerBook is what this manager knows of starts besides the visitors' book: the ids given to starts or answered by
// them (Given), the owner's starts sent and not answered yet (Owners, keyed up to Next), and the sessions stopped as a
// visitor's start's answer while an owner's start was under way (Stopped).
type ownerBook struct {
	Given   map[string]time.Time `json:"given,omitempty"`
	Owners  map[int]ownerStart   `json:"owners,omitempty"`
	Next    int                  `json:"next,omitempty"`
	Stopped map[string]time.Time `json:"stopped,omitempty"`
}

// ownerStart is an owner's start sent to Machine at At: one the hub sends for an app (Hub, under the key it names it by:
// Ref, none from an older hub), else the manager's own; Lost, one whose answer was lost: under way until
// ownerStartingFor, as it may be.
type ownerStart struct {
	Machine string                 `json:"machine"`
	At      time.Time              `json:"at"`
	Hub     bool                   `json:"hub,omitempty"`
	Ref     assistantwire.StartKey `json:"ref,omitempty"`
	Lost    bool                   `json:"lost,omitempty"`
}

// ownerLost is what an owner's start whose answer was lost answers (KeepStart's func): it stays under way.
const ownerLost = "\x00lost"

// givenFor is how long the id the hub gives a start (anyone's), or one any start is answered under, names that start:
// until its own records hold it. ownerStartingFor is how long an owner's start whose answer is never heard of is taken
// for one under way: the longest a start waits for its computer, and a message carrying out an engine switch may take
// to make its session (the hub's wait for it, the switch's own clock, then the node's look for a late Codex thread, one
// after another; archguard adds them up).
const givenFor, ownerStartingFor = 30 * time.Minute, 21 * time.Minute

// readOwners reads the owner's book into b once (b.mu held; with no store there is none), keeping what was noted while
// it could not be read.
func (b *visitorStarts) readOwners(h Host) error {
	if b.read || h == nil || h.Store() == nil {
		return nil
	}
	var saved ownerBook
	if _, err := h.Store().Setting(context.Background(), ownersKey, &saved); err != nil {
		return err
	}
	b.Next = max(b.Next, saved.Next)
	for k, o := range saved.Owners {
		if _, taken := b.Owners[k]; taken {
			b.Next++
			k = b.Next
		}
		made(&b.Owners)[k] = o
	}
	for _, m := range [][2]*map[string]time.Time{{&b.Given, &saved.Given}, {&b.Stopped, &saved.Stopped}} {
		for id, at := range *m[1] {
			if at.After(made(m[0])[id]) {
				(*m[0])[id] = at
			}
		}
	}
	b.read = true
	return nil
}

// owners applies change to the owner's book and saves what it changed, once the book was read: while it cannot be,
// memory alone holds the change (a restart meanwhile forgets it).
func (b *visitorStarts) owners(h Host, change func(now time.Time) bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.readOwners(h)
	if changed := change(time.Now()); err == nil && changed && b.read {
		err = h.Store().PutSetting(context.Background(), ownersKey, b.ownerBook)
	}
	if err != nil {
		h.Logf("larkx dm: the owner's starts could not be saved: %v", err)
	}
}

// made is *m, made first when nil.
func made[K comparable, V any](m *map[K]V) map[K]V {
	if *m == nil {
		*m = map[K]V{}
	}
	return *m
}

// give notes id as given to a start now; gave says whether it was, within givenFor.
func (b *visitorStarts) give(h Host, id string) {
	b.owners(h, func(now time.Time) bool { return b.noteGiven(now, id) })
}

func (b *ownerBook) noteGiven(now time.Time, id string) bool {
	maps.DeleteFunc(made(&b.Given), func(_ string, at time.Time) bool { return now.Sub(at) > givenFor })
	b.Given[id] = now
	return true
}

func (b *visitorStarts) gave(h Host, id string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.readOwners(h)
	at, ok := b.Given[id]
	return ok && time.Since(at) <= givenFor, err
}

// ownerStarting notes an owner's start sent to machine now (hub: by the hub for an app, named ref), and answers its key.
func (b *visitorStarts) ownerStarting(h Host, machine string, hub bool, ref assistantwire.StartKey) (key int) {
	b.owners(h, func(now time.Time) bool {
		b.prune(now)
		b.Next++
		key, b.Owners[b.Next] = b.Next, ownerStart{Machine: machine, At: now, Hub: hub, Ref: ref}
		return true
	})
	return key
}

// prune drops the owner's starts past ownerStartingFor, which are under way no more, and says whether there were any.
func (b *ownerBook) prune(now time.Time) bool {
	n := len(b.Owners)
	maps.DeleteFunc(made(&b.Owners), func(_ int, o ownerStart) bool { return now.Sub(o.At) > ownerStartingFor })
	return len(b.Owners) < n
}

// ownerAnswered is the owner's start which picks once those past ownerStartingFor are dropped (0, or one not under
// way: none) answered under session id ("" none): it is no longer under way, and id names it (give); ownerLost: its
// answer was lost, so it stays (and "" leaves it). It says whether id was stopped as a visitor's start's answer meanwhile.
func (b *visitorStarts) ownerAnswered(h Host, which func(now time.Time) int, id string) (stopped bool) {
	b.owners(h, func(now time.Time) bool {
		pruned := b.prune(now)
		key := which(now)
		if o, ok := b.Owners[key]; id == ownerLost || ok && id == "" && o.Lost {
			o.Lost = true
			if ok {
				b.Owners[key] = o
			}
			return ok || pruned
		}
		_, ended := b.Owners[key]
		delete(b.Owners, key)
		stopped = id != "" && !b.Stopped[id].IsZero() && now.Sub(b.Stopped[id]) <= givenFor
		return id != "" && b.noteGiven(now, id) || ended || pruned
	})
	return stopped
}

// hubStart is the key of the hub's start named ref on machine, answered under session id ("" none), 0 for none. An
// older hub names none (ref ""): its report is the one such start under way there, when it is the only one and id
// names no start yet (a second report of one start, a to-do's link after its start_ended, ends nothing), so it can be
// no other's; else none, and those stay under way until ownerStartingFor.
func (b *ownerBook) hubStart(now time.Time, machine string, ref assistantwire.StartKey, id string) int {
	key, n := 0, 0
	for k, o := range b.Owners {
		if o.Hub && o.Ref == ref && (ref != "" || o.Machine == machine) {
			key, n = k, n+1
		}
	}
	at, given := b.Given[id]
	return map[bool]int{true: key}[n == 1 && (ref != "" || id == "" || !given || now.Sub(at) > givenFor)]
}

// ownerUnderWay says whether an owner's start sent to machine has not answered yet, or why that cannot be told.
func (b *visitorStarts) ownerUnderWay(h Host, machine string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	err := b.readOwners(h)
	return slices.ContainsFunc(slices.Collect(maps.Values(b.Owners)), func(o ownerStart) bool {
		return o.Machine == machine && time.Since(o.At) <= ownerStartingFor
	}), err
}

// wasStopped notes session as stopped now, a visitor's start's answer that could not be told from an owner's start's.
func (b *visitorStarts) wasStopped(h Host, session string) {
	b.owners(h, func(now time.Time) bool {
		maps.DeleteFunc(made(&b.Stopped), func(_ string, at time.Time) bool { return now.Sub(at) > givenFor })
		b.Stopped[session] = now
		return true
	})
}

// KeepStart readies p, the request of method starting a session on machine (session.start; assistant.send of a new
// conversation), when root's tree makes it ("" none): it names the id the hub gives the session (session_id,
// new_session_id), kept as root's before the computer is asked, and answers the root it is kept under ("" none: no
// visitor's start). Only a start that runs under that id is made: Claude Code in a terminal or a headless
// conversation, on a node that says it takes the id (runs: the agent launcher runs on machine, the machine's engine,
// and whether the launch picks its own id there: Claude's desktop app, an external or a runtime's launcher, a node
// from before nodeproto.StartSessionID), never in a runtime engine. Another, or one whose record cannot be saved, is
// refused with nothing started. A resume makes no session, and a guest's start is held by the guest's own record.
//
// While whose tree it is cannot be told (root Unsure: the books cannot be read), a start that comes from somewhere
// (from: its to-do's origin, or the session that started it, machine/session) is kept as come from there, and
// VisitorOf walks on to it once the books read; one from nowhere waits, refused with nothing started, as does one that
// would not run under the id it is given: an owner's too, until the books read again.
//
// A visitor's start also takes what the hub knows of machine's sessions before it is sent (before: listed, noted,
// recorded), for its answer (KeepAnswer); while what its computer lists there, or its to-dos, cannot be read it is not
// sent. The id any start is given is noted too, so no visitor's start answered under another start's id is kept as theirs;
// and an owner's start (root "") is noted as under way on machine until it answers, under the id it answers (the func
// answered: KeepAnswer), or until the func is answered "" (its call returned: a start not sent, or answered).
func (s *Service) KeepStart(ctx context.Context, root, from, machine, method string, p map[string]any,
	runs func(ctx context.Context, machine, launcher string) (agent, engine string, ownID bool),
	before func(ctx context.Context, machine string) (func(id string) (bool, error), error)) (string, func(string) (bool, error), error) {
	key := map[bool]string{true: "new_session_id", false: "session_id"}[method == assistantwire.DeviceAssistantSend]
	if id, _ := p[key].(string); id != "" {
		s.starts.give(s.host, id)
	}
	if resume, _ := p["resume_session_id"].(string); resume != "" || p["guest"] != nil {
		return "", nil, nil
	} else if root == "" { // the owner's: under way on machine until it answers (KeepAnswer), or is not sent ("")
		k := s.starts.ownerStarting(s.host, machine, false, "")
		which := func(time.Time) int { return k }
		return "", func(id string) (bool, error) { return s.starts.ownerAnswered(s.host, which, id), nil }, nil
	} else if p == nil || root == Unsure && from == "" {
		return "", nil, refused("whose conversation this start is for cannot be told yet (what says so cannot be read); nothing was started, try again shortly")
	}
	launcher, _ := p["launcher"].(string)
	kind, _ := p["agent_type"].(string)
	agent, engine, ownID := runs(ctx, machine, launcher)
	if host, _ := p["host"].(string); method != assistantwire.DeviceAssistantSend && proto.RuntimeEngine(cmp.Or(host, engine)) {
		launcher, ownID = cmp.Or(host, engine), true
	}
	if kind = cmp.Or(kind, agent, launcher, "claude"); (kind != "claude" || ownID) && root == Unsure {
		return "", nil, refused("whose conversation this start is for cannot be told yet (what says so cannot be read), and %s "+
			"picks its own session id, so it could not be kept before it starts; nothing was started, try again shortly", cmp.Or(launcher, kind))
	} else if kind != "claude" || ownID {
		return "", nil, refused("a visitor's conversations and Agents start only where they run under the session id the hub gives "+
			"them (Claude Code in a terminal, or a conversation, on a computer whose Persona takes it); %s picks its own, so "+
			"nothing was started", cmp.Or(launcher, kind))
	}
	known, err := before(ctx, machine)
	if err != nil {
		return "", nil, refused("what the hub knows of the sessions on %s cannot be read (%v), so a session a visitor's start makes "+
			"there could not be told from one already there; nothing was started, try again shortly", machine, err)
	}
	id, _ := p[key].(string)
	if id == "" {
		id = s.nextSessionID()
		p[key] = id
	}
	if root == Unsure {
		root = startedFrom + from
	}
	if err := s.keepStart(ctx, root, id); err != nil {
		return "", nil, refused("a visitor's start is kept as theirs before it is made, and it could not be (%v); nothing was started", err)
	}
	return root, known, nil
}

// KeepAnswer is res and err, the answer to a start kept under root (KeepStart; "" none), once a session it names under
// another id than the one p gave it is kept as root's too, before the start's caller hears of it: a runtime that picks
// its own id answers so, and the session the start made is the visitor's whatever its id, also when its computer
// listed it, or the hub noted it, while the start was under way. That holds only for an id the hub did not know before
// the start was sent (known, KeepStart's before: a conversation's origin, a session the computer listed, main, the
// background supervisor, a meeting's room, an Agent's to-do or custody record; else these books: a full session, a
// kept start; or another start's id, given or answered): one it knew is someone else's, so the start is refused with
// nothing kept, nothing stopped and no answer (nil) for its caller to read an id from. One no record it read knows,
// while another cannot be read (known's error, or these books') or an owner's start on that computer has not answered
// yet (so it may be that one's), was not on its computer before the start: it is stopped, nothing kept, and the start
// refused; so is one that cannot be kept.
//
// The answer to an owner's start (root "", known its KeepStart's) names that start from then on: its id is noted as
// given, and the start is no longer under way. One answered under a session larkx's books keep for a visitor, or one
// stopped as a visitor's start's answer while it was under way, is refused (nil): nothing of it is the owner's, start it
// again. One whose answer was lost stays under way until ownerStartingFor: it may be under way still.
func (s *Service) KeepAnswer(ctx context.Context, root, machine, method string, params any, res json.RawMessage, err error,
	known func(id string) (bool, error)) (json.RawMessage, error) {
	p, _ := params.(map[string]any)
	var a struct {
		ID      string `json:"session_id"`
		Session struct {
			ID string `json:"session_id"`
		} `json:"session"`
	}
	given, _ := p[map[bool]string{true: "new_session_id", false: "session_id"}[method == assistantwire.DeviceAssistantSend]].(string)
	if re := (*rpc.Error)(nil); root == "" && known != nil && err != nil && (!errors.As(err, &re) || re.Code == proto.CodeStartOutcomeUnknown ||
		re.Message == rpc.ErrClosed.Error()) { // its answer lost (as agent_start tells: startResultUnknown)
		_, _ = known(ownerLost)
		return res, err
	} else if root == "" && known == nil {
		return res, err
	} else if root == "" {
		if err != nil || json.Unmarshal(res, &a) != nil {
			a.ID, a.Session.ID = "", ""
		}
		id := cmp.Or(a.Session.ID, a.ID)
		stopped, _ := known(id) // answered: no longer under way, and id names it
		if kept, _ := s.VisitorKept(ctx, id); id != "" && (stopped || kept != "") {
			s.host.Logf("larkx dm: an owner's start was answered as %s on %s, a visitor's start's (stopped: %v); refused", id, machine, stopped)
			return nil, refused("this start was answered under the session of a visitor's start on the same computer (%s), which "+
				"was %s; nothing of it is yours: start it again", id, map[bool]string{true: "stopped", false: "kept as theirs"}[stopped])
		}
		return res, err
	}
	if err != nil || json.Unmarshal(res, &a) != nil || cmp.Or(a.Session.ID, a.ID, given) == given {
		return res, err
	}
	id := cmp.Or(a.Session.ID, a.ID)
	kept, unread := s.VisitorKept(ctx, id)
	knew := known == nil
	if !knew {
		k, err := known(id)
		knew, unread = k, errors.Join(unread, err)
	}
	gave, err := s.starts.gave(s.host, id)
	if unread = errors.Join(unread, err); knew || kept != "" || gave {
		s.host.Logf("larkx dm: a visitor's start (%s) was answered as %s on %s, a session the hub knows; refused, nothing kept", root, id, machine)
		return nil, refused("a visitor's start was answered under another session id than the one it was given, which names a " +
			"session already known; nothing was kept as theirs or stopped")
	}
	under, err := s.starts.ownerUnderWay(s.host, machine)
	if err = errors.Join(unread, err); err == nil && under { // it may be that one's (whose, the visitor is not told)
		err = errors.New("another start there had not answered yet")
	} else if err == nil {
		err = s.keepStart(ctx, root, id)
	}
	if err != nil {
		s.starts.wasStopped(s.host, id) // an owner's start answered under it later is refused
		if wh, ok := s.host.(WorkspaceHost); !ok || !wh.StopGuestSession(ctx, machine, id) {
			s.host.Logf("larkx dm: a visitor's start answered as %s on %s, which could not be told of or kept, or stopped: %v", id, machine, err)
		}
		return nil, refused("a visitor's start was answered under another session id than the one it was given, which could not be told of "+
			"or kept as theirs (%v); it was not on its computer before the start, which was asked to stop it", err)
	}
	return res, nil
}

// Carries is KeepAnswer's look at a computer's sessions as the hub lists them now (rows; read: whether they could be
// read whole, as its node sent them since it last connected) for a session id a start was answered under: whether its row carries on a conversation under other ids (the
// session an engine switch moves one to, EngineHistory; Aliases), so it is no session a start made, and why that
// cannot be told: the list cannot be read, or a switch to another engine waits there or is under way (the message
// that carries it out makes a session under an id its node picks, which a start's answer could not be told from).
func (*Service) Carries(rows []proto.Session, read bool) func(id string) (bool, error) {
	return func(id string) (carried bool, err error) {
		if !read {
			err = errors.New("its sessions could not be listed")
		}
		for _, r := range rows {
			if ps := r.SessionPending.PendingSwitchValue(); ps != nil && ps.Agent != "" {
				err = cmp.Or(err, errors.New("another start there had not answered yet"))
			}
			carried = carried || proto.SessionNamesID(r, id) && len(r.EngineHistory())+len(r.Aliases()) > 0
		}
		return carried, err
	}
}

// Starting notes the manager's call of method on machine, when it makes a session under an id its node picks outside
// the calls KeepStart reads (assistant.segment.prepare: a conversation's next segment), as a start under way there
// until it answers, as KeepStart notes the manager's own; the func it answers reads that answer as KeepAnswer does,
// once the call returns (a no-op for any other method).
func (s *Service) Starting(machine, method string) func(res *json.RawMessage, err *error) {
	if method != "assistant.segment.prepare" {
		return func(*json.RawMessage, *error) {}
	}
	_, answered, _ := s.KeepStart(context.Background(), "", "", machine, method, map[string]any{}, nil, nil)
	return func(res *json.RawMessage, err *error) {
		*res, *err = s.KeepAnswer(context.Background(), "", machine, method, nil, *res, *err, answered)
	}
}

// OwnerStarting notes p, a start the hub is about to send for an app (its params asked of this manager, under the key
// p.Start names it by; a resume makes no session), as an owner's start under way on its machine until the hub reports
// that start's end (OwnerStartEnded, OwnerLinked), or for ownerStartingFor when it does not (a background start's), as
// KeepStart notes the manager's own.
func (s *Service) OwnerStarting(p assistantwire.AgentStartParams) {
	if resume, _ := p.Params["resume_session_id"].(string); resume == "" && (p.Plan == nil || p.Plan.ResumeSessionID == "") {
		s.starts.ownerStarting(s.host, p.MachineID, true, p.Start)
	}
}

// OwnerForks is forks, this manager's answer to the hub's agents.forks of p: whether a new session may carry p's
// session's conversation. One it lets the hub make (p.Start: a branch, a side chat, a cleared session) is an owner's
// start under way on its machine until the hub reports that start's end (OwnerStartEnded), as OwnerStarting notes an
// app's.
func (s *Service) OwnerForks(p assistantwire.AgentForksParams, forks bool) bool {
	if forks && p.Start != "" {
		s.starts.ownerStarting(s.host, p.MachineID, true, p.Start)
	}
	return forks
}

// OwnerStartEnded is the hub's report of a start it sent (OwnerStarting, OwnerForks; a resume's made no session): the
// start it names (hubStart) is no more, and the session it answered under names it (KeepAnswer). One answered
// without saying its id (a to-do's start, or one through a manager that takes no agent_start_results) stays under way
// until its to-do's link names it (OwnerLinked), or for ownerStartingFor.
func (s *Service) OwnerStartEnded(r assistantwire.StartEnded) {
	id := ""
	if r.Result != nil {
		id = string(r.Result.SessionID)
	} else if r.Started != nil { // Claude's desktop app's
		id = string(r.Started.SessionID)
	}
	if r.SessionID == "" && (id != "" || r.Result != nil || !r.OK) {
		s.hubAnswered(r.MachineID, r.Start, id)
	}
}

// OwnerLinked is the hub's link of a to-do to a session: one an app's start for it made (Start, or Started from an
// older hub), which ends that start if its start_ended left it under way (hubStart: once only), or one its messages
// went to (the thread a waiting Codex's first message began, hub/send.go). Either names a start (KeepAnswer).
func (s *Service) OwnerLinked(p assistantwire.TodoLinkParams) {
	if p.SessionID != "" && (p.Started || p.Start != "") {
		s.hubAnswered(p.MachineID, p.Start, p.SessionID)
	} else if p.SessionID != "" {
		s.starts.give(s.host, p.SessionID)
	}
}

// hubAnswered is visitorStarts.ownerAnswered of the start the hub sent named ref (hubStart), logged when id names a
// session a visitor's start's answer was stopped as: the app shows that one.
func (s *Service) hubAnswered(machine string, ref assistantwire.StartKey, id string) {
	which := func(now time.Time) int { return s.starts.hubStart(now, machine, ref, id) }
	if stopped := s.starts.ownerAnswered(s.host, which, id); stopped && s.host != nil {
		s.host.Logf("larkx dm: an app's start was answered as %s on %s, a visitor's start's answer stopped as theirs; start it again", id, machine)
	}
}

// AdoptsOnlyByID says whether a start whose answer was lost is found on its computer only under expectID, the id the
// hub gave it (session_adopt.go): a visitor's start (kept as theirs before it is sent), or one while larkx's books
// cannot be read. No other session is guessed to be such a start's: one the owner started by hand in the same folder
// would be taken for the visitor's.
func (s *Service) AdoptsOnlyByID(ctx context.Context, expectID string) bool {
	kept, err := s.VisitorKept(ctx, expectID)
	return expectID != "" && (kept != "" || err != nil)
}

// StartRequest is params as KeepStart reads them: a map as it is; when start (a call starting a session: session.start,
// assistant.send) a typed request read as its node reads it, so that it says what it starts for as a map does (nil: one
// that cannot be read).
func (*Service) StartRequest(params any, start bool) map[string]any {
	p, ok := params.(map[string]any)
	if ok || !start || params == nil {
		return p
	}
	raw, err := json.Marshal(params)
	if err == nil {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber() // as sent: a number keeps its digits
		err = d.Decode(&p)
	}
	return map[bool]map[string]any{true: p}[err == nil]
}

// refused is a start this book does not let be made: the request's fault, not its launcher's (startfailure counts a
// bad_request as the one attempt's).
func refused(format string, a ...any) error {
	return &rpc.Error{Code: "bad_request", Message: fmt.Sprintf(format, a...)}
}

// startedFrom marks a kept start whose tree could not be told when it was made: the rest is the session it came from.
const startedFrom = "from:"

// VisitorKept is the root of the visitor's tree session is as larkx's books keep it (a full session: itself; one a
// visitor's start made: its root; one made while that could not be told: startedFrom and where it came from; "" none),
// or why they cannot be read.
func (s *Service) VisitorKept(ctx context.Context, session string) (string, error) {
	if full, err := s.FullSession(ctx, session); err != nil || full {
		return map[bool]string{true: session}[full && err == nil], err
	} else if s.host == nil || s.host.Store() == nil { // no store, no book: nothing was kept (no visitor's start is made)
		return "", nil
	}
	b := &s.starts
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx, s.host); err != nil {
		return "", err
	}
	return b.book[session], nil
}

// keepStart keeps session as root's for good; what is saved is what holds.
func (s *Service) keepStart(ctx context.Context, root, session string) error {
	b := &s.starts
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx, s.host); err != nil || b.book[session] == root {
		return err
	}
	b.book[session] = root
	err := s.host.Store().PutSetting(context.WithoutCancel(ctx), startsKey, b.book)
	if err != nil {
		b.loaded = false // read again
	}
	return err
}

// load reads the book once; b.mu is held. A failed read is tried again on the next.
func (b *visitorStarts) load(ctx context.Context, h Host) error {
	if b.loaded {
		return nil
	}
	if h == nil || h.Store() == nil {
		return errors.New("a visitor's starts are kept in the manager store, and there is none")
	}
	book := map[string]string{}
	if _, err := h.Store().Setting(ctx, startsKey, &book); err != nil {
		return err
	}
	if book == nil {
		book = map[string]string{}
	}
	b.book, b.loaded = book, true
	return nil
}
