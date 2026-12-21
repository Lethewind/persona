package hub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procs"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// The edge keeps the public ports while hub slots start, switch and drain.
// Docker slots register over the shared control socket.

// EnvEdge set to 0 runs the hub without its edge.
const EnvEdge = "PERSONA_HUB_EDGE"

// maxSocketPath keeps the slots' socket paths under every system's limit for a Unix socket address (macOS: 104).
const maxSocketPath = 100

// ControlPath is the edge's control socket (`personad hub switch`).
func ControlPath() string { return filepath.Join(edgeRunDir(), "hub-edge.sock") }

func edgeRunDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(identity.DataDir(home), "run")
}

// edgeOff says why this hub serves without its edge, or "" when it runs behind one.
func edgeOff(b update.Build) string {
	_ = b
	switch {
	case runtime.GOOS != "linux" && runtime.GOOS != "darwin":
		return "the edge runs on Linux and macOS"
	case identity.Getenv(EnvEdge) == "0":
		return EnvEdge + "=0"
	}
	if p := filepath.Join(edgeRunDir(), "slot-a-65535.sock"); len(p) > maxSocketPath {
		return "the data directory's path is too long for its sockets (" + p + ")"
	}
	return ""
}

func listenEdgePorts(cfg *Config, logger *log.Logger) ([]net.Listener, error) {
	addrs := []string{cfg.Listen}
	if cfg.Public.TLSListen != "" {
		addrs = append(addrs, cfg.Public.TLSListen)
	}
	var lns []net.Listener
	for i, a := range addrs {
		ln, activated, err := listenTCP(a)
		if err != nil && i > 0 && tlsAddressGone(a, err) {
			// A moved TLS address can be skipped when another listener is available.
			logger.Printf("hub edge: %s is not an address of this machine now: no TLS port", a)
			continue
		}
		if err != nil {
			for _, l := range lns {
				_ = l.Close()
			}
			return nil, err
		}
		if activated {
			logger.Printf("hub edge: %s is the socket systemd passed", ln.Addr())
		}
		lns = append(lns, ln)
	}
	return lns, nil
}

// Serve is `personad hub run`: the hub behind its edge, or by itself where the edge does not run.
func Serve(ctx context.Context, b update.Build) error {
	claimInherited() // before anything can start a process (listen.go)
	procs.AtStart()  // at most procs.Max Ps here (the edge, or a hub serving by itself), and the cap for its children
	logger := log.New(os.Stderr, "", log.LstdFlags)
	if why := edgeOff(b); why != "" {
		if identity.Getenv(EnvEdge) != "" || runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
			logger.Printf("hub: serving without the edge: %s", why)
		}
		return Run(ctx, b)
	}
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	binary, err := runningBinary()
	if err != nil {
		return err
	}
	lns, err := listenEdgePorts(cfg, logger)
	if err != nil {
		return err
	}
	logUnclaimedInherited(logger.Printf)
	return hubedge.Run(ctx, hubedge.Options{
		Listeners: lns, Binary: binary, Args: []string{"hub", "slot"},
		RunDir: edgeRunDir(), Control: ControlPath(), Version: b.Version, Logf: logger.Printf,
		RestoreUpdate: func(build int64, cause error) (string, bool, error) {
			return restoreUpdateIn(update.Dir(), build, cause)
		},
		AdmitStart:              func(binary string) (bool, error) { return admitEdgeStart(update.Dir(), binary, 0) },
		AdmitSwitch:             func(m hubedge.Msg) error { return admitEdgeSwitch(ctx, update.Dir(), m) },
		ClaimActivationRollback: func(build int64, controlled bool) error { return claimEdgeRollback(update.Dir(), build, controlled) },
		ExecEdge: func(binary string, sockets []*os.File) error {
			return osproc.ExecKeepingListeners(binary, os.Args, os.Environ(), sockets, "")
		},
	})
}

// ServeExternalEdge is `personad hub edge --external-slots`: runs the edge alone, holding the hub's TCP ports and
// accepting externally managed blue/green slot containers over the shared run/ control socket.
func ServeExternalEdge(ctx context.Context, b update.Build) error {
	claimInherited()
	procs.AtStart()
	logger := log.New(os.Stderr, "", log.LstdFlags)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return errors.New("hub edge: external-slots edge runs on Linux and macOS only")
	}
	if p := filepath.Join(edgeRunDir(), "slot-green-65535.sock"); len(p) > maxSocketPath {
		return fmt.Errorf("hub edge: the data directory's path is too long for its sockets (%s)", p)
	}
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	lns, err := listenEdgePorts(cfg, logger)
	if err != nil {
		return err
	}
	logUnclaimedInherited(logger.Printf)
	return hubedge.Run(ctx, hubedge.Options{
		Listeners:     lns,
		RunDir:        edgeRunDir(),
		Control:       ControlPath(),
		Version:       b.Version,
		ExternalSlots: true,
		Logf:          logger.Printf,
	})
}

