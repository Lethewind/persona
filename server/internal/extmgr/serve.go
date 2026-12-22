package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/uistream"
	"github.com/nwverse/persona/server/internal/extmgr/guestdm"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// How the manager runs this code: Run starts what the hub used to start (hub.go's start, in the same order), the
// routes are served over the hub's relay (Accept), the hub's calls and events come in through Request and Event, and
// the assistant's app.calls that are this code's through AppCall.

// AnswerLocalAssistant answers an in-process extension call using the assistant's common handler.
func AnswerLocalAssistant(ctx context.Context, answer rpc.Handler, method string, params json.RawMessage) (json.RawMessage, error) {
	if method == devicewire.MethodTerminalOutput {
		return nil, &rpc.Error{Code: "forbidden", Message: "terminal output admission requires the hub connection"}
	}
	out, err := answer(ctx, method, params)
	if err != nil {
		return nil, err
	}
	if raw, ok := out.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(out)
}

// Run starts the extensions, connectors and bots and runs their loops until ctx ends; then it stops the programs.
func (h *Manager) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	telemetry.Names(h.scrubNames) // telemetry's free text hides the computers' names too, through the shutdown
	defer telemetry.Names(nil)
	defer h.shutdown()
	defer cancel()
	if h.opts.ModuleAliasesChanged != nil {
		defer h.opts.ModuleAliasesChanged()
	}
	defer close(h.stopped)
	h.ctx = ctx
	h.refreshLocalDRQuarantine(ctx)
	h.roleMemberApplied.Store(h.isMember())
	h.startMail()
	h.initAgents()
	h.startConnectorGate(ctx) // the connectors' registry, with the gate's rules: connector_gate and the user's own
	h.migrateWeChatState(ctx) // into the channels' state before the assistant and the WeChat program read it
	h.startBots(ctx)
	go h.runLoop(ctx, h.agentsLoop)
	go h.runLoop(ctx, h.orcaBotsLoop) // the computers' Orca bots as Agents → Bots sources (orcabots.go)
	go h.runLoop(ctx, h.inboxLoop)
	go h.runLoop(ctx, h.noLockLoop)
	go h.runLoop(ctx, h.extensionLeaseLoop)
	h.extensions = newExtensionsWith(h.cfg.dir, h.cfg.extensionConfigs(h.logf), h.logf, h)
	h.extensions.processCtx, h.extensions.stopProcesses = context.WithCancel(context.WithoutCancel(ctx))
	h.extensions.stats.redact = h.redactOwnSecrets
	h.startTokenRecord(ctx) // before any extension starts with a token (extension_scopes.go)
	h.startConnectors(ctx)  // the extensions' connectors join here (attachExtensions)
	h.startRecordingBridges()
	h.startExtensions(ctx)
	h.startSpacesMigration(ctx) // existing users only; an installed/disabled choice wins
	h.startSubscriptions(ctx)   // after the connectors it pulls from
	go h.runLoop(ctx, h.extensionUpgradeLoop)
	go h.runLoop(ctx, func(ctx context.Context) { h.extensionMetricsLoop(ctx, metricsFlushCheckEvery) })
	// The schedule loop is tracked with its dispatches so shutdown joins their fenced finishes
	// before Run returns and the outer manager releases its store/lease (#13402 review).
	if h.schedules != nil {
		h.schedules.runWG.Add(1)
		go func() {
			defer h.schedules.runWG.Done()
			h.runLoop(ctx, h.scheduleLoop) // arm/pause extension jobs with the registry (#13402); waits for h.started itself
		}()
	} else {
		go h.runLoop(ctx, h.scheduleLoop)
	}
	go h.runLoop(ctx, h.pageLoop)
	go h.runLoop(ctx, h.extTerminalLoop)
	go h.runLoop(ctx, h.sentLedgerLoop)
	go h.runLoop(ctx, h.larkSyncLoop)     // the Lark user sync's daily runs (larksync_host.go)
	_ = h.larkMeeting()                   // register the Lark meeting minutes handler synchronously before loops run
	go h.runLoop(ctx, h.larkMeetingStart) // the Lark meeting service (larkmeeting_host.go)
	go h.runLoop(ctx, h.meetingsStart)    // the meetings booked ahead, at any provider (meetings_api.go)
	h.apiMux = http.NewServeMux()
	h.registerRoutes(h.apiMux)
	for _, id := range h.opts.BuiltinModuleAliases {
		h.waitForAlias(ctx, id)
	}
	h.publishReady()
	if h.opts.ModuleAliasesChanged != nil {
		h.opts.ModuleAliasesChanged()
	}
	h.sendReport()
	go h.runLoop(ctx, func(context.Context) { h.inboxManagerConnected() })
	<-ctx.Done()
	return nil
}

func (h *Manager) publishReady() {
	h.moduleUpdates.Lock()
	defer h.moduleUpdates.Unlock()
	h.syncGitHubConnector()
	h.syncMailConnector()
	close(h.started)
	h.tracksChanged()
}

func (h *Manager) shutdown() {
	// Stop the scheduler admitting new claims at once; the canceled ctx also ends in-flight
	// schedule.run calls. The loop and every dispatch are joined below after the programs are
	// stopped, so each run's fenced finish (which releases the lease and writes the record on a
	// detached budget) completes before Run returns and the outer manager closes the store.
	if h.schedules != nil {
		h.schedules.beginShutdown()
	}
	h.stopIMessageProviderForShutdown() // the approved package's Messages bridge loop stops and clears with the manager
	h.stopIPhoneFollowups()
	if h.extensions != nil {
		h.extensions.agentSkillsState.stop() // no round tried again by a manager that is going (agent_skills.go)
	}
	h.pageDropExtension("")
	h.extTerminalDropExtension("")
	h.webBundleUses.cancel("")
	if h.extensions != nil {
		if h.extensions.stopProcesses != nil {
			defer h.extensions.stopProcesses()
		}
		h.DrainExtensions(context.Background(), ExtensionDrainRequest{Reason: "manager_shutdown", TimeoutMS: int(shutdownDrainGrace.Milliseconds())})
	}
	h.stopExtensions()
	h.closeSessionBridge()
	h.closeAudioBridge()
	h.closeTranscriptionBridge()
	h.stopCollab() // the group turns in flight (collab_host.go)
	if h.schedules != nil {
		h.schedules.waitRuns() // join the schedule loop and all dispatched runs through their fenced finishes
	}
	h.pageStopDelivery()
}

// stopExtensions stops every program (the manager is going: its children go with it). Each stopped run's token is
// revoked as it stops (startToken.release, #18405); the record's writes are flushed before this returns, so a manager
// that stops records them as stopped rather than leaving them to its next start (revokeLastRun, manager_restart).
func (h *Manager) stopExtensions() {
	ps := h.extensions
	if ps == nil {
		return
	}
	ps.mu.Lock()
	procs := make([]*hubExtension, 0, len(ps.byID))
	for _, hp := range ps.byID {
		procs = append(procs, hp)
	}
	ps.mu.Unlock()
	var wg sync.WaitGroup
	for _, hp := range procs {
		wg.Go(func() {
			defer h.containPanic()
			hp.stop()
		})
	}
	wg.Wait()
	h.extTokens.flush()
}

