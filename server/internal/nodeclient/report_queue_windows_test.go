//go:build windows

package nodeclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsReportStorageReadOnlyErrors(t *testing.T) {
	for _, err := range []error{
		os.ErrPermission,
		syscall.EROFS,
		windows.ERROR_ACCESS_DENIED,
		windows.ERROR_WRITE_PROTECT,
		&os.PathError{Op: "open", Path: `C:\Users\example\.persona\report-outbox\.pending-1`, Err: windows.ERROR_ACCESS_DENIED},
		&os.PathError{Op: "mkdir", Path: `C:\Users\example\.persona\report-outbox`, Err: windows.ERROR_WRITE_PROTECT},
	} {
		if !reportStorageReadOnly(err) {
			t.Fatalf("reportStorageReadOnly(%v) = false, want true", err)
		}
	}
	for _, err := range []error{
		nil,
		windows.ERROR_DISK_FULL,
		windows.ERROR_FILE_EXISTS,
		windows.ERROR_PATH_NOT_FOUND,
		errors.New("generic failure"),
	} {
		if reportStorageReadOnly(err) {
			t.Fatalf("reportStorageReadOnly(%v) = true, want false", err)
		}
	}
}

func TestWindowsRetryReadonlyToolDialPolicy(t *testing.T) {
	// Non-node.sock paths and non-permission errors must fail immediately without waiting.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := retryReadonlyToolDial(ctx, filepath.Join(t.TempDir(), "other.sock"), Request{Kind: ReportSubmit, Name: "report_to_supervisor"}, windows.WSAEACCES); !errors.Is(err, windows.WSAEACCES) {
		t.Fatalf("unexpected error for non-node socket: %v", err)
	}
	if _, err := retryReadonlyToolDial(ctx, filepath.Join(t.TempDir(), "node.sock"), Request{Kind: ReportSubmit, Name: "report_to_supervisor"}, windows.WSAECONNREFUSED); !errors.Is(err, windows.WSAECONNREFUSED) {
		t.Fatalf("unexpected error for connection refused: %v", err)
	}
	if !ReadonlyToolRetryableRequest(Request{Kind: ReportSubmit, Name: "report_to_supervisor"}) {
		t.Fatal("report.submit for report_to_supervisor must be retryable on Windows WSAEACCES")
	}
	if ReadonlyToolRetryableRequest(Request{Kind: ReportSubmit, Name: "task_spawn"}) {
		t.Fatal("report.submit for non-report tool must not be retryable")
	}
}
