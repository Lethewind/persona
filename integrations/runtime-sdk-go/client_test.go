package runtimesdk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type pingRequest struct {
	Value string `json:"value"`
}

type pingResult struct {
	Echo string `json:"echo"`
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func sampleDescriptor() DriverDescriptor {
	return DriverDescriptor{
		Version:     DescriptorVersion,
		Family:      DriverFamilyClaude,
		Protocol:    DriverProtocolACP,
		ExtID:       "acme/example-driver",
		RuntimeID:   "example-driver",
		DisplayName: "Example Driver",
		Aliases:     []string{"example"},
		PermissionModes: []DriverPermissionMode{
			DriverPermissionModeDefault,
			DriverPermissionModeBypass,
		},
		EffortLevels:  []DriverEffortLevel{DriverEffortLow, DriverEffortHigh},
		DefaultEffort: DriverEffortLow,
		Uses: &DriverUses{
			InteractiveSession: true,
			ModelDiscovery:     true,
			ModelInvocation:    true,
			HealthProbe:        true,
		},
		Takeover: &DriverTakeover{
			Supported: true,
			Kind:      DriverTakeoverDriver,
		},
	}
}

func TestClientHelloAndDriverSPIConformance(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{
		Features:     []string{FeaturePreferRunning, FeatureKeepSessions, FeatureDriverSPI},
		KeepSessions: []string{"s-keep-1"},
	})

	desc := sampleDescriptor()
	hubChanges := make(chan bool, 4)

	client, err := NewClient(Config{
		Runtime:    "example-driver",
		Name:       "Example Driver",
		Version:    "1.0.0",
		SocketPath: node.socketPath,
		Descriptor: &desc,
		DriverSPI: &DriverSPIHandlers{
			Health: func(_ context.Context, req DriverHealthRequest) (DriverHealthResult, error) {
				return DriverHealthResult{OK: true, Version: "1.0.0", Detail: req.Launcher}, nil
			},
			Models: func(_ context.Context, req DriverModelsRequest) (DriverModelsResult, error) {
				return DriverModelsResult{
					Models: []DriverModelInfo{
						{ID: "model-a", Name: "Model A", Efforts: []DriverEffortLevel{DriverEffortLow, DriverEffortHigh}},
					},
					DefaultModel: "model-a",
				}, nil
			},
			Invoke: func(_ context.Context, req DriverInvokeRequest) (DriverInvokeResult, error) {
				return DriverInvokeResult{OK: true, Model: req.Model, Text: "reply:" + req.Prompt}, nil
			},
			Takeover: func(_ context.Context, req DriverTakeoverRequest) (DriverTakeoverResult, error) {
				return DriverTakeoverResult{OK: true, SessionID: req.SessionID, Token: "tok-1"}, nil
			},
		},
		OnHub: func(connected bool) {
			hubChanges <- connected
		},
		BaseRetry: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	helloReq, err := node.WaitHello(ctx)
	if err != nil {
		t.Fatalf("WaitHello: %v", err)
	}
	if !helloReq.Caps.DriverSPI {
		t.Fatalf("expected caps.driver_spi=true in runtime.hello")
	}
	if helloReq.Driver == nil || helloReq.Driver.DisplayName != "Example Driver" {
		t.Fatalf("unexpected hello driver descriptor: %+v", helloReq.Driver)
	}

	helloResp, err := client.WaitReady(ctx)
	if err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	if !helloResp.HasFeature(FeatureDriverSPI) || !client.SupportsDriverSPI() {
		t.Fatalf("expected driver_spi support after hello")
	}
	if !client.HubConnected() {
		t.Fatalf("expected HubConnected=true")
	}
	if !reflect.DeepEqual(client.KeptSessions(), []string{"s-keep-1"}) {
		t.Fatalf("KeptSessions = %v, want [s-keep-1]", client.KeptSessions())
	}

	// Consume initial OnHub(true).
	select {
	case v := <-hubChanges:
		if !v {
			t.Fatalf("initial OnHub = false, want true")
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for initial OnHub")
	}

	// Node -> Runtime: driver.descriptor
	var descRes DriverDescriptorResult
	if err := node.CallClient(ctx, MethodDriverDescriptor, nil, &descRes); err != nil {
		t.Fatalf("driver.descriptor: %v", err)
	}
	if !reflect.DeepEqual(descRes.Descriptor, desc) {
		t.Fatalf("driver.descriptor mismatch:\ngot:  %+v\nwant: %+v", descRes.Descriptor, desc)
	}

	// Node -> Runtime: driver.health
	var healthRes DriverHealthResult
	if err := node.CallClient(ctx, MethodDriverHealth, DriverHealthRequest{Launcher: "example"}, &healthRes); err != nil {
		t.Fatalf("driver.health: %v", err)
	}
	if !healthRes.OK || healthRes.Detail != "example" {
		t.Fatalf("unexpected driver.health result: %+v", healthRes)
	}

	// Node -> Runtime: driver.models
	var modelsRes DriverModelsResult
	if err := node.CallClient(ctx, MethodDriverModels, DriverModelsRequest{Refresh: true}, &modelsRes); err != nil {
		t.Fatalf("driver.models: %v", err)
	}
	if len(modelsRes.Models) != 1 || modelsRes.Models[0].ID != "model-a" {
		t.Fatalf("unexpected driver.models result: %+v", modelsRes)
	}

	// Node -> Runtime: driver.invoke
	var invokeRes DriverInvokeResult
	if err := node.CallClient(ctx, MethodDriverInvoke, DriverInvokeRequest{Model: "model-a", Prompt: "hi"}, &invokeRes); err != nil {
		t.Fatalf("driver.invoke: %v", err)
	}
	if !invokeRes.OK || invokeRes.Text != "reply:hi" {
		t.Fatalf("unexpected driver.invoke result: %+v", invokeRes)
	}

	// Node -> Runtime: driver.takeover
	var takeoverRes DriverTakeoverResult
	if err := node.CallClient(ctx, MethodDriverTakeover, DriverTakeoverRequest{Action: DriverTakeoverPrepare, SessionID: "s1"}, &takeoverRes); err != nil {
		t.Fatalf("driver.takeover: %v", err)
	}
	if !takeoverRes.OK || takeoverRes.Token != "tok-1" {
		t.Fatalf("unexpected driver.takeover result: %+v", takeoverRes)
	}

	// Runtime -> Node: PublishDescriptor pushes driver.descriptor.changed and updates driver.descriptor.
	updated := desc.Clone()
	updated.DisplayName = "Example Driver v2"
	if err := client.PublishDescriptor(updated); err != nil {
		t.Fatalf("PublishDescriptor: %v", err)
	}
	ev, err := node.WaitEvent(ctx, EventDriverDescriptorChanged)
	if err != nil {
		t.Fatalf("WaitEvent(driver.descriptor.changed): %v", err)
	}
	var changed DriverDescriptorChangedEvent
	if err := json.Unmarshal(ev.Params, &changed); err != nil {
		t.Fatalf("decode driver.descriptor.changed: %v", err)
	}
	if changed.Descriptor.DisplayName != "Example Driver v2" {
		t.Fatalf("changed descriptor display_name = %q, want Example Driver v2", changed.Descriptor.DisplayName)
	}
	if err := node.CallClient(ctx, MethodDriverDescriptor, nil, &descRes); err != nil {
		t.Fatalf("driver.descriptor after publish: %v", err)
	}
	if descRes.Descriptor.DisplayName != "Example Driver v2" {
		t.Fatalf("post-publish driver.descriptor = %q, want Example Driver v2", descRes.Descriptor.DisplayName)
	}

	// Node -> Runtime: runtime.hub and runtime.keep notifications.
	hubDown := false
	if err := node.NotifyClient(EventRuntimeHub, RuntimeHubEvent{Connected: &hubDown}); err != nil {
		t.Fatalf("NotifyClient(runtime.hub): %v", err)
	}
	select {
	case v := <-hubChanges:
		if v {
			t.Fatalf("expected OnHub(false)")
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for OnHub(false)")
	}
	if client.HubConnected() {
		t.Fatalf("expected HubConnected()=false")
	}

	if err := node.NotifyClient(EventRuntimeKeep, RuntimeKeepEvent{Sessions: []string{"s-a", "s-b"}}); err != nil {
		t.Fatalf("NotifyClient(runtime.keep): %v", err)
	}
	// Trigger a round-trip request so the prior event is guaranteed processed in order on the reader goroutine.
	if err := node.CallClient(ctx, MethodDriverHealth, DriverHealthRequest{}, &healthRes); err != nil {
		t.Fatalf("sync call: %v", err)
	}
	if !reflect.DeepEqual(client.KeptSessions(), []string{"s-a", "s-b"}) {
		t.Fatalf("KeptSessions = %v, want [s-a s-b]", client.KeptSessions())
	}
}

func TestClientLegacyNodeWithoutDriverSPI(t *testing.T) {
	ctx := testCtx(t)
	// Legacy node: omits "driver_spi" from runtime.hello features.
	node := startFakeNode(t, fakeNodeOptions{
		Features: []string{FeaturePreferRunning, FeatureSessionLive},
		OnRequest: func(_ context.Context, method string, params json.RawMessage) (any, error) {
			if method == "custom.ping" {
				var req pingRequest
				if err := json.Unmarshal(params, &req); err != nil {
					return nil, err
				}
				return pingResult{Echo: req.Value}, nil
			}
			return nil, NewRPCError(ErrCodeUnsupported, "unexpected "+method, nil)
		},
	})

	desc := sampleDescriptor()
	client, err := NewClient(Config{
		Runtime:    "legacy-compat",
		SocketPath: node.socketPath,
		Descriptor: &desc,
		BaseRetry:  20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	if client.SupportsDriverSPI() {
		t.Fatalf("expected SupportsDriverSPI()=false on legacy node")
	}

	// All outbound driver.* calls and events must fail locally with ErrDriverSPIUnsupported
	// and never write a single driver.* frame on the wire.
	if err := client.PublishDescriptor(desc); !errors.Is(err, ErrDriverSPIUnsupported) || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("PublishDescriptor err = %v, want ErrDriverSPIUnsupported", err)
	}
	if err := client.Notify(EventDriverDescriptorChanged, DriverDescriptorChangedEvent{Descriptor: desc}); !errors.Is(err, ErrDriverSPIUnsupported) {
		t.Fatalf("Notify(driver.*) err = %v, want ErrDriverSPIUnsupported", err)
	}
	var out DriverHealthResult
	if err := client.Call(ctx, MethodDriverHealth, DriverHealthRequest{}, &out); !errors.Is(err, ErrDriverSPIUnsupported) {
		t.Fatalf("Call(driver.*) err = %v, want ErrDriverSPIUnsupported", err)
	}

	// Standard non-driver RPC and events continue to work normally.
	var pingRes pingResult
	if err := client.Call(ctx, "custom.ping", pingRequest{Value: "ok"}, &pingRes); err != nil {
		t.Fatalf("standard Call failed on legacy node: %v", err)
	}
	if pingRes.Echo != "ok" {
		t.Fatalf("ping echo = %q, want ok", pingRes.Echo)
	}
	if sent, err := client.PushSessions([]SessionRow{{SessionID: "s1", Status: "idle"}}, nil); err != nil || !sent {
		t.Fatalf("PushSessions on legacy node: sent=%v err=%v", sent, err)
	}
	if _, err := node.WaitEvent(ctx, EventRuntimeSessions); err != nil {
		t.Fatalf("WaitEvent(runtime.sessions): %v", err)
	}

	// Critical invariant: zero driver.* frames ever hit the legacy node wire.
	if n := node.DriverFramesReceived(); n != 0 {
		t.Fatalf("legacy node received %d driver.* wire frames, want 0", n)
	}
}

func TestClientLegacyRuntimeWithoutDriverSPICap(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{
		Features: []string{FeaturePreferRunning, FeatureDriverSPI},
	})

	client, err := NewClient(Config{
		Runtime:    "plain-runtime",
		SocketPath: node.socketPath,
		BaseRetry:  20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	helloReq, err := node.WaitHello(ctx)
	if err != nil {
		t.Fatalf("WaitHello: %v", err)
	}
	if helloReq.Caps.DriverSPI || helloReq.Driver != nil {
		t.Fatalf("plain runtime should not advertise driver_spi or descriptor: caps=%+v driver=%+v", helloReq.Caps, helloReq.Driver)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	var descRes DriverDescriptorResult
	err = node.CallClient(ctx, MethodDriverDescriptor, nil, &descRes)
	if ErrorCode(err) != ErrCodeUnsupported {
		t.Fatalf("driver.descriptor on plain runtime err = %v, want code unsupported", err)
	}
	var healthRes DriverHealthResult
	err = node.CallClient(ctx, MethodDriverHealth, DriverHealthRequest{}, &healthRes)
	if ErrorCode(err) != ErrCodeUnsupported {
		t.Fatalf("driver.health on plain runtime err = %v, want code unsupported", err)
	}
}

func TestClientDisconnectReconnectAndInFlightFailClosed(t *testing.T) {
	ctx := testCtx(t)
	inFlightStarted := make(chan struct{}, 1)
	blockSlow := make(chan struct{})
	t.Cleanup(func() { close(blockSlow) })

	node := startFakeNode(t, fakeNodeOptions{
		OnRequest: func(reqCtx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "slow.op":
				select {
				case inFlightStarted <- struct{}{}:
				default:
				}
				select {
				case <-blockSlow:
					return pingResult{Echo: "late"}, nil
				case <-reqCtx.Done():
					return nil, reqCtx.Err()
				}
			case "fast.ping":
				return pingResult{Echo: "pong"}, nil
			default:
				return nil, NewRPCError(ErrCodeUnsupported, "unexpected "+method, nil)
			}
		},
	})

	disconnected := make(chan error, 4)
	client, err := NewClient(Config{
		Runtime:    "reconnect-driver",
		SocketPath: node.socketPath,
		BaseRetry:  15 * time.Millisecond,
		MaxRetry:   50 * time.Millisecond,
		OnDisconnect: func(err error) {
			disconnected <- err
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	firstHello, err := node.WaitHello(ctx)
	if err != nil {
		t.Fatalf("first WaitHello: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("first WaitReady: %v", err)
	}

	// Push an initial session snapshot before disconnect.
	rows := []SessionRow{{SessionID: "s-1", Status: "working"}}
	if sent, err := client.PushSessions(rows, nil); err != nil || !sent {
		t.Fatalf("initial PushSessions: sent=%v err=%v", sent, err)
	}
	if _, err := node.WaitEvent(ctx, EventRuntimeSessions); err != nil {
		t.Fatalf("WaitEvent initial sessions: %v", err)
	}

	// Start an in-flight RPC call, wait until the node receives it, then drop the socket.
	callErrCh := make(chan error, 1)
	go func() {
		var res pingResult
		callErrCh <- client.Call(ctx, "slow.op", pingRequest{Value: "wait"}, &res)
	}()
	select {
	case <-inFlightStarted:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for slow.op to reach node")
	}

	node.DropActive()

	// In-flight call MUST fail closed with ErrClosed.
	select {
	case err := <-callErrCh:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("in-flight Call err = %v, want ErrClosed", err)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for in-flight Call to fail closed")
	}

	// OnDisconnect must fire.
	select {
	case <-disconnected:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for OnDisconnect")
	}

	// Client automatically reconnects with the exact same instance ID.
	secondHello, err := node.WaitHello(ctx)
	if err != nil {
		t.Fatalf("second WaitHello after reconnect: %v", err)
	}
	if secondHello.Instance != firstHello.Instance || secondHello.Instance == "" {
		t.Fatalf("instance changed across reconnect: first=%q second=%q", firstHello.Instance, secondHello.Instance)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady after reconnect: %v", err)
	}

	// Post-reconnect RPC works, and identical PushSessions is NOT suppressed because reconnect reset state.
	var res pingResult
	if err := client.Call(ctx, "fast.ping", nil, &res); err != nil || res.Echo != "pong" {
		t.Fatalf("post-reconnect fast.ping: res=%+v err=%v", res, err)
	}
	if sent, err := client.PushSessions(rows, nil); err != nil || !sent {
		t.Fatalf("post-reconnect PushSessions should re-emit: sent=%v err=%v", sent, err)
	}
	if _, err := node.WaitEvent(ctx, EventRuntimeSessions); err != nil {
		t.Fatalf("WaitEvent post-reconnect sessions: %v", err)
	}
}

func TestClientTimeoutAndCancellationPropagation(t *testing.T) {
	ctx := testCtx(t)
	nodeHandlerCancelled := make(chan struct{}, 1)
	nodeHandlerStarted := make(chan struct{}, 1)

	node := startFakeNode(t, fakeNodeOptions{
		OnRequest: func(reqCtx context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "hang.op" {
				nodeHandlerStarted <- struct{}{}
				<-reqCtx.Done()
				nodeHandlerCancelled <- struct{}{}
				return nil, reqCtx.Err()
			}
			return nil, NewRPCError(ErrCodeUnsupported, method, nil)
		},
	})

	driverHandlerStarted := make(chan struct{}, 1)
	driverHandlerCancelled := make(chan struct{}, 1)

	client, err := NewClient(Config{
		Runtime:    "cancel-driver",
		SocketPath: node.socketPath,
		Handlers: map[string]RequestHandler{
			"driver.hang": func(reqCtx context.Context, _ string, _ json.RawMessage) (any, error) {
				driverHandlerStarted <- struct{}{}
				<-reqCtx.Done()
				driverHandlerCancelled <- struct{}{}
				return nil, reqCtx.Err()
			},
		},
		BaseRetry: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	// Outbound call timeout cancels node handler via rpc.cancel.
	callCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	var res pingResult
	err = client.Call(callCtx, "hang.op", nil, &res)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	select {
	case <-nodeHandlerStarted:
	case <-ctx.Done():
		t.Fatalf("node handler never started")
	}
	select {
	case <-nodeHandlerCancelled:
	case <-ctx.Done():
		t.Fatalf("node handler was not cancelled by rpc.cancel")
	}

	// Inbound call cancelled by node propagates cancellation to driver handler.
	inCtx, inCancel := context.WithCancel(ctx)
	inErrCh := make(chan error, 1)
	go func() {
		var out pingResult
		inErrCh <- node.CallClient(inCtx, "driver.hang", nil, &out)
	}()
	select {
	case <-driverHandlerStarted:
	case <-ctx.Done():
		t.Fatalf("driver handler never started")
	}
	inCancel()
	select {
	case err := <-inErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled from node CallClient, got %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("node CallClient did not unblock on cancel")
	}
	select {
	case <-driverHandlerCancelled:
	case <-ctx.Done():
		t.Fatalf("driver handler was not cancelled by rpc.cancel")
	}
}

func TestClientEventAndSendDeduplication(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{})

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var sendCalls atomic.Int32
	client, err := NewClient(Config{
		Runtime:       "dedup-driver",
		SocketPath:    node.socketPath,
		SendDedupTTL:  10 * time.Minute,
		EventDedupTTL: 5 * time.Minute,
		Clock:         getNow,
		OnSend: func(_ context.Context, req SendRequest) (SendResult, error) {
			n := sendCalls.Add(1)
			switch req.Text {
			case "transient-fail":
				if n == 2 {
					return SendResult{}, NewRPCError("busy", "try again", nil)
				}
				return SendResult{OK: true}, nil
			case "unknown-delivery":
				if req.ClientMsgID == "msg-unknown" && n == 4 {
					return SendResult{}, NewRPCError("closed", "delivery uncertain", json.RawMessage(`{"delivered":"unknown"}`))
				}
				return SendResult{OK: true, Queued: true}, nil
			default:
				return SendResult{OK: true, Queued: true}, nil
			}
		},
		BaseRetry: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	// Calling NotifyDedup while disconnected must fail and NOT mark the dedup key.
	if sent, err := client.NotifyDedup("ev-1", EventSessionDelta, SessionDeltaEvent{SessionID: "s1", Text: "hi"}); !errors.Is(err, ErrNotConnected) || sent {
		t.Fatalf("disconnected NotifyDedup: sent=%v err=%v, want false/ErrNotConnected", sent, err)
	}

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	// NotifyDedup succeeds after connect, suppresses duplicate within TTL, and re-emits after TTL expires.
	if sent, err := client.NotifyDedup("ev-1", EventSessionDelta, SessionDeltaEvent{SessionID: "s1", Text: "hi"}); err != nil || !sent {
		t.Fatalf("first NotifyDedup: sent=%v err=%v", sent, err)
	}
	if sent, err := client.NotifyDedup("ev-1", EventSessionDelta, SessionDeltaEvent{SessionID: "s1", Text: "hi"}); err != nil || sent {
		t.Fatalf("duplicate NotifyDedup: sent=%v err=%v, want false/nil", sent, err)
	}
	advance(6 * time.Minute)
	if sent, err := client.NotifyDedup("ev-1", EventSessionDelta, SessionDeltaEvent{SessionID: "s1", Text: "hi"}); err != nil || !sent {
		t.Fatalf("post-TTL NotifyDedup: sent=%v err=%v, want true/nil", sent, err)
	}

	// PushSessions suppresses byte-identical consecutive snapshots.
	rows := []SessionRow{{SessionID: "s1", Status: "idle", Rev: 1}}
	if sent, err := client.PushSessions(rows, nil); err != nil || !sent {
		t.Fatalf("first PushSessions: sent=%v err=%v", sent, err)
	}
	if sent, err := client.PushSessions(rows, nil); err != nil || sent {
		t.Fatalf("duplicate PushSessions: sent=%v err=%v, want false/nil", sent, err)
	}
	rows[0].Rev = 2
	if sent, err := client.PushSessions(rows, nil); err != nil || !sent {
		t.Fatalf("changed PushSessions: sent=%v err=%v, want true/nil", sent, err)
	}

	// Inbound session.send dedup by client_msg_id: #1 succeeds, duplicate returns cached result without re-running OnSend.
	var sr1, sr2 SendResult
	if err := node.CallClient(ctx, MethodSessionSend, SendRequest{SessionID: "s1", Text: "hello", ClientMsgID: "msg-1"}, &sr1); err != nil {
		t.Fatalf("first session.send: %v", err)
	}
	if err := node.CallClient(ctx, MethodSessionSend, SendRequest{SessionID: "s1", Text: "hello", ClientMsgID: "msg-1"}, &sr2); err != nil {
		t.Fatalf("duplicate session.send: %v", err)
	}
	if sendCalls.Load() != 1 || !sr1.OK || !sr2.Queued {
		t.Fatalf("send dedup failed: calls=%d sr1=%+v sr2=%+v", sendCalls.Load(), sr1, sr2)
	}

	// Ordinary failure (#2) is NOT cached so immediate retry (#3) runs and succeeds.
	if err := node.CallClient(ctx, MethodSessionSend, SendRequest{SessionID: "s1", Text: "transient-fail", ClientMsgID: "msg-err"}, &sr1); ErrorCode(err) != "busy" {
		t.Fatalf("expected busy error, got %v", err)
	}
	if err := node.CallClient(ctx, MethodSessionSend, SendRequest{SessionID: "s1", Text: "transient-fail", ClientMsgID: "msg-err"}, &sr2); err != nil || !sr2.OK {
		t.Fatalf("retry after ordinary error failed: res=%+v err=%v", sr2, err)
	}
	if sendCalls.Load() != 3 {
		t.Fatalf("expected 3 send calls, got %d", sendCalls.Load())
	}

	// delivered: "unknown" (#4) stays cached on session.send, and is superseded only by session.send_unseen (#5).
	if err := node.CallClient(ctx, MethodSessionSend, SendRequest{SessionID: "s1", Text: "unknown-delivery", ClientMsgID: "msg-unknown"}, &sr1); ErrorCode(err) != "closed" {
		t.Fatalf("expected closed/unknown error, got %v", err)
	}
	if err := node.CallClient(ctx, MethodSessionSend, SendRequest{SessionID: "s1", Text: "unknown-delivery", ClientMsgID: "msg-unknown"}, &sr1); ErrorCode(err) != "closed" {
		t.Fatalf("duplicate session.send should still return cached unknown error, got %v", err)
	}
	if sendCalls.Load() != 4 {
		t.Fatalf("duplicate session.send re-executed delivered=unknown: calls=%d", sendCalls.Load())
	}
	if err := node.CallClient(ctx, MethodSessionSendUnseen, SendRequest{SessionID: "s1", Text: "unknown-delivery", ClientMsgID: "msg-unknown"}, &sr2); err != nil || !sr2.OK {
		t.Fatalf("session.send_unseen failed to supersede unknown delivery: res=%+v err=%v", sr2, err)
	}
	if sendCalls.Load() != 5 {
		t.Fatalf("expected 5 send calls after send_unseen, got %d", sendCalls.Load())
	}
}

func TestClientRuntimeConflictAndRequiredFeatures(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{
		Features:    []string{FeaturePreferRunning},
		RefuseHello: NewRPCError(ErrCodeRuntimeConflict, "another process holds id", nil),
	})

	disconnects := make(chan error, 8)
	client, err := NewClient(Config{
		Runtime:       "conflict-driver",
		SocketPath:    node.socketPath,
		Requires:      []string{FeatureDriverSPI},
		BaseRetry:     15 * time.Millisecond,
		ConflictRetry: 20 * time.Millisecond,
		OnDisconnect: func(err error) {
			select {
			case disconnects <- err:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// First hello hits runtime_conflict.
	for {
		select {
		case err := <-disconnects:
			if ErrorCode(err) == ErrCodeRuntimeConflict {
				goto conflictObserved
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for runtime_conflict disconnect")
		}
	}
conflictObserved:

	// Clear conflict, but still missing required driver_spi feature.
	node.SetRefuseHello(nil)
	for {
		select {
		case err := <-disconnects:
			if err != nil && strings.Contains(err.Error(), "missing required features") {
				goto missingObserved
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for missing-features disconnect")
		}
	}
missingObserved:
	if client.Ready() {
		t.Fatalf("client must not become ready when required feature driver_spi is missing")
	}

	// Enable driver_spi; next retry succeeds.
	node.SetFeatures([]string{FeaturePreferRunning, FeatureDriverSPI})
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady after feature enabled: %v", err)
	}
	if !client.SupportsDriverSPI() {
		t.Fatalf("expected SupportsDriverSPI=true")
	}
}

func TestClientConcurrentCallsAndEventsRace(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{
		Features: []string{FeaturePreferRunning, FeatureDriverSPI},
		OnRequest: func(_ context.Context, method string, params json.RawMessage) (any, error) {
			if method == "echo.ping" {
				var req pingRequest
				if err := json.Unmarshal(params, &req); err != nil {
					return nil, err
				}
				return pingResult{Echo: req.Value}, nil
			}
			return nil, NewRPCError(ErrCodeUnsupported, method, nil)
		},
	})

	desc := sampleDescriptor()
	client, err := NewClient(Config{
		Runtime:    "race-driver",
		SocketPath: node.socketPath,
		Descriptor: &desc,
		DriverSPI: &DriverSPIHandlers{
			Health: func(_ context.Context, req DriverHealthRequest) (DriverHealthResult, error) {
				return DriverHealthResult{OK: true, Detail: req.Launcher}, nil
			},
		},
		OnSend: func(_ context.Context, req SendRequest) (SendResult, error) {
			return SendResult{OK: true}, nil
		},
		BaseRetry: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	const workers = 8
	const iters = 15
	var wg sync.WaitGroup
	errCh := make(chan error, workers*iters*3)

	// Concurrent outbound RPCs and events from client -> node.
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				tag := fmt.Sprintf("w%d-i%d", id, i)
				var res pingResult
				if err := client.Call(ctx, "echo.ping", pingRequest{Value: tag}, &res); err != nil {
					errCh <- fmt.Errorf("Call(%s): %w", tag, err)
					return
				}
				if res.Echo != tag {
					errCh <- fmt.Errorf("Call(%s) echo=%q", tag, res.Echo)
					return
				}
				if err := client.PushSessionDelta("s1", tag); err != nil {
					errCh <- fmt.Errorf("PushSessionDelta(%s): %w", tag, err)
					return
				}
				if _, err := client.NotifyDedup("k-"+tag, EventSessionItems, SessionItemsEvent{
					SessionID: "s1",
					ToSeq:     int64(i + 1),
				}); err != nil {
					errCh <- fmt.Errorf("NotifyDedup(%s): %w", tag, err)
					return
				}
				if i%5 == 0 {
					d := desc.Clone()
					d.DisplayName = tag
					if err := client.PublishDescriptor(d); err != nil {
						errCh <- fmt.Errorf("PublishDescriptor(%s): %w", tag, err)
						return
					}
				}
			}
		}(w)
	}

	// Concurrent inbound RPCs from node -> client.
	for w := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				var hr DriverHealthResult
				if err := node.CallClient(ctx, MethodDriverHealth, DriverHealthRequest{Launcher: fmt.Sprintf("l-%d-%d", id, i)}, &hr); err != nil {
					errCh <- fmt.Errorf("driver.health: %w", err)
					return
				}
				var dr DriverDescriptorResult
				if err := node.CallClient(ctx, MethodDriverDescriptor, nil, &dr); err != nil {
					errCh <- fmt.Errorf("driver.descriptor: %w", err)
					return
				}
				var sr SendResult
				if err := node.CallClient(ctx, MethodSessionSend, SendRequest{
					SessionID:   "s1",
					Text:        "concurrent",
					ClientMsgID: fmt.Sprintf("cm-%d-%d", id, i/2), // intentional concurrent duplicates
				}, &sr); err != nil {
					errCh <- fmt.Errorf("session.send: %w", err)
					return
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent error: %v", err)
	}

	// Graceful close must be idempotent and complete cleanly.
	if err := client.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if client.Connected() || client.Ready() {
		t.Fatalf("client still reports connected/ready after Close")
	}
}

func TestCheckIdleRequiresAnExplicitDriverHandler(t *testing.T) {
	cfg := Config{Runtime: "toy", Caps: HelloCaps{CheckIdle: true}}
	old, err := NewClient(cfg)
	if err != nil || old.buildHelloRequest().Caps.CheckIdle {
		t.Fatalf("advertised without a handler: %v", err)
	}
	cfg.Handlers = map[string]RequestHandler{
		MethodRuntimeCheckIdle: func(context.Context, string, json.RawMessage) (any, error) { return map[string]bool{"idle": true}, nil },
	}
	c, err := NewClient(cfg)
	if err != nil || !c.buildHelloRequest().Caps.CheckIdle {
		t.Fatalf("failed to advertise: %v", err)
	}
	out, err := c.handleRequest(t.Context(), MethodRuntimeCheckIdle, nil)
	if err != nil || !reflect.DeepEqual(out, map[string]bool{"idle": true}) {
		t.Fatalf("reply=%v err=%v", out, err)
	}
}

type blockingSessionsConn struct {
	net.Conn
	blockOnce    sync.Once
	writeStarted chan struct{}
	allowWrite   <-chan struct{}
}

func (c *blockingSessionsConn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"event":"`+EventRuntimeSessions+`"`)) {
		c.blockOnce.Do(func() {
			close(c.writeStarted)
			<-c.allowWrite
		})
	}
	return c.Conn.Write(p)
}

func TestClientPushSessionsHubReconnectInFlightDoesNotSuppressResync(t *testing.T) {
	ctx := testCtx(t)
	hubDown := false
	node := startFakeNode(t, fakeNodeOptions{
		HubConnected: &hubDown,
	})

	writeStarted := make(chan struct{})
	allowWrite := make(chan struct{})
	var releaseOnce sync.Once
	releaseWrite := func() {
		releaseOnce.Do(func() { close(allowWrite) })
	}

	hubCh := make(chan bool, 4)
	client, err := NewClient(Config{
		Runtime:    "push-sessions-hub-race",
		SocketPath: node.socketPath,
		Dial: func(dialCtx context.Context, addr string) (net.Conn, error) {
			raw, err := (&net.Dialer{}).DialContext(dialCtx, "unix", addr)
			if err != nil {
				return nil, err
			}
			return &blockingSessionsConn{
				Conn:         raw,
				writeStarted: writeStarted,
				allowWrite:   allowWrite,
			}, nil
		},
		OnHub: func(connected bool) {
			hubCh <- connected
		},
		BaseRetry: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	t.Cleanup(releaseWrite)

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	select {
	case v := <-hubCh:
		if v {
			t.Fatalf("initial OnHub = true, want false")
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for initial OnHub(false)")
	}

	rows := []SessionRow{{SessionID: "s-1", Status: "working", Rev: 1}}
	type pushRes struct {
		sent bool
		err  error
	}
	firstPushCh := make(chan pushRes, 1)
	go func() {
		sent, err := client.PushSessions(rows, nil)
		firstPushCh <- pushRes{sent: sent, err: err}
	}()

	// Wait until the first PushSessions has passed the dedup check and is in Write.
	select {
	case <-writeStarted:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for first PushSessions Write to start")
	}

	// Hub reconnects while the pre-reconnect PushSessions write is still in flight.
	hubUp := true
	if err := node.NotifyClient(EventRuntimeHub, RuntimeHubEvent{Connected: &hubUp}); err != nil {
		t.Fatalf("NotifyClient(runtime.hub): %v", err)
	}
	select {
	case v := <-hubCh:
		if !v {
			t.Fatalf("expected OnHub(true)")
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for OnHub(true)")
	}

	// Let the pre-reconnect Write finish and record its post-write state.
	releaseWrite()
	select {
	case res := <-firstPushCh:
		if res.err != nil || !res.sent {
			t.Fatalf("first PushSessions: sent=%v err=%v, want true/nil", res.sent, res.err)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for first PushSessions to return")
	}
	if _, err := node.WaitEvent(ctx, EventRuntimeSessions); err != nil {
		t.Fatalf("WaitEvent(first runtime.sessions): %v", err)
	}

	// Post-reconnect PushSessions with the same snapshot must NOT be suppressed.
	sent, err := client.PushSessions(rows, nil)
	if err != nil || !sent {
		t.Fatalf("post-reconnect PushSessions: sent=%v err=%v, want true/nil", sent, err)
	}
	if _, err := node.WaitEvent(ctx, EventRuntimeSessions); err != nil {
		t.Fatalf("WaitEvent(post-reconnect runtime.sessions): %v", err)
	}

	// A subsequent identical PushSessions after the post-reconnect push IS suppressed.
	if sent, err := client.PushSessions(rows, nil); err != nil || sent {
		t.Fatalf("duplicate PushSessions after resync: sent=%v err=%v, want false/nil", sent, err)
	}
}

func TestClientPushSessionsConcurrentOrderMatchesCache(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{})

	client, err := NewClient(Config{
		Runtime:    "push-sessions-concurrent",
		SocketPath: node.socketPath,
		BaseRetry:  20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	rowsA := []SessionRow{{SessionID: "s-1", Status: "working", Rev: 1}}
	rowsB := []SessionRow{{SessionID: "s-1", Status: "idle", Rev: 2}}

	for round := range 24 {
		var sentCount atomic.Int32
		errCh := make(chan error, 4)
		var wg sync.WaitGroup
		start := make(chan struct{})

		for _, batch := range [][]SessionRow{rowsA, rowsB, rowsA, rowsB} {
			wg.Add(1)
			go func(rows []SessionRow) {
				defer wg.Done()
				<-start
				sent, err := client.PushSessions(rows, nil)
				if err != nil {
					errCh <- err
					return
				}
				if sent {
					sentCount.Add(1)
				}
			}(batch)
		}
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("round %d concurrent PushSessions error: %v", round, err)
		}

		n := int(sentCount.Load())
		var lastStatus string
		for range n {
			ev, err := node.WaitEvent(ctx, EventRuntimeSessions)
			if err != nil {
				t.Fatalf("round %d WaitEvent: %v", round, err)
			}
			var payload SessionsEvent
			if err := json.Unmarshal(ev.Params, &payload); err != nil {
				t.Fatalf("round %d unmarshal sessions: %v", round, err)
			}
			if len(payload.Sessions) != 1 {
				t.Fatalf("round %d unexpected sessions len=%d", round, len(payload.Sessions))
			}
			lastStatus = payload.Sessions[0].Status
		}

		var other, same []SessionRow
		if lastStatus == "working" {
			same, other = rowsA, rowsB
		} else {
			same, other = rowsB, rowsA
		}
		if sent, err := client.PushSessions(same, nil); err != nil || sent {
			t.Fatalf("round %d PushSessions(lastWire=%s): sent=%v err=%v, want false/nil", round, lastStatus, sent, err)
		}
		if sent, err := client.PushSessions(other, nil); err != nil || !sent {
			t.Fatalf("round %d PushSessions(other after lastWire=%s): sent=%v err=%v, want true/nil", round, lastStatus, sent, err)
		}
		if _, err := node.WaitEvent(ctx, EventRuntimeSessions); err != nil {
			t.Fatalf("round %d WaitEvent(other): %v", round, err)
		}
	}
}

type blockingDeltaConn struct {
	net.Conn
	match        []byte
	blockOnce    sync.Once
	writeStarted chan struct{}
	allowWrite   <-chan struct{}
}

func (c *blockingDeltaConn) Write(p []byte) (int, error) {
	if bytes.Contains(p, c.match) {
		c.blockOnce.Do(func() {
			close(c.writeStarted)
			<-c.allowWrite
		})
	}
	return c.Conn.Write(p)
}

type signalingDeltaParams struct {
	payload   SessionDeltaEvent
	marshaled chan struct{}
	once      sync.Once
}

func (p *signalingDeltaParams) MarshalJSON() ([]byte, error) {
	p.once.Do(func() { close(p.marshaled) })
	return json.Marshal(p.payload)
}

type gatedErrorParams struct {
	started chan struct{}
	allow   <-chan struct{}
	err     error
	once    sync.Once
}

func (p *gatedErrorParams) MarshalJSON() ([]byte, error) {
	p.once.Do(func() { close(p.started) })
	<-p.allow
	return nil, p.err
}

func TestClientNotifyDedupConcurrentCoalesces(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{})

	writeStarted := make(chan struct{})
	allowWrite := make(chan struct{})
	var releaseOnce sync.Once
	releaseWrite := func() { releaseOnce.Do(func() { close(allowWrite) }) }

	client, err := NewClient(Config{
		Runtime:    "notify-dedup-race",
		SocketPath: node.socketPath,
		Dial: func(dialCtx context.Context, addr string) (net.Conn, error) {
			raw, err := (&net.Dialer{}).DialContext(dialCtx, "unix", addr)
			if err != nil {
				return nil, err
			}
			return &blockingDeltaConn{
				Conn:         raw,
				match:        []byte(`"dedup-payload"`),
				writeStarted: writeStarted,
				allowWrite:   allowWrite,
			}, nil
		},
		BaseRetry: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	t.Cleanup(releaseWrite)

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	type notifyRes struct {
		sent bool
		err  error
	}
	g1Ch := make(chan notifyRes, 1)
	go func() {
		sent, err := client.NotifyDedup("ev-concurrent", EventSessionDelta, SessionDeltaEvent{
			SessionID: "s1",
			Text:      "dedup-payload",
		})
		g1Ch <- notifyRes{sent: sent, err: err}
	}()

	select {
	case <-writeStarted:
	case <-ctx.Done():
		t.Fatal("first NotifyDedup did not reach socket Write")
	}

	g2Marshaled := make(chan struct{})
	g2Ch := make(chan notifyRes, 1)
	go func() {
		sent, err := client.NotifyDedup("ev-concurrent", EventSessionDelta, &signalingDeltaParams{
			payload:   SessionDeltaEvent{SessionID: "s1", Text: "dedup-payload"},
			marshaled: g2Marshaled,
		})
		g2Ch <- notifyRes{sent: sent, err: err}
	}()

	duplicateStarted := false
	select {
	case <-g2Marshaled:
		duplicateStarted = true
	case <-time.After(50 * time.Millisecond):
	}
	releaseWrite()

	r1 := <-g1Ch
	r2 := <-g2Ch
	if r1.err != nil || !r1.sent {
		t.Fatalf("first NotifyDedup: sent=%v err=%v, want true/nil", r1.sent, r1.err)
	}
	if duplicateStarted {
		t.Fatal("concurrent NotifyDedup with same key entered Notify while first send was in flight")
	}
	if r2.err != nil || r2.sent {
		t.Fatalf("concurrent duplicate NotifyDedup: sent=%v err=%v, want false/nil", r2.sent, r2.err)
	}

	// Emit a sentinel event after both calls finish and verify only one "dedup-payload" frame reached the node.
	if err := client.PushSessionDelta("s1", "sentinel"); err != nil {
		t.Fatalf("PushSessionDelta sentinel: %v", err)
	}
	ev1, err := node.WaitEvent(ctx, EventSessionDelta)
	if err != nil {
		t.Fatalf("WaitEvent 1: %v", err)
	}
	var d1 SessionDeltaEvent
	if err := json.Unmarshal(ev1.Params, &d1); err != nil {
		t.Fatalf("unmarshal ev1: %v", err)
	}
	if d1.Text != "dedup-payload" {
		t.Fatalf("first event text = %q, want dedup-payload", d1.Text)
	}

	ev2, err := node.WaitEvent(ctx, EventSessionDelta)
	if err != nil {
		t.Fatalf("WaitEvent 2: %v", err)
	}
	var d2 SessionDeltaEvent
	if err := json.Unmarshal(ev2.Params, &d2); err != nil {
		t.Fatalf("unmarshal ev2: %v", err)
	}
	if d2.Text != "sentinel" {
		t.Fatalf("second event text = %q, want sentinel (duplicate NotifyDedup emitted extra frame)", d2.Text)
	}
}

func TestClientNotifyDedupConcurrentRetriesAfterFirstFailure(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{})

	client, err := NewClient(Config{
		Runtime:    "notify-dedup-retry",
		SocketPath: node.socketPath,
		BaseRetry:  20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	firstStarted := make(chan struct{})
	allowFirst := make(chan struct{})
	var releaseOnce sync.Once
	releaseFirst := func() { releaseOnce.Do(func() { close(allowFirst) }) }
	t.Cleanup(releaseFirst)

	type notifyRes struct {
		sent bool
		err  error
	}
	g1Ch := make(chan notifyRes, 1)
	go func() {
		sent, err := client.NotifyDedup("ev-retry", EventSessionDelta, &gatedErrorParams{
			started: firstStarted,
			allow:   allowFirst,
			err:     errors.New("encode failed"),
		})
		g1Ch <- notifyRes{sent: sent, err: err}
	}()

	select {
	case <-firstStarted:
	case <-ctx.Done():
		t.Fatal("first NotifyDedup did not start")
	}

	g2Ch := make(chan notifyRes, 1)
	go func() {
		sent, err := client.NotifyDedup("ev-retry", EventSessionDelta, SessionDeltaEvent{
			SessionID: "s1",
			Text:      "retry-ok",
		})
		g2Ch <- notifyRes{sent: sent, err: err}
	}()

	earlyReturn := false
	select {
	case r2 := <-g2Ch:
		earlyReturn = true
		t.Logf("second NotifyDedup returned before first settled: sent=%v err=%v", r2.sent, r2.err)
	case <-time.After(50 * time.Millisecond):
	}
	releaseFirst()

	r1 := <-g1Ch
	if r1.err == nil || r1.sent {
		t.Fatalf("first failing NotifyDedup: sent=%v err=%v, want false/non-nil", r1.sent, r1.err)
	}
	if earlyReturn {
		t.Fatal("second NotifyDedup ran concurrently instead of waiting for in-flight first call")
	}
	r2 := <-g2Ch
	if r2.err != nil || !r2.sent {
		t.Fatalf("second NotifyDedup after first failure: sent=%v err=%v, want true/nil", r2.sent, r2.err)
	}

	ev, err := node.WaitEvent(ctx, EventSessionDelta)
	if err != nil {
		t.Fatalf("WaitEvent: %v", err)
	}
	var delta SessionDeltaEvent
	if err := json.Unmarshal(ev.Params, &delta); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if delta.Text != "retry-ok" {
		t.Fatalf("event text = %q, want retry-ok", delta.Text)
	}

	if sent, err := client.NotifyDedup("ev-retry", EventSessionDelta, SessionDeltaEvent{SessionID: "s1", Text: "dup"}); err != nil || sent {
		t.Fatalf("post-success duplicate NotifyDedup: sent=%v err=%v, want false/nil", sent, err)
	}
}

type blockingHelloReadConn struct {
	net.Conn
	blockOnce   sync.Once
	readBlocked chan struct{}
	allowRead   <-chan struct{}
}

func (c *blockingHelloReadConn) Read(p []byte) (int, error) {
	c.blockOnce.Do(func() {
		close(c.readBlocked)
		<-c.allowRead
	})
	return c.Conn.Read(p)
}

func TestClientPublishDescriptorDuringInFlightHelloSyncsAfterHandshake(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{
		Features: []string{FeaturePreferRunning, FeatureDriverSPI},
	})

	readBlocked := make(chan struct{})
	allowRead := make(chan struct{})
	var releaseOnce sync.Once
	releaseRead := func() { releaseOnce.Do(func() { close(allowRead) }) }
	t.Cleanup(releaseRead)

	v1 := sampleDescriptor()
	v1.DisplayName = "v1-initial"

	client, err := NewClient(Config{
		Runtime:    "desc-hello-race",
		SocketPath: node.socketPath,
		Descriptor: &v1,
		Dial: func(dialCtx context.Context, addr string) (net.Conn, error) {
			raw, err := (&net.Dialer{}).DialContext(dialCtx, "unix", addr)
			if err != nil {
				return nil, err
			}
			return &blockingHelloReadConn{
				Conn:        raw,
				readBlocked: readBlocked,
				allowRead:   allowRead,
			}, nil
		},
		BaseRetry: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	helloReq, err := node.WaitHello(ctx)
	if err != nil {
		t.Fatalf("WaitHello: %v", err)
	}
	if helloReq.Driver == nil || helloReq.Driver.DisplayName != "v1-initial" {
		t.Fatalf("hello descriptor = %+v, want v1-initial", helloReq.Driver)
	}
	select {
	case <-readBlocked:
	case <-ctx.Done():
		t.Fatal("hello read did not block")
	}

	// Update descriptor while runtime.hello is still in flight on the client side.
	v2 := sampleDescriptor()
	v2.DisplayName = "v2-during-hello"
	if err := client.PublishDescriptor(v2); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("PublishDescriptor during hello = %v, want ErrNotConnected", err)
	}

	releaseRead()

	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	ev, err := node.WaitEvent(waitCtx, EventDriverDescriptorChanged)
	if err != nil {
		t.Fatalf("expected driver.descriptor.changed sync after hello, got %v", err)
	}
	var payload DriverDescriptorChangedEvent
	if err := json.Unmarshal(ev.Params, &payload); err != nil {
		t.Fatalf("unmarshal descriptor event: %v", err)
	}
	if payload.Descriptor.DisplayName != "v2-during-hello" {
		t.Fatalf("synced descriptor = %q, want v2-during-hello", payload.Descriptor.DisplayName)
	}
}

func TestClientPublishDescriptorConcurrentMatchesFinalWireOrder(t *testing.T) {
	ctx := testCtx(t)
	node := startFakeNode(t, fakeNodeOptions{
		Features: []string{FeaturePreferRunning, FeatureDriverSPI},
	})

	initial := sampleDescriptor()
	client, err := NewClient(Config{
		Runtime:    "desc-order-race",
		SocketPath: node.socketPath,
		Descriptor: &initial,
		BaseRetry:  20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	manyAliases := make([]string, 400)
	for i := range manyAliases {
		manyAliases[i] = fmt.Sprintf("alias-%03d-%s", i, strings.Repeat("x", 32))
	}

	for round := range 25 {
		big := sampleDescriptor()
		big.DisplayName = fmt.Sprintf("big-%d", round)
		big.Aliases = manyAliases

		small := sampleDescriptor()
		small.DisplayName = fmt.Sprintf("small-%d", round)
		small.Aliases = []string{"s"}

		start := make(chan struct{})
		errCh := make(chan error, 2)
		go func() {
			<-start
			errCh <- client.PublishDescriptor(big)
		}()
		go func() {
			<-start
			errCh <- client.PublishDescriptor(small)
		}()
		close(start)

		for range 2 {
			if err := <-errCh; err != nil {
				t.Fatalf("round %d PublishDescriptor: %v", round, err)
			}
		}

		var lastEvent DriverDescriptorChangedEvent
		for range 2 {
			ev, err := node.WaitEvent(ctx, EventDriverDescriptorChanged)
			if err != nil {
				t.Fatalf("round %d WaitEvent: %v", round, err)
			}
			if err := json.Unmarshal(ev.Params, &lastEvent); err != nil {
				t.Fatalf("round %d unmarshal: %v", round, err)
			}
		}

		var got DriverDescriptorResult
		if err := node.CallClient(ctx, MethodDriverDescriptor, nil, &got); err != nil {
			t.Fatalf("round %d driver.descriptor: %v", round, err)
		}
		if lastEvent.Descriptor.DisplayName != got.Descriptor.DisplayName {
			t.Fatalf("round %d wire/state mismatch: last driver.descriptor.changed=%q, driver.descriptor=%q",
				round, lastEvent.Descriptor.DisplayName, got.Descriptor.DisplayName)
		}
	}
}

func TestClientPostHelloHubDuringOnHelloPreservesOrder(t *testing.T) {
	ctx := testCtx(t)
	hubDown := false
	node := startFakeNode(t, fakeNodeOptions{
		HubConnected: &hubDown,
	})

	helloEntered := make(chan struct{})
	releaseHello := make(chan struct{})
	hubEventSeen := make(chan struct{}, 1)

	var (
		mu          sync.Mutex
		helloExited bool
		hubDuring   bool
		hubHistory  []bool
	)
	hubDone := make(chan struct{}, 4)

	client, err := NewClient(Config{
		Runtime:    "post-hello-order",
		SocketPath: node.socketPath,
		OnHello: func(_ HelloResponse) {
			close(helloEntered)
			<-releaseHello
			mu.Lock()
			helloExited = true
			mu.Unlock()
		},
		OnHub: func(connected bool) {
			mu.Lock()
			if !helloExited {
				hubDuring = true
			}
			hubHistory = append(hubHistory, connected)
			mu.Unlock()
			select {
			case hubDone <- struct{}{}:
			default:
			}
		},
		OnEvent: func(event string, _ json.RawMessage) {
			if event == EventRuntimeHub {
				select {
				case hubEventSeen <- struct{}{}:
				default:
				}
			}
		},
		BaseRetry: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	select {
	case <-helloEntered:
	case <-ctx.Done():
		t.Fatal("OnHello was not invoked")
	}

	// Send runtime.hub(true) while OnHello is still running.
	hubUp := true
	if err := node.NotifyClient(EventRuntimeHub, RuntimeHubEvent{Connected: &hubUp}); err != nil {
		close(releaseHello)
		t.Fatalf("NotifyClient(runtime.hub): %v", err)
	}
	select {
	case <-hubEventSeen:
	case <-ctx.Done():
		close(releaseHello)
		t.Fatal("runtime.hub event was not processed during OnHello")
	}
	close(releaseHello)

	// Wait until both initial false and post-hello true callbacks have been delivered.
	for range 2 {
		select {
		case <-hubDone:
		case <-ctx.Done():
			mu.Lock()
			got := append([]bool(nil), hubHistory...)
			mu.Unlock()
			t.Fatalf("timed out waiting for OnHub callbacks; got=%v", got)
		}
	}

	mu.Lock()
	gotHistory := append([]bool(nil), hubHistory...)
	gotDuring := hubDuring
	mu.Unlock()

	if gotDuring {
		t.Fatalf("OnHub fired before OnHello completed; history=%v", gotHistory)
	}
	if !reflect.DeepEqual(gotHistory, []bool{false, true}) {
		t.Fatalf("OnHub history = %v, want [false true]", gotHistory)
	}
	if !client.HubConnected() {
		t.Fatal("HubConnected() = false, want true")
	}
}

func TestClientPostHelloBurstDoesNotClobberHubOrKeepSessions(t *testing.T) {
	for round := range 8 {
		ctx := testCtx(t)

		serverDone := make(chan struct{})
		dialed := false
		var dialMu sync.Mutex

		var (
			mu         sync.Mutex
			helloDone  bool
			hubBefore  bool
			hubHistory []bool
		)
		hubReceived := make(chan bool, 4)
		keepSeen := make(chan struct{}, 1)

		client, err := NewClient(Config{
			Runtime: "post-hello-burst",
			Dial: func(dialCtx context.Context, _ string) (net.Conn, error) {
				dialMu.Lock()
				already := dialed
				dialed = true
				dialMu.Unlock()
				if already {
					<-dialCtx.Done()
					return nil, dialCtx.Err()
				}
				cConn, sConn := net.Pipe()
				go func() {
					defer close(serverDone)
					defer sConn.Close()
					r := bufio.NewReader(sConn)
					line, err := r.ReadBytes('\n')
					if err != nil {
						return
					}
					var req wireFrame
					if err := json.Unmarshal(line, &req); err != nil {
						return
					}
					// Write hello reply plus queued runtime.hub and runtime.keep
					// notifications in a single buffer, mirroring rpc.AfterReply.
					burst := fmt.Sprintf(
						`{"id":%q,"result":{"protocol":1,"hub":false,"features":["prefer_running","keep_sessions"],"keep_sessions":["s-old"]}}`+"\n"+
							`{"event":"runtime.hub","params":{"connected":true}}`+"\n"+
							`{"event":"runtime.keep","params":{"sessions":["s-new-1","s-new-2"]}}`+"\n",
						req.ID,
					)
					if _, err := sConn.Write([]byte(burst)); err != nil {
						return
					}
					// Keep the pipe open until client closes.
					_, _ = r.ReadByte()
				}()
				return cConn, nil
			},
			OnHello: func(_ HelloResponse) {
				mu.Lock()
				helloDone = true
				mu.Unlock()
			},
			OnHub: func(connected bool) {
				mu.Lock()
				if !helloDone {
					hubBefore = true
				}
				hubHistory = append(hubHistory, connected)
				mu.Unlock()
				select {
				case hubReceived <- connected:
				default:
				}
			},
			OnEvent: func(event string, _ json.RawMessage) {
				if event == EventRuntimeKeep {
					select {
					case keepSeen <- struct{}{}:
					default:
					}
				}
			},
			BaseRetry: 20 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("round %d NewClient: %v", round, err)
		}

		if err := client.Start(ctx); err != nil {
			_ = client.Close()
			t.Fatalf("round %d Start: %v", round, err)
		}
		if _, err := client.WaitReady(ctx); err != nil {
			_ = client.Close()
			t.Fatalf("round %d WaitReady: %v", round, err)
		}
		select {
		case <-keepSeen:
		case <-ctx.Done():
			_ = client.Close()
			t.Fatalf("round %d timed out waiting for runtime.keep event", round)
		}

		// Wait until OnHub reports true (after either [true] or [false, true]).
		gotTrue := false
		for !gotTrue {
			select {
			case v := <-hubReceived:
				if v {
					gotTrue = true
				}
			case <-ctx.Done():
				_ = client.Close()
				mu.Lock()
				hist := append([]bool(nil), hubHistory...)
				mu.Unlock()
				t.Fatalf("round %d timed out waiting for OnHub(true); history=%v hubConnected=%v kept=%v",
					round, hist, client.HubConnected(), client.KeptSessions())
			}
		}

		hubConnected := client.HubConnected()
		keptSessions := client.KeptSessions()

		if err := client.Close(); err != nil {
			t.Fatalf("round %d Close: %v", round, err)
		}
		<-serverDone

		mu.Lock()
		hist := append([]bool(nil), hubHistory...)
		before := hubBefore
		mu.Unlock()

		if before {
			t.Fatalf("round %d OnHub fired before OnHello completed: history=%v", round, hist)
		}
		if len(hist) == 0 || !hist[len(hist)-1] {
			t.Fatalf("round %d final OnHub state = %v, want true", round, hist)
		}
		if !hubConnected {
			t.Fatalf("round %d HubConnected() = false, want true (history=%v)", round, hist)
		}
		if !reflect.DeepEqual(keptSessions, []string{"s-new-1", "s-new-2"}) {
			t.Fatalf("round %d KeptSessions() = %v, want [s-new-1 s-new-2]", round, keptSessions)
		}
	}
}

func TestClientReResolvesDefaultSocketPathAcrossStartupAndRotation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	node1 := startFakeNode(t, fakeNodeOptions{})
	node2 := startFakeNode(t, fakeNodeOptions{})
	missingPath := filepath.Join(t.TempDir(), "missing-runtime.sock")

	// Phase 1: runtime starts before personad publishes its endpoint.
	t.Setenv("PERSONA_RUNTIME_SOCKET", missingPath)

	firstDialSeen := make(chan string, 1)
	allowFirstDialFail := make(chan struct{})
	var firstOnce sync.Once

	var dialedMu sync.Mutex
	var dialedAddrs []string

	client, err := NewClient(Config{
		Runtime:   "dynamic-endpoint",
		BaseRetry: 10 * time.Millisecond,
		MaxRetry:  20 * time.Millisecond,
		Dial: func(dialCtx context.Context, addr string) (net.Conn, error) {
			dialedMu.Lock()
			dialedAddrs = append(dialedAddrs, addr)
			dialedMu.Unlock()
			if addr == missingPath {
				firstOnce.Do(func() {
					firstDialSeen <- addr
					<-allowFirstDialFail
				})
			}
			return dialDefault(dialCtx, addr)
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	select {
	case addr := <-firstDialSeen:
		if addr != missingPath {
			close(allowFirstDialFail)
			t.Fatalf("first dialed addr = %q, want %q", addr, missingPath)
		}
	case <-ctx.Done():
		close(allowFirstDialFail)
		t.Fatal("timed out waiting for initial dial attempt")
	}

	// Simulate personad publishing its endpoint after the runtime already started.
	t.Setenv("PERSONA_RUNTIME_SOCKET", node1.socketPath)
	close(allowFirstDialFail)

	if _, err := client.WaitReady(ctx); err != nil {
		dialedMu.Lock()
		got := append([]string(nil), dialedAddrs...)
		dialedMu.Unlock()
		t.Fatalf("client never picked up published endpoint after startup: %v (dialed=%v)", err, got)
	}

	// Phase 2: simulate personad restarting with a rotated endpoint (as on Windows runtime.pipe).
	t.Setenv("PERSONA_RUNTIME_SOCKET", node2.socketPath)
	node1.Close()

	select {
	case <-node2.helloCh:
	case <-ctx.Done():
		dialedMu.Lock()
		got := append([]string(nil), dialedAddrs...)
		dialedMu.Unlock()
		t.Fatalf("client never reconnected to rotated endpoint %q (dialed=%v)", node2.socketPath, got)
	}
}

func TestClientExplicitSocketPathStaysFixed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	node1 := startFakeNode(t, fakeNodeOptions{})
	node2 := startFakeNode(t, fakeNodeOptions{})
	t.Setenv("PERSONA_RUNTIME_SOCKET", node2.socketPath)

	var dialedMu sync.Mutex
	var dialedAddrs []string

	client, err := NewClient(Config{
		Runtime:    "explicit-endpoint",
		SocketPath: node1.socketPath,
		BaseRetry:  10 * time.Millisecond,
		MaxRetry:   20 * time.Millisecond,
		Dial: func(dialCtx context.Context, addr string) (net.Conn, error) {
			dialedMu.Lock()
			dialedAddrs = append(dialedAddrs, addr)
			dialedMu.Unlock()
			return dialDefault(dialCtx, addr)
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := client.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	dialedMu.Lock()
	got := append([]string(nil), dialedAddrs...)
	dialedMu.Unlock()
	for _, addr := range got {
		if addr != node1.socketPath {
			t.Fatalf("explicit SocketPath dialed %q, want only %q", addr, node1.socketPath)
		}
	}
}
