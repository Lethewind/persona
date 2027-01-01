package devices

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// A build left in the node binary dir without a version file passes for the hub's own version. After a hub update
// that did not replace it (a Windows build next to a release published without one, a build a deploy had not replaced
// yet), Redeploy sent the old build as the hub's version, and every node refused it at its self-check (#12958). Such a
// build is taken only when it can be the hub's version; otherwise the release of the hub's version is fetched.
func TestStaleLocalNodeBuildIsNotTakenForTheHubs(t *testing.T) {
	const goos, arch = "windows", "amd64"
	const hub, old = "0.9.2-202611221500", "0.9.1-202611190505"
	plat := goos + "-" + arch
	stale := builtVersionedProgram(t, nodeproto.ProgramPersonad, goos, arch, old)
	current := builtVersionedProgram(t, nodeproto.ProgramPersonad, goos, arch, hub)
	ctx := context.Background()

	t.Run("an older build is passed over for the release", func(t *testing.T) {
		site := newFakeRelease(t)
		site.publish(t, hub, overlapping(hub, 202611221500), false, map[string]string{"personad-" + plat + ".exe": current})
		d, dir, _ := packageDevices(t, hub, site.srv.URL)
		copyLocalNodeBuild(t, stale, filepath.Join(dir, "personad-"+plat+".exe"))
		pkg, err := d.nodePackageFor(ctx, goos, arch, nodeproto.ProgramPersonad)
		if err != nil || pkg.path != "" || pkg.Version != hub || pkg.Fallback || pkg.file.Name != "personad-"+plat+".exe.gz" {
			t.Fatalf("the stale local build was taken for %s: %+v %v", hub, pkg, err)
		}
	})

	t.Run("the hub's own build is taken, and seen at once", func(t *testing.T) {
		site := newFakeRelease(t) // no release of the hub's version: only the local build can do
		d, dir, _ := packageDevices(t, hub, site.srv.URL)
		local := filepath.Join(dir, "personad-"+plat+".exe")
		copyLocalNodeBuild(t, stale, local)
		if pkg, err := d.nodePackageFor(ctx, goos, arch, nodeproto.ProgramPersonad); err == nil && pkg.path == local {
			t.Fatalf("the stale build was taken: %+v", pkg)
		}
		// The deploy puts the hub's build in place: the lookup remembered a moment ago does not stand for ten minutes.
		copyLocalNodeBuild(t, current, local)
		pkg, err := d.nodePackageFor(ctx, goos, arch, nodeproto.ProgramPersonad)
		if err != nil || pkg.path != local || pkg.Version != hub {
			t.Fatalf("the hub's build put in place: %+v %v", pkg, err)
		}
	})

	t.Run("a build named without .exe", func(t *testing.T) {
		d, dir, _ := packageDevices(t, hub, "")
		legacy := filepath.Join(dir, "personad-"+plat)
		copyLocalNodeBuild(t, stale, legacy)
		if pkg, err := d.nodePackageFor(ctx, goos, arch, nodeproto.ProgramPersonad); err == nil {
			t.Fatalf("a stale build without .exe was taken: %+v", pkg)
		}
		copyLocalNodeBuild(t, current, legacy)
		pkg, err := d.nodePackageFor(ctx, goos, arch, nodeproto.ProgramPersonad)
		if err != nil || pkg.path != legacy || pkg.Version != hub {
			t.Fatalf("the hub's build without .exe: %+v %v", pkg, err)
		}
		// The current name goes first.
		named := filepath.Join(dir, "personad-"+plat+".exe")
		copyLocalNodeBuild(t, current, named)
		if pkg, err := d.nodePackageFor(ctx, goos, arch, nodeproto.ProgramPersonad); err != nil || pkg.path != named {
			t.Fatalf("with both names: %+v %v", pkg, err)
		}
	})

	t.Run("a version file still says which build it is", func(t *testing.T) {
		d, dir, _ := packageDevices(t, hub, "")
		local := filepath.Join(dir, "personad-"+plat+".exe")
		copyLocalNodeBuild(t, stale, local)
		if err := os.WriteFile(local+".version", []byte(old+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		pkg, err := d.nodePackageFor(ctx, goos, arch, nodeproto.ProgramPersonad)
		if err != nil || pkg.path != local || pkg.Version != old {
			t.Fatalf("a labelled build: %+v %v", pkg, err)
		}
	})
}

// A same-sized replacement can keep the same mtime on a coarse filesystem clock. Neither the package-result cache nor
// the negative version scan may make that new current executable invisible (#13298).
func TestReplacedLocalNodeBuildWithTheSameStampIsSeen(t *testing.T) {
	const goos, arch = "windows", "amd64"
	const hub, old = "0.9.2-202611221500", "0.9.1-202611190505"
	plat := goos + "-" + arch
	stale := builtVersionedProgram(t, nodeproto.ProgramPersonad, goos, arch, old)
	current := builtVersionedProgram(t, nodeproto.ProgramPersonad, goos, arch, hub)
	for _, name := range []string{"personad-" + plat + ".exe", "personad-" + plat} {
		t.Run(name, func(t *testing.T) {
			d, dir, _ := packageDevices(t, hub, "")
			local := filepath.Join(dir, name)
			copyFile(t, stale, local)
			before, err := os.Stat(local)
			if err != nil {
				t.Fatal(err)
			}
			if pkg, err := d.nodePackageFor(context.Background(), goos, arch, nodeproto.ProgramPersonad); err == nil {
				t.Fatalf("the stale build was taken: %+v", pkg)
			}

			copyFile(t, current, local)
			stamp := before.ModTime()
			if err := os.Chtimes(local, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			after, err := os.Stat(local)
			if err != nil {
				t.Fatal(err)
			}
			if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
				t.Fatalf("fixture metadata changed: before %+v, after %+v", before, after)
			}
			if r, ok := d.cachedPackage(d.packageKey(goos, arch, nodeproto.ProgramPersonad)); ok {
				t.Fatalf("stale cached result stayed fresh after the same-stamp replacement: %+v %v", r.pkg, r.err)
			}
			pkg, err := d.nodePackageFor(context.Background(), goos, arch, nodeproto.ProgramPersonad)
			if err != nil || pkg.path != local || pkg.Version != hub {
				t.Fatalf("the same-stamp replacement was not seen: %+v %v", pkg, err)
			}
		})
	}
}

// The cache observes size and mtime. Equal-sized fixture binaries can be overwritten within one filesystem clock
// tick; make the replacement's metadata distinct so these cases exercise invalidation without a timing dependency.
func copyLocalNodeBuild(t *testing.T, from, to string) {
	t.Helper()
	previous, err := os.Stat(to)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	copyFile(t, from, to)
	if previous != nil {
		stamp := previous.ModTime().Add(time.Second)
		if err := os.Chtimes(to, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
}

// An unchanged file outside the recent-replacement window still reuses its scan instead of being read in full again.
func TestUnchangedLocalBuildReusesAStableVersionScan(t *testing.T) {
	const goos, arch = "windows", "amd64"
	const hub = "0.9.2-202611221500"
	current := builtVersionedProgram(t, nodeproto.ProgramPersonad, goos, arch, hub)
	path := filepath.Join(t.TempDir(), "personad-windows-amd64.exe")
	copyFile(t, current, path)
	stamp := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	p := &nodePackages{}
	if carries, err := p.carriesVersion(path, hub); err != nil || !carries {
		t.Fatalf("first scan: %v %v", carries, err)
	}
	// Poison the remembered answer: a second call that really uses the cache returns it; a full rescan finds hub and
	// returns true instead. This distinguishes reuse from merely getting the same answer twice.
	p.mu.Lock()
	scan := p.scans[path]
	scan.carries = false
	p.scans[path] = scan
	p.mu.Unlock()
	if carries, err := p.carriesVersion(path, hub); err != nil || carries {
		t.Fatalf("an unchanged stable file was scanned again: %v %v", carries, err)
	}
}

// A timestamp carried from a machine whose clock is ahead must not disable caching forever (#13326 review).
func TestFutureLocalBuildStillUsesCachedPackage(t *testing.T) {
	const goos, arch = "windows", "amd64"
	const hub = "0.9.2-202611221500"
	current := builtVersionedProgram(t, nodeproto.ProgramPersonad, goos, arch, hub)
	d, dir, _ := packageDevices(t, hub, "")
	local := filepath.Join(dir, "personad-windows-amd64.exe")
	copyFile(t, current, local)
	stamp := time.Now().Add(time.Hour)
	if err := os.Chtimes(local, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if pkg, err := d.nodePackageFor(context.Background(), goos, arch, nodeproto.ProgramPersonad); err != nil || pkg.path != local {
		t.Fatalf("first future-stamp lookup: %+v %v", pkg, err)
	}
	r, ok := d.cachedPackage(d.packageKey(goos, arch, nodeproto.ProgramPersonad))
	if !ok || r.err != nil || r.pkg.path != local {
		t.Fatalf("an unchanged future-stamp build missed the result cache: %+v %v, ok=%v", r.pkg, r.err, ok)
	}
}

// Callers attached to one in-flight lookup consume that generation together. The recent-file guard applies to later
// independent decisions; it must not turn every waiter into another sequential lookup and another set of web requests.
func TestRecentLocalBuildLookupsAreShared(t *testing.T) {
	const goos, arch = "windows", "amd64"
	const hub, old = "0.9.2-202611221500", "0.9.1-202611190505"
	plat := goos + "-" + arch
	stale := builtVersionedProgram(t, nodeproto.ProgramPersonad, goos, arch, old)
	current := builtVersionedProgram(t, nodeproto.ProgramPersonad, goos, arch, hub)
	site := newFakeRelease(t)
	site.publish(t, hub, overlapping(hub, 202611221500), true, map[string]string{"personad-" + plat + ".exe": current})
	d, dir, _ := packageDevices(t, hub, site.srv.URL)
	copyFile(t, stale, filepath.Join(dir, "personad-"+plat+".exe"))
	site.mu.Lock()
	site.delay = 200 * time.Millisecond
	site.mu.Unlock()

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if pkg, err := d.nodePackageFor(context.Background(), goos, arch, nodeproto.ProgramPersonad); err != nil {
				t.Errorf("shared lookup: %+v %v", pkg, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	count := map[string]int{}
	for _, path := range site.requests() {
		count[path]++
	}
	if len(count) != 1 || count["/"+hub+"/manifest.json"] != 1 {
		t.Fatalf("concurrent callers did not share one lookup: %v", count)
	}
}

func TestFileContainsAcrossChunks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "build")
	needle := "0.9.2-202611221500"
	body := make([]byte, 3<<20)
	at := 1<<20 - 5 // straddles the first chunk's end
	copy(body[at:], needle)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := fileContains(path, []byte(needle)); err != nil || !ok {
		t.Fatalf("across a chunk boundary: %v %v", ok, err)
	}
	if ok, err := fileContains(path, []byte("0.9.1-202611190505")); err != nil || ok {
		t.Fatalf("absent: %v %v", ok, err)
	}
}

// A persona-node build bundled inside the hub image (PERSONA_NODE_BUNDLED) may ship without a .version sidecar,
// matching bundled personad-* builds: lookupPackage accepts it when carriesVersion confirms the hub's version, while
// still rejecting explicit sidecar mismatches, stale bundled builds, wrong editions, and unlabelled builds in the
// mutable node binary dir.
func TestBundledPersonaNodeInfersVersionWithoutSidecar(t *testing.T) {
	const hub, old = "0.9.2-202612021500", "0.9.1-202611190505"
	plat := otherOS + "-" + otherArch
	name := "persona-node-" + plat
	current := builtVersionedProgram(t, nodeproto.ProgramPersonaNode, otherOS, otherArch, hub)
	stale := builtVersionedProgram(t, nodeproto.ProgramPersonaNode, otherOS, otherArch, old)
	coreCurrent := builtCoreProgram(t, nodeproto.ProgramPersonaNode, otherOS, otherArch, hub)
	ctx := context.Background()

	t.Run("bundled build without sidecar succeeds and skips stale data-dir sidecar", func(t *testing.T) {
		d, dir, bundled := packageDevices(t, hub, "")
		copyLocalNodeBuild(t, stale, filepath.Join(dir, name))
		if err := os.WriteFile(filepath.Join(dir, name+".version"), []byte(old+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wantPath := filepath.Join(bundled, name)
		copyLocalNodeBuild(t, current, wantPath)
		pkg, err := d.nodePackageFor(ctx, otherOS, otherArch, nodeproto.ProgramPersonaNode)
		if err != nil || pkg.path != wantPath || pkg.Version != hub || pkg.Program != nodeproto.ProgramPersonaNode {
			t.Fatalf("bundled persona-node without sidecar: %+v %v", pkg, err)
		}
	})

	t.Run("bundled stale build without sidecar is skipped by carriesVersion", func(t *testing.T) {
		d, _, bundled := packageDevices(t, hub, "")
		copyLocalNodeBuild(t, stale, filepath.Join(bundled, name))
		if pkg, err := d.nodePackageFor(ctx, otherOS, otherArch, nodeproto.ProgramPersonaNode); err == nil {
			t.Fatalf("stale bundled persona-node was selected: %+v", pkg)
		}
	})

	t.Run("bundled build with mismatched sidecar is rejected even if binary carries hub version", func(t *testing.T) {
		d, _, bundled := packageDevices(t, hub, "")
		p := filepath.Join(bundled, name)
		copyLocalNodeBuild(t, current, p)
		if err := os.WriteFile(p+".version", []byte(old+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if pkg, err := d.nodePackageFor(ctx, otherOS, otherArch, nodeproto.ProgramPersonaNode); err == nil {
			t.Fatalf("mismatched bundled sidecar was accepted: %+v", pkg)
		}
	})

	t.Run("bundled build with matching sidecar succeeds", func(t *testing.T) {
		d, _, bundled := packageDevices(t, hub, "")
		p := filepath.Join(bundled, name)
		copyLocalNodeBuild(t, current, p)
		if err := os.WriteFile(p+".version", []byte(hub+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		pkg, err := d.nodePackageFor(ctx, otherOS, otherArch, nodeproto.ProgramPersonaNode)
		if err != nil || pkg.path != p || pkg.Version != hub || pkg.Program != nodeproto.ProgramPersonaNode {
			t.Fatalf("bundled persona-node with sidecar: %+v %v", pkg, err)
		}
	})

	t.Run("mutable node binary dir still requires sidecar", func(t *testing.T) {
		d, dir, _ := packageDevices(t, hub, "")
		copyLocalNodeBuild(t, current, filepath.Join(dir, name))
		if pkg, err := d.nodePackageFor(ctx, otherOS, otherArch, nodeproto.ProgramPersonaNode); err == nil {
			t.Fatalf("unlabelled persona-node in mutable dir was selected: %+v", pkg)
		}
	})

	t.Run("empty hub version rejects unlabelled bundled build", func(t *testing.T) {
		d, _, bundled := packageDevices(t, "", "")
		copyLocalNodeBuild(t, current, filepath.Join(bundled, name))
		if pkg, err := d.nodePackageFor(ctx, otherOS, otherArch, nodeproto.ProgramPersonaNode); err == nil {
			t.Fatalf("empty hub version accepted unlabelled bundled persona-node: %+v", pkg)
		}
	})

	t.Run("bundled build without sidecar enforces edition", func(t *testing.T) {
		d, _, bundled := packageDevices(t, hub, "")
		p := filepath.Join(bundled, name)
		copyLocalNodeBuild(t, coreCurrent, p)
		fullInfo := proto.NodeInfo{OS: otherOS, Arch: otherArch, Program: nodeproto.ProgramPersonaNode}
		if pkg, err := d.nodePackageForInfo(ctx, fullInfo); err == nil {
			t.Fatalf("core bundled persona-node was selected for full node: %+v", pkg)
		}
		coreInfo := fullInfo
		coreInfo.Edition = nodeproto.EditionCore
		pkg, err := d.nodePackageForInfo(ctx, coreInfo)
		if err != nil || pkg.path != p || pkg.Version != hub {
			t.Fatalf("core bundled persona-node for core node: %+v %v", pkg, err)
		}
	})
}

func TestStalePublishedPersonadSidecarAndHubBinaryFallback(t *testing.T) {
	const hub = "0.9.5-202612041000"
	const old = "0.9.1-202611190505"
	const older = "0.9.0-202611010100"
	const newer = "0.9.4-202612020800"

	hostPlat := runtime.GOOS + "-" + runtime.GOARCH
	hostName := update.PackageName(nodeproto.ProgramPersonad, hostPlat)
	hostCurrent := builtVersionedProgram(t, nodeproto.ProgramPersonad, runtime.GOOS, runtime.GOARCH, hub)
	hostStale := builtVersionedProgram(t, nodeproto.ProgramPersonad, runtime.GOOS, runtime.GOARCH, old)
	hostCoreCurrent := builtCoreProgram(t, nodeproto.ProgramPersonad, runtime.GOOS, runtime.GOARCH, hub)
	otherPlat := otherOS + "-" + otherArch
	otherCurrent := builtVersionedProgram(t, nodeproto.ProgramPersonad, otherOS, otherArch, hub)
	otherStale := builtVersionedProgram(t, nodeproto.ProgramPersonad, otherOS, otherArch, old)
	ctx := context.Background()

	writePackageIndex := func(t *testing.T, dir, version string) {
		t.Helper()
		b, err := json.Marshal(update.Manifest{Version: version, Build: 202611190505, Commit: strings.Repeat("a", 40)})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, update.PackageIndex), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("stale published bin/nodes personad is skipped and falls back to same-platform hub binary", func(t *testing.T) {
		d, dir, _ := packageDevices(t, hub, "")
		local := filepath.Join(dir, hostName)
		copyLocalNodeBuild(t, hostStale, local)
		if err := os.WriteFile(local+".version", []byte(old+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		writePackageIndex(t, dir, old)

		// Without hub's own <dataDir>/bin/personad, stale published build must not be selected.
		if pkg, err := d.nodePackageFor(ctx, runtime.GOOS, runtime.GOARCH, nodeproto.ProgramPersonad); err == nil {
			t.Fatalf("stale published bin/nodes personad was selected: %+v", pkg)
		}

		// Place the hub's own <dataDir>/bin/personad carrying hub's version.
		hubBinName := nodeproto.ProgramPersonad
		if runtime.GOOS == "windows" {
			hubBinName += ".exe"
		}
		hubBin := filepath.Join(identity.HomeDir(), "bin", hubBinName)
		if err := os.MkdirAll(filepath.Dir(hubBin), 0o755); err != nil {
			t.Fatal(err)
		}
		copyLocalNodeBuild(t, hostCurrent, hubBin)

		pkg, err := d.nodePackageFor(ctx, runtime.GOOS, runtime.GOARCH, nodeproto.ProgramPersonad)
		if err != nil || pkg.path != hubBin || pkg.Version != hub || pkg.Fallback || pkg.Pinned {
			t.Fatalf("hub binary fallback: %+v %v (want path=%s version=%s fallback=false pinned=false)", pkg, err, hubBin, hub)
		}
	})

	t.Run("same-platform hub binary fallback checks edition and carriesVersion", func(t *testing.T) {
		d, _, _ := packageDevices(t, hub, "")
		hubBinName := nodeproto.ProgramPersonad
		if runtime.GOOS == "windows" {
			hubBinName += ".exe"
		}
		hubBin := filepath.Join(identity.HomeDir(), "bin", hubBinName)
		if err := os.MkdirAll(filepath.Dir(hubBin), 0o755); err != nil {
			t.Fatal(err)
		}

		// Stale hub binary carrying old version is rejected.
		copyLocalNodeBuild(t, hostStale, hubBin)
		if pkg, err := d.nodePackageFor(ctx, runtime.GOOS, runtime.GOARCH, nodeproto.ProgramPersonad); err == nil {
			t.Fatalf("stale hub binary was accepted: %+v", pkg)
		}

		// Core-edition hub binary is rejected for a full node, accepted for a core node.
		copyLocalNodeBuild(t, hostCoreCurrent, hubBin)
		fullInfo := proto.NodeInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, Program: nodeproto.ProgramPersonad}
		if pkg, err := d.nodePackageForInfo(ctx, fullInfo); err == nil {
			t.Fatalf("core hub binary was accepted for full node: %+v", pkg)
		}
		coreInfo := fullInfo
		coreInfo.Edition = nodeproto.EditionCore
		pkg, err := d.nodePackageForInfo(ctx, coreInfo)
		if err != nil || pkg.path != hubBin || pkg.Version != hub || pkg.Fallback || pkg.Pinned {
			t.Fatalf("core hub binary for core node: %+v %v", pkg, err)
		}
	})

	t.Run("stale published cross-platform bin/nodes personad falls through to remote release", func(t *testing.T) {
		site := newFakeRelease(t)
		site.publish(t, hub, overlapping(hub, 202612041000), false, map[string]string{"personad-" + otherPlat: otherCurrent})
		d, dir, _ := packageDevices(t, hub, site.srv.URL)
		local := filepath.Join(dir, "personad-"+otherPlat)
		copyLocalNodeBuild(t, otherStale, local)
		if err := os.WriteFile(local+".version", []byte(old+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		writePackageIndex(t, dir, old)

		pkg, err := d.nodePackageFor(ctx, otherOS, otherArch, nodeproto.ProgramPersonad)
		if err != nil || pkg.path != "" || pkg.Version != hub || pkg.Fallback || pkg.Pinned {
			t.Fatalf("stale published cross-platform build was not skipped: %+v %v", pkg, err)
		}
	})

	t.Run("manual air-gapped version pin is preserved as fallback", func(t *testing.T) {
		d, dir, _ := packageDevices(t, hub, "")
		local := filepath.Join(dir, "personad-"+otherPlat)
		copyLocalNodeBuild(t, otherStale, local)
		if err := os.WriteFile(local+".version", []byte(old+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		// No package-manifest.json matching old: treated as an intentional manual pin, marked Fallback: true and Pinned: true.
		pkg, err := d.nodePackageFor(ctx, otherOS, otherArch, nodeproto.ProgramPersonad)
		if err != nil || pkg.path != local || pkg.Version != old || !pkg.Fallback || !pkg.Pinned {
			t.Fatalf("manual air-gapped pin: %+v %v (want path=%s version=%s fallback=true pinned=true)", pkg, err, local, old)
		}

		// Even if package-manifest.json exists for a different version, a distinct manual .version pin still wins.
		writePackageIndex(t, dir, older)
		pkg, err = d.nodePackageFor(ctx, otherOS, otherArch, nodeproto.ProgramPersonad)
		if err != nil || pkg.path != local || pkg.Version != old || !pkg.Fallback || !pkg.Pinned {
			t.Fatalf("manual pin with distinct manifest: %+v %v", pkg, err)
		}

		// A node running the manually pinned build surfaces NodePinned=true without triggering a Redeploy loop,
		// and MachineResources leaves outdated unknown (nil) instead of claiming the node is up to date.
		m := newMachine(d, MachineConfig{ID: "pinned-box", Name: "pinned-box", Kind: "ssh", SSHHost: "pinned.invalid"})
		d.addEntry(m)
		m.mu.Lock()
		m.online = true
		m.info = proto.NodeInfo{
			OS: otherOS, Arch: otherArch, Version: old, Program: nodeproto.ProgramPersonad,
			Protocol: nodeproto.Version, ProtocolMin: nodeproto.MinManagerVersion, Capabilities: nodeproto.Announced,
		}
		m.mu.Unlock()
		if got, pinned := d.nodeTargetInfo(m.info); got != old || !pinned {
			t.Fatalf("nodeTargetInfo for pinned node = (%q, %v), want (%q, true)", got, pinned, old)
		}
		if s := m.snapshot(); !s.NodePinned || s.NodeMismatch {
			t.Fatalf("pinned node snapshot: node_pinned=%v node_mismatch=%v, want true/false", s.NodePinned, s.NodeMismatch)
		}
		mach, _, outdated := d.MachineResources("pinned-box")
		if mach == nil || !mach.NodePinned || mach.NodeMismatch || outdated != nil {
			t.Fatalf("pinned node MachineResources: machine=%+v outdated=%v, want pinned=true mismatch=false outdated=nil", mach, outdated)
		}
	})

	t.Run("nodeTarget and deploy refuse downgrading newer node to fallback package", func(t *testing.T) {
		d, dir, _ := packageDevices(t, hub, "")
		local := filepath.Join(dir, "personad-"+otherPlat)
		copyLocalNodeBuild(t, otherStale, local)
		if err := os.WriteFile(local+".version", []byte(old+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh", SSHHost: "box.invalid"})
		d.addEntry(m)
		setNode := func(version string) {
			m.mu.Lock()
			m.online = true
			m.info = proto.NodeInfo{
				OS: otherOS, Arch: otherArch, Version: version, Program: nodeproto.ProgramPersonad,
				Protocol: nodeproto.Version, ProtocolMin: nodeproto.MinManagerVersion, Capabilities: nodeproto.Announced,
			}
			m.mu.Unlock()
		}

		// Prime lookup cache once.
		if pkg, err := d.nodePackageFor(ctx, otherOS, otherArch, nodeproto.ProgramPersonad); err != nil || !pkg.Fallback || !pkg.Pinned || pkg.Version != old {
			t.Fatalf("prime lookup: %+v %v", pkg, err)
		}

		// Node already running the hub's own build must not be flagged as mismatched, pinned, or downgraded.
		setNode(hub)
		if got, pinned := d.nodeTargetInfo(m.info); got != hub || pinned {
			t.Fatalf("nodeTargetInfo for hub-matching node = (%q, %v), want (%q, false)", got, pinned, hub)
		}
		if got := d.nodeTarget(m.info); got != hub {
			t.Fatalf("nodeTarget for hub-matching node = %q, want %q", got, hub)
		}
		if s := m.snapshot(); s.NodeMismatch || s.NodePinned || (s.CanDeploy != nil && *s.CanDeploy) {
			t.Fatalf("hub-matching node offered fallback downgrade: mismatch=%v pinned=%v canDeploy=%v reason=%q", s.NodeMismatch, s.NodePinned, s.CanDeploy, s.DeployReason)
		}
		if err := m.startDeploy(); err == nil || !strings.Contains(err.Error(), "downgrade") {
			t.Fatalf("startDeploy allowed fallback downgrade from hub version: %v", err)
		}

		// Node running a strictly newer build than the fallback must not be downgraded or marked pinned either.
		setNode(newer)
		if got, pinned := d.nodeTargetInfo(m.info); got != newer || pinned {
			t.Fatalf("nodeTargetInfo for newer node = (%q, %v), want (%q, false)", got, pinned, newer)
		}
		if got := d.nodeTarget(m.info); got != newer {
			t.Fatalf("nodeTarget for newer node = %q, want %q", got, newer)
		}
		if s := m.snapshot(); s.NodeMismatch || s.NodePinned || (s.CanDeploy != nil && *s.CanDeploy) {
			t.Fatalf("newer node offered fallback downgrade: mismatch=%v pinned=%v canDeploy=%v reason=%q", s.NodeMismatch, s.NodePinned, s.CanDeploy, s.DeployReason)
		}
		if err := m.startDeploy(); err == nil || !strings.Contains(err.Error(), "downgrade") {
			t.Fatalf("startDeploy allowed fallback downgrade from newer build: %v", err)
		}

		// Node running the manually pinned build is marked pinned with no mismatch and unknown outdated status.
		setNode(old)
		if got, pinned := d.nodeTargetInfo(m.info); got != old || !pinned {
			t.Fatalf("nodeTargetInfo for pinned-matching node = (%q, %v), want (%q, true)", got, pinned, old)
		}
		if s := m.snapshot(); s.NodeMismatch || !s.NodePinned {
			t.Fatalf("pinned-matching node: mismatch=%v pinned=%v, want false/true", s.NodeMismatch, s.NodePinned)
		}
		if _, _, outdated := d.MachineResources("box"); outdated != nil {
			t.Fatalf("pinned-matching node outdated = %v, want nil (unknown)", *outdated)
		}

		// Node running an older build than the fallback is still offered the fallback upgrade and marked pinned.
		setNode(older)
		if got, pinned := d.nodeTargetInfo(m.info); got != old || !pinned {
			t.Fatalf("nodeTargetInfo for older node = (%q, %v), want (%q, true)", got, pinned, old)
		}
		if got := d.nodeTarget(m.info); got != old {
			t.Fatalf("nodeTarget for older node = %q, want %q", got, old)
		}
		if s := m.snapshot(); !s.NodeMismatch || !s.NodePinned || s.CanDeploy == nil || !*s.CanDeploy {
			t.Fatalf("older node not offered fallback upgrade: mismatch=%v pinned=%v canDeploy=%v reason=%q", s.NodeMismatch, s.NodePinned, s.CanDeploy, s.DeployReason)
		}
	})
}
