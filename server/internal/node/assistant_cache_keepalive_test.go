//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const cacheFixtureBody = `{"model":"example-model","system":[{"type":"text","text":"fixture prompt","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"fixture"}],"max_tokens":100,"stream":true}`

// The isolated fake CLI uses the last --settings env over its launcher's process
// env, as Claude does. It calls a fake provider, then emits that provider message
// id on the root stream. It never invokes a real CLI or reads real configuration.
const cacheWirePython = `import json, os, sys, urllib.request
args=sys.argv[1:]
base=os.environ.get('ANTHROPIC_BASE_URL','')
for i, arg in enumerate(args):
 if arg=='--settings' and i+1<len(args):
  try:
   with open(args[i+1]) as f: base=json.load(f).get('env',{}).get('ANTHROPIC_BASE_URL',base)
  except FileNotFoundError: pass
body=os.environ['CACHE_FIXTURE_BODY'].encode()
req=urllib.request.Request(base.rstrip('/')+'/v1/messages',body,{'Content-Type':'application/json','X-Api-Key':'fixture-key'})
with urllib.request.urlopen(req,timeout=5) as r: raw=r.read().decode()
for line in raw.splitlines():
 if line.startswith('data: '):
  e=json.loads(line[6:])
  if e.get('type')=='message_start':
   print(json.dumps({'type':'stream_event','parent_tool_use_id':('tool_child' if os.environ.get('CACHE_FIXTURE_CHILD') else None),'event':e}),flush=True)
`

func TestAssistantCacheProxyScopeAndLauncherPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		allow, managed, override bool
	}{{"main", true, false, false}, {"lead", true, true, false}, {"background", false, false, false}, {"worker", false, false, false}, {"child", false, false, false}, {"override", true, false, true}, {"inherited-child", true, false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := cliTestBash(t)
			t.Setenv("CACHE_FIXTURE_BODY", cacheFixtureBody)
			if tc.name == "inherited-child" {
				t.Setenv("CACHE_FIXTURE_CHILD", "1")
			}
			writeFile(t, filepath.Join(f.dir, "cache-wire.py"), cacheWirePython)
			script := strings.Replace(fakeCLI, `*'"type":"user"'*)`, `*'"type":"user"'*)`+"\n      python3 \"$CLI_FAKE_DIR/cache-wire.py\" \"$@\"", 1)
			fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+script, 0o700)
			var requests atomic.Int32
			var marked atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/" && slices.Contains(portProbeAgents, r.Header.Get("User-Agent")) {
					// A Persona node on the machine running these tests (they run under its agents) finds this server
					// among an agent's ports and probes it (ports.go). It is not a provider request: counted, it let
					// the wait below pass before the CLI's own request and failed the byte check.
					return
				}
				b, _ := io.ReadAll(r.Body)
				requests.Add(1)
				if r.Header.Get("X-Persona-Request-Kind") == "cache-keepalive" {
					marked.Add(1)
					_, _ = io.WriteString(w, `{"usage":{"cache_read_input_tokens":1234,"cache_creation_input_tokens":0,"output_tokens":1}}`)
					return
				}
				if string(b) != cacheFixtureBody {
					t.Error("normal provider bytes changed")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"model\":\"example-model\",\"usage\":{\"input_tokens\":1,\"cache_creation_input_tokens\":1234}}}\n\n")
			}))
			defer upstream.Close()
			launcher := "gw"
			if tc.managed {
				f.fakeLaunch(t)
				f.n.setManaged([]proto.ManagedLauncher{{Name: launcher, Kind: "api", BaseURL: upstream.URL, Model: "example-model"}})
			} else {
				rc := fmt.Sprintf("gw() { export ANTHROPIC_BASE_URL=%q; command claude \"$@\"; }\n", upstream.URL)
				if tc.override {
					file := filepath.Join(os.Getenv("HOME"), "override.json")
					writeFile(t, file, fmt.Sprintf(`{"env":{"ANTHROPIC_BASE_URL":%q}}`, upstream.URL))
					rc = fmt.Sprintf("gw() { command claude \"$@\" --settings %q; }\n", file)
				}
				writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), rc)
				writeFile(t, filepath.Join(os.Getenv("HOME"), ".bashrc"), rc)
			}
			e := cliExec()
			e.Model = "example-model"
			e.IsMain = tc.name == "main"
			e.FollowsSetting = tc.name == "lead" || tc.name == "background"
			policy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
			if tc.allow {
				e.CacheKeepalive = policy
			}
			p, err := f.n.spawnClaude(newUUID(), t.TempDir(), launcher, false, false, e)
			if err != nil {
				t.Fatal(err)
			}
			defer f.n.stopAssistant(p.id)
			if (p.cacheProxy != nil) != tc.allow {
				t.Fatal("wrong process got a proxy")
			}
			// A send marks the conversation busy before it writes (writeQueuedAgain); the turn's result clears it. Without
			// that, f.idle below could pass before the node read the provider's message_start, and Tick found nothing yet.
			p.mu.Lock()
			p.busy = true
			p.mu.Unlock()
			if err := p.write([]byte(`{"type":"user","message":{"role":"user","content":"fixture"}}`)); err != nil {
				t.Fatal(err)
			}
			cliWait(t, "fake provider request", func() bool { return requests.Load() == 1 })
			f.idle(t, p.id)
			// The result clears busy before it sends the turn's last delta, the clear of its live text: wait for that too,
			// or it can land between the snapshots below and read as the refresh's output.
			cliWait(t, "the turn's live text cleared", func() bool {
				f.fh.mu.Lock()
				defer f.fh.mu.Unlock()
				return len(f.fh.deltas) > 0 && f.fh.deltas[len(f.fh.deltas)-1] == ""
			})
			var barrier any
			if err := f.n.peer.Call(context.Background(), "assistant.lark", map[string]any{}, &barrier); err != nil {
				t.Fatal(err)
			}
			f.fh.mu.Lock()
			deltas, interactions := len(f.fh.deltas), len(f.fh.asked)
			f.fh.mu.Unlock()
			before := f.file("stdin.jsonl")
			if p.cacheProxy != nil {
				p.cacheProxy.Tick(context.Background(), time.Now().Add(55*time.Minute), policy, true)
			}
			want := int32(0)
			if tc.allow && !tc.override && tc.name != "inherited-child" {
				want = 1
			}
			if marked.Load() != want {
				t.Fatalf("refreshes %d want %d", marked.Load(), want)
			}
			if f.file("stdin.jsonl") != before {
				t.Fatal("keepalive wrote a conversation input")
			}
			if err := f.n.peer.Call(context.Background(), "assistant.lark", map[string]any{}, &barrier); err != nil {
				t.Fatal(err)
			}
			f.fh.mu.Lock()
			afterDeltas, afterInteractions := len(f.fh.deltas), len(f.fh.asked)
			newDeltas := slices.Clone(f.fh.deltas[deltas:])
			f.fh.mu.Unlock()
			if afterDeltas != deltas || afterInteractions != interactions {
				t.Fatalf("refresh emitted UI output or interactions: deltas %q, interactions %d -> %d", newDeltas, interactions, afterInteractions)
			}
			if want == 1 {
				// Idle reaping releases the CLI, but its Runner still owns the snapshot.
				p.stop()
				select {
				case <-p.exited:
				case <-time.After(10 * time.Second):
					t.Fatal("hosted CLI did not release")
				}
				select {
				case <-p.runner.done:
					t.Fatal("idle release discarded the warm cache")
				default:
				}
				f.fh.mu.Lock()
				f.fh.model = map[string]any{"launcher": launcher, "model": e.Model, "model_fingerprint": e.Fingerprint, "is_main": e.IsMain, "cache_keepalive": policy}
				f.fh.mu.Unlock()
				f.n.sweepCacheWarm(context.Background(), time.Now().Add(110*time.Minute))
				waitCacheCheck(t, f.n, p.id)
				if marked.Load() != 2 {
					t.Fatal("authorized reaper did not refresh")
				}
				old := p.runner
				next, err := f.n.spawnClaude(p.id, p.cwd, launcher, true, false, e)
				if err != nil {
					t.Fatal(err)
				}
				if next.runner == old {
					t.Fatal("resume reused the released CLI")
				}
				select {
				case <-old.done:
				default:
					t.Fatal("old cache runner was not retired before resume")
				}
				cliWait(t, "cached conversation resumes", func() bool { return strings.Contains(f.file("cli-argv"), "--resume "+p.id) })
				p = next

				f.fh.mu.Lock()
				delete(f.fh.model, "cache_keepalive")
				f.fh.mu.Unlock()
				f.n.sweepCacheWarm(context.Background(), time.Now().Add(165*time.Minute))
				waitCacheCheck(t, f.n, p.id)
				if marked.Load() != 2 {
					t.Fatal("removed role kept refreshing")
				}
			}
			if strings.Contains(f.log.String(), "fixture-key") || strings.Contains(f.log.String(), "fixture prompt") {
				t.Fatal("private log")
			}
		})
	}
}
func TestAssistantCacheProxyExcludesUnsupportedAndSpare(t *testing.T) {
	f := cliTestBash(t)
	c := assistantCompaction{endpoint: "https://api.example.com", endpointKnown: true}
	on := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
	f.n.setManaged([]proto.ManagedLauncher{{Name: "codex-provider", Agent: "codex"}, {Name: "other-provider", Agent: "agy"}})
	for _, launcher := range []string{"codex-provider", "other-provider"} {
		t.Run(launcher, func(t *testing.T) {
			if p := f.n.startCacheWarm("example", launcher, c, modelExecution{CacheKeepalive: on}, false); p != nil {
				p.Close()
				t.Fatal("non-Claude launcher mounted a proxy")
			}
		})
	}
	for _, e := range []modelExecution{{IsMain: true}, {FollowsSetting: true}, {CacheKeepalive: on, Strict: true}} {
		if p := f.n.startCacheWarm("example", "claude", c, e, false); p != nil {
			p.Close()
			t.Fatal("excluded execution mounted proxy")
		}
	}
	if p := f.n.startCacheWarm("example", "claude", c, modelExecution{CacheKeepalive: on}, true); p != nil {
		p.Close()
		t.Fatal("spare/guest mounted proxy")
	}
	if p := f.n.startCacheWarm("example", proto.ExternalLauncherPrefix+strings.Repeat("a", 32), c, modelExecution{CacheKeepalive: on}, false); p != nil {
		p.Close()
		t.Fatal("external runtime mounted proxy")
	}
}

