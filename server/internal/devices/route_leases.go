package devices

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// codexMultipleAppServersReason matches the read-only reason a node emits when several app-server instances of one
// Codex home have a thread loaded (#12604). When the manager holds a valid write lease on a node announcing
// session_route_leases_v1, the manager clears this blocker and marks the row writable through the leased instance.
const codexMultipleAppServersReason = "仅查看：多个 app-server 声称运行这个会话，不能确定发送目标" // i18n-ignore: matches node multiple app-server read-only reason

// defaultRouteSwitchHold is how long a strictly better route must stay better before replacing an available holder
// (#12604), matching path switching's hysteresis (docs/server/mesh.md). An unavailable or downgraded holder is
// replaced at once.
const defaultRouteSwitchHold = 10 * time.Second

func routePinsKey(machineID string) string { return "devices.session_route_pins." + machineID }

// routeEpochGen generates monotonically increasing, process-start-scoped route lease epochs so epochs never repeat
// within a manager run or across restarts (#12604).
type routeEpochGen struct {
	once   sync.Once
	prefix string
	seq    atomic.Uint64
}

func (g *routeEpochGen) prefixID() string {
	g.once.Do(func() {
		var b [6]byte
		if _, err := rand.Read(b[:]); err == nil {
			g.prefix = hex.EncodeToString(b[:])
		} else {
			g.prefix = fmt.Sprintf("%x", time.Now().UTC().UnixNano())
		}
	})
	return g.prefix
}

func (g *routeEpochGen) next() proto.SessionRouteEpoch {
	return proto.SessionRouteEpoch(fmt.Sprintf("%s:%d", g.prefixID(), g.seq.Add(1)))
}

type routeFenceNotice struct {
	SessionID string                  `json:"session_id"`
	Route     *proto.SessionRouteRef  `json:"route,omitempty"`
	Epoch     proto.SessionRouteEpoch `json:"route_epoch"`
}

func (m *Machine) sendRouteFences(fences []routeFenceNotice) {
	for _, f := range fences {
		raw, err := json.Marshal(f)
		if err != nil {
			continue
		}
		m.queueNote(nodeproto.EventRouteFence, raw)
	}
}

type routeLeaseEntry struct {
	holder         proto.SessionRouteRef
	holderWasLive  bool
	epoch          proto.SessionRouteEpoch
	pinned         *proto.SessionRouteRef
	pinUnavailable bool
	challenger     proto.SessionRouteRef
	challengerAt   time.Time
}

func (e routeLeaseEntry) wire() *proto.SessionRouteLease {
	var pinned *proto.SessionRouteRef
	if e.pinned != nil {
		p := *e.pinned
		pinned = &p
	}
	return &proto.SessionRouteLease{
		Holder:         e.holder,
		Epoch:          e.epoch,
		Pinned:         pinned,
		PinUnavailable: e.pinUnavailable,
	}
}

// routeLeaseState holds per-machine soft route leases and cached owner pins, guarded by Machine.mu (#12604).
type routeLeaseState struct {
	leases     map[string]routeLeaseEntry       // active multi-route leases (soft state, cleared on real disconnect)
	lastWrite  map[string]proto.SessionRouteRef // session id -> route of last successful Persona write
	pins       map[string]proto.SessionRouteRef // session id -> owner-pinned route (persisted in Store)
	pinsLoaded bool
}

func (m *Machine) routeClock() time.Time {
	if m.routeNow != nil {
		return m.routeNow()
	}
	return time.Now()
}

func (m *Machine) routeSwitchHold() time.Duration {
	if m.routeHold > 0 {
		return m.routeHold
	}
	return defaultRouteSwitchHold
}

// routeAvailable reports whether candidate r can carry writes (#12604): live, or loaded on an app-server.
func routeAvailable(r proto.SessionRoute) bool {
	return r.Live || r.Loaded
}

