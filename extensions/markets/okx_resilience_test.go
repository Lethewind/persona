package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

type marketsRoundTripper func(*http.Request) (*http.Response, error)

func (rt marketsRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return rt(req)
}

func marketsResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestOKXResilienceMixedWatchlist(t *testing.T) {
	blocked := make(chan struct{}, 2)
	unblock := make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	defer release()
	var slow atomic.Bool
	var slowRequests atomic.Int32
	o := newOKX(okxBase)
	start := time.Now()
	var elapsed atomic.Int64
	o.clock = func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
	o.http.Timeout = 4 * time.Second
	o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
		if slow.Load() {
			slowRequests.Add(1)
			select {
			case blocked <- struct{}{}:
			default:
			}
			select {
			case <-unblock:
				return marketsResponse(http.StatusServiceUnavailable, ""), nil
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		id := r.URL.Query().Get("instId")
		if id == "BTC-USDT" {
			return marketsResponse(http.StatusOK, `{"code":"0","data":[`+tickerJSON(id, "SPOT", "50000", "48000")+`]}`), nil
		}
		return marketsResponse(http.StatusOK, `{"code":"51001","data":[]}`), nil
	})
	fixture, err := os.ReadFile("testdata/tencent/quotes.gbk")
	if err != nil {
		t.Fatal(err)
	}
	var stockRequests atomic.Int32
	tx := newTencent(tencentBase)
	tx.http.Transport = marketsRoundTripper(func(*http.Request) (*http.Response, error) {
		stockRequests.Add(1)
		return marketsResponse(http.StatusOK, string(fixture)), nil
	})
	p := newPlugin(func(string, ...any) {})
	p.srcs = sources{o, &txMarket{tx, mCN}}
	if err := p.configure(pluginkit.InitParams{
		Config: json.RawMessage(`{"watchlist":["BTC-USDT","SOL-USDT","cn:600519"]}`),
	}); err != nil {
		t.Fatal(err)
	}
	initial := texts(render(t, p, "", 5))
	if !strings.Contains(initial, "50000.00") || !strings.Contains(initial, "→open:cn:600519.SH") {
		t.Fatalf("initial watchlist was not loaded:\n%s", initial)
	}
	before := stockRequests.Load()
	elapsed.Store(int64(max(quotesFor, alertsFresh)))
	slow.Store(true)

	type actionResult struct {
		out any
		err error
	}
	done := make(chan actionResult, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		out, err := p.uiAction(ctx, nil, req("", "refresh", nil, 5))
		done <- actionResult{out, err}
	}()
	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("OKX refresh never started")
	}
	o.mu.Lock()
	read := o.viewRead
	o.mu.Unlock()
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatal(res.err)
		}
		v := *res.out.(pluginkit.ActionResult).View
		checkView(t, v)
		if stockRequests.Load() != before+1 {
			t.Fatal("Tencent quotes were not refreshed while OKX was blocked")
		}
		var btc, sol, stock pluginkit.Item
		for _, sec := range v.Sections {
			for _, it := range sec.Items {
				if it.Action == nil {
					continue
				}
				switch it.Action.ID {
				case "open:okx:BTC-USDT":
					btc = it
				case "open:okx:SOL-USDT":
					sol = it
				case "open:cn:600519.SH":
					stock = it
				}
			}
		}
		if btc.Value != "50000.00" || btc.Subtitle != "缓存行情 · 截至 1/2 08:00" {
			t.Errorf("last OKX quote should be identified as cached: %+v", btc)
		}
		if sol.Title == "" || sol.Value != "" {
			t.Errorf("a symbol without a prior quote should have no price: %+v", sol)
		}
		if stock.Value == "" {
			t.Errorf("stock price missing from the refreshed view:\n%s", texts(v))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the watchlist waited for OKX response headers")
	}
	cancel()
	if read == nil {
		t.Fatal("no in-flight OKX read for the overview card to share")
	}
	cardCtx, stopCard := context.WithTimeout(t.Context(), time.Second)
	defer stopCard()
	card, err := p.card(cardCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, card)
	if cardCtx.Err() != nil || !strings.Contains(texts(card), "贵州茅台") {
		t.Fatalf("the overview card did not return stock quotes before OKX responded:\n%s", texts(card))
	}
	release()
	select {
	case <-read.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the detached OKX read did not finish")
	}
	if slowRequests.Load() != 2 {
		t.Fatalf("two views should share one read of BTC and SOL, got %d requests", slowRequests.Load())
	}
	if _, err := p.toolQuote(t.Context(), []string{"okx:BTC-USDT"}); err == nil {
		t.Error("the tool accepted a stale price during the outage")
	}
	if err := p.alerts.add(Alert{ID: "outage", Ref: "okx:BTC-USDT", Kind: "above", Value: 49000}); err != nil {
		t.Fatal(err)
	}
	p.checkAlerts(t.Context(), alertsFresh)
	if p.alerts.all()[0].Met != nil {
		t.Error("a stale quote triggered a price alert")
	}
	render(t, p, "", 5)
	st, _ := p.cStatus(t.Context(), nil, nil)
	if got := st.(connectorStatus); got.State != "error" || !strings.Contains(got.Error, "503") {
		t.Errorf("a healthy stock read masked the OKX outage: %+v", got)
	}
}

