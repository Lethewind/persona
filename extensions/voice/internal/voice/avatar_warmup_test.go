package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4"
	"google.golang.org/protobuf/proto"
)

// publishedPacket records one PublishDataPacket call with its decoded SDK options.
type publishedPacket struct {
	pkt      *livekit.DataPacket
	reliable bool
	dest     []string
	optTopic string
}

// readPublishOptions executes lksdk.DataPublishOption closures against a fresh options struct so tests verify the
// actual Reliable, DestinationIdentities and Topic flags passed to LocalParticipant.PublishDataPacket.
func readPublishOptions(opts []lksdk.DataPublishOption) (reliable bool, dest []string, topic string) {
	if len(opts) == 0 {
		return false, nil, ""
	}
	optType := reflect.TypeOf(opts[0]).In(0).Elem()
	v := reflect.New(optType)
	for _, opt := range opts {
		reflect.ValueOf(opt).Call([]reflect.Value{v})
	}
	elem := v.Elem()
	if rel, _ := elem.FieldByName("Reliable").Interface().(*bool); rel != nil {
		reliable = *rel
	}
	if d, _ := elem.FieldByName("DestinationIdentities").Interface().([]string); d != nil {
		dest = slices.Clone(d)
	}
	topic, _ = elem.FieldByName("Topic").Interface().(string)
	return reliable, dest, topic
}

// warmupPublisher is a fake dataPublisher that records packets and can block a chosen send until released or closed.
// When disconnected is nil, it matches the real LiveKit Go SDK's RTCEngine.publishDataPacket, which ignores dc.Send
// errors and keeps returning nil even after Room.Disconnect.
type warmupPublisher struct {
	mu           sync.Mutex
	pkts         []publishedPacket
	attempts     atomic.Int32
	blockAt      int // 1-based send to hold; 0 disables blocking
	entered      chan struct{}
	enteredOnce  sync.Once
	release      chan struct{}
	releaseOnce  sync.Once
	releaseErr   error
	disconnected <-chan struct{}
}

func newWarmupPublisher(blockAt int, disconnected <-chan struct{}) *warmupPublisher {
	return &warmupPublisher{
		blockAt:      blockAt,
		entered:      make(chan struct{}),
		release:      make(chan struct{}),
		disconnected: disconnected,
	}
}

func (p *warmupPublisher) unblock() {
	p.releaseOnce.Do(func() { close(p.release) })
}

func (p *warmupPublisher) PublishDataPacket(pck lksdk.DataPacket, opts ...lksdk.DataPublishOption) error {
	n := int(p.attempts.Add(1))
	if p.blockAt > 0 && n == p.blockAt {
		p.enteredOnce.Do(func() { close(p.entered) })
		select {
		case <-p.release:
			if p.releaseErr != nil {
				return p.releaseErr
			}
		case <-p.disconnected:
			return errors.New("room closed")
		}
	} else if p.disconnected != nil {
		select {
		case <-p.disconnected:
			return errors.New("room closed")
		default:
		}
	}
	reliable, dest, optTopic := readPublishOptions(opts)
	cloned := proto.Clone(pck.ToProto()).(*livekit.DataPacket)
	p.mu.Lock()
	p.pkts = append(p.pkts, publishedPacket{pkt: cloned, reliable: reliable, dest: dest, optTopic: optTopic})
	p.mu.Unlock()
	return nil
}

func (p *warmupPublisher) packets() []publishedPacket {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.pkts)
}

// fakeLKRoom replaces *lksdk.Room in dialLiveKitAvatar tests.
type fakeLKRoom struct {
	link         *lkLink
	pub          *warmupPublisher
	rpc          *fakeRPC
	joinFn       func(ctx context.Context, url, token string) error
	disconnected chan struct{} // non-nil only in fail-on-disconnect mode
	discOnce     sync.Once
	disconnects  atomic.Int32
}

// newFakeLKRoom matches the real LiveKit Go SDK: Room.Disconnect neither fires OnDisconnected nor fails
// PublishDataPacket (the SDK ignores dc.Send errors and returns nil).
func newFakeLKRoom(l *lkLink, blockAt int, joinFn func(context.Context, string, string) error) *fakeLKRoom {
	return &fakeLKRoom{
		link:   l,
		pub:    newWarmupPublisher(blockAt, nil),
		rpc:    &fakeRPC{params: make(chan lksdk.PerformRpcParams, 4), answer: make(chan error, 4)},
		joinFn: joinFn,
	}
}

