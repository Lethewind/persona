package devices

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	sessionLaneNone, sessionLaneMessage, sessionLaneControl, sessionLaneLifecycle uint8 = 0, 1, 2, 3
	maxSettledInteractions, maxLifecycleBurst, fastLaneCap, fastFieldCap                = 64, 2, 32, 64
)

var (
	errLaneNotDispatched = errors.New("lane wait ended before dispatch")
	laneEntryPool        = sync.Pool{New: func() any { return new(sessionLaneEntry) }}
	methodLanes          = map[string]uint8{
		"session.send": 1, proto.MethodSessionSendUnseen: 1, "session.send_once": 1, "session.a2a.send": 1, "session.send.a2a_idle": 1, "session.queue.edit": 1, "session.queue.send_now": 1,
		"session.interrupt": 2, "codex.answer": 2, "session.modes": 2, "session.focus": 2, "session.speed": 2, "session.ultracode": 2, "session.rewind": 2, "session.keys": 2, "session.rename": 2,
		"session.close": 3, nodeproto.MethodSessionClear: sessionLaneLifecycle, "session.archive": 3, "session.archive_guarded": 3, "session.unarchive": 3, "session.retire": 3, "session.retire_guarded": 3, "session.stop": 3, nodeproto.StopIfIdle: 3, "session.attach": 3, "session.a2a.wake": 3,
	}
)

type (
	laneWaitError struct{ err error }
	laneWaiter    struct {
		lane  uint8
		opID  string
		ready chan struct{}
		order uint64
	}
	sessionLaneEntry struct {
		active                 [4]int
		queue                  [4][]*laneWaiter
		lifeBurst              uint8
		lastOrder              uint64
		externalWorking, steer bool
		firstOpID              string
		activeOpIDs            map[string]struct{}
		inflightIx, settledIx  map[string]struct{}
		settledOrder           []string
	}
	fastLaneSlot struct {
		state      atomic.Uint32
		sidLen     uint8
		sid        [fastFieldCap]byte
		promotedID string // lane charged at promotion, under sessionLanes.mu
	}
	sessionLanes struct {
		slowMode           atomic.Uint32
		fast               [fastLaneCap]fastLaneSlot
		fastUsed           bool // under Machine.mu, cleared after scanning the slots for aliases
		mu                 sync.Mutex
		hasAliasesOrLeases bool
		sessions           map[string]*sessionLaneEntry
	}
	laneTarget struct {
		lane                                           uint8
		sessionID, opID, expectedTurnID, interactionID string
	}
)

func (e laneWaitError) Error() string   { return e.err.Error() }
func (e laneWaitError) Unwrap() error   { return e.err }
func (e laneWaitError) Is(t error) bool { return t == errLaneNotDispatched }
func laneRefused(c, m string) error {
	return &rpc.Error{Code: c, Message: m, Data: json.RawMessage(`{"delivered":"none"}`)}
}
func fastSlotIndex[S ~string | ~[]byte](s S) int {
	return (int(s[0]) + int(s[len(s)-1])*7 + len(s)) & (fastLaneCap - 1)
}
func (l *sessionLanes) clearExternal() { l.observeSessions(nil) }
func laneForMethod(m string) uint8 {
	if lane := methodLanes[m]; lane != 0 {
		return lane
	}
	if devicewire.IsSessionStart(m) {
		return sessionLaneLifecycle
	}
	return sessionLaneNone
}
func parseLaneTarget(method string, params json.RawMessage) laneTarget {
	lane := laneForMethod(method)
	if lane == sessionLaneNone || len(params) == 0 {
		return laneTarget{}
	}
	target, _ := parseLaneTargetSlow(method, lane, params)
	return target
}

type laneString struct {
	value string
	exact bool
	end   int64
}

type laneDecoder struct {
	input bytes.Buffer
	dec   jsontext.Decoder
}

var laneDecoders = sync.Pool{New: func() any {
	d := new(laneDecoder)
	d.reset()
	return d
}}