// routeTier ranks an available candidate into discrete priority tiers (smaller is better):
//
//	0: available owner pin
//	1: live runtime naming the session / thread
//	2: live route (app-server or terminal)
//	3: loaded-only route (!Live && Loaded)
func routeTier(r proto.SessionRoute, hasPin bool, pin proto.SessionRouteRef) int {
	if hasPin && r.Ref() == pin {
		return 0
	}
	if r.Kind == proto.SessionRouteRuntime && r.Live {
		return 1
	}
	if r.Live {
		return 2
	}
	return 3
}

// routeBetter reports whether available candidate a ranks ahead of available candidate b:
//  1. owner pin (when available)
//  2. live runtime
//  3. live before loaded-only
//  4. route of the last successful Persona write
//  5. stable order (Kind, ID)
func routeBetter(a, b proto.SessionRoute, hasPin bool, pin proto.SessionRouteRef, hasLast bool, last proto.SessionRouteRef) bool {
	ta, tb := routeTier(a, hasPin, pin), routeTier(b, hasPin, pin)
	if ta != tb {
		return ta < tb
	}
	if hasLast {
		la, lb := a.Ref() == last, b.Ref() == last
		if la != lb {
			return la
		}
	}
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID)) < 0
}

// bestAvailableRoute selects the highest-ranked available route from candidates, or ok=false if none is available.
func bestAvailableRoute(routes []proto.SessionRoute, hasPin bool, pin proto.SessionRouteRef, hasLast bool, last proto.SessionRouteRef) (proto.SessionRoute, bool) {
	var best proto.SessionRoute
	found := false
	for _, r := range routes {
		if !routeAvailable(r) {
			continue
		}
		if !found || routeBetter(r, best, hasPin, pin, hasLast, last) {
			best, found = r, true
		}
	}
	return best, found
}

// pinMatchesSingleRow reports whether a single-route session row (no Routes field) is currently served by pin.
func pinMatchesSingleRow(s *proto.Session, pin proto.SessionRouteRef) bool {
	switch pin.Kind {
	case proto.SessionRouteAppServer:
		return s.SourceKind == "codex_app_server" && s.SourceInstanceID == string(pin.ID) && s.Status != proto.StatusOffline
	case proto.SessionRouteRuntime:
		if s.SourceKind != proto.SourceRuntime || s.Status == proto.StatusOffline {
			return false
		}
		id := string(pin.ID)
		return id == s.SessionID || strings.HasSuffix(id, "/"+s.SessionID)
	case proto.SessionRouteTerminal:
		return s.Host != "" && strings.HasPrefix(string(pin.ID), s.Host+":") && s.Status != proto.StatusOffline
	default:
		return false
	}
}

// clearRouteLeasesLocked drops all soft leases when a machine's connection genuinely ends (keeping stored owner pins).
// Caller holds m.mu.
func (m *Machine) clearRouteLeasesLocked() {
	m.routeLeases.leases = nil
	m.sessionAliases = nil
	m.lanes.clearExternal()
}

// updateSessionAliasesLocked refreshes m.sessionAliases from the aliases reported on list. Zero allocations when no
// listed session carries aliases. Caller holds m.mu.
func (m *Machine) updateSessionAliasesLocked(list []proto.Session) {
	hasAliases := false
	for i := range list {
		if list[i].Hierarchy != nil && len(list[i].Hierarchy.Aliases) > 0 {
			hasAliases = true
			break
		}
	}
	if !hasAliases {
		m.sessionAliases = nil
		return
	}
	aliases := make(map[string]string)
	for i := range list {
		s := &list[i]
		if s.SessionID == "" || s.Hierarchy == nil || len(s.Hierarchy.Aliases) == 0 {
			continue
		}
		for _, a := range s.Hierarchy.Aliases {
			if a != "" && a != s.SessionID {
				aliases[a] = s.SessionID
			}
		}
	}
	if len(aliases) == 0 {
		m.sessionAliases = nil
		return
	}
	m.sessionAliases = aliases
}

func (m *Machine) canonicalSessionIDLocked(id string) string {
	if id == "" || len(m.sessionAliases) == 0 {
		return id
	}
	if c := m.sessionAliases[id]; c != "" {
		return c
	}
	return id
}

