package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/household/internal/datadir"
	"github.com/nwverse/persona-extensions/extensions/household/internal/mcp"
	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/remind"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

// TestMain keeps the locator files, which Init and the MCP server read, out of the real configuration directory.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "household-main-test")
	if err != nil {
		log.Fatal(err)
	}
	store.Locator = func() string { return filepath.Join(dir, "config", "data-dir") }
	datadir.Locator = func() string { return filepath.Join(dir, "config", "data-dir") }
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// manifestDoc is the part of the manifest the tests compare with the program.
type manifestDoc struct {
	Version string `json:"version"`
	Engines struct {
		ExtensionProtocol int    `json:"extension_protocol"`
		Persona           string `json:"persona"`
	} `json:"engines"`
	Contributes struct {
		MCPServers []json.RawMessage `json:"mcp_servers"`
		MCPTools   []struct {
			ID          string          `json:"id"`
			Description string          `json:"description"`
			Access      string          `json:"access"`
			InputSchema json.RawMessage `json:"input_schema"`
		} `json:"mcp_tools"`
	} `json:"contributes"`
}

func parseManifest(t *testing.T) manifestDoc {
	t.Helper()
	var d manifestDoc
	if err := json.Unmarshal(manifest, &d); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	return d
}

func TestConformance(t *testing.T) {
	// exttest gives Init a temporary data directory, so the program runs on its own records.
	exttest.Check(t, manifest, exttest.Serve(t, program()))
}

func TestMCPToolsConformance(t *testing.T) {
	h := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program()))
	// Verify exttest.CheckMCPTools's empty-object probe created no import drafts.
	var listRes wire.MCPToolCallResult
	if err := h.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: "household_import_list",
		Args:         wire.MCPToolArguments(json.RawMessage(`{}`)),
	}, &listRes); err != nil {
		t.Fatalf("household_import_list after CheckMCPTools: %v", err)
	}
	var out struct {
		Drafts []any `json:"drafts"`
	}
	if err := json.Unmarshal([]byte(listRes.Text), &out); err != nil {
		t.Fatalf("parse household_import_list: %v", err)
	}
	if len(out.Drafts) != 0 {
		t.Fatalf("CheckMCPTools empty probe left %d import drafts, want 0", len(out.Drafts))
	}
}

func TestManifest(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
}

func TestManifestMCPToolsMatchesCode(t *testing.T) {
	d := parseManifest(t)
	if d.Version != "0.3.0" {
		t.Fatalf("version = %q, want 0.3.0", d.Version)
	}
	if d.Engines.ExtensionProtocol != 1 || d.Engines.Persona != ">=202612060546" {
		t.Fatalf("engines = %+v, want extension_protocol=1 persona=>=202612060546", d.Engines)
	}
	if len(d.Contributes.MCPServers) != 0 {
		t.Fatalf("contributes.mcp_servers must be removed, got %d entries", len(d.Contributes.MCPServers))
	}
	codeTools := mcp.Tools()
	if len(d.Contributes.MCPTools) != len(codeTools) {
		t.Fatalf("manifest mcp_tools count = %d, want %d", len(d.Contributes.MCPTools), len(codeTools))
	}
	var readCount, writeCount int
	for i, ct := range codeTools {
		mt := d.Contributes.MCPTools[i]
		if mt.ID != ct.Name {
			t.Errorf("tool[%d].id = %q, want %q", i, mt.ID, ct.Name)
		}
		if mt.Description != ct.About {
			t.Errorf("%s: manifest description differs from mcp.Tools()", ct.Name)
		}
		wantAccess := wire.MCPToolAccessWrite
		if ct.Read {
			wantAccess = wire.MCPToolAccessRead
			readCount++
		} else {
			writeCount++
		}
		if mt.Access != wantAccess {
			t.Errorf("%s: access = %q, want %q", ct.Name, mt.Access, wantAccess)
		}
		codeSchemaBytes, err := json.Marshal(ct.Input())
		if err != nil {
			t.Fatalf("%s: marshal code schema: %v", ct.Name, err)
		}
		var wantSchema, gotSchema any
		if err := json.Unmarshal(codeSchemaBytes, &wantSchema); err != nil {
			t.Fatalf("%s: unmarshal code schema: %v", ct.Name, err)
		}
		if err := json.Unmarshal(mt.InputSchema, &gotSchema); err != nil {
			t.Fatalf("%s: unmarshal manifest schema: %v", ct.Name, err)
		}
		if !reflect.DeepEqual(gotSchema, wantSchema) {
			t.Errorf("%s: manifest input_schema differs from mcp.Tools():\ngot:  %s\nwant: %s", ct.Name, mt.InputSchema, codeSchemaBytes)
		}
	}
	if readCount != 6 || writeCount != 9 {
		t.Fatalf("access split = %d read / %d write, want 6 read / 9 write", readCount, writeCount)
	}
}