func waitCacheCheck(t *testing.T, n *Node, id string) {
	t.Helper()
	b := n.cacheWarmPool()
	cliWait(t, "cache policy check", func() bool { b.mu.Lock(); defer b.mu.Unlock(); e := b.entries[id]; return e == nil || !e.checking })
}

// A main or lead conversation on a Persona-managed Claude launcher whose gateway is an HTTPS address (#12786): the
// start mounts the proxy in its settings, which win over the provider's own ANTHROPIC_BASE_URL that `personad launch`
// puts in the process environment; the proxy forwards to that HTTPS gateway. A start the manager gave no role (as a
// session.send without one did) runs straight on the gateway.
func TestAssistantCacheProxyMountsForHTTPSManagedLauncher(t *testing.T) {
	const gateway = "https://gateway.example/anthropic"
	for _, tc := range []struct {
		name  string
		allow bool
	}{{"attested", true}, {"no-role", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := cliTestBash(t)
			f.fakeLaunch(t)
			f.n.setManaged([]proto.ManagedLauncher{{Name: "gw", Kind: "api", BaseURL: gateway, Model: "example-model"}})
			e := cliExec()
			e.Model = "example-model"
			e.IsMain = true
			if tc.allow {
				e.CacheKeepalive = &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
			}
			c := f.n.assistantCompactionPolicy("gw", t.TempDir(), "", e)
			if !c.endpointKnown || c.endpoint != gateway {
				t.Fatalf("managed endpoint %q known=%v", c.endpoint, c.endpointKnown)
			}
			id := newUUID()
			p, err := f.n.spawnClaude(id, t.TempDir(), "gw", false, false, e)
			if err != nil {
				t.Fatal(err)
			}
			defer f.n.stopAssistant(p.id)
			if (p.cacheProxy != nil) != tc.allow {
				t.Fatalf("proxy mounted: %v, want %v", p.cacheProxy != nil, tc.allow)
			}
			dir := f.n.dir
			if dir == "" {
				dir = filepath.Join(f.n.home, ".persona")
			}
			b, err := os.ReadFile(filepath.Join(dir, "launcher-settings", "assistant-compact-"+id+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var s struct {
				Env map[string]any `json:"env"`
			}
			if err := json.Unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
			base, _ := s.Env["ANTHROPIC_BASE_URL"].(string)
			if tc.allow {
				if base != p.cacheProxy.BaseURL() || !strings.HasPrefix(base, "http://127.0.0.1:") {
					t.Fatalf("settings base %q, want the proxy", base)
				}
				if s.Env[promptCaching1hEnv] != "1" {
					t.Fatalf("settings %s = %v: Claude Code would declare only a five-minute cache, which Replay refuses", promptCaching1hEnv, s.Env[promptCaching1hEnv])
				}
				b := f.n.cacheWarmPool()
				b.mu.Lock()
				_, pooled := b.entries[id]
				b.mu.Unlock()
				if !pooled {
					t.Fatal("proxy not registered for refreshes")
				}
			} else if strings.HasPrefix(base, "http://127.0.0.1:") {
				t.Fatalf("unattested start points at a proxy: %q", base)
			} else if _, set := s.Env[promptCaching1hEnv]; set {
				t.Fatalf("unattested start asks for one-hour cache writes")
			}
		})
	}
}

func TestAssistantCacheProxyMergesLoopbackNoProxy(t *testing.T) {
	const gateway = "https://gateway.example/anthropic"
	const proxyAddr = "http://proxy.example:3128"
	policy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}

	clearProxyEnv := func(t *testing.T) {
		t.Helper()
		for _, k := range proxyEnvKeys {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
	}

	readCompactEnv := func(t *testing.T, f *cliFixture, id string) map[string]any {
		t.Helper()
		dir := f.n.dir
		if dir == "" {
			dir = filepath.Join(f.n.home, ".persona")
		}
		b, err := os.ReadFile(filepath.Join(dir, "launcher-settings", "assistant-compact-"+id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var s struct {
			Env map[string]any `json:"env"`
		}
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		return s.Env
	}

	t.Run("managed proxy with empty NoProxy does not inherit host wildcard", func(t *testing.T) {
		clearProxyEnv(t)
		f := cliTestBash(t)
		f.fakeLaunch(t)
		t.Setenv("NO_PROXY", "host.example,*")
		t.Setenv("no_proxy", "*")
		writeFile(t, filepath.Join(f.n.home, ".claude", "settings.json"), `{"env":{"NO_PROXY":"*","no_proxy":"*"}}`)
		f.n.setManaged([]proto.ManagedLauncher{{Name: "gw", Kind: "api", BaseURL: gateway, Model: "example-model", Proxy: proxyAddr}})

		e := cliExec()
		e.Model = "example-model"
		e.IsMain = true
		e.ConfigDir = "default"
		e.CacheKeepalive = policy
		id := newUUID()
		p, err := f.n.spawnClaude(id, t.TempDir(), "gw", false, false, e)
		if err != nil {
			t.Fatal(err)
		}
		defer f.n.stopAssistant(p.id)

		env := readCompactEnv(t, f, id)
		if env["NO_PROXY"] != "127.0.0.1,localhost" || env["no_proxy"] != "127.0.0.1,localhost" {
			t.Fatalf("settings NO_PROXY=%q no_proxy=%q, want 127.0.0.1,localhost", env["NO_PROXY"], env["no_proxy"])
		}
		if envValue(p.cmd.Env, "NO_PROXY") != "127.0.0.1,localhost" || envValue(p.cmd.Env, "no_proxy") != "127.0.0.1,localhost" {
			t.Fatalf("process NO_PROXY=%q no_proxy=%q, want 127.0.0.1,localhost", envValue(p.cmd.Env, "NO_PROXY"), envValue(p.cmd.Env, "no_proxy"))
		}
	})

	t.Run("managed proxy with NoProxy merges loopback without dropping entries", func(t *testing.T) {
		clearProxyEnv(t)
		f := cliTestBash(t)
		f.fakeLaunch(t)
		f.n.setManaged([]proto.ManagedLauncher{{Name: "gw", Kind: "api", BaseURL: gateway, Model: "example-model", Proxy: proxyAddr, NoProxy: "gw.example.com"}})

		e := cliExec()
		e.Model = "example-model"
		e.IsMain = true
		e.ConfigDir = "default"
		e.CacheKeepalive = policy
		id := newUUID()
		p, err := f.n.spawnClaude(id, t.TempDir(), "gw", false, false, e)
		if err != nil {
			t.Fatal(err)
		}
		defer f.n.stopAssistant(p.id)

		env := readCompactEnv(t, f, id)
		want := "127.0.0.1,localhost,gw.example.com"
		if env["NO_PROXY"] != want || env["no_proxy"] != want {
			t.Fatalf("settings NO_PROXY=%q no_proxy=%q, want %q", env["NO_PROXY"], env["no_proxy"], want)
		}
	})

	t.Run("managed follow-host proxy preserves launcher NoProxy and host NO_PROXY in both spellings", func(t *testing.T) {
		clearProxyEnv(t)
		f := cliTestBash(t)
		f.fakeLaunch(t)
		t.Setenv("HTTP_PROXY", proxyAddr)
		t.Setenv("NO_PROXY", ".corp.example")
		f.n.setManaged([]proto.ManagedLauncher{{Name: "gw", Kind: "api", BaseURL: gateway, Model: "example-model", NoProxy: "gw.example.com"}})

		e := cliExec()
		e.Model = "example-model"
		e.IsMain = true
		e.ConfigDir = "default"
		e.CacheKeepalive = policy
		id := newUUID()
		p, err := f.n.spawnClaude(id, t.TempDir(), "gw", false, false, e)
		if err != nil {
			t.Fatal(err)
		}
		defer f.n.stopAssistant(p.id)

		env := readCompactEnv(t, f, id)
		want := "127.0.0.1,localhost,gw.example.com,.corp.example"
		if env["NO_PROXY"] != want || env["no_proxy"] != want {
			t.Fatalf("settings NO_PROXY=%q no_proxy=%q, want %q", env["NO_PROXY"], env["no_proxy"], want)
		}
	})

	t.Run("managed without own proxy preserves user settings NO_PROXY without overwriting", func(t *testing.T) {
		clearProxyEnv(t)
		f := cliTestBash(t)
		f.fakeLaunch(t)
		t.Setenv("NO_PROXY", "host.example")
		writeFile(t, filepath.Join(f.n.home, ".claude", "settings.json"), `{"env":{"HTTP_PROXY":"`+proxyAddr+`","NO_PROXY":".internal.example"}}`)
		f.n.setManaged([]proto.ManagedLauncher{{Name: "gw", Kind: "api", BaseURL: gateway, Model: "example-model"}})

		e := cliExec()
		e.Model = "example-model"
		e.IsMain = true
		e.ConfigDir = "default"
		e.CacheKeepalive = policy
		id := newUUID()
		p, err := f.n.spawnClaude(id, t.TempDir(), "gw", false, false, e)
		if err != nil {
			t.Fatal(err)
		}
		defer f.n.stopAssistant(p.id)

		env := readCompactEnv(t, f, id)
		want := "127.0.0.1,localhost,.internal.example"
		if env["NO_PROXY"] != want || env["no_proxy"] != want {
			t.Fatalf("settings NO_PROXY=%q no_proxy=%q, want %q", env["NO_PROXY"], env["no_proxy"], want)
		}
	})

	t.Run("managed wildcard NoProxy stays wildcard", func(t *testing.T) {
		clearProxyEnv(t)
		f := cliTestBash(t)
		f.fakeLaunch(t)
		f.n.setManaged([]proto.ManagedLauncher{{Name: "gw", Kind: "api", BaseURL: gateway, Model: "example-model", NoProxy: "*"}})

		e := cliExec()
		e.Model = "example-model"
		e.IsMain = true
		e.ConfigDir = "default"
		e.CacheKeepalive = policy
		id := newUUID()
		p, err := f.n.spawnClaude(id, t.TempDir(), "gw", false, false, e)
		if err != nil {
			t.Fatal(err)
		}
		defer f.n.stopAssistant(p.id)

		env := readCompactEnv(t, f, id)
		if env["NO_PROXY"] != "*" || env["no_proxy"] != "*" {
			t.Fatalf("settings NO_PROXY=%q no_proxy=%q, want *", env["NO_PROXY"], env["no_proxy"])
		}
	})

	t.Run("unmanaged launcher merges existing settings and shell NO_PROXY per spelling", func(t *testing.T) {
		clearProxyEnv(t)
		f := cliTestBash(t)
		cwd := t.TempDir()
		rc := fmt.Sprintf("export ALL_PROXY=%q\ngw() { export ANTHROPIC_BASE_URL=%q; command claude \"$@\"; }\n", proxyAddr, gateway)
		writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), rc)
		writeFile(t, filepath.Join(os.Getenv("HOME"), ".bashrc"), rc)
		writeFile(t, filepath.Join(f.n.home, ".claude", "settings.json"), `{"env":{"no_proxy":".corp.example,localhost"}}`)
		writeFile(t, filepath.Join(cwd, ".claude", "settings.json"), `{"env":{"NO_PROXY":".proj.example"}}`)

		e := cliExec()
		e.Model = "example-model"
		e.IsMain = true
		e.ConfigDir = "default"
		e.CacheKeepalive = policy
		id := newUUID()
		p, err := f.n.spawnClaude(id, cwd, "gw", false, false, e)
		if err != nil {
			t.Fatal(err)
		}
		defer f.n.stopAssistant(p.id)

		env := readCompactEnv(t, f, id)
		if env["NO_PROXY"] != "127.0.0.1,localhost,.proj.example" {
			t.Fatalf("settings NO_PROXY=%q, want 127.0.0.1,localhost,.proj.example", env["NO_PROXY"])
		}
		if env["no_proxy"] != "127.0.0.1,localhost,.corp.example" {
			t.Fatalf("settings no_proxy=%q, want 127.0.0.1,localhost,.corp.example", env["no_proxy"])
		}
		if envValue(p.cmd.Env, "NO_PROXY") != "127.0.0.1,localhost,.proj.example" || envValue(p.cmd.Env, "no_proxy") != "127.0.0.1,localhost,.corp.example" {
			t.Fatalf("process NO_PROXY=%q no_proxy=%q", envValue(p.cmd.Env, "NO_PROXY"), envValue(p.cmd.Env, "no_proxy"))
		}
	})
}

func TestApplyCacheProxyNoProxyForManagedLaunch(t *testing.T) {
	nodeDir := t.TempDir()
	write := func(t *testing.T, name string, env map[string]any) string {
		t.Helper()
		b, err := json.Marshal(map[string]any{"env": env})
		if err != nil {
			t.Fatal(err)
		}
		p, err := writeSettings(nodeDir, name, b)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("own proxy with empty NO_PROXY adds loopback to process env and ignores shell wildcard", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-own.json", map[string]any{
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:43210/abc",
			"NO_PROXY":           "127.0.0.1,localhost",
			"no_proxy":           "127.0.0.1,localhost",
		})
		argv := []string{"claude", "--settings", settingsPath}
		env := []string{"HTTP_PROXY=http://proxy.example:3128", "NO_PROXY=", "no_proxy="}
		clear := append(slices.Clone(providerEnvClear), proxyEnvClear...)
		gotArgv, gotEnv, err := applyCacheProxyNoProxy(argv, env, clear, nil, nodeDir, func(k string) string { return "*" })
		if err != nil {
			t.Fatal(err)
		}
		if envValue(gotEnv, "NO_PROXY") != "127.0.0.1,localhost" || envValue(gotEnv, "no_proxy") != "127.0.0.1,localhost" {
			t.Fatalf("process env NO_PROXY=%q no_proxy=%q", envValue(gotEnv, "NO_PROXY"), envValue(gotEnv, "no_proxy"))
		}
		if settingsArg(gotArgv) != settingsPath {
			t.Fatalf("settings rewritten unexpectedly: %q", settingsArg(gotArgv))
		}
	})

	t.Run("following proxy preserves shell-only NO_PROXY in process env and settings", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-follow.json", map[string]any{
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:43210/abc",
			"NO_PROXY":           "127.0.0.1,localhost,gw.example.com",
			"no_proxy":           "127.0.0.1,localhost,gw.example.com",
		})
		argv := []string{"claude", "--settings", settingsPath}
		env := []string{"NO_PROXY=gw.example.com,.zshrc.example", "no_proxy=gw.example.com,.zshrc.example"}
		clear := append(slices.Clone(providerEnvClear), "NO_PROXY", "no_proxy")
		gotArgv, gotEnv, err := applyCacheProxyNoProxy(argv, env, clear, map[string]string{}, nodeDir, func(k string) string {
			if k == "NO_PROXY" {
				return ".zshrc.example"
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		want := "127.0.0.1,localhost,gw.example.com,.zshrc.example"
		if envValue(gotEnv, "NO_PROXY") != want || envValue(gotEnv, "no_proxy") != want {
			t.Fatalf("process env NO_PROXY=%q no_proxy=%q, want %q", envValue(gotEnv, "NO_PROXY"), envValue(gotEnv, "no_proxy"), want)
		}
		updated, err := readLauncherSettings(settingsArg(gotArgv), "", "")
		if err != nil {
			t.Fatal(err)
		}
		uenv := updated["env"].(map[string]any)
		if uenv["NO_PROXY"] != want || uenv["no_proxy"] != want {
			t.Fatalf("updated settings NO_PROXY=%q no_proxy=%q, want %q", uenv["NO_PROXY"], uenv["no_proxy"], want)
		}
	})

	t.Run("inherit without own NoProxy does not overwrite user settings with shell wildcard", func(t *testing.T) {
		settingsPath := write(t, "assistant-compact-user.json", map[string]any{
			"ANTHROPIC_BASE_URL": "http://127.0.0.1:43210/abc",
			"NO_PROXY":           "127.0.0.1,localhost,.user.example",
			"no_proxy":           "127.0.0.1,localhost,.user.example",
		})
		argv := []string{"claude", "--settings", settingsPath}
		env := []string{"NO_PROXY=*"}
		gotArgv, _, err := applyCacheProxyNoProxy(argv, env, providerEnvClear, nil, nodeDir, func(string) string { return "*" })
		if err != nil {
			t.Fatal(err)
		}
		if settingsArg(gotArgv) != settingsPath {
			t.Fatalf("user settings NO_PROXY overwritten by shell wildcard: %q", settingsArg(gotArgv))
		}
	})
}

