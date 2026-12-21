package placement

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ResourceSnapshot couples the public resource row with the device facts needed by dispatch filtering. The device and
// machine stay private: callers receive recommendations, not a mutable copy of the assistant's inventory.
type ResourceSnapshot struct {
	facts                 MachineFacts
	summary               assistantwire.MachineResourceSummary
	device                assistantwire.Device
	machine               *proto.Machine
	dedicatedCapabilities []string
	manifest              *proto.MachineCapabilityManifest
}

// NewResourceSnapshot constructs one machine resource snapshot.
func NewResourceSnapshot(facts MachineFacts, summary assistantwire.MachineResourceSummary, device assistantwire.Device, machine *proto.Machine) ResourceSnapshot {
	return ResourceSnapshot{facts: facts, summary: summary, device: device, machine: machine}
}

// WithDedicatedCapabilities returns a copy of s annotated with normalized dedicated capability tags.
func (s ResourceSnapshot) WithDedicatedCapabilities(caps []string) ResourceSnapshot {
	s.dedicatedCapabilities = admissionline.NormalizeDedicatedCapabilities(caps)
	return s
}

// WithCapabilityManifest returns a copy of s annotated with its cached read-only capability manifest.
func (s ResourceSnapshot) WithCapabilityManifest(m *proto.MachineCapabilityManifest) ResourceSnapshot {
	s.manifest = m
	return s
}

// CapabilityManifest returns the cached read-only capability manifest attached to s, if any.
func (s ResourceSnapshot) CapabilityManifest() *proto.MachineCapabilityManifest { return s.manifest }

// Facts returns the machine's detailed facts for the machines_list tool.
func (s ResourceSnapshot) Facts() MachineFacts { return s.facts }

// Summary returns the machine's public resource summary.
func (s ResourceSnapshot) Summary() assistantwire.MachineResourceSummary { return s.summary }

const machineSilentAfter = 3 * time.Minute

// SilentNode reports a reachable node that has sent no sample for machineSilentAfter, counted from the later of its
// last sample and current connection. A machine that never sampled is not judged.
func SilentNode(d assistantwire.Device, sample *proto.MetricSample, connectedAt, now time.Time) (bool, time.Duration) {
	if !d.Reachable || sample == nil {
		return false, 0
	}
	last := sample.ObservedAt()
	if last.IsZero() {
		return false, 0
	}
	if connectedAt.After(last) {
		last = connectedAt
	}
	silent := now.Sub(last)
	return silent > machineSilentAfter, silent
}

// IsHubMachine applies the inventory's local-kind marker and then the configured hub id for legacy blank kinds.
func IsHubMachine(d assistantwire.Device, m *proto.Machine, hubID string, canonical func(string) string) bool {
	if d.Kind == "local" || (m != nil && m.Kind == "local") {
		return true
	}
	if d.Kind == "" && (m == nil || m.Kind == "") && hubID != "" {
		if canonical == nil {
			return d.ID == hubID
		}
		return canonical(d.ID) == canonical(hubID)
	}
	return false
}

