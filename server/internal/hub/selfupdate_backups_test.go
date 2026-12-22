//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/update"
)

const browseBackupID = "snapshot-20261112000000000000-aaaaaaaaaaaa"

func TestDevelopmentBackupBrowseRoutes(t *testing.T) {
	for _, tc := range []struct {
		operation string
		path      string
		id        string
		metadata  string
	}{
		{"backup_scope", "/api/v1/hub/update/backup-scope", "", `"policy_version":1`},
		{"backup_entries", "/api/v1/hub/update/backups/" + browseBackupID + "/entries", browseBackupID,
			`"backup":{"id":"` + browseBackupID + `","version":"saved","build":42,"commit":"fixture","updated_at":"","created_at":"2026-11-12T00:00:00Z"}`},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			h := newTestHub(t)
			u := h.upd
			u.loaded, u.settings.Source = true, "web-dev"
			u.target = func() (string, error) { return filepath.Join(h.cfg.dir, "personad"), nil }
			h.cfg.DatabaseURL = "fixture-private-connection"
			const path = "data/Notes & Plans"
			u.devRun = func(_ context.Context, cfg *update.DevelopmentConfig, _, operation string, input map[string]any, result any, resume func(), report func(update.DevelopmentProgress)) error {
				if operation != tc.operation || input["path"] != path || input["runtime"] != h.cfg.dir ||
					resume != nil || report != nil || !cfg.Backup.Builtin {
					t.Fatal("route passed an unexpected inspection request")
				}
				if tc.id != "" && input["backup_id"] != tc.id {
					t.Fatal("route did not forward the selected snapshot ID")
				}
				if tc.id == "" && input["hub_database"] != h.cfg.DatabaseURL {
					t.Fatal("scope did not use the Hub's effective database")
				}
				return json.Unmarshal([]byte(`{"path":"data/Notes & Plans","parent":"data","breadcrumbs":[],`+
					`"entries":[{"name":"empty","path":"data/Notes & Plans/empty","kind":"dir","size":0,"file_count":0,`+
					`"category":"state","included":true,"hub_version_coupled":true,"purpose_key":"knowledge_base","purpose":"Knowledge base"}],`+
					`"debug":"fixture-private-connection",`+tc.metadata+`}`), result)
			}
			mux := http.NewServeMux()
			u.routes(mux)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path+"?path=data%2FNotes+%26+Plans&runtime=ignored", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			body := w.Body.String()
			for _, field := range []string{tc.metadata, `"path":"data/Notes \u0026 Plans"`, `"breadcrumbs":[]`,
				`"kind":"dir"`, `"size":0`, `"file_count":0`, `"has_children":false`, `"has_nested_exclusions":false`} {
				if !strings.Contains(body, field) {
					t.Errorf("response missing %s: %s", field, body)
				}
			}
			if strings.Contains(body, "fixture-private-connection") {
				t.Fatal("response exposes private helper data")
			}
		})
	}
}

func TestDevelopmentBackupBrowseRoutesRequireCredentialsAndAvailableConfig(t *testing.T) {
	h := newTestHub(t)
	u := h.upd
	u.loaded, u.settings.Source = true, "release"
	h.cfg.Token = "fixture-full-token"
	u.target = func() (string, error) { return filepath.Join(h.cfg.dir, "personad"), nil }
	mux := http.NewServeMux()
	u.routes(mux)
	handler := h.auth(mux)
	for _, path := range []string{"/api/v1/hub/update/backup-scope", "/api/v1/hub/update/backups/" + browseBackupID + "/entries"} {
		for _, p := range []principal{{Role: roleAnswer}, {Role: roleLink}} {
			if allowed(p, http.MethodGet, path) {
				t.Fatalf("%s can read %s", p.Role, path)
			}
		}
		for _, tc := range []struct {
			token string
			want  int
		}{{"", http.StatusUnauthorized}, {h.cfg.Token, http.StatusConflict}} {
			u.devRun = func(context.Context, *update.DevelopmentConfig, string, string, map[string]any, any, func(), func(update.DevelopmentProgress)) error {
				t.Fatal("unauthorized or unconfigured request reached the helper")
				return nil
			}
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.RemoteAddr = "127.0.0.1:1234"
			if tc.token != "" {
				r.Header = http.Header{"Authorization": {"Bearer " + tc.token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Errorf("%s: status %d, want %d: %s", path, w.Code, tc.want, w.Body.String())
			}
		}
	}
	for _, pattern := range []string{"GET /api/v1/hub/update/backup-scope", "GET /api/v1/hub/update/backups/{id}/entries"} {
		if scope, ok := extwire.RouteScopes[pattern]; ok {
			t.Errorf("%s is open to extension credentials with %s", pattern, scope)
		}
	}

	u.settings.Source = "web-dev"
	h.cfg.Update.Development = &update.DevelopmentConfig{
		Backup: update.DevelopmentBackupConfig{Quiesce: []string{"pause"}},
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update/backup-scope", nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("incomplete writer configuration: %d: %s", w.Code, w.Body.String())
	}

	h.cfg.Update.Development = nil
	for _, query := range []string{"?path=%00%ZZ", "?path=data&path=uploads"} {
		w = httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update/backup-scope"+query, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("ambiguous or malformed query: %d: %s", w.Code, w.Body.String())
		}
	}
	u.devRun = func(context.Context, *update.DevelopmentConfig, string, string, map[string]any, any, func(), func(update.DevelopmentProgress)) error {
		return errors.New("fixture-private-connection")
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update/backups/"+browseBackupID+"/entries", nil))
	if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "fixture-private-connection") {
		t.Fatalf("unsafe helper failure response: %d: %s", w.Code, w.Body.String())
	}
}
