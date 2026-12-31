package node

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/nwverse/persona/server/internal/modules/all/node" // the screen-share module, as the node runs it
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/machineops/local/portscan"
	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/streams"
)

// fakeLinkMedia is the root-side Media seam stand-in; module RFB/dial behavior is tested in nodescreen. Here it pins
// core wiring: portDial hands the paired 5900 conn to the seam and asks permission; off/absent seam leaves raw relay.
type fakeLinkMedia struct {
	mu       sync.Mutex
	observed []string
	asked    []string
	ended    int
}

var _ screenport.Media = (*fakeLinkMedia)(nil)

func (m *fakeLinkMedia) Dial(context.Context, json.RawMessage) (any, error)  { return nil, nil }
func (m *fakeLinkMedia) Phone(context.Context, json.RawMessage) (any, error) { return nil, nil }
func (m *fakeLinkMedia) Observe(pair string, c net.Conn) net.Conn {
	m.mu.Lock()
	m.observed = append(m.observed, pair)
	m.mu.Unlock()
	return c
}
func (m *fakeLinkMedia) SignedIn(_ string) bool { return false }
func (m *fakeLinkMedia) AskPermission(pair string, _ func()) {
	m.mu.Lock()
	m.asked = append(m.asked, pair)
	m.mu.Unlock()
}
func (m *fakeLinkMedia) EndAll() { m.mu.Lock(); m.ended++; m.mu.Unlock() }
func (m *fakeLinkMedia) sawObserve(pair string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.observed {
		if p == pair {
			return true
		}
	}
	return false
}

// linkRig is a node with a Media stand-in and a hub Mux wired to its own, holding the phone's stream end per relay.
type linkRig struct {
	t      *testing.T
	n      *Node
	media  *fakeLinkMedia
	hub    *streams.Mux
	vnc    net.Listener
	served chan net.Conn // Screen Sharing's end of each connection the node dialed
}

// The screen wire as the phone speaks it (spec/fixtures/screen-link, module screenlink/wire.go): message types and RFB channel.
const (
	linkTypeData     byte = 1
	linkTypePaths    byte = 3
	linkTypeAttach   byte = 4
	linkTypeAttached byte = 5
	linkRFB          byte = 1
)

func newLinkRig(t *testing.T) *linkRig {
	t.Helper()
	var links screenport.Links
	if factory := screenport.New(); factory != nil {
		links = factory(t.Logf)
	}
	vnc, err := net.Listen("tcp", "127.0.0.1:0")
	mustErr(t, err)
	t.Cleanup(func() { vnc.Close() })
	r := &linkRig{t: t, vnc: vnc, served: make(chan net.Conn, 8), media: &fakeLinkMedia{}}
	go func() {
		for {
			c, err := vnc.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
			r.served <- c
		}
	}()
	_, restoreDial := portscan.SetDialerForTest(func(ctx context.Context, port int, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", vnc.Addr().String())
	})
	t.Cleanup(restoreDial)
	var nodeMux *streams.Mux
	r.hub = streams.New(func(e string, p any) error {
		b, _ := json.Marshal(p)
		nodeMux.Event(e, b)
		return nil
	})
	nodeMux = streams.New(func(e string, p any) error {
		b, _ := json.Marshal(p)
		r.hub.Event(e, b)
		return nil
	})
	r.n = &Node{streams: nodeMux, media: r.media}
	r.n.links.Set(links)
	return r
}

func needsScreenLinkModule(t *testing.T) {
	t.Helper()
	if screenport.New() == nil {
		t.Skip("built without the screen-share module (persona_without_screen_share, persona_core_only)")
	}
}

// dial is port.dial as the hub sends it; the phone's end of the stream comes back with the node's answer.
func (r *linkRig) dial(id string, params map[string]any) (net.Conn, map[string]any, error) {
	r.t.Helper()
	params["id"] = id
	mustErr(r.t, r.hub.Open(id))
	body, _ := json.Marshal(params)
	res, err := machineops.NewPortDialer(&r.n.ports, r.n.streams, &r.n.links, screenLinksOn, r.n.screenMedia,
		func(pair string, conn net.Conn) net.Conn {
			if r.n.inputs != nil {
				return r.n.inputs.Wrap(pair, conn)
			}
			return conn
		}, awake.watch,
	).Dial(context.Background(), body)
	if err != nil {
		r.hub.Abort(id, err)
		return nil, nil, err
	}
	phone, hubEnd := net.Pipe()
	r.t.Cleanup(func() { phone.Close() })
	r.hub.Start(id, hubEnd)
	out, _ := res.(map[string]any)
	return phone, out, nil
}

func (r *linkRig) screenSharing() net.Conn {
	r.t.Helper()
	select {
	case c := <-r.served:
		return c
	case <-time.After(2 * time.Second):
		r.t.Fatal("the node never dialed Screen Sharing")
	}
	return nil
}

