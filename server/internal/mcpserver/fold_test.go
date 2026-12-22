package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// This file covers the protocol-layer folding matrix from #23568:
//  1. Folding=false keeps the legacy tools/list bytes/shape;
//  2. Folding=true advertises the sorted core plus the two meta-tools, stable across reply order;
//  3. A folded-set change stays silent; only an advertised core change sends list_changed;
//  4. Search returns the exact Portable schemas the direct list advertises, with the 24 KiB / 6 KiB bounds;
//  5. persona_tool_call unpacks to the original name with the same op_id chain and original-name rewrites;
//  6. Rejections: unknown name, meta recursion, direct core name, empty name, non-object arguments (-32602);
//  7. The work_tools_search and persona_call aliases route to the new implementation in fold mode;
//  8. wait_updates and progress keepAlive pass through the unpacked call;
//  9. The Main-fixture replay measures the compact-JSON reduction (quantitative gate).
//
// The Agy proxy passthrough/fallback matrix lives in integrations/antigravity/test/mcp-proxy-fold.test.js.

// foldNodeTool is one tool in a fake node mcp.tools reply.
type foldNodeTool = proto.Tool

func foldReplyBody(t *testing.T, revision string, folding bool, tools []foldNodeTool) []byte {
	t.Helper()
	reply := map[string]any{"tools": tools}
	if revision != "" {
		reply["revision"] = revision
	}
	if folding {
		reply["folding"] = true
	}
	b, err := json.Marshal(reply)
	if err != nil {
		t.Fatalf("marshal reply: %v", err)
	}
	return b
}

// foldRecorder is a dialNode replacement that serves one list body for mcp.tools and records every request.
type foldRecorder struct {
	mu       sync.Mutex
	reqs     []map[string]any
	listBody []byte
	callBody []byte
}

func (r *foldRecorder) dial(ctx context.Context, req any) ([]byte, error) {
	m, _ := req.(map[string]any)
	r.mu.Lock()
	r.reqs = append(r.reqs, m)
	kind, _ := m["kind"].(string)
	r.mu.Unlock()
	if kind == "mcp.call" {
		if r.callBody != nil {
			return r.callBody, nil
		}
		return []byte(`{"content":[{"type":"text","text":"node-ok"}]}`), nil
	}
	return r.listBody, nil
}

func (r *foldRecorder) requests() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reqs)
}

func (r *foldRecorder) callRequests() []map[string]any {
	var out []map[string]any
	for _, m := range r.requests() {
		if k, _ := m["kind"].(string); k == "mcp.call" {
			out = append(out, m)
		}
	}
	return out
}

func installFoldRecorder(t *testing.T, listBody, callBody []byte) *foldRecorder {
	t.Helper()
	rec := &foldRecorder{listBody: listBody, callBody: callBody}
	oldDial, oldEvery := dialNode, retryEvery
	t.Cleanup(func() { dialNode = oldDial; retryEvery = oldEvery })
	retryEvery = time.Millisecond
	dialNode = rec.dial
	return rec
}

func foldCallRequest(t *testing.T, name string, args any) request {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		t.Fatal(err)
	}
	return request{JSONRPC: "2.0", ID: json.RawMessage(`7`), Method: "tools/call", Params: params}
}

func foldResultText(t *testing.T, res any) (string, bool) {
	t.Helper()
	m := res.(map[string]any)
	var text strings.Builder
	for _, c := range m["content"].([]map[string]any) {
		text.WriteString(c["text"].(string))
	}
	isError, _ := m["isError"].(bool)
	return text.String(), isError
}

