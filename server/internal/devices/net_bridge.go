package devices

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// errReservedNetMethod is returned when a generic relay (Devices.Call / Devices.CallNode) tries to invoke a net.*
// method directly on a node, bypassing tunnel policy and audit.
var errReservedNetMethod = &rpc.Error{
	Code:    "forbidden",
	Message: "only the manager's tunnel bridge may call net.* on a node",
}

// hubEventBlocked reports whether a hub-relayed devices.notify event targets the manager's reserved net.* methods or
// net-* tunnel streams and must be dropped before reaching any node queue.
func hubEventBlocked(event string, params json.RawMessage) bool {
	if strings.HasPrefix(event, "net.") {
		return true
	}
	if !strings.HasPrefix(event, "stream.") || !mayNameNetStream(params) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false
		}
		key, _ := keyTok.(string)
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return false
		}
		if strings.EqualFold(key, "id") {
			var id string
			if json.Unmarshal(val, &id) == nil && strings.HasPrefix(id, nodeproto.NetStreamPrefix) {
				return true
			}
		}
	}
	return false
}

// mayNameNetStream is false when no string in params can decode to one starting with nodeproto.NetStreamPrefix: the
// prefix is nowhere in it and nothing is escaped. That settles a forwarded port's bytes without parsing them. It looks at
// what ends in the prefix's dash, which base64 has none of; bytes.Contains is several times slower on such a frame.
func mayNameNetStream(params []byte) bool {
	for part := range bytes.SplitAfterSeq(params, []byte("-")) {
		if bytes.HasSuffix(part, []byte(nodeproto.NetStreamPrefix)) {
			return true
		}
	}
	return bytes.IndexByte(params, '\\') >= 0
}

// In-memory bridge for tunnels between computers (#18406, docs/protocol/protocol.md "Tunnels between computers (net.*)"):
// each live tunnel pairs an initiator stream (net-n…) with a target stream (net-m…) on two machines connected to this
// manager. Stream events whose id starts with nodeproto.NetStreamPrefix are intercepted at the top of Machine.onEvent,
// rewritten with the peer's stream id and queued via Machine.queueNote, so data/EOF/close stay in order, acks go on the
// control queue, the hub sees none of it, and nothing blocks the connection's read loop.

// netFlushWait bounds how long startMachines / fleetRegroup waits for a replaced or removed machine's bulk note queue
// to flush abort stream.close frames before closing its connection.
var netFlushWait = 250 * time.Millisecond

type netBridge struct {
	mu         sync.Mutex
	token      string // 6 random bytes hex, generated once per manager process
	seq        uint64
	tunnels    map[nodeproto.NetTunnelID]*netTunnel
	byEnd      map[netEndKey]*netTunnel
	perMachine map[*Machine]int
}

type netEndKey struct {
	machine *Machine
	id      nodeproto.NetStreamID
}

type netTunnel struct {
	id          nodeproto.NetTunnelID
	from        *Machine
	to          *Machine
	fromMachine string
	toMachine   string
	fromID      nodeproto.NetStreamID
	toID        nodeproto.NetStreamID
	port        int
	via         nodeproto.NetVia
	startedAt   time.Time

	bytesOut atomic.Int64 // initiator -> target
	bytesIn  atomic.Int64 // target -> initiator

	// Guarded by d.net.mu:
	accepted      bool // net.accept returned a valid NetStreamVersion
	ended         bool // retired from d.net
	cutDuringDial bool // policy/offline cut occurred before net.accept finished
	auditOpen     bool // AddNetTunnelAudit(open) finished
	auditEnded    bool // EndNetTunnelAudit was dispatched
	endAt         time.Time
	endState      nodeproto.NetState
	endCode       nodeproto.NetCode
	endErr        string
}

type netAuditEnd struct {
	id          nodeproto.NetTunnelID
	fromMachine string
	toMachine   string
	port        int
	via         nodeproto.NetVia
	startedAt   time.Time
	endAt       time.Time
	bytesOut    int64
	bytesIn     int64
	state       nodeproto.NetState
	code        nodeproto.NetCode
	errMsg      string
}

// initLocked prepares b's maps and process token; b.mu is held.
func (b *netBridge) initLocked() {
	if b.token == "" {
		b.token = randomHex(6)
	}
	if b.tunnels == nil {
		b.tunnels = map[nodeproto.NetTunnelID]*netTunnel{}
		b.byEnd = map[netEndKey]*netTunnel{}
		b.perMachine = map[*Machine]int{}
	}
}

