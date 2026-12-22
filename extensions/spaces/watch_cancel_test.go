package main

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// A reconnect can cancel a watcher while Changed is waiting for the store.
type cancelDuringCheck struct {
	kernel.Storage
	cancel context.CancelFunc
}

func (s cancelDuringCheck) Changed() bool {
	s.cancel()
	return true
}

func TestCanceledCheckDoesNotInvalidate(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hub := &fakeHub{got: make(chan string, 1)}
	watch(ctx, cancelDuringCheck{cancel: cancel}, hub, time.Millisecond)
	select {
	case <-hub.got:
		t.Fatal("canceled watcher invalidated the replacement UI")
	default:
	}
}
