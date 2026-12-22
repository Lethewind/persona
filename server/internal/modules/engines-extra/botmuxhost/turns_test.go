package botmuxhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestBotmuxCachedTurnsRejectStaleDashboard(t *testing.T) {
	for _, scenario := range []string{"base", "token", "stamp", "schema"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			fs := newFakeBotmuxTurnsServer(t)
			fs.turns = []transcript.BotmuxTurn{{TurnID: "turn-1", Seq: 1}}
			bin := filepath.Join(t.TempDir(), "botmux")
			if err := os.WriteFile(bin, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			h := fs.makeHost(bin)
			h.SessionTurns(ctx, bmxSIDa)
			if len(h.CachedSessionTurns(bmxSIDa)) != 1 {
				t.Fatal("expected structured cache")
			}
			switch scenario {
			case "base":
				h.base = "http://127.0.0.1:1"
			case "token":
				h.token = "rotated"
			case "stamp":
				if err := os.WriteFile(bin, []byte("upgraded"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "schema":
				fs.mu.Lock()
				fs.schema = "unsupported"
				fs.mu.Unlock()
				h.turnsCache[bmxSIDa].fetchedAt = time.Time{}
				h.SessionTurns(ctx, bmxSIDa)
			}
			if got := h.CachedSessionTurns(bmxSIDa); got != nil {
				t.Fatalf("stale structured cache: %+v", got)
			}
			h.turnsBackoffUntil = time.Now().Add(turnsErrorBackoff)
			if got, _ := h.SessionTurns(ctx, bmxSIDa); got != nil {
				t.Fatalf("stale structured cache during backoff: %+v", got)
			}
		})
	}
}

func TestBotmuxExpiredCapsSurviveInconclusiveProbe(t *testing.T) {
	for _, failure := range []string{"unknown session", "transport error", "different dashboard"} {
		t.Run(failure, func(t *testing.T) {
			ctx := context.Background()
			fs := newFakeBotmuxTurnsServer(t)
			fs.caps = []string{transcript.BotmuxCapOwnerActor}
			h := fs.makeHost("")
			if caps := h.probeCaps(ctx, bmxSIDa); !caps.ownerActor {
				t.Fatal("initial probe did not learn ownerActor")
			}
			h.mu.Lock()
			h.caps.at = time.Now().Add(-2 * capsTTL)
			old := h.caps
			h.mu.Unlock()
			fs.mu.Lock()
			fs.turnsStatus, fs.turnsErrCode = http.StatusNotFound, "unknown_session"
			fs.mu.Unlock()
			if failure != "unknown session" {
				fs.srv.Close()
			}
			if failure == "different dashboard" {
				h.run = newFakeBotmuxTurnsServer(t).makeHost("").run
			}
			caps := h.probeCaps(ctx, bmxSIDa)
			if failure == "different dashboard" {
				if caps.ownerActor {
					t.Fatal("carried ownerActor over to a different dashboard")
				}
			} else if caps != old {
				t.Fatalf("probe changed cached capabilities: %+v", caps)
			}
		})
	}
}

func TestBotmuxVersionProbeAndOwnerActorSend(t *testing.T) {
	ctx := context.Background()
	bin := filepath.Join(t.TempDir(), "botmux")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	fs := newFakeBotmuxTurnsServer(t)
	h := fs.makeHost(bin)

	// 1) Old BotMux (404): cached per instance, sends without actor, advertises external-trigger notice.
	fs.turnsStatus = http.StatusNotFound
	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "hello old"); err != nil {
		t.Fatalf("old botmux prompt: %v", err)
	}
	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "hello old 2"); err != nil {
		t.Fatalf("old botmux prompt 2: %v", err)
	}
	if fs.turnsGets != 1 {
		t.Fatalf("expected 1 cached probe GET for old botmux, got %d", fs.turnsGets)
	}
	if h.ExternalTriggerNotice() != proto.BotmuxTriggerUpgrade {
		t.Fatal("expected the upgrade notice on 404 old botmux")
	}
	if len(fs.triggers) != 2 || fs.triggers[0]["actor"] != nil || fs.triggers[1]["actor"] != nil {
		t.Fatalf("old botmux triggers must not carry actor: %+v", fs.triggers)
	}

	// 2) BotMux upgraded (binary changes): cache invalidates, re-probes 200 with ownerActor.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n# upgraded\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fs.mu.Lock()
	fs.turnsStatus = http.StatusOK
	fs.caps = []string{transcript.BotmuxCapOwnerActor}
	fs.mu.Unlock()

	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "hello owner"); err != nil {
		t.Fatalf("new botmux prompt: %v", err)
	}
	if fs.turnsGets != 2 {
		t.Fatalf("expected re-probe after upgrade, turnsGets = %d", fs.turnsGets)
	}
	if got := h.ExternalTriggerNotice(); got != "" {
		t.Fatalf("expected no notice when ownerActor is supported and an owner is set, got %q", got)
	}
	last := fs.triggers[len(fs.triggers)-1]
	if last["actor"] != "owner" {
		t.Fatalf("expected actor=owner, got %+v", last)
	}
	env, _ := last["envelope"].(map[string]any)
	if _, hasPayload := env["payload"]; hasPayload {
		t.Fatalf("owner actor envelope must not carry payload: %+v", env)
	}
	if _, hasRaw := env["rawText"]; hasRaw {
		t.Fatalf("owner actor envelope must not carry rawText: %+v", env)
	}

	// 3) BotMux restarted with rotated token and capabilities: [] (no ownerActor) -> re-probes, omits actor.
	fs.mu.Lock()
	fs.token = "tok2"
	fs.caps = []string{}
	fs.mu.Unlock()
	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "hello no-actor"); err != nil {
		t.Fatalf("no-actor prompt: %v", err)
	}
	if h.ExternalTriggerNotice() != proto.BotmuxTriggerUpgrade {
		t.Fatal("expected the upgrade notice when capabilities omits ownerActor")
	}
	if got := fs.triggers[len(fs.triggers)-1]["actor"]; got != nil {
		t.Fatalf("expected no actor when capability absent, got %v", got)
	}
}

