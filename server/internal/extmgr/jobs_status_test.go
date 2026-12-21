package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestJobsStatus(t *testing.T) {
	ctx := t.Context()
	s, err := jobStatus(ctx, "one", func(_ context.Context, m string, in, out any) error {
		if m != "jobs.status" || in.(w.JobsStatusParams).JobKey != "one" {
			t.Fatal(m, in)
		}
		return json.Unmarshal([]byte(`{"jobs":[{"job_key":"other","progress_at":123},{"job_key":"one","state":"running","done":2,"total":4,"cursor":"two","progress_at":"2026-01-01T00:00:00Z","extra":1}]}`), out)
	}, &w.JobsStatusResult{})
	if err != nil || s.Cursor != "two" || *s.Processed != 2 || *s.Total != 4 || s.ProgressAt == nil {
		t.Fatal(s, err)
	}
	g := jobGate{busy: make(chan struct{}, 1)}
	_, err = g.run(ctx, func(context.Context) (w.JobSnapshot, error) {
		return w.JobSnapshot{}, &rpc.Error{Code: wire.ErrorCodeUnknownMethod}
	})
	if !errors.Is(err, errJobUnsupported) {
		t.Fatal(err)
	}
	s, err = (&Manager{}).ProbeJob(ctx, "off", w.ProbeSpec{})
	if err != nil || s.State != w.StateUnavailable {
		t.Fatal(s, err)
	}
}
func TestJobsStatusIsolation(t *testing.T) {
	g := jobGate{busy: make(chan struct{}, 1)}
	var active atomic.Int32
	var wg sync.WaitGroup
	started := make(chan struct{}, 6)
	release := make(chan struct{})
	for range 6 {
		wg.Go(func() {
			started <- struct{}{}
			_, err := g.run(t.Context(), func(ctx context.Context) (w.JobSnapshot, error) {
				d, ok := ctx.Deadline()
				if !ok || time.Until(d) > 8*time.Second || time.Until(d) < 7*time.Second || active.Add(1) != 1 {
					t.Error("deadline or overlap")
				}
				<-release
				active.Add(-1)
				return w.JobSnapshot{}, nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	for range 6 {
		<-started
	}
	close(release)
	wg.Wait()
	calls := 0
	for range 4 {
		g.run(t.Context(), func(context.Context) (w.JobSnapshot, error) {
			calls++
			return w.JobSnapshot{}, context.DeadlineExceeded
		})
	}
	if calls != 3 || time.Until(g.until) < 599*time.Second {
		t.Fatal(calls, g.until)
	}
}
func TestJobsChanged(t *testing.T) {
	h := &Manager{}
	for _, v := range []string{"", `{}`, `{"job_key":3}`, `{"state":"failed"}`} {
		h.jobProbes.changed("demo", []byte(v))
	}
	for range 1000 {
		h.jobProbes.changed("demo", []byte(`{"job_key":"one","extension_id":"other","state":"failed"}`))
	}
	if len(h.JobHints()) != 1 {
		t.Fatal(len(h.JobHints()))
	}
	if hint := <-h.JobHints(); hint.ExtensionID != "demo" || hint.JobKey != "one" {
		t.Fatal(hint)
	}
}
func TestJobsStatusTool(t *testing.T) {
	var cache statusSchemas
	ctx := connector.WithToolCallScope(t.Context(), true, false)
	tool := offeredTool{ext: &extension.Extension{}}
	tool.item.ID = "sync_status"
	tool.item.InputSchema = []byte(`{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"],"additionalProperties":false}`)
	spec := w.ProbeSpec{JobKey: "one", Tool: "sync_status", Args: []byte(`{"id":1}`)}
	calls := 0
	call := func(ctx context.Context, m string, in, out any) error {
		calls++
		main, guest, ok := connector.ToolCallScopeOf(ctx)
		if !main || guest || !ok || m != extwire.MCPToolsCallMethod || in.(wire.MCPToolCallParams).ReviewTicket != "" {
			t.Fatal("unsafe dispatch")
		}
		out.(*wire.MCPToolCallResult).Text = `{"state":"paused","extra":true}`
		return nil
	}
	for _, access := range []string{"", "write", "mixed", "other"} {
		tool.item.Access = access
		if _, err := cache.statusTool(ctx, tool, spec, call); err == nil {
			t.Fatal(access)
		}
	}
	tool.item.Access = wire.MCPToolAccessRead
	for _, a := range []string{"{}", "null", `{"id":"1"}`, `{"id":1,"extra":true}`, strings.Repeat(" ", 2048) + `{"id":1}`} {
		bad := spec
		bad.Args = []byte(a)
		if _, err := cache.statusTool(ctx, tool, bad, call); err == nil {
			t.Fatal(a)
		}
	}
	s, err := cache.statusTool(ctx, tool, spec, call)
	if err != nil || s.State != w.StatePaused || calls != 1 {
		t.Fatal(s, err, calls)
	}
}

func TestJobsStatusProtocol(t *testing.T) {
	for _, tc := range []struct {
		raw, key string
		want     int
	}{
		{`{"state":"running"}`, "one", 1},
		{`{"job_key":"two","state":"paused"}`, "one", 0},
		{`{"jobs":[{"job_key":"one","state":"running","resume_at":42},{"job_key":"two","state":"completed"},{"job_key":"three","state":"future"}]}`, "", 1},
	} {
		var result w.JobsStatusResult
		s, err := jobStatus(t.Context(), tc.key, func(_ context.Context, _ string, _ any, out any) error {
			*out.(*json.RawMessage) = json.RawMessage(tc.raw)
			return nil
		}, &result)
		if (err == nil) != (tc.want > 0) {
			t.Fatal(s, err)
		}
		if tc.key == "" && (len(result.Jobs) != tc.want || result.Jobs[0].JobKey != "two") {
			t.Fatal(result)
		}
		if tc.key != "" && err == nil && s.JobKey != tc.key {
			t.Fatal(s)
		}
	}
}

func TestJobsStatusLongRunningDeclaration(t *testing.T) {
	var result w.JobsStatusResult
	s, err := jobStatus(t.Context(), "job-a", func(_ context.Context, _ string, _ any, out any) error {
		*out.(*json.RawMessage) = json.RawMessage(`{"job_key":"job-a","state":"running","long_running":true,"processed":10}`)
		return nil
	}, &result)
	if err != nil || !s.LongRunning || s.Processed == nil || *s.Processed != 10 {
		t.Fatalf("long-running declaration did not survive decoding: %+v %v", s, err)
	}
}

func TestJobProvidersCombineHintsAndProbedGates(t *testing.T) {
	var m Manager
	m.jobProbes.changed("alpha", json.RawMessage(`{"job_key":"job-a"}`))
	m.jobProbes.gates.Store("beta", &jobGate{})
	if got := strings.Join(m.JobProviders(), ","); got != "alpha,beta" {
		t.Fatalf("providers = %q", got)
	}
}

func TestJobsStatusBackoffAndCallerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := jobGate{busy: make(chan struct{}, 1)}
		block := func(ctx context.Context) (w.JobSnapshot, error) { <-ctx.Done(); return w.JobSnapshot{}, ctx.Err() }
		for range 3 {
			parent, cancel := context.WithTimeout(t.Context(), time.Second)
			_, err := g.run(parent, block)
			cancel()
			if err == nil || g.timeouts != 0 || !g.until.IsZero() {
				t.Fatal(err, g.timeouts, g.until)
			}
		}
		g.busy <- struct{}{}
		if s, err := g.run(t.Context(), block); err == nil || s.State == w.StateUnavailable || g.timeouts != 0 {
			t.Fatal(s, err)
		}
		<-g.busy
		for range 3 {
			g.run(t.Context(), block)
		}
		until := time.Now().Add(10 * time.Minute)
		healthy := func(context.Context) (w.JobSnapshot, error) { return w.JobSnapshot{State: w.StateRunning}, nil }
		s, err := g.run(t.Context(), healthy)
		var pause jobBackoff
		if !errors.As(err, &pause) || !pause.RetryAfter().Equal(until) || s.State == w.StateUnavailable {
			t.Fatal(s, err, g.until)
		}
		other := jobGate{busy: make(chan struct{}, 1)}
		if _, err := other.run(t.Context(), healthy); err != nil {
			t.Fatal(err)
		}
		<-time.After(10 * time.Minute)
		if s, err := g.run(t.Context(), healthy); err != nil || s.State != w.StateRunning || g.timeouts != 0 {
			t.Fatal(s, err)
		}
	})
}

func TestJobsChangedIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &Manager{}
		for i := range 500 {
			raw, _ := json.Marshal(w.JobsStatusParams{JobKey: strings.Repeat("a", 1+i%100)})
			h.jobProbes.changed("noisy", raw)
		}
		h.jobProbes.changed("quiet", []byte(`{"job_key":"one"}`))
		if len(h.JobHints()) != 2 {
			t.Fatal(len(h.JobHints()))
		}
		<-time.After(4 * time.Second)
		h.jobProbes.changed("noisy", []byte(`{"job_key":"a"}`))
		if len(h.JobHints()) != 2 {
			t.Fatal("cooldown bypassed")
		}
		<-time.After(time.Second)
		h.jobProbes.changed("noisy", []byte(`{"job_key":"a"}`))
		if len(h.JobHints()) != 3 {
			t.Fatal("cooldown did not expire")
		}
		for range 25 {
			<-time.After(5 * time.Second)
			h.jobProbes.changed("noisy", []byte(`{"job_key":"a"}`))
		}
		if len(h.JobHints()) != 17 {
			t.Fatal("one provider exceeded its quota", len(h.JobHints()))
		}
		h.JobHintConsumed((<-h.JobHints()).ExtensionID)
		h.jobProbes.changed("noisy", []byte(`{"job_key":"b"}`))
		if len(h.JobHints()) != 17 {
			t.Fatal("slot not returned")
		}
	})
}

