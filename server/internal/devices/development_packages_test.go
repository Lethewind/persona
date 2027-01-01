package devices

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/update/updatetest"
)

func fixtureDevelopment(commit string) devicewire.DevelopmentTarget {
	return devicewire.DevelopmentBuild(commit, "web-dev-"+commit[:12]+"-202611230950", 202611230950)
}

// A manager behind a reverse proxy, bound to this test's TLS key. The test site
// only answers requests carrying the binding and the exact advertised path.
func bindDevelopment(t *testing.T, d *Devices, target devicewire.DevelopmentTarget, serve http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, ok := strings.CutPrefix(r.URL.Path, "/prefix"+target.Packages+"/")
		if !ok || r.Header.Get("Authorization") != "Bearer test-binding" {
			http.Error(w, "wrong binding", http.StatusUnauthorized)
			return
		}
		r.URL.Path = "/" + path
		w.Header().Set(devicewire.DevelopmentCommitHeader, target.Commit)
		serve(w, r)
	}))
	t.Cleanup(srv.Close)
	binding := &bus.Client{Hub: strings.Replace(srv.URL, "https:", "wss:", 1) + "/prefix", HTTPClient: srv.Client(), Token: "test-binding"}
	d.opts.PackageHub = func() *bus.Client { return binding }
	d.mu.Lock()
	d.cfg.HubVersion, d.cfg.AutoUpdateNodes = target.Version, true
	if target.ValidPublished() {
		d.cfg.PublishedTarget = &target
	} else {
		d.cfg.DevelopmentTarget = &target
	}
	d.mu.Unlock()
}

func TestCoreManagerFollowsOnlyCoreReleasePackages(t *testing.T) {
	target := devicewire.PublishedBuild(strings.Repeat("c", 40), "v2.1.0", 202611270123)
	platform := runtime.GOOS + "-" + runtime.GOARCH
	const program = "persona-manager"
	name := update.PackageName(program, platform) + ".gz"
	source := fmt.Sprintf("package main\nimport \"fmt\"\nfunc main(){fmt.Print(%q)}\n",
		fmt.Sprintf("%s\nchannel release, build %d\n", target.Version, target.Build))
	core := updatetest.CoreProgramSource(t, program, "", "", source)
	full := updatetest.ProgramSource(t, program, "", "", source)
	for _, tc := range []struct {
		name            string
		flat, wrongFeed bool
		binary          string
	}{
		{name: "versioned manifest", binary: core},
		{name: "flat feed", binary: core, flat: true},
		{name: "wrong manifest edition", binary: core, wrongFeed: true},
		{name: "wrong artifact edition", binary: full},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(tc.binary)
			if err != nil {
				t.Fatal(err)
			}
			var archive bytes.Buffer
			zip := gzip.NewWriter(&archive)
			if _, err := zip.Write(raw); err != nil {
				t.Fatal(err)
			}
			if err := zip.Close(); err != nil {
				t.Fatal(err)
			}
			decl := json.RawMessage(`{"format":1,"manager_from_generation":1}`)
			edition := nodeproto.EditionCore
			file := update.File{Name: name, Served: edition.Served(name), Size: int64(archive.Len()),
				SHA256: fmt.Sprintf("%x", sha256.Sum256(archive.Bytes())), BinarySHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}
			m := update.Manifest{Version: target.Version, Commit: target.Commit, Build: target.Build, Edition: edition.Marker(), HubPreflight: decl,
				Files: map[string]update.File{platform: {}}, Programs: map[string]map[string]update.File{program: {platform: file}}}
			if tc.wrongFeed {
				m.Edition = ""
			}
			var artifacts, fullRequests atomic.Int32
			prefix := "/" + target.Version + "/"
			serve := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == prefix+update.ReleaseManifestName(edition) && !tc.flat || r.URL.Path == "/"+update.FeedName(edition) && tc.flat:
					_ = json.NewEncoder(w).Encode(m)
				case r.URL.Path == prefix+file.Remote() && !tc.flat || r.URL.Path == "/"+file.Remote() && tc.flat:
					artifacts.Add(1)
					_, _ = w.Write(archive.Bytes())
				default:
					if !strings.Contains(r.URL.Path, "/core-") {
						fullRequests.Add(1)
					}
					http.NotFound(w, r)
				}
			}))
			defer serve.Close()
			d, _, _ := packageDevices(t, target.Version, serve.URL)
			d.opts.Edition = edition
			bindDevelopment(t, d, target, http.NotFound)
			binary, declaration, err := d.ManagerDevelopmentPackage(t.Context(), target)
			if tc.wrongFeed || tc.binary == full {
				if err == nil || !strings.Contains(err.Error(), "edition") || tc.wrongFeed && artifacts.Load() != 0 {
					t.Fatalf("accepted a mismatched edition: got %v, artifacts %d", err, artifacts.Load())
				}
			} else if got, _ := update.EditionOf(binary); err != nil || got != edition || !bytes.Equal(declaration, decl) || artifacts.Load() != 1 {
				t.Fatalf("verified Core Manager package: edition=%s declaration=%s err=%v downloads=%d", got, declaration, err, artifacts.Load())
			}
			if fullRequests.Load() != 0 {
				t.Fatalf("requested %d full release files", fullRequests.Load())
			}
		})
	}
}

