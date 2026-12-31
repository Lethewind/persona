package placement

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"

	"github.com/nwverse/persona/server/internal/modelretry/httpstatus"
	"github.com/nwverse/persona/server/internal/proto"
)

// MachineFact makes unknown distinct from a measured zero, with a reason the model can relay. Its JSON is
// {"value": …, "reason": …}: value null when unknown, reason left out when empty.
type MachineFact struct {
	value  any
	reason string
}

// machineFactJSON is MachineFact's JSON shape, the struct it was before its fields went private.
type machineFactJSON struct {
	Value  any    `json:"value"`
	Reason string `json:"reason,omitempty"`
}

// KnownFact wraps a measured machine fact value.
func KnownFact(v any) MachineFact { return MachineFact{value: v} }

// UnknownFact marks an unavailable machine fact with a machine-readable reason.
func UnknownFact(reason string) MachineFact { return MachineFact{reason: reason} }

// ExplainedFact is a known value with the reason behind it (secret_fill false, and why).
func ExplainedFact(v any, reason string) MachineFact { return MachineFact{value: v, reason: reason} }

// Value is the measured value; nil when unknown.
func (f MachineFact) Value() any { return f.value }

// Reason is why the value is unknown or what it means; empty for a plain measurement.
func (f MachineFact) Reason() string { return f.reason }

// MarshalJSON writes the same bytes the exported-field struct did.
func (f MachineFact) MarshalJSON() ([]byte, error) {
	return marshalJSON(machineFactJSON{Value: f.value, Reason: f.reason})
}

// UnmarshalJSON reads what MarshalJSON writes.
func (f *MachineFact) UnmarshalJSON(b []byte) error {
	var j machineFactJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*f = MachineFact{value: j.Value, reason: j.Reason}
	return nil
}

// networkRateFact exposes an existing node rate only when it is a measured, non-negative finite number.
// A missing rate covers a first sample, an older node, or a failed read; an invalid rate is kept distinct.
func networkRateFact(value *float64) (MachineFact, *float64) {
	if value == nil {
		return UnknownFact("network_rate_not_reported"), nil
	}
	if *value < 0 || math.IsNaN(*value) || math.IsInf(*value, 0) {
		return UnknownFact("network_rate_missing_or_ambiguous"), nil
	}
	v := *value
	return KnownFact(v), &v
}

// MachineFacts is the per-machine resource snapshot returned by machines_list. NewMachineFacts starts a row; the
// Set methods fill in what the hub knows about the computer.
type MachineFacts struct {
	id, name, state                                   string
	stateReason, os, cores, cpuBusyPercent, load      MachineFact
	memoryAvailableBytes, swap, diskFreeBytes         MachineFact
	rxBytesPerSec, txBytesPerSec                      MachineFact
	batteryPercent, batteryCharging, tempC            *MachineFact
	sampleAgeSeconds, workingAgents, failingLaunchers MachineFact
	nodeOutdated                                      MachineFact
	secretFill                                        MachineFact // whether browser_run / computer_run may fill secrets there, and if not, why
	browserDesktop                                    *MachineFact
}

// machineFactsJSON is MachineFacts' JSON shape, the struct it was before its fields went private; the field order is
// the order machines_list writes.
type machineFactsJSON struct {
	ID                   string       `json:"id"`
	Name                 string       `json:"name"`
	State                string       `json:"state"`
	StateReason          MachineFact  `json:"state_reason"`
	OS                   MachineFact  `json:"os"`
	Cores                MachineFact  `json:"cores"`
	CPUBusyPercent       MachineFact  `json:"cpu_busy_percent"`
	Load                 MachineFact  `json:"load_1m"`
	MemoryAvailableBytes MachineFact  `json:"memory_available_bytes"`
	Swap                 MachineFact  `json:"swap_bytes"`
	DiskFreeBytes        MachineFact  `json:"disk_free_bytes"`
	RxBytesPerSec        MachineFact  `json:"rx_bytes_per_sec"`
	TxBytesPerSec        MachineFact  `json:"tx_bytes_per_sec"`
	BatteryPercent       *MachineFact `json:"battery_percent,omitempty"`
	BatteryCharging      *MachineFact `json:"battery_charging,omitempty"`
	TempC                *MachineFact `json:"temp_c,omitempty"`
	SampleAgeSeconds     MachineFact  `json:"sample_age_seconds"`
	WorkingAgents        MachineFact  `json:"working_agents"`
	FailingLaunchers     MachineFact  `json:"failing_launchers"`
	NodeOutdated         MachineFact  `json:"node_outdated"`
	SecretFill           MachineFact  `json:"secret_fill"`
	BrowserDesktop       *MachineFact `json:"browser_desktop,omitempty"`
}