// foldMainLikeTools is a small deterministic Main-shaped catalog: three eager core names and several deferred
// tools across groups, including a WorkGuide-flagged tool that must not bring back the work_tools_search ad.
func foldMainLikeTools() []foldNodeTool {
	schema := json.RawMessage(`{"type":"object","properties":{}}`)
	return []foldNodeTool{
		{Name: "secret_run", Description: "Run a privileged command with a typed secret.", InputSchema: schema, DeferLoading: true},
		{Name: "kb_search", Description: "Search the knowledge base.", InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`)},
		{Name: "mail_send", Description: "Send email with approval.", InputSchema: schema, DeferLoading: true},
		{Name: "todo_list", Description: "List to-dos.", InputSchema: schema},
		{Name: "inbox_move", Description: "Move an Inbox item.", InputSchema: schema, DeferLoading: true, WorkGuideTool: true},
		{Name: "ask_user", Description: "Ask the owner a question.", InputSchema: schema},
		{Name: "phone_contacts_search", Description: "Search the iPhone contacts.", InputSchema: schema, DeferLoading: true},
	}
}

// --- Matrix 1: folding=false is the legacy byte shape. ---

func TestFoldDisabledListKeepsLegacyBytes(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	body := []byte(`{"tools":[` +
		`{"name":"ask_user","description":"Ask the owner a question.","input_schema":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}},` +
		`{"name":"inbox_move","description":"Move an Inbox item.","input_schema":{"type":"object","properties":{}},"defer_loading":true}` +
		`]}`)
	installFoldRecorder(t, body, nil)
	res, rerr := handle(context.Background(), "test", listRequest())
	if rerr != nil {
		t.Fatalf("list: %+v", rerr)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"tools":[{"_meta":{"anthropic/alwaysLoad":true},"description":"Ask the owner a question.",` +
		`"inputSchema":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]},"name":"ask_user"},` +
		`{"description":"Move an Inbox item.","inputSchema":{"type":"object","properties":{}},"name":"inbox_move"}]}`
	if string(raw) != want {
		t.Fatalf("legacy tools/list bytes changed:\n got %s\nwant %s", raw, want)
	}
}

// --- Matrix 2: folded advertisement = sorted core + two meta-tools, order-stable. ---

func TestFoldedEmptyCatalogListsNoTools(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	for _, tc := range []struct{ name, body string }{
		{"folded", `{"revision":"r1","folding":true,"tools":[]}`},
		{"compact", `{"revision":"r1","folding":true,"sota_surface":true,"tools":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFoldRecorder(t, []byte(tc.body), nil)
			var snapshot toolSnapshot
			ctx := context.WithValue(t.Context(), toolsListedKey{}, func(list toolSnapshot) { snapshot = list })
			res, rerr := handle(ctx, "test", listRequest())
			if rerr != nil {
				t.Fatalf("tools/list: %+v", rerr)
			}
			wire, err := json.Marshal(res)
			if err != nil || string(wire) != `{"tools":[]}` {
				t.Fatalf("empty Persona catalog advertised %s (%v)", wire, err)
			}
			if snapshot.Revision != "r1" || snapshot.Fold != nil || snapshot.SOTA != nil {
				t.Fatalf("empty Persona catalog retained folding state: %+v", snapshot)
			}
		})
	}
}

func TestFoldAdvertisesSortedCoreAndMetaToolsStably(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tools := foldMainLikeTools()
	bodyA := foldReplyBody(t, "r1", true, tools)
	reversed := slices.Clone(tools)
	slices.Reverse(reversed)
	bodyB := foldReplyBody(t, "r1", true, reversed)

	run := func(body []byte) []byte {
		t.Helper()
		installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", listRequest())
		if rerr != nil {
			t.Fatalf("list: %+v", rerr)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	rawA := run(bodyA)
	rawB := run(bodyB)
	if !bytesEqual(rawA, rawB) {
		t.Fatalf("folded list must be canonical regardless of reply order:\nA=%s\nB=%s", rawA, rawB)
	}

	var parsed struct {
		Tools []struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"inputSchema"`
			Meta        map[string]any  `json:"_meta"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(rawA, &parsed); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(parsed.Tools))
	byName := map[string]struct {
		InputSchema json.RawMessage
		Meta        map[string]any
	}{}
	for _, tool := range parsed.Tools {
		names = append(names, tool.Name)
		byName[tool.Name] = struct {
			InputSchema json.RawMessage
			Meta        map[string]any
		}{InputSchema: tool.InputSchema, Meta: tool.Meta}
	}
	wantNames := []string{"ask_user", "kb_search", "todo_list", foldSearchTool, foldCallTool}
	if strings.Join(names, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("advertised names = %v, want %v", names, wantNames)
	}
	// Core and meta tools carry the assistant alwaysLoad hint; deferred tools are absent.
	for _, name := range wantNames {
		meta := byName[name].Meta
		always, _ := meta["anthropic/alwaysLoad"].(bool)
		if !always {
			t.Errorf("%s must carry anthropic/alwaysLoad: %+v", name, meta)
		}
	}
	for _, hidden := range []string{"secret_run", "mail_send", "inbox_move", "phone_contacts_search", workSearchName} {
		if _, ok := byName[hidden]; ok {
			t.Errorf("folded/alias tool %s must not be advertised", hidden)
		}
	}
	// The meta schemas come from the prompt files and declare the documented contract.
	var searchSchema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(byName[foldSearchTool].InputSchema, &searchSchema); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"query", "names", "limit"} {
		if _, ok := searchSchema.Properties[key]; !ok {
			t.Errorf("persona_tools_search schema missing %s", key)
		}
	}
	var callSchema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(byName[foldCallTool].InputSchema, &callSchema); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(callSchema.Required, "name") {
		t.Errorf("persona_tool_call schema must require name: %v", callSchema.Required)
	}
	for _, key := range []string{"name", "arguments"} {
		if _, ok := callSchema.Properties[key]; !ok {
			t.Errorf("persona_tool_call schema missing %s", key)
		}
	}
}

func TestPinnedLoadingChangesDiscoveryWithoutChangingMembership(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tools := foldMainLikeTools()
	installFoldRecorder(t, foldReplyBody(t, "r1", true, tools), nil)
	before, err := listToolsOnce(t.Context(), toolSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range tools {
		tools[i].PinnedLoading = tools[i].Name == "kb_search"
	}
	installFoldRecorder(t, foldReplyBody(t, "r2", true, tools), nil)
	after, err := listToolsOnce(t.Context(), before)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range after.Tools {
		meta, _ := tool["_meta"].(map[string]any)
		if (meta[pinnedLoadingMeta] == true) != (tool["name"] == "kb_search") {
			t.Fatalf("incorrect pin marker for %v", tool["name"])
		}
	}
	if before.fingerprint(false) == after.fingerprint(false) || len(before.Tools) != len(after.Tools) {
		t.Fatal("pinning an already direct tool must notify discovery without adding or removing declarations")
	}
}

func bytesEqual(a, b []byte) bool { return string(a) == string(b) }

// The deterministic group classifier must only emit the stable vocabulary advertised in the search prompt, and the
// prompt's group list must name every vocabulary key (so the empty-query index and the meta description agree).
func TestFoldGroupVocabularyAlignedWithPrompt(t *testing.T) {
	if foldGroup("extension_discover") != "settings" {
		t.Fatal("extension discovery must be searchable with settings")
	}
	for _, name := range prompts.ToolNames() {
		if g := foldGroup(name); !slices.Contains(foldGroupVocabulary, g) {
			t.Errorf("foldGroup(%q) = %q outside the advertised vocabulary", name, g)
		}
	}
	desc := prompts.Tool(foldSearchTool).Description
	for _, g := range foldGroupVocabulary {
		if !strings.Contains(desc, g) {
			t.Errorf("persona_tools_search prompt does not list stable group %q", g)
		}
	}
	// Determinism and the default group for unknown/extension names.
	if foldGroup("some_new_extension_tool") != "other" {
		t.Fatalf("unknown tool must group under other, got %q", foldGroup("some_new_extension_tool"))
	}
	if foldGroup("phone_reminders_create") != "phone" || foldGroup("todo_create") != "todo" || foldGroup("a2a_send") != "a2a" {
		t.Fatal("prefix grouping regressed")
	}
	if foldGroup("browser_run") != "browser" || foldGroup("browser_look") != "browser" {
		t.Fatal("browser tools must group under browser")
	}
}

func TestAssistantFoldedGroupHintForBrowser(t *testing.T) {
	browserFold := newFoldState([]toolfold.Entry{toolfold.NewEntry("browser_run", "browser", "run", []byte(`{"type":"object"}`))}, nil)
	computerFold := newFoldState([]toolfold.Entry{toolfold.NewEntry("computer_state", "computer", "state", []byte(`{"type":"object"}`))}, nil)

	t.Setenv("PERSONA_ASSISTANT", "1")
	if got := assistantFoldedGroupHint(browserFold); !strings.Contains(got, `"browser"`) || !strings.Contains(got, "persona_tools_search") {
		t.Fatalf("assistant with folded browser tool = %q, want browser discovery hint", got)
	}
	if got := assistantFoldedGroupHint(computerFold); got != "" {
		t.Fatalf("assistant without folded browser tool = %q, want empty", got)
	}
	t.Setenv("PERSONA_ASSISTANT", "0")
	if got := assistantFoldedGroupHint(browserFold); got != "" {
		t.Fatalf("non-assistant leaked browser hint: %q", got)
	}
}

// --- Matrix 3: fingerprint covers only the advertised list; watch notifies only on core change. ---

func TestFoldFingerprintIgnoresFoldSnapshot(t *testing.T) {
	adv := []map[string]any{{"name": "ask_user", "inputSchema": json.RawMessage(`{"type":"object"}`)}}
	st1 := newFoldState([]toolfold.Entry{toolfold.NewEntry("a", "g", "d1", []byte(`{}`))}, map[string]bool{"ask_user": true})
	st2 := newFoldState([]toolfold.Entry{toolfold.NewEntry("b", "g", "d2", []byte(`{"x":1}`))}, map[string]bool{"ask_user": true})
	s1 := toolSnapshot{Tools: adv, Fold: st1}
	s2 := toolSnapshot{Tools: adv, Fold: st2}
	if s1.fingerprint(false) != s2.fingerprint(false) {
		t.Fatal("a folded-set-only change must not change the advertised fingerprint")
	}
	advCoreChange := slices.Clone(adv)
	advCoreChange = append(advCoreChange, map[string]any{"name": "todo_list", "inputSchema": json.RawMessage(`{"type":"object"}`)})
	s3 := toolSnapshot{Tools: advCoreChange, Fold: st1}
	if s1.fingerprint(false) == s3.fingerprint(false) {
		t.Fatal("an advertised core change must change the fingerprint")
	}
}

func TestWatchToolsFoldChangeSilentUntilCoreChanges(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	core := foldMainLikeTools()
	body0 := foldReplyBody(t, "r0", true, core)
	// r1: same advertised core, one extra deferred tool (fold set changes only).
	foldChanged := slices.Clone(core)
	foldChanged = append(foldChanged, foldNodeTool{Name: "extra_folded_tool", Description: "added folded", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), DeferLoading: true})
	body1 := foldReplyBody(t, "r1", true, foldChanged)
	// r2: notify_user joins the eager core (advertised list changes).
	coreChanged := slices.Clone(core)
	coreChanged = append(coreChanged, foldNodeTool{Name: "notify_user", Description: "Notify", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)})
	body2 := foldReplyBody(t, "r2", true, coreChanged)

	var mu sync.Mutex
	bodies := [][]byte{body0, body1, body2}
	idx := 0
	parked := make(chan struct{})
	var parkedOnce sync.Once
	var notifications atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldDial, oldEvery := dialNode, retryEvery
	t.Cleanup(func() { dialNode = oldDial; retryEvery = oldEvery })
	retryEvery = time.Millisecond
	dialNode = func(c context.Context, req any) ([]byte, error) {
		mu.Lock()
		i := idx
		idx++
		mu.Unlock()
		if i < len(bodies) {
			return bodies[i], nil
		}
		parkedOnce.Do(func() { close(parked) }) // the watcher's next poll is parked with no further list body
		<-c.Done()
		return nil, c.Err()
	}

	snap0, err := listToolsOnce(ctx, toolSnapshot{}) // consumes body0
	if err != nil {
		t.Fatal(err)
	}
	if snap0.Fold == nil {
		t.Fatal("body0 must build a fold snapshot")
	}
	var ad listAdvertisement
	ad.sent(snap0)
	go watchTools(ctx, snap0, func(next toolSnapshot) {
		if ad.changed(next) {
			notifications.Add(1)
		}
	})

	waitFor(t, "the core change to notify exactly once", func() bool { return notifications.Load() == 1 })
	// Wait until the watcher has processed body2 and its following poll is parked on the exhausted script: no
	// further advertised-list comparison can run, so the count cannot grow beyond the single core-change notice.
	select {
	case <-parked:
	case <-time.After(3 * time.Second):
		t.Fatal("the watcher did not reach the parked post-body2 poll")
	}
	if got := notifications.Load(); got != 1 {
		t.Fatalf("list_changed notifications = %d, want exactly 1 (fold-only change must be silent)", got)
	}
	cancel()
}

// --- Matrix 4: search schema fidelity, ranking, limits and byte bounds. ---

func TestFoldSearchSchemasByteEqualAndBounds(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	// Real shipped definitions for the whole folded set (the two synthesized meta-tools are excluded; they are
	// produced by foldMetaTool, not sent by the manager). Every fixture tool is deferred so the search snapshot
	// covers all of them and the direct non-fold list advertises the same definitions.
	allNames := prompts.ToolNames()
	var foldedNames []string
	var tools []foldNodeTool
	for _, n := range allNames {
		if n == foldSearchTool || n == foldCallTool {
			continue
		}
		tool := prompts.Tool(n)
		foldedNames = append(foldedNames, n)
		tools = append(tools, foldNodeTool{Name: n, Description: tool.Description, InputSchema: tool.InputSchema, DeferLoading: true})
	}
	foldBody := foldReplyBody(t, "r", true, tools)
	legacyBody := foldReplyBody(t, "r", false, tools)

	// Direct (non-fold) list schemas keyed by name.
	installFoldRecorder(t, legacyBody, nil)
	legacyRes, rerr := handle(context.Background(), "test", listRequest())
	if rerr != nil {
		t.Fatal(rerr)
	}
	legacySchema := map[string]json.RawMessage{}
	for _, tool := range legacyRes.(map[string]any)["tools"].([]map[string]any) {
		legacySchema[tool["name"].(string)] = tool["inputSchema"].(json.RawMessage)
	}

	// Fold search via the meta tool, batching exact names in groups of 8 (the library caps names fetch at 10).
	installFoldRecorder(t, foldBody, nil)
	searchSchema := map[string]json.RawMessage{}
	for start := 0; start < len(foldedNames); start += 8 {
		batch := foldedNames[start:min(start+8, len(foldedNames))]
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool,
			map[string]any{"names": batch, "limit": 10}))
		if rerr != nil {
			t.Fatalf("search batch %d: %+v", start, rerr)
		}
		text, isError := foldResultText(t, res)
		if isError {
			t.Fatalf("search error: %s", text)
		}
		var reply struct {
			Tools []struct {
				Name        string          `json:"name"`
				InputSchema json.RawMessage `json:"inputSchema"`
			} `json:"tools"`
			More int `json:"more"`
		}
		if err := json.Unmarshal([]byte(text), &reply); err != nil {
			t.Fatalf("search reply not JSON: %v\n%s", err, text)
		}
		for _, tool := range reply.Tools {
			want, ok := legacySchema[tool.Name]
			if !ok {
				t.Errorf("search returned %s which the direct list lacks", tool.Name)
				continue
			}
			if !bytesEqual(tool.InputSchema, want) {
				t.Errorf("%s: search schema %s != direct Portable schema %s", tool.Name, tool.InputSchema, want)
			}
			searchSchema[tool.Name] = tool.InputSchema
		}
	}
	if len(searchSchema) != len(foldedNames) {
		t.Fatalf("schema fidelity covered %d/%d folded tools", len(searchSchema), len(foldedNames))
	}

	// Empty query returns the bounded group index.
	res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool, map[string]any{}))
	if rerr != nil {
		t.Fatal(rerr)
	}
	indexText, isError := foldResultText(t, res)
	if isError {
		t.Fatalf("group index error: %s", indexText)
	}
	if len(indexText) > toolfold.GroupIndexMaxBytes {
		t.Fatalf("group index %d bytes > %d", len(indexText), toolfold.GroupIndexMaxBytes)
	}
	var index map[string][]string
	if err := json.Unmarshal([]byte(indexText), &index); err != nil {
		t.Fatalf("group index not a map: %v", err)
	}
	if _, ok := index["phone"]; !ok {
		t.Errorf("group index missing phone group: %s", indexText[:min(300, len(indexText))])
	}
}

func TestFoldSearchRankingLimitsAndByteCap(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	// Twelve small tools all matching the query; deterministic tie-break is name ascending.
	var tools []foldNodeTool
	for i := 0; i < 12; i++ {
		name := "zeta_tool_" + string(rune('a'+i))
		tools = append(tools, foldNodeTool{Name: name, Description: "zeta capability", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), DeferLoading: true})
	}
	body := foldReplyBody(t, "r", true, tools)
	installFoldRecorder(t, body, nil)

	searchNames := func(args map[string]any) []string {
		t.Helper()
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool, args))
		if rerr != nil {
			t.Fatalf("search: %+v", rerr)
		}
		text, isError := foldResultText(t, res)
		if isError {
			t.Fatalf("search isError: %s", text)
		}
		var reply struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal([]byte(text), &reply); err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(reply.Tools))
		for _, tool := range reply.Tools {
			out = append(out, tool.Name)
		}
		return out
	}
	if got := searchNames(map[string]any{"query": "zeta"}); len(got) != toolfold.DefaultSearchLimit {
		t.Fatalf("default limit = %d names %v, want %d", len(got), got, toolfold.DefaultSearchLimit)
	} else if got[0] != "zeta_tool_a" {
		t.Fatalf("tie-break order = %v, want zeta_tool_a first", got)
	}
	if got := searchNames(map[string]any{"query": "zeta", "limit": 10}); len(got) != 10 {
		t.Fatalf("limit 10 returned %d", len(got))
	}
	if got := searchNames(map[string]any{"query": "zeta", "limit": 99}); len(got) != toolfold.MaxSearchLimit {
		t.Fatalf("limit 99 must clamp to %d, got %d", toolfold.MaxSearchLimit, len(got))
	}

	// Byte cap: large schemas force truncation; the rendered text stays within 24 KiB.
	bigSchema := json.RawMessage(`{"type":"object","properties":{"blob":{"type":"string","description":"` +
		strings.Repeat("x", 2800) + `"}}}`)
	var big []foldNodeTool
	for i := 0; i < 12; i++ {
		big = append(big, foldNodeTool{Name: "big_zeta_" + string(rune('a'+i)), Description: "big zeta tool", InputSchema: bigSchema, DeferLoading: true})
	}
	bigBody := foldReplyBody(t, "r", true, big)
	installFoldRecorder(t, bigBody, nil)
	res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool, map[string]any{"query": "big zeta", "limit": 10}))
	if rerr != nil {
		t.Fatal(rerr)
	}
	text, isError := foldResultText(t, res)
	if isError {
		t.Fatalf("big search error: %s", text)
	}
	if len(text) > toolfold.SearchResultMaxBytes {
		t.Fatalf("search result %d bytes exceeds %d", len(text), toolfold.SearchResultMaxBytes)
	}

	// Empty-query index cap with many groups/names.
	var many []foldNodeTool
	for g := 0; g < 60; g++ {
		for i := 0; i < 12; i++ {
			many = append(many, foldNodeTool{
				Name:        "group" + string(rune('a'+g%26)) + string(rune('a'+i)) + "_tool_" + strings.Repeat("n", 6),
				Description: "indexed", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), DeferLoading: true,
			})
		}
	}
	manyBody := foldReplyBody(t, "r", true, many)
	installFoldRecorder(t, manyBody, nil)
	res, rerr = handle(context.Background(), "test", foldCallRequest(t, foldSearchTool, map[string]any{}))
	if rerr != nil {
		t.Fatal(rerr)
	}
	indexText, _ := foldResultText(t, res)
	if len(indexText) > toolfold.GroupIndexMaxBytes {
		t.Fatalf("large group index %d bytes exceeds %d", len(indexText), toolfold.GroupIndexMaxBytes)
	}
}

// --- Matrix 5: call unpacks to the original name through the same chain. ---

func TestFoldCallRewritesNameOpIDAndVia(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tools := foldMainLikeTools() // todo_list and ask_user are core; todo_create is not in this fixture -> add it deferred
	tools = append(tools, foldNodeTool{Name: "todo_create", Description: "Create a to-do.", InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`), DeferLoading: true})
	body := foldReplyBody(t, "r", true, tools)
	rec := installFoldRecorder(t, body, nil)

	res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
		map[string]any{"name": "todo_create", "arguments": map[string]any{"title": "x"}}))
	if rerr != nil {
		t.Fatalf("fold call: %+v", rerr)
	}
	text, isError := foldResultText(t, res)
	if isError || !strings.Contains(text, "node-ok") {
		t.Fatalf("fold call result = %q isError=%v", text, isError)
	}
	calls := rec.callRequests()
	if len(calls) != 1 {
		t.Fatalf("mcp.call requests = %d, want 1", len(calls))
	}
	call := calls[0]
	if call["name"] != "todo_create" {
		t.Fatalf("outgoing call name = %v, want original todo_create", call["name"])
	}
	argsRaw, ok := call["args"].(json.RawMessage)
	if !ok {
		// The map may carry the RawMessage as []byte through the dial boundary.
		if b, err := json.Marshal(call["args"]); err == nil {
			argsRaw = b
		} else {
			t.Fatalf("args type %T", call["args"])
		}
	}
	var args map[string]any
	if err := json.Unmarshal(argsRaw, &args); err != nil || args["title"] != "x" {
		t.Fatalf("outgoing args = %s (err %v)", argsRaw, err)
	}
	opID, _ := call["op_id"].(string)
	if !regexpUUID(opID) {
		t.Fatalf("op_id %q is not a UUID", opID)
	}
	if call["via"] != "fold" {
		t.Fatalf("via marker = %v, want fold", call["via"])
	}
	if call["kind"] != "mcp.call" {
		t.Fatalf("kind = %v", call["kind"])
	}
}

func regexpUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	hex := strings.ReplaceAll(s, "-", "")
	if len(hex) != 32 {
		return false
	}
	for _, r := range hex {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

// The original-name rewrite hooks must fire after unpacking: file_transfer relative paths become absolute.
func TestFoldCallFileTransferRewriteByOriginalName(t *testing.T) {
	tools := []foldNodeTool{
		{Name: "ask_user", Description: "Ask.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
		{Name: fileTransferTool, Description: "Transfer files.", InputSchema: json.RawMessage(`{"type":"object","properties":{"direction":{"type":"string"},"path":{"type":"string"}}}`), DeferLoading: true},
	}
	body := foldReplyBody(t, "r", true, tools)
	rec := installFoldRecorder(t, body, nil)
	res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
		map[string]any{"name": fileTransferTool, "arguments": map[string]any{"direction": "send", "path": "rel-dir/file.txt"}}))
	if rerr != nil {
		t.Fatalf("fold file_transfer call: %+v", rerr)
	}
	if _, isError := foldResultText(t, res); isError {
		t.Fatal("unexpected isError")
	}
	calls := rec.callRequests()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	argsRaw, _ := json.Marshal(calls[0]["args"])
	var args map[string]string
	if err := json.Unmarshal(argsRaw, &args); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(wd, "rel-dir", "file.txt")
	if args["path"] != want {
		t.Fatalf("file_transfer path = %q, want absolute %q (rewrite must trigger on the unpacked original name)", args["path"], want)
	}
}

// phone_clipboard_set's file→text rewrite must also trigger under the unpacked original name.
func TestFoldCallClipboardFileRewriteByOriginalName(t *testing.T) {
	home, _ := clipboardHome(t)
	secretPath := writeFile(t, filepath.Join(home, "fold-secret.txt"), []byte(testSecret+"\n"))
	tools := []foldNodeTool{
		{Name: "ask_user", Description: "Ask.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
		{Name: clipboardSetTool, Description: "Set phone clipboard.", InputSchema: json.RawMessage(`{"type":"object","properties":{"file":{"type":"string"},"text":{"type":"string"}}}`), DeferLoading: true},
	}
	body := foldReplyBody(t, "r", true, tools)
	rec := installFoldRecorder(t, body, []byte(`{"content":[{"type":"text","text":"clipboard-ok"}]}`))
	res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
		map[string]any{"name": clipboardSetTool, "arguments": map[string]any{"file": secretPath}}))
	if rerr != nil {
		t.Fatalf("fold clipboard call: %+v", rerr)
	}
	if _, isError := foldResultText(t, res); isError {
		t.Fatal("clipboard file rewrite should succeed")
	}
	calls := rec.callRequests()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	argsRaw, _ := json.Marshal(calls[0]["args"])
	var args map[string]any
	if err := json.Unmarshal(argsRaw, &args); err != nil {
		t.Fatal(err)
	}
	if _, hasFile := args["file"]; hasFile {
		t.Fatalf("file argument must be rewritten to text before the node call: %s", argsRaw)
	}
	if text, _ := args["text"].(string); !strings.Contains(text, testSecret) {
		t.Fatalf("rewritten args must carry the file text, got %s", argsRaw)
	}
}

// --- Matrix 6: validation and rejection. ---

func TestFoldCallRejections(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tools := foldMainLikeTools() // ask_user/kb_search/todo_list are core; the rest folded
	tools = append(tools, foldNodeTool{Name: "todo_create", Description: "Create.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), DeferLoading: true})
	body := foldReplyBody(t, "r", true, tools)

	t.Run("empty inner name is -32602 with recovery template", func(t *testing.T) {
		rec := installFoldRecorder(t, body, nil)
		_, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
			map[string]any{"name": "  ", "arguments": map[string]any{}}))
		if rerr == nil || rerr.Code != -32602 {
			t.Fatalf("rerr = %+v, want -32602", rerr)
		}
		if !strings.Contains(rerr.Message, `{"name": "<tool_name>", "arguments": {...}}`) || !strings.Contains(rerr.Message, "persona_tools_search") {
			t.Fatalf("empty-name error must include recovery template and search hint, got: %q", rerr.Message)
		}
		if len(rec.callRequests()) != 0 {
			t.Fatal("invalid params must not reach the node")
		}
	})
	t.Run("missing name with smuggled top-level keys reports unexpected keys", func(t *testing.T) {
		rec := installFoldRecorder(t, body, nil)
		_, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
			map[string]any{"todo_id": "t1", "verdict": "accepted"}))
		if rerr == nil || rerr.Code != -32602 {
			t.Fatalf("rerr = %+v, want -32602", rerr)
		}
		for _, want := range []string{`["todo_id","verdict"]`, `{"name": "<tool_name>", "arguments": {...}}`, "persona_tools_search"} {
			if !strings.Contains(rerr.Message, want) {
				t.Fatalf("missing %q in error: %q", want, rerr.Message)
			}
		}
		if len(rec.callRequests()) != 0 {
			t.Fatal("invalid params must not reach the node")
		}
	})
	t.Run("valid name with smuggled top-level keys is rejected instead of dropping args", func(t *testing.T) {
		rec := installFoldRecorder(t, body, nil)
		_, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
			map[string]any{"name": "todo_create", "title": "leaked-top-level"}))
		if rerr == nil || rerr.Code != -32602 {
			t.Fatalf("rerr = %+v, want -32602", rerr)
		}
		for _, want := range []string{`["title"]`, `nest tool parameters inside "arguments"`, `{"name": "todo_create", "arguments": {...}}`} {
			if !strings.Contains(rerr.Message, want) {
				t.Fatalf("missing %q in error: %q", want, rerr.Message)
			}
		}
		if len(rec.callRequests()) != 0 {
			t.Fatal("wrongly nested envelope must not reach the node")
		}
	})
	t.Run("non-object inner arguments is -32602", func(t *testing.T) {
		for _, bad := range []any{"nope", []string{"x"}, 3, true} {
			rec := installFoldRecorder(t, body, nil)
			_, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
				map[string]any{"name": "todo_create", "arguments": bad}))
			if rerr == nil || rerr.Code != -32602 {
				t.Fatalf("arguments %v: rerr = %+v, want -32602", bad, rerr)
			}
			if len(rec.callRequests()) != 0 {
				t.Fatalf("arguments %v must not reach the node", bad)
			}
		}
	})
	t.Run("malformed envelope is -32602", func(t *testing.T) {
		rec := installFoldRecorder(t, body, nil)
		req := foldCallRequest(t, foldCallTool, map[string]any{"name": 123})
		_, rerr := handle(context.Background(), "test", req)
		if rerr == nil || rerr.Code != -32602 {
			t.Fatalf("rerr = %+v, want -32602", rerr)
		}
		if len(rec.callRequests()) != 0 {
			t.Fatal("malformed envelope must not reach the node")
		}
	})
	t.Run("unknown folded name is isError", func(t *testing.T) {
		rec := installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
			map[string]any{"name": "does_not_exist_xyz", "arguments": map[string]any{}}))
		if rerr != nil {
			t.Fatal(rerr)
		}
		text, isError := foldResultText(t, res)
		if !isError || !strings.Contains(text, "Unknown folded tool") {
			t.Fatalf("want isError unknown-tool guidance, got isError=%v text=%q", isError, text)
		}
		if len(rec.callRequests()) != 0 {
			t.Fatal("unknown name must not reach the node")
		}
	})
	t.Run("page outside the permitted set is refused before the node", func(t *testing.T) {
		rec := installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
			map[string]any{"name": "page", "arguments": map[string]any{"action": "get", "id": "pg_0000000000000001"}}))
		if rerr != nil {
			t.Fatal(rerr)
		}
		text, isError := foldResultText(t, res)
		if !isError || !strings.Contains(text, "Unknown folded tool page") {
			t.Fatalf("missing page must be an Unknown folded tool error, got isError=%v text=%q", isError, text)
		}
		if len(rec.callRequests()) != 0 {
			t.Fatal("page outside the permitted set must not reach the node")
		}
	})
	t.Run("meta recursion is rejected", func(t *testing.T) {
		for _, inner := range []string{foldSearchTool, foldCallTool, workSearchName, legacyAgyCallName} {
			rec := installFoldRecorder(t, body, nil)
			res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
				map[string]any{"name": inner, "arguments": map[string]any{}}))
			if rerr != nil {
				t.Fatal(rerr)
			}
			text, isError := foldResultText(t, res)
			if !isError || !strings.Contains(text, "meta-tool") {
				t.Fatalf("inner %s: want recursion isError, got %q", inner, text)
			}
			if len(rec.callRequests()) != 0 {
				t.Fatalf("recursive meta call %s must not reach the node", inner)
			}
		}
	})
	t.Run("direct core name is rejected with guidance", func(t *testing.T) {
		rec := installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool,
			map[string]any{"name": "ask_user", "arguments": map[string]any{}}))
		if rerr != nil {
			t.Fatal(rerr)
		}
		text, isError := foldResultText(t, res)
		if !isError || !strings.Contains(text, "call ask_user directly") {
			t.Fatalf("want core-direct guidance, got isError=%v text=%q", isError, text)
		}
		if len(rec.callRequests()) != 0 {
			t.Fatal("core name via meta must not reach the node")
		}
	})
}

// --- Matrix 7: input aliases route to the new implementation in fold mode. ---

func TestFoldAliasesWorkSearchAndAgyCall(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tools := foldMainLikeTools()
	tools = append(tools, foldNodeTool{Name: "todo_create", Description: "Create a to-do.", InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`), DeferLoading: true})
	body := foldReplyBody(t, "r", true, tools)

	t.Run("work_tools_search routes to schema search", func(t *testing.T) {
		installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, workSearchName, map[string]any{"query": "todo"}))
		if rerr != nil {
			t.Fatal(rerr)
		}
		text, isError := foldResultText(t, res)
		if isError {
			t.Fatalf("alias search error: %s", text)
		}
		var reply struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal([]byte(text), &reply); err != nil {
			t.Fatalf("alias must return the new JSON search contract: %v\n%s", err, text)
		}
		names := []string{}
		for _, tool := range reply.Tools {
			names = append(names, tool.Name)
		}
		if !slices.Contains(names, "todo_create") {
			t.Fatalf("work_tools_search alias results %v must include folded todo_create", names)
		}
	})

	t.Run("persona_call routes to unpacked dispatch", func(t *testing.T) {
		rec := installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, legacyAgyCallName,
			map[string]any{"name": "todo_create", "arguments": map[string]any{"title": "via-agy-alias"}}))
		if rerr != nil {
			t.Fatal(rerr)
		}
		if _, isError := foldResultText(t, res); isError {
			t.Fatal("persona_call alias should succeed")
		}
		calls := rec.callRequests()
		if len(calls) != 1 || calls[0]["name"] != "todo_create" || calls[0]["via"] != "fold" {
			t.Fatalf("alias call not unpacked correctly: %+v", calls)
		}
	})

	t.Run("persona_call without a name returns the grouped index", func(t *testing.T) {
		rec := installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, legacyAgyCallName, map[string]any{}))
		if rerr != nil {
			t.Fatal(rerr)
		}
		text, isError := foldResultText(t, res)
		if isError || !strings.Contains(text, "todo_create") || len(text) > toolfold.GroupIndexMaxBytes {
			t.Fatalf("want bounded folded catalog, got %d bytes: %s", len(text), text)
		}
		if len(rec.callRequests()) != 0 {
			t.Fatal("catalog lookup forwarded a tool call")
		}
	})

	t.Run("persona_call with query and no name forwards to compact search", func(t *testing.T) {
		rec := installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, legacyAgyCallName, map[string]any{"query": "todo_create"}))
		if rerr != nil {
			t.Fatal(rerr)
		}
		text, isError := foldResultText(t, res)
		if isError {
			t.Fatalf("persona_call query error: %s", text)
		}
		var reply struct {
			Compact bool `json:"compact"`
			Tools   []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal([]byte(text), &reply); err != nil {
			t.Fatalf("invalid search reply: %v (%s)", err, text)
		}
		if !reply.Compact || len(reply.Tools) == 0 || reply.Tools[0].Name != "todo_create" {
			t.Fatalf("expected compact todo_create hit, got %+v", reply)
		}
		if len(rec.callRequests()) != 0 {
			t.Fatal("persona_call query must not dispatch a tool call")
		}
	})
}