// End-to-end verification of both issue A (loopback proxy bypass in NO_PROXY/no_proxy
// prevents 503 when HTTP_PROXY is set) and issue B (cachewarm.Proxy forwards normal
// requests and background keepalive ticks through the launcher's effective proxy).
const cacheWireProxyPython = `import json, os, sys, urllib.request
args=sys.argv[1:]
for i, arg in enumerate(args):
 if arg=='--settings' and i+1<len(args):
  try:
   with open(args[i+1]) as f:
    for k, v in json.load(f).get('env',{}).items():
     os.environ[k]=str(v)
  except FileNotFoundError: pass
base=os.environ.get('ANTHROPIC_BASE_URL','')
body=os.environ['CACHE_FIXTURE_BODY'].encode()
req=urllib.request.Request(base.rstrip('/')+'/v1/messages',body,{'Content-Type':'application/json','X-Api-Key':'fixture-key'})
with urllib.request.urlopen(req,timeout=5) as r: raw=r.read().decode()
for line in raw.splitlines():
 if line.startswith('data: '):
  e=json.loads(line[6:])
  if e.get('type')=='message_start':
   print(json.dumps({'type':'stream_event','parent_tool_use_id':None,'event':e}),flush=True)
`

func TestAssistantCacheProxyEndToEndLoopbackBypassAndUpstreamProxy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		managed bool
	}{
		{"managed_proxy_empty_noproxy", true},
		{"unmanaged_shell_proxy", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range proxyEnvKeys {
				t.Setenv(k, "")
				_ = os.Unsetenv(k)
			}
			f := cliTestBash(t)
			t.Setenv("CACHE_FIXTURE_BODY", cacheFixtureBody)
			writeFile(t, filepath.Join(f.dir, "cache-wire-proxy.py"), cacheWireProxyPython)
			script := strings.Replace(fakeCLI, `*'"type":"user"'*)`, `*'"type":"user"'*)`+"\n      python3 \"$CLI_FAKE_DIR/cache-wire-proxy.py\" \"$@\"", 1)
			fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+script, 0o700)

			var loopback503 atomic.Int32
			var normalViaProxy atomic.Int32
			var keepaliveViaProxy atomic.Int32
			fakeProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				host := strings.ToLower(r.URL.Hostname())
				if host == "127.0.0.1" || host == "localhost" {
					loopback503.Add(1)
					http.Error(w, "loopback request misrouted to HTTP proxy", http.StatusServiceUnavailable)
					return
				}
				if host != "upstream.example" {
					http.Error(w, "unexpected upstream host", http.StatusBadGateway)
					return
				}
				_, _ = io.ReadAll(r.Body)
				if r.Header.Get("X-Persona-Request-Kind") == "cache-keepalive" {
					keepaliveViaProxy.Add(1)
					_, _ = io.WriteString(w, `{"usage":{"cache_read_input_tokens":2345,"cache_creation_input_tokens":0,"output_tokens":1}}`)
					return
				}
				normalViaProxy.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_proxied\",\"model\":\"example-model\",\"usage\":{\"input_tokens\":1,\"cache_creation_input_tokens\":2345}}}\n\n")
			}))
			defer fakeProxy.Close()

			const upstreamBase = "http://upstream.example/provider"
			launcher := "gw"
			if tc.managed {
				f.fakeLaunch(t)
				f.n.setManaged([]proto.ManagedLauncher{{
					Name: launcher, Kind: "api", BaseURL: upstreamBase, Model: "example-model", Proxy: fakeProxy.URL,
				}})
			} else {
				rc := fmt.Sprintf("gw() { export ANTHROPIC_BASE_URL=%q HTTP_PROXY=%q NO_PROXY=.corp.example; command claude \"$@\"; }\n", upstreamBase, fakeProxy.URL)
				writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), rc)
				writeFile(t, filepath.Join(os.Getenv("HOME"), ".bashrc"), rc)
			}

			policy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
			e := cliExec()
			e.Model = "example-model"
			e.IsMain = true
			e.CacheKeepalive = policy
			p, err := f.n.spawnClaude(newUUID(), t.TempDir(), launcher, false, false, e)
			if err != nil {
				t.Fatal(err)
			}
			defer f.n.stopAssistant(p.id)
			if p.cacheProxy == nil {
				t.Fatal("cache proxy not mounted")
			}

			p.mu.Lock()
			p.busy = true
			p.mu.Unlock()
			if err := p.write([]byte(`{"type":"user","message":{"role":"user","content":"fixture"}}`)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if t.Failed() {
					p.mu.Lock()
					tail := slices.Clone(p.stderrTail)
					p.mu.Unlock()
					t.Logf("cmd=%q exited=%v stderr=%q log=%q argv=%q stdin=%q", p.cmd.Args, !p.alive(), tail, f.log.String(), f.file("cli-argv"), f.file("stdin.jsonl"))
				}
			})
			cliWait(t, "proxied upstream request", func() bool { return normalViaProxy.Load() == 1 })
			f.idle(t, p.id)

			p.cacheProxy.Tick(context.Background(), time.Now().Add(55*time.Minute), policy, true)
			if got := loopback503.Load(); got != 0 {
				t.Fatalf("loopback requests sent to HTTP proxy = %d, want 0", got)
			}
			if got := keepaliveViaProxy.Load(); got != 1 {
				t.Fatalf("keepalive requests through launcher proxy = %d, want 1", got)
			}
		})
	}
}

