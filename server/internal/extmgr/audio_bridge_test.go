package extmgr

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/audioport"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const audioBridgeTestID = "44444444-4444-4444-8444-444444444444"

type audioBridgeHarness struct {
	t     *testing.T
	b     *audioBridge
	st    *kb.Store
	token string
	path  string
}

func newAudioBridgeHarness(t *testing.T) *audioBridgeHarness {
	t.Helper()
	st, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("kb.NewStore: %v", err)
	}
	recDir := st.Path(kb.KindRecording, audioBridgeTestID)
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, "meta.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "audio-bridge.sock")
	b, err := startAudioBridge(path, st, nil, "recording")
	if err != nil {
		t.Fatalf("startAudioBridge: %v", err)
	}
	t.Cleanup(b.Close)
	_, token := b.issue("recording")
	return &audioBridgeHarness{t: t, b: b, st: st, token: token, path: path}
}

func (h *audioBridgeHarness) client(t *testing.T, token string) *audioport.Client {
	t.Helper()
	c, err := audioport.New(h.path, token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// unixHTTP performs one raw request over the bridge socket, for cases the
// typed client hides (missing/malformed Authorization, raw bodies).
func (h *audioBridgeHarness) unixHTTP(method, target, token string, body []byte, headers map[string]string) (int, http.Header, []byte) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.Dial("unix", h.path)
	if err != nil {
		h.t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var req bytes.Buffer
	fmt.Fprintf(&req, "%s %s HTTP/1.1\r\nHost: audio\r\nConnection: close\r\n", method, target)
	if token != "" {
		fmt.Fprintf(&req, "Authorization: Bearer %s\r\n", token)
	}
	if body != nil {
		fmt.Fprintf(&req, "Content-Type: application/octet-stream\r\nContent-Length: %d\r\n", len(body))
	}
	for k, v := range headers {
		fmt.Fprintf(&req, "%s: %s\r\n", k, v)
	}
	req.WriteString("\r\n")
	req.Write(body)
	if _, err := conn.Write(req.Bytes()); err != nil {
		h.t.Fatalf("write request: %v", err)
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		h.t.Fatalf("read response: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
	if err != nil {
		h.t.Fatalf("parse response: %v\n%s", err, raw)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, respBody
}

// TestAudioBridgeAuth covers missing, wrong, rotated and revoked tokens.
func TestAudioBridgeAuth(t *testing.T) {
	h := newAudioBridgeHarness(t)
	target := "/audio/state?id=" + audioBridgeTestID

	if code, _, _ := h.unixHTTP(http.MethodGet, target, "", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("missing token: code %d, want 401", code)
	}
	if code, _, _ := h.unixHTTP(http.MethodGet, target, "deadbeef", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: code %d, want 401", code)
	}
	// A malformed scheme is rejected.
	if code, _, _ := h.unixHTTP(http.MethodGet, target, "", nil, map[string]string{"Authorization": "Basic abc"}); code != http.StatusUnauthorized {
		t.Fatalf("non-bearer auth: code %d, want 401", code)
	}
	if code, _, _ := h.unixHTTP(http.MethodGet, target, h.token, nil, nil); code != http.StatusOK {
		t.Fatalf("valid token: code %d, want 200", code)
	}

	// A new run generation rotates the old grant.
	_, newToken := h.b.issue("recording")
	if code, _, _ := h.unixHTTP(http.MethodGet, target, h.token, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("rotated token: code %d, want 401", code)
	}
	if code, _, _ := h.unixHTTP(http.MethodGet, target, newToken, nil, nil); code != http.StatusOK {
		t.Fatalf("new token: code %d, want 200", code)
	}

	// Exit/disable revocation kills the live generation.
	h.b.revokeExtension("recording")
	if code, _, _ := h.unixHTTP(http.MethodGet, target, newToken, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("revoked token: code %d, want 401", code)
	}
}

// TestAudioBridgeValidation covers id/traversal rejection, method and body
// bounds and odd PCM.
func TestAudioBridgeValidation(t *testing.T) {
	h := newAudioBridgeHarness(t)
	auth := h.token

	for _, badID := range []string{"../etc/passwd", "..%2f..%2fetc", "not-a-uuid", "11111111-1111-4111-8111"} {
		target := "/audio/state?id=" + badID
		if code, _, body := h.unixHTTP(http.MethodGet, target, auth, nil, nil); code != http.StatusBadRequest {
			t.Fatalf("id %q: code %d body %s, want 400", badID, code, body)
		}
	}

	// Wrong method.
	if code, _, _ := h.unixHTTP(http.MethodGet, "/audio/append?id="+audioBridgeTestID+"&from=0", auth, []byte{1, 0}, nil); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET append: code %d, want 405", code)
	}

	// Odd-length PCM reaches the kb alignment rule.
	if code, _, body := h.unixHTTP(http.MethodPost, "/audio/append?id="+audioBridgeTestID+"&from=0", auth, []byte{0}, nil); code != http.StatusBadRequest {
		t.Fatalf("odd PCM: code %d body %s, want 400", code, body)
	}

	// Append frame over 64 KiB.
	big := make([]byte, audioBridgeFrameMost+2)
	if code, _, _ := h.unixHTTP(http.MethodPost, "/audio/append?id="+audioBridgeTestID+"&from=0", auth, big, nil); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized append: code %d, want 413", code)
	}

	// PutRange body over 10 MiB.
	huge := make([]byte, audioBridgePutMost+2)
	if code, _, _ := h.unixHTTP(http.MethodPost, "/audio/put-range?id="+audioBridgeTestID+"&from=0", auth, huge, nil); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized put: code %d, want 413", code)
	}

	// Bad read limit.
	if code, _, _ := h.unixHTTP(http.MethodGet, "/audio/read?id="+audioBridgeTestID+"&from=0&max_bytes=0", auth, nil, nil); code != http.StatusBadRequest {
		t.Fatalf("max_bytes=0: code %d, want 400", code)
	}
}

// TestAudioBridgeTypedRoundTrip exercises every typed client method against
// the real kb backend over the socket.
func TestAudioBridgeTypedRoundTrip(t *testing.T) {
	h := newAudioBridgeHarness(t)
	c := h.client(t, h.token)
	ctx := context.Background()
	id := audioBridgeTestID

	pcm := func(from, n int64) []byte {
		b := make([]byte, n*2)
		for i := int64(0); i < n; i++ {
			b[i*2] = byte(from + i)
			b[i*2+1] = byte((from + i) >> 8)
		}
		return b
	}

	st, err := c.Append(ctx, id, 0, pcm(0, 60))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Spans()) != 1 || st.Spans()[0] != [2]int64{0, 60} {
		t.Fatalf("append state %+v", st)
	}
	if _, err := c.Append(ctx, id, 60, pcm(60, 40)); err != nil {
		t.Fatal(err)
	}
	st, err = c.Sync(ctx, id)
	if err != nil || st.ConfirmedTo() != 100 {
		t.Fatalf("sync state %+v %v", st, err)
	}
	if _, err := c.PutRange(ctx, id, 200, pcm(200, 100)); err != nil {
		t.Fatal(err)
	}
	st, err = c.PutRange(ctx, id, 100, pcm(100, 100))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Gaps()) != 0 || len(st.Spans()) != 1 || st.Spans()[0] != [2]int64{0, 300} {
		t.Fatalf("gap fill state = %+v", st)
	}
	r, err := c.ReadRange(ctx, id, 0, 600)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.PCM()) != 600 || r.Next() != 300 || r.EOF() {
		t.Fatalf("read meta %+v", r)
	}
	for i := int64(0); i < 300; i++ {
		if r.PCM()[i*2] != byte(i) || r.PCM()[i*2+1] != byte(i>>8) {
			t.Fatalf("byte %d mismatch", i)
		}
	}
	if err := c.MarkFinal(ctx, id); err != nil {
		t.Fatal(err)
	}
	_, err = c.Append(ctx, id, 300, pcm(300, 1))
	ae := audioport.AsError(err)
	if ae == nil || !ae.Final() {
		t.Fatalf("append after final: %v, want classified final", err)
	}
	if _, err := c.ReadRange(ctx, id, 0, 100); err != nil {
		t.Fatalf("read after final: %v", err)
	}
	if err := c.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	_, err = c.State(ctx, id)
	ae = audioport.AsError(err)
	if ae == nil || !ae.Deleted() {
		t.Fatalf("state after delete: %v, want classified deleted", err)
	}
}

