package sessionexec

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestUncertainPreservesRPCCodeAndMergesData(t *testing.T) {
	originalData := json.RawMessage(`{"retryable":true,"detail":"pane busy"}`)
	err := Uncertain(&rpc.Error{Code: "pane_write_timeout", Message: "typing timed out", Data: originalData})

	var coded *rpc.Error
	if !errors.As(err, &coded) {
		t.Fatalf("Uncertain(%T) did not return an RPC error: %v", err, err)
	}
	if coded.Code != "pane_write_timeout" {
		t.Fatalf("code = %q, want original pane_write_timeout", coded.Code)
	}
	if coded.Message != "typing timed out" {
		t.Fatalf("message = %q, want original message", coded.Message)
	}
	if got := DeliveredOf(coded); got != DeliveredUnknown {
		t.Fatalf("delivered = %q, want unknown", got)
	}
	var fields map[string]any
	if err := json.Unmarshal(coded.Data, &fields); err != nil {
		t.Fatalf("merged data is not JSON: %v", err)
	}
	if fields["retryable"] != true || fields["detail"] != "pane busy" {
		t.Fatalf("original data was not preserved: %s", coded.Data)
	}
	if string(originalData) != `{"retryable":true,"detail":"pane busy"}` {
		t.Fatalf("original data was mutated: %s", originalData)
	}
}

func TestUncertainCodedFailureWithoutObjectData(t *testing.T) {
	for _, data := range []json.RawMessage{nil, json.RawMessage(`not-json`), json.RawMessage(`null`)} {
		err := Uncertain(&rpc.Error{Code: "transport_timeout", Message: "timeout", Data: data})
		var coded *rpc.Error
		if !errors.As(err, &coded) || coded.Code != "transport_timeout" || DeliveredOf(coded) != DeliveredUnknown {
			t.Fatalf("Uncertain(data=%s) = %+v, want coded unknown delivery", data, err)
		}
	}
}

func TestOncePreservesCodedFailureOnCachedRetry(t *testing.T) {
	var deliveries Deliveries
	first := &rpc.Error{Code: "runtime_write_timeout", Message: "late write"}
	got := deliveries.Once("coded-1", func() error { return first })
	var coded *rpc.Error
	if !errors.As(got, &coded) || coded.Code != "runtime_write_timeout" || DeliveredOf(coded) != DeliveredUnknown {
		t.Fatalf("first Once error = %+v, want coded unknown", got)
	}
	retry := deliveries.Once("coded-1", func() error { t.Fatal("replayed an uncertain send"); return nil })
	if !errors.As(retry, &coded) || coded.Code != "runtime_write_timeout" || DeliveredOf(coded) != DeliveredUnknown {
		t.Fatalf("cached retry error = %+v, want coded unknown", retry)
	}
}
