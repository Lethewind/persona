package history

import (
	"context"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

type captureContractModel struct {
	requests []model.Request
}

func (m *captureContractModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.requests = append(m.requests, r)
	return model.Response{Text: `{"entries":[]}`}, nil
}

func TestModelContractCallerCachePolicy(t *testing.T) {
	tests := []struct {
		name     string
		step     string
		multiple bool
		want     bool
	}{
		{name: "multiple history units", step: "daily", multiple: true, want: true},
		{name: "single history unit", step: "daily", multiple: false, want: false},
		{name: "excluded short step", step: "rewrite", multiple: true, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			transport := &captureContractModel{}
			caller := &ModelContractCaller{Model: transport}
			req := ContractRequest{Step: tc.step, System: "synthetic system", UserJSON: `{}`, Multiple: tc.multiple}
			if _, err := caller.CallContract(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if len(transport.requests) != 1 {
				t.Fatalf("requests = %d, want 1", len(transport.requests))
			}
			if transport.requests[0].CacheSystem != tc.want {
				t.Fatalf("cache_system = %v, want %v", transport.requests[0].CacheSystem, tc.want)
			}
		})
	}
}