// Started is closed once Run has started everything.
func (h *Manager) Started() <-chan struct{} { return h.started }

func (h *Manager) Stopped() <-chan struct{} { return h.stopped }

func (h *Manager) Available() bool { return h.startedNow() }

func (h *Manager) runLoop(ctx context.Context, loop func(context.Context)) {
	defer h.containPanic()
	loop(ctx)
}

func (h *Manager) containPanic() {
	if failure := recover(); failure != nil {
		h.logf("extension host call panicked (%T)\n%s", failure, debug.Stack())
	}
}

func (h *Manager) startedNow() bool {
	select {
	case <-h.started:
		select {
		case <-h.stopped:
			return false
		default:
			return true
		}
	default:
		return false
	}
}

// ready waits for Run to have started everything (a call that comes in first, right as the manager starts).
func (h *Manager) ready(ctx context.Context) bool {
	select {
	case <-h.started:
		return h.startedNow()
	case <-h.stopped:
		return false
	case <-ctx.Done():
		return false
	}
}

// routes are the routes the hub relays here (extwire.Routes), as the hub had them.
func (h *Manager) registerRoutes(api *http.ServeMux) {
	h.botRoutes(api)
	h.larkMeetingJoinRoutes(api) // the meeting the owner sends the bot into (bots_meeting_join.go)
	h.meetingsRoutes(api)        // the meetings the assistant joins and books, at any provider (meetings_api.go)
	h.todoConfirmationRoutes(api)
	h.agentRoutes(api)
	h.connectorRoutes(api)
	h.extensionRoutes(api)
	h.webBundleRoutes(api)
	h.notificationCategoryRoutes(api)
	h.speechSetupRoutes(api)
	h.textLookupRoutes(api)
	h.messagingRoutes(api)
	h.adminExtensionRoutes(api) // with the old /api/v1/admin/plugins paths
	h.subscriptionRoutes(api)
	h.inboxTwinSettingsRoutes(api)
	h.collabRoutes(api) // multi-agent group collaboration (collab_host.go)
	h.avatarRoutes(api)
	h.mapTileRoutes(api)
	h.larkDocsRoutes(api)        // a Feishu document for the native reader, through lark-cli (lark_docs.go)
	h.aggregateCursorRoutes(api) // read-only, off unless assistant.aggregate_cursor is on
	api.HandleFunc("POST /api/v1/error-reports", h.postErrorReports)
	api.HandleFunc("POST /api/v1/telemetry/web", h.postWebTelemetry) // the web app's own timings (web_telemetry.go)
	// the apps' Sentry SDK envelopes, forwarded to the operator's backend (sdk_envelope.go)
	api.HandleFunc("POST /api/v1/telemetry/envelope", h.postSDKEnvelope)
	withMachine := func(fn func(http.ResponseWriter, *http.Request, *Machine)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			m := h.localMachine(r.PathValue("mid"))
			if m == nil {
				writeErr(w, http.StatusNotFound, errors.New("unknown machine"))
				return
			}
			fn(w, r, m)
		}
	}
	api.HandleFunc("GET /api/v1/machines/{mid}/desktop", withMachine(h.getDesktop)) // a Linux desktop's VNC (desktop.go)
	api.HandleFunc("GET /api/v1/machines/{mid}/desktop/helper", withMachine(h.getDesktopHelper))
	api.HandleFunc("POST /api/v1/machines/{mid}/desktop/helper", withMachine(h.postDesktopHelper))
	api.HandleFunc("GET /api/v1/machines/{mid}/computer", withMachine(h.getComputer))
	api.HandleFunc("PUT /api/v1/machines/{mid}/computer", withMachine(h.putComputer))
	api.HandleFunc("POST /api/v1/machines/{mid}/computer/{action}", withMachine(h.postComputerJob))
	api.HandleFunc("GET /api/v1/machines/{mid}/computer/clipboard", withMachine(h.computerClipboard))
	api.HandleFunc("POST /api/v1/machines/{mid}/computer/clipboard", withMachine(h.computerClipboard))
	api.HandleFunc("POST /api/v1/machines/{mid}/computer/phone-screen", withMachine(h.computerPhoneScreen))
	api.HandleFunc("GET /api/v1/machines/{mid}/computer/apps", withMachine(h.getComputerApps))
	api.HandleFunc("DELETE /api/v1/machines/{mid}/computer/apps/{bundle}", withMachine(h.deleteComputerApp))
	api.HandleFunc("DELETE /api/v1/machines/{mid}/computer/apps/revoke/{bundle}", withMachine(h.revokeComputerApp))
	api.HandleFunc("GET /api/v1/machines/{mid}/browser", withMachine(h.getBrowser))
	api.HandleFunc("PUT /api/v1/machines/{mid}/browser", withMachine(h.putBrowser))
	api.HandleFunc("POST /api/v1/machines/{mid}/browser/{action}", withMachine(h.postBrowserJob))
	api.HandleFunc("GET /api/v1/machines/{mid}/browser/cookies", withMachine(h.browserCookies))
	api.HandleFunc("POST /api/v1/machines/{mid}/browser/cookies", withMachine(h.browserCookies))
	api.HandleFunc("DELETE /api/v1/machines/{mid}/browser/cookies", withMachine(h.browserCookies))
	api.HandleFunc("POST /api/v1/machines/{mid}/browser/cookies/sync", withMachine(h.syncBrowserCookies))
	api.HandleFunc("GET /api/v1/machines/{mid}/iphone", withMachine(h.getIPhone))
	api.HandleFunc("PUT /api/v1/machines/{mid}/iphone", withMachine(h.putIPhone))
	api.HandleFunc("POST /api/v1/machines/{mid}/iphone/{action}", withMachine(h.postIPhoneJob))
	h.cloudMachineRoutes(api)
	h.codeIntelRoutes(api)
	api.HandleFunc("GET /api/v1/iphone", h.getIPhoneList)
	api.HandleFunc("PUT /api/v1/iphone/consent", h.putIPhoneConsent)
	api.HandleFunc("POST /api/v1/iphone/try", h.postIPhoneTry)
	if h.mail != nil {
		api.Handle("/api/v1/mail/", h.mail.Handler())
	} else {
		api.HandleFunc("/api/v1/mail/", func(w http.ResponseWriter, r *http.Request) {
			writeErr(w, http.StatusNotFound, errors.New("mail is not set up"))
		})
	}
}

func (h *Manager) SocketRelay(options Options) *Manager {
	if h != nil {
		return h
	}
	stopped := make(chan struct{})
	close(stopped)
	return &Manager{opts: options, stopped: stopped, cfg: &Config{}, guestDM: guestdm.NopService{}}
}

