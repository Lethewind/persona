package assistant

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant/idleness"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/dbpools"
	"github.com/nwverse/persona/server/internal/assistant/devupdate"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/nodeupdate"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistant/owndb"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/larkxdm"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/managerupdate"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Main is `personad assistant`: the assistant as its own process, on the hub's bus. The hub starts one beside itself
// (hub/assistant_process.go) and hands it its token on stdin; one run elsewhere (hub.json assistant.external) gets it
// from PERSONA_ASSISTANT_TOKEN (`personad hub assistant-token` makes one); one that is a service of its own on the
// hub's machine (DeployService, hub.json assistant.mode service) has it in its manager.json (managerconf.Binding). It keeps its state in the hub's Postgres,
// found as the hub finds it: hub.json's database_url, PERSONA_DATABASE_URL over it.
func Main(ctx context.Context, build update.Build, stdin io.Reader) error {
	return MainWith(ctx, build, stdin, MainHooks{})
}

// MainHooks are what a caller of MainWith / RunManagerWith gets of the running manager besides.
type MainHooks struct {
	// PrepareDatabase admits and provisions the standalone Manager database before configuration can move.
	PrepareDatabase func(context.Context, string, *managerconf.ManagerConfig) error
	// BeforeDatabaseClose observes the active store after shutdown writes and before the pool closes.
	BeforeDatabaseClose func(*db.DB)
	// Ready is given the manager's Idle once it is made (before it connects to the hub).
	Ready func(Idle)
	// PendingRestart is given a setter to report pending_restart to the hub once BusHub is made.
	PendingRestart func(func(bool))
	// HubVersion provides the version on the bound connection after takeover.
	HubVersion func(func() string)
	// PreferManagerPackage lets an opted-in standalone cutover own the switch even on a shared launcher.
	PreferManagerPackage func(func() bool)
	// Handover receives the hot-handover runner once the manager is ready so service/standalone restarts can
	// execute Freeze -> Drain -> Snapshot -> Lease Handover -> execChild -> automatic TakeBack on failure.
	Handover func(func(ctx context.Context, execChild func(ctx context.Context, handoverSpec string) error) (tookBack, canContinue bool, err error))
	// HostDataDir is the host's Persona data directory (~/.persona) captured before PERSONA_HOME is redirected to an
	// independent manager's directory, so manager.hello can read the co-located node's machine-uid.
	HostDataDir string
}