func TestJobsStatusLiveTool(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := connector.WithToolCallScope(t.Context(), true, false)
	spec := w.ProbeSpec{Tool: "mcptest_status", JobKey: "one", Args: []byte(`{"query":"one"}`)}
	manifest := strings.Replace(mcpToolsTestManifest(runtime.GOOS+"-"+runtime.GOARCH), "mcptest_find", spec.Tool, 1)
	manifest = strings.Replace(manifest, `"mcp_tools": [`, `"mcp_tools": [
 {"id":"mcptest_external_status","description":"External reference.","access":"read","input_schema":{"type":"object","$ref":"https://example.invalid/schema.json"}},`, 1)
	for _, access := range []string{"read", "mixed", "write"} {
		log := installMCPManifest(t, h, strings.Replace(manifest, `"access": "read"`, `"access": "`+access+`"`, 1))
		waitLong(t, "status tool available", func() bool { entry, ok := h.offered(ctx, spec.Tool, true); return ok && entry.item.Access == access })
		for _, denied := range []context.Context{t.Context(), connector.WithToolCallScope(ctx, false, false), connector.WithToolCallScope(ctx, true, true)} {
			if _, err := h.ProbeJob(denied, "mcptest", spec); !errors.Is(err, errJobUnsupported) {
				t.Fatal(err)
			}
		}
		s, err := h.ProbeJob(ctx, "mcptest", spec)
		if access == "read" {
			if err != nil || s.Cursor != "42" {
				t.Fatal(s, err)
			}
			external := spec
			external.Tool = "mcptest_external_status"
			if _, err := h.ProbeJob(ctx, "mcptest", external); !errors.Is(err, errJobArgs) || countMCPToolCalls(t, log, external.Tool) != 0 {
				t.Fatal("external reference", err)
			}
			gate, _ := h.jobProbes.gates.Load("mcptest")
			g := gate.(*jobGate)
			g.until = time.Now().Add(time.Minute)
			var pause jobBackoff
			if s, err := h.ProbeJob(ctx, "mcptest", spec); !errors.As(err, &pause) || s.State == w.StateUnavailable {
				t.Fatal(s, err)
			}
			g.until = time.Now().Add(-time.Second)
			if s, err := h.ProbeJob(ctx, "mcptest", spec); err != nil || s.State != w.StateRunning {
				t.Fatal(s, err)
			}
			bad := spec
			bad.Args = []byte("{}")
			if _, err := h.ProbeJob(ctx, "mcptest", bad); !errors.Is(err, errJobArgs) {
				t.Fatal(err)
			}
			if countMCPToolCalls(t, log, spec.Tool) != 2 {
				t.Fatal("bad arguments reached extension")
			}
		} else if !errors.Is(err, errJobUnsupported) {
			t.Fatal(access, s, err)
		}
		if code, out := call(t, h.routes(), "DELETE", "/api/v1/extensions/mcptest/-/", h.cfg.Token, ""); code != 200 {
			t.Fatal(code, out)
		}
		waitLong(t, "extension retired", func() bool { return h.extensions.get("mcptest") == nil && h.extensions.reg.Get("mcptest") == nil })
		if s, err := h.ProbeJob(ctx, "mcptest", spec); err != nil || s.State != w.StateUnavailable {
			t.Fatal(s, err)
		}
	}
}

