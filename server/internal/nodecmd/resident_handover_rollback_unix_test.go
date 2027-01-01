//go:build unix

package nodecmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var (
	handoverFixtureOnce sync.Once
	handoverFixtureDir  string
	handoverFixtureErr  error
)

func handoverFixtures(t *testing.T) (oldBin, nextBin string) {
	t.Helper()
	handoverFixtureOnce.Do(func() {
		dir, err := os.MkdirTemp("", "nodecmd-handover-fixtures-")
		if err != nil {
			handoverFixtureErr = err
			return
		}
		handoverFixtureDir = dir
		// Both at once: they differ only in the link step.
		versions := []string{"old", "next"}
		errs := make([]error, len(versions))
		var builds sync.WaitGroup
		for i, ver := range versions {
			builds.Go(func() {
				cmd := exec.Command("go", "build", "-o", filepath.Join(dir, ver), "-ldflags=-X main.version="+ver, "../nodeupdate/testdata")
				if out, err := cmd.CombinedOutput(); err != nil {
					errs[i] = fmt.Errorf("build fixture %s: %w: %s", ver, err, out)
				}
			})
		}
		builds.Wait()
		handoverFixtureErr = errors.Join(errs...)
	})
	if handoverFixtureErr != nil {
		t.Fatal(handoverFixtureErr)
	}
	return filepath.Join(handoverFixtureDir, "old"), filepath.Join(handoverFixtureDir, "next")
}

func copyFixtureExe(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readWatchPID(t *testing.T, marker string) int {
	t.Helper()
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("read pending marker %s: %v", marker, err)
	}
	var rec struct {
		WatchPID int `json:"watch_pid"`
	}
	if err := json.NewDecoder(strings.NewReader(string(raw))).Decode(&rec); err != nil {
		t.Fatalf("decode pending marker: %v", err)
	}
	if rec.WatchPID < 2 {
		t.Fatalf("watch_pid = %d, want >= 2", rec.WatchPID)
	}
	return rec.WatchPID
}

func waitWatchExited(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		<-ticker.C
	}
	t.Fatalf("watchdog pid %d did not exit after refused handover rollback", pid)
}

func stageCommittedUpdate(t *testing.T, m *nodeupdate.Manager, nextData []byte) string {
	t.Helper()
	sum := sha256.Sum256(nextData)
	spec := proto.NodeUpdateBeginParams{
		Size:    int64(len(nextData)),
		SHA256:  hex.EncodeToString(sum[:]),
		Version: "next",
	}
	begin, err := m.Begin(spec)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	for off := begin.Offset; off < int64(len(nextData)); {
		end := min(off+nodeupdate.MaxChunk, int64(len(nextData)))
		res, err := m.Chunk(proto.NodeUpdateChunkParams{ID: begin.ID, Offset: off, Data: nextData[off:end]})
		if err != nil {
			t.Fatalf("Chunk: %v", err)
		}
		off = res.Offset
	}
	res, err := m.Commit(t.Context(), begin.ID, nil)
	if err != nil || !res.Accepted {
		t.Fatalf("Commit = %+v, err=%v", res, err)
	}
	m.ResponseWritten(begin.ID)
	return begin.ID
}

