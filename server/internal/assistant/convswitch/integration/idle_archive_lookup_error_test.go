package integration_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func newIdleLookupErrorService(t *testing.T, st *failingLogicalStore) *assistant.Service {
	t.Helper()
	devs := &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{"box": []proto.Session{}}}
	return assistant.New(assistant.Options{
		ID: "assistant", Hub: &lookupTestHub{}, Devices: devs,
		Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
	})
}

func idleHTTPRequestBounded(t *testing.T, svc *assistant.Service, method, path, body string) (int, string) {
	t.Helper()
	type result struct {
		code int
		body string
	}
	done := make(chan result, 1)
	go func() {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(assistantwire.RoleHeader, "full")
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		done <- result{rec.Code, rec.Body.String()}
	}()
	select {
	case got := <-done:
		return got.code, got.body
	case <-time.After(8 * time.Second):
		t.Fatalf("idle archive request %s %s blocked (possible audit mutex leak)", method, path)
		return 0, ""
	}
}

func TestIdleArchiveEvaluateReturnsStorageUnavailableOnIndexError(t *testing.T) {
	st := &failingLogicalStore{handoffTestStore: newHandoffTestStore()}
	svc := newIdleLookupErrorService(t, st)
	dbErr := errors.New("conversation index unavailable")
	st.failErr.Store(&dbErr)

	code, body := idleHTTPRequestBounded(t, svc, http.MethodPost, "/api/v1/sessions/box/missing/archive-idle", `{"idle_minutes":1}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "storage_unavailable") {
		t.Fatalf("idle archive evaluate during index failure = %d %s, want 503 storage_unavailable", code, body)
	}

	var nilErr error
	st.failErr.Store(&nilErr)
	code, _ = idleHTTPRequestBounded(t, svc, http.MethodPost, "/api/v1/sessions/box/missing/archive-idle", `{"idle_minutes":1}`)
	if code != http.StatusNotFound {
		t.Fatalf("genuinely absent session after index recovery = %d, want 404", code)
	}
}

func TestIdleArchiveAuditRecoveryErrorUnlocksAndCanBeRetried(t *testing.T) {
	st := &failingLogicalStore{handoffTestStore: newHandoffTestStore()}
	orphan := assistantwire.IdleArchiveAuditEntry{
		ID: "ia_orphan", MachineID: "box", SessionID: "s1", Outcome: "close_attempted",
	}
	if err := st.PutSetting(t.Context(), "sessions.idle_archive_audit", []assistantwire.IdleArchiveAuditEntry{orphan}); err != nil {
		t.Fatal(err)
	}
	svc := newIdleLookupErrorService(t, st)
	dbErr := errors.New("settings table lock timeout")
	st.failErr.Store(&dbErr)

	for attempt := 1; attempt <= 2; attempt++ {
		code, body := idleHTTPRequestBounded(t, svc, http.MethodGet, "/api/v1/sessions/archive-idle/audit", "")
		if code != http.StatusServiceUnavailable {
			t.Fatalf("audit recovery attempt %d = %d %s, want 503", attempt, code, body)
		}
	}
}