// assistantSocket hands one of assistantwire.SocketRoutes to the assistant in this process (Options.AssistantSocket).
func (h *Manager) assistantSocket(w http.ResponseWriter, r *http.Request) {
	if h.opts.AssistantSocket == nil {
		writeErr(w, http.StatusNotFound, errors.New(http.StatusText(http.StatusNotFound)))
		return
	}
	h.opts.AssistantSocket(w, r)
}

// ServeHTTP serves one request the hub relayed: who asked is in the hub's headers (principalFrom); the extensions'
// parts of the API (extension_api.go) come before the rest, as at the hub.
func (h *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	socket := isAssistantSocket(r)
	if !socket {
		h.serving.Add(1)
		defer h.serving.Add(-1)
		if !h.ready(r.Context()) {
			writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
			return
		}
	}
	p := principalFrom(r)
	if p.Role == "" || p.Role == "guest" || p.Role != roleExtension && p.Extension != "" {
		writeErr(w, http.StatusForbidden, extension.ErrIdentity)
		return
	}
	ctx := withPrincipal(r.Context(), p)
	if i18n.Valid(p.Lang) {
		ctx = i18n.With(ctx, p.Lang)
	}
	r = r.WithContext(ctx)
	w = &localeWriter{ResponseWriter: w, lang: h.requestLang(r)}
	w.Header().Set("Cache-Control", "no-store")
	if socket {
		if h.serveMigratableExtensionSocket(w, r) {
			return
		}
		h.assistantSocket(w, r)
		return
	}
	// The admin UI's routes are for a signed-in admin session only (the hub relays them from its admin mux and says so).
	if strings.HasPrefix(r.URL.Path, "/api/v1/admin/") && !p.Admin {
		writeErrCode(w, http.StatusUnauthorized, "login_required", errors.New("sign in to the admin UI"))
		return
	}
	h.extensionAPIs(h.apiMux, h.apiMux).ServeHTTP(w, r)
}

// Serving is how many requests the hub relayed to the extensions are being served now; a WebSocket (a voice call, an
// extension's live view) counts for as long as it is open. A meeting's audio socket (assistantwire.SocketRoutes) does
// not: it is open for as long as the meeting records, and a redeploy may end it (the phone sends again from where the
// hub's audio ends, docs/assistant/meeting-minutes.md "Audio from the phone").
func (h *Manager) Serving() int64 { return h.serving.Load() }

// BusySessions is how many sessions the running extensions say they serve through host.busy (each run's latest
// count, until it expires: host.BusyExpiry). Restarting the manager ends them, so its restart waits on them too.
func (h *Manager) BusySessions() int64 {
	if h.extensions == nil {
		return 0
	}
	h.extensions.mu.Lock()
	procs := make([]*host.Proc, 0, len(h.extensions.byID))
	for _, hp := range h.extensions.byID {
		if hp != nil && hp.proc != nil {
			procs = append(procs, hp.proc)
		}
	}
	h.extensions.mu.Unlock()
	var n int64
	for _, p := range procs {
		n += p.Busy()
	}
	return n
}

// isAssistantSocket says whether r is one of assistantwire.SocketRoutes. Matching the escaped path keeps an encoded
// slash inside its segment, as it is for the Hub's route selection.
func isAssistantSocket(r *http.Request) bool {
	path := r.URL.EscapedPath()
	if extwire.MatchRoutePatterns(assistantwire.SocketRoutes, r.Method, path) {
		return true
	}
	// ServeMux lets GET patterns answer HEAD; preserve that for the socket table.
	return r.Method == http.MethodHead && extwire.MatchRoutePatterns(assistantwire.SocketRoutes, http.MethodGet, path)
}

// localeWriter lets apierr translate errors after the hub has relayed the request to this process.
type localeWriter struct {
	http.ResponseWriter
	lang i18n.Lang
}

func (w *localeWriter) Lang() i18n.Lang { return w.lang }

// Unwrap preserves streaming and WebSocket access to the underlying writer.
func (w *localeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// relayIdleTimeout is longer than the hub's relayIdleFor (90 s) so the hub retires idle relay streams first.
const relayIdleTimeout = 2 * time.Minute

func (h *Manager) relayServer() *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: relayIdleTimeout}
}

// Accept serves extwire.AcceptMethod: the hub holds a request for the manager; it dials the relay with the id and serves
// the request (and any after it on the same connection) there.
func (h *Manager) Accept(ctx context.Context, id string) error {
	if h.opts.DialRelay == nil {
		return errors.New("no relay")
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, err := h.opts.DialRelay(dctx, url.Values{"id": {id}}.Encode())
	cancel()
	if err != nil {
		return err
	}
	conn.SetReadLimit(64 << 20)
	go func() {
		cctx, cancel := context.WithCancel(context.Background())
		nc := websocket.NetConn(cctx, conn, websocket.MessageBinary)
		// The server reads from a pipe spliced to the relay, not from the relay itself: when a handler takes the
		// connection over (an extension's WebSocket, which the proxy switches to) the server stops its background read
		// with a read deadline in the past, and on a websocket.NetConn that cancels the read for good and closes the
		// relay, so every WebSocket ended right after its 101.
		mine, theirs := net.Pipe()
		go func() {
			splice(theirs, nc)
			// Only now, not when Serve returns: the server's last write to the pipe returns once the splice has read
			// it, before the splice has written it to the relay, and ending nc's context mid-write closes the relay
			// there, losing the answer's tail.
			cancel()
		}()
		srv := h.relayServer()
		_ = srv.Serve(&oneConn{c: mine, done: make(chan struct{})})
	}()
	return nil
}

// splice copies a to b and b to a until either ends, then closes both.
func splice(a, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(a, b); done <- struct{}{} }()
	go func() { _, _ = io.Copy(b, a); done <- struct{}{} }()
	<-done
	_ = a.Close()
	_ = b.Close()
	<-done
}

// oneConn is a listener of one connection: Accept gives it, then waits until it is closed.
type oneConn struct {
	c    net.Conn
	once sync.Once
	took bool
	done chan struct{}
	mu   sync.Mutex
}

func (l *oneConn) Accept() (net.Conn, error) {
	l.mu.Lock()
	if !l.took {
		l.took = true
		l.mu.Unlock()
		return &closeNotify{Conn: l.c, closed: func() { l.Close() }}, nil
	}
	l.mu.Unlock()
	<-l.done
	return nil, net.ErrClosed
}

func (l *oneConn) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *oneConn) Addr() net.Addr { return l.c.LocalAddr() }

// closeNotify ends the listener when the server closes the connection.
type closeNotify struct {
	net.Conn
	closed func()
}

func (c *closeNotify) Close() error {
	err := c.Conn.Close()
	c.closed()
	return err
}

// ---- the hub's calls and events ----

