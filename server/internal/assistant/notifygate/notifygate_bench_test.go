package notifygate

// Hot-path benchmarks for the notify gate: quiet grading, decision-rights
// classification, phone_notify grading, track push caps, park-watch authority,
// owner-quote verification, decay event bounds and phone_notify schema
// augmentation. Every benchmark reuses immutable inputs or read-only fixtures
// so iterations do not carry state into one another.

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/attentiondecay"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func rapidBenchHost(b *testing.B, configure func(*fakeHost)) (*fakeHost, *Component) {
	b.Helper()
	sh := &scheduleOnly{items: map[string][]proto.Item{}}
	h := &fakeHost{
		FakeBase:     platformtest.NewBase(b),
		sched:        schedule.New(sh),
		schedOnly:    sh,
		spaces:       map[string]string{},
		spaceUnknown: map[string]bool{},
		inbox:        map[string]bool{},
		watching:     map[string]bool{},
		taskOrigins:  map[string]string{},
	}
	if configure != nil {
		configure(h)
	}
	return h, h.gate()
}

func rapidBenchSetTasks(b *testing.B, h *fakeHost, tasks []schedule.Task) {
	b.Helper()
	sc, err := h.sched.LockedSchedule(context.Background())
	if err != nil {
		b.Fatal(err)
	}
	sc.Tasks = tasks
	sc.Mu.Unlock()
}

func BenchmarkRapidQuietModeOn(b *testing.B) {
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		h.SetHello(assistantwire.Hello{QuietPush: true})
		h.attention = assistantwire.Attention{Mode: assistantwire.AttentionImmersive}
	})
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if !g.QuietModeOn(ctx) {
			b.Fatal("expected quiet mode on")
		}
	}
}

func BenchmarkRapidLeaderReportLevel(b *testing.B) {
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		h.SetHello(assistantwire.Hello{QuietPush: true})
	})
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if g.LeaderReportLevel(ctx, assistantwire.LeaderDecision) != assistantwire.LevelP0 {
			b.Fatal("unexpected leader level")
		}
	}
}

func BenchmarkRapidClassifyOwnerSubscribed(b *testing.B) {
	now := time.Now().UTC()
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		rapidBenchSetTasks(b, h, []schedule.Task{{
			ID: "rt_bench", Title: "Bench", Repeat: schedule.RepeatDaily, Enabled: true,
			RunMachineID: "box", RunSessionID: "lunch-chat",
		}})
	})
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		d := g.Classify(ctx, "box", "lunch-chat", "", "", "notify_user", now)
		if d.GateClass != assistantwire.PushGateSubscribed {
			b.Fatalf("class = %q", d.GateClass)
		}
	}
}

func BenchmarkRapidClassifyHeld(b *testing.B) {
	now := time.Now().UTC()
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		h.track("quiet", assistantwire.LevelP1, false, "quiet-chat")
	})
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		d := g.Classify(ctx, "box", "quiet-chat", assistantwire.LevelP0, "", "notify_user", now)
		if d.GateClass != assistantwire.PushGateSilent {
			b.Fatalf("class = %q", d.GateClass)
		}
	}
}

func BenchmarkRapidClassifyBriefing(b *testing.B) {
	now := time.Now().UTC()
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		h.setBriefingTurn("box", "brief-chat", now, "Morning briefing", true)
	})
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		d := g.Classify(ctx, "box", "brief-chat", "", "", "notify_user", now)
		if !d.ScheduledBriefing {
			b.Fatal("expected scheduled briefing stamp")
		}
	}
}

func BenchmarkRapidClassifyOwnerQuote(b *testing.B) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	items := []proto.Item{{Seq: 1, Role: "user", Kind: proto.KindText, Text: "tell me when the build is ready", TS: now.Add(-time.Minute)}}
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		h.HandleCalls(func(context.Context, string, string, any) (any, error) {
			return map[string]any{"items": items}, nil
		})
	})
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		d := g.Classify(ctx, "box", "dot-chat", "", "tell me when", "notify_user", now)
		if d.GateClass != assistantwire.PushGateSubscribed || d.ConsumeQuoteKey == "" {
			b.Fatalf("decision = %+v", d)
		}
	}
}

