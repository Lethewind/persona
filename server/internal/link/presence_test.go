package link

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

func TestParsePresenceLine(t *testing.T) {
	for line, want := range map[string]Presence{
		`{"presence":{"active":true,"notifies":true}}`:  {Active: true, Notifies: true},
		`{"presence":{"active":false,"notifies":true}}`: {Notifies: true},
		`{"presence":{}}`: {},
	} {
		got, ok := ParsePresenceLine([]byte(line))
		checkThat(t, ok && got == want, "%s: %+v %v, want %+v", line, got, ok, want)
	}
	for _, line := range []string{``, `{}`, `{"presence":null}`, `{"other":{"active":true}}`} {
		p, ok := ParsePresenceLine([]byte(line))
		checkThat(t, !ok, "%q read as presence %+v", line, p)
	}
}

// What the manager is told: nothing before the app said anything, what is left of the TTL while an active line is
// fresh, inactive once it is PresenceTTL old (the app stopped saying it).
func TestPresenceBoxLatest(t *testing.T) {
	t0 := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	if _, ok := (*PresenceBox)(nil).Latest(t0); ok {
		t.Fatal("a nil box (no app) has a presence")
	}
	b := NewPresenceBox()
	if _, ok := b.Latest(t0); ok {
		t.Fatal("a presence before the app said one")
	}
	b.Set(Presence{Active: true, Notifies: true}, t0)
	for after, want := range map[time.Duration]PresenceInfo{
		0:                                {Active: true, Notifies: true, TTLMS: 120_000},
		30 * time.Second:                 {Active: true, Notifies: true, TTLMS: 90_000},
		PresenceTTL - time.Millisecond:   {Active: true, Notifies: true, TTLMS: 1},
		PresenceTTL - time.Millisecond/2: {Notifies: true},
		PresenceTTL:                      {Notifies: true},
		PresenceTTL + 10*time.Minute:     {Notifies: true},
	} {
		got, ok := b.Latest(t0.Add(after))
		checkThat(t, ok && got == want, "%s after: %+v, want %+v", after, got, want)
	}
	b.Set(Presence{Notifies: true}, t0)
	if got, _ := b.Latest(t0.Add(time.Second)); got != (PresenceInfo{Notifies: true}) {
		t.Errorf("inactive: %+v", got)
	}
}

// Active mode: the latest presence goes as the link comes up, again for every line the app writes (the same one
// included: it renews the TTL), and again on the next link.
func TestLinkSendsPresence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type sent struct {
			link int32
			m    Message
		}
		box := NewPresenceBox()
		box.Set(Presence{Active: true, Notifies: true}, time.Now().Add(-time.Minute))
		got := make(chan sent, 64)
		drop := make(chan struct{})
		srv := messageHub(t, drop, "presence", func(n int32, m Message) { got <- sent{n, m} })
		runAgainst(t, srv, "jd_x", Options{Presence: box})
		wait := func(what string, link int32, ok func(Message) bool) {
			t.Helper()
			timeout := time.After(10 * time.Second)
			for {
				select {
				case s := <-got:
					if s.link == link && ok(s.m) {
						return
					}
				case <-timeout:
					t.Fatalf("no presence on link %d: %s", link, what)
				}
			}
		}
		// Said a minute ago: half the TTL is left.
		wait("as the link comes up", 1, func(m Message) bool {
			return m.Active && m.Notifies && m.TTLMS > 0 && m.TTLMS <= PresenceTTL.Milliseconds()-time.Minute.Milliseconds()
		})
		box.Set(Presence{Active: true, Notifies: true}, time.Now())
		wait("the same line again, with the whole TTL", 1, func(m Message) bool {
			return m.Active && m.TTLMS > PresenceTTL.Milliseconds()-time.Minute.Milliseconds()
		})
		box.Set(Presence{Notifies: true}, time.Now())
		wait("a change", 1, func(m Message) bool { return !m.Active && m.Notifies && m.TTLMS == 0 })
		close(drop)
		wait("on the next link", 2, func(m Message) bool { return !m.Active && m.Notifies })
	})
}

