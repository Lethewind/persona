package voice

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
	"github.com/nwverse/persona/sdk/go/ext"
	extwire "github.com/nwverse/persona/sdk/go/wire"
)

// ExtensionID is the extension's id: the built-in's, which the package takes over.
const ExtensionID = "voice"

// Plugin serves the voice extension's HTTP API on the hub's socket.
type Plugin struct {
	cfg    Config
	cat    *catalog
	hub    *hubClient
	link   *hubLink // what the conversations hear of the hub between their looks (hublink.go)
	logger *log.Logger
	active atomic.Int32 // open conversations: a redeploy waits for 0 (GET /health)
	// toolless are the providers (by id) whose service refused the function tools of an auto provider's session start
	// (Provider.Tools unset, #1420): their sessions go without them from then on, for as long as the plugin runs.
	toolless sync.Map
	calls    atomic.Int64 // the calls taken since it started: a call's id in the log (calllog.go)
	speaks   atomic.Int64 // the texts read aloud since it started: a read-aloud's id in the log (speak.go)
	// heard is what the last good tone read answered (tone.go): whether any card was saved, and the assistant's name
	// read-aloud speaks as.
	heard atomic.Pointer[heard]
	// stop ends with the extension (initialize's ctx): every call and transcription job ends with it (callContext);
	// open are the calls under way, ended when the extension stops (endOpenCalls).
	stop context.Context
	open sync.Map // *conversation
	// avatarCalls are the calls that negotiated the avatar, by their video socket's token (avatar_stage.go), and
	// avatarDial opens an avatar session (avatar_livekit.go; tests put a fake in its place).
	avatarCalls sync.Map // string -> *conversation
	avatarDial  avatarDialer
	// posters is the avatar's poster (avatar_poster.go; nil without an avatar).
	posters *avatarPosters
}

func New(cfg Config, hubURL, hubToken string, logger *log.Logger) *Plugin {
	c := cfg
	pl := &Plugin{cfg: c, cat: &catalog{cfg: &c, now: time.Now}, hub: newHubClient(hubURL, hubToken), logger: logger,
		stop: context.Background(), avatarDial: dialLiveKitAvatar}
	pl.link = newHubLink(pl.logf)
	pl.cat.logf = pl.logf
	pl.posters = newAvatarPosters(c.Avatar(), avatarPosterHTTP, pl.logf, pl.posterChanged)
	if pl.posters != nil {
		pl.posters.base = func() context.Context { return pl.stop } // Run sets stop: a request ends with the extension
	}
	return pl
}

func (pl *Plugin) logf(format string, args ...any) { pl.logger.Printf(format, args...) }

// endOpenCalls ends the calls still under way as the extension stops: the server does not wait for its WebSockets.
// Each call's context is the extension's too (callContext), which ends the rest: its read of the app's socket, its
// runs and its speaker return, and its own deferred close runs (the app's socket, its listener of the hub's events);
// a call that opens meanwhile is over as it begins.
func (pl *Plugin) endOpenCalls() {
	pl.open.Range(func(k, _ any) bool {
		c := k.(*conversation)
		c.ending("the extension stopped")
		c.shutdown()
		return true
	})
}

// callContext is the context of a call or a transcription job: the request's values but not its end (a WebSocket
// outlives the handler's return), ended with the extension (stop, initialize's ctx), so no call or job outlives it.
func (pl *Plugin) callContext(r *http.Request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	unhook := context.AfterFunc(pl.stop, cancel)
	if pl.stop.Err() != nil {
		cancel() // over already: AfterFunc would cancel it only on a goroutine of its own, a moment later
	}
	return ctx, func() { unhook(); cancel() }
}

// stopping says whether the extension is stopping: a socket asked for then is answered 503, not taken.
func (pl *Plugin) stopping(w http.ResponseWriter) bool {
	if pl.stop.Err() == nil {
		return false
	}
	writeHTTPJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "the voice extension is stopping", "code": "stopping"})
	return true
}

// refusesTools: provider id's service refused the function tools (toolless).
func (pl *Plugin) refusesTools(id string) bool {
	_, ok := pl.toolless.Load(id)
	return ok
}

// forgoTools remembers that provider id's service refuses the function tools; false when that was known already.
func (pl *Plugin) forgoTools(id string) bool {
	_, known := pl.toolless.LoadOrStore(id, struct{}{})
	return !known
}

