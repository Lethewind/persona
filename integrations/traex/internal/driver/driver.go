// Package driver implements the persona-ext-traex runtime: it bridges the
// runtime.sock client (runtimesdk) to the Codex-family app-server client and
// the on-disk TRAE rollout/history store.
//
// The package has no server/internal dependency and no third-party modules.
package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/apprun"
	"github.com/nwverse/persona/integrations/traex/internal/descriptor"
	"github.com/nwverse/persona/integrations/traex/internal/traexhome"
	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

// ApprovalDecision is the explicit answer to an app-server approval request.
type ApprovalDecision int

const (
	// DecisionDecline rejects the action. It is also the fail-closed default.
	DecisionDecline ApprovalDecision = iota
	// DecisionAccept allows the action once.
	DecisionAccept
	// DecisionAcceptSession allows the action for the whole session.
	DecisionAcceptSession
	// DecisionCancel cancels the request without accepting or declining it.
	DecisionCancel
)

// Approver decides an app-server approval. A nil Approver makes every
// approval fail closed with an explicit decline.
type Approver func(ctx context.Context, sessionID string, req *appserver.ApprovalRequest) (ApprovalDecision, string, error)

// Config wires the driver.
type Config struct {
	// SocketPath is the runtime.sock node endpoint. Empty uses the SDK default.
	SocketPath string
	// Dial overrides the socket dialer (tests).
	Dial func(ctx context.Context, addr string) (net.Conn, error)

	// Home is the TRAE home (--home). Empty resolves TRAE_HOME/~/.trae/cli.
	Home string
	// Bin is the traex executable (--bin). Empty resolves PATH.
	Bin string
	// AppArgs are extra arguments before app-server --stdio.
	AppArgs []string
	// AppEnv is extra environment for the app-server child.
	AppEnv []string

	// Version is the plugin version reported in hello/descriptor.
	Version string
	// CLIVersion is the initially probed CLI version (tests inject).
	CLIVersion string
	// Approver bridges approvals to the node/owner.
	Approver Approver

	// PollInterval is the on-disk rescan interval. 0 defaults to 2s; tests
	// set a small value.
	PollInterval time.Duration
	// InterruptSettleTimeout bounds how long session.interrupt waits for the
	// corresponding turn/completed before reporting settled:false. 0 defaults
	// to 10s.
	InterruptSettleTimeout time.Duration
	// Reconnect timings for the runtime.sock client.
	BaseRetry time.Duration
	MaxRetry  time.Duration

	// NewAppServer allows tests to inject a prebuilt app-server factory;
	// when nil the driver spawns Bin itself.
	NewAppServer func(ctx context.Context, events appserver.EventHandler, approval appserver.ApprovalHandler) (*apprun.Server, error)

	// VersionProbe returns the local CLI version. Nil runs "<bin> --version".
	VersionProbe func(ctx context.Context) (string, error)
}