func TestParseRangLine(t *testing.T) {
	if c, ok := ParseRangLine([]byte(`{"rang":{"interaction_id":"ix-1","conn":3}}`)); !ok || c != (Confirm{"ix-1", 3}) {
		t.Fatalf("%+v %v", c, ok)
	}
	for _, line := range []string{``, `{}`, `{"rang":null}`, `{"rang":{}}`, `{"rang":{"interaction_id":"","conn":1}}`,
		`{"rang":{"interaction_id":"ix-1"}}`, `{"rang":{"interaction_id":"ix-1","conn":0}}`, `{"presence":{"active":true}}`} {
		c, ok := ParseRangLine([]byte(line))
		checkThat(t, !ok, "%q read as a confirmation %+v", line, c)
	}
}

// A link passes on the app's confirmations for itself, as rang messages, and says which link it is in its status
// (Conn). A confirmation for an earlier link is not passed on, also when it reaches the queue only once the next link
// is up (it was stuck in the pipe).
func TestLinkSendsConfirmations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type sent struct {
			link int32
			card string
		}
		confirms := NewConfirms()
		got := make(chan sent, 16)
		drop := make(chan struct{})
		srv := messageHub(t, drop, "rang", func(n int32, m Message) { got <- sent{n, m.InteractionID} })
		status := runAgainst(t, srv, "jd_x", Options{Confirms: confirms})
		// pushUntil pushes c every 50 ms (the link's sender may not run yet) until a rang comes, and checks it.
		pushUntil := func(what string, c Confirm, link int32) {
			t.Helper()
			timeout := time.After(10 * time.Second)
			for tick := time.NewTicker(50 * time.Millisecond); ; {
				confirms.Push(c)
				select {
				case s := <-got:
					tick.Stop()
					requireEqual(t, s, (sent{link, c.Card}))
					return
				case <-tick.C:
				case <-timeout:
					t.Fatalf("no rang: %s", what)
				}
			}
		}
		first := waitFor(t, status, inState("connected"))
		requireThat(t, first.Conn != 0, "a connected status names no link")
		pushUntil("a card rung for on this link", Confirm{"ix-1", first.Conn}, 1)
		close(drop)
		second := waitFor(t, status, func(s Status) bool { return s.State == "connected" && s.Conn != first.Conn })
		if second.Conn <= first.Conn {
			t.Fatalf("the next link is %d after %d", second.Conn, first.Conn)
		}
		for drained := false; !drained; { // repeats of ix-1 the first link sent before it went
			select {
			case <-got:
			default:
				drained = true
			}
		}
		confirms.Push(Confirm{"ix-stale", first.Conn}) // the earlier link's, out of the pipe only now
		pushUntil("on the next link", Confirm{"ix-2", second.Conn}, 2)
	})
}

// A restarted persona-link numbers its links above the earlier run's: a confirmation the app wrote for the earlier
// run's link matches none of the new one's.
func TestLinkNumbersOutliveARestart(t *testing.T) {
	srv, _ := fakeHubHello(t, func(c *websocket.Conn, _ Message) { drainTestLink(context.Background(), c) })
	connected := inState("connected")
	first := waitFor(t, runAgainst(t, srv, "jd_x", Options{}), connected)
	// Each run seeds its counter from Unix milliseconds, then increments it for the first link.
	// Start the next run only once its seed is past the earlier link's number.
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for uint64(time.Now().UnixMilli()) <= first.Conn {
		select {
		case <-tick.C:
		case <-timeout.C:
			t.Fatal("clock did not advance past the earlier link's number")
		}
	}
	second := waitFor(t, runAgainst(t, srv, "jd_x", Options{}), connected)
	if second.Conn <= first.Conn {
		t.Fatalf("a later run's first link is %d, the earlier run's %d", second.Conn, first.Conn)
	}
}

// A run never numbers two links the same, also across a switch to passive mode and back: a confirmation still queued
// for the earlier active mode's link does not pass for the new one's.
func TestLinkNumbersOutliveAModeSwitch(t *testing.T) {
	t.Parallel()
	srv, _ := fakeHubHello(t, func(c *websocket.Conn, _ Message) { drainTestLink(context.Background(), c) })
	path := newConfigPath(t)
	status := runAgainst(t, srv, "jd_x", Options{Path: path})
	first := waitFor(t, status, inState("connected"))
	setTestMode(t, path, ModePassive, "127.0.0.1:0")
	waitFor(t, status, func(s Status) bool { return s.Mode == ModePassive })
	setTestMode(t, path, ModeActive, "")
	again := waitFor(t, status, func(s Status) bool { return s.Mode == ModeActive && s.State == "connected" })
	if again.Conn <= first.Conn {
		t.Fatalf("the link after the switch back is %d, the one before it %d", again.Conn, first.Conn)
	}
}