func TestFoldSearchCompactDefaultAndFullOption(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	var tools []foldNodeTool
	for _, name := range []string{"task_plan", "task_review", "task_scope", "task_retry", "task_plan_withdraw", "todo_create", "agent_send"} {
		tool := prompts.Tool(name, "en")
		tools = append(tools, foldNodeTool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema, DeferLoading: true})
	}
	body := foldReplyBody(t, "r", true, tools)
	installFoldRecorder(t, body, nil)

	// Default query search returns compact summaries well under 8 KiB.
	res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool, map[string]any{"query": "task"}))
	if rerr != nil {
		t.Fatal(rerr)
	}
	compactText, isError := foldResultText(t, res)
	if isError {
		t.Fatalf("compact search error: %s", compactText)
	}
	if len(compactText) > toolfold.CompactSearchMaxBytes {
		t.Fatalf("compact query reply %d bytes > %d", len(compactText), toolfold.CompactSearchMaxBytes)
	}
	var compactReply struct {
		Compact bool `json:"compact"`
		Tools   []struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(compactText), &compactReply); err != nil {
		t.Fatal(err)
	}
	if !compactReply.Compact || len(compactReply.Tools) < 4 {
		t.Fatalf("want compact=true and >=4 task tools, got compact=%v count=%d", compactReply.Compact, len(compactReply.Tools))
	}

	// Explicit full=true returns full schemas (larger than compact, bounded by 24 KiB).
	fullRes, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool, map[string]any{"query": "task", "full": true}))
	if rerr != nil {
		t.Fatal(rerr)
	}
	fullText, isError := foldResultText(t, fullRes)
	if isError {
		t.Fatalf("full search error: %s", fullText)
	}
	if len(fullText) > toolfold.SearchResultMaxBytes {
		t.Fatalf("full query reply %d bytes > %d", len(fullText), toolfold.SearchResultMaxBytes)
	}
	if len(compactText) >= len(fullText) {
		t.Fatalf("compact (%d B) should be smaller than full (%d B)", len(compactText), len(fullText))
	}
	var fullReply struct {
		Compact bool `json:"compact"`
	}
	if err := json.Unmarshal([]byte(fullText), &fullReply); err != nil {
		t.Fatal(err)
	}
	if fullReply.Compact {
		t.Fatal("full=true reply must not set compact=true")
	}

	// Exact names with full=false opts into compact summaries <= 8 KiB.
	compactNamesRes, rerr := handle(context.Background(), "test", foldCallRequest(t, foldSearchTool,
		map[string]any{"names": []string{"task_plan", "task_review"}, "full": false}))
	if rerr != nil {
		t.Fatal(rerr)
	}
	compactNamesText, isError := foldResultText(t, compactNamesRes)
	if isError || len(compactNamesText) > toolfold.CompactSearchMaxBytes {
		t.Fatalf("compact names reply failed or oversized (%d B): %s", len(compactNamesText), compactNamesText)
	}
}