func TestBotmuxOwnerActorUnechoedDoesNotResend(t *testing.T) {
	ctx := context.Background()
	fs := newFakeBotmuxTurnsServer(t)
	fs.caps = []string{transcript.BotmuxCapOwnerActor}
	fs.echoActor = false // simulates an instance that ignores actor but still runs the turn
	h := fs.makeHost("")

	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "once only"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if len(fs.triggers) != 1 {
		t.Fatalf("must never resend on unechoed actor; got %d triggers", len(fs.triggers))
	}
	if h.ExternalTriggerNotice() != proto.BotmuxTriggerUpgrade {
		t.Fatal("unechoed actor must mark ownerActor unavailable for future sends")
	}
}

// A refresh between the capability probe and the POST must not carry actor=owner to an instance that never
// advertised ownerActor, nor record the old instance's unechoed answer against the new one.
func TestBotmuxPromptUsesProbedDashboardIdentity(t *testing.T) {
	for _, echo := range []bool{true, false} {
		t.Run(fmt.Sprintf("echo=%v", echo), func(t *testing.T) {
			ctx := context.Background()
			probed := newFakeBotmuxTurnsServer(t)
			probed.caps = []string{transcript.BotmuxCapOwnerActor}
			probed.echoActor = echo
			moved := newFakeBotmuxTurnsServer(t)
			moved.token = "tok-moved"
			h := probed.makeHost("")
			probed.onTurnsGet = func() {
				h.mu.Lock()
				h.base, h.token = moved.srv.URL, moved.token
				h.mu.Unlock()
			}

			if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "hello"); err != nil {
				t.Fatalf("prompt: %v", err)
			}
			probed.mu.Lock()
			triggers := slices.Clone(probed.triggers)
			probed.mu.Unlock()
			moved.mu.Lock()
			movedTriggers := len(moved.triggers)
			moved.mu.Unlock()
			if movedTriggers != 0 {
				t.Fatalf("the refreshed dashboard got %d triggers it never advertised ownerActor for", movedTriggers)
			}
			if len(triggers) != 1 || triggers[0]["actor"] != "owner" {
				t.Fatalf("probed dashboard triggers = %+v, want one with actor=owner", triggers)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if !h.ownerUnechoed.at.IsZero() {
				t.Fatalf("unechoed result recorded after the dashboard moved: %+v", h.ownerUnechoed)
			}
		})
	}
}

