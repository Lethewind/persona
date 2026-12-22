package loadadmit

import (
	"math"
	"sync"
	"testing"
	"time"
)

func ptr64(v int64) *int64 { return &v }

func baseInput(workload string) Input {
	return Input{
		osName: "linux", cores: 100, available: 1 << 40, totalMemory: 1 << 40,
		memoryFloor: -1, workload: workload,
	}
}

func TestBudgetForworkloads(t *testing.T) {
	cases := map[string]Budget{
		"light":    {memoryBytes: GiB, cpuCores: 0.5},
		"standard": {memoryBytes: 5 * GiB / 2, cpuCores: 1},
		"heavy":    {memoryBytes: 6 * GiB, cpuCores: 2},
		"":         {memoryBytes: 5 * GiB / 2, cpuCores: 1},
		"unknown":  {memoryBytes: 5 * GiB / 2, cpuCores: 1},
	}
	for name, want := range cases {
		got := BudgetFor(name)
		if got.MemoryBytes() != want.memoryBytes || got.CPUCores() != want.cpuCores {
			t.Errorf("%q budget = %+v, want %+v", name, got, want)
		}
	}
}

func TestSlotsMemoryCPUDiskBottlenecks(t *testing.T) {
	for _, workload := range []string{WorkloadLight, WorkloadStandard, WorkloadHeavy} {
		budget := BudgetFor(workload)
		t.Run(workload+"/memory", func(t *testing.T) {
			in := baseInput(workload)
			in.available = 3*budget.MemoryBytes() + GiB/2
			in.totalMemory = in.available
			got := Evaluate(in)
			if got.memorySlots != 3 || got.total != 3 || got.limitedBy != "memory" {
				t.Fatalf("memory result = %+v, want 3 memory-limited slots", got)
			}
		})
		t.Run(workload+"/cpu", func(t *testing.T) {
			in := baseInput(workload)
			in.cores, in.load1 = 8, ptr64Float(1)
			want := int(math.Floor(7 / budget.CPUCores()))
			got := Evaluate(in)
			if got.cpuSlots != want || got.total != want || got.limitedBy != "cpu" {
				t.Fatalf("cpu result = %+v, want %d cpu-limited slots", got, want)
			}
		})
		t.Run(workload+"/disk", func(t *testing.T) {
			in := baseInput(workload)
			in.diskFree = ptr64(35 * GiB)
			got := Evaluate(in)
			if got.diskSlots != 3 || got.total != 3 || got.limitedBy != "disk" {
				t.Fatalf("disk result = %+v, want 3 disk-limited slots", got)
			}
		})
	}
}

func ptr64Float(v float64) *float64 { return &v }

func TestMemoryFloorAndInFlightReservations(t *testing.T) {
	const available = int64(20 * GiB)
	floor := int64(2 * GiB)
	per := MemoryStandardBytes
	if got := MemorySlots(available, floor, 0, per); got != 7 {
		t.Fatalf("without reservations = %d, want 7", got)
	}
	if got := MemorySlots(available, floor, 5*GiB, per); got != 5 {
		t.Fatalf("with 5GiB reserved = %d, want 5", got)
	}
	if got := MemorySlots(available, floor, 100*GiB, per); got != 0 {
		t.Fatalf("over-reserved = %d, want 0", got)
	}
	in := baseInput(WorkloadStandard)
	in.available = available
	in.totalMemory = available
	in.memoryFloor = floor
	in.inFlightMemory = 5 * GiB
	if got := Slots(in); got != 5 {
		t.Fatalf("Slots with floor/reservation = %d, want 5", got)
	}
	in.reservedMemory = 5 * GiB // alias must not double count
	if got := Slots(in); got != 5 {
		t.Fatalf("aliased reservation double counted: %d", got)
	}
}

func TestReservationWindowAndLedger(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	starts := []Start{
		NewStart("a", WorkloadLight, now),
		NewStart("a", WorkloadStandard, now.Add(-119*time.Second)),
		NewStart("a", WorkloadHeavy, now.Add(-ReservationWindow)),
		NewStart("a", WorkloadHeavy, now.Add(-ReservationWindow-time.Second)),
		NewStart("a", WorkloadHeavy, now.Add(time.Second)),
	}
	want := MemoryLightBytes + MemoryStandardBytes + MemoryHeavyBytes
	if got := ReservationBytes(starts, now); got != want {
		t.Fatalf("ReservationBytes = %d, want %d", got, want)
	}
	var r Reservations
	r.Note("a", WorkloadStandard, now)
	r.Note("b", WorkloadHeavy, now)
	if got := r.Memory("a", now); got != MemoryStandardBytes {
		t.Fatalf("ledger a = %d, want %d", got, MemoryStandardBytes)
	}
	if got := r.Memory("a", now.Add(ReservationWindow+time.Second)); got != 0 {
		t.Fatalf("expired ledger a = %d, want 0", got)
	}
	r.Reset()
}