func TestOKXResilienceTimeoutBackoff(t *testing.T) {
	var requests atomic.Int32
	o := newOKX(okxBase)
	o.http.Timeout = 100 * time.Millisecond
	o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		if r.URL.Path == "/api/v5/market/tickers" {
			return marketsResponse(http.StatusOK, `{"code":"0","data":[]}`), nil
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	ctx := t.Context()
	if _, err := o.Quote(ctx, "BTC-USDT", 0); err == nil {
		t.Fatal("expected a timeout")
	}
	if _, err := o.Quote(ctx, "SOL-USDT", 0); err == nil {
		t.Fatal("expected the previous provider failure")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("the ticker endpoint was called %d times during backoff, want 1", got)
	}
	if _, err := o.Search(ctx, "BTC", 5, 0); err != nil {
		t.Fatalf("a ticker timeout should not block the bulk ticker endpoint: %v", err)
	}
}

func TestOKXResilienceCandlesBackoff(t *testing.T) {
	at := time.Now()
	o := newOKX(okxBase)
	o.clock = func() time.Time { return at }
	var tickerRequests, candleRequests int
	o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/v5/market/ticker":
			tickerRequests++
			id := r.URL.Query().Get("instId")
			last := "50000"
			if id == "ETH-USDT" {
				last = "2900"
			}
			body := `{"code":"0","data":[` + tickerJSON(id, "SPOT", last, last) + `]}`
			return marketsResponse(http.StatusOK, body), nil
		case "/api/v5/market/candles":
			candleRequests++
			return marketsResponse(http.StatusBadGateway, ""), nil
		default:
			t.Errorf("unexpected OKX path: %s", r.URL.Path)
			return marketsResponse(http.StatusNotFound, ""), nil
		}
	})
	var logs int
	p := newPlugin(func(string, ...any) { logs++ })
	p.srcs = sources{o}
	ctx := t.Context()
	btc, eth := Ref{"okx", "BTC-USDT"}, Ref{"okx", "ETH-USDT"}
	if q, err := p.quote(ctx, btc); err != nil || q.Last != 50000 {
		t.Fatalf("could not cache the BTC quote: %+v, %v", q, err)
	}
	_, outage := p.candles(ctx, eth, "1H", 10)
	if outage == nil || !strings.Contains(outage.Error(), "502") {
		t.Fatalf("expected a candle outage, got %v", outage)
	}
	if q, err := p.quote(ctx, btc); err != nil || q.Last != 50000 || tickerRequests != 1 {
		t.Errorf("fresh BTC quote during candle outage: %+v, %v, %d ticker requests", q, err, tickerRequests)
	}
	if q, err := p.quote(ctx, eth); err != nil || q.Last != 2900 || tickerRequests != 2 {
		t.Errorf("live ETH quote during candle outage: %+v, %v, %d ticker requests", q, err, tickerRequests)
	}
	requireOKXConnectorStatus(t, p, "error", outage.Error())
	if _, err := p.candles(ctx, eth, "1H", 10); err == nil || !strings.Contains(err.Error(), "502") || candleRequests != 1 || logs != 1 {
		t.Fatalf("candle backoff: %v, %d candle requests, %d logs", err, candleRequests, logs)
	}
	at = at.Add(okxBackoffMin)
	if q, err := p.quote(ctx, eth); err != nil || q.Last != 2900 || tickerRequests != 3 || candleRequests != 1 {
		t.Fatalf("quote after the idle candle backoff expired: %+v, %v, %d ticker requests, %d candle requests", q, err, tickerRequests, candleRequests)
	}
	requireOKXConnectorStatus(t, p, "ok", "")
	if _, err := p.candles(ctx, eth, "1H", 10); err == nil || !strings.Contains(err.Error(), "502") || candleRequests != 2 || logs != 2 {
		t.Fatalf("renewed candle outage: %v, %d candle requests, %d logs", err, candleRequests, logs)
	}
	at = at.Add(2*okxBackoffMin - time.Millisecond)
	if _, err := p.candles(ctx, eth, "1H", 10); err == nil || !strings.Contains(err.Error(), "502") || candleRequests != 2 {
		t.Fatalf("candle backoff after a second failure: %v, %d candle requests", err, candleRequests)
	}
}