// NewMachineFacts starts the row of computer id: pending, with no system, sample, sessions or launcher health
// reported yet, and secretFill as its secret_fill.
func NewMachineFacts(id, name string, secretFill MachineFact) MachineFacts {
	noSample := UnknownFact("sample_not_reported")
	return MachineFacts{id: id, name: name, state: "pending", stateReason: UnknownFact("connection_pending"),
		os: UnknownFact("system_not_reported"), cores: UnknownFact("system_not_reported"),
		cpuBusyPercent: noSample, load: noSample, memoryAvailableBytes: noSample, swap: noSample, diskFreeBytes: noSample,
		rxBytesPerSec: noSample, txBytesPerSec: noSample, sampleAgeSeconds: noSample,
		workingAgents: UnknownFact("connection_not_available"), failingLaunchers: UnknownFact("health_not_available"),
		nodeOutdated: UnknownFact("connection_not_available"), secretFill: secretFill}
}

// SetState records the connection state (pending, online, offline, unresponsive) and why.
func (m *MachineFacts) SetState(state string, reason MachineFact) {
	m.state, m.stateReason = state, reason
}

// SetOS records the operating system.
func (m *MachineFacts) SetOS(f MachineFact) { m.os = f }

// SetCores records the core count.
func (m *MachineFacts) SetCores(f MachineFact) { m.cores = f }

// SetNodeOutdated records whether the computer's node is older than the hub's.
func (m *MachineFacts) SetNodeOutdated(f MachineFact) { m.nodeOutdated = f }

// SetSampleAgeSeconds records how old the latest resource sample is.
func (m *MachineFacts) SetSampleAgeSeconds(f MachineFact) { m.sampleAgeSeconds = f }

// SetSampleUnknown marks every sampled metric (CPU, load, memory, swap, disk, network) unknown for reason.
func (m *MachineFacts) SetSampleUnknown(reason string) {
	f := UnknownFact(reason)
	m.cpuBusyPercent, m.load, m.memoryAvailableBytes, m.swap, m.diskFreeBytes, m.rxBytesPerSec, m.txBytesPerSec = f, f, f, f, f, f, f
}

// SetCPUBusyPercent records the CPU use.
func (m *MachineFacts) SetCPUBusyPercent(f MachineFact) { m.cpuBusyPercent = f }

// SetLoad records the one-minute load average.
func (m *MachineFacts) SetLoad(f MachineFact) { m.load = f }

// SetMemoryAvailableBytes records the free memory.
func (m *MachineFacts) SetMemoryAvailableBytes(f MachineFact) { m.memoryAvailableBytes = f }

// SetSwap records the swap use.
func (m *MachineFacts) SetSwap(f MachineFact) { m.swap = f }

// SetDiskFreeBytes records the free disk.
func (m *MachineFacts) SetDiskFreeBytes(f MachineFact) { m.diskFreeBytes = f }

// SetBatteryPercent records the battery level; a row without one leaves battery_percent out.
func (m *MachineFacts) SetBatteryPercent(f MachineFact) { m.batteryPercent = &f }

// SetBatteryCharging records whether the battery charges; a row without it leaves battery_charging out.
func (m *MachineFacts) SetBatteryCharging(f MachineFact) { m.batteryCharging = &f }

// SetTempC records the temperature; a row without one leaves temp_c out.
func (m *MachineFacts) SetTempC(f MachineFact) { m.tempC = &f }

// SetNetworkRates records the node's receive and send rates and returns the ones that are measured (nil otherwise).
func (m *MachineFacts) SetNetworkRates(rx, tx *float64) (rxMeasured, txMeasured *float64) {
	m.rxBytesPerSec, rxMeasured = networkRateFact(rx)
	m.txBytesPerSec, txMeasured = networkRateFact(tx)
	return rxMeasured, txMeasured
}

