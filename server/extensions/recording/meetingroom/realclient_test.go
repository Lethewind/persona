package meetingroom

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/sessionport"
)

// TestJustMeWithRealSessionportClient wires the REAL *sessionport.Client over
// a Unix socket to a protocol server that records mark/rollback/release
// calls, and proves N successful Just-me sends leave zero server-side active
// handles and a failed (bad_request) send rolls back exactly once.
func TestJustMeWithRealSessionportClient(t *testing.T) {
	const token = "lease-token"
	path := filepath.Join(t.TempDir(), "session.sock")
	var mu sync.Mutex
	active := map[string]bool{}
	rollbacks, releases := 0, 0

	mux := http.NewServeMux()
	mux.HandleFunc("/session/justme/mark", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Machine string `json:"machine"`
			Session string `json:"session"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		id := "mark-" + req.Session + "-" + time.Now().Format("150405.000000")
		mu.Lock()
		active[id] = true
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"mark_id": id})
	})
	settle := func(rollback bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				MarkID string `json:"mark_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if active[req.MarkID] {
				delete(active, req.MarkID)
			}
			if rollback {
				rollbacks++
			} else {
				releases++
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		}
	}
	mux.HandleFunc("/session/justme/rollback", settle(true))
	mux.HandleFunc("/session/justme/release", settle(false))
	// Other Port methods are not used by this path; answer minimally.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})

	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	client, err := sessionport.NewClient(path, token, sessionport.WithCallTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	agents := &fakeAgents{}
	settings := &fakeSettings{mc: mainChat{Machine: "m1", Session: "main"}}
	s := New(WithSessions(client), WithAgents(agents), WithSettings(settings))

	ctx := context.Background()
	const n = 12
	for i := 0; i < n; i++ {
		in := validJustMeInput()
		in.ClientID = "real-" + itoa(i)
		if _, err := s.JustMeSend(ctx, in); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}

	// Give the shared-once release HTTP calls a moment? No sleeps: the client
	// release calls are synchronous within JustMeSend (the closure invokes the
	// HTTP call before returning), so counts are final.
	mu.Lock()
	activeCount := len(active)
	rb, rel := rollbacks, releases
	mu.Unlock()
	if activeCount != 0 {
		t.Fatalf("active handles = %d, want 0", activeCount)
	}
	if rel != n || rb != 0 {
		t.Fatalf("releases=%d rollbacks=%d want %d/0", rel, rb, n)
	}

	// Undelivered path against the real client: make SendTurn return a
	// bad_request classified error via the delivery classifier.
	agents.sendErr = &fakeRPCError{code: codeBadRequest}
	_, err = s.JustMeSend(ctx, validJustMeInput())
	if err == nil {
		t.Fatal("want send error")
	}
	mu.Lock()
	activeCount = len(active)
	rb = rollbacks
	mu.Unlock()
	if activeCount != 0 {
		t.Fatalf("active after rollback = %d", activeCount)
	}
	if rb != 1 {
		t.Fatalf("rollbacks = %d want 1", rb)
	}
}