// Hello takes manager.hello's answer (and manager.updated's): the owner, the mesh role, the user's language.
func (h *Manager) Hello(res json.RawMessage) {
	defer h.containPanic()
	var hl assistantwire.Hello
	if json.Unmarshal(res, &hl) != nil {
		return
	}
	var before []string
	if old := h.hello.Load(); old != nil {
		before = old.Assistant.Machines
	}
	h.hello.Store(&hl)
	if !slices.Equal(before, hl.Assistant.Machines) && h.startedNow() && h.extensions != nil {
		// A computer just confirmed gets the skills for its Agents (agent_skills.go); the others' sets did not change.
		go h.runLoop(h.extensions.runtimeContext(nil), h.syncAgentSkillsEverywhere)
	}
	h.isMemberNow.Store(hl.Assistant.Standby)
	wasDR := h.drQuarantinedNow.Swap(hl.Assistant.DRQuarantine)
	if !hl.Assistant.DRQuarantine && (wasDR || h.drLocalQuarantined.Load()) {
		h.refreshLocalDRQuarantine(context.Background())
	}
	nowMember := h.isMember()
	if h.roleMemberApplied.Swap(nowMember) != nowMember && h.startedNow() && h.extensions != nil {
		go h.runLoop(h.extensions.runtimeContext(nil), h.extensions.roleChanged) // a member's center runs what runs once (mesh_group.go)
		go func() {
			defer h.containPanic()
			h.restartBot() // the center's Feishu bot answers for the group
			h.sendReport()
		}()
	}
}

// BusUp is told each time the connection to the hub is up: the hub (maybe just restarted) gets the report again, and
// the inbox goes round (a full round: the hub may have missed changes). It returns once the report went (or after a
// minute of the extensions not started): what the manager kept while the hub was away goes after it (the hub takes an
// extension's live update only once it knows the extension, internal/assistant outbox.go).
func (h *Manager) BusUp() {
	defer h.containPanic()
	h.pageBusReset()
	h.webBundleUses.cancel("")
	select {
	case <-h.started:
		if !h.startedNow() {
			return
		}
	case <-h.stopped:
		return
	case <-time.After(time.Minute):
		return
	}
	h.reportMu.Lock()
	h.reportSent = nil
	h.reportMu.Unlock()
	h.sendReport()
}

// Request takes the hub's extensions.* calls (handled false: not one).
// The central dispatch guard reads the string constants. Each case binds the
// descriptor built from that constant to its typed handler.
func (h *Manager) Request(ctx context.Context, method string, params json.RawMessage) (result any, handled bool, failure error) {
	handled, failure = true, errAssistantOffline
	defer h.containPanic()
	switch method {
	case extwire.MethodUIStream:
		if len(params) > 128<<10 {
			return nil, true, pageError("invalid")
		}
		return handleExtensionRequest(extwire.UIStreamMethod, params, pageError("invalid"), func(call extwire.UIStreamCall) (buswire.None, error) {
			return h.requestUIStream(ctx, call)
		})
	case extwire.MethodExtTerminal:
		if len(params) > 128<<10 {
			return nil, true, invalidExtensionParams("extension terminal frame too large")
		}
		return handleExtensionRequest(extwire.ExtTerminalMethod, params, invalidExtensionParams("invalid extension terminal call"), func(call extwire.ExtTerminalCall) (buswire.None, error) {
			return h.requestExtTerminal(ctx, call)
		})
	case extwire.MethodAccept:
		invalid := invalidExtensionParams(method + " needs an id")
		return handleExtensionRequest(extwire.AcceptMethod, params, invalid, func(a extwire.Accept) (buswire.None, error) {
			if a.ID == "" {
				return buswire.None{}, invalid
			}
			return buswire.None{}, h.Accept(ctx, string(a.ID))
		})
	case extwire.MethodAuthorize:
		return handleExtensionRequest(extwire.AuthorizeMethod, params, nil, func(a extwire.Authorize) (extwire.Authorized, error) {
			if !h.ready(ctx) {
				return extwire.Authorized{}, errAssistantOffline
			}
			return h.authorize(a), nil
		})
	case extwire.MethodHubCall:
		return handleExtensionRequest(extwire.HubCallMethod, params, nil, func(c extwire.HubCall) (extwire.HubCallResult, error) {
			return h.requestHubCall(ctx, c)
		})
	case extwire.MethodSourceExport:
		return handleSourceRequest(ctx, h, extwire.SourceExportMethod, params, invalidSourceRef(method), h.exportSource)
	case extwire.MethodSourceImport:
		// The decoder's error can quote the bundle.
		invalid := invalidExtensionParams(method + " needs a source bundle")
		return handleSourceRequest(ctx, h, extwire.SourceImportMethod, params, invalid, h.importSource)
	case extwire.MethodSourceRelease:
		return handleSourceRequest(ctx, h, extwire.SourceReleaseMethod, params, invalidSourceRef(method), h.releaseSource)
	}
	return nil, false, nil
}

// handleExtensionRequest checks the handler's types against its descriptor and
// decodes its params once. Unknown fields remain valid during rolling upgrades.
func handleExtensionRequest[P, R any](_ buswire.Method[P, R], params json.RawMessage, invalid error, run func(P) (R, error)) (any, bool, error) {
	var p P
	if err := json.Unmarshal(params, &p); err != nil {
		if invalid == nil {
			invalid = invalidExtensionParams(err.Error())
		}
		return nil, true, invalid
	}
	out, err := run(p)
	if err != nil {
		return nil, true, err
	}
	return out, true, nil
}

func invalidExtensionParams(message string) error {
	return &rpc.Error{Code: bus.CodeInvalidParams, Message: message}
}

func (h *Manager) requestUIStream(ctx context.Context, call extwire.UIStreamCall) (buswire.None, error) {
	if !h.ready(ctx) {
		return buswire.None{}, errAssistantOffline
	}
	frame, err := h.uiStream(ctx, call)
	if err != nil {
		requestID := ""
		if env, decodeErr := uistream.DecodeClientEnvelope(call.Envelope); decodeErr == nil && env.Request != nil {
			requestID = env.Request.RequestID
		}
		frame = streamFrame("error", requestID, &wire.UIStreamFailure{Code: pageFailureCode(err), Message: i18n.Localize(err, i18n.Resolve(call.Who.Lang))})
	}
	var envelope struct {
		Kind string `json:"kind"`
	}
	_ = json.Unmarshal(frame, &envelope)
	// Snapshots are enqueued by the manager while it still owns publication order.
	if envelope.Kind != "snapshot" {
		h.pageEmit(call.Who, frame)
	}
	return buswire.None{}, nil
}