// Handler is the plugin's API (docs/extensions/extensions.md "Voice"): /health, /info, /models, /voices, /speak, /ws,
// /avatar/ws, /avatar/poster. The SDK answers GET /health on the hub's socket itself (ext.ServeHTTP); this one is the
// built-in's, for the tests.
func (pl *Plugin) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeHTTPJSON(w, http.StatusOK, map[string]any{"ok": true, "conversations": pl.active.Load()})
	})
	mux.HandleFunc("GET /info", pl.serveInfo)
	mux.HandleFunc("POST /speak", pl.serveSpeak)
	mux.HandleFunc("GET /models", func(w http.ResponseWriter, r *http.Request) {
		models, def, err := pl.cat.models(r.Context(), pl.logf)
		if err != nil {
			writeHTTPJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeHTTPJSON(w, http.StatusOK, map[string]any{"models": models, "default": def})
	})
	mux.HandleFunc("GET /voices", func(w http.ResponseWriter, r *http.Request) {
		model := r.URL.Query().Get("model")
		if model != "" {
			if _, _, ok := splitModel(model); !ok {
				writeHTTPJSON(w, http.StatusBadRequest, map[string]any{"error": "bad model id"})
				return
			}
		}
		v, err := pl.cat.voices(r.Context(), model)
		if err != nil {
			status, out := http.StatusBadGateway, map[string]any{"error": err.Error()}
			switch {
			case errors.Is(err, errNoProvider):
				status = http.StatusNotFound
			case errors.Is(err, errNoUpstream):
				status, out["code"] = http.StatusServiceUnavailable, codeNoUpstream
			}
			writeHTTPJSON(w, status, out)
			return
		}
		writeHTTPJSON(w, http.StatusOK, v)
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		if pl.stopping(w) {
			return
		}
		// Only the hub reaches this socket (the SDK's, 0600), and it has checked the app.
		// Validate caller role before upgrading to WebSocket (docs/assistant/voice.md "Permissions").
		role, ok := callerRole(r, roleFull, roleExtension)
		if !ok {
			writeHTTPJSON(w, http.StatusForbidden, map[string]any{"error": "caller role is not allowed for voice sessions", "code": codeForbidden})
			return
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		c.SetReadLimit(1 << 20)
		// Who is calling, as the hub found it (docs/extensions/extensions.md "The caller on forwarded requests"): the role decides the tools, the
		// language the words the model is told.
		lang := i18n.Resolve(r.Header.Get(extwire.HeaderLang))
		ctx, cancel := pl.callContext(r)
		defer cancel()
		// No device: the calls going on now are the assistant manager's registry, which no extension scope opens
		// (live_call.go), so the package reports none.
		pl.converse(ctx, c, role, lang, "")
	})
	mux.HandleFunc("GET /avatar/ws", pl.serveAvatarVideo)      // a call's avatar video (avatar_stage.go)
	mux.HandleFunc("GET /avatar/poster", pl.serveAvatarPoster) // the avatar's poster (avatar_poster.go)
	pl.transcriptionRoutes(mux)                                // meeting transcription (transcribe.go)
	return mux
}

// roleExtension is X-Persona-Role of another extension calling the voice API.
const roleExtension = "extension"

// roleHeaderValues returns all values sent for X-Persona-Role, including any non-canonical map keys.
func roleHeaderValues(h http.Header) []string {
	roles := h.Values(extwire.HeaderRole)
	var merged []string
	for k, vals := range h {
		if k == extwire.HeaderRole || !strings.EqualFold(k, extwire.HeaderRole) {
			continue
		}
		if merged == nil {
			merged = append([]string(nil), roles...)
		}
		merged = append(merged, vals...)
	}
	if merged != nil {
		return merged
	}
	return roles
}

// callerRole validates X-Persona-Role against allowed single-value roles, failing closed on
// multi-value, explicit empty/whitespace, comma-joined, or unexpected role headers.
// An absent header preserves direct trusted socket calls and returns ("", true).
func callerRole(r *http.Request, allowed ...string) (string, bool) {
	roles := roleHeaderValues(r.Header)
	if len(roles) == 0 {
		return "", true
	}
	if len(roles) != 1 {
		return "", false
	}
	role := strings.TrimSpace(roles[0])
	if role == "" {
		return "", false
	}
	for _, want := range allowed {
		if role == want {
			return role, true
		}
	}
	return "", false
}

func writeHTTPJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Run is the extension's program: the process protocol on stdin and stdout (ext.Main), the API on the hub's socket.
func Run(ctx context.Context, version string, manifest json.RawMessage) error {
	if ext.Env().Socket == "" && !(len(os.Args) > 1 && os.Args[1] == "manifest") { // `voice manifest` needs none
		return errors.New("PERSONA_EXTENSION_SOCKET is not set: this runs under the Persona hub as its voice extension (runtime.http)")
	}
	ext.Main(Program(version, manifest, log.New(os.Stderr, "", 0)))
	return nil
}

// Program is the extension program: initialize makes the plugin of its settings, secrets, hub token and language
// (start), the hub's agent.changed events go to its link, and its API is served on the hub's socket (503 until
// initialize is done).
func Program(version string, manifest json.RawMessage, logger *log.Logger) ext.Program {
	return newServer(logger).program(version, manifest)
}

func newServer(logger *log.Logger) *server {
	return &server{ready: make(chan struct{}), logger: logger}
}

func (s *server) program(version string, manifest json.RawMessage) ext.Program {
	return ext.Program{
		ID: ExtensionID, Version: version, Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			return nil, s.start(ctx, init.InitializeParams)
		},
		// The manager hands a program the hub's events as event.<topic> (extmgr's emit), which the SDK gives the "event"
		// namespace with the topic as the method (docs/extensions/extensions.md "Events").
		Namespaces: map[string]ext.Handler{"event": s.event},
		HTTP:       s,
	}
}

