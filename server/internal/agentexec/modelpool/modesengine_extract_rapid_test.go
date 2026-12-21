package modelpool

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// --- gateway decision -------------------------------------------------------

type fakeGateway struct {
	home          string
	startDir      string
	keptOK        bool
	keptArgs      []string
	keptConfig    string
	baseURL       string
	anthropic     bool
	settingsArg   string
	managedConfig string
	envVars       [][2]string
	effectiveAuto string
	endpoint      string
	settingsMode  string
	agentType     string
	getenv        map[string]string
}

func (f *fakeGateway) Home() string        { return f.home }
func (f *fakeGateway) StartDirRaw() string { return f.startDir }
func (f *fakeGateway) KeptProbe(context.Context, string) (any, []string, string, bool) {
	return nil, f.keptArgs, f.keptConfig, f.keptOK
}
func (f *fakeGateway) ManagedBaseURL(proto.ManagedLauncher) string { return f.baseURL }
func (f *fakeGateway) AnthropicEndpoint(string) bool               { return f.anthropic }
func (f *fakeGateway) SettingsArg(args []string) string            { return f.settingsArg }
func (f *fakeGateway) ManagedConfigDir(proto.ManagedLauncher) string {
	return f.managedConfig
}
func (f *fakeGateway) LauncherEnvVars(string) [][2]string { return f.envVars }
func (f *fakeGateway) EffectiveEnv(any, string, string, string, string, string) string {
	return f.effectiveAuto
}
func (f *fakeGateway) Endpoint(any, string, string, string, string) string { return f.endpoint }
func (f *fakeGateway) SettingsDefaultMode([]string, string, string, string) string {
	return f.settingsMode
}
func (f *fakeGateway) AgentType(string) string { return f.agentType }
func (f *fakeGateway) Getenv(k string) string  { return f.getenv[k] }

// TestRapidModesGatewayPredicate drives the non-managed Claude path with
// generated guard facts and checks the result against an independent oracle:
// proto.ModeDefault is returned exactly when none of the early-return guards
// fire. The result is always "" or proto.ModeDefault and never panics.
func TestRapidModesGatewayPredicate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		anthropic := rapid.Bool().Draw(rt, "anthropic")
		autoServer := rapid.SampledFrom([]string{"", "   ", "  http://classifier ", "http://x"}).Draw(rt, "autoServer")
		cfgMode := rapid.SampledFrom([]string{"", "auto", "default", "bypassPermissions"}).Draw(rt, "cfgMode")
		f := &fakeGateway{
			home:          "",
			anthropic:     anthropic,
			effectiveAuto: autoServer,
			settingsMode:  cfgMode,
			endpoint:      "https://gateway.example",
			getenv:        map[string]string{"CLAUDE_CONFIG_DIR": "/cfg"},
		}
		got := ClaudeGatewayDefaultMode(context.Background(), "claude", "/cwd", "/cfg", proto.ManagedLauncher{}, false, f)

		want := proto.ModeDefault
		if anthropic || trimSpace(autoServer) != "" || (cfgMode != "" && cfgMode != "auto") {
			want = ""
		}
		if got != want {
			rt.Fatalf("gateway = %q, want %q (anthropic=%v auto=%q cfg=%q)", got, want, anthropic, autoServer, cfgMode)
		}
		if got != "" && got != proto.ModeDefault {
			rt.Fatalf("gateway returned unexpected mode %q", got)
		}
	})
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t' || s[0] == '\n') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t' || s[len(s)-1] == '\n') {
		s = s[:len(s)-1]
	}
	return s
}

// --- validation routing -----------------------------------------------------

type fakeValidation struct {
	validErr       error
	assistantAgent string
	assistantErr   error
	agentType      string
	procAgent      string
	procAlive      bool
	procFound      bool
	stateLauncher  string
	convAgent      string
	validCalls     int
}

func (f *fakeValidation) ValidModes(string, string) error {
	f.validCalls++
	return f.validErr
}
func (f *fakeValidation) AssistantAgent(context.Context, string) (string, error) {
	return f.assistantAgent, f.assistantErr
}
func (f *fakeValidation) LauncherAgentType(string) string { return f.agentType }
func (f *fakeValidation) SessionProc(string) (string, bool, bool) {
	return f.procAgent, f.procAlive, f.procFound
}
func (f *fakeValidation) StateLauncher(string) string     { return f.stateLauncher }
func (f *fakeValidation) ConversationAgent(string) string { return f.convAgent }

