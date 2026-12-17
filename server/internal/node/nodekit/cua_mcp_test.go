package nodekit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// TestHelperCuaMCPProcess acts as a fake `cua-driver` binary for tests and benchmarks when PERSONA_CUA_HELPER=1.
// It supports `status`, `call --screenshot-out-file <path> <tool>`, and persistent stdio `mcp`.
func TestHelperCuaMCPProcess(t *testing.T) {
	if os.Getenv("PERSONA_CUA_HELPER") != "1" {
		t.Skip("helper process")
	}
	os.Exit(runFakeCuaHelper(os.Args))
}

func runFakeCuaHelper(argv []string) int {
	// Locate the subcommand after "--" (when run as test binary) or argv[1].
	args := argv[1:]
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	if len(args) == 0 {
		return 2
	}
	sub := args[0]
	switch sub {
	case "status":
		if f := os.Getenv("PERSONA_CUA_STATUS_LOG"); f != "" {
			if fp, err := os.OpenFile(f, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				_, _ = fmt.Fprintln(fp, "status")
				_ = fp.Close()
			}
		}
		if f := os.Getenv("PERSONA_CUA_DAEMON_FILE"); f != "" {
			if _, err := os.Stat(f); err != nil {
				fmt.Println("Cua Driver daemon is not running")
				return 1
			}
		}
		fmt.Println("Cua Driver daemon is running")
		return 0
	case "call":
		// call --screenshot-out-file <shot> <tool>
		shot := ""
		tool := ""
		for i := 1; i < len(args); i++ {
			if args[i] == "--screenshot-out-file" && i+1 < len(args) {
				shot = args[i+1]
				i++
				continue
			}
			tool = args[i]
		}
		input, _ := io.ReadAll(os.Stdin)
		outText, imgBytes, isErr := fakeCuaHandleTool(tool, input)
		if isErr {
			fmt.Fprintln(os.Stderr, outText)
			return 3
		}
		if shot != "" && len(imgBytes) > 0 {
			_ = os.WriteFile(shot, imgBytes, 0o600)
		}
		fmt.Println(outText)
		return 0
	case "mcp":
		return runFakeCuaMCPServer()
	default:
		return 1
	}
}

func runFakeCuaMCPServer() int {
	br := bufio.NewReaderSize(os.Stdin, 256*1024)
	useContentLength := os.Getenv("PERSONA_CUA_CONTENT_LENGTH") == "1"
	for {
		raw, err := readCuaMCP(br)
		if err != nil {
			return 0
		}
		var msg mcpMessage
		if json.Unmarshal(raw, &msg) != nil || msg.ID == nil {
			continue
		}
		var result json.RawMessage
		switch msg.Method {
		case "initialize":
			result = json.RawMessage(`{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}`)
		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			// Support one-shot crash test via marker file.
			if crashFile := os.Getenv("PERSONA_CUA_CRASH_ONCE_FILE"); crashFile != "" {
				if _, err := os.Stat(crashFile); err == nil {
					_ = os.Remove(crashFile)
					os.Exit(42)
				}
			}
			outText, imgBytes, isErr := fakeCuaHandleTool(p.Name, p.Arguments)
			content := []map[string]any{{"type": "text", "text": outText}}
			if len(imgBytes) > 0 && !isErr {
				content = append(content, map[string]any{
					"type":     "image",
					"mimeType": "image/png",
					"data":     base64.StdEncoding.EncodeToString(imgBytes),
				})
			}
			result, _ = json.Marshal(map[string]any{
				"content": content,
				"isError": isErr,
			})
		default:
			continue
		}
		frame, _ := json.Marshal(mcpMessage{JSONRPC: "2.0", ID: msg.ID, Result: result})
		if useContentLength {
			_, _ = fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(frame), frame)
		} else {
			_, _ = fmt.Fprintf(os.Stdout, "%s\n", frame)
		}
	}
}