// register reserves capacity, assigns a tunnel id and target stream id, and registers the tunnel before net.accept goes
// out so early bytes from the target (such as an SSH banner) are relayed immediately.
func (b *netBridge) register(from, to *Machine, fromID nodeproto.NetStreamID, port int, via nodeproto.NetVia, now time.Time) (*netTunnel, nodeproto.NetCode, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	if b.byEnd[netEndKey{machine: from, id: fromID}] != nil {
		return nil, nodeproto.NetCodeBadRequest, "Tunnel stream id is already in use."
	}
	if len(b.tunnels) >= nodeproto.NetMaxTunnels {
		return nil, nodeproto.NetCodeLimit, "This manager already has the maximum number of live tunnels."
	}
	if b.perMachine[from] >= nodeproto.NetMaxTunnelsPerComputer {
		return nil, nodeproto.NetCodeLimit, from.name() + " already has the maximum number of live tunnels."
	}
	if b.perMachine[to] >= nodeproto.NetMaxTunnelsPerComputer {
		return nil, nodeproto.NetCodeLimit, to.name() + " already has the maximum number of live tunnels."
	}
	b.seq++
	toID := nodeproto.NetStreamID(nodeproto.NetTargetPrefix + b.token + "-" + strconv.FormatUint(b.seq, 10))
	tun := &netTunnel{
		id:          nodeproto.NetTunnelID(randomHex(12)),
		from:        from,
		to:          to,
		fromMachine: from.cfg.ID,
		toMachine:   to.cfg.ID,
		fromID:      fromID,
		toID:        toID,
		port:        port,
		via:         via,
		startedAt:   now,
	}
	b.tunnels[tun.id] = tun
	b.byEnd[netEndKey{machine: from, id: fromID}] = tun
	b.byEnd[netEndKey{machine: to, id: toID}] = tun
	b.perMachine[from]++
	b.perMachine[to]++
	return tun, "", ""
}

// removeLocked removes tun from b's live tables and decrements per-machine counts; b.mu is held.
func (b *netBridge) removeLocked(tun *netTunnel) {
	if _, ok := b.tunnels[tun.id]; !ok {
		return
	}
	delete(b.tunnels, tun.id)
	delete(b.byEnd, netEndKey{machine: tun.from, id: tun.fromID})
	delete(b.byEnd, netEndKey{machine: tun.to, id: tun.toID})
	for _, m := range []*Machine{tun.from, tun.to} {
		if n := b.perMachine[m] - 1; n <= 0 {
			delete(b.perMachine, m)
		} else {
			b.perMachine[m] = n
		}
	}
}

// snapshot returns all currently live tunnels without holding b.mu.
func (b *netBridge) snapshot() []*netTunnel {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.tunnels) == 0 {
		return nil
	}
	out := make([]*netTunnel, 0, len(b.tunnels))
	for _, tun := range b.tunnels {
		out = append(out, tun)
	}
	return out
}

// endSnapshotLocked builds the immutable audit payload for a finished tunnel; b.mu is held.
func (tun *netTunnel) endSnapshotLocked() netAuditEnd {
	return netAuditEnd{
		id:          tun.id,
		fromMachine: tun.fromMachine,
		toMachine:   tun.toMachine,
		port:        tun.port,
		via:         tun.via,
		startedAt:   tun.startedAt,
		endAt:       tun.endAt,
		bytesOut:    tun.bytesOut.Load(),
		bytesIn:     tun.bytesIn.Load(),
		state:       tun.endState,
		code:        tun.endCode,
		errMsg:      tun.endErr,
	}
}

// netCloseParams encodes an aborting stream.close event for id with error errMsg.
func netCloseParams(id nodeproto.NetStreamID, errMsg string) json.RawMessage {
	b, _ := json.Marshal(struct {
		ID    nodeproto.NetStreamID `json:"id"`
		Abort bool                  `json:"abort"`
		Error string                `json:"error,omitempty"`
	}{ID: id, Abort: true, Error: errMsg})
	return b
}