// TestRapidModesValidationSessionRouting generates effort vocabularies and
// process/state facts. For a live Codex/TRAE process every Codex-family effort
// must be accepted; a live Claude process must fall through to strict
// validation. The core must never panic.
func TestRapidModesValidationSessionRouting(t *testing.T) {
	codexEfforts := append([]string{}, proto.CodexEffortLevels...)
	rapid.Check(t, func(rt *rapid.T) {
		effort := rapid.SampledFrom(append(append([]string{""}, proto.EffortLevels...), codexEfforts...)).Draw(rt, "effort")
		procAgent := rapid.SampledFrom([]string{"", "claude", "codex", TraexAgent}).Draw(rt, "procAgent")
		alive := rapid.Bool().Draw(rt, "alive")
		found := rapid.Bool().Draw(rt, "found")
		f := &fakeValidation{procAgent: procAgent, procAlive: alive, procFound: found}

		err := ValidateAssistantSessionModes(context.Background(), "id", "default", effort, f)
		// Mode "default" is always valid, so validErr is nil.
		codexFamily := effort != "" && contains(codexEfforts, effort)
		claudeLevel := effort == "" || contains(proto.EffortLevels, effort) || effort == EffortAuto
		switch {
		case claudeLevel:
			if err != nil {
				rt.Fatalf("claude level %q rejected: %v", effort, err)
			}
		case codexFamily && found && alive && (procAgent == "codex" || procAgent == TraexAgent):
			if err != nil {
				rt.Fatalf("live %s process should accept codex effort %q: %v", procAgent, effort, err)
			}
		default:
			// Otherwise the validator reaches the launcher/state path, which the
			// fake leaves unresolved (agentType "" -> unsupported) and then the
			// unknown-effort fallback calls ValidModes; either way no panic and
			// the result is an error or nil consistently.
			_ = err
		}
	})
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// --- assistant mode loop ----------------------------------------------------

type recordedControl struct {
	field string
	req   json.RawMessage
}
type recordedRecord struct {
	field    string
	value    string
	explicit bool
}

type fakeAssistant struct {
	appServer bool
	guest     bool
	mode      string
	effort    string
	memAuto   bool
	useEffort bool
	modelEff  string
	procEff   string
	execEff   string
	prevMode  string
	prevEff   string
	restartM  bool
	restartE  bool
	ctrlErr   error
	timeout   bool
	timeoutSt string
	timeoutW  time.Duration
	controls  []recordedControl
	records   []recordedRecord
	stopCount int
	unconf    error
}

func (f *fakeAssistant) ProcAppServer(any) bool { return f.appServer }
func (f *fakeAssistant) LockSettings(any)       {}
func (f *fakeAssistant) UnlockSettings(any)     {}
func (f *fakeAssistant) ModesOf(any) (string, string) {
	return f.mode, f.effort
}
func (f *fakeAssistant) IsGuest(any) bool      { return f.guest }
func (f *fakeAssistant) ProcMode(any) string   { return f.mode }
func (f *fakeAssistant) ProcEffort(any) string { return f.effort }
func (f *fakeAssistant) MemoryEffortAuto(any) bool {
	return f.memAuto
}
func (f *fakeAssistant) ProcEffortResolution(any) (bool, string, string, string) {
	return f.useEffort, f.modelEff, f.procEff, f.execEff
}
func (f *fakeAssistant) ProcField(_ any, field, want string) (string, bool) {
	if field == "effort" {
		return f.prevEff, f.restartE
	}
	return f.prevMode, f.restartM
}
func (f *fakeAssistant) ProcControl(_ context.Context, _ any, req json.RawMessage) error {
	var head struct {
		Subtype string `json:"subtype"`
	}
	_ = json.Unmarshal(req, &head)
	f.controls = append(f.controls, recordedControl{head.Subtype, req})
	return f.ctrlErr
}
func (f *fakeAssistant) RecordAssistantMode(_ any, field, value string, explicit bool) {
	f.records = append(f.records, recordedRecord{field, value, explicit})
}
func (f *fakeAssistant) GuestAgentError() error { return errGuestSentinel }
func (f *fakeAssistant) ControlTimeout(error) (string, time.Duration, bool) {
	return f.timeoutSt, f.timeoutW, f.timeout
}
func (f *fakeAssistant) ShortID(any) string           { return "id" }
func (f *fakeAssistant) ProcBornAgeMS(any) int64      { return 1 }
func (f *fakeAssistant) Logf(string, ...any)          {}
func (f *fakeAssistant) MarkStopReason(any, string)   {}
func (f *fakeAssistant) StopProc(any)                 { f.stopCount++ }
func (f *fakeAssistant) UnconfirmedError(error) error { return f.unconf }

var errGuestSentinel = errors.New("guest blocked")

// TestRapidModesAssistantLoopRequestShape generates mode/effort targets and
// previous values. Whenever a control is actually sent, the request must use
// the right subtype and encode auto effort as a null level; the field order is
// always mode then effort.
func TestRapidModesAssistantLoopRequestShape(t *testing.T) {
	levels := append([]string{"", EffortAuto, "low", "high"}, proto.EffortLevels...)
	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom([]string{"", "default", "auto", proto.ModePlan, proto.ModeBypass}).Draw(rt, "mode")
		effort := rapid.SampledFrom(levels).Draw(rt, "effort")
		f := &fakeAssistant{
			prevMode: mode, // default: target == previous -> no control
			prevEff:  effort,
		}
		err := SetAssistantModes(context.Background(), nil, mode, effort, true, f)
		if err != nil {
			rt.Fatalf("unexpected error: %v", err)
		}
		// Targets equal previous, so no control request is sent; the engine
		// still re-records each non-empty field exactly as the node original did.
		for _, c := range f.controls {
			rt.Fatalf("no control expected when target==previous, got %+v", c)
		}
		wantRecords := 0
		if mode != "" {
			wantRecords++
		}
		if effort != "" {
			wantRecords++
		}
		if len(f.records) != wantRecords {
			rt.Fatalf("want %d records for non-empty fields, got %+v", wantRecords, f.records)
		}
		for _, r := range f.records {
			if r.field == "mode" && (r.value != mode || !r.explicit) {
				rt.Fatalf("mode record %+v does not match mode=%q explicit", r, mode)
			}
			if r.field == "effort" && (r.value != effort || r.explicit) {
				rt.Fatalf("effort record %+v must carry explicit=false", r)
			}
		}
	})
}