func TestOKXResilienceFreshCacheDuringTickerBackoff(t *testing.T) {
	at := time.Now()
	o := newOKX(okxBase)
	o.clock = func() time.Time { return at }
	var requests int
	o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
		requests++
		id := r.URL.Query().Get("instId")
		if id == "ETH-USDT" {
			return marketsResponse(http.StatusBadGateway, ""), nil
		}
		body := `{"code":"0","data":[` + tickerJSON(id, "SPOT", "50000", "48000") + `]}`
		return marketsResponse(http.StatusOK, body), nil
	})
	p := newPlugin(t.Logf)
	p.srcs = sources{o}
	ctx := t.Context()
	btc, eth, sol := Ref{"okx", "BTC-USDT"}, Ref{"okx", "ETH-USDT"}, Ref{"okx", "SOL-USDT"}
	if q, err := p.quote(ctx, btc); err != nil || q.Last != 50000 {
		t.Fatalf("could not cache the BTC quote: %+v, %v", q, err)
	}
	_, outage := p.quote(ctx, eth)
	if outage == nil || !strings.Contains(outage.Error(), "502") {
		t.Fatalf("expected a ticker outage, got %v", outage)
	}
	if q, err := p.quote(ctx, btc); err != nil || q.Last != 50000 || requests != 2 {
		t.Errorf("fresh BTC quote during ticker backoff: %+v, %v, %d requests", q, err, requests)
	}
	requireOKXConnectorStatus(t, p, "error", outage.Error())
	if _, err := p.quote(ctx, sol); err == nil || !strings.Contains(err.Error(), "502") || requests != 2 {
		t.Fatalf("uncached SOL quote during ticker backoff: %v, %d requests", err, requests)
	}
	at = at.Add(okxBackoffMin)
	requireOKXConnectorStatus(t, p, "error", outage.Error())
	if q, err := p.quote(ctx, btc); err != nil || q.Last != 50000 || requests != 3 {
		t.Fatalf("live BTC quote after ticker backoff: %+v, %v, %d requests", q, err, requests)
	}
	requireOKXConnectorStatus(t, p, "ok", "")
}