func TestFoldCallParallelBatch(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	schema := json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer"}}}`)
	tools := []foldNodeTool{
		{Name: "ask_user", Description: "Ask.", InputSchema: schema},
		{Name: "batch_tool_1", Description: "Batch 1.", InputSchema: schema, DeferLoading: true},
		{Name: "batch_tool_2", Description: "Batch 2.", InputSchema: schema, DeferLoading: true},
		{Name: "batch_tool_3", Description: "Batch 3.", InputSchema: schema, DeferLoading: true},
		{Name: "batch_tool_4", Description: "Batch 4.", InputSchema: schema, DeferLoading: true},
		{Name: "batch_tool_5", Description: "Batch 5.", InputSchema: schema, DeferLoading: true},
	}
	body := foldReplyBody(t, "r", true, tools)

	var (
		mu       sync.Mutex
		recorded = map[string]map[string]any{}
		opIDs    = map[string]bool{}
	)
	oldDial, oldEvery := dialNode, retryEvery
	t.Cleanup(func() { dialNode = oldDial; retryEvery = oldEvery })
	retryEvery = time.Millisecond
	dialNode = func(ctx context.Context, req any) ([]byte, error) {
		m, _ := req.(map[string]any)
		if m["kind"] == "mcp.call" {
			name, _ := m["name"].(string)
			opID, _ := m["op_id"].(string)
			argsRaw, _ := json.Marshal(m["args"])
			var args map[string]any
			_ = json.Unmarshal(argsRaw, &args)
			mu.Lock()
			recorded[name] = args
			opIDs[opID] = true
			mu.Unlock()
			reply, _ := json.Marshal(map[string]any{
				"content": []map[string]any{{"type": "text", "text": name + ":" + string(argsRaw)}},
			})
			return reply, nil
		}
		return body, nil
	}

	send, out, end := serve(t)
	defer end()

	// 5 concurrent valid calls + 5 concurrent invalid (missing name / smuggled top-level keys) calls.
	for i := 1; i <= 5; i++ {
		id := json.RawMessage([]byte(string(rune('0' + i))))
		name := "batch_tool_" + string(rune('0'+i))
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": id, "method": "tools/call",
			"params": map[string]any{
				"name":      foldCallTool,
				"arguments": map[string]any{"name": name, "arguments": map[string]any{"n": i}},
			},
		})
		send(string(raw))
	}
	for i := 1; i <= 5; i++ {
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 100 + i, "method": "tools/call",
			"params": map[string]any{
				"name":      foldCallTool,
				"arguments": map[string]any{"todo_id": "t" + string(rune('0'+i))},
			},
		})
		send(string(raw))
	}

	waitFor(t, "all 10 parallel responses", func() bool {
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		return len(lines) >= 10
	})

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	validSeen := 0
	invalidSeen := 0
	for _, line := range lines {
		var resp struct {
			ID     int            `json:"id"`
			Result map[string]any `json:"result"`
			Error  *rpcError      `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("bad response JSON %q: %v", line, err)
		}
		if resp.ID >= 1 && resp.ID <= 5 {
			if resp.Error != nil {
				t.Fatalf("valid parallel call %d errored: %+v", resp.ID, resp.Error)
			}
			validSeen++
		} else if resp.ID >= 101 && resp.ID <= 105 {
			if resp.Error == nil || resp.Error.Code != -32602 {
				t.Fatalf("invalid parallel call %d got %+v, want -32602", resp.ID, resp.Error)
			}
			if !strings.Contains(resp.Error.Message, `["todo_id"]`) || !strings.Contains(resp.Error.Message, `{"name": "<tool_name>", "arguments": {...}}`) {
				t.Fatalf("invalid parallel call %d missing guidance: %q", resp.ID, resp.Error.Message)
			}
			invalidSeen++
		}
	}
	if validSeen != 5 || invalidSeen != 5 {
		t.Fatalf("parallel responses valid=%d invalid=%d, want 5 and 5", validSeen, invalidSeen)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(recorded) != 5 || len(opIDs) != 5 {
		t.Fatalf("node received %d calls (%d distinct op_ids), want 5", len(recorded), len(opIDs))
	}
	for i := 1; i <= 5; i++ {
		name := "batch_tool_" + string(rune('0'+i))
		if got := recorded[name]["n"]; got != float64(i) {
			t.Fatalf("call %s got arg n=%v, want %d", name, got, i)
		}
	}
}

func TestFoldCallParameterHint(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	body := foldReplyBody(t, "r", true, []foldNodeTool{
		{Name: "agent_send", DeferLoading: true, InputSchema: prompts.Tool("agent_send", "en").InputSchema},
	})
	for _, tc := range []struct {
		name, tool, result string
		wantHint           bool
	}{
		{"legacy validation error", legacyAgyCallName, `{"is_error":true,"content":[{"type":"text","text":"text is empty"}]}`, true},
		{"folded validation error", foldCallTool, `{"is_error":true,"content":[{"type":"text","text":"text is empty"}]}`, true},
		{"typed failure", foldCallTool, `{"is_error":true,"error_kind":"unavailable","content":[{"type":"text","text":"node unavailable"}]}`, false},
		{"success", foldCallTool, `{"content":[{"type":"text","text":"sent"}]}`, false},
		{"direct call", "agent_send", `{"is_error":true,"content":[{"type":"text","text":"text is empty"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := installFoldRecorder(t, body, []byte(tc.result))
			args := map[string]any{"name": "agent_send"}
			res, rerr := handle(context.Background(), "test", foldCallRequest(t, tc.tool, args))
			if rerr != nil {
				t.Fatal(rerr)
			}
			text, _ := foldResultText(t, res)
			if strings.Contains(text, "\nparams: machine*, session_id*, text*, attachments") != tc.wantHint {
				t.Fatalf("hint expected = %t, got %q", tc.wantHint, text)
			}
			if len(rec.callRequests()) != 1 {
				t.Fatal("expected exactly one forwarded tool call")
			}
		})
	}
}

// In non-fold mode the work_tools_search alias keeps the legacy name-only path (searchWorkTools), covered by
// work_catalog_test.go; here we only assert routeFoldCall declines the alias without a fold snapshot, while the
// canonical meta tool still gets a guidance answer.
func TestFoldAliasDeclinesWithoutFoldSnapshot(t *testing.T) {
	installFoldRecorder(t, foldReplyBody(t, "r", false, foldMainLikeTools()), nil)
	route := routeFoldCall(context.Background(), workSearchName, json.RawMessage(`{"query":"todo"}`))
	if route.matched {
		t.Fatal("work_tools_search must fall through to the legacy handler when folding is inactive")
	}
	routeCall := routeFoldCall(context.Background(), foldCallTool, json.RawMessage(`{"name":"x","arguments":{}}`))
	if !routeCall.matched || routeCall.rpcErr != nil || routeCall.answer == nil {
		t.Fatalf("canonical meta call must be answered (with guidance) even without a fold snapshot: %+v", routeCall)
	}
}

// --- Matrix 8: wait_updates and progress keepAlive pass through the unpacked call. ---

func TestFoldCallWaitUpdatesPassedThrough(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tools := foldMainLikeTools()
	tools = append(tools, foldNodeTool{Name: "todo_create", Description: "Create.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`), DeferLoading: true})
	body := foldReplyBody(t, "r", true, tools)
	rec := installFoldRecorder(t, body, nil)
	ctx := withMCPWait(context.Background())
	res, rerr := handle(ctx, "test", foldCallRequest(t, foldCallTool,
		map[string]any{"name": "todo_create", "arguments": map[string]any{}}))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if _, isError := foldResultText(t, res); isError {
		t.Fatal("call should succeed")
	}
	calls := rec.callRequests()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	if calls[0]["wait_updates"] != true {
		t.Fatalf("wait_updates not propagated through the fold dispatch: %+v", calls[0])
	}
}

func TestFoldCallKeepAliveProgress(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tick := newManualProgressTicker()
	oldTicker := newProgressTicker
	newProgressTicker = func(time.Duration) progressTicker { return tick }
	t.Cleanup(func() { newProgressTicker = oldTicker })

	release := make(chan struct{})
	var releaseOnce sync.Once
	oldDial := dialNode
	t.Cleanup(func() { dialNode = oldDial; releaseOnce.Do(func() { close(release) }) })

	body := foldReplyBody(t, "r", true, []foldNodeTool{
		{Name: "ask_user", Description: "Ask.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
		{Name: "todo_create", Description: "Create.", InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`), DeferLoading: true},
	})
	dialNode = func(c context.Context, req any) ([]byte, error) {
		m, _ := req.(map[string]any)
		if m["kind"] == "mcp.call" {
			select {
			case <-release:
				return []byte(`{"content":[{"type":"text","text":"done"}]}`), nil
			case <-c.Done():
				return nil, c.Err()
			}
		}
		return body, nil
	}

	send, out, end := serve(t)
	defer end()
	send(`{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"persona_tool_call",` +
		`"arguments":{"name":"todo_create","arguments":{"title":"x"}},"_meta":{"progressToken":"tok-fold-1"}}}`)
	tick.beat()
	waitFor(t, "a fold keepAlive progress line", func() bool {
		return strings.Contains(out.String(), `"progressToken":"tok-fold-1"`) && progressCount(t, out) >= 1
	})
	releaseOnce.Do(func() { close(release) })
	waitFor(t, "the fold call answer", func() bool {
		return strings.Contains(out.String(), `"id":42`) && strings.Contains(out.String(), "done")
	})
}

// --- initialize instructions mention the meta-tools only when folding is live. ---

func TestFoldInitializeInstructions(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	foldBody := foldReplyBody(t, "r", true, foldMainLikeTools())
	installFoldRecorder(t, foldBody, nil)
	res, rerr := handle(context.Background(), "test", request{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "initialize", Params: json.RawMessage(`{"protocolVersion":"2025-06-18"}`)})
	if rerr != nil {
		t.Fatal(rerr)
	}
	instructions := res.(map[string]any)["instructions"].(string)
	if !strings.Contains(instructions, foldSearchTool) || !strings.Contains(instructions, foldCallTool) || !strings.Contains(instructions, foldCallInstructionExample) {
		t.Fatalf("folded initialize instructions must guide meta-tool use with example: %s", instructions)
	}

	sotaBody := []byte(`{"folding":true,"sota_surface":true,"tool_language":"en","tools":[{"name":"ask_user"}]}`)
	installFoldRecorder(t, sotaBody, nil)
	res, rerr = handle(context.Background(), "test", request{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "initialize", Params: json.RawMessage(`{"protocolVersion":"2025-06-18"}`)})
	if rerr != nil {
		t.Fatal(rerr)
	}
	sotaInstructions := res.(map[string]any)["instructions"].(string)
	if !strings.Contains(sotaInstructions, foldCallInstructionExample) {
		t.Fatalf("SOTA initialize instructions must include canonical example: %s", sotaInstructions)
	}

	legacyBody := foldReplyBody(t, "r", false, foldMainLikeTools())
	installFoldRecorder(t, legacyBody, nil)
	res, rerr = handle(context.Background(), "test", request{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "initialize", Params: json.RawMessage(`{}`)})
	if rerr != nil {
		t.Fatal(rerr)
	}
	legacyInstructions := res.(map[string]any)["instructions"].(string)
	if strings.Contains(legacyInstructions, foldUsageInstruction) || strings.Contains(legacyInstructions, foldCallInstructionExample) {
		t.Fatalf("non-fold initialize must not carry the fold usage sentence or example: %s", legacyInstructions)
	}
}

func TestFoldCallNormalizesPascalCaseWrapperKeys(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tools := foldMainLikeTools()
	tools = append(tools, foldNodeTool{Name: "todo_create", Description: "Create.", InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`), DeferLoading: true})
	body := foldReplyBody(t, "r", true, tools)

	t.Run("accepts Name and ToolName with object or JSON-string Arguments", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			args map[string]any
		}{
			{"Name + object Arguments", map[string]any{"Name": "todo_create", "Arguments": map[string]any{"title": "ok"}}},
			{"ToolName + object Arguments", map[string]any{"ToolName": "todo_create", "Arguments": map[string]any{"title": "ok"}}},
			{"Name + JSON string Arguments", map[string]any{"Name": "todo_create", "Arguments": `{"title":"ok"}`}},
			{"ToolName + JSON string Arguments", map[string]any{"ToolName": "todo_create", "Arguments": `{"title":"ok"}`}},
			{"Name + null Arguments", map[string]any{"Name": "todo_create", "Arguments": nil}},
			{"matching name and ToolName with matching arguments", map[string]any{"name": "todo_create", "ToolName": "todo_create", "arguments": map[string]any{"title": "ok"}, "Arguments": `{"title":"ok"}`}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := installFoldRecorder(t, body, []byte(`{"content":[{"type":"text","text":"created"}]}`))
				res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool, tc.args))
				if rerr != nil {
					t.Fatalf("unexpected rpc error: %+v", rerr)
				}
				text, isError := foldResultText(t, res)
				if isError || text != "created" {
					t.Fatalf("unexpected result: isError=%v text=%q", isError, text)
				}
				calls := rec.callRequests()
				if len(calls) != 1 || calls[0]["name"] != "todo_create" {
					t.Fatalf("unexpected forwarded calls: %+v", calls)
				}
			})
		}
	})

	t.Run("rejects conflicting keys, invalid Arguments strings, extra keys, and lowercase string arguments", func(t *testing.T) {
		for _, tc := range []struct {
			name, want string
			args       map[string]any
		}{
			{"conflicting name and ToolName", "conflicting top-level tool name keys", map[string]any{"name": "todo_create", "ToolName": "other", "arguments": map[string]any{}}},
			{"conflicting Name and ToolName", "conflicting top-level tool name keys", map[string]any{"Name": "todo_create", "ToolName": "other", "Arguments": map[string]any{}}},
			{"conflicting arguments and Arguments", "conflicting top-level arguments keys", map[string]any{"name": "todo_create", "arguments": map[string]any{"title": "a"}, "Arguments": `{"title":"b"}`}},
			{"invalid Arguments JSON string", "Arguments string must decode to a JSON object", map[string]any{"ToolName": "todo_create", "Arguments": "{bad"}},
			{"non-object Arguments JSON string", "Arguments string must decode to a JSON object", map[string]any{"ToolName": "todo_create", "Arguments": `["x"]`}},
			{"extra illegal top-level key", `unexpected top-level keys ["Extra"]`, map[string]any{"ToolName": "todo_create", "Arguments": map[string]any{"title": "ok"}, "Extra": true}},
			{"lowercase string arguments stays rejected", "arguments must be a JSON object", map[string]any{"name": "todo_create", "arguments": `{"title":"ok"}`}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := installFoldRecorder(t, body, nil)
				_, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool, tc.args))
				if rerr == nil || rerr.Code != -32602 || !strings.Contains(rerr.Message, tc.want) {
					t.Fatalf("rerr = %+v, want -32602 containing %q", rerr, tc.want)
				}
				if len(rec.callRequests()) != 0 {
					t.Fatal("rejected envelope must not reach the node")
				}
			})
		}
	})
}