// newFakeLKRoomFailOnDisconnect makes disconnect abort a blocked or subsequent PublishDataPacket with an error, to test
// silent exit when a publish fails because the room closed.
func newFakeLKRoomFailOnDisconnect(l *lkLink, blockAt int, joinFn func(context.Context, string, string) error) *fakeLKRoom {
	disc := make(chan struct{})
	return &fakeLKRoom{
		link:         l,
		pub:          newWarmupPublisher(blockAt, disc),
		rpc:          &fakeRPC{params: make(chan lksdk.PerformRpcParams, 4), answer: make(chan error, 4)},
		joinFn:       joinFn,
		disconnected: disc,
	}
}

func (r *fakeLKRoom) join(ctx context.Context, url, token string) error {
	if r.joinFn != nil {
		return r.joinFn(ctx, url, token)
	}
	return nil
}

func (r *fakeLKRoom) publisher() dataPublisher            { return r.pub }
func (r *fakeLKRoom) caller() rpcCaller                   { return r.rpc }
func (r *fakeLKRoom) requestKeyframe(string, webrtc.SSRC) {}

func (r *fakeLKRoom) disconnect() {
	r.disconnects.Add(1)
	if r.disconnected != nil {
		r.discOnce.Do(func() { close(r.disconnected) })
	}
}

// fakeRemoteParticipant constructs an *lksdk.RemoteParticipant whose Identity() returns identity, so tests can invoke
// RoomCallback.OnParticipantDisconnected directly.
func fakeRemoteParticipant(t *testing.T, identity string) *lksdk.RemoteParticipant {
	t.Helper()
	rp := &lksdk.RemoteParticipant{}
	v := reflect.ValueOf(rp).Elem().FieldByName("identity")
	if !v.IsValid() || v.Kind() != reflect.String {
		t.Fatalf("lksdk.RemoteParticipant has no string field identity")
	}
	reflect.NewAt(v.Type(), v.Addr().UnsafePointer()).Elem().SetString(identity)
	if got := rp.Identity(); got != identity {
		t.Fatalf("fakeRemoteParticipant identity = %q, want %q", got, identity)
	}
	return rp
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// notifyCloseBody signals when genericDialect.start closes its response body right before returning nil.
type notifyCloseBody struct {
	*strings.Reader
	onClose func()
	once    sync.Once
}

func (b *notifyCloseBody) Close() error {
	b.once.Do(b.onClose)
	return nil
}

func setDialectHTTPWithCloseHook(t *testing.T, onStartReturned func()) string {
	t.Helper()
	setVar(t, &avatarHTTP, &http.Client{
		Timeout: avatarCreateMost,
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPost {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       &notifyCloseBody{Reader: strings.NewReader(`{"session_id":"sess-1"}`), onClose: onStartReturned},
					Request:    req,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusNoContent,
				Header:     http.Header{},
				Body:       http.NoBody,
				Request:    req,
			}, nil
		}),
	})
	return "https://avatar.example.com/launch"
}

func startFakeDialectServer(t *testing.T, onStart func(w http.ResponseWriter, r *http.Request)) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /launch", func(w http.ResponseWriter, r *http.Request) {
		if onStart != nil {
			onStart(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"session_id": "sess-1"})
	})
	mux.HandleFunc("DELETE /launch/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/launch"
}

func testAvatarEndpoint(launchURL string) AvatarEndpoint {
	return AvatarEndpoint{
		url:       launchURL,
		dialect:   AvatarDialectGeneric,
		roomURL:   "wss://rooms.example.com",
		apiKey:    "lk-key",
		apiSecret: "lk-secret",
		maxSide:   720,
		fps:       25,
	}
}

func waitClosed(t *testing.T, within time.Duration, what string, ch <-chan struct{}) {
	t.Helper()
	waitForWithin(t, within, what, func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	})
}

func waitWarmupDone(t *testing.T, l *lkLink) {
	t.Helper()
	ch := l.warmupFinished()
	if ch == nil {
		t.Fatal("warm-up goroutine was not started")
	}
	waitClosed(t, 5*time.Second, "warm-up goroutine to exit", ch)
}

