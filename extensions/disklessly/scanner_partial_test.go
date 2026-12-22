package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// probeCutAfter is sampleProbeLocal as a probe that ran out of time: everything before marker, then the start of a
// line the probe was still writing.
func probeCutAfter(t *testing.T, marker string) string {
	t.Helper()
	i := strings.Index(sampleProbeLocal, marker)
	if i < 0 {
		t.Fatalf("sample probe has no %q", marker)
	}
	return sampleProbeLocal[:i] + "cache-gomod\tgo-cache\tGo 模块"
}

func timedOutRunner(out string) Runner {
	return func(context.Context, *Machine, string, time.Duration) (string, error) {
		return out, errors.New("本地探测命令执行失败：signal: killed")
	}
}

func localState(t *testing.T) (*State, *Machine) {
	t.Helper()
	st := &State{}
	st.ensureDefaults(t0)
	m := st.machine("local")
	if m == nil {
		t.Fatal("no local machine")
	}
	return st, m
}

// A probe that read the root volume and then ran out of time sizing caches keeps the watermark.
func TestScanKeepsWatermarkWhenCacheSizingTimesOut(t *testing.T) {
	st, m := localState(t)
	out := probeCutAfter(t, "cache-gomod\t")
	scan, err := ScanMachine(context.Background(), timedOutRunner(out), st, m, t0)
	if err != nil {
		t.Fatalf("scan failed although the watermark was read: %v", err)
	}
	if !scan.Partial || !strings.Contains(scan.PartialReason, "signal: killed") {
		t.Fatalf("partial=%v reason=%q, want partial with the reason", scan.Partial, scan.PartialReason)
	}
	if scan.Mount.TotalBytes != 214748364800 || scan.Mount.AvailableBytes != 32212254720 {
		t.Fatalf("mount = %+v, want the DF section's numbers", scan.Mount)
	}
	if len(scan.Items) != 1 || scan.Items[0].ID != "cache-gobuild" {
		t.Fatalf("items = %+v, want only the one sized before the cut (the cut line is dropped)", scan.Items)
	}
	if !m.Reachable || m.LastError != "" {
		t.Fatalf("machine reachable=%v lastError=%q, want reachable", m.Reachable, m.LastError)
	}
	ms := st.machineStatus(m)
	if ms.Level != HealthWarning || !ms.Partial {
		t.Fatalf("status level=%q partial=%v, want warning (85%% used) and partial", ms.Level, ms.Partial)
	}
	if st.Scans["local"] != scan {
		t.Fatal("the partial scan was not stored")
	}
}

// A probe that stopped before its DF section was complete still fails: there is no watermark to keep.
func TestScanFailsWhenProbeStopsBeforeTheWatermark(t *testing.T) {
	st, m := localState(t)
	i := strings.Index(sampleProbeLocal, "/dev/sda1")
	out := sampleProbeLocal[:i] + "/dev/sda1   2147"
	if _, err := ScanMachine(context.Background(), timedOutRunner(out), st, m, t0); err == nil {
		t.Fatal("scan succeeded without a complete DF section")
	}
	if m.Reachable || !strings.Contains(m.LastError, "signal: killed") {
		t.Fatalf("machine reachable=%v lastError=%q, want unreachable with the error", m.Reachable, m.LastError)
	}
	if st.Scans["local"] != nil {
		t.Fatal("a scan was stored")
	}
}

// A run whose time is up returns soon even when a program the shell started still holds its output.
func TestDefaultRunnerReturnsWhenAChildHoldsOutput(t *testing.T) {
	old := runnerWaitDelay
	runnerWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { runnerWaitDelay = old })
	script := "echo @@SECTION:DF\nsleep 8 &\nwait\n"
	start := time.Now()
	out, err := DefaultRunner(context.Background(), &Machine{ID: "local", IsLocal: true}, script, 300*time.Millisecond)
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("the run took %v: it waited for the shell's child instead of returning", took)
	}
	if err == nil {
		t.Fatal("a run past its time reported no error")
	}
	if !strings.Contains(out, "@@SECTION:DF") {
		t.Fatalf("out = %q, want what was written before the time was up", out)
	}
}