// A supervision tool that is direct because its conversation now supervises an open task still dispatches through
// persona_tool_call: a client that listed tools before keeps its older list (#36518). Other core tools stay refused.
func TestFoldCallStillDispatchesTheSupervisingSupplement(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tools := append(foldMainLikeTools(), foldNodeTool{Name: "agent_read", Description: "Read an Agent.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)})
	body := foldReplyBody(t, "r", true, tools)
	rec := installFoldRecorder(t, body, []byte(`{"content":[{"type":"text","text":"read"}]}`))
	res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool, map[string]any{"name": "agent_read", "arguments": map[string]any{}}))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if text, isError := foldResultText(t, res); isError || text != "read" {
		t.Fatalf("agent_read through the fold: isError=%v text=%q", isError, text)
	}
	if calls := rec.callRequests(); len(calls) != 1 || calls[0]["name"] != "agent_read" {
		t.Fatalf("forwarded %+v", calls)
	}
}

// The snake-case and short envelope keys models send after #35463 normalize too, and a nameless envelope whose keys are
// exactly one folded tool's parameters is refused with that tool's name (#36517).
func TestFoldCallNormalizesShortWrapperKeysAndNamesAFlattenedTool(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tools := foldMainLikeTools()
	tools = append(tools,
		foldNodeTool{Name: "todo_create", Description: "Create.", InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`), DeferLoading: true},
		foldNodeTool{Name: "flat_probe", Description: "Probe.", InputSchema: json.RawMessage(`{"type":"object","required":["zz_flat_key"],"properties":{"zz_flat_key":{"type":"string"},"zz_flat_opt":{"type":"string"}}}`), DeferLoading: true})
	body := foldReplyBody(t, "r", true, tools)
	for _, args := range []map[string]any{
		{"tool_name": "todo_create", "arguments": map[string]any{"title": "ok"}},
		{"name": "todo_create", "args": map[string]any{"title": "ok"}},
		{"tool": "todo_create", "args": `{"title":"ok"}`},
	} {
		rec := installFoldRecorder(t, body, []byte(`{"content":[{"type":"text","text":"created"}]}`))
		res, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool, args))
		if rerr != nil {
			t.Fatalf("%v: unexpected rpc error: %+v", args, rerr)
		}
		if text, isError := foldResultText(t, res); isError || text != "created" {
			t.Fatalf("%v: isError=%v text=%q", args, isError, text)
		}
		if calls := rec.callRequests(); len(calls) != 1 || calls[0]["name"] != "todo_create" {
			t.Fatalf("%v: forwarded %+v", args, calls)
		}
	}
	for _, tc := range []struct {
		args          map[string]any
		want, notWant string
	}{
		{map[string]any{"zz_flat_key": "x", "zz_flat_opt": "y"}, `flat_probe's parameters: send {"name": "flat_probe"`, ""},
		{map[string]any{"zz_flat_opt": "y"}, "name is required", "flat_probe's parameters"}, // its required key is missing
		{map[string]any{"name": "todo_create", "args": []any{"x"}}, `unexpected top-level keys ["args"]`, ""},
	} {
		rec := installFoldRecorder(t, body, nil)
		_, rerr := handle(context.Background(), "test", foldCallRequest(t, foldCallTool, tc.args))
		if rerr == nil || rerr.Code != -32602 || !strings.Contains(rerr.Message, tc.want) || tc.notWant != "" && strings.Contains(rerr.Message, tc.notWant) {
			t.Fatalf("%v: rerr = %+v, want %q", tc.args, rerr, tc.want)
		}
		if len(rec.callRequests()) != 0 {
			t.Fatalf("%v: a refused envelope reached the node", tc.args)
		}
	}
}

// --- Matrix 9 (quantitative): Main catalog fixture replay. ---

// TestFoldingMainFixtureByteReduction replays a Main-session catalog through the server tools/list path with a
// fake node. The built-in definitions are the exact shipped prompts (English render, the same byte convention as
// toolfold.TestSceneCoreByteBudgets and the #23568 static measurement); the app-declared phone catalog (announced by
// the iPhone app at runtime, not present as server prompt files) is loaded from testdata/main_phone_tools.json with
// representative full-depth schemas and model-facing descriptions at the scale of the mobile app catalog.
// Folding=false advertises every definition (today's behavior); folding=true
// advertises the pinned SceneMain core plus the two meta-tools.
func TestFoldingMainFixtureByteReduction(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")

	var catalog []foldNodeTool
	for _, name := range prompts.ToolNames() {
		if name == foldSearchTool || name == foldCallTool {
			continue // the meta-tools are synthesized by the server, not sent by the manager
		}
		tool := prompts.Tool(name, "en")
		catalog = append(catalog, foldNodeTool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	phoneRaw, err := os.ReadFile(filepath.Join("testdata", "main_phone_tools.json"))
	if err != nil {
		t.Fatalf("read phone fixture: %v", err)
	}
	var phone []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	}
	if err := json.Unmarshal(phoneRaw, &phone); err != nil {
		t.Fatal(err)
	}
	for _, p := range phone {
		catalog = append(catalog, foldNodeTool{Name: p.Name, Description: p.Description, InputSchema: p.InputSchema})
	}

	offBody := foldReplyBody(t, "main", false, catalog)

	core := map[string]bool{}
	for _, name := range toolfold.Core(toolfold.SceneMain) {
		core[name] = true
	}
	onTools := slices.Clone(catalog)
	for i := range onTools {
		onTools[i].DeferLoading = !core[onTools[i].Name]
	}
	slices.Reverse(onTools) // deterministic shuffled order; the advertised list must canonicalize
	onBody := foldReplyBody(t, "main", true, onTools)

	compactListBytes := func(body []byte) int {
		t.Helper()
		installFoldRecorder(t, body, nil)
		res, rerr := handle(context.Background(), "test", listRequest())
		if rerr != nil {
			t.Fatalf("list: %+v", rerr)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}
	offBytes := compactListBytes(offBody)
	onBytes := compactListBytes(onBody)
	cut := 1 - float64(onBytes)/float64(offBytes)
	t.Logf("Main fixture: catalog=%d (repo prompts + %d phone); Folding=false tools/list=%d bytes; Folding=true=%d bytes; reduction=%.2f%%",
		len(catalog), len(phone), offBytes, onBytes, cut*100)
	// #28851 adds conversation_send to the core. The 392,115 B full list folds to 46,311 B, including
	// the sender's declaration and alwaysLoad metadata. Round the reduction down to two decimal places.
	const minReduction = 0.8818
	if cut < minReduction {
		t.Fatalf("Main fixture byte reduction %.2f%% is below the required %.2f%% (OFF=%d ON=%d)", cut*100, minReduction*100, offBytes, onBytes)
	}
}

func TestFoldUngrantableReadHint(t *testing.T) {
	body := foldReplyBody(t, "r", true, foldMainLikeTools())
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatal(err)
	}
	obj["read_hints"] = []string{assistantwire.ReadHint("docs_find")}
	body, _ = json.Marshal(obj)
	rec := installFoldRecorder(t, body, nil)
	res, rerr := handle(t.Context(), "test", foldCallRequest(t, foldCallTool, map[string]any{"name": "docs_find"}))
	if rerr != nil {
		t.Fatal(rerr)
	}
	text, failed := foldResultText(t, res)
	if !failed || !strings.Contains(text, "read_scopes") || len(rec.callRequests()) != 0 {
		t.Fatalf("hint: %s", text)
	}
}

func TestFoldSearchUsesCurrentSessionGrants(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	tools := []foldNodeTool{{Name: "usage_summary", DeferLoading: true}, {Name: "kb_get", DeferLoading: true}}
	rec := installFoldRecorder(t, foldReplyBody(t, "before", true, tools), nil)
	search := func(args map[string]any) string {
		t.Helper()
		res, err := handle(t.Context(), "test", foldCallRequest(t, foldSearchTool, args))
		if err != nil {
			t.Fatal(err)
		}
		text, failed := foldResultText(t, res)
		if failed {
			t.Fatal(text)
		}
		return text
	}
	names := map[string]any{"names": []string{"usage_summary", "kb_get"}}
	if !strings.Contains(search(names), "usage_summary") {
		t.Fatal("missing granted tool")
	}
	rec.listBody = foldReplyBody(t, "after", true, tools[1:])
	for _, args := range []map[string]any{names, {"query": "usage"}, {}} {
		if got := search(args); strings.Contains(got, "usage_summary") {
			t.Fatalf("revoked tool returned: %s", got)
		}
	}
	if !strings.Contains(search(names), "kb_get") {
		t.Fatal("lost permitted tool")
	}
	if route := foldCallRoute(t.Context(), foldCallTool, json.RawMessage(`{"name":"kb_get"}`)); route.inner != "kb_get" {
		t.Fatalf("permitted tool refused: %+v", route)
	}
}

func TestFoldDirectionGet(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	const name = "direction_get"
	tools := prompts.WireTools([]string{name}, false)
	for _, scene := range []toolfold.Scene{toolfold.SceneMain, toolfold.SceneLeader} {
		plan := toolfold.Decide(toolfold.NewInput(scene, []string{name}, toolfold.WithFolding(true)))
		if !plan.DeferAt(0) {
			t.Fatalf("%v lists %s eagerly", scene, name)
		}
		tools[0].DeferLoading = plan.DeferAt(0)
	}
	rec := installFoldRecorder(t, foldReplyBody(t, "r", true, tools), nil)
	invoke := func(tool string, args any) string {
		t.Helper()
		result, err := handle(t.Context(), "test", foldCallRequest(t, tool, args))
		if err != nil {
			t.Fatal(err)
		}
		text, failed := foldResultText(t, result)
		if failed {
			t.Fatal(text)
		}
		return text
	}
	if text := invoke(foldSearchTool, map[string]any{"names": []string{name}}); !strings.Contains(text, name) || !strings.Contains(text, `"id"`) {
		t.Fatal(text)
	}
	invoke(foldCallTool, map[string]any{"name": name, "arguments": map[string]string{"id": "dir-a"}})
	calls := rec.callRequests()
	if len(calls) != 1 || calls[0]["name"] != name {
		t.Fatal(calls)
	}
	raw, _ := json.Marshal(calls[0]["args"])
	if string(raw) != `{"id":"dir-a"}` {
		t.Fatalf("arguments: %s", raw)
	}
}