func (m *Machine) aliasesOfLocked(canonical string) []string {
	if canonical == "" || len(m.sessionAliases) == 0 {
		return nil
	}
	var out []string
	for alias, target := range m.sessionAliases {
		if target == canonical {
			out = append(out, alias)
		}
	}
	return out
}

func (m *Machine) routePinLocked(s *proto.Session) (proto.SessionRouteRef, bool) {
	if pin, ok := m.routeLeases.pins[s.SessionID]; ok {
		return pin, true
	}
	for _, alias := range s.Aliases() {
		if pin, ok := m.routeLeases.pins[alias]; ok {
			return pin, true
		}
	}
	return proto.SessionRouteRef{}, false
}

func routeAvailableOnSession(sessions []proto.Session, sid string, ref proto.SessionRouteRef) bool {
	for i := range sessions {
		if sessions[i].SessionID != sid {
			continue
		}
		for _, r := range sessions[i].Routes() {
			if r.Ref() == ref && routeAvailable(r) {
				return true
			}
		}
		return false
	}
	return false
}

func (m *Machine) canonicalSessionID(id string) string {
	if id == "" {
		return ""
	}
	m.mu.Lock()
	c := m.canonicalSessionIDLocked(id)
	m.mu.Unlock()
	return c
}

// reconcileRouteLeasesLocked updates soft leases from list and annotates multi-route rows (and unavailable-pin rows)
// in place. Returns whether any row in list was modified and any route fence notifications to send outside m.mu.
// Caller holds m.mu.
func (m *Machine) reconcileRouteLeasesLocked(list []proto.Session) (bool, []routeFenceNotice) {
	m.updateSessionAliasesLocked(list)
	if !nodeHas(m.info, nodeproto.SessionRouteLeases) {
		m.routeLeases.leases = nil
		return false, nil
	}
	// Fast path for single-route machines with no active leases, pins, or stale route_lease annotations: zero allocations.
	if len(m.routeLeases.leases) == 0 && len(m.routeLeases.pins) == 0 {
		hasWork := false
		for i := range list {
			if list[i].Hierarchy != nil && (len(list[i].Hierarchy.Routes) > 1 || list[i].Hierarchy.RouteLease != nil) {
				hasWork = true
				break
			}
		}
		if !hasWork {
			return false, nil
		}
	}

	fencing := nodeHas(m.info, nodeproto.SessionRouteFencing)
	now := m.routeClock()
	hold := m.routeSwitchHold()
	seen := make(map[string]bool, len(m.routeLeases.leases)+4)
	annotated := false
	var fences []routeFenceNotice

	for i := range list {
		s := &list[i]
		sid := s.SessionID
		routes := s.Routes()
		pin, hasPin := m.routePinLocked(s)

		if len(routes) <= 1 {
			if _, had := m.routeLeases.leases[sid]; had {
				delete(m.routeLeases.leases, sid)
				if fencing {
					fences = append(fences, routeFenceNotice{SessionID: sid, Epoch: m.d.routeEpochs.next()})
				}
			}
			if hasPin && !pinMatchesSingleRow(s, pin) {
				p := pin
				s.SetRouteLease(&proto.SessionRouteLease{
					Pinned:         &p,
					PinUnavailable: true,
				})
				annotated = true
			} else if s.RouteLease() != nil {
				s.SetRouteLease(nil)
				annotated = true
			}
			continue
		}

		seen[sid] = true
		last, hasLast := m.routeLeases.lastWrite[sid]
		best, hasBest := bestAvailableRoute(routes, hasPin, pin, hasLast, last)
		if !hasBest {
			if _, had := m.routeLeases.leases[sid]; had {
				delete(m.routeLeases.leases, sid)
				if fencing {
					fences = append(fences, routeFenceNotice{SessionID: sid, Epoch: m.d.routeEpochs.next()})
				}
			}
			if hasPin {
				p := pin
				s.SetRouteLease(&proto.SessionRouteLease{
					Pinned:         &p,
					PinUnavailable: true,
				})
				annotated = true
			} else if s.RouteLease() != nil {
				s.SetRouteLease(nil)
				annotated = true
			}
			continue
		}

		pinAvailable := false
		if hasPin {
			for _, r := range routes {
				if r.Ref() == pin && routeAvailable(r) {
					pinAvailable = true
					break
				}
			}
		}
		var pinnedPtr *proto.SessionRouteRef
		if hasPin {
			p := pin
			pinnedPtr = &p
		}

		cur, hadCur := m.routeLeases.leases[sid]
		var next routeLeaseEntry
		if !hadCur {
			next = routeLeaseEntry{
				holder:         best.Ref(),
				holderWasLive:  best.Live,
				epoch:          m.d.routeEpochs.next(),
				pinned:         pinnedPtr,
				pinUnavailable: hasPin && !pinAvailable,
			}
		} else {
			var curRoute proto.SessionRoute
			curFound := false
			for _, r := range routes {
				if r.Ref() == cur.holder {
					curRoute, curFound = r, true
					break
				}
			}
			curAvailable := curFound && routeAvailable(curRoute)
			curDowngraded := curAvailable && cur.holderWasLive && !curRoute.Live && best.Live && best.Ref() != cur.holder

			switch {
			case !curAvailable || curDowngraded:
				// Unavailable or downgraded holder is replaced at once with a fresh epoch.
				next = routeLeaseEntry{
					holder:         best.Ref(),
					holderWasLive:  best.Live,
					epoch:          m.d.routeEpochs.next(),
					pinned:         pinnedPtr,
					pinUnavailable: hasPin && !pinAvailable,
				}
			case best.Ref() == cur.holder:
				// Current holder remains best: preserve holder and epoch, clear any challenger.
				next = cur
				next.holderWasLive = curRoute.Live
				next.pinned = pinnedPtr
				next.pinUnavailable = hasPin && !pinAvailable
				next.challenger = proto.SessionRouteRef{}
				next.challengerAt = time.Time{}
			default:
				// Current holder is still available. Only a strictly higher priority tier challenges it,
				// and only after holding that advantage for routeSwitchHold.
				if routeTier(best, hasPin, pin) < routeTier(curRoute, hasPin, pin) {
					if cur.challenger != best.Ref() {
						next = cur
						next.holderWasLive = curRoute.Live
						next.pinned = pinnedPtr
						next.pinUnavailable = hasPin && !pinAvailable
						next.challenger = best.Ref()
						next.challengerAt = now
					} else if now.Sub(cur.challengerAt) >= hold {
						next = routeLeaseEntry{
							holder:         best.Ref(),
							holderWasLive:  best.Live,
							epoch:          m.d.routeEpochs.next(),
							pinned:         pinnedPtr,
							pinUnavailable: hasPin && !pinAvailable,
						}
					} else {
						next = cur
						next.holderWasLive = curRoute.Live
						next.pinned = pinnedPtr
						next.pinUnavailable = hasPin && !pinAvailable
					}
				} else {
					next = cur
					next.holderWasLive = curRoute.Live
					next.pinned = pinnedPtr
					next.pinUnavailable = hasPin && !pinAvailable
					next.challenger = proto.SessionRouteRef{}
					next.challengerAt = time.Time{}
				}
			}
		}

		if m.routeLeases.leases == nil {
			m.routeLeases.leases = map[string]routeLeaseEntry{}
		}
		m.routeLeases.leases[sid] = next
		if fencing && (!hadCur || next.epoch != cur.epoch) {
			holder := next.holder
			fences = append(fences, routeFenceNotice{SessionID: sid, Route: &holder, Epoch: next.epoch})
		}
		s.SetRouteLease(next.wire())
		applyLeasedAppServerWritability(s, next.holder)
		annotated = true
	}

	for sid := range m.routeLeases.leases {
		if !seen[sid] {
			delete(m.routeLeases.leases, sid)
			if fencing {
				fences = append(fences, routeFenceNotice{SessionID: sid, Epoch: m.d.routeEpochs.next()})
			}
		}
	}
	return annotated, fences
}

