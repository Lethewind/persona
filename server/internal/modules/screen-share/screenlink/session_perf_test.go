package screenlink

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"sync"
	"testing"
	"time"
)

// perfLocal is a channel's local end (Screen Sharing, or the helper): each Read returns one fed read, or as much of
// it as fits.
type perfLocal struct {
	reads  chan perfRead
	closed chan struct{}
	once   sync.Once
	left   perfRead

	mu sync.Mutex
	up []byte // what the session wrote
}

type perfRead struct {
	b   []byte
	err error // comes with the last of b, and from then on
}

func newPerfLocal() *perfLocal {
	return &perfLocal{reads: make(chan perfRead), closed: make(chan struct{})}
}

func (l *perfLocal) Read(p []byte) (int, error) {
	if len(l.left.b) == 0 && l.left.err == nil {
		select {
		case l.left = <-l.reads:
		case <-l.closed:
			return 0, io.EOF
		}
	}
	n := copy(p, l.left.b)
	if l.left.b = l.left.b[n:]; len(l.left.b) == 0 {
		return n, l.left.err
	}
	return n, nil
}

func (l *perfLocal) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.up = append(l.up, p...)
	return len(p), nil
}

func (l *perfLocal) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

// feed has the next Read return b and err; it reports false once the session closed l.
func (l *perfLocal) feed(b []byte, err error) bool {
	select {
	case l.reads <- perfRead{b, err}:
		return true
	case <-l.closed:
		return false
	}
}

// perfLimits are the node's limits without the ones that act on time: a loaded machine must not end a test's routes.
func perfLimits(rfb, video int) Limits {
	l := DefaultLimits
	l.WindowRFB, l.WindowVideo = rfb, video
	l.StallAfter, l.Grace, l.VideoBacklog, l.AttachWait = time.Hour, time.Hour, time.Hour, time.Hour
	return l
}

// perfMessage is the next message off a route with its length prefix, exactly as the node wrote it.
func perfMessage(r io.Reader) ([]byte, error) {
	b := make([]byte, 4)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	b = append(b, make([]byte, binary.BigEndian.Uint32(b))...)
	_, err := io.ReadFull(r, b[4:])
	return b, err
}

// perfDataMessage is how nextLocked made the data message for buf[from:to] when each one had a buffer of its own.
func perfDataMessage(id byte, buf []byte, from, to int) []byte {
	return frame(TypeData, chanOffset(id, uint64(from)), buf[from:to])
}

func perfRandom(rng *rand.Rand, n int) []byte {
	b := make([]byte, n)
	rng.Read(b)
	return b
}

// perfReadSize is a small update half the time, else a full read or any size up to one.
func perfReadSize(rng *rand.Rand) int {
	switch rng.Intn(4) {
	case 0:
		return 32 << 10
	case 1:
		return 1 + rng.Intn(32<<10)
	}
	return 1 + rng.Intn(3000)
}

// perfOpen is a session with an RFB and a video channel, both relays past their first message.
func perfOpen(reg *Registry, pair string) (s *Session, rfb, video *perfLocal, relay, videoRelay io.ReadWriteCloser, err error) {
	rfb, video = newPerfLocal(), newPerfLocal()
	s, relay = reg.Open(pair, rfb)
	videoRelay, ok := s.Video(video)
	if !ok {
		return s, rfb, video, relay, nil, errors.New("no video channel")
	}
	for _, r := range []io.Reader{relay, videoRelay} {
		if _, err = perfMessage(r); err != nil {
			break
		}
	}
	return s, rfb, video, relay, videoRelay, err
}