func TestDevelopmentHostedRedeployAndWithdrawal(t *testing.T) {
	program := nodeproto.ProgramPersonad
	fixture := builtProgram(t, program, otherOS, otherArch)
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	target := fixtureDevelopment(strings.Repeat("a", 40))
	dir := t.TempDir()
	name := nodeBinaryName(program, otherOS+"-"+otherArch) + ".gz"
	var archive bytes.Buffer
	writer := gzip.NewWriter(&archive)
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	manifest, err := update.BuildManifest(dir, update.Manifest{Version: target.Version, Commit: target.Commit, Build: target.Build})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"verified", "archive hash", "binary hash", "withdrawn before commit"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("PERSONA_HOME", t.TempDir())
			d, machine, node, _ := linkedDeployFixture(t, kindLink)
			machine.info.OS, machine.info.Arch = otherOS, otherArch
			node.expected, node.target = raw, target.Version
			var withdrawn atomic.Bool
			var downloads atomic.Int32
			m := *manifest
			if mode == "binary hash" {
				f := m.Files[otherOS+"-"+otherArch]
				f.BinarySHA256 = strings.Repeat("0", 64)
				m.Files = map[string]update.File{otherOS + "-" + otherArch: f}
			}
			bindDevelopment(t, d, target, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case withdrawn.Load():
					w.WriteHeader(http.StatusGone)
				case r.URL.Path == "/manifest.json":
					_ = json.NewEncoder(w).Encode(m)
				case r.URL.Path == "/"+name:
					downloads.Add(1)
					data := archive.Bytes()
					if mode == "archive hash" {
						data = make([]byte, len(data))
					}
					if mode == "withdrawn before commit" {
						withdrawn.Store(true)
					}
					_, _ = w.Write(data)
				default:
					http.NotFound(w, r)
				}
			})
			t.Setenv("PATH", t.TempDir()) // Path B works without either build tool.
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			err := d.Redeploy(ctx, machine.cfg.ID)
			node.mu.Lock()
			defer node.mu.Unlock()
			snap := machine.snapshot()
			if mode == "verified" {
				if err != nil || node.begin != 1 || node.commits != 1 || node.confirms != 1 || !bytes.Equal(node.data, raw) || snap.DeploySource != sourceHub {
					t.Fatalf("hosted node transaction: %v, begin/commit/confirm %d/%d/%d, source %q", err, node.begin, node.commits, node.confirms, snap.DeploySource)
				}
				pkg, err := d.lookupDevelopment(ctx, d.packageKey(otherOS, otherArch, program))
				if err != nil {
					t.Fatal(err)
				}
				manager, err := d.lookupDevelopment(ctx, packageKey{goos: otherOS, arch: otherArch, program: "persona-manager", own: d.edition(), development: target})
				if err != nil || manager.Program != program || manager.file != pkg.file {
					t.Fatalf("a manager joining a node-only platform did not select the hosted personad: %v", err)
				}
				path, source, err := d.fetchDevelopment(ctx, pkg)
				if err != nil || source != sourceHub || downloads.Load() != 1 {
					t.Fatalf("cache: %q %v", source, err)
				}
				if err := os.WriteFile(path, []byte("damaged cached file"), 0700); err != nil {
					t.Fatal(err)
				}
				if _, _, err := d.fetchDevelopment(ctx, pkg); err != nil || downloads.Load() != 2 {
					t.Fatalf("cache repair: %v", err)
				}
			} else if err == nil || node.commits != 0 || node.confirms != 0 {
				t.Fatalf("unsafe transaction: %v, commit/confirm %d/%d", err, node.commits, node.confirms)
			} else if mode == "withdrawn before commit" && node.aborts != 1 {
				t.Fatal("withdrawn transfer was not aborted")
			} else if mode != "withdrawn before commit" && (snap.DeploySource != "" || node.begin != 0) {
				t.Fatal("unverified download was used")
			}
		})
	}
}

