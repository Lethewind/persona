package devices

import (
	"context"
	"encoding/json"
	"math"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMetricsSkewFreshnessReplayGuardAndNMinus1ResumeBacklog(t *testing.T) {
	d := New(Options{})
	mgrNow := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	d.metrics.nowFn = func() time.Time { return mgrNow }

	send := func(machine string, mgrEpoch, nodeEpoch, seq uint64, nodeT int64, cpu float64) {
		payload := map[string]any{"sample": proto.MetricSample{T: nodeT, CPU: &cpu, MemTotal: 1024}}
		if seq > 0 {
			payload["seq"] = seq
		}
		if nodeEpoch > 0 {
			payload["conn_epoch"] = nodeEpoch
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		d.onMetricsForEpoch(machine, mgrEpoch, raw)
	}

	// 1. Node wall clock +10m fast and -10m slow both stay fresh under manager receipt time.
	d.metrics.onConnect("fast", 1)
	send("fast", 1, 1, 1, mgrNow.Add(10*time.Minute).Unix(), 21)
	if got := d.metrics.now("fast", mgrNow.Add(10*time.Second)); got == nil || *got.CPU != 21 || got.T != mgrNow.Add(10*time.Minute).Unix() || !got.ObservedAt().Equal(mgrNow) {
		t.Fatalf("+10m skewed node rejected or lost T/ObservedAt: %+v", got)
	}
	if got := d.metrics.now("fast", mgrNow.Add(31*time.Second)); got != nil {
		t.Fatalf("+10m skewed node stayed fresh past 30s: %+v", got)
	}

	d.metrics.onConnect("slow", 1)
	send("slow", 1, 1, 1, mgrNow.Add(-10*time.Minute).Unix(), 33)
	if got := d.metrics.now("slow", mgrNow.Add(5*time.Second)); got == nil || *got.CPU != 33 || got.T != mgrNow.Add(-10*time.Minute).Unix() || !got.ObservedAt().Equal(mgrNow) {
		t.Fatalf("-10m skewed node rejected: %+v", got)
	}

	// 2. Replay guard: older/duplicate seq and older nodeEpoch are dropped; new mgrEpoch resets cleanly.
	send("fast", 1, 1, 2, mgrNow.Add(10*time.Minute+10*time.Second).Unix(), 44)
	mgrNow = mgrNow.Add(10 * time.Second)
	send("fast", 1, 1, 2, mgrNow.Add(10*time.Minute).Unix(), 99) // duplicate seq -> drop
	send("fast", 1, 1, 1, mgrNow.Add(10*time.Minute).Unix(), 98) // older seq -> drop
	if got := d.metrics.now("fast", mgrNow); got == nil || *got.CPU != 44 {
		t.Fatalf("duplicate/older seq overwrote latest: %+v", got)
	}
	send("fast", 1, 2, 1, mgrNow.Add(10*time.Minute).Unix(), 55) // higher nodeEpoch -> accept
	send("fast", 1, 1, 9, mgrNow.Add(10*time.Minute).Unix(), 97) // older nodeEpoch -> drop
	if got := d.metrics.now("fast", mgrNow); got == nil || *got.CPU != 55 {
		t.Fatalf("older nodeEpoch overwrote latest: %+v", got)
	}

	// Reconnect advances activeEpoch: stale pre-reconnect sample is hidden from now(), older mgrEpoch is dropped,
	// and a restarted node sending (nodeEpoch=1, seq=1) on the new mgrEpoch is accepted.
	d.metrics.onConnect("fast", 2)
	if got := d.metrics.now("fast", mgrNow); got != nil {
		t.Fatalf("pre-reconnect sample still treated as live after onConnect(2): %+v", got)
	}
	send("fast", 1, 2, 10, mgrNow.Add(10*time.Minute).Unix(), 96) // older mgrEpoch -> drop
	if got := d.metrics.now("fast", mgrNow); got != nil {
		t.Fatalf("older mgrEpoch sample accepted after onConnect(2): %+v", got)
	}
	send("fast", 2, 1, 1, mgrNow.Add(10*time.Minute).Unix(), 66) // restarted node on new mgrEpoch -> accept
	if got := d.metrics.now("fast", mgrNow); got == nil || *got.CPU != 66 {
		t.Fatalf("new mgrEpoch sample rejected: %+v", got)
	}

	// 3. N-1 compatibility (seq == 0): monotonic T guard + post-resume 5s stale backlog guard under +/-120s skew.
	for _, tc := range []struct {
		id   string
		skew time.Duration
	}{
		{"n1-fast", 120 * time.Second},
		{"n1-slow", -120 * time.Second},
	} {
		t.Run(tc.id, func(t *testing.T) {
			d.metrics.onConnect(tc.id, 1)
			t0 := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)
			mgrNow = t0
			send(tc.id, 1, 0, 0, t0.Add(tc.skew).Unix(), 10)
			mgrNow = t0.Add(10 * time.Second)
			send(tc.id, 1, 0, 0, mgrNow.Add(tc.skew).Unix(), 20)

			// Decreasing T on same mgrEpoch is dropped.
			send(tc.id, 1, 0, 0, t0.Add(tc.skew).Unix(), 99)
			if got := d.metrics.now(tc.id, mgrNow); got == nil || *got.CPU != 20 {
				t.Fatalf("N-1 decreasing T overwrote latest: %+v", got)
			}

			// Connection drops for 40s and resumes; a buffered sample taken 25s ago arrives BEFORE onResumed (while resuming)
			// and another arrives 1s after onResumed. Both must be dropped without refreshing freshness or corrupting skew.
			d.metrics.onLost(tc.id)
			resumedAt := t0.Add(55 * time.Second)
			mgrNow = resumedAt
			send(tc.id, 1, 0, 0, t0.Add(25*time.Second).Add(tc.skew).Unix(), 87) // pre-onResumed replay
			if got := d.metrics.now(tc.id, mgrNow); got != nil {
				t.Fatalf("stale N-1 replay before onResumed refreshed freshness: %+v", got)
			}
			d.metrics.onResumed(tc.id, resumedAt)
			mgrNow = resumedAt.Add(time.Second) // 56s; buffered sample was taken at t0+30s (>5s old)
			send(tc.id, 1, 0, 0, t0.Add(30*time.Second).Add(tc.skew).Unix(), 88)
			if got := d.metrics.now(tc.id, mgrNow); got != nil {
				t.Fatalf("stale N-1 post-resume backlog sample refreshed freshness: %+v", got)
			}

			// A genuinely fresh sample taken at mgrNow arrives within the resume window and is accepted.
			send(tc.id, 1, 0, 0, mgrNow.Add(tc.skew).Unix(), 77)
			if got := d.metrics.now(tc.id, mgrNow); got == nil || *got.CPU != 77 {
				t.Fatalf("fresh N-1 post-resume sample was wrongly dropped: %+v", got)
			}
		})
	}

	// 4. [P1-1] Modern node (seq > 0): buffered stale frames replayed on resume (before or right after onResumed)
	// with increasing seq > lastSeq must STILL be filtered by medianSkew staleness without refreshing freshness.
	t.Run("modern-node-resume-backlog-filtered", func(t *testing.T) {
		const id = "modern-resume"
		d.metrics.onConnect(id, 1)
		t0 := time.Date(2026, 12, 19, 13, 30, 0, 0, time.UTC)
		const skew = 10 * time.Minute
		mgrNow = t0
		send(id, 1, 1, 1, t0.Add(skew).Unix(), 11)
		mgrNow = t0.Add(10 * time.Second)
		send(id, 1, 1, 2, mgrNow.Add(skew).Unix(), 12)

		// Transport drops; onLost arms resuming=true BEFORE peer.Resume wakes peer.Serve.
		d.metrics.onLost(id)
		resumedAt := t0.Add(55 * time.Second)
		mgrNow = resumedAt
		// Buffered modern frame (seq=3 > lastSeq=2) taken at t0+20s arrives before onResumed -> must be dropped!
		send(id, 1, 1, 3, t0.Add(20*time.Second).Add(skew).Unix(), 88)
		if got := d.metrics.now(id, mgrNow); got != nil {
			t.Fatalf("stale modern frame before onResumed refreshed freshness: %+v", got)
		}
		d.metrics.onResumed(id, resumedAt)
		mgrNow = resumedAt.Add(time.Second)
		// Another buffered modern frame (seq=4) taken at t0+30s arrives 1s after onResumed -> must be dropped!
		send(id, 1, 1, 4, t0.Add(30*time.Second).Add(skew).Unix(), 89)
		if got := d.metrics.now(id, mgrNow); got != nil {
			t.Fatalf("stale modern frame after onResumed refreshed freshness: %+v", got)
		}
		// Fresh live modern frame (seq=5) taken at mgrNow -> accepted!
		send(id, 1, 1, 5, mgrNow.Add(skew).Unix(), 55)
		if got := d.metrics.now(id, mgrNow); got == nil || *got.CPU != 55 {
			t.Fatalf("fresh modern post-resume frame rejected: %+v", got)
		}
	})

	// 5. [P1-2] N-1 (seq == 0) backward NTP clock step must recover after 1 confirmation tick instead of blackholing.
	t.Run("n1-backward-ntp-step-recovers", func(t *testing.T) {
		const id = "n1-ntp-step"
		d.metrics.onConnect(id, 1)
		t0 := time.Date(2026, 12, 19, 13, 45, 0, 0, time.UTC)
		mgrNow = t0
		// Initially +10m fast.
		send(id, 1, 0, 0, t0.Add(10*time.Minute).Unix(), 10)
		mgrNow = t0.Add(10 * time.Second)
		send(id, 1, 0, 0, mgrNow.Add(10*time.Minute).Unix(), 20)

		// Single spoofed/reordered older sample is rejected (recorded as candidate backstep).
		mgrNow = t0.Add(20 * time.Second)
		send(id, 1, 0, 0, mgrNow.Unix(), 31) // NTP stepped back -10m (candidate)
		if got := d.metrics.now(id, mgrNow); got == nil || *got.CPU != 20 {
			t.Fatalf("unconfirmed backstep should wait for 1 confirmation tick: %+v", got)
		}
		// Second sample >= MetricEvery/2 later with increasing T confirms the NTP step and resets skew ring.
		mgrNow = t0.Add(30 * time.Second)
		send(id, 1, 0, 0, mgrNow.Unix(), 32)
		if got := d.metrics.now(id, mgrNow); got == nil || *got.CPU != 32 {
			t.Fatalf("confirmed N-1 NTP backward step was blackholed: %+v", got)
		}
		if sk, cnt, ok := d.metrics.clockSkew(id); !ok || cnt != 1 || math.Abs(sk.Seconds()) > 1.0 {
			t.Fatalf("skew ring did not reset on confirmed NTP backstep: skew=%v cnt=%d ok=%v", sk, cnt, ok)
		}
	})
}

func TestDoctorClockSkewCheckAndMachineMetricsSkewField(t *testing.T) {
	d := newTestDevices(t)
	mgrNow := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	d.metrics.nowFn = func() time.Time { return mgrNow }
	m := newMachine(d, MachineConfig{ID: "box", Name: "Box", Kind: "ssh"})
	d.addEntry(m)
	base := json.RawMessage(`{"ok":true,"dir":"/home/me/.persona","checks":[{"name":"node.sock","status":"ok","state":"","detail":"Answered","hint":"","items":[]}],"fixed":[]}`)

	// Before any metrics sample arrives, clock-skew check is omitted and ClockSkewSeconds is nil.
	out := m.enrichDoctor(context.Background(), "node.doctor", json.RawMessage(`{"locale":"en"}`), base)
	if string(out) != string(base) {
		t.Fatalf("expected no clock-skew check before metrics arrive, got %s", out)
	}
	list, err := d.machineMetrics(context.Background(), []string{"box"}, time.Hour, 60, mgrNow)
	if err != nil || len(list) != 1 || list[0].ClockSkewSeconds != nil {
		t.Fatalf("unexpected initial machineMetrics: %+v err=%v", list, err)
	}

	// Record 5 samples with one outlier; median should be +1.0s (<= 5s -> OK).
	d.metrics.onConnect("box", 1)
	skews := []time.Duration{time.Second, 2 * time.Second, 40 * time.Second, 0, time.Second}
	for i, sk := range skews {
		mgrNow = mgrNow.Add(10 * time.Second)
		raw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Add(sk).Unix()},
			"seq":        uint64(i + 1),
			"conn_epoch": uint64(1),
		})
		d.onMetricsForEpoch("box", 1, raw)
	}
	list, err = d.machineMetrics(context.Background(), []string{"box"}, time.Hour, 60, mgrNow)
	if err != nil || len(list) != 1 || list[0].ClockSkewSeconds == nil || math.Abs(*list[0].ClockSkewSeconds-1.0) > 0.2 {
		t.Fatalf("median ClockSkewSeconds = %+v, want ~1.0", list)
	}
	out = m.enrichDoctor(context.Background(), "node.doctor", json.RawMessage(`{"locale":"en"}`), base)
	var rep struct {
		OK     bool                     `json:"ok"`
		Checks []devicewire.DoctorCheck `json:"checks"`
	}
	if err := json.Unmarshal(out, &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.OK || len(rep.Checks) != 2 || rep.Checks[1].Name != "clock-skew" || rep.Checks[1].Status != devicewire.DoctorStatusOK {
		t.Fatalf("expected OK clock-skew check, got %+v", rep)
	}

	// Push 5 samples with -12s skew (> 5s threshold -> Warn with NTP hint in all 3 locales).
	for i := 0; i < 5; i++ {
		mgrNow = mgrNow.Add(10 * time.Second)
		raw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Add(-12 * time.Second).Unix()},
			"seq":        uint64(10 + i),
			"conn_epoch": uint64(1),
		})
		d.onMetricsForEpoch("box", 1, raw)
	}
	for locale, wantSub := range map[string]string{
		"en":      "NTP",
		"zh-Hans": "NTP",
		"ja":      "NTP",
	} {
		out = m.enrichDoctor(context.Background(), "node.doctor", json.RawMessage(`{"locale":"`+locale+`"}`), base)
		rep.Checks = nil
		if err := json.Unmarshal(out, &rep); err != nil {
			t.Fatal(err)
		}
		if !rep.OK || len(rep.Checks) != 2 {
			t.Fatalf("locale %s: report = %+v", locale, rep)
		}
		chk := rep.Checks[1]
		if chk.Name != "clock-skew" || chk.Status != devicewire.DoctorStatusWarn || !strings.Contains(chk.Detail, "-12.0s") || !strings.Contains(chk.Hint, wantSub) {
			t.Fatalf("locale %s: unexpected clock-skew warn check: %+v", locale, chk)
		}
	}

	// [P2-1] Stale sample (>30s) or advanced activeEpoch suppresses clockSkew and resets skew ring;
	// doctor requires >= 3 samples before warning, averages even sample counts, and avoids "+5.0s exceeds 5s".
	if _, _, ok := d.metrics.clockSkewAt("box", mgrNow.Add(31*time.Second)); ok {
		t.Fatal("stale metrics sample still reported clockSkew")
	}
	d.metrics.onConnect("box", 2)
	if _, _, ok := d.metrics.clockSkew("box"); ok {
		t.Fatal("clockSkew survived activeEpoch advance before new sample arrived")
	}
	// 2 samples of +12s: still OK because count < 3.
	for i := 1; i <= 2; i++ {
		mgrNow = mgrNow.Add(10 * time.Second)
		raw, _ := json.Marshal(map[string]any{"sample": proto.MetricSample{T: mgrNow.Add(12 * time.Second).Unix()}, "seq": uint64(i), "conn_epoch": uint64(2)})
		d.onMetricsForEpoch("box", 2, raw)
	}
	out = m.enrichDoctor(context.Background(), "node.doctor", json.RawMessage(`{"locale":"en"}`), base)
	rep.Checks = nil
	if err := json.Unmarshal(out, &rep); err != nil || len(rep.Checks) != 2 || rep.Checks[1].Status != devicewire.DoctorStatusOK {
		t.Fatalf("expected OK with < 3 samples, got %+v err=%v", rep, err)
	}
	// Even median check (4 samples: +2s, +4s, +8s, +10s -> median average = +6.0s).
	d.metrics.onConnect("box", 3)
	for i, sk := range []time.Duration{2 * time.Second, 10 * time.Second, 4 * time.Second, 8 * time.Second} {
		mgrNow = mgrNow.Add(10 * time.Second)
		raw, _ := json.Marshal(map[string]any{"sample": proto.MetricSample{T: mgrNow.Add(sk).Unix()}, "seq": uint64(i + 1), "conn_epoch": uint64(3)})
		d.onMetricsForEpoch("box", 3, raw)
	}
	if sk, cnt, ok := d.metrics.clockSkew("box"); !ok || cnt != 4 || math.Abs(sk.Seconds()-6.0) > 0.05 {
		t.Fatalf("even-count median skew = (%v, %d, %v), want ~6.0s", sk, cnt, ok)
	}
	// Rounding boundary: 3 samples at +5.02s round to +5.0s -> must stay OK, never warn "+5.0s (exceeds 5s)".
	d.metrics.onConnect("box", 4)
	for i := 1; i <= 3; i++ {
		mgrNow = time.Date(2026, 12, 19, 15, 0, i*10, 0, time.UTC).Add(-20 * time.Millisecond) // T - receivedAt = +5.02s
		raw, _ := json.Marshal(map[string]any{"sample": proto.MetricSample{T: mgrNow.Add(5*time.Second + 20*time.Millisecond).Unix()}, "seq": uint64(i), "conn_epoch": uint64(4)})
		d.onMetricsForEpoch("box", 4, raw)
	}
	out = m.enrichDoctor(context.Background(), "node.doctor", json.RawMessage(`{"locale":"en"}`), base)
	rep.Checks = nil
	if err := json.Unmarshal(out, &rep); err != nil || len(rep.Checks) != 2 || rep.Checks[1].Status != devicewire.DoctorStatusOK {
		t.Fatalf("rounded +5.0s should be OK (not '+5.0s exceeds 5s'), got %+v err=%v", rep, err)
	}
}

