package runtimesdk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultHelloTimeout  = 10 * time.Second
	defaultBaseRetry     = 1 * time.Second
	defaultMaxRetry      = 30 * time.Second
	defaultConflictRetry = 30 * time.Second
)

// RequestHandler handles an inbound node → runtime JSON-RPC request.
type RequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, error)

// SendHandler handles strongly typed inbound session.send / session.send_unseen requests.
type SendHandler func(ctx context.Context, req SendRequest) (SendResult, error)

// DriverSPIHandlers groups the optional strongly typed driver.* SPI handlers.
// Unpopulated handlers automatically answer with code "unsupported".
type DriverSPIHandlers struct {
	Descriptor func(ctx context.Context) (DriverDescriptor, error)
	Health     func(ctx context.Context, req DriverHealthRequest) (DriverHealthResult, error)
	Models     func(ctx context.Context, req DriverModelsRequest) (DriverModelsResult, error)
	Invoke     func(ctx context.Context, req DriverInvokeRequest) (DriverInvokeResult, error)
	Takeover   func(ctx context.Context, req DriverTakeoverRequest) (DriverTakeoverResult, error)
}

// Config configures a runtime.sock Client.
type Config struct {
	// Runtime is the required runtime identifier (e.g. "my-driver").
	Runtime string
	// Name is the human-readable display name shown in clients. Defaults to Runtime.
	Name string
	// Agent is the agent id sessions run when different from Runtime.
	Agent string
	// Version is the runtime version reported in runtime.hello.
	Version string
	// Instance identifies this process across reconnects. Auto-generated when empty.
	Instance string
	// DataDir is the optional local CLI data directory.
	DataDir string
	// SocketPath overrides DefaultSocketPath().
	SocketPath string
	// RelayTicket is the per-run runtimerelay ticket presented in
	// runtime.hello. Empty defaults to PERSONA_RUNTIME_TICKET, which the node
	// injects into a relayed extension process. Empty for direct connections.
	RelayTicket string
	// Dial overrides the transport dialer (e.g. for custom sockets or in-memory tests).
	Dial func(ctx context.Context, addr string) (net.Conn, error)

	Launcher      string
	LauncherModel string
	Launchers     []HelloLauncher
	HostPIDs      []int
	Package       *HelloPackage
	CodexClaims   []CodexClaim
	Caps          HelloCaps

	// Descriptor is the optional driver capability descriptor advertised in
	// runtime.hello and served by driver.descriptor when DriverSPI.Descriptor is nil.
	Descriptor *DriverDescriptor
	// DriverSPI registers optional strongly typed driver.* SPI request handlers.
	DriverSPI *DriverSPIHandlers

	// OnSend handles session.send and session.send_unseen with built-in client_msg_id deduplication.
	OnSend SendHandler
	// Handlers registers additional inbound node → runtime request handlers by method name.
	Handlers map[string]RequestHandler
	// OnEvent receives inbound node → runtime notifications after built-in state updates.
	OnEvent func(event string, params json.RawMessage)
	// OnHello runs after each successful runtime.hello handshake.
	OnHello func(resp HelloResponse)
	// OnHub runs after hello and whenever runtime.hub changes hub connectivity.
	OnHub func(connected bool)
	// OnDisconnect runs when an active connection closes or drops.
	OnDisconnect func(err error)

	// Requires names node features required in runtime.hello; if any is absent,
	// the client disconnects and retries.
	Requires []string

	HelloTimeout  time.Duration
	BaseRetry     time.Duration
	MaxRetry      time.Duration
	ConflictRetry time.Duration
	SendDedupTTL  time.Duration
	EventDedupTTL time.Duration
	MaxFrameBytes int
	Clock         func() time.Time
}

// Client is a pure-Go runtime.sock client supporting runtime.hello negotiation,
// optional driver.* SPI capabilities, automatic reconnect, request-response
// correlation, event deduplication, and graceful shutdown.
type Client struct {
	cfg        Config
	instance   string
	socketPath string
	dial       func(ctx context.Context, addr string) (net.Conn, error)
	now        func() time.Time
	sendDedup  *sendDedup
	eventDedup *eventDedup

	sessionsMu   sync.Mutex
	descriptorMu sync.Mutex

	mu               sync.Mutex
	started          bool
	closed           bool
	loopCancel       context.CancelFunc
	activePeer       *peer
	ready            bool
	readyCh          chan struct{}
	helloResp        HelloResponse
	nodeFeatures     map[string]bool
	hubConnected     bool
	keptSessions     []string
	pendingHub       *bool
	pendingKeep      []string
	pendingKeepSet   bool
	hubReady         bool
	hubPending       []bool
	hubDraining      bool
	descriptor       *DriverDescriptor
	descriptorEpoch  uint64
	sentDescEpoch    uint64
	lastSessionsLine string
	sessionsEpoch    uint64
	handlers         map[string]RequestHandler

	wg sync.WaitGroup
}

