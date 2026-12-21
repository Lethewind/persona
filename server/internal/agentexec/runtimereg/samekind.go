package runtimereg

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// SameKind reports whether a runtime runs only its own launchers
// (caps.same_kind).
func SameKind(capsSameKind bool) bool { return capsSameKind }

// CleanInstead keeps what a runtime says it did not start as asked when well
// formed: a launcher name, an effort of Persona's, a model of bounded length;
// nil when nothing is left. effortValid reports an effort mode accepted by the
// node.
func CleanInstead(in *proto.StartInstead, effortValid func(string) bool, maxModelRunes int) *proto.StartInstead {
	if in == nil {
		return nil
	}
	out := proto.StartInstead{Model: strings.TrimSpace(in.Model)}
	if shellcmd.NameRe.MatchString(in.Launcher) {
		out.Launcher = in.Launcher
	}
	if in.Effort != "" && effortValid(in.Effort) {
		out.Effort = in.Effort
	}
	if r := []rune(out.Model); len(r) > maxModelRunes {
		out.Model = string(r[:maxModelRunes])
	}
	if out == (proto.StartInstead{}) {
		return nil
	}
	return &out
}

// PathWrapperOf reports whether shell is a wrapper script found on PATH for the
// same agent as the runtime launcher of that name.
func PathWrapperOf(shell, runtime proto.Launcher) bool {
	return shell.Source == "path" && shell.Agent != "" && shell.Agent == runtime.Agent
}

// MergeShellLaunchers merges runtime launchers with the login shell's, replacing
// only discovered CLI fallbacks (or path wrappers). An explicit shell launcher
// keeps its name so the form lists it once. It returns the merged list and the
// index of each shell name.
func MergeShellLaunchers(runtime, shell []proto.Launcher) []proto.Launcher {
	names := map[string]int{}
	for i, l := range shell {
		names[l.Name] = i
	}
	out := append([]proto.Launcher(nil), shell...)
	for _, l := range runtime {
		if i, exists := names[l.Name]; exists {
			if shell[i].RuntimeFallback || PathWrapperOf(shell[i], l) {
				out[i] = l
			}
			continue
		}
		out = append(out, l)
	}
	return out
}
