package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/voice/voicetest"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	extwire "github.com/nwverse/persona/sdk/go/wire"
)

// programManifest is the part of the package's manifest (persona-extension.json, one directory up the module) that
// the protocol's host reads: its contributions and permissions.
const programManifest = `{"manifest_version":1,"id":"voice","name":"Voice","version":"1.0.0",
	"engines":{"extension_protocol":1},"runtime":{"http":true,"command":"bin/voice"},
	"permissions":{"hub":["kb.read","agents.read","agents.control","machines.read","assistant.ask"],
		"network":["config:url:http","config:tts_url:http"]},
	"contributes":{"voice":[{"id":"voice","name":"Voice"}],"transcription":[{"id":"gpt-live","name":"GPT-Live"}],
		"events":[{"id":"runs","subscribe":["agent.changed"]}]}}`

// startProgram runs the program as the hub does (Program over the process protocol), initialized with form and the
// key, the hub's address and token and locale; its API is served as on the hub's socket. It returns the protocol's
// host (to send the hub's events), the program and the API's address.
func startProgram(t *testing.T, form string, hubURL, locale string) (*exttest.Host, *server, string) {
	t.Helper()
	var w io.Writer = io.Discard
	if os.Getenv("VOICE_TEST_LOG") != "" {
		w = os.Stderr
	}
	s := newServer(log.New(w, t.Name()+": ", 0))
	prog := s.program("1.0.0", json.RawMessage(programManifest))
	host := exttest.StartWith(t, []byte(programManifest), exttest.Serve(t, prog), func(p *extwire.InitializeParams) {
		p.Config = json.RawMessage(form)
		p.Secrets = map[string]string{"key": "sk-live"}
		p.Hub.URL, p.Hub.Token, p.Hub.Locale = hubURL, "hubtoken", locale
	})
	api := httptest.NewServer(prog.HTTP)
	t.Cleanup(api.Close)
	return host, s, api.URL
}

// The package as the hub runs it, against the stand-ins: its settings, key, hub token and language come from
// initialize; its API answers on the hub's socket; a bound call goes to the fake GPT-Live upstream and its runs to the
// fake hub. The upstream drops right after the first session started, and the call reconnects by itself (link
// reconnecting, then live: #16264's "existing clients reconnect"). The app's own socket drops too, and the app dials
// again with resume: the run it had is followed to its answer, which the hub's agent.changed, sent over the process
// protocol, brings at once (the 5 s look is off). The program calls no route its scoped token is refused.
func TestCallReconnectsAgainstStandIn(t *testing.T) {
	setVar(t, &lookEvery, time.Hour) // only the hub's events wake the runs
	hub := agentHub(t)
	hub.manual = true
	var sessions atomic.Int32
	var mu sync.Mutex
	delegations := 0
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		switch f["type"] {
		case "session.start":
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{}})
			if sessions.Add(1) == 1 {
				_ = c.Close(websocket.StatusGoingAway, "upstream restarts")
			}
		case "session.commentary.append":
			if f["delegation_id"] != nil || f["event_id"] != nil {
				return
			}
			mu.Lock()
			delegations++
			id := delegations
			mu.Unlock()
			delegate(u, c, fmt.Sprintf("dlg%d", id), content(f))
		}
	})
	host, prog, api := startProgram(t, fmt.Sprintf(`{"url":%q,"dialect":"live","models":["m1"]}`, up.url()), hub.server(t).URL, "en")

	// The API answers as the built-in's: info, the form's models.
	res, err := http.Get(api + "/info")
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	_ = json.NewDecoder(res.Body).Decode(&info)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || info["protocol"] != float64(2) || info["setup"] != nil {
		t.Fatalf("info %d %v", res.StatusCode, info)
	}

	a := dialAt(t, api, boundStart("a1", nil))
	ready := a.until(ofType("ready"))
	if ready["model"] != "custom/m1" {
		t.Fatalf("ready %v", ready)
	}
	a.until(func(f map[string]any) bool { return f["type"] == "link" && f["state"] == "reconnecting" })
	a.until(func(f map[string]any) bool { return f["type"] == "link" && f["state"] == "live" })
	if n := sessions.Load(); n < 2 {
		t.Fatalf("%d upstream sessions", n)
	}
	if got := up.next("session.start")["session"].(map[string]any)["instructions"].(string); !strings.Contains(got, "Claude Code") {
		t.Fatalf("instructions: %s", got)
	}

	a.send(map[string]any{"type": "text", "text": "run the whole test suite"})
	m := hub.waitSent(1)
	if !isVoiceID(m.ID) || m.Session != "a1" {
		t.Fatalf("sent %+v", m)
	}
	a.runStates(m.ID, runSent)
	_ = a.c.CloseNow() // the phone loses its connection

	// The app dials again and resumes the run it had.
	a = dialAt(t, api, boundStart("a1", map[string]any{"resume": map[string]any{"runs": []map[string]any{
		{"id": m.ID, "msg_ids": []string{m.ID}, "task": "run the whole test suite", "base_seq": 0,
			"started_at": stamp(time.Now().Add(-time.Second)), "state": runSent},
	}}}))
	a.until(ofType("ready"))
	waitFor(t, "the resumed run to follow its conversation", func() bool { return prog.pl.link.watched(linkKey{"m", "a1"}) })
	if prog.pl.link.language() != "en" {
		t.Fatalf("language %q, initialize said en", prog.pl.link.language())
	}
	// A call's first look comes on its tracker's first tick whatever lookEvery says: once it is over, with the look
	// off, nothing but the event below can read the run again.
	waitFor(t, "the resumed call's first look", func() bool { return lookedWithRuns(prog.pl) })

	// The turn ends: the hub tells the program over the protocol, as the manager hands an extension its events
	// (event.<topic>, extmgr's emit; the fake hub has no link of this program's: only this event can wake the run).
	hub.status("a1", "working")
	hub.add("a1", proto.Item{Role: "assistant", Kind: proto.KindText, Text: "All 212 tests passed."})
	hub.end("a1")
	ended := time.Now()
	if err := host.Hear("event.agent.changed", map[string]any{"machine_id": "m", "session_id": "a1", "ended": true}); err != nil {
		t.Fatal(err)
	}
	if got := content(up.nextMatch("the answer, said", func(f map[string]any) bool {
		return said(f) || f["type"] == "session.commentary.append" && strings.Contains(content(f), "All 212 tests passed")
	})); !strings.Contains(got, "All 212 tests passed") {
		t.Fatalf("said: %s", got)
	}
	if took := time.Since(ended); took > 2*time.Second {
		t.Fatalf("answered %v after the turn ended", took)
	}
	a.runStates(m.ID, runDone)
	if got := hub.otherRoutes(); len(got) != 0 {
		t.Fatalf("asked the hub %v", got)
	}
}