// NewClient constructs a Client from cfg without opening a network connection.
func NewClient(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.Runtime) == "" {
		return nil, errors.New("runtimesdk: Config.Runtime is required")
	}
	if cfg.Name == "" {
		cfg.Name = cfg.Runtime
	}
	instance := cfg.Instance
	if instance == "" {
		instance = randomInstanceID()
	}
	socketPath := cfg.SocketPath
	if strings.TrimSpace(cfg.RelayTicket) == "" {
		cfg.RelayTicket = os.Getenv("PERSONA_RUNTIME_TICKET")
	}
	dial := cfg.Dial
	if dial == nil {
		dial = dialDefault
	}
	if cfg.HelloTimeout <= 0 {
		cfg.HelloTimeout = defaultHelloTimeout
	}
	if cfg.BaseRetry <= 0 {
		cfg.BaseRetry = defaultBaseRetry
	}
	if cfg.MaxRetry <= 0 {
		cfg.MaxRetry = defaultMaxRetry
	}
	if cfg.ConflictRetry <= 0 {
		cfg.ConflictRetry = defaultConflictRetry
	}
	if cfg.MaxFrameBytes <= 0 {
		cfg.MaxFrameBytes = defaultMaxFrameBytes
	}
	nowFn := cfg.Clock
	if nowFn == nil {
		nowFn = time.Now
	}

	var descCopy *DriverDescriptor
	if cfg.Descriptor != nil {
		cp := cfg.Descriptor.Clone()
		if cp.Version == 0 {
			cp.Version = DescriptorVersion
		}
		descCopy = &cp
	}

	handlers := make(map[string]RequestHandler, len(cfg.Handlers))
	for k, v := range cfg.Handlers {
		if v != nil {
			handlers[k] = v
		}
	}

	c := &Client{
		cfg:          cfg,
		instance:     instance,
		socketPath:   socketPath,
		dial:         dial,
		now:          nowFn,
		sendDedup:    newSendDedup(cfg.SendDedupTTL, defaultSendDedupMax, nowFn),
		eventDedup:   newEventDedup(cfg.EventDedupTTL, defaultEventDedupMax, nowFn),
		readyCh:      make(chan struct{}),
		nodeFeatures: make(map[string]bool),
		descriptor:   descCopy,
		handlers:     handlers,
	}
	return c, nil
}

// Start begins the background connect and reconnect loop.
// Cancel ctx or call Close to shut down gracefully.
func (c *Client) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	if c.started {
		c.mu.Unlock()
		return errors.New("runtimesdk: client already started")
	}
	loopCtx, cancel := context.WithCancel(ctx)
	c.started = true
	c.loopCancel = cancel
	c.wg.Add(1)
	c.mu.Unlock()

	go c.runLoop(loopCtx)
	return nil
}

// WaitReady blocks until the client completes runtime.hello on an active
// connection, or until ctx expires or the client is closed.
func (c *Client) WaitReady(ctx context.Context) (HelloResponse, error) {
	for {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return HelloResponse{}, ErrClosed
		}
		if c.ready {
			resp := cloneHelloResponse(c.helloResp)
			c.mu.Unlock()
			return resp, nil
		}
		ch := c.readyCh
		c.mu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			return HelloResponse{}, ctx.Err()
		}
	}
}

// Close gracefully stops the reconnect loop, closes any active connection,
// fails in-flight outbound requests with ErrClosed, and waits for internal
// goroutines to exit. Close is idempotent.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		c.wg.Wait()
		return nil
	}
	c.closed = true
	cancel := c.loopCancel
	active := c.activePeer
	c.activePeer = nil
	wasReady := c.ready
	c.ready = false
	c.pendingHub = nil
	c.pendingKeep = nil
	c.pendingKeepSet = false
	c.hubReady = false
	c.hubPending = nil
	ch := c.readyCh
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if active != nil {
		active.close(ErrClosed)
	}
	if !wasReady {
		// Unblock any WaitReady waiters so they observe ErrClosed.
		close(ch)
	}
	c.wg.Wait()
	if active != nil {
		active.waitHandlers()
	}
	return nil
}

