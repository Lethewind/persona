package supervisequeue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func classifyRelayTestError(err error) int {
	var coded *rpc.Error
	var code string
	if errors.As(err, &coded) {
		code = coded.Code
	}
	return ClassifyRelayFailure(err, code, coded != nil, "switching", assistantwire.CodeMachineOffline, assistantwire.CodeNodeClosed)
}

func TestRelayFailureClassification(t *testing.T) {
	coded := func(code string) error { return &rpc.Error{Code: code, Message: "refused: " + code} }
	type row struct {
		name string
		err  error
		want int
	}
	cases := []row{
		{"link dropped while it went", rpc.ErrDropped, FailureInDoubt},
		{"link closed", rpc.ErrClosed, FailureInDoubt},
		{"time ran out", context.DeadlineExceeded, FailureInDoubt},
		{"assistant_in_doubt", coded(assistantwire.CodeAssistantInDoubt), FailureInDoubt},

		{"no code", &rpc.Error{Message: "the launcher did not start, the message was not delivered"}, FailureNotNow},
		{"internal", coded("internal"), FailureNotNow},
		{"machine_offline", coded(assistantwire.CodeMachineOffline), FailureNotNow},
		// The manager's own computers answer an offline machine with the bare error, no code (devices/machine.go).
		{"offline on the manager's own computer", fmt.Errorf("%s: %w", "box", apierr.ErrOffline), FailureNotNow},
		{"not sent before deadline", rpc.NotSent(context.DeadlineExceeded), FailureNotNow},
		{"not sent before link closed", rpc.NotSent(rpc.ErrClosed), FailureNotNow},
		{"not written before deadline", errors.Join(rpc.ErrNotWritten, context.DeadlineExceeded), FailureNotNow},
		{"node_closed", coded(assistantwire.CodeNodeClosed), FailureNotNow},
		{"node_reconnecting", coded(devicewire.CodeNodeReconnecting), FailureNotNow},

		{"the conversation is gone", &rpc.Error{Message: "conversation conv1 is gone"}, FailureGone},
		{"the manager's pick is gone", errors.New("the picked model is gone"), FailureGone},
		{"not_found", coded("not_found"), FailureGone},

		{"input identity conflict", coded("message_identity_reused"), FailureRefused},
		{"dismissed input", coded("input_dismissed"), FailureRefused},
		{"store conflict", db.ErrMessageIdentityReused, FailureRefused},
		{"wrapped store conflict", fmt.Errorf("receipt: %w", db.ErrMessageIdentityReused), FailureRefused},
		{"legacy receipt", errors.New("message identity reused for different input"), FailureRefused},
		{"legacy manager", &rpc.Error{Code: "internal", Message: "receipt: message identity reused for different input"}, FailureRefused},
		{"ambiguous delivery", errors.Join(db.ErrMessageIdentityReused, rpc.ErrDropped), FailureInDoubt},
		{"the manager's own refusal", errors.New("the model pick cannot be read"), FailureLocal},
		{"the manager's own localized refusal", i18n.Err("external-adapter.scope_required"), FailureLocal},

		{"assistant_supervision_runtime", coded(assistantwire.CodeSupervisionRuntime), FailureRefused},
		{"account not enabled", coded(assistantwire.CodeSupervisionAccount), FailureRefused},
		{"conversation_deleted", coded("conversation_deleted"), FailureRefused},
		{"an unknown code", coded("unheard_of"), FailureRefused},
	}
	// The busy codes are written as explicit literals, not generated from RelayBusyCodes: removing a code from the
	// list must not silently remove its classification assertion (#33479 steer_timeout is pinned here too).
	for _, code := range []string{"busy", "adapter_busy", "compacting", "runtime_away", "assistant_control_failed", "adapter_timeout",
		"adapter_unavailable", "adapter_revision_mismatch", "handover", "node_restarting", "deadline", "steer_timeout"} {
		cases = append(cases, row{code, coded(code), FailureBusy})
	}
	for _, code := range []string{proto.CodeClaudeMissing, proto.CodeLauncherMissing, proto.CodeNodeOutdated, "no_device",
		"adapter_credentials_missing", "adapter_disabled", "adapter_config_conflict", "launcher_out_of_scope", "launcher_own_service",
		"launcher_other_kind", "assistant_launcher_profile_switch", "assistant_model_unresolved"} {
		cases = append(cases, row{code, coded(code), FailureSetup})
	}
	for _, code := range RelaySetupCodes {
		cases = append(cases, row{code, coded(code), FailureSetup})
	}
	for _, code := range RelayToolSetupCodes {
		cases = append(cases, row{code, coded(code), FailureSetup})
	}
	// Antigravity's answer when Persona's tools did not load: no prompt was taken, and it is not refused for good (#31628).
	cases = append(cases, row{"agy_mcp_unavailable", &rpc.Error{Code: "agy_mcp_unavailable",
		Message: "Antigravity could not load Persona tools. Try again.", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}, FailureSetup})
	// The same refusal when agy could not reach Google to load them (#31745): its reason changes the words, not the retry.
	cases = append(cases, row{"agy_mcp_unavailable google_unreachable", &rpc.Error{Code: "agy_mcp_unavailable",
		Message: "Antigravity can’t reach Google right now. Check the network connection, then try again.",
		Data:    json.RawMessage(`{"delivered":"none","retryable":true,"reason":"google_unreachable"}`)}, FailureSetup})
	for _, tc := range cases {
		if got := classifyRelayTestError(tc.err); got != tc.want {
			t.Errorf("%s (%v): %d, want %d", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestStartupRefusalKeepsRelayForRetry(t *testing.T) {
	for _, original := range []*rpc.Error{
		{Code: assistantwire.CodeCodexWriterBusy, Data: json.RawMessage(`{"delivered":"none"}`)},
		{Code: assistantwire.CodeAssistantStartFailed},
		{Code: "internal", Message: "codex: thread example already has an active writer (-32600)"},
		{Message: "codex: thread example already has an active writer (-32600)"},
	} {
		err := callerror.WithStartupDelivery(original)
		var refusal *rpc.Error
		if !errors.As(err, &refusal) || !retryableStartup(refusal.Code) || callerror.Delivered(err) != "none" {
			t.Fatalf("missing refusal evidence for %v", original)
		}
		failure := classifyRelayTestError(err)
		if failure != FailureNotNow || !SendNotTaken(err, failure, refusal.Code, assistantwire.CodeMachineOffline) {
			t.Fatalf("startup refusal %q cannot retry safely: class %d", refusal.Code, failure)
		}
		if _, permanent := PermanentRPCError(err); permanent {
			t.Fatalf("transient startup refusal %q counted as permanent", refusal.Code)
		}
	}
	for _, code := range []string{assistantwire.CodeCodexWriterBusy, assistantwire.CodeAssistantStartFailed} {
		for _, data := range []string{`{"delivered":"yes"}`, `{"delivered":"unknown"}`} {
			err := callerror.WithStartupDelivery(&rpc.Error{Code: code, Data: json.RawMessage(data)})
			failure := classifyRelayTestError(err)
			if failure != FailureInDoubt || SendNotTaken(err, failure, code, assistantwire.CodeMachineOffline) {
				t.Fatalf("conflicting delivery evidence allowed replay: %s %s", code, data)
			}
		}
	}
}

// A runtime whose Persona tools did not load took no prompt (#31628): the relay may try the same message again without
// replaying it, the retry is not counted as a permanent RPC failure, and the owner's notice says the tools did not load
// rather than that the launcher is missing.
func TestToolSetupRefusalRetriesWithoutReplay(t *testing.T) {
	for _, code := range RelayToolSetupCodes {
		err := &rpc.Error{Code: code, Message: "Antigravity could not load Persona tools. Try again.",
			Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}
		failure := classifyRelayTestError(err)
		if failure != FailureSetup || !SendNotTaken(err, failure, code, assistantwire.CodeMachineOffline) {
			t.Fatalf("%s: class %d, not taken %v: want a setup failure that provably took nothing", code, failure,
				SendNotTaken(err, failure, code, assistantwire.CodeMachineOffline))
		}
		if _, permanent := PermanentRPCError(err); permanent {
			t.Fatalf("%s counted as a permanent RPC error", code)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			n := SetupHeldNotice(lang, "box", "conv1", "Research", code, "Antigravity")
			if want := i18n.T(lang, "assistant-conversations.relay_tools_held_title"); n.Title != want {
				t.Errorf("%s %s: title %q, want %q", code, lang, n.Title, want)
			}
			if want := i18n.T(lang, "assistant-conversations.relay_tools_held", i18n.Args{"conversation": "Research"}); n.Body != want {
				t.Errorf("%s %s: body %q, want %q", code, lang, n.Body, want)
			}
		}
	}
	if ToolSetupCode(proto.CodeLauncherMissing) {
		t.Fatal("a missing launcher is not a tool-setup failure: its owner has something to fix")
	}
}

// Every refusal an external launcher's adapter can answer (node/localext AdapterStderrCode, the codes the node
// passes back on assistant.send) waits: not now, or until the owner fixes the connection. None ends a message.
func TestEveryExternalAdapterRefusalWaits(t *testing.T) {
	src, err := os.ReadFile("../../node/localext/external_stderr.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	start := strings.Index(body, "func AdapterStderrCode(")
	if start < 0 {
		t.Fatal("AdapterStderrCode is gone from node/localext/external_stderr.go: read the adapter's codes where they are now")
	}
	end := strings.Index(body[start:], "\n}\n")
	codes := regexp.MustCompile(`"(adapter_[a-z_]+)"`).FindAllStringSubmatch(body[start:start+end], -1)
	if len(codes) < 10 {
		t.Fatalf("read %d adapter codes, want the node's whole list", len(codes))
	}
	for _, m := range codes {
		if m[1] == "adapter_source_options_ignored" { // a diagnostic the node drops, never a refusal
			continue
		}
		if f := classifyRelayTestError(&rpc.Error{Code: m[1]}); f != FailureBusy && f != FailureSetup {
			t.Errorf("%s ends a message (%d): list it in RelayBusyCodes or relayAdapterSetupCodes", m[1], f)
		}
	}
}

// Every code the manager's devices layer answers a call with before or around the node (devices/machine.go callOnce,
// devices/devices.go callNode and wireError) either waits on assistant.send or never answers it, so none ends a relay
// that the owner's update or setup would let in. A new code there fails this until it is placed.
func TestEveryDevicesLayerRefusalWaits(t *testing.T) {
	known := map[string]string{
		"proto.CodeNodeOutdated":          proto.CodeNodeOutdated,
		"proto.CodeStartGoalUnsupported":  proto.CodeStartGoalUnsupported,
		"nodeproto.CodeRestarting":        nodeproto.CodeRestarting,
		"devicewire.CodeNoDevice":         devicewire.CodeNoDevice,
		"devicewire.CodeDeadline":         devicewire.CodeDeadline,
		"devicewire.CodeMachineOffline":   devicewire.CodeMachineOffline,
		"devicewire.CodeNodeClosed":       devicewire.CodeNodeClosed,
		"devicewire.CodeNodeReconnecting": devicewire.CodeNodeReconnecting,
	}
	notOnSend := map[string]string{ // the methods they answer; assistant.send is none of them
		proto.CodeStartGoalUnsupported: "session.start with a goal",
		"forbidden":                    "session.send_unseen",
		"user_confirmation_required":   "session.codex.takeover.* and session.claude.takeover.*",
		"invalid_params":               "port.dial",
	}
	code := regexp.MustCompile(`Code:\s*([A-Za-z.]+|"[a-z_]+")`)
	found := 0
	for _, fn := range []struct{ file, sig string }{
		{"../../devices/machine.go", "func (m *Machine) callOnce("},
		{"../../devices/devices.go", "func (d *Devices) callNode("},
		{"../../devices/devices.go", "func wireError("},
	} {
		src, err := os.ReadFile(fn.file)
		if err != nil {
			t.Fatal(err)
		}
		body := string(src)
		start := strings.Index(body, fn.sig)
		if start < 0 {
			t.Fatalf("%s is gone from %s: read the devices layer's codes where they are now", fn.sig, fn.file)
		}
		end := strings.Index(body[start:], "\n}\n")
		for _, m := range code.FindAllStringSubmatch(body[start:start+end], -1) {
			name := strings.Trim(m[1], `"`)
			if !strings.HasPrefix(m[1], `"`) {
				v, ok := known[m[1]]
				if !ok {
					t.Errorf("%s answers %s, which this test does not know: classify it in relay_refusal.go and add it here", fn.sig, m[1])
					continue
				}
				name = v
			}
			found++
			if _, never := notOnSend[name]; never {
				continue
			}
			if f := classifyRelayTestError(&rpc.Error{Code: name}); f != FailureNotNow && f != FailureBusy && f != FailureSetup {
				t.Errorf("%s (%s) ends a relay refused with it (%d)", name, fn.sig, f)
			}
		}
	}
	if found < 8 {
		t.Fatalf("read %d codes, want the devices layer's whole list", found)
	}
}

// A refusal or explicit not-sent / not-written error is no doubt: the conversation is not read, and the message stays queued.
func TestRelayRefusalIsNotLookedFor(t *testing.T) {
	for _, err := range []error{
		errors.New("conversation conv1 is gone"),
		errors.New("the launcher did not start"),
		rpc.NotSent(context.DeadlineExceeded),
		rpc.NotSent(rpc.ErrClosed),
		errors.Join(rpc.ErrNotWritten, context.DeadlineExceeded),
		fmt.Errorf("send: %w", rpc.NotSent(rpc.ErrClosed)),
		&rpc.Error{Code: devicewire.CodeDeadline, Message: "prep", Data: json.RawMessage(`{"delivered":"none","retryable":true,"stage":"preparation_timeout"}`)},
		errors.Join(&rpc.Error{Code: devicewire.CodeDeadline, Message: "prep", Data: json.RawMessage(`{"delivered":"none","retryable":true,"stage":"preparation_timeout"}`)}, context.DeadlineExceeded),
	} {
		if RelayInDoubt(err) {
			t.Fatalf("expected RelayInDoubt(%v) = false", err)
		}
	}
	if f := classifyRelayTestError(&rpc.Error{Code: devicewire.CodeDeadline, Message: "prep", Data: json.RawMessage(`{"delivered":"none","retryable":true,"stage":"preparation_timeout"}`)}); f != FailureBusy {
		t.Fatalf("CodeDeadline delivered=none = %d, want FailureBusy (%d)", f, FailureBusy)
	}
	for _, err := range []error{
		context.DeadlineExceeded,
		fmt.Errorf("relay: %w", context.DeadlineExceeded),
		rpc.ErrClosed,
		rpc.ErrDropped,
	} {
		if !RelayInDoubt(err) {
			t.Fatalf("expected RelayInDoubt(%v) = true", err)
		}
	}
}

func TestExplicitInDoubtCodesOverrideDeliveredNone(t *testing.T) {
	for _, code := range []string{
		assistantwire.CodeAssistantInDoubt,
		assistantwire.CodeChannelSendInDoubt,
		"delivery_unknown",
	} {
		for _, err := range []error{
			&rpc.Error{Code: code, Message: "uncertain", Data: json.RawMessage(`{"delivered":"none"}`)},
			fmt.Errorf("send: %w", &rpc.Error{Code: code, Message: "uncertain", Data: json.RawMessage(`{"delivered":"none"}`)}),
		} {
			if !ReplyInDoubt(err) {
				t.Fatalf("expected ReplyInDoubt(%v) = true", err)
			}
			if !RelayInDoubt(err) {
				t.Fatalf("expected RelayInDoubt(%v) = true", err)
			}
			failure := classifyRelayTestError(err)
			if failure != FailureInDoubt {
				t.Fatalf("ClassifyRelayFailure(%v) = %d, want FailureInDoubt (%d)", err, failure, FailureInDoubt)
			}
			if SendNotTaken(err, failure, code, assistantwire.CodeMachineOffline) {
				t.Fatalf("SendNotTaken(%v, FailureInDoubt) = true, want false", err)
			}
		}
	}

	// Pre-start CodeDeadline with delivered:"none" stays a confirmed non-delivery (#32922).
	prepTimeout := &rpc.Error{
		Code:    devicewire.CodeDeadline,
		Message: "prep",
		Data:    json.RawMessage(`{"delivered":"none","retryable":true,"stage":"preparation_timeout"}`),
	}
	if ReplyInDoubt(prepTimeout) || RelayInDoubt(prepTimeout) {
		t.Fatalf("expected CodeDeadline delivered=none not to be in doubt")
	}
	if failure := classifyRelayTestError(prepTimeout); failure != FailureBusy || !SendNotTaken(prepTimeout, failure, devicewire.CodeDeadline, assistantwire.CodeMachineOffline) {
		t.Fatalf("CodeDeadline delivered=none: failure=%d notTaken=%v, want FailureBusy + true", failure, SendNotTaken(prepTimeout, failure, devicewire.CodeDeadline, assistantwire.CodeMachineOffline))
	}
}

// Which relay failures are permanent: they back off and are retired at the cap (assistant's
// TestRelayPermanentRPCErrorBackoffAndCap). A node's code-less invalid session id is one (#33164); with a code it is not.
func TestPermanentRPCError(t *testing.T) {
	for _, tc := range []struct {
		err      error
		wantCode string
		wantPerm bool
	}{
		{errors.New("codex: session abc is archived. Run `codex unarchive abc` to unarchive it first. (-32600)"), "conversation_archived", true},
		{errors.New("codex: no rollout found for thread id 019d (-32600)"), "rollout_missing", true},
		{errors.New("codex: Invalid Request (-32600)"), "permanent_rpc_error", true},
		{errors.New("temporary network reset"), "", false},
		{&rpc.Error{Message: `invalid session id "agy-1a2b3c4d"`}, "session_invalid", true},
		{fmt.Errorf("relay: %w", &rpc.Error{Message: `invalid session id "agy-1a2b3c4d"`}), "session_invalid", true},
		{&rpc.Error{Code: "bad_request", Message: `invalid session id "agy-1a2b3c4d"`}, "", false},
		{errors.New(`invalid session id "agy-1a2b3c4d"`), "", false}, // the manager's own error, not the node's answer
	} {
		if code, perm := PermanentRPCError(tc.err); code != tc.wantCode || perm != tc.wantPerm {
			t.Errorf("PermanentRPCError(%q) = (%q, %v), want (%q, %v)", tc.err, code, perm, tc.wantCode, tc.wantPerm)
		}
	}
}

func TestTaskResultModelRefusalPreservesUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name, receipt                string
		tried, doubted, queued, want bool
	}{
		{"confirmed refusal", "none", false, false, false, true},
		{"previous attempt", "none", true, false, false, false},
		{"previous doubt", "none", false, true, false, false},
		{"logical input queue", "none", false, false, true, false},
		{"missing receipt", "", false, false, false, false},
		{"unknown receipt", "unknown", false, false, false, false},
		{"positive receipt", "yes", false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := &rpc.Error{Code: proto.CodeOrchestratorOverrideUnsupported, Message: "model mismatch"}
			if tc.receipt != "" {
				err.Data, _ = json.Marshal(map[string]string{"delivered": tc.receipt})
			}
			notTaken := SendNotTaken(err, classifyRelayTestError(err), err.Code, assistantwire.CodeMachineOffline)
			if got := ReviewRefusalRetryable(err.Code, tc.tried, tc.doubted, tc.queued, notTaken); got != tc.want {
				t.Fatalf("retryable = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRelayOriginRefusalOverRPC(t *testing.T) {
	const legacy = "manager origin attestation unavailable; resume refused"
	for name, refusal := range map[string]error{
		"legacy":  errors.New(legacy),
		"generic": &rpc.Error{Code: "internal", Message: legacy},
		"structured": &rpc.Error{Code: "assistant_start_failed", Message: "changed wording",
			Data: json.RawMessage(`{"reason":"origin_attestation_unavailable","delivered":"none"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			a, b := net.Pipe()
			manager, node := rpc.New("m", a), rpc.New("n", b)
			node.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return nil, refusal }
			var wg sync.WaitGroup
			wg.Go(func() { _ = manager.Serve(ctx, a) })
			wg.Go(func() { _ = node.Serve(ctx, b) })
			defer wg.Wait()
			defer a.Close()
			defer b.Close()
			err := manager.Call(ctx, assistantwire.DeviceAssistantSend, nil, nil)
			code, coded := ErrorCode(err)
			want, _ := ErrorCode(refusal)
			if !coded || code != want || callerror.Delivered(err) != callerror.Delivered(refusal) {
				t.Fatalf("unexpected RPC error code %q, delivery %q", code, callerror.Delivered(err))
			}
			wrapped := fmt.Errorf("send: %w", err)
			failure := classifyRelayTestError(wrapped)
			if failure != FailureOriginUnavailable || !SendNotTaken(wrapped, failure, code, assistantwire.CodeMachineOffline) {
				t.Fatalf("origin refusal classified as %d", failure)
			}
			if _, permanent := PermanentRPCError(wrapped); permanent {
				t.Fatal("origin refusal must not consume the permanent failure budget")
			}
		})
	}
	for _, err := range []error{
		&rpc.Error{Message: "quoted: " + legacy},
		&rpc.Error{Code: "busy", Message: legacy},
		&rpc.Error{Code: "assistant_start_failed", Message: legacy, Data: json.RawMessage(`{"reason":"other"}`)},
	} {
		if classifyRelayTestError(err) == FailureOriginUnavailable {
			t.Fatalf("unrelated failure mistaken for an origin refusal: %v", err)
		}
	}
	for _, err := range []error{
		errors.Join(errors.New(legacy), rpc.ErrDropped),
		&rpc.Error{Message: legacy, Data: json.RawMessage(`{"delivered":"yes"}`)},
		&rpc.Error{Code: "assistant_start_failed", Data: json.RawMessage(`{"reason":"origin_attestation_unavailable","delivered":"unknown"}`)},
	} {
		if classifyRelayTestError(err) != FailureInDoubt {
			t.Fatal("origin refusal overrode uncertain delivery evidence")
		}
	}
}