func TestBotmuxTurnsCacheIdleEvictionResetsCursor(t *testing.T) {
	ctx := context.Background()
	fs := newFakeBotmuxTurnsServer(t)
	fs.turns = []transcript.BotmuxTurn{{TurnID: "turn-1", Seq: 1}, {TurnID: "turn-2", Seq: 2}}
	h := fs.makeHost("")
	if got, _ := h.SessionTurns(ctx, bmxSIDa); len(got) != 2 {
		t.Fatalf("turns = %+v", got)
	}
	h.mu.Lock()
	h.turnsCache[bmxSIDa].usedAt = time.Now().Add(-turnsCacheIdle - time.Second)
	h.turnsCache[bmxSIDa].fetchedAt = time.Time{}
	h.mu.Unlock()
	if got, _ := h.SessionTurns(ctx, bmxSIDa); len(got) != 2 {
		t.Fatalf("turns after idle eviction = %+v", got)
	}
	fs.mu.Lock()
	since := slices.Clone(fs.turnsSince)
	fs.mu.Unlock()
	if want := []string{"0", "0"}; !reflect.DeepEqual(since, want) {
		t.Fatalf("since = %v, want %v (an evicted session starts from the first turn)", since, want)
	}

	h.mu.Lock()
	h.turnsCache[bmxSIDa].usedAt = time.Now().Add(-turnsCacheIdle - time.Second)
	h.mu.Unlock()
	if got := h.CachedSessionTurns(bmxSIDa); got != nil {
		t.Fatalf("idle cached turns returned: %+v", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.turnsCache[bmxSIDa]; ok {
		t.Fatal("idle entry kept after a cached read")
	}
}

func TestBotmuxTurnsCacheSessionLimit(t *testing.T) {
	ctx := context.Background()
	fs := newFakeBotmuxTurnsServer(t)
	fs.turns = []transcript.BotmuxTurn{{TurnID: "turn-1", Seq: 1}}
	h := fs.makeHost("")
	h.SessionTurns(ctx, bmxSIDa) // the dashboard and caps for the entries below
	now := time.Now()
	h.mu.Lock()
	delete(h.turnsCache, bmxSIDa)
	for i := range turnsCacheSessions {
		h.turnsCache[fmt.Sprintf("other-%02d", i)] = &sessionTurnsCache{
			base: h.base, token: h.token, byID: map[string]int{},
			usedAt: now.Add(-time.Duration(turnsCacheSessions-i) * time.Second), // other-00 oldest
			turns:  []transcript.BotmuxTurn{{TurnID: "t", Seq: 1}},
		}
	}
	h.mu.Unlock()
	if got, _ := h.SessionTurns(ctx, bmxSIDa); len(got) != 1 {
		t.Fatalf("turns = %+v", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.turnsCache) != turnsCacheSessions {
		t.Fatalf("cached sessions = %d, want %d", len(h.turnsCache), turnsCacheSessions)
	}
	if _, ok := h.turnsCache["other-00"]; ok {
		t.Fatal("least recently used session kept")
	}
	if _, ok := h.turnsCache[bmxSIDa]; !ok {
		t.Fatal("the session just read was evicted")
	}
}

func TestBotmuxTurnsCacheKeepsNewestTurns(t *testing.T) {
	ctx := context.Background()
	fs := newFakeBotmuxTurnsServer(t)
	for seq := int64(1); seq <= turnsCacheTurns+5; seq++ {
		fs.turns = append(fs.turns, transcript.BotmuxTurn{TurnID: fmt.Sprintf("turn-%d", seq), Seq: seq})
	}
	h := fs.makeHost("")
	got, _ := h.SessionTurns(ctx, bmxSIDa)
	if len(got) != turnsCacheTurns || got[0].TurnID != "turn-6" || got[len(got)-1].TurnID != fmt.Sprintf("turn-%d", turnsCacheTurns+5) {
		t.Fatalf("kept %d turns from %s", len(got), got[0].TurnID)
	}
	h.mu.Lock()
	sc := h.turnsCache[bmxSIDa]
	if len(sc.byID) != turnsCacheTurns || sc.byID["turn-6"] != 0 || sc.cursor != fmt.Sprint(turnsCacheTurns+5) {
		t.Fatalf("byID %d, turn-6 at %d, cursor %q", len(sc.byID), sc.byID["turn-6"], sc.cursor)
	}
	sc.fetchedAt = time.Time{}
	h.mu.Unlock()

	// An update to a kept turn replaces it in place; the pruned ones stay pruned (their items keep the wrapper).
	fs.mu.Lock()
	fs.turns[len(fs.turns)-1].Replies = []transcript.BotmuxTurnReply{{Text: "edited"}}
	fs.mu.Unlock()
	got, _ = h.SessionTurns(ctx, bmxSIDa)
	if len(got) != turnsCacheTurns || len(got[len(got)-1].Replies) != 1 {
		t.Fatalf("after update: %d turns, last %+v", len(got), got[len(got)-1])
	}
}

func TestBotmuxTurnsCacheReleasesInvalidEntries(t *testing.T) {
	ctx := context.Background()
	fs := newFakeBotmuxTurnsServer(t)
	fs.turns = []transcript.BotmuxTurn{{TurnID: "turn-1", Seq: 1}}
	h := fs.makeHost("")
	h.SessionTurns(ctx, bmxSIDa)
	h.mu.Lock()
	h.setCapsLocked(caps{known: true, base: h.base, token: h.token, stamp: h.caps.stamp, at: time.Now()})
	sc := h.turnsCache[bmxSIDa]
	if !sc.invalid || sc.turns != nil || sc.byID != nil || len(sc.released) != 1 {
		t.Fatalf("invalidated entry still holds its turns: %+v", sc)
	}
	sc.invalidAt = time.Now().Add(-turnsInvalidGrace - time.Second)
	h.mu.Unlock()

	h.CachedSessionTurns("other") // any cache access prunes
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.turnsCache[bmxSIDa]; ok {
		t.Fatal("invalid entry retained past its grace period")
	}
}

func TestBotmuxUnknownSession404DoesNotPoisonCache(t *testing.T) {
	ctx := context.Background()
	fs := newFakeBotmuxTurnsServer(t)
	fs.turnsStatus = http.StatusNotFound
	fs.turnsErrCode = "unknown_session"
	h := fs.makeHost("")

	c := h.probeCaps(ctx, bmxSIDa)
	if c.known {
		t.Fatalf("404 unknown_session must not be cached as old botmux: %+v", c)
	}
	if got := h.ExternalTriggerNotice(); got != "" {
		t.Fatalf("unknown_session must not enable externalTriggerNotice, got %q", got)
	}
}

func TestBotmuxSessionTurnsRefetchesCurrentCursor(t *testing.T) {
	ctx := context.Background()
	fs := newFakeBotmuxTurnsServer(t)
	fs.turns = []transcript.BotmuxTurn{{TurnID: "earlier", Seq: 4}, {TurnID: "current", Seq: 5}}
	h := fs.makeHost("")
	initial, _ := h.SessionTurns(ctx, bmxSIDa)
	if len(initial) != 2 || len(initial[1].Replies) != 0 {
		t.Fatalf("expected two turns with no reply at the cursor, got %+v", initial)
	}

	fs.mu.Lock()
	fs.turns[1].Replies = []transcript.BotmuxTurnReply{{MessageID: "om_reply", Text: "Late reply"}}
	fs.turns = append(fs.turns, transcript.BotmuxTurn{TurnID: "late", Seq: 5})
	fs.mu.Unlock()
	h.mu.Lock()
	h.turnsCache[bmxSIDa].fetchedAt = time.Time{}
	h.mu.Unlock()

	got, _ := h.SessionTurns(ctx, bmxSIDa)
	if len(got) != 3 || got[0].TurnID != "earlier" || got[1].TurnID != "current" ||
		len(got[1].Replies) != 1 || got[1].Replies[0].Text != "Late reply" || got[2].TurnID != "late" {
		t.Fatalf("expected cached history, updated turn and new turn without duplicates, got %+v", got)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if want := []string{"0", "4"}; !reflect.DeepEqual(fs.turnsSince, want) {
		t.Fatalf("since values = %v, want %v", fs.turnsSince, want)
	}
}

func TestBotmuxFetchTurnsPageResponseSize(t *testing.T) {
	for _, test := range []struct {
		name  string
		extra int
	}{
		{name: "exact limit"},
		{name: "one byte over", extra: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := `{"ok":true}`
			body += strings.Repeat(" ", turnsMaxBytes+test.extra-len(body))
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()
			h := &Host{client: srv.Client()}
			status, res, _, err := h.fetchTurnsPage(context.Background(), srv.URL, "test", bmxSIDa, "0", 1)
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}
			if test.extra > 0 {
				if !errors.Is(err, errTurnsTooLarge) || res.OK {
					t.Fatalf("oversize response was accepted or parsed: %+v, %v", res, err)
				}
			} else if err != nil || !res.OK {
				t.Fatalf("response at limit was rejected: %+v, %v", res, err)
			}
		})
	}
}

func TestBotmuxOwnerActorUnechoedSurvivesStructuredRead(t *testing.T) {
	ctx := context.Background()
	fs := newFakeBotmuxTurnsServer(t)
	fs.caps = []string{transcript.BotmuxCapOwnerActor}
	fs.echoActor = false
	h := fs.makeHost("")

	// Prompt 1 probes capabilities (ownerActor=true), sends actor="owner", server does not echo it -> sticky fallback.
	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "first"); err != nil {
		t.Fatalf("prompt 1: %v", err)
	}
	if len(fs.triggers) != 1 || fs.triggers[0]["actor"] != "owner" {
		t.Fatalf("prompt 1 should have attempted actor=owner: %+v", fs.triggers)
	}
	if h.ExternalTriggerNotice() != proto.BotmuxTriggerUpgrade {
		t.Fatal("expected the upgrade notice after unechoed actor")
	}

	// Structured read between two Prompts returns capabilities: ["ownerActor"], must NOT clear the sticky fallback.
	if _, _ = h.SessionTurns(ctx, bmxSIDa); h.ExternalTriggerNotice() != proto.BotmuxTriggerUpgrade {
		t.Fatal("sessionTurns must not overwrite sticky unechoed ownerActor=false")
	}

	// Prompt 2 must stay in external-event mode (no actor="owner").
	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "second"); err != nil {
		t.Fatalf("prompt 2: %v", err)
	}
	if len(fs.triggers) != 2 || fs.triggers[1]["actor"] != nil {
		t.Fatalf("prompt 2 must omit actor after unechoed fallback + structured read: %+v", fs.triggers[1])
	}

	// Dashboard restart (token rotation) clears the sticky negative record and allows ownerActor again.
	fs.mu.Lock()
	fs.token = "tok_restarted"
	fs.echoActor = true
	fs.mu.Unlock()
	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "third"); err != nil {
		t.Fatalf("prompt 3: %v", err)
	}
	if len(fs.triggers) != 3 || fs.triggers[2]["actor"] != "owner" {
		t.Fatalf("prompt 3 after dashboard token rotation should re-enable actor=owner: %+v", fs.triggers[2])
	}
}