func (d *laneDecoder) reset() {
	d.input = bytes.Buffer{}
	d.dec.Reset(&d.input, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
}

func parseLaneTargetSlow(method string, lane uint8, params json.RawMessage) (laneTarget, json.RawMessage) {
	d := laneDecoders.Get().(*laneDecoder)
	d.input = *bytes.NewBuffer(params)
	defer func() {
		d.reset()
		laneDecoders.Put(d)
	}()
	dec := &d.dec
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return laneTarget{}, params
	}
	sidKey := "session_id"
	if devicewire.IsSessionStart(method) {
		sidKey = "resume_session_id"
	}
	const (
		session = iota
		clientMsg
		operation
		turn
		interaction
		permission
	)
	var fields [permission + 1]laneString
	type alias struct {
		field    int
		from, to int64
	}
	var aliases []alias
	objectStart := dec.InputOffset()
	for dec.PeekKind() != '}' {
		from := dec.InputOffset()
		kt, err := dec.ReadToken()
		if err != nil || kt.Kind() != '"' {
			return laneTarget{}, params
		}
		k := kt.String()
		field, name := -1, ""
		switch {
		case strings.EqualFold(k, sidKey):
			field, name = session, sidKey
		case lane == sessionLaneMessage && strings.EqualFold(k, "client_msg_id"):
			field, name = clientMsg, "client_msg_id"
		case lane == sessionLaneMessage && strings.EqualFold(k, "op_id"):
			field, name = operation, "op_id"
		case lane == sessionLaneControl && strings.EqualFold(k, "expected_turn_id"):
			field, name = turn, "expected_turn_id"
		case method == "codex.answer" && strings.EqualFold(k, "id"):
			field, name = interaction, "id"
		case method == "session.modes" && strings.EqualFold(k, "permission_mode"):
			field, name = permission, "permission_mode"
		}
		modeField := method == "session.modes" && (field == session || field == permission)
		kind := dec.PeekKind()
		if field >= 0 && kind == '"' {
			vt, err := dec.ReadToken()
			if err != nil {
				return laneTarget{}, params
			}
			// Mode history and the node both decode the session and mode with Go's
			// last-matching-field rule. Keep that same field through fencing.
			if k != name || modeField {
				aliases = append(aliases, alias{field, from, dec.InputOffset()})
			}
			dst := &fields[field]
			if modeField || k == name || !dst.exact {
				dst.exact = modeField || k == name
				dst.value = vt.String()
				dst.end = dec.InputOffset()
			}
		} else if dec.SkipValue() != nil {
			return laneTarget{}, params
		} else if modeField && kind == 'n' {
			// Null leaves a Go string unchanged. Remove it alongside shadowed
			// spellings so a route-fencing map cannot overwrite that string.
			aliases = append(aliases, alias{field, from, dec.InputOffset()})
		}
	}
	_, e1 := dec.ReadToken()
	_, e2 := dec.ReadToken()
	if e1 != nil || e2 != io.EOF {
		return laneTarget{}, params
	}
	// The node's struct decoder takes the last spelling. Remove shadowed aliases
	// before route fencing and dispatch, preserving all other members verbatim.
	var wire json.RawMessage
	var from int64
	for _, a := range aliases {
		if field := fields[a.field]; field.exact && a.to != field.end {
			if wire == nil {
				wire = make(json.RawMessage, 0, len(params))
			}
			wire = append(wire, params[from:a.from]...)
			from = a.to
		}
	}
	if wire != nil {
		params = append(wire, params[from:]...)
		// Each removed span includes its preceding comma. If the first member
		// was removed, the first surviving member still has its separator.
		if first := bytes.TrimLeft(params[objectStart:], " \t\r\n"); first[0] == ',' {
			first[0] = ' '
		}
	}
	if fields[session].value == "" {
		return laneTarget{}, params
	}
	return laneTarget{lane: lane, sessionID: fields[session].value, opID: cmp.Or(fields[clientMsg].value, fields[operation].value),
		expectedTurnID: fields[turn].value, interactionID: fields[interaction].value}, params
}
func (l *sessionLanes) getEntryLocked(sid string) *sessionLaneEntry {
	if l.sessions == nil {
		l.sessions = map[string]*sessionLaneEntry{}
	}
	if l.sessions[sid] == nil {
		l.sessions[sid] = laneEntryPool.Get().(*sessionLaneEntry)
	}
	return l.sessions[sid]
}
func (l *sessionLanes) entryLocked(sid string) *sessionLaneEntry {
	l.slowMode.Store(1)
	return l.getEntryLocked(sid)
}
func (l *sessionLanes) maybeReclaimLocked(sid string, e *sessionLaneEntry) {
	if e.active == [4]int{} && len(e.queue[1])+len(e.queue[2])+len(e.queue[3]) == 0 && !e.externalWorking && len(e.settledIx)+len(e.inflightIx) == 0 {
		delete(l.sessions, sid)
		*e = sessionLaneEntry{}
		laneEntryPool.Put(e)
		if len(l.sessions) == 0 && !l.hasAliasesOrLeases {
			l.slowMode.Store(0)
		}
	}
}
func (l *sessionLanes) dispatchLocked(e *sessionLaneEntry) {
	if e.active[sessionLaneLifecycle] > 0 {
		return
	}
	canMsg := e.active[sessionLaneMessage] == 0 && len(e.queue[sessionLaneMessage]) > 0 && !(e.externalWorking && !e.steer)
	controls := e.queue[sessionLaneControl]
	if life := e.queue[sessionLaneLifecycle]; len(life) > 0 {
		// Fairness lets waiting work through a burst of newer lifecycle
		// operations. No write may pass a close already ahead of it.
		canMsg = canMsg && e.queue[sessionLaneMessage][0].order < life[0].order
		older := canMsg || len(controls) > 0 && controls[0].order < life[0].order
		if e.lifeBurst < maxLifecycleBurst || !older {
			if e.active[sessionLaneMessage] == 0 && e.active[sessionLaneControl] == 0 {
				e.queue[sessionLaneLifecycle] = life[1:]
				e.active[sessionLaneLifecycle] = 1
				if older {
					e.lifeBurst++
				}
				close(life[0].ready)
				life[0] = nil
			}
			return
		}
		if i := slices.IndexFunc(controls, func(w *laneWaiter) bool { return w.order > life[0].order }); i >= 0 {
			controls = controls[:i]
		}
	}
	e.lifeBurst = 0
	for i, w := range controls {
		controls[i] = nil
		e.active[sessionLaneControl]++
		close(w.ready)
	}
	e.queue[sessionLaneControl] = e.queue[sessionLaneControl][len(controls):]
	if canMsg {
		w := e.queue[sessionLaneMessage][0]
		e.queue[sessionLaneMessage][0], e.queue[sessionLaneMessage], e.active[sessionLaneMessage] = nil, e.queue[sessionLaneMessage][1:], 1
		close(w.ready)
	}
}
func (l *sessionLanes) claimInteractionLocked(e *sessionLaneEntry, id string) error {
	if _, ok := e.settledIx[id]; id != "" && ok {
		return laneRefused(proto.CodeStaleInteraction, "interaction has already been answered")
	}
	if _, ok := e.inflightIx[id]; id != "" && ok {
		return laneRefused(proto.CodeStaleInteraction, "interaction answer is already in flight")
	}
	if id != "" {
		if e.inflightIx == nil {
			e.inflightIx = map[string]struct{}{}
		}
		e.inflightIx[id] = struct{}{}
	}
	return nil
}