func messageHub(t *testing.T, drop <-chan struct{}, kind string, accept func(int32, Message)) *httptest.Server {
	t.Helper()
	var links atomic.Int32
	srv, _ := memoryFakeHub(t, func(c *websocket.Conn) {
		n := links.Add(1)
		if n == 1 {
			go func() {
				<-drop
				c.CloseNow()
			}()
		}
		for {
			_, b, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var m Message
			if json.Unmarshal(b, &m) == nil && m.Type == kind {
				accept(n, m)
			}
		}
	})
	return srv
}

func sampleAttention(rev string) Attention {
	return Attention{Rev: rev, NeedsYou: 1, WebURL: "https://hub.example.com/persona", Items: []AttentionItem{{
		MachineID: "laptop", SessionID: "s-1", Title: "Fix the login redirect", Place: "Laptop · web › 2", Kind: "permission",
		Detail: "Bash: npm test", Notify: true, InteractionID: "ix-1", Since: "2026-11-09T07:00:00Z", Route: "/s/laptop/s-1"}}}
}

// Active mode: persona-link asks for the summary in its hello, puts each one the hub sends into its status (a message
// type it does not know changes nothing), and forgets it when the link goes: a list of the last link never shows on
// the next.
func TestLinkPutsTheSummaryInItsStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		drop := make(chan struct{})
		hellos := make(chan Message, 4)
		var links atomic.Int32
		handler, _ := fakeHubHandler(func(c *websocket.Conn, hello Message) {
			hellos <- hello
			if links.Add(1) == 1 { // the first link only
				sendJSON(t, c, `{"type":"queue_depth","depth":3}`)
				a := sampleAttention("r1")
				b, _ := json.Marshal(Message{Type: "attention", Attention: &a})
				sendJSON(t, c, string(b))
				<-drop
				return
			}
			drainTestLink(context.Background(), c)
		})
		ch := runAgainst(t, memoryServer(t, handler), "jd_x", Options{})
		s := waitFor(t, ch, func(s Status) bool { return s.Attention != nil })
		if s.State != "connected" || s.Attention.Rev != "r1" || s.Attention.NeedsYou != 1 || len(s.Attention.Items) != 1 ||
			s.Attention.Items[0] != sampleAttention("r1").Items[0] || s.Attention.WebURL != "https://hub.example.com/persona" {
			t.Fatalf("status %+v", s)
		}
		if hello := <-hellos; !slices.Contains(hello.Features, FeatureAttention) {
			t.Fatalf("hello %+v does not ask for the summary", hello)
		}
		close(drop)
		s = waitFor(t, ch, inState("waiting"))
		if s.Attention != nil {
			t.Fatalf("the summary outlived its link: %+v", s.Attention)
		}
		s = waitFor(t, ch, inState("connected")) // the next link
		if s.Attention != nil {
			t.Fatalf("a new link starts with the last one's summary: %+v", s.Attention)
		}
	})
}

// postRaw posts body to the attention endpoint with token, as it is, and returns the status.
func (h *hubSide) postRaw(token string, body []byte) int {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.base+ConnectorAttentionPath, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := h.client.Do(req)
	requireNoError(h.t, err)
	defer resp.Body.Close()
	return resp.StatusCode
}

// infoOf is the connector's info as the hub reads it with token.
func (h *hubSide) infoOf(token string) ConnectorInfo {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, h.base+ConnectorInfoPath, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := h.client.Do(req)
	requireNoError(h.t, err)
	defer resp.Body.Close()
	var info ConnectorInfo
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&info) != nil {
		h.t.Fatalf("info: HTTP %d", resp.StatusCode)
	}
	return info
}

