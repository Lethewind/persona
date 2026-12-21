package extension

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/toolschema"
)

// Assistant tools declared in the manifest's mcp_tools point (docs/extensions/extensions.md "Assistant tools
// (`mcp_tools`, #13401)"): a package declares, in persona-extension.json, the tools its program serves to the
// assistant — name, description, JSON Schema input, access (read, write or mixed) and whether coding Agents get them. This
// slice only reads and checks the declaration (strict decoding, the name prefix, the limits and the schema rules the
// stricter model APIs need) and generates the wire types for every language. Nothing is shown at install, offered to
// a conversation or called yet: consent comes in the following #13401 slices and serving later. It ports the
// mcp_tools half of draft #16326 onto current main.

// MCPToolItem is a contribution to mcp_tools: one tool, its id the tool's name.
type MCPToolItem = wire.MCPToolItem

const (
	// mcpToolSchemaMost is the largest input_schema (bytes as written).
	mcpToolSchemaMost = 16 << 10
	// MCPToolsMost is the largest number of tools one manifest may declare, the same as manifest.schema.json's maxItems.
	MCPToolsMost = 16
)

var mcpToolID = lazyre.New(`^[a-z][a-z0-9_]{0,63}$`)

func init() {
	Points["mcp_tools"] = Point{Name: "mcp_tools", Namespace: "mcp_tools", Version: 1, NeedsRPC: true, Item: func(raw json.RawMessage) (string, error) {
		var t MCPToolItem
		if err := strict(raw, &t); err != nil {
			return "", err
		}
		return string(t.ID), checkMCPTool(t)
	}}
	catalogItemTypes["mcp_tools"] = reflect.TypeFor[MCPToolItem]()
}