// dialWarmupBounded runs dialLiveKitAvatar on a goroutine and fails within 2 s if the dial blocks (for instance, if
// warm-up were run inline). If it times out, unblock is invoked so the blocked dial exits cleanly before teardown.
func dialWarmupBounded(t *testing.T, ctx context.Context, ep AvatarEndpoint, rate int, ev avatarEvents, logf func(string, ...any), unblock func()) (avatarLink, error) {
	t.Helper()
	type dialRes struct {
		link avatarLink
		err  error
	}
	resCh := make(chan dialRes, 1)
	go func() {
		link, err := dialLiveKitAvatar(ctx, ep, rate, ev, logf)
		resCh <- dialRes{link: link, err: err}
	}()
	var got dialRes
	returned := false
	defer func() {
		if returned {
			return
		}
		if unblock != nil {
			unblock()
		}
		select {
		case r := <-resCh:
			if r.link != nil {
				r.link.close()
			}
		case <-time.After(2 * time.Second):
		}
	}()
	waitForWithin(t, 2*time.Second, "dialLiveKitAvatar to return without waiting for warm-up", func() bool {
		select {
		case got = <-resCh:
			returned = true
			return true
		default:
			return false
		}
	})
	return got.link, got.err
}

// Post-join warm-up starts only once both the room join and the dialect's start have returned, survives the dial
// context's cancel, sends avatarWarmupBytes as reliable UserPackets of at most 15 000 bytes on persona.warmup
// (never lk.*) to the avatar identity only, and leaves reply streaming unchanged.
func TestAvatarWarmupPackets(t *testing.T) {
	startEntered := make(chan struct{})
	releaseStart := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseStart) }) }
	joinDone := make(chan struct{})
	var roomPtr atomic.Pointer[fakeLKRoom]

	setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
	setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
		r := newFakeLKRoom(l, 0, func(context.Context, string, string) error {
			close(joinDone)
			return nil
		})
		roomPtr.Store(r)
		return r
	})
	launchURL := startFakeDialectServer(t, func(w http.ResponseWriter, r *http.Request) {
		close(startEntered)
		select {
		case <-releaseStart:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"session_id": "sess-1"})
	})

	type dialRes struct {
		link avatarLink
		err  error
	}
	dialCtx, dialCancel := context.WithCancel(context.Background())
	defer dialCancel()
	resCh := make(chan dialRes, 1)
	go func() {
		link, err := dialLiveKitAvatar(dialCtx, testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf)
		resCh <- dialRes{link, err}
	}()

	var res dialRes
	dialReturned := false
	defer func() {
		release()
		if !dialReturned {
			select {
			case r := <-resCh:
				if r.link != nil {
					r.link.close()
				}
			case <-time.After(2 * time.Second):
			}
		}
	}()

	// Both join and dialect start are running; join has returned while dialect start is still held.
	waitClosed(t, 2*time.Second, "room join to finish", joinDone)
	waitClosed(t, 2*time.Second, "dialect start to begin", startEntered)
	room := roomPtr.Load()
	if room == nil {
		t.Fatal("newLKRoom was not called")
	}
	if room.link.warmupFinished() != nil || room.pub.attempts.Load() != 0 {
		t.Fatalf("warm-up started before dialect start returned (started=%v, attempts=%d)",
			room.link.warmupFinished() != nil, room.pub.attempts.Load())
	}
	release()

	waitForWithin(t, 2*time.Second, "dialLiveKitAvatar to return", func() bool {
		select {
		case res = <-resCh:
			dialReturned = true
			return true
		default:
			return false
		}
	})
	// Cancel the dial context immediately, as avatarBeginLocked and TestAvatarRealSessionE2E do.
	dialCancel()
	if res.err != nil {
		t.Fatalf("dialLiveKitAvatar: %v", res.err)
	}
	l := res.link.(*lkLink)
	defer l.close()

	waitWarmupDone(t, l)

	pkts := room.pub.packets()
	wantPackets := (avatarWarmupBytes + avatarWarmupChunk - 1) / avatarWarmupChunk
	if len(pkts) != wantPackets {
		t.Fatalf("sent %d warm-up packets, want %d", len(pkts), wantPackets)
	}
	total := 0
	for i, p := range pkts {
		if !p.reliable {
			t.Fatalf("packet %d was not reliable", i)
		}
		if !slices.Equal(p.dest, []string{l.avatar}) {
			t.Fatalf("packet %d destination %v, want [%s]", i, p.dest, l.avatar)
		}
		u := p.pkt.GetUser()
		if u == nil {
			t.Fatalf("packet %d is %T, want UserPacket", i, p.pkt.Value)
		}
		topic := u.GetTopic()
		if p.optTopic != "" {
			topic = p.optTopic
		}
		if topic != avatarWarmupTopic || strings.HasPrefix(topic, "lk.") {
			t.Fatalf("packet %d topic %q, want %q (not lk.*)", i, topic, avatarWarmupTopic)
		}
		n := len(u.GetPayload())
		if n == 0 || n > avatarWarmupChunk {
			t.Fatalf("packet %d size %d, want 1..%d", i, n, avatarWarmupChunk)
		}
		total += n
	}
	if total != avatarWarmupBytes {
		t.Fatalf("sent %d warm-up bytes, want %d", total, avatarWarmupBytes)
	}

	// Reply streaming still sends lk.audio_stream header, chunk, trailer to the exact same avatar identity.
	beforeStream := len(pkts)
	st, err := l.openStream(24000)
	if err != nil {
		t.Fatalf("openStream: %v", err)
	}
	if err := st.write(taggedPCM(480, 9)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := st.close(); err != nil {
		t.Fatalf("close stream: %v", err)
	}
	streamPkts := room.pub.packets()[beforeStream:]
	if len(streamPkts) != 3 {
		t.Fatalf("reply stream sent %d packets, want 3 (header, chunk, trailer)", len(streamPkts))
	}
	if streamPkts[0].pkt.GetStreamHeader().GetTopic() != lkAudioTopic ||
		streamPkts[1].pkt.GetStreamChunk() == nil ||
		streamPkts[2].pkt.GetStreamTrailer() == nil {
		t.Fatalf("unexpected reply stream packet types: %+v", streamPkts)
	}
	for i, sp := range streamPkts {
		if !sp.reliable || !slices.Equal(sp.dest, []string{l.avatar}) {
			t.Fatalf("reply stream packet %d reliable=%v dest=%v, want reliable [%s]", i, sp.reliable, sp.dest, l.avatar)
		}
	}
}

