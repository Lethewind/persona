//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestStateDigestRejectsFIFOStateFile(t *testing.T) {
	fifoStateDir, _, fifoOutDir := makeTestDirs(t)
	fifoPath := filepath.Join(fifoStateDir, "state.json")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	fifoOut := filepath.Join(fifoOutDir, "fifo.json")
	done := make(chan error, 1)
	go func() {
		done <- stateDigestCmd([]string{"-state", fifoStateDir, "-day", "2026-12-05", "-exec-day", "2026-12-09", "-out", fifoOut})
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected error when state.json is a FIFO")
		}
	case <-time.After(1500 * time.Millisecond):
		if wf, werr := os.OpenFile(fifoPath, os.O_WRONLY, 0); werr == nil {
			_ = wf.Close()
		}
		<-done
		t.Fatal("stateDigestCmd blocked on FIFO state.json instead of rejecting before open")
	}
	if _, serr := os.Lstat(fifoOut); !os.IsNotExist(serr) {
		t.Fatal("output file must not exist when state.json is a FIFO")
	}
}
