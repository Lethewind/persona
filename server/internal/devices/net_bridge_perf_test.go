package devices

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/streams"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// parsedHubEventBlocked and parsedNetStreamEvent are hubEventBlocked and Machine.onNetStreamEvent as they were when they
// parsed every stream.* frame, word for word: what the present ones must still answer and queue.
func parsedHubEventBlocked(event string, params json.RawMessage) bool {
	if strings.HasPrefix(event, "net.") {
		return true
	}
	if !strings.HasPrefix(event, "stream.") {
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

func (m *Machine) parsedNetStreamEvent(event string, params json.RawMessage) bool {
	if !strings.HasPrefix(event, "stream.") {
		return false
	}
	var head struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(params, &head) != nil || !strings.HasPrefix(head.ID, nodeproto.NetStreamPrefix) {
		return false
	}
	streamID := nodeproto.NetStreamID(head.ID)
	var fields map[string]json.RawMessage
	if json.Unmarshal(params, &fields) != nil {
		return true
	}

	var dataLen int64
	if event == streams.EventData {
		dataLen = base64JSONByteLen(fields["data"])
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
	fields["id"] = idJSON
	rewritten, err := json.Marshal(fields)
	if err == nil {
		other.queueNote(event, rewritten)
	}
	if endPayload != nil {
		go m.d.netEndAudit(*endPayload)
	}
	return true
}

// netPair is one tunnel between two machines. Their note queues keep what is queued: no writer takes it away.
type netPair struct {
	from, to *Machine
	tun      *netTunnel
}

const (
	pairFromID = nodeproto.NetInitiatorPrefix + "abc-1"
	pairToID   = nodeproto.NetTargetPrefix + "tok-1"
)

func newNetPair(tb testing.TB) *netPair {
	tb.Helper()
	d := New(Options{Hub: &fakeHost{}, Store: newMemStore()})
	d.net.token = "tok"
	p := &netPair{
		from: newMachine(d, MachineConfig{ID: "a", Name: "Alpha"}),
		to:   newMachine(d, MachineConfig{ID: "b", Name: "Beta"}),
	}
	for _, m := range []*Machine{p.from, p.to} {
		m.notes.writing, m.bulkNotes.writing = true, true
	}
	p.open(tb)
	return p
}

func (p *netPair) open(tb testing.TB) {
	tb.Helper()
	b := &p.from.d.net
	b.seq = 0 // the target's stream is pairToID every time
	tun, code, msg := b.register(p.from, p.to, pairFromID, 22, nodeproto.NetViaForward, time.Unix(1, 0))
	if tun == nil {
		tb.Fatal(code, msg)
	}
	p.tun = tun
}

type netHandler func(m *Machine, event string, params json.RawMessage) bool

// deliver hands frame to m by handle and tells all that came of it. The frame's buffer is cleared before the queued notes
// are read: one that points into it shows.
func (p *netPair) deliver(tb testing.TB, m *Machine, handle netHandler, event, frame string) string {
	tb.Helper()
	params := []byte(frame)
	taken := handle(m, event, params)
	if string(params) != frame {
		tb.Fatalf("%s %q: the frame was changed to %q", event, frame, params)
	}
	clear(params)
	var out strings.Builder
	fmt.Fprintf(&out, "taken=%v out=%d in=%d", taken, p.tun.bytesOut.Swap(0), p.tun.bytesIn.Swap(0))
	for _, m := range []*Machine{p.from, p.to} {
		for _, n := range []*nodeNotes{&m.notes, &m.bulkNotes} {
			for _, e := range n.q {
				fmt.Fprintf(&out, " %s:%s%s", m.cfg.ID, e.event, e.params)
			}
			n.drop(&m.noteBytes)
		}
		fmt.Fprintf(&out, " left=%d", m.noteBytes.Load())
	}
	if p.tun.ended {
		fmt.Fprintf(&out, " ended=%s/%s/%s", p.tun.endState, p.tun.endCode, p.tun.endErr)
		p.open(tb)
	}
	return out.String()
}

// handPickedNetFrames are frames at the edges of what can be read without a parser: other spellings of the same JSON,
// members json matches, repeats or ignores, characters it escapes or refuses, and frames cut short.
func handPickedNetFrames() []string {
	ids := []string{
		pairFromID, pairToID, "net-nother-9", "net-", "NET-nabc-1", "p0a1b2c-7", "", `n\u0065t-nabc-1`, `net-n\u0061bc-1`,
		`net-nabc-1\n`, "net-nabc-1\n", "net-nabc-1<", "net-n\xff", "net-n\u00e9",
	}
	datas := []string{
		`"QUJD"`, `"QUI="`, `"QQ=="`, `"QUJ"`, `"A"`, `"=="`, `""`, `"a b"`, `null`, `7`, `{"x":1}`, `["a","b"]`,
		`"a<b"`, `"a>b"`, `"a&b"`, `"a\"b"`, `"a\nb"`, `"\u0041QUJ"`, "\"a\x1fb\"", "\"a\x7fb\"", "\"a\xffb\"", "\"a\u00e9b\"",
		"\"a\u2028b\"", `"net-nabc-1"`, `"QUJD`, `QUJD"`, `"QUJD","data":"QQ=="`, `"QUJD","id":"net-nabc-1"`,
		`"QUJD","ID":"p1"`, `"QUJD","n":3`, `"QUJD","abort":true,"error":"x"`,
	}
	forms := []string{
		`{"id":"$id","data":$data}`, `{"data":$data,"id":"$id"}`, `{"id":"$id","x":"y","data":$data}`, `{"id":"$id"}`,
		`{"id":"$id","n":5}`, `{"ID":"$id","data":$data}`, `{"id":"$id","Data":$data}`, `{"id": "$id", "data": $data}`,
		` {"id":"$id","data":$data}`, `{"id":"$id","data":$data} `, `{"id":"$id","data":$data`, `{"id":"$id","data":$data}}`,
		`{"id":7,"data":$data}`, `{"\u0069d":"$id","data":$data}`,
	}
	frames := []string{
		"", "null", "[]", "{", "{}", `"net-nabc-1"`, `["net-nabc-1"]`, `{"id":"net-nabc-1"`, `{"id":"net-nabc-1","data":"QU`,
		`{"id":"net-nabc-1","data":"}`, `{"x":{"id":"net-nabc-1"},"id":"p1"}`, `{"id":"p1","data":"QUJD"} {"id":"net-nabc-1"}`,
		`{"id":"net-nabc-1","data":"QUJD"} {"id":"p1","data":"QQ=="}`,
	}
	for _, form := range forms {
		for _, id := range ids {
			for _, data := range datas {
				frames = append(frames, strings.NewReplacer("$id", id, "$data", data).Replace(form))
			}
		}
	}
	slices.Sort(frames)
	return slices.Compact(frames)
}

// randomNetFrame is a frame as streams.Mux writes it with up to three bytes changed, dropped or put in, or an object of
// random members.
func randomNetFrame(rnd *rand.Rand) string {
	pick := func(from ...string) string { return from[rnd.IntN(len(from))] }
	id := pick(pairFromID, pairToID, "net-nother-9", "p0a1b2c-7")
	if rnd.IntN(3) == 0 {
		var members []string
		for range rnd.IntN(5) {
			members = append(members, pick(`"id"`, `"id"`, `"ID"`, `"i\u0064"`, `"data"`, `"data"`, `"Data"`, `"x"`)+pick(":", ":", ": ")+
				pick(`"`+id+`"`, `"`+id+`"`, `"\u006eet-nabc-1"`, `"QUJD"`, `"QQ=="`, `"a<b"`, `7`, `null`, `{"id":"net-nabc-1"}`))
		}
		return "{" + strings.Join(members, pick(",", ",", " , ")) + "}"
	}
	frame := netData(id, make([]byte, rnd.IntN(9)))
	for range rnd.IntN(4) {
		at, c := rnd.IntN(len(frame)), byte(rnd.IntN(256))
		if rnd.IntN(2) == 0 {
			c = pick(`"`, `\`, `{`, `}`, `,`, `:`, `<`, `-`, "=", " ")[0]
		}
		switch rnd.IntN(3) {
		case 0:
			frame[at] = c
		case 1:
			frame = slices.Delete(frame, at, at+1)
		default:
			frame = slices.Insert(frame, at, c)
		}
	}
	return string(frame)
}

// netData is a stream.data frame as streams.Mux writes it.
func netData(id string, data []byte) []byte {
	b, _ := json.Marshal(struct {
		ID   string `json:"id"`
		Data []byte `json:"data"`
	}{id, data})
	return b
}

func TestNetStreamFramesAsParsed(t *testing.T) {
	was, is := newNetPair(t), newNetPair(t)
	if got, want := is.deliver(t, is.from, (*Machine).onNetStreamEvent, streams.EventData, `{"id":"net-nabc-1","data":"QUI="}`),
		`taken=true out=2 in=0 left=0 b:stream.data{"data":"QUI=","id":"net-mtok-1"} left=0`; got != want {
		t.Fatalf("a relayed frame: got %s, want %s", got, want)
	}
	check := func(event, frame string) {
		t.Helper()
		if got, want := hubEventBlocked(event, []byte(frame)), parsedHubEventBlocked(event, []byte(frame)); got != want {
			t.Errorf("hubEventBlocked(%s, %q) = %v, want %v", event, frame, got, want)
		}
		for _, m := range [][2]*Machine{{is.from, was.from}, {is.to, was.to}} {
			got := is.deliver(t, m[0], (*Machine).onNetStreamEvent, event, frame)
			if want := was.deliver(t, m[1], (*Machine).parsedNetStreamEvent, event, frame); got != want {
				t.Errorf("[%s] %s %q:\n got %s\nwant %s", m[0].cfg.ID, event, frame, got, want)
			}
		}
	}
	for _, frame := range handPickedNetFrames() {
		check(streams.EventData, frame)
		check(streams.EventClose, frame)
	}
	events := []string{
		streams.EventData, streams.EventData, streams.EventAck, streams.EventEOF, streams.EventClose,
		"stream.other", "session.items", nodeproto.MethodNetExposed,
	}
	rnd := rand.New(rand.NewPCG(17, 29))
	for range 20000 {
		check(events[rnd.IntN(len(events))], randomNetFrame(rnd))
	}
	// The asking computer names its own stream: what json escapes in that id is escaped in the relayed frame.
	for _, p := range []*netPair{was, is} {
		b := &p.from.d.net
		b.removeLocked(p.tun)
		p.tun, _, _ = b.register(p.from, p.to, pairFromID+`<"`, 22, nodeproto.NetViaForward, time.Unix(1, 0))
	}
	check(streams.EventData, string(netData(string(is.tun.toID), []byte("ABC"))))
}

// Three connected machines with a tunnel between each two: every machine's read loop relays both of its tunnels from one
// buffer it reuses, while the hub's bus sends each node a forwarded port's bytes and forged tunnel frames, and the notes'
// writers empty the queues. Every stream arrives whole and in order, and nothing forged does.
func TestNetStreamFramesFromManyConnections(t *testing.T) {
	const frames = 48
	nodes := map[string]*netFakeNode{}
	var cfgs []MachineConfig
	for _, id := range []string{"a", "b", "c"} {
		nodes[id] = newNetFakeNode(id, 22)
		cfgs = append(cfgs, MachineConfig{ID: id, Name: id, Kind: "ssh"})
	}
	h := newNetTestHarness(t, cfgs, nodes)

	type netEnd struct {
		machine, id     string // where the bytes come from
		toMachine, toID string
	}
	ends := map[string][]netEnd{}
	var tunnels []*netTunnel
	for i, cfg := range cfgs {
		from, to := cfg.ID, cfgs[(i+1)%len(cfgs)].ID
		tun, code, msg := h.d.net.register(h.d.cfgMachine(from), h.d.cfgMachine(to),
			nodeproto.NetInitiatorPrefix+"perf-1", 22, nodeproto.NetViaForward, time.Now())
		if tun == nil {
			t.Fatal(code, msg)
		}
		tunnels = append(tunnels, tun)
		ends[from] = append(ends[from], netEnd{from, string(tun.fromID), to, string(tun.toID)})
		ends[to] = append(ends[to], netEnd{to, string(tun.toID), from, string(tun.fromID)})
	}
	// Every eighth frame is a whole chunk of streams.Mux, the others are short.
	payload := func(machine, id string, n int) []byte {
		size := 1 + n*37
		if n%8 == 7 {
			size = 32 << 10
		}
		return bytes.Repeat(fmt.Appendf(nil, "%s %s %d.", machine, id, n), size)[:size]
	}
	const portID = "p0a1b2c-7"

	var wg sync.WaitGroup
	for _, cfg := range cfgs {
		m := h.d.cfgMachine(cfg.ID)
		wg.Go(func() {
			buf := make([]byte, 0, 64<<10)
			for n := range frames {
				for _, e := range ends[cfg.ID] {
					buf = append(buf[:0], netData(e.id, payload(e.machine, e.id, n))...)
					if !m.onNetStreamEvent(streams.EventData, buf) {
						t.Errorf("[%s] frame %d of %s was not the bridge's", cfg.ID, n, e.id)
					}
				}
				buf = append(buf[:0], netData(portID, payload(cfg.ID, portID, n))...)
				if m.onNetStreamEvent(streams.EventData, buf) {
					t.Errorf("[%s] frame %d of a forwarded port was taken for a tunnel's", cfg.ID, n)
				}
			}
			for _, e := range ends[cfg.ID] {
				buf = append(buf[:0], `{"id":"`+e.id+`"}`...)
				m.onNetStreamEvent(streams.EventEOF, buf)
			}
		})
	}
	wg.Go(func() {
		notify := func(machine, event string, params []byte) {
			h.d.Notify(devicewire.NodeEvent{MachineID: machine, Event: event, Params: params})
		}
		for n := range frames {
			for _, cfg := range cfgs {
				notify(cfg.ID, streams.EventData, netData(portID, payload(cfg.ID, portID, n)))
				for _, e := range ends[cfg.ID] {
					notify(cfg.ID, streams.EventData, netData(e.id, []byte("forged")))
				}
			}
		}
		for _, cfg := range cfgs {
			notify(cfg.ID, streams.EventEOF, []byte(`{"id":"`+portID+`"}`))
		}
	})
	wg.Wait()

	arrived := func(machine, id, fromMachine, fromID string) {
		t.Helper()
		nodes[machine].waitEvent(t, streams.EventEOF, id)
		n := 0
		for _, ev := range nodes[machine].allEvents() {
			if ev.event != streams.EventData || ev.id != id {
				continue
			}
			if n == frames || !bytes.Equal(ev.data, payload(fromMachine, fromID, n)) {
				t.Fatalf("[%s] %s: data %d is %d bytes, %.40q", machine, id, n, len(ev.data), ev.data)
			}
			n++
		}
		if n != frames {
			t.Fatalf("[%s] %s: %d data frames arrived, want %d", machine, id, n, frames)
		}
	}
	var sent int64
	for n := range frames {
		sent += int64(len(payload("a", portID, n)))
	}
	for _, cfg := range cfgs {
		arrived(cfg.ID, portID, cfg.ID, portID)
		for _, e := range ends[cfg.ID] {
			arrived(e.toMachine, e.toID, e.machine, e.id)
		}
	}
	for _, tun := range tunnels {
		if out, in := tun.bytesOut.Load(), tun.bytesIn.Load(); out != sent || in != sent {
			t.Errorf("tunnel %s to %s: %d bytes out and %d in, want %d each", tun.fromMachine, tun.toMachine, out, in, sent)
		}
	}
}

// BenchmarkNetStreamFrame is what one stream.* frame costs the manager: relayed from a tunnel's one computer to the other
// (tunnel), let through from a node to the hub (port), let through from the hub to a node (hub). The sizes are bytes
// before base64: a line of terminal output, a page of a file, and the most streams.Mux puts in a frame.
func BenchmarkNetStreamFrame(b *testing.B) {
	const portID = "p0a1b2c3d4e5f-12" // as the hub names them: a kind, a token, a dash, a number
	pair := newNetPair(b)
	run := func(name, event string, frame func(id string) []byte) {
		b.Run("tunnel/"+name, func(b *testing.B) {
			params := frame(pairFromID)
			b.ReportAllocs()
			for b.Loop() {
				if !pair.from.onNetStreamEvent(event, params) {
					b.Fatal("not relayed")
				}
				for _, n := range []*nodeNotes{&pair.to.notes, &pair.to.bulkNotes} {
					n.q, n.bytes = n.q[:0], 0
				}
				pair.to.noteBytes.Store(0)
			}
		})
		b.Run("port/"+name, func(b *testing.B) {
			params := frame(portID)
			b.ReportAllocs()
			for b.Loop() {
				if pair.from.onNetStreamEvent(event, params) {
					b.Fatal("taken")
				}
			}
		})
		b.Run("hub/"+name, func(b *testing.B) {
			params := frame(portID)
			b.ReportAllocs()
			for b.Loop() {
				if hubEventBlocked(event, params) {
					b.Fatal("blocked")
				}
			}
		})
	}
	rnd := rand.New(rand.NewPCG(1, 2)) // random bytes: base64 of a pattern would flatter the branch predictor
	for _, size := range []int{64, 4 << 10, 32 << 10} {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(rnd.Uint32())
		}
		run(fmt.Sprintf("data-%d", size), streams.EventData, func(id string) []byte { return netData(id, data) })
	}
	run("ack", streams.EventAck, func(id string) []byte { return []byte(`{"id":"` + id + `","n":32768}`) })
}