// applyLeasedAppServerWritability clears the node's multiple-app-server read-only blocker on rows backed by a
// manager-leased app-server route so clients see the session as writable through the leased instance (#12604).
func applyLeasedAppServerWritability(s *proto.Session, holder proto.SessionRouteRef) {
	if holder.Kind != proto.SessionRouteAppServer || s.IsCodexSubagent() {
		return
	}
	if s.ReadOnlyReason != codexMultipleAppServersReason {
		return
	}
	var caps proto.SessionCapabilities
	if s.Capabilities != nil {
		caps = *s.Capabilities
	}
	caps.Read = true
	caps.Send = true
	caps.Attach = true
	s.Capabilities = &caps
	s.ReadOnlyReason = ""
	s.SourceKind = "codex_app_server"
	s.SourceInstanceID = string(holder.ID)
}

func (m *Machine) hasRouteLeaseAnnotations() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.routeLeases.leases) > 0 || len(m.routeLeases.pins) > 0
}

// loadRoutePins loads persisted owner route pins for m from Store (outside m.mu).
func (m *Machine) loadRoutePins(ctx context.Context) {
	_ = m.loadRoutePinsErr(ctx)
}

func (m *Machine) loadRoutePinsErr(ctx context.Context) error {
	if m.d == nil || m.d.opts.Store == nil {
		return nil
	}
	m.mu.Lock()
	loaded := m.routeLeases.pinsLoaded
	m.mu.Unlock()
	if loaded {
		return nil
	}
	var saved map[string]proto.SessionRouteRef
	ok, err := m.d.opts.Store.Setting(db.Background(ctx), routePinsKey(m.cfg.ID), &saved)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if !m.routeLeases.pinsLoaded {
		m.routeLeases.pinsLoaded = true
		if ok && len(saved) > 0 {
			if m.routeLeases.pins == nil {
				m.routeLeases.pins = make(map[string]proto.SessionRouteRef, len(saved))
			}
			for sid, ref := range saved {
				if ref.Valid() {
					if _, exists := m.routeLeases.pins[sid]; !exists {
						m.routeLeases.pins[sid] = ref
					}
				}
			}
		}
	}
	m.mu.Unlock()
	return nil
}