func TestMachineReplacementCarriesConnEpochForward(t *testing.T) {
	t.Run("hub-entry-replacement", func(t *testing.T) {
		d := newTestDevices(t)
		var clockMu sync.Mutex
		mgrNow := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return mgrNow
		}
		setNow := func(at time.Time) {
			clockMu.Lock()
			mgrNow = at
			clockMu.Unlock()
		}
		d.metrics.nowFn = getNow

		oldNode, newNode := &testNode{}, &testNode{}
		var useOld atomic.Bool
		useOld.Store(true)
		d.opts.DialNode = func(string) func(context.Context) (net.Conn, error) {
			return func(ctx context.Context) (net.Conn, error) {
				if useOld.Load() {
					return oldNode.dial(ctx)
				}
				return newNode.dial(ctx)
			}
		}

		entry := func(trust string) json.RawMessage {
			b, _ := json.Marshal(MachineConfig{ID: "box", Name: "Box", Kind: "ssh", Trust: trust})
			return b
		}
		d.Configure(devicewire.Config{HubID: "hub-test", HubVersion: "test", Machines: []json.RawMessage{entry("")}})
		old := d.cfgMachine("box")
		eventually(t, 5*time.Second, "old connection", func() bool {
			return old.reachable() && len(oldNode.seen("sessions.list")) > 0
		})

		// Simulate the original Machine reaching connEpoch = 5 and delivering metrics on epoch 5.
		old.connEpoch.Store(5)
		d.metrics.onConnect("box", 5)
		oldCPU := 15.0
		oldRaw, err := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: getNow().Add(2 * time.Second).Unix(), CPU: &oldCPU, MemTotal: 2048},
			"seq":        uint64(1),
			"conn_epoch": uint64(5),
		})
		if err != nil {
			t.Fatal(err)
		}
		d.onMetricsForEpoch("box", 5, oldRaw)
		if got := d.metrics.now("box", getNow()); got == nil || got.CPU == nil || *got.CPU != 15 {
			t.Fatalf("pre-replacement sample missing: %+v", got)
		}

		// Replace the same-ID Machine with a changed config entry.
		useOld.Store(false)
		d.Configure(devicewire.Config{HubID: "hub-test", HubVersion: "test", Machines: []json.RawMessage{entry("work")}})
		replacement := d.cfgMachine("box")
		if replacement == nil || replacement == old {
			t.Fatalf("entry change did not replace Machine: old=%p replacement=%p", old, replacement)
		}
		t.Cleanup(func() {
			replacement.stop()
			d.workers.Wait()
		})

		// The replacement Machine's very first stable connection must advance strictly past epoch 5.
		eventually(t, 5*time.Second, "replacement connection", func() bool {
			return replacement.reachable() && len(newNode.seen("sessions.list")) > 0
		})
		gotEpoch := replacement.connEpoch.Load()
		if gotEpoch <= 5 {
			t.Fatalf("replacement first connEpoch = %d, want > 5", gotEpoch)
		}
		if active := d.metrics.activeEpochOf("box"); active != gotEpoch {
			t.Fatalf("metrics activeEpoch = %d, want %d", active, gotEpoch)
		}

		// Late stale onConnect and metric frames from the replaced Machine (epoch 5) must be ignored.
		d.metrics.onConnect("box", 5)
		if active := d.metrics.activeEpochOf("box"); active != gotEpoch {
			t.Fatalf("stale onConnect(5) regressed activeEpoch to %d, want %d", active, gotEpoch)
		}
		staleCPU := 99.0
		staleRaw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: getNow().Add(-90 * time.Second).Unix(), CPU: &staleCPU, MemTotal: 2048},
			"seq":        uint64(99),
			"conn_epoch": uint64(5),
		})
		d.onMetricsForEpoch("box", 5, staleRaw)
		if got := d.metrics.now("box", getNow()); got != nil {
			t.Fatalf("late frame from replaced Machine became live on new epoch: %+v", got)
		}

		// First metric sample delivered over the replacement's real RPC peer must be accepted immediately.
		freshAt := getNow().Add(10 * time.Second)
		setNow(freshAt)
		newCPU := 42.0
		newNode.mu.Lock()
		newPeer := newNode.peer
		newNode.mu.Unlock()
		if newPeer == nil {
			t.Fatal("replacement node peer is nil")
		}
		if err := newPeer.Notify("metrics", map[string]any{
			"sample":     proto.MetricSample{T: freshAt.Add(12 * time.Second).Unix(), CPU: &newCPU, MemTotal: 4096},
			"seq":        uint64(1),
			"conn_epoch": uint64(1),
		}); err != nil {
			t.Fatalf("newPeer.Notify(metrics): %v", err)
		}

		eventually(t, 5*time.Second, "replacement first-connection metrics accepted", func() bool {
			got := d.metrics.now("box", freshAt)
			return got != nil && got.CPU != nil && *got.CPU == 42
		})

		// Verify admission/resource visibility (MachineResources) and clock_skew_seconds (machineMetrics).
		mach, resSample, _ := d.MachineResources("box")
		if mach == nil || resSample == nil || resSample.CPU == nil || *resSample.CPU != 42 || !resSample.ObservedAt().Equal(freshAt) {
			t.Fatalf("MachineResources after replacement = (mach=%+v, sample=%+v), want CPU=42 ObservedAt=%v", mach, resSample, freshAt)
		}
		list, err := d.machineMetrics(context.Background(), []string{"box"}, time.Hour, 60, freshAt)
		if err != nil || len(list) != 1 || list[0].Latest == nil || list[0].Latest.CPU == nil || *list[0].Latest.CPU != 42 ||
			list[0].ClockSkewSeconds == nil || math.Abs(*list[0].ClockSkewSeconds-12.0) > 0.2 {
			t.Fatalf("machineMetrics after replacement = (%+v, err=%v), want CPU=42 ClockSkewSeconds=~12.0", list, err)
		}

		// Another late frame from the replaced Machine (epoch 5) still cannot overwrite the replacement's fresh state.
		d.onMetricsForEpoch("box", 5, staleRaw)
		if got := d.metrics.now("box", freshAt); got == nil || got.CPU == nil || *got.CPU != 42 {
			t.Fatalf("late epoch-5 frame overwrote replacement metrics: %+v", got)
		}
		if sk, _, ok := d.metrics.clockSkewAt("box", freshAt); !ok || math.Abs(sk.Seconds()-12.0) > 0.2 {
			t.Fatalf("late epoch-5 frame corrupted clockSkew: skew=%v ok=%v", sk, ok)
		}
	})

	t.Run("derived-to-config-takeover", func(t *testing.T) {
		d := newCancelledOnCleanup(t)
		mgrNow := time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC)
		d.metrics.nowFn = func() time.Time { return mgrNow }

		base := d.config()
		cfg := base
		cfg.Mesh = memberMesh("hub-member", "pc")
		d.Configure(cfg)
		derived := d.machineByID("pc")
		if derived == nil || !derived.derived {
			t.Fatalf("member computer not derived: %v", derived)
		}
		derived.connEpoch.Store(5)
		d.metrics.onConnect("pc", 5)

		entry, _ := json.Marshal(MachineConfig{ID: "pc", Name: "pc", Kind: kindLink})
		cfg = base
		cfg.Mesh = &devicewire.Mesh{}
		cfg.Machines = []json.RawMessage{entry}
		d.Configure(cfg)
		taken := d.machineByID("pc")
		if taken == nil || taken.derived {
			t.Fatalf("hub.json entry did not take over derived id: %v", taken)
		}
		if got := taken.connEpoch.Load(); got < 5 {
			t.Fatalf("replacement Machine after derived takeover connEpoch = %d, want >= 5", got)
		}
		nextEpoch := taken.connEpoch.Add(1)
		d.metrics.onConnect("pc", nextEpoch)
		cpu := 37.0
		raw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Unix(), CPU: &cpu},
			"seq":        uint64(1),
			"conn_epoch": uint64(1),
		})
		d.onMetricsForEpoch("pc", nextEpoch, raw)
		if got := d.metrics.now("pc", mgrNow); got == nil || got.CPU == nil || *got.CPU != 37 {
			t.Fatalf("first connection metrics after derived takeover rejected: %+v", got)
		}
	})

	t.Run("config-to-derived-handover", func(t *testing.T) {
		d := newCancelledOnCleanup(t)
		mgrNow := time.Date(2026, 12, 19, 17, 15, 0, 0, time.UTC)
		d.metrics.nowFn = func() time.Time { return mgrNow }

		entry, _ := json.Marshal(MachineConfig{ID: "pc", Name: "pc", Kind: kindLink})
		base := d.config()
		cfg := base
		cfg.Machines = []json.RawMessage{entry}
		cfg.Mesh = &devicewire.Mesh{}
		d.Configure(cfg)
		old := d.cfgMachine("pc")
		if old == nil || old.derived {
			t.Fatalf("initial configured machine missing: %v", old)
		}
		// Simulate 5 connected epochs + an in-flight/failed epoch 7 on old before handover.
		d.metrics.onConnect("pc", 5)
		oldCPU := 11.0
		oldRaw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Unix(), CPU: &oldCPU},
			"seq":        uint64(1),
			"conn_epoch": uint64(5),
		})
		d.onMetricsForEpoch("pc", 5, oldRaw)
		old.connEpoch.Store(7)

		// Remove from hub.json while member hub exposes the same ID -> config-to-derived handover.
		cfg = base
		cfg.Machines = nil
		cfg.Mesh = memberMesh("hub-member", "pc")
		d.Configure(cfg)
		derived := d.machineByID("pc")
		if derived == nil || !derived.derived || derived == old {
			t.Fatalf("config-to-derived handover did not produce derived machine: %v", derived)
		}
		if got := derived.connEpoch.Load(); got < 7 {
			t.Fatalf("derived machine after config handover connEpoch = %d, want >= 7", got)
		}
		if active := d.metrics.activeEpochOf("pc"); active < 7 {
			t.Fatalf("activeEpoch after config-to-derived handover = %d, want >= 7", active)
		}

		nextEpoch := derived.connEpoch.Add(1)
		d.metrics.onConnect("pc", nextEpoch)
		newCPU := 44.0
		newRaw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Unix(), CPU: &newCPU},
			"seq":        uint64(1),
			"conn_epoch": uint64(1),
		})
		d.onMetricsForEpoch("pc", nextEpoch, newRaw)
		if got := d.metrics.now("pc", mgrNow); got == nil || got.CPU == nil || *got.CPU != 44 {
			t.Fatalf("first connection metrics after config-to-derived handover rejected: %+v", got)
		}

		// Late stale onConnect / metrics from stopping config machine must be rejected.
		d.metrics.onConnect("pc", 7)
		staleCPU := 99.0
		staleRaw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Unix(), CPU: &staleCPU},
			"seq":        uint64(9),
			"conn_epoch": uint64(7),
		})
		d.onMetricsForEpoch("pc", 7, staleRaw)
		if got := d.metrics.now("pc", mgrNow); got == nil || got.CPU == nil || *got.CPU != 44 {
			t.Fatalf("stale config machine frame overwrote derived handover metrics: %+v", got)
		}
	})

	t.Run("remove-then-readd", func(t *testing.T) {
		d := newCancelledOnCleanup(t)
		mgrNow := time.Date(2026, 12, 19, 17, 30, 0, 0, time.UTC)
		d.metrics.nowFn = func() time.Time { return mgrNow }

		entry, _ := json.Marshal(MachineConfig{ID: "box", Name: "box", Kind: kindLink})
		base := d.config()
		cfg := base
		cfg.Machines = []json.RawMessage{entry}
		d.Configure(cfg)
		old := d.cfgMachine("box")
		if old == nil {
			t.Fatal("initial machine missing")
		}
		d.metrics.onConnect("box", 5)
		oldCPU := 18.0
		oldRaw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Unix(), CPU: &oldCPU},
			"seq":        uint64(1),
			"conn_epoch": uint64(5),
		})
		d.onMetricsForEpoch("box", 5, oldRaw)
		old.connEpoch.Store(6)

		// Remove the machine completely: live sample and skew must vanish, while epoch floor stays >= 6.
		cfg = base
		cfg.Machines = nil
		d.Configure(cfg)
		if d.machineByID("box") != nil {
			t.Fatal("removed machine still present")
		}
		if got := d.metrics.now("box", mgrNow); got != nil {
			t.Fatalf("removed machine leaked live metrics: %+v", got)
		}
		if _, _, ok := d.metrics.clockSkewAt("box", mgrNow); ok {
			t.Fatal("removed machine leaked clockSkew")
		}
		if active := d.metrics.activeEpochOf("box"); active < 6 {
			t.Fatalf("activeEpoch floor dropped after removal: got %d, want >= 6", active)
		}

		// Re-add the same ID: new Machine must start strictly ahead of epoch 6.
		cfg = base
		cfg.Machines = []json.RawMessage{entry}
		d.Configure(cfg)
		readded := d.cfgMachine("box")
		if readded == nil || readded == old {
			t.Fatalf("re-added machine missing: old=%p readded=%p", old, readded)
		}
		if got := readded.connEpoch.Load(); got < 6 {
			t.Fatalf("re-added machine connEpoch = %d, want >= 6", got)
		}
		nextEpoch := readded.connEpoch.Add(1)
		d.metrics.onConnect("box", nextEpoch)
		newCPU := 52.0
		newRaw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Unix(), CPU: &newCPU},
			"seq":        uint64(1),
			"conn_epoch": uint64(1),
		})
		d.onMetricsForEpoch("box", nextEpoch, newRaw)
		if got := d.metrics.now("box", mgrNow); got == nil || got.CPU == nil || *got.CPU != 52 {
			t.Fatalf("first connection metrics after remove-then-readd rejected: %+v", got)
		}

		// Late stale onConnect / metrics from removed machine (epoch 6) must be rejected.
		d.metrics.onConnect("box", 6)
		staleCPU := 98.0
		staleRaw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Unix(), CPU: &staleCPU},
			"seq":        uint64(8),
			"conn_epoch": uint64(6),
		})
		d.onMetricsForEpoch("box", 6, staleRaw)
		if got := d.metrics.now("box", mgrNow); got == nil || got.CPU == nil || *got.CPU != 52 {
			t.Fatalf("stale removed-machine frame overwrote re-added machine metrics: %+v", got)
		}
	})

	t.Run("derived-to-derived", func(t *testing.T) {
		d := newCancelledOnCleanup(t)
		mgrNow := time.Date(2026, 12, 19, 17, 45, 0, 0, time.UTC)
		d.metrics.nowFn = func() time.Time { return mgrNow }

		base := d.config()
		cfg := base
		cfg.Mesh = memberMesh("hub-a", "pc")
		d.Configure(cfg)
		m1 := d.machineByID("pc")
		if m1 == nil || !m1.derived {
			t.Fatalf("initial derived machine missing: %v", m1)
		}

		// Bind both hub-a/pc and hub-b/pc to the same UID so hub-b/pc reuses the derived ID "pc"
		// via f.ids["u:uid-shared"] when hub-a disappears (creating a fresh derived *Machine).
		d.fleet.mu.Lock()
		d.fleet.init()
		d.fleet.uids["hub:hub-a/pc"] = "uid-shared"
		d.fleet.uids["hub:hub-b/pc"] = "uid-shared"
		d.fleet.mu.Unlock()
		d.fleetRegroup()
		m1 = d.machineByID("pc")
		if m1 == nil || !m1.derived {
			t.Fatalf("derived machine missing after UID binding: %v", m1)
		}
		d.metrics.onConnect("pc", 5)
		m1.connEpoch.Store(8)

		cfg = base
		cfg.Mesh = memberMesh("hub-b", "pc")
		d.Configure(cfg)
		m2 := d.machineByID("pc")
		if m2 == nil || !m2.derived || m2 == m1 {
			t.Fatalf("derived-to-derived replacement did not create a new derived machine: m1=%p m2=%p", m1, m2)
		}
		if !m1.stopped() {
			t.Fatal("replaced derived machine m1 was not cancelled")
		}
		if got := m2.connEpoch.Load(); got < 8 {
			t.Fatalf("replacement derived machine connEpoch = %d, want >= 8", got)
		}
		if active := d.metrics.activeEpochOf("pc"); active < 8 {
			t.Fatalf("activeEpoch after derived-to-derived replacement = %d, want >= 8", active)
		}

		nextEpoch := m2.connEpoch.Add(1)
		d.metrics.onConnect("pc", nextEpoch)
		newCPU := 63.0
		newRaw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Unix(), CPU: &newCPU},
			"seq":        uint64(1),
			"conn_epoch": uint64(1),
		})
		d.onMetricsForEpoch("pc", nextEpoch, newRaw)
		if got := d.metrics.now("pc", mgrNow); got == nil || got.CPU == nil || *got.CPU != 63 {
			t.Fatalf("first connection metrics after derived-to-derived replacement rejected: %+v", got)
		}

		// Late stale onConnect / metrics from replaced derived machine m1 (epoch 8) must be rejected.
		d.metrics.onConnect("pc", 8)
		staleCPU := 97.0
		staleRaw, _ := json.Marshal(map[string]any{
			"sample":     proto.MetricSample{T: mgrNow.Unix(), CPU: &staleCPU},
			"seq":        uint64(12),
			"conn_epoch": uint64(8),
		})
		d.onMetricsForEpoch("pc", 8, staleRaw)
		if got := d.metrics.now("pc", mgrNow); got == nil || got.CPU == nil || *got.CPU != 63 {
			t.Fatalf("stale derived machine frame overwrote replacement metrics: %+v", got)
		}
	})
}