// base64JSONByteLen returns the decoded byte length of a JSON string holding standard (or unpadded) base64, without
// decoding it. Invalid or empty values return 0.
func base64JSONByteLen(raw json.RawMessage) int64 {
	raw = bytes.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return 0
	}
	s := raw[1 : len(raw)-1]
	n := len(s)
	if n == 0 {
		return 0
	}
	if n%4 == 0 {
		pad := 0
		if s[n-1] == '=' {
			pad++
			if n >= 2 && s[n-2] == '=' {
				pad++
			}
		}
		if decoded := (n/4)*3 - pad; decoded > 0 {
			return int64(decoded)
		}
		return 0
	}
	if n%4 == 1 {
		return 0
	}
	return int64((n/4)*3 + (n%4*3)/4)
}

// netDataFrame splits a tunnel's data frame spelled as streams.Mux sends it, {"id":"net-...","data":"..."}, into its id
// and its data with the quotes. ok means json reads both as they stand and writes the data back unchanged.
func netDataFrame(params []byte) (id, data []byte, ok bool) {
	const head, tail = `{"id":"`, `"}`
	if !bytes.HasPrefix(params, []byte(head+nodeproto.NetStreamPrefix)) || !bytes.HasSuffix(params, []byte(tail)) {
		return nil, nil, false
	}
	id, text, ok := bytes.Cut(params[len(head):len(params)-len(tail)], []byte(`","data":"`))
	data = params[len(params)-len(tail)-len(text)-1 : len(params)-1]
	return id, data, ok && plainJSON(id) && plainJSON(text)
}

// jsonEscaped are the printable ASCII characters json.Marshal escapes.
var jsonEscaped = [utf8.RuneSelf]bool{'"': true, '\\': true, '<': true, '>': true, '&': true}

// plainJSON reports whether b, inside a JSON string, stands for itself.
func plainJSON(b []byte) bool {
	for _, c := range b {
		if c < ' ' || c >= utf8.RuneSelf || jsonEscaped[c] {
			return false
		}
	}
	return true
}

