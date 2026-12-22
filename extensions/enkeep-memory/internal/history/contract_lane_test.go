package history

// History lane wiring tests for the lane-specific contract adapter: the dedicated model id
// overrides the route chain via model.Request.Models, effort and the configurable
// max tokens are carried through, and the zero ceiling falls back to the lane
// default. The capture model is a synthetic double; no Hub or network is used.

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

type laneCaptureModel struct {
	reqs []model.Request
	resp model.Response
	err  error
}

func (m *laneCaptureModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.reqs = append(m.reqs, r)
	if m.err != nil {
		return model.Response{}, m.err
	}
	if m.resp.Text != "" || m.resp.Model != "" {
		return m.resp, nil
	}
	return model.Response{Text: `{"observations":[]}`, Model: "synthetic-answer-model"}, nil
}

func TestModelContractCallerLaneChainOverride(t *testing.T) {
	cap := &laneCaptureModel{}
	caller := &ModelContractCaller{
		Model:     cap,
		MaxTokens: 16384,
		LaneModel: "vendor/synth-lane-model",
		Effort:    "low",
	}
	req := ContractRequest{Step: "daily", System: "sys", UserJSON: "{}", MaxTokens: 12000}
	raw, err := caller.CallContract(context.Background(), req)
	if err != nil {
		t.Fatalf("CallContract: %v", err)
	}
	if raw == "" {
		t.Fatal("empty answer")
	}
	if len(cap.reqs) != 1 {
		t.Fatalf("model calls = %d, want 1", len(cap.reqs))
	}
	got := cap.reqs[0]
	if len(got.Models) != 1 || got.Models[0] != "vendor/synth-lane-model" {
		t.Errorf("Models = %v, want [vendor/synth-lane-model] (lane override)", got.Models)
	}
	if got.Effort != "low" {
		t.Errorf("Effort = %q, want low", got.Effort)
	}
	// The adapter's configured ceiling wins over the rendered request's fixed marker.
	if got.MaxTokens != 16384 {
		t.Errorf("MaxTokens = %d, want lane config 16384", got.MaxTokens)
	}
	if got.Step != "daily" || got.System != "sys" || got.User != "{}" {
		t.Errorf("request fields not forwarded: %+v", got)
	}
}

func TestModelContractCallerInheritsRouteWhenNoLaneModel(t *testing.T) {
	cap := &laneCaptureModel{}
	caller := &ModelContractCaller{Model: cap, MaxTokens: 8192}
	if _, err := caller.CallContract(context.Background(), ContractRequest{Step: "daily"}); err != nil {
		t.Fatal(err)
	}
	got := cap.reqs[0]
	if len(got.Models) != 0 {
		t.Errorf("empty LaneModel must leave Models unset (inherit main route), got %v", got.Models)
	}
	if got.MaxTokens != 8192 {
		t.Errorf("MaxTokens = %d, want 8192", got.MaxTokens)
	}
	if got.Effort != "" {
		t.Errorf("unset effort must stay empty, got %q", got.Effort)
	}
}

func TestModelContractCallerDefaultCeilingAndErrors(t *testing.T) {
	cap := &laneCaptureModel{}
	caller := &ModelContractCaller{Model: cap} // MaxTokens zero -> lane default 16384
	if _, err := caller.CallContract(context.Background(), ContractRequest{Step: "daily"}); err != nil {
		t.Fatal(err)
	}
	if got := cap.reqs[0].MaxTokens; got != HistoryLaneDefaultMaxTokens {
		t.Errorf("zero MaxTokens fallback = %d, want %d", got, HistoryLaneDefaultMaxTokens)
	}
	if HistoryLaneDefaultMaxTokens != 16384 {
		t.Fatalf("lane default max tokens constant = %d, want 16384", HistoryLaneDefaultMaxTokens)
	}

	if _, err := (&ModelContractCaller{}).CallContract(context.Background(), ContractRequest{}); !errors.Is(err, ErrContractModelMissing) {
		t.Errorf("nil model error = %v, want ErrContractModelMissing", err)
	}

	wantErr := errors.New("synthetic hub failure")
	errCap := &laneCaptureModel{err: wantErr}
	if _, err := (&ModelContractCaller{Model: errCap}).CallContract(context.Background(), ContractRequest{}); !errors.Is(err, wantErr) {
		t.Errorf("model error not propagated: %v", err)
	}
}