// RecordResourceSample copies one node sample into the detailed and summarized resource views. Unknown, stale and
// ambiguous readings stay unknown rather than becoming zero measurements.
func RecordResourceSample(row *MachineFacts, sum *assistantwire.MachineResourceSummary, d assistantwire.Device, sample *proto.MetricSample, connectedAt time.Time, now time.Time) {
	if sample == nil {
		return
	}
	obs := sample.ObservedAt()
	if obs.IsZero() {
		return
	}
	age := now.Sub(obs).Seconds()
	if age < 0 {
		row.SetSampleAgeSeconds(UnknownFact("sample_clock_in_future"))
		row.SetSampleUnknown("sample_clock_in_future")
		return
	}
	ageVal := age
	row.SetSampleAgeSeconds(KnownFact(ageVal))
	sum.SampleAgeSeconds = &ageVal
	reason := "sample_stale"
	if age <= 30 && d.Reachable {
		reason = "metric_not_reported"
		if !connectedAt.IsZero() && (obs.Before(connectedAt) || sample.ReceivedAt.IsZero() && obs.Unix() <= connectedAt.Unix()) {
			reason = "sample_before_current_connection"
		}
	} else if age <= 30 {
		reason = "connection_not_available"
	}
	row.SetSampleUnknown(reason)
	if reason != "metric_not_reported" {
		return
	}
	if sample.CPU != nil {
		v := *sample.CPU
		row.SetCPUBusyPercent(KnownFact(v))
		sum.CPUBusyPercent = &v
	}
	if sample.Load != nil {
		v := *sample.Load
		row.SetLoad(KnownFact(v))
		sum.Load1M = &v
	}
	if sample.MemTotal > 0 && sample.MemUsed > 0 && sample.MemUsed <= sample.MemTotal {
		avail, total := sample.MemTotal-sample.MemUsed, sample.MemTotal
		row.SetMemoryAvailableBytes(KnownFact(avail))
		sum.MemoryAvailableBytes = &avail
		sum.MemoryTotalBytes = &total
	} else {
		row.SetMemoryAvailableBytes(UnknownFact("memory_measurement_missing_or_ambiguous"))
	}
	if sample.SwapTotal > 0 && sample.SwapUsed >= 0 && sample.SwapUsed <= sample.SwapTotal {
		row.SetSwap(KnownFact(map[string]int64{"used": sample.SwapUsed, "total": sample.SwapTotal}))
	} else {
		row.SetSwap(UnknownFact("swap_measurement_missing_or_ambiguous"))
	}
	if sample.DiskTotal > 0 && sample.DiskUsed > 0 && sample.DiskUsed <= sample.DiskTotal {
		free, total := sample.DiskTotal-sample.DiskUsed, sample.DiskTotal
		row.SetDiskFreeBytes(KnownFact(free))
		sum.DiskFreeBytes = &free
		sum.DiskTotalBytes = &total
	} else {
		row.SetDiskFreeBytes(UnknownFact("disk_measurement_missing_or_ambiguous"))
	}
	if sample.BatteryPercent != nil {
		row.SetBatteryPercent(KnownFact(*sample.BatteryPercent))
		if sample.BatteryCharging != nil {
			row.SetBatteryCharging(KnownFact(*sample.BatteryCharging))
		}
	}
	if sample.TempC != nil {
		row.SetTempC(KnownFact(*sample.TempC))
	}
	sum.RxBytesPerSec, sum.TxBytesPerSec = row.SetNetworkRates(sample.NetRx, sample.NetTx)
}

// ResourceReview is the admission result for one online machine.
type ResourceReview struct {
	headroom   *assistantwire.MachinePlacementHeadroom
	score      *CandidateScore
	exclusions []Hit
}

// NewResourceReview constructs one admission result.
func NewResourceReview(headroom *assistantwire.MachinePlacementHeadroom, score *CandidateScore, exclusions []Hit) ResourceReview {
	return ResourceReview{headroom: headroom, score: score, exclusions: exclusions}
}

// ResourceReviewFunc reads admission state for one online machine without changing it.
type ResourceReviewFunc func(machineID string, workingAgents *int, excludeSpaces bool) ResourceReview

// BuildRecommendationInputs assembles the common resource and admission input used by both ordinary and dispatch
// recommendations. Offline rows never run the admission reviewer.
func BuildRecommendationInputs(snaps []ResourceSnapshot, excludeSpaces bool, review ResourceReviewFunc) []RecommendationInput {
	inputs := make([]RecommendationInput, 0, len(snaps))
	for _, snap := range snaps {
		facts, summary := snap.Facts(), snap.Summary()
		id := facts.ID()
		if facts.State() != "online" {
			inputs = append(inputs, NewRecommendationInput(id, facts.Name(), summary.IsHub, nil, nil, []Hit{NewHit(facts.State(), nil)}))
			continue
		}
		reviewed := review(id, summary.WorkingAgents, excludeSpaces)
		inputs = append(inputs, NewRecommendationInput(id, facts.Name(), summary.IsHub, reviewed.headroom, reviewed.score, reviewed.exclusions))
	}
	return inputs
}

// ApplyGeneralDedicatedIsolation excludes online dedicated computers from general unconstrained machine recommendations
// (where no task capabilities or explicit candidate_machines were provided).
func ApplyGeneralDedicatedIsolation(snaps []ResourceSnapshot, inputs []RecommendationInput) []RecommendationInput {
	out := make([]RecommendationInput, len(inputs))
	for i, in := range inputs {
		out[i] = in
		out[i].exclusions = slices.Clone(in.exclusions)
		if i >= len(snaps) || !recommendationOnline(in) {
			continue
		}
		if key, args, err := admissionline.CheckDedicatedMachine(dispatchMachineLabel(snaps[i].device), snaps[i].dedicatedCapabilities, nil); err != nil {
			out[i].exclusions = append(out[i].exclusions, NewHit(key, args))
			out[i].score = nil
		}
	}
	return out
}
