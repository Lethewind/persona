package rpc

import (
	"context"
	"encoding/json"
	"io"
	"sync/atomic"
	"testing"
)

func TestEnvelopeFieldWithEpochJSONValidity(t *testing.T) {
	trace := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	lineage := LineageID("wf.123")
	cases := []struct {
		name    string
		trace   string
		lineage LineageID
		epoch   int64
	}{
		{"plain", "", "", 0},
		{"epoch_only", "", "", 7},
		{"trace_and_epoch", trace, "", 12},
		{"lineage_and_epoch", "", lineage, 19},
		{"all_headers", trace, lineage, 42},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := New("c", io.Discard)
			line, err := p.prepareCallWithHeader("c1", "session.send", tc.trace, tc.lineage, tc.epoch, map[string]int{"x": 1})
			if err != nil {
				t.Fatalf("prepareCallWithHeader: %v", err)
			}
			var got message
			if !unmarshalOwned(line[:len(line)-1], &got) {
				t.Fatalf("unmarshalOwned returned false for %q", string(line))
			}
			if got.ID != "c1" || got.Method != "session.send" || got.Trace != tc.trace || got.Lineage != tc.lineage || got.Epoch != tc.epoch {
				t.Fatalf("decoded = %+v, want trace=%q lineage=%q epoch=%d", got, tc.trace, tc.lineage, tc.epoch)
			}
			var params map[string]int
			if err := json.Unmarshal(got.Params, &params); err != nil || params["x"] != 1 {
				t.Fatalf("params = %s, err = %v", string(got.Params), err)
			}
		})
	}
}

func TestPeerCallEpochAndAcceptEpochRoundTrip(t *testing.T) {
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	t.Cleanup(func() {
		_ = ar.Close()
		_ = aw.Close()
		_ = br.Close()
		_ = bw.Close()
	})

	var curEpoch atomic.Int64
	curEpoch.Store(9)

	client := New("c", aw)
	client.CallEpoch = curEpoch.Load
	server := New("s", bw)
	server.AcceptEpoch = true

	var gotCallEpoch atomic.Int64
	server.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		gotCallEpoch.Store(CallerEpoch(ctx))
		return map[string]int64{"seen": CallerEpoch(ctx)}, nil
	}
	eventEpochCh := make(chan int64, 1)
	server.OnEventContext = func(ctx context.Context, event string, params json.RawMessage) {
		eventEpochCh <- CallerEpoch(ctx)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = client.Serve(ctx, ar) }()
	go func() { _ = server.Serve(ctx, br) }()

	// Peer.CallEpoch propagates dynamic epoch values.
	var reply struct {
		Seen int64 `json:"seen"`
	}
	if err := client.Call(ctx, "session.send", map[string]string{"text": "hi"}, &reply); err != nil {
		t.Fatalf("Call #1: %v", err)
	}
	if reply.Seen != 9 || gotCallEpoch.Load() != 9 {
		t.Fatalf("Call #1 epoch = (%d, %d), want 9", reply.Seen, gotCallEpoch.Load())
	}

	// Context WithEpoch overrides Peer.CallEpoch.
	if err := client.Call(WithEpoch(ctx, 15), "session.send", map[string]string{"text": "hi2"}, &reply); err != nil {
		t.Fatalf("Call #2: %v", err)
	}
	if reply.Seen != 15 {
		t.Fatalf("Call #2 epoch = %d, want 15", reply.Seen)
	}

	// NotifyContext carries CallEpoch as well.
	curEpoch.Store(21)
	if err := client.NotifyContext(ctx, "node.ping", map[string]int{"n": 1}); err != nil {
		t.Fatalf("NotifyContext: %v", err)
	}
	if evEpoch := <-eventEpochCh; evEpoch != 21 {
		t.Fatalf("event epoch = %d, want 21", evEpoch)
	}

	// Separate server with AcceptEpoch=false ignores wire epoch without mutating a live Peer.
	ar2, bw2 := io.Pipe()
	br2, aw2 := io.Pipe()
	t.Cleanup(func() {
		_ = ar2.Close()
		_ = aw2.Close()
		_ = br2.Close()
		_ = bw2.Close()
	})
	client2 := New("c2", aw2)
	client2.CallEpoch = curEpoch.Load
	server2 := New("s2", bw2)
	server2.AcceptEpoch = false
	server2.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return map[string]int64{"seen": CallerEpoch(ctx)}, nil
	}
	go func() { _ = client2.Serve(ctx, ar2) }()
	go func() { _ = server2.Serve(ctx, br2) }()
	if err := client2.Call(ctx, "session.send", map[string]string{"text": "hi3"}, &reply); err != nil {
		t.Fatalf("Call #3: %v", err)
	}
	if reply.Seen != 0 {
		t.Fatalf("AcceptEpoch=false saw epoch %d, want 0", reply.Seen)
	}
}
