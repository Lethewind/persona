// Package adbnode implements the node-side ADB executor: it runs the local adb
// binary with argv arrays, parses `adb devices -l`, captures bounded output and
// implements the verified Chinese-text path (clipboard -> long-press -> system
// Paste menu). It has no Persona/SDK dependency so it can be unit tested with
// fake adb executables.
package adbnode

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

const (
	DefaultTimeoutSeconds = 30
	DefaultMaxOutputBytes = 64 << 10
	MaxScreenshotBytes    = 8 << 20
	longPressMinMs        = 700
	longPressMaxMs        = 2000
	pasteMenuWait         = 900 * time.Millisecond
)

// Errors are wire error codes.
var (
	ErrADBMissing = errors.New("adb executable not found")
	ErrTimeout    = errors.New("adb command timed out")
	ErrBadArgs    = errors.New("invalid adb arguments")
)

// Runner executes adb on the node machine.
type Runner struct {
	// ADBPath overrides PATH lookup when non-empty.
	ADBPath string
	// LookPath is injectable for tests.
	LookPath func(string) (string, error)
	// Now is injectable.
	Now func() time.Time
	// Sleep is injectable.
	Sleep func(context.Context, time.Duration) error
}

// New builds a Runner with production defaults.
func New(adbPath string) *Runner {
	return &Runner{
		ADBPath:  adbPath,
		LookPath: exec.LookPath,
		Now:      time.Now,
		Sleep:    sleepCtx,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// resolveADB finds the adb binary: explicit config first, then PATH, then the
// well-known platform-tools locations. The Persona node is often launched by
// launchd/systemd with a minimal PATH that does not include the Android SDK.
func (r *Runner) resolveADB() (string, error) {
	if strings.TrimSpace(r.ADBPath) != "" {
		return r.ADBPath, nil
	}
	look := r.LookPath
	if look == nil {
		look = exec.LookPath
	}
	if p, err := look("adb"); err == nil {
		return p, nil
	}
	for _, cand := range wellKnownADBPaths() {
		if isExecutableFile(cand) {
			return cand, nil
		}
	}
	return "", ErrADBMissing
}

// wellKnownADBPaths returns platform-tools locations used by Android Studio and
// common package managers on the node's OS.
func wellKnownADBPaths() []string {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		switch runtime.GOOS {
		case "darwin":
			paths = append(paths,
				filepath.Join(home, "Library/Android/sdk/platform-tools/adb"),
				"/opt/homebrew/share/android-commandlinetools/platform-tools/adb",
				"/usr/local/share/android-sdk/platform-tools/adb",
			)
		default:
			paths = append(paths,
				filepath.Join(home, "Android/Sdk/platform-tools/adb"),
				filepath.Join(home, "android-sdk/platform-tools/adb"),
				"/opt/android-sdk/platform-tools/adb",
				"/usr/lib/android-sdk/platform-tools/adb",
			)
		}
	}
	return paths
}

func isExecutableFile(p string) bool {
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return false
	}
	return st.Mode()&0o111 != 0
}

// run executes one adb invocation and maps the result to the wire shape.
func (r *Runner) run(ctx context.Context, timeoutS int, maxOut int, args ...string) adbwire.Result {
	if maxOut <= 0 {
		maxOut = DefaultMaxOutputBytes
	}
	if timeoutS <= 0 {
		timeoutS = DefaultTimeoutSeconds
	}
	bin, err := r.resolveADB()
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "adb_missing", Message: err.Error()}
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutS)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cctx, bin, args...)
	var stdout, stderr boundedBuffer
	stdout.Limit = maxOut
	stderr.Limit = maxOut
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := r.now()
	runErr := cmd.Run()
	_ = start

	res := adbwire.Result{
		Stdout:    stdout.String(),
		Stderr:    stderr.String(),
		Truncated: stdout.Truncated || stderr.Truncated,
	}
	if cctx.Err() == context.DeadlineExceeded {
		res.OK = false
		res.ExitCode = -1
		res.Error = "timeout"
		res.Message = fmt.Sprintf("adb command timed out after %ds", timeoutS)
		return res
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
		}
		res.OK = false
		if isMissingExec(runErr) {
			res.Error = "adb_missing"
		} else {
			res.Error = "exit_nonzero"
		}
		if res.Stderr == "" {
			res.Message = runErr.Error()
		} else {
			res.Message = strings.TrimSpace(firstLines(res.Stderr, 3))
		}
		return res
	}
	res.OK = true
	res.ExitCode = 0
	return res
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func firstLines(s string, n int) string {
	lines := strings.SplitN(strings.TrimSpace(s), "\n", n+1)
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// targetArgs prepends -s serial when set.
func targetArgs(serial string, rest ...string) []string {
	if strings.TrimSpace(serial) == "" {
		return rest
	}
	return append([]string{"-s", serial}, rest...)
}

// Devices runs `adb devices -l` and parses the rows.
func (r *Runner) Devices(ctx context.Context) adbwire.DevicesResult {
	res := r.run(ctx, 15, DefaultMaxOutputBytes, "devices", "-l")
	out := adbwire.DevicesResult{Result: res}
	if !res.OK {
		return out
	}
	bin, _ := r.resolveADB()
	out.ADBPath = bin
	out.Devices = parseDevices(res.Stdout)
	ver := r.run(ctx, 10, 1024, "version")
	if ver.OK {
		out.ADBVersion = strings.TrimSpace(firstLines(ver.Stdout, 1))
	}
	return out
}

// parseDevices parses `adb devices -l` output without external deps.
func parseDevices(stdout string) []adbwire.Device {
	var devs []adbwire.Device
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if fields[0] == "List" || fields[0] == "*" {
			continue
		}
		d := adbwire.Device{Serial: fields[0], State: fields[1]}
		for _, f := range fields[2:] {
			k, v, ok := strings.Cut(f, ":")
			if !ok {
				continue
			}
			switch k {
			case "model":
				d.Model = v
			case "product":
				d.Product = v
			case "device":
				d.Device = v
			case "transport_id":
				d.Transport = "usb"
			}
		}
		// transport:usb / transport:local is present as a key; keep raw hint.
		if d.Transport == "" {
			for _, f := range fields[2:] {
				if strings.HasPrefix(f, "transport:") {
					d.Transport = strings.TrimPrefix(f, "transport:")
				}
			}
		}
		devs = append(devs, d)
	}
	return devs
}