// One read at a time, each received before the next is fed, so the messages are known to the byte: every read or
// video message goes out in pieces of dataChunk, pongs come between them, and a close follows the last byte.
func TestPerfMessagesAreByteForByteTheOldOnes(t *testing.T) {
	for _, id := range []byte{RFB, FirstVideo} {
		t.Run(fmt.Sprintf("channel=%d", id), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(id)))
			s, local, video, relay, videoRelay, err := perfOpen(NewRegistry(perfLimits(4<<20, 4<<20), nil), "pair-lockstep")
			if err != nil {
				t.Fatal(err)
			}
			defer s.End()
			sizes := []int{1, 2, 0, dataChunk - 1, dataChunk, dataChunk + 1, 32<<10 - 1, 32 << 10}
			if id != RFB {
				local, relay = video, videoRelay
				// Whole messages: a type alone, around the pieces' size, and larger than the usual window.
				sizes = []int{5, 6, dataChunk - 1, dataChunk, dataChunk + 1, 3*dataChunk + 7, 700 << 10}
			}
			for range 300 {
				sizes = append(sizes, max(5, perfReadSize(rng)))
			}
			expect := func(want []byte) {
				t.Helper()
				if got, err := perfMessage(relay); err != nil || !bytes.Equal(got, want) {
					t.Fatalf("got %d bytes %x... (%v), want %d bytes %x...", len(got), got[:min(14, len(got))], err, len(want), want[:14])
				}
			}
			send := func(m []byte) {
				t.Helper()
				if _, err := relay.Write(m); err != nil {
					t.Fatal(err)
				}
			}
			var stream []byte
			sent, acked := 0, 0
			for i, n := range sizes {
				b := perfRandom(rng, n)
				if id != RFB {
					binary.BigEndian.PutUint32(b, uint32(n-4))
				}
				var end error
				if i == len(sizes)-1 {
					end = io.EOF // together with the last bytes
				}
				if !local.feed(b, end) {
					t.Fatal("the session closed the channel")
				}
				stream = append(stream, b...)
				for sent < len(stream) {
					to := min(sent+dataChunk, len(stream))
					expect(perfDataMessage(id, stream, sent, to))
					sent = to
				}
				if rng.Intn(3) == 0 && end == nil {
					clock := perfRandom(rng, 8)
					send(frame(TypePing, clock))
					expect(frame(TypePong, clock, make([]byte, 8)))
				}
				if rng.Intn(3) > 0 || sent-acked > 1<<20 {
					acked += rng.Intn(sent - acked + 1) // often inside a message
					send(frame(TypeAck, chanOffset(id, uint64(acked))))
				}
			}
			expect(frame(TypeClose, chanOffset(id, uint64(len(stream)))))
		})
	}
}

// perfPhone receives one channel and checks each data message against the stream.
type perfPhone struct {
	id         byte
	want       []byte
	window     int
	got, acked int
	rng        *rand.Rand
	upAcked    int // how much of the phone's own bytes the node acknowledged
}

// step takes one message off route, and acknowledges at random: nothing, part, or all of what came.
func (p *perfPhone) step(route io.ReadWriter) error {
	m, err := perfMessage(route)
	if err != nil {
		return err
	}
	switch m[4] {
	case TypeData:
		to := p.got + len(m) - 14
		if to > len(p.want) || !bytes.Equal(m, perfDataMessage(p.id, p.want, p.got, to)) {
			return fmt.Errorf("channel %d: a wrong data message of %d bytes at %d", p.id, len(m), p.got)
		}
		p.got = to
		if p.got-p.acked > p.window/2 {
			return p.ack(route, p.got) // the window never fills for good
		}
		if p.rng.Intn(2) == 0 {
			return p.ack(route, p.acked+p.rng.Intn(p.got-p.acked+1))
		}
	case TypeAck:
		p.upAcked = int(binary.BigEndian.Uint64(m[6:]))
	case TypePong, TypeAttached, TypeResumed:
	default:
		return fmt.Errorf("channel %d: an unexpected message of type %d", p.id, m[4])
	}
	return nil
}

func (p *perfPhone) ack(route io.Writer, off int) error {
	p.acked = off
	_, err := route.Write(frame(TypeAck, chanOffset(p.id, uint64(off))))
	return err
}