// Driver is the whole plugin.
type Driver struct {
	cfg   Config
	home  string
	store *traexstore.Store
	rt    *runtimesdk.Client

	// identity is the durable ownership + session-id mapping.
	identity *identityStore
	// turns tracks turn/completed settlement for interrupt.
	turns *turnTracker

	descMu sync.RWMutex
	desc   runtimesdk.DriverDescriptor

	approverMu      sync.RWMutex
	approver        Approver
	useNodeApproval bool

	appMu     sync.Mutex
	app       *apprun.Server
	appClosed bool

	mu           sync.Mutex
	sessions     map[string]*sessionState
	pendingFiles map[pendingFileKey][]string

	watchMu sync.Mutex
	watches map[string]watchState

	// imageDir holds materialized inbound images for the app-server. It is
	// created lazily with 0700 and removed on Close under imageDirMu.
	imageDirMu     sync.Mutex
	imageDir       string
	imageDirClosed bool

	closeOnce sync.Once
	closed    chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// pendingFileKey scopes an in-flight item/started fileChange path list to its
// thread and item id.
type pendingFileKey struct {
	threadID string
	itemID   string
}

// watchState is the idempotent session.watch registration for one node
// session. It records the last cursor the node asked to catch up from.
type watchState struct {
	SinceSeq   int64
	History    string
	Transcript bool
}

// sessionState tracks one live or discovered conversation.
type sessionState struct {
	ID        string
	AppThread string
	CWD       string
	Model     string
	Effort    string
	Mode      string
	turnID    string

	// book is the single monotonic sequence authority for pushed items.
	book *seqBook
	// diskMu serializes rollout catch-up between the periodic watcher and a
	// live event that reconciles the prefix before allocating a sequence.
	diskMu sync.Mutex
	// log retains book-assigned live items for session.items paging when no
	// rollout backs the session (fake/test app-servers or not-yet-flushed
	// threads). Disk-backed sessions page from the store instead.
	log []runtimesdk.SessionItem
	// logHistory binds log to one rollout source generation (HistoryToken). A
	// generation change (truncation, in-place rewrite, or atomic replace)
	// discards pre-rewrite live items instead of merging them into the new
	// rollout.
	logHistory string
	// diskKnown reports that a rollout projection has been seeded for this
	// state; once true the store is the paging authority.
	diskKnown bool
	// cursor is the committed disk byte offset for tailing.
	cursor int64
	// rolloutPath is the rollout file that cursor counts in.
	rolloutPath string
	// cursorSeeded marks whether cursor/book were initialized from disk.
	cursorSeeded bool
	// owned reports whether this driver started or took the session over.
	owned bool
}

// New constructs the driver and its runtime.sock client. It does not connect
// or spawn the app-server until Start/ensureApp.
func New(cfg Config) (*Driver, error) {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 2 * time.Second
	}
	if cfg.BaseRetry <= 0 {
		cfg.BaseRetry = time.Second
	}
	if cfg.MaxRetry <= 0 {
		cfg.MaxRetry = 30 * time.Second
	}
	home := traexhome.Config{Home: cfg.Home, Bin: cfg.Bin}.ResolveHome()
	bin := traexhome.Config{Home: cfg.Home, Bin: cfg.Bin}.ResolveBin()
	cfg.Bin = bin

	identity := loadIdentity(home)
	store := traexstore.New(home)
	store.SetOwnership(identity.IsOwned)

	d := &Driver{
		cfg:          cfg,
		home:         home,
		store:        store,
		identity:     identity,
		turns:        newTurnTracker(),
		sessions:     map[string]*sessionState{},
		pendingFiles: map[pendingFileKey][]string{},
		watches:      map[string]watchState{},
		closed:       make(chan struct{}),
		approver:     cfg.Approver,
	}
	d.desc = descriptor.Build(descriptor.Options{Version: cfg.Version, CLIVersion: cfg.CLIVersion, Available: cfg.CLIVersion != ""})

	rtCfg := runtimesdk.Config{
		Runtime:      descriptor.Runtime,
		Name:         descriptor.Name,
		Agent:        descriptor.Agent,
		Version:      firstNonEmpty(cfg.Version, descriptor.Version),
		DataDir:      home,
		SocketPath:   cfg.SocketPath,
		Dial:         cfg.Dial,
		Descriptor:   &d.desc,
		BaseRetry:    cfg.BaseRetry,
		MaxRetry:     cfg.MaxRetry,
		HelloTimeout: 10 * time.Second,
		Caps: runtimesdk.HelloCaps{
			Start:     true,
			Send:      true,
			Interrupt: true,
			Close:     true,
			Resume:    true,
			History:   true,
			Models:    true,
			Model:     true,
			Modes:     true,
			Readonly:  true,
		},
		DriverSPI: &runtimesdk.DriverSPIHandlers{
			Descriptor: d.handleDescriptor,
			Health:     d.handleHealth,
			Models:     d.handleModels,
		},
		OnSend:   d.handleSend,
		Handlers: d.handlers(),
		OnHello:  d.handleHello,
	}
	rt, err := runtimesdk.NewClient(rtCfg)
	if err != nil {
		return nil, err
	}
	d.rt = rt
	return d, nil
}

// SetApprover installs or clears the approval bridge. It is safe to call
// before an approval arrives; nil restores fail-closed behavior.
func (d *Driver) SetApprover(a Approver) {
	d.approverMu.Lock()
	d.approver = a
	d.useNodeApproval = false
	d.approverMu.Unlock()
}

// Home returns the resolved TRAE home.
func (d *Driver) Home() string { return d.home }

// Client exposes the runtime SDK client (tests and the main wiring).
func (d *Driver) Client() *runtimesdk.Client { return d.rt }

