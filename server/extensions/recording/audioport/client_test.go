package audioport

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// newUnixTestServer serves handler over a real Unix socket and returns a
// client dialing it. No sleeps: the listener is ready before the client is
// built.
func newUnixTestServer(t *testing.T, h http.Handler) *Client {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "audio.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })
	c, err := New(path, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewAndFromEnv(t *testing.T) {
	if _, err := New("", "tok"); err != ErrConfigMissing {
		t.Fatalf("empty socket: %v", err)
	}
	if _, err := New("/x", ""); err != ErrConfigMissing {
		t.Fatalf("empty token: %v", err)
	}
	if _, err := New("/x", "tok", WithDialTimeout(0)); err != nil {
		t.Fatalf("default timeout option: %v", err)
	}

	t.Setenv(EnvSocket, "/tmp/from-env.sock")
	t.Setenv(EnvToken, "env-token")
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.socketPath != "/tmp/from-env.sock" || c.token != "env-token" {
		t.Fatalf("FromEnv = %q %q", c.socketPath, c.token)
	}
}

func TestClientRoundTrip(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotFrom, gotID string
	var gotBody []byte
	mux := http.NewServeMux()
	mux.HandleFunc("/audio/append", func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotAuth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		gotID = r.URL.Query().Get("id")
		gotFrom = r.URL.Query().Get("from")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(stateWire{Spans: [][2]int64{{0, 2}}, ConfirmedTo: 2})
	})
	mux.HandleFunc("/audio/sync", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(stateWire{ConfirmedTo: 2})
	})
	mux.HandleFunc("/audio/put-range", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = json.NewEncoder(w).Encode(stateWire{Spans: [][2]int64{{0, 4}}})
	})
	mux.HandleFunc("/audio/read", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("max_bytes") != "4" {
			t.Errorf("max_bytes = %q", r.URL.Query().Get("max_bytes"))
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Audio-From", "0")
		w.Header().Set("X-Audio-Next", "2")
		w.Header().Set("X-Audio-EOF", "false")
		_, _ = w.Write([]byte{1, 0, 2, 0})
	})
	mux.HandleFunc("/audio/state", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(stateWire{Gaps: [][2]int64{{2, 4}}})
	})
	mux.HandleFunc("/audio/final", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	mux.HandleFunc("/audio/delete", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	c := newUnixTestServer(t, mux)
	ctx := context.Background()
	const id = "11111111-1111-4111-8111-111111111111"

	st, err := c.Append(ctx, id, 0, []byte{1, 0, 2, 0})
	if err != nil {
		t.Fatal(err)
	}
	if st.ConfirmedTo() != 2 || gotMethod != "POST" || gotPath != "/audio/append" || gotFrom != "0" || gotID != id {
		t.Fatalf("append state=%+v request=%s %s %s %s", st, gotMethod, gotPath, gotFrom, gotID)
	}
	if gotAuth != "Bearer test-token" || len(gotBody) != 4 {
		t.Fatalf("auth=%q body=%d", gotAuth, len(gotBody))
	}
	if _, err := c.Append(ctx, id, 0, []byte{1}); err == nil {
		t.Fatal("odd PCM must be rejected client-side")
	}
	if _, err := c.Sync(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutRange(ctx, id, 2, []byte{3, 0, 4, 0}); err != nil {
		t.Fatal(err)
	}
	r, err := c.ReadRange(ctx, id, 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	if string(r.PCM()) != "\x01\x00\x02\x00" || r.Next() != 2 || r.EOF() {
		t.Fatalf("read = %+v", r)
	}
	st, err = c.State(ctx, id)
	if err != nil || len(st.Gaps()) != 1 {
		t.Fatalf("state %+v %v", st, err)
	}
	if err := c.MarkFinal(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func TestErrorClassification(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		code     string
		wantKind int
		wantPred func(*Error) bool
	}{
		{"unauthorized", 401, "unauthorized", kindUnauthorized, (*Error).Unauthorized},
		{"read only", 403, "kb_read_only", kindReadOnly, (*Error).ReadOnly},
		{"final", 409, "final", kindFinal, (*Error).Final},
		{"expired", 409, "expired", kindExpired, (*Error).Expired},
		{"deleted", 410, "deleted", kindDeleted, (*Error).Deleted},
		{"not found", 404, "not_found", kindNotFound, nil},
		{"invalid", 400, "invalid_request", kindInvalid, nil},
		{"too large", 413, "body_too_large", kindInvalid, nil},
		{"persistence", 500, "persistence", kindPersistence, (*Error).Persistence},
		{"upstream 500", 502, "gateway", kindTransport, (*Error).Retryable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/audio/state", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": tc.code, "message": "boom"})
			})
			c := newUnixTestServer(t, mux)
			_, err := c.State(context.Background(), "11111111-1111-4111-8111-111111111111")
			ae := AsError(err)
			if ae == nil {
				t.Fatalf("want *Error, got %T %v", err, err)
			}
			if ae.kind != tc.wantKind || ae.code != tc.code || ae.status != tc.status {
				t.Fatalf("error = %+v, want kind %d code %s status %d", ae, tc.wantKind, tc.code, tc.status)
			}
			if tc.wantPred != nil && !tc.wantPred(ae) {
				t.Fatalf("predicate failed for %+v", ae)
			}
			if tc.wantKind == kindPersistence && !ae.Retryable() {
				t.Fatal("persistence failure should be retryable")
			}
			if tc.wantKind == kindReadOnly && ae.Retryable() {
				t.Fatal("read-only failure must not be retryable")
			}
		})
	}
}

