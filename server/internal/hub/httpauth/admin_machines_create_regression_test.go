package httpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ma-review follow-ups to PR #35756 (Follows #35756, Refs #34788): the create-machine handler must keep the
// pre-migration observable behavior for the SSH-generated id, malformed nested config and explicit null config.

func newCreateMachineAdmin(md MachineDeps) *Admin {
	if md.RequestLang == nil {
		md.RequestLang = func(*http.Request) i18n.Lang { return "" }
	}
	if md.PendingRestart == nil {
		md.PendingRestart = func(i18n.Lang) RestartView { return RestartView{} }
	}
	return &Admin{d: Deps{Machines: md}}
}

// machineListBackedDeps provides the read seams a successful create response needs, projecting one live machine.
func machineListBackedDeps(id, kind string) MachineDeps {
	return MachineDeps{
		DiskMachines: func() ([]MachineEntry, bool) { return nil, false },
		MachineList:  func() []proto.Machine { return []proto.Machine{{ID: id, Kind: kind, Name: id}} },
		LocalMachine: func(string) *MachineDetail { return nil },
		KeptBy:       func(string) string { return "" },
		KnownEntries: func() []MachineEntry { return nil },
		MachineByID:  func(string) *MachineDetail { return nil },
	}
}

func serveCreate(t *testing.T, a *Admin, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/machines", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.HandleCreateMachine(w, req)
	return w
}

// [P2] An SSH create that omits id gets its id generated inside the root add; the seam returns it and the response must
// carry the created machine rather than a zero-value object.
func TestHandleCreateMachineSSHReturnsGeneratedID(t *testing.T) {
	md := machineListBackedDeps("build-box", KindSSH)
	var seenView *MachineConfigView
	md.AddSSHMachine = func(_ context.Context, mc *MachineConfigView, _ string) (string, error) {
		seenView = mc
		// The root generates the id in its own converted config and returns it; the request view still has empty id.
		if mc.ID != "" {
			t.Fatalf("test setup: request view id should start empty, got %q", mc.ID)
		}
		return "build-box", nil
	}
	md.WriteAddErr = func(http.ResponseWriter, error) { t.Fatal("WriteAddErr must not be called on success") }
	a := newCreateMachineAdmin(md)

	w := serveCreate(t, a, `{"kind":"ssh","ssh_host":"Build_Box"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", w.Code, w.Body.String())
	}
	var resp struct {
		Machine map[string]any `json:"machine"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v\n%s", err, w.Body.String())
	}
	if got := resp.Machine["id"]; got != "build-box" {
		t.Fatalf("response machine.id = %v, want build-box; body %s", got, w.Body.String())
	}
	if seenView == nil || seenView.ID != "build-box" {
		t.Fatalf("handler did not adopt the returned generated id into its lookup view: %+v", seenView)
	}
}

// [P2] A malformed nested local config (wrong shape or field type) is a 400 bad_request, not a 500 from the internal
// error classifier, matching the old typed *MachineConfig outer decode.
func TestHandleCreateMachineMalformedLocalConfigIs400(t *testing.T) {
	for _, rawConfig := range []string{`[]`, `{"id":123}`, `{"claude_config_dirs":"not-an-array"}`} {
		t.Run(rawConfig, func(t *testing.T) {
			internalClassified := false
			md := MachineDeps{
				AddOwnedLocalMachine: func(_ context.Context, _ *MachineConfigView, _ string, cfg json.RawMessage) error {
					// Reproduce the root adapter's authoritative nested decode into typed fields.
					var full struct {
						ID               string   `json:"id"`
						ClaudeConfigDirs []string `json:"claude_config_dirs"`
					}
					return json.Unmarshal(cfg, &full)
				},
				WriteAddErr: func(http.ResponseWriter, error) { internalClassified = true },
			}
			a := newCreateMachineAdmin(md)

			w := serveCreate(t, a, `{"kind":"local","id":"box","manager":"mgr","config":`+rawConfig+`}`)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", w.Code, w.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["code"] != "bad_request" {
				t.Fatalf("code = %v, want bad_request; body %s", body["code"], w.Body.String())
			}
			msg, _ := body["error"].(string)
			if !strings.HasPrefix(msg, "bad JSON:") {
				t.Fatalf("error = %q, want %q prefix; body %s", msg, "bad JSON:", w.Body.String())
			}
			if internalClassified {
				t.Fatal("the plain JSON decode error must be answered as 400 before WriteAddErr classifies it as 500")
			}
		})
	}
}

// [P3] An explicit JSON null config for a non-local kind is equivalent to omitting config: it must not trigger
// invalid_config.
func TestHandleCreateMachineNullConfigIsOmitted(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      string
		wantAdd   string // "machine" or "ssh"
		returnsID string
	}{
		{name: "link", kind: KindLink, wantAdd: "machine"},
		{name: "ssh", kind: KindSSH, wantAdd: "ssh", returnsID: "box"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refuseCalled := false
			addMachineCalled := false
			addSSHCalled := false
			md := machineListBackedDeps("box", tc.kind)
			md.RefuseAdd = func(int, string, error) error { refuseCalled = true; return nil }
			md.AddMachine = func(context.Context, *MachineConfigView, string) error {
				addMachineCalled = true
				return nil
			}
			md.AddSSHMachine = func(context.Context, *MachineConfigView, string) (string, error) {
				addSSHCalled = true
				return tc.returnsID, nil
			}
			md.WriteAddErr = func(http.ResponseWriter, error) { t.Fatal("WriteAddErr must not be called") }
			a := newCreateMachineAdmin(md)

			w := serveCreate(t, a, `{"kind":"`+tc.kind+`","id":"box","config":null}`)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", w.Code, w.Body.String())
			}
			if refuseCalled {
				t.Fatal("explicit config:null must not be refused as invalid_config")
			}
			switch tc.wantAdd {
			case "machine":
				if !addMachineCalled || addSSHCalled {
					t.Fatalf("AddMachine=%v AddSSH=%v, want only AddMachine", addMachineCalled, addSSHCalled)
				}
			case "ssh":
				if !addSSHCalled || addMachineCalled {
					t.Fatalf("AddMachine=%v AddSSH=%v, want only AddSSH", addMachineCalled, addSSHCalled)
				}
			}
		})
	}
}

// normalizeConfigRaw is the null/blank normalization the handler applies before presence checks.
func TestNormalizeConfigRaw(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string // "" means normalized to nil
	}{
		{name: "nil", in: "", want: ""},
		{name: "null", in: "null", want: ""},
		{name: "padded null", in: "  null\n", want: ""},
		{name: "blank", in: "   \n\t ", want: ""},
		{name: "object kept", in: `{"id":"x"}`, want: `{"id":"x"}`},
		{name: "array kept", in: `[]`, want: `[]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw json.RawMessage
			if tc.in != "" {
				raw = json.RawMessage(tc.in)
			}
			got := normalizeConfigRaw(raw)
			if tc.want == "" {
				if got != nil {
					t.Fatalf("normalizeConfigRaw(%q) = %q, want nil", tc.in, got)
				}
				return
			}
			if !bytes.Equal(got, []byte(tc.want)) {
				t.Fatalf("normalizeConfigRaw(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
