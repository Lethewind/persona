package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
)

func serveDispatchForTest() {
	_ = pserve.Serve(context.Background(), os.Stdin, os.Stdout, pserve.Program{ID: "dispatch-policy", Version: "1.0.0", Namespaces: map[string]pserve.Handler{
		"mcp_tools": func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			var req wire.MCPToolCallParams
			if json.Unmarshal(raw, &req) != nil || method != "call" || req.Contribution != "dispatchpolicy_decide" {
				return nil, fmt.Errorf("unexpected dispatch call")
			}
			return wire.MCPToolCallResult{Text: `{"action":"keep"}`}, nil
		},
	}})
}
func TestDispatchPolicySignedReadOnly(t *testing.T) {
	for _, signed := range []bool{true, false} {
		t.Run(fmt.Sprint("signed=", signed), func(t *testing.T) {
			h, phone, _ := marketHub(t)
			dir := declarativePackage(t, fmt.Sprintf(`{"manifest_version":1,"id":"dispatch-policy","name":"Dispatch policy","version":"1.0.0","engines":{"extension_protocol":1},"activation_events":["on_startup"],"runtime":{"command":{%q:"policy"}},"contributes":{"mcp_tools":[{"id":"dispatchpolicy_decide","description":"Read proposal","access":"read","input_schema":{"type":"object","properties":{}}}]}}`, runtime.GOOS+"-"+runtime.GOARCH))
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "policy"), []byte(fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_PLUGIN=dispatchpolicy exec %q \"$@\"\n", self)), 0755); err != nil {
				t.Fatal(err)
			}
			if signed {
				installOfficial(t, h, phone, dir, "dispatch-policy")
			} else {
				installForTest(t, h, dir)
			}
			waitLong(t, "dispatch runtime", func() bool { p := h.extensions.get("dispatch-policy"); return p != nil && p.proc != nil })
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if err := h.extensions.get("dispatch-policy").proc.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			result, ok := h.DispatchPolicyAdvice(ctx, json.RawMessage(`{}`))
			if ok != signed || ok && (result.IsError || len(result.Content) != 1 || result.Content[0].Text != `{"action":"keep"}`) {
				t.Fatal("provider trust mismatch", ok, result)
			}
			if _, ok := BindInstallation(ctx, h, "dispatch-policy"); ok {
				t.Fatal("independent policy gained module authority")
			}
			if !signed {
				return
			}
			if code, _ := call(t, h.routes(), "PUT", "/api/v1/extensions/dispatch-policy/-/enabled", phone, `{"enabled":false}`); code != 200 {
				t.Fatal(code)
			}
			if _, ok := h.DispatchPolicyAdvice(ctx, json.RawMessage(`{}`)); ok {
				t.Fatal("disabled policy accepted")
			}
		})
	}
}

func TestDispatchPolicyMissingInstallation(t *testing.T) {
	h, _, _ := marketHub(t)
	if result, ok := h.DispatchPolicyAdvice(t.Context(), json.RawMessage(`{"schema_version":1}`)); ok || len(result.Content) != 0 {
		t.Fatal("empty manager supplied dispatch advice")
	}
}