// acquireLocked consumes the lane lock, releasing it before waiting.
func (l *sessionLanes) acquireLocked(ctx context.Context, t laneTarget) error {
	e := l.entryLocked(t.sessionID)
	noLife, grant := e.active[sessionLaneLifecycle] == 0 && len(e.queue[sessionLaneLifecycle]) == 0, false
	switch t.lane {
	case sessionLaneMessage:
		if _, dup := e.activeOpIDs[t.opID]; t.opID != "" && (e.firstOpID == t.opID || dup) {
			l.maybeReclaimLocked(t.sessionID, e)
			l.mu.Unlock()
			return laneRefused(proto.CodeDuplicateOp, "a message with this op_id is already in flight for this session")
		}
		if e.firstOpID == "" {
			e.firstOpID = t.opID
		} else if t.opID != "" {
			if e.activeOpIDs == nil {
				e.activeOpIDs = map[string]struct{}{}
			}
			e.activeOpIDs[t.opID] = struct{}{}
		}
		grant = noLife && e.active[sessionLaneMessage] == 0 && len(e.queue[sessionLaneMessage]) == 0 && !(e.externalWorking && !e.steer)
	case sessionLaneControl:
		if noLife {
			if err := l.claimInteractionLocked(e, t.interactionID); err != nil {
				l.maybeReclaimLocked(t.sessionID, e)
				l.mu.Unlock()
				return err
			}
			grant = true
		}
	case sessionLaneLifecycle:
		grant = e.active == [4]int{} && noLife
	}
	if grant {
		e.active[t.lane]++
		l.mu.Unlock()
		return nil
	}
	e.lastOrder++
	w := &laneWaiter{lane: t.lane, opID: t.opID, ready: make(chan struct{}), order: e.lastOrder}
	e.queue[t.lane] = append(e.queue[t.lane], w)
	l.mu.Unlock()
	if err := l.waitGrant(ctx, t, w); err != nil || t.lane != sessionLaneControl || t.interactionID == "" {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if cur := l.sessions[t.sessionID]; cur != nil {
		if err := l.claimInteractionLocked(cur, t.interactionID); err != nil {
			cur.active[sessionLaneControl] = max(0, cur.active[sessionLaneControl]-1)
			l.dispatchLocked(cur)
			l.maybeReclaimLocked(t.sessionID, cur)
			return err
		}
	}
	return nil
}
func (l *sessionLanes) waitGrant(ctx context.Context, t laneTarget, w *laneWaiter) error {
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		l.mu.Lock()
		select {
		case <-w.ready:
			l.mu.Unlock()
			if t.lane == sessionLaneControl {
				t.interactionID = ""
			}
			l.release(t, false)
			return laneWaitError{err: ctx.Err()}
		default:
		}
		if e := l.sessions[t.sessionID]; e != nil {
			if i := slices.Index(e.queue[w.lane], w); i >= 0 {
				e.queue[w.lane] = slices.Delete(e.queue[w.lane], i, i+1)
			}
			e.forgetOp(w.opID)
			l.dispatchLocked(e)
			l.maybeReclaimLocked(t.sessionID, e)
		}
		l.mu.Unlock()
		return laneWaitError{err: ctx.Err()}
	}
}
func (e *sessionLaneEntry) forgetOp(id string) {
	if e.firstOpID == id {
		e.firstOpID = ""
	} else {
		delete(e.activeOpIDs, id)
	}
}
func (l *sessionLanes) releaseEntryLocked(sid string, e *sessionLaneEntry, lane uint8, opID, ixID string, settled bool) {
	e.active[lane] = max(0, e.active[lane]-1)
	if lane == sessionLaneMessage {
		e.forgetOp(opID)
	} else if lane == sessionLaneControl && ixID != "" {
		delete(e.inflightIx, ixID)
		if settled {
			if e.settledIx == nil {
				e.settledIx = map[string]struct{}{}
			}
			if _, ok := e.settledIx[ixID]; !ok {
				if len(e.settledOrder) >= maxSettledInteractions {
					delete(e.settledIx, e.settledOrder[0])
					e.settledOrder[0], e.settledOrder = "", e.settledOrder[1:]
				}
				e.settledIx[ixID], e.settledOrder = struct{}{}, append(e.settledOrder, ixID)
			}
		}
	}
	l.dispatchLocked(e)
	l.maybeReclaimLocked(sid, e)
}
func (l *sessionLanes) release(t laneTarget, settled bool) {
	l.mu.Lock()
	if e := l.sessions[t.sessionID]; e != nil {
		l.releaseEntryLocked(t.sessionID, e, t.lane, t.opID, t.interactionID, settled)
	}
	l.mu.Unlock()
}
func (l *sessionLanes) observeSessions(list []proto.Session) {
	l.mu.Lock()
	defer l.mu.Unlock()
	hasExt, hasRoute := false, false
	for i := range list {
		hasExt = hasExt || list[i].ExternalTurn()
		if h := list[i].Hierarchy; h != nil && (len(h.Aliases) > 0 || len(h.Routes) > 1 || h.RouteLease != nil) {
			hasRoute = true
		}
	}
	l.hasAliasesOrLeases = hasRoute
	if !hasRoute && !hasExt && len(l.sessions) == 0 {
		l.slowMode.Store(0)
		return
	}
	l.slowMode.Store(1)
	seen := map[string]bool{}
	for i := range list {
		s := &list[i]
		sid, ext := s.SessionID, s.ExternalTurn() && (s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked)
		if e := l.sessions[sid]; e != nil || ext {
			seen[sid] = true
			if e == nil {
				e = l.entryLocked(sid)
			}
			lease := s.RouteLease()
			e.externalWorking = ext
			e.steer = s.Status == proto.StatusWorking && (s.SourceKind == "codex_app_server" || lease != nil && lease.Holder.Kind == proto.SessionRouteAppServer)
			l.dispatchLocked(e)
			l.maybeReclaimLocked(sid, e)
		}
	}
	for sid, e := range l.sessions {
		if !seen[sid] {
			if e.externalWorking {
				e.externalWorking = false
				l.dispatchLocked(e)
			}
			clear(e.settledIx)
			e.settledOrder = e.settledOrder[:0]
			l.maybeReclaimLocked(sid, e)
		}
	}
	if len(l.sessions) == 0 && !l.hasAliasesOrLeases {
		l.slowMode.Store(0)
	}
}