// server is the program around the plugin initialize makes.
type server struct {
	logger *log.Logger
	ready  chan struct{} // closed once pl is set
	pl     *Plugin
	api    http.Handler
}

// readyWait is how long a request waits for initialize before it is answered 503.
var readyWait = 10 * time.Second

// start makes the plugin of what initialize says (once: the SDK calls Init once a process).
func (s *server) start(ctx context.Context, p extwire.InitializeParams) error {
	cfg, err := FromSettings(p.Config, p.Secrets)
	if err != nil {
		return err
	}
	hubURL, hubToken := p.Hub.URL, p.Hub.Token
	if hubURL == "" { // a hub from before initialize said it: its environment does
		env := ext.Env()
		hubURL, hubToken = env.HubURL, env.HubToken
	}
	logger := s.logger
	if hubURL == "" || hubToken == "" {
		logger.Printf("no hub token: grant the extension its hub scopes (permissions.hub); calls cannot reach the conversations meanwhile")
	}
	pl := New(cfg, hubURL, hubToken, logger)
	pl.stop = ctx
	pl.link.setLanguage(p.Hub.Locale)
	for _, up := range cfg.Providers {
		logger.Printf("provider %s: %s dialect", up.ID, up.Dialect)
	}
	if cfg.Setup != "" {
		// It runs all the same: a conversation is refused with no_upstream.
		logger.Printf("no realtime voice service yet (missing: %s): set its address and key in the extension's settings", cfg.Setup)
	}
	for _, w := range cfg.Warnings {
		logger.Printf("config: %s", w)
	}
	if tts := cfg.TTS(); tts.Configured() {
		logger.Printf("tts: enabled (model %s, key set: %t)", tts.Model(), tts.Key() != "")
	}
	if av := cfg.Avatar(); av.Configured() {
		logger.Printf("avatar: enabled (%s dialect, %d@%d, key set: %t)", av.dialect, av.maxSide, av.fps, av.key != "")
		pl.posters.refresh() // its poster, asked again from nothing each start: a settings change restarts the extension
	}
	if cfg.ArchiveMachine != "" {
		logger.Printf("archive: archive_machine is set, but the package writes no call archive (no extension scope writes a computer's files)")
	}
	s.pl, s.api = pl, pl.Handler()
	close(s.ready)
	go func() {
		<-ctx.Done()
		pl.endOpenCalls()
	}()
	return nil
}

// event takes the hub's events (namespace event, the topic as the method): agent.changed goes to the link, any other
// topic is not this program's.
func (s *server) event(_ context.Context, method string, params json.RawMessage) (any, error) {
	select {
	case <-s.ready:
	default:
		return nil, nil // before initialize: nothing listens yet
	}
	if method == eventAgentChanged {
		s.pl.link.agentChanged(params)
	}
	return nil, nil
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t := time.NewTimer(readyWait)
	defer t.Stop()
	select {
	case <-s.ready:
	case <-r.Context().Done():
		return
	case <-t.C:
		writeHTTPJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "the voice extension is starting", "code": "starting"})
		return
	}
	s.api.ServeHTTP(w, r)
}

// avatarCallParam is the video socket's query parameter that names its call (GET /avatar/ws?call=<ready.avatar.token>).
// Not "token": that one is the hub's credential in a query (a browser's WebSocket cannot send a header), and the hub
// and the extension manager take it off before a request reaches the extension.
const avatarCallParam = "call"

// serveAvatarVideo is GET /avatar/ws?call=…: the video socket of the call whose ready.avatar.token it names
// (docs/assistant/voice.md "Avatar"). The extension writes the avatar's H.264 access units to it; frames from the app
// are read and dropped. A newer socket of the same call closes it, and so does the call's end. The call's token is a
// capability: it is never logged.
func (pl *Plugin) serveAvatarVideo(w http.ResponseWriter, r *http.Request) {
	if _, ok := callerRole(r, roleFull, roleExtension); !ok {
		writeHTTPJSON(w, http.StatusForbidden, map[string]any{"error": "caller role is not allowed for voice sessions", "code": codeForbidden})
		return
	}
	call := r.URL.Query().Get(avatarCallParam)
	v, ok := pl.avatarCalls.Load(call)
	if call == "" || !ok {
		writeHTTPJSON(w, http.StatusNotFound, map[string]any{"error": "no call with that avatar token", "code": codeAvatarNotFound})
		return
	}
	c := v.(*conversation)
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	conn.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	out := newAvatarVideoOut(conn)
	if !c.avatarAttach(out) {
		_ = conn.Close(websocket.StatusNormalClosure, "voice session ended")
		return
	}
	go out.run(ctx)
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			break
		}
	}
	c.avatarDetach(out)
	out.close(websocket.StatusNormalClosure, "")
}