// checkMCPTool holds one tool to what every runtime's model API takes (the Point's Item). What depends on the rest of
// the manifest (its name's prefix and the hub's reserved names) is checkMCPTools.
func checkMCPTool(t MCPToolItem) error {
	id := string(t.ID)
	if !mcpToolID.MatchString(id) {
		return fmt.Errorf("mcp_tools id %q: a-z0-9_, a letter first, at most 64", id)
	}
	if n := utf8.RuneCountInString(t.Description); strings.TrimSpace(t.Description) == "" || n > StringMost {
		return fmt.Errorf("mcp_tools %s: a description of 1 to %d characters", id, StringMost)
	}
	if !slices.Contains(wire.MCPToolAccesses, t.Access) {
		return fmt.Errorf("mcp_tools %s: access is read, write or mixed", id)
	}
	// sensitivity is optional and defaults to normal; an explicit value must be one of the closed classes so a
	// typo cannot silently weaken the sensitive-tool baseline (#23568). The hub's exact built-in table still wins for
	// built-in names and a declaration can only raise a tool's class.
	if t.Sensitivity != "" && !slices.Contains(wire.MCPToolSensitivities, t.Sensitivity) {
		return fmt.Errorf("mcp_tools %s: sensitivity must be normal, outward or high", id)
	}
	if t.Audience != "" && !slices.Contains(wire.VisibleWriteAudiences, t.Audience) {
		return fmt.Errorf("mcp_tools %s: audience must be read_only, machine_or_admin, owner_internal or human_external", id)
	}
	if t.Access != wire.MCPToolAccessRead && t.Audience == wire.VisibleWriteAudienceReadOnly {
		return fmt.Errorf("mcp_tools %s: write tool cannot declare audience read_only", id)
	}
	// external_data says what a call returns is third-party content, so the hub taints the calling turn once it
	// returns; a write-only tool returns no data to taint with.
	if t.ExternalData && t.Access == wire.MCPToolAccessWrite {
		return fmt.Errorf("mcp_tools %s: external_data is for read and mixed tools", id)
	}
	if len(t.VisibleTextFields) > 0 {
		if t.Audience == wire.VisibleWriteAudienceReadOnly {
			return fmt.Errorf("mcp_tools %s: read_only tool cannot declare visible_text_fields", id)
		}
		if err := connectorwire.CheckVisibleTextFields("mcp_tools "+id, t.VisibleTextFields); err != nil {
			return err
		}
	}
	schemaRaw := json.RawMessage(t.InputSchema)
	if len(schemaRaw) > mcpToolSchemaMost {
		return fmt.Errorf("mcp_tools %s: input_schema larger than %d KB", id, mcpToolSchemaMost>>10)
	}
	var root struct {
		Type       json.RawMessage            `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schemaRaw, &root); err != nil || !bytes.Equal(bytes.TrimSpace(root.Type), []byte(`"object"`)) {
		return fmt.Errorf("mcp_tools %s: input_schema is a JSON Schema object with type object", id)
	}
	if len(t.VisibleTextFields) > 0 {
		for _, fp := range t.VisibleTextFields {
			prop := connectorwire.VisibleFieldRoot(fp)
			if _, ok := root.Properties[prop]; !ok {
				return fmt.Errorf("mcp_tools %s: visible_text_fields %q references property %q absent from input_schema.properties", id, fp, prop)
			}
		}
	}
	// Refused here rather than mended on the way out (toolschema.Portable): a Gemini session would otherwise get a
	// schema other than the one the extension declared.
	if problems := toolschema.Problems(schemaRaw); len(problems) > 0 {
		return fmt.Errorf("mcp_tools %s: input_schema: %s (Gemini refuses it)", id, strings.Join(problems, "; "))
	}
	return nil
}

// MCPTools are the manifest's contributions to mcp_tools, a copy the caller may change. Every discovery pass reads
// them (extmgr's ReadTool), mostly of a manifest it read before: the decoded tools are kept by the exact bytes of the
// declaration, so an unchanged manifest is not parsed again and a changed one (a new version, a switched
// contribution) is a new key (#34657).
func (m *Manifest) MCPTools() []MCPToolItem {
	if m == nil {
		return nil
	}
	raw := m.Contributes["mcp_tools"]
	tools, ok := mcpToolsDecoded.get(raw)
	if !ok {
		_ = json.Unmarshal(raw, &tools)
		mcpToolsDecoded.put(raw, tools)
	}
	return cloneMCPTools(tools)
}

// mcpToolsDecodedMost bounds the kept declarations: one per installed extension's manifest, all dropped once it is
// reached.
const mcpToolsDecodedMost = 64

// mcpToolsBook is the decoded mcp_tools declarations by their bytes. What it keeps is never handed out: each read
// answers a copy (cloneMCPTools).
type mcpToolsBook struct {
	mu sync.Mutex
	m  map[string][]MCPToolItem
}

var mcpToolsDecoded mcpToolsBook

func (b *mcpToolsBook) get(raw []byte) ([]MCPToolItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	tools, ok := b.m[string(raw)]
	return tools, ok
}

func (b *mcpToolsBook) put(raw []byte, tools []MCPToolItem) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil || len(b.m) >= mcpToolsDecodedMost {
		b.m = make(map[string][]MCPToolItem, mcpToolsDecodedMost)
	}
	b.m[string(raw)] = cloneMCPTools(tools)
}

// cloneMCPTools copies tools down to their schemas and field lists, so no caller shares bytes with the book.
func cloneMCPTools(tools []MCPToolItem) []MCPToolItem {
	out := slices.Clone(tools)
	for i := range out {
		out[i].InputSchema = slices.Clone(out[i].InputSchema)
		out[i].VisibleTextFields = slices.Clone(out[i].VisibleTextFields)
	}
	return out
}

// MCPToolPrefix is what each of an extension id's tools' names starts with: the id without '-' and then '_'
// (example-notes -> examplenotes_). The hub's own tools never start with an installed extension's prefix.
func MCPToolPrefix(id string) string { return strings.ReplaceAll(id, "-", "") + "_" }

// checkMCPTools are the mcp_tools rules that read the rest of the manifest (Validate): every name starts with the
// extension's prefix and has something after it, there are at most MCPToolsMost tools, and no name is one the hub
// answers to under its current or an older name (including a fully qualified MCP name that resolves to one).
func (m *Manifest) checkMCPTools() []error {
	var errs []error
	tools := m.MCPTools()
	if len(tools) > MCPToolsMost {
		errs = append(errs, fmt.Errorf("contributes.mcp_tools: at most %d tools", MCPToolsMost))
	}
	prefix := MCPToolPrefix(m.ID)
	for _, t := range tools {
		name := string(t.ID)
		rest, ok := strings.CutPrefix(name, prefix)
		switch {
		case !ok || rest == "":
			errs = append(errs, fmt.Errorf("contributes.mcp_tools: %s: the tool's name must start with the extension prefix %s and have at least one more character", name, prefix))
		case compat.MCPToolIdentity(name) != name || compat.Tool(name) != name || compat.LegacyTool(name) != name:
			errs = append(errs, fmt.Errorf("contributes.mcp_tools: %s is the name of one of the hub's tools or an older name", name))
		}
	}
	return errs
}

// mcpToolText is a tool's text in one language (Translation.MCPTools).
type mcpToolText struct {
	Description string `json:"description,omitempty"`
}

// MCPToolDescription is the description of tool name (own) in l, following the translation chain.
func (ts Translations) MCPToolDescription(l i18n.Lang, name, own string) string {
	var texts []string
	for _, t := range ts.chain(l) {
		if tt := t.MCPTools[name]; tt != nil {
			texts = append(texts, tt.Description)
		}
	}
	return firstText(own, texts...)
}

// mcpToolConsent is the consent identity of each declared tool, sorted: its name, its access (read/write) and the
// raw agents flag as declared. It binds the manifest's declaration even when a write tool carries agents:true; the
// effective Agent eligibility used by the consent lines and the upgrade comparison is mcpToolReachesAgents
// (agents && access == read). Empty for an extension without tools, so every other digest is what it was.
func mcpToolConsent(m *Manifest) []string {
	var out []string
	for _, t := range m.MCPTools() {
		c := string(t.ID) + ":" + t.Access
		if t.Agents {
			c += ":agents"
		}
		out = append(out, c)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// newMCPTools are m's tools old (nil: none) did not have as they are now: a new name, or a read tool that now writes.
// One that only reads now asks for less and is not among them.
func newMCPTools(old, m *Manifest) []MCPToolItem {
	var was []MCPToolItem
	if old != nil {
		was = old.MCPTools()
	}
	var out []MCPToolItem
	for _, t := range m.MCPTools() {
		i := slices.IndexFunc(was, func(o MCPToolItem) bool { return o.ID == t.ID })
		if i < 0 || t.Access != wire.MCPToolAccessRead && was[i].Access != t.Access {
			out = append(out, t)
		}
	}
	return out
}

// mcpToolReachesAgents reports whether a declared tool is one the coding Agents on the owner's computers get in v1:
// only a read tool with agents:true. A write tool may validly carry agents:true (the manifest accepts it and the
// digest records the declared flag), but write tools never reach Agents (docs/extensions/extensions.md "Assistant
// tools (`mcp_tools`, #13401)"); the assistant still receives every tool and each write use asks the owner. Consent
// display and upgrade comparison must use this effective eligibility instead of the raw Agents flag, so a
// write->read change that keeps agents:true is recognised as opening the tool to Agents.
func mcpToolReachesAgents(t MCPToolItem) bool {
	return t.Agents && t.Access == wire.MCPToolAccessRead
}

// newAgentMCPTools are m's read tools coding Agents get that old (nil: none) did not make Agent-eligible. Eligibility
// is mcpToolReachesAgents (agents && access == read), not the raw flag: a write tool with agents:true is not eligible,
// so turning it into a read while the flag stays on widens what Agents get and must ask again.
func newAgentMCPTools(old, m *Manifest) []MCPToolItem {
	var was []MCPToolItem
	if old != nil {
		was = old.MCPTools()
	}
	var out []MCPToolItem
	for _, t := range m.MCPTools() {
		if !mcpToolReachesAgents(t) {
			continue
		}
		if !slices.ContainsFunc(was, func(o MCPToolItem) bool { return o.ID == t.ID && mcpToolReachesAgents(o) }) {
			out = append(out, t)
		}
	}
	return out
}

// mcpToolLines are the lines for tools (the assistant gets them) and agentTools (coding Agents get them too), titled
// for an install (more false) or for what an upgrade adds.
func mcpToolLines(l i18n.Lang, tools, agentTools []MCPToolItem, more bool) []PermissionLine {
	sep := permissionText(l, "list_separator")
	names := func(list []MCPToolItem, write bool) string {
		var out []string
		for _, t := range list {
			if !write || t.Access != wire.MCPToolAccessRead {
				out = append(out, string(t.ID))
			}
		}
		return strings.Join(out, sep)
	}
	suffix := "_title"
	if more {
		suffix = "_more_title"
	}
	var out []PermissionLine
	if len(tools) > 0 {
		detail := permissionText(l, "mcp_tools_detail", i18n.Args{"tools": names(tools, false)})
		if writes := names(tools, true); writes != "" {
			detail = permissionText(l, "mcp_tools_write_detail", i18n.Args{"tools": names(tools, false), "writes": writes})
		}
		out = append(out, PermissionLine{Key: "mcp_tools", Title: permissionText(l, "mcp_tools"+suffix), Detail: detail})
	}
	if len(agentTools) > 0 {
		out = append(out, PermissionLine{Key: "mcp_tools_agents", Title: permissionText(l, "mcp_tools_agents"+suffix),
			Detail: permissionText(l, "mcp_tools_agents_detail", i18n.Args{"tools": names(agentTools, false)})})
	}
	return out
}

// MCPToolFamily is the family of a tool name: the name up to and including its first '_' (kb_search -> kb_), or the
// name plus '_' when it has none. The hub reserves its own tool names and every family of them, so an extension cannot
// pose as a built-in or shadow one by declaring a sibling in the same family (docs/extensions/extensions.md
// "Assistant tools (`mcp_tools`, #13401)").
func MCPToolFamily(name string) string {
	if before, _, ok := strings.Cut(name, "_"); ok {
		return before + "_"
	}
	return name + "_"
}

// mcpToolFamilyClashes refuses every mcp_tools id whose family is the family of a name the hub reserved under
// mcp_tools (the hub's own prompts.ToolNames and explicit reservations): an extension id kb declaring kb_newthing when
// the hub has kb_search, or an extension id ask declaring ask_more beside ask_user. The exact-name reservation in
// conflictsCandidates already refuses the name itself; this catches the family. Callers hold r.mu, as the
// surrounding reserved-id check does.
func (r *Registry) mcpToolFamilyClashes(m *Manifest) []error {
	reserved := r.reserved["mcp_tools"]
	var errs []error
	for _, id := range m.Items("mcp_tools") {
		family := MCPToolFamily(id)
		clash := ""
		for name := range reserved {
			if MCPToolFamily(name) == family && (clash == "" || name < clash) {
				clash = name // deterministic message: the first reserved name in the family
			}
		}
		if clash != "" {
			errs = append(errs, fmt.Errorf("mcp_tools: %q starts like the hub's own tools (%s)", id, clash))
		}
	}
	return errs
}