func fakeCuaHandleTool(tool string, input []byte) (outText string, imgBytes []byte, isErr bool) {
	if f := os.Getenv("PERSONA_CUA_DAEMON_FILE"); f != "" {
		if _, err := os.Stat(f); err != nil {
			return "No CuaDriver daemon is running", nil, true
		}
	}
	var args map[string]any
	_ = json.Unmarshal(input, &args)
	if args == nil {
		args = map[string]any{}
	}
	if args["fail"] == true {
		return "boom: synthetic error", nil, true
	}
	if logFile := os.Getenv("PERSONA_CUA_CALL_LOG"); logFile != "" {
		if fp, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = fmt.Fprintf(fp, "%d %s %s\n", os.Getpid(), tool, bytes.TrimSpace(input))
			_ = fp.Close()
		}
	}

	makeShot := func(variant int) []byte {
		w, h := 320, 240
		if os.Getenv("PERSONA_CUA_SHOT_1080P") == "1" {
			w, h = 1920, 1080
		}
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			off := y * img.Stride
			for x := 0; x < w; x++ {
				img.Pix[off+0] = uint8((x + y) & 0xff)
				img.Pix[off+1] = uint8((x * 2) & 0xff)
				img.Pix[off+2] = uint8((y * 2) & 0xff)
				img.Pix[off+3] = 0xff
				off += 4
			}
		}
		if variant > 0 {
			// Localized UI badge update inside [80..110, 80..110] -> dirty ROI < 45%.
			for y := 80; y < 110 && y < h; y++ {
				for x := 80; x < 110 && x < w; x++ {
					img.SetNRGBA(x, y, color.NRGBA{R: uint8(200 + variant*10), G: 20, B: 30, A: 255})
				}
			}
		}
		var buf bytes.Buffer
		_ = (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, img)
		return buf.Bytes()
	}

	shotVariant := 0
	if vf := os.Getenv("PERSONA_CUA_SHOT_VARIANT_FILE"); vf != "" {
		if b, err := os.ReadFile(vf); err == nil {
			shotVariant, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
	}

	switch tool {
	case "get_accessibility_tree":
		out, _ := json.Marshal(map[string]any{"server_pid": os.Getpid(), "tree": "root", "session": args["session"]})
		return string(out), nil, false
	case "get_desktop_state":
		out, _ := json.Marshal(map[string]any{"server_pid": os.Getpid(), "desktop": true})
		return string(out), makeShot(shotVariant), false
	case "list_windows":
		if wf := os.Getenv("PERSONA_CUA_WINDOWS_FILE"); wf != "" {
			if b, err := os.ReadFile(wf); err == nil {
				return strings.TrimSpace(string(b)), nil, false
			}
		}
		return `{"windows":[]}`, nil, false
	case "list_apps":
		if af := os.Getenv("PERSONA_CUA_APPS_FILE"); af != "" {
			if b, err := os.ReadFile(af); err == nil {
				return strings.TrimSpace(string(b)), nil, false
			}
		}
		return `{"apps":[]}`, nil, false
	case "run_script":
		script, _ := args["script"].(string)
		if strings.Contains(script, "com.example.bundle") {
			return `{"ok":true,"value":{"pid":777,"window_id":8888}}`, nil, false
		}
		if strings.Contains(script, "MissingApp") {
			return `{"ok":false,"error":"App 'MissingApp' not found"}`, nil, false
		}
		out, _ := json.Marshal(map[string]any{"ok": true, "server_pid": os.Getpid(), "value": map[string]any{"pid": 101, "window_id": 202}})
		return string(out), nil, false
	case "get_window_state":
		incShot, _ := args["include_screenshot"].(bool)
		var img []byte
		if incShot {
			img = makeShot(shotVariant)
		}
		out, _ := json.Marshal(map[string]any{
			"server_pid": os.Getpid(),
			"pid":        args["pid"],
			"window_id":  args["window_id"],
			"query":      args["query"],
			"elements":   []map[string]any{{"role": "AXButton", "name": "OK"}},
		})
		return string(out), img, false
	case "run_steps":
		var img []byte
		if obs, ok := args["observe"].(map[string]any); ok && obs["screenshot"] == true {
			img = makeShot(shotVariant)
		}
		out, _ := json.Marshal(map[string]any{"ok": true, "server_pid": os.Getpid(), "args": args})
		return string(out), img, false
	default:
		out, _ := json.Marshal(map[string]any{"tool": tool, "server_pid": os.Getpid(), "args": args})
		return string(out), nil, false
	}
}