// Connected reports whether the client currently holds an open socket peer.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activePeer != nil && !c.activePeer.isClosed()
}

// Ready reports whether runtime.hello has succeeded on the active connection.
func (c *Client) Ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready && c.activePeer != nil && !c.activePeer.isClosed()
}

// HubConnected reports whether the node currently reports a live hub connection.
func (c *Client) HubConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready && c.hubConnected
}

// NodeHas reports whether the connected node advertised feature in runtime.hello.
func (c *Client) NodeHas(feature string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready && c.nodeFeatures[feature]
}

// SupportsDriverSPI reports whether the connected node advertised the driver_spi feature.
func (c *Client) SupportsDriverSPI() bool {
	return c.NodeHas(FeatureDriverSPI)
}

// HelloInfo returns the latest HelloResponse if the client is currently ready.
func (c *Client) HelloInfo() (HelloResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.ready {
		return HelloResponse{}, false
	}
	return cloneHelloResponse(c.helloResp), true
}

// KeptSessions returns a copy of the node's current keep_sessions list.
func (c *Client) KeptSessions() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.keptSessions)
}

// Instance returns the stable process instance identifier sent in runtime.hello.
func (c *Client) Instance() string {
	return c.instance
}

// Call sends a strongly typed JSON-RPC request to the connected node.
// Requests in the driver.* namespace are refused locally with
// ErrDriverSPIUnsupported (without writing to the wire) when the node did not
// advertise driver_spi in runtime.hello.
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	p, driverSPI, err := c.readyPeerFor(method)
	if err != nil {
		return err
	}
	if isDriverSPIMethod(method) && !driverSPI {
		return ErrDriverSPIUnsupported
	}
	return p.call(ctx, method, params, result)
}

// Notify sends a one-way event notification to the connected node.
// Events in the driver.* namespace are refused locally with
// ErrDriverSPIUnsupported (without writing to the wire) when the node did not
// advertise driver_spi in runtime.hello.
func (c *Client) Notify(event string, params any) error {
	p, driverSPI, err := c.readyPeerFor(event)
	if err != nil {
		return err
	}
	if isDriverSPIMethod(event) && !driverSPI {
		return ErrDriverSPIUnsupported
	}
	return p.notify(event, params)
}

// NotifyDedup sends event unless dedupKey was already successfully sent within
// EventDedupTTL, coalescing concurrent calls for the same key while a send is
// in flight. It returns sent=false, err=nil when suppressed as a duplicate.
func (c *Client) NotifyDedup(dedupKey, event string, params any) (bool, error) {
	return c.eventDedup.do(dedupKey, func() error {
		return c.Notify(event, params)
	})
}

// PushSessions pushes a runtime.sessions snapshot, suppressing consecutive
// byte-identical snapshots on the same connection (reset on reconnect).
func (c *Client) PushSessions(sessions []SessionRow, unlistedTranscripts []string) (bool, error) {
	if sessions == nil {
		sessions = []SessionRow{}
	}
	payload := SessionsEvent{
		Sessions:            sessions,
		UnlistedTranscripts: unlistedTranscripts,
	}
	rawParams, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	frame := wireFrame{
		Event:  EventRuntimeSessions,
		Params: json.RawMessage(rawParams),
	}
	line, err := json.Marshal(frame)
	if err != nil {
		return false, err
	}
	line = append(line, '\n')
	lineStr := string(line)

	c.sessionsMu.Lock()
	defer c.sessionsMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return false, ErrClosed
	}
	p := c.activePeer
	if !c.ready || p == nil || p.isClosed() {
		c.mu.Unlock()
		return false, ErrNotConnected
	}
	if c.lastSessionsLine == lineStr {
		c.mu.Unlock()
		return false, nil
	}
	epoch := c.sessionsEpoch
	c.mu.Unlock()

	if err := p.writeLine(line); err != nil {
		return false, err
	}

	c.mu.Lock()
	if c.activePeer == p && c.sessionsEpoch == epoch {
		c.lastSessionsLine = lineStr
	}
	c.mu.Unlock()
	return true, nil
}