// SetSessionRoutePin sets (or clears when route is nil) the owner's pinned route for a session on machineID (#12604).
// Only pins are persisted; leases stay soft state rebuilt from node lists. If the pinned route is currently available,
// the lease switches immediately and a refreshed sessions.changed event is forwarded.
func (d *Devices) SetSessionRoutePin(ctx context.Context, machineID, sessionID string, route *proto.SessionRouteRef) error {
	m := d.machineByID(machineID)
	if m == nil {
		return ErrNoMachine
	}
	if sessionID == "" {
		return fmt.Errorf("session_id is required")
	}
	if route != nil && !route.Valid() {
		return fmt.Errorf("route kind and id are required")
	}

	m.sessionsEventMu.Lock()
	defer m.sessionsEventMu.Unlock()

	if err := m.loadRoutePinsErr(ctx); err != nil {
		return err
	}

	m.mu.Lock()
	canonical := m.canonicalSessionIDLocked(sessionID)
	aliases := m.aliasesOfLocked(canonical)
	pinsCopy := make(map[string]proto.SessionRouteRef, len(m.routeLeases.pins)+1)
	for k, v := range m.routeLeases.pins {
		pinsCopy[k] = v
	}
	m.mu.Unlock()
	delete(pinsCopy, sessionID)
	for _, alias := range aliases {
		delete(pinsCopy, alias)
	}
	if route == nil {
		delete(pinsCopy, canonical)
	} else {
		pinsCopy[canonical] = *route
	}
	if d.opts.Store != nil {
		if err := d.opts.Store.PutSetting(ctx, routePinsKey(m.cfg.ID), pinsCopy); err != nil {
			return err
		}
	}

	m.mu.Lock()
	delete(m.routeLeases.pins, sessionID)
	for _, alias := range aliases {
		delete(m.routeLeases.pins, alias)
	}
	if route == nil {
		delete(m.routeLeases.pins, canonical)
	} else {
		if m.routeLeases.pins == nil {
			m.routeLeases.pins = map[string]proto.SessionRouteRef{}
		}
		m.routeLeases.pins[canonical] = *route
		// Explicit owner pin switches immediately only when the pinned route is already available on the session.
		if cur, ok := m.routeLeases.leases[canonical]; ok && cur.holder != *route && routeAvailableOnSession(m.sessions, canonical, *route) {
			delete(m.routeLeases.leases, canonical)
		}
	}
	// Re-reconcile current session list snapshot in place.
	updated := slices.Clone(m.sessions)
	changed, fences := m.reconcileRouteLeasesLocked(updated)
	if changed || len(updated) > 0 {
		m.sessions = updated
		if changed {
			m.recordDeltaLocked(SessionDelta{full: true})
		}
	}
	complete := m.currentConnectionListCompleteLocked(time.Now())
	m.mu.Unlock()
	d.bumpSessionsSeq()
	m.lanes.observeSessions(updated)
	m.sendRouteFences(fences)
	if changed {
		d.forward(m.cfg.ID, "sessions.changed", sessionEventPayload(updated, complete))
	}
	return nil
}

