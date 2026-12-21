package tooltelemetry

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const mcpServersSetting = "assistant.custom_mcp_servers"

var errMCPServerInput = i18n.Err("assistant-capabilities.invalid_mcp_server")

type savedMCPServer struct {
	View   assistantwire.ManagedMCPServer `json:"view"`
	Sealed string                         `json:"sealed"`
}

type savedMCPServers struct {
	Custom        map[string]savedMCPServer       `json:"custom,omitempty"`
	ExtensionPins []assistantwire.ExtensionMCPPin `json:"extension_pins,omitempty"`
}

func decodeMCPServers(raw json.RawMessage) (savedMCPServers, error) {
	state := savedMCPServers{Custom: map[string]savedMCPServer{}}
	if len(raw) == 0 {
		return state, nil
	}
	err := json.Unmarshal(raw, &state)
	return state, err
}

func (c *Component) readMCPServers(ctx context.Context) (json.RawMessage, error) {
	if store := c.database(); store != nil {
		var raw json.RawMessage
		_, err := store.Setting(ctx, mcpServersSetting, &raw)
		return raw, err
	}
	return nil, errDatabaseUnavailable
}

func (c *Component) updateMCPServer(ctx context.Context, in assistantwire.MCPServerUpdate, extensions []proto.AssistantMCPServer,
	seal, open func(string) (string, error)) (savedMCPServers, error) {
	const maxServers = 64
	store := c.database()
	if store == nil {
		return savedMCPServers{}, errDatabaseUnavailable
	}
	var state savedMCPServers
	_, err := store.UpdateSetting(ctx, mcpServersSetting, func(raw json.RawMessage) (json.RawMessage, error) {
		var err error
		if state, err = decodeMCPServers(raw); err != nil {
			return nil, err
		}
		if in.Source == assistantwire.MCPServerExtension {
			state.setExtensionPin(in)
		} else if in.Delete {
			delete(state.Custom, in.Name)
		} else {
			previous, exists := state.Custom[in.Name]
			if !exists && (len(state.Custom) >= maxServers || slices.ContainsFunc(extensions, func(s proto.AssistantMCPServer) bool { return s.ID == in.Name })) {
				return nil, errMCPServerInput
			}
			saved, err := editMCPServer(previous, in, seal, open)
			if err != nil {
				return nil, err
			}
			state.Custom[in.Name] = saved
		}
		return json.Marshal(state)
	})
	return state, err
}

func (s *savedMCPServers) setExtensionPin(in assistantwire.MCPServerUpdate) {
	s.ExtensionPins = slices.DeleteFunc(s.ExtensionPins, func(p assistantwire.ExtensionMCPPin) bool {
		return p.Name == in.Name && p.ExtensionID == in.ExtensionID
	})
	if in.PinMode != assistantwire.CapabilityPinDefault {
		s.ExtensionPins = append(s.ExtensionPins, assistantwire.ExtensionMCPPin{ExtensionID: in.ExtensionID, Name: in.Name, Mode: in.PinMode})
	}
}

func (p pins) mcpOverride(name string) assistantwire.CapabilityPinMode {
	return p[pinKey{capabilityKey{assistantwire.CapabilityMCPServer, name}, "*"}]
}

func (s savedMCPServers) public(extensions []proto.AssistantMCPServer, available bool, overrides pins) assistantwire.ManagedMCPServers {
	out := assistantwire.ManagedMCPServers{Servers: make([]assistantwire.ManagedMCPServer, 0, len(s.Custom)+len(extensions)), ExtensionsAvailable: available}
	for _, name := range slices.Sorted(maps.Keys(s.Custom)) {
		view := s.Custom[name].View
		view.PinOverride = overrides.mcpOverride(name)
		out.Servers = append(out.Servers, view)
	}
	for _, server := range extensions {
		mode := assistantwire.CapabilityPinDefault
		for _, pin := range s.ExtensionPins {
			if pin.ExtensionID == wireids.ExtensionID(server.Plugin) && pin.Name == server.ID {
				mode = pin.Mode
				break
			}
		}
		out.Servers = append(out.Servers, assistantwire.ManagedMCPServer{Name: server.ID, Source: assistantwire.MCPServerExtension,
			ExtensionID: wireids.ExtensionID(server.Plugin), Transport: assistantwire.MCPStdio, Command: assistantwire.MCPCommandLabel(server.Command),
			Enabled: true, PinMode: mode, PinOverride: overrides.mcpOverride(server.ID), EnvKeys: []string{}})
	}
	return out
}

