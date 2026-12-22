package larkgate

import "github.com/nwverse/persona/server/internal/moduleswitch"

// ModuleSet returns the active module feature set used to resolve the lark
// module's optional gate rules. The node wires it to its hub feature set; the
// default empty set keeps the engine standalone and core_only-safe.
var ModuleSet = func() moduleswitch.Set { return moduleswitch.Set{} }

func NodeModules() moduleswitch.Set { return ModuleSet() }

// SetModuleSet wires the active feature-set provider (called by node composition).
func SetModuleSet(f func() moduleswitch.Set) {
	if f != nil {
		ModuleSet = f
	}
}