// TestAudioBridgeReadOnlyMapsToNonRetryable is P2-6: a bridge backed by an
// OpenReadOnly store maps every write/delete refusal to 403 kb_read_only, and
// the audioport client classifies it as a non-retryable read-only error.
func TestAudioBridgeReadOnlyMapsToNonRetryable(t *testing.T) {
	dir := t.TempDir()
	writable, err := kb.NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	recDir := writable.Path(kb.KindRecording, audioBridgeTestID)
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, "meta.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Seed one durable chunk so the archive is real and the refusal is not a
	// missing-directory artifact.
	if _, err := writable.AudioPutRange(audioBridgeTestID, 0, audioBridgePCM(0, 20)); err != nil {
		t.Fatal(err)
	}

	ro, err := kb.OpenReadOnly(dir)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	path := filepath.Join(t.TempDir(), "audio-readonly.sock")
	b, err := startAudioBridge(path, ro, nil, "recording")
	if err != nil {
		t.Fatalf("startAudioBridge: %v", err)
	}
	t.Cleanup(b.Close)
	_, token := b.issue("recording")
	c, err := audioport.New(path, token)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	assertReadOnly := func(t *testing.T, err error) {
		t.Helper()
		ae := audioport.AsError(err)
		if ae == nil {
			t.Fatalf("want *audioport.Error, got %T %v", err, err)
		}
		if ae.Status() != http.StatusForbidden || ae.Code() != "kb_read_only" {
			t.Fatalf("error = status %d code %q, want 403 kb_read_only", ae.Status(), ae.Code())
		}
		if !ae.ReadOnly() {
			t.Fatalf("ReadOnly() = false for %+v", ae)
		}
		if ae.Retryable() {
			t.Fatalf("kb_read_only must not be retryable: %+v", ae)
		}
	}

	if _, err := c.Append(ctx, audioBridgeTestID, 40, audioBridgePCM(40, 4)); err == nil {
		t.Fatal("Append to read-only store succeeded")
	} else {
		assertReadOnly(t, err)
	}
	if _, err := c.PutRange(ctx, audioBridgeTestID, 40, audioBridgePCM(40, 4)); err == nil {
		t.Fatal("PutRange to read-only store succeeded")
	} else {
		assertReadOnly(t, err)
	}
	if err := c.Delete(ctx, audioBridgeTestID); err == nil {
		t.Fatal("Delete on read-only store succeeded")
	} else {
		assertReadOnly(t, err)
	}

	// The seeded bytes are untouched.
	read, err := c.ReadRange(ctx, audioBridgeTestID, 0, 40)
	if err != nil {
		t.Fatalf("read-only store must still serve reads: %v", err)
	}
	if len(read.PCM()) != 40 {
		t.Fatalf("seeded read returned %d bytes, want 40", len(read.PCM()))
	}
}