// Warm-up also waits for the room join when the dialect's start returns first.
func TestAvatarWarmupWaitsForJoin(t *testing.T) {
	joinEntered := make(chan struct{})
	releaseJoin := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseJoin) }) }
	dialectReturned := make(chan struct{})
	var roomPtr atomic.Pointer[fakeLKRoom]

	setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
	setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
		r := newFakeLKRoom(l, 0, func(ctx context.Context, _, _ string) error {
			close(joinEntered)
			select {
			case <-releaseJoin:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		roomPtr.Store(r)
		return r
	})
	launchURL := setDialectHTTPWithCloseHook(t, func() { close(dialectReturned) })

	type dialRes struct {
		link avatarLink
		err  error
	}
	resCh := make(chan dialRes, 1)
	go func() {
		link, err := dialLiveKitAvatar(context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf)
		resCh <- dialRes{link, err}
	}()

	var res dialRes
	dialReturned := false
	defer func() {
		release()
		if !dialReturned {
			select {
			case r := <-resCh:
				if r.link != nil {
					r.link.close()
				}
			case <-time.After(2 * time.Second):
			}
		}
	}()

	waitClosed(t, 2*time.Second, "room join to begin", joinEntered)
	waitClosed(t, 2*time.Second, "dialect start to return", dialectReturned)
	room := roomPtr.Load()
	if room == nil {
		t.Fatal("newLKRoom was not called")
	}
	if room.link.warmupFinished() != nil || room.pub.attempts.Load() != 0 {
		t.Fatalf("warm-up started before room join returned (started=%v, attempts=%d)",
			room.link.warmupFinished() != nil, room.pub.attempts.Load())
	}
	release()

	waitForWithin(t, 2*time.Second, "dialLiveKitAvatar to return", func() bool {
		select {
		case res = <-resCh:
			dialReturned = true
			return true
		default:
			return false
		}
	})
	if res.err != nil {
		t.Fatalf("dialLiveKitAvatar: %v", res.err)
	}
	l := res.link.(*lkLink)
	defer l.close()

	waitWarmupDone(t, l)
	total := 0
	for _, p := range room.pub.packets() {
		total += len(p.pkt.GetUser().GetPayload())
	}
	if total != avatarWarmupBytes {
		t.Fatalf("sent %d warm-up bytes, want %d", total, avatarWarmupBytes)
	}
}