// move takes the channel to a new relay while old's writer is in the middle of a data message, and reads the rest of
// that message only after the new relay has sent some: neither may touch the other's.
func (p *perfPhone) move(s *Session, old io.ReadWriteCloser) (io.ReadWriteCloser, error) {
	if err := p.ack(old, p.got); err != nil {
		return nil, err
	}
	held := make([]byte, 5)
	for {
		if _, err := io.ReadFull(old, held); err != nil {
			return nil, err
		}
		if held[4] == TypeData {
			break
		}
		if _, err := io.CopyN(io.Discard, old, int64(binary.BigEndian.Uint32(held))-1); err != nil {
			return nil, err
		}
	}
	from := p.got
	route, ok := s.Reattach(false)
	if !ok {
		return nil, errors.New("the session refused a relay")
	}
	for _, m := range [][]byte{frame(TypeAttach, attachBody(s.token)), frame(TypeUse, chanOffset(p.id, uint64(from)))} {
		if _, err := route.Write(m); err != nil {
			return nil, err
		}
	}
	for n := 0; n < 5 && p.got < len(p.want); n++ { // attached, resumed, then data
		if err := p.step(route); err != nil {
			return nil, err
		}
	}
	held = append(held, make([]byte, binary.BigEndian.Uint32(held)-1)...)
	if _, err := io.ReadFull(old, held[5:]); err != nil {
		return nil, err
	}
	if !bytes.Equal(held, perfDataMessage(p.id, p.want, from, from+len(held)-14)) {
		return nil, fmt.Errorf("the message held on the old relay at %d changed", from)
	}
	return route, old.Close()
}

// perfRunSession streams random bytes down both channels of one session at once: RFB moves between relays on the way,
// and video has the phone's own messages, and so acknowledgements, going the other way.
func perfRunSession(reg *Registry, pair string, seed int64) error {
	const window = 128 << 10 // small, so the backlog runs off its array's end many times
	rng := rand.New(rand.NewSource(seed))
	s, rfb, video, relay, videoRelay, err := perfOpen(reg, pair)
	defer s.End()
	if err != nil {
		return err
	}
	down := perfRandom(rng, 2<<20)
	var frames, up []byte
	var msgs [][]byte
	for len(frames) < 1<<20 {
		m := videoMessage(videoFrame, perfRandom(rng, rng.Intn(40<<10)))
		msgs = append(msgs, m)
		frames = append(frames, m...)
	}
	for range 40 {
		up = append(up, videoMessage(videoKeyframe, perfRandom(rng, rng.Intn(500)))...)
	}
	var sizes []int
	for n := 0; n < len(down); {
		size := min(perfReadSize(rng), len(down)-n)
		sizes, n = append(sizes, size), n+size
	}
	go func() {
		rest := down
		for _, n := range sizes {
			if !rfb.feed(rest[:n], nil) {
				return
			}
			rest = rest[n:]
		}
	}()
	go func() {
		for _, m := range msgs {
			if !video.feed(m, nil) {
				return
			}
		}
	}()

	videoDone := make(chan error, 1)
	videoPhone := &perfPhone{id: FirstVideo, want: frames, window: window, rng: rand.New(rand.NewSource(seed + 1000))}
	go func() {
		videoDone <- func() error {
			for sent := 0; videoPhone.got < len(frames) || videoPhone.upAcked < len(up); {
				if n := min(videoPhone.rng.Intn(400), len(up)-sent); n > 0 {
					if _, err := videoRelay.Write(perfDataMessage(FirstVideo, up, sent, sent+n)); err != nil {
						return err
					}
					sent += n
				} else if err := videoPhone.step(videoRelay); err != nil {
					return err
				}
			}
			return nil
		}()
	}()

	p := &perfPhone{id: RFB, want: down, window: window, rng: rng}
	for p.got < len(down) && err == nil {
		switch rng.Intn(12) {
		case 0:
			relay, err = p.move(s, relay)
		case 1:
			_, err = relay.Write(frame(TypePing, make([]byte, 8)))
		default:
			err = p.step(relay)
		}
	}
	if err != nil {
		s.End() // the video side stops too
		<-videoDone
		return err
	}
	if err := <-videoDone; err != nil {
		return err
	}
	video.mu.Lock()
	defer video.mu.Unlock()
	if !bytes.Equal(video.up, up) {
		return errors.New("the phone's own messages changed on the way")
	}
	return nil
}