// writeFakeCuaMCPBin creates an executable wrapper script that invokes TestHelperCuaMCPProcess.
func writeFakeCuaMCPBin(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "cua-driver")
	script := fmt.Sprintf("#!/bin/sh\nexport PERSONA_CUA_HELPER=1\nexec %s -test.run='^TestHelperCuaMCPProcess$' -- \"$@\"\n", osproc.ShellQuote(os.Args[0]))
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func resetCuaTestState(t testing.TB) {
	t.Helper()
	cuaHealth.reset()
	defaultCuaMCPPool.reset()
	defaultComputerFrames.Reset()
	t.Cleanup(func() {
		cuaHealth.reset()
		defaultCuaMCPPool.reset()
		defaultComputerFrames.Reset()
	})
}

func TestCuaDaemonHealthCacheAndRecovery(t *testing.T) {
	resetCuaTestState(t)
	dir := t.TempDir()
	statusLog := filepath.Join(dir, "status.log")
	daemonFile := filepath.Join(dir, "daemon.running")
	if err := os.WriteFile(daemonFile, []byte("up"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CUA_STATUS_LOG", statusLog)
	t.Setenv("PERSONA_CUA_DAEMON_FILE", daemonFile)

	start := CuaStarter(func(context.Context, string) {
		if err := os.WriteFile(daemonFile, []byte("up"), 0600); err != nil {
			t.Fatal(err)
		}
	})
	bin := writeFakeCuaMCPBin(t)

	// Inject controllable clock into cuaHealth.
	var mu sync.Mutex
	now := time.Now()
	oldNow := cuaHealth.now
	cuaHealth.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	t.Cleanup(func() { cuaHealth.now = oldNow })

	statusCount := func() int {
		b, _ := os.ReadFile(statusLog)
		return strings.Count(string(b), "status\n")
	}

	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := testCall(ctx, start, bin, json.RawMessage(`{"session":"s-health","tool":"get_accessibility_tree","args":{}}`)); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if got := statusCount(); got != 1 {
		t.Fatalf("status probed %d times for 5 cached calls, want 1", got)
	}

	// Advancing past TTL triggers one fresh status probe.
	mu.Lock()
	now = now.Add(cuaHealthTTL + time.Second)
	mu.Unlock()
	if _, err := testCall(ctx, start, bin, json.RawMessage(`{"session":"s-health","tool":"get_accessibility_tree","args":{}}`)); err != nil {
		t.Fatalf("after ttl: %v", err)
	}
	if got := statusCount(); got != 2 {
		t.Fatalf("status probed %d times after TTL expiry, want 2", got)
	}

	// Business error immediately invalidates cache so next call re-probes status.
	if _, err := testCall(ctx, start, bin, json.RawMessage(`{"session":"s-health","tool":"get_accessibility_tree","args":{"fail":true}}`)); err == nil {
		t.Fatal("expected failure")
	}
	if cuaHealth.isHealthy(bin) {
		t.Fatal("cache must be invalidated immediately on failure")
	}
	if _, err := testCall(ctx, start, bin, json.RawMessage(`{"session":"s-health","tool":"get_accessibility_tree","args":{}}`)); err != nil {
		t.Fatalf("post-failure call: %v", err)
	}
	if got := statusCount(); got != 3 {
		t.Fatalf("status probed %d times after error invalidation, want 3", got)
	}

	// Simulate daemon crash while cache is warm: call must detect daemon down, invalidate, run startCua, and recover!
	if err := os.Remove(daemonFile); err != nil {
		t.Fatal(err)
	}
	res, err := testCall(ctx, start, bin, json.RawMessage(`{"session":"s-health","tool":"get_accessibility_tree","args":{}}`))
	if err != nil || res == nil {
		t.Fatalf("expected automatic daemon recovery on warm cache, got err=%v", err)
	}
	if _, err := os.Stat(daemonFile); err != nil {
		t.Fatalf("expected startCua to revive daemon: %v", err)
	}
}

func TestCuaMCPPoolReuseConcurrencyCrashAndIdleReap(t *testing.T) {
	resetCuaTestState(t)
	dir := t.TempDir()
	crashOnce := filepath.Join(dir, "crash.once")
	t.Setenv("PERSONA_CUA_CRASH_ONCE_FILE", crashOnce)

	bin := writeFakeCuaMCPBin(t)
	pool := newCuaMCPPool(120*time.Millisecond, 5*time.Second)
	defer pool.closeAll()

	ctx := context.Background()

	// Concurrent calls reuse a single resident MCP child (identical server_pid) and decode inline PNG without disk.
	var wg sync.WaitGroup
	pids := make([]int, 8)
	errs := make([]error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, rawImg, err := pool.call(ctx, bin, "get_desktop_state", json.RawMessage(`{"session":"conc"}`))
			if err != nil {
				errs[idx] = err
				return
			}
			if len(rawImg) == 0 {
				errs[idx] = fmt.Errorf("missing inline image")
				return
			}
			var out struct {
				ServerPID int `json:"server_pid"`
			}
			_ = json.Unmarshal(res.Output, &out)
			pids[idx] = out.ServerPID
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d: %v", i, err)
		}
		if pids[i] == 0 || pids[i] != pids[0] {
			t.Fatalf("expected all concurrent calls on same MCP pid, got %v", pids)
		}
	}
	pid1 := pids[0]

	// Trigger mid-flight crash: read-only tool transparently restarts and recovers with a new PID.
	if err := os.WriteFile(crashOnce, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, _, err := pool.call(ctx, bin, "get_accessibility_tree", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("expected automatic crash restart, got: %v", err)
	}
	var out2 struct {
		ServerPID int `json:"server_pid"`
	}
	_ = json.Unmarshal(res.Output, &out2)
	if out2.ServerPID == 0 || out2.ServerPID == pid1 {
		t.Fatalf("expected new server pid after crash, old=%d new=%d", pid1, out2.ServerPID)
	}
	pid2 := out2.ServerPID

	// Wait past idleTimeout (120ms) so idle reaper cleanly terminates the child; next call starts pid3.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for osproc.Alive(pid2) {
		if time.Now().After(deadline) {
			t.Fatal("idle process was not reaped")
		}
		<-ticker.C
	}
	res3, _, err := pool.call(ctx, bin, "get_accessibility_tree", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("after idle reap: %v", err)
	}
	var out3 struct {
		ServerPID int `json:"server_pid"`
	}
	_ = json.Unmarshal(res3.Output, &out3)
	if out3.ServerPID == 0 || out3.ServerPID == pid2 {
		t.Fatalf("expected fresh pid after idle reap, old=%d new=%d", pid2, out3.ServerPID)
	}
}

func TestCuaMCPPoolContentLengthFraming(t *testing.T) {
	resetCuaTestState(t)
	t.Setenv("PERSONA_CUA_CONTENT_LENGTH", "1")
	bin := writeFakeCuaMCPBin(t)
	pool := newCuaMCPPool(time.Minute, 5*time.Second)
	defer pool.closeAll()

	res, rawImg, err := pool.call(context.Background(), bin, "get_desktop_state", json.RawMessage(`{}`))
	if err != nil || res == nil || len(rawImg) == 0 {
		t.Fatalf("Content-Length framing failed: res=%+v imgLen=%d err=%v", res, len(rawImg), err)
	}
}

func TestCuaMCPPoolSeamlessFallbackForLegacyBin(t *testing.T) {
	resetCuaTestState(t)
	start := CuaStarter(nil)
	dir := t.TempDir()
	mcpAttempts := filepath.Join(dir, "mcp.attempts")
	script := `#!/bin/sh
case "$1" in
status) echo "Cua Driver daemon is running"; exit 0 ;;
mcp) echo "attempt" >> ` + osproc.ShellQuote(mcpAttempts) + `; echo "unknown subcommand mcp" >&2; exit 2 ;;
call)
  tool="$4"; input=$(cat)
  printf '{"legacy": true, "tool": "%s", "input": %s}\n' "$tool" "$input" ;;
esac
`
	bin := fakeexe.Write(t, filepath.Join(dir, "cua-driver"), script)

	ctx := context.Background()
	for i := 0; i < 3; i++ {
		res, err := testCall(ctx, start, bin, json.RawMessage(`{"session":"legacy","tool":"list_apps","args":{}}`))
		if err != nil || !strings.Contains(string(res.Output), `"legacy": true`) {
			t.Fatalf("call %d fallback failed: res=%+v err=%v", i, res, err)
		}
	}
	b, _ := os.ReadFile(mcpAttempts)
	if got := strings.Count(string(b), "attempt"); got != 1 {
		t.Fatalf("legacy bin should only probe mcp once and remember unsupported, got %d probes", got)
	}
}

func TestCuaMCPClientConcurrentEnsureAndCloseNoLeak(t *testing.T) {
	resetCuaTestState(t)

	// Subtest 1: Deterministic barrier hitting the exact window where close() runs after ensure() unlocks c.mu and
	// before ensure() installs cmd/stdin under c.mu. The newly started child must be killed and waited with zero leak.
	t.Run("CloseDuringStartWindow", func(t *testing.T) {
		inStart := make(chan struct{})
		releaseStart := make(chan struct{})
		var spawnedCmd *exec.Cmd
		var cmdMu sync.Mutex

		client := newCuaMCPClient("fake-bin", cuaBinSig{}, time.Minute, 5*time.Second, func(string) *exec.Cmd {
			close(inStart)
			<-releaseStart
			cmd := exec.Command("/bin/sh", "-c", "exec sleep 60")
			cmdMu.Lock()
			spawnedCmd = cmd
			cmdMu.Unlock()
			return cmd
		})

		errCh := make(chan error, 1)
		go func() {
			errCh <- client.ensure(context.Background())
		}()

		<-inStart
		client.close()
		close(releaseStart)

		err := <-errCh
		if !errors.Is(err, errCuaMCPEnded) {
			t.Fatalf("ensure after concurrent close = %v, want errCuaMCPEnded", err)
		}

		client.mu.Lock()
		leakedCmd, leakedStdin := client.cmd, client.stdin
		client.mu.Unlock()
		if leakedCmd != nil || leakedStdin != nil {
			t.Fatalf("closed client must not retain cmd/stdin: cmd=%v stdin=%v", leakedCmd, leakedStdin)
		}

		cmdMu.Lock()
		cmd := spawnedCmd
		cmdMu.Unlock()
		if cmd == nil || cmd.Process == nil {
			t.Fatal("expected spawned child process")
		}
		if osproc.Alive(cmd.Process.Pid) {
			_ = cmd.Process.Kill()
			t.Fatalf("child pid %d leaked alive after concurrent ensure+close", cmd.Process.Pid)
		}
	})

	// Subtest 2: close() during the initial MCP initialize handshake must kill the child and MUST NOT falsely mark
	// the binary as unsupported in the pool.
	t.Run("CloseDuringHandshakeDoesNotPoisonUnsupported", func(t *testing.T) {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "slow.pid")
		slowBin := fakeexe.Write(t, filepath.Join(dir, "cua-driver-slow"),
			"#!/bin/sh\necho $$ > "+osproc.ShellQuote(pidFile)+"\nexec sleep 60\n")

		pool := newCuaMCPPool(time.Minute, 5*time.Second)
		defer pool.closeAll()

		errCh := make(chan error, 1)
		go func() {
			_, _, err := pool.call(context.Background(), slowBin, "list_apps", json.RawMessage(`{}`))
			errCh <- err
		}()

		// Wait until child is running and blocked in initialize handshake.
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		var pid int
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if b, err := os.ReadFile(pidFile); err == nil {
				if p, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && p > 0 {
					pid = p
					break
				}
			}
			<-ticker.C
		}
		if pid == 0 {
			t.Fatal("slow child never wrote pid")
		}

		pool.invalidate(slowBin)

		err := <-errCh
		if errors.Is(err, errCuaMCPUnsupported) {
			t.Fatalf("concurrent close during initialize must not return errCuaMCPUnsupported: %v", err)
		}
		if !errors.Is(err, errCuaMCPEnded) {
			t.Fatalf("expected errCuaMCPEnded on concurrent invalidate, got %v", err)
		}
		pool.mu.Lock()
		_, poisoned := pool.unsupported[slowBin]
		pool.mu.Unlock()
		if poisoned {
			t.Fatal("pool.unsupported was falsely poisoned by concurrent invalidate during initialize")
		}
		for waitEnd := time.Now().Add(2 * time.Second); time.Now().Before(waitEnd) && osproc.Alive(pid); {
			<-ticker.C
		}
		if osproc.Alive(pid) {
			_ = osproc.Kill(pid)
			t.Fatalf("slow handshake child pid %d leaked after invalidate", pid)
		}
	})

	// Subtest 3: Concurrent call() + invalidate() stress under -race.
	t.Run("ConcurrentCallAndInvalidateStress", func(t *testing.T) {
		bin := writeFakeCuaMCPBin(t)
		pool := newCuaMCPPool(time.Minute, 5*time.Second)
		defer pool.closeAll()

		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 6; i++ {
					_, _, _ = pool.call(context.Background(), bin, "get_accessibility_tree", json.RawMessage(`{}`))
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(15 * time.Millisecond)
			defer ticker.Stop()
			for i := 0; i < 6; i++ {
				<-ticker.C
				pool.invalidate(bin)
			}
		}()
		wg.Wait()

		// After concurrent invalidations settle, a fresh call must succeed cleanly.
		res, _, err := pool.call(context.Background(), bin, "get_accessibility_tree", json.RawMessage(`{}`))
		if err != nil || res == nil {
			t.Fatalf("post-stress call failed: res=%+v err=%v", res, err)
		}
	})
}