func readExactly(t *testing.T, c net.Conn, n int) []byte {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	defer c.SetReadDeadline(time.Time{})
	b := make([]byte, n)
	if _, err := io.ReadFull(c, b); err != nil {
		t.Fatalf("read %d bytes: %v", n, err)
	}
	return b
}

// linkMessage reads one screen-session message off the phone's end.
func linkMessage(t *testing.T, c net.Conn) (byte, []byte) {
	t.Helper()
	head := readExactly(t, c, 4)
	b := readExactly(t, c, int(binary.BigEndian.Uint32(head)))
	return b[0], b[1:]
}

func linkFrame(typ byte, body []byte) []byte {
	b := make([]byte, 5, 5+len(body))
	binary.BigEndian.PutUint32(b, uint32(1+len(body)))
	b[4] = typ
	return append(b, body...)
}

// Clients without a screen session (noVNC, old apps/hub): Screen Sharing bytes relay both ways and the answer has no link.
// A link asked on another port or without a pair behaves the same.
func TestPortDialWithoutASessionIsTheRawStream(t *testing.T) {
	t.Cleanup(func() { hubModules.Store(nil) })
	for _, tc := range []struct {
		why    string
		params map[string]any
		off    bool
	}{
		{"no link asked (old hub, web, old app)", map[string]any{"port": termhost.ScreenSharingPort, "pair": "K"}, false},
		{"no pair", map[string]any{"port": termhost.ScreenSharingPort, "link": true}, false},
		{"another port", map[string]any{"port": 8080, "pair": "K", "link": true}, false},
		{"the module is switched off at run time", map[string]any{"port": termhost.ScreenSharingPort, "pair": "K", "link": true}, true},
	} {
		t.Run(tc.why, func(t *testing.T) {
			hubModules.Store(nil)
			if tc.off {
				if screenport.New() == nil {
					t.Skip("the run-time switch case needs the screen-share module in this build")
				}
				setHubModules([]string{moduleswitch.Marker})
			}
			r := newLinkRig(t)
			phone, res, err := r.dial("p1", tc.params)
			mustErr(t, err)
			links := r.n.screenLinks()
			if _, ok := res["link"]; ok || links != nil && links.Len() != 0 {
				t.Fatalf("answer %v: no session for this stream", res)
			}
			ss := r.screenSharing()
			down := bytes.Repeat([]byte("RFB 003.889\n"), 4000)
			go ss.Write(down)
			if got := readExactly(t, phone, len(down)); !bytes.Equal(got, down) {
				t.Fatal("the phone got other bytes than Screen Sharing sent")
			}
			up := bytes.Repeat([]byte{0x03, 0x01, 0, 0}, 3000)
			go phone.Write(up)
			if got := readExactly(t, ss, len(up)); !bytes.Equal(got, up) {
				t.Fatal("Screen Sharing got other bytes than the phone sent")
			}
		})
	}
}

// A phone asking for a session gets link, then paths, then RFB data; a relay rejoin needs the live session and token.
func TestPortDialWithLinkCarriesTheSession(t *testing.T) {
	needsScreenLinkModule(t)
	hubModules.Store(nil)
	t.Cleanup(func() { hubModules.Store(nil) })
	r := newLinkRig(t)
	phone, res, err := r.dial("p1", map[string]any{"port": termhost.ScreenSharingPort, "pair": "K", "link": true})
	mustErr(t, err)
	if res["link"] != 1 {
		t.Fatalf("answer %v", res)
	}
	typ, body := linkMessage(t, phone)
	var paths struct {
		Token string `json:"token"`
	}
	if typ != linkTypePaths || json.Unmarshal(body, &paths) != nil || paths.Token == "" {
		t.Fatalf("first message %d %q", typ, body)
	}
	ss := r.screenSharing()
	go ss.Write([]byte("RFB 003.889\n"))
	typ, body = linkMessage(t, phone)
	if typ != linkTypeData || body[0] != linkRFB || binary.BigEndian.Uint64(body[1:9]) != 0 || string(body[9:]) != "RFB 003.889\n" {
		t.Fatalf("data %d %q", typ, body)
	}
	// The media seam observes the pair's RFB connection so video binds to the pair; its handshake is covered in nodescreen.
	if !r.media.sawObserve("K") {
		t.Fatal("the pair's RFB connection was not handed to the media observer")
	}
	if len(r.media.asked) != 1 || r.media.asked[0] != "K" {
		t.Fatalf("permission ask for K = %v", r.media.asked)
	}

	if _, _, err := r.dial("p2", map[string]any{"port": termhost.ScreenSharingPort, "pair": "other", "link": true, "attach": true}); rpcCode(err) != "session_gone" {
		t.Fatal("a relay rejoined a session that isn't there")
	}
	again, res, err := r.dial("p3", map[string]any{"port": termhost.ScreenSharingPort, "pair": "K", "link": true, "attach": true})
	if err != nil || res["link"] != 1 {
		t.Fatalf("rejoining: %v %v", res, err)
	}
	tok, _ := json.Marshal(map[string]string{"token": paths.Token})
	go again.Write(linkFrame(linkTypeAttach, tok))
	if typ, _ := linkMessage(t, again); typ != linkTypeAttached {
		t.Fatalf("after the token: %d", typ)
	}
	select {
	case c := <-r.served:
		c.Close()
		t.Fatal("rejoining dialed Screen Sharing again")
	default:
	}
}

