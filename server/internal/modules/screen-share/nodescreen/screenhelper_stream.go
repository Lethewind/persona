package nodescreen

// The live-screen video helper outside macOS: an executable the node starts for one stream with a loopback address and
// a one-time token, and whose connection it joins to screen.dial's stream, exactly as the Mac's Persona Screen.app is
// joined (screenhelper.go). On Windows it is Persona Screen.exe (native/persona-screen): DXGI desktop duplication
// (Windows.Graphics.Capture, then GDI, where a desktop has no DXGI output) and a Media Foundation hardware encoder,
// speaking the video wire of spec/fixtures/screen-video.
//
// The node looks for it next to its own executable and in the helper copy directory (~/.persona/bin);
// PERSONA_SCREEN_HELPER names one explicitly. Without a helper screen.dial answers video_unavailable and the client
// keeps the VNC picture, so a Windows computer needs no helper to be viewed and taken over.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// screenStreamHelperEnv names the helper explicitly, for a build that keeps it elsewhere.
const screenStreamHelperEnv = "PERSONA_SCREEN_HELPER"

// screenStreamHelper resolves the helper executable, "" when none is installed. A variable for tests.
var screenStreamHelper = func() string {
	if p := strings.TrimSpace(os.Getenv(screenStreamHelperEnv)); p != "" {
		if streamHelperFile(p) {
			return p
		}
		return ""
	}
	name := "persona-screen"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	var dirs []string
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	dirs = append(dirs, screenport.HelperCopyDir())
	for _, dir := range dirs {
		if p := filepath.Join(dir, name); streamHelperFile(p) {
			return p
		}
	}
	return ""
}

func streamHelperFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// streamHelperSupported reports whether this system starts the stream helper: Windows today. A variable so the tests
// drive this path on any host.
var streamHelperSupported = func() bool { return runtime.GOOS == "windows" }

// streamHelperWait bounds a helper's start: started, connected and token said. A variable for tests.
var streamHelperWait = 10 * time.Second

// streamPreflightWait bounds the helper's --preflight. A variable for tests.
var streamPreflightWait = 5 * time.Second

// streamHelperCommand builds the process that runs the helper. Not tied to a context: a stream's helper lives until
// its connection closes, not until the RPC that started it returns. A variable so tests can substitute their own.
var streamHelperCommand = func(helper string, args ...string) *exec.Cmd {
	cmd := exec.Command(helper, args...)
	streamHelperSysProcAttr(cmd)
	return cmd
}

// streamHelperConn is the helper's connection: closing it (whoever does) ends the helper process too.
type streamHelperConn struct {
	net.Conn
	stop func()
	once sync.Once
}

func (c *streamHelperConn) Close() error {
	c.once.Do(c.stop)
	return c.Conn.Close()
}

// dialStreamHelper starts the helper on a loopback address, waits for it to connect and say the token, and returns
// the connection the video wire flows on.
func dialStreamHelper(ctx context.Context, helper string) (net.Conn, error) {
	listener, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	defer listener.Close()
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(raw)
	cmd := streamHelperCommand(helper, "--connect", listener.Addr().String(), "--token", token)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	stop := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}
	deadline := time.Now().Add(streamHelperWait)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if tcp, ok := listener.(*osproc.TCPListener); ok {
		_ = tcp.SetDeadline(deadline)
	}
	conn, err := listener.Accept()
	if err != nil {
		stop()
		return nil, fmt.Errorf("the helper did not connect: %w", err)
	}
	// The first line is the token. The helper writes nothing else before it, so reading it leaves the stream intact.
	_ = conn.SetReadDeadline(deadline)
	got, err := screenport.ReadTokenLine(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
		_ = conn.Close()
		stop()
		return nil, errors.New("the helper did not say the token")
	}
	return &streamHelperConn{Conn: conn, stop: stop}, nil
}

// startStreamHelper is the video helper starter off a Mac: the helper started for this stream and joined to it. The
// stream ends when the helper does, when the phone or hub closes it, or when the paired screen-sharing stream closes.
func (s *Service) startStreamHelper(ctx context.Context, id, pair string, keepAwake, link, _ bool, done func()) (bool, error) {
	helper := screenStreamHelper()
	if helper == "" {
		return false, &rpc.Error{Code: "video_unavailable", Message: "Persona Screen isn't installed on this computer"}
	}
	conn, err := dialStreamHelper(ctx, helper)
	if err != nil {
		s.logf("screen helper: %v", err)
		return false, &rpc.Error{Code: "video_unavailable", Message: "Persona Screen did not start: " + err.Error()}
	}
	st := s.streamHost()
	if err := st.Open(id); err != nil {
		_ = conn.Close()
		return false, err // screenDial releases the slot
	}
	// From here closing c releases the slot (done), so no error is returned.
	var c net.Conn = &helperConn{Conn: conn, done: done}
	if keepAwake {
		c = &watchedConn{Conn: c, done: s.awakeWatch()}
	}
	if !s.screens.attach(pair, c) { // the screen-sharing stream closed while the helper started
		_ = c.Close()
		st.Abort(id, errors.New("the screen-sharing stream closed"))
		return false, nil
	}
	if link {
		// The video joins the pair's screen session as a channel (#6398); the session closes c when it ends.
		if sess := s.session(pair); sess != nil {
			if relay, ok := sess.Video(c); ok {
				st.Start(id, relay)
				return true, nil
			}
		}
	}
	st.Start(id, c)
	return false, nil
}

