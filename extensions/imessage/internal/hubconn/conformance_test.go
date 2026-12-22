package hubconn

// conformance_test.go holds the E2-E4 hub program to the extension protocol with the SDK's connector
// conformance helper (sdk/go/exttest.CheckConnectors): the handshake, snake_case keys, the connector.status
// schema, the no-contribution rule and the unknown-method boundary. E4 implements tools.list/tools.call and
// catalog.list/catalog.call; the parity replays in tools_test.go and catalog_test.go pin the answers to the
// built-in goldens.
//
// CheckConnectors drives every method the authored manifest's capabilities imply against the real Handle,
// including the declared "tools" capability: it calls connector.tools.list and runs the SDK's snake_case key
// lint over the answer. That lint treats each tool's input_schema as an opaque JSON Schema document (the
// parity schemas carry standard JSON-Schema keywords such as "additionalProperties", as the built-in's
// rendered list at S does and as the wire JSON Schema accepts), so the full-capability manifest runs through
// the harness unchanged. The tools.list answer is additionally held to wire.ValidateResult directly and
// replayed field-for-field in tools_test.go; TestProtocolCheckFullManifest runs the base protocol check with
// the same authored manifest and TestManifestDeclaresTheE2Connector pins every declared capability.
//
// The opaque-input_schema lint is the canonical SDK fix nwverse/persona#22994 (merged as persona ee7069bb74):
// this branch's sync-owned sdk/go carries that exact exttest.go blob and the upstream tools_opaque_test.go
// regressions, copied by the upstream scripts/gen/sync-sdk.sh at the E4 SDK pin (sdk/VERSION). The untrimmed
// TestCheckConnectorsDeclaredMethods is the end-to-end hold for the finding the round-3 controller blocked on:
// with the lint hunk reverted it fails with `connector.tools.list.tools.input_schema: key "additionalProperties"
// is not snake_case`, and with the synced fix it passes against the authored manifest unchanged.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func readPackageManifest(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "persona-extension.json"))
	if err != nil {
		t.Fatalf("read persona-extension.json: %v", err)
	}
	return b
}

func conformanceConn(t *testing.T) *Conn {
	t.Helper()
	return New(Config{
		Machine: testMacID,
		Name:    testName(),
		Now:     fixedClock(),
		Nodes: func(_ context.Context, _ string, _ string, _ any, out any) error {
			return json.Unmarshal([]byte(`{"connectors":[{"id":"imessage","status":"ok","via":"launchd"}]}`), out)
		},
	})
}

func connectorProgram(c *Conn, manifest []byte) ext.Program {
	return ext.Program{
		ID:       imessagewire.ID,
		Version:  "1.0.0",
		Manifest: manifest,
		Namespaces: map[string]ext.Handler{
			ext.ConnectorNamespace: c.Handle,
		},
	}
}