func TestCacheWarmEffectiveProxyRouting(t *testing.T) {
	clearProxyEnv := func(t *testing.T) {
		t.Helper()
		fakeClaudeHomeBash(t, "exit 0\n")
		for _, k := range proxyEnvKeys {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
	}
	resolveURL := func(t *testing.T, env map[string]string, target string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		u, err := cacheWarmProxyFunc(env)(req)
		if err != nil {
			t.Fatalf("proxy func error for %s: %v", target, err)
		}
		if u == nil {
			return ""
		}
		return u.String()
	}

	t.Run("managed launcher proxy used when node has no global proxy", func(t *testing.T) {
		clearProxyEnv(t)
		home := t.TempDir()
		n := &Node{home: home, dir: filepath.Join(home, ".persona")}
		n.setManaged([]proto.ManagedLauncher{{Name: "m", Kind: "api", BaseURL: "https://gateway.example", Proxy: "http://model-proxy.example:8080"}})
		c := assistantCompaction{endpoint: "https://gateway.example", endpointKnown: true}
		got := n.claudeEffectiveProxyEnv("m", t.TempDir(), "", "", c)
		if u := resolveURL(t, got, "https://gateway.example/v1/messages"); u != "http://model-proxy.example:8080" {
			t.Fatalf("proxy = %q, want http://model-proxy.example:8080", u)
		}
	})

	t.Run("managed launcher NoProxy wildcard bypasses node global proxy", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTPS_PROXY", "http://node-proxy.example:8080")
		t.Setenv("HTTP_PROXY", "http://node-proxy.example:8080")
		home := t.TempDir()
		n := &Node{home: home, dir: filepath.Join(home, ".persona")}
		n.setManaged([]proto.ManagedLauncher{{Name: "m", Kind: "api", BaseURL: "https://gateway.example", NoProxy: "*"}})
		c := assistantCompaction{endpoint: "https://gateway.example", endpointKnown: true}
		got := n.claudeEffectiveProxyEnv("m", t.TempDir(), "", "", c)
		if u := resolveURL(t, got, "https://gateway.example/v1/messages"); u != "" {
			t.Fatalf("proxy = %q, want direct", u)
		}
	})

	t.Run("managed launcher proxy and Env override node global proxy", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv("HTTPS_PROXY", "http://node-proxy.example:8080")
		home := t.TempDir()
		n := &Node{home: home, dir: filepath.Join(home, ".persona")}
		n.setManaged([]proto.ManagedLauncher{
			{Name: "other", Kind: "api", BaseURL: "https://gateway.example", Proxy: "http://other-proxy.example:9090"},
			{Name: "cleared", Kind: "api", BaseURL: "https://gateway.example", Env: "HTTPS_PROXY=\nHTTP_PROXY="},
			{Name: "all", Kind: "api", BaseURL: "https://gateway.example", Env: "HTTPS_PROXY=\nALL_PROXY=socks5://socks-proxy.example:1080"},
		})
		c := assistantCompaction{endpoint: "https://gateway.example", endpointKnown: true}
		if u := resolveURL(t, n.claudeEffectiveProxyEnv("other", t.TempDir(), "", "", c), "https://gateway.example/v1/messages"); u != "http://other-proxy.example:9090" {
			t.Fatalf("other proxy = %q", u)
		}
		if u := resolveURL(t, n.claudeEffectiveProxyEnv("cleared", t.TempDir(), "", "", c), "https://gateway.example/v1/messages"); u != "" {
			t.Fatalf("cleared proxy = %q, want direct", u)
		}
		if u := resolveURL(t, n.claudeEffectiveProxyEnv("all", t.TempDir(), "", "", c), "https://gateway.example/v1/messages"); u != "socks5://socks-proxy.example:1080" {
			t.Fatalf("all proxy = %q", u)
		}
	})

	t.Run("managed launcher strips dead inherited proxies when gateway answers directly", func(t *testing.T) {
		clearProxyEnv(t)
		alive, dead := proxyPorts(t)
		t.Setenv("HTTP_PROXY", dead)
		t.Setenv("HTTPS_PROXY", dead)
		for _, file := range []string{".bashrc", ".zshrc"} {
			writeFile(t, filepath.Join(os.Getenv("HOME"), file), "export http_proxy="+shellQuote(dead)+"\n")
		}
		home := t.TempDir()
		profile := filepath.Join(home, ".claude")
		writeFile(t, filepath.Join(profile, "settings.json"), `{"env":{"https_proxy":"`+dead+`"}}`)
		n := &Node{home: home, dir: filepath.Join(home, ".persona")}
		n.setManaged([]proto.ManagedLauncher{{Name: "m", Kind: "api", BaseURL: alive}})
		c := assistantCompaction{endpoint: alive, endpointKnown: true, profile: profile}
		got := n.claudeEffectiveProxyEnv("m", t.TempDir(), "", profile, c)
		for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
			if got[k] != "" {
				t.Fatalf("dead proxy %s not stripped: %q", k, got[k])
			}
		}
		if u := resolveURL(t, got, "https://gateway.example/v1/messages"); u != "" {
			t.Fatalf("proxy after dead-proxy strip = %q, want direct", u)
		}
	})

	t.Run("managed launcher routes with the shell proxy and bypass", func(t *testing.T) {
		clearProxyEnv(t)
		alive, _ := proxyPorts(t)
		home := os.Getenv("HOME")
		for _, file := range []string{".bashrc", ".zshrc"} {
			writeFile(t, filepath.Join(home, file), "export HTTPS_PROXY="+shellQuote(alive)+" no_proxy=direct.example\n")
		}
		n := &Node{home: home}
		n.setManaged([]proto.ManagedLauncher{{Name: "managed", Kind: "api"}})
		got := n.claudeEffectiveProxyEnv("managed", "", "", "", assistantCompaction{endpoint: "https://direct.example"})
		if u := resolveURL(t, got, "https://direct.example/v1/messages"); u != "" {
			t.Fatalf("shell no_proxy was ignored: %s", u)
		}
		if u := resolveURL(t, got, "https://other.example/v1/messages"); u != alive {
			t.Fatalf("shell HTTPS_PROXY = %q, want %q", u, alive)
		}
	})

	t.Run("unmanaged launcher honors probe Env, settings.json and unset", func(t *testing.T) {
		clearProxyEnv(t)
		home := t.TempDir()
		profile := filepath.Join(home, ".claude")
		writeFile(t, filepath.Join(profile, "settings.json"), `{"env":{"http_proxy":"http://settings-proxy.example:8080"}}`)
		n := &Node{home: home, dir: filepath.Join(home, ".persona")}

		// settings.json wins over p.Env for http_proxy; p.Unset drops shell HTTPS_PROXY.
		p := Probe{
			Agent: "claude",
			Env:   map[string]string{"http_proxy": "http://probe-proxy.example:8080"},
			Shell: map[string]string{"HTTPS_PROXY": "http://shell-proxy.example:8080"},
			Unset: []string{"HTTPS_PROXY"},
		}
		c := assistantCompaction{endpoint: "https://gateway.example", endpointKnown: true, profile: profile, probe: &p}
		got := n.claudeEffectiveProxyEnv("custom", t.TempDir(), "", profile, c)
		if u := resolveURL(t, got, "http://gateway.example/v1/messages"); u != "http://settings-proxy.example:8080" {
			t.Fatalf("settings http_proxy = %q", u)
		}
		if u := resolveURL(t, got, "https://gateway.example/v1/messages"); u != "" {
			t.Fatalf("unset HTTPS_PROXY = %q, want direct", u)
		}
	})
}