// PushSessionItems pushes a session.items batch for a watched session.
func (c *Client) PushSessionItems(ev SessionItemsEvent) error {
	if ev.Items == nil {
		ev.Items = []SessionItem{}
	}
	return c.Notify(EventSessionItems, ev)
}

// PushSessionDelta pushes streaming text (or "" to signal stream end) for a session.
func (c *Client) PushSessionDelta(sessionID, text string) error {
	return c.Notify(EventSessionDelta, SessionDeltaEvent{
		SessionID: sessionID,
		Text:      text,
	})
}

// PublishDescriptor updates the client's local DriverDescriptor (used on
// subsequent handshakes and driver.descriptor replies) and emits
// driver.descriptor.changed when connected to a node advertising driver_spi.
// Against an older node lacking driver_spi, it updates local state and returns
// ErrDriverSPIUnsupported without sending any frame on the wire.
func (c *Client) PublishDescriptor(desc DriverDescriptor) error {
	cp := desc.Clone()
	if cp.Version == 0 {
		cp.Version = DescriptorVersion
	}

	c.descriptorMu.Lock()
	defer c.descriptorMu.Unlock()

	c.mu.Lock()
	c.descriptor = &cp
	c.descriptorEpoch++
	epoch := c.descriptorEpoch
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	p := c.activePeer
	ready := c.ready
	driverSPI := c.nodeFeatures[FeatureDriverSPI]
	c.mu.Unlock()

	if !ready || p == nil || p.isClosed() {
		return ErrNotConnected
	}
	if !driverSPI {
		return ErrDriverSPIUnsupported
	}
	err := p.notify(EventDriverDescriptorChanged, DriverDescriptorChangedEvent{
		Descriptor: cp.Clone(),
	})
	if err == nil {
		c.mu.Lock()
		if c.activePeer == p && c.sentDescEpoch < epoch {
			c.sentDescEpoch = epoch
		}
		c.mu.Unlock()
	}
	return err
}

func (c *Client) syncDescriptor(p *peer) {
	c.descriptorMu.Lock()
	defer c.descriptorMu.Unlock()

	c.mu.Lock()
	if c.closed || !c.ready || c.activePeer != p || !c.nodeFeatures[FeatureDriverSPI] ||
		c.descriptor == nil || c.sentDescEpoch == c.descriptorEpoch {
		c.mu.Unlock()
		return
	}
	desc := c.descriptor.Clone()
	epoch := c.descriptorEpoch
	c.mu.Unlock()

	if err := p.notify(EventDriverDescriptorChanged, DriverDescriptorChangedEvent{
		Descriptor: desc,
	}); err == nil {
		c.mu.Lock()
		if c.activePeer == p && c.sentDescEpoch < epoch {
			c.sentDescEpoch = epoch
		}
		c.mu.Unlock()
	}
}

func (c *Client) readyPeerFor(name string) (*peer, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, false, ErrClosed
	}
	if !c.ready || c.activePeer == nil || c.activePeer.isClosed() {
		return nil, false, ErrNotConnected
	}
	return c.activePeer, c.nodeFeatures[FeatureDriverSPI], nil
}

func (c *Client) runLoop(ctx context.Context) {
	defer c.wg.Done()

	retryDelay := c.cfg.BaseRetry
	for {
		if ctx.Err() != nil {
			return
		}

		addr := c.resolveSocketPath()
		conn, err := c.dial(ctx, addr)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			delay := c.nextBackoff(addr, &retryDelay)
			if !sleepContext(ctx, delay) {
				return
			}
			continue
		}

		retryAfter, disconnectedErr := c.serveConnection(ctx, conn)
		if disconnectedErr != nil && c.cfg.OnDisconnect != nil {
			c.cfg.OnDisconnect(disconnectedErr)
		}
		if ctx.Err() != nil {
			return
		}
		if retryAfter > 0 {
			if !sleepContext(ctx, retryAfter) {
				return
			}
			continue
		}
		retryDelay = c.cfg.BaseRetry
		if !sleepContext(ctx, c.cfg.BaseRetry) {
			return
		}
	}
}