func TestComputerInspectFullScreenDiffAndZoom(t *testing.T) {
	resetCuaTestState(t)
	dir := t.TempDir()
	variantFile := filepath.Join(dir, "variant")
	callLog := filepath.Join(dir, "calls.log")
	if err := os.WriteFile(variantFile, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CUA_SHOT_VARIANT_FILE", variantFile)
	t.Setenv("PERSONA_CUA_CALL_LOG", callLog)

	bin := writeFakeCuaMCPBin(t)

	ctx := context.Background()

	// 1. screenshot=false skips get_desktop_state.
	r0, err := testInspect(ctx, bin, json.RawMessage(`{"session":"insp-1","screenshot":false}`))
	if err != nil || r0.Image != nil || len(r0.Output) == 0 {
		t.Fatalf("inspect no screenshot: %+v %v", r0, err)
	}
	if b, _ := os.ReadFile(callLog); strings.Contains(string(b), "get_desktop_state") {
		t.Fatalf("should not call get_desktop_state when screenshot=false: %s", b)
	}

	// 2. screenshot=true, diff=false returns full image and seeds baseline.
	r1, err := testInspect(ctx, bin, json.RawMessage(`{"session":"insp-1","screenshot":true}`))
	if err != nil || r1.Image == nil || r1.Unchanged || r1.DirtyRect != nil {
		t.Fatalf("inspect full: %+v %v", r1, err)
	}

	// 3. screenshot=true, diff=true on static screen returns Unchanged=true, Image=nil (0 image bytes!).
	r2, err := testInspect(ctx, bin, json.RawMessage(`{"session":"insp-1","screenshot":true,"diff":true}`))
	if err != nil || !r2.Unchanged || r2.Image != nil || r2.FullWidth != 320 || r2.FullHeight != 240 {
		t.Fatalf("inspect unchanged: %+v %v", r2, err)
	}

	// 4. Localized UI update + diff=true returns cropped DirtyRect + FullWidth/FullHeight.
	if err := os.WriteFile(variantFile, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	r3, err := testInspect(ctx, bin, json.RawMessage(`{"session":"insp-1","screenshot":true,"diff":true}`))
	if err != nil || r3.Unchanged || r3.Image == nil || r3.DirtyRect == nil || r3.FullWidth != 320 || r3.FullHeight != 240 {
		t.Fatalf("inspect dirty ROI: %+v %v", r3, err)
	}
	if r3.Image.Width >= 320 || r3.Image.Height >= 240 {
		t.Fatalf("expected cropped ROI smaller than 320x240, got %dx%d", r3.Image.Width, r3.Image.Height)
	}

	// 5. On-demand zoom_region returns lossless PNG cropped and clamped to bounds.
	r4, err := testInspect(ctx, bin, json.RawMessage(`{"session":"insp-1","screenshot":true,"zoom_region":{"x":70,"y":70,"width":50,"height":50}}`))
	if err != nil || r4.Image == nil || r4.Image.Mime != "image/png" || r4.DirtyRect == nil {
		t.Fatalf("inspect zoom: %+v %v", r4, err)
	}
	wantZoom := proto.ImageRect{X: 70, Y: 70, Width: 50, Height: 50}
	if *r4.DirtyRect != wantZoom || r4.FullWidth != 320 || r4.FullHeight != 240 {
		t.Fatalf("zoom rect=%+v full=%dx%d", r4.DirtyRect, r4.FullWidth, r4.FullHeight)
	}
}

func TestComputerInspectWindowDisambiguationAndFallback(t *testing.T) {
	resetCuaTestState(t)
	dir := t.TempDir()
	winFile := filepath.Join(dir, "windows.json")
	appsFile := filepath.Join(dir, "apps.json")
	callLog := filepath.Join(dir, "calls.log")
	t.Setenv("PERSONA_CUA_WINDOWS_FILE", winFile)
	t.Setenv("PERSONA_CUA_APPS_FILE", appsFile)
	t.Setenv("PERSONA_CUA_CALL_LOG", callLog)

	bin := writeFakeCuaMCPBin(t)

	ctx := context.Background()

	// Case 1: Single-process app resolves directly from list_windows -> get_window_state (no run_script!).
	if err := os.WriteFile(winFile, []byte(`{"windows":[
		{"window_id":101,"pid":50,"app_name":"Notes","title":"","layer":0,"is_on_screen":true,"on_current_space":true,"bounds":{"width":200,"height":200}},
		{"window_id":102,"pid":50,"app_name":"Notes","title":"Todo List","layer":0,"is_on_screen":true,"on_current_space":true,"bounds":{"width":800,"height":600}}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r1, err := testInspect(ctx, bin, json.RawMessage(`{"session":"win-s","app":"Notes","query":"OK","screenshot":true}`))
	if err != nil || r1.PID != 50 || r1.WindowID != 102 || r1.Image == nil {
		t.Fatalf("single process inspect: %+v %v", r1, err)
	}
	if b, _ := os.ReadFile(callLog); strings.Contains(string(b), "run_script") {
		t.Fatalf("should skip run_script when list_windows resolves single process: %s", b)
	}

	// Verify computerCall(run_steps, diff=true) shares the window baseline seeded by computerInspect!
	rStep, err := testCall(ctx, nil, bin, json.RawMessage(`{"session":"win-s","tool":"run_steps","diff":true,"args":{"app":"Notes","observe":{"screenshot":true},"steps":[]}}`))
	if err != nil || !rStep.Unchanged || rStep.Image != nil {
		t.Fatalf("expected computerCall(diff=true) to share baseline with computerInspect: %+v %v", rStep, err)
	}

	// Case 2: Multi-process app where neither is uniquely active -> returns Ambiguous JSON without calling get_window_state.
	if err := os.WriteFile(winFile, []byte(`{"windows":[
		{"window_id":201,"pid":60,"app_name":"Chrome","title":"Work","layer":0,"is_on_screen":true,"on_current_space":true,"bounds":{"width":1200,"height":800}},
		{"window_id":202,"pid":61,"app_name":"Chrome","title":"Personal","layer":0,"is_on_screen":true,"on_current_space":true,"bounds":{"width":1000,"height":700}}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appsFile, []byte(`{"apps":[{"pid":60,"active":false},{"pid":61,"active":false}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rAmb, err := testInspect(ctx, bin, json.RawMessage(`{"session":"win-s","app":"Chrome","screenshot":true}`))
	if err != nil || rAmb.Ambiguous == nil || rAmb.Image != nil {
		t.Fatalf("expected Ambiguous result: %+v %v", rAmb, err)
	}
	amb := rAmb.Ambiguous
	if amb.Processes != 2 || len(amb.Candidates) != 2 {
		t.Fatalf("bad candidates: %+v", amb)
	}
	if amb.Candidates[0].PID != 60 || amb.Candidates[0].Title != "Work" || amb.Candidates[1].PID != 61 || amb.Candidates[1].WindowID != 202 {
		t.Fatalf("unexpected candidates: %+v", amb.Candidates)
	}

	// Case 3: Multi-process app disambiguated by active app in list_apps -> picks pid 61.
	if err := os.WriteFile(appsFile, []byte(`{"apps":[{"pid":60,"active":false},{"pid":61,"active":true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rDisamb, err := testInspect(ctx, bin, json.RawMessage(`{"session":"win-s","app":"Chrome","screenshot":false}`))
	if err != nil || rDisamb.PID != 61 || rDisamb.WindowID != 202 || rDisamb.Ambiguous != nil {
		t.Fatalf("expected active disambiguation to pid 61: %+v %v", rDisamb, err)
	}

	// Case 4: Empty list_windows (e.g. bundle ID) falls back to run_script(cua.getApp).
	if err := os.WriteFile(winFile, []byte(`{"windows":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rFallback, err := testInspect(ctx, bin, json.RawMessage(`{"session":"win-s","app":"com.example.bundle","screenshot":false}`))
	if err != nil || rFallback.PID != 777 || rFallback.WindowID != 8888 {
		t.Fatalf("bundle fallback failed: %+v %v", rFallback, err)
	}

}

func BenchmarkCuaMCPVsExec(b *testing.B) {
	resetCuaTestState(b)
	bin := writeFakeCuaMCPBin(b)
	ctx := context.Background()
	input := json.RawMessage(`{"session":"bench"}`)

	b.Run("PersistentMCP_JSON", func(b *testing.B) {
		pool := newCuaMCPPool(time.Minute, 5*time.Second)
		defer pool.closeAll()
		// Warm up resident process once.
		if _, _, err := pool.call(ctx, bin, "get_accessibility_tree", input); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, _, err := pool.call(ctx, bin, "get_accessibility_tree", input); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("OneShotCLI_JSON", func(b *testing.B) {
		// Simulates legacy per-step `cua-driver status` + `cua-driver call`.
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := CuaRun(ctx, bin, "status"); err != nil {
				b.Fatal(err)
			}
			if _, err := cuaInvoke(ctx, bin, "get_accessibility_tree", input); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("PersistentMCP_Screenshot", func(b *testing.B) {
		pool := newCuaMCPPool(time.Minute, 5*time.Second)
		defer pool.closeAll()
		if _, _, err := pool.call(ctx, bin, "get_desktop_state", input); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, rawImg, err := pool.call(ctx, bin, "get_desktop_state", input)
			if err != nil || len(rawImg) == 0 {
				b.Fatalf("mcp screenshot: %v", err)
			}
		}
	})

	b.Run("OneShotCLI_Screenshot", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := CuaRun(ctx, bin, "status"); err != nil {
				b.Fatal(err)
			}
			res, err := cuaInvoke(ctx, bin, "get_desktop_state", input)
			if err != nil || res.Image == nil {
				b.Fatalf("cli screenshot: %v", err)
			}
		}
	})
}

func TestCuaParsing(t *testing.T) {
	if v := ParseCuaVersion("cua-driver 0.38.0\n"); v != "0.38.0" {
		t.Fatal(v)
	}
	if !CuaDaemonRunning("Cua Driver daemon is running\n  socket: …") || CuaDaemonRunning("Cua Driver daemon is not running") {
		t.Fatal("status")
	}
	if a, s := ParseCuaPermissions(`{"accessibility": true, "screen_recording": false, "source": {}}`); a != "granted" || s != "missing" {
		t.Fatal(a, s)
	}
	if a, s := ParseCuaPermissions(`{"daemon_running": false, "reason": "No CuaDriver daemon is running"}`); a != "unknown" || s != "unknown" {
		t.Fatal("without the daemon neither is known:", a, s)
	}
}

func testCall(ctx context.Context, start CuaStarter, bin string, raw json.RawMessage) (*proto.ComputerResult, error) {
	var p struct {
		Session, Tool string
		Args          map[string]any
		Diff          bool
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	p.Args["session"] = p.Session
	return start.Call(ctx, bin, p.Session, p.Tool, p.Args, p.Diff, nil)
}

func testInspect(ctx context.Context, bin string, raw json.RawMessage) (*proto.ComputerResult, error) {
	var req proto.ComputerInspectRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	return CuaStarter(nil).Inspect(ctx, bin, req)
}

// The child exits after receiving a write. Retrying it could act twice.
func TestCuaDisconnectDoesNotReplayWrites(t *testing.T) {
	resetCuaTestState(t)
	marker := filepath.Join(t.TempDir(), "once")
	t.Setenv("PERSONA_CUA_CRASH_ONCE_FILE", marker)
	bin := writeFakeCuaMCPBin(t)
	for _, tool := range []string{"run_steps", "run_script"} {
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			t.Fatal(err)
		}
		_, err := CuaStarter(nil).Call(t.Context(), bin, "write", tool, map[string]any{}, false, nil)
		if !errors.Is(err, errCuaMCPEnded) {
			t.Fatalf("%s was replayed or returned an unexpected error: %v", tool, err)
		}
	}
}