// TestCheckConnectorsDeclaredMethods runs the SDK connector conformance harness against the real Handle for the
// authored manifest with every declared capability (status, tools, events, inbox, archive, machines, catalog):
// the harness drives status, catalog.list, tools.list, inbox.collect and archive.changes and schema-validates
// each answer, including the tools.list result whose input_schema the SDK lint treats as opaque. The words the
// parity golden pins are asserted again below.
func TestCheckConnectorsDeclaredMethods(t *testing.T) {
	manifest := readPackageManifest(t)

	c := conformanceConn(t)
	c.Check(context.Background())
	h := exttest.CheckConnectors(t, manifest, exttest.Serve(t, connectorProgram(c, manifest)))

	// The harness decoded and schema-validated status itself; assert the words the parity golden pins.
	var st wire.ConnectorStatus
	if err := h.Call("connector.status", wire.ConnectorParams{Contribution: imessagewire.ID}, &st); err != nil {
		t.Fatalf("connector.status: %v", err)
	}
	if st.State != wire.ConnectorStateOk {
		t.Fatalf("status state = %q, want ok", st.State)
	}
	if st.Account != testMacName || st.Via != testMacName+" 上的「信息」" {
		t.Fatalf("status display = account %q via %q", st.Account, st.Via)
	}

	// The hub's machine-connected event is accepted and routes to the picked Mac.
	if err := h.Call("connector.machines.online", wire.ConnectorMachineParams{
		Contribution: imessagewire.ID,
		Machine:      testMacID,
	}, nil); err != nil {
		t.Fatalf("connector.machines.online: %v", err)
	}
	if len(c.poke) != 1 {
		t.Fatalf("machines.online did not poke the loop: poke len %d", len(c.poke))
	}

	// E4 catalog: one source with the three short read tools plus inbox_things, all read-only.
	var catalog wire.ConnectorCatalog
	if err := h.Call("connector.catalog.list", wire.ConnectorParams{Contribution: imessagewire.ID}, &catalog); err != nil {
		t.Fatalf("connector.catalog.list: %v", err)
	}
	if err := wire.CheckConnectorCatalog(catalog); err != nil {
		t.Fatalf("catalog schema: %v", err)
	}
	if len(catalog.Sources) != 1 {
		t.Fatalf("catalog sources = %d, want 1", len(catalog.Sources))
	}
	var catalogNames []string
	for _, tool := range catalog.Sources[0].Tools {
		catalogNames = append(catalogNames, tool.Name)
		if !tool.ReadOnly {
			t.Errorf("catalog tool %q not read_only", tool.Name)
		}
	}
	if got, want := strings.Join(catalogNames, ","), "chats,read,search,inbox_things"; got != want {
		t.Errorf("catalog tools = %q, want %q", got, want)
	}

	// E4 tools.list through the real Handle again: the harness already schema-validated this answer and linted
	// its protocol keys (with input_schema opaque), and here we pin the exact three parity tool names.
	toolsRes, err := c.Handle(context.Background(), "tools.list", json.RawMessage(`{"contribution":"imessage"}`))
	if err != nil {
		t.Fatalf("Handle tools.list: %v", err)
	}
	toolsRaw, err := json.Marshal(toolsRes)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateResult("connector.tools.list", toolsRaw); err != nil {
		t.Fatalf("tools.list wire schema: %v", err)
	}
	var tools wire.ConnectorTools
	if err := json.Unmarshal(toolsRaw, &tools); err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 3 {
		t.Fatalf("tools.list = %d tools, want 3", len(tools.Tools))
	}
	var toolNames []string
	for _, tool := range tools.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	if got, want := strings.Join(toolNames, ","), "imessage_chats,imessage_read,imessage_search"; got != want {
		t.Errorf("tools names = %q, want %q", got, want)
	}

	// A method outside the connector protocol stays unknown_method with the full connector name in the message.
	err = h.Call("connector.nope", wire.ConnectorParams{Contribution: imessagewire.ID}, nil)
	var coded *ext.Error
	if !asExtError(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
		t.Fatalf("connector.nope = %v, want unknown_method", err)
	}
}

// TestProtocolCheckFullManifest runs the SDK's base protocol check with the authored (full-capability) manifest, so
// the shipped manifest itself is held to the handshake and contribution rules even though its later methods arrive
// in E3/E4.
func TestProtocolCheckFullManifest(t *testing.T) {
	manifest := readPackageManifest(t)
	c := conformanceConn(t)
	exttest.Check(t, manifest, exttest.Serve(t, connectorProgram(c, manifest)))
}

