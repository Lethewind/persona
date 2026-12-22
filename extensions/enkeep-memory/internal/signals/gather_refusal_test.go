package signals

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestGatherReadsSwitchedConversationAtListedRoot(t *testing.T) {
	var mu sync.Mutex
	var reads []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/sessions":
			switch {
			case r.URL.Query().Get("include_inactive") == "1":
				fmt.Fprint(w, `{"history":{"complete":true},"sessions":[
					{"machine_id":"root-host","session_id":"root","started_at":"2026-01-11T10:00:00Z","updated_at":"2026-01-12T10:00:00Z"},
					{"machine_id":"worker-host","session_id":"segment-1","updated_at":"2026-01-12T11:00:00Z"},
					{"machine_id":"worker-host","session_id":"segment-2","updated_at":"2026-01-12T12:00:00Z"}
				]}`)
			case r.URL.Query().Get("cursor") == "":
				fmt.Fprint(w, `{"has_more":true,"next_cursor":"page-2","sessions":[
					{"machine_id":"root-host","session_id":"root","execution_machine_id":"worker-host","assistant":true,"rev":22,"started_at":"2026-01-13T10:00:00Z","updated_at":"2026-01-13T10:00:00Z"}
				]}`)
			default:
				fmt.Fprint(w, `{"sessions":[
					{"machine_id":"root-host","session_id":"root","execution_machine_id":"worker-host","assistant":true,"rev":23,"started_at":"2026-01-13T10:00:00Z","updated_at":"2026-01-13T11:00:00Z"},
					{"machine_id":"worker-host","session_id":"ordinary","root_session_id":"unrelated-thread","updated_at":"2026-01-12T12:00:00Z"}
				]}`)
			}
		case "/api/v1/sessions/root-host/root/items":
			reads = append(reads, r.URL.Path+"?"+r.URL.RawQuery)
			fmt.Fprint(w, `{"items":[{"seq":81,"ts":"2026-01-12T10:00:00Z","role":"user","kind":"text","text":"A first message."},
				{"seq":82,"ts":"2026-01-12T12:00:00Z","role":"user","kind":"text","text":"A message after switching."}]}`)
		case "/api/v1/sessions/worker-host/segment-1/items", "/api/v1/sessions/worker-host/segment-2/items":
			reads = append(reads, r.URL.Path)
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"code":"bad_request","error":"Open this message through its conversation.","delivered":"none"}`)
		case "/api/v1/sessions/worker-host/ordinary/items":
			reads = append(reads, r.URL.Path+"?"+r.URL.RawQuery)
			fmt.Fprint(w, `{"items":[{"seq":1,"ts":"2026-01-12T12:00:00Z","role":"user","kind":"text","text":"An ordinary session message."}]}`)
		default:
			if strings.HasSuffix(r.URL.Path, "/items") {
				t.Errorf("unexpected item address %s", r.URL.Path)
			}
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()
	const scanDay = "2026-01-12"
	root := "agents/root-host/root"
	ordinary := "agents/worker-host/ordinary"
	o := Options{Hub: &hubapi.HTTP{Base: srv.URL, Client: srv.Client()}}
	sd := &side{Read: map[string]Cursor{root: {Seq: 80, Day: "2026-01-11"}}}
	for range 2 {
		g, err := gather(context.Background(), o, scanDay, sd)
		if err != nil {
			t.Fatal(err)
		}
		if len(g.Sessions) != 2 || g.session(root) == nil || !g.session(root).Assistant || g.session(root).Rev != 23 || g.session(ordinary) == nil {
			t.Fatalf("unexpected gathered sessions: %+v", g.Sessions)
		}
		got := g.userMsgs()
		if len(got) != 3 || got[0].Ref != root {
			t.Fatalf("root and ordinary session messages = %+v", got)
		}
		if want := (map[string]Cursor{root: {Seq: 82, Day: scanDay}, ordinary: {Seq: 1, Day: scanDay}}); !reflect.DeepEqual(sd.Read, want) {
			t.Fatalf("read cursors = %+v, want %+v", sd.Read, want)
		}
		if len(sd.ReadRefusals) != 2 {
			t.Fatalf("expected a refusal for each unmapped physical segment, got %+v", sd.ReadRefusals)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"/api/v1/sessions/root-host/root/items?after_seq=20&fold_work=1",
		"/api/v1/sessions/root-host/root/items?after_seq=0&fold_work=1",
		"/api/v1/sessions/worker-host/ordinary/items?after_seq=0&fold_work=1",
		"/api/v1/sessions/worker-host/ordinary/items?after_seq=0&fold_work=1",
		"/api/v1/sessions/worker-host/segment-1/items",
		"/api/v1/sessions/worker-host/segment-2/items",
	}
	slices.Sort(reads)
	slices.Sort(want)
	if !slices.Equal(reads, want) {
		t.Fatalf("item requests = %v, want %v", reads, want)
	}
}

func TestSignalsPersistsItemRefusalsAndRetries(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		delay      time.Duration
		change     string
	}{
		{"private_segment", `{"code":"bad_request","error":"请通过所属对话打开这条消息。"}`, 409, 0, "updated_at"},
		{"permission_denied", `{"code":"permission_denied","scope":"agents.read"}`, 403, 0, "manager"},
		{"other_manager", `{"code":"no_device","reason":"another_managers_machine"}`, 409, 0, "manager"},
		{"conversation_deleted", `{"code":"conversation_deleted"}`, 410, 0, "rev"},
		{"identity_conflict", `{"code":"identity_conflict"}`, 409, time.Hour, "source_kind"},
		{"runtime_away", `{"code":"runtime_away"}`, 409, 5 * time.Minute, ""},
		{"not_found", `{"code":"not_found"}`, 404, time.Hour, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const scanDay = "2026-01-12"
			const ref = "agents/machine/test-session"
			const itemPath = "/api/v1/sessions/machine/test-session/items"
			const firstUpdate = "2026-01-12T10:00:00Z"
			var mu sync.Mutex
			row := map[string]any{"machine_id": "machine", "session_id": "test-session", "updated_at": firstUpdate}
			reads := 0
			serveItems := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case "/api/v1/sessions":
					if r.URL.Query().Get("include_inactive") == "1" {
						fmt.Fprint(w, `{"history":{"complete":true}}`)
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"sessions": []any{row, row}})
				case itemPath:
					reads++
					if !serveItems {
						w.WriteHeader(tc.status)
						fmt.Fprint(w, tc.body)
						return
					}
					fmt.Fprint(w, `{"items":[{"seq":7,"ts":"2026-01-12T12:00:00Z","role":"assistant","kind":"text","text":"A reply."}]}`)
				default:
					fmt.Fprint(w, `{}`)
				}
			}))
			defer srv.Close()

			now := time.Date(2026, 1, 13, 0, 0, 0, 0, time.UTC)
			first := now
			var logs []string
			o := Options{Dir: t.TempDir(), Now: func() time.Time { return now }, Logf: func(format string, args ...any) {
				if strings.HasPrefix(format, "signals: ") {
					logs = append(logs, fmt.Sprintf(format, args...))
				}
			}}
			run := func(wantMissing bool, wantReads int) *side {
				t.Helper()
				// Recreate the HTTP client and load signals.json through Run on every pass.
				o.Hub = &hubapi.HTTP{Base: srv.URL, Client: srv.Client()}
				res, err := Run(context.Background(), &store.State{}, scanDay, o)
				if err != nil {
					t.Fatal(err)
				}
				if got := slices.Contains(res.Missing, "items "+ref+": "+tc.name); got != wantMissing {
					t.Fatalf("Missing = %v, want %s present = %t", res.Missing, tc.name, wantMissing)
				}
				mu.Lock()
				gotReads := reads
				mu.Unlock()
				if gotReads != wantReads {
					t.Fatalf("item requests = %d, want %d", gotReads, wantReads)
				}
				sd, err := loadSide(o.Dir)
				if err != nil {
					t.Fatal(err)
				}
				return sd
			}

			sd := run(true, 1)
			failure := sd.ReadRefusals[ref]
			if _, read := sd.Read[ref]; read || failure.Reason != tc.name {
				t.Fatalf("read state for refused source = %+v, refusal = %+v", sd.Read, failure)
			}
			if tc.delay == 0 && !failure.RetryAt.IsZero() || tc.delay != 0 && !failure.RetryAt.Equal(first.Add(tc.delay)) {
				t.Fatalf("retry at = %v, delay = %v", failure.RetryAt, tc.delay)
			}
			for _, offset := range []time.Duration{0, time.Second} {
				now = first.Add(offset)
				run(true, 1)
			}
			if tc.delay == 0 {
				now = first.AddDate(0, 0, 7)
				run(true, 1)
			}
			if len(logs) != 1 || !strings.HasSuffix(logs[0], ": "+tc.name) {
				t.Fatalf("failure logged more than once or without its reason: %v", logs)
			}

			mu.Lock()
			serveItems = true
			switch tc.change {
			case "updated_at":
				row[tc.change] = "2026-01-12T12:00:00Z"
			case "manager":
				row[tc.change] = "new-manager"
			case "rev":
				row[tc.change] = 2
			case "source_kind":
				row[tc.change] = "runtime"
			default:
				now = first.Add(tc.delay)
			}
			mu.Unlock()
			sd = run(false, 2)
			if _, denied := sd.ReadRefusals[ref]; denied || sd.Read[ref] != (Cursor{Seq: 7, Day: scanDay}) {
				t.Fatalf("recovered cursor = %+v, refusals = %+v", sd.Read, sd.ReadRefusals)
			}
		})
	}
}