// SessionRouteLease returns the manager's current write lease for sessionID on machineID, if active (#12604).
func (d *Devices) SessionRouteLease(machineID, sessionID string) (*proto.SessionRouteLease, bool) {
	m := d.machineByID(machineID)
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	canonical := m.canonicalSessionIDLocked(sessionID)
	entry, ok := m.routeLeases.leases[canonical]
	if !ok {
		return nil, false
	}
	return entry.wire(), true
}

// SessionRouteLeases returns a snapshot of all active route leases on machineID (#12604).
func (d *Devices) SessionRouteLeases(machineID string) map[string]proto.SessionRouteLease {
	m := d.machineByID(machineID)
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.routeLeases.leases) == 0 {
		return nil
	}
	out := make(map[string]proto.SessionRouteLease, len(m.routeLeases.leases))
	for sid, entry := range m.routeLeases.leases {
		out[sid] = *entry.wire()
	}
	return out
}

func isSessionWriteMethod(method string) bool {
	switch method {
	case "session.send", proto.MethodSessionSendUnseen, "session.send_once", "session.a2a.send", "session.send.a2a_idle",
		"session.a2a.wake", "session.interrupt", "session.attach", "session.modes", "session.focus", "session.speed", "session.ultracode",
		"session.rewind", "codex.answer", "session.keys", "session.queue.edit", proto.MethodSessionQueueWithdraw, "session.queue.send_now",
		"session.rename", "session.close", nodeproto.MethodSessionClear, "session.archive", "session.archive_guarded", "session.unarchive",
		"session.retire", "session.retire_guarded", "session.stop", nodeproto.StopIfIdle:
		return true
	default:
		return devicewire.IsSessionStart(method)
	}
}

type routeWriteMeta struct {
	sessionID string
	route     proto.SessionRouteRef
	epoch     proto.SessionRouteEpoch
	fencing   bool
}

// hasRouteParamKeys reports whether params may contain a `route` or `route_epoch` key (including alternate case or
// JSON-escaped spellings) without allocating on ordinary single-route params.
func hasRouteParamKeys(params json.RawMessage) bool {
	if bytes.Contains(params, []byte(`"route"`)) || bytes.Contains(params, []byte(`"route_epoch"`)) {
		return true
	}
	// Check for uppercase/mixed-case "route" or backslash-escaped keys only when present.
	for i := 0; i < len(params); i++ {
		if params[i] == '\\' {
			return true
		}
		if params[i] == '"' && i+6 < len(params) {
			if (params[i+1] == 'r' || params[i+1] == 'R') &&
				(params[i+2] == 'o' || params[i+2] == 'O') &&
				(params[i+3] == 'u' || params[i+3] == 'U') &&
				(params[i+4] == 't' || params[i+4] == 'T') &&
				(params[i+5] == 'e' || params[i+5] == 'E') {
				return true
			}
		}
	}
	return false
}