func TestDispatch(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		handled   bool
		wantErr   bool
		wantUsage bool
	}{
		{name: "no command", args: nil},
		{name: "manifest belongs to ext.Main", args: []string{"manifest"}},
		{name: "unknown command belongs to ext.Main", args: []string{"nope"}},
		{name: "help", args: []string{"help"}, handled: true, wantUsage: true},
		{name: "dash h", args: []string{"-h"}, handled: true, wantUsage: true},
		{name: "long help", args: []string{"--help"}, handled: true, wantUsage: true},
		{name: "mcp error", args: []string{"mcp", "--nope"}, handled: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			handled, err := dispatch(tt.args, strings.NewReader(""), &out)
			if handled != tt.handled {
				t.Fatalf("handled = %v, want %v", handled, tt.handled)
			}
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if tt.wantUsage && out.String() != usage {
				t.Fatalf("output %q, want the usage text", out.String())
			}
		})
	}
}

func TestRunMCP(t *testing.T) {
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	tests := []struct {
		name    string
		args    []string
		env     string
		wantErr bool
	}{
		{name: "flag", args: []string{"--data", t.TempDir()}},
		{name: "environment", env: t.TempDir()},
		{name: "bad flag", args: []string{"--nope"}, wantErr: true},
		{name: "extra argument", args: []string{"--data", t.TempDir(), "extra"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.env != "" {
				t.Setenv("PERSONA_HOUSEHOLD_DATA", tt.env)
			}
			var out bytes.Buffer
			err := runMCP(tt.args, strings.NewReader(ping), &out)
			if tt.wantErr {
				if err == nil {
					t.Fatal("want an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var reply struct {
				ID     int             `json:"id"`
				Result json.RawMessage `json:"result"`
			}
			if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
				t.Fatalf("reply %q: %v", out.String(), err)
			}
			if reply.ID != 1 || reply.Result == nil {
				t.Fatalf("ping reply %q", out.String())
			}
		})
	}
}

// fakeAPI is the hub's API as the reminder sees it: the scopes it is given, and what it was asked to send.
type fakeAPI struct {
	scopes  []string
	mu      sync.Mutex
	notices []remind.Notice
}

func (f *fakeAPI) Can(scope string) bool { return slices.Contains(f.scopes, scope) }

func (f *fakeAPI) Notify(_ context.Context, n remind.Notice) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notices = append(f.notices, n)
	return nil
}

func (f *fakeAPI) CreateTodo(context.Context, remind.Todo) (string, error) { return "todo", nil }
func (f *fakeAPI) DoneTodo(context.Context, string) error                  { return nil }

func (f *fakeAPI) sent() []remind.Notice {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.notices)
}

// fakePlacer records the badges and the redraws it is asked for.
type fakePlacer struct {
	mu          sync.Mutex
	badges      []string // "contribution|text|tone"
	invalidates []string
}

func (p *fakePlacer) Badge(contribution, text, tone string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.badges = append(p.badges, contribution+"|"+text+"|"+tone)
	return nil
}

func (p *fakePlacer) Invalidate(contribution string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.invalidates = append(p.invalidates, contribution)
	return nil
}

func (p *fakePlacer) counts() (badges, invalidates int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.badges), len(p.invalidates)
}