// Shell runs one adb shell command token vector. The tokens are passed as
// separate argv after `shell`; adb joins them for the device shell. Callers
// that need shell features (pipes, redirects) must pass a single command
// string as the sole token (the tool exposes both shapes).
func (r *Runner) Shell(ctx context.Context, serial string, args []string, timeoutS, maxOut int) adbwire.Result {
	if len(args) == 0 {
		return adbwire.Result{OK: false, Error: "bad_args", Message: "shell requires at least one argument"}
	}
	argv := append(targetArgs(serial, "shell"), args...)
	return r.run(ctx, timeoutS, maxOut, argv...)
}

// Screenshot captures a PNG via exec-out screencap -p (binary safe).
func (r *Runner) Screenshot(ctx context.Context, serial string) adbwire.Result {
	bin, err := r.resolveADB()
	if err != nil {
		return adbwire.Result{OK: false, ExitCode: -1, Error: "adb_missing", Message: err.Error()}
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	argv := targetArgs(serial, "exec-out", "screencap", "-p")
	cmd := exec.CommandContext(cctx, bin, argv...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	var stderr boundedBuffer
	stderr.Limit = 4096
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if cctx.Err() == context.DeadlineExceeded {
			return adbwire.Result{OK: false, Error: "timeout", Message: "screenshot timed out"}
		}
		return adbwire.Result{OK: false, ExitCode: exitCode(err), Error: "exit_nonzero", Message: strings.TrimSpace(stderr.String())}
	}
	data := buf.Bytes()
	if len(data) > MaxScreenshotBytes {
		return adbwire.Result{OK: false, Error: "too_large", Message: fmt.Sprintf("screenshot exceeds %d bytes", MaxScreenshotBytes)}
	}
	if len(data) < 8 || !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return adbwire.Result{OK: false, Error: "bad_png", Message: "screencap did not return a PNG; device may be locked or unsupported", Stderr: stderr.String()}
	}
	return adbwire.Result{
		OK:       true,
		ExitCode: 0,
		DataB64:  base64.StdEncoding.EncodeToString(data),
		DataKind: "png",
	}
}

// UIXML dumps the UI hierarchy and returns the XML text. It runs uiautomator
// dump to the device temp path then cats it (exec-out cat avoids CRLF issues).
func (r *Runner) UIXML(ctx context.Context, serial string) adbwire.Result {
	dump := r.Shell(ctx, serial, []string{"uiautomator", "dump", "/sdcard/persona-adb-ui.xml"}, 25, 4096)
	if !dump.OK {
		return dump
	}
	res := r.Shell(ctx, serial, []string{"cat", "/sdcard/persona-adb-ui.xml"}, 25, 2<<20)
	if res.OK && strings.TrimSpace(res.Stdout) == "" {
		res.OK = false
		res.Error = "empty_ui"
		res.Message = "uiautomator dump produced no XML"
	}
	return res
}

// Tap sends input tap.
func (r *Runner) Tap(ctx context.Context, serial string, x, y int) adbwire.Result {
	if x < 0 || y < 0 {
		return adbwire.Result{OK: false, Error: "bad_args", Message: "coordinates must be non-negative"}
	}
	return r.Shell(ctx, serial, []string{"input", "tap", fmt.Sprint(x), fmt.Sprint(y)}, 15, 4096)
}