func TestCacheWarmBreakerCooldownAndPolicyReset(t *testing.T) {
	logs := &syncBuffer{}
	n := assistantNode(t)
	n.logger = log.New(logs, "", 0)
	const launcher = "gateway"
	const upstream = "https://upstream.example/private-provider-path"
	l := proto.ManagedLauncher{Name: launcher, Kind: "api", BaseURL: upstream}
	n.setManaged([]proto.ManagedLauncher{l})
	route := cacheWarmRoute{launcher, upstream}
	stamp := n.cacheWarmLauncherStamp(launcher)
	b := n.cacheWarmPool()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b.breakerNow = func() time.Time { return now }
	var opened atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if b.tripCacheWarm(route, stamp) {
				opened.Add(1)
			}
		})
	}
	wg.Wait()
	if opened.Load() != 1 || !b.cacheWarmBypassed(route, stamp) {
		t.Fatalf("concurrent trips opened %d cooldowns", opened.Load())
	}
	for _, other := range []cacheWarmRoute{{"other", upstream}, {launcher, "https://other.example"}} {
		if b.cacheWarmBypassed(other, stamp) {
			t.Fatal("cooldown affected another launcher or upstream")
		}
	}
	c := assistantCompaction{endpointKnown: true, endpoint: upstream}
	e := modelExecution{CacheKeepalive: &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}}
	if p, upper, lower := n.startCacheWarmWith(newUUID(), launcher, "", "", "", c, e, false); p != nil || upper != "" || lower != "" {
		t.Fatal("active cooldown did not bypass proxy setup")
	}
	if got := logs.String(); !strings.Contains(got, "launcher=gateway circuit=bypassed") || strings.Contains(got, "upstream.example") || strings.Contains(got, "private-provider-path") {
		t.Fatalf("unexpected bypass log %q", got)
	}
	now = now.Add(cacheWarmCooldown - time.Nanosecond)
	if b.tripCacheWarm(route, stamp) || !b.cacheWarmBypassed(route, stamp) {
		t.Fatal("active cooldown was extended or expired early")
	}
	now = now.Add(time.Nanosecond)
	if b.cacheWarmBypassed(route, stamp) || !b.tripCacheWarm(route, stamp) {
		t.Fatal("cooldown did not expire and allow a new trip")
	}
	l.NoProxy = "upstream.example"
	n.setManaged([]proto.ManagedLauncher{l})
	newStamp := n.cacheWarmLauncherStamp(launcher)
	if b.cacheWarmBypassed(route, newStamp) || !b.tripCacheWarm(route, newStamp) {
		t.Fatal("updated launcher settings inherited a stale cooldown")
	}
	if !b.tripCacheWarm(route, "older launcher revision") || !b.cacheWarmBypassed(route, newStamp) {
		t.Fatal("a late trip from another launcher revision displaced the current cooldown")
	}
	if _, err := nodeCall(t, n, "assistant.cache_clear", map[string]any{"session_id": newUUID()}); err != nil {
		t.Fatal(err)
	}
	if !b.cacheWarmBypassed(route, newStamp) {
		t.Fatal("clearing a single conversation's snapshot reset a shared cooldown")
	}
	for _, enabled := range []bool{false, true} {
		if _, err := nodeCall(t, n, "assistant.cache_clear", map[string]any{"session_id": newUUID(), "cache_keepalive_enabled": enabled}); err != nil {
			t.Fatal(err)
		}
		if b.cacheWarmBypassed(route, newStamp) || b.tripCacheWarm(route, newStamp) != enabled {
			t.Fatalf("stale cooldown after changing cache keepalive to %t", enabled)
		}
	}
	// An older manager still sends enabled:false with its decision.
	e.CacheKeepalive.Enabled = false
	if p := n.startCacheWarm(newUUID(), launcher, c, e, false); p != nil || b.cacheWarmBypassed(route, newStamp) || b.tripCacheWarm(route, newStamp) {
		t.Fatal("disabled cache keepalive mounted a proxy or retained a cooldown")
	}
}

