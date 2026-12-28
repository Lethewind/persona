package lark

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCompanionRoutesRejectMultiValueAndMalformedRoleHeader(t *testing.T) {
	s := newTestService(t, newFakeHub())
	h := &routeHost{routes: map[string]http.HandlerFunc{}}
	if err := NewModule(func(context.Context) *Layer { return s.layer }).Register(h); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for pattern, fn := range h.routes {
		mux.HandleFunc(pattern, fn)
	}

	send := func(method, path, body string, roles []string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		for _, v := range roles {
			req.Header.Add(assistantwire.RoleHeader, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	routes := []struct {
		name      string
		method    string
		path      string
		body      string
		allowCode int
	}{
		{"companions", http.MethodPut, "/api/v1/assistant/feishu/companions", `{"bots":[{"kind":"robot","name":"X","app_id":"cli_bad"}]}`, http.StatusBadRequest},
		{"companion_list", http.MethodGet, "/api/v1/assistant/feishu/companions", "", http.StatusOK},
		{"notices", http.MethodGet, "/api/v1/assistant/feishu/notices?wait=0", "", http.StatusOK},
		{"notices_action", http.MethodPost, "/api/v1/assistant/feishu/notices/action", `{invalid`, http.StatusBadRequest},
		{"workbench", http.MethodPost, "/api/v1/assistant/feishu/workbench", "", http.StatusConflict},
	}

	rejectedHeaders := []struct {
		name  string
		roles []string
	}{
		{"empty_then_answer", []string{"", "answer"}},
		{"empty_then_readonly", []string{"", "readonly"}},
		{"full_then_answer", []string{"full", "answer"}},
		{"full_then_readonly", []string{"full", "readonly"}},
		{"answer_then_full", []string{"answer", "full"}},
		{"readonly_then_full", []string{"readonly", "full"}},
		{"duplicate_full", []string{"full", "full"}},
		{"duplicate_empty", []string{"", ""}},
		{"single_empty", []string{""}},
		{"single_whitespace", []string{"   "}},
		{"comma_joined", []string{"full, readonly"}},
		{"uppercase_full", []string{"FULL"}},
		{"mixed_case_full", []string{"Full"}},
		{"restricted_answer", []string{"answer"}},
		{"restricted_readonly", []string{"readonly"}},
		{"restricted_extension", []string{"extension"}},
	}

	for _, rt := range routes {
		for _, tc := range rejectedHeaders {
			t.Run(rt.name+"/reject/"+tc.name, func(t *testing.T) {
				rec := send(rt.method, rt.path, rt.body, tc.roles)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("%s %s roles=%q: status=%d body=%s, want 403", rt.method, rt.path, tc.roles, rec.Code, rec.Body.String())
				}
			})
		}
	}

	for _, tc := range []struct {
		name  string
		roles []string
	}{
		{"missing", nil},
		{"full", []string{"full"}},
		{"trimmed_full", []string{" full\t"}},
	} {
		t.Run("role/"+tc.name, func(t *testing.T) {
			for _, rt := range routes {
				rec := send(rt.method, rt.path, rt.body, tc.roles)
				want := rt.allowCode
				if rt.name == "companion_list" && tc.name != "full" {
					want = http.StatusForbidden
				}
				if rec.Code != want {
					t.Fatalf("%s %s roles=%q: status=%d body=%s, want %d", rt.method, rt.path, tc.roles, rec.Code, rec.Body.String(), want)
				}
			}
		})
	}
}
