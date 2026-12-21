package settings

import (
	"cmp"
	"reflect"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type origin struct{ kind uint8 }

var (
	// The zero origin is the hub.
	manager  = origin{1}
	builtin  = origin{2}
	explicit = origin{3}
)

type explanation struct {
	machine, launcher, notes, voice, owner, knowledge, dreaming, batch origin
}

// DomainInputs is the immutable part of one merge used by non-task settings.
// The bus owns the decoded launcher lists. No input points back into the file.
type DomainInputs struct {
	pin                                                   batchPin
	machines                                              []string
	defaults                                              defaults
	why                                                   explanation
	language                                              i18n.Lang
	owner, name                                           string
	standby, drQuarantine, occurrences, kbOff, kbReadOnly bool
	autonomy, reversible, rewindOff, autoMemoryOff        bool
	launchers                                             map[string][]assistantwire.ConfiguredLauncher
}

// A zero-minute pin is distinct from leaving the saved interval in control.
type batchPin struct {
	minutes int
	set     bool
	source  origin
}

type defaults struct {
	dreaming        bool
	batchMinutes    int
	machine         wireids.MachineID
	launcher, notes string
	voice           proto.OutboundVoiceGateMode
}

func domainInputs(h assistantwire.Hello, own ownconfig.Config) DomainInputs {
	p := h.Assistant
	in := DomainInputs{
		machines: slices.Clone(p.Machines), launchers: h.Models.Launchers,
		defaults: defaults{
			machine: wireids.MachineID(p.MachineID), launcher: p.Launcher,
			notes: strings.TrimSpace(h.OwnerNotes), voice: p.OutboundVoiceGate, dreaming: p.MemoryDreaming,
		},
		language: i18n.Lang(h.Locale).Or(i18n.Default), owner: strings.TrimSpace(h.Owner), name: h.AssistantName,
		standby: p.Standby, drQuarantine: p.DRQuarantine, occurrences: h.NotifyOccurrences,
		autonomy: p.InternalFleetAutonomy, reversible: p.AutoApproveReversibleSettings,
		rewindOff: p.AssistantRewindOff, autoMemoryOff: p.AutoMemoryOff,
	}
	if p.SupervisionBatchMinutes != nil {
		in.pin = batchPin{set: true, minutes: *p.SupervisionBatchMinutes}
	}
	if h.KB != nil {
		in.kbOff, in.kbReadOnly = h.KB.Off, !h.KB.Off && h.KB.ReadOnly
	}
	if own.KB != nil {
		in.why.knowledge = manager
	}
	if a := own.Assistant; a != nil {
		if a.Machine != nil && slices.Contains(in.machines, *a.Machine) {
			in.why.machine = manager
		}
		if a.Launcher != nil {
			in.why.launcher = manager
		}
		if a.Notes != nil {
			in.why.notes = manager
		}
		if a.Owner != nil {
			in.why.owner = manager
		}
		if a.MemoryDreaming != nil {
			in.why.dreaming = manager
		}
		if a.SupervisionBatchMinutes != nil {
			in.pin.source = manager
		}
		in.why.voice = manager
	}
	return in
}

// SavedDefaults is the saved non-task projection used during a merge.
type SavedDefaults struct {
	main     wireids.SessionID
	route    wireids.MachineID
	zone     string
	machine  wireids.MachineID
	launcher string
	notes    *string
	voice    *proto.OutboundVoiceGateMode

	dreaming     *bool
	batchMinutes *int
}

func Saved(machine, launcher string, notes *string, voice *proto.OutboundVoiceGateMode) SavedDefaults {
	return SavedDefaults{machine: wireids.MachineID(machine), launcher: launcher, notes: notes, voice: voice}
}

// WithPreferences preserves explicit false and zero as saved choices.
func (s SavedDefaults) WithPreferences(dreaming *bool, batchMinutes *int) SavedDefaults {
	s.dreaming, s.batchMinutes = dreaming, batchMinutes
	return s
}

// WithMain records the remaining non-task profile fields that the hub reads.
// They have no manager override and only change on a new saved value.
func (s SavedDefaults) WithMain(main, route, zone string) SavedDefaults {
	s.main, s.route, s.zone = wireids.SessionID(main), wireids.MachineID(route), zone
	return s
}

func (s SavedDefaults) placement(in DomainInputs) (defaults, explanation) {
	v, why := in.defaults, in.why
	if s.machine != "" && slices.Contains(in.machines, s.machine.String()) {
		v.machine, why.machine = s.machine, explicit
	}
	if s.launcher != "" {
		v.launcher, why.launcher = s.launcher, explicit
	} else if v.launcher == "" {
		v.launcher, why.launcher = "claude", builtin
	}
	return v, why
}

func (s SavedDefaults) resolve(in DomainInputs) (defaults, explanation) {
	v, why := s.placement(in)
	if s.dreaming != nil {
		v.dreaming, why.dreaming = *s.dreaming, explicit
	}
	switch {
	case in.pin.set:
		v.batchMinutes, why.batch = in.pin.minutes, in.pin.source
	case s.batchMinutes != nil:
		v.batchMinutes, why.batch = *s.batchMinutes, explicit
	default:
		why.batch = builtin
	}
	if s.notes != nil {
		v.notes, why.notes = strings.TrimSpace(*s.notes), explicit
	}
	v.voice = outboundvoice.ResolveGateMode(s.voice, v.voice)
	if s.voice != nil && s.voice.Valid() {
		why.voice = explicit
	} else if in.defaults.voice == "" {
		why.voice = builtin
	}
	return v, why
}

// Placement uses the same resolution as a source change, without reading a file.
func Placement(machine, launcher string, p assistantwire.Placement) (string, string) {
	v, _ := Saved(machine, launcher, nil, nil).placement(DomainInputs{
		machines: p.Machines, defaults: defaults{machine: wireids.MachineID(p.MachineID), launcher: p.Launcher},
	})
	return v.machine.String(), v.launcher
}

// SourceChanges names the consumers of the changed projections. The zero
// value has no effects. A view change alone never requests a snapshot.
type SourceChanges struct {
	mcp, placement, pin                                             bool
	view, profile, inventory, language, knowledge, extensions, zone bool
	launchers                                                       []wireids.MachineID
}

func (c SourceChanges) MCP() bool                      { return c.mcp }
func (c SourceChanges) SetupRelays() bool              { return c.placement || len(c.launchers) != 0 }
func (c SourceChanges) SupervisionPin() bool           { return c.pin }
func (c SourceChanges) View() bool                     { return c.view }
func (c SourceChanges) Profile() bool                  { return c.profile }
func (c SourceChanges) Inventory() bool                { return c.inventory }
func (c SourceChanges) Language() bool                 { return c.language }
func (c SourceChanges) Context() bool                  { return c.inventory || c.knowledge || c.zone }
func (c SourceChanges) Extensions() bool               { return c.extensions }
func (c SourceChanges) Launchers() []wireids.MachineID { return c.launchers }

func externalChanges(a, b DomainInputs) SourceChanges {
	c := SourceChanges{pin: a.pin != b.pin, inventory: !slices.Equal(a.machines, b.machines), language: a.language != b.language,
		knowledge: a.kbOff != b.kbOff || a.kbReadOnly != b.kbReadOnly}
	c.extensions = c.inventory || c.knowledge || c.language || a.owner != b.owner ||
		a.standby != b.standby || a.drQuarantine != b.drQuarantine || a.occurrences != b.occurrences
	c.view = c.pin || c.inventory || c.knowledge || c.language || a.owner != b.owner || a.name != b.name ||
		a.autonomy != b.autonomy || a.reversible != b.reversible || a.rewindOff != b.rewindOff || a.autoMemoryOff != b.autoMemoryOff
	for id, list := range a.launchers {
		if id != "" && !reflect.DeepEqual(list, b.launchers[id]) {
			c.launchers = append(c.launchers, wireids.MachineID(id))
		}
	}
	for id := range b.launchers {
		if _, had := a.launchers[id]; id != "" && !had {
			c.launchers = append(c.launchers, wireids.MachineID(id))
		}
	}
	c.view = c.view || len(c.launchers) != 0
	return c
}

// Compare resolves both sides with the same saved choices. A masked change
// does not invalidate a consumer. Only placement reaches Snapshot.Profile.
func Compare(oldInputs, newInputs DomainInputs, saved SavedDefaults) SourceChanges {
	a, b := oldInputs, newInputs
	c := externalChanges(a, b)
	if c.inventory || c.pin || a.defaults != b.defaults || a.why != b.why {
		return c.withProfiles(a, b, saved, saved)
	}
	return c
}

// Compare actual endpoints even when an independent profile edit raced the
// source change. A launcher change alone does not change MCP discovery.
func (c SourceChanges) withProfiles(a, b DomainInputs, previous, saved SavedDefaults) SourceChanges {
	old, was := previous.resolve(a)
	next, now := saved.resolve(b)
	c.zone = previous.zone != saved.zone
	c.placement = old.machine != next.machine || old.launcher != next.launcher
	c.mcp = old.machine != next.machine || previous.main != saved.main ||
		saved.main != "" && cmp.Or(previous.route, old.machine) != cmp.Or(saved.route, next.machine)
	c.profile = c.placement || c.zone || previous.main != saved.main || previous.route != saved.route
	c.view = c.view || c.profile || old != next || was != now
	return c
}
