package manager

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/managerupdate"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/update"
)

// --- run ----------------------------------------------------------------------------------------------------------

// restart starts the program again once a new token is there (reexec; tests: nil, run again in this process).
var restart = reexec

func cmdRun(ctx context.Context, e *env, build update.Build, args []string) error {
	fs := flag.NewFlagSet("manager run", flag.ContinueOnError)
	fs.SetOutput(e.stdout)
	dir := fs.String("dir", "", i18n.T(e.l(), "manager-cli.flag_dir"))
	join := fs.Bool("join", false, i18n.T(e.l(), "manager-cli.flag_run_join"))
	dbURL := fs.String("database-url", "", i18n.T(e.l(), "manager-cli.flag_run_database_url", i18n.Args{"env": databaseEnv}))
	fp := fs.String("fingerprint", "", i18n.T(e.l(), "manager-cli.flag_run_fingerprint"))
	plain := fs.Bool("allow-plaintext", false, i18n.T(e.l(), "manager-cli.flag_run_allow_plaintext"))
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if *join != (len(pos) == 2) || (!*join && len(pos) != 0) {
		return errUsage
	}
	d := *dir
	if *join && (d == "" || !fileExists(filepath.Join(d, managerconf.File))) {
		dbAt := *dbURL
		if dbAt == "" {
			dbAt = e.getenv(databaseEnv)
		}
		joined, _, err := Join(ctx, JoinOptions{Hub: pos[0], Code: pos[1], Lang: e.l(), Dir: d, DatabaseURL: dbAt, Fingerprint: *fp,
			CheckDocker: e.dockerProblem, Warn: e.stdout, AllowPlaintext: *plain})
		var ce ConfigError
		switch {
		case err == nil:
			d = joined
			fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.run_joined", i18n.Args{"directory": d}))
		case errors.As(err, &ce) && d == "":
			// No directory to wait on: watching for "the one manager of this computer" would take up another
			// manager's directory when there is exactly one. A container always names its --dir; anyone else gets the
			// configuration error (exit 2).
			return err
		case errors.As(err, &ce):
			// The same command can't do better next time (a used or expired code, a refused plaintext join, no
			// database it can have), and a container's --restart unless-stopped starts it again on any exit, exit 2 too: wait,
			// not dialing, until a join run by hand into the directory writes manager.json, as after a revoke.
			fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.run_join_waiting", i18n.Args{"error": err, "directory": shellQuote(d)}))
			if err = waitJoined(ctx, d); err != nil {
				return err
			}
			fmt.Fprint(e.stdout, i18n.T(e.l(), "manager-cli.run_joined_config_ready", i18n.Args{"directory": d}))
		default:
			return err
		}
	}
	if d == "" {
		if d, err = onlyManager(e.l()); err != nil {
			return err
		}
	}
	return e.runManager(ctx, build, d)
}

// Run runs the manager in dir until ctx ends. When the hub refuses its token it says so and waits — not dialing —
// until manager.json has another one (`personad manager join` with a new code, into the same directory), so a
// service manager that restarts it does not turn into a loop of refused connections.
func Run(ctx context.Context, build update.Build, dir string, out io.Writer) error {
	return newEnv(out).runManager(ctx, build, dir)
}

// runManagerWith is the independent manager itself (tests: a stand-in).
var runManagerWith = assistant.RunManagerWith

// shouldWatchBinary says whether `personad manager run` is running under an external service supervisor
// (systemd/launchd via PERSONA_ASSISTANT_DEPLOY=service) rather than as a one-shot CLI run, container, hub child,
// or development trial worker.
func shouldWatchBinary(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	if strings.TrimSpace(getenv("PERSONA_DEVELOPMENT_MANAGER_WORKER")) != "" {
		return false
	}
	return strings.TrimSpace(getenv("PERSONA_ASSISTANT_DEPLOY")) == assistant.DeployService
}

func (e *env) runManager(ctx context.Context, build update.Build, dir string) error {
	osproc.SealInherited() // what a parent left inheritable reaches none of what the manager starts (osproc)
	osproc.ReapInherited() // after reexec, what the previous image started is this one's child (osproc)
	out := e.stdout
	env := os.Environ()      // as it started: RunManager points PERSONA_HOME at dir
	hostDataDir := dataDir() // host's ~/.persona captured before RunManager redirects PERSONA_HOME to dir
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	err = managerupdate.RunDevelopment(ctx, dir, build, out, func(ctx context.Context) error {
		return e.runBoundManager(ctx, build, dir, hostDataDir, env, out)
	})
	worker := managerupdate.IsUpdateWorker(dir, build)
	if errors.Is(err, managerupdate.ErrReloadLauncher) && !worker {
		if shouldWatchBinary(e.getenv) {
			return nil // the supervisor starts the installed launcher again
		}
		return reexec(env)
	}
	return managerDatabaseStartError(err)
}