// fakeAudioBackend lets status-code mapping be asserted per sentinel without
// driving each lifecycle through the filesystem.
type fakeAudioBackend struct {
	err error
}

func (f *fakeAudioBackend) AudioAppend(string, int64, []byte) (kb.AudioRangeState, error) {
	return kb.AudioRangeState{}, f.err
}
func (f *fakeAudioBackend) AudioSync(string) (kb.AudioRangeState, error) {
	return kb.AudioRangeState{}, f.err
}
func (f *fakeAudioBackend) AudioPutRange(string, int64, []byte) (kb.AudioRangeState, error) {
	return kb.AudioRangeState{}, f.err
}
func (f *fakeAudioBackend) AudioReadRange(string, int64, int64) (kb.AudioRangeRead, error) {
	return kb.AudioRangeRead{}, f.err
}
func (f *fakeAudioBackend) AudioState(string) (kb.AudioRangeState, error) {
	return kb.AudioRangeState{}, f.err
}
func (f *fakeAudioBackend) AudioMarkFinal(string) error { return f.err }
func (f *fakeAudioBackend) AudioDelete(string) error    { return f.err }

func TestAudioBridgeErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"final", recordingwire.ErrTranscriptionFinal, 409, "final"},
		{"expired", recordingwire.ErrTranscriptExpired, 409, "expired"},
		{"deleted", recordingwire.ErrRecordingDeleted, 410, "deleted"},
		{"read only", kb.ErrReadOnly, 403, "kb_read_only"},
		{"not found", kb.ErrNotFound, 404, "not_found"},
		{"offset", kb.ErrAudioRangeOffset, 400, "invalid_request"},
		{"alignment", recordingwire.ErrBadAudio, 400, "invalid_request"},
		{"full", recordingwire.ErrAudioFull, 413, "too_large"},
		{"persistence", errors.New("disk sync failed"), 500, "persistence"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audio.sock")
			b, err := startAudioBridge(path, &fakeAudioBackend{err: tc.err}, nil, "recording")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(b.Close)
			_, token := b.issue("recording")
			dialer := &net.Dialer{Timeout: 10 * time.Second}
			conn, err := dialer.Dial("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			fmt.Fprintf(conn, "GET /audio/state?id=%s HTTP/1.1\r\nHost: a\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n",
				audioBridgeTestID, token)
			raw, err := io.ReadAll(conn)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d body %s", resp.StatusCode, tc.wantStatus, body)
			}
			var doc map[string]string
			_ = json.Unmarshal(body, &doc)
			if doc["error"] != tc.wantCode {
				t.Fatalf("code = %q, want %q body %s", doc["error"], tc.wantCode, body)
			}
		})
	}
}