const (
	fastMessageActive   = 1
	fastMessagePromoted = 2
)

func (m *Machine) claimFastMessage(sid []byte) *fastLaneSlot {
	// Lease and alias publication happens under m.mu, before observeSessions.
	// Claim the slot while those authoritative maps still describe a plain send.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lanes.slowMode.Load() != 0 || len(m.sessionAliases) != 0 || len(m.routeLeases.leases) != 0 {
		return nil
	}
	slot := &m.lanes.fast[fastSlotIndex(sid)]
	if slot.state.Load() != 0 {
		return nil
	}
	if !bytes.Equal(sid, slot.sid[:slot.sidLen]) {
		if !plainLaneString(sid) || !utf8.Valid(sid) {
			return nil
		}
		slot.sidLen = uint8(copy(slot.sid[:], sid))
	}
	slot.state.Store(fastMessageActive)
	m.lanes.fastUsed = true
	return slot
}

// Both Machine.mu and the lane lock are held. A finishing send takes the
// lane lock only if this promotion won the race.
func (m *Machine) promoteFastMessageLocked(slot *fastLaneSlot) {
	if slot.state.CompareAndSwap(fastMessageActive, fastMessagePromoted) {
		slot.promotedID = m.canonicalSessionIDLocked(string(slot.sid[:slot.sidLen]))
		m.lanes.getEntryLocked(slot.promotedID).active[sessionLaneMessage]++
	}
}