// SetWorkingAgents records how many Agents are working there.
func (m *MachineFacts) SetWorkingAgents(f MachineFact) { m.workingAgents = f }

// SetFailingLaunchers records the launchers whose health checks fail there.
func (m *MachineFacts) SetFailingLaunchers(f MachineFact) { m.failingLaunchers = f }

// SetBrowserDesktop records the macOS browser console desktop state when reported; absent rows leave browser_desktop out.
func (m *MachineFacts) SetBrowserDesktop(f MachineFact) { m.browserDesktop = &f }

// ID is the computer's id.
func (m MachineFacts) ID() string { return m.id }

// Name is the computer's name.
func (m MachineFacts) Name() string { return m.name }

// State is the connection state: pending, online, offline or unresponsive.
func (m MachineFacts) State() string { return m.state }

// StateReason is why the computer is in its state.
func (m MachineFacts) StateReason() MachineFact { return m.stateReason }

// OS is the operating system.
func (m MachineFacts) OS() MachineFact { return m.os }

// Cores is the core count.
func (m MachineFacts) Cores() MachineFact { return m.cores }

// CPUBusyPercent is the CPU use.
func (m MachineFacts) CPUBusyPercent() MachineFact { return m.cpuBusyPercent }

// MemoryAvailableBytes is the free memory.
func (m MachineFacts) MemoryAvailableBytes() MachineFact { return m.memoryAvailableBytes }

// Swap is the swap use.
func (m MachineFacts) Swap() MachineFact { return m.swap }

// DiskFreeBytes is the free disk.
func (m MachineFacts) DiskFreeBytes() MachineFact { return m.diskFreeBytes }

// RxBytesPerSec is the receive rate.
func (m MachineFacts) RxBytesPerSec() MachineFact { return m.rxBytesPerSec }

// TxBytesPerSec is the send rate.
func (m MachineFacts) TxBytesPerSec() MachineFact { return m.txBytesPerSec }

// SampleAgeSeconds is how old the latest resource sample is.
func (m MachineFacts) SampleAgeSeconds() MachineFact { return m.sampleAgeSeconds }

// WorkingAgents is how many Agents are working there.
func (m MachineFacts) WorkingAgents() MachineFact { return m.workingAgents }

// FailingLaunchers is the launchers whose health checks fail there.
func (m MachineFacts) FailingLaunchers() MachineFact { return m.failingLaunchers }

// NodeOutdated is whether the computer's node is older than the hub's.
func (m MachineFacts) NodeOutdated() MachineFact { return m.nodeOutdated }

// BatteryPercent is the battery level; nil when the computer reports none.
func (m MachineFacts) BatteryPercent() *MachineFact { return m.batteryPercent }

// BatteryCharging is whether the battery charges; nil when the computer reports none.
func (m MachineFacts) BatteryCharging() *MachineFact { return m.batteryCharging }

// TempC is the temperature; nil when the computer reports none.
func (m MachineFacts) TempC() *MachineFact { return m.tempC }

// BrowserDesktop is the macOS browser console desktop state; nil when unreported or not applicable.
func (m MachineFacts) BrowserDesktop() *MachineFact { return m.browserDesktop }

// MarshalJSON writes the same bytes the exported-field struct did.
func (m MachineFacts) MarshalJSON() ([]byte, error) {
	return marshalJSON(machineFactsJSON{ID: m.id, Name: m.name, State: m.state, StateReason: m.stateReason, OS: m.os,
		Cores: m.cores, CPUBusyPercent: m.cpuBusyPercent, Load: m.load, MemoryAvailableBytes: m.memoryAvailableBytes,
		Swap: m.swap, DiskFreeBytes: m.diskFreeBytes, RxBytesPerSec: m.rxBytesPerSec, TxBytesPerSec: m.txBytesPerSec,
		BatteryPercent: m.batteryPercent, BatteryCharging: m.batteryCharging, TempC: m.tempC,
		SampleAgeSeconds: m.sampleAgeSeconds, WorkingAgents: m.workingAgents, FailingLaunchers: m.failingLaunchers,
		NodeOutdated: m.nodeOutdated, SecretFill: m.secretFill, BrowserDesktop: m.browserDesktop})
}