func restoreUpdateIn(dir string, build int64, cause error) (string, bool, error) {
	var p update.Pending
	ok, err := update.Load(update.PendingPath(dir), &p)
	store := installState(dir)
	if err != nil || !ok || (build != 0 && p.ToBuild != build) {
		status, inspectErr := store.Inspect()
		// Confirmation retires pending before resolving the attempt. The serving build still owns the commit.
		if err == nil && !ok && inspectErr == nil && build != 0 && status.Phase() == installupgrade.Committed() &&
			status.Intent().IsCutoverBuild(build) {
			return "", false, fmt.Errorf("%w: %w", hubedge.ErrUpdateCommitted, installupgrade.ErrInstallState)
		}
		if inspectErr != nil || status.Phase() != installupgrade.NoAttempt() {
			return "", false, errors.Join(installupgrade.ErrInstallState, inspectErr)
		}
		return "", false, err
	}
	if err := store.RollbackPrograms(p.ControlledAttempt, func() error { return update.RestoreAll(p) }); err != nil {
		if p.ControlledAttempt != "" && errors.Is(err, installupgrade.ErrInstallState) {
			if status, inspectErr := store.Inspect(); inspectErr == nil {
				id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
				if status.Resolved(id) {
					return "", false, nil
				}
				if matchesAttempt(status, p) && status.Phase() == installupgrade.Committed() {
					return "", false, fmt.Errorf("%w: %w", hubedge.ErrUpdateCommitted, err)
				}
			}
		}
		log.Printf("hub edge: restore %s: %v", p.Prev, err)
		return "", false, err
	}
	l := i18n.Default
	reason := i18n.T(l, "hub-selfupdate.reason_not_confirmed")
	if cause != nil {
		reason = i18n.T(l, "hub-selfupdate.reason_no_takeover", i18n.Args{"error": cause.Error()})
	}
	if err := update.Save(update.RolledBackPath(dir), update.RolledBack{FromVersion: p.FromVersion, ToVersion: p.ToVersion,
		ToBuild: p.ToBuild, Started: p.Started, At: time.Now(), Reason: reason, Auto: p.Auto, Development: p.Development, Backup: p.Backup}); err != nil {
		log.Printf("hub edge: save rollback marker: %v", err)
		return "", false, err
	}
	if err := os.Remove(update.PendingPath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	update.ClearDevelopmentAdoption(dir, p)
	return p.RunPath(), true, nil
}

// RunSlot verifies a standby before activation and serves until its edge releases it.
func RunSlot(ctx context.Context, b update.Build) error {
	claimInherited() // before anything can start a process (listen.go); the edge's pipes stay readable here
	procs.AtStart()  // the edge's cap, out of the environment before the slot starts anything
	slot, err := hubedge.FromEnv()
	if err != nil {
		return err
	}
	if slot == nil {
		return errors.New("hub slot: only the hub's edge starts slots (personad hub run)")
	}
	return runSlot(ctx, b, slot)
}

// RunRegisteredSlot is `personad hub slot --register --slot <name> [--standby]`: connects to an external-slots edge
// over the shared control socket and serves the same slot lifecycle as RunSlot.
func RunRegisteredSlot(ctx context.Context, b update.Build, slotName string, standby bool) error {
	claimInherited()
	procs.AtStart()
	slot, err := hubedge.Register(ctx, ControlPath(), slotName, standby, b.Version, b.Number)
	if err != nil {
		return err
	}
	return runSlot(ctx, b, slot)
}

func runSlot(ctx context.Context, b update.Build, slot *hubedge.Slot) error {
	defer slot.Close()
	slot.Hello(b.Version, b.Number)
	logger := slot.Logger()
	// An update that keeps failing goes back before anything else can fail, the config included (selfupdate.go).
	fail := func(err error) error {
		slot.Failed(err.Error())
		return err
	}
	boot := newUpdater(&Hub{build: b, version: b.Version, logger: logger, slot: slot})
	updating, err := boot.boot()
	if err != nil {
		return fail(fmt.Errorf("update recovery: %w", err))
	}
	cfg, err := boot.loadStartupConfig()
	if err != nil {
		return fail(err)
	}
	if slot.Standby {
		if violations, err := db.CheckEmbeddedMigrations(db.AllSets); err != nil {
			return fail(fmt.Errorf("migration contract: %w", err))
		} else if len(violations) > 0 {
			return fail(fmt.Errorf("%w: %s", db.ErrContractMigration, violations[0].String()))
		}
		if boot.controlledBoot == nil {
			cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			err := db.RequireMigrationCompatibility(cctx, cfg.DatabaseURL, db.CurrentCompatibility(db.HubMigrationTrack()))
			cancel()
			if err != nil {
				return fail(fmt.Errorf("database: %w", err))
			}
		}
		if err := slot.StandbyReady(ctx); err != nil {
			if errors.Is(err, hubedge.ErrReleased) {
				return nil // not wanted after all
			}
			return err
		}
	}
	// The edge's release is the planned stop, like SIGTERM (restart.go beginStop).
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-slot.Released():
			cancel()
		case <-ctx.Done():
		}
	}()
	if err := runConfigured(ctx, b, cfg, updating, slot, boot.controlledBoot); err != nil {
		return fail(err)
	}
	return nil
}