// loaded returns a store in a new directory with the sample records.
func loaded(t *testing.T) *store.Store {
	t.Helper()
	st := store.Open(t.TempDir())
	if err := st.Update(func(b *kernel.Base, at time.Time) error {
		_, err := ops.LoadSamples(b, at, time.UTC)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRefreshBadge(t *testing.T) {
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		samples bool
	}{
		{name: "no records: badge cleared", samples: false},
		{name: "samples: the count of alerts and its tone", samples: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := store.Open(t.TempDir())
			if tt.samples {
				st = loaded(t)
			}
			var h *model.Home
			if err := st.View(func(b *kernel.Base) error {
				sp, _ := b.Space(model.SpaceID)
				h = model.Load(sp, time.UTC)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			sum := rules.Summarize(h, model.DayOf(now, time.UTC))
			pl := &fakePlacer{}
			rem := &remind.Reminder{Hub: &fakeAPI{}, Path: filepath.Join(t.TempDir(), "remind.json"),
				Config: remind.Config{Mode: "off"}}
			if err := refresh(context.Background(), st, pl, rem, time.UTC, now); err != nil {
				t.Fatal(err)
			}
			// The badge is "contribution|text|tone": a cleared badge has empty text and tone.
			want := pageUI + "||"
			if sum.Alerts > 0 {
				want = pageUI + "|" + strconv.Itoa(sum.Alerts) + "|" + sum.Tone
			}
			if len(pl.badges) != 1 || pl.badges[0] != want {
				t.Fatalf("badges %q, want [%q]", pl.badges, want)
			}
			if tt.samples && (sum.Alerts == 0 || sum.Tone == "") {
				t.Fatalf("samples should need attention: alerts %d tone %q", sum.Alerts, sum.Tone)
			}
		})
	}
}

func TestRefreshReminder(t *testing.T) {
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		scopes    []string
		mode      string
		wantNotes int
	}{
		{name: "notify scope and records: one notification", scopes: []string{remind.ScopeNotify}, wantNotes: 1},
		{name: "reminder off: none", scopes: []string{remind.ScopeNotify}, mode: "off"},
		{name: "scope not granted: none", scopes: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := loaded(t)
			api := &fakeAPI{scopes: tt.scopes}
			rem := &remind.Reminder{Hub: api, Path: filepath.Join(t.TempDir(), "remind.json"),
				Config: remind.Config{Mode: tt.mode, At: "00:00"}}
			pl := &fakePlacer{}
			if err := refresh(context.Background(), st, pl, rem, time.UTC, now); err != nil {
				t.Fatal(err)
			}
			got := api.sent()
			if len(got) != tt.wantNotes {
				t.Fatalf("notifications %d, want %d", len(got), tt.wantNotes)
			}
			if tt.wantNotes > 0 && got[0].ID != "household-2026-11-10" {
				t.Fatalf("notification id %q", got[0].ID)
			}
		})
	}
}

func TestRunRedraws(t *testing.T) {
	tests := []struct {
		name           string
		change         bool // another store writes the file
		kick           bool // this process signals a change
		wantInvalidate bool
	}{
		{name: "nothing changes", wantInvalidate: false},
		{name: "another store changes the file", change: true, wantInvalidate: true},
		{name: "this process signals a change", kick: true, wantInvalidate: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			mine := store.Open(dir)
			pl := &fakePlacer{}
			rem := &remind.Reminder{Hub: &fakeAPI{}, Path: filepath.Join(dir, "remind.json"), Config: remind.Config{Mode: "off"}}
			kick := make(chan struct{}, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() {
				run(ctx, mine, pl, rem, time.UTC, kick, time.Millisecond, time.Millisecond, time.Hour)
				close(done)
			}()
			// The first round sets the badge at start.
			waitFor(t, "the first badge", func() bool { b, _ := pl.counts(); return b == 1 })
			if tt.change {
				other := store.Open(dir)
				if err := other.Update(func(b *kernel.Base, at time.Time) error {
					_, err := ops.LoadSamples(b, at, time.UTC)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tt.kick {
				kick <- struct{}{}
			}
			if tt.wantInvalidate {
				waitFor(t, "a redraw of the placements", func() bool { _, i := pl.counts(); return i > 0 })
			} else {
				time.Sleep(20 * time.Millisecond)
				if _, i := pl.counts(); i != 0 {
					t.Fatalf("redraws %d without a change", i)
				}
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("run did not end with its context")
			}
		})
	}
}

// TestRunWaitsBeforeFirstRound checks that the first round does not run until the given delay: the hub must have
// answered the initialize request before any badge is sent.
func TestRunWaitsBeforeFirstRound(t *testing.T) {
	dir := t.TempDir()
	st := loaded(t)
	pl := &fakePlacer{}
	rem := &remind.Reminder{Hub: &fakeAPI{}, Path: filepath.Join(dir, "remind.json"), Config: remind.Config{Mode: "off"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		run(ctx, st, pl, rem, time.UTC, make(chan struct{}), 300*time.Millisecond, time.Millisecond, time.Hour)
		close(done)
	}()
	time.Sleep(100 * time.Millisecond)
	if b, _ := pl.counts(); b != 0 {
		t.Fatalf("%d badges before the first round delay has passed", b)
	}
	waitFor(t, "the first badge", func() bool { b, _ := pl.counts(); return b > 0 })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("run did not end with its context")
	}
}

// waitFor polls cond for a few seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestHubLocation(t *testing.T) {
	tests := []struct {
		name string
		zone string
		want string
	}{
		{name: "empty: this machine", zone: "", want: time.Local.String()},
		{name: "unknown zone: this machine", zone: "Not/AZone", want: time.Local.String()},
		{name: "hub zone", zone: "Asia/Shanghai", want: "Asia/Shanghai"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hubLocation(tt.zone).String(); got != tt.want {
				t.Fatalf("location %q, want %q", got, tt.want)
			}
		})
	}
}

func TestProgramBeforeInit(t *testing.T) {
	var x extension
	if _, err := x.current(); err != errNotInitialized {
		t.Fatalf("current before init: %v", err)
	}
	p := program()
	r := &ext.UIRequest{}
	r.Contribution, r.Size, r.UIVersion = pageUI, wire.SizeFull, 4
	if _, err := p.UI[pageUI].Render(context.Background(), r); err != errNotInitialized {
		t.Fatalf("render before init: %v", err)
	}
	if _, err := p.UI[pageUI].Action(context.Background(), r); err != errNotInitialized {
		t.Fatalf("action before init: %v", err)
	}
	if _, err := p.UI[cardUI].Render(context.Background(), r); err != errNotInitialized {
		t.Fatalf("card before init: %v", err)
	}
	h := p.Namespaces[ext.MCPToolsNamespace]
	if h == nil {
		t.Fatal("mcp_tools namespace is not registered")
	}
	for _, method := range []string{"call", "describe", "do"} {
		_, err := h(context.Background(), method, json.RawMessage(`{"contribution":"household_status"}`))
		var ee *ext.Error
		if !errors.As(err, &ee) || ee.Code != "not_initialized" || ee.Message == "" {
			t.Fatalf("mcp_tools.%s before init = %v, want coded not_initialized", method, err)
		}
	}
}

// countEvents returns how many events with name the host recorded.
func countEvents(events []exttest.Event, name string) int {
	n := 0
	for _, e := range events {
		if e.Name == name {
			n++
		}
	}
	return n
}

// TestHostMCPToolsEndToEndAndUIRefresh drives mcp_tools over the real extension protocol and verifies that writes and
// valid import previews immediately trigger ui.invalidate + badge refresh, while replays do not duplicate writes.
func TestHostMCPToolsEndToEndAndUIRefresh(t *testing.T) {
	h := exttest.Start(t, manifest, exttest.Serve(t, program()))
	waitFor(t, "the first badge", func() bool { _, ok := findBadge(h.Events()); return ok })

	// Read tool: household_status succeeds on empty store.
	var statusRes wire.MCPToolCallResult
	if err := h.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: "household_status",
		Args:         wire.MCPToolArguments(json.RawMessage(`{}`)),
	}, &statusRes); err != nil {
		t.Fatalf("household_status: %v", err)
	}
	if !strings.Contains(statusRes.Text, `"alerts":0`) {
		t.Fatalf("unexpected status text: %s", statusRes.Text)
	}

	// Write tool: describe then do an expired item so badge updates to "1" and ui.invalidate fires.
	saveArgs := wire.MCPToolArguments(json.RawMessage(`{"type":"item","title":"纯牛奶","values":{"qty":1,"unit":"盒","expires":"2020-01-01"}}`))
	var desc wire.MCPToolDescribeResult
	if err := h.Call("mcp_tools.describe", wire.MCPToolCallParams{
		Contribution: "household_save",
		Args:         saveArgs,
	}, &desc); err != nil {
		t.Fatalf("describe household_save: %v", err)
	}
	if !strings.Contains(desc.Summary, "纯牛奶") {
		t.Fatalf("unexpected describe summary: %q", desc.Summary)
	}

	invBefore := countEvents(h.Events(), "ui.invalidate")
	var doRes wire.MCPToolCallResult
	if err := h.Call("mcp_tools.do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         saveArgs,
		RequestID:    "req-save-milk-1",
	}, &doRes); err != nil {
		t.Fatalf("do household_save: %v", err)
	}
	if !strings.Contains(doRes.Text, `"title":"纯牛奶"`) {
		t.Fatalf("unexpected save result: %s", doRes.Text)
	}
	waitFor(t, "ui.invalidate after mcp_tools.do", func() bool {
		return countEvents(h.Events(), "ui.invalidate") > invBefore
	})
	waitFor(t, "badge updated to 1", func() bool {
		b, ok := findBadge(h.Events())
		return ok && b.Text == "1" && b.Tone == "danger"
	})

	// Replay with the same request_id returns identical result and does not create a second item.
	var replayRes wire.MCPToolCallResult
	if err := h.Call("mcp_tools.do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         saveArgs,
		RequestID:    "req-save-milk-1",
	}, &replayRes); err != nil {
		t.Fatalf("replay household_save: %v", err)
	}
	if replayRes.Text != doRes.Text {
		t.Fatalf("replay text = %s, want %s", replayRes.Text, doRes.Text)
	}

	var listRes wire.MCPToolCallResult
	if err := h.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: "household_list",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"item"}`)),
	}, &listRes); err != nil {
		t.Fatalf("household_list: %v", err)
	}
	var listOut struct {
		Records []any `json:"records"`
	}
	if err := json.Unmarshal([]byte(listRes.Text), &listOut); err != nil || len(listOut.Records) != 1 {
		t.Fatalf("expected 1 item after idempotent replay, got %s (err=%v)", listRes.Text, err)
	}

	// Valid household_import_preview creates a draft and immediately wakes ui.invalidate so the page shows it.
	invBeforePreview := countEvents(h.Events(), "ui.invalidate")
	var preRes wire.MCPToolCallResult
	if err := h.Call("mcp_tools.call", wire.MCPToolCallParams{
		Contribution: "household_import_preview",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"source":"text","lines":[{"title":"香蕉","qty":1,"unit":"把"}]}`)),
	}, &preRes); err != nil {
		t.Fatalf("household_import_preview: %v", err)
	}
	if !strings.Contains(preRes.Text, `"draft_id"`) {
		t.Fatalf("unexpected preview text: %s", preRes.Text)
	}
	waitFor(t, "ui.invalidate after household_import_preview", func() bool {
		return countEvents(h.Events(), "ui.invalidate") > invBeforePreview
	})
}