func (l *sessionLanes) invokeFastMessage(slot *fastLaneSlot, p json.RawMessage, invoke func(json.RawMessage) error) error {
	defer func() {
		if !slot.state.CompareAndSwap(fastMessageActive, 0) {
			l.mu.Lock()
			sid := slot.promotedID
			slot.promotedID = ""
			slot.state.Store(0)
			l.releaseEntryLocked(sid, l.sessions[sid], sessionLaneMessage, "", "", false)
			l.mu.Unlock()
		}
	}()
	return invoke(p)
}

func plainLaneString(b []byte) bool {
	for _, c := range b {
		if c < ' ' || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func compactSendID(p json.RawMessage) []byte {
	const prefix, text = `{"session_id":"`, `,"text":"`
	if !bytes.HasPrefix(p, []byte(prefix)) || !bytes.HasSuffix(p, []byte(`"}`)) {
		return nil
	}
	fields := p[len(prefix):]
	n := bytes.IndexByte(fields, '"')
	if n <= 0 || n > fastFieldCap {
		return nil
	}
	rest := fields[n+1:]
	if len(rest) == 1 { // only session_id
		return fields[:n]
	}
	if len(rest) < len(text)+2 || !bytes.HasPrefix(rest, []byte(text)) || !plainLaneString(rest[len(text):len(rest)-2]) {
		return nil
	}
	return fields[:n]
}

func (m *Machine) callWithSessionLane(ctx context.Context, method string, p json.RawMessage, invoke func(json.RawMessage) error) (json.RawMessage, routeWriteMeta, error) {
	if method == "session.send" && m.lanes.slowMode.Load() == 0 {
		if sid := compactSendID(p); sid != nil {
			if slot := m.claimFastMessage(sid); slot != nil {
				return p, routeWriteMeta{}, m.lanes.invokeFastMessage(slot, p, invoke)
			}
		}
	}
	lane := laneForMethod(method)
	if lane == sessionLaneNone {
		return m.callWithRouteFence(ctx, method, p, invoke)
	}
	return m.callWithSessionLaneSlow(ctx, method, lane, p, invoke)
}
func (m *Machine) callWithSessionLaneSlow(ctx context.Context, method string, lane uint8, baseParams json.RawMessage, invoke func(json.RawMessage) error) (json.RawMessage, routeWriteMeta, error) {
	t, baseParams := parseLaneTargetSlow(method, lane, baseParams)
	if t.lane == sessionLaneNone {
		return m.callWithRouteFence(ctx, method, baseParams, invoke)
	}
	// A contending writer moves the occupied fast slot into the ordinary
	// queue while holding the same lock used to reserve it.
	m.mu.Lock()
	t.sessionID = m.canonicalSessionIDLocked(t.sessionID)
	l := &m.lanes
	l.mu.Lock()
	l.slowMode.Store(1)
	if len(m.sessionAliases) != 0 && l.fastUsed {
		for i := range l.fast {
			m.promoteFastMessageLocked(&l.fast[i])
		}
		l.fastUsed = false
	} else if len(t.sessionID) <= fastFieldCap {
		m.promoteFastMessageLocked(&l.fast[fastSlotIndex(t.sessionID)])
	}
	m.mu.Unlock()
	if err := l.acquireLocked(ctx, t); err != nil {
		return baseParams, routeWriteMeta{}, err
	}
	settled := false
	defer func() { m.lanes.release(t, settled) }()
	if t.lane == sessionLaneControl && t.expectedTurnID != "" {
		m.mu.Lock()
		i := slices.IndexFunc(m.sessions, func(s proto.Session) bool { return s.SessionID == t.sessionID })
		status := ""
		if i >= 0 {
			status = m.sessions[i].Status
		}
		m.mu.Unlock()
		if status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusOffline {
			return baseParams, routeWriteMeta{}, laneRefused(proto.CodeTurnOverBackground, "the turn named by expected_turn_id is no longer running")
		}
	}
	params, meta, err := m.callWithRouteFence(ctx, method, baseParams, invoke)
	settled = err == nil && t.lane == sessionLaneControl && t.interactionID != ""
	return params, meta, err
}