func (c *Client) serveConnection(ctx context.Context, conn net.Conn) (time.Duration, error) {
	var p *peer
	p = newPeer(
		conn,
		"g",
		c.cfg.MaxFrameBytes,
		func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
			return c.handleRequest(reqCtx, method, params)
		},
		func(event string, params json.RawMessage) {
			c.handleEvent(p, event, params)
		},
	)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		p.close(ErrClosed)
		return 0, nil
	}
	prev := c.activePeer
	c.activePeer = p
	c.ready = false
	c.pendingHub = nil
	c.pendingKeep = nil
	c.pendingKeepSet = false
	c.hubReady = false
	c.hubPending = nil
	c.lastSessionsLine = ""
	c.sessionsEpoch++
	c.mu.Unlock()

	if prev != nil {
		prev.close(ErrClosed)
	}
	p.start()

	helloCtx, cancel := context.WithTimeout(ctx, c.cfg.HelloTimeout)
	helloReq, helloDescEpoch := c.buildHelloRequestWithEpoch()
	var resp HelloResponse
	err := p.call(helloCtx, MethodRuntimeHello, helloReq, &resp)
	cancel()
	if err != nil {
		p.close(err)
		c.clearPeer(p)
		if ErrorCode(err) == ErrCodeRuntimeConflict {
			return c.cfg.ConflictRetry, err
		}
		return 0, err
	}

	if missing := c.missingRequiredFeatures(resp.Features); len(missing) > 0 {
		reqErr := fmt.Errorf("runtimesdk: node missing required features: %s", strings.Join(missing, ", "))
		p.close(reqErr)
		c.clearPeer(p)
		return c.cfg.BaseRetry, reqErr
	}

	features := make(map[string]bool, len(resp.Features))
	for _, f := range resp.Features {
		if f != "" {
			features[f] = true
		}
	}
	hubConn := resp.HubConnected()
	kept := slices.Clone(resp.KeepSessions)

	c.mu.Lock()
	if c.closed || c.activePeer != p {
		c.mu.Unlock()
		p.close(ErrClosed)
		return 0, nil
	}
	if c.pendingHub != nil {
		hubConn = *c.pendingHub
		c.pendingHub = nil
	}
	if c.pendingKeepSet {
		kept = slices.Clone(c.pendingKeep)
		c.pendingKeep = nil
		c.pendingKeepSet = false
	}
	c.helloResp = cloneHelloResponse(resp)
	c.nodeFeatures = features
	c.hubConnected = hubConn
	c.keptSessions = kept
	c.sentDescEpoch = helloDescEpoch
	needDescSync := features[FeatureDriverSPI] && c.descriptor != nil && c.descriptorEpoch != helloDescEpoch
	c.ready = true
	readyCh := c.readyCh
	c.mu.Unlock()

	if needDescSync {
		c.syncDescriptor(p)
	}

	close(readyCh)

	if c.cfg.OnHello != nil {
		c.cfg.OnHello(cloneHelloResponse(resp))
	}
	if c.cfg.OnHub != nil {
		var drain bool
		c.mu.Lock()
		if !c.closed && c.activePeer == p && c.ready {
			queued := make([]bool, 0, 1+len(c.hubPending))
			queued = append(queued, hubConn)
			queued = append(queued, c.hubPending...)
			c.hubPending = queued
			c.hubReady = true
			if !c.hubDraining {
				c.hubDraining = true
				drain = true
			}
		}
		c.mu.Unlock()
		if drain {
			c.drainHubCallbacks()
		}
	}

	select {
	case <-p.done:
		cause := p.err()
		c.clearPeer(p)
		p.waitHandlers()
		return 0, cause
	case <-ctx.Done():
		p.close(ErrClosed)
		c.clearPeer(p)
		p.waitHandlers()
		return 0, nil
	}
}

func (c *Client) clearPeer(p *peer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.activePeer != p {
		return
	}
	c.activePeer = nil
	if c.ready {
		c.ready = false
		if !c.closed {
			c.readyCh = make(chan struct{})
		}
	}
	c.nodeFeatures = make(map[string]bool)
	c.hubConnected = false
	c.pendingHub = nil
	c.pendingKeep = nil
	c.pendingKeepSet = false
	c.hubReady = false
	c.hubPending = nil
	c.lastSessionsLine = ""
	c.sessionsEpoch++
}

