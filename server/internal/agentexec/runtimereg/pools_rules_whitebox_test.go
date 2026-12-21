package runtimereg_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/runtimereg"
)

// TestCleanRuntimePoolsBoundsTheReport is the moved bounds case from the node
// root package (runtime_pools_test.go): the report is trimmed to the cap and
// names are whitespace-trimmed. The nil-registry half stayed in the root
// package because it drives the root registry receiver.
func TestCleanRuntimePoolsBoundsTheReport(t *testing.T) {
	in := make([]runtimereg.PoolReport, runtimereg.MaxPoolReports+3)
	for i := range in {
		in[i] = runtimereg.PoolReport{Name: " p ", Limit: 1}
	}
	out := runtimereg.CleanPoolReports(in)
	if len(out) != runtimereg.MaxPoolReports || out[0].Name != "p" {
		t.Fatalf("clean = %+v", out)
	}
}

// TestCleanPoolReportsValidatesEachField pins the well-formedness predicate the
// node event path relied on: a non-empty bounded name, a positive limit and
// non-negative counts. Every accepted record survives; every rejected one does
// not.
func TestCleanPoolReportsValidatesEachField(t *testing.T) {
	good := runtimereg.PoolReport{Name: "shared", Limit: 4, Busy: 1, Waiting: 2}
	if got := runtimereg.CleanPoolReports([]runtimereg.PoolReport{good}); len(got) != 1 || got[0] != good {
		t.Fatalf("well-formed pool dropped or changed: %+v", got)
	}
	for _, bad := range []runtimereg.PoolReport{
		{Name: "", Limit: 1},
		{Name: "   ", Limit: 1},
		{Name: string(make([]byte, runtimereg.MaxPoolNameLength+1)), Limit: 1},
		{Name: "p", Limit: 0},
		{Name: "p", Limit: -1},
		{Name: "p", Limit: 1, Busy: -1},
		{Name: "p", Limit: 1, Waiting: -1},
	} {
		if got := runtimereg.CleanPoolReports([]runtimereg.PoolReport{bad}); len(got) != 0 {
			t.Fatalf("malformed pool %+v was kept: %+v", bad, got)
		}
	}
}
