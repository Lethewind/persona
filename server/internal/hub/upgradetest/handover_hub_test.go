package upgradetest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/upgradetest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func seedHandoverHubIdentity(t *testing.T, hubDSN, mgrTok string) {
	t.Helper()
	store, err := db.Open(t.Context(), hubDSN, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SaveBusIdentity(t.Context(), db.BusIdentity{
		ID:   assistantwire.AssistantID,
		Role: bus.RoleManager,
		Name: "助手",
	}, sha256Hex(mgrTok)); err != nil {
		t.Fatal(err)
	}
}

func makeMockHTTPManager(
	baseURL, tok, host string,
	epoch int64,
	probation bool,
	onHTTP func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse,
	onSuperseded func(bus.ReplacedInfo),
	onHelloErr func(*rpc.Error),
) *bus.Client {
	return &bus.Client{
		Hub:                baseURL,
		Token:              tok,
		HelloMethod:        assistantwire.MethodHello,
		Backoff:            20 * time.Millisecond,
		StopWhenSuperseded: true,
		EpochMode:          func() bus.EpochMode { return bus.EpochModeEnforce },
		OnSuperseded:       onSuperseded,
		OnHelloError:       onHelloErr,
		HelloParams: func() any {
			p := map[string]any{
				"id":           assistantwire.AssistantID,
				"host":         host,
				"writer_epoch": epoch,
			}
			if probation {
				p["probation"] = true
				p["handover"] = int64(1)
			}
			return p
		},
		OnRequest: func(_ context.Context, method string, params json.RawMessage) (any, error) {
			if method != assistantwire.MethodHTTP {
				return map[string]any{"ok": true}, nil
			}
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
			if onHTTP != nil {
				return onHTTP(req), nil
			}
			return assistantwire.HTTPResponse{
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"application/json"}},
				Body:   []byte(`{"ok":true,"host":"` + host + `"}`),
			}, nil
		},
	}
}