func TestResidentRefusedHandoverRollsBackWithoutSIGKILL(t *testing.T) {
	oldBin, nextBin := handoverFixtures(t)
	nextData, err := os.ReadFile(nextBin)
	if err != nil {
		t.Fatal(err)
	}
	oldSum := sha256File(t, oldBin)

	cases := []struct {
		name           string
		wantStop       bool
		wantEvent      bool
		wantReplay     bool
		wantReasonPart string
		wantLogPart    string
		setupPlan      func(t *testing.T, ctx context.Context, cancel context.CancelFunc, p *residentHandoverPlan, hangBarrier chan struct{})
	}{
		{
			name:           "preflight-fails",
			wantEvent:      true,
			wantReasonPart: "preflight boom",
			setupPlan: func(_ *testing.T, _ context.Context, _ context.CancelFunc, p *residentHandoverPlan, _ chan struct{}) {
				p.preflight = func(context.Context, *log.Logger, string, string) (*nodeupdate.Check, error) {
					return nil, errors.New("preflight boom")
				}
			},
		},
		{
			name:      "prepare-canceled",
			wantStop:  true,
			wantEvent: false,
			setupPlan: func(_ *testing.T, _ context.Context, cancel context.CancelFunc, p *residentHandoverPlan, _ chan struct{}) {
				p.preflight = func(context.Context, *log.Logger, string, string) (*nodeupdate.Check, error) {
					return &nodeupdate.Check{Version: "next", OS: runtime.GOOS, Arch: runtime.GOARCH, ResidentHandover: true}, nil
				}
				p.prepare = func(ctx context.Context) error {
					cancel()
					return ctx.Err()
				}
			},
		},
		{
			name:           "prepare-exec-fails",
			wantEvent:      true,
			wantReasonPart: "prepare exec boom",
			wantLogPart:    "resident reload: cannot retain the attach listener; keeping the current node: prepare exec boom",
			setupPlan: func(_ *testing.T, _ context.Context, _ context.CancelFunc, p *residentHandoverPlan, _ chan struct{}) {
				p.preflight = func(context.Context, *log.Logger, string, string) (*nodeupdate.Check, error) {
					return &nodeupdate.Check{Version: "next", OS: runtime.GOOS, Arch: runtime.GOARCH, ResidentHandover: true}, nil
				}
				p.prepare = func(context.Context) error { return nil }
				p.prepareExec = func(nodeupdate.Check) (*node.ResidentFiles, error) {
					return nil, errors.New("prepare exec boom")
				}
			},
		},
		{
			name:           "announce-fails",
			wantEvent:      true,
			wantReasonPart: "resident reload handover was not acknowledged",
			setupPlan: func(_ *testing.T, _ context.Context, _ context.CancelFunc, p *residentHandoverPlan, _ chan struct{}) {
				p.preflight = func(context.Context, *log.Logger, string, string) (*nodeupdate.Check, error) {
					return &nodeupdate.Check{Version: "next", OS: runtime.GOOS, Arch: runtime.GOARCH, ResidentHandover: true}, nil
				}
				p.prepare = func(context.Context) error { return nil }
				p.announce = func(context.Context) error {
					return errors.New("peer timeout")
				}
			},
		},
		{
			name:           "announce-real-timeout-keeps-attach-alive",
			wantEvent:      false, // the exchange closes the timed-out peer before the report can be written
			wantReplay:     true,  // the retained failure is delivered to the manager's reconnect
			wantReasonPart: "not acknowledged",
			setupPlan: func(_ *testing.T, _ context.Context, _ context.CancelFunc, p *residentHandoverPlan, hangBarrier chan struct{}) {
				p.preflight = func(context.Context, *log.Logger, string, string) (*nodeupdate.Check, error) {
					return &nodeupdate.Check{Version: "next", OS: runtime.GOOS, Arch: runtime.GOARCH, ResidentHandover: true}, nil
				}
				p.prepare = func(context.Context) error { return nil }
				close(hangBarrier)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shortResidentHome(t)
			t.Setenv("INVOCATION_ID", "")
			t.Setenv("XPC_SERVICE_NAME", "")

			binDir, err := os.MkdirTemp("/tmp", "nc-ho-*")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(binDir) })
			binDir, err = filepath.EvalSymlinks(binDir)
			if err != nil {
				t.Fatal(err)
			}
			exe := filepath.Join(binDir, "persona-node")
			copyFixtureExe(t, oldBin, exe)

			transport, err := node.OpenResidentTransport(t.Context(), node.DefaultLocalConfig())
			if err != nil {
				t.Fatal(err)
			}
			defer transport.Close()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			reload := &node.ResidentReload{}
			var logMu sync.Mutex
			var logs strings.Builder
			logger := log.New(&syncLogWriter{mu: &logMu, b: &logs}, "", 0)
			reload.SetLogger(logger)

			restartTriggered := make(chan string, 1)
			m := nodeupdate.NewForTest("old", exe, func(id string) {
				restartTriggered <- id
			}, nodeupdate.Options{Supervised: true})
			// Keep a safety window well above watchdog polling so a clean exit is observed before timeout.
			m.SetTimeoutForTest(20 * time.Second)
			defer m.Close()
			if ok, reason := m.Capability(); !ok {
				t.Fatalf("Capability() = (false, %q), want true", reason)
			}

			attachDone := make(chan error, 1)
			go func() {
				attachDone <- node.AttachWithTransport(ctx, func() (*node.Node, error) {
					n, err := node.New("old")
					if err == nil {
						n.SetUpdater(m)
						n.SetResidentReload(reload)
					}
					return n, err
				}, nil, node.NewRuntimeHost("old", node.DefaultLocalConfig().DataDir, node.RuntimeSocketPath()), transport)
			}()
			t.Cleanup(func() {
				cancel()
				<-attachDone
			})

			c, err := net.Dial("unix", node.AttachSocketPath())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()

			hangBarrier := make(chan struct{})
			peer := rpc.New("manager", c)
			failures := make(chan proto.NodeUpdatePreflightFailure, 4)
			drainingSeen := make(chan proto.NodeUpdateDraining, 2)
			peer.OnEvent = func(event string, raw json.RawMessage) {
				switch event {
				case nodeproto.EventUpdatePreflightFailed:
					var f proto.NodeUpdatePreflightFailure
					if json.Unmarshal(raw, &f) == nil {
						failures <- f
					}
				case nodeproto.EventUpdateDraining:
					var d proto.NodeUpdateDraining
					if json.Unmarshal(raw, &d) == nil {
						drainingSeen <- d
					}
				}
			}
			peer.OnRequest = func(rctx context.Context, method string, _ json.RawMessage) (any, error) {
				if method == "state.load" {
					select {
					case <-hangBarrier:
						<-rctx.Done()
						return nil, rctx.Err()
					default:
						return map[string]any{"restart_ready": true}, nil
					}
				}
				return map[string]any{}, nil
			}
			peerDone := make(chan struct{})
			go func() {
				defer close(peerDone)
				_ = peer.Serve(ctx, c)
			}()

			// Handshake ensures AttachWithTransport has attached the Node and registered this peer on reload. The node
			// answers once it is built, which a busy CI runner took over 2 s for; the bound only stops a hang.
			callCtx, callCancel := context.WithTimeout(ctx, 15*time.Second)
			var info proto.NodeInfo
			if err := peer.Call(callCtx, "node.info", nil, &info); err != nil {
				callCancel()
				t.Fatalf("node.info: %v", err)
			}
			callCancel()

			id := stageCommittedUpdate(t, m, nextData)
			select {
			case got := <-restartTriggered:
				if got != id {
					t.Fatalf("restart callback ID = %q, want %q", got, id)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("restart callback not triggered")
			}

			marker := exe + ".node-update-pending.json"
			watchPID := readWatchPID(t, marker)

			plan := residentHandoverPlan{
				updater:         m,
				reload:          reload,
				transport:       transport,
				logger:          logger,
				program:         info.Program,
				announceTimeout: 200 * time.Millisecond,
			}
			tc.setupPlan(t, ctx, cancel, &plan, hangBarrier)

			files, proceed, stop, _ := plan.run(ctx, "update", id, true)
			if files != nil || proceed || stop != tc.wantStop {
				t.Fatalf("plan.run = (files=%v, proceed=%v, stop=%v), want (nil, false, %v)", files, proceed, stop, tc.wantStop)
			}
			if got := sha256File(t, exe); got != oldSum {
				t.Fatalf("executable sha256 = %s, want restored %s", got, oldSum)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("pending marker remained after refused handover: %v", err)
			}
			if backups, _ := filepath.Glob(exe + ".node-update-backup-*"); len(backups) != 0 {
				t.Fatalf("backup files remained: %v", backups)
			}
			if got := reload.UpdateDraining(); got != nil {
				t.Fatalf("UpdateDraining = %+v, want nil", got)
			}
			waitWatchExited(t, watchPID)

			if tc.wantLogPart != "" {
				logMu.Lock()
				gotLogs := logs.String()
				logMu.Unlock()
				if !strings.Contains(gotLogs, tc.wantLogPart) {
					t.Fatalf("logs = %q, want substring %q", gotLogs, tc.wantLogPart)
				}
			}
			if tc.wantEvent {
				select {
				case got := <-failures:
					if got.ID != id || !strings.Contains(got.Error, tc.wantReasonPart) {
						t.Fatalf("preflight_failed = %+v, want ID=%q containing %q", got, id, tc.wantReasonPart)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("connected peer did not receive node.update.preflight_failed")
				}
			}

			if !tc.wantStop {
				// Current resident keeps serving and accepts a fresh update begin without being wedged.
				c2, err := net.Dial("unix", node.AttachSocketPath())
				if err != nil {
					t.Fatalf("dial attach after refused handover: %v", err)
				}
				p2 := rpc.New("manager2", c2)
				p2.OnEvent = func(event string, raw json.RawMessage) {
					if event == nodeproto.EventUpdatePreflightFailed {
						var f proto.NodeUpdatePreflightFailure
						if json.Unmarshal(raw, &f) == nil {
							failures <- f
						}
					}
				}
				go func() { _ = p2.Serve(ctx, c2) }()
				checkCtx, checkCancel := context.WithTimeout(ctx, 15*time.Second)
				var info2 proto.NodeInfo
				if err := p2.Call(checkCtx, "node.info", nil, &info2); err != nil {
					checkCancel()
					t.Fatalf("node.info after refused handover: %v", err)
				}
				checkCancel()

				if tc.wantReplay {
					// The failure the closed peer could not receive must be replayed to this reconnect.
					select {
					case got := <-failures:
						if got.ID != id || !strings.Contains(got.Error, tc.wantReasonPart) {
							t.Fatalf("replayed preflight_failed = %+v, want ID=%q containing %q", got, id, tc.wantReasonPart)
						}
					case <-time.After(3 * time.Second):
						t.Fatal("reconnected peer did not receive the retained preflight failure")
					}
				}

				p2.Close(io.EOF)
				_ = c2.Close()

				freshID := stageCommittedUpdate(t, m, nextData)
				if err := m.RollbackKeepCurrent(freshID); err != nil {
					t.Fatalf("cleanup fresh upload: %v", err)
				}
			}
		})
	}
}