func TestBotmuxSessionTurnsCallerContextDoesNotBackOff(t *testing.T) {
	tests := []struct {
		name       string
		newContext func() (context.Context, context.CancelFunc)
		wantErr    error
	}{
		{
			name: "deadline exceeded",
			newContext: func() (context.Context, context.CancelFunc) {
				return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			},
			wantErr: context.DeadlineExceeded,
		},
		{
			name: "canceled",
			newContext: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx, cancel
			},
			wantErr: context.Canceled,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fs := newFakeBotmuxTurnsServer(t)
			fs.turns = []transcript.BotmuxTurn{{TurnID: "cached-turn", Seq: 1}}
			h := fs.makeHost("")
			want, _ := h.SessionTurns(context.Background(), bmxSIDa)
			if len(want) != 1 {
				t.Fatalf("failed to seed cached turns: %+v", want)
			}
			h.mu.Lock()
			h.turnsCache[bmxSIDa].fetchedAt = time.Time{}
			h.mu.Unlock()

			ctx, cancel := test.newContext()
			defer cancel()
			if ctx.Err() != test.wantErr {
				t.Fatalf("context error = %v, want %v", ctx.Err(), test.wantErr)
			}
			if got, _ := h.SessionTurns(ctx, bmxSIDa); !reflect.DeepEqual(got, want) {
				t.Fatalf("caller error lost cached turns: %+v", got)
			}
			if !h.turnsBackoffUntil.IsZero() {
				t.Errorf("caller error set host-wide backoff until %v", h.turnsBackoffUntil)
			}

			fs.mu.Lock()
			fs.turns = []transcript.BotmuxTurn{{TurnID: "other-session-turn", Seq: 1}}
			fs.mu.Unlock()
			if got, _ := h.SessionTurns(context.Background(), bmxSIDb); len(got) != 1 || got[0].TurnID != "other-session-turn" {
				t.Fatalf("another session could not fetch structured turns: %+v", got)
			}
		})
	}
}

