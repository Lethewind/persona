package sessionport

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestFromEnvFailsClosed(t *testing.T) {
	t.Setenv(EnvSocket, "")
	t.Setenv(EnvToken, "")
	if _, err := FromEnv(); !errors.Is(err, ErrConfigMissing) {
		t.Fatalf("empty env err = %v, want ErrConfigMissing", err)
	}
	t.Setenv(EnvSocket, "/tmp/session.sock")
	if _, err := FromEnv(); !errors.Is(err, ErrConfigMissing) {
		t.Fatalf("missing token err = %v, want ErrConfigMissing", err)
	}
	t.Setenv(EnvSocket, "")
	t.Setenv(EnvToken, "token")
	if _, err := FromEnv(); !errors.Is(err, ErrConfigMissing) {
		t.Fatalf("missing socket err = %v, want ErrConfigMissing", err)
	}
	if _, err := NewClient("", "token"); !errors.Is(err, ErrConfigMissing) {
		t.Fatalf("NewClient empty socket err = %v", err)
	}
	if _, err := NewClient("/tmp/session.sock", ""); !errors.Is(err, ErrConfigMissing) {
		t.Fatalf("NewClient empty token err = %v", err)
	}
}

type sessionProtocolServer struct {
	t         *testing.T
	token     string
	path      string
	ln        net.Listener
	srv       *http.Server
	mu        sync.Mutex
	seen      map[string]int
	rollbacks int
	releases  int
}

func newSessionProtocolServer(t *testing.T, token string, handler http.HandlerFunc) *sessionProtocolServer {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	s := &sessionProtocolServer{t: t, token: token, path: path, ln: ln, seen: map[string]int{}}
	s.srv = &http.Server{Handler: handler}
	go func() { _ = s.srv.Serve(ln) }()
	t.Cleanup(func() { _ = s.srv.Close() })
	return s
}

func (s *sessionProtocolServer) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen[path]
}

