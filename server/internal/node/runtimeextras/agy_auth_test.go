package runtimeextras

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

func TestNormalizeAgyOrchestratorRefusal(t *testing.T) {
	for _, code := range []string{proto.CodeOrchestratorOverrideUnsupported, "invalid_orchestrator_model"} {
		legacy := &rpc.Error{Code: code, Message: "role unavailable"}
		var receipts sessionexec.Deliveries
		err := receipts.Once("follow-up", func() error {
			return NormalizeAgyPreExecError(true, legacy, "agy")
		})
		var refusal *rpc.Error
		if !errors.As(err, &refusal) || refusal.Code != code || !sessionexec.ConfirmedNotDelivered(err) {
			t.Fatalf("receipt changed %s into an uncertain send: %+v", code, err)
		}
		if prior, _ := receipts.Completed("follow-up"); prior != nil {
			t.Fatalf("cached a refused send for %s", code)
		}
		if NormalizeAgyPreExecError(false, legacy, "other") != legacy {
			t.Fatal("changed a non-Antigravity refusal")
		}
		for _, raw := range []string{`{"delivered":"unknown"}`, `{"delivered":"yes"}`} {
			e := &rpc.Error{Code: code, Data: json.RawMessage(raw)}
			if NormalizeAgyPreExecError(true, e, "agy") != e {
				t.Fatalf("downgraded evidence of possible delivery for %s: %s", code, raw)
			}
		}
	}
}

func TestNormalizeAgyAuthError(t *testing.T) {
	t.Run("normalizes coded, legacy auth_required, and uncoded ACP auth refusals while stripping raw data", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			err      error
			launcher string
			wantLn   string
		}{
			{
				name:     "new companion agy_not_logged_in",
				err:      &rpc.Error{Code: proto.CodeAgyNotLoggedIn, Message: "Authentication required", Data: json.RawMessage(`{"delivered":"none","retryable":false,"private":"drop-me"}`)},
				launcher: "agy@work",
				wantLn:   "agy@work",
			},
			{
				name:     "older companion auth_required",
				err:      &rpc.Error{Code: "auth_required", Message: "Native Antigravity authentication refresh failed.", Data: json.RawMessage(`{"secret":"tok"}`)},
				launcher: "agy",
				wantLn:   "agy",
			},
			{
				name:     "older companion uncoded ACP -32000 Authentication required",
				err:      &rpc.Error{Code: "", Message: "Authentication required", Data: json.RawMessage(`{"private":"sensitive-payload"}`)},
				launcher: "agy@personal",
				wantLn:   "agy@personal",
			},
			{
				name:     "unsafe launcher path is dropped rather than leaked",
				err:      &rpc.Error{Code: "", Message: "Authentication required"},
				launcher: "/home/alice/.gemini/antigravity-cli",
				wantLn:   "",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := NormalizeAgyPreExecError(true, tc.err, tc.launcher)
				var re *rpc.Error
				if !errors.As(got, &re) {
					t.Fatalf("got %T, want *rpc.Error", got)
				}
				if re.Code != proto.CodeAgyNotLoggedIn {
					t.Fatalf("code = %q, want %q", re.Code, proto.CodeAgyNotLoggedIn)
				}
				var data map[string]any
				if err := json.Unmarshal(re.Data, &data); err != nil {
					t.Fatalf("unmarshal data: %v", err)
				}
				if data["delivered"] != "none" || data["retryable"] != false {
					t.Fatalf("data = %v, want delivered=none retryable=false", data)
				}
				if tc.wantLn != "" {
					if data["launcher"] != tc.wantLn || !strings.Contains(re.Message, tc.wantLn) {
						t.Fatalf("launcher metadata = %v msg=%q, want %q", data["launcher"], re.Message, tc.wantLn)
					}
				} else if _, has := data["launcher"]; has {
					t.Fatalf("unsafe launcher leaked into data: %v", data)
				}
				raw := string(re.Data) + " " + re.Message
				for _, forbidden := range []string{"drop-me", "sensitive-payload", "tok", "/home/alice"} {
					if strings.Contains(raw, forbidden) {
						t.Fatalf("sanitized error leaked %q: %s", forbidden, raw)
					}
				}
			})
		}
	})

	t.Run("preserves non-agy, transport, unrelated, and uncertain-delivery errors", func(t *testing.T) {
		uncertain := &rpc.Error{Code: "auth_required", Message: "Authentication required", Data: json.RawMessage(`{"delivered":"unknown"}`)}
		if got := NormalizeAgyPreExecError(true, uncertain, "agy"); got != uncertain {
			t.Fatalf("uncertain delivery must never be downgraded: got %v", got)
		}
		nonAgy := &rpc.Error{Code: "", Message: "Authentication required"}
		if got := NormalizeAgyPreExecError(false, nonAgy, "claude"); got != nonAgy {
			t.Fatalf("non-agy error must stay untouched: got %v", got)
		}
		if got := NormalizeAgyPreExecError(true, io.EOF, "agy"); !errors.Is(got, io.EOF) {
			t.Fatalf("transport error must stay untouched: got %v", got)
		}
		if got := NormalizeAgyPreExecError(true, context.DeadlineExceeded, "agy"); !errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("deadline error must stay untouched: got %v", got)
		}
		unrelated := &rpc.Error{Code: "", Message: "Unknown model ID: synthetic"}
		if got := NormalizeAgyPreExecError(true, unrelated, "agy"); got != unrelated {
			t.Fatalf("unrelated error must stay untouched: got %v", got)
		}
	})

	t.Run("PickLauncher and BackendStartGrace", func(t *testing.T) {
		if got := PickLauncher("agy@work", true); got != "agy@work" {
			t.Fatalf("PickLauncher known = %q, want agy@work", got)
		}
		if got := PickLauncher("claude", false); got != "agy" {
			t.Fatalf("PickLauncher unknown = %q, want agy", got)
		}
		if got := BackendStartGrace(true); got != 2*time.Second {
			t.Fatalf("BackendStartGrace(true) = %v, want 2s", got)
		}
		if got := BackendStartGrace(false); got != 0 {
			t.Fatalf("BackendStartGrace(false) = %v, want 0", got)
		}
	})
}