func TestEffectiveProbeTimeoutEnvOverride(t *testing.T) {
	old := probeTimeout
	probeTimeout = 90 * time.Second
	t.Cleanup(func() { probeTimeout = old })

	t.Setenv("DISKLESSLY_PROBE_TIMEOUT", "")
	if got := effectiveProbeTimeout(); got != 90*time.Second {
		t.Fatalf("unset = %v, want 90s", got)
	}
	t.Setenv("DISKLESSLY_PROBE_TIMEOUT", "180")
	if got := effectiveProbeTimeout(); got != 180*time.Second {
		t.Fatalf("integer seconds = %v, want 180s", got)
	}
	t.Setenv("DISKLESSLY_PROBE_TIMEOUT", "4m")
	if got := effectiveProbeTimeout(); got != 4*time.Minute {
		t.Fatalf("duration = %v, want 4m", got)
	}
	t.Setenv("DISKLESSLY_PROBE_TIMEOUT", "1s")
	if got := effectiveProbeTimeout(); got != minProbeTimeout {
		t.Fatalf("below min = %v, want %v", got, minProbeTimeout)
	}
	t.Setenv("DISKLESSLY_PROBE_TIMEOUT", "2h")
	if got := effectiveProbeTimeout(); got != maxProbeTimeout {
		t.Fatalf("above max = %v, want %v", got, maxProbeTimeout)
	}
	t.Setenv("DISKLESSLY_PROBE_TIMEOUT", "not-a-duration")
	if got := effectiveProbeTimeout(); got != 90*time.Second {
		t.Fatalf("invalid = %v, want fallback 90s", got)
	}
}

func TestParseProbePerDirectoryTimeoutKeepsLaterSections(t *testing.T) {
	st, m := localState(t)
	probeOut := `@@SECTION:UNAME
Linux x86_64
@@SECTION:HOSTNAME
build-vm
@@SECTION:HOME
/home/dev
@@SECTION:BIN_VERSION
@@SECTION:DF
Filesystem     Type          1-blocks          Used     Available Capacity Mounted on
/dev/vda1      ext4      107374182400   53687091200   53687091200      50% /
@@SECTION:CACHES
@@TIMEOUT	cache-gobuild	Go 编译缓存	/home/dev/.cache/go-build
cache-npm	node-python-cache	npm 下载的包	/home/dev/.npm	204800	safe	npm 下载过的包，删了下次安装时会重新下载
@@SECTION:TMP_LOGS
@@TIMEOUT	tmp-stale	临时文件夹里的旧文件和编译剩下的文件	/tmp
logs-rotated	tmp-logs	系统换下来的旧日志	/var/log	10240	safe	/var/log 里换下来的旧日志文件
@@SECTION:DOCKER
docker-buildx	1.5GB
@@SECTION:SESSIONS
tool	claude	Claude Code	/home/dev/.claude/projects	4	1024	2	2048	/home/dev/.claude/projects
@@SECTION:END
`
	runner := func(context.Context, *Machine, string, time.Duration) (string, error) {
		return probeOut, nil
	}
	scan, err := ScanMachine(context.Background(), runner, st, m, t0)
	if err != nil {
		t.Fatalf("ScanMachine failed: %v", err)
	}
	if !scan.Partial {
		t.Fatal("scan.Partial = false, want true when individual directories timed out")
	}
	if !strings.Contains(scan.PartialReason, "/home/dev/.cache/go-build") || !strings.Contains(scan.PartialReason, "/tmp") {
		t.Fatalf("PartialReason = %q, want both timed-out paths", scan.PartialReason)
	}
	if len(scan.Items) != 3 {
		t.Fatalf("items = %+v, want cache-npm, logs-rotated, and docker-buildx preserved", scan.Items)
	}
	if scan.Sessions.HotCount != 4 || scan.Sessions.ColdCount != 2 {
		t.Fatalf("sessions = %+v, want later SESSIONS section preserved", scan.Sessions)
	}
}