func (e *env) runBoundManager(ctx context.Context, build update.Build, dir, hostDataDir string, env []string, out io.Writer) error {
	// OTLP export when the environment (or the host's hub.json) names a Collector, as the hub's own manager does
	// (managercli.Assistant), from the process that runs the manager, not a development run's supervisor; the
	// computers' names are added once its extensions know them (extmgr.Manager.Run).
	defer telemetry.Start("persona-manager", build.Version, telemetry.HubBlock(hostDataDir), nil, log.Printf).Stop()
	var watch *binaryWatch
	supervised, worker := shouldWatchBinary(e.getenv), managerupdate.IsUpdateWorker(dir, build)
	if (runtime.GOOS == "linux" || runtime.GOOS == "darwin") && build.Channel != update.Docker &&
		strings.TrimSpace(e.getenv("PERSONA_DEVELOPMENT_MANAGER_WORKER")) == "" {
		watch = newBinaryWatchWithGuard(out, filepath.Join(dir, binaryRestartGuardFile))
	} else if worker {
		if path, seen := launcherBinary(); seen != nil {
			watch = &binaryWatch{path: path, seen: seen, out: out}
		}
	}
	if watch != nil {
		watch.logPrefix = "manager"
		watch.waitUntilIdle = true
		watch.hostDataDir = hostDataDir
	}
	for {
		before, err := managerconf.ReadManagerConfig(dir)
		if err != nil {
			return ConfigError{err} // the service needs a valid binding
		}
		run, stop := context.WithCancel(ctx)
		var idle atomic.Pointer[assistant.Idle]
		var pendingFn atomic.Pointer[func(bool)]
		var pendingState atomic.Bool
		var handoverFn atomic.Pointer[func(context.Context, func(context.Context, string) error) (bool, bool, error)]
		setPending := func(v bool) {
			pendingState.Store(v)
			if fn := pendingFn.Load(); fn != nil {
				(*fn)(v)
			}
		}
		var renew atomic.Bool
		watched := make(chan struct{})
		if watch != nil {
			go func() {
				defer close(watched)
				for {
					if !watch.nextWith(run, func() assistant.Idle {
						if p := idle.Load(); p != nil {
							return *p
						}
						return nil
					}, setPending) {
						return
					}
					if assistantwire.HotHandoverEnabled() && !worker && restart != nil {
						if hfn := handoverFn.Load(); hfn != nil && *hfn != nil {
							if tookBack, canContinue, herr := (*hfn)(run, func(cctx context.Context, spec string) error {
								return watch.execHotHandover(cctx, env, spec)
							}); herr != nil {
								if tookBack {
									fmt.Fprintf(out, "manager: hot handover failed (%v); resumed via takeback\n", herr)
									continue
								}
								if canContinue && run.Err() == nil {
									fmt.Fprintf(out, "manager: hot handover aborted before cutover (%v); continuing\n", herr)
									continue
								}
								fmt.Fprintf(out, "manager: hot handover takeback failed (%v); stopping\n", herr)
								stop()
								return
							}
						}
					}
					renew.Store(true)
					stop()
					return
				}
			}()
		} else {
			close(watched)
		}
		var acknowledgeStop func() error
		var stopErr error
		err = runManagerWith(run, build, dir, assistant.MainHooks{
			PrepareDatabase: func(ctx context.Context, dir string, c *managerconf.ManagerConfig) error {
				controlled, err := managerupdate.AdmitManagerStartup(ctx, dir, build, c.DatabaseURL)
				if err != nil {
					return err
				}
				if controlled {
					return checkManagerDatabase(ctx, dir, c.DatabaseURL, e.l())
				}
				_, err = e.prepareDatabase(ctx, dir, c)
				return err
			},
			BeforeDatabaseClose: func(database *db.DB) {
				acknowledgeStop, stopErr = managerupdate.ObserveManagerShutdown(dir, build, database)
			},
			HostDataDir:          hostDataDir,
			Ready:                func(p assistant.Idle) { idle.Store(&p) },
			HubVersion:           watch.setHubVersion,
			PreferManagerPackage: watch.setPreferPackage,
			Handover: func(fn func(context.Context, func(context.Context, string) error) (bool, bool, error)) {
				handoverFn.Store(&fn)
			},
			PendingRestart: func(fn func(bool)) {
				pendingFn.Store(&fn)
				if pendingState.Load() {
					fn(true)
				}
			},
		})
		stop()
		<-watched
		if stopErr != nil {
			return errors.Join(err, stopErr)
		}
		if acknowledgeStop != nil && (err == nil || errors.Is(err, context.Canceled)) {
			return errors.Join(err, acknowledgeStop())
		}
		if renew.Load() && ctx.Err() == nil {
			if worker && watch.prepareExitForNew(ctx) {
				return managerupdate.ErrReloadLauncher
			}
			if supervised && watch.prepareExitForNew(ctx) {
				return nil // exit cleanly so systemd/launchd starts the new binary
			}
			if !supervised {
				watch.restartOnNew(ctx, env)
			}
			continue
		}
		id := ""
		if before != nil {
			id = before.ID
		}
		switch {
		case errors.Is(err, bus.ErrSuperseded):
			if err := awaitSupersededStandby(ctx, id, before, managerToken(dir), out); err != nil {
				return err
			}
		case errors.Is(err, bus.ErrRevoked):
			if before != nil {
				if cur, rErr := managerconf.ReadManagerConfig(dir); rErr == nil && cur.Token == before.Token {
					before.Fingerprint, before.FingerprintNext = cur.Fingerprint, cur.FingerprintNext
				}
			}
			fmt.Fprint(out, i18n.T(e.l(), "manager-cli.run_token_revoked", i18n.Args{"id": id, "retry": revokedRetry, "directory": shellQuote(dir)}))
			if err := awaitRestartLang(ctx, e.l(), dir, before, out); err != nil {
				return err
			}
		default:
			return err
		}
		if restart != nil {
			if err := restart(env); err != nil {
				fmt.Fprintf(out, "manager: [%s] could not start again in place (%v): running it again here\n", id, err)
			}
		}
	}
}