// attachRouteLease injects the manager-chosen `route` (and `route_epoch` when the node announces
// session_route_fencing_v1) onto a session-scoped write (including resumed session starts and session.a2a.wake) when
// the canonical session holds an active lease, and strips any client-supplied `route` or `route_epoch`. Single-route
// machines with no active leases take a zero-allocation fast path.
func (m *Machine) attachRouteLease(method string, params json.RawMessage) (json.RawMessage, routeWriteMeta) {
	if !isSessionWriteMethod(method) {
		return params, routeWriteMeta{}
	}
	m.mu.Lock()
	supports := nodeHas(m.info, nodeproto.SessionRouteLeases)
	fencing := supports && nodeHas(m.info, nodeproto.SessionRouteFencing)
	hasLeases := len(m.routeLeases.leases) > 0
	m.mu.Unlock()

	if !supports || !hasLeases {
		if hasRouteParamKeys(params) {
			return stripRouteFields(params), routeWriteMeta{fencing: fencing}
		}
		return params, routeWriteMeta{fencing: fencing}
	}

	var idObj struct {
		SessionID       string `json:"session_id"`
		ResumeSessionID string `json:"resume_session_id"`
	}
	if json.Unmarshal(params, &idObj) != nil {
		if hasRouteParamKeys(params) {
			return stripRouteFields(params), routeWriteMeta{fencing: fencing}
		}
		return params, routeWriteMeta{fencing: fencing}
	}
	sid := idObj.SessionID
	if devicewire.IsSessionStart(method) {
		sid = idObj.ResumeSessionID
	}
	if sid == "" {
		if hasRouteParamKeys(params) {
			return stripRouteFields(params), routeWriteMeta{fencing: fencing}
		}
		return params, routeWriteMeta{fencing: fencing}
	}

	m.mu.Lock()
	canonical := m.canonicalSessionIDLocked(sid)
	entry, ok := m.routeLeases.leases[canonical]
	m.mu.Unlock()
	if !ok || !entry.holder.Valid() {
		if hasRouteParamKeys(params) {
			return stripRouteFields(params), routeWriteMeta{fencing: fencing}
		}
		return params, routeWriteMeta{fencing: fencing}
	}

	var obj map[string]any
	if json.Unmarshal(params, &obj) != nil || obj == nil {
		return params, routeWriteMeta{fencing: fencing}
	}
	deleteRouteKeys(obj)
	obj["route"] = entry.holder
	meta := routeWriteMeta{
		sessionID: canonical,
		route:     entry.holder,
		fencing:   fencing,
	}
	if fencing && entry.epoch != "" {
		obj["route_epoch"] = entry.epoch
		meta.epoch = entry.epoch
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return params, routeWriteMeta{fencing: fencing}
	}
	return raw, meta
}

func deleteRouteKeys(obj map[string]any) bool {
	removed := false
	for k := range obj {
		if strings.EqualFold(k, "route") || strings.EqualFold(k, "route_epoch") {
			delete(obj, k)
			removed = true
		}
	}
	return removed
}

func stripRouteFields(params json.RawMessage) json.RawMessage {
	var obj map[string]any
	if json.Unmarshal(params, &obj) != nil || obj == nil {
		return params
	}
	if !deleteRouteKeys(obj) {
		return params
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return params
	}
	return raw
}

// A plain string would let a later value overwrite an earlier one, or keep "none" across a trailing null.
// UnmarshalJSON runs for each occurrence of the field, including null and case variants.
type routeDelivery struct {
	seen  bool
	value string
}

func (d *routeDelivery) UnmarshalJSON(raw []byte) error {
	if d.seen {
		return errors.New("duplicate delivered field in stale route response")
	}
	d.seen = true
	return json.Unmarshal(raw, &d.value)
}

