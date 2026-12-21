//go:build !persona_without_captures && !persona_core_only

package all

func init() { wantModules = append(wantModules, "captures") }