func TestBotmuxSessionTurnsBackoffAndRecency(t *testing.T) {
	ctx := context.Background()

	t.Run("recent cursor skips redundant HTTP fetch", func(t *testing.T) {
		fs := newFakeBotmuxTurnsServer(t)
		fs.caps = []string{transcript.BotmuxCapOwnerActor}
		h := fs.makeHost("")
		_, _ = h.SessionTurns(ctx, bmxSIDa)
		_, _ = h.SessionTurns(ctx, bmxSIDa)
		if fs.turnsGets != 1 {
			t.Fatalf("expected 1 GET within recency window, got %d", fs.turnsGets)
		}
	})

	t.Run("unknown_session backs off subsequent fetches", func(t *testing.T) {
		fs := newFakeBotmuxTurnsServer(t)
		fs.turns = []transcript.BotmuxTurn{{TurnID: "cached-turn", Seq: 1}}
		h := fs.makeHost("")
		want, _ := h.SessionTurns(ctx, bmxSIDa)
		h.mu.Lock()
		h.turnsCache[bmxSIDa].fetchedAt = time.Time{}
		h.mu.Unlock()
		fs.mu.Lock()
		fs.turnsStatus = http.StatusNotFound
		fs.turnsErrCode = "unknown_session"
		fs.mu.Unlock()
		for attempt := 0; attempt < 2; attempt++ {
			if got, _ := h.SessionTurns(ctx, bmxSIDa); !reflect.DeepEqual(got, want) || len(got) != 1 {
				t.Fatalf("attempt %d lost cached turns: %+v", attempt, got)
			}
		}
		if fs.turnsGets != 2 {
			t.Fatalf("expected initial GET and one GET before backoff, got %d", fs.turnsGets)
		}
	})

	t.Run("transport error does not refresh dashboard CLI and backs off", func(t *testing.T) {
		fs := newFakeBotmuxTurnsServer(t)
		h := fs.makeHost("")
		var cliCalls int
		origRun := h.run
		h.run = func(ctx context.Context, args ...string) ([]byte, error) {
			if len(args) > 0 && args[0] == "dashboard" {
				cliCalls++
			}
			return origRun(ctx, args...)
		}
		// Prime dashboard URL once, then close the server to force a transport error.
		if _, _, err := h.dashboard(ctx, false); err != nil {
			t.Fatal(err)
		}
		fs.srv.Close()

		_, _ = h.SessionTurns(ctx, bmxSIDa)
		if !time.Now().Before(h.turnsBackoffUntil) {
			t.Fatal("transport error did not set host-wide backoff")
		}
		if cliCalls != 1 {
			t.Fatalf("transport error must not trigger dashboard CLI refresh; cliCalls = %d, want 1", cliCalls)
		}
		_, _ = h.SessionTurns(ctx, bmxSIDa)
		if cliCalls != 1 {
			t.Fatalf("backoff must suppress subsequent dashboard calls; cliCalls = %d, want 1", cliCalls)
		}
	})

	t.Run("dashboard failure backs off other sessions", func(t *testing.T) {
		fs := newFakeBotmuxTurnsServer(t)
		fs.turnsStatus = http.StatusServiceUnavailable
		h := fs.makeHost("")
		_, _ = h.SessionTurns(ctx, bmxSIDa)
		if !time.Now().Before(h.turnsBackoffUntil) {
			t.Fatal("dashboard failure did not set host-wide backoff")
		}
		_, _ = h.SessionTurns(ctx, bmxSIDb)
		if fs.turnsGets != 1 {
			t.Fatalf("expected only one GET during host-wide backoff, got %d", fs.turnsGets)
		}
	})
}