func TestDevelopmentMissingToolsAndAuthority(t *testing.T) {
	target := fixtureDevelopment(strings.Repeat("b", 40))
	for _, status := range []int{http.StatusNotFound, http.StatusGone, http.StatusUnauthorized, http.StatusFound, http.StatusOK} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Setenv("PERSONA_HOME", t.TempDir())
			t.Setenv("PATH", t.TempDir())
			d := newTestDevices(t)
			var redirects atomic.Int32
			other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirects.Add(1) }))
			defer other.Close()
			var current atomic.Bool
			current.Store(true)
			bindDevelopment(t, d, target, func(w http.ResponseWriter, r *http.Request) {
				if !current.Load() {
					w.Header().Del(devicewire.DevelopmentCommitHeader)
				}
				if status == http.StatusFound {
					http.Redirect(w, r, other.URL, status)
					return
				}
				if status == http.StatusOK {
					_ = json.NewEncoder(w).Encode(update.Manifest{Version: target.Version, Build: target.Build, Commit: strings.Repeat("c", 40), Files: map[string]update.File{"linux-amd64": {}}})
					return
				}
				w.WriteHeader(status)
			})
			lookup := func() error { _, err := d.nodePackageFor(t.Context(), otherOS, otherArch, "personad"); return err }
			err := lookup()
			if err == nil || redirects.Load() != 0 {
				t.Fatalf("unexpected lookup %v redirects %d", err, redirects.Load())
			}
			var message *i18n.Message
			missing := errors.As(err, &message) && message.Key == "devices-deploy.development_tools"
			if missing != (status == http.StatusNotFound) {
				t.Fatalf("wrong fallback decision for %d: %v", status, err)
			}
			if missing {
				for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
					got := i18n.DeploymentText(lang, err.Error())
					want := i18n.T(lang, "devices-deploy.development_tools", i18n.Args{"os": otherOS, "arch": otherArch})
					if got != want || !strings.Contains(got, "Git") || !strings.Contains(got, "Go") {
						t.Fatalf("%s: %s", lang, got)
					}
				}
				current.Store(false)
				if err := d.CheckDevelopmentTarget(t.Context(), &target); err == nil {
					t.Fatal("generic proxy 404 authorized a source build")
				}
			}
			d.mu.Lock()
			d.cfg.DevelopmentHold = true
			d.mu.Unlock()
			if d.DevelopmentTarget() != nil || d.CheckDevelopmentTarget(t.Context(), &target) == nil {
				t.Fatal("withheld target accepted")
			}
		})
	}
}

