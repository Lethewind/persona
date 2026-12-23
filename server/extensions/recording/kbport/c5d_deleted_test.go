package kbport

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// TestC5dDeletedClassificationIsExact pins the host bridge contract: only the
// explicit 410 + recording_deleted pair is a tombstone. Ordinary missing
// records, expired transcripts, unrelated 410s and unavailable KBs keep their
// own classifications.
func TestC5dDeletedClassificationIsExact(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		code       string
		message    string
		wantDelete bool
		wantKB     kbdoc.ErrorCode
	}{
		{
			name: "explicit tombstone", status: http.StatusGone, code: "recording_deleted",
			message: "recording was deleted", wantDelete: true,
		},
		{
			name: "deleted code with ordinary missing status", status: http.StatusNotFound, code: "recording_deleted",
			message: "recording was deleted", wantDelete: false,
		},
		{
			name: "gone status with legacy deleted code", status: http.StatusGone, code: "deleted",
			message: "record was removed", wantDelete: false,
		},
		{
			name: "message cannot promote ordinary missing", status: http.StatusNotFound, code: "not_found",
			message: "domain was deleted", wantDelete: false, wantKB: kbdoc.CodeNotFound,
		},
		{
			name: "expired is not deleted", status: http.StatusGone, code: "expired",
			message: "recording has expired", wantDelete: false,
		},
		{
			name: "transcript conflict is not deleted", status: http.StatusConflict, code: "conflict",
			message: "recording transcript has expired", wantDelete: false, wantKB: kbdoc.CodeConflict,
		},
		{
			name: "unavailable is not missing", status: http.StatusServiceUnavailable, code: string(kbdoc.CodeUnavailable),
			message: "knowledge base is read-only or unavailable", wantDelete: false, wantKB: kbdoc.CodeUnavailable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := newTestBridge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeBridgeError(w, tc.status, tc.code, tc.message)
			}))
			_, err := client.ReadSnapshot(context.Background(), "11111111-1111-4111-8111-111111111111")
			ae := AsError(err)
			if ae == nil {
				t.Fatalf("error = %v, want *Error", err)
			}
			if ae.Status() != tc.status || ae.Code() != tc.code {
				t.Fatalf("status/code = %d/%q, want %d/%q", ae.Status(), ae.Code(), tc.status, tc.code)
			}
			if ae.Deleted() != tc.wantDelete {
				t.Fatalf("Deleted() = %v, want %v", ae.Deleted(), tc.wantDelete)
			}
			if got := kbdoc.ErrorCodeOf(err); got != tc.wantKB {
				t.Fatalf("kbdoc code = %q, want %q (err=%v)", got, tc.wantKB, err)
			}
			if tc.wantDelete && errors.Unwrap(ae) != nil {
				t.Fatalf("deleted bridge error must unwrap to nil, got %v", errors.Unwrap(ae))
			}
		})
	}
}

func TestC5dDeletedErrorNilSafety(t *testing.T) {
	var nilErr *Error
	if nilErr.Deleted() {
		t.Fatal("nil Error must not be deleted")
	}
	if got := nilErr.Unwrap(); got != nil {
		t.Fatalf("nil Error unwrap = %v, want nil", got)
	}

	// A response with an unclassified code has no docErr. Unwrap must return a
	// nil error interface, not a typed nil *kbdoc.Error.
	e := &Error{status: http.StatusGone, code: "recording_deleted"}
	if got := e.Unwrap(); got != nil {
		t.Fatalf("Unwrap() = %#v, want nil error interface", got)
	}
}