func TestProbeScriptPerDirTimeoutSkipsSlowDirInRealShell(t *testing.T) {
	// Extract the timeout helper + probe_dir definition from ProbeScript and test it against a fake slow `du`
	// so we prove POSIX /bin/sh actually emits @@TIMEOUT for a slow dir and continues sizing the next dir.
	start := strings.Index(ProbeScript, "DU_TIMEOUT=")
	end := strings.Index(ProbeScript, "GOCACHE_DIR=")
	if start < 0 || end <= start {
		t.Fatalf("could not locate timeout helper in ProbeScript")
	}
	helper := ProbeScript[start:end]

	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	slowDir := filepath.Join(tmp, "slow-cache")
	fastDir := filepath.Join(tmp, "fast-cache")
	for _, d := range []string{binDir, slowDir, fastDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fakeDU := filepath.Join(binDir, "du")
	fakeDUScript := `#!/bin/sh
case "$2" in
  *slow-cache) sleep 5 ;;
  *fast-cache) echo "12345	$2" ;;
  *) echo "0	$2" ;;
esac
`
	if err := os.WriteFile(fakeDU, []byte(fakeDUScript), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "export PATH=" + shellQuote(binDir) + ":\"$PATH\"\n" +
		"export DISKLESSLY_DIR_TIMEOUT=1\n" +
		helper +
		"probe_dir \"cache-slow\" \"go-cache\" \"Slow\" " + shellQuote(slowDir) + " \"safe\" \"reason\"\n" +
		"probe_dir \"cache-fast\" \"go-cache\" \"Fast\" " + shellQuote(fastDir) + " \"safe\" \"reason\"\n"

	out, err := DefaultRunner(context.Background(), &Machine{ID: "local", IsLocal: true}, script, 10*time.Second)
	if err != nil {
		t.Fatalf("real shell probe failed: %v\nout=%s", err, out)
	}
	if !strings.Contains(out, "@@TIMEOUT\tcache-slow\tSlow\t"+slowDir) {
		t.Fatalf("expected @@TIMEOUT marker for slow dir, got:\n%s", out)
	}
	if !strings.Contains(out, "cache-fast\tgo-cache\tFast\t"+fastDir+"\t12345\tsafe\treason") {
		t.Fatalf("expected fast dir to still be sized after slow dir timed out, got:\n%s", out)
	}
}

func TestParseDFMountsLinuxFiltersPseudoNetworkBootAndDeduplicatesDevices(t *testing.T) {
	lines := strings.Split(`Filesystem     Type          1-blocks          Used     Available Capacity Mounted on
udev           devtmpfs  132864618496             0  132864618496       0% /dev
tmpfs          tmpfs      26576121856       4415488   26571706368       1% /run
/dev/vda1      ext4      107374182400   53687091200   53687091200      50% /
/dev/vda1      ext4      107374182400   53687091200   53687091200      50% /mnt/bind-root
/dev/vda2      vfat         536870912     104857600     432013312      20% /boot/efi
overlay        overlay   107374182400   53687091200   53687091200      50% /var/lib/docker/overlay2/abc/merged
/dev/loop0     squashfs     134217728     134217728             0     100% /snap/core/123
tmpfs          tmpfs     132880588800      29863936  132850724864       1% /dev/shm
/dev/vdb       xfs      1099511627776  219902325555  879609302221      20% /mnt/data/sub
/dev/vdb       xfs      1099511627776  219902325555  879609302221      20% /mnt/data
192.0.2.5:/exp nfs4     2199023255552  109951162777 2089072092775       5% /mnt/nfs
`, "\n")

	agg, mounts := parseDFMounts(lines, "linux-amd64")
	if len(mounts) != 2 {
		t.Fatalf("mounts = %+v, want 2 real local mounts (/ and /mnt/data)", mounts)
	}
	if mounts[0].MountPoint != "/" || mounts[0].Device != "/dev/vda1" || mounts[0].FSType != "ext4" {
		t.Fatalf("mounts[0] = %+v, want / on /dev/vda1 (ext4)", mounts[0])
	}
	if mounts[1].MountPoint != "/mnt/data" || mounts[1].Device != "/dev/vdb" || mounts[1].FSType != "xfs" {
		t.Fatalf("mounts[1] = %+v, want /mnt/data (preferred over /mnt/data/sub) on /dev/vdb (xfs)", mounts[1])
	}
	wantTotal := uint64(107374182400 + 1099511627776)
	wantUsed := uint64(53687091200 + 219902325555)
	wantAvail := uint64(53687091200 + 879609302221)
	if agg.TotalBytes != wantTotal || agg.UsedBytes != wantUsed || agg.AvailableBytes != wantAvail {
		t.Fatalf("agg = %+v, want total=%d used=%d avail=%d", agg, wantTotal, wantUsed, wantAvail)
	}
	if agg.MountPoint != "/, /mnt/data" {
		t.Fatalf("agg.MountPoint = %q, want %q", agg.MountPoint, "/, /mnt/data")
	}
}

func TestParseDFMountsContainerOverlayFallbackAndLarge1024Blocks(t *testing.T) {
	// Containerized Linux where "/" is overlay and everything else is tmpfs/devtmpfs.
	containerLines := strings.Split(`Filesystem Type 1-blocks Used Available Capacity Mounted on
overlay overlay 107374182400 42949672960 64424509440 40% /
tmpfs tmpfs 67108864 0 67108864 0% /dev
`, "\n")
	agg, mounts := parseDFMounts(containerLines, "linux-amd64")
	if len(mounts) != 1 || agg.MountPoint != "/" || agg.TotalBytes != 107374182400 {
		t.Fatalf("container overlay fallback = agg %+v mounts %+v", agg, mounts)
	}

	// Fallback df -l -kP on a >10 TiB volume must still multiply by 1024 when header says 1024-blocks.
	largeKPLines := strings.Split(`Filesystem 1024-blocks Used Available Capacity Mounted on
/dev/nvme0n1 16106127360 8053063680 8053063680 50% /
`, "\n")
	largeAgg, _ := parseDFMounts(largeKPLines, "linux-amd64")
	if want := uint64(16106127360) * 1024; largeAgg.TotalBytes != want {
		t.Fatalf("large 1024-blocks TotalBytes = %d, want %d", largeAgg.TotalBytes, want)
	}

	// macOS df -kP /System/Volumes/Data stays single-mount apfs.
	macLines := strings.Split(`Filesystem 1024-blocks Used Available Capacity Mounted on
/dev/disk3s5 971350180 600000000 371350180 62% /System/Volumes/Data
`, "\n")
	macAgg, macMounts := parseDFMounts(macLines, "darwin-arm64")
	if len(macMounts) != 1 || macAgg.FSType != "apfs" || macAgg.MountPoint != "/System/Volumes/Data" || macAgg.TotalBytes != 971350180*1024 {
		t.Fatalf("macOS parse = agg %+v mounts %+v", macAgg, macMounts)
	}
}

func TestEvaluateMountsHealthUsesWorstLocalMount(t *testing.T) {
	// Root "/" is 95% full (critical) while sibling "/mnt/data" is 10% full (ok):
	// the aggregate is only 18% full, yet health must surface Critical so a full "/" is never masked.
	st, m := localState(t)
	root := MountInfo{Device: "/dev/vda1", MountPoint: "/", FSType: "ext4", TotalBytes: 100 * gib, UsedBytes: 95 * gib, AvailableBytes: 5 * gib}
	data := MountInfo{Device: "/dev/vdb", MountPoint: "/mnt/data", FSType: "ext4", TotalBytes: 1000 * gib, UsedBytes: 100 * gib, AvailableBytes: 900 * gib}
	agg := MountInfo{
		Device:         root.Device,
		MountPoint:     "/, /mnt/data",
		FSType:         root.FSType,
		TotalBytes:     root.TotalBytes + data.TotalBytes,
		UsedBytes:      root.UsedBytes + data.UsedBytes,
		AvailableBytes: root.AvailableBytes + data.AvailableBytes,
	}
	st.Scans[m.ID] = &Scan{MachineID: m.ID, Mount: agg, Mounts: []MountInfo{root, data}, ScannedAt: t0}
	ms := st.machineStatus(m)
	if ms.Level != HealthCritical {
		t.Fatalf("machineStatus.Level = %q, want %q when root mount is 95%% full", ms.Level, HealthCritical)
	}
	if len(ms.Mounts) != 2 {
		t.Fatalf("machineStatus.Mounts = %+v, want 2", ms.Mounts)
	}
	m.Reachable = false
	msOffline := st.machineStatus(m)
	if got := fullnessLevel(msOffline); got != HealthCritical {
		t.Fatalf("offline fullnessLevel = %q, want %q", got, HealthCritical)
	}
}
