package cindy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCindyResumePropagatesCreateError(t *testing.T) {
	enqueueCalled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/create":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"db locked"}`))
		case "/api/input/enqueue":
			enqueueCalled = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()

	params, _ := json.Marshal(map[string]any{
		"cwd":    "/repo",
		"resume": "sess-1",
		"prompt": "continue task",
	})
	if _, err := b.request(t.Context(), "session.start", params); err == nil {
		t.Fatal("expected error when /api/sessions/create fails on resume, got nil")
	}
	if enqueueCalled {
		t.Fatal("must not call /api/input/enqueue after /api/sessions/create fails")
	}
	b.mu.Lock()
	gotID := b.cindyOf["sess-1"]
	b.mu.Unlock()
	if gotID != "" {
		t.Fatalf("b.cindyOf[sess-1] = %q, want empty after failed create", gotID)
	}
}

func TestCindyResumePropagatesUpdateError(t *testing.T) {
	enqueueCalled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/update":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"session gone"}`))
		case "/api/input/enqueue":
			enqueueCalled = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()
	b.cindyOf["sess-1"] = "cindy-row-1"
	b.rowByID["cindy-row-1"] = cindyDBRow{ID: "cindy-row-1", WorkingDir: "/repo", Title: "Existing"}

	params, _ := json.Marshal(map[string]any{
		"cwd":    "/repo",
		"resume": "sess-1",
		"prompt": "continue task",
	})
	if _, err := b.request(t.Context(), "session.start", params); err == nil {
		t.Fatal("expected error when /api/sessions/update fails on resume, got nil")
	}
	if enqueueCalled {
		t.Fatal("must not call /api/input/enqueue after /api/sessions/update fails")
	}
}

func TestCindyResumePropagatesEnqueueError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/update":
			_ = json.NewEncoder(w).Encode(cindyDBRow{ID: "cindy-row-1", WorkingDir: "/repo", Title: "Existing"})
		case "/api/input/enqueue":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"queue unavailable"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()
	b.cindyOf["sess-1"] = "cindy-row-1"
	b.rowByID["cindy-row-1"] = cindyDBRow{ID: "cindy-row-1", WorkingDir: "/repo", Title: "Existing"}

	params, _ := json.Marshal(map[string]any{
		"cwd":    "/repo",
		"resume": "sess-1",
		"prompt": "must not be silently dropped",
	})
	if _, err := b.request(t.Context(), "session.start", params); err == nil {
		t.Fatal("expected error when /api/input/enqueue fails on resume, got nil")
	}
}

func TestCindyResumeAdoptsCreatedSessionID(t *testing.T) {
	var enqueuedSessionID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/create":
			_ = json.NewEncoder(w).Encode(cindyDBRow{
				ID:         "cindy-assigned-42",
				WorkingDir: "/repo",
				Title:      "Resumed",
			})
		case "/api/input/enqueue":
			var body struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			enqueuedSessionID = body.SessionID
			_ = json.NewEncoder(w).Encode(map[string]any{"turnInProgress": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()

	params, _ := json.Marshal(map[string]any{
		"cwd":    "/repo",
		"resume": "sdk-session-1",
		"prompt": "hello again",
	})
	if _, err := b.request(t.Context(), "session.start", params); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if enqueuedSessionID != "cindy-assigned-42" {
		t.Fatalf("enqueued sessionId = %q, want cindy-assigned-42", enqueuedSessionID)
	}
	b.mu.Lock()
	gotID := b.cindyOf["sdk-session-1"]
	gotRow := b.rowByID["cindy-assigned-42"]
	b.mu.Unlock()
	if gotID != "cindy-assigned-42" {
		t.Fatalf("b.cindyOf[sdk-session-1] = %q, want cindy-assigned-42", gotID)
	}
	if gotRow.ID != "cindy-assigned-42" {
		t.Fatalf("b.rowByID[cindy-assigned-42].ID = %q, want cindy-assigned-42", gotRow.ID)
	}
}