func requireOKXConnectorStatus(t *testing.T, p *plugin, state, readError string) {
	t.Helper()
	result, err := p.cStatus(t.Context(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.(connectorStatus); got.State != state || got.Error != readError || got.LastSync == nil {
		t.Fatalf("connector status: %+v, want state %q, error %q and a last sync", got, state, readError)
	}
}

func TestOKXResilienceBackgroundRedraw(t *testing.T) {
	unblock := make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	defer release()
	var requests atomic.Int32
	o := newOKX(okxBase)
	o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		select {
		case <-unblock:
			body := `{"code":"0","data":[` + tickerJSON("BTC-USDT", "SPOT", "50123", "48000") + `]}`
			return marketsResponse(http.StatusOK, body), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	p := newPlugin(t.Logf)
	p.srcs = sources{o, stocks{}}
	h := startProtocol(t, p)
	m := h.call(t, "initialize", map[string]any{
		"protocol": 1,
		"config":   map[string]any{"watchlist": []string{"BTC", "us:AAPL"}},
		"plugin":   map[string]string{"id": "markets", "version": version},
		"active":   map[string][]string{"ui": {"watchlist"}},
	})
	if m.Error != nil {
		t.Fatal(m.Error)
	}
	draw := func() string {
		m := h.call(t, "ui.render", map[string]any{"contribution": "watchlist", "ui_version": 5})
		var v pluginkit.View
		if m.Error != nil || json.Unmarshal(m.Result, &v) != nil {
			t.Fatalf("ui.render: %s, %v", m.Result, m.Error)
		}
		return texts(v)
	}
	if got := draw(); !strings.Contains(got, "Example Apple") || strings.Contains(got, "50123.00") {
		t.Fatalf("the first view should contain stocks while OKX is pending:\n%s", got)
	}
	release()
	select {
	case event := <-h.events:
		if event != "ui.invalidate" {
			t.Fatalf("unexpected hub event: %s", event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the hub was not notified when slow OKX quotes arrived")
	}
	if got := draw(); !strings.Contains(got, "50123.00") || requests.Load() != 1 {
		t.Fatalf("the redraw should show the completed OKX quote from cache:\n%s", got)
	}
}

func TestOKXResilienceLogDedup(t *testing.T) {
	o := newOKX(okxBase)
	at := time.Now()
	o.clock = func() time.Time { return at }
	limited := true
	o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
		if limited {
			return marketsResponse(http.StatusTooManyRequests, ""), nil
		}
		body := `{"code":"0","data":[` + tickerJSON(r.URL.Query().Get("instId"), "SPOT", "50123", "48000") + `]}`
		return marketsResponse(http.StatusOK, body), nil
	})
	var logs int
	p := newPlugin(func(string, ...any) { logs++ })
	p.srcs = sources{o}
	ctx := t.Context()
	for _, id := range []string{"BTC-USDT", "SOL-USDT", "BTC-USDT"} {
		if _, err := p.quote(ctx, Ref{"okx", id}); err == nil {
			t.Fatal("expected a provider error")
		}
	}
	if logs != 1 {
		t.Fatalf("logged %d times during the same OKX outage, want 1", logs)
	}
	at = at.Add(okxBackoffMin)
	limited = false
	if _, err := p.quote(ctx, Ref{"okx", "BTC-USDT"}); err != nil {
		t.Fatal(err)
	}
	limited = true
	if _, err := p.quote(ctx, Ref{"okx", "SOL-USDT"}); !errors.Is(err, ErrRateLimited) || logs != 2 {
		t.Fatalf("the new outage after recovery should log once: %v, %d logs", err, logs)
	}
}

func TestOKXResilienceBackoffRecovery(t *testing.T) {
	at := time.Now()
	o := newOKX(okxBase)
	o.clock = func() time.Time { return at }
	requests := 0
	recovered := false
	o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
		requests++
		if !recovered {
			return marketsResponse(http.StatusServiceUnavailable, `{"code":"0","data":[]}`), nil
		}
		price := tickerJSON(r.URL.Query().Get("instId"), "SPOT", "50123", "48000")
		return marketsResponse(http.StatusOK, `{"code":"0","data":[`+price+`]}`), nil
	})
	ctx := t.Context()
	for i, seconds := range []int{30, 60, 120, 240, 300, 300} {
		if _, err := o.Quote(ctx, "BTC-USDT", 0); err == nil || !strings.Contains(err.Error(), "503") {
			t.Fatalf("request %d should report HTTP 503, got %v", i+1, err)
		}
		at = at.Add(time.Duration(seconds)*time.Second - time.Millisecond)
		if _, err := o.Quote(ctx, "SOL-USDT", 0); err == nil || requests != i+1 {
			t.Fatalf("request %d escaped a %ds backoff: %v, %d HTTP requests", i+1, seconds, err, requests)
		}
		at = at.Add(time.Millisecond)
	}
	recovered = true
	if q, err := o.Quote(ctx, "BTC-USDT", 0); err != nil || q.Last != 50123 {
		t.Fatalf("fresh price after recovery: %+v, %v", q, err)
	}
	recovered = false
	if _, err := o.Quote(ctx, "SOL-USDT", 0); err == nil {
		t.Fatal("expected a new outage")
	}
	at = at.Add(30 * time.Second)
	recovered = true
	if q, err := o.Quote(ctx, "SOL-USDT", 0); err != nil || q.Last != 50123 {
		t.Fatalf("the backoff should reset to 30s after recovery: %+v, %v", q, err)
	}
}

func TestOKXResilienceConcurrentProbeFailure(t *testing.T) {
	o := newOKX(okxBase)
	at := time.Now()
	o.clock = func() time.Time { return at }
	solStarted := make(chan struct{})
	failSOL := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var requests atomic.Int32
	o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		switch r.URL.Query().Get("instId") {
		case "BTC-USDT":
			select {
			case <-solStarted:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			return marketsResponse(http.StatusOK, `{"code":"0","data":[`+tickerJSON("BTC-USDT", "SPOT", "50000", "48000")+`]}`), nil
		case "SOL-USDT":
			close(solStarted)
			select {
			case <-failSOL:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return marketsResponse(http.StatusServiceUnavailable, ""), nil
	})
	if _, err := o.Quote(ctx, "ETH-USDT", 0); err == nil {
		t.Fatal("expected initial provider failure")
	}
	at = at.Add(okxBackoffMin)
	read := func(id string) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := o.Quote(ctx, id, 0)
			done <- err
		}()
		return done
	}
	btc, sol := read("BTC-USDT"), read("SOL-USDT")
	if err := <-btc; err != nil {
		t.Fatalf("the first probe should succeed: %v", err)
	}
	close(failSOL)
	if err := <-sol; err == nil || ctx.Err() != nil {
		t.Fatalf("the second probe should fail with an upstream error: %v", err)
	}
	at = at.Add(2*okxBackoffMin - time.Millisecond)
	if _, err := o.Quote(ctx, "ETH-USDT", 0); err == nil || requests.Load() != 3 {
		t.Fatalf("the late failure should renew backoff: %v, %d requests", err, requests.Load())
	}
}