func TestHubHotHandoverDualSlotProbationZero503AndFIFOReplay(t *testing.T) {
	baseDSN := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	t.Setenv(assistantwire.EnvHotHandover, "on")

	hubDSN, _ := upgradetest.Database(t, baseDSN, db.HubSet)
	const mgrTok = "jb_hot_handover_happy_token_0001"
	seedHandoverHubIdentity(t, hubDSN, mgrTok)

	home := t.TempDir()
	addr := upgradetest.Address(t)
	baseURL, _ := startTestHubProcess(t, home, addr, hubDSN)

	// 1. Old manager A connects at writer_epoch=10 (current slot).
	ctxA, cancelA := context.WithCancel(t.Context())
	defer cancelA()
	var supersededA atomic.Int32
	var aRequests atomic.Int32
	clientA := makeMockHTTPManager(baseURL, mgrTok, "mgr-old", 10, false,
		func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
			aRequests.Add(1)
			return assistantwire.HTTPResponse{
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"application/json"}},
				Body:   []byte(`{"served_by":"mgr-old","op_id":"` + http.Header(req.Header).Get("X-Persona-Op-Id") + `"}`),
			}
		},
		func(_ bus.ReplacedInfo) { supersededA.Add(1) },
		nil,
	)
	doneA := make(chan error, 1)
	go func() { doneA <- clientA.Run(ctxA) }()
	if err := clientA.Wait(t.Context()); err != nil {
		t.Fatalf("clientA Wait: %v", err)
	}

	// 2. Old manager A sends manager.handover {phase: "begin", epoch: 10, expected_next_epoch: 11, hold_ms: 15000}.
	var beginReply assistantwire.ManagerHandoverReply
	if err := clientA.Call(t.Context(), assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{
		Phase:             assistantwire.HandoverPhaseBegin,
		Epoch:             10,
		ExpectedNextEpoch: 11,
		HoldMS:            15000,
	}, &beginReply); err != nil {
		t.Fatalf("begin handover RPC: %v", err)
	}
	if !beginReply.OK || !beginReply.Held {
		t.Fatalf("begin reply = %+v, want OK=true Held=true", beginReply)
	}

	// 3. New manager B connects with probation=true, writer_epoch=11.
	//    Hub MUST place B into h.bus.probation[id] WITHOUT kicking A with 4001!
	ctxB, cancelB := context.WithCancel(t.Context())
	defer cancelB()
	var orderMu sync.Mutex
	var bOpIDs []string
	clientB := makeMockHTTPManager(baseURL, mgrTok, "mgr-new", 11, true,
		func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
			opID := http.Header(req.Header).Get("X-Persona-Op-Id")
			orderMu.Lock()
			bOpIDs = append(bOpIDs, opID)
			orderMu.Unlock()
			return assistantwire.HTTPResponse{
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"application/json"}},
				Body:   []byte(`{"served_by":"mgr-new","op_id":"` + opID + `"}`),
			}
		},
		nil, nil,
	)
	doneB := make(chan error, 1)
	go func() { doneB <- clientB.Run(ctxB) }()
	if err := clientB.Wait(t.Context()); err != nil {
		t.Fatalf("clientB probation Wait: %v", err)
	}
	if supersededA.Load() != 0 {
		t.Fatalf("probation hello kicked old manager A with 4001! supersededA=%d", supersededA.Load())
	}
	if clientA.Peer() == nil {
		t.Fatal("old manager A peer was unexpectedly closed during Stage-A probation")
	}

	// 4. Fire 3 HTTP requests carrying X-Persona-Op-Id while Hub is holding -> ALL held (zero 503s).
	type httpRes struct {
		status int
		body   string
		err    error
	}
	const reqCount = 3
	results := make([]chan httpRes, reqCount)
	started := make(chan int, reqCount)
	opIDs := []string{
		"11111111-1111-4111-8111-111111111111",
		"22222222-2222-4222-8222-222222222222",
		"33333333-3333-4333-8333-333333333333",
	}
	for i := range reqCount {
		results[i] = make(chan httpRes, 1)
		opID := opIDs[i]
		go func(idx int, op string) {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/api/v1/assistant/conversations", strings.NewReader(`{"text":"hello"}`))
			req.Header.Set("Authorization", "Bearer owner-test-token")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Persona-Client", "cli/dev")
			req.Header.Set("X-Persona-Client-Protocol", strconv.Itoa(max(1, proto.MinClientProtocol)))
			req.Header.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol))
			req.Header.Set("X-Persona-App-Build", strconv.Itoa(max(1, proto.MinAppBuild)))
			req.Header.Set("X-Persona-Op-Id", op)
			started <- idx
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results[idx] <- httpRes{err: err}
				return
			}
			defer resp.Body.Close()
			var buf [512]byte
			n, _ := resp.Body.Read(buf[:])
			results[idx] <- httpRes{status: resp.StatusCode, body: string(buf[:n])}
		}(i, opID)
		<-started
	}

	// Confirm none of the held requests completed on old manager A while holding.
	if aRequests.Load() != 0 {
		t.Fatalf("old manager A served %d request(s) during handover hold, want 0", aRequests.Load())
	}

	// 5. Manager B sends manager.handover {phase: "confirmed", epoch: 11} -> Hub atomically promotes B
	//    and replays ALL held HTTP requests onto B with 0 503s and X-Persona-Op-Id preserved!
	var confReply assistantwire.ManagerHandoverReply
	if err := clientB.Call(t.Context(), assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{
		Phase:      assistantwire.HandoverPhaseConfirmed,
		Epoch:      11,
		Generation: 1,
	}, &confReply); err != nil {
		t.Fatalf("confirm handover RPC: %v", err)
	}
	if !confReply.OK || confReply.Held {
		t.Fatalf("confirm reply = %+v, want OK=true Held=false", confReply)
	}

	for i := range reqCount {
		select {
		case r := <-results[i]:
			if r.err != nil {
				t.Fatalf("request %d error: %v", i, r.err)
			}
			if r.status != http.StatusOK {
				t.Fatalf("request %d status = %d (body=%q), want 200 (zero 503!)", i, r.status, r.body)
			}
			wantOp := opIDs[i]
			if !strings.Contains(r.body, `"served_by":"mgr-new"`) || !strings.Contains(r.body, wantOp) {
				t.Fatalf("request %d body = %q, want mgr-new with preserved %s", i, r.body, wantOp)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for held request %d after confirm", i)
		}
	}
	if aRequests.Load() != 0 {
		t.Fatalf("old manager A served %d request(s), want 0", aRequests.Load())
	}
	// P2-4: Verify B received all 3 held requests with preserved X-Persona-Op-Id.
	orderMu.Lock()
	gotOps := append([]string(nil), bOpIDs...)
	orderMu.Unlock()
	if len(gotOps) != reqCount {
		t.Fatalf("mgr-new recorded %d op_ids (%v), want %d", len(gotOps), gotOps, reqCount)
	}
	for _, want := range opIDs {
		found := false
		for _, g := range gotOps {
			if g == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("mgr-new missing replayed op_id %s in %v", want, gotOps)
		}
	}
	// P2-5: Old manager A MUST receive CloseReplaced (4001) on promotion!
	supDeadline := time.Now().Add(5 * time.Second)
	for supersededA.Load() == 0 && time.Now().Before(supDeadline) {
		runtime.Gosched()
	}
	if supersededA.Load() != 1 {
		t.Fatalf("old manager A superseded count after Confirm = %d, want 1 (CloseReplaced 4001)", supersededA.Load())
	}
	cancelA()
	cancelB()
	<-doneA
	<-doneB
}

