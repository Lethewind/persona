package transcribeport

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
)

// newTestBridge serves a minimal host seam on a real Unix socket. It records
// the bearer token it saw and scripts the job socket: the first text frame is
// "ready", then it echoes every frame with a "seen" marker.
func newTestBridge(t *testing.T, wantToken string) (string, <-chan string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	authOK := func(r *http.Request) bool {
		return r.Header.Get("Authorization") == "Bearer "+wantToken
	}
	mux := http.NewServeMux()
	gotToken := make(chan string, 8)
	mux.HandleFunc(PathInfo, func(w http.ResponseWriter, r *http.Request) {
		gotToken <- r.Header.Get("Authorization")
		if !authOK(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(wire.TranscriptionInfo{
			Protocol: wire.TranscriptionProtocol,
			Features: []string{wire.TranscriptionLive, wire.TranscriptionReplay},
		})
	})
	mux.HandleFunc(PathWS, func(w http.ResponseWriter, r *http.Request) {
		gotToken <- r.Header.Get("Authorization")
		if !authOK(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"ready","features":["live"]}`))
		for {
			typ, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			_ = c.Write(ctx, typ, b)
		}
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return path, gotToken
}

func TestClientInfoAndDialOverUnixSocket(t *testing.T) {
	const token = "instance-token-xyz"
	path, gotAuth := newTestBridge(t, token)
	c, err := New(path, token)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	info, err := c.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Protocol != wire.TranscriptionProtocol || len(info.Features) != 2 {
		t.Fatalf("info = %+v", info)
	}
	if got := <-gotAuth; got != "Bearer "+token {
		t.Fatalf("info auth = %q", got)
	}

	sess, err := c.Dial(ctx)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer sess.CloseNow()
	if got := <-gotAuth; got != "Bearer "+token {
		t.Fatalf("ws auth = %q", got)
	}

	ready, err := sess.Read(ctx)
	if err != nil {
		t.Fatalf("Read ready: %v", err)
	}
	if ready.Type != wire.TFReady {
		t.Fatalf("first frame = %q", ready.Type)
	}

	pcm := []byte{1, 2, 3, 4, 5}
	if err := sess.SendAudio(ctx, pcm); err != nil {
		t.Fatalf("SendAudio: %v", err)
	}
	if typ, back, err := sess.ReadMessage(ctx); err != nil || typ != websocket.MessageBinary || string(back) != string(pcm) {
		t.Fatalf("audio echo %v %q %v", typ, back, err)
	}

	start := wire.TranscriptionFrame{Type: wire.TFStart, Mode: "live"}
	if err := sess.Send(ctx, start); err != nil {
		t.Fatalf("Send: %v", err)
	}
	echo, err := sess.Read(ctx)
	if err != nil || echo.Type != wire.TFStart || echo.Mode != "live" {
		t.Fatalf("control echo %+v %v", echo, err)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestClientRejectsBadTokenAndMissingConfig(t *testing.T) {
	path, _ := newTestBridge(t, "good-token")
	c, err := New(path, "wrong-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Info(context.Background()); StatusCode(err) != http.StatusUnauthorized {
		t.Fatalf("Info bad token: %v", err)
	}
	if _, err := c.Dial(context.Background()); StatusCode(err) != http.StatusForbidden {
		t.Fatalf("Dial bad token: %v", err)
	}
	if _, err := New(path, ""); err != ErrConfigMissing {
		t.Fatalf("missing token: %v", err)
	}
	if _, err := New("", "x"); err != ErrConfigMissing {
		t.Fatalf("missing path: %v", err)
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv(EnvSocket, "/tmp/bridge.sock")
	t.Setenv(EnvToken, "tok")
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.socketPath != "/tmp/bridge.sock" || c.token != "tok" {
		t.Fatalf("env client = %+v", c)
	}
	t.Setenv(EnvToken, "")
	if _, err := FromEnv(); err != ErrConfigMissing {
		t.Fatalf("empty token: %v", err)
	}
}