// Several live screens at once on one registry, as on a node, each with its readers, writers and moves running
// together.
func TestPerfRandomStreamsArriveUnchanged(t *testing.T) {
	reg := NewRegistry(perfLimits(128<<10, 128<<10), nil)
	errs := make(chan error)
	const sessions = 4
	for i := range sessions {
		go func() { errs <- perfRunSession(reg, fmt.Sprintf("pair-%d", i), int64(i+1)) }()
	}
	for range sessions {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

// A UDP flow sends slices of the backlog outside the lock. Hold some past their acknowledgement, while the backlog
// slides on and moves to new arrays: their bytes stay, and -race sees any write to them.
func TestPerfAFlowsJobsKeepTheirBytes(t *testing.T) {
	const window = 64 << 10
	rng := rand.New(rand.NewSource(5))
	local := newPerfLocal()
	flow := &transport{flow: &udpFlow{}, acks: map[byte]uint64{}}
	ch := &channel{id: FirstVideo, local: local, active: flow, window: window}
	s := &Session{video: FirstVideo, chans: map[byte]*channel{FirstVideo: ch}, now: time.Now, logf: func(string, ...any) {}}
	s.cond = sync.NewCond(&s.mu)

	var stream []byte
	var msgs [][]byte
	for len(stream) < 4<<20 {
		m := videoMessage(videoFrame, perfRandom(rng, rng.Intn(8<<10)))
		msgs = append(msgs, m)
		stream = append(stream, m...)
	}
	acks := make(chan int, len(msgs))
	var running sync.WaitGroup
	running.Go(func() { s.readLocal(ch) })
	running.Go(func() {
		for _, m := range msgs {
			if !local.feed(m, nil) {
				return
			}
		}
	})
	running.Go(func() {
		for off := range acks {
			s.udpMessage(flow, flow.flow, udpAck, chanOffset(FirstVideo, uint64(off)))
		}
	})
	defer func() {
		close(acks)
		s.mu.Lock()
		ch.finished = true
		s.cond.Broadcast()
		s.mu.Unlock()
		_ = local.Close()
		running.Wait()
	}()

	var held []udpJob
	for sent, acked := 0, 0; sent < len(stream); {
		s.mu.Lock()
		job, ok := s.nextUDPLocked(flow)
		for !ok {
			s.cond.Wait()
			job, ok = s.nextUDPLocked(flow)
		}
		s.mu.Unlock()
		if !job.resent { // a tail probe repeats a message
			sent = int(job.off) + len(job.msg)
		}
		if rng.Intn(3) == 0 || sent-acked > window/2 {
			acked = sent
			acks <- acked
		}
		if held = append(held, job); len(held) > 40 || sent == len(stream) {
			for _, j := range held {
				if len(j.msg) == 0 || !bytes.Equal(j.msg, stream[j.off:int(j.off)+len(j.msg)]) {
					t.Fatalf("a held message of %d bytes at %d changed", len(j.msg), j.off)
				}
			}
			held = held[:0]
		}
	}
}

// perfArrays follows the array under a channel's backlog. A backlog only slides forward along its array, so room that
// went up is a new array, that large.
type perfArrays struct {
	room, array, peak int
	arrays            int // how many there were
	sum, samples      int
}

func (a *perfArrays) sample(s *Session, id byte) {
	s.mu.Lock()
	room := cap(s.chans[id].buf)
	s.mu.Unlock()
	if room > a.room {
		a.array = room
		a.arrays++
	}
	a.room = room
	a.peak = max(a.peak, a.array)
	a.sum += a.array
	a.samples++
}

// perfReceive reads total bytes of channel id off route and acknowledges every data message as the phone does, hold
// bytes late: that much is on its way at any time.
func perfReceive(s *Session, route io.ReadWriter, id byte, total, hold int) (a perfArrays, err error) {
	r := newReader(route)
	for got := 0; got < total; {
		typ, body, err := r.next()
		if err != nil {
			return a, err
		}
		if typ != TypeData {
			continue
		}
		_, off, data, err := readChanOffset(body)
		if err != nil {
			return a, err
		}
		got = int(off) + len(data)
		a.sample(s, id)
		if got > hold {
			if _, err := route.Write(frame(TypeAck, chanOffset(id, uint64(got-hold)))); err != nil {
				return a, err
			}
		}
	}
	return a, nil
}

// The node's memory is bounded by the window: with it full all the time and reads of any size, a backlog's array is at
// most twice the window and the read that went over it, and it moves to a new array only when it reaches the end of the
// last one.
func TestPerfTheBacklogsArrayIsBoundedByTheWindow(t *testing.T) {
	const window, total = 1 << 20, 24 << 20
	rng := rand.New(rand.NewSource(6))
	local := newPerfLocal()
	s, relay := NewRegistry(perfLimits(window, window), nil).Open("pair-full", local)
	defer s.End()
	go func() {
		chunk := make([]byte, 32<<10)
		for fed := 0; fed < total; {
			n := min(1+rng.Intn(len(chunk)), total-fed)
			if !local.feed(chunk[:n], nil) {
				return
			}
			fed += n
		}
	}()
	a, err := perfReceive(s, relay, RFB, total, window-dataChunk)
	if err != nil {
		t.Fatal(err)
	}
	if most := 2*window + 64<<10; a.peak < window || a.peak > most {
		t.Fatalf("the backlog's array reached %d bytes, want %d to %d", a.peak, window, most)
	}
	if most := 6 * total / window; a.arrays > most {
		t.Fatalf("the backlog moved to a new array %d times, want at most %d", a.arrays, most)
	}
}

// perfBench sends b.N times opBytes in reads (or video messages) of read, with about window bytes unacknowledged.
func perfBench(b *testing.B, id byte, read []byte, opBytes, window int) {
	limits := perfLimits(window, window)
	s, rfb, video, relay, videoRelay, err := perfOpen(NewRegistry(limits, nil), "pair-bench")
	defer s.End()
	if err != nil {
		b.Fatal(err)
	}
	local, route := rfb, relay
	if id != RFB {
		local, route = video, videoRelay
	}
	total := b.N * opBytes
	b.SetBytes(int64(opBytes))
	b.ReportAllocs()
	b.ResetTimer()
	go func() {
		for fed := 0; fed < total; fed += len(read) {
			if !local.feed(read, nil) {
				return
			}
		}
	}()
	// Room for a few messages under the window, or the node could never read on.
	a, err := perfReceive(s, route, id, total, max(0, window-4*dataChunk))
	b.StopTimer()
	if err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(a.peak)/(1<<20), "MiB-peak-array")
	b.ReportMetric(float64(a.sum)/float64(a.samples)/(1<<20), "MiB-mean-array")
}

// One op is 1 MiB of Screen Sharing's bytes, from its Read to the phone. A read is at most readLocal's 32 KiB; 2 KiB
// is a small screen update. In flight: one read (the phone keeps up), 512 KiB (100 Mbit/s with 40 ms of round trip),
// and the whole default window (a link slower than the screen).
func BenchmarkPerfRFB(b *testing.B) {
	for _, c := range []struct {
		name         string
		read, window int
	}{
		{"read=2K/inflight=read", 2 << 10, 1},
		{"read=32K/inflight=read", 32 << 10, 1},
		{"read=2K/inflight=512K", 2 << 10, 512 << 10},
		{"read=32K/inflight=512K", 32 << 10, 512 << 10},
		{"read=32K/inflight=4M", 32 << 10, DefaultLimits.WindowRFB},
	} {
		b.Run(c.name, func(b *testing.B) { perfBench(b, RFB, make([]byte, c.read), 1<<20, c.window) })
	}
}

// One op is one 25 KB frame (12 Mbit/s at 60 frames a second), with one frame in flight or eight (130 ms).
func BenchmarkPerfVideo(b *testing.B) {
	msg := videoFrameMsg(1, false, 25000-18)
	for _, frames := range []int{1, 8} {
		window := 1
		if frames > 1 {
			window = frames * len(msg)
		}
		b.Run(fmt.Sprintf("inflight=%d", frames), func(b *testing.B) { perfBench(b, FirstVideo, msg, len(msg), window) })
	}
}
