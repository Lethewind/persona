package cindy

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newPromptTestBridge(t *testing.T, srv *httptest.Server, onReq rpc.Handler, onEvent rpc.EventHandler) *cindyBridge {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	bridgePeer := rpc.New("c", clientConn)
	hubPeer := rpc.New("h", serverConn)
	hubPeer.OnRequest = onReq
	hubPeer.OnEvent = onEvent

	ctx, cancel := context.WithCancel(t.Context())
	done1 := make(chan struct{})
	done2 := make(chan struct{})
	go func() {
		defer close(done1)
		_ = bridgePeer.Serve(ctx, clientConn)
	}()
	go func() {
		defer close(done2)
		_ = hubPeer.Serve(ctx, serverConn)
	}()
	t.Cleanup(func() {
		cancel()
		_ = clientConn.Close()
		_ = serverConn.Close()
		<-done1
		<-done2
	})

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, clientConn, nil)
	b.peer = bridgePeer
	b.http = srv.Client()
	return b
}

func TestCindyPrunePromptsCancelsStaleRequestOnSameSession(t *testing.T) {
	var mu sync.Mutex
	pending := []cindyPendingInteraction{
		{RequestID: "req-1", Request: json.RawMessage(`{"kind":"permission","toolName":"Bash","toolInput":{"command":"ls"}}`)},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/list":
			_ = json.NewEncoder(w).Encode([]cindyDBRow{{ID: "s1", Title: "Demo", WorkingDir: "/repo", Status: "active"}})
		case "/api/runtime/sessions", "/api/project-aliases/list", "/api/providers":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/interactions/pending":
			mu.Lock()
			cur := append([]cindyPendingInteraction(nil), pending...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(cur)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	createdCh := make(chan string, 4)
	cancelledCh := make(chan string, 4)
	releaseCh := make(chan struct{})
	t.Cleanup(func() { close(releaseCh) })

	b := newPromptTestBridge(t, srv,
		func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if method == "interaction.create" {
				var p struct {
					Interaction proto.Interaction `json:"interaction"`
				}
				_ = json.Unmarshal(params, &p)
				createdCh <- p.Interaction.ID
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-releaseCh:
					return proto.Resolution{Dismiss: true}, nil
				}
			}
			return nil, nil
		},
		func(method string, params json.RawMessage) {
			if method == "interaction.cancel" {
				var p struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(params, &p)
				cancelledCh <- p.ID
			}
		},
	)

	if err := b.refresh(t.Context()); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	var id1 string
	select {
	case id1 = <-createdCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first interaction.create")
	}

	// req-1 is resolved in Cindy while req-2 is now pending on the SAME session s1.
	mu.Lock()
	pending = []cindyPendingInteraction{
		{RequestID: "req-2", Request: json.RawMessage(`{"kind":"permission","toolName":"Read","toolInput":{"file_path":"a.go"}}`)},
	}
	mu.Unlock()

	if err := b.refresh(t.Context()); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	select {
	case <-createdCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second interaction.create")
	}

	b.mu.Lock()
	_, staleStillPresent := b.asks["s1/req-1"]
	_, freshPresent := b.asks["s1/req-2"]
	b.mu.Unlock()
	if staleStillPresent {
		t.Fatal("b.asks still retains resolved s1/req-1 while s1/req-2 is pending")
	}
	if !freshPresent {
		t.Fatal("b.asks missing live s1/req-2")
	}

	select {
	case gotCancel := <-cancelledCh:
		if gotCancel != id1 {
			t.Fatalf("cancelled id = %q, want %q", gotCancel, id1)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for interaction.cancel of stale prompt %q", id1)
	}
}

func TestCindyRefreshPreservesPromptsOnTransientPendingError(t *testing.T) {
	var failPending atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/list":
			_ = json.NewEncoder(w).Encode([]cindyDBRow{{ID: "s1", Title: "Demo", WorkingDir: "/repo", Status: "active"}})
		case "/api/runtime/sessions", "/api/project-aliases/list", "/api/providers":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/interactions/pending":
			if failPending.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"temporary"}`))
				return
			}
			_ = json.NewEncoder(w).Encode([]cindyPendingInteraction{
				{RequestID: "req-1", Request: json.RawMessage(`{"kind":"permission","toolName":"Bash","toolInput":{"command":"ls"}}`)},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	createdCh := make(chan string, 2)
	releaseCh := make(chan struct{})
	t.Cleanup(func() { close(releaseCh) })

	b := newPromptTestBridge(t, srv,
		func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if method == "interaction.create" {
				var p struct {
					Interaction proto.Interaction `json:"interaction"`
				}
				_ = json.Unmarshal(params, &p)
				createdCh <- p.Interaction.ID
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-releaseCh:
					return proto.Resolution{Dismiss: true}, nil
				}
			}
			return nil, nil
		},
		nil,
	)

	if err := b.refresh(t.Context()); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	select {
	case <-createdCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for interaction.create")
	}

	failPending.Store(true)
	if err := b.refresh(t.Context()); err != nil {
		t.Fatalf("transient-error refresh: %v", err)
	}

	b.mu.Lock()
	_, kept := b.asks["s1/req-1"]
	b.mu.Unlock()
	if !kept {
		t.Fatal("transient /api/interactions/pending failure prematurely pruned active ask s1/req-1")
	}
}

func TestCindyAskInteractionRetriesAfterRespondFailure(t *testing.T) {
	oldRetry := AskRetry
	AskRetry = 0
	t.Cleanup(func() { AskRetry = oldRetry })

	var createAttempts atomic.Int32
	var respondAttempts atomic.Int32
	var bodyMu sync.Mutex
	var respondPayloads []map[string]any
	respondOKCh := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/list":
			_ = json.NewEncoder(w).Encode([]cindyDBRow{{ID: "s1", Title: "Demo", WorkingDir: "/repo", Status: "active"}})
		case "/api/runtime/sessions", "/api/project-aliases/list", "/api/providers":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/interactions/pending":
			_ = json.NewEncoder(w).Encode([]cindyPendingInteraction{
				{RequestID: "req-retry", Request: json.RawMessage(`{"kind":"permission","toolName":"Bash","toolInput":{"command":"pwd"}}`)},
			})
		case "/api/interactions/respond":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			bodyMu.Lock()
			respondPayloads = append(respondPayloads, body)
			bodyMu.Unlock()
			if respondAttempts.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"transient"}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			select {
			case respondOKCh <- struct{}{}:
			default:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := newPromptTestBridge(t, srv,
		func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if method == "interaction.create" {
				createAttempts.Add(1)
				yes := true
				return proto.Resolution{Allow: &yes, Always: true}, nil
			}
			return nil, nil
		},
		nil,
	)

	if err := b.refresh(t.Context()); err != nil {
		t.Fatalf("first refresh: %v", err)
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	retryScheduled := false
	for time.Now().Before(deadline) {
		b.mu.Lock()
		a := b.asks["s1/req-retry"]
		retryScheduled = a != nil && !a.retryAt.IsZero()
		b.mu.Unlock()
		if retryScheduled {
			break
		}
		runtime.Gosched()
	}
	if !retryScheduled {
		t.Fatalf("failed /api/interactions/respond did not schedule retryAt (attempts=%d)", respondAttempts.Load())
	}

	if err := b.refresh(t.Context()); err != nil {
		t.Fatalf("retry refresh: %v", err)
	}
	select {
	case <-respondOKCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for retried /api/interactions/respond (attempts=%d)", respondAttempts.Load())
	}
	if got := createAttempts.Load(); got != 1 {
		t.Fatalf("interaction.create called %d times, want 1 (retry must reuse cached decision)", got)
	}
	bodyMu.Lock()
	defer bodyMu.Unlock()
	if len(respondPayloads) != 2 {
		t.Fatalf("respond payloads = %d, want 2", len(respondPayloads))
	}
	for i, payload := range respondPayloads {
		dec, _ := payload["decision"].(map[string]any)
		if payload["requestId"] != "req-retry" || dec["behavior"] != "allow" || dec["always"] != true {
			t.Fatalf("respond payload[%d] = %+v, want requestId=req-retry allow always=true", i, payload)
		}
	}
}