func editMCPServer(previous savedMCPServer, in assistantwire.MCPServerUpdate, seal, open func(string) (string, error)) (savedMCPServer, error) {
	view := previous.View
	mount := assistantwire.MCPServerMount{Name: in.Name}
	if previous.Sealed != "" {
		if err := readMCPMount(previous, open, &mount); err != nil {
			return savedMCPServer{}, err
		}
	} else {
		view = assistantwire.ManagedMCPServer{Name: in.Name, Source: assistantwire.MCPServerCustom, Enabled: true, PinMode: assistantwire.CapabilityPinDefault}
	}
	view.Transport = cmp.Or(in.Transport, view.Transport)
	view.PinMode = cmp.Or(in.PinMode, view.PinMode)
	if in.Enabled != assistantwire.MCPServerEnablementUnspecified {
		view.Enabled = in.Enabled == assistantwire.MCPServerEnabled
	}
	if in.Command != nil {
		mount.Command = *in.Command
	}
	if in.URL != nil {
		mount.URL = *in.URL
	}
	if in.Args != nil {
		mount.Args = in.Args
	}
	if mount.Env == nil {
		mount.Env = make(map[string]string)
	}
	for key, value := range in.Env {
		if !assistantwire.MCPEnvKey(key) || value != nil && strings.ContainsRune(*value, 0) {
			return savedMCPServer{}, errMCPServerInput
		}
		if value == nil {
			delete(mount.Env, key)
		} else {
			mount.Env[key] = *value
		}
	}
	view.Command, view.URLHost = "", ""
	switch view.Transport {
	case assistantwire.MCPStdio:
		view.Command = assistantwire.MCPCommandLabel(mount.Command)
		if strings.TrimSpace(mount.Command) == "" || strings.ContainsAny(mount.Command, "\x00\r\n") || mount.URL != "" ||
			slices.ContainsFunc(mount.Args, func(arg string) bool { return strings.ContainsRune(arg, 0) }) {
			return savedMCPServer{}, errMCPServerInput
		}
	case assistantwire.MCPHTTP:
		view.URLHost = assistantwire.MCPURLHost(mount.URL)
		u, _ := url.Parse(mount.URL)
		if view.URLHost == "" || u.User != nil || mount.Command != "" || len(mount.Args) != 0 || len(mount.Env) != 0 {
			return savedMCPServer{}, errMCPServerInput
		}
	default:
		return savedMCPServer{}, errMCPServerInput
	}
	view.EnvKeys = slices.Sorted(maps.Keys(mount.Env))
	if view.EnvKeys == nil {
		view.EnvKeys = []string{}
	}
	view.HasSecrets = len(view.EnvKeys) != 0
	plain, err := json.Marshal(mount)
	if err != nil || len(plain) > 16<<10 {
		return savedMCPServer{}, errMCPServerInput
	}
	sealed, err := seal(string(plain))
	return savedMCPServer{View: view, Sealed: sealed}, err
}

func readMCPMount(saved savedMCPServer, open func(string) (string, error), mount *assistantwire.MCPServerMount) error {
	plain, err := open(saved.Sealed)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(plain), mount)
}

func validMCPUpdate(in assistantwire.MCPServerUpdate, extensions []proto.AssistantMCPServer) bool {
	if !validName(in.Name) || in.Name == "." || in.Name == ".." || strings.Contains(in.Name, "__") ||
		compat.IsMCPServer(in.Name) || in.Name == "persona-desktop" || in.Name == "persona-agy" || !in.Enabled.Valid() {
		return false
	}
	switch in.PinMode {
	case "", assistantwire.CapabilityPinDefault, assistantwire.CapabilityPinned, assistantwire.CapabilityFolded:
	default:
		return false
	}
	customFields := in.Transport != "" || in.Command != nil || in.Args != nil || in.URL != nil || in.Env != nil ||
		in.Enabled != assistantwire.MCPServerEnablementUnspecified
	switch in.Source {
	case assistantwire.MCPServerCustom:
		return in.ExtensionID == "" && (!in.Delete || !customFields && in.PinMode == "")
	case assistantwire.MCPServerExtension:
		return !in.Delete && !customFields && in.PinMode != "" && slices.ContainsFunc(extensions, func(s proto.AssistantMCPServer) bool {
			return s.ID == in.Name && wireids.ExtensionID(s.Plugin) == in.ExtensionID
		})
	default:
		return false
	}
}

// MCPMounts opens only the enabled servers that are mounted automatically on the supported assistant runtime.
func (c *Component) MCPMounts(ctx context.Context, open func(string) (string, error)) assistantwire.AssistantMCPMounts {
	raw, err := c.readMCPServers(ctx)
	if err != nil {
		return assistantwire.AssistantMCPMounts{}
	}
	state, err := decodeMCPServers(raw)
	if err != nil {
		return assistantwire.AssistantMCPMounts{}
	}
	overrides, _ := c.readPins(ctx)
	var out assistantwire.AssistantMCPMounts
	for _, pin := range state.ExtensionPins {
		if cmp.Or(overrides.mcpOverride(pin.Name), pin.Mode) == assistantwire.CapabilityFolded {
			out.ExtensionPins = append(out.ExtensionPins, pin)
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(overrides), comparePins) {
		if key.kind == assistantwire.CapabilityMCPServer && key.scene == "*" && overrides[key] == assistantwire.CapabilityFolded {
			out.ExtensionPins = append(out.ExtensionPins, assistantwire.ExtensionMCPPin{Name: key.name, Mode: assistantwire.CapabilityFolded})
		}
	}
	var mountedNames []string
	for _, name := range slices.Sorted(maps.Keys(state.Custom)) {
		saved := state.Custom[name]
		if !saved.View.Enabled || cmp.Or(overrides.mcpOverride(name), saved.View.PinMode) == assistantwire.CapabilityFolded {
			continue
		}
		var mount assistantwire.MCPServerMount
		if err := readMCPMount(saved, open, &mount); err == nil {
			out.Servers = append(out.Servers, mount)
			mountedNames = append(mountedNames, name)
		} else {
			c.logf("assistant: could not open a configured MCP server")
		}
	}
	if len(out.Servers)+len(out.ExtensionPins) != 0 {
		selection, _ := json.Marshal([]any{mountedNames, out.ExtensionPins})
		sum := sha256.Sum256(append(raw, selection...)) // Hash the sealed setting and the effective mount selection.
		out.Revision = hex.EncodeToString(sum[:16])
	}
	return out
}
