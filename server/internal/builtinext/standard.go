package builtinext

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/moduleswitch"
)

type StandardExtension = struct {
	Module                string
	Subcommand            string
	Summary               string
	Manifest              []byte
	Locales               map[string][]byte
	Run                   Program
	EnabledByDefault      bool
	DisableBuiltinHandoff bool
	// AutoHandoff opts this extension in to the hub's automatic, unattended
	// built-in-to-official-market handoff. It is distinct from
	// DisableBuiltinHandoff, which only gates the explicit owner-initiated
	// handoff. Every production extension stays opted out until its own bridge
	// and pilot evidence land.
	AutoHandoff bool
}

var standards []StandardExtension

func RegisterStandard(desc StandardExtension) {
	name := desc.Subcommand
	if strings.TrimSpace(name) == "" || desc.Run == nil {
		panic("builtinext: a standard extension needs a subcommand and runner")
	}
	AddProgram(desc.Module, name, desc.Summary, desc.Run)
	standards = append(standards, desc)
	if desc.Module != "" {
		moduleswitch.Provided("builtinext.RegisterStandard", desc.Module, func(switches moduleswitch.Set) bool {
			return slices.ContainsFunc(StandardExtensions(switches), func(active StandardExtension) bool {
				return active.Subcommand == name
			})
		})
	}
}

func StandardExtensions(switches moduleswitch.Set) []StandardExtension {
	var active []StandardExtension
	for _, desc := range standards {
		if !ProgramOff(switches, desc.Subcommand) {
			active = append(active, desc)
		}
	}
	return active
}