// isStaleRouteNotDelivered reports whether err is an explicit node refusal for a stale route epoch that guarantees
// nothing was delivered ("delivered": "none"). Unclear outcomes always return false so they are never retried (#12604).
func isStaleRouteNotDelivered(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeStaleRoute || len(re.Data) == 0 {
		return false
	}
	var data struct {
		Delivered routeDelivery `json:"delivered"`
	}
	return json.Unmarshal(re.Data, &data) == nil && data.Delivered.value == "none"
}

// callWithRouteFence runs invoke with the session's leased route and epoch attached. If the node explicitly refuses
// the write with stale_route and delivered:"none", and the manager's lease for the session has moved to a newer epoch
// (or cleared back to single-route), invoke is retried at most once on the current route. Writes with an unclear
// outcome are never retried (#12604).
func (m *Machine) callWithRouteFence(
	ctx context.Context,
	method string,
	baseParams json.RawMessage,
	invoke func(params json.RawMessage) error,
) (json.RawMessage, routeWriteMeta, error) {
	params, meta := m.attachRouteLease(method, baseParams)
	err := invoke(params)
	if err == nil || !meta.fencing || meta.epoch == "" || !isStaleRouteNotDelivered(err) || ctx.Err() != nil {
		return params, meta, err
	}
	retryParams, retryMeta := m.attachRouteLease(method, baseParams)
	if retryMeta.epoch == meta.epoch {
		return params, meta, err
	}
	err = invoke(retryParams)
	return retryParams, retryMeta, err
}

// recordRouteWriteSuccess remembers the route of the last successful Persona write for sessionID (Tier 4 preference).
func (m *Machine) recordRouteWriteSuccess(sessionID string, route proto.SessionRouteRef) {
	if sessionID == "" || !route.Valid() {
		return
	}
	m.mu.Lock()
	if m.routeLeases.lastWrite == nil {
		m.routeLeases.lastWrite = map[string]proto.SessionRouteRef{}
	}
	m.routeLeases.lastWrite[sessionID] = route
	m.mu.Unlock()
}

// enrichDoctorRouteLeases appends holder and epoch to the node's "session-routes" Doctor check items (#12604).
// Leaves responses without active leases or without a "session-routes" check untouched.
func (m *Machine) enrichDoctorRouteLeases(out json.RawMessage) json.RawMessage {
	if len(out) == 0 {
		return out
	}
	m.mu.Lock()
	if len(m.routeLeases.leases) == 0 {
		m.mu.Unlock()
		return out
	}
	leases := make(map[string]routeLeaseEntry, len(m.routeLeases.leases))
	for sid, entry := range m.routeLeases.leases {
		leases[sid] = entry
	}
	m.mu.Unlock()

	var doc map[string]any
	if json.Unmarshal(out, &doc) != nil {
		return out
	}
	rawChecks, ok := doc["checks"].([]any)
	if !ok || len(rawChecks) == 0 {
		return out
	}
	changed := false
	for _, rc := range rawChecks {
		check, ok := rc.(map[string]any)
		if !ok || check["name"] != "session-routes" {
			continue
		}
		rawItems, ok := check["items"].([]any)
		if !ok {
			continue
		}
		for i, ri := range rawItems {
			item, ok := ri.(string)
			if !ok {
				continue
			}
			sid, _, found := strings.Cut(item, ":")
			if !found {
				continue
			}
			entry, has := leases[sid]
			if !has {
				continue
			}
			suffix := fmt.Sprintf(" [holder=%s:%s epoch=%s]", entry.holder.Kind, entry.holder.ID, entry.epoch)
			if entry.pinUnavailable && entry.pinned != nil {
				suffix = fmt.Sprintf(" [holder=%s:%s epoch=%s pin_unavailable=%s:%s]", entry.holder.Kind, entry.holder.ID, entry.epoch, entry.pinned.Kind, entry.pinned.ID)
			}
			rawItems[i] = item + suffix
			changed = true
		}
	}
	if !changed {
		return out
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return out
	}
	return raw
}