func TestCacheWarmRecyclingRetainsFailureBeforeReplacement(t *testing.T) {
	n := assistantNode(t)
	p := &assistantProc{id: newUUID(), agent: "claude", stdin: &stdinBuf{}, turnError: "502 upstream request failed"}
	n.processes.Register(p.id, "", p)
	defer n.assistantExec().Life().Take(p.id)()
	if !n.recycleTrippedCacheWarm(p) || !p.stopped.Load() {
		t.Fatal("idle CLI was not stopped")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if got := n.exitErrors[p.id].text; got != p.turnError {
		t.Fatalf("failure available to the next send = %q, want %q", got, p.turnError)
	}
}

func TestAssistantCacheWarmTripRecyclesClaude(t *testing.T) {
	for _, stage := range []string{"result", "next send", "idle release", "during compaction"} {
		t.Run(stage, func(t *testing.T) {
			f := cliTestBash(t)
			f.fakeLaunch(t)
			f.fh.setCatalog("launch", nil)
			const launcher = "cache-gateway"
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/private-provider-path/v1/messages" {
					panic(http.ErrAbortHandler)
				}
				http.NotFound(w, r)
			}))
			t.Cleanup(up.Close)
			upstream := up.URL + "/private-provider-path"
			f.n.setManaged([]proto.ManagedLauncher{{Name: launcher, Kind: "api", BaseURL: upstream}})
			e := cliExec()
			e.IsMain = true
			e.CacheKeepalive = &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cwd := t.TempDir()
			id, err := f.n.assistantSend(ctx, "", cwd, launcher, "initial turn", nil, "", "", e)
			if err != nil {
				t.Fatal(err)
			}
			f.idle(t, id)
			first := f.proc(id)
			if first.cacheProxy == nil {
				t.Fatal("eligible conversation did not mount a cache proxy")
			}
			path := filepath.Join(cwd, id+".jsonl")
			writeFile(t, path, `{"type":"user","message":{"role":"user","content":"initial turn"}}`+"\n")
			f.n.setPath(id, path)

			var done chan error
			if stage == "during compaction" {
				done = make(chan error, 1)
				first.mu.Lock()
				first.context = idleCompactPolicy.ContextTokens
				first.mu.Unlock()
				f.n.state.update(id, func(st *sessionState) bool {
					st.IdleCompaction = &idleCompactionState{Policy: idleCompactPolicy, Since: time.Now().Add(-time.Hour), Tokens: idleCompactPolicy.ContextTokens}
					return true
				})
				writeFile(t, filepath.Join(f.dir, "hold"), "")
				input := idleCompactionInput{At: time.Now(), Policy: &idleCompactPolicy, Source: &proto.MessageSource{Kind: proto.SourceFollowup}}
				go func() {
					_, err := f.n.assistantSend(context.WithValue(ctx, idleCompactionInputKey{}, input), id, cwd, launcher, "continue directly", nil, "", "", e)
					done <- err
				}()
				cliWait(t, "idle compaction", func() bool { return strings.Contains(f.file("stdin.jsonl"), `"/compact"`) })
			}
			// Leave the real CLI alive while its forwarder fails twice.
			for i := range 2 {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, first.cacheProxy.BaseURL()+"/v1/messages", strings.NewReader(cacheFixtureBody))
				if err != nil {
					t.Fatal(err)
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusBadGateway {
					t.Fatalf("failure %d: status %d", i+1, resp.StatusCode)
				}
				if i == 0 && first.cacheProxy.Tripped() {
					t.Fatal("one failure tripped the cache proxy")
				}
			}
			// The proxy runs in the conversation's runner, which reports the trip to the node as an event of its own:
			// the node knows it once that event is read, not when the CLI's request is answered.
			cliWait(t, "the node learns the second failure tripped the proxy", first.cacheProxy.Tripped)
			switch stage {
			case "result":
				f.n.readAssistant(first, strings.NewReader("{\"type\":\"result\",\"is_error\":true,\"result\":\"502 upstream request failed\"}\n"))
				select {
				case <-first.exited:
				case <-ctx.Done():
					t.Fatal("the tripped CLI never exited")
				}
				f.n.mu.Lock()
				failure := f.n.exitErrors[id].text
				f.n.mu.Unlock()
				if failure != "502 upstream request failed" {
					t.Fatalf("turn failure at recycle = %q", failure)
				}
			case "next send":
				first.mu.Lock()
				first.busy = true
				first.mu.Unlock()
				if _, err := f.n.assistantSend(ctx, id, cwd, launcher, "wait for the turn", nil, "", "", e); refusalCode(err) != "busy" {
					t.Fatalf("send into a busy, tripped process returned %v", err)
				}
				if !first.alive() || strings.Contains(f.file("stdin.jsonl"), "wait for the turn") {
					t.Fatal("the active turn was interrupted or the new message reached the tripped CLI")
				}
				first.mu.Lock()
				first.busy = false
				first.mu.Unlock()
			case "idle release":
				f.n.compactIdle(first)
				if first.alive() || strings.Contains(f.file("stdin.jsonl"), `"/compact"`) {
					t.Fatal("idle release tried compacting with the tripped proxy")
				}
			}
			if done != nil {
				if err := os.Remove(filepath.Join(f.dir, "hold")); err != nil {
					t.Fatal(err)
				}
				idleCompactStream(f.n, first, `{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":90000}}`, `{"type":"result","subtype":"success"}`)
				idleCompactAwait(t, done)
			} else if _, err := f.n.assistantSend(ctx, id, cwd, launcher, "continue directly", nil, "", "", e); err != nil {
				t.Fatal(err)
			}
			p := f.proc(id)
			if p == nil || p == first || first.alive() || p.cacheProxy != nil || p.startupCatalog() != "launch" {
				t.Fatal("next message did not replace the tripped CLI with a direct one")
			}
			settings, err := readLauncherSettings(filepath.Join(f.n.dir, "launcher-settings", "assistant-compact-"+id+".json"), cwd, f.n.home)
			if err != nil {
				t.Fatal(err)
			}
			env, _ := settings["env"].(map[string]any)
			if env["ANTHROPIC_BASE_URL"] != upstream || env[promptCaching1hEnv] != nil {
				t.Fatal("replacement CLI settings did not use the original upstream with the ordinary cache TTL")
			}
			if logs := f.log.String(); strings.Contains(logs, "private-provider-path") {
				t.Fatalf("the provider's private path reached the log: %q", logs)
			}
		})
	}
}