// Switching screen-share off ends the live session, closes relay channels, and rejects RFB/video rejoins; screen.dial
// then answers video_unavailable instead of reaching the module. Module branch coverage lives in nodescreen.
func TestScreenDialSwitchedOffEndsSessionsAndAnswersUnavailable(t *testing.T) {
	if screenport.New() == nil {
		t.Skip("the run-time switch case needs the screen-share module in this build")
	}
	t.Cleanup(func() { hubModules.Store(nil) })
	hubModules.Store(nil)
	r := newLinkRig(t)
	// Start a real session while on, then switch off: proves teardown on a live registry, not an empty one.
	if _, res, err := r.dial("p1", map[string]any{"port": termhost.ScreenSharingPort, "pair": "K", "link": true}); err != nil || res["link"] != 1 {
		t.Fatalf("setup screen session: %v %v", res, err)
	}
	ss := r.screenSharing()
	video, helper := net.Pipe()
	defer helper.Close()
	relay, ok := r.n.links.Raw().Get("K").Video(video)
	if !ok {
		t.Fatal("video did not join the session")
	}
	defer relay.Close()
	r.n.applyHubModules([]string{moduleswitch.Marker})
	if r.n.links.Raw().Len() != 0 {
		t.Fatal("disabled module kept a live session")
	}
	if got := r.media.ended; got != 1 {
		t.Fatalf("switch-off did not EndAll the media service: %d calls, want 1", got)
	}
	for _, c := range []net.Conn{ss, helper} {
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := c.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("channel still open: %v", err)
		}
	}
	if _, err := machineops.ReattachScreen(context.Background(), "retry", "K", false, r.n.streams, r.n.screenLinks()); err == nil {
		t.Fatal("disabled session reattached")
	}
	body, _ := json.Marshal(map[string]any{"id": "v", "pair": "K", "link": true})
	if _, err := r.n.screenMethod(context.Background(), "screen.dial", body); rpcCode(err) != "video_unavailable" {
		t.Fatalf("screen.dial switched off = %q, want video_unavailable", rpcCode(err))
	}
}

// A cut build (or a Node with no media service) keeps the core route: screen.dial/phone answer the same unavailable
// codes as before the move; the RFB 5900 relay and screenprobe are covered elsewhere.
func TestScreenDispatchWithoutMediaPort(t *testing.T) {
	n := &Node{}
	body := []byte(`{"id":"v","pair":"K"}`)
	err := func() error { _, e := n.screenMethod(context.Background(), "screen.dial", body); return e }()
	if code, msg := rpcCode(err), err.Error(); code != "video_unavailable" || !strings.Contains(msg, "no live-screen video helper") {
		t.Fatalf("screen.dial without media: code=%q err=%v", code, err)
	}
	err = func() error { _, e := n.screenMethod(context.Background(), "screen.phone", body); return e }()
	if code, msg := rpcCode(err), err.Error(); code != "unavailable" || !strings.Contains(msg, "phone screen needs a Mac") {
		t.Fatalf("screen.phone without media: code=%q err=%v", code, err)
	}
}

func TestPortDialSwitchOffDuringConnect(t *testing.T) {
	needsScreenLinkModule(t)
	old := hubModules.Swap(nil)
	t.Cleanup(func() { hubModules.Store(old) })
	r := newLinkRig(t)
	var dial portscan.DialFunc
	dial, restoreDial := portscan.SetDialerForTest(func(ctx context.Context, port int, addr string) (net.Conn, error) {
		c, err := dial(ctx, port, addr)
		r.n.applyHubModules([]string{moduleswitch.Marker})
		return c, err
	})
	t.Cleanup(restoreDial)
	phone, res, err := r.dial("p1", map[string]any{"port": termhost.ScreenSharingPort, "pair": "K", "link": true})
	mustErr(t, err)
	defer phone.Close()
	if res["link"] != nil || r.n.links.Raw().Len() != 0 {
		t.Fatal("dial opened a disabled session")
	}
	ss := r.screenSharing()
	go ss.Write([]byte("RFB"))
	if got := string(readExactly(t, phone, 3)); got != "RFB" {
		t.Fatal(got)
	}
}