func TestOKXResilienceCachedBulkQuotes(t *testing.T) {
	at := time.Now()
	o := newOKX(okxBase)
	o.clock = func() time.Time { return at }
	body := `{"code":"0","data":[` + tickerJSON("BTC-USDT", "SPOT", "50000", "48000") + `]}`
	o.http.Transport = marketsRoundTripper(func(*http.Request) (*http.Response, error) {
		return marketsResponse(http.StatusOK, body), nil
	})
	ids := []string{"BTC-USDT", "SOL-USDT", "ETH-USDT", "XRP-USDT", "DOGE-USDT", "BNB-USDT"}
	ctx := t.Context()
	before, err := o.Quotes(ctx, ids, 0)
	if err != nil || len(before) != 1 {
		t.Fatalf("could not seed bulk quote cache: %v, %v", before, err)
	}
	for _, bad := range []string{`{"code":"0","data":{}}`, `{"code":"0","data":null}`} {
		body = bad
		if _, err := o.Quotes(ctx, ids, 0); err == nil {
			t.Fatal("malformed bulk quote was accepted")
		}
	}
	snapshot := o.cachedWatchQuotes(ids[:2])
	if q := snapshot["BTC-USDT"]; len(snapshot) != 1 || q.Last != before["BTC-USDT"].Last || !q.At.Equal(before["BTC-USDT"].At) {
		t.Fatalf("last-known-good quote from the bulk endpoint was lost: %v", snapshot)
	}
	at = at.Add(time.Hour)
	if got := o.cachedWatchQuotes(ids); len(got) != 0 {
		t.Fatalf("expired quotes were still available for display: %v", got)
	}
}

func TestOKXResilienceCallerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o := newOKX(okxBase)
	requests := 0
	o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			cancel()
			return nil, r.Context().Err()
		}
		return marketsResponse(http.StatusOK, `{"code":"51001","data":[]}`), nil
	})
	p := newPlugin(func(string, ...any) { t.Error("cancellation and a missing instrument should not log") })
	p.srcs = sources{o}
	if _, err := p.quote(ctx, Ref{"okx", "BTC-USDT"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancellation: %v", err)
	}
	if _, err := p.quote(t.Context(), Ref{"okx", "SOL-USDT"}); !errors.Is(err, ErrNotFound) || requests != 2 {
		t.Fatalf("the next quote should reach OKX: %v, %d HTTP requests", err, requests)
	}
}

func TestOKXResilienceProxy(t *testing.T) {
	const child = "MARKETS_TEST_PROXY_CHILD"
	const proxy = "http://proxy.example.test:3128"
	if os.Getenv(child) == "1" {
		o := newOKX(okxBase)
		tr, ok := o.http.Transport.(*http.Transport)
		if !ok || tr.Proxy == nil {
			t.Fatal("OKX needs a proxy-aware HTTP transport")
		}
		if tr.DialContext == nil || tr.TLSHandshakeTimeout <= 0 || tr.ResponseHeaderTimeout <= 0 || o.http.Timeout <= 0 {
			t.Fatal("the OKX client must bound connection setup, response headers and the whole request")
		}
		req, err := http.NewRequest(http.MethodGet, okxBase+tickerPath("BTC-USDT"), nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := tr.Proxy(req)
		if err != nil {
			t.Fatal(err)
		}
		if os.Getenv("NO_PROXY") == "www.okx.com" {
			if got != nil {
				t.Fatalf("NO_PROXY should bypass the proxy, got %s", got)
			}
		} else if got == nil || got.String() != proxy {
			t.Fatalf("HTTPS_PROXY was ignored: %v", got)
		}
		return
	}
	for _, bypass := range []string{"other.example.test", "www.okx.com"} {
		t.Run(bypass, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOKXResilienceProxy$")
			cmd.Env = append(os.Environ(), child+"=1", "HTTPS_PROXY="+proxy, "NO_PROXY="+bypass)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("proxy subprocess: %v\n%s", err, out)
			}
		})
	}
}

func TestOKXResilienceRedirectStaysOnDeclaredHost(t *testing.T) {
	o := newOKX(okxBase)
	var hosts []string
	o.http.Transport = marketsRoundTripper(func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		resp := marketsResponse(http.StatusFound, "")
		resp.Header = http.Header{"Location": {"https://other.example.test/ticker"}}
		return resp, nil
	})
	if _, err := o.Quote(t.Context(), "BTC-USDT", 0); err == nil {
		t.Fatal("expected a rejected redirect")
	}
	if len(hosts) != 1 || hosts[0] != "www.okx.com" {
		t.Fatalf("OKX requested an undeclared host: %v", hosts)
	}
}