func TestClientAllMethodsProtocol(t *testing.T) {
	const token = "run-token"
	sentAt := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	stoppedAt := sentAt.Add(time.Minute)
	ctx := context.Background()

	var s *sessionProtocolServer
	s = newSessionProtocolServer(t, token, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			writeSessionTestJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		var raw json.RawMessage
		if r.Body != nil {
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&raw); err != nil {
				t.Errorf("%s decode: %v", r.URL.Path, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		s.mu.Lock()
		s.seen[r.URL.Path]++
		s.mu.Unlock()

		switch r.URL.Path {
		case pathTurnSent:
			var req turnSentRequest
			decodeSessionTestBody(t, raw, &req)
			if req.Machine != "m" || req.Session != "s" || req.Domain != "rec" || req.Persona {
				t.Errorf("TurnSent request = %+v", req)
			}
			writeSessionTestJSON(w, http.StatusOK, turnSentResponse{At: sentAt})
		case pathTurnUnsent:
			var req turnUnsentRequest
			decodeSessionTestBody(t, raw, &req)
			if !req.At.Equal(sentAt) {
				t.Errorf("TurnUnsent at = %v", req.At)
			}
			writeSessionTestJSON(w, http.StatusOK, map[string]bool{"ok": true})
		case pathTurnStopped:
			var req turnStoppedRequest
			decodeSessionTestBody(t, raw, &req)
			if !req.StoppedAt.Equal(stoppedAt) || req.StoppedStatus != "done" || !req.Restarted {
				t.Errorf("TurnStopped request = %+v", req)
			}
			writeSessionTestJSON(w, http.StatusOK, stoppedResponse{Stopped: true})
		case pathTurnRunning:
			var req machineRequest
			decodeSessionTestBody(t, raw, &req)
			writeSessionTestJSON(w, http.StatusOK, runningResponse{Running: true})
		case pathTurnAgentRunning:
			var req agentRunningRequest
			decodeSessionTestBody(t, raw, &req)
			writeSessionTestJSON(w, http.StatusOK, runningResponse{Running: true})
		case pathJustMeMark:
			writeSessionTestJSON(w, http.StatusOK, justMeMarkResponse{MarkID: "mark-1"})
		case pathJustMeRollback, pathJustMeRelease:
			var req justMeRollbackRequest
			decodeSessionTestBody(t, raw, &req)
			if req.MarkID != "mark-1" {
				t.Errorf("%s mark = %q", r.URL.Path, req.MarkID)
			}
			s.mu.Lock()
			if r.URL.Path == pathJustMeRollback {
				s.rollbacks++
			} else {
				s.releases++
			}
			s.mu.Unlock()
			writeSessionTestJSON(w, http.StatusOK, map[string]bool{"ok": true})
		case pathGuestOf:
			writeSessionTestJSON(w, http.StatusOK, guestOfResponse{Tools: []string{"read"}, Guest: true})
		case pathRoomOf:
			writeSessionTestJSON(w, http.StatusOK, roomOfResponse{Room: "rec", Found: true})
		case pathGuestSetRoom:
			var req guestSetRoomRequest
			decodeSessionTestBody(t, raw, &req)
			if len(req.Tools) != 2 || req.Domain != "rec" {
				t.Errorf("GuestSetRoom request = %+v", req)
			}
			writeSessionTestJSON(w, http.StatusOK, map[string]bool{"ok": true})
		case pathGuestDrop:
			var req guestDropRequest
			decodeSessionTestBody(t, raw, &req)
			if req.ID != "room" {
				t.Errorf("GuestDrop id = %q", req.ID)
			}
			writeSessionTestJSON(w, http.StatusOK, map[string]bool{"ok": true})
		case pathIsRoom:
			writeSessionTestJSON(w, http.StatusOK, isRoomResponse{IsRoom: true})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	c, err := NewClient(s.path, token, WithCallTimeout(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	gotAt, err := c.SessionTurnSent(ctx, "m", "s", "rec", false)
	if err != nil || !gotAt.Equal(sentAt) {
		t.Fatalf("TurnSent = %v, %v", gotAt, err)
	}
	c.SessionTurnUnsent("m", "s", sentAt)
	if !c.SessionTurnStopped("m", "s", stoppedAt, "done", true) {
		t.Fatal("TurnStopped = false")
	}
	if running, err := c.SessionTurnRunning(ctx, "m", "s"); err != nil || !running {
		t.Fatalf("TurnRunning = %v, %v", running, err)
	}
	if running, err := c.SessionTurnAgentRunning(ctx, "m"); err != nil || !running {
		t.Fatalf("TurnAgentRunning = %v, %v", running, err)
	}
	rollback, release := c.SessionJustMeMarkLease("m", "just")
	rollback()
	release()
	rollback() // shared once: one HTTP rollback
	rollback, release = c.SessionJustMeMarkLease("m", "just")
	release()
	rollback()
	release() // shared once: one HTTP release
	if tools, guest, err := c.GuestOf(ctx, "m", "room"); err != nil || !guest || len(tools) != 1 || tools[0] != "read" {
		t.Fatalf("GuestOf = %v, %v, %v", tools, guest, err)
	}
	if room, found, err := c.RoomOf(ctx, "m", "room"); err != nil || !found || room != "rec" {
		t.Fatalf("RoomOf = %q, %v, %v", room, found, err)
	}
	if err := c.GuestSetRoom(ctx, "m", "room", "rec", "read", "write"); err != nil {
		t.Fatal(err)
	}
	if err := c.GuestDrop(ctx, "room"); err != nil {
		t.Fatal(err)
	}
	if !c.IsRoom("room") {
		t.Fatal("IsRoom = false")
	}

	paths := []string{
		pathTurnSent, pathTurnUnsent, pathTurnStopped, pathTurnRunning,
		pathTurnAgentRunning, pathJustMeMark, pathJustMeRollback, pathJustMeRelease, pathGuestOf,
		pathRoomOf, pathGuestSetRoom, pathGuestDrop, pathIsRoom,
	}
	for _, path := range paths {
		if s.count(path) == 0 {
			t.Errorf("path %s was not called", path)
		}
	}
	s.mu.Lock()
	rollbacks := s.rollbacks
	releases := s.releases
	s.mu.Unlock()
	if rollbacks != 1 {
		t.Fatalf("rollback requests = %d, want 1", rollbacks)
	}
	if releases != 1 {
		t.Fatalf("release requests = %d, want 1", releases)
	}
}

func TestClientJustMeLeaseMarkFailureIsNoop(t *testing.T) {
	const token = "run-token"
	var s *sessionProtocolServer
	s = newSessionProtocolServer(t, token, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		s.seen[r.URL.Path]++
		s.mu.Unlock()
		if r.URL.Path == pathJustMeMark {
			writeSessionTestJSON(w, http.StatusInternalServerError, map[string]string{"error": "session_backend"})
			return
		}
		t.Errorf("unexpected settle request %s", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	})
	c, err := NewClient(s.path, token)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	rollback, release := c.SessionJustMeMarkLease("m", "broken")
	rollback()
	release()
	rollback()
	if got := s.count(pathJustMeRollback); got != 0 {
		t.Fatalf("rollback calls after failed mark = %d", got)
	}
	if got := s.count(pathJustMeRelease); got != 0 {
		t.Fatalf("release calls after failed mark = %d", got)
	}
}

func TestClientErrorPassthrough(t *testing.T) {
	const token = "right"
	s := newSessionProtocolServer(t, token, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			writeSessionTestJSON(w, http.StatusUnauthorized, map[string]string{
				"error": "unauthorized", "message": "revoked",
			})
			return
		}
		var req turnSentRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Machine == "broken" {
			writeSessionTestJSON(w, http.StatusInternalServerError, map[string]string{
				"error": "session_backend", "message": "store unavailable",
			})
			return
		}
		writeSessionTestJSON(w, http.StatusOK, turnSentResponse{At: time.Now()})
	})
	ctx := context.Background()

	unauthorized, err := NewClient(s.path, "wrong")
	if err != nil {
		t.Fatal(err)
	}
	defer unauthorized.Close()
	_, err = unauthorized.SessionTurnRunning(ctx, "m", "s")
	var se *Error
	if !errors.As(err, &se) || !se.Unauthorized() || se.Status() != http.StatusUnauthorized || se.Code() != "unauthorized" {
		t.Fatalf("unauthorized err = %#v", err)
	}

	c, err := NewClient(s.path, token)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.SessionTurnSent(ctx, "broken", "s", "rec", true)
	if !errors.As(err, &se) || se.Status() != http.StatusInternalServerError ||
		se.Code() != "session_backend" || se.Error() == "" {
		t.Fatalf("backend err = %#v", err)
	}
}

func decodeSessionTestBody(t *testing.T, raw json.RawMessage, dst any) {
	t.Helper()
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Errorf("decode %T: %v", dst, err)
	}
}

func writeSessionTestJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