// UnmarshalJSON reads what MarshalJSON writes.
func (m *MachineFacts) UnmarshalJSON(b []byte) error {
	var j machineFactsJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*m = MachineFacts{id: j.ID, name: j.Name, state: j.State, stateReason: j.StateReason, os: j.OS, cores: j.Cores,
		cpuBusyPercent: j.CPUBusyPercent, load: j.Load, memoryAvailableBytes: j.MemoryAvailableBytes, swap: j.Swap,
		diskFreeBytes: j.DiskFreeBytes, rxBytesPerSec: j.RxBytesPerSec, txBytesPerSec: j.TxBytesPerSec,
		batteryPercent: j.BatteryPercent, batteryCharging: j.BatteryCharging, tempC: j.TempC,
		sampleAgeSeconds: j.SampleAgeSeconds, workingAgents: j.WorkingAgents, failingLaunchers: j.FailingLaunchers,
		nodeOutdated: j.NodeOutdated, secretFill: j.SecretFill, browserDesktop: j.BrowserDesktop}
	return nil
}

// marshalJSON encodes v like json.Marshal but leaves <, > and & unescaped: the caller's encoder escapes a
// Marshaler's output by its own setting, so the bytes match what it wrote for the plain structs either way.
func marshalJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// ConnectionReason follows the same categories as the machine page; unknown errors are not guessed.
func ConnectionReason(err string) string {
	if httpstatus.Has(err, "401", "403") {
		return "authentication"
	}
	t := strings.ToLower(err)
	for _, group := range []struct {
		name  string
		terms []string
	}{
		{"authentication", []string{"permission denied", "publickey", "authentication", "unauthorized", "unauthorised", "invalid token", "invalid_token", "forbidden", "host key verification", "access denied"}},
		{"version", []string{"version mismatch", "protocol version", "unknown method", "incompatible"}},
		{"timeout", []string{"timed out", "timeout", "deadline exceeded", "no pong"}},
		{"unreachable", []string{"refused", "no route", "unreachable", "could not resolve", "no such host", "network is", "connection reset", "connection closed", "connection lost", "broken pipe", "eof", "node exited", "waiting for", "lookup ", "dial "}},
	} {
		for _, term := range group.terms {
			if strings.Contains(t, term) {
				return group.name
			}
		}
	}
	return "unknown"
}

// PlatformOS returns the normalized lowercase OS name reported for machine m.
func PlatformOS(m *proto.Machine) string {
	if m == nil {
		return ""
	}
	if m.System != nil && strings.TrimSpace(m.System.OS) != "" {
		return strings.ToLower(strings.TrimSpace(m.System.OS))
	}
	return strings.ToLower(strings.TrimSpace(m.OS))
}

// MachineOSFromDevices resolves the normalized lowercase OS name for machineID from a fleet resource source.
func MachineOSFromDevices(devs interface {
	MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool)
}, machineID string) string {
	if devs == nil || machineID == "" {
		return ""
	}
	m, _, _ := devs.MachineResources(machineID)
	return PlatformOS(m)
}

// PlatformArch returns the normalized lowercase architecture reported for machine m.
func PlatformArch(m *proto.Machine) string {
	if m == nil {
		return ""
	}
	if m.System != nil && strings.TrimSpace(m.System.Arch) != "" {
		return strings.ToLower(strings.TrimSpace(m.System.Arch))
	}
	return strings.ToLower(strings.TrimSpace(m.Arch))
}

// ResolveWorkingCount picks the active working-agent count for headroom scoring while respecting
// extension privacy-space isolation.
func ResolveWorkingCount(summaryWorking *int, fleetWorking int, hasFleetWorking bool, claudeProcs *int, excludeSpaces bool) *int {
	var workingPtr *int
	switch {
	case excludeSpaces && summaryWorking != nil:
		w := *summaryWorking
		workingPtr = &w
	case !excludeSpaces:
		if hasFleetWorking {
			w := fleetWorking
			workingPtr = &w
		} else if summaryWorking != nil {
			w := *summaryWorking
			workingPtr = &w
		}
	}
	if !excludeSpaces && workingPtr == nil && claudeProcs != nil {
		w := max(*claudeProcs, 0)
		workingPtr = &w
	}
	return workingPtr
}