// MainWith is Main with h.
func MainWith(ctx context.Context, build update.Build, stdin io.Reader, h MainHooks) error {
	errs := newErrorTee(build) // its log's error lines become error reports (docs/extensions/extensions.md "Error reports")
	logger := log.New(errs, "assistant: ", log.LstdFlags)
	cfg, err := readHubConfig()
	if err != nil {
		return err
	}
	if cfg.DatabaseURL == "" {
		return errors.New("no database_url in hub.json (or PERSONA_DATABASE_URL)")
	}
	deploy := identity.Getenv("PERSONA_ASSISTANT_DEPLOY")
	if deploy == "" {
		deploy = "external"
	}
	var token, hub, fingerprint, fingerprintNext string
	if deploy == DeployService {
		// A service of its own on the hub's machine (hub.json assistant.mode service): bound once with a one-time
		// code (`persona-manager join --builtin`), its hub, token and fingerprint in its manager.json; no stdin.
		b, err := managerconf.ReadBinding(identity.HomeDir())
		if err != nil {
			return err
		}
		token, hub, fingerprint, fingerprintNext = b.Token, b.Hub, b.Fingerprint, b.FingerprintNext
		// The hub takes the token before anything else of it happens (its configuration and files moved, its own
		// database made or its data moved, its computers and extensions run): any refusal is a revoke.
		var client *http.Client
		if fingerprint != "" {
			client = pinnedHTTPClient(fingerprint, fingerprintNext)
		}
		if err := managerhost.TokenTaken(ctx, hub, token, client, logger.Printf); err != nil {
			return err
		}
	} else {
		token = strings.TrimSpace(identity.Getenv("PERSONA_ASSISTANT_TOKEN"))
		if token == "" && stdin != nil {
			r := bufio.NewReader(stdin)
			line, _ := r.ReadString('\n')
			token = strings.TrimSpace(line)
			// Handed the token on stdin (by the hub that started it): it stops when stdin closes, the hub gone.
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			go func() {
				_, _ = io.Copy(io.Discard, r)
				logger.Printf("stdin closed (the hub that started it is gone): stopping")
				cancel()
			}()
		}
		if token == "" {
			return errors.New("no bus token: set PERSONA_ASSISTANT_TOKEN (personad hub assistant-token prints one)")
		}
		if hub, fingerprint, fingerprintNext, err = managerhost.ExternalHub(deploy, cfg.Listen); err != nil {
			return err
		}
	}
	home := identity.HomeDir()
	file := managerconf.DefaultFile(home)
	var drop []string
	if deploy != "child" && deploy != DeployService { // elsewhere: the hello's sections are the hub's hub.json's (legacy_config)
		drop = managerconf.HubOnly
	}
	ext, err := moveConfig(home, file, drop, logger.Printf)
	if err != nil {
		return err
	}
	moveFiles(home, logger.Printf)
	o := builtinFiles(home)
	o.ID, o.Hub, o.Token, o.Deploy, o.Errors = assistantwire.AssistantID, hub, token, deploy, errs
	// Its own service stops once the hub refuses its token (bound again, or a hub that starts the built-in manager
	// itself again): nothing of it runs next to the one that has the token (manager.RunBuiltin waits for a new one).
	o.Fingerprint, o.FingerprintNext = fingerprint, fingerprintNext
	o.StopWhenRevoked, o.TokenFirst = deploy == DeployService, deploy == DeployService
	o.RotateSecretKey = true
	o.Logf, o.ExtConfig, o.Ready, o.PendingRestart = logger.Printf, ext, h.Ready, h.PendingRestart
	o.HubVersion, o.Handover = h.HubVersion, h.Handover
	o.HostDataDir = h.HostDataDir
	if o.HostDataDir == "" {
		o.HostDataDir = home
	}
	// Its own database, its data moved there once (internal/assistant/owndb); the hub's while that cannot be yet.
	if o.DatabaseURL, o.OnHubDatabase, err = owndb.BuiltinDatabase(ctx, home, cfg.DatabaseURL, owndb.ProvisionOwn, logger.Printf); err != nil {
		return err
	}
	return run(ctx, build, o)
}

// DeployService is PERSONA_ASSISTANT_DEPLOY for the built-in manager as a service of its own on the hub's machine
// (its unit sets it): the binding in its manager.json, no token on stdin, hub.json's sections its own to take over
// (the same machine, as for the hub's child).
const DeployService = "service"

// builtinFiles are where the built-in manager's things are in the data directory home: its manager.json and its keys
// in its own directory (managers/assistant, managerconf.OwnFile), its knowledge base where manager.json says (by
// default the data directory's data/), the extensions in the data directory (until they are a part of their own).
func builtinFiles(home string) runOptions {
	return runOptions{Dir: home, ConfigFile: managerconf.DefaultFile(home),
		SecretKey:  managerconf.OwnFile(home, managerconf.SecretKey),
		HandlesDir: filepath.Dir(managerconf.OwnFile(home, managerconf.HandlesKey)),
		TailcatKey: managerconf.OwnFile(home, managerconf.TailcatKey),
		KBDir:      managerconf.KBDir(home)}
}

// moveFiles copies the built-in manager's keys from the data directory into its own directory, once.
func moveFiles(home string, logf func(string, ...any)) { managerhost.MoveFiles(home, logf) }

// moveConfig takes the manager's sections out of hub.json into manager.json, once, and loads them.
func moveConfig(hubDir, file string, drop []string, logf func(string, ...any)) (*extmgr.Config, error) {
	if err := managerhost.MoveConfigReport(hubDir, file, drop, notStarting, logf); err != nil {
		return nil, err
	}
	cfg, err := extmgr.LoadConfig(hubDir, file)
	if err != nil {
		return nil, fmt.Errorf("configuration: %w (%s)", err, notStarting)
	}
	if _, err := ownconfig.Read(file, maxSupervisionBatchMinutes); err != nil {
		return nil, fmt.Errorf("configuration: %s: %w (%s)", file, err, notStarting)
	}
	return cfg, nil
}

// notStarting ends moveConfig's errors.
const notStarting = "the manager does not start without its configuration: fix it, and it starts the next time"

