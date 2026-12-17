package nodekit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// CuaRun runs cua-driver with args and returns what it printed (stdout and stderr together).
func CuaRun(ctx context.Context, bin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	return string(out), err
}

// ParseCuaVersion: "cua-driver 0.38.0" → "0.38.0".
func ParseCuaVersion(out string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if f := strings.Fields(line); len(f) > 0 {
		return f[len(f)-1]
	}
	return ""
}

// CuaDaemonRunning reads `cua-driver status`: "Cua Driver daemon is running" (or "… is not running").
func CuaDaemonRunning(out string) bool {
	return strings.Contains(out, "daemon is running")
}

// ParseCuaPermissions reads `cua-driver permissions status --json`: booleans when the daemon answered; without it
// (daemon_running false) neither can be told.
func ParseCuaPermissions(out string) (accessibility, screenRecording string) {
	var p map[string]json.RawMessage
	if json.Unmarshal([]byte(out), &p) != nil {
		return "unknown", "unknown"
	}
	grant := func(raw json.RawMessage) string {
		switch strings.TrimSpace(string(raw)) {
		case "true":
			return "granted"
		case "false":
			return "missing"
		}
		return "unknown"
	}
	return grant(p["accessibility"]), grant(p["screen_recording"])
}

// nodeSessions are the labels the node reads the screen under for itself (cua_gate.go). Cua Driver ends a named
// session after 5 minutes without a call, and then refuses every call under it ("session has ended") until
// start_session; no one stops these from the screen (they only read: no cursor, no bar), so one that ended is started
// again and the call retried once (#7590).
var nodeSessions = map[string]bool{"persona-gate": true}

// computerCallTimeout: a run_script may take up to 120 s (its timeout_ms); a read is a few seconds.
const computerCallTimeout = 150 * time.Second

// cuaHealthTTL bounds how long a successful daemon probe or tool call avoids spawning `cua-driver status` per step.
const cuaHealthTTL = 15 * time.Second

// cuaHealthCache remembers per-bin daemon liveness for cuaHealthTTL so active multi-step sessions do not cold-start
// `cua-driver status` on every tool call. Any tool failure invalidates the bin entry immediately.
type cuaHealthCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	healthy map[string]time.Time
}

func newCuaHealthCache(ttl time.Duration) *cuaHealthCache {
	return &cuaHealthCache{
		ttl:     ttl,
		now:     time.Now,
		healthy: map[string]time.Time{},
	}
}

func (c *cuaHealthCache) isHealthy(bin string) bool {
	if bin == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	exp, ok := c.healthy[bin]
	if !ok {
		return false
	}
	if !c.now().Before(exp) {
		delete(c.healthy, bin)
		return false
	}
	return true
}

func (c *cuaHealthCache) markHealthy(bin string) {
	if bin == "" {
		return
	}
	c.mu.Lock()
	c.healthy[bin] = c.now().Add(c.ttl)
	c.mu.Unlock()
}

func (c *cuaHealthCache) invalidate(bin string) {
	if bin == "" {
		return
	}
	c.mu.Lock()
	delete(c.healthy, bin)
	c.mu.Unlock()
}

func (c *cuaHealthCache) reset() {
	c.mu.Lock()
	clear(c.healthy)
	c.mu.Unlock()
}

var cuaHealth = newCuaHealthCache(cuaHealthTTL)

// cuaEnsureDaemon checks whether the Cua Driver daemon is healthy (using cuaHealth when warm), probing `cua-driver
// status` and starting CuaDriver.app only on cache miss or after invalidation.
func (startCua CuaStarter) ensureDaemon(ctx context.Context, bin string) (fromCache bool) {
	if cuaHealth.isHealthy(bin) {
		return true
	}
	if out, _ := CuaRun(ctx, bin, "status"); CuaDaemonRunning(out) {
		cuaHealth.markHealthy(bin)
		return false
	}
	if startCua != nil {
		startCua(ctx, bin)
	}
	return false
}

// isCuaDaemonDown reports errors indicating the Cua Driver daemon or its IPC socket was unreachable so a cached probe
// should be invalidated, re-probed/started, and retried once.
func isCuaDaemonDown(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errCuaMCPEnded) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "daemon is not running") ||
		strings.Contains(low, "no cuadriver daemon") ||
		strings.Contains(low, "connection refused") ||
		strings.Contains(low, "connect: no such file") ||
		strings.Contains(low, "broken pipe") ||
		strings.Contains(low, "daemon not running")
}

// cuaInvokeAuto runs tool through the resident `cua-driver mcp` client pool when supported by bin, seamlessly falling
// back to one-shot `cua-driver call --screenshot-out-file` for older binaries or test mocks without `mcp`.
func cuaInvokeAuto(ctx context.Context, bin, tool string, input []byte) (res *proto.ComputerResult, rawImg []byte, transportErr bool, err error) {
	res, rawImg, err = defaultCuaMCPPool.call(ctx, bin, tool, input)
	if err == nil {
		return res, rawImg, false, nil
	}
	if errors.Is(err, errCuaMCPUnsupported) {
		res, rawImg, err = cuaInvokeRaw(ctx, bin, tool, input)
		return res, rawImg, false, err
	}
	if errors.Is(err, errCuaMCPEnded) {
		return nil, nil, true, err
	}
	return nil, nil, false, err
}

