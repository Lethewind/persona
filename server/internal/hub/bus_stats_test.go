package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestBusStatsFlushesPerMinute(t *testing.T) {
	t.Setenv(envBusStats, "1")
	synctest.Test(t, func(t *testing.T) {
		var journal syncBuffer
		h := &Hub{logger: log.New(&journal, "", 0)}
		h.bus.stats = newBusStats(h.logf)
		if h.bus.stats == nil {
			t.Fatal("bus stats disabled with setting enabled")
		}
		defer h.bus.stats.flush(true)
		attach := func(id string) *rpc.Peer {
			c := &busConn{ident: db.BusIdentity{ID: id}, peer: rpc.New("h", io.Discard)}
			h.observeBus(c)
			return c.peer
		}
		first, replaced, other := attach("manager-a"), attach("manager-a"), attach("manager-b")
		minute := time.Now().UTC().Truncate(time.Minute)
		wantRow := func(minute time.Time, manager string, generation int, key string, count, total, largest int) string {
			return fmt.Sprintf("bus traffic minute=%s manager=%q generation=%d %s count=%d frame_bytes=%d max_frame_bytes=%d", minute.Format(time.RFC3339), manager, generation, key, count, total, largest)
		}
		expect := func(rows ...string) {
			t.Helper()
			synctest.Wait()
			lines := journal.Drain()
			got := strings.Split(strings.TrimSpace(lines), "\n")
			if len(got) != len(rows) {
				t.Fatalf("got %d rows, want %d\n%s", len(got), len(rows), lines)
			}
			for _, row := range rows {
				if !strings.Contains(lines, row+"\n") {
					t.Errorf("missing row %s\n%s", row, lines)
				}
			}
		}

		notice := rpc.FrameObservation{Inbound: true, Kind: rpc.FrameEvent, Name: assistantwire.EventBroadcast, Bytes: 100}
		first.ObserveFrame(notice)
		replaced.ObserveFrame(notice)
		other.ObserveFrame(notice)
		notice.Bytes = 130
		first.ObserveFrame(notice)
		notice.Bytes = 90
		first.ObserveFrame(notice)
		first.ObserveFrame(rpc.FrameObservation{Kind: rpc.FrameEvent, Name: assistantwire.EventBroadcast, Bytes: 75})
		route := `GET /api/v1/items/{item}`
		first.ObserveFrame(rpc.FrameObservation{Kind: rpc.FrameRequest, Name: assistantwire.MethodHTTP, Detail: route, Bytes: 150})
		first.ObserveFrame(rpc.FrameObservation{Inbound: true, Kind: rpc.FrameReply, Name: assistantwire.MethodHTTP, Detail: route, Bytes: 750})
		first.ObserveFrame(rpc.FrameObservation{Inbound: true, Kind: rpc.FrameEvent, Name: "peer-supplied-label", Bytes: 59})
		first.ObserveFrame(rpc.FrameObservation{Kind: rpc.FrameReply, Name: "peer-supplied-method", Bytes: 62})

		end := minute.Add(time.Minute)
		synctest.Sleep(time.Until(end) - time.Second)
		synctest.Wait()
		if lines := journal.String(); lines != "" {
			t.Fatalf("logged before the minute ended:\n%s", lines)
		}
		synctest.Sleep(time.Second)
		inEvent := `direction=in event="ws.broadcast"`
		expect(
			wantRow(minute, "manager-a", 1, inEvent, 3, 320, 130),
			wantRow(minute, "manager-a", 2, inEvent, 1, 100, 100),
			wantRow(minute, "manager-b", 3, inEvent, 1, 100, 100),
			wantRow(minute, "manager-a", 1, `direction=out event="ws.broadcast"`, 1, 75, 75),
			wantRow(minute, "manager-a", 1, `direction=out method="http.request" route="`+route+`"`, 1, 150, 150),
			wantRow(minute, "manager-a", 1, `direction=in method="http.request:resp" route="`+route+`"`, 1, 750, 750),
			wantRow(minute, "manager-a", 1, `direction=in event="unknown"`, 1, 59, 59),
			wantRow(minute, "manager-a", 1, `direction=out method="unknown:resp"`, 1, 62, 62),
		)

		replaced.ObserveFrame(notice)
		synctest.Sleep(time.Minute)
		expect(wantRow(end, "manager-a", 2, inEvent, 1, 90, 90))
		synctest.Sleep(time.Minute)
		synctest.Wait()
		if lines := journal.String(); lines != "" {
			t.Fatalf("logged during an idle minute:\n%s", lines)
		}
	})
}