// dialLiveKitAvatar returns without waiting while the first warm-up PublishDataPacket blocks (as the SDK does while
// connecting its publisher PeerConnection).
func TestAvatarWarmupDoesNotBlockDial(t *testing.T) {
	var roomPtr atomic.Pointer[fakeLKRoom]
	setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
	setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
		r := newFakeLKRoom(l, 1, nil)
		roomPtr.Store(r)
		return r
	})
	launchURL := startFakeDialectServer(t, nil)
	unblock := func() {
		if r := roomPtr.Load(); r != nil {
			r.pub.unblock()
		}
	}

	link, err := dialWarmupBounded(t, context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf, unblock)
	if err != nil {
		t.Fatalf("dialLiveKitAvatar: %v", err)
	}
	l := link.(*lkLink)
	defer l.close()
	defer unblock()
	room := roomPtr.Load()

	// dial returned already; confirm the warm-up goroutine is blocked in its first send.
	waitClosed(t, 2*time.Second, "warm-up goroutine to begin its first send", room.pub.entered)
	if got := len(room.pub.packets()); got != 0 {
		t.Fatalf("%d packets finished while the first send was blocked", got)
	}

	room.pub.unblock()
	waitWarmupDone(t, l)

	total := 0
	for _, p := range room.pub.packets() {
		total += len(p.pkt.GetUser().GetPayload())
	}
	if total != avatarWarmupBytes {
		t.Fatalf("sent %d warm-up bytes after release, want %d", total, avatarWarmupBytes)
	}
}

