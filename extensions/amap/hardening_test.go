package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestConcurrentInitAndReadsNoRace(t *testing.T) {
	f := newFake(t)
	a := newApp()
	a.probe = false
	a.tune = func(c *client) {
		c.base = f.srv.URL
		c.http = f.srv.Client()
		c.gap = 0
	}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets: map[string]string{keySecret: "test-key-32chars-0000000000000000"},
		Config:  json.RawMessage(`{}`),
	}}

	ctx := context.Background()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_, _ = a.init(ctx, in, nil)
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_ = a.status()
				_, _ = a.renderCard(ctx, &ext.UIRequest{})
			}
		}()
	}
	wg.Wait()
}