// onNetStreamEvent handles stream.* events whose id starts with nodeproto.NetStreamPrefix. It runs on the node
// connection's read loop and never blocks. Returning true means the event belongs to the tunnel bridge and must not be
// seen by hub stream tracking or forwarded to the hub.
func (m *Machine) onNetStreamEvent(event string, params json.RawMessage) bool {
	if !strings.HasPrefix(event, "stream.") || !mayNameNetStream(params) {
		return false
	}
	id, data, plain := netDataFrame(params)
	streamID := nodeproto.NetStreamID(id)
	var fields map[string]json.RawMessage
	if !plain {
		var head struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(params, &head) != nil || !strings.HasPrefix(head.ID, nodeproto.NetStreamPrefix) {
			return false
		}
		streamID = nodeproto.NetStreamID(head.ID)
		if json.Unmarshal(params, &fields) != nil {
			return true
		}
		data = fields["data"]
	}

	var dataLen int64
	if event == streams.EventData {
		dataLen = base64JSONByteLen(data)
	}
	var closeState nodeproto.NetState
	var closeCode nodeproto.NetCode
	var closeErr string
	if event == streams.EventClose {
		var cl struct {
			Abort bool   `json:"abort"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(params, &cl)
		if !cl.Abort && cl.Error == "" {
			closeState = nodeproto.NetStateDone
		} else {
			closeState = nodeproto.NetStateFailed
			closeCode = nodeproto.NetCodeFailed
			closeErr = textfmt.Clip(strings.TrimSpace(cl.Error), 500)
			if closeErr == "" {
				closeErr = "tunnel stream aborted"
			}
		}
	}

	b := &m.d.net
	b.mu.Lock()
	tun := b.byEnd[netEndKey{machine: m, id: streamID}]
	if tun == nil {
		b.mu.Unlock()
		if event == streams.EventData || event == streams.EventEOF {
			m.queueNote(streams.EventClose, netCloseParams(streamID, "no such tunnel"))
		}
		return true
	}
	isFrom := tun.from == m && tun.fromID == streamID
	other, otherID := tun.to, tun.toID
	if !isFrom {
		other, otherID = tun.from, tun.fromID
	}
	var endPayload *netAuditEnd
	switch event {
	case streams.EventData:
		if dataLen > 0 {
			if isFrom {
				tun.bytesOut.Add(dataLen)
			} else {
				tun.bytesIn.Add(dataLen)
			}
		}
	case streams.EventAck, streams.EventEOF:
	case streams.EventClose:
		b.removeLocked(tun)
		if !tun.ended {
			tun.ended = true
			tun.endAt = time.Now().UTC()
			tun.endState = closeState
			tun.endCode = closeCode
			tun.endErr = closeErr
			if tun.auditOpen && !tun.auditEnded {
				tun.auditEnded = true
				p := tun.endSnapshotLocked()
				endPayload = &p
			}
		}
	default:
		b.mu.Unlock()
		return true
	}
	b.mu.Unlock()

	idJSON, _ := json.Marshal(otherID)
	if plain { // the bytes json.Marshal writes for the map: its members by name
		other.queueNote(event, slices.Concat([]byte(`{"data":`), data, []byte(`,"id":`), idJSON, []byte(`}`)))
	} else {
		fields["id"] = idJSON
		if rewritten, err := json.Marshal(fields); err == nil {
			other.queueNote(event, rewritten)
		}
	}
	if endPayload != nil {
		go m.d.netEndAudit(*endPayload)
	}
	return true
}

// netCutTunnel aborts tun on both ends with code, retires it and schedules its cut audit row. It returns whether tun
// was still live and cut by this call.
func (d *Devices) netCutTunnel(tun *netTunnel, code nodeproto.NetCode) bool {
	b := &d.net
	var endPayload *netAuditEnd
	b.mu.Lock()
	if tun.ended {
		b.mu.Unlock()
		return false
	}
	b.removeLocked(tun)
	tun.ended = true
	tun.endAt = time.Now().UTC()
	tun.endState = nodeproto.NetStateCut
	tun.endCode = code
	tun.endErr = netCutMessage(code)
	if !tun.accepted {
		tun.cutDuringDial = true
	}
	if tun.auditOpen && !tun.auditEnded {
		tun.auditEnded = true
		p := tun.endSnapshotLocked()
		endPayload = &p
	}
	from, to, fromID, toID := tun.from, tun.to, tun.fromID, tun.toID
	b.mu.Unlock()

	from.queueNote(streams.EventClose, netCloseParams(fromID, string(code)))
	to.queueNote(streams.EventClose, netCloseParams(toID, string(code)))
	if endPayload != nil {
		go d.netEndAudit(*endPayload)
	}
	return true
}

// netCutUnexposed cuts every live tunnel targeting m whose port is not in ports.
func (d *Devices) netCutUnexposed(m *Machine, ports []int) {
	for _, tun := range d.net.snapshot() {
		if tun.to == m && !slices.Contains(ports, tun.port) {
			d.netCutTunnel(tun, nodeproto.NetCodeNotExposed)
		}
	}
}

// netCutMachine cuts every live tunnel whose initiator or target is m with code.
func (d *Devices) netCutMachine(m *Machine, code nodeproto.NetCode) {
	_ = d.netCutMachinePeers(m, code)
}

// netCutMachinePeers cuts every live tunnel involving m with code and returns the distinct peer machines
// on the other end of each cut tunnel (so callers can flush healthy peers without waiting on a revoked/blackholed m).
func (d *Devices) netCutMachinePeers(m *Machine, code nodeproto.NetCode) []*Machine {
	var peers []*Machine
	seen := map[*Machine]bool{}
	for _, tun := range d.net.snapshot() {
		if tun.from == m || tun.to == m {
			if d.netCutTunnel(tun, code) {
				other := tun.to
				if other == m {
					other = tun.from
				}
				if other != nil && other != m && !seen[other] {
					seen[other] = true
					peers = append(peers, other)
				}
			}
		}
	}
	return peers
}

// netCutAll cuts every live tunnel on this manager with code.
func (d *Devices) netCutAll(code nodeproto.NetCode) {
	for _, tun := range d.net.snapshot() {
		d.netCutTunnel(tun, code)
	}
}

// netOnDetach runs when m's node connection ends: forget its exposed ports and cut its live tunnels.
func (m *Machine) netOnDetach() {
	code := nodeproto.NetCodeOffline
	switch {
	case m.d.stopping.Load():
		code = nodeproto.NetCutManagerRestart
	case m.d.isMachineRevoked(m):
		code = nodeproto.NetCutCredentialRevoked
	case m.stopped() && m.d.machineByID(m.cfg.ID) == nil:
		code = nodeproto.NetCutRemoved
	}
	m.d.netCutMachine(m, code)
}

// netCutBeforeStop runs in startMachines and fleetRegroup right before gone/replaced machines have their connections
// stopped. It determines the reason against the already-installed new configuration (pending, removed, or else the
// connection simply going: offline; a computer's trust label is no reason, #18462), sends abort stream.close to both
// ends, and waits briefly for the dying machines' bulk note queues to flush so both ends receive the abort frame before
// their transport closes.
func (d *Devices) netCutBeforeStop(gone, replaced []*Machine) {
	if len(gone) == 0 && len(replaced) == 0 {
		return
	}
	tunnels := d.net.snapshot()
	if len(tunnels) == 0 {
		return
	}
	goneSet := make(map[*Machine]bool, len(gone))
	for _, m := range gone {
		goneSet[m] = true
	}
	replacedSet := make(map[*Machine]bool, len(replaced))
	for _, m := range replaced {
		replacedSet[m] = true
	}
	pending, pendingErr := d.PendingMachineIDs(context.Background())
	flush := map[*Machine]bool{}
	for _, tun := range tunnels {
		fromDying := goneSet[tun.from] || replacedSet[tun.from]
		toDying := goneSet[tun.to] || replacedSet[tun.to]
		if !fromDying && !toDying {
			continue
		}
		var code nodeproto.NetCode
		switch {
		case pendingErr != nil || d.netIsPending(tun.from, pending) || d.netIsPending(tun.to, pending):
			code = nodeproto.NetCodePending
		case goneSet[tun.from] || goneSet[tun.to]:
			code = nodeproto.NetCutRemoved
		default:
			code = nodeproto.NetCodeOffline
		}
		if d.netCutTunnel(tun, code) {
			if fromDying {
				flush[tun.from] = true
			}
			if toDying {
				flush[tun.to] = true
			}
		}
	}
	for m := range flush {
		m.waitBulkNotes(netFlushWait)
	}
}

// netRecheckConfig re-evaluates every live tunnel against the current hub configuration (pending / pending unknown, or
// removed) and cuts any tunnel that is no longer allowed. A computer's trust label is not looked at (#18462).
func (d *Devices) netRecheckConfig() {
	tunnels := d.net.snapshot()
	if len(tunnels) == 0 {
		return
	}
	pending, pendingErr := d.PendingMachineIDs(context.Background())
	for _, tun := range tunnels {
		switch {
		case pendingErr != nil || d.netIsPending(tun.from, pending) || d.netIsPending(tun.to, pending):
			d.netCutTunnel(tun, nodeproto.NetCodePending)
		case d.machineByID(tun.from.cfg.ID) == nil || d.machineByID(tun.to.cfg.ID) == nil:
			d.netCutTunnel(tun, nodeproto.NetCutRemoved)
		}
	}
}

// netCredentialRevoked cuts every live tunnel involving a computer whose live Persona Link authenticated with tokenID.
func (d *Devices) netCredentialRevoked(tokenID string) {
	if tokenID == "" {
		return
	}
	tunnels := d.net.snapshot()
	if len(tunnels) == 0 {
		return
	}
	revoked := map[*Machine]bool{}
	for _, l := range d.links.list() {
		if l.tokenID != tokenID {
			continue
		}
		revoked[l.m] = true
		if owner := d.machineByID(l.m.cfg.ID); owner != nil {
			revoked[owner] = true
		}
	}
	hasRevokedLink := func(m *Machine) bool {
		if revoked[m] {
			return true
		}
		if l := m.currentLink(); l != nil && l.tokenID == tokenID {
			return true
		}
		for _, p := range d.pathsOf(m) {
			if p.src != nil {
				if l := p.src.currentLink(); l != nil && l.tokenID == tokenID {
					return true
				}
			}
		}
		return false
	}
	flush := map[*Machine]bool{}
	for _, tun := range tunnels {
		fromRev := hasRevokedLink(tun.from)
		toRev := hasRevokedLink(tun.to)
		if fromRev || toRev {
			if d.netCutTunnel(tun, nodeproto.NetCutCredentialRevoked) {
				if fromRev {
					flush[tun.from] = true
				}
				if toRev {
					flush[tun.to] = true
				}
			}
		}
	}
	for m := range flush {
		m.waitBulkNotes(netFlushWait)
	}
}