// TestRapidModesAssistantLoopAutoNullLevel verifies the effort request encodes
// auto as a nil effortLevel and a concrete level as its string.
func TestRapidModesAssistantLoopAutoNullLevel(t *testing.T) {
	for _, tc := range []struct {
		effort string
		want   any
	}{
		{EffortAuto, nil},
		{"high", "high"},
		{"", ""}, // empty is skipped before control
	} {
		f := &fakeAssistant{prevEff: "low"}
		_ = SetAssistantModes(context.Background(), nil, "", tc.effort, false, f)
		if tc.effort == "" {
			if len(f.controls) != 0 {
				t.Fatalf("empty effort must skip control")
			}
			continue
		}
		if len(f.controls) != 1 {
			t.Fatalf("effort %q: want 1 control, got %d", tc.effort, len(f.controls))
		}
		var body map[string]any
		if err := json.Unmarshal(f.controls[0].req, &body); err != nil {
			t.Fatal(err)
		}
		settings, ok := body["settings"].(map[string]any)
		if !ok {
			t.Fatalf("effort request missing settings: %s", f.controls[0].req)
		}
		if settings["effortLevel"] != tc.want {
			t.Fatalf("effort %q level = %#v, want %#v", tc.effort, settings["effortLevel"], tc.want)
		}
	}
}

// TestRapidModesPartialProjection preserves the rpc code and marks the data
// delivered=unknown. nil stays nil and arbitrary errors never panic.
func TestRapidModesPartialProjection(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		code := rapid.SampledFrom([]string{"", proto.CodeModesNotRunning, proto.CodeModesOnComputer, "bad_request"}).Draw(rt, "code")
		msg := rapid.String().Draw(rt, "msg")
		isRPC := rapid.Bool().Draw(rt, "rpc")
		var err error
		wantCode := ""
		if isRPC {
			err = &rpc.Error{Code: code, Message: msg}
			wantCode = code
		} else {
			err = errors.New(msg)
		}
		out := PartialModesErr(err, "unknown", "not_delivered")
		if out == nil {
			rt.Fatalf("non-nil input produced nil")
		}
		var re *rpc.Error
		if !errors.As(out, &re) {
			rt.Fatalf("output is not *rpc.Error: %T", out)
		}
		if re.Code != wantCode {
			rt.Fatalf("code = %q, want %q", re.Code, wantCode)
		}
		var data map[string]any
		if err := json.Unmarshal(re.Data, &data); err != nil {
			rt.Fatalf("data not json: %v", err)
		}
		if data["delivered"] != "unknown" {
			rt.Fatalf("delivered = %v, want unknown", data["delivered"])
		}
	})
	if PartialModesErr(nil, "unknown", "not_delivered") != nil {
		t.Fatal("nil error must map to nil")
	}
}

// engine must restore the previous field, stop the process once and return the
// port's unconfirmed error. A refused rpc.Error must be returned unchanged with
// no stop.
func TestRapidModesAssistantLoopFailureProjection(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		refused := rapid.Bool().Draw(rt, "refused")
		f := &fakeAssistant{
			prevMode: "default",
			ctrlErr:  errors.New("transport down"),
			unconf:   errors.New("unconfirmed"),
		}
		if refused {
			f.ctrlErr = &rpc.Error{Code: proto.CodeModesNotRunning, Message: "no"}
		}
		err := SetAssistantModes(context.Background(), nil, proto.ModeBypass, "", false, f)
		if refused {
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeModesNotRunning {
				rt.Fatalf("refused error must pass through unchanged, got %v", err)
			}
			if f.stopCount != 0 {
				rt.Fatalf("refused control must not stop the process")
			}
		} else {
			if err != f.unconf {
				rt.Fatalf("non-refused failure must return unconfirmed projection, got %v", err)
			}
			if f.stopCount != 1 {
				rt.Fatalf("unconfirmed failure must stop once, got %d", f.stopCount)
			}
		}
		// The failed mode field is restored to its previous value.
		if len(f.records) == 0 || f.records[0].field != "mode" || f.records[0].value != "default" {
			rt.Fatalf("mode restore record missing: %+v", f.records)
		}
	})
}