// RunBuiltin is the built-in manager as a service of its own (`persona-manager assistant` with
// PERSONA_ASSISTANT_DEPLOY=service, docs/assistant/managers.md "The built-in manager as its own service"), on the
// binding in its manager.json. Not bound is a configuration error (exit 2: its unit does not restart it). Once the hub
// refuses its token (bound again, or a hub that starts the built-in manager itself again: assistant.mode child, a
// version from before the split) nothing of it runs until manager.json has another token or the hub takes this one
// again (awaitRestart), so it never runs next to the one that has the token; then it starts again in place. It also
// starts again in place on a new file where it runs from, one that runs, once it is idle (binaryWatch): nothing else
// restarts its service after an update.
func RunBuiltin(ctx context.Context, build update.Build, out io.Writer) error {
	return RunBuiltinWithCutover(ctx, build, out, nil, nil)
}

// RunBuiltinWithCutover exposes the installed service's existing startup and replacement decisions to its launcher.
func RunBuiltinWithCutover(ctx context.Context, build update.Build, out io.Writer, admit func() error, drain func() bool) error {
	home := dataDir()
	dir := managerconf.DefaultDir(home)
	// One at a time: a second one on the same binding would take turns on the bus with the first, both running the
	// computers and the extensions.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if !managerupdate.IsUpdateWorker(dir, build) {
		if err := lockFile(managerconf.BuiltinServiceLock(home)); err != nil {
			if errors.Is(err, errLocked) {
				return ConfigError{errors.New("another persona-manager assistant runs on this data directory as a service already")}
			}
			return err
		}
	}
	if admit != nil {
		if err := admit(); err != nil {
			return err
		}
	}
	err := managerupdate.RunDevelopment(ctx, dir, build, out, func(ctx context.Context) error {
		return runBuiltinBound(ctx, build, out, home, dir, admit, drain)
	}, "assistant")
	if errors.Is(err, managerupdate.ErrReloadLauncher) && !managerupdate.IsUpdateWorker(dir, build) {
		return nil
	}
	return err
}