func TestUnmanagedResidentManualReloadPreflightAndHandover(t *testing.T) {
	oldBin, _ := handoverFixtures(t)
	shortResidentHome(t)
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("XPC_SERVICE_NAME", "")

	binDir, err := os.MkdirTemp("/tmp", "nc-unmanaged-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(binDir) })
	binDir, err = filepath.EvalSymlinks(binDir)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(binDir, "persona-node")
	copyFixtureExe(t, oldBin, exe)
	link := filepath.Join(binDir, "persona-node-link")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}

	transport, err := node.OpenResidentTransport(t.Context(), node.DefaultLocalConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer transport.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	reload := &node.ResidentReload{}
	var logs strings.Builder
	logger := log.New(&logs, "", 0)
	reload.SetLogger(logger)

	m := nodeupdate.NewForTest("old", link, func(string) {}, nodeupdate.Options{})
	defer m.Close()
	if got := m.Executable(); got != exe {
		t.Fatalf("Executable() = %q, want resolved %q", got, exe)
	}
	if ok, reason := m.Capability(); ok || reason == "" {
		t.Fatalf("Capability() = (%v, %q), want (false, non-empty)", ok, reason)
	}

	attachDone := make(chan error, 1)
	go func() {
		attachDone <- node.AttachWithTransport(ctx, func() (*node.Node, error) {
			n, err := node.New("old")
			if err == nil {
				n.Program = nodeproto.ProgramPersonaNode
				n.SetUpdater(m)
				n.SetResidentReload(reload)
			}
			return n, err
		}, nil, node.NewRuntimeHost("old", node.DefaultLocalConfig().DataDir, node.RuntimeSocketPath()), transport)
	}()
	t.Cleanup(func() {
		cancel()
		<-attachDone
	})

	c, err := net.Dial("unix", node.AttachSocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	peer := rpc.New("manager", c)
	restarting := make(chan struct{}, 1)
	peer.OnEvent = func(event string, _ json.RawMessage) {
		if event == nodeproto.EventRestarting {
			select {
			case restarting <- struct{}{}:
			default:
			}
		}
	}
	peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"restart_ready": true}, nil
		}
		return map[string]any{}, nil
	}
	go func() { _ = peer.Serve(ctx, c) }()

	callCtx, callCancel := context.WithTimeout(ctx, 15*time.Second)
	var info proto.NodeInfo
	if err := peer.Call(callCtx, "node.info", nil, &info); err != nil {
		callCancel()
		t.Fatalf("node.info: %v", err)
	}
	callCancel()
	if info.NodeUpdate || info.NodeUpdateReason == "" {
		t.Fatalf("node.info advertised remote update on unmanaged resident: %+v", info)
	}

	replaceExe := func(script string) {
		t.Helper()
		tmp := exe + ".next"
		if err := os.WriteFile(tmp, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, exe); err != nil {
			t.Fatal(err)
		}
	}

	// Preflight failure on manual SIGHUP reload must leave the current resident serving without dropping peers.
	replaceExe("#!/bin/sh\nexit 23\n")
	plan := residentHandoverPlan{
		updater:   m,
		reload:    reload,
		transport: transport,
		logger:    logger,
		program:   info.Program,
	}
	files, handover, stop := plan.attempt(ctx, "deployment", "")
	if files != nil || handover || stop {
		t.Fatalf("failed preflight attempt = (files=%v, handover=%v, stop=%v), want (nil, false, false)", files, handover, stop)
	}
	if !strings.Contains(logs.String(), "resident reload: replacement did not pass preflight; keeping the current node") {
		t.Fatalf("missing preflight failure log: %q", logs.String())
	}
	checkCtx, checkCancel := context.WithTimeout(ctx, 15*time.Second)
	var stillServing proto.NodeInfo
	if err := peer.Call(checkCtx, "node.info", nil, &stillServing); err != nil {
		checkCancel()
		t.Fatalf("existing peer lost connection after failed preflight: %v", err)
	}
	checkCancel()

	// Valid replacement passes preflight and proceeds to handover.
	validCheck, err := json.Marshal(nodeupdate.Check{
		Version:          "next",
		OS:               runtime.GOOS,
		Arch:             runtime.GOARCH,
		Program:          nodeproto.ProgramPersonaNode,
		ResidentHandover: true,
		SocketHandover:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	replaceExe("#!/bin/sh\nprintf '%s\\n' '" + string(validCheck) + "'\n")
	files, handover, stop = plan.attempt(ctx, "deployment", "")
	if !handover || stop {
		t.Fatalf("valid replacement attempt = (files=%v, handover=%v, stop=%v), want handover=true, stop=false; logs=%q", files, handover, stop, logs.String())
	}
	if node.ResidentHandoverSupported && files == nil {
		t.Fatal("valid replacement did not prepare retained descriptors for handover")
	}
	if files != nil {
		files.Close()
	}
	select {
	case <-restarting:
	case <-time.After(2 * time.Second):
		t.Fatal("connected peer did not receive node.restarting during handover")
	}
}

type syncLogWriter struct {
	mu *sync.Mutex
	b  *strings.Builder
}

func (w *syncLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}