// Closing, room disconnect, or the avatar leaving mid-warm-up ends the warm-up goroutine promptly without leaking it
// and without logging an error when a send fails because the room closed.
func TestAvatarWarmupStopsOnCloseWithoutLogging(t *testing.T) {
	t.Run("close stops warm-up when SDK disconnect does not fail sends", func(t *testing.T) {
		var roomPtr atomic.Pointer[fakeLKRoom]
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			// Real SDK behaviour: Room.Disconnect neither fires OnDisconnected nor makes PublishDataPacket fail.
			r := newFakeLKRoom(l, 3, nil)
			roomPtr.Store(r)
			return r
		})
		launchURL := startFakeDialectServer(t, nil)
		unblock := func() {
			if r := roomPtr.Load(); r != nil {
				r.pub.unblock()
			}
		}

		var mu sync.Mutex
		var logs []string
		logf := func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		}
		var goneCalls atomic.Int32

		link, err := dialWarmupBounded(t, context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{
			gone: func(string) { goneCalls.Add(1) },
		}, logf, unblock)
		if err != nil {
			t.Fatalf("dialLiveKitAvatar: %v", err)
		}
		l := link.(*lkLink)
		defer unblock()
		room := roomPtr.Load()

		waitClosed(t, 2*time.Second, "warm-up to reach packet 3", room.pub.entered)

		// Close mid-warm-up while packet 3 is in flight: disconnect() neither fires OnDisconnected nor fails sends, so
		// stopWarmup() in close() is the only thing that stops further sends once packet 3 returns nil.
		l.close()
		if got := room.disconnects.Load(); got != 1 {
			t.Fatalf("disconnect called %d times, want 1", got)
		}
		if got := goneCalls.Load(); got != 0 {
			t.Fatalf("OnDisconnected fired %d times during local close, want 0", got)
		}

		room.pub.unblock()
		waitWarmupDone(t, l)

		if got := room.pub.attempts.Load(); got != 3 {
			t.Fatalf("attempted %d sends, want 3", got)
		}
		if got := len(room.pub.packets()); got != 3 {
			t.Fatalf("delivered %d packets, want 3", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(logs) != 0 {
			t.Fatalf("unexpected log lines on close during warm-up: %v", logs)
		}
	})

	t.Run("close aborts blocked send without logging when publish fails", func(t *testing.T) {
		var roomPtr atomic.Pointer[fakeLKRoom]
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			r := newFakeLKRoomFailOnDisconnect(l, 3, nil)
			roomPtr.Store(r)
			return r
		})
		launchURL := startFakeDialectServer(t, nil)
		unblock := func() {
			if r := roomPtr.Load(); r != nil {
				r.pub.unblock()
			}
		}

		var mu sync.Mutex
		var logs []string
		logf := func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		}

		link, err := dialWarmupBounded(t, context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, logf, unblock)
		if err != nil {
			t.Fatalf("dialLiveKitAvatar: %v", err)
		}
		l := link.(*lkLink)
		defer unblock()
		room := roomPtr.Load()

		waitClosed(t, 2*time.Second, "warm-up to reach packet 3", room.pub.entered)

		// Closing disconnects the fail-on-disconnect fake room, making the blocked send return an error.
		l.close()
		waitWarmupDone(t, l)

		if got := room.pub.attempts.Load(); got != 3 {
			t.Fatalf("attempted %d sends, want 3 (stopped on close)", got)
		}
		if got := len(room.pub.packets()); got != 2 {
			t.Fatalf("delivered %d packets before close, want 2", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(logs) != 0 {
			t.Fatalf("unexpected log lines on closed-room warm-up failure: %v", logs)
		}
	})

	t.Run("room disconnect callback stops warm-up", func(t *testing.T) {
		var roomPtr atomic.Pointer[fakeLKRoom]
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			r := newFakeLKRoom(l, 2, nil)
			roomPtr.Store(r)
			return r
		})
		launchURL := startFakeDialectServer(t, nil)
		unblock := func() {
			if r := roomPtr.Load(); r != nil {
				r.pub.unblock()
			}
		}

		gone := make(chan string, 1)
		link, err := dialWarmupBounded(t, context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{
			gone: func(why string) { gone <- why },
		}, t.Logf, unblock)
		if err != nil {
			t.Fatalf("dialLiveKitAvatar: %v", err)
		}
		l := link.(*lkLink)
		defer l.close()
		defer unblock()
		room := roomPtr.Load()

		waitClosed(t, 2*time.Second, "warm-up to reach packet 2", room.pub.entered)

		l.callback().OnDisconnected()
		room.pub.unblock()
		waitWarmupDone(t, l)

		if got := room.pub.attempts.Load(); got != 2 {
			t.Fatalf("attempted %d sends after disconnect, want 2", got)
		}
		if got := len(room.pub.packets()); got != 2 {
			t.Fatalf("delivered %d packets after disconnect, want 2", got)
		}
		var why string
		waitForWithin(t, 2*time.Second, "ev.gone after OnDisconnected", func() bool {
			select {
			case why = <-gone:
				return true
			default:
				return false
			}
		})
		if why != "the room's connection ended" {
			t.Fatalf("ev.gone = %q, want %q", why, "the room's connection ended")
		}
	})

	t.Run("avatar leaving room stops warm-up", func(t *testing.T) {
		var roomPtr atomic.Pointer[fakeLKRoom]
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			r := newFakeLKRoom(l, 2, nil)
			roomPtr.Store(r)
			return r
		})
		launchURL := startFakeDialectServer(t, nil)
		unblock := func() {
			if r := roomPtr.Load(); r != nil {
				r.pub.unblock()
			}
		}

		gone := make(chan string, 2)
		link, err := dialWarmupBounded(t, context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{
			gone: func(why string) { gone <- why },
		}, t.Logf, unblock)
		if err != nil {
			t.Fatalf("dialLiveKitAvatar: %v", err)
		}
		l := link.(*lkLink)
		defer l.close()
		defer unblock()
		room := roomPtr.Load()

		waitClosed(t, 2*time.Second, "warm-up to reach packet 2", room.pub.entered)

		// Another participant leaving must not stop warm-up or fire gone.
		l.callback().OnParticipantDisconnected(fakeRemoteParticipant(t, "other-participant"))
		select {
		case why := <-gone:
			t.Fatalf("unrelated participant leaving fired ev.gone(%q)", why)
		default:
		}
		select {
		case <-l.done:
			t.Fatal("unrelated participant leaving stopped warm-up")
		default:
		}

		// The avatar itself leaving stops warm-up immediately and fires gone, without calling l.close().
		l.callback().OnParticipantDisconnected(fakeRemoteParticipant(t, l.avatar))
		room.pub.unblock()
		waitWarmupDone(t, l)

		if got := room.pub.attempts.Load(); got != 2 {
			t.Fatalf("attempted %d sends after avatar left, want 2", got)
		}
		if got := len(room.pub.packets()); got != 2 {
			t.Fatalf("delivered %d packets after avatar left, want 2", got)
		}
		var why string
		waitForWithin(t, 2*time.Second, "ev.gone after avatar left", func() bool {
			select {
			case why = <-gone:
				return true
			default:
				return false
			}
		})
		if why != "the avatar left the room" {
			t.Fatalf("ev.gone = %q, want %q", why, "the avatar left the room")
		}
	})
}