func (h *Manager) requestHubCall(ctx context.Context, c extwire.HubCall) (extwire.HubCallResult, error) {
	if !h.ready(ctx) {
		return nil, errAssistantOffline
	}
	out, err := h.hubCall(ctx, c.Method, c.Params)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // Match the RPC peer's encoding of the nested reply.
	if err := enc.Encode(out); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Event takes the hub's extensions.* events (handled false: not one).
func (h *Manager) Event(name string, params json.RawMessage) bool {
	defer h.containPanic()
	if name == string(extwire.EventWebBundleGrantRevoked) {
		var grant extwire.WebBundleGrantID
		if json.Unmarshal(params, &grant) == nil && grant != "" {
			h.webBundleUses.cancel(grant)
		}
		return true
	}
	if name == extwire.EventUIConnectionGone {
		var who extwire.UIPrincipal
		if json.Unmarshal(params, &who) == nil {
			go func() {
				defer h.containPanic()
				h.pageDisconnect(who)
			}()
		}
		return true
	}
	if name == extwire.EventExtTerminalConnectionGone {
		var who extwire.UIPrincipal
		if json.Unmarshal(params, &who) == nil {
			go h.extTerminalDisconnect(who)
		}
		return true
	}
	if name == extwire.EventErrorReports {
		h.hubErrorReports(params)
		return true
	}
	if name != extwire.EventEmit {
		return false
	}
	var e extwire.Emit
	if json.Unmarshal(params, &e) == nil && h.startedNow() && h.extensions != nil {
		var p map[string]any
		_ = json.Unmarshal(e.Params, &p)
		h.extensions.emit(e.Event, p)
	}
	return true
}

// authorize says whose extension token hash is and whether it opens the hub's route.
func (h *Manager) authorize(a extwire.Authorize) extwire.Authorized {
	e, ok := h.extTokens.lookupHash(a.Hash)
	if !ok || h.extensions != nil && h.extensions.reg != nil && h.extensions.reg.CanonicalID(e.extension) != e.extension {
		// Owner aliases do not grant a retired program identity any authority.
		return extwire.Authorized{}
	}
	p := e.principal()
	out := extwire.Authorized{Extension: p.Extension, Name: p.Name, Scopes: p.Scopes}
	if dotSegment(a.Path) {
		// A "." or ".." segment, escaped or not, is no route's: a decoded path (an older hub) would be cleaned onto
		// another route than the one the escaped path is served on (#5182).
		return out
	}
	pattern := a.Pattern
	if slices.Contains(extwire.Routes, pattern) && h.apiMux != nil {
		// one of the routes the hub relays here: which of the manager's own it is, matched on the path it is served on
		if req, err := http.NewRequest(a.Method, a.Path, nil); err == nil {
			_, pattern = h.apiMux.Handler(req)
		}
	}
	out.OK, out.Scope = e.opens(pattern, a.Path)
	if out.OK && out.Scope == extwire.ScopeNotify {
		out.NotifyInstallation = e.notifyInstallation
	}
	// Ledger grants are checked live, even for a credential issued before revocation.
	if out.Scope == extwire.ScopeAssistantEntriesRead {
		allowed, _ := h.EntriesReadAccess(e.extension)
		out.OK = out.OK && allowed
	}
	return out
}

// dotSegment says whether path has a "." or ".." segment, each segment unescaped on its own as the mux reads it.
func dotSegment(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if s, err := url.PathUnescape(seg); err != nil || s == "." || s == ".." {
			return true
		}
	}
	return false
}

// hubCall answers what the hub's own features ask of this code.
func (h *Manager) hubCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var a struct {
		Tool      string          `json:"tool"`
		Summary   string          `json:"summary"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Assistant bool            `json:"assistant"`
		MachineID string          `json:"machine_id"`
		SessionID string          `json:"session_id"`
		Purpose   string          `json:"purpose"`
		Base      string          `json:"base"`
		TZ        string          `json:"tz"`
		Sender    string          `json:"sender"`
		Proof     string          `json:"proof"`
		Extension string          `json:"extension"`
		ID        string          `json:"id"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
		}
	}
	switch method {
	case extwire.HubGitHubLogin:
		login, known := h.githubLogin(ctx)
		return map[string]any{"login": login, "known": known}, nil
	case extwire.HubExtensionAuthLoopbackCallback:
		var cb extwire.LoopbackAuthCallbackParams
		if err := json.Unmarshal(params, &cb); err != nil {
			return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
		}
		return h.completeLoopbackAuthCallback(ctx, cb)
	case extwire.HubSettingsList:
		return map[string]any{"settings": h.settingsList(ctx)}, nil
	case extwire.HubSettingsTool:
		text, err := h.toolPersonaSettings(ctx, a.MachineID, a.SessionID, a.Arguments)
		return map[string]any{"text": text}, err
	case extwire.HubClarificationTake:
		proof, ok := h.clarificationProofs.take(a.Proof)
		if !ok {
			return nil, errors.New("clarification proof is unknown, expired, or already used")
		}
		return proof, nil
	case extwire.HubAudit:
		var au extwire.Audit
		if err := json.Unmarshal(params, &au); err != nil || au.Extension == "" ||
			au.Action != extwire.AuditPermissionModeRefused && au.Action != extwire.AuditTerminalControlRefused &&
				au.Action != extwire.AuditSecretHandoffRefused {
			return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: "extensions: not an audit the hub records"}
		}
		actor := "extension:" + au.Extension
		if au.Action == extwire.AuditSecretHandoffRefused { // the provider's record of someone else's try
			id, ok := h.extensions.secretProviderID(au.Extension)
			if !ok {
				return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: "extensions: " + au.Extension + " is no secret provider here"}
			}
			au.Extension, actor = id, handoffActor(au.Actor) // under its current id, where its page reads it
		}
		h.audit(ctx, au.Extension, au.Action, actor, au.Detail)
		return map[string]any{}, nil
	case extwire.HubWebShellBundle:
		bundle, ok := h.extensionWebShellBundle(a.Extension, a.ID)
		if !ok {
			return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: "extensions: web shell not found"}
		}
		return bundle, nil
	}
	return nil, fmt.Errorf("extensions: no hub call %q", method)
}

// AppCall answers the assistant's app.calls that are this code's (handled false: the hub's): the inbox's sources,
// the channels' transport, the connectors' snapshots, the extensions' parts of its directory.
func (h *Manager) AppCall(ctx context.Context, p assistantwire.AppCall) (result json.RawMessage, handled bool, failure error) {
	switch p.AppID {
	case assistantwire.AppInbox, assistantwire.AppFeishu, assistantwire.AppChannels, assistantwire.AppConnectors, assistantwire.AppPlugins:
	case assistantwire.AppInteractions:
		if p.Method != assistantwire.InteractionsOwnerAction {
			return nil, false, nil
		}
	default:
		return nil, false, nil
	}
	if !h.startedNow() {
		return nil, true, errAssistantOffline
	}
	handled, failure = true, errAssistantOffline
	defer h.containPanic()
	ctx = withActor(ctx, actorAssistant) // what changes here is the assistant's doing (the audit's actor)
	if p.AppID == assistantwire.AppInbox {
		return h.inboxAppCall(ctx, p)
	}
	if out, ok, err := h.kbSourcesCall(ctx, p); ok { // the knowledge base's sources (kb_sources.go)
		return out, true, err
	}
	if out, ok, err := h.modelsAppCall(ctx, p); ok { // the extensions' providers, voice models, quota (models_link.go)
		return out, true, err
	}
	if p.AppID == assistantwire.AppConnectors || p.AppID == assistantwire.AppPlugins {
		out, err := h.assistantAppCall(ctx, p)
		if err != nil {
			return nil, true, err
		}
		raw, err := json.Marshal(out)
		return raw, true, err
	}
	return h.channelsAppCall(ctx, p)
}

