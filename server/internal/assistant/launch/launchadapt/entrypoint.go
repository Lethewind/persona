package launchadapt

import (
	"github.com/nwverse/persona/server/internal/assistant/launch"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
)

type entryPointVisitor struct{ entry launch.EntryPoint }

func (v *entryPointVisitor) VisitEntryPoint(e launch.EntryPoint) { v.entry = e }

// EntryPointOf returns the optional entry point recorded on a draft. The zero value means the draft recorded none.
func EntryPointOf(d launch.LaunchDraft) launch.EntryPoint {
	var v entryPointVisitor
	d.Accept(&v)
	return v.entry
}

// EntryPointNamed parses a known entry point name for routing classification. It returns the zero value when the
// name is empty or invalid; the caller then fails safe to interactive main work.
func EntryPointNamed(name string) launch.EntryPoint {
	ep, fail := kitoutcome.Unpack(launch.ParseEntryPoint(name))
	if fail != nil {
		return ep // a failed parse carries the documented zero entry point
	}
	return ep
}