// findBadge returns the last badge the program sent to the hub, if any.
func findBadge(events []exttest.Event) (wire.BadgeEvent, bool) {
	var out wire.BadgeEvent
	found := false
	for _, e := range events {
		if e.Name != "ui.badge" {
			continue
		}
		if err := json.Unmarshal(e.Params, &out); err == nil {
			found = true
		}
	}
	return out, found
}

// TestHostStartDrawsThroughTheProtocol runs the program as the hub does: initialize, the badge, and the page and the
// card rendered, every answer held to the protocol's schemas.
func TestHostStartDrawsThroughTheProtocol(t *testing.T) {
	h := exttest.Start(t, manifest, exttest.Serve(t, program()))
	// The first round sets the badge: an empty home has nothing to show, so the badge is cleared (empty text).
	waitFor(t, "the first badge", func() bool { _, ok := findBadge(h.Events()); return ok })
	b, _ := findBadge(h.Events())
	if b.Contribution != pageUI || b.Text != "" {
		t.Fatalf("badge %+v, want the household page with no text", b)
	}

	for _, c := range []struct{ contribution, size string }{{pageUI, wire.SizeFull}, {cardUI, wire.SizeCompact}} {
		var v wire.View
		if err := h.Call("ui.render", wire.UIParams{Contribution: c.contribution, State: "", Size: c.size,
			Placement: "nav_page", UIVersion: 4}, &v); err != nil {
			t.Fatalf("render %s: %v", c.contribution, err)
		}
	}
}