// ---- the report ----

// sendReport tells the hub what it shows of the extensions, when it changed since it was told last.
func (h *Manager) sendReport() {
	select {
	case <-h.started:
	default:
		return
	}
	r := h.report()
	raw, err := json.Marshal(r)
	if err != nil {
		return
	}
	h.reportMu.Lock()
	same := string(raw) == string(h.reportSent)
	if !same {
		h.reportSent = raw
		h.reportBotIdentities = r.BotIdentities
	}
	h.reportMu.Unlock()
	if same || h.opts.Hub == nil {
		return
	}
	if err := h.opts.Hub.Notify(extwire.EventReport, json.RawMessage(raw)); err != nil {
		h.reportMu.Lock()
		h.reportSent = nil // told again when the hub is back (BusUp)
		h.reportMu.Unlock()
	}
}

// report is what the hub shows of the extensions now.
func (h *Manager) report() extwire.Report {
	r := extwire.Report{Features: h.features(), Machines: map[string]extwire.MachineExtras{}, BotIdentities: h.botIdentities(),
		EventsDeclared: true, InboxAgentPrefixesDeclared: true}
	r.InboxAgentPrefixes, r.InboxAgentPrefixesUnreadable = h.inboxAgentPrefixes()
	if h.extensions != nil {
		r.ScreenKeepAwake = h.cua().awake()
		r.Looks = h.extensionLooks()
		r.WebShells = h.extensionWebShells()
	}
	if ps := h.extensions; ps != nil {
		r.PushGradingDeclared = true
		r.VoiceExtensionsDeclared = true
		// The alert categories with their switches go to the hub in the default language; the per-request route
		// answers the same rows localized for the caller (#13402).
		r.NotifyCategoriesDeclared = true
		r.NotifyCategories = h.alertCategories(context.Background(), i18n.Default)
		for _, p := range ps.reg.List() {
			if !p.Record.Enabled || p.Problem != "" {
				continue
			}
			if ps.reg.HubScopeAllowed(p.Record.ID, extension.ScopePushGrading) {
				r.PushGradingExtensions = append(r.PushGradingExtensions, p.Record.ID)
			}
			hp := ps.get(p.Record.ID)
			if hp != nil && hp.kind == "voice" {
				r.VoiceExtensions = append(r.VoiceExtensions, p.Record.ID)
			}
			if hp == nil || hp.proc == nil || hp.proxy == nil {
				continue
			}
			for _, a := range p.Manifest.APIs() {
				r.APIs = append(r.APIs, extwire.APIPrefix{Prefix: a.Prefix, Routes: a.Routes, Receipts: a.Receipts, Events: a.Events})
			}
		}
		slices.Sort(r.PushGradingExtensions)
		slices.Sort(r.VoiceExtensions)
		r.Modules = h.reportModules() // the modules approved installed extensions supply (module_providers.go)
	}
	for _, m := range h.machinesNow() {
		var x extwire.MachineExtras
		if c := h.computerOf(m); c != nil {
			x.Computer, _ = json.Marshal(c)
			x.ScreenPort = x.ScreenPort || c.Enabled
		}
		if b := h.browserOf(m); b != nil {
			x.Browser, _ = json.Marshal(b)
			m.mu.Lock()
			isDarwin := m.info.OS == "darwin"
			m.mu.Unlock()
			if isDarwin && b.Backend != CDPBrowserBackend {
				x.ScreenPort = x.ScreenPort || b.Enabled
			}
		}
		if p := h.iphoneOf(m); p != nil {
			x.IPhone, _ = json.Marshal(p)
		}
		if d := h.desktopOf(m); d != nil {
			x.Desktop = d
			x.ScreenPort = x.ScreenPort || opensScreen(d) // a Linux or Windows desktop's VNC (desktop.go)
		}
		if x.Computer != nil || x.Browser != nil || x.IPhone != nil || x.Desktop != nil {
			r.Machines[m.cfg.ID] = x
		}
	}
	return r
}

// ---- what a node does that is this code's ----

// Own is the manager's own part of a node's new connection: the extensions' agent filters (agent_filters.go).
func (h *Manager) Own(ctx context.Context, machine string) map[string]json.RawMessage {
	if !h.startedNow() {
		return nil // the filters go to every node once the extensions are loaded (attachExtensions)
	}
	b, err := json.Marshal(h.agentFilters())
	if err != nil {
		return nil
	}
	return map[string]json.RawMessage{"agent_filters": b}
}

// NodeConnected: machine's node is configured and listed: the extensions' work on it starts (the hub's
// machineConnected did this).
func (h *Manager) NodeConnected(machine string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if !h.ready(ctx) {
		return
	}
	m := h.machineByID(machine)
	if m == nil {
		return
	}
	h.imessageProviderMachineOnline(machine) // retire old replies before waking the connector
	h.connectors.MachineOnline(machine)
	bg := context.Background()
	h.reconcileNodePrograms(bg, m) // cua, ego and the extensions' programs on this computer (builtin_programs.go)
}

// errNoAppMethod: an app.call of one of this code's apps it has no method for.
var errNoAppMethod = errors.New("no such method")

// ---- the nodes' MCP tools and gated commands that are the extensions' (the assistant's fleet_tools.go asks) ----

