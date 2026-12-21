package hub

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWSSessionsUseFleetAfterRegistration(t *testing.T) {
	for _, features := range []string{"", featureSessionsDelta} {
		t.Run("features="+features, func(t *testing.T) {
			h := newTestHub(t)
			store := &blockedDeviceSessionStore{meshStore: newMeshStore(), entered: make(chan struct{}), release: make(chan struct{})}
			const token = "test-registration"
			store.tokens[hashToken(token)] = db.DeviceToken{ID: "device", Role: roleFull}
			h.store = store
			done := make(chan struct{})
			mux := h.routes()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				mux.ServeHTTP(w, r)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ws, _, err := websocket.Dial(ctx, server.URL+"/api/v1/ws?features="+features, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
			requireNoError(t, err)
			defer ws.CloseNow()
			receiveWithin(t, store.entered, time.Second, "registration")
			m := newMachine(h, MachineConfig{ID: "joined"})
			m.sessions = []proto.Session{{SessionID: "current", Status: proto.StatusIdle}}
			h.fleet.mu.Lock()
			h.machines, h.byID[m.cfg.ID] = []*Machine{m}, m
			h.fleet.mu.Unlock()
			close(store.release)
			var seen bool
			for {
				_, b, err := ws.Read(ctx)
				requireNoError(t, err)
				var frame struct {
					Type     string
					Machine  string `json:"machine_id"`
					Sessions []proto.Session
				}
				requireNoError(t, json.Unmarshal(b, &frame))
				if frame.Type == "sessions" && frame.Machine == "joined" && len(frame.Sessions) == 1 && frame.Sessions[0].SessionID == "current" {
					seen = true
				}
				if frame.Type == "desktops" {
					break
				}
			}
			requireThat(t, seen, "the machine joined during registration but its sessions were missing")
			ws.CloseNow()
			receiveWithin(t, done, time.Second, "socket teardown")
		})
	}
}

func TestSubscribeTurnoverRetriesAndClearWins(t *testing.T) {
	key := [2]string{"m", "s"}
	for _, clearText := range []bool{false, true} {
		t.Run("clear="+strconv.FormatBool(clearText), func(t *testing.T) {

			c := &client{out: make(chan []byte, 3), subs: map[[2]string]bool{key: true}}
			h := &Hub{clients: map[*client]struct{}{c: {}}}
			h.rememberLiveText("m", "s", "working")
			g := h.lockSubscribers(key)
			h.mu.Unlock()
			id := make(chan string, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				id <- goroutineID()
				h.toSubscribers("m", "s", deltaPush{"m", "s", "working", "delta"})
			}()
			publisher := <-id
			waitFor(t, "publisher on session order", func() bool { return goroutineWaitsOnLockIn(publisher, "lockSubscribers") })
			if clearText {
				h.forgetLiveText("m")
			} else {
				h.mu.Lock()
				a := h.audienceLocked()
				a.unsubscribe(c, key)
				a.subscribe(c, key)
				h.mu.Unlock()
			}
			g.order.Unlock()
			receiveWithin(t, done, time.Second, "publication")
			requireEqual(t, len(c.out), 1, "delta frames")
			var got deltaPush
			requireNoError(t, json.Unmarshal(<-c.out, &got))
			requireEqual(t, got.Text == "", clearText, "retained text after publication")
		})
	}
}

func TestSubscribeScreenRetryKeepsNewestScreen(t *testing.T) {
	key := [2]string{"m", "s"}
	for _, newer := range []bool{false, true} {
		c := &client{out: make(chan []byte, 2), subs: map[[2]string]bool{key: true}}
		h := &Hub{clients: map[*client]struct{}{c: {}}}
		publish := func(text string) {
			h.toSubscribers("m", "s", screenPush{Type: "screen", MachineID: "m", SessionID: "s", Text: text})
		}
		first := h.lockSubscribers(key)
		h.mu.Unlock()
		id, done := make(chan string, 1), make(chan struct{})
		go func() { id <- goroutineID(); publish("first"); close(done) }()
		caller := <-id
		waitFor(t, "screen waiting on old watch", func() bool { return goroutineWaitsOnLockIn(caller, "lockSubscribers") })
		h.mu.Lock()
		a := h.audienceLocked()
		a.unsubscribe(c, key)
		a.subscribe(c, key)
		h.mu.Unlock()
		want := "first"
		if newer {
			want = "second"
			publish(want)
		}
		first.order.Unlock()
		receiveWithin(t, done, time.Second, "retried screen")
		requireEqual(t, len(c.out), 1, "screens received by replacement watch")
		var got screenPush
		requireNoError(t, json.Unmarshal(<-c.out, &got))
		requireEqual(t, got.Text, want, "replacement screen")
	}
}

func TestBroadcastFeatureWithdrawnAfterSelection(t *testing.T) {
	c := &client{out: make(chan []byte, 2), meta: clientMeta{features: map[string]bool{proto.FileTransferEvent: true}}}
	requireThat(t, c.wants(proto.FileTransferEvent), "client was not selected")
	(&Hub{}).onClientHello(c, []byte(`{"features":[]}`))
	checkHelloAck(t, <-c.out, defaultHeartbeat())
	c.queueFeature(proto.FileTransferEvent, []byte(`{"type":"file_transfer"}`), nil, map[i18n.Lang][]byte{})
	requireEqual(t, len(c.out), 0, "feature events after acknowledged opt-out")
}

type heldSocketFrame struct {
	raw              string
	entered, release chan struct{}
}

func (f heldSocketFrame) MarshalJSON() ([]byte, error) {
	close(f.entered)
	<-f.release
	return []byte(f.raw), nil
}

func TestSubscribeAdmissionUsesCurrentContractAndGeneration(t *testing.T) {
	key := [2]string{"m", "s"}
	for _, change := range []string{"hello", "rebuild", "resubscribe"} {
		t.Run(change, func(t *testing.T) {
			c := &client{out: make(chan []byte, 3), subs: map[[2]string]bool{key: true}}
			h := &Hub{clients: map[*client]struct{}{c: {}}}
			f := heldSocketFrame{`{"type":"look","id":"persona-visor"}`, make(chan struct{}), make(chan struct{})}
			done := make(chan struct{})
			go func() { defer close(done); h.toSubscribers("m", "s", f) }()
			receiveWithin(t, f.entered, time.Second, "projection")
			switch change {
			case "hello":
				h.onClientMessage(t.Context(), c, []byte(`{"type":"client_hello","features":["`+compat.Feature+`"]}`))
				<-c.out // the new contract has been acknowledged
			case "rebuild":
				h.mu.Lock()
				h.clients[&client{}] = struct{}{}
				h.audienceLocked()
				h.mu.Unlock()
			case "resubscribe":
				h.mu.Lock()
				a := h.audienceLocked()
				a.unsubscribe(c, key)
				a.subscribe(c, key)
				h.mu.Unlock()
			}
			close(f.release)
			receiveWithin(t, done, time.Second, "publication")
			if change == "resubscribe" {
				requireEqual(t, len(c.out), 0, "frames from the previous watch")
				return
			}
			b := receiveWithin(t, c.out, time.Second, "look event")
			var msg struct{ ID string }
			requireNoError(t, json.Unmarshal(b, &msg))
			want := compat.LegacyLook("persona-visor")
			if change == "hello" {
				want = "persona-visor"
			}
			requireEqual(t, msg.ID, want, "negotiated look")
		})
	}
}

func TestAudienceDeletedConversationRetiresIndexes(t *testing.T) {
	h := newTestHub(t)
	c := &client{out: make(chan []byte, 8), subs: make(map[[2]string]bool)}
	addTestClient(h, c)
	m := newMachine(h, MachineConfig{ID: "m"})
	for i := range 6 {
		key := [2]string{"m", strconv.Itoa(i)}
		h.mu.Lock()
		a := h.audienceLocked()
		c.subs[key] = true
		a.subscribe(c, key)
		h.mu.Unlock()
		h.conversationDeletedPush(m, key[1])
	}
	requireThat(t, len(c.subs) == 0 && len(c.indexedSubs) == 0 && len(h.bus.audience.subs) == 0, "deleted watches remain indexed")
}

func TestHTTPStartErrorsAndOffset(t *testing.T) {
	for _, body := range []string{`{"machine_id":3}`, `[]`} {
		r := httptest.NewRequest("POST", "/api/v1/sessions", strings.NewReader(body))
		w := httptest.NewRecorder()
		(&Hub{}).startSession(w, r)
		var reply struct{ Error string }
		requireNoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
		var request sessionStartRequest
		expected := json.Unmarshal([]byte(body), &request)
		requireEqual(t, w.Code, 400, "status")
		requireEqual(t, reply.Error, expected.Error(), "decoder detail")
	}
	maxInt := int(^uint(0) >> 1)
	requireEqual(t, atoi(strconv.FormatUint(uint64(maxInt)+1, 10)), -maxInt-1, "native offset overflow")
}

func TestSubscribeItemsCannotCrossReplacementWatch(t *testing.T) {
	key := [2]string{"m", "s"}
	c := &client{out: make(chan []byte, 1), subs: map[[2]string]bool{key: true}}
	other := &client{out: make(chan []byte, 1), subs: map[[2]string]bool{key: true}}
	gate := heldHubWriter{make(chan []byte, 1), make(chan struct{})}
	h := &Hub{logger: log.New(gate, "", 0), clients: map[*client]struct{}{c: {}, other: {}}}
	start, end := 0, 1
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.itemsToSubscribers("m", "s", []proto.Item{{Seq: 1, Text: strings.Repeat("x", wsRewriteBroadcastMaxBytes)}}, itemSpan{FromSeq: &start, ToSeq: &end, History: "generation"}, false, false)
	}()
	receiveWithin(t, gate.entered, time.Second, "oversized rewrite encoding")
	h.mu.Lock()
	a := h.audienceLocked()
	a.unsubscribe(c, key)
	c.lazy = true
	a.subscribe(c, key)
	h.mu.Unlock()
	close(gate.release)
	receiveWithin(t, done, time.Second, "item delivery")
	requireThat(t, len(c.out) == 0 && len(other.out) == 1, "replacement received %d frames; continuing watch received %d", len(c.out), len(other.out))
}