func TestTransportFailureIsRetryable(t *testing.T) {
	// A socket path with no listener: dial fails immediately, classified
	// transport/retryable without any sleep.
	c, err := New(filepath.Join(t.TempDir(), "missing.sock"), "tok")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Sync(context.Background(), "11111111-1111-4111-8111-111111111111")
	ae := AsError(err)
	if ae == nil || ae.kind != kindTransport || !ae.Retryable() {
		t.Fatalf("want retryable transport error, got %v", err)
	}
}

func TestEnvHelpers(t *testing.T) {
	t.Setenv(EnvSocket, "x")
	if Env(EnvSocket) != "x" {
		t.Fatal("Env helper")
	}
	if _, err := New(os.Getenv("PATH"), ""); err != ErrConfigMissing {
		t.Fatalf("empty token via os env: %v", err)
	}
}

func TestClientEscapesRecordingIDInQuery(t *testing.T) {
	type seenQuery struct {
		id       string
		from     string
		maxBytes string
	}
	seen := map[string]seenQuery{}
	record := func(r *http.Request) {
		q := r.URL.Query()
		seen[r.URL.Path] = seenQuery{
			id:       q.Get("id"),
			from:     q.Get("from"),
			maxBytes: q.Get("max_bytes"),
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc(PathAppend, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_, _ = io.Copy(io.Discard, r.Body)
		_ = json.NewEncoder(w).Encode(stateWire{ConfirmedTo: 18})
	})
	mux.HandleFunc(PathSync, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_ = json.NewEncoder(w).Encode(stateWire{ConfirmedTo: 18})
	})
	mux.HandleFunc(PathPutRange, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_, _ = io.Copy(io.Discard, r.Body)
		_ = json.NewEncoder(w).Encode(stateWire{ConfirmedTo: 24})
	})
	mux.HandleFunc(PathRead, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("X-Audio-From", "16")
		w.Header().Set("X-Audio-Next", "18")
		w.Header().Set("X-Audio-EOF", "false")
		_, _ = w.Write([]byte{1, 0, 2, 0})
	})
	mux.HandleFunc(PathState, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_ = json.NewEncoder(w).Encode(stateWire{ConfirmedTo: 18})
	})
	mux.HandleFunc(PathFinal, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	mux.HandleFunc(PathDelete, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})

	c := newUnixTestServer(t, mux)
	ctx := context.Background()
	const trickyID = "rec-1&from=9999&max_bytes=2#frag+a%20b"

	if _, err := c.Append(ctx, trickyID, 16, []byte{1, 0, 2, 0}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if _, err := c.Sync(ctx, trickyID); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if _, err := c.PutRange(ctx, trickyID, 20, []byte{3, 0, 4, 0}); err != nil {
		t.Fatalf("PutRange: %v", err)
	}
	if _, err := c.ReadRange(ctx, trickyID, 16, 4096); err != nil {
		t.Fatalf("ReadRange: %v", err)
	}
	if _, err := c.State(ctx, trickyID); err != nil {
		t.Fatalf("State: %v", err)
	}
	if err := c.MarkFinal(ctx, trickyID); err != nil {
		t.Fatalf("MarkFinal: %v", err)
	}
	if err := c.Delete(ctx, trickyID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	want := map[string]seenQuery{
		PathAppend:   {id: trickyID, from: "16"},
		PathSync:     {id: trickyID},
		PathPutRange: {id: trickyID, from: "20"},
		PathRead:     {id: trickyID, from: "16", maxBytes: "4096"},
		PathState:    {id: trickyID},
		PathFinal:    {id: trickyID},
		PathDelete:   {id: trickyID},
	}
	for path, w := range want {
		got := seen[path]
		if got != w {
			t.Errorf("%s query = %+v, want %+v", path, got, w)
		}
	}

	const spacedID = "rec with space"
	if _, err := c.State(ctx, spacedID); err != nil {
		t.Fatalf("State spaced ID: %v", err)
	}
	if got := seen[PathState].id; got != spacedID {
		t.Errorf("%s spaced id = %q, want %q", PathState, got, spacedID)
	}
}