// TestManifestDeclaresTheE2Connector pins the manifest additions the E2 step requires.
func TestManifestDeclaresTheE2Connector(t *testing.T) {
	var m struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		Runtime struct {
			Command map[string]string `json:"command"`
		} `json:"runtime"`
		Permissions struct {
			Hub []string `json:"hub"`
		} `json:"permissions"`
		Contributes struct {
			Connectors []struct {
				ID           string   `json:"id"`
				Name         string   `json:"name"`
				Capabilities []string `json:"capabilities"`
				Kinds        []string `json:"kinds"`
			} `json:"connectors"`
		} `json:"contributes"`
		Node struct {
			Command  map[string]string `json:"command"`
			Args     []string          `json:"args"`
			Machines string            `json:"machines"`
		} `json:"node"`
	}
	if err := json.Unmarshal(readPackageManifest(t), &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != imessagewire.ID || m.Version != "1.0.0" {
		t.Fatalf("id/version = %q %q", m.ID, m.Version)
	}
	for _, platform := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		want := "bin/imessage-" + platform
		if got := m.Runtime.Command[platform]; got != want {
			t.Errorf("runtime.command[%q] = %q, want %q", platform, got, want)
		}
	}
	if !contains(m.Permissions.Hub, "machines.read") {
		t.Errorf("permissions.hub = %v, want machines.read", m.Permissions.Hub)
	}
	if len(m.Contributes.Connectors) != 1 {
		t.Fatalf("connectors = %d, want 1", len(m.Contributes.Connectors))
	}
	c := m.Contributes.Connectors[0]
	if c.ID != imessagewire.ID || c.Name != "信息" {
		t.Errorf("connector id/name = %q/%q", c.ID, c.Name)
	}
	wantCaps := []string{"status", "tools", "events", "inbox", "archive", "machines", "catalog"}
	if !equalStrings(c.Capabilities, wantCaps) {
		t.Errorf("capabilities = %v, want %v", c.Capabilities, wantCaps)
	}
	if !equalStrings(c.Kinds, []string{"dm", "group"}) {
		t.Errorf("kinds = %v, want [dm group]", c.Kinds)
	}
	// The darwin runtime commands are the same binaries the node command runs with ["node"].
	for _, arch := range []string{"amd64", "arm64"} {
		platform := "darwin-" + arch
		if m.Node.Command[platform] != m.Runtime.Command[platform] {
			t.Errorf("node.command[%s] = %q != runtime %q", platform, m.Node.Command[platform], m.Runtime.Command[platform])
		}
	}
	if !equalStrings(m.Node.Args, []string{"node"}) || m.Node.Machines != "machines" {
		t.Errorf("node args/machines = %v/%q", m.Node.Args, m.Node.Machines)
	}
}