func TestSessionBudgetOverrideAndHeavyFloor(t *testing.T) {
	override := int64(3 * GiB)
	for _, workload := range []string{WorkloadLight, WorkloadStandard, ""} {
		if got := SessionBudget(workload, &override); got != override {
			t.Fatalf("SessionBudget(%q) = %d, want %d", workload, got, override)
		}
	}
	if got := SessionBudget(WorkloadHeavy, &override); got != MemoryHeavyBytes {
		t.Fatalf("heavy override below floor = %d, want %d", got, MemoryHeavyBytes)
	}
	larger := int64(8 * GiB)
	if got := SessionBudget(WorkloadHeavy, &larger); got != larger {
		t.Fatalf("heavy override above floor = %d, want %d", got, larger)
	}
	if got := SessionBudget(WorkloadLight, nil); got != MemoryLightBytes {
		t.Fatalf("nil light override = %d, want %d", got, MemoryLightBytes)
	}
	if got := SessionBudget(WorkloadHeavy, ptr64(0)); got != MemoryHeavyBytes {
		t.Fatalf("invalid zero override should preserve default, got %d", got)
	}
}

func TestEvaluateUsesSessionOverrideAndReservations(t *testing.T) {
	override := int64(4 * GiB)
	in := baseInput(WorkloadStandard).WithMemory(14*GiB, 32*GiB).WithMemoryFloor(2 * GiB).WithSessionMemory(&override)
	if got := Evaluate(in).MemorySlots(); got != 3 {
		t.Fatalf("override memory slots = %d, want 3", got)
	}
	in = in.WithReservedMemory(4 * GiB)
	if got := Evaluate(in).MemorySlots(); got != 2 {
		t.Fatalf("reserved override memory slots = %d, want 2", got)
	}
	heavy := baseInput(WorkloadHeavy).WithMemory(14*GiB, 32*GiB).WithMemoryFloor(2 * GiB).WithSessionMemory(&override)
	if got := Evaluate(heavy).MemorySlots(); got != 2 {
		t.Fatalf("heavy floor memory slots = %d, want 2", got)
	}
}

func TestMemoryPolicyReserveViolation(t *testing.T) {
	override := int64(4 * GiB)
	policy := NewMemoryPolicy(2*GiB, WorkloadStandard, &override, 0, 0)
	if v := policy.reserveViolation(6 * GiB); v != nil {
		t.Fatalf("exactly floor plus one session should pass: %+v", v)
	}
	v := policy.reserveViolation(6*GiB - 1)
	if v == nil || v.Key() != MemoryReserveKey {
		t.Fatalf("below one protected session = %+v, want %s", v, MemoryReserveKey)
	}
	if got := v.Args()["budget"]; got == nil {
		t.Fatalf("reserve refusal is missing budget args: %+v", v.Args())
	}
	legacy := NewMemoryPolicy(2*GiB, WorkloadStandard, nil, 100*GiB, 100)
	if v := legacy.reserveViolation(1); v != nil {
		t.Fatalf("nil override must not add the hard reserve refusal: %+v", v)
	}
	if got := ReservedMemory(8*GiB, 4, 4*GiB); got != 16*GiB {
		t.Fatalf("ReservedMemory = %d, want max of ledger and claims", got)
	}
}

func TestNoteBytesConcurrentLedger(t *testing.T) {
	var ledger Reservations
	now := time.Unix(1_800_000_000, 0)
	const notes = 32
	var wg sync.WaitGroup
	for i := 0; i < notes; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ledger.NoteBytes("a", 3*GiB, now)
		}()
	}
	wg.Wait()
	if got := ledger.Memory("a", now); got != notes*3*GiB {
		t.Fatalf("ledger bytes = %d, want %d", got, notes*3*GiB)
	}
	ledger.Reset()
}