// pairedConnector is a connector paired with tokenA, and the hub's side of it.
func pairedConnector(t *testing.T) (*connector, *hubSide) {
	t.Helper()
	c := startConnector(t, newFakeNode(t).path, Options{})
	fp, code := c.invite(t)
	h := hubFor(t, c.addr, fp)
	r := h.pair(code, tokenA)
	requireThat(t, r.status == http.StatusOK, "pair: %+v", r)
	return c, h
}

// Passive mode: the connector says in its info that it takes the summary and which one it holds; only the paired hub
// may post one, within the cap; it goes with the credential when another hub pairs.
func TestPassiveTakesTheSummary(t *testing.T) {
	c, h := pairedConnector(t)
	if info := h.infoOf(tokenA); !slices.Contains(info.Features, FeatureAttention) || info.AttentionRev != "" {
		t.Fatalf("info before a summary %+v", info)
	}

	a := sampleAttention("r1")
	if r := h.do(http.MethodPost, ConnectorAttentionPath, "", a); r.status != http.StatusUnauthorized {
		t.Fatalf("without the credential: %+v", r)
	}
	requireEqual(t, h.do(http.MethodPost, ConnectorAttentionPath, tokenA, Attention{NeedsYou: 1}).status, http.StatusBadRequest)
	big := sampleAttention("r-big")
	big.Items[0].Detail = strings.Repeat("x", AttentionBodyMax)
	requireEqual(t, h.do(http.MethodPost, ConnectorAttentionPath, tokenA, big).status, http.StatusBadRequest)
	// The whole body counts: white space past the cap, a second value or anything after the object is refused.
	short, _ := json.Marshal(Attention{Rev: "r-short", Items: []AttentionItem{}})
	padded := func(n int) []byte { return append(slices.Clone(short), bytes.Repeat([]byte(" "), n-len(short))...) }
	for name, body := range map[string][]byte{"white space past the cap": padded(AttentionBodyMax + 1),
		"two objects": append(slices.Clone(short), short...), "something after it": append(slices.Clone(short), []byte(" x")...)} {
		status := h.postRaw(tokenA, body)
		requireThat(t, status == http.StatusBadRequest, "%s: HTTP %d", name, status)
	}
	requireEqual(t, h.postRaw(tokenA, padded(AttentionBodyMax)), http.StatusNoContent)
	requireEqual(t, h.do(http.MethodGet, ConnectorAttentionPath, tokenA, nil).status, http.StatusNotFound)
	requireEqual(t, h.do(http.MethodPost, ConnectorAttentionPath, tokenA, a).status, http.StatusNoContent)
	c.waitLast(t, func(s Status) bool { return s.Attention != nil })
	if s := *c.last.Load(); s.State != "listening" || s.Attention.Rev != "r1" || s.Attention.Items[0] != a.Items[0] {
		t.Fatalf("status %+v", s)
	}
	requireEqual(t, h.infoOf(tokenA).AttentionRev, "r1")

	// Another hub pairs: the first one's summary goes with its credential.
	_, code := c.invite(t)
	requireEqual(t, h.pair(code, tokenB).status, http.StatusOK)
	c.waitLast(t, func(s Status) bool { return s.Attention == nil && s.State == "listening" })
}

// waitLast waits until the latest status is ok (waitFor takes the first one that is, which may be older).
func (c *connector) waitLast(t *testing.T, ok func(Status) bool) {
	t.Helper()
	eventually(t, func() bool { s := c.last.Load(); return s != nil && ok(*s) })
}

// A summary is dropped once the paired hub stopped coming in (it may have answered the cards meanwhile); the info says
// the connector holds none, so the hub posts it again when it is back.
func TestPassiveSummaryGoesStale(t *testing.T) {
	was := attentionStale
	attentionStale = 300 * time.Millisecond
	t.Cleanup(func() { attentionStale = was }) // after the connector's cleanup has stopped it
	c, h := pairedConnector(t)
	r := h.do(http.MethodPost, ConnectorAttentionPath, tokenA, sampleAttention("r1"))
	requireThat(t, r.status == http.StatusNoContent, "post: %+v", r)
	c.waitLast(t, func(s Status) bool { return s.Attention != nil })
	c.waitLast(t, func(s Status) bool { return s.Attention == nil && s.State == "listening" })
	info := h.infoOf(tokenA)
	requireThat(t, info.AttentionRev == "", "info after the summary went stale %+v", info)
}