// Failed or cancelled dials never start the warm-up goroutine.
func TestAvatarWarmupNotStartedOnDialFailure(t *testing.T) {
	t.Run("join fails", func(t *testing.T) {
		var roomPtr atomic.Pointer[fakeLKRoom]
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			r := newFakeLKRoom(l, 0, func(context.Context, string, string) error {
				return errors.New("join refused")
			})
			roomPtr.Store(r)
			return r
		})
		launchURL := startFakeDialectServer(t, nil)

		link, err := dialWarmupBounded(t, context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf, nil)
		if err == nil || link != nil {
			t.Fatalf("got (%v, %v), want error", link, err)
		}
		room := roomPtr.Load()
		if got := room.pub.attempts.Load(); got != 0 {
			t.Fatalf("%d warm-up attempts on failed join", got)
		}
		if room.link.warmupFinished() != nil {
			t.Fatal("warm-up goroutine started on failed join")
		}
	})

	t.Run("dialect start fails", func(t *testing.T) {
		var roomPtr atomic.Pointer[fakeLKRoom]
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			r := newFakeLKRoom(l, 0, nil)
			roomPtr.Store(r)
			return r
		})
		launchURL := startFakeDialectServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})

		link, err := dialWarmupBounded(t, context.Background(), testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf, nil)
		if err == nil || link != nil {
			t.Fatalf("got (%v, %v), want error", link, err)
		}
		room := roomPtr.Load()
		if got := room.pub.attempts.Load(); got != 0 {
			t.Fatalf("%d warm-up attempts on failed dialect start", got)
		}
		if room.link.warmupFinished() != nil {
			t.Fatal("warm-up goroutine started on failed dialect start")
		}
	})

	t.Run("dial context cancelled after join and dialect start both return nil", func(t *testing.T) {
		var roomPtr atomic.Pointer[fakeLKRoom]
		dialectReturned := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			r := newFakeLKRoom(l, 0, func(ctx context.Context, _, _ string) error {
				// Wait until genericDialect.start has already closed its 200 OK body and returned nil, then cancel ctx
				// and return nil so both jerr and cerr are nil and only the ctx.Err() != nil branch catches it.
				select {
				case <-dialectReturned:
					cancel()
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			roomPtr.Store(r)
			return r
		})
		launchURL := setDialectHTTPWithCloseHook(t, func() { close(dialectReturned) })

		link, err := dialWarmupBounded(t, ctx, testAvatarEndpoint(launchURL), 24000, avatarEvents{gone: func(string) {}}, t.Logf, cancel)
		if err == nil || link != nil {
			if link != nil {
				link.close()
			}
			t.Fatalf("got (%v, %v), want ctx.Err() failure", link, err)
		}
		var de *avatarDialError
		if !errors.As(err, &de) || de.step != avatarStepJoin || !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want avatarDialError{step: %q, err: context.Canceled}", err, avatarStepJoin)
		}
		room := roomPtr.Load()
		if got := room.disconnects.Load(); got != 1 {
			t.Fatalf("disconnect called %d times, want 1", got)
		}
		if got := room.pub.attempts.Load(); got != 0 {
			t.Fatalf("%d warm-up attempts on cancelled dial", got)
		}
		if room.link.warmupFinished() != nil {
			t.Fatal("warm-up goroutine started on cancelled dial")
		}
	})
}