// TestAudioBridgeDisconnectKeepsBridgeServing proves a client that sends
// headers and vanishes mid-body holds no kb lock and leaves the seam usable.
func TestAudioBridgeDisconnectKeepsBridgeServing(t *testing.T) {
	h := newAudioBridgeHarness(t)
	conn, err := net.Dial("unix", h.path)
	if err != nil {
		t.Fatal(err)
	}
	req := fmt.Sprintf("POST /audio/append?id=%s&from=0 HTTP/1.1\r\nHost: a\r\nAuthorization: Bearer %s\r\nContent-Type: application/octet-stream\r\nContent-Length: 100000\r\n\r\n",
		audioBridgeTestID, h.token)
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close() // vanished before the body

	c := h.client(t, h.token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := c.PutRange(ctx, audioBridgeTestID, 0, audioBridgePCM(0, 10)); err != nil {
		t.Fatalf("bridge unusable after disconnect: %v", err)
	}
}

// TestAudioBridgeBindObserver checks environment injection and exit
// revocation through the Manager binding, and the consumer allowlist.
func TestAudioBridgeBindObserver(t *testing.T) {
	h := newAudioBridgeHarness(t)
	mgr := &Manager{audioBridge: h.b}
	spec := &host.Spec{}
	mgr.bindAudioBridge("recording", spec)
	if spec.StartEnv == nil || spec.Observe == nil {
		t.Fatal("recording run must get env and observer")
	}
	env := spec.StartEnv()
	var gotSocket, gotToken bool
	for _, e := range env {
		if e == audioport.EnvSocket+"="+h.path {
			gotSocket = true
		}
		if len(e) > len(audioport.EnvToken+"=") && e[:len(audioport.EnvToken)+1] == audioport.EnvToken+"=" {
			gotToken = true
		}
	}
	if !gotSocket || !gotToken {
		t.Fatalf("injected env missing socket/token: %v", env)
	}
	spec.Observe.Run(host.RunExit, "")
	if _, ok := h.b.authenticate("Bearer " + tokenFromEnv(env, audioport.EnvToken)); ok {
		t.Fatal("grant must be revoked on RunExit")
	}

	other := &host.Spec{}
	mgr.bindAudioBridge("not-recording", other)
	if other.StartEnv != nil || other.Observe != nil {
		t.Fatal("non-consumer extension must not receive an audio grant")
	}

	// Nil bridge is a no-op.
	(&Manager{}).bindAudioBridge("recording", &host.Spec{})
}

func TestAudioBridgeConsumersFailClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audio.sock")
	b, err := startAudioBridge(path, &fakeAudioBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)

	spec := &host.Spec{}
	(&Manager{audioBridge: b}).bindAudioBridge("recording", spec)
	if spec.StartEnv != nil || spec.Observe != nil {
		t.Fatal("bridge without allowed consumers granted a token")
	}
}