func TestSwapPressureFactor(t *testing.T) {
	const total = 64 * GiB
	if got := SwapPressureFactor("linux", total/2, total, 0, 1, 65, 80); got != 1 {
		t.Fatalf("healthy available memory factor = %v, want 1", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 50, 80); got != 1 {
		t.Fatalf("50%% swap factor = %v, want 1", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 65, 80); math.Abs(got-0.5) > 1e-9 {
		t.Fatalf("65%% swap factor = %v, want 0.5", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 80, 80); got != 0 {
		t.Fatalf("80%% swap factor = %v, want 0", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 95, 80); got != 0 {
		t.Fatalf("95%% swap factor = %v, want 0", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 39, 40); got != 1 {
		t.Fatalf("39%% swap under a 40%% ceiling = %v, want 1", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 40, 40); got != 0 {
		t.Fatalf("40%% swap at a 40%% ceiling = %v, want 0", got)
	}
	if got := SwapPressureFactor("linux", 8*GiB, total, 0, 1, 50, 50); got != 0 {
		t.Fatalf("50%% swap at a 50%% ceiling = %v, want 0", got)
	}
	// macosName compares used swap against 40% of RAM: 8GiB of 40GiB is 50% effective.
	if got := SwapPressureFactor("darwin", 1*GiB, 40*GiB, 8*GiB, 0, 0, 80); got != 1 {
		t.Fatalf("darwin effective 50%% factor = %v, want 1", got)
	}
}

func TestSwapFactorScalesFinalSlotCount(t *testing.T) {
	in := baseInput(WorkloadStandard)
	in.available = 40 * GiB    // (40-0)/2.5 = 16 memory slots
	in.totalMemory = 256 * GiB // available is under total/4, so swap pressure applies
	in.swapUsedPercent = 65    // factor 0.5
	in.maxSwapPercent = 80
	in.cores = 100
	got := Evaluate(in)
	if got.memorySlots != 16 || got.swapFactor != 0.5 || got.total != 8 {
		t.Fatalf("scaled result = %+v, want 16*0.5=8", got)
	}
}

func TestMacosNameSoftTargetLoadAndSmoothing(t *testing.T) {
	linux := baseInput(WorkloadStandard)
	linux.cores, linux.load1 = 8, ptr64Float(1)
	darwin := linux
	darwin.osName = "darwin"
	if got := Slots(linux); got != 7 {
		t.Fatalf("linux slots = %d, want 7", got)
	}
	if got := Slots(darwin); got != 11 {
		t.Fatalf("darwin slots = %d, want 11", got)
	}
	if got := SmoothLoad([]float64{1, 2, 3}); math.Abs(got-2.25) > 1e-9 {
		t.Fatalf("SmoothLoad(1,2,3) = %v, want 2.25", got)
	}
	if got := SmoothLoad([]float64{9, 9, 9, 1, 2, 3}); math.Abs(got-2.25) > 1e-9 {
		t.Fatalf("SmoothLoad must use the last three samples, got %v", got)
	}
	if got := SmoothLoad([]float64{math.NaN(), -1, 4}); got != 4 {
		t.Fatalf("SmoothLoad ignored invalid samples = %v, want 4", got)
	}
	darwin.load1 = nil
	darwin.loadSamples = []float64{1, 2, 3} // smoothed 2.25 -> 1.5*8-2.25=9.75 -> 9
	if got := Slots(darwin); got != 9 {
		t.Fatalf("smoothed darwin slots = %d, want 9", got)
	}
}

func TestDispatchLimitBoundsAndBasis(t *testing.T) {
	cases := []struct {
		configured, free int
		want             int
		basis            string
	}{
		{3, 0, 3, BasisConfigured},
		{3, 6, 3, BasisConfigured},
		{3, 10, 5, BasisFleetHeadroom},
		{3, 100, 12, BasisFleetHeadroom},
		{5, 4, 5, BasisConfigured},
		{0, 30, 12, BasisFleetHeadroom},
		{20, 100, 20, BasisConfigured}, // an explicit higher configured floor is never lowered
	}
	for _, tc := range cases {
		got, basis := DispatchLimit(tc.configured, tc.free)
		if got != tc.want || basis != tc.basis {
			t.Errorf("DispatchLimit(%d,%d) = %d,%s want %d,%s", tc.configured, tc.free, got, basis, tc.want, tc.basis)
		}
	}
}

func TestSpillMovabilityAndPolicies(t *testing.T) {
	if Movable("fixed", false) {
		t.Fatal("explicit fixed must not move")
	}
	if !Movable("", false) || !Movable("flexible", false) {
		t.Fatal("unset/flexible policy should be movable")
	}
	if Movable("flexible", true) {
		t.Fatal("a machine-local workspace must not move")
	}
	if ShouldSpill(SpillOff, true, 0, 5, true) {
		t.Fatal("off must not spill")
	}
	if !ShouldSpill(SpillOnRefusal, true, 0, 3, true) {
		t.Fatal("on_refusal must spill after refusal")
	}
	if ShouldSpill(SpillOnRefusal, false, 3, 8, true) {
		t.Fatal("on_refusal must not spill a task the target can take")
	}
	if !ShouldSpill(SpillProactive, false, 3, 5, true) {
		t.Fatal("proactive gap of two should move")
	}
	if ShouldSpill(SpillProactive, false, 3, 4, true) {
		t.Fatal("proactive gap below two should stay")
	}
	if ShouldSpill(SpillProactive, true, 0, 5, false) {
		t.Fatal("immovable task must never spill")
	}
}

func TestRepoPathMapping(t *testing.T) {
	paths := RepoPaths{
		"https://github.com/example/app.git": {
			"gpu-box": "/srv/repos/app",
			"mac":     "/Users/me/src/app",
		},
	}
	for _, remote := range []string{
		"https://github.com/example/app.git",
		"git@" + "github.com:example/app.git",
		"github.com/example/app",
	} {
		got, ok := RepoPath(paths, remote, "gpu-box")
		if !ok || got != "/srv/repos/app" {
			t.Errorf("RepoPath(%q) = %q,%v", remote, got, ok)
		}
	}
	if _, ok := RepoPath(paths, "https://github.com/example/other.git", "gpu-box"); ok {
		t.Fatal("unmapped repository matched")
	}
	if _, ok := RepoPath(paths, "https://github.com/example/app.git", "other-box"); ok {
		t.Fatal("unmapped machine matched")
	}
	shortKey := RepoPaths{"example/app": {"gpu-box": "/srv/repos/app"}}
	if _, ok := RepoPath(shortKey, "github.com/example/app", "gpu-box"); ok {
		t.Fatal("short repository key matched a host-qualified remote")
	}
	hostKey := RepoPaths{"github.com/example/app": {"gpu-box": "/srv/repos/app"}}
	if got, ok := RepoPath(hostKey, "example/app", "gpu-box"); !ok || got != "/srv/repos/app" {
		t.Fatalf("host-qualified key with a path-only remote = %q,%v", got, ok)
	}
	if _, ok := RepoPath(hostKey, "", "gpu-box"); ok {
		t.Fatal("empty remote matched")
	}
	if got := NormalizeRemote("GitHub.COM/Example/App.GIT/"); got != "github.com/example/app" {
		t.Fatalf("NormalizeRemote upper-case .git and slash = %q", got)
	}
	shadow := RepoPaths{
		"a.example/example/app": {"gpu-box": "/srv/host-copy"},
		"example/app":           {"gpu-box": "/srv/exact-copy"},
	}
	if got, ok := RepoPath(shadow, "example/app", "gpu-box"); !ok || got != "/srv/exact-copy" {
		t.Fatalf("exact key was shadowed by suffix match: %q,%v", got, ok)
	}
}

func TestNormalizeRemotePortsAndAtInPath(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"ssh://git@" + "github.com:22/example/app.git", "github.com/example/app"},
		{"https://github.com:443/example/app.git", "github.com/example/app"},
		{"http://github.com:80/example/app.git", "github.com/example/app"},
		{"https://git.example.test:8443/example/app.git", "git.example.test:8443/example/app"},
		{"ssh://git@" + "git.example.test:2222/example/app.git", "git.example.test:2222/example/app"},
		{"ssh://git@" + "[2001:db8::1]:22/example/app.git", "[2001:db8::1]/example/app"},
		{"ssh://git@" + "[2001:db8::1]:2222/example/app.git", "[2001:db8::1]:2222/example/app"},
		{"https://github.com/org/@team/repo.git", "github.com/org/@team/repo"},
		{"https://user:p@ss@" + "github.com/org/@team/repo.git", "github.com/org/@team/repo"},
		{"github.com/org/@team/repo.git", "github.com/org/@team/repo"},
		{"git@" + "github.com:org/@team/repo.git", "github.com/org/@team/repo"},
		{"git@" + "github.com:@team/repo.git", "github.com/@team/repo"},
		{"github.com:@team/repo.git", "github.com/@team/repo"},
		{"git@" + "[2001:db8::1]:@team/repo.git", "[2001:db8::1]/@team/repo"},
		{"[2001:db8::1]:@team/repo.git", "[2001:db8::1]/@team/repo"},
		{"org/@team/repo", "org/@team/repo"},
	}
	for _, tc := range cases {
		got := NormalizeRemote(tc.raw)
		if got != tc.want {
			t.Errorf("NormalizeRemote(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if again := NormalizeRemote(got); again != got {
			t.Errorf("NormalizeRemote(%q) not idempotent: %q -> %q", tc.raw, got, again)
		}
	}
	paths := RepoPaths{
		"https://github.com/example/app.git":            {"gpu-box": "/srv/repos/app"},
		"https://git.example.test:8443/example/app.git": {"gpu-box": "/srv/repos/port-app"},
		"https://github.com/org/@team/repo.git":         {"gpu-box": "/srv/repos/at-app"},
	}
	if got, ok := RepoPath(paths, "ssh://git@"+"github.com:22/example/app.git", "gpu-box"); !ok || got != "/srv/repos/app" {
		t.Fatalf("ssh default-port remote RepoPath = %q,%v, want /srv/repos/app", got, ok)
	}
	if got, ok := RepoPath(paths, "ssh://git@"+"git.example.test:8443/example/app.git", "gpu-box"); !ok || got != "/srv/repos/port-app" {
		t.Fatalf("explicit-port remote RepoPath = %q,%v, want /srv/repos/port-app", got, ok)
	}
	if got, ok := RepoPath(paths, "org/@team/repo", "gpu-box"); !ok || got != "/srv/repos/at-app" {
		t.Fatalf("path-only @ remote RepoPath = %q,%v, want /srv/repos/at-app", got, ok)
	}
}

func TestNormalizeRemoteCanonicalAccountPortAndNumericSCPPath(t *testing.T) {
	const principal = "account-0123456789abcdef0123456789abcdef"
	cases := []struct {
		raw  string
		want string
	}{
		// CanonicalGitOrigin output for custom SSH account on a non-default port preserves the port.
		{principal + "@" + "git.example.test:2222/org/repo", "git.example.test:2222/org/repo"},
		{principal + "@" + "[2001:db8::1]:2222/org/repo", "[2001:db8::1]:2222/org/repo"},
		{principal + "@" + "git.example.test/org/repo", "git.example.test/org/repo"},
		// Ordinary SCP remotes with numeric first path segment rewrite ':' to '/'.
		{"git@" + "git.example.test:2222/org/repo.git", "git.example.test/2222/org/repo"},
		{"alice@" + "git.example.test:2222/org/repo.git", "git.example.test/2222/org/repo"},
		{"git@" + "[2001:db8::1]:2222/org/repo.git", "[2001:db8::1]/2222/org/repo"},
		// Numeric segments outside valid TCP port range (leading zero or >65535) are paths, not ports.
		{"git.example.test:0022/org/repo.git", "git.example.test/0022/org/repo"},
		{"git.example.test:99999/org/repo.git", "git.example.test/99999/org/repo"},
		{"[2001:db8::1]:99999/org/repo.git", "[2001:db8::1]/99999/org/repo"},
	}
	for _, tc := range cases {
		got := NormalizeRemote(tc.raw)
		if got != tc.want {
			t.Errorf("NormalizeRemote(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if again := NormalizeRemote(got); again != got {
			t.Errorf("NormalizeRemote(%q) not idempotent: %q -> %q", tc.raw, got, again)
		}
	}

	paths := RepoPaths{
		"https://git.example.test:2222/org/repo.git": {"gpu-box": "/srv/repos/custom-port"},
		"https://[2001:db8::1]:2222/org/repo.git":    {"gpu-box": "/srv/repos/ipv6-port"},
	}
	if got, ok := RepoPath(paths, principal+"@"+"git.example.test:2222/org/repo", "gpu-box"); !ok || got != "/srv/repos/custom-port" {
		t.Fatalf("RepoPath canonical account host:port = %q,%v, want /srv/repos/custom-port", got, ok)
	}
	if got, ok := RepoPath(paths, principal+"@"+"[2001:db8::1]:2222/org/repo", "gpu-box"); !ok || got != "/srv/repos/ipv6-port" {
		t.Fatalf("RepoPath canonical account ipv6:port = %q,%v, want /srv/repos/ipv6-port", got, ok)
	}
}

func TestLoadHistoryRejectsOutOfOrderSamples(t *testing.T) {
	var history LoadHistory
	history.Observe("box", 100, 1)
	history.Observe("box", 102, 3)
	got := history.Observe("box", 101, 2)
	if len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("samples after an older timestamp = %v, want [1 3]", got)
	}
	got = history.Observe("box", 102, 9)
	if len(got) != 2 || got[1] != 3 {
		t.Fatalf("samples after a duplicate timestamp = %v, want [1 3]", got)
	}
}