// streamPreflightAnswer is what the helper's --preflight said: whether the desktop can be captured, and the codecs its
// hardware encoder offers, best first.
type streamPreflightAnswer struct {
	permission string
	codecs     []string
}

// streamPreflightCache keeps the helper's answer for a minute: the statuses are asked often, and a preflight starts a
// process.
type streamPreflightCache struct {
	mu     sync.Mutex
	ttl    time.Duration
	helper string
	at     time.Time
	value  streamPreflightAnswer
}

func (c *streamPreflightCache) get(ctx context.Context, helper string) streamPreflightAnswer {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.helper == helper && c.value.permission != "" && time.Since(c.at) < c.ttl {
		return c.value
	}
	c.helper, c.at, c.value = helper, time.Now(), streamPreflightForTest(ctx, helper)
	return c.value
}

// reset drops the cached answer: a new helper binary was installed.
func (c *streamPreflightCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.helper, c.at, c.value = "", time.Time{}, streamPreflightAnswer{}
}

// streamPreflights caches the installed helper's preflight.
var streamPreflights = &streamPreflightCache{ttl: time.Minute}

// runStreamPreflight runs the helper's --preflight and reads its lines: "screen_recording: granted|missing" and
// "codecs: hevc,h264". An answer it cannot read is "unknown", never a guess.
func runStreamPreflight(ctx context.Context, helper string) streamPreflightAnswer {
	answer := streamPreflightAnswer{permission: "unknown", codecs: []string{"h264"}}
	cmd := streamHelperCommand(helper, "--preflight")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		return answer
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	kill := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
	}
	timer := time.NewTimer(streamPreflightWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		kill()
	case <-ctx.Done():
		kill()
	}
	sawPermission := false
	for _, line := range strings.Split(stdout.String(), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "screen_recording:"); ok {
			if v = strings.TrimSpace(v); v != "" {
				answer.permission, sawPermission = v, true
			}
		}
		if v, ok := strings.CutPrefix(line, "codecs:"); ok {
			var codecs []string
			for _, codec := range strings.Split(v, ",") {
				if codec = strings.TrimSpace(codec); codec != "" {
					codecs = append(codecs, codec)
				}
			}
			if len(codecs) > 0 {
				answer.codecs = codecs
			}
		}
	}
	if !sawPermission {
		answer.permission = "unknown"
	}
	return answer
}

// streamPreflightForTest stands in for the preflight run: a variable so a status test needs no helper binary.
var streamPreflightForTest = runStreamPreflight

// streamHelperDigest hashes a helper binary for its identity report; a variable so a test can count how often a
// status answer reads the binary.
var streamHelperDigest = streamFileSHA256

// streamHelperFileKey identifies a helper binary on disk: its cleaned path, and the size and modtime that show when
// the file was replaced.
type streamHelperFileKey struct {
	path    string
	size    int64
	modTime time.Time
}

func (k streamHelperFileKey) same(other streamHelperFileKey) bool {
	return k.path == other.path && k.size == other.size && k.modTime.Equal(other.modTime)
}

// streamHelperFileKeyOf is the key of the binary at helper, false when it is not a regular file.
func streamHelperFileKeyOf(helper string) (streamHelperFileKey, bool) {
	info, err := os.Stat(helper)
	if err != nil || !info.Mode().IsRegular() {
		return streamHelperFileKey{}, false
	}
	return streamHelperFileKey{path: filepath.Clean(helper), size: info.Size(), modTime: info.ModTime()}, true
}

// streamHelperIdentityCache remembers what a status answer learned about the helper binary: its sha256 and its
// `version` line, keyed by the binary's path, size and modtime. desktop.status is asked often, and hashing a binary
// and starting it for every answer is wasteful: a hit returns what was learned, and another path, size or modtime
// starts over. A hash or probe that failed is not remembered, so the next answer tries again.
type streamHelperIdentityCache struct {
	mu sync.Mutex
	// gen counts resets and rekeys: a hash or probe that started before one must not store what it learned, which is
	// about the binary that was replaced.
	gen    uint64
	key    streamHelperFileKey
	sum    string
	hashed bool
	line   string
	probed bool
}

// streamHelperIdentities caches the installed helper's identity.
var streamHelperIdentities = &streamHelperIdentityCache{}