func TestDevelopmentBuildUsesDetachedCommitAndCache(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	repo := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// The test's own global config: GIT_CONFIG_GLOBAL needs Git 2.32, and older Git (Debian 11: 2.30) writes the
	// insteadOf below to $HOME/.gitconfig instead, where it outlives the test and sends every later fetch of the
	// repository to a deleted directory. A HOME of its own holding the same file covers both.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git(repo, "init", "-q")
	git(repo, "config", "user.name", "Fixture")
	git(repo, "config", "user.email", "fixture@example.com")
	git(repo, "config", "--global", "url.file://"+filepath.ToSlash(repo)+".insteadOf", devicewire.DevelopmentRepository)
	write("server/go.mod", "module example.com/fixture\n\ngo 1.22\n")
	write("server/build-tags.txt", "public")
	write("server/internal/runtimepkg/runtime.go", "package runtimepkg\n")
	const fixtureProgram = `package main
import ("fmt"; "os")
var version, channel, build, commit string
func main() {
	if os.Args[1] == "commit" { fmt.Println(commit); return }
	fmt.Printf("%s\nchannel %s, build %s\n",version,channel,build)
}
`
	write("server/cmd/personad/main.go", fixtureProgram)
	write("server/cmd/persona-manager/main.go", fixtureProgram)
	git(repo, "add", ".")
	git(repo, "commit", "-qm", "Pinned fixture")
	target := fixtureDevelopment(git(repo, "rev-parse", "HEAD"))
	write("server/cmd/personad/main.go", "this newer commit must never be built")
	git(repo, "commit", "-qam", "Advance the fixture")
	d := newTestDevices(t)
	bindDevelopment(t, d, target, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	p, err := d.nodePackageFor(t.Context(), runtime.GOOS, runtime.GOARCH, "personad")
	if err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	bin, err := buildDevelopmentPackage(t.Context(), stage, p)
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(stage, "source")
	if git(checkout, "rev-parse", "HEAD") != target.Commit || git(checkout, "rev-parse", "--abbrev-ref", "HEAD") != "HEAD" || git(checkout, "rev-list", "--count", "HEAD") != "1" {
		t.Fatal("source is not exactly the shallow detached commit")
	}
	if err := checkPackageBuild(t.Context(), bin, p); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "commit").Output(); err != nil || strings.TrimSpace(string(out)) != target.Commit {
		t.Fatal("missing embedded commit", err)
	}
	machine := newMachine(d, MachineConfig{ID: "fixture-node"})
	machine.deploying = true
	path, err := machine.fetchDeployment(t.Context(), p)
	if err != nil || machine.snapshot().DeploySource != sourceBuild {
		t.Fatalf("local build deployment: %v", err)
	}
	d.opts.Edition = nodeproto.EditionCore
	manager, _, err := d.ManagerDevelopmentPackage(t.Context(), target)
	if got, _ := update.EditionOf(manager); err != nil || got != nodeproto.EditionCore {
		t.Fatalf("source fallback changed Manager edition: %s, %v", got, err)
	}
	d.opts.Edition = nodeproto.EditionFull
	t.Setenv("PATH", t.TempDir())
	p, err = d.nodePackageFor(t.Context(), runtime.GOOS, runtime.GOARCH, "personad")
	if err != nil {
		t.Fatal(err)
	}
	got, source, err := d.fetchDevelopment(t.Context(), p)
	if err != nil || got != path || source != sourceBuild {
		t.Fatalf("cached fallback: %q %v", source, err)
	}
	// Remove before writing so overwriting the freshly executed binary cannot hit Linux ETXTBSY
	// when concurrent tests fork subprocesses.
	_ = os.Remove(path)
	if err := os.WriteFile(path, []byte("changed after build"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := d.nodePackageFor(t.Context(), runtime.GOOS, runtime.GOARCH, "personad"); err == nil {
		t.Fatal("corrupt cache used without a toolchain")
	}
	d.mu.Lock()
	d.cfg.DevelopmentTarget = nil
	d.cfg.HubVersion = "release"
	d.mu.Unlock()
	if machine.snapshot().DeploySource != "" {
		t.Fatal("previous deployment reported for a different target")
	}
}

func TestDevelopmentManagerWaitsForItsComputers(t *testing.T) {
	d, m, _, _ := linkedDeployFixture(t, kindLink)
	m.sessions = []proto.Session{{Status: proto.StatusWorking}}
	if d.DevelopmentIdle() {
		t.Fatal("manager with a working node considered idle")
	}
	m.sessions = nil
	m.deploying = true
	if d.DevelopmentIdle() {
		t.Fatal("manager with a deployment considered idle")
	}
	m.deploying = false
	if !d.DevelopmentIdle() {
		t.Fatal("idle manager considered busy")
	}
}