// Key sends a keyevent code.
func (r *Runner) Key(ctx context.Context, serial string, code int) adbwire.Result {
	if code < 0 || code > 10000 {
		return adbwire.Result{OK: false, Error: "bad_args", Message: "key code out of range"}
	}
	return r.Shell(ctx, serial, []string{"input", "keyevent", fmt.Sprint(code)}, 15, 4096)
}

// Swipe sends input swipe; duration is clamped.
func (r *Runner) Swipe(ctx context.Context, serial string, x1, y1, x2, y2, durationMs int) adbwire.Result {
	if durationMs <= 0 {
		durationMs = 300
	}
	if durationMs > 10000 {
		durationMs = 10000
	}
	return r.Shell(ctx, serial, []string{"input", "swipe",
		fmt.Sprint(x1), fmt.Sprint(y1), fmt.Sprint(x2), fmt.Sprint(y2), fmt.Sprint(durationMs)}, 20, 4096)
}

// LongPress performs a same-point swipe of the given duration.
func (r *Runner) LongPress(ctx context.Context, serial string, x, y, durationMs int) adbwire.Result {
	if durationMs < longPressMinMs {
		durationMs = longPressMinMs
	}
	if durationMs > longPressMaxMs {
		durationMs = longPressMaxMs
	}
	return r.Swipe(ctx, serial, x, y, x, y, durationMs)
}

// MDNServices runs the host-side `adb mdns services` discovery and parses
// advertised wireless-debugging endpoints. It is read-only and runs on the
// node host (not `adb shell`, which executes on the phone). A freshly started
// adb server often has an empty mDNS cache on the first query, so poll a few
// times until a connect endpoint appears or the deadline passes.
func (r *Runner) MDNServices(ctx context.Context) adbwire.MDNSResult {
	// Ensure the local adb server is up so mDNS discovery is initialized.
	_ = r.run(ctx, 15, 4096, "start-server")
	var last adbwire.Result
	var all []adbwire.MDNSService
	seen := map[string]bool{}
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			if err := r.Sleep(ctx, 1500*time.Millisecond); err != nil {
				break
			}
		}
		res := r.run(ctx, 8, 16<<10, "mdns", "services")
		last = res
		if !res.OK {
			continue
		}
		for _, svc := range parseMDNSServices(res.Stdout) {
			if !seen[svc.Address] {
				seen[svc.Address] = true
				all = append(all, svc)
			}
		}
		// Connect endpoints are what a reconnect needs; pairing-only rows do
		// not make this a success for discovery.
		for _, svc := range all {
			if strings.Contains(svc.Type, "_adb-tls-connect") || strings.Contains(svc.Name, "_adb-tls-connect") {
				out := adbwire.MDNSResult{Result: res, Services: all}
				return out
			}
		}
	}
	out := adbwire.MDNSResult{Result: last, Services: all}
	if len(all) == 0 && last.OK {
		out.Message = "no mDNS services advertised; the phone may be locked, wireless debugging suspended, or not on the same LAN"
	}
	return out
}

// parseMDNSServices extracts host:port endpoints from `adb mdns services`.
// Observed rows look like:
//
//	adb-ABCD1234._adb-tls-connect._tcp  _adb-tls-connect._tcp  10.254.72.195:37123
//
// Newer platform-tools print the endpoint as the final whitespace field; the
// service type column may be absent.
func parseMDNSServices(stdout string) []adbwire.MDNSService {
	var out []adbwire.MDNSService
	seen := map[string]bool{}
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" || strings.HasPrefix(line, "List of") || strings.HasPrefix(line, "Service Name") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		addr := fields[len(fields)-1]
		host, port, ok := strings.Cut(addr, ":")
		if !ok || host == "" || port == "" || !allDigits(port) {
			continue
		}
		if seen[addr] {
			continue
		}
		seen[addr] = true
		svc := adbwire.MDNSService{Address: addr}
		if len(fields) >= 3 {
			svc.Name = fields[0]
			svc.Type = fields[1]
		} else {
			svc.Name = fields[0]
		}
		out = append(out, svc)
	}
	return out
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Connect runs `adb connect <host:port>` for a wireless debugging endpoint.
func (r *Runner) Connect(ctx context.Context, address string) adbwire.Result {
	address = strings.TrimSpace(address)
	if !validEndpoint(address) {
		return adbwire.Result{OK: false, Error: "bad_args", Message: "address must be host:port"}
	}
	return r.run(ctx, 15, 4096, "connect", address)
}

func validEndpoint(s string) bool {
	host, port, ok := strings.Cut(s, ":")
	if !ok || host == "" || port == "" {
		return false
	}
	for _, c := range port {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// isMissingExec reports whether the adb binary could not be started (missing
// explicit path or PATH lookup failure wrapped by exec).
func isMissingExec(err error) bool {
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, ErrADBMissing) {
		return true
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && errors.Is(pathErr.Err, os.ErrNotExist) {
		return true
	}
	return false
}