func runBuiltinBound(ctx context.Context, build update.Build, out io.Writer, home, dir string, admit func() error, drain func() bool) error {
	l := i18n.Terminal()
	env := os.Environ()
	var watch *binaryWatch
	worker := managerupdate.IsUpdateWorker(dir, build)
	if !worker {
		watch = newBinaryWatch(out)
	} else if path, seen := launcherBinary(); seen != nil {
		watch = &binaryWatch{path: path, seen: seen, out: out}
	}
	if watch != nil {
		watch.waitUntilIdle = true
		watch.hostDataDir = home
	}
	for {
		if admit != nil {
			if err := admit(); err != nil {
				return err
			}
		}
		before, err := managerconf.ReadBinding(home)
		if err != nil { // not bound, or a manager.json that does not read: restarting cannot fix it (exit 2)
			return ConfigError{err}
		}
		// A new binary (an update): once it runs and nothing is going on, it stops and starts again on that one, as
		// the hub's child would with the hub (binaryWatch).
		run, stop := context.WithCancel(ctx)
		var idle atomic.Pointer[assistant.Idle]
		var pendingFn atomic.Pointer[func(bool)]
		var pendingState atomic.Bool
		var handoverFn atomic.Pointer[func(context.Context, func(context.Context, string) error) (bool, bool, error)]
		setPending := func(v bool) {
			pendingState.Store(v)
			if fn := pendingFn.Load(); fn != nil {
				(*fn)(v)
			}
		}
		var renew, drained atomic.Bool
		watched := make(chan struct{})
		if watch != nil {
			if drain != nil {
				watch.drainForCutover = func() bool {
					shouldDrain := drain()
					drained.Store(shouldDrain)
					return shouldDrain
				}
			}
			go func() {
				defer close(watched)
				for {
					if !watch.nextWith(run, func() assistant.Idle {
						if p := idle.Load(); p != nil {
							return *p
						}
						return nil
					}, setPending) {
						return
					}
					if assistantwire.HotHandoverEnabled() && !worker && !drained.Load() && restart != nil {
						if hfn := handoverFn.Load(); hfn != nil && *hfn != nil {
							if tookBack, canContinue, herr := (*hfn)(run, func(cctx context.Context, spec string) error {
								return watch.execHotHandover(cctx, env, spec)
							}); herr != nil {
								if tookBack {
									fmt.Fprintf(out, "assistant: hot handover failed (%v); resumed via takeback\n", herr)
									continue
								}
								if canContinue && run.Err() == nil {
									fmt.Fprintf(out, "assistant: hot handover aborted before cutover (%v); continuing\n", herr)
									continue
								}
								fmt.Fprintf(out, "assistant: hot handover takeback failed (%v); stopping\n", herr)
								stop()
								return
							}
						}
					}
					renew.Store(true)
					stop()
					return
				}
			}()
		} else {
			close(watched)
		}
		err = runAssistant(run, build, nil, assistant.MainHooks{
			Ready:      func(p assistant.Idle) { idle.Store(&p) },
			HubVersion: watch.setHubVersion,
			Handover: func(fn func(context.Context, func(context.Context, string) error) (bool, bool, error)) {
				handoverFn.Store(&fn)
			},
			PendingRestart: func(fn func(bool)) {
				pendingFn.Store(&fn)
				if pendingState.Load() {
					fn(true)
				}
			},
		})
		stop()
		<-watched
		if drained.Load() {
			// The supervisor must exit too: it holds the service lock until the worker finishes shutting down.
			return managerupdate.ErrReloadLauncher
		}
		if renew.Load() && ctx.Err() == nil {
			if worker {
				if watch.prepareExitForNew(ctx) {
					return managerupdate.ErrReloadLauncher
				}
				continue
			}
			watch.restartOnNew(ctx, env) // returns when it did not: the manager runs again on this code
			continue
		}
		if errors.Is(err, managerconf.ErrNotBound) {
			return ConfigError{err}
		}
		if cur, rErr := managerconf.ReadBinding(home); rErr == nil && cur.Token == before.Token {
			before.Fingerprint, before.FingerprintNext = cur.Fingerprint, cur.FingerprintNext
		}
		c := &managerconf.ManagerConfig{ID: assistantwire.AssistantID, Hub: before.Hub, Token: before.Token, Fingerprint: before.Fingerprint, FingerprintNext: before.FingerprintNext}
		switch {
		case errors.Is(err, bus.ErrSuperseded):
			if err := awaitSupersededStandby(ctx, assistantwire.AssistantID, c, builtinToken(home), out); err != nil {
				return err
			}
		case errors.Is(err, bus.ErrRevoked):
			fmt.Fprintf(out, "assistant: the hub no longer takes the built-in manager's token (bound again, or the hub "+
				"starts it itself again): not connecting, trying the same token every %s. To bind it again: persona-hub "+
				"manager-code on the hub's machine, then persona-manager join --builtin <hub address> <code>\n", revokedRetry)
			if err := awaitRestartWithLang(ctx, l, c, builtinToken(home), out); err != nil {
				return err
			}
		default:
			return err
		}
		if restart != nil {
			// The file there may be a new one by now: only one that runs (as for a new binary, binaryWatch).
			if watch != nil {
				if err := checkBinary(ctx, watch.path); err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					fmt.Fprintf(out, "assistant: %v: running it again here, on the code it has\n", err)
					if fi, err := os.Stat(watch.path); err == nil {
						watch.seen = fi
					}
					continue
				}
			}
			if err := restart(env); err != nil {
				fmt.Fprintf(out, "assistant: could not start again in place (%v): running it again here\n", err)
			}
		}
	}
}

// runAssistant is the built-in manager itself (tests: a stand-in).
var runAssistant = assistant.MainWith

// errLocked: another process holds the lock (lockFile).
var errLocked = errors.New("locked by another process")

// held keeps the locked files open for the life of the process.
var held []*os.File

// builtinToken reads the token in the built-in manager's binding ("" when it does not read).
func builtinToken(home string) func() string {
	return func() string {
		b, err := managerconf.ReadBinding(home)
		if err != nil {
			return ""
		}
		return b.Token
	}
}
