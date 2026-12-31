package artifactapp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
)

// The limit is 500 characters, whatever their size in UTF-8.
func TestAdminReasonIsLimitedInCharacters(t *testing.T) {
	const art = "/api/v1/admin/artifacts/art_1"
	endpoints := []struct {
		method, path string
		accepted     int    // the status once the reason passed: there is no store here to act on
		refused      string // the error code of a reason that is too long
	}{
		{http.MethodPut, "/api/v1/admin/artifacts/pause", http.StatusOK, "invalid_request"},
		{http.MethodPost, art + "/revoke", http.StatusServiceUnavailable, "reason_required"},
		{http.MethodPost, art + "/permanent-delete", http.StatusServiceUnavailable, "reason_required"},
	}
	for _, char := range []string{"a", "违", "😀"} { // i18n-ignore: one, three and four bytes
		for _, ep := range endpoints {
			for _, n := range []int{500, 501} {
				reason := strings.Repeat(char, n)
				status, errCode, stored := postAdminReason(t, ep.method, ep.path, reason)
				if n == 500 {
					if status != ep.accepted {
						t.Errorf("%s with %d of %q: %d %s, want it accepted", ep.path, n, char, status, errCode)
					} else if status == http.StatusOK && stored != reason {
						t.Errorf("%s with %d of %q: stored %d characters", ep.path, n, char, utf8.RuneCountInString(stored))
					}
					continue
				}
				if status != http.StatusBadRequest || errCode != ep.refused || stored != "" {
					t.Errorf("%s with %d of %q: %d %s, want 400 %s", ep.path, n, char, status, errCode, ep.refused)
				}
			}
		}
	}
}

// postAdminReason sends reason to an administrator route: the status, the error code and the pause reason stored.
func postAdminReason(t *testing.T, method, path, reason string) (status int, errCode, stored string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"paused": true, "expected_revision": 1, "reason": reason})
	if err != nil {
		t.Fatal(err)
	}
	reasonRequired := func(w http.ResponseWriter, _ *http.Request) {
		errCode = "reason_required"
		w.WriteHeader(http.StatusBadRequest)
	}
	mux := http.NewServeMux()
	RegisterAdminRoutes(mux, AdminDeps{
		MemberRefuses: func(http.ResponseWriter) bool { return false },
		AdminSession:  func(http.ResponseWriter, *http.Request) (*db.AdminSession, bool) { return &db.AdminSession{}, true },
		Err: func(w http.ResponseWriter, _ *http.Request, status int, code, _ string) {
			errCode = code
			w.WriteHeader(status)
		},
		ReasonRequired:       reasonRequired,
		DeleteReasonRequired: reasonRequired,
		ArtifactStore:        func() (*db.DB, bool) { return nil, false },
		StorePause:           func(_ context.Context, st pauseSetting) error { stored = st.Reason; return nil },
		SetPaused:            func(bool) {},
	})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(string(body))))
	return w.Code, errCode, stored
}
