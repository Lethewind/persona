package extmgr

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

var modelCatalogReadRoutes = map[string]bool{
	"GET /api/v1/model-config/catalog":               true,
	"GET /api/v1/model-config/providers/{id}/models": true,
}

func modelConfigurationRoute(pattern string) bool {
	_, path, _ := strings.Cut(pattern, " ")
	return strings.HasPrefix(path, "/api/v1/model-config") || strings.HasPrefix(path, "/api/v1/model-profiles")
}

func concreteModelRoutePath(pattern string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	path = strings.NewReplacer("{id}", "assistant", "{name}", "gw", "{direction}", "lead").Replace(path)
	return method, path
}

// The named scope opens exactly two manager routes. Every other current and future route, including every model,
// profile and launcher write, must remain closed to it by default.
func TestModelCatalogReadScopeRoutes(t *testing.T) {
	token := extToken{extension: "notes", scopes: []string{extwire.ScopeModelsCatalogRead}}
	checked, opened := 0, 0
	for _, pattern := range assistantwire.Routes {
		checked++
		_, path := concreteModelRoutePath(pattern)
		ok, scope := token.opens(pattern, path)
		if modelCatalogReadRoutes[pattern] {
			opened++
			if !ok || scope != extwire.ScopeModelsCatalogRead {
				t.Errorf("%s did not open with models.catalog.read: ok=%v scope=%q", pattern, ok, scope)
			}
			continue
		}
		if ok {
			t.Errorf("%s opened for models.catalog.read with required scope %q", pattern, scope)
		}
	}
	if checked < 50 || opened != len(modelCatalogReadRoutes) {
		t.Fatalf("route matrix is incomplete: checked=%d opened=%d", checked, opened)
	}
	if extension.InEveryScope(extwire.ScopeModelsCatalogRead) {
		t.Fatal("models.catalog.read must stay out of the legacy every-scope grant")
	}
}

// Exercise the real pext token gate over HTTP for the full role/scope matrix. Safe handlers stand in for the manager;
// assistant/models tests pin the real business projections. A permission mistake reaches a handler and fails the test
// without changing model configuration.
func TestModelCatalogReadScopedTokenHTTP(t *testing.T) {
	h := newTestManager(t)
	mux := h.routes()
	checked := 0
	for _, pattern := range assistantwire.Routes {
		if !modelConfigurationRoute(pattern) {
			continue
		}
		checked++
		h.apiMux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			role := r.Header.Get(extwire.HeaderRole)
			if role != roleExtension && role != roleFull {
				t.Errorf("manager received role %q", role)
			}
			if role == roleExtension && r.Header.Get(extwire.HeaderExtension) == "" {
				t.Error("manager did not receive the extension identity")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		})
	}
	granted := h.extTokens.issue("catalog", "catalog", []string{extwire.ScopeModelsCatalogRead})
	empty := h.extTokens.issue("empty", "empty", nil)
	wrong := h.extTokens.issue("wrong", "wrong", []string{extwire.ScopeLaunchersRead})
	legacy := h.extTokens.issueAll("legacy", "legacy")
	if !strings.HasPrefix(granted, extTokenPrefix) {
		t.Fatal("test token is not an extension token")
	}
	tokens := []struct {
		name  string
		token string
		full  bool
		scope bool
	}{
		{"full credentials", h.cfg.Token, true, false},
		{"catalog scope", granted, false, true},
		{"empty scope", empty, false, false},
		{"wrong scope", wrong, false, false},
		{"legacy every scope", legacy, false, false},
	}
	for _, pattern := range assistantwire.Routes {
		if !modelConfigurationRoute(pattern) {
			continue
		}
		method, path := concreteModelRoutePath(pattern)
		for _, tc := range tokens {
			code, out := call(t, mux, method, path, tc.token, `{}`)
			allowed := tc.full || tc.scope && modelCatalogReadRoutes[pattern]
			if allowed {
				if code != http.StatusOK {
					t.Errorf("%s %s %s: %d %v, want 200", tc.name, method, path, code, out)
				}
				continue
			}
			if code != http.StatusForbidden || out["code"] != "permission_denied" {
				t.Errorf("%s %s %s: %d %v, want 403 permission_denied", tc.name, method, path, code, out)
			}
			if modelCatalogReadRoutes[pattern] && out["scope"] != extwire.ScopeModelsCatalogRead {
				t.Errorf("%s %s %s did not name the missing scope: %v", tc.name, method, path, out)
			}
		}
	}
	if checked < 20 {
		t.Fatalf("HTTP route matrix is unexpectedly small: %d", checked)
	}
}