// cuaCallToolRaw ensures the daemon is running (via cuaHealth), executes tool (preferring persistent MCP with fallback
// to cuaInvokeRaw), invalidates the health cache on any failure, recovers automatically on daemon-down/transport
// errors, and revives ended node-owned sessions (nodeSessions).
func (startCua CuaStarter) callRaw(ctx context.Context, bin, session, tool string, input []byte) (*proto.ComputerResult, []byte, error) {
	execOnce := func() (*proto.ComputerResult, []byte, error) {
		fromCache := startCua.ensureDaemon(ctx, bin)
		res, rawImg, transportErr, err := cuaInvokeAuto(ctx, bin, tool, input)
		if err == nil {
			cuaHealth.markHealthy(bin)
			return res, rawImg, nil
		}
		// Any failure (daemon down, disconnect, timeout, tool error) invalidates the liveness cache immediately.
		cuaHealth.invalidate(bin)
		daemonDown := transportErr || isCuaDaemonDown(err)
		if daemonDown {
			defaultCuaMCPPool.invalidate(bin)
			// Re-probe and restart the daemon only for safe reads.
			if (fromCache || transportErr) && cuaReadOnlyTools[tool] && ctx.Err() == nil {
				startCua.ensureDaemon(ctx, bin)
				if ctx.Err() == nil {
					r2, img2, tErr2, err2 := cuaInvokeAuto(ctx, bin, tool, input)
					if tErr2 {
						// Persistent MCP child failed again right after restart: fall back to one-shot CLI.
						r2, img2, err2 = cuaInvokeRaw(ctx, bin, tool, input)
					}
					if err2 == nil {
						cuaHealth.markHealthy(bin)
						return r2, img2, nil
					}
					cuaHealth.invalidate(bin)
					return nil, nil, err2
				}
			}
		}
		return nil, nil, err
	}

	res, rawImg, err := execOnce()
	if err != nil && cuaReadOnlyTools[tool] && nodeSessions[session] && cuaEnded(err) {
		start, _ := json.Marshal(map[string]any{"session": session})
		if _, _, _, serr := cuaInvokeAuto(ctx, bin, "start_session", start); serr == nil {
			res, rawImg, err = execOnce()
		}
	}
	return res, rawImg, err
}

func cuaEnded(err error) bool { return strings.Contains(err.Error(), "session has ended") }

// cuaInvoke runs `cua-driver call tool` with input on stdin: its JSON, or what it said on failure as
// "cua-driver <tool>: …" (the hub tells Cua Driver's own answers by that), and the screenshot it wrote.
func cuaInvoke(ctx context.Context, bin, tool string, input []byte) (*proto.ComputerResult, error) {
	res, rawImg, err := cuaInvokeRaw(ctx, bin, tool, input)
	if err != nil {
		return nil, err
	}
	if len(rawImg) > 0 {
		res.Image = screenshotFromBytes(rawImg)
	}
	return res, nil
}

// cuaInvokeRaw runs one-shot `cua-driver call --screenshot-out-file` and returns the parsed JSON/text result alongside
// the raw screenshot bytes read from the temp file before cleanup.
func cuaInvokeRaw(ctx context.Context, bin, tool string, input []byte) (*proto.ComputerResult, []byte, error) {
	dir, err := os.MkdirTemp("", "persona-computer-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	shot := filepath.Join(dir, "screenshot")
	cctx, cancel := context.WithTimeout(ctx, computerCallTimeout)
	defer cancel()
	// The input on stdin: no length limit, and not in the process list for anyone to read.
	cmd := exec.CommandContext(cctx, bin, "call", "--screenshot-out-file", shot, tool)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	res := &proto.ComputerResult{}
	switch out := bytes.TrimSpace(stdout.Bytes()); {
	case len(out) > 0 && json.Valid(out):
		res.Output = json.RawMessage(out) // refusals too: they say what to do next
	case runErr != nil:
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = runErr.Error()
		}
		if cctx.Err() != nil {
			msg = "timed out after " + computerCallTimeout.String()
		}
		return nil, nil, fmt.Errorf("cua-driver %s: %s", tool, FirstLine(msg))
	default:
		res.Text = string(out)
	}
	rawImg, _ := os.ReadFile(shot)
	return res, rawImg, nil
}

// CuaStarter opens the driver app using the node's cursor preference.
type CuaStarter func(context.Context, string)

// InvalidateCua discards cached state before restarting the local daemon.
func InvalidateCua(bin string) {
	cuaHealth.invalidate(bin)
	defaultCuaMCPPool.invalidate(bin)
}

// InvokeFill keeps approved secret fills on the one-shot transport.
func (startCua CuaStarter) InvokeFill(ctx context.Context, bin, tool string, input []byte) (*proto.ComputerResult, error) {
	startCua.ensureDaemon(ctx, bin)
	res, err := cuaInvoke(ctx, bin, tool, input)
	if err != nil {
		cuaHealth.invalidate(bin)
	} else {
		cuaHealth.markHealthy(bin)
	}
	return res, err
}

// Call executes a validated non-fill operation and attaches its optional observation.
func (startCua CuaStarter) Call(ctx context.Context, bin, session, tool string, args map[string]any, diff bool, zoom *proto.ImageRect) (*proto.ComputerResult, error) {
	input, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	res, raw, err := startCua.callRaw(ctx, bin, session, tool, input)
	if err == nil && len(raw) > 0 {
		applyComputerScreenshot(res, raw, session, callFrameScopes(tool, args, res.Output), diff, zoom)
	}
	return res, err
}