func tokenFromEnv(env []string, key string) string {
	prefix := key + "="
	for _, e := range env {
		if len(e) > len(prefix) && e[:len(prefix)] == prefix {
			return e[len(prefix):]
		}
	}
	return ""
}

func audioBridgePCM(from, n int64) []byte {
	b := make([]byte, n*2)
	for i := int64(0); i < n; i++ {
		b[i*2] = byte(from + i)
		b[i*2+1] = byte((from + i) >> 8)
	}
	return b
}

// --- dual-process child fixture -------------------------------------------------

type audioChildResult struct {
	OK    bool       `json:"ok"`
	Err   string     `json:"err,omitempty"`
	Mode  string     `json:"mode"`
	Spans [][2]int64 `json:"spans,omitempty"`
	Next  int64      `json:"next,omitempty"`
	EOF   bool       `json:"eof,omitempty"`
}

// serveAudioClientForTest is the PERSONA_TEST_PLUGIN=audioclient child: it
// drives the real audioport.Client over the granted Unix socket.
func serveAudioClientForTest() {
	resultPath := os.Getenv("AUDIO_RESULT")
	mode := os.Getenv("AUDIO_MODE")
	writeResult := func(r audioChildResult) {
		if resultPath != "" {
			b, _ := json.MarshalIndent(r, "", "  ")
			_ = os.WriteFile(resultPath, b, 0o600)
		}
	}
	fail := func(err error) {
		writeResult(audioChildResult{OK: false, Err: err.Error(), Mode: mode})
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	id := os.Getenv("AUDIO_ID")

	switch mode {
	case "write":
		cl, err := audioport.FromEnv()
		if err != nil {
			fail(err)
		}
		pcm := audioBridgePCM
		if _, err := cl.Append(ctx, id, 0, pcm(0, 60)); err != nil {
			fail(fmt.Errorf("append1: %w", err))
		}
		if _, err := cl.Append(ctx, id, 60, pcm(60, 40)); err != nil {
			fail(fmt.Errorf("append2: %w", err))
		}
		st, err := cl.Sync(ctx, id)
		if err != nil {
			fail(fmt.Errorf("sync: %w", err))
		}
		if st.ConfirmedTo() != 100 {
			fail(fmt.Errorf("sync confirmed_to=%d", st.ConfirmedTo()))
		}
		if _, err := cl.PutRange(ctx, id, 200, pcm(200, 100)); err != nil {
			fail(fmt.Errorf("put gap segment: %w", err))
		}
		st, err = cl.PutRange(ctx, id, 100, pcm(100, 100))
		if err != nil {
			fail(fmt.Errorf("put backfill: %w", err))
		}
		if len(st.Gaps()) != 0 || len(st.Spans()) != 1 || st.Spans()[0] != [2]int64{0, 300} {
			fail(fmt.Errorf("backfill state %+v", st))
		}
		r, err := cl.ReadRange(ctx, id, 0, 600)
		if err != nil {
			fail(fmt.Errorf("read: %w", err))
		}
		if len(r.PCM()) != 600 || r.Next() != 300 {
			fail(fmt.Errorf("read meta len=%d next=%d", len(r.PCM()), r.Next()))
		}
		for i := int64(0); i < 300; i++ {
			if r.PCM()[i*2] != byte(i) || r.PCM()[i*2+1] != byte(i>>8) {
				fail(fmt.Errorf("read byte mismatch at %d", i))
			}
		}
		writeResult(audioChildResult{OK: true, Mode: mode, Spans: st.Spans(), Next: r.Next(), EOF: r.EOF()})
	case "rotate":
		// The granted (now rotated) token must be rejected; the new token works.
		old, err := audioport.FromEnv()
		if err != nil {
			fail(err)
		}
		if _, err := old.State(ctx, id); err == nil {
			fail(errors.New("rotated token still accepted"))
		} else if ae := audioport.AsError(err); ae == nil || !ae.Unauthorized() {
			fail(fmt.Errorf("rotated token error = %v, want unauthorized", err))
		}
		newCl, err := audioport.New(os.Getenv(audioport.EnvSocket), os.Getenv("AUDIO_NEW_TOKEN"))
		if err != nil {
			fail(err)
		}
		st, err := newCl.State(ctx, id)
		if err != nil {
			fail(fmt.Errorf("new token state: %w", err))
		}
		writeResult(audioChildResult{OK: true, Mode: mode, Spans: st.Spans()})
	default:
		fail(fmt.Errorf("unknown AUDIO_MODE %q", mode))
	}
}

// TestAudioBridgeDualProcess drives the real audioport.Client in a re-execed
// extension test binary over the Unix socket: streaming writes, durable sync,
// gap backfill, byte-exact readback and generation rotation rejection.
func TestAudioBridgeDualProcess(t *testing.T) {
	h := newAudioBridgeHarness(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	runChild := func(mode, resultPath string, extra ...string) audioChildResult {
		t.Helper()
		cmdCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cmdCtx, self)
		env := append(os.Environ(),
			"PERSONA_TEST_PLUGIN=audioclient",
			"AUDIO_MODE="+mode,
			"AUDIO_RESULT="+resultPath,
			"AUDIO_ID="+audioBridgeTestID,
			audioport.EnvSocket+"="+h.path,
			audioport.EnvToken+"="+h.token,
		)
		env = append(env, extra...)
		cmd.Env = env
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("audio child (%s) failed: %v\nstderr: %s", mode, err, stderr.String())
		}
		raw, err := os.ReadFile(resultPath)
		if err != nil {
			t.Fatalf("read child result: %v", err)
		}
		var res audioChildResult
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatalf("decode child result %s: %v", raw, err)
		}
		if !res.OK {
			t.Fatalf("child (%s) reported failure: %s", mode, res.Err)
		}
		return res
	}

	resPath1 := filepath.Join(t.TempDir(), "write-result.json")
	res := runChild("write", resPath1)
	if res.Next != 300 || len(res.Spans) != 1 || res.Spans[0] != [2]int64{0, 300} {
		t.Fatalf("write child result = %+v", res)
	}

	// The parent-side kb store sees exactly the layout the child wrote.
	st, err := h.st.AudioState(audioBridgeTestID)
	if err != nil {
		t.Fatal(err)
	}
	if st.ConfirmedTo() != 300 || len(st.Gaps()) != 0 {
		t.Fatalf("parent state after child = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(h.st.Path(kb.KindRecording, audioBridgeTestID, "attachments", "audio"), "0.pcm")); err != nil {
		t.Fatalf("child chunks not on disk: %v", err)
	}

	// Rotate the generation: the child's old token is rejected, the new one works.
	_, newToken := h.b.issue("recording")
	resPath2 := filepath.Join(t.TempDir(), "rotate-result.json")
	res2 := runChild("rotate", resPath2, "AUDIO_NEW_TOKEN="+newToken)
	if len(res2.Spans) != 1 || res2.Spans[0] != [2]int64{0, 300} {
		t.Fatalf("rotate child result = %+v", res2)
	}
}