// streamIdentityProbeWait bounds the version probe a status answer starts: desktop.status is asked often and a
// hanging helper must not stall it. Independent of the install path's streamVersionTimeout. A variable for tests.
var streamIdentityProbeWait = 3 * time.Second

// reset drops everything the cache learned: a new helper binary was installed.
func (c *streamHelperIdentityCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.key, c.sum, c.hashed, c.line, c.probed = streamHelperFileKey{}, "", false, "", false
}

// rekey forgets what was learned about a different binary; the caller holds the lock.
func (c *streamHelperIdentityCache) rekey(key streamHelperFileKey) {
	if !c.key.same(key) {
		c.gen++
		c.key, c.sum, c.hashed, c.line, c.probed = key, "", false, "", false
	}
}

// digest is the binary's sha256, hashed once per file identity; false when it cannot be hashed (not remembered).
// The hash runs without the lock: a slow read must not hold up another status answer.
func (c *streamHelperIdentityCache) digest(helper string, key streamHelperFileKey) (string, bool) {
	c.mu.Lock()
	c.rekey(key)
	if c.hashed {
		sum := c.sum
		c.mu.Unlock()
		return sum, true
	}
	gen := c.gen
	c.mu.Unlock()
	sum, _, err := streamHelperDigest(helper)
	if err != nil {
		return "", false
	}
	c.mu.Lock()
	if c.gen == gen && c.key.same(key) {
		c.sum, c.hashed = sum, true
	}
	c.mu.Unlock()
	return sum, true
}

// version is the binary's `version` line, probed once per file identity; false when the probe failed or ran out
// of the status path's deadline (not remembered). The probe runs without the lock: a helper that hangs must not
// hold up another status answer.
func (c *streamHelperIdentityCache) version(ctx context.Context, helper string, key streamHelperFileKey) (string, bool) {
	c.mu.Lock()
	c.rekey(key)
	if c.probed {
		line := c.line
		c.mu.Unlock()
		return line, true
	}
	gen := c.gen
	c.mu.Unlock()
	line, err := streamIdentityProbe(ctx, helper)
	if err != nil {
		return "", false
	}
	c.mu.Lock()
	if c.gen == gen && c.key.same(key) {
		c.line, c.probed = line, true
	}
	c.mu.Unlock()
	return line, true
}

// streamIdentityProbe runs a binary's `version` probe under the status path's own short deadline. The probe may
// ignore its context and outlive the deadline: the caller stops waiting when it passes and the late answer is
// dropped, so a probe that timed out is never cached.
func streamIdentityProbe(ctx context.Context, helper string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, streamIdentityProbeWait)
	defer cancel()
	type answer struct {
		line string
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		line, err := streamHelperVersion(ctx, helper)
		done <- answer{line, err}
	}()
	select {
	case a := <-done:
		return a.line, a.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// streamScreenVideoReport is screen_video for a computer that runs the stream helper: nil without one.
func streamScreenVideoReport(ctx context.Context) *proto.ScreenVideo {
	helper := screenStreamHelper()
	if helper == "" {
		return nil
	}
	answer := streamPreflights.get(ctx, helper)
	return &proto.ScreenVideo{
		Version:    screenVideoVersion,
		Codecs:     answer.codecs,
		Permission: answer.permission,
		Helper:     streamHelperIdentity(ctx, helper),
	}
}

// streamHelperIdentity is what desktop.status reports of the installed helper, nil when its origin is unknown.
// PERSONA_SCREEN_HELPER names a binary the hub never replaces: it is reported as external, hashed and asked for its
// version. Otherwise the hub-installed build is reported from its sidecar, but only while the binary on disk still
// hashes to what the sidecar recorded (in either letter case: a hand-edited sidecar may use upper case): a missing
// sidecar, or one that disagrees with the binary, reports nothing, so the hub installs again.
func streamHelperIdentity(ctx context.Context, helper string) *proto.ScreenVideoHelper {
	if strings.TrimSpace(os.Getenv(screenStreamHelperEnv)) != "" {
		id := &proto.ScreenVideoHelper{Managed: "external"}
		if key, ok := streamHelperFileKeyOf(helper); ok {
			if sum, ok := streamHelperIdentities.digest(helper, key); ok {
				id.SHA256 = sum
			}
			if line, ok := streamHelperIdentities.version(ctx, helper, key); ok {
				id.Version, _ = streamVersionField(line)
			}
		}
		return id
	}
	state, err := readStreamSidecar()
	if err != nil {
		return nil
	}
	recorded, ok := normalizeStreamSHA256(state.SHA256)
	if !ok {
		return nil
	}
	key, ok := streamHelperFileKeyOf(helper)
	if !ok {
		return nil
	}
	if sum, ok := streamHelperIdentities.digest(helper, key); !ok || sum != recorded {
		return nil
	}
	return &proto.ScreenVideoHelper{Version: state.Version, SHA256: recorded, Managed: "hub"}
}
