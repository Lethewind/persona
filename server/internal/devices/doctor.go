package devices

import (
	"context"
	"encoding/json"
	"fmt"
	"math"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// enrichDoctor augments a node's node.doctor / node.doctor.fix JSON report with manager-side
// annotations (active session route leases), built-in manager checks (clock skew), and optional
// manager-side health checks (Options.DoctorChecks).
func (m *Machine) enrichDoctor(ctx context.Context, method string, params, out json.RawMessage) json.RawMessage {
	out = m.enrichDoctorRouteLeases(out)
	if len(out) == 0 || m.d == nil {
		return out
	}
	var req struct {
		Fix       bool   `json:"fix"`
		Preflight *bool  `json:"preflight"`
		Locale    string `json:"locale"`
	}
	if len(params) > 0 {
		_ = json.Unmarshal(params, &req)
	}
	// Internal readiness probes set preflight=false solely to read claude-version; skip extra manager checks.
	if req.Preflight != nil && !*req.Preflight {
		return out
	}
	lang := i18n.Resolve(req.Locale).Or(i18n.Default)
	isFix := method == "node.doctor.fix" || req.Fix
	var extra []devicewire.DoctorCheck
	if c, ok := m.clockSkewDoctorCheck(lang); ok {
		extra = append(extra, c)
	}
	if m.d.opts.DoctorChecks != nil {
		extra = append(extra, m.d.opts.DoctorChecks(ctx, m.cfg.ID, lang, isFix)...)
	}
	if len(extra) == 0 {
		return out
	}
	var doc map[string]any
	if json.Unmarshal(out, &doc) != nil {
		return out
	}
	rawChecks, ok := doc["checks"].([]any)
	if !ok {
		return out
	}
	for _, c := range extra {
		if c.Items == nil {
			c.Items = []string{}
		}
		rawChecks = append(rawChecks, c)
		if c.Status == devicewire.DoctorStatusFail {
			doc["ok"] = false
		}
	}
	doc["checks"] = rawChecks
	raw, err := json.Marshal(doc)
	if err != nil {
		return out
	}
	return raw
}

func (m *Machine) clockSkewDoctorCheck(lang i18n.Lang) (devicewire.DoctorCheck, bool) {
	skew, count, ok := m.d.metrics.clockSkew(m.cfg.ID)
	if !ok {
		return devicewire.DoctorCheck{}, false
	}
	rounded := math.Round(skew.Seconds()*10) / 10
	if rounded == 0 {
		rounded = 0
	}
	offset := fmt.Sprintf("%+.1fs", rounded)
	check := devicewire.DoctorCheck{
		Name: "clock-skew", Status: devicewire.DoctorStatusOK,
		Detail: i18n.T(lang, "node-doctor.clock_skew_ok", i18n.Args{"offset": offset}),
		Items:  []string{},
	}
	if count >= 3 && math.Abs(rounded) > clockSkewWarnThreshold.Seconds() {
		check.Status = devicewire.DoctorStatusWarn
		check.Detail = i18n.T(lang, "node-doctor.clock_skew_warn", i18n.Args{"offset": offset})
		check.Hint = i18n.T(lang, "node-doctor.clock_skew_hint")
	}
	return check, true
}