// Start begins the runtime.sock reconnect loop and the on-disk watcher.
func (d *Driver) Start(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	d.ctx = ctx
	d.cancel = cancel
	if err := d.rt.Start(ctx); err != nil {
		cancel()
		return err
	}
	d.wg.Add(1)
	go d.watchLoop(ctx)
	return nil
}

// WaitReady blocks until the first hello completes.
func (d *Driver) WaitReady(ctx context.Context) (runtimesdk.HelloResponse, error) {
	return d.rt.WaitReady(ctx)
}

// Close stops the watcher, runtime client and app-server and waits for every
// driver-owned goroutine. Idempotent.
func (d *Driver) Close() error {
	d.closeOnce.Do(func() { close(d.closed) })
	if d.cancel != nil {
		d.cancel()
	}
	d.appMu.Lock()
	d.appClosed = true
	app := d.app
	d.app = nil
	d.appMu.Unlock()
	// Release interrupt waiters before waiting for the runtime to shut down.
	d.turns.completeAll()
	d.forgetFinishedTurns()
	_ = d.rt.Close()
	if app != nil {
		_ = app.Close()
	}
	d.imageDirMu.Lock()
	d.imageDirClosed = true
	imageDir := d.imageDir
	d.imageDir = ""
	d.imageDirMu.Unlock()
	if imageDir != "" {
		_ = os.RemoveAll(imageDir)
	}
	d.mu.Lock()
	clear(d.pendingFiles)
	d.mu.Unlock()
	d.wg.Wait()
	return nil
}

// Wait blocks until driver-owned background goroutines exit.
func (d *Driver) Wait(timeout time.Duration) error {
	done := make(chan struct{})
	go func() { d.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-time.After(timeout):
		return errors.New("driver: background goroutines did not stop")
	}
}

// handleHello resyncs the session catalog after every (re)connect. It runs on
// the SDK connection goroutine; the scan is small and file-only, so perform
// it inline rather than spawning a WaitGroup-tracked goroutine (which could
// race Close's Wait). Errors are non-fatal: the watcher's periodic rescan
// retries.
func (d *Driver) handleHello(_ runtimesdk.HelloResponse) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = d.PushSnapshot(ctx)
}

// PushSnapshot scans the home and pushes the runtime.sessions snapshot.
func (d *Driver) PushSnapshot(ctx context.Context) error {
	return d.pushSnapshot(ctx)
}

// PublishDescriptor rebuilds the descriptor with an updated CLI version and
// pushes driver.descriptor.changed. It returns the new descriptor.
func (d *Driver) PublishDescriptor(ctx context.Context, cliVersion string) (runtimesdk.DriverDescriptor, error) {
	d.descMu.Lock()
	opts := descriptor.Options{
		Version:    firstNonEmpty(d.cfg.Version, descriptor.Version),
		CLIVersion: cliVersion,
		Available:  cliVersion != "",
	}
	d.desc = descriptor.Build(opts)
	desc := d.desc.Clone()
	d.descMu.Unlock()

	if err := d.rt.PublishDescriptor(desc); err != nil {
		return desc, err
	}
	return desc, nil
}

// ProbeAndPublish runs the version probe and publishes a changed descriptor.
// It reports whether the descriptor changed.
func (d *Driver) ProbeAndPublish(ctx context.Context) (bool, error) {
	version, err := d.probeVersion(ctx)
	if err != nil {
		return false, err
	}
	d.descMu.RLock()
	old := d.desc.Package
	d.descMu.RUnlock()
	oldVersion := ""
	if old != nil {
		oldVersion = old.Version
	}
	if version == oldVersion {
		return false, nil
	}
	_, err = d.PublishDescriptor(ctx, version)
	return err == nil, err
}

func (d *Driver) probeVersion(ctx context.Context) (string, error) {
	if d.cfg.VersionProbe != nil {
		return d.cfg.VersionProbe(ctx)
	}
	bin := d.cfg.Bin
	if bin == "" {
		bin = "traex"
	}
	cmd := exec.CommandContext(ctx, bin, "--version")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("probe %s --version: %w", bin, err)
	}
	return string(out), nil
}

func (d *Driver) handleDescriptor(context.Context) (runtimesdk.DriverDescriptor, error) {
	d.descMu.RLock()
	defer d.descMu.RUnlock()
	return d.desc.Clone(), nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// decodeParams is a small helper for typed request decoding.
func decodeParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}