// TestManifestE5PublicationAndL10n pins the final E5 publication manifest fields (engines floor, tags, homepage,
// icon, single-property darwin machines config with x-confirm, darwin-only node permissions with no secrets/network/http)
// and validates l10n/en.json and l10n/ja.json against the hub's allowed Translation schema.
func TestManifestE5PublicationAndL10n(t *testing.T) {
	var m struct {
		Homepage string   `json:"homepage"`
		Icon     string   `json:"icon"`
		Tags     []string `json:"tags"`
		Engines  struct {
			ExtensionProtocol int    `json:"extension_protocol"`
			Persona           string `json:"persona"`
		} `json:"engines"`
		Runtime struct {
			Mode string `json:"mode"`
			RPC  string `json:"rpc"`
			HTTP bool   `json:"http"`
		} `json:"runtime"`
		Permissions struct {
			Hub     []string `json:"hub"`
			Network []string `json:"network"`
		} `json:"permissions"`
		Node struct {
			Command     map[string]string `json:"command"`
			Args        []string          `json:"args"`
			Machines    string            `json:"machines"`
			HTTP        bool              `json:"http"`
			Secrets     []string          `json:"secrets"`
			Permissions struct {
				Files        bool     `json:"files"`
				MacOSPrivacy bool     `json:"macos_privacy"`
				Network      []string `json:"network"`
			} `json:"permissions"`
		} `json:"node"`
		Configuration struct {
			Type       string                     `json:"type"`
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(readPackageManifest(t), &m); err != nil {
		t.Fatal(err)
	}
	const wantHomepage = "https://github.com/nwverse/persona-extensions/blob/main/extensions/imessage/README.md"
	if m.Homepage != wantHomepage {
		t.Errorf("homepage = %q, want %q", m.Homepage, wantHomepage)
	}
	if m.Icon != "assets/icon.png" {
		t.Errorf("icon = %q, want assets/icon.png", m.Icon)
	}
	if wantTags := []string{"信息", "iMessage", "短信", "Mac"}; !equalStrings(m.Tags, wantTags) {
		t.Errorf("tags = %v, want %v", m.Tags, wantTags)
	}
	if m.Engines.ExtensionProtocol != 1 || m.Engines.Persona != ">=202612060546" {
		t.Errorf("engines = %+v, want protocol=1 persona=>=202612060546", m.Engines)
	}
	if m.Runtime.Mode == "deno" || m.Runtime.RPC == "none" || m.Runtime.HTTP {
		t.Errorf("runtime = %+v, want non-deno RPC without HTTP", m.Runtime)
	}
	if !equalStrings(m.Permissions.Hub, []string{"machines.read"}) || len(m.Permissions.Network) != 0 {
		t.Errorf("permissions = %+v, want hub=[machines.read] no network", m.Permissions)
	}
	if len(m.Node.Command) != 2 || m.Node.Command["darwin-amd64"] == "" || m.Node.Command["darwin-arm64"] == "" {
		t.Errorf("node.command = %v, want darwin-amd64 and darwin-arm64 only", m.Node.Command)
	}
	if m.Node.HTTP || len(m.Node.Secrets) != 0 || len(m.Node.Permissions.Network) != 0 ||
		!m.Node.Permissions.Files || !m.Node.Permissions.MacOSPrivacy {
		t.Errorf("node permissions/flags = %+v, want files+macos_privacy only", m.Node)
	}
	if m.Configuration.Type != "object" || len(m.Configuration.Properties) != 1 || len(m.Configuration.Properties["machines"]) == 0 {
		t.Fatalf("configuration.properties keys = %d, want only machines", len(m.Configuration.Properties))
	}
	var machines struct {
		Type        string `json:"type"`
		Title       string `json:"title"`
		Description string `json:"description"`
		XConfirm    string `json:"x-confirm"`
		UniqueItems bool   `json:"uniqueItems"`
		MaxItems    int    `json:"maxItems"`
		Items       struct {
			Type   string   `json:"type"`
			Format string   `json:"format"`
			XOS    []string `json:"x-os"`
		} `json:"items"`
	}
	if err := json.Unmarshal(m.Configuration.Properties["machines"], &machines); err != nil {
		t.Fatal(err)
	}
	const wantConfirm = "Persona 会在这台 Mac 上运行「信息」扩展的读取程序：用这台 Mac 已给 Persona 的「完全磁盘访问权限」只读「信息」和通讯录，不发送消息、不标记已读。"
	if machines.Type != "array" || machines.Items.Type != "string" || machines.Items.Format != "machine" ||
		!equalStrings(machines.Items.XOS, []string{"darwin"}) || !machines.UniqueItems || machines.MaxItems != 1 {
		t.Errorf("machines property = %+v", machines)
	}
	if machines.XConfirm != wantConfirm {
		t.Errorf("machines.x-confirm = %q, want %q", machines.XConfirm, wantConfirm)
	}

	type fieldText struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Confirm     string `json:"confirm"`
	}
	type translation struct {
		Name          string                `json:"name"`
		Description   string                `json:"description"`
		Configuration map[string]*fieldText `json:"configuration"`
	}
	wantNames := map[string]string{
		"en": "Messages (iMessage)",
		"ja": "メッセージ（iMessage）",
	}
	for lang, wantName := range wantNames {
		path := filepath.Join("..", "..", "l10n", lang+".json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if len(raw) > 64<<10 {
			t.Errorf("%s larger than 64 KiB", path)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		var tr translation
		if err := dec.Decode(&tr); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if tr.Name != wantName {
			t.Errorf("%s name = %q, want %q", path, tr.Name, wantName)
		}
		if n := utf8.RuneCountInString(strings.TrimSpace(tr.Name)); n == 0 || n > 40 {
			t.Errorf("%s name rune count = %d, want 1..40", path, n)
		}
		if n := utf8.RuneCountInString(strings.TrimSpace(tr.Description)); n == 0 || n > 2000 {
			t.Errorf("%s description rune count = %d, want 1..2000", path, n)
		}
		mf := tr.Configuration["machines"]
		if len(tr.Configuration) != 1 || mf == nil {
			t.Fatalf("%s configuration = %+v, want only machines", path, tr.Configuration)
		}
		for field, text := range map[string]string{"title": mf.Title, "description": mf.Description, "confirm": mf.Confirm} {
			if n := utf8.RuneCountInString(strings.TrimSpace(text)); n == 0 || n > 2000 {
				t.Errorf("%s configuration.machines.%s rune count = %d, want 1..2000", path, field, n)
			}
		}
	}
}

func asExtError(err error, target **ext.Error) bool {
	for err != nil {
		if e, ok := err.(*ext.Error); ok {
			*target = e
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