func BenchmarkRapidEvaluatePhoneNotifyGrading(b *testing.B) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := assistantwire.DefaultPushGradingEffective()
	cfg.Actions.P1 = assistantwire.PushGradingActionPush
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		h.SetHello(assistantwire.Hello{QuietPush: true, PushGrading: &assistantwire.PushGradingSnapshot{Effective: cfg, Base: cfg}})
	})
	path := b.TempDir() + "/manager.json"
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		b.Fatal(err)
	}
	ctx := withDecayConfigFile(context.Background(), path)
	b.ReportAllocs()
	for b.Loop() {
		allow, held, _ := g.EvaluatePhoneNotify(ctx, "box", "side-chat", "", assistantwire.LevelP1, "", now)
		if !allow || held != "" {
			b.Fatalf("allow=%v held=%q", allow, held)
		}
	}
}

func BenchmarkRapidCapPush(b *testing.B) {
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		h.track("quiet", assistantwire.LevelP1, false, "quiet-chat")
	})
	n := assistantwire.Notification{Kind: assistantwire.NotifyPush, SessionID: "quiet-chat", Level: assistantwire.LevelP0}
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		got := n
		g.CapPush(ctx, &got)
		if got.Level != assistantwire.LevelP1 {
			b.Fatalf("level = %q", got.Level)
		}
	}
}

func BenchmarkRapidAnyTrackCapped(b *testing.B) {
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		h.track("t0", assistantwire.LevelP1, false, "s0")
		h.track("t1", assistantwire.LevelP0, false, "s1")
		h.track("t2", assistantwire.LevelP2, true, "s2")
	})
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if !g.AnyTrackCapped(ctx) {
			b.Fatal("expected a capped track")
		}
	}
}

func BenchmarkRapidIsInternalScheduleCaller(b *testing.B) {
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		h.inbox["twin-chat"] = true
		h.main, h.supervisor = "main-chat", "sup-chat"
	})
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if !g.IsInternalScheduleCaller(ctx, "box", "twin-chat") {
			b.Fatal("expected internal caller")
		}
	}
}

func BenchmarkRapidParkWatchAuthority(b *testing.B) {
	now := time.Now().UTC()
	_, g := rapidBenchHost(b, func(h *fakeHost) {
		h.SetStore(newParkHitStore(true))
	})
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if !g.ownerSubscribedParkWatch(ctx, "box", "park-chat", now) {
			b.Fatal("expected park-watch authority")
		}
	}
}

func BenchmarkRapidDecayEventsBounds(b *testing.B) {
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	events := make([]assistantwire.AttentionDecayEvent, 0, 128)
	for i := range 128 {
		events = append(events, assistantwire.AttentionDecayEvent{
			SourceKey: assistantwire.AttentionDecaySourceAssistant, Kind: assistantwire.NotificationKindNotifyUser,
			Outcome: assistantwire.AttentionDecayDismissed, At: base.Add(time.Duration(i-64) * time.Minute),
		})
	}
	raw, err := json.Marshal(events)
	if err != nil {
		b.Fatal(err)
	}
	st := &platformtest.MemStore{}
	st.SetRaw(attentiondecay.EventsSetting, raw)
	store := attentiondecay.NewSettingsStore(st)
	ctx := context.Background()
	since, until := base.Add(-30*time.Minute), base.Add(30*time.Minute)
	b.ReportAllocs()
	for b.Loop() {
		got, err := store.Events(ctx, since, until)
		if err != nil || len(got) != 61 {
			b.Fatalf("events = %d, %v", len(got), err)
		}
	}
}

func BenchmarkRapidDecodeDecayEvents(b *testing.B) {
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	events := make([]assistantwire.AttentionDecayEvent, 0, 128)
	for i := range 128 {
		events = append(events, assistantwire.AttentionDecayEvent{
			SourceKey: assistantwire.AttentionDecaySourceAssistant, Kind: assistantwire.NotificationKindNotifyUser,
			Outcome: assistantwire.AttentionDecayDismissed, At: base.Add(time.Duration(i) * time.Minute),
		})
	}
	raw, err := json.Marshal(events)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		got, err := attentiondecay.DecodeEvents(raw)
		if err != nil || len(got) != len(events) {
			b.Fatalf("decoded %d, %v", len(got), err)
		}
	}
}

func BenchmarkRapidAugmentPhoneNotifyTools(b *testing.B) {
	in := []proto.Tool{
		{Name: "phone_notify", InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"},"body":{"type":"string"}},"required":["title","body"]}`)},
		{Name: "phone_device_info", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
	}
	b.ReportAllocs()
	for b.Loop() {
		out := AugmentPhoneNotifyTools(in)
		if len(out) != 2 {
			b.Fatalf("tools = %d", len(out))
		}
	}
}
