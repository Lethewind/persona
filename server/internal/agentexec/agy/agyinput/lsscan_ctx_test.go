package agyinput

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A context already cancelled before the walk must surface ctx.Err() instead of a
// nil error over an empty scan. The empty scan alone reads as None() (no agy
// command); the error is what tells the caller the reading is incomplete.
func TestScanProcessTreeAtAlreadyCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	scan, err := ScanProcessTreeAt(ctx, []int{1}, nil, func(int) map[string]string {
		t.Fatal("procEnv must not run once the context is cancelled")
		return nil
	}, time.Now())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	_ = scan
}

// Cancellation arriving while the walk is mid-tree must propagate ctx.Err() at the
// next breadth-first step. The partial scan has no command and no unread mark, so
// returning it with a nil error would make the caller report the pane as exited.
func TestScanProcessTreeAtCancelledMidWalk(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	children := map[int][]int{1: {2}}
	envCalls := 0
	procEnv := func(pid int) map[string]string {
		envCalls++
		if pid == 1 {
			cancel() // cancel after the root is read, before its child is visited
		}
		return map[string]string{} // readable but names no language server
	}
	scan, err := ScanProcessTreeAt(ctx, []int{1}, children, procEnv, time.Now())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if envCalls != 1 {
		t.Fatalf("procEnv calls = %d, want only the root before cancellation", envCalls)
	}
	if scan.Commands() != 0 {
		t.Fatalf("partial scan commands = %d, want 0", scan.Commands())
	}
}

// The uncancelled walk of a fully readable empty tree is the genuine "no process"
// reading: nil error and None() true. Callers may trust None() only when err is nil.
func TestScanProcessTreeAtCompleteEmptyIsNone(t *testing.T) {
	children := map[int][]int{1: {2}}
	env := func(int) map[string]string { return map[string]string{} }
	scan, err := ScanProcessTreeAt(context.Background(), []int{1}, children, env, time.Now())
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if !scan.None() {
		t.Fatal("a fully read tree with no command must be None()")
	}
}

// ScanProcessTree (the time.Now wrapper) keeps the same error contract.
func TestScanProcessTreePropagatesCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ScanProcessTree(ctx, []int{1}, nil, func(int) map[string]string { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("ScanProcessTree err = %v, want context.Canceled", err)
	}
}
