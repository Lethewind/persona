package compat

import (
	"github.com/nwverse/persona-extensions/extensions/voice/internal/nodeproto"
	"regexp"
	"sync"
)

const (
	Feature             = nodeproto.PersonaContracts
	StateDir            = ".jarvis"
	MCPServer           = "jarvis"
	SettingsTool        = "jarvis_settings"
	VoiceTool           = "ask_jarvis"
	RuntimeProtocol     = "jarvis-runtime.v1"
	NodeUpgrade         = "jarvis-node"
	PushInfo            = "jarvis push v1"
	GrantAAD            = "jarvis relay grant v1"
	ActivityAttributes  = "JarvisActivityAttributes"
	WakeField           = "jarvis_wake"
	StartedField        = "started_by_jarvis"
	DiscoveryService    = "_jarvis-hub._tcp"
	HubService          = "jarvisd"
	HubSocket           = "jarvisd.socket"
	HubLabel            = "com.jarvis.hub"
	NodeLabel           = "com.jarvis.node"
	PortProbeAgent      = "jarvis-ports"
	ResidentNodePattern = "([j]arvisd|[p]ersonad|[p]ersona-node) node --attach"
	DBContainer         = "jarvis-postgres"
	DBVolume            = "jarvis-pgdata"
	DBName              = "jarvis"
	DaemonBinary        = "jarvisd"
	ConnectorBinary     = "jarvis-link"
	// ProductName is the product's name before the cutover, as the prompts of the time wrote it into the
	// conversations' own text. Only for reading such text back (prompts.ParseRelaySource); never product copy.
	ProductName = "Jarvis"
)

func Tool(name string) string {
	if name == SettingsTool {
		return "persona_settings"
	}
	if name == VoiceTool {
		return "ask_persona"
	}
	return name
}

func ContextPattern() string { return `(?:jarvis|persona)-context` }

func ContextNames() []string { return []string{"jarvis-context", "persona-context"} }

// lazy is regexp.MustCompile(src) on first use.
func lazy(src string) func() *regexp.Regexp {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(src) })
}
