package hubhealth

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// FormatCapabilityDriftNote renders one report-only fleet capability drift item as a single doctor note line.
func FormatCapabilityDriftNote(item assistantwire.CapabilityDriftItem) string {
	summary := strings.TrimSpace(item.Summary)
	if summary == "" && len(item.Variants) > 0 {
		parts := make([]string, 0, len(item.Variants))
		for _, v := range item.Variants {
			ids := make([]string, len(v.MachineIDs))
			for i, id := range v.MachineIDs {
				ids[i] = string(id)
			}
			parts = append(parts, fmt.Sprintf("%s=[%s]", v.Value, strings.Join(ids, ",")))
		}
		summary = strings.Join(parts, "; ")
	}
	if summary == "" {
		return fmt.Sprintf("%s %s", item.Kind, item.Subject)
	}
	return fmt.Sprintf("%s %s: %s", item.Kind, item.Subject, summary)
}

// ReportDoctorCapabilityDrift renders a strictly report-only fleet capability drift check for `personad hub doctor`.
// By design it never emits a problem line or affects doctor exit status: it only emits ok, or info + note lines.
func ReportDoctorCapabilityDrift(
	drift *assistantwire.FleetCapabilityDriftSummary,
	l i18n.Lang,
	okFn, infoFn func(string, string),
	noteFn func(string),
) {
	if drift == nil {
		return
	}
	item := i18n.T(l, "hub-doctor.item_capability_drift")
	if !drift.Drifted || len(drift.Items) == 0 {
		okFn(item, i18n.T(l, "hub-doctor.capability_drift_ok", i18n.Args{
			"reported": drift.NodesReported,
			"online":   drift.NodesOnline,
		}))
		return
	}
	infoFn(item, i18n.T(l, "hub-doctor.capability_drift_info", i18n.Args{
		"count":    len(drift.Items),
		"reported": drift.NodesReported,
		"online":   drift.NodesOnline,
	}))
	for _, d := range drift.Items {
		noteFn(FormatCapabilityDriftNote(d))
	}
}
