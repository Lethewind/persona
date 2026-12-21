package outboundstyle

import (
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDrainNegotiation(t *testing.T) {
	for _, init := range []*ext.Init{nil, {}} {
		program := Program()
		if _, err := program.Init(t.Context(), init, nil); err != nil {
			t.Fatal(err)
		}
		_, err := program.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
		var coded *ext.Error
		if !errors.As(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
			t.Fatalf("unnegotiated drain: %v", err)
		}
	}
}

func TestDrainDuringPreparation(t *testing.T) {
	program := Program()
	host := exttest.Start(t, Manifest, exttest.Serve(t, program))
	var calls atomic.Int32
	host.Answer("model.complete", func(json.RawMessage) (any, error) {
		// Keep the model request in flight until the real gate has answered.
		if calls.Add(1) == 1 {
			active, err := program.Drain(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
			if err != nil || active.SafeToCutover || active.Drained {
				t.Errorf("active model call: %+v %v", active, err)
			}
		}
		return wire.ModelCompleteResult{Text: "Please confirm the rollout window before Friday.", Model: "fixture-model", StopReason: "end_turn", Usage: wire.ModelUsage{Requests: 1}}, nil
	})
	prepare := func() wire.OutboundPrepareResult {
		t.Helper()
		var result wire.OutboundPrepareResult
		if err := host.Call("outbound.prepare", wire.OutboundPrepareParams{Surface: surfaceMessage, Purpose: "review", Channel: "im", Origin: "main", Audience: "executive", PrivacyScope: "external_shared", Text: "Please   confirm the rollout window and review the release plan before Friday.", RecipientCount: 1, Lang: "en"}, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	prepare()
	var status wire.DrainResult
	if err := host.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionStatus}, &status); err != nil || !status.SafeToCutover || !status.Drained {
		t.Fatalf("after first completion: %+v %v", status, err)
	}
	paused := prepare()
	if calls.Load() != 1 || paused.Model != "" || paused.Text != "Please confirm the rollout window and review the release plan before Friday." || !slices.Contains(paused.GuardCodes, "style.whitespace") {
		t.Fatalf("paused preparation: %+v calls=%d", paused, calls.Load())
	}
	var resumed wire.DrainResult
	if err := host.Call(wire.MethodDrain, wire.DrainParams{Action: wire.DrainActionResume}, &resumed); err != nil || !resumed.Resumed {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
	prepare()
	if calls.Load() != 2 {
		t.Fatalf("model calls after resume: %d", calls.Load())
	}
}