// Before initialize the API answers 503 (starting), not a plugin without its settings; initialize with settings that
// do not read fails, so the hub shows the extension's error.
func TestProgramBeforeAndAtInitialize(t *testing.T) {
	setVar(t, &readyWait, 50*time.Millisecond)
	prog := Program("1.0.0", json.RawMessage(programManifest), log.New(io.Discard, "", 0))
	api := httptest.NewServer(prog.HTTP)
	defer api.Close()
	res, err := http.Get(api.URL + "/info")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("before initialize: %d", res.StatusCode)
	}
	if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: extwire.InitializeParams{Config: json.RawMessage(`[1]`)}}, nil); err == nil {
		t.Fatal("settings that do not read were taken")
	}
}

// startedServer is the program's server initialized with form under ctx (as the SDK's Init does), its API, and a wait
// for every request to it to have returned (a call's and a job's handler returns once its loops are over).
func startedServer(t *testing.T, ctx context.Context, form, hubURL string) (*server, *httptest.Server, func(what string)) {
	t.Helper()
	s := newServer(log.New(io.Discard, "", 0))
	if err := s.start(ctx, extwire.InitializeParams{Config: json.RawMessage(form), Secrets: map[string]string{"key": "k"},
		Hub: extwire.HubInfo{URL: hubURL, Token: "hubtoken", Locale: "en"}}); err != nil {
		t.Fatal(err)
	}
	var inflight sync.WaitGroup
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inflight.Add(1)
		defer inflight.Done()
		s.ServeHTTP(w, r)
	}))
	t.Cleanup(api.Close)
	returned := func(what string) {
		t.Helper()
		done := make(chan struct{})
		go func() { inflight.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: a handler is still running", what)
		}
	}
	return s, api, returned
}

// When initialize's context ends (the hub stops the extension), every open call ends with it: quiet ones too, which
// sit in their read of the app's socket. Each closes the app's socket, its runs and speaker end, its listener of the
// hub's events goes, and none is counted any more. Calls the apps open while it ends are ended as well, and a socket
// asked for after it is answered 503.
func TestCancellingInitializeEndsOpenCalls(t *testing.T) {
	hub := agentHub(t)
	up := boundUpstream(t, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, api, returned := startedServer(t, ctx, fmt.Sprintf(`{"url":%q,"models":["m1"]}`, up.url()), hub.server(t).URL)
	var apps []*app
	for range 2 {
		a := dialAt(t, api.URL, boundStart("a1", nil))
		a.until(ofType("ready"))
		apps = append(apps, a)
	}
	if n := s.pl.active.Load(); n != 2 {
		t.Fatalf("%d calls open", n)
	}
	// More calls dial in while the extension stops.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(api.URL, "http")+"/ws", nil)
			if err != nil {
				return // refused: the extension had stopped
			}
			defer c.CloseNow()
			b, _ := json.Marshal(boundStart("a1", nil))
			_ = c.Write(t.Context(), websocket.MessageText, b)
			for {
				if _, _, err := c.Read(t.Context()); err != nil {
					return // the call ended
				}
			}
		}()
	}
	cancel()
	waitFor(t, "every call to end", func() bool { return s.pl.active.Load() == 0 })
	wg.Wait() // the late calls' sockets closed, or were refused
	returned("every call's handler")
	for i, a := range apps {
		select {
		case _, open := <-a.frames:
			for open {
				_, open = <-a.frames
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("call %d: the app's socket stays open", i+1)
		}
	}
	s.pl.link.mu.Lock()
	listeners, subs := len(s.pl.link.listeners), len(s.pl.link.subs)
	s.pl.link.mu.Unlock()
	if listeners != 0 || subs != 0 {
		t.Fatalf("%d listeners, %d watches left", listeners, subs)
	}
	open := 0
	s.pl.open.Range(func(any, any) bool { open++; return true })
	if open != 0 {
		t.Fatalf("%d calls still listed open", open)
	}
	_, res, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(api.URL, "http")+"/ws", nil)
	if err == nil || res == nil || res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a call after the stop: %v %v", res, err)
	}
}