func TestHubHotHandoverTakeBackResumesParentZero503AndFencesFailedChild(t *testing.T) {
	baseDSN := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	t.Setenv(assistantwire.EnvHotHandover, "on")

	hubDSN, _ := upgradetest.Database(t, baseDSN, db.HubSet)
	const mgrTok = "jb_hot_handover_takeback_tok_001"
	seedHandoverHubIdentity(t, hubDSN, mgrTok)

	home := t.TempDir()
	addr := upgradetest.Address(t)
	baseURL, _ := startTestHubProcess(t, home, addr, hubDSN)

	// 1. Parent A connects at epoch 20.
	ctxA, cancelA := context.WithCancel(t.Context())
	defer cancelA()
	var supersededA atomic.Int32
	clientA := makeMockHTTPManager(baseURL, mgrTok, "mgr-parent", 20, false,
		func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
			return assistantwire.HTTPResponse{
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"application/json"}},
				Body:   []byte(`{"served_by":"mgr-parent","op_id":"` + http.Header(req.Header).Get("X-Persona-Op-Id") + `"}`),
			}
		},
		func(_ bus.ReplacedInfo) { supersededA.Add(1) },
		nil,
	)
	doneA := make(chan error, 1)
	go func() { doneA <- clientA.Run(ctxA) }()
	if err := clientA.Wait(t.Context()); err != nil {
		t.Fatalf("parent Wait: %v", err)
	}

	// 2. Parent A starts handover hold (epoch 20 -> expected 21).
	var beginReply assistantwire.ManagerHandoverReply
	if err := clientA.Call(t.Context(), assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 20, ExpectedNextEpoch: 21, HoldMS: 15000,
	}, &beginReply); err != nil || !beginReply.Held {
		t.Fatalf("begin handover: reply=%+v err=%v", beginReply, err)
	}

	// 3. Probation child B connects at epoch 21, then crashes before Confirm.
	ctxB, cancelB := context.WithCancel(t.Context())
	clientB := makeMockHTTPManager(baseURL, mgrTok, "mgr-failed-child", 21, true, nil, nil, nil)
	doneB := make(chan error, 1)
	go func() { doneB <- clientB.Run(ctxB) }()
	if err := clientB.Wait(t.Context()); err != nil {
		t.Fatalf("child probation Wait: %v", err)
	}
	if supersededA.Load() != 0 {
		t.Fatalf("probation child kicked parent A: supersededA=%d", supersededA.Load())
	}

	// Send an HTTP request during the hold -> must wait and then resume on Parent A after Abort (0 503s!).
	reqRes := make(chan int, 1)
	reqBody := make(chan string, 1)
	go func() {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/api/v1/assistant/conversations", strings.NewReader(`{"text":"retry"}`))
		req.Header.Set("Authorization", "Bearer owner-test-token")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Persona-Client", "cli/dev")
		req.Header.Set("X-Persona-Client-Protocol", strconv.Itoa(max(1, proto.MinClientProtocol)))
		req.Header.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol))
		req.Header.Set("X-Persona-App-Build", strconv.Itoa(max(1, proto.MinAppBuild)))
		req.Header.Set("X-Persona-Op-Id", "44444444-4444-4444-8444-444444444444")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			reqRes <- 0
			reqBody <- err.Error()
			return
		}
		defer resp.Body.Close()
		var buf [512]byte
		n, _ := resp.Body.Read(buf[:])
		reqRes <- resp.StatusCode
		reqBody <- string(buf[:n])
	}()

	// Child B crashes!
	cancelB()
	<-doneB

	// 4. Parent A takes back at epoch 22 and sends manager.handover {phase: "aborted", epoch: 22}.
	var abortReply assistantwire.ManagerHandoverReply
	if err := clientA.Call(t.Context(), assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseAborted, Epoch: 22, Reason: "child_stage_a_crash",
	}, &abortReply); err != nil || !abortReply.OK || abortReply.Held {
		t.Fatalf("abort handover: reply=%+v err=%v", abortReply, err)
	}

	// Held request succeeds on Parent A with 200 (0 503s!) and preserved X-Persona-Op-Id!
	select {
	case code := <-reqRes:
		body := <-reqBody
		if code != http.StatusOK || !strings.Contains(body, `"served_by":"mgr-parent"`) || !strings.Contains(body, "44444444-4444-4444-8444-444444444444") {
			t.Fatalf("post-takeback HTTP = %d %q, want 200 from mgr-parent with preserved op_id", code, body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for held HTTP request after TakeBack abort")
	}

	// 5. Stale child B trying to reconnect at old epoch 21 MUST be fenced by Hub with CodeStaleConnection!
	staleCtx, staleCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer staleCancel()
	staleErrCh := make(chan *rpc.Error, 1)
	staleChild := makeMockHTTPManager(baseURL, mgrTok, "mgr-stale-child", 21, true, nil, nil, func(err *rpc.Error) {
		select {
		case staleErrCh <- err:
		default:
		}
		staleCancel()
	})
	staleDone := make(chan error, 1)
	go func() { staleDone <- staleChild.Run(staleCtx) }()
	select {
	case re := <-staleErrCh:
		if re == nil || re.Code != bus.CodeStaleConnection {
			t.Fatalf("stale child hello err = %v, want %s", re, bus.CodeStaleConnection)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stale child at epoch 21 was not rejected with CodeStaleConnection")
	}
	<-staleDone

	// Ensure parent A is STILL connected and never kicked.
	deadline := time.Now().Add(time.Second)
	for clientA.Peer() == nil && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	if supersededA.Load() != 0 || clientA.Peer() == nil {
		t.Fatalf("parent A disrupted by stale child: superseded=%d peerNil=%v", supersededA.Load(), clientA.Peer() == nil)
	}

	cancelA()
	<-doneA
}

func TestHubHotHandoverPass1Regressions(t *testing.T) {
	baseDSN := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if baseDSN == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	t.Setenv(assistantwire.EnvHotHandover, "on")

	// P0-1: Verify WithHandoverEnv strips and replaces PERSONA_MANAGER_HANDOVER cleanly.
	env := []string{"FOO=1", assistantwire.EnvManagerHandover + "=7", "BAR=2"}
	stripped := assistantwire.WithHandoverEnv(env, "")
	for _, kv := range stripped {
		if strings.HasPrefix(kv, assistantwire.EnvManagerHandover+"=") {
			t.Fatalf("WithHandoverEnv(strip) leaked %q", kv)
		}
	}

	hubDSN, _ := upgradetest.Database(t, baseDSN, db.HubSet)
	const mgrTok = "jb_hot_handover_pass1_regr_0001"
	seedHandoverHubIdentity(t, hubDSN, mgrTok)

	home := t.TempDir()
	addr1 := upgradetest.Address(t)
	baseURL, stopHub1 := startTestHubProcess(t, home, addr1, hubDSN)

	doOpPost := func(url, opID string) (int, string, error) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/api/v1/assistant/conversations", strings.NewReader(`{"text":"regr"}`))
		req.Header.Set("Authorization", "Bearer owner-test-token")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Persona-Client", "cli/dev")
		req.Header.Set("X-Persona-Client-Protocol", strconv.Itoa(max(1, proto.MinClientProtocol)))
		req.Header.Set("X-Persona-Min-Hub-Protocol", strconv.Itoa(proto.Protocol))
		req.Header.Set("X-Persona-App-Build", strconv.Itoa(max(1, proto.MinAppBuild)))
		req.Header.Set("X-Persona-Op-Id", opID)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		var buf [512]byte
		n, _ := resp.Body.Read(buf[:])
		return resp.StatusCode, string(buf[:n]), nil
	}

	// 1. Current manager A connects at writer_epoch=10.
	ctxA, cancelA := context.WithCancel(t.Context())
	defer cancelA()
	clientA := makeMockHTTPManager(baseURL, mgrTok, "mgr-a", 10, false,
		func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
			return assistantwire.HTTPResponse{
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"application/json"}},
				Body:   []byte(`{"served_by":"mgr-a","op_id":"` + http.Header(req.Header).Get("X-Persona-Op-Id") + `"}`),
			}
		}, nil, nil,
	)
	doneA := make(chan error, 1)
	go func() { doneA <- clientA.Run(ctxA) }()
	if err := clientA.Wait(t.Context()); err != nil {
		t.Fatalf("clientA Wait: %v", err)
	}

	// P0-6: epoch=0 handover RPC rejected with CodeStaleConnection.
	var zeroReply assistantwire.ManagerHandoverReply
	if err := clientA.Call(t.Context(), assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 0, HoldMS: 5000,
	}, &zeroReply); err == nil {
		t.Fatal("epoch=0 handover Begin unexpectedly succeeded")
	}

	// P0-6: probation hello with epoch <= current (10) MUST be rejected with CodeStaleConnection!
	badProbCtx, badProbCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer badProbCancel()
	badProbErr := make(chan *rpc.Error, 1)
	badProb := makeMockHTTPManager(baseURL, mgrTok, "mgr-bad-prob", 10, true, nil, nil, func(err *rpc.Error) {
		select {
		case badProbErr <- err:
		default:
		}
		badProbCancel()
	})
	badProbDone := make(chan error, 1)
	go func() { badProbDone <- badProb.Run(badProbCtx) }()
	select {
	case re := <-badProbErr:
		if re == nil || re.Code != bus.CodeStaleConnection {
			t.Fatalf("probation epoch==current err = %v, want %s", re, bus.CodeStaleConnection)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("probation epoch==current was not rejected")
	}
	<-badProbDone

	// 2. P0-7: Hold timeout on POST with X-Persona-Op-Id MUST NOT poison client_ops receipt in Postgres!
	var shortBegin assistantwire.ManagerHandoverReply
	if err := clientA.Call(t.Context(), assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 10, ExpectedNextEpoch: 11, HoldMS: 120,
	}, &shortBegin); err != nil || !shortBegin.Held {
		t.Fatalf("short Begin: reply=%+v err=%v", shortBegin, err)
	}
	const opTimeout = "55555555-5555-4555-8555-555555555555"
	code, body, err := doOpPost(baseURL, opTimeout)
	if err != nil {
		t.Fatalf("timeout POST err: %v", err)
	}
	if code != http.StatusServiceUnavailable {
		t.Fatalf("timed-out held POST status = %d %q, want 503", code, body)
	}
	// Retry the EXACT SAME X-Persona-Op-Id after timeout released the hold -> MUST return 200, NOT cached 503!
	code, body, err = doOpPost(baseURL, opTimeout)
	if err != nil || code != http.StatusOK || !strings.Contains(body, opTimeout) {
		t.Fatalf("retry same X-Persona-Op-Id after hold timeout = (%d, %q, %v), want 200 (client_ops poisoned!)", code, body, err)
	}

	// 3. P0-6 + P0-2: Begin hold at epoch=10 -> probation B attaches at 12 -> stale probation C at 11 rejected ->
	//    probation B cannot abort -> higher-epoch non-probation manager D at 13 auto-aborts hold & serves held HTTP (0 503s)!
	var b2 assistantwire.ManagerHandoverReply
	if err := clientA.Call(t.Context(), assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 10, ExpectedNextEpoch: 12, HoldMS: 15000,
	}, &b2); err != nil || !b2.Held {
		t.Fatalf("second Begin: reply=%+v err=%v", b2, err)
	}
	ctxB, cancelB := context.WithCancel(t.Context())
	defer cancelB()
	clientB := makeMockHTTPManager(baseURL, mgrTok, "mgr-prob-12", 12, true, nil, nil, nil)
	doneB := make(chan error, 1)
	go func() { doneB <- clientB.Run(ctxB) }()
	if err := clientB.Wait(t.Context()); err != nil {
		t.Fatalf("probation B(12) Wait: %v", err)
	}
	// Stale probation C(11) MUST NOT evict newer probation B(12)!
	ctxC, cancelC := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelC()
	errC := make(chan *rpc.Error, 1)
	clientC := makeMockHTTPManager(baseURL, mgrTok, "mgr-prob-11", 11, true, nil, nil, func(err *rpc.Error) {
		select {
		case errC <- err:
		default:
		}
		cancelC()
	})
	doneC := make(chan error, 1)
	go func() { doneC <- clientC.Run(ctxC) }()
	select {
	case re := <-errC:
		if re == nil || re.Code != bus.CodeStaleConnection {
			t.Fatalf("stale probation C(11) err = %v, want %s", re, bus.CodeStaleConnection)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stale probation C(11) was not rejected")
	}
	<-doneC

	// Probation B(12) MUST NOT be allowed to send phase=aborted!
	var abReply assistantwire.ManagerHandoverReply
	if err := clientB.Call(t.Context(), assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseAborted, Epoch: 12,
	}, &abReply); err == nil {
		t.Fatal("probation B unexpectedly aborted active hold")
	}

	// Queue an HTTP POST into the active hold, then connect higher-epoch non-probation D(13) -> auto-aborts hold & returns 200!
	const opAutoAbort = "66666666-6666-4666-8666-666666666666"
	type postOut struct {
		code int
		body string
		err  error
	}
	heldCh := make(chan postOut, 1)
	go func() {
		c, b, e := doOpPost(baseURL, opAutoAbort)
		heldCh <- postOut{code: c, body: b, err: e}
	}()

	ctxD, cancelD := context.WithCancel(t.Context())
	defer cancelD()
	clientD := makeMockHTTPManager(baseURL, mgrTok, "mgr-d-13", 13, false,
		func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
			return assistantwire.HTTPResponse{
				Status: http.StatusOK,
				Header: http.Header{"Content-Type": {"application/json"}},
				Body:   []byte(`{"served_by":"mgr-d-13","op_id":"` + http.Header(req.Header).Get("X-Persona-Op-Id") + `"}`),
			}
		}, nil, nil,
	)
	doneD := make(chan error, 1)
	go func() { doneD <- clientD.Run(ctxD) }()
	if err := clientD.Wait(t.Context()); err != nil {
		t.Fatalf("clientD(13) Wait: %v", err)
	}
	select {
	case out := <-heldCh:
		if out.err != nil || out.code != http.StatusOK || !strings.Contains(out.body, `"served_by":"mgr-d-13"`) {
			t.Fatalf("held POST after higher-epoch hello = (%d, %q, %v), want 200 from mgr-d-13", out.code, out.body, out.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("held POST did not release on higher-epoch non-probation hello (P0-2)")
	}

	cancelA()
	cancelB()
	cancelD()
	<-doneA
	<-doneB
	<-doneD

	// 4. P1-8: Stop Hub #1 and start Hub #2 on SAME hubDSN -> persisted bus_identities.writer_epoch (13)
	//    MUST reject stale manager at epoch 12 across Hub restart!
	stopHub1()
	addr2 := upgradetest.Address(t)
	baseURL2, _ := startTestHubProcess(t, home, addr2, hubDSN)

	staleCtx, staleCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer staleCancel()
	staleErr := make(chan *rpc.Error, 1)
	staleMgr := makeMockHTTPManager(baseURL2, mgrTok, "mgr-stale-after-restart", 12, false, nil, nil, func(err *rpc.Error) {
		select {
		case staleErr <- err:
		default:
		}
		staleCancel()
	})
	staleDone := make(chan error, 1)
	go func() { staleDone <- staleMgr.Run(staleCtx) }()
	select {
	case re := <-staleErr:
		if re == nil || re.Code != bus.CodeStaleConnection {
			t.Fatalf("post-restart stale manager(12 < persisted 13) err = %v, want %s", re, bus.CodeStaleConnection)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Hub #2 did not reject stale writer_epoch=12 persisted in bus_identities.writer_epoch (P1-8)")
	}
	<-staleDone
}