func (c *Client) drainHubCallbacks() {
	for {
		c.mu.Lock()
		if c.closed || !c.hubReady || len(c.hubPending) == 0 {
			c.hubDraining = false
			c.mu.Unlock()
			return
		}
		next := c.hubPending[0]
		c.hubPending = c.hubPending[1:]
		c.mu.Unlock()
		c.cfg.OnHub(next)
	}
}

func (c *Client) buildHelloRequest() HelloRequest {
	req, _ := c.buildHelloRequestWithEpoch()
	return req
}

func (c *Client) buildHelloRequestWithEpoch() (HelloRequest, uint64) {
	c.mu.Lock()
	var desc *DriverDescriptor
	if c.descriptor != nil {
		cp := c.descriptor.Clone()
		desc = &cp
	}
	descEpoch := c.descriptorEpoch
	c.mu.Unlock()

	caps := c.cfg.Caps
	caps.CheckIdle = c.handlers[MethodRuntimeCheckIdle] != nil
	if c.cfg.OnSend != nil {
		caps.Send = true
	}
	if desc != nil || c.cfg.DriverSPI != nil {
		caps.DriverSPI = true
	}

	req := HelloRequest{
		Runtime:       c.cfg.Runtime,
		Name:          c.cfg.Name,
		Agent:         c.cfg.Agent,
		Version:       c.cfg.Version,
		Instance:      c.instance,
		RelayTicket:   c.cfg.RelayTicket,
		DataDir:       c.cfg.DataDir,
		Launcher:      c.cfg.Launcher,
		LauncherModel: c.cfg.LauncherModel,
		Launchers:     slices.Clone(c.cfg.Launchers),
		HostPIDs:      slices.Clone(c.cfg.HostPIDs),
		CodexClaims:   slices.Clone(c.cfg.CodexClaims),
		Caps:          caps,
		Driver:        desc,
	}
	if c.cfg.Package != nil {
		pkg := *c.cfg.Package
		req.Package = &pkg
	}
	return req, descEpoch
}

func (c *Client) handleEvent(src *peer, event string, params json.RawMessage) {
	switch event {
	case EventRuntimeHub:
		var ev RuntimeHubEvent
		if json.Unmarshal(params, &ev) == nil {
			connected := true
			if ev.Connected != nil {
				connected = *ev.Connected
			}
			var drain bool
			c.mu.Lock()
			if c.activePeer == src {
				if !c.ready {
					v := connected
					c.pendingHub = &v
				} else if c.hubConnected != connected {
					c.hubConnected = connected
					if connected {
						c.lastSessionsLine = ""
						c.sessionsEpoch++
					}
					if c.cfg.OnHub != nil {
						c.hubPending = append(c.hubPending, connected)
						if c.hubReady && !c.hubDraining {
							c.hubDraining = true
							drain = true
						}
					}
				}
			}
			c.mu.Unlock()
			if drain {
				c.drainHubCallbacks()
			}
		}
	case EventRuntimeKeep:
		var ev RuntimeKeepEvent
		if json.Unmarshal(params, &ev) == nil {
			c.mu.Lock()
			if c.activePeer == src {
				if !c.ready {
					c.pendingKeep = slices.Clone(ev.Sessions)
					c.pendingKeepSet = true
				} else {
					c.keptSessions = slices.Clone(ev.Sessions)
				}
			}
			c.mu.Unlock()
		}
	}

	if c.cfg.OnEvent != nil {
		c.cfg.OnEvent(event, params)
	}
}