// A meeting transcription job ends with initialize's context as a call does, and one asked for after it is 503.
func TestCancellingInitializeEndsTranscriptionJobs(t *testing.T) {
	trFast(t)
	live := voicetest.NewLive(t, voicetest.Script{Sentences: trScript})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, api, returned := startedServer(t, ctx, fmt.Sprintf(`{"url":%q,"models":["m1"]}`, live.URL()), "http://127.0.0.1:1")
	srv := &httptest.Server{URL: api.URL}
	tc := startTr(t, srv, liveStart())
	tc.next(extwire.TFReady)
	cancel()
	select {
	case <-tc.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the job's socket stays open")
	}
	returned("the job's loop")
	_, res, err := dialTr(t, srv, TranscriptionContribution, http.Header{extwire.HeaderRole: {roleFull}})
	if err == nil || res == nil || res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a job after the stop: %v %v", res, err)
	}
}

// A call's and a job's context ends with the extension's even when no list of open calls holds it (one that begins as
// endOpenCalls has passed it): one made before the end ends with it, one made after it is over from the start, and
// neither ends with its request.
func TestCallContextEndsWithTheExtension(t *testing.T) {
	stop, end := context.WithCancel(t.Context())
	pl := New(Config{}, "http://127.0.0.1:1", "", log.New(io.Discard, "", 0))
	pl.stop = stop
	reqCtx, reqDone := context.WithCancel(t.Context())
	r := httptest.NewRequest("GET", "/ws", nil).WithContext(reqCtx)
	before, cancel := pl.callContext(r)
	defer cancel()
	reqDone()
	if before.Err() != nil {
		t.Fatal("a call ended with its request")
	}
	end()
	select {
	case <-before.Done():
	case <-time.After(time.Second):
		t.Fatal("a call made before the extension stopped outlives it")
	}
	after, cancel2 := pl.callContext(httptest.NewRequest("GET", "/ws", nil))
	defer cancel2()
	if after.Err() == nil {
		t.Fatal("a call made after the extension stopped runs")
	}
}

// The manager hands a program the hub's events as event.<topic> (extmgr's emit), which the SDK gives the "event"
// namespace with the topic as the method: agent.changed reaches the link only that way. Another topic, and the bare
// topic no manager sends, are ignored.
func TestProgramHearsAgentChangedAsTheManagerSendsIt(t *testing.T) {
	out := &lockedLog{}
	s := newServer(log.New(out, "", 0))
	prog := s.program("1.0.1", json.RawMessage(programManifest))
	hub := agentHub(t)
	host := exttest.StartWith(t, []byte(programManifest), exttest.Serve(t, prog), func(p *extwire.InitializeParams) {
		p.Config = json.RawMessage(`{"url":"ws://127.0.0.1:1/v1/live","dialect":"live","models":["m1"]}`)
		p.Secrets = map[string]string{"key": "sk-live"}
		p.Hub.URL, p.Hub.Token, p.Hub.Locale = hub.server(t).URL, "hubtoken", "en"
	})
	<-s.ready
	const heard = "hub link: agent.changed events come"
	change := map[string]any{"machine_id": "m", "session_id": "a1", "ended": true}
	for _, ignored := range []string{"event.agent.needs_you", "agent.changed"} {
		if err := host.Hear(ignored, change); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond) // events are handed over in their own goroutines
	if strings.Contains(out.String(), heard) {
		t.Fatalf("an event other than event.agent.changed reached the link:\n%s", out)
	}
	if err := host.Hear("event.agent.changed", change); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "event.agent.changed to reach the link", func() bool { return strings.Contains(out.String(), heard) })
}

// lookedWithRuns says whether an open call follows runs and its tracker has looked at the hub once (asked on the
// tracker's own loop, as its ops are).
func lookedWithRuns(pl *Plugin) bool {
	looked := false
	pl.open.Range(func(k, _ any) bool {
		c := k.(*conversation)
		if c.runs == nil {
			return true
		}
		answer := make(chan bool, 1)
		select {
		case c.runs.ops <- func() { answer <- len(c.runs.runs) > 0 && !c.runs.last.IsZero() }:
		case <-time.After(time.Second):
			return true
		}
		select {
		case looked = <-answer:
		case <-time.After(time.Second):
		}
		return !looked
	})
	return looked
}