// AgentTools are the tools of the connectors that are ok for every agent, and for the assistant's conversations
// also Cua's, ego's and the connectors' only it gets (in the order the agents always got them). Enabled extensions'
// switched-on mcp_tools are appended here too: the agents list gets read tools marked agents from extensions
// admitted by agentSkillsAllowed. The assistant-only list gets the other offered tools (assistant_tools.go).
func (h *Manager) AgentTools(ctx context.Context, assistant bool) (agents, assistantOnly []proto.Tool) {
	if !h.startedNow() {
		return nil, nil
	}
	defer h.containPanic()
	var extAgentTools, extAssistantTools []proto.Tool
	for _, t := range h.offeredTools(ctx) {
		if string(t.item.ID) == guestdm.WorkspaceProviderTool {
			continue
		}
		def := h.toolDef(ctx, t)
		if t.agents {
			extAgentTools = append(extAgentTools, def)
		} else {
			extAssistantTools = append(extAssistantTools, def)
		}
	}
	agents = h.connectors.ToolsFor(ctx, true)
	agents = append(agents, extAgentTools...)
	if assistant {
		assistantOnly = append(assistantOnly, h.computerTools()...)
		assistantOnly = append(assistantOnly, h.browserTools()...)
		assistantOnly = append(assistantOnly, h.cloudTools()...)
		assistantOnly = append(assistantOnly, h.iphoneTools()...)
		assistantOnly = append(assistantOnly, h.subscriptionTools()...)
		assistantOnly = append(assistantOnly, h.orcaBotTools()...)
		assistantOnly = append(assistantOnly, h.meetingTools()...) // while a provider can join meetings (meetings_tools.go)
		if hp, _ := h.larkImageSource(); hp != nil && connector.StatusOf(ctx, h.connectors.Get(connector.Lark)).State == connector.StateOK {
			assistantOnly = append(assistantOnly, mcpTool(larkImageTool))
		}
		assistantOnly = append(assistantOnly, h.connectors.ToolsFor(ctx, false)...)
		assistantOnly = append(assistantOnly, extAssistantTools...)
		// A memory extension's read tools reach the assistant's conversations around the hub's filter (memory_sources.go).
		agents, assistantOnly = h.withoutMemoryReads(agents), h.withoutMemoryReads(assistantOnly)
		assistantOnly = append(assistantOnly, h.workspaceTools(ctx)...)
	}
	for _, list := range [][]proto.Tool{agents, assistantOnly} {
		for i, t := range list {
			localized := prompts.LocalizeTool(prompts.MCPTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}, string(i18n.From(ctx)))
			list[i].Description, list[i].InputSchema = localized.Description, localized.InputSchema
		}
	}
	return agents, assistantOnly
}

// CallTool runs a node's MCP call when it is one of these (handled false: none of them). A card it asks belongs to
// machine's conversation session; ctx ending (the node's caller went away) withdraws it.
func (h *Manager) CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (result proto.ToolResult, handled bool) {
	if name == guestdm.WorkspaceProviderTool {
		return proto.TextResult("workspace provider requires a scoped visitor request", true), true
	}
	if !h.startedNow() {
		return proto.ToolResult{}, false
	}
	defer func() {
		if failure := recover(); failure != nil {
			h.logf("extension tool panicked (%T)\n%s", failure, debug.Stack())
			result, handled = proto.TextResult(errAssistantOffline.Error(), true), true
		}
	}()
	if source, chat, _, ok := connector.DelegatedReadOf(ctx, name); ok {
		return h.callDelegated(ctx, asker{machine, session}, name, args, source, chat), true
	}
	if operation := connector.WorkspaceOperation(name); operation != "" {
		main, guest, known := connector.ToolCallScopeOf(ctx)
		if !assistant || !known || !main || guest {
			return workspaceRefused(), true
		}
		return h.callWorkspace(ctx, asker{machine, session}, name, args, operation), true
	}
	if assistant && h.memoryWithheld(name) { // memory_sources.go
		return memoryWithheldResult(name), true
	}
	if h.connectors.Offers(name) && (assistant || h.connectors.ForAgents(name)) {
		if !assistant {
			ctx = connector.WithoutOwnerCaller(ctx)
			if cc, ok := connector.CallContextOf(ctx); ok && cc.ConversationID != "" {
				cc.ConversationID = ""
				ctx = connector.WithCallContext(ctx, cc)
			}
		}
		return h.callConnector(ctx, asker{machine, session}, name, args), true
	}
	// Resolve the extension offer once and dispatch that exact value. A live registry/switch change between two
	// lookups must not make the second lookup return the zero offeredTool (its ext is nil), which callMCPTool would
	// dereference; if the single lookup misses, fall through to the built-in tools and finally handled=false. The
	// caller-space/guest policy attached by the assistant is enforced against this same resolved offer, so a
	// contribution flipping unoffered→offered after the assistant's discovery check cannot execute an extension tool
	// from a health/domain space or a guest (the authorization is part of this atomic dispatch decision).
	if t, ok := h.offered(ctx, name, assistant); ok {
		if !h.extensionCallAllowed(ctx, assistant) {
			return proto.TextResult(name+" is not offered in this conversation", true), true
		}
		by := asker{machine, session}
		if t.item.Access != wire.MCPToolAccessRead {
			// Write-capable tools require describe and one-shot do (assistant main space only;
			// offered never resolves a write for an Agent caller).
			return h.callMCPWrite(ctx, by, t, args), true
		}
		return h.callMCPTool(ctx, by, t, args, assistant), true
	}
	switch {
	case assistant && name == larkImageTool:
		return h.callLarkImage(ctx, args), true
	case assistant && isComputerTool(name):
		return h.callComputerToolFrom(ctx, machine, session, name, args), true
	case assistant && isBrowserTool(name):
		return h.callBrowserTool(ctx, machine, session, name, args), true
	case assistant && isCloudTool(name):
		return h.callCloudTool(ctx, session, name, args), true
	case assistant && isIPhoneTool(name):
		return h.callIPhoneToolFrom(ctx, machine, session, name, args), true
	case assistant && isSubscriptionTool(name):
		return h.callSubscriptionTool(ctx, asker{machine, session}, name, args), true
	case assistant && isOrcaBotTool(name):
		return h.callOrcaBotTool(ctx, name, args), true
	case assistant && isMeetingTool(name):
		return h.callMeetingTool(ctx, name, args), true
	}
	return proto.ToolResult{}, false
}

// ConnectorTool says whether name is a registered connector's tool (not Cua's or ego's).
func (h *Manager) ConnectorTool(name string) bool {
	return h.startedNow() && h.connectors != nil && h.connectors.Offers(name)
}

// InboxVisibilityPreflight reports the provider's explicit visibility-enforcement declaration without running the tool.
// The assistant uses it for both the provider preflight and the independent post-result filtering boundary.
func (h *Manager) InboxVisibilityPreflight(name string) bool {
	return h.startedNow() && h.connectors != nil && h.connectors.InboxVisibilityPreflight(name)
}

// InboxVisibilitySource resolves any registered connector tool to its source id. The assistant uses this positive
// registry lookup rather than recognizing one vendor's tool names: an older arbitrary source must fail closed too.
func (h *Manager) InboxVisibilitySource(name string) (string, bool) {
	if !h.startedNow() || h.connectors == nil || !h.connectors.Offers(name) {
		return "", false
	}
	c := h.connectors.Owner(name)
	if c == nil {
		return "", false
	}
	return c.ID(), true
}