// runOptions are who a manager is and where its things are: the assistant the hub starts (Main), or a manager made
// in the app with a manager.json of its own (RunManager, manager.go).
type runOptions struct {
	ID, Hub, Token, Deploy string
	// Fingerprint pins the hub's TLS key (its public port's self-signed certificate); "" trusts the system's CAs.
	Fingerprint, FingerprintNext string
	// Dir is its data directory: the extensions; and, unless the fields below say otherwise, the knowledge base
	// (data/), secret.key and handles.key.
	Dir string
	// SecretKey, HandlesDir (handles.key's directory), TailcatKey and KBDir are its own files (builtinFiles for the
	// built-in manager); "" are Dir's (TailcatKey: the machine's, tunnel.HubKeyPath).
	SecretKey, HandlesDir, TailcatKey, KBDir string
	// ConfigFile is its manager.json, with its sections of the configuration (internal/managerconf).
	ConfigFile string
	// ExtConfig is the configuration of its extensions, connectors and bots as moveConfig read it (nil: read there).
	ExtConfig   *extmgr.Config
	DatabaseURL string
	// OnHubDatabase: DatabaseURL is the database the built-in manager shares with the hub (its data not moved into
	// its own yet, internal/assistant/owndb): it holds the move's lock share there while it runs, so another
	// process's move waits.
	OnHubDatabase bool
	// RotateSecretKey: the built-in manager's, whose secret.key started as a copy of the hub's, rotates it to a key
	// of its own once it runs on its own database (keyrotate.go). A manager made in the app made its own.
	RotateSecretKey bool
	// StopWhenRevoked: once the hub refuses the token, stop (bus.ErrRevoked) rather than try it every minute.
	StopWhenRevoked bool
	// TokenFirst (the built-in manager's own service, whose Main checked the token before anything else): any refusal
	// of it on a reconnect, a plain 401 too, stops it (bus.ErrRevoked): a hub that refuses it starts a built-in manager
	// of its own (a version from before this mode), or bound another service.
	TokenFirst bool
	Logf       func(format string, args ...any)
	// Ready is given the manager's Idle once its service is made (MainHooks.Ready); nil: nobody asks.
	Ready func(Idle)
	// PendingRestart is given BusHub.SetPendingRestart once BusHub is made (MainHooks.PendingRestart); nil: nobody asks.
	PendingRestart       func(func(bool))
	HubVersion           func(func() string)
	PreferManagerPackage func(func() bool)
	Handover             func(func(ctx context.Context, execChild func(ctx context.Context, handoverSpec string) error) (tookBack, canContinue bool, err error))
	BeforeDatabaseClose  func(*db.DB)
	// HostDataDir is the host's Persona data directory (~/.persona) used to read machine-uid for manager.hello.
	HostDataDir string
	// Errors is the process's log writer that reports its error lines (newErrorTee); nil: run makes one.
	Errors *errorTee
}