func TestManagedCacheWarmUsesKeptLoginShellEnv(t *testing.T) {
	fakeClaudeHomeBash(t, "exit 0\n")
	home := os.Getenv("HOME")
	for _, key := range proxyEnvKeys {
		t.Setenv(key, "")
	}
	t.Setenv("HTTPS_PROXY", "http://daemon-proxy.example:8080")
	t.Setenv("NO_PROXY", "daemon-bypass.example")
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	n.setManaged([]proto.ManagedLauncher{
		{Name: "follow", Kind: "api", NoProxy: "provider-bypass.example"},
		{Name: "own", Kind: "api", Proxy: "http://provider-proxy.example:8080", NoProxy: "provider-bypass.example"},
		{Name: "shell", Kind: "api"},
	})
	writeRC := func(lower string) {
		t.Helper()
		script := fmt.Sprintf("printf 'shell startup'\nunset HTTPS_PROXY\nexport NO_PROXY=upper-bypass.example no_proxy=%s\nprintf '.\\n' >> \"$HOME/proxy-shell-runs\"\n", shellQuote(lower))
		for _, name := range []string{".bashrc", ".zshrc"} {
			path := filepath.Join(home, name)
			writeFile(t, path, script)
			settled := time.Now().Add(-time.Minute)
			if err := os.Chtimes(path, settled, settled); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeRC("lower-bypass.example")
	c := assistantCompaction{endpoint: "https://gateway.example", endpointKnown: true}
	for _, tc := range []struct{ launcher, proxy, upper, lower string }{
		{"follow", "", "provider-bypass.example,upper-bypass.example", "provider-bypass.example,lower-bypass.example"},
		{"own", "http://provider-proxy.example:8080", "provider-bypass.example", "provider-bypass.example"},
		{"shell", "", "upper-bypass.example", "lower-bypass.example"},
	} {
		got := n.claudeEffectiveProxyEnv(tc.launcher, "", "", "", c)
		if got["HTTPS_PROXY"] != tc.proxy || got["NO_PROXY"] != tc.upper || got["no_proxy"] != tc.lower {
			t.Fatalf("%s inherited wrong proxy or bypass settings: %v", tc.launcher, got)
		}
	}
	if got, err := os.ReadFile(filepath.Join(home, "proxy-shell-runs")); err != nil || string(got) != ".\n" {
		t.Fatalf("managed launchers did not share one shell probe: %q, %v", got, err)
	}
	writeRC("updated-bypass.example")
	if got := n.claudeEffectiveProxyEnv("shell", "", "", "", c)["no_proxy"]; got != "updated-bypass.example" {
		t.Fatalf("shell bypass after startup-file edit = %q", got)
	}
}