// ToolAccess classifies every tool CallTool can dispatch, without running it. Connector reads are declared by the
// connector; its Actions are writes. Subscription dry runs only read, while save/run can change or notify. Computer,
// browser and iPhone control are actions for this policy even when an individual invocation only observes.
func (h *Manager) ToolAccess(name string) (known, readOnly bool) {
	defer h.containPanic()
	if h.startedNow() && h.connectors != nil && h.connectors.Offers(name) {
		return true, h.connectors.ReadOnly(name)
	}
	if t, ok := h.offered(context.Background(), name, true); ok {
		return true, t.item.Access == wire.MCPToolAccessRead
	}
	switch {
	case name == larkImageTool && h.startedNow():
		hp, _ := h.larkImageSource()
		return hp != nil, hp != nil
	case isComputerTool(name), isBrowserTool(name), isIPhoneTool(name):
		return true, false
	case isCloudTool(name): // the hosts are read; an action is a write even when it only reads
		return true, name == toolCloudHosts
	case isSubscriptionTool(name):
		return true, name == "subscription_list" || name == "subscription_get" ||
			name == "subscription_sources" || name == "subscription_dry_run"
	case isOrcaBotTool(name):
		return true, name != orcaBotSendTool
	case isMeetingTool(name): // booking and cancelling act; listing reads
		return true, meetingToolReads(name)
	}
	return false, false
}

// AssistantSummary is the text a gated command's card shows, as its extension names what the ids are; false: none.
func (h *Manager) AssistantSummary(ctx context.Context, tool, summary string) (string, bool) {
	if !h.startedNow() || h.extensions == nil {
		return summary, false
	}
	return h.extensions.assistantSummary(ctx, tool, summary)
}

// AssistantLark is what the assistant's machine gets for its skills' commands: lark-cli's settings and rules and the
// extensions' command gates (only that machine may be given it: the caller checks).
func (h *Manager) AssistantLark(ctx context.Context) (proto.AssistantLark, error) {
	if !h.startedNow() {
		return proto.AssistantLark{}, errAssistantOffline
	}
	return h.assistantLark(ctx)
}

// extensionLooks are the looks of the extensions that are on, with their files (SVGs cleaned), for the hub.
func (h *Manager) extensionLooks() []extwire.LookPackage {
	var out []extwire.LookPackage
	h.extensions.declared(func(p *extension.Extension) {
		if p.Dir == "" {
			return
		}
		for _, l := range p.Manifest.Looks() {
			files := map[string][]byte{}
			ok := true
			for _, f := range l.Files() {
				b, err := extension.ReadLookFile(p.Dir, f)
				if err == nil && strings.HasSuffix(f, ".svg") {
					b, err = extension.CleanSVG(b)
				}
				if err != nil {
					h.logf("look %s of %s left out: %s: %v", l.ID, p.Record.ID, f, err)
					ok = false
					break
				}
				files[f] = b
			}
			if !ok {
				continue
			}
			item, _ := json.Marshal(l)
			out = append(out, extwire.LookPackage{Extension: p.Record.ID, ExtensionName: p.Full.Name, Version: p.Record.Version,
				Item: item, Files: files})
		}
	})
	return out
}

// extensionWebShells are lightweight validated Web/Desktop shell descriptors of enabled extensions, for the hub.
func (h *Manager) extensionWebShells() []extwire.WebShellRef {
	var out []extwire.WebShellRef
	h.extensions.declared(func(p *extension.Extension) {
		if p.Dir == "" {
			return
		}
		for _, ws := range p.Manifest.WebShells() {
			files, err := extension.ReadWebShellFiles(ws, p.Dir)
			if err != nil {
				h.logf("web_shell %s of %s left out: %v", ws.ID, p.Record.ID, err)
				continue
			}
			out = append(out, extwire.WebShellRef{
				Extension:     p.Record.ID,
				ExtensionName: p.Full.Name,
				Version:       p.Record.Version,
				Item:          ws,
				Digest:        extension.WebShellDigest(files),
			})
		}
	})
	return out
}

// extensionWebShellBundle reads one enabled extension's validated static Web Shell bundle on demand for the hub.
func (h *Manager) extensionWebShellBundle(extID, shellID string) (extwire.WebShellBundle, bool) {
	var found extwire.WebShellBundle
	var ok bool
	h.extensions.declared(func(p *extension.Extension) {
		if ok || p.Dir == "" || p.Record.ID != extID {
			return
		}
		for _, ws := range p.Manifest.WebShells() {
			if string(ws.ID) != shellID {
				continue
			}
			files, err := extension.ReadWebShellFiles(ws, p.Dir)
			if err != nil {
				h.logf("web_shell %s of %s left out: %v", ws.ID, p.Record.ID, err)
				return
			}
			found = extwire.WebShellBundle{
				Extension:     p.Record.ID,
				ExtensionName: p.Full.Name,
				Version:       p.Record.Version,
				Item:          ws,
				Digest:        extension.WebShellDigest(files),
				Files:         files,
			}
			ok = true
			return
		}
	})
	return found, ok
}

// secretProviderID is the current id of installed extension id (an old alias's too) when it contributes a secret
// provider, switched on or not.
func (ps *extensions) secretProviderID(id string) (string, bool) {
	if ps == nil || ps.reg == nil {
		return "", false
	}
	p := ps.reg.Snapshot(id)
	if p == nil || p.Full == nil || len(p.Full.SecretProviders()) == 0 {
		return "", false
	}
	return p.Record.ID, true
}

// handoffActor is who the hub says tried to approve a hand-off card, as the other records name an actor ("device:<id>",
// "extension:<id>", "hub token"); anything else is "unknown". Clipped: it is a column a page lists.
func handoffActor(a string) string {
	if a == "hub token" || (strings.HasPrefix(a, "device:") || strings.HasPrefix(a, "extension:")) && len(a) <= 160 &&
		!strings.ContainsFunc(a, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return a
	}
	return "unknown"
}

// ExtensionBreakers returns read-only snapshots for managed extensions paused or backing off under host restart breakers.
func (h *Manager) ExtensionBreakers(now time.Time) []breakerreg.Snapshot {
	if h == nil || h.extensions == nil {
		return breakerreg.SummarizeClosed("extension.host_restart", nil, breakerreg.DefaultMaxActive)
	}
	if now.IsZero() {
		now = time.Now()
	}
	type item struct {
		id   string
		proc *host.Proc
	}
	ps := h.extensions
	ps.mu.Lock()
	list := make([]item, 0, len(ps.byID))
	for id, hp := range ps.byID {
		if hp != nil && hp.proc != nil {
			list = append(list, item{id: id, proc: hp.proc})
		}
	}
	ps.mu.Unlock()
	var active []breakerreg.Snapshot
	for _, it := range list {
		rh := it.proc.RestartHealth()
		oom := rh.SuspectedOOM()
		if rh.Paused() {
			reason := map[bool]string{false: "crash_loop_paused", true: "oom_breaker_paused"}[oom]
			active = append(active, breakerreg.NewSnapshot("extension.host_restart", it.id, breakerreg.StatePaused, rh.LastExitAt(), reason))
		} else if !rh.NextRetryAt().IsZero() && now.Before(rh.NextRetryAt()) {
			reason := map[bool]string{false: "restart_backoff", true: "oom_restart_backoff"}[oom]
			active = append(active, breakerreg.NewSnapshot("extension.host_restart", it.id, breakerreg.StateDegraded, rh.LastExitAt(), reason))
		}
	}
	return breakerreg.SummarizeClosed("extension.host_restart", active, breakerreg.DefaultMaxActive)
}