// run is a manager's process: its database, the computers, the extensions and the assistant itself on the hub's
// bus, until ctx ends (or the token is refused, with StopWhenRevoked: bus.ErrRevoked).
func run(ctx context.Context, build update.Build, o runOptions) error {
	if o.Errors == nil {
		o.Errors = newErrorTee(build)
	}
	stderr := o.Errors
	version := build.Version
	hub, token, deploy, home := o.Hub, o.Token, o.Deploy, o.Dir
	logf := o.Logf
	poolLimits, err := dbpools.LoadManagerLimits()
	if err != nil {
		return err
	}
	if o.SecretKey == "" {
		o.SecretKey = filepath.Join(home, managerconf.SecretKey)
	}
	if o.HandlesDir == "" {
		o.HandlesDir = home
	}
	if o.KBDir == "" {
		o.KBDir = filepath.Join(home, "data")
	}
	httpClient, onHubPins := managerhost.PinnedHubClient(hub, token, o.Fingerprint, o.FingerprintNext, o.ConfigFile, logf)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	if o.OnHubDatabase {
		// Still on the hub's database: the share of the move's lock while it runs, on a connection of its own let go
		// last (after the database closes), so another process's move waits for it (internal/assistant/owndb).
		share, err := db.HoldManagerShare(ctx, o.DatabaseURL)
		if err != nil {
			return fmt.Errorf("database: %w", err)
		}
		if owndb.MovedOut(ctx, o.DatabaseURL) { // another start moved its data while this one waited for the share
			share.Release()
			return errors.New("database: its data moved into its own database meanwhile (or the hub's database cannot tell): the next start runs there")
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			owndb.HoldShare(ctx, share, o.DatabaseURL, cancel, logf)
		}()
		defer func() { // after the database closed (deferred later): the watcher stopped, then the share goes
			cancel()
			<-watched
			share.Release()
		}()
	}
	database, err := db.Open(ctx, o.DatabaseURL, db.ManagerSet, poolLimits.Options(logf)...)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer func() {
		if o.BeforeDatabaseClose != nil {
			o.BeforeDatabaseClose(database)
		}
		database.Close()
	}()
	poolLimits.CheckCapacity(ctx, database, logf)
	holder := writerLeaseHolderID(o.ID)
	leaseStart, err := dbpools.StartMainWriterLeaseSession(ctx, database, database, holder, defaultWriterLeaseTTL, defaultWriterLeaseRetry, defaultWriterLeaseReleaseTimeout, stop, logf)
	if err != nil {
		return fmt.Errorf("writer lease: %w", err)
	}
	leaseSession, handoverGen, inProbation, isTakeBack := leaseStart.Session(), leaseStart.HandoverGen(), leaseStart.InProbation(), leaseStart.TakeBack()
	defer leaseSession.StopAndRelease()
	defer func() {
		_ = spendcap.Default().ShutdownWithTimeout(3 * time.Second)
		spendcap.Default().Configure(spendcap.WithWindowStore(nil))
	}()
	var stageBReady chan struct{}
	if inProbation {
		stageBReady = make(chan struct{})
	}
	keyDone, err := managerhost.StartSecretKeyRotation(ctx, o.RotateSecretKey && !o.OnHubDatabase, stageBReady,
		func(rctx context.Context) (bool, error) {
			return models.RotateSecretKey(rctx, database, home, o.SecretKey, logf)
		},
		func(rctx context.Context) { models.KeepDroppingOldKey(rctx, database, home, o.SecretKey, logf) }, logf)
	if err != nil {
		return err
	}
	defer func() {
		stop()
		<-keyDone
	}()
	// The user's computers are the manager's: it connects them itself (internal/devices, docs/server/machines.md "Who connects to computers").
	var bh *BusHub
	var svc *Service
	report := func(err error) { logf("extension host: %v", err) }
	dialRelay := func(ctx context.Context, query string) (*websocket.Conn, error) {
		return bus.DialAt(ctx, hub, token, httpClient, devicewire.RelayPath, query)
	}
	machineAliases := managerconf.MachineAliases(o.ConfigFile, logf)
	// ConfigFile: its usage section (the account-pool gateways and their keys) is the devices', read and written there.
	peers, devs := managerhost.New(devices.Options{Edition: build.Edition, PackageHub: func() *bus.Client { return bh.Client() }, Store: database, ConfigFile: o.ConfigFile, SecretKey: o.SecretKey, TailcatKey: o.TailcatKey, ManagerID: o.ID,
		MachineAliases: machineAliases,
		UsageOwners:    managerhost.DeferredUsageOwners(&svc, (*Service).usageOwners),
		OnSessionUsage: func(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, _ string, byModel map[string]proto.UsageCounts, incremental bool) {
			budgetRuntime(svc).RecordSessionUsage(ctx, machine, session, byModel, incremental)
		},
		StopLossSnapshot: func(ctx context.Context) (proto.StopLossSnapshot, error) {
			return stopLossCtrl(svc).Hydrate(ctx)
		},
		StopLossCheck: func(ctx context.Context, target stoploss.Target) stoploss.Decision {
			return evalStopLossTarget(svc, ctx, target)
		},
		Logf:         log.New(stderr, "devices: ", log.LstdFlags).Printf,
		ProjectState: func(st devicewire.States) devicewire.States { return svc.logicalHistory().LogicalProjectStates(st) },
		Answer: func(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
			if !waitsOnPerson(method) && method != "mcp.tools" { // discovery watches reconnect after restart; actual tool calls hold idle
				svc.nodeAnswering.Add(1)
				defer svc.nodeAnswering.Add(-1)
			}
			// Not confirmed yet: nothing of the assistant's (machine_trust.go). Past that, the interactions and the MCP tools too (fleet_events.go).
			return svc.logicalHistory().AnswerNode(ctx, machine, method, params, svc.machineTrust)
		},
		Event: func(machine, event string, params json.RawMessage) bool {
			return svc.logicalHistory().NodeEvent(machine, event, params)
		},
		Detached:               func(machine string) { svc.NodeDetached(machine) },
		HiddenAgentDirsChanged: func(machine string) { svc.HiddenAgentDirsChanged(machine) },
		ArchivedRow:            func(m, id string) (proto.Session, bool, bool) { return svc.agentArchives.snapshot.Row(m, id) },
		Location:               func() *time.Location { return svc.location(context.Background()) },
		UpdateHandoffGrace:     func() time.Duration { return nodeupdate.HandoffGrace(svc.hello(context.Background())) },
		PromptLanguage:         func() string { return answerLanguage(svc.hello(context.Background()).Locale) },
		OnConnected:            func(machine string) { svc.NodeConnected(ctx, machine) },
		OnResumed:              func(machine string) { svc.NodeConnected(ctx, machine) },
		// The messages held for a machine's Agents changed (devices held.go): its rows again, nothing else of a list.
		HeldChanged: func(machine string) { svc.publishSessions(machine) },
		NodeUpdateFailed: func(machine, name, from, target string) { // an automatic update failed for good (#24921): the owner is pushed
			svc.deliverCardThen(cardNodeUpdateFailed, nodeupdate.FailedNotice(svc.lang(context.Background()), machine, name, from, target), nil)
		},
		// Manager-side checks appended to node.doctor / node.doctor.fix (execution_doctor.go).
		DoctorChecks: func(ctx context.Context, machine string, lang i18n.Lang, fix bool) []devicewire.DoctorCheck {
			return svc.models().MachineDoctorChecks(ctx, machine, lang, fix)
		},
		SyncAssistantHistory: func(ctx context.Context, machine, session string) {
			if live, ok := svc.session(ctx, machine, session); ok {
				_ = svc.historySync(ctx, database, machine, live)
			}
		},
		// A new connection gets its settings and Persona's launchers (models_launchers_push.go), and is asked for its Agents'
		// lines (#25219); one waiting to be confirmed gets them when it is (trustChanged, machine_trust.go).
		NodeCalls: func(ctx context.Context, machine string) []devicewire.NodeCall {
			calls := svc.models().NodeConnectCalls(ctx, machine)
			if c, ok := svc.ownerWords().NodeConfigureCall(machine, svc.logicalHistory().PhysicalDevices()); ok && !svc.machinePending(ctx, machine) {
				calls = append(calls, c)
			}
			return calls
		},
		LocalLaunchers: func(ctx context.Context, machine string) bool { return svc.models().HasLocalLauncher(ctx, machine) },
		DialRelay:      dialRelay,
		Connected:      func() bool { return bh.Client().Peer() != nil },
		// The official DeepSeek launchers' prepaid balances (#11825): the manager holds their sealed keys.
		LauncherBalances:    func(ctx context.Context) ([]proto.UsageAccount, bool) { return svc.models().LauncherBalances(ctx) },
		WriterEpoch:         leaseSession.Epoch,
		IsProbation:         func() bool { l := leaseSession.Handle().Current(); return l != nil && l.Probation },
		SideEffectGate:      leaseSession.Gate(),
		OnStaleManagerEpoch: func() { svc.observeStoreWriteErr(db.ErrWriterLeaseLost) },
		Hub:                 lazyHost{c: func() *bus.Client { return bh.Client() }, devicesChanged: func() { svc.invalidateDevicesList() }}}, report)
	if stageBReady != nil {
		peers.SetStartGate(stageBReady)
	}
	assistantStore := repositorystore.New(database)
	modulesOff := ReadStartupModules(ctx, assistantStore, o.KBDir, logf)
	var stopForRestart func()
	if managerhost.RestartSupervised(o.ID, deploy, os.Getpid()) {
		stopForRestart = stop
	}
	var restoredHandoverGen atomic.Int64
	var onProbationReady func(context.Context) error
	var onStageBReady func()
	var onFirstHello func(context.Context)
	if inProbation {
		onProbationReady = func(cctx context.Context) error {
			return dbpools.ConfirmMainProbationWithHealth(cctx, database, leaseSession, handoverGen, restoredHandoverGen.Load(),
				func(sctx context.Context, g int64) error { return ConfirmHandoverSnapshot(sctx, svc, g) },
				bh.SendManagerHandover, bh.CloseConn, devs.BroadcastHandover, logf)
		}
		onStageBReady = func() { close(stageBReady) }
	} else if isTakeBack {
		onFirstHello = func(fctx context.Context) {
			dbpools.NotifyTakeBackAborted(fctx, leaseSession, handoverGen, bh.SendManagerHandover, devs.BroadcastHandover, logf)
		}
	}
	bh = NewBusHub(BusOptions{ID: o.ID, Hub: hub, Token: token, HTTPClient: httpClient, OnHubPins: onHubPins, Version: version, Deploy: deploy,
		HostDataDir: o.HostDataDir, ConfigFile: o.ConfigFile, Outbox: database,
		Logf: logf, Devices: devs, StopWhenRevoked: o.StopWhenRevoked, StopWhenRejected: o.TokenFirst,
		StopForRestart: stopForRestart, OnWake: leaseSession.VerifyWake, SideEffectGate: leaseSession.Gate(),
		HandoverGen: handoverGen, OnProbationReady: onProbationReady, OnStageBReady: onStageBReady, OnFirstHello: onFirstHello})
	bh.initDRQuarantine(ctx)
	svc = New(Options{Hub: bh, Store: func() Store { return assistantStore }, Logf: logf, Devices: devs,
		ModulesOff: modulesOff,
		KB:         &knowledge.Options{Dir: o.KBDir, KeyDir: o.HandlesDir}, SecretKey: o.SecretKey,
		Trust: devs, AgentDirs: devs, HerdrSessions: devs, OrcaChats: devs, ID: o.ID, Build: version, RepositoryConfig: o.ConfigFile,
		RemoteImageCache: filepath.Join(home, "cache", "remote-images")})
	// Bind document delivery before exposing the service to requests or reconnects.
	svc.initSpaceDocs(ctx)
	_ = stopLossCtrl(svc)
	// The assistant's pages (Dashboards, #15017) are the built-in manager's: the hub relays the extensions' routes to
	// the default manager, and no other has pages (views/pages_ui.go).
	var pages extmgr.Pages
	if o.ID == assistantwire.AssistantID {
		pages = views.PagesHook(svc.viewsComp)
	}
	// The extensions, connectors and bots (internal/extmgr): the data directory here, its own sections in manager.json
	// (as moveConfig read and checked them) and its own secret.key.
	ext := peers.NewExtensions(extmgr.Options{Modules: moduleswitch.Off(modulesOff...), Dir: home, ConfigFile: o.ConfigFile, Config: o.ExtConfig, SecretKey: o.SecretKey,
		// The larkx component assembles its own channel policy behind the neutral guestdm port.
		GuestDM:              larkxdm.NewService(),
		ScopedReview:         svc.sessionReviews.scoped,
		BuiltinBootstraps:    settings.BuiltinBootstraps(reviews.WeeklyBootstraps(svc.location(ctx))),
		BuiltinModuleAliases: settings.BuiltinModuleAliases(),
		ModuleAliasesChanged: bh.PublishManagerStatus,
		EnableModule:         func(ctx context.Context, id string) error { return svc.moduleChanges.Enable(ctx, svc.store(), id) },
		Store:                database, Build: build, ManagerID: o.ID, HubURL: hub, HubClient: httpClient, HubProofKey: extwire.ProofKey(token), HubRemote: deploy != "child",
		WorkspaceTurns: func() extmgr.WorkspaceTurns { return svc.workspaceTurns() },
		Logf:           log.New(stderr, "extensions: ", log.LstdFlags).Printf,
		Hub:            lazyHost{c: bh.Client, b: func() *BusHub { return bh }}, Devices: devs,
		TranscriptionChanged: svc.transcriptionReadinessChanged,
		TracksChanged:        svc.tracksChanged,
		MCPToolsChanged:      svc.extensionToolsChanged,
		AssistantTools:       svc.toolsNow,
		AnswerableCalls:      urgentcall.AnswerableCalls(svc.urgentcall(), database, time.Now, svc.extensionReadableSpaces),
		// The model providers' keys that are references, for their provider extensions' details (launcher_secrets.go).
		LauncherReferences: svc.models().LauncherReferences,
		AssistantMachine:   func() string { return svc.mainMachine(context.Background()) },
		DialRelay:          dialRelay,
		Connection: func() any {
			if p := bh.Client().Peer(); p != nil {
				return p
			}
			return nil
		},
		Lang:         func() i18n.Lang { return svc.lang(context.Background()) },
		Timezone:     svc.userTZ,
		OnSendFact:   svc.approvalDurable().NotifySentRow,
		DRQuarantine: bh.drQuarantined,
		Pages:        pages, LegacyUIPlaces: legacyUIPlacementFeed, PublicURL: func() string { return svc.hello(context.Background()).PublicURL }}, bh, svc)
	svc.backgroundComponents.prepareOutbound = extmgr.OutboundPreparer(ext)
	bh.opts.Extensions = ext.SocketRelay(extmgr.Options{DialRelay: dialRelay, AssistantSocket: svc.ServeSocket, Logf: logf})
	if ext != nil {
		svc.SetExtensions(ext)
		o.Errors.ext.Store(ext)
		defer o.Errors.ext.Store(nil)
	}
	if o.PendingRestart != nil {
		o.PendingRestart(bh.SetPendingRestart)
	}
	if o.HubVersion != nil {
		o.HubVersion(devs.AdvertisedHubVersion)
	}
	if o.PreferManagerPackage != nil {
		o.PreferManagerPackage(func() bool { return devs.ManagerPackagePreferred(version) })
	}
	if filepath.IsAbs(o.HostDataDir) && svc.decisionScratchRoot == "" {
		svc.decisionScratchRoot = filepath.Join(o.HostDataDir, "assistant", ".scratch")
	}
	svc.running.Store(&ctx)
	svc.setWriterLeaseLostHandler(leaseSession.TriggerLost)
	svc.writerLease.SetFence(leaseSession.Fence())
	svc.writerLease.SetRenewPaused(leaseSession.RenewPaused())
	handoverCtrl := newServiceHandoverController(database, database, leaseSession, bh, svc, devs, holder, logf)
	bh.SetHandoverController(handoverCtrl)
	if o.Handover != nil {
		o.Handover(func(hctx context.Context, execChild func(context.Context, string) error) (bool, bool, error) {
			out, herr := handoverCtrl.Coordinator().RunParentHandover(hctx, func(cctx context.Context, prep *dbpools.PreparedHandover) error {
				return execChild(cctx, prep.EnvSpec())
			})
			return out.RolledBack(), out.RolledBack() || !errors.Is(herr, dbpools.ErrHandoverTakeBackFailed), herr
		})
	}
	restoredGen, err := dbpools.SettleMainHandoverRestoreWithHealth(ctx, database, database, leaseSession, leaseStart,
		func(rctx context.Context) (int64, error) { return RestoreHandoverSnapshot(rctx, svc) },
		func(cctx context.Context, g int64) error { return ConfirmHandoverSnapshot(cctx, svc, g) }, logf)
	if err != nil {
		return err
	}
	restoredHandoverGen.Store(restoredGen)
	go func() {
		if stageBReady != nil {
			select {
			case <-stageBReady:
			case <-ctx.Done():
				return
			}
		}
		svc.northStar().RecordingStarted(ctx)
	}()
	if o.Ready != nil {
		o.Ready(func(ctx context.Context) idleness.Report { return managerIdle(ctx, bh, svc, peers) })
	}
	logf("connecting to %s as %s", hub, o.ID)
	var developmentDone chan *managerupdate.DevelopmentImage
	if o.ID != assistantwire.AssistantID || o.Deploy == DeployService {
		updateDir := home
		activeDatabase := database
		if o.ID == assistantwire.AssistantID {
			updateDir = managerconf.DefaultDir(home)
			activeDatabase = nil // the Hub owns the built-in Manager's cutover
		}
		developmentDone = make(chan *managerupdate.DevelopmentImage, 1)
		go func() {
			var image *managerupdate.DevelopmentImage
			defer func() { developmentDone <- image }()
			if err := bh.Wait(ctx); err == nil {
				if err := managerupdate.MarkReady(home, build); err != nil {
					logf("manager update readiness: %v", err)
				}
				image = devupdate.Follow(ctx, updateDir, o.HostDataDir, build, devs, func(ctx context.Context) idleness.Report {
					return managerIdle(ctx, bh, svc, peers)
				}, logf, activeDatabase)
				if image != nil {
					stop()
				}
			}
		}()
	}
	err = peers.Run(ctx, stop, func(ctx context.Context) error { return bh.Run(ctx, svc) })
	if !handoverCtrl.Prepared() {
		if l := database.WriterLease(); l == nil || !l.Probation {
			snapCtx, snapCancel := context.WithTimeout(db.Control(context.Background()), defaultWriterLeaseReleaseTimeout)
			if _, serr := CaptureHandoverSnapshot(snapCtx, svc); serr != nil {
				logf("handover snapshot capture on stop: %v", serr)
			}
			snapCancel()
		}
	}
	if developmentDone != nil {
		if image := <-developmentDone; image != nil {
			return image
		}
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// lazyHost is the bus client, made after the devices that use it. Its apps' live updates (ws.broadcast) go through
// the outbox like the assistant's (outbox.go), when b gives one.
type lazyHost struct {
	c              func() *bus.Client
	b              func() *BusHub
	devicesChanged func()
}

func (l lazyHost) Call(ctx context.Context, method string, params, out any) error {
	err := l.c().Call(ctx, method, params, out)
	// A Link rename or transport switch can change the hub's list before it replies (#22242).
	if err == nil && l.devicesChanged != nil {
		switch method {
		case devicewire.MethodRename, devicewire.MethodLinkSwitchBegin, devicewire.MethodLinkSwitchEnd:
			l.devicesChanged()
		}
	}
	return err
}

func (l lazyHost) Notify(event string, params any) error {
	if bc, ok := params.(Broadcast); ok && event == assistantwire.EventBroadcast && l.b != nil {
		if bh := l.b(); bh != nil && bh.out != nil {
			return bh.sendBroadcast(bh.serveCtx(), bc)
		}
	}
	return l.c().Notify(event, params)
}

// hubConfig is what the assistant reads of the hub's hub.json.
type hubConfig struct {
	DatabaseURL string `json:"database_url"`
	Listen      string `json:"listen"`
}

// readHubConfig reads hub.json in the data directory (~/.persona, or ~/.persona) with the environment over it, as the
// hub does (its envOverrides); a missing file is no error.
func readHubConfig() (hubConfig, error) {
	cfg, err := readHubConfigAt(identity.HomeDir())
	if err == nil {
		// How long a logical conversation's input may wait for its receipt before it expires (logical_undelivered.go).
		if d, ok := logicalhistory.LogicalInputDeadlineFrom(identity.Getenv("PERSONA_INPUT_DELIVERY_DEADLINE")); ok {
			logicalhistory.LogicalInputDeliveryDeadline = d
		}
	}
	return cfg, err
}

func readHubConfigAt(home string) (hubConfig, error) {
	url, listen, err := managerhost.ReadHubConfigAt(home)
	return hubConfig{DatabaseURL: url, Listen: listen}, err
}

// errorTee is the manager process's log writer: lines go to stderr, and its error lines become the manager's error
// reports while an extension takes them (ext is set once the manager exists).
type errorTee struct {
	*errreport.Tee
	ext *atomic.Pointer[extmgr.Manager]
}

func newErrorTee(build update.Build) *errorTee {
	ref := &atomic.Pointer[extmgr.Manager]{}
	b := errreport.Build{Source: wire.ErrorSourceManager, Release: build.Version, Commit: build.Commit}
	if build.Number > 0 {
		b.Build = strconv.FormatInt(build.Number, 10)
	}
	return &errorTee{ext: ref, Tee: &errreport.Tee{W: os.Stderr, Build: b,
		On:   func() bool { return ref.Load().ErrorReportsAsked() },
		Sink: func(r wire.ErrorReport) { ref.Load().ReportOwn(r) }}}
}

// usageOwners snapshots the same books the direction tree uses, once per
// background write batch. It never asks a node or reads a transcript.
func (s *Service) usageOwners(ctx context.Context, sessions map[string][]string) (devices.UsageOwnerLookup, error) {
	saved, ok := s.settingsLastGood(ctx)
	if !ok {
		return nil, errAssistantSettingsUnread
	}
	cfg := s.effective(ctx, saved)
	_, index, err := s.logicalHistory().ReadLogicalIndex(false, true)
	if err != nil {
		return nil, err
	}
	special, known, err := s.directionSpecialSessions(ctx, cfg)
	if err != nil {
		return nil, err
	}
	records, err := s.directionSessionRecords(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	for key := range special {
		if d := s.directions().Of(key[1]); d != nil && d.Outside != nil {
			delete(special, key) // registered for workers, no leader conversation
		}
	}
	owners, err := managerhost.NewUsageMembershipWithStore(ctx, s.store(), cfg.Main, special, known, sessions, s.physicalAliases)
	if err != nil {
		return nil, err
	}
	for key, e := range s.directionEntries(records) {
		owners.File(key, e.Direction, e.live())
	}
	links, _ := s.todos.agentLinks()
	for _, l := range links {
		owners.Link(l.MachineID, l.SessionID, l.todo, l.direction, l.directionStored, l.LinkedAt, l.ReleasedAt, l.DismissedAt)
	}
	return owners.Lookup(s.canonical, conversationhistory.IndexLookup(index, s.physicalAliases), func(directions map[string]string) map[string]string {
		items := s.treeTodos()
		return s.directionOwners(items, true).resolveEffectiveDirections(items, directions)
	}), nil
}