// Through a full voice call (Plugin + avatarStage using dialLiveKitAvatar), hanging up, pausing (hold) or failing
// (no first video) mid-warm-up closes the room and ends the warm-up goroutine without leaking it or logging an error.
func TestAvatarWarmupStopsWhenCallClosesOrPauses(t *testing.T) {
	setupCall := func(t *testing.T) (*avatarCall, *fakeLKRoom, *lkLink, *logCapture) {
		t.Helper()
		launchURL := startFakeDialectServer(t, nil)
		roomCh := make(chan *fakeLKRoom, 2)
		setVar(t, &newRoomService, func(AvatarEndpoint) roomService { return &fakeRooms{} })
		setVar(t, &newLKRoom, func(l *lkLink) lkRoom {
			r := newFakeLKRoom(l, 2, nil)
			roomCh <- r
			return r
		})

		ttsSrv := newMockTTSServer(t, `{"voices":["af_heart"]}`, func(w http.ResponseWriter, _ *http.Request, _ ttsSpeechRequest) {
			w.Header().Set("Content-Type", "audio/pcm")
			w.Header().Set("X-Audio-Sample-Rate", "24000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(taggedPCM(480*10, 4242))
		})
		conns := make(chan *websocket.Conn, 4)
		up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
			if f["type"] == "session.start" {
				u.send(c, map[string]any{"type": "session.started", "session": map[string]any{"output_modalities": []string{"text"}}})
				conns <- c
			}
		})
		hub := agentHub(t)
		pl := ttsPlugin(t, up, ttsSrv, hub.server(t), func(c *Config) {
			c.Providers[0].ID = "rt-avatar"
			withAvatar(c)
			c.AvatarURL = launchURL
		})
		logs := captureLog(t, pl)

		a := dialApp(t, pl, boundStart("a1", avatarStartMore))
		ac := &avatarCall{t: t, a: a, up: up, pl: pl, tts: ttsSrv, conns: conns}
		select {
		case ac.conn = <-conns:
		case <-time.After(10 * time.Second):
			t.Fatal("no upstream session")
		}
		var room *fakeLKRoom
		waitForWithin(t, 5*time.Second, "dialLiveKitAvatar to create a room", func() bool {
			select {
			case room = <-roomCh:
				return true
			default:
				return false
			}
		})
		t.Cleanup(room.pub.unblock)
		waitClosed(t, 5*time.Second, "warm-up to reach packet 2", room.pub.entered)
		c := ac.conv()
		waitForWithin(t, 2*time.Second, "avatar stage finished dialing", func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.av != nil && !c.av.dialing
		})
		return ac, room, room.link, logs
	}

	assertStoppedAfterClose := func(t *testing.T, room *fakeLKRoom, link *lkLink, logs *logCapture, what string) {
		t.Helper()
		waitFor(t, "room disconnected after "+what, func() bool {
			return room.disconnects.Load() > 0
		})
		room.pub.unblock()
		waitWarmupDone(t, link)
		if got := room.pub.attempts.Load(); got != 2 {
			t.Fatalf("attempted %d warm-up sends after %s, want 2", got, what)
		}
		if got := len(room.pub.packets()); got != 2 {
			t.Fatalf("delivered %d warm-up packets after %s, want 2", got, what)
		}
		for _, line := range logs.lines() {
			if strings.Contains(strings.ToLower(line), "warmup") || strings.Contains(line, "room closed") {
				t.Fatalf("unexpected warm-up error log: %s", line)
			}
		}
	}

	t.Run("call hung up", func(t *testing.T) {
		ac, room, link, logs := setupCall(t)
		_ = ac.a.c.Close(websocket.StatusNormalClosure, "")
		assertStoppedAfterClose(t, room, link, logs, "hang-up")
	})

	t.Run("call paused", func(t *testing.T) {
		ac, room, link, logs := setupCall(t)
		ac.a.send(map[string]any{"type": "hold", "on": true})
		for {
			if f := ac.frame(); f["type"] == "avatar" {
				if f["state"] != avatarOff || f["reason"] != avatarPaused {
					t.Fatalf("got %v, want avatar off paused", f)
				}
				break
			}
		}
		assertStoppedAfterClose(t, room, link, logs, "pause")
	})

	t.Run("avatar failed with no video", func(t *testing.T) {
		setVar(t, &avatarFirstVideoMost, 200*time.Millisecond)
		ac, room, link, logs := setupCall(t)
		for {
			if f := ac.frame(); f["type"] == "avatar" {
				if f["state"] != avatarOff || f["reason"] != avatarNoVideo {
					t.Fatalf("got %v, want avatar off no_video", f)
				}
				break
			}
		}
		assertStoppedAfterClose(t, room, link, logs, "no_video")
	})
}