func TestBotmuxStaleDashboardDoesNotPoisonLiveCapsOrBackoff(t *testing.T) {
	ctx := context.Background()

	switchToLive := func(h *Host, live *fakeBotmuxTurnsServer, liveTurn transcript.BotmuxTurn) {
		h.mu.Lock()
		h.base, h.token = live.srv.URL, live.token
		h.caps = caps{
			known:      true,
			turnsAPI:   true,
			ownerActor: true,
			base:       live.srv.URL,
			token:      live.token,
			at:         time.Now(),
		}
		h.turnsCache = map[string]*sessionTurnsCache{
			bmxSIDa: {
				base:      live.srv.URL,
				token:     live.token,
				fetchedAt: time.Now(),
				usedAt:    time.Now(),
				turns:     []transcript.BotmuxTurn{liveTurn},
				byID:      map[string]int{liveTurn.TurnID: 0},
			},
		}
		h.mu.Unlock()
	}

	t.Run("probeCaps_does_not_clobber_live_caps", func(t *testing.T) {
		for _, status := range []int{http.StatusOK, http.StatusNotFound} {
			t.Run(fmt.Sprintf("status=%d", status), func(t *testing.T) {
				oldSrv := newFakeBotmuxTurnsServer(t)
				oldSrv.turnsStatus = status
				liveSrv := newFakeBotmuxTurnsServer(t)
				liveSrv.token = "tok-live"
				liveTurn := transcript.BotmuxTurn{TurnID: "live-1", Seq: 1}
				h := oldSrv.makeHost("")
				oldSrv.onTurnsGet = func() { switchToLive(h, liveSrv, liveTurn) }

				_ = h.probeCaps(ctx, bmxSIDa)

				h.mu.Lock()
				gotCaps := h.caps
				h.mu.Unlock()
				if gotCaps.base != liveSrv.srv.URL || gotCaps.token != liveSrv.token || !gotCaps.turnsAPI || !gotCaps.ownerActor {
					t.Fatalf("stale probeCaps(%d) clobbered live caps: %+v", status, gotCaps)
				}
				if got := h.CachedSessionTurns(bmxSIDa); len(got) != 1 || got[0].TurnID != liveTurn.TurnID {
					t.Fatalf("stale probeCaps(%d) broke CachedSessionTurns for live dashboard: %+v", status, got)
				}
			})
		}
	})

	t.Run("sessionTurns_stale_responses_do_not_clobber_caps_or_backoff", func(t *testing.T) {
		cases := []struct {
			name    string
			status  int
			errCode string
			schema  string
		}{
			{name: "404_unsupported", status: http.StatusNotFound},
			{name: "404_unknown_session", status: http.StatusNotFound, errCode: "unknown_session"},
			{name: "503_error", status: http.StatusServiceUnavailable},
			{name: "bad_schema", status: http.StatusOK, schema: "unsupported"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				oldSrv := newFakeBotmuxTurnsServer(t)
				oldSrv.turnsStatus = tc.status
				oldSrv.turnsErrCode = tc.errCode
				if tc.schema != "" {
					oldSrv.schema = tc.schema
				}
				liveSrv := newFakeBotmuxTurnsServer(t)
				liveSrv.token = "tok-live"
				liveTurn := transcript.BotmuxTurn{TurnID: "live-1", Seq: 1}
				h := oldSrv.makeHost("")
				oldSrv.onTurnsGet = func() { switchToLive(h, liveSrv, liveTurn) }

				got, noticeChanged := h.SessionTurns(ctx, bmxSIDa)
				if noticeChanged {
					t.Fatalf("stale %s unexpectedly reported noticeChanged", tc.name)
				}
				if len(got) != 1 || got[0].TurnID != liveTurn.TurnID {
					t.Fatalf("stale %s lost live cached turns: %+v", tc.name, got)
				}
				h.mu.Lock()
				gotCaps := h.caps
				globalBackoff := h.turnsBackoffUntil
				sessBackoff := h.unknownBackoff[bmxSIDa]
				h.mu.Unlock()
				if gotCaps.base != liveSrv.srv.URL || gotCaps.token != liveSrv.token || !gotCaps.turnsAPI || !gotCaps.ownerActor {
					t.Fatalf("stale %s clobbered live caps: %+v", tc.name, gotCaps)
				}
				if !globalBackoff.IsZero() {
					t.Fatalf("stale %s poisoned global turnsBackoffUntil=%v", tc.name, globalBackoff)
				}
				if !sessBackoff.IsZero() {
					t.Fatalf("stale %s poisoned unknownBackoff[%s]=%v", tc.name, bmxSIDa, sessBackoff)
				}
			})
		}
	})

	t.Run("sessionTurns_stale_transport_error_does_not_backoff_live_dashboard", func(t *testing.T) {
		liveSrv := newFakeBotmuxTurnsServer(t)
		liveSrv.token = "tok-live"
		liveTurn := transcript.BotmuxTurn{TurnID: "live-1", Seq: 1}

		var h *Host
		oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switchToLive(h, liveSrv, liveTurn)
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("expected http.Hijacker")
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
		}))
		defer oldSrv.Close()

		h = newHost("", nil)
		h.SetOwner(bmxOwner)
		h.base, h.token = oldSrv.URL, "tok-old"

		got, _ := h.SessionTurns(ctx, bmxSIDa)
		if len(got) != 1 || got[0].TurnID != liveTurn.TurnID {
			t.Fatalf("stale transport error lost live cached turns: %+v", got)
		}
		h.mu.Lock()
		globalBackoff := h.turnsBackoffUntil
		h.mu.Unlock()
		if !globalBackoff.IsZero() {
			t.Fatalf("stale transport error poisoned global turnsBackoffUntil=%v", globalBackoff)
		}
	})

	t.Run("sessionTurns_stale_dashboard_lookup_failure_does_not_backoff_live_dashboard", func(t *testing.T) {
		liveSrv := newFakeBotmuxTurnsServer(t)
		liveSrv.token = "tok-live"
		liveTurn := transcript.BotmuxTurn{TurnID: "live-1", Seq: 1}

		h := newHost("", nil)
		h.SetOwner(bmxOwner)
		h.run = func(_ context.Context, _ ...string) ([]byte, error) {
			switchToLive(h, liveSrv, liveTurn)
			return nil, errors.New("stale dashboard lookup failed")
		}

		got, _ := h.SessionTurns(ctx, bmxSIDa)
		if len(got) != 1 || got[0].TurnID != liveTurn.TurnID {
			t.Fatalf("stale dashboard lookup failure lost live cached turns: %+v", got)
		}
		h.mu.Lock()
		globalBackoff := h.turnsBackoffUntil
		h.mu.Unlock()
		if !globalBackoff.IsZero() {
			t.Fatalf("stale dashboard lookup failure poisoned global turnsBackoffUntil=%v", globalBackoff)
		}
	})

	t.Run("sessionTurns_stale_auth_refresh_lookup_failure_does_not_backoff_live_dashboard", func(t *testing.T) {
		oldSrv := newFakeBotmuxTurnsServer(t)
		oldSrv.turnsStatus = http.StatusUnauthorized
		liveSrv := newFakeBotmuxTurnsServer(t)
		liveSrv.token = "tok-live"
		liveTurn := transcript.BotmuxTurn{TurnID: "live-1", Seq: 1}

		h := oldSrv.makeHost("")
		h.base, h.token = oldSrv.srv.URL, oldSrv.token
		h.run = func(_ context.Context, _ ...string) ([]byte, error) {
			switchToLive(h, liveSrv, liveTurn)
			return nil, errors.New("stale dashboard refresh failed")
		}

		got, _ := h.SessionTurns(ctx, bmxSIDa)
		if len(got) != 1 || got[0].TurnID != liveTurn.TurnID {
			t.Fatalf("stale auth refresh lookup failure lost live cached turns: %+v", got)
		}
		h.mu.Lock()
		globalBackoff := h.turnsBackoffUntil
		h.mu.Unlock()
		if !globalBackoff.IsZero() {
			t.Fatalf("stale auth refresh lookup failure poisoned global turnsBackoffUntil=%v", globalBackoff)
		}
	})

	t.Run("sessionTurns_cold_dashboard_lookup_failure_still_backs_off", func(t *testing.T) {
		h := newHost("", nil)
		h.run = func(_ context.Context, _ ...string) ([]byte, error) {
			return nil, errors.New("botmux not running")
		}
		_, _ = h.SessionTurns(ctx, bmxSIDa)
		h.mu.Lock()
		globalBackoff := h.turnsBackoffUntil
		h.mu.Unlock()
		if globalBackoff.IsZero() {
			t.Fatal("cold dashboard lookup failure with unchanged empty state did not set turnsBackoffUntil")
		}
	})
}