func TestJobsStatusSchemaAndSize(t *testing.T) {
	var cache statusSchemas
	tool := offeredTool{ext: &extension.Extension{}}
	tool.item.ID = "sync_status"
	tool.item.Access = "read"
	spec := w.ProbeSpec{Tool: "sync_status", JobKey: "one"}
	// A missing file would also fail if the compiler allowed external reads.
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte(`{"type":"object"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	local := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	for _, ref := range []string{local.String(), "https://example.invalid/remote.json"} {
		tool.item.InputSchema = []byte(`{"type":"object","$ref":"` + ref + `"}`)
		if cache.validStatusArgs(tool, []byte("{}")) {
			t.Fatal(ref)
		}
	}
	tool.item.InputSchema = []byte(`{"type":"object"}`)
	if !cache.validStatusArgs(tool, []byte("{}")) {
		t.Fatal("valid object rejected")
	}
	first := cache.tools[spec.Tool].compiled
	if !cache.validStatusArgs(tool, []byte("{}")) || cache.tools[spec.Tool].compiled != first {
		t.Fatal("cache miss")
	}
	tool.ext.Record.UpdatedAt = time.Now()
	if !cache.validStatusArgs(tool, []byte("{}")) || cache.tools[spec.Tool].compiled == first {
		t.Fatal("stale revision")
	}
	_, err := cache.statusTool(t.Context(), tool, spec, func(_ context.Context, _ string, _ any, out any) error {
		out.(*wire.MCPToolCallResult).Text = strings.Repeat(" ", 64<<10) + `{"state":"running"}`
		return nil
	})
	if !errors.Is(err, errJobRead) {
		t.Fatal(err)
	}
}

func TestJobsStatusNoApproval(t *testing.T) {
	for _, file := range []string{"jobs_status.go", "jobs_schema.go"} {
		t.Run(file, func(t *testing.T) { checkNoJobApproval(t, file) })
	}
}

func checkNoJobApproval(t *testing.T, file string) {
	tree, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(tree, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			word := strings.ToLower(id.Name)
			if strings.HasPrefix(word, "ask") || strings.HasPrefix(word, "confirm") || word == "issuereviewticket" || word == "authorize" {
				t.Error(id.Name)
			}
		}
		return true
	})
}

func TestJobProvidersConcurrentFirstHint(t *testing.T) {
	for range 32 {
		var m Manager
		start := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			<-start
			m.jobProbes.changed("alpha", json.RawMessage(`{"job_key":"work"}`))
		}()
		close(start)
		m.JobProviders()
		<-done
		if got := m.JobProviders(); len(got) != 1 || got[0] != "alpha" {
			t.Fatalf("lost first hint: %v", got)
		}
	}
}