func TestBusStatsOff(t *testing.T) {
	for _, setting := range []string{"", "0"} {
		t.Setenv(envBusStats, setting)
		synctest.Test(t, func(t *testing.T) {
			var journal syncBuffer
			h := &Hub{logger: log.New(&journal, "", 0)}
			h.bus.stats = newBusStats(h.logf)
			c := &busConn{ident: db.BusIdentity{ID: "manager-a"}, peer: rpc.New("h", io.Discard)}
			h.observeBus(c)
			if h.bus.stats != nil || c.peer.ObserveFrame == nil {
				t.Fatalf("bus stats=%v observe=%v with setting %q", h.bus.stats, c.peer.ObserveFrame != nil, setting)
			}
			requireNoError(t, c.peer.Notify(assistantwire.EventBroadcast, rpc.Marshaled(`{}`)))
			event := `{"event":"ws.broadcast","params":{}}` + "\n"
			if err := c.peer.Serve(context.Background(), strings.NewReader(event)); !errors.Is(err, io.EOF) {
				t.Fatalf("receive event: %v", err)
			}
			if got := h.bus.counters.Snapshot().TotalFrames(); got < 2 {
				t.Fatalf("native bus counters recorded %d frames, want >= 2", got)
			}
			synctest.Sleep(time.Minute)
			if lines := journal.String(); lines != "" {
				t.Fatalf("bus stats logged with setting %q:\n%s", setting, lines)
			}
		})
	}
}

func TestBusStatsHTTPRoute(t *testing.T) {
	t.Setenv(envBusStats, "1")
	synctest.Test(t, func(t *testing.T) {
		var journal syncBuffer
		h := &Hub{logger: log.New(&journal, "", 0)}
		h.bus.stats = newBusStats(h.logf)
		defer h.bus.stats.flush(true)

		requests, toManager := io.Pipe()
		responses, toHub := io.Pipe()
		defer toManager.Close()
		defer toHub.Close()
		ctx := context.Background()
		c := &busConn{ident: db.BusIdentity{ID: "manager-a"}, peer: rpc.New("h", toManager)}
		h.bus.current = map[string]*busConn{c.ident.ID: c}
		h.observeBus(c)
		manager := rpc.New("m", toHub)
		manager.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
			if method != assistantwire.MethodHTTP || req.Path != "/api/v1/items/private-item" {
				return nil, fmt.Errorf("unexpected forwarded request %s %s", method, req.Path)
			}
			return assistantwire.HTTPResponse{Body: []byte("private answer")}, nil
		}
		go func() { _ = c.peer.Serve(ctx, responses) }()
		go func() { _ = manager.Serve(ctx, requests) }()

		mux := http.NewServeMux()
		const route = "GET /api/v1/items/{item}"
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) { h.forwardHTTP(w, r, c.ident.ID) })
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/items/private-item?query=private", nil))
		if w.Code != http.StatusOK || w.Body.String() != "private answer" {
			t.Fatalf("forwarded response = %d %s", w.Code, w.Body)
		}
		synctest.Sleep(time.Minute)
		synctest.Wait()
		lines := journal.String()
		for _, want := range []string{`direction=out method="http.request" route="` + route + `" count=1`, `direction=in method="http.request:resp" route="` + route + `" count=1`} {
			if !strings.Contains(lines, want) {
				t.Errorf("missing %q in:\n%s", want, lines)
			}
		}
		if strings.Contains(lines, "private") {
			t.Fatalf("request or response data in bus stats:\n%s", lines)
		}
	})
}

func TestBusStatsDeviceOp(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		ctx          context.Context
		method, want string
	}{
		{ctx, "session.item", "session.item"}, {withCaller(ctx, "manager-a"), "session.items", "session.items"}, {withCaller(ctx, "manager-a"), "some-private-id", ""},
	} {
		if got := busStatsDeviceOp(tc.ctx, tc.method); got != tc.want {
			t.Errorf("detail for %s = %q, want %q", tc.method, got, tc.want)
		}
	}
}