func (c *Client) handleRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case MethodSessionSend, MethodSessionSendUnseen:
		if c.cfg.OnSend != nil {
			var req SendRequest
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, NewRPCError(ErrCodeInvalidParams, fmt.Sprintf("invalid %s params: %v", method, err), nil)
			}
			unseen := method == MethodSessionSendUnseen
			res, err := c.sendDedup.do(ctx, req.ClientMsgID, unseen, func(callCtx context.Context) (SendResult, error) {
				r, err := c.cfg.OnSend(callCtx, req)
				if err != nil {
					return SendResult{}, err
				}
				r.OK = true
				return r, nil
			})
			if err != nil {
				return nil, err
			}
			return res, nil
		}

	case MethodDriverDescriptor:
		if c.cfg.DriverSPI != nil && c.cfg.DriverSPI.Descriptor != nil {
			desc, err := c.cfg.DriverSPI.Descriptor(ctx)
			if err != nil {
				return nil, err
			}
			if desc.Version == 0 {
				desc.Version = DescriptorVersion
			}
			return DriverDescriptorResult{Descriptor: desc}, nil
		}
		c.mu.Lock()
		desc := c.descriptor
		var cp DriverDescriptor
		if desc != nil {
			cp = desc.Clone()
		}
		c.mu.Unlock()
		if desc != nil {
			return DriverDescriptorResult{Descriptor: cp}, nil
		}
		return nil, NewRPCError(ErrCodeUnsupported, "unsupported: driver.descriptor", nil)

	case MethodDriverHealth:
		if c.cfg.DriverSPI != nil && c.cfg.DriverSPI.Health != nil {
			var req DriverHealthRequest
			if len(params) > 0 {
				if err := json.Unmarshal(params, &req); err != nil {
					return nil, NewRPCError(ErrCodeInvalidParams, fmt.Sprintf("invalid driver.health params: %v", err), nil)
				}
			}
			return c.cfg.DriverSPI.Health(ctx, req)
		}
		return nil, NewRPCError(ErrCodeUnsupported, "unsupported: driver.health", nil)

	case MethodDriverModels:
		if c.cfg.DriverSPI != nil && c.cfg.DriverSPI.Models != nil {
			var req DriverModelsRequest
			if len(params) > 0 {
				if err := json.Unmarshal(params, &req); err != nil {
					return nil, NewRPCError(ErrCodeInvalidParams, fmt.Sprintf("invalid driver.models params: %v", err), nil)
				}
			}
			return c.cfg.DriverSPI.Models(ctx, req)
		}
		return nil, NewRPCError(ErrCodeUnsupported, "unsupported: driver.models", nil)

	case MethodDriverInvoke:
		if c.cfg.DriverSPI != nil && c.cfg.DriverSPI.Invoke != nil {
			var req DriverInvokeRequest
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, NewRPCError(ErrCodeInvalidParams, fmt.Sprintf("invalid driver.invoke params: %v", err), nil)
			}
			return c.cfg.DriverSPI.Invoke(ctx, req)
		}
		return nil, NewRPCError(ErrCodeUnsupported, "unsupported: driver.invoke", nil)

	case MethodDriverTakeover:
		if c.cfg.DriverSPI != nil && c.cfg.DriverSPI.Takeover != nil {
			var req DriverTakeoverRequest
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, NewRPCError(ErrCodeInvalidParams, fmt.Sprintf("invalid driver.takeover params: %v", err), nil)
			}
			return c.cfg.DriverSPI.Takeover(ctx, req)
		}
		return nil, NewRPCError(ErrCodeUnsupported, "unsupported: driver.takeover", nil)
	}

	if h, ok := c.handlers[method]; ok {
		return h(ctx, method, params)
	}
	return nil, NewRPCError(ErrCodeUnsupported, "unsupported method: "+method, nil)
}

func (c *Client) missingRequiredFeatures(advertised []string) []string {
	if len(c.cfg.Requires) == 0 {
		return nil
	}
	have := make(map[string]bool, len(advertised))
	for _, f := range advertised {
		have[f] = true
	}
	var missing []string
	for _, req := range c.cfg.Requires {
		if !have[req] {
			missing = append(missing, req)
		}
	}
	return missing
}

func (c *Client) resolveSocketPath() string {
	if c.socketPath != "" {
		return c.socketPath
	}
	return DefaultSocketPath()
}

func (c *Client) nextBackoff(addr string, cur *time.Duration) time.Duration {
	if socketExists(addr) {
		*cur = c.cfg.BaseRetry
		return c.cfg.BaseRetry
	}
	delay := *cur
	next := delay * 2
	if next > c.cfg.MaxRetry {
		next = c.cfg.MaxRetry
	}
	*cur = next
	return delay
}

func isDriverSPIMethod(name string) bool {
	return strings.HasPrefix(name, "driver.")
}

func cloneHelloResponse(r HelloResponse) HelloResponse {
	cp := r
	if r.Hub != nil {
		v := *r.Hub
		cp.Hub = &v
	}
	cp.Features = slices.Clone(r.Features)
	cp.KeepSessions = slices.Clone(r.KeepSessions)
	if r.Update != nil {
		u := *r.Update
		cp.Update = &u
	}
	return cp
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func randomInstanceID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("inst-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
