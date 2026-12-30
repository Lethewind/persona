package spendcap_test

// Property tests for the spending cap Limiter (Refs #40625).
//
// The suite compares the real Limiter against an independent reference model
// over random operation sequences, then checks semantic invariants that do not
// depend on the model: admission decisions at cap boundaries, in-flight slot
// accounting, timezone and DST rollover boundaries, reset and restart
// non-resurrection, flush generation monotonicity and idempotence, breach
// notification dedup, and bounded concurrent interleaving under -race.
//
// Every generated branch is reachable and failure-closed through explicit hit
// counts from deterministic witnesses; no test calls t.Skip. On a rapid
// failure the engine prints the exact -run and -rapid.seed flags to reproduce
// the minimized counterexample.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
	"pgregory.net/rapid"
)

const (
	rapidTestModelA = "rapid-model-a"
	rapidTestModelB = "rapid-model-b"
	rapidUnpriced   = "rapid-unpriced"
	rapidPersistGap = 365 * 24 * time.Hour
)

func rapidTestModelPrice() *proto.ModelPrice {
	cr := 0.30
	cw := 3.75
	cw1h := 6.00
	return &proto.ModelPrice{Input: 3.00, Output: 15.00, CacheRead: &cr, CacheWrite: &cw, CacheWrite1h: &cw1h}
}

func rapidTestPricer(model string) *proto.ModelPrice {
	switch model {
	case rapidTestModelA, rapidTestModelB:
		return rapidTestModelPrice()
	default:
		return nil
	}
}

func rapidFirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func rapidLoadLocation(tb rapid.TB, name string) *time.Location {
	tb.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		tb.Fatalf("load location %s: %v", name, err)
	}
	return loc
}

func rapidFloat(v float64) *float64 { return &v }
func rapidInt64(v int64) *int64     { return &v }

func rapidMustPolicy(p assistantwire.SpendingCapPolicy) assistantwire.SpendingCapPolicy {
	normalized, err := spendcap.ValidatePolicy(p)
	if err != nil {
		panic("invalid test policy: " + err.Error())
	}
	return normalized
}

func rapidPolicy(enabled bool, action string, exemptP0 bool, daily, monthly assistantwire.SpendingCapWindowConfig) assistantwire.SpendingCapPolicy {
	return rapidMustPolicy(assistantwire.SpendingCapPolicy{
		Enabled: enabled, Action: action, ExemptP0: exemptP0, Daily: daily, Monthly: monthly,
	})
}

func rapidClonePolicy(p assistantwire.SpendingCapPolicy) assistantwire.SpendingCapPolicy {
	out := p
	out.Daily = rapidCloneWindowConfig(p.Daily)
	out.Monthly = rapidCloneWindowConfig(p.Monthly)
	return out
}

func rapidCloneWindowConfig(w assistantwire.SpendingCapWindowConfig) assistantwire.SpendingCapWindowConfig {
	var out assistantwire.SpendingCapWindowConfig
	if w.MaxCostUSD != nil {
		out.MaxCostUSD = rapidFloat(*w.MaxCostUSD)
	}
	if w.MaxTokens != nil {
		out.MaxTokens = rapidInt64(*w.MaxTokens)
	}
	if w.MaxCalls != nil {
		out.MaxCalls = rapidInt64(*w.MaxCalls)
	}
	return out
}

func rapidApproxEqual(a, b float64) bool {
	if math.IsNaN(a) || math.IsNaN(b) {
		return false
	}
	scale := max(1.0, math.Abs(a), math.Abs(b))
	return math.Abs(a-b) <= 1e-9*scale
}

func rapidLocalDateStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	y, m, d := time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	ty, tm, td := t.Date()
	if ty != y || tm != m || td != d {
		target := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		got := time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC)
		start, end := t.ZoneBounds()
		if got.Before(target) && !end.IsZero() {
			return end.In(loc)
		}
		if got.After(target) && !start.IsZero() {
			sy, sm, sd := start.In(loc).Date()
			if !time.Date(sy, sm, sd, 0, 0, 0, 0, time.UTC).Before(target) {
				return start.In(loc)
			}
		}
		return t
	}
	if start, _ := t.ZoneBounds(); !start.IsZero() {
		sy, sm, sd := start.In(loc).Date()
		if sy == y && sm == m && sd == d {
			prev := start.Add(-time.Nanosecond).In(loc)
			if py, pm, pd := prev.Date(); py == y && pm == m && pd == d {
				_, prevOff := prev.Zone()
				_, curOff := t.Zone()
				if earlier := t.Add(time.Duration(curOff-prevOff) * time.Second); earlier.Year() == y && earlier.Month() == m && earlier.Day() == d {
					return earlier
				}
			}
		}
	}
	return t
}

func rapidDailyBounds(now time.Time, loc *time.Location) (time.Time, time.Time) {
	y, m, d := now.In(loc).Date()
	return rapidLocalDateStart(y, m, d, loc), rapidLocalDateStart(y, m, d+1, loc)
}

func rapidMonthlyBounds(now time.Time, loc *time.Location) (time.Time, time.Time) {
	y, m, _ := now.In(loc).Date()
	return rapidLocalDateStart(y, m, 1, loc), rapidLocalDateStart(y, m+1, 1, loc)
}

func rapidNormalizeSafety(mode assistantwire.BudgetMode, maxCostUSD float64) (assistantwire.BudgetMode, float64) {
	switch strings.ToLower(strings.TrimSpace(string(mode))) {
	case string(assistantwire.BudgetModeEnforce):
		mode = assistantwire.BudgetModeEnforce
	case string(assistantwire.BudgetModeOff):
		mode = assistantwire.BudgetModeOff
	default:
		mode = assistantwire.BudgetModeShadow
	}
	if math.IsNaN(maxCostUSD) || math.IsInf(maxCostUSD, 0) || maxCostUSD < 0 {
		maxCostUSD = 0
	}
	return mode, maxCostUSD
}

// rapidModelCost is an independent implementation of the documented USD
// estimate used by the reference model.
func rapidModelCost(price *proto.ModelPrice, input, output, cacheRead, cacheWrite, cacheWrite1h int64) float64 {
	if price == nil {
		return 0
	}
	inTok := max(input, 0)
	outTok := max(output, 0)
	crTok := max(cacheRead, 0)
	cwTok := max(cacheWrite, 0)
	cw1h := min(max(cacheWrite1h, 0), cwTok)
	cw5m := cwTok - cw1h

	rate := func(v float64) float64 {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return 0
		}
		return v
	}
	optRate := func(p *float64) float64 {
		if p == nil {
			return 0
		}
		return rate(*p)
	}
	inRate := rate(price.Input)
	outRate := rate(price.Output)
	crRate := optRate(price.CacheRead)
	cw5mRate := optRate(price.CacheWrite)
	cw1hRate := optRate(price.CacheWrite1h)
	if cw1hRate == 0 {
		cw1hRate = cw5mRate
	}
	cost := (float64(inTok)*inRate +
		float64(outTok)*outRate +
		float64(crTok)*crRate +
		float64(cw5m)*cw5mRate +
		float64(cw1h)*cw1hRate) / 1_000_000
	if math.IsNaN(cost) || math.IsInf(cost, 0) || cost < 0 {
		return 0
	}
	return cost
}

type rapidModelWindow struct {
	name             string
	periodStart      time.Time
	resetsAt         time.Time
	calls            int64
	modelCalls       int64
	agentRuns        int64
	inputTokens      int64
	outputTokens     int64
	cacheReadTokens  int64
	cacheWriteTokens int64
	totalTokens      int64
	estimatedCostUSD float64
	costComp         float64
	breached         bool
	breachMetric     string
	ownerNotified    bool
	ownerNotifiedAt  *time.Time
	inflightCalls    int64
	inflightGen      uint64
}

func (w *rapidModelWindow) addCost(delta float64) {
	if delta <= 0 || math.IsNaN(delta) || math.IsInf(delta, 0) {
		return
	}
	t := w.estimatedCostUSD + delta
	if math.Abs(w.estimatedCostUSD) >= math.Abs(delta) {
		w.costComp += (w.estimatedCostUSD - t) + delta
	} else {
		w.costComp += (delta - t) + w.estimatedCostUSD
	}
	w.estimatedCostUSD = t
}

func (w rapidModelWindow) costUSD() float64 {
	return w.estimatedCostUSD + w.costComp
}

func rapidCostLimitReached(used, limit float64) bool {
	return used > 0 && limit > 0 && used >= limit*(1-1e-15)
}

func (w rapidModelWindow) snapshot() assistantwire.SpendingCapWindowUsage {
	out := assistantwire.SpendingCapWindowUsage{
		Window:           w.name,
		PeriodStart:      w.periodStart,
		ResetsAt:         w.resetsAt,
		Calls:            w.calls,
		ModelCalls:       w.modelCalls,
		AgentRuns:        w.agentRuns,
		InputTokens:      w.inputTokens,
		OutputTokens:     w.outputTokens,
		CacheReadTokens:  w.cacheReadTokens,
		CacheWriteTokens: w.cacheWriteTokens,
		TotalTokens:      w.totalTokens,
		EstimatedCostUSD: w.costUSD(),
		Breached:         w.breached,
		BreachMetric:     w.breachMetric,
		OwnerNotified:    w.ownerNotified,
	}
	if w.ownerNotifiedAt != nil {
		ts := *w.ownerNotifiedAt
		out.OwnerNotifiedAt = &ts
	}
	return out
}

type rapidModelHandle struct {
	dailyStart         time.Time
	monthlyStart       time.Time
	dailyInflightGen   uint64
	monthlyInflightGen uint64
	source             string
	model              string
}

type rapidExceededView struct {
	window    string
	metric    string
	action    string
	resetsAt  time.Time
	source    string
	usedCost  float64
	limitCost float64
	usedTok   int64
	limitTok  int64
	usedCalls int64
	limitCall int64
}

// rapidModel is an independent reference model of the Limiter semantics.
type rapidModel struct {
	loc             *time.Location
	clock           func() time.Time
	pricer          func(string) *proto.ModelPrice
	policy          assistantwire.SpendingCapPolicy
	daily           rapidModelWindow
	monthly         rapidModelWindow
	bySource        map[string]assistantwire.SpendingCapSourceUsage
	updatedAt       time.Time
	safetyMode      assistantwire.BudgetMode
	safetyDailyUSD  float64
	safetyWouldTrip bool
	safetySince     time.Time
	safetyReason    string
}

func rapidNewModel(now time.Time, loc *time.Location, clock func() time.Time, policy assistantwire.SpendingCapPolicy, safetyMode assistantwire.BudgetMode, safetyUSD float64) *rapidModel {
	mode, usd := rapidNormalizeSafety(safetyMode, safetyUSD)
	m := &rapidModel{
		loc:            loc,
		clock:          clock,
		pricer:         rapidTestPricer,
		policy:         rapidClonePolicy(policy),
		daily:          rapidModelWindow{name: assistantwire.SpendingCapWindowDaily},
		monthly:        rapidModelWindow{name: assistantwire.SpendingCapWindowMonthly},
		bySource:       map[string]assistantwire.SpendingCapSourceUsage{},
		safetyMode:     mode,
		safetyDailyUSD: usd,
	}
	m.rollover(now)
	m.refreshBreach(now)
	m.evalSafety(now)
	m.updatedAt = now
	return m
}

func (m *rapidModel) clearSafety() {
	m.safetyWouldTrip, m.safetySince, m.safetyReason = false, time.Time{}, ""
}

func (m *rapidModel) evalSafety(now time.Time) bool {
	if m.policy.Enabled || m.safetyMode == assistantwire.BudgetModeOff || m.safetyDailyUSD <= 0 ||
		!rapidCostLimitReached(m.daily.costUSD(), m.safetyDailyUSD) {
		m.clearSafety()
		return false
	}
	just := !m.safetyWouldTrip
	m.safetyWouldTrip = true
	if m.safetySince.IsZero() {
		m.safetySince = now.UTC()
	}
	m.safetyReason = string(m.safetyMode) + ":" + assistantwire.SpendingCapMetricCostUSD
	return just
}

func (m *rapidModel) rollover(now time.Time) {
	dStart, dEnd := rapidDailyBounds(now, m.loc)
	if m.daily.periodStart.IsZero() || !now.Before(m.daily.resetsAt) || !m.daily.periodStart.Equal(dStart) {
		inflightGen := m.daily.inflightGen + 1
		m.daily = rapidModelWindow{name: assistantwire.SpendingCapWindowDaily, periodStart: dStart, resetsAt: dEnd, inflightGen: inflightGen}
		m.clearSafety()
		clear(m.bySource)
	}
	mStart, mEnd := rapidMonthlyBounds(now, m.loc)
	if m.monthly.periodStart.IsZero() || !now.Before(m.monthly.resetsAt) || !m.monthly.periodStart.Equal(mStart) {
		inflightGen := m.monthly.inflightGen + 1
		m.monthly = rapidModelWindow{name: assistantwire.SpendingCapWindowMonthly, periodStart: mStart, resetsAt: mEnd, inflightGen: inflightGen}
	}
}

func (m *rapidModel) checkExceeded(w *rapidModelWindow, cfg assistantwire.SpendingCapWindowConfig, includeInflight bool) (string, bool) {
	if cfg.MaxCostUSD != nil && *cfg.MaxCostUSD > 0 && rapidCostLimitReached(w.costUSD(), *cfg.MaxCostUSD) {
		return assistantwire.SpendingCapMetricCostUSD, true
	}
	if cfg.MaxTokens != nil && *cfg.MaxTokens > 0 && w.totalTokens >= *cfg.MaxTokens {
		return assistantwire.SpendingCapMetricTokens, true
	}
	calls := w.calls
	if includeInflight {
		calls += w.inflightCalls
	}
	if cfg.MaxCalls != nil && *cfg.MaxCalls > 0 && calls >= *cfg.MaxCalls {
		return assistantwire.SpendingCapMetricCalls, true
	}
	return "", false
}

func (m *rapidModel) refreshBreach(now time.Time) {
	refresh := func(w *rapidModelWindow, cfg assistantwire.SpendingCapWindowConfig) {
		if !m.policy.Enabled {
			w.breached, w.breachMetric = false, ""
			return
		}
		metric, exceeded := m.checkExceeded(w, cfg, false)
		w.breached, w.breachMetric = exceeded, metric
	}
	refresh(&m.daily, m.policy.Daily)
	refresh(&m.monthly, m.policy.Monthly)
}

func (m *rapidModel) buildExceeded(w *rapidModelWindow, cfg assistantwire.SpendingCapWindowConfig, metric, action, source string) *rapidExceededView {
	v := &rapidExceededView{
		window:    w.name,
		metric:    metric,
		action:    rapidFirstNonEmpty(action, assistantwire.SpendingCapActionStop),
		resetsAt:  w.resetsAt,
		source:    source,
		usedCost:  w.costUSD(),
		usedTok:   w.totalTokens,
		usedCalls: w.calls,
	}
	if cfg.MaxCostUSD != nil {
		v.limitCost = *cfg.MaxCostUSD
	}
	if cfg.MaxTokens != nil {
		v.limitTok = *cfg.MaxTokens
	}
	if cfg.MaxCalls != nil {
		v.limitCall = *cfg.MaxCalls
	}
	return v
}

func (m *rapidModel) buildNotice(w *rapidModelWindow, cfg assistantwire.SpendingCapWindowConfig, metric, source string) assistantwire.SpendingCapNotice {
	n := assistantwire.SpendingCapNotice{
		Window:      w.name,
		PeriodStart: w.periodStart,
		ResetsAt:    w.resetsAt,
		Metric:      metric,
		Action:      rapidFirstNonEmpty(m.policy.Action, assistantwire.SpendingCapActionStop),
		UsedCostUSD: w.costUSD(),
		UsedTokens:  w.totalTokens,
		UsedCalls:   w.calls,
		Source:      source,
	}
	if cfg.MaxCostUSD != nil {
		n.LimitCostUSD = *cfg.MaxCostUSD
	}
	if cfg.MaxTokens != nil {
		n.LimitTokens = *cfg.MaxTokens
	}
	if cfg.MaxCalls != nil {
		n.LimitCalls = *cfg.MaxCalls
	}
	return n
}

func (m *rapidModel) admit(now time.Time, priority, source string) (*rapidExceededView, []assistantwire.SpendingCapNotice) {
	if !m.policy.Enabled {
		m.evalSafety(now)
		if m.safetyWouldTrip && m.safetyMode == assistantwire.BudgetModeEnforce && priority != assistantwire.SpendingCapPriorityP0 {
			capUSD := m.safetyDailyUSD
			cfg := assistantwire.SpendingCapWindowConfig{MaxCostUSD: &capUSD}
			return m.buildExceeded(&m.daily, cfg, assistantwire.SpendingCapMetricCostUSD, assistantwire.SpendingCapActionStop, source), nil
		}
		return nil, nil
	}
	m.clearSafety()
	var notices []assistantwire.SpendingCapNotice
	var firstErr *rapidExceededView
	eval := func(w *rapidModelWindow, cfg assistantwire.SpendingCapWindowConfig) {
		if metric, exceeded := m.checkExceeded(w, cfg, false); exceeded {
			w.breached = true
			w.breachMetric = rapidFirstNonEmpty(w.breachMetric, metric)
			if !w.ownerNotified {
				ts := now.UTC()
				w.ownerNotified = true
				w.ownerNotifiedAt = &ts
				notices = append(notices, m.buildNotice(w, cfg, metric, source))
			}
			if firstErr == nil {
				firstErr = m.buildExceeded(w, cfg, metric, m.policy.Action, source)
			}
			return
		}
		if metric, exceeded := m.checkExceeded(w, cfg, true); exceeded && firstErr == nil {
			firstErr = m.buildExceeded(w, cfg, metric, m.policy.Action, source)
		}
	}
	eval(&m.daily, m.policy.Daily)
	eval(&m.monthly, m.policy.Monthly)
	if firstErr == nil {
		return nil, notices
	}
	if m.policy.Action == assistantwire.SpendingCapActionWarnOnly {
		return nil, notices
	}
	if m.policy.ExemptP0 && priority == assistantwire.SpendingCapPriorityP0 {
		return nil, notices
	}
	return firstErr, notices
}

func (m *rapidModel) checkPostRecord(now time.Time, source string) ([]assistantwire.SpendingCapNotice, bool) {
	if !m.policy.Enabled {
		return nil, m.evalSafety(now)
	}
	m.clearSafety()
	var notices []assistantwire.SpendingCapNotice
	var newly bool
	check := func(w *rapidModelWindow, cfg assistantwire.SpendingCapWindowConfig) {
		metric, exceeded := m.checkExceeded(w, cfg, false)
		if !exceeded {
			return
		}
		newly = newly || !w.breached
		w.breached = true
		w.breachMetric = rapidFirstNonEmpty(w.breachMetric, metric)
		if !w.ownerNotified {
			ts := now.UTC()
			w.ownerNotified = true
			w.ownerNotifiedAt = &ts
			notices = append(notices, m.buildNotice(w, cfg, metric, source))
		}
	}
	check(&m.daily, m.policy.Daily)
	check(&m.monthly, m.policy.Monthly)
	return notices, newly
}

func (m *rapidModel) recordModel(now time.Time, modelName, source string, usage aiwire.Usage) ([]assistantwire.SpendingCapNotice, float64) {
	inTok := max(int64(usage.InputTokens), 0)
	outTok := max(int64(usage.OutputTokens), 0)
	crTok := max(int64(usage.CacheReadInputTokens), 0)
	cwTok := max(int64(usage.CacheCreationInputTokens), 0)
	total := inTok + outTok + crTok + cwTok
	var price *proto.ModelPrice
	if modelName != "" {
		price = m.pricer(modelName)
	}
	cost := rapidModelCost(price, inTok, outTok, crTok, cwTok, 0)
	add := func(w *rapidModelWindow) {
		w.calls++
		w.modelCalls++
		w.inputTokens += inTok
		w.outputTokens += outTok
		w.cacheReadTokens += crTok
		w.cacheWriteTokens += cwTok
		w.totalTokens += total
		w.addCost(cost)
	}
	add(&m.daily)
	add(&m.monthly)
	s := m.bySource[source]
	s.Calls++
	s.Tokens += total
	s.EstimatedCostUSD += cost
	m.bySource[source] = s
	m.updatedAt = now
	notices, _ := m.checkPostRecord(now, source)
	return notices, cost
}

func (m *rapidModel) recordAgentUsage(now time.Time, modelName, agent string, input, output, cacheRead, cacheWrite, cacheWrite1h int64) []assistantwire.SpendingCapNotice {
	inTok := max(input, 0)
	outTok := max(output, 0)
	crTok := max(cacheRead, 0)
	cwTok := max(cacheWrite, 0)
	cw1h := min(max(cacheWrite1h, 0), cwTok)
	total := inTok + outTok + crTok + cwTok
	if total == 0 {
		return nil
	}
	source := "agent_usage"
	if agent != "" {
		source = "agent:" + agent
	}
	var price *proto.ModelPrice
	if modelName != "" {
		price = m.pricer(modelName)
	}
	cost := rapidModelCost(price, inTok, outTok, crTok, cwTok, cw1h)
	add := func(w *rapidModelWindow) {
		w.inputTokens += inTok
		w.outputTokens += outTok
		w.cacheReadTokens += crTok
		w.cacheWriteTokens += cwTok
		w.totalTokens += total
		w.addCost(cost)
	}
	add(&m.daily)
	add(&m.monthly)
	s := m.bySource[source]
	s.Tokens += total
	s.EstimatedCostUSD += cost
	m.bySource[source] = s
	m.updatedAt = now
	notices, _ := m.checkPostRecord(now, source)
	return notices
}

func (m *rapidModel) begin(now time.Time, priority, source, modelName string) (rapidModelHandle, *rapidExceededView, []assistantwire.SpendingCapNotice) {
	blocked, notices := m.admit(now, priority, source)
	if blocked != nil {
		return rapidModelHandle{}, blocked, notices
	}
	h := rapidModelHandle{
		dailyStart:         m.daily.periodStart,
		monthlyStart:       m.monthly.periodStart,
		dailyInflightGen:   m.daily.inflightGen,
		monthlyInflightGen: m.monthly.inflightGen,
		source:             source,
		model:              modelName,
	}
	m.daily.inflightCalls++
	m.monthly.inflightCalls++
	return h, nil, notices
}

func (m *rapidModel) finish(now time.Time, h rapidModelHandle, resolvedModel string, usage aiwire.Usage, ran bool) ([]assistantwire.SpendingCapNotice, float64) {
	m.rollover(now)
	if m.daily.periodStart.Equal(h.dailyStart) && m.daily.inflightGen == h.dailyInflightGen && m.daily.inflightCalls > 0 {
		m.daily.inflightCalls--
	}
	if m.monthly.periodStart.Equal(h.monthlyStart) && m.monthly.inflightGen == h.monthlyInflightGen && m.monthly.inflightCalls > 0 {
		m.monthly.inflightCalls--
	}
	if !ran {
		return nil, 0
	}
	resolved := rapidFirstNonEmpty(resolvedModel, h.model)
	return m.recordModel(now, resolved, h.source, usage)
}

func (m *rapidModel) checkModelCall(now time.Time, priority, source string) (*rapidExceededView, []assistantwire.SpendingCapNotice) {
	return m.admit(now, priority, source)
}

func (m *rapidModel) recordModelCall(now time.Time, modelName, source string, usage aiwire.Usage) ([]assistantwire.SpendingCapNotice, float64) {
	return m.recordModel(now, modelName, source, usage)
}

func (m *rapidModel) admitAgentRun(now time.Time, priority, attr string) (*rapidExceededView, []assistantwire.SpendingCapNotice) {
	blocked, notices := m.admit(now, priority, attr)
	if blocked != nil {
		return blocked, notices
	}
	m.daily.calls++
	m.daily.agentRuns++
	m.monthly.calls++
	m.monthly.agentRuns++
	s := m.bySource[attr]
	s.Calls++
	m.bySource[attr] = s
	m.updatedAt = now
	post, _ := m.checkPostRecord(now, attr)
	notices = append(notices, post...)
	return nil, notices
}

func (m *rapidModel) setPolicy(now time.Time, p assistantwire.SpendingCapPolicy) {
	m.rollover(now)
	m.policy = rapidClonePolicy(p)
	m.refreshBreach(now)
	m.evalSafety(now)
	m.updatedAt = now
}

func (m *rapidModel) reset(now time.Time, window string) {
	m.rollover(now)
	reset := func(w *rapidModelWindow, start, end time.Time) {
		inflightGen := w.inflightGen + 1
		*w = rapidModelWindow{name: w.name, periodStart: start, resetsAt: end, inflightGen: inflightGen}
	}
	switch window {
	case assistantwire.SpendingCapWindowDaily:
		dStart, dEnd := rapidDailyBounds(now, m.loc)
		reset(&m.daily, dStart, dEnd)
		m.clearSafety()
		clear(m.bySource)
	case assistantwire.SpendingCapWindowMonthly:
		mStart, mEnd := rapidMonthlyBounds(now, m.loc)
		reset(&m.monthly, mStart, mEnd)
	default:
		dStart, dEnd := rapidDailyBounds(now, m.loc)
		mStart, mEnd := rapidMonthlyBounds(now, m.loc)
		reset(&m.daily, dStart, dEnd)
		reset(&m.monthly, mStart, mEnd)
		m.clearSafety()
		clear(m.bySource)
	}
	m.updatedAt = now
}

func (m *rapidModel) snapshot(now time.Time) assistantwire.SpendingCapSnapshot {
	m.rollover(now)
	m.refreshBreach(now)
	m.evalSafety(now)
	var sources map[string]assistantwire.SpendingCapSourceUsage
	if len(m.bySource) > 0 {
		sources = make(map[string]assistantwire.SpendingCapSourceUsage, len(m.bySource))
		for k, v := range m.bySource {
			sources[k] = v
		}
	}
	return assistantwire.SpendingCapSnapshot{
		Policy:    rapidClonePolicy(m.policy),
		Daily:     m.daily.snapshot(),
		Monthly:   m.monthly.snapshot(),
		BySource:  sources,
		UpdatedAt: m.updatedAt,
	}
}

func rapidCompareWindowConfig(tb rapid.TB, label string, got, want assistantwire.SpendingCapWindowConfig) {
	tb.Helper()
	rapidCompareFloatPtr(tb, label+" max_cost_usd", got.MaxCostUSD, want.MaxCostUSD)
	rapidCompareInt64Ptr(tb, label+" max_tokens", got.MaxTokens, want.MaxTokens)
	rapidCompareInt64Ptr(tb, label+" max_calls", got.MaxCalls, want.MaxCalls)
}

func rapidCompareFloatPtr(tb rapid.TB, label string, got, want *float64) {
	tb.Helper()
	if (got == nil) != (want == nil) {
		tb.Fatalf("%s: pointer presence got=%v want=%v", label, got, want)
	}
	if got != nil && !rapidApproxEqual(*got, *want) {
		tb.Fatalf("%s = %v, want %v", label, *got, *want)
	}
}

func rapidCompareInt64Ptr(tb rapid.TB, label string, got, want *int64) {
	tb.Helper()
	if (got == nil) != (want == nil) {
		tb.Fatalf("%s: pointer presence got=%v want=%v", label, got, want)
	}
	if got != nil && *got != *want {
		tb.Fatalf("%s = %d, want %d", label, *got, *want)
	}
}

func rapidComparePolicy(tb rapid.TB, label string, got, want assistantwire.SpendingCapPolicy) {
	tb.Helper()
	if got.Enabled != want.Enabled || got.Action != want.Action || got.ExemptP0 != want.ExemptP0 {
		tb.Fatalf("%s: policy got=%+v want=%+v", label, got, want)
	}
	rapidCompareWindowConfig(tb, label+" daily", got.Daily, want.Daily)
	rapidCompareWindowConfig(tb, label+" monthly", got.Monthly, want.Monthly)
}

func rapidCompareWindow(tb rapid.TB, label string, got, want assistantwire.SpendingCapWindowUsage) {
	tb.Helper()
	if got.Window != want.Window || !got.PeriodStart.Equal(want.PeriodStart) || !got.ResetsAt.Equal(want.ResetsAt) {
		tb.Fatalf("%s: window identity got=%+v want=%+v", label, got, want)
	}
	if got.Calls != want.Calls || got.ModelCalls != want.ModelCalls || got.AgentRuns != want.AgentRuns ||
		got.InputTokens != want.InputTokens || got.OutputTokens != want.OutputTokens ||
		got.CacheReadTokens != want.CacheReadTokens || got.CacheWriteTokens != want.CacheWriteTokens ||
		got.TotalTokens != want.TotalTokens {
		tb.Fatalf("%s: counters got=%+v want=%+v", label, got, want)
	}
	if !rapidApproxEqual(got.EstimatedCostUSD, want.EstimatedCostUSD) {
		tb.Fatalf("%s: cost got=%v want=%v", label, got.EstimatedCostUSD, want.EstimatedCostUSD)
	}
	if got.Breached != want.Breached || got.BreachMetric != want.BreachMetric ||
		got.OwnerNotified != want.OwnerNotified {
		tb.Fatalf("%s: breach flags got=%+v want=%+v", label, got, want)
	}
	if (got.OwnerNotifiedAt == nil) != (want.OwnerNotifiedAt == nil) {
		tb.Fatalf("%s: owner_notified_at presence got=%v want=%v", label, got.OwnerNotifiedAt, want.OwnerNotifiedAt)
	}
	if got.OwnerNotifiedAt != nil && !got.OwnerNotifiedAt.Equal(*want.OwnerNotifiedAt) {
		tb.Fatalf("%s: owner_notified_at got=%v want=%v", label, *got.OwnerNotifiedAt, *want.OwnerNotifiedAt)
	}
}

func rapidCompareSnapshot(tb rapid.TB, label string, got, want assistantwire.SpendingCapSnapshot) {
	tb.Helper()
	rapidComparePolicy(tb, label+" policy", got.Policy, want.Policy)
	rapidCompareWindow(tb, label+" daily", got.Daily, want.Daily)
	rapidCompareWindow(tb, label+" monthly", got.Monthly, want.Monthly)
	if len(got.BySource) != len(want.BySource) {
		tb.Fatalf("%s: by_source len got=%d want=%d\ngot=%+v\nwant=%+v", label, len(got.BySource), len(want.BySource), got.BySource, want.BySource)
	}
	for k, w := range want.BySource {
		g, ok := got.BySource[k]
		if !ok {
			tb.Fatalf("%s: by_source missing key %q", label, k)
		}
		if g.Calls != w.Calls || g.Tokens != w.Tokens || !rapidApproxEqual(g.EstimatedCostUSD, w.EstimatedCostUSD) {
			tb.Fatalf("%s: by_source[%q] got=%+v want=%+v", label, k, g, w)
		}
	}
	if !got.UpdatedAt.Equal(want.UpdatedAt) {
		tb.Fatalf("%s: updated_at got=%v want=%v", label, got.UpdatedAt, want.UpdatedAt)
	}
}

func rapidCompareNotices(tb rapid.TB, label string, got, want []assistantwire.SpendingCapNotice) {
	tb.Helper()
	if len(got) != len(want) {
		tb.Fatalf("%s: notices count got=%d want=%d\ngot=%+v\nwant=%+v", label, len(got), len(want), got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Window != w.Window || !g.PeriodStart.Equal(w.PeriodStart) || !g.ResetsAt.Equal(w.ResetsAt) ||
			g.Metric != w.Metric || g.Action != w.Action || g.Source != w.Source ||
			g.UsedTokens != w.UsedTokens || g.LimitTokens != w.LimitTokens ||
			g.UsedCalls != w.UsedCalls || g.LimitCalls != w.LimitCalls ||
			!rapidApproxEqual(g.UsedCostUSD, w.UsedCostUSD) || !rapidApproxEqual(g.LimitCostUSD, w.LimitCostUSD) {
			tb.Fatalf("%s: notice[%d] got=%+v want=%+v", label, i, g, w)
		}
		if g.Summary == "" || !strings.Contains(g.Summary, g.Window) || !strings.Contains(g.Summary, g.Metric) ||
			!strings.Contains(g.Summary, "resets_at=") {
			tb.Fatalf("%s: notice[%d] summary malformed: %q", label, i, g.Summary)
		}
	}
}

func rapidCompareAdmissionError(tb rapid.TB, label string, got error, want *rapidExceededView) {
	tb.Helper()
	if want == nil {
		if got != nil {
			tb.Fatalf("%s: unexpected error %v", label, got)
		}
		return
	}
	if got == nil {
		tb.Fatalf("%s: expected ExceededError window=%s metric=%s, got nil", label, want.window, want.metric)
	}
	if !spendcap.IsExceeded(got) {
		tb.Fatalf("%s: error %v is not a spending cap rejection", label, got)
	}
	se, ok := spendcap.AsExceeded(got)
	if !ok {
		tb.Fatalf("%s: error %v does not unwrap to *ExceededError", label, got)
	}
	if se.Window() != want.window || se.Metric() != want.metric || se.Action() != want.action ||
		!se.ResetsAt().Equal(want.resetsAt) || se.Source() != want.source {
		tb.Fatalf("%s: exceeded got window=%s metric=%s action=%s resets=%v source=%s, want %+v",
			label, se.Window(), se.Metric(), se.Action(), se.ResetsAt(), se.Source(), want)
	}
	if !strings.Contains(got.Error(), want.window) || !strings.Contains(got.Error(), want.metric) ||
		!strings.Contains(got.Error(), "spending cap exceeded") {
		tb.Fatalf("%s: ExceededError text %q lacks window/metric context", label, got.Error())
	}
}

func rapidCheckSnapshotInvariants(tb rapid.TB, label string, snap assistantwire.SpendingCapSnapshot, now time.Time, loc *time.Location) {
	tb.Helper()
	for _, entry := range []struct {
		name   string
		usage  assistantwire.SpendingCapWindowUsage
		bounds func(time.Time, *time.Location) (time.Time, time.Time)
	}{
		{assistantwire.SpendingCapWindowDaily, snap.Daily, rapidDailyBounds},
		{assistantwire.SpendingCapWindowMonthly, snap.Monthly, rapidMonthlyBounds},
	} {
		w := entry.usage
		if w.Calls < 0 || w.ModelCalls < 0 || w.AgentRuns < 0 ||
			w.InputTokens < 0 || w.OutputTokens < 0 || w.CacheReadTokens < 0 ||
			w.CacheWriteTokens < 0 || w.TotalTokens < 0 {
			tb.Fatalf("%s: %s negative counter: %+v", label, entry.name, w)
		}
		if w.TotalTokens != w.InputTokens+w.OutputTokens+w.CacheReadTokens+w.CacheWriteTokens {
			tb.Fatalf("%s: %s total_tokens=%d != sum components: %+v", label, entry.name, w.TotalTokens, w)
		}
		if math.IsNaN(w.EstimatedCostUSD) || math.IsInf(w.EstimatedCostUSD, 0) || w.EstimatedCostUSD < 0 {
			tb.Fatalf("%s: %s invalid cost %v", label, entry.name, w.EstimatedCostUSD)
		}
		start, end := entry.bounds(now, loc)
		if !w.PeriodStart.Equal(start) || !w.ResetsAt.Equal(end) {
			tb.Fatalf("%s: %s window bounds got [%v,%v) want [%v,%v)", label, entry.name, w.PeriodStart, w.ResetsAt, start, end)
		}
		if w.OwnerNotifiedAt != nil && !w.OwnerNotified {
			tb.Fatalf("%s: %s owner_notified_at set while owner_notified false", label, entry.name)
		}
	}
	if snap.UpdatedAt.IsZero() {
		tb.Fatalf("%s: snapshot updated_at is zero", label)
	}
}

func rapidExpectedBreakers(m *rapidModel) map[string]int {
	out := map[string]int{}
	if m.policy.Enabled {
		for _, w := range []*rapidModelWindow{&m.daily, &m.monthly} {
			if w.periodStart.IsZero() || !w.breached {
				continue
			}
			state := breakerreg.StateOpen
			if m.policy.Action == assistantwire.SpendingCapActionWarnOnly {
				state = breakerreg.StateDegraded
			}
			reason := rapidFirstNonEmpty(m.policy.Action, assistantwire.SpendingCapActionStop) + ":" + rapidFirstNonEmpty(w.breachMetric, "limit")
			out[w.name+"|"+state.String()+"|"+reason]++
		}
	} else if !m.daily.periodStart.IsZero() && m.safetyWouldTrip && m.safetyMode != assistantwire.BudgetModeOff && m.safetyDailyUSD > 0 {
		state := breakerreg.StateDegraded
		if m.safetyMode == assistantwire.BudgetModeEnforce {
			state = breakerreg.StateOpen
		}
		out[m.daily.name+"|"+state.String()+"|"+m.safetyReason]++
	}
	return out
}

func rapidCompareBreakers(tb rapid.TB, label string, got []breakerreg.Snapshot, model *rapidModel) {
	tb.Helper()
	want := rapidExpectedBreakers(model)
	if len(want) == 0 {
		if len(got) != 1 || got[0].State() != breakerreg.StateClosed || got[0].Scope() != "all" {
			tb.Fatalf("%s: breaker snapshots got=%+v want single closed summary", label, got)
		}
		return
	}
	gotMap := map[string]int{}
	for _, s := range got {
		gotMap[s.Scope()+"|"+s.State().String()+"|"+s.Reason()]++
	}
	if len(gotMap) != len(want) {
		tb.Fatalf("%s: breaker entries got=%+v want=%+v", label, gotMap, want)
	}
	for k, n := range want {
		if gotMap[k] != n {
			tb.Fatalf("%s: breaker entries got=%+v want=%+v", label, gotMap, want)
		}
	}
}

type rapidNoticeKey struct {
	window      string
	periodStart time.Time
	epoch       int64
}

type rapidHarnessConfig struct {
	now        time.Time
	loc        *time.Location
	policy     assistantwire.SpendingCapPolicy
	safetyMode assistantwire.BudgetMode
	safetyUSD  float64
	store      *rapidWindowStore
	hydrate    bool
	hits       map[string]int
}

type rapidHandle struct {
	finish       func(resolvedModel string, usage aiwire.Usage, ran bool, failed bool)
	model        rapidModelHandle
	dailyEpoch   int64
	monthlyEpoch int64
}

type rapidLimiterHarness struct {
	clk             *fakeClock
	loc             *time.Location
	lim             *spendcap.Limiter
	model           *rapidModel
	store           *rapidWindowStore
	notices         []assistantwire.SpendingCapNotice
	noticeCount     map[rapidNoticeKey]int
	duplicateNotice string
	handles         []rapidHandle
	lastSnap        assistantwire.SpendingCapSnapshot
	hits            map[string]int
	dailyEpoch      atomic.Int64
	monthlyEpoch    atomic.Int64
	mu              sync.Mutex
	safetyMode      assistantwire.BudgetMode
	safetyUSD       float64
}

func newRapidHarness(cfg rapidHarnessConfig) *rapidLimiterHarness {
	loc := cfg.loc
	if loc == nil {
		loc = time.UTC
	}
	hits := cfg.hits
	if hits == nil {
		hits = map[string]int{}
	}
	h := &rapidLimiterHarness{
		clk:         &fakeClock{now: cfg.now},
		loc:         loc,
		store:       cfg.store,
		noticeCount: map[rapidNoticeKey]int{},
		hits:        hits,
	}
	h.model = rapidNewModel(h.clk.Now(), loc, h.clk.Now, cfg.policy, cfg.safetyMode, cfg.safetyUSD)
	h.safetyMode = h.model.safetyMode
	h.safetyUSD = h.model.safetyDailyUSD
	opts := []spendcap.Option{
		spendcap.WithClock(h.clk.Now),
		spendcap.WithLocation(func() *time.Location { return h.loc }),
		spendcap.WithPricer(rapidTestPricer),
		spendcap.WithNotify(h.onNotice),
		spendcap.WithPolicy(cfg.policy),
		spendcap.WithSafetyDailyCap(cfg.safetyMode, cfg.safetyUSD),
	}
	if cfg.store != nil {
		cfg.store.mu.Lock()
		cfg.store.clock = h.clk.Now
		cfg.store.epochFn = func(window string) int64 {
			if window == assistantwire.SpendingCapWindowDaily {
				return h.dailyEpoch.Load()
			}
			return h.monthlyEpoch.Load()
		}
		cfg.store.mu.Unlock()
		opts = append(opts, spendcap.WithWindowStore(cfg.store), spendcap.WithPersistInterval(rapidPersistGap))
	}
	h.lim = spendcap.New(opts...)
	if cfg.store != nil && cfg.hydrate {
		if err := h.lim.HydrateWindows(context.Background()); err != nil {
			panic("initial hydrate failed: " + err.Error())
		}
	}
	h.lastSnap = h.lim.Snapshot()
	h.markPolicyHits(cfg.policy)
	return h
}

func (h *rapidLimiterHarness) markPolicyHits(p assistantwire.SpendingCapPolicy) {
	if p.Enabled {
		h.hit("policy_enabled")
		switch p.Action {
		case assistantwire.SpendingCapActionStop:
			h.hit("policy_action_stop")
		case assistantwire.SpendingCapActionAskOwner:
			h.hit("policy_action_ask_owner")
		case assistantwire.SpendingCapActionWarnOnly:
			h.hit("policy_action_warn_only")
		}
		if p.ExemptP0 {
			h.hit("policy_exempt_p0")
		}
	} else {
		h.hit("policy_disabled")
	}
}

func (h *rapidLimiterHarness) onNotice(_ context.Context, n assistantwire.SpendingCapNotice) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notices = append(h.notices, n)
	if n.Window == assistantwire.SpendingCapWindowDaily {
		h.hits["notice_daily"]++
	} else {
		h.hits["notice_monthly"]++
	}
	var epoch int64
	if n.Window == assistantwire.SpendingCapWindowDaily {
		epoch = h.dailyEpoch.Load()
	} else {
		epoch = h.monthlyEpoch.Load()
	}
	key := rapidNoticeKey{window: n.Window, periodStart: n.PeriodStart.UTC(), epoch: epoch}
	h.noticeCount[key]++
	if h.noticeCount[key] > 1 && h.duplicateNotice == "" {
		h.duplicateNotice = fmt.Sprintf("window=%s period=%s epoch=%d count=%d",
			n.Window, n.PeriodStart.UTC().Format(time.RFC3339Nano), epoch, h.noticeCount[key])
	}
}

func (h *rapidLimiterHarness) hit(name string) {
	h.mu.Lock()
	h.hits[name]++
	h.mu.Unlock()
}

func (h *rapidLimiterHarness) noticeMark() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.notices)
}

func (h *rapidLimiterHarness) noticesSince(mark int) []assistantwire.SpendingCapNotice {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]assistantwire.SpendingCapNotice(nil), h.notices[mark:]...)
}

func (h *rapidLimiterHarness) noticeList() []assistantwire.SpendingCapNotice {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]assistantwire.SpendingCapNotice(nil), h.notices...)
}

func (h *rapidLimiterHarness) predictedAdmissionBlocked(priority string) bool {
	p := h.model.policy
	snap := h.lastSnap
	if !p.Enabled {
		if h.safetyMode == assistantwire.BudgetModeEnforce && h.safetyUSD > 0 &&
			rapidCostLimitReached(snap.Daily.EstimatedCostUSD, h.safetyUSD) && priority != assistantwire.SpendingCapPriorityP0 {
			return true
		}
		return false
	}
	inflightFor := func(window string, periodStart time.Time) int64 {
		var n int64
		for _, hd := range h.handles {
			if window == assistantwire.SpendingCapWindowDaily && hd.model.dailyStart.Equal(periodStart) &&
				hd.dailyEpoch == h.dailyEpoch.Load() {
				n++
			}
			if window == assistantwire.SpendingCapWindowMonthly && hd.model.monthlyStart.Equal(periodStart) &&
				hd.monthlyEpoch == h.monthlyEpoch.Load() {
				n++
			}
		}
		return n
	}
	exceeded := func(w assistantwire.SpendingCapWindowUsage, cfg assistantwire.SpendingCapWindowConfig, window string) bool {
		if cfg.MaxCostUSD != nil && *cfg.MaxCostUSD > 0 && rapidCostLimitReached(w.EstimatedCostUSD, *cfg.MaxCostUSD) {
			return true
		}
		if cfg.MaxTokens != nil && *cfg.MaxTokens > 0 && w.TotalTokens >= *cfg.MaxTokens {
			return true
		}
		if cfg.MaxCalls != nil && *cfg.MaxCalls > 0 {
			if w.Calls+inflightFor(window, w.PeriodStart) >= *cfg.MaxCalls {
				return true
			}
		}
		return false
	}
	blocked := exceeded(snap.Daily, p.Daily, assistantwire.SpendingCapWindowDaily) ||
		exceeded(snap.Monthly, p.Monthly, assistantwire.SpendingCapWindowMonthly)
	if !blocked {
		return false
	}
	if p.Action == assistantwire.SpendingCapActionWarnOnly {
		return false
	}
	return !(p.ExemptP0 && priority == assistantwire.SpendingCapPriorityP0)
}

func (h *rapidLimiterHarness) verify(tb rapid.TB, label string) {
	tb.Helper()
	now := h.clk.Now()
	real := h.lim.Snapshot()
	if !h.lastSnap.Daily.PeriodStart.IsZero() && !real.Daily.PeriodStart.Equal(h.lastSnap.Daily.PeriodStart) {
		h.dailyEpoch.Add(1)
	}
	if !h.lastSnap.Monthly.PeriodStart.IsZero() && !real.Monthly.PeriodStart.Equal(h.lastSnap.Monthly.PeriodStart) {
		h.monthlyEpoch.Add(1)
	}
	want := h.model.snapshot(now)
	rapidCompareSnapshot(tb, label, real, want)
	rapidCheckSnapshotInvariants(tb, label, real, now, h.loc)
	rapidCompareBreakers(tb, label, h.lim.BreakerSnapshots(now), h.model)
	if h.store != nil {
		rapidCheckStoreRows(tb, label, h.store)
	}
	h.lastSnap = real
	h.mu.Lock()
	dup := h.duplicateNotice
	h.mu.Unlock()
	if dup != "" {
		tb.Fatalf("%s: duplicate owner notice for same window/period/epoch: %s", label, dup)
	}
}

func (h *rapidLimiterHarness) setLocation(tb rapid.TB, loc *time.Location) {
	tb.Helper()
	if loc == nil {
		loc = time.UTC
	}
	h.loc = loc
	h.model.loc = loc
	_ = h.lim.Snapshot()
	h.hit("location_change")
	h.verify(tb, "setLocation")
}

func (h *rapidLimiterHarness) begin(tb rapid.TB, priority, callerSource, route, modelName string) bool {
	tb.Helper()
	source := rapidFirstNonEmpty(callerSource, route, "model_api")
	ctx := context.Background()
	if callerSource != "" {
		ctx = spendcap.WithCaller(ctx, assistantwire.SpendingCapCallerBackground, callerSource)
	}
	if priority == assistantwire.SpendingCapPriorityP0 {
		ctx = spendcap.WithPriority(ctx, assistantwire.SpendingCapPriorityP0)
	}
	predicted := h.predictedAdmissionBlocked(priority)
	preSafetyTripping := !h.model.policy.Enabled && h.safetyUSD > 0 &&
		rapidCostLimitReached(h.lastSnap.Daily.EstimatedCostUSD, h.safetyUSD)
	mark := h.noticeMark()
	finish, err := h.lim.BeginModelCall(ctx, modelName, route)
	now := h.clk.Now()
	mh, wantErr, wantNotices := h.model.begin(now, priority, source, modelName)
	rapidCompareNotices(tb, "begin notices", h.noticesSince(mark), wantNotices)
	rapidCompareAdmissionError(tb, "begin", err, wantErr)
	if (err != nil) != predicted {
		tb.Fatalf("begin: independent admission oracle blocked=%v, want %v (error=%v)", err != nil, predicted, err)
	}
	if err != nil {
		if finish != nil {
			tb.Fatalf("begin: rejected call returned non-nil finish")
		}
		if priority == assistantwire.SpendingCapPriorityP0 {
			h.hit("begin_p0_blocked")
		} else {
			h.hit("begin_normal_blocked")
		}
		if h.model.policy.Enabled {
			h.hit("begin_blocked_by_policy")
		} else if preSafetyTripping {
			h.hit("safety_blocked")
		}
		h.verify(tb, "begin blocked")
		return true
	}
	if finish == nil {
		tb.Fatalf("begin: admitted call returned nil finish")
	}
	if priority == assistantwire.SpendingCapPriorityP0 {
		h.hit("begin_p0_admitted")
	} else {
		h.hit("begin_normal_admitted")
	}
	if !h.model.policy.Enabled && preSafetyTripping {
		switch {
		case h.safetyMode == assistantwire.BudgetModeEnforce && priority == assistantwire.SpendingCapPriorityP0:
			h.hit("safety_p0_exempt_allowed")
		case h.safetyMode == assistantwire.BudgetModeShadow:
			h.hit("safety_shadow_allowed")
		case h.safetyMode == assistantwire.BudgetModeOff:
			h.hit("safety_off_allowed")
		}
	}
	h.handles = append(h.handles, rapidHandle{
		finish: finish, model: mh,
		dailyEpoch: h.dailyEpoch.Load(), monthlyEpoch: h.monthlyEpoch.Load(),
	})
	h.verify(tb, "begin admitted")
	return false
}

func (h *rapidLimiterHarness) checkCall(tb rapid.TB, priority, callerSource, route, modelName string) bool {
	tb.Helper()
	source := rapidFirstNonEmpty(callerSource, route, "model_api")
	ctx := context.Background()
	if callerSource != "" {
		ctx = spendcap.WithCaller(ctx, assistantwire.SpendingCapCallerBackground, callerSource)
	}
	if priority == assistantwire.SpendingCapPriorityP0 {
		ctx = spendcap.WithPriority(ctx, assistantwire.SpendingCapPriorityP0)
	}
	predicted := h.predictedAdmissionBlocked(priority)
	mark := h.noticeMark()
	err := h.lim.CheckModelCall(ctx, modelName, route)
	now := h.clk.Now()
	wantErr, wantNotices := h.model.checkModelCall(now, priority, source)
	rapidCompareNotices(tb, "check notices", h.noticesSince(mark), wantNotices)
	rapidCompareAdmissionError(tb, "check", err, wantErr)
	if (err != nil) != predicted {
		tb.Fatalf("check: independent admission oracle blocked=%v, want %v (error=%v)", err != nil, predicted, err)
	}
	if err != nil {
		h.hit("check_blocked")
	} else {
		h.hit("check_allowed")
	}
	h.verify(tb, "check")
	return err != nil
}

func (h *rapidLimiterHarness) finish(tb rapid.TB, idx int, resolvedModel string, usage aiwire.Usage, ran, failed bool) {
	tb.Helper()
	if idx < 0 || idx >= len(h.handles) {
		tb.Fatalf("finish: handle index %d out of range %d", idx, len(h.handles))
	}
	hd := h.handles[idx]
	h.handles = append(h.handles[:idx], h.handles[idx+1:]...)
	mark := h.noticeMark()
	hd.finish(resolvedModel, usage, ran, failed)
	now := h.clk.Now()
	wantNotices, _ := h.model.finish(now, hd.model, resolvedModel, usage, ran)
	rapidCompareNotices(tb, "finish notices", h.noticesSince(mark), wantNotices)
	if ran {
		h.hit("finish_ran")
	} else {
		h.hit("finish_release")
	}
	h.verify(tb, "finish")
}

func (h *rapidLimiterHarness) releaseFresh(tb rapid.TB, priority, callerSource, route, modelName string) bool {
	tb.Helper()
	before := len(h.handles)
	blocked := h.begin(tb, priority, callerSource, route, modelName)
	if blocked {
		h.hit("release_fresh_blocked")
		return true
	}
	h.hit("release_fresh_allowed")
	h.finish(tb, len(h.handles)-1, "", aiwire.Usage{}, false, false)
	if len(h.handles) != before {
		tb.Fatalf("releaseFresh leaked %d handles", len(h.handles)-before)
	}
	return false
}

func (h *rapidLimiterHarness) completeRanDirect(tb rapid.TB, callerSource, route, modelName string, usage aiwire.Usage) {
	tb.Helper()
	h.recordModelCall(tb, callerSource, route, modelName, usage)
	h.hit("complete_ran_direct")
}

func (h *rapidLimiterHarness) recordModelCall(tb rapid.TB, callerSource, route, modelName string, usage aiwire.Usage) {
	tb.Helper()
	source := rapidFirstNonEmpty(callerSource, route, "model_api")
	ctx := context.Background()
	if callerSource != "" {
		ctx = spendcap.WithCaller(ctx, assistantwire.SpendingCapCallerBackground, callerSource)
	}
	mark := h.noticeMark()
	h.lim.RecordModelCall(ctx, modelName, route, usage, false)
	now := h.clk.Now()
	wantNotices, _ := h.model.recordModelCall(now, modelName, source, usage)
	rapidCompareNotices(tb, "recordModelCall notices", h.noticesSince(mark), wantNotices)
	h.hit("record_model_call")
	h.verify(tb, "recordModelCall")
}

func (h *rapidLimiterHarness) admitAgentRun(tb rapid.TB, priority, callerSource, machine, source string) bool {
	tb.Helper()
	attr := rapidFirstNonEmpty(callerSource, source, "agent_run")
	ctx := context.Background()
	if callerSource != "" {
		ctx = spendcap.WithCaller(ctx, assistantwire.SpendingCapCallerAgent, callerSource)
	}
	if priority == assistantwire.SpendingCapPriorityP0 {
		ctx = spendcap.WithPriority(ctx, assistantwire.SpendingCapPriorityP0)
	}
	predicted := h.predictedAdmissionBlocked(priority)
	mark := h.noticeMark()
	err := h.lim.AdmitAgentRun(ctx, machine, source)
	now := h.clk.Now()
	wantErr, wantNotices := h.model.admitAgentRun(now, priority, attr)
	rapidCompareNotices(tb, "admitAgentRun notices", h.noticesSince(mark), wantNotices)
	rapidCompareAdmissionError(tb, "admitAgentRun", err, wantErr)
	if (err != nil) != predicted {
		tb.Fatalf("admitAgentRun: independent admission oracle blocked=%v, want %v (error=%v)", err != nil, predicted, err)
	}
	if err != nil {
		h.hit("agent_run_blocked")
	} else {
		h.hit("agent_run_admitted")
	}
	h.verify(tb, "admitAgentRun")
	return err != nil
}

func (h *rapidLimiterHarness) recordAgentUsage(tb rapid.TB, machine, modelName, agent string, input, output, cacheRead, cacheWrite, cacheWrite1h int64) {
	tb.Helper()
	mark := h.noticeMark()
	h.lim.RecordAgentUsage(context.Background(), machine, modelName, agent, input, output, cacheRead, cacheWrite, cacheWrite1h)
	now := h.clk.Now()
	wantNotices := h.model.recordAgentUsage(now, modelName, agent, input, output, cacheRead, cacheWrite, cacheWrite1h)
	rapidCompareNotices(tb, "recordAgentUsage notices", h.noticesSince(mark), wantNotices)
	total := max(input, 0) + max(output, 0) + max(cacheRead, 0) + max(cacheWrite, 0)
	if total == 0 {
		h.hit("agent_usage_zero")
	} else {
		h.hit("agent_usage_nonzero")
	}
	h.verify(tb, "recordAgentUsage")
}

func (h *rapidLimiterHarness) setPolicy(tb rapid.TB, raw assistantwire.SpendingCapPolicy) {
	tb.Helper()
	normalized, err := spendcap.ValidatePolicy(raw)
	if err != nil {
		tb.Fatalf("test policy is invalid: %v", err)
	}
	if err := h.lim.SetPolicy(raw); err != nil {
		tb.Fatalf("SetPolicy(%+v): %v", raw, err)
	}
	h.model.setPolicy(h.clk.Now(), normalized)
	h.hit("policy_set")
	h.markPolicyHits(normalized)
	h.verify(tb, "setPolicy")
}

func (h *rapidLimiterHarness) setInvalidPolicy(tb rapid.TB, raw assistantwire.SpendingCapPolicy) {
	tb.Helper()
	if _, err := spendcap.ValidatePolicy(raw); err == nil {
		tb.Fatalf("expected invalid policy, got valid %+v", raw)
	}
	if err := h.lim.SetPolicy(raw); err == nil {
		tb.Fatalf("SetPolicy accepted invalid policy %+v", raw)
	}
	h.hit("invalid_policy_rejected")
	h.verify(tb, "setInvalidPolicy")
}

func (h *rapidLimiterHarness) reset(tb rapid.TB, window string) {
	tb.Helper()
	switch window {
	case assistantwire.SpendingCapWindowDaily:
		h.dailyEpoch.Add(1)
	case assistantwire.SpendingCapWindowMonthly:
		h.monthlyEpoch.Add(1)
	default:
		h.dailyEpoch.Add(1)
		h.monthlyEpoch.Add(1)
	}
	h.lim.Reset(window)
	h.model.reset(h.clk.Now(), window)
	switch window {
	case assistantwire.SpendingCapWindowDaily:
		h.hit("reset_daily")
	case assistantwire.SpendingCapWindowMonthly:
		h.hit("reset_monthly")
	default:
		h.hit("reset_all")
	}
	h.verify(tb, "reset "+window)
	if err := h.lim.HydrateWindows(context.Background()); err != nil {
		tb.Fatalf("HydrateWindows after Reset(%q): %v", window, err)
	}
	h.hit("hydrate_after_reset")
	h.verify(tb, "hydrate after reset "+window)
}

func (h *rapidLimiterHarness) hydrate(tb rapid.TB) {
	tb.Helper()
	if err := h.lim.HydrateWindows(context.Background()); err != nil {
		tb.Fatalf("HydrateWindows: %v", err)
	}
	h.hit("hydrate")
	h.verify(tb, "hydrate")
}

func (h *rapidLimiterHarness) upsertCount() int {
	if h.store == nil {
		return 0
	}
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	return h.store.upserts
}

func (h *rapidLimiterHarness) flush(tb rapid.TB) {
	tb.Helper()
	before := h.upsertCount()
	if err := h.lim.Flush(context.Background()); err != nil {
		tb.Fatalf("Flush: %v", err)
	}
	mid := h.upsertCount()
	if err := h.lim.Flush(context.Background()); err != nil {
		tb.Fatalf("second Flush: %v", err)
	}
	after := h.upsertCount()
	if after != mid {
		tb.Fatalf("repeated Flush was not idempotent: second Flush wrote %d rows", after-mid)
	}
	if mid < before {
		tb.Fatalf("Flush upsert counter regressed: %d -> %d", before, mid)
	}
	h.hit("flush")
	if mid == before {
		h.hit("flush_noop")
	} else {
		h.hit("flush_wrote")
	}
	h.verify(tb, "flush")
}

func (h *rapidLimiterHarness) newLimiterSameConfig() *spendcap.Limiter {
	opts := []spendcap.Option{
		spendcap.WithClock(h.clk.Now),
		spendcap.WithLocation(func() *time.Location { return h.loc }),
		spendcap.WithPricer(rapidTestPricer),
		spendcap.WithNotify(h.onNotice),
		spendcap.WithPolicy(h.model.policy),
		spendcap.WithSafetyDailyCap(h.model.safetyMode, h.model.safetyDailyUSD),
	}
	if h.store != nil {
		opts = append(opts, spendcap.WithWindowStore(h.store), spendcap.WithPersistInterval(rapidPersistGap))
	}
	return spendcap.New(opts...)
}

func (h *rapidLimiterHarness) restart(tb rapid.TB) {
	tb.Helper()
	if h.store == nil {
		tb.Fatalf("restart requires a WindowStore")
	}
	if err := h.lim.Flush(context.Background()); err != nil {
		tb.Fatalf("pre-restart Flush: %v", err)
	}
	now := h.clk.Now()
	fresh := h.newLimiterSameConfig()
	if err := fresh.HydrateWindows(context.Background()); err != nil {
		tb.Fatalf("restart HydrateWindows: %v", err)
	}
	h.lim = fresh
	h.model.updatedAt = now
	clear(h.model.bySource)
	h.hit("restart")
	h.verify(tb, "restart")
}

func (h *rapidLimiterHarness) advance(tb rapid.TB, d time.Duration) {
	tb.Helper()
	if d <= 0 {
		tb.Fatalf("advance duration must be positive: %v", d)
	}
	prevDaily := h.lastSnap.Daily.PeriodStart
	prevMonthly := h.lastSnap.Monthly.PeriodStart
	h.clk.Advance(d)
	h.hit("advance_clock")
	h.verify(tb, "advance")
	if !h.lastSnap.Daily.PeriodStart.Equal(prevDaily) {
		h.hit("rollover_daily")
	}
	if !h.lastSnap.Monthly.PeriodStart.Equal(prevMonthly) {
		h.hit("rollover_monthly")
	}
}

func (h *rapidLimiterHarness) observe(tb rapid.TB) {
	tb.Helper()
	h.hit("observe")
	h.verify(tb, "observe")
}

func rapidRequireHits(tb rapid.TB, hits map[string]int, keys []string) {
	tb.Helper()
	for _, k := range keys {
		if hits[k] == 0 {
			tb.Fatalf("branch %q was never exercised by the deterministic witnesses", k)
		}
	}
}

type rapidUpsertRecord struct {
	usage assistantwire.SpendingCapWindowUsage
	epoch int64
}

type rapidWindowStore struct {
	mu            sync.Mutex
	clock         func() time.Time
	rows          map[string]assistantwire.SpendingCapWindowUsage
	updated       map[string]time.Time
	upsertRecords []rapidUpsertRecord
	epochFn       func(string) int64
	loadErr       error
	upsertErr     error
	onLoad        func(string, time.Time)
	onUpsert      func(assistantwire.SpendingCapWindowUsage)
	upserts       int
}

func rapidStoreKey(window string, start time.Time) string {
	return window + "|" + start.UTC().Format(time.RFC3339Nano)
}

func (s *rapidWindowStore) LoadSpendCapWindow(_ context.Context, window string, start time.Time) (assistantwire.SpendingCapWindowUsage, time.Time, bool, error) {
	s.mu.Lock()
	hook, lerr := s.onLoad, s.loadErr
	s.mu.Unlock()
	if hook != nil {
		hook(window, start)
	}
	if lerr != nil {
		return assistantwire.SpendingCapWindowUsage{}, time.Time{}, false, lerr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := rapidStoreKey(window, start)
	u, ok := s.rows[k]
	return u, s.updated[k], ok, nil
}

func (s *rapidWindowStore) UpsertSpendCapWindows(ctx context.Context, windows []assistantwire.SpendingCapWindowUsage, _ int64) error {
	for _, u := range windows {
		if err := s.UpsertSpendCapWindow(ctx, u); err != nil {
			return err
		}
	}
	return nil
}

func (s *rapidWindowStore) UpsertSpendCapWindow(_ context.Context, u assistantwire.SpendingCapWindowUsage) error {
	s.mu.Lock()
	hook, uerr, clock, epochFn := s.onUpsert, s.upsertErr, s.clock, s.epochFn
	s.mu.Unlock()
	if hook != nil {
		hook(u)
	}
	if uerr != nil {
		return uerr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows == nil {
		s.rows = map[string]assistantwire.SpendingCapWindowUsage{}
	}
	if s.updated == nil {
		s.updated = map[string]time.Time{}
	}
	k := rapidStoreKey(u.Window, u.PeriodStart)
	s.rows[k] = u
	if clock != nil {
		s.updated[k] = clock().UTC()
	}
	s.upserts++
	var epoch int64
	if epochFn != nil {
		epoch = epochFn(u.Window)
	}
	s.upsertRecords = append(s.upsertRecords, rapidUpsertRecord{usage: u, epoch: epoch})
	return nil
}

func (s *rapidWindowStore) row(window string, start time.Time) (assistantwire.SpendingCapWindowUsage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.rows[rapidStoreKey(window, start)]
	return u, ok
}

func (s *rapidWindowStore) upsertCountLocked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upserts
}

func (s *rapidWindowStore) setErrors(loadErr, upsertErr error) {
	s.mu.Lock()
	s.loadErr, s.upsertErr = loadErr, upsertErr
	s.mu.Unlock()
}

func rapidCheckStoreRows(tb rapid.TB, label string, store *rapidWindowStore) {
	tb.Helper()
	store.mu.Lock()
	rows := make([]assistantwire.SpendingCapWindowUsage, 0, len(store.rows))
	for _, row := range store.rows {
		rows = append(rows, row)
	}
	store.mu.Unlock()
	for _, row := range rows {
		if row.Window != assistantwire.SpendingCapWindowDaily && row.Window != assistantwire.SpendingCapWindowMonthly {
			tb.Fatalf("%s: persisted row has invalid window %q", label, row.Window)
		}
		if row.PeriodStart.IsZero() {
			tb.Fatalf("%s: persisted row has zero period start: %+v", label, row)
		}
		expectedEnd := row.PeriodStart.AddDate(0, 0, 1)
		if row.Window == assistantwire.SpendingCapWindowMonthly {
			expectedEnd = row.PeriodStart.AddDate(0, 1, 0)
		}
		if !row.ResetsAt.Equal(expectedEnd) {
			tb.Fatalf("%s: persisted %s resets_at=%v, want %v", label, row.Window, row.ResetsAt, expectedEnd)
		}
		if row.Calls < 0 || row.ModelCalls < 0 || row.AgentRuns < 0 ||
			row.InputTokens < 0 || row.OutputTokens < 0 || row.CacheReadTokens < 0 ||
			row.CacheWriteTokens < 0 || row.TotalTokens < 0 {
			tb.Fatalf("%s: persisted negative counter: %+v", label, row)
		}
		if row.TotalTokens != row.InputTokens+row.OutputTokens+row.CacheReadTokens+row.CacheWriteTokens {
			tb.Fatalf("%s: persisted total_tokens mismatch: %+v", label, row)
		}
		if math.IsNaN(row.EstimatedCostUSD) || math.IsInf(row.EstimatedCostUSD, 0) || row.EstimatedCostUSD < 0 {
			tb.Fatalf("%s: persisted invalid cost: %+v", label, row)
		}
		if row.OwnerNotifiedAt != nil && !row.OwnerNotified {
			tb.Fatalf("%s: persisted owner_notified_at without owner_notified: %+v", label, row)
		}
	}
}

func rapidCheckUpsertMonotonicity(tb rapid.TB, label string, store *rapidWindowStore) {
	tb.Helper()
	store.mu.Lock()
	records := append([]rapidUpsertRecord(nil), store.upsertRecords...)
	store.mu.Unlock()
	type groupKey struct {
		window      string
		periodStart time.Time
		epoch       int64
	}
	type counters struct {
		calls, modelCalls, agentRuns int64
		in, out, cr, cw, total       int64
		cost                         float64
	}
	last := map[groupKey]counters{}
	lastEpoch := map[string]int64{}
	for i, rec := range records {
		u := rec.usage
		cur := counters{
			calls: u.Calls, modelCalls: u.ModelCalls, agentRuns: u.AgentRuns,
			in: u.InputTokens, out: u.OutputTokens, cr: u.CacheReadTokens, cw: u.CacheWriteTokens,
			total: u.TotalTokens, cost: u.EstimatedCostUSD,
		}
		key := groupKey{window: u.Window, periodStart: u.PeriodStart, epoch: rec.epoch}
		if prev, ok := last[key]; ok {
			if cur.calls < prev.calls || cur.modelCalls < prev.modelCalls || cur.agentRuns < prev.agentRuns ||
				cur.in < prev.in || cur.out < prev.out || cur.cr < prev.cr || cur.cw < prev.cw ||
				cur.total < prev.total || cur.cost+1e-12 < prev.cost {
				tb.Fatalf("%s: persisted %s counters decreased in epoch %d at upsert %d: prev=%+v cur=%+v",
					label, u.Window, rec.epoch, i, prev, cur)
			}
		}
		last[key] = cur
		windowPeriod := u.Window + "|" + u.PeriodStart.UTC().Format(time.RFC3339Nano)
		if prevEpoch, ok := lastEpoch[windowPeriod]; ok && rec.epoch < prevEpoch {
			tb.Fatalf("%s: stale flush generation %d overwrote newer reset epoch %d for %s at upsert %d",
				label, rec.epoch, prevEpoch, windowPeriod, i)
		}
		lastEpoch[windowPeriod] = rec.epoch
	}
}

func rapidDrawWindowConfig(t *rapid.T, name string) assistantwire.SpendingCapWindowConfig {
	var cfg assistantwire.SpendingCapWindowConfig
	if rapid.Bool().Draw(t, name+"_cost_set") {
		v := rapid.SampledFrom([]float64{0, 0.001, 0.01, 0.1, 0.5, 5, 100}).Draw(t, name+"_cost")
		cfg.MaxCostUSD = &v
	}
	if rapid.Bool().Draw(t, name+"_tokens_set") {
		v := int64(rapid.SampledFrom([]int{0, 1, 5, 20, 100, 1000, 100000}).Draw(t, name+"_tokens"))
		cfg.MaxTokens = &v
	}
	if rapid.Bool().Draw(t, name+"_calls_set") {
		v := int64(rapid.SampledFrom([]int{0, 1, 2, 3, 5, 20, 100}).Draw(t, name+"_calls"))
		cfg.MaxCalls = &v
	}
	return cfg
}

func rapidHasWindowLimit(w assistantwire.SpendingCapWindowConfig) bool {
	return (w.MaxCostUSD != nil && *w.MaxCostUSD > 0) ||
		(w.MaxTokens != nil && *w.MaxTokens > 0) ||
		(w.MaxCalls != nil && *w.MaxCalls > 0)
}

func rapidDrawPolicy(t *rapid.T) assistantwire.SpendingCapPolicy {
	p := assistantwire.SpendingCapPolicy{
		Enabled:  rapid.Bool().Draw(t, "enabled"),
		Action:   rapid.SampledFrom([]string{"", "stop", "ask_owner", "warn_only"}).Draw(t, "action"),
		ExemptP0: rapid.Bool().Draw(t, "exempt_p0"),
		Daily:    rapidDrawWindowConfig(t, "daily"),
		Monthly:  rapidDrawWindowConfig(t, "monthly"),
	}
	if p.Enabled && !rapidHasWindowLimit(p.Daily) && !rapidHasWindowLimit(p.Monthly) {
		v := int64(rapid.IntRange(1, 5).Draw(t, "fallback_calls"))
		p.Daily.MaxCalls = &v
	}
	return p
}

func rapidDrawPriority(t *rapid.T) string {
	return rapid.SampledFrom([]string{assistantwire.SpendingCapPriorityNormal, assistantwire.SpendingCapPriorityP0}).Draw(t, "priority")
}

func rapidDrawSource(t *rapid.T) string {
	return rapid.SampledFrom([]string{"", "purpose:triage", "purpose:summary", "worker"}).Draw(t, "source")
}

func rapidDrawRoute(t *rapid.T) string {
	return rapid.SampledFrom([]string{"model_api", "", "route:cli"}).Draw(t, "route")
}

func rapidDrawModel(t *rapid.T) string {
	return rapid.SampledFrom([]string{"", rapidTestModelA, rapidTestModelB, rapidUnpriced}).Draw(t, "model")
}

func rapidDrawUsage(t *rapid.T) aiwire.Usage {
	pick := func(name string) int {
		return rapid.SampledFrom([]int{-5, 0, 0, 1, 10, 100, 1000, 50_000}).Draw(t, name)
	}
	return aiwire.Usage{
		InputTokens:              pick("input"),
		OutputTokens:             pick("output"),
		CacheReadInputTokens:     pick("cache_read"),
		CacheCreationInputTokens: pick("cache_write"),
	}
}

func rapidDrawAgentUsage(t *rapid.T) (input, output, cacheRead, cacheWrite, cacheWrite1h int64) {
	pick := func(name string) int64 {
		return int64(rapid.SampledFrom([]int{-5, 0, 1, 10, 100, 1000, 10_000}).Draw(t, name))
	}
	return pick("agent_input"), pick("agent_output"), pick("agent_cache_read"), pick("agent_cache_write"), pick("agent_cache_write_1h")
}

type rapidZoneChoice struct {
	name    string
	loc     *time.Location
	anchors []time.Time
}

func rapidZoneChoices(tb rapid.TB) []rapidZoneChoice {
	tb.Helper()
	ny := rapidLoadLocation(tb, "America/New_York")
	shanghai := rapidLoadLocation(tb, "Asia/Shanghai")
	return []rapidZoneChoice{
		{name: "UTC", loc: time.UTC, anchors: []time.Time{
			time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
			time.Date(2026, 6, 30, 23, 30, 0, 0, time.UTC),
			time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC),
			time.Date(2028, 2, 28, 23, 30, 0, 0, time.UTC),
		}},
		{name: "America/New_York", loc: ny, anchors: []time.Time{
			time.Date(2026, 3, 8, 1, 0, 0, 0, ny),
			time.Date(2026, 11, 1, 0, 30, 0, 0, ny),
			time.Date(2026, 6, 29, 23, 30, 0, 0, ny),
			time.Date(2026, 3, 7, 23, 50, 0, 0, ny),
		}},
		{name: "Asia/Shanghai", loc: shanghai, anchors: []time.Time{
			time.Date(2026, 6, 15, 23, 30, 0, 0, shanghai),
			time.Date(2026, 2, 28, 23, 30, 0, 0, shanghai),
			time.Date(2026, 12, 31, 23, 30, 0, 0, shanghai),
		}},
	}
}

type rapidAdmissionSM struct {
	h *rapidLimiterHarness
}

func (s *rapidAdmissionSM) Check(t *rapid.T) {
	s.h.verify(t, "state machine check")
}

func (s *rapidAdmissionSM) BeginNormal(t *rapid.T) {
	s.h.begin(t, assistantwire.SpendingCapPriorityNormal, rapidDrawSource(t), rapidDrawRoute(t), rapidDrawModel(t))
}

func (s *rapidAdmissionSM) BeginP0(t *rapid.T) {
	s.h.begin(t, assistantwire.SpendingCapPriorityP0, rapidDrawSource(t), rapidDrawRoute(t), rapidDrawModel(t))
}

func (s *rapidAdmissionSM) CompleteRan(t *rapid.T) {
	if len(s.h.handles) > 0 {
		idx := rapid.IntRange(0, len(s.h.handles)-1).Draw(t, "handle")
		resolved := rapid.SampledFrom([]string{"", rapidTestModelA, rapidTestModelB, rapidUnpriced}).Draw(t, "resolved")
		s.h.finish(t, idx, resolved, rapidDrawUsage(t), true, rapid.Bool().Draw(t, "failed"))
		return
	}
	s.h.completeRanDirect(t, rapidDrawSource(t), rapidDrawRoute(t), rapidDrawModel(t), rapidDrawUsage(t))
}

func (s *rapidAdmissionSM) ReleaseCancel(t *rapid.T) {
	if len(s.h.handles) > 0 {
		idx := rapid.IntRange(0, len(s.h.handles)-1).Draw(t, "handle")
		s.h.finish(t, idx, "", aiwire.Usage{}, false, rapid.Bool().Draw(t, "failed"))
		return
	}
	s.h.releaseFresh(t, rapidDrawPriority(t), rapidDrawSource(t), rapidDrawRoute(t), rapidDrawModel(t))
}

func (s *rapidAdmissionSM) CheckCall(t *rapid.T) {
	s.h.checkCall(t, rapidDrawPriority(t), rapidDrawSource(t), rapidDrawRoute(t), rapidDrawModel(t))
}

func (s *rapidAdmissionSM) RecordUsage(t *rapid.T) {
	s.h.recordModelCall(t, rapidDrawSource(t), rapidDrawRoute(t), rapidDrawModel(t), rapidDrawUsage(t))
}

func (s *rapidAdmissionSM) AdmitAgent(t *rapid.T) {
	s.h.admitAgentRun(t, rapidDrawPriority(t), rapidDrawSource(t), "machine-1",
		rapid.SampledFrom([]string{"", "agent_turn", "purpose:agent", "worker"}).Draw(t, "agent_source"))
}

func (s *rapidAdmissionSM) AgentUsage(t *rapid.T) {
	input, output, cacheRead, cacheWrite, cacheWrite1h := rapidDrawAgentUsage(t)
	s.h.recordAgentUsage(t, "machine-1", rapidDrawModel(t),
		rapid.SampledFrom([]string{"", "claude", "codex"}).Draw(t, "agent"), input, output, cacheRead, cacheWrite, cacheWrite1h)
}

func (s *rapidAdmissionSM) SetPolicy(t *rapid.T) {
	s.h.setPolicy(t, rapidDrawPolicy(t))
}

func (s *rapidAdmissionSM) ResetWindow(t *rapid.T) {
	window := rapid.SampledFrom([]string{
		assistantwire.SpendingCapWindowDaily,
		assistantwire.SpendingCapWindowMonthly,
		assistantwire.SpendingCapWindowAll,
		"",
	}).Draw(t, "window")
	s.h.reset(t, window)
}

func (s *rapidAdmissionSM) AdvanceClock(t *rapid.T) {
	seconds := rapid.SampledFrom([]int{1, 30, 90, 600, 3600, 6 * 3600, 12 * 3600, 24 * 3600, 25 * 3600, 48 * 3600, 31 * 24 * 3600}).Draw(t, "seconds")
	s.h.advance(t, time.Duration(seconds)*time.Second)
}

func (s *rapidAdmissionSM) Observe(t *rapid.T) {
	s.h.observe(t)
}

func rapidRunAdmissionWitnesses(tb rapid.TB, hits map[string]int) {
	tb.Helper()
	stop := assistantwire.SpendingCapActionStop
	askOwner := assistantwire.SpendingCapActionAskOwner
	warnOnly := assistantwire.SpendingCapActionWarnOnly
	normal := assistantwire.SpendingCapPriorityNormal
	p0 := assistantwire.SpendingCapPriorityP0
	off := assistantwire.BudgetModeOff
	shadow := assistantwire.BudgetModeShadow
	enforce := assistantwire.BudgetModeEnforce

	// Witness 1: in-flight reservation, cancel release, exact cap, notice dedup, reset.
	h := newRapidHarness(rapidHarnessConfig{
		now:        time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
		loc:        time.UTC,
		policy:     rapidPolicy(true, stop, false, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(2)}, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(3)}),
		safetyMode: off, hits: hits,
	})
	h.observe(tb)
	h.releaseFresh(tb, normal, "purpose:triage", "model_api", rapidTestModelA)
	if h.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness1: first in-flight call should be admitted")
	}
	if h.begin(tb, normal, "", "model_api", rapidTestModelB) {
		tb.Fatal("witness1: second in-flight call should be admitted")
	}
	if !h.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness1: third concurrent call should be blocked by in-flight saturation")
	}
	if !h.begin(tb, p0, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness1: non-exempt P0 call should be blocked by cap")
	}
	if got := len(h.noticeList()); got != 0 {
		tb.Fatalf("witness1: tentative in-flight rejection emitted %d notices, want 0", got)
	}
	h.finish(tb, 0, "", aiwire.Usage{}, false, false)
	if h.checkCall(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness1: check should pass after one slot was released")
	}
	if h.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness1: released slot should admit a new in-flight call")
	}
	for len(h.handles) > 0 {
		h.finish(tb, 0, "", aiwire.Usage{}, false, false)
	}
	if snap := h.lim.Snapshot(); snap.Daily.Calls != 0 || snap.Monthly.Calls != 0 || snap.Daily.TotalTokens != 0 || snap.Monthly.TotalTokens != 0 {
		tb.Fatalf("witness1: released calls left usage behind: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	for i := 0; i < 2; i++ {
		if h.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
			tb.Fatalf("witness1: call %d should be admitted below cap", i)
		}
		h.finish(tb, 0, rapidTestModelA, aiwire.Usage{InputTokens: 10, OutputTokens: 5}, true, false)
	}
	if !h.checkCall(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness1: check should be blocked at daily call cap")
	}
	if !h.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness1: begin should be blocked at daily call cap")
	}
	if !h.releaseFresh(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness1: releaseFresh should observe the daily call cap block")
	}
	notices := h.noticeList()
	if len(notices) != 1 || notices[0].Window != assistantwire.SpendingCapWindowDaily ||
		notices[0].Metric != assistantwire.SpendingCapMetricCalls || notices[0].UsedCalls != 2 || notices[0].LimitCalls != 2 {
		tb.Fatalf("witness1: notices = %+v, want single daily calls notice with 2/2", notices)
	}
	if snap := h.lim.Snapshot(); snap.Daily.Calls != 2 || !snap.Daily.Breached || !snap.Daily.OwnerNotified ||
		snap.Monthly.Calls != 2 || snap.Monthly.Breached || snap.Monthly.OwnerNotified {
		tb.Fatalf("witness1: snapshot after cap = daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	h.reset(tb, assistantwire.SpendingCapWindowDaily)
	if snap := h.lim.Snapshot(); snap.Daily.Calls != 0 || snap.Daily.Breached || snap.Daily.OwnerNotified || snap.Monthly.Calls != 2 {
		tb.Fatalf("witness1: daily reset mismatch: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	if h.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness1: post-reset call should be admitted")
	}
	h.finish(tb, 0, rapidTestModelA, aiwire.Usage{InputTokens: 1}, true, false)
	h.completeRanDirect(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 1})
	notices = h.noticeList()
	if len(notices) != 3 {
		tb.Fatalf("witness1: notices after reset and monthly breach = %d, want 3: %+v", len(notices), notices)
	}
	var dailyNotices, monthlyNotices int
	for _, n := range notices {
		switch n.Window {
		case assistantwire.SpendingCapWindowDaily:
			dailyNotices++
		case assistantwire.SpendingCapWindowMonthly:
			monthlyNotices++
		}
	}
	if dailyNotices != 2 || monthlyNotices != 1 {
		tb.Fatalf("witness1: dailyNotices=%d monthlyNotices=%d, want 2/1", dailyNotices, monthlyNotices)
	}
	h.completeRanDirect(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 2})
	h.reset(tb, assistantwire.SpendingCapWindowAll)
	if snap := h.lim.Snapshot(); snap.Daily.Calls != 0 || snap.Monthly.Calls != 0 || len(snap.BySource) != 0 || snap.Daily.Breached || snap.Monthly.Breached {
		tb.Fatalf("witness1: reset all did not clear state: %+v", snap)
	}

	// Witness 2: ExemptP0 bypasses blocking while still being counted.
	hP0 := newRapidHarness(rapidHarnessConfig{
		now:        time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
		loc:        time.UTC,
		policy:     rapidPolicy(true, stop, true, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(10)}),
		safetyMode: off, hits: hits,
	})
	if hP0.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness2: first normal call should be admitted")
	}
	hP0.finish(tb, 0, rapidTestModelA, aiwire.Usage{InputTokens: 5}, true, false)
	if !hP0.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness2: normal call after cap should be blocked")
	}
	if hP0.begin(tb, p0, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness2: P0 call should bypass when ExemptP0 is true")
	}
	hP0.finish(tb, 0, rapidTestModelA, aiwire.Usage{OutputTokens: 5}, true, false)
	if hP0.checkCall(tb, p0, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness2: P0 check should be allowed after cap")
	}
	if got := len(hP0.noticeList()); got != 1 {
		tb.Fatalf("witness2: notices = %d, want 1", got)
	}
	if snap := hP0.lim.Snapshot(); snap.Daily.Calls != 2 || snap.Daily.TotalTokens != 10 || !snap.Daily.Breached || !snap.Daily.OwnerNotified {
		tb.Fatalf("witness2: P0 call was not fully accounted: %+v", snap.Daily)
	}
	hP0.hit("exempt_p0_bypass")

	// Witness 3: safety daily cap across enforce, shadow and off modes.
	hSafety := newRapidHarness(rapidHarnessConfig{
		now:        time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
		loc:        time.UTC,
		policy:     rapidPolicy(false, "", false, assistantwire.SpendingCapWindowConfig{}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: enforce, safetyUSD: 0.20, hits: hits,
	})
	hSafety.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 100_000})
	if !hSafety.begin(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness3: enforce safety cap should block normal caller")
	}
	if !hSafety.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness3: enforce safety cap should block check")
	}
	if hSafety.begin(tb, p0, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness3: enforce safety cap should exempt P0")
	}
	hSafety.finish(tb, 0, "", aiwire.Usage{}, false, false)
	if got := len(hSafety.noticeList()); got != 0 {
		tb.Fatalf("witness3: safety cap emitted %d owner notices, want 0", got)
	}
	hShadow := newRapidHarness(rapidHarnessConfig{
		now:        time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
		loc:        time.UTC,
		policy:     rapidPolicy(false, "", false, assistantwire.SpendingCapWindowConfig{}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: shadow, safetyUSD: 0.20, hits: hits,
	})
	hShadow.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 100_000})
	if hShadow.begin(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness3: shadow safety cap must not block")
	}
	hShadow.finish(tb, 0, "", aiwire.Usage{}, false, false)
	hOff := newRapidHarness(rapidHarnessConfig{
		now:        time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
		loc:        time.UTC,
		policy:     rapidPolicy(false, "", false, assistantwire.SpendingCapWindowConfig{}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: off, safetyUSD: 0.20, hits: hits,
	})
	hOff.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 100_000})
	if hOff.begin(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness3: off safety cap must not block")
	}
	hOff.finish(tb, 0, "", aiwire.Usage{}, false, false)

	// Witness 4: warn_only and ask_owner actions.
	hWarn := newRapidHarness(rapidHarnessConfig{
		now:        time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
		loc:        time.UTC,
		policy:     rapidPolicy(true, warnOnly, false, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: off, hits: hits,
	})
	hWarn.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 10})
	if hWarn.begin(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness4: warn_only must not block BeginModelCall")
	}
	hWarn.finish(tb, 0, rapidTestModelA, aiwire.Usage{InputTokens: 1}, true, false)
	if hWarn.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness4: warn_only must not block CheckModelCall")
	}
	if got := len(hWarn.noticeList()); got != 1 {
		tb.Fatalf("witness4: warn_only notices = %d, want 1", got)
	}
	if snap := hWarn.lim.Snapshot(); snap.Daily.Calls != 2 || !snap.Daily.Breached || !snap.Daily.OwnerNotified {
		tb.Fatalf("witness4: warn_only snapshot = %+v", snap.Daily)
	}
	hAsk := newRapidHarness(rapidHarnessConfig{
		now:        time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
		loc:        time.UTC,
		policy:     rapidPolicy(true, askOwner, false, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: off, hits: hits,
	})
	hAsk.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 5})
	if !hAsk.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness4: ask_owner should block CheckModelCall")
	}
	if !hAsk.begin(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness4: ask_owner should block BeginModelCall")
	}
	if got := hAsk.noticeList(); len(got) != 1 || got[0].Action != askOwner {
		tb.Fatalf("witness4: ask_owner notices = %+v", got)
	}

	// Witness 5: token and cost caps across windows, monthly reset, invalid policies.
	hCap := newRapidHarness(rapidHarnessConfig{
		now: time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
		loc: time.UTC,
		policy: rapidPolicy(true, stop, false,
			assistantwire.SpendingCapWindowConfig{MaxTokens: rapidInt64(10)},
			assistantwire.SpendingCapWindowConfig{MaxCostUSD: rapidFloat(0.05)}),
		safetyMode: off, hits: hits,
	})
	hCap.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 10})
	notices = hCap.noticeList()
	if len(notices) != 1 || notices[0].Window != assistantwire.SpendingCapWindowDaily || notices[0].Metric != assistantwire.SpendingCapMetricTokens {
		tb.Fatalf("witness5: daily token breach notices = %+v", notices)
	}
	if !hCap.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness5: check should be blocked by daily token cap")
	}
	hCap.reset(tb, assistantwire.SpendingCapWindowDaily)
	if snap := hCap.lim.Snapshot(); snap.Monthly.Calls != 1 || snap.Monthly.TotalTokens != 10 {
		tb.Fatalf("witness5: monthly state lost on daily reset: %+v", snap.Monthly)
	}
	hCap.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 20_000})
	if got := len(hCap.noticeList()); got != 3 {
		tb.Fatalf("witness5: notices after monthly breach = %d, want 3", got)
	}
	if !hCap.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness5: check should be blocked by daily token cap after monthly breach")
	}
	hCap.reset(tb, assistantwire.SpendingCapWindowMonthly)
	if snap := hCap.lim.Snapshot(); snap.Monthly.TotalTokens != 0 || snap.Monthly.Calls != 0 || snap.Daily.TotalTokens != 20_000 {
		tb.Fatalf("witness5: monthly reset mismatch: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	if !hCap.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness5: check should still be blocked by daily token cap")
	}
	hCap.reset(tb, assistantwire.SpendingCapWindowAll)
	if hCap.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witness5: check should pass after reset all")
	}
	hCap.setInvalidPolicy(tb, assistantwire.SpendingCapPolicy{Enabled: true, Action: stop})
	hCap.setInvalidPolicy(tb, assistantwire.SpendingCapPolicy{
		Enabled: true, Action: "ignore", Daily: assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)},
	})
	hCap.setInvalidPolicy(tb, assistantwire.SpendingCapPolicy{
		Enabled: true, Daily: assistantwire.SpendingCapWindowConfig{MaxTokens: rapidInt64(-1), MaxCalls: rapidInt64(1)},
	})

	// Witness 6: agent runs, agent usage, and month-boundary rollover clearing both windows.
	hRoll := newRapidHarness(rapidHarnessConfig{
		now:        time.Date(2026, 6, 30, 23, 59, 0, 0, time.UTC),
		loc:        time.UTC,
		policy:     rapidPolicy(true, stop, false, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(5)}),
		safetyMode: off, hits: hits,
	})
	hRoll.recordAgentUsage(tb, "machine-1", rapidTestModelA, "claude", 100, 50, 0, 0, 0)
	hRoll.recordAgentUsage(tb, "machine-1", rapidTestModelA, "", -1, -2, 0, 0, 0)
	if hRoll.admitAgentRun(tb, normal, "", "machine-1", "agent_turn") {
		tb.Fatal("witness6: first agent run should be admitted")
	}
	if !hRoll.admitAgentRun(tb, normal, "", "machine-1", "agent_turn") {
		tb.Fatal("witness6: second agent run should be blocked by daily call cap")
	}
	if snap := hRoll.lim.Snapshot(); snap.Daily.Calls != 1 || snap.Daily.AgentRuns != 1 || snap.Daily.TotalTokens != 150 || !snap.Daily.Breached || snap.Monthly.AgentRuns != 1 {
		tb.Fatalf("witness6: snapshot before rollover = daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	hRoll.advance(tb, 2*time.Minute)
	if snap := hRoll.lim.Snapshot(); snap.Daily.Calls != 0 || snap.Daily.TotalTokens != 0 || snap.Daily.Breached ||
		snap.Monthly.Calls != 0 || snap.Monthly.TotalTokens != 0 || snap.Monthly.Breached || len(snap.BySource) != 0 {
		tb.Fatalf("witness6: rollover carried prior window usage: daily=%+v monthly=%+v by_source=%+v", snap.Daily, snap.Monthly, snap.BySource)
	}
	if hRoll.admitAgentRun(tb, normal, "", "machine-1", "agent_turn") {
		tb.Fatal("witness6: new window should admit agent run again")
	}

	// Witness 7: a stale pre-reset finish must not release a post-reset reservation.
	hResetInflight := newRapidHarness(rapidHarnessConfig{
		now: time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC),
		loc: time.UTC,
		policy: rapidPolicy(true, stop, false,
			assistantwire.SpendingCapWindowConfig{},
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	if hResetInflight.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness7: A should be admitted before reset")
	}
	hResetInflight.reset(tb, assistantwire.SpendingCapWindowMonthly)
	if hResetInflight.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness7: B should be admitted after monthly reset")
	}
	hResetInflight.finish(tb, 0, "", aiwire.Usage{}, false, false) // stale A cancels
	if !hResetInflight.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness7: C must be rejected while B still holds the only monthly slot")
	}
	hResetInflight.finish(tb, 0, rapidTestModelA, aiwire.Usage{InputTokens: 1}, true, false)
	snap := hResetInflight.lim.Snapshot()
	if snap.Monthly.Calls != 1 || snap.Daily.Calls != 1 {
		tb.Fatalf("witness7: calls after stale cancel and B finish = daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	hResetInflight.hit("reset_stale_inflight_guard")
	rapidProbeInflightClean(tb, hResetInflight.lim, snap)

	// Witness 8: Reset("daily") guards the reset daily slot and releases the untouched monthly reservation.
	hResetDaily := newRapidHarness(rapidHarnessConfig{
		now: time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC),
		loc: time.UTC,
		policy: rapidPolicy(true, stop, false,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)},
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(2)}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	if hResetDaily.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness8: A should be admitted before daily reset")
	}
	hResetDaily.reset(tb, assistantwire.SpendingCapWindowDaily)
	if hResetDaily.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness8: B should be admitted after daily reset")
	}
	hResetDaily.finish(tb, 0, "", aiwire.Usage{}, false, false) // stale A cancels
	if !hResetDaily.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness8: C must be rejected while B holds the post-reset daily slot")
	}
	hResetDaily.finish(tb, 0, rapidTestModelA, aiwire.Usage{InputTokens: 1}, true, false)
	snap = hResetDaily.lim.Snapshot()
	if snap.Daily.Calls != 1 || snap.Monthly.Calls != 1 ||
		snap.Daily.TotalTokens != 1 || snap.Monthly.TotalTokens != 1 {
		tb.Fatalf("witness8: snapshot after stale cancel and B finish = daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	rapidProbeInflightClean(tb, hResetDaily.lim, snap)
	hResetDaily.hit("reset_daily_stale_guard")
	hResetDaily.hit("asym_reset_daily_monthly_slot")

	// Witness 9: Reset("monthly") guards the reset monthly slot and releases the untouched daily reservation.
	hResetMonthly := newRapidHarness(rapidHarnessConfig{
		now: time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC),
		loc: time.UTC,
		policy: rapidPolicy(true, stop, false,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(2)},
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	if hResetMonthly.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness9: A should be admitted before monthly reset")
	}
	hResetMonthly.reset(tb, assistantwire.SpendingCapWindowMonthly)
	if hResetMonthly.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness9: B should be admitted after monthly reset")
	}
	hResetMonthly.finish(tb, 0, "", aiwire.Usage{}, false, false) // stale A cancels
	if !hResetMonthly.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness9: C must be rejected while B holds the post-reset monthly slot")
	}
	hResetMonthly.finish(tb, 0, rapidTestModelA, aiwire.Usage{InputTokens: 1}, true, false)
	snap = hResetMonthly.lim.Snapshot()
	if snap.Daily.Calls != 1 || snap.Monthly.Calls != 1 ||
		snap.Daily.TotalTokens != 1 || snap.Monthly.TotalTokens != 1 {
		tb.Fatalf("witness9: snapshot after stale cancel and B finish = daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	rapidProbeInflightClean(tb, hResetMonthly.lim, snap)
	hResetMonthly.hit("reset_monthly_stale_guard")
	hResetMonthly.hit("asym_reset_monthly_daily_slot")

	// Witness 10: location ABA rollovers advance harness epochs and preserve the stale-handle guard.
	hABA := newRapidHarness(rapidHarnessConfig{
		now: time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC),
		loc: time.UTC,
		policy: rapidPolicy(true, stop, false,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)},
			assistantwire.SpendingCapWindowConfig{}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	if hABA.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness10: A should be admitted in UTC")
	}
	hABA.setLocation(tb, rapidLoadLocation(tb, "America/New_York"))
	hABA.setLocation(tb, time.UTC)
	if hABA.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness10: B should be admitted after ABA rollovers")
	}
	hABA.finish(tb, 0, "", aiwire.Usage{}, false, false) // stale A predates both rollovers
	if !hABA.begin(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witness10: C must be rejected while B holds the post-ABA daily slot")
	}
	hABA.finish(tb, 0, rapidTestModelA, aiwire.Usage{InputTokens: 1}, true, false)
	snap = hABA.lim.Snapshot()
	if snap.Daily.Calls != 1 || snap.Monthly.Calls != 1 ||
		snap.Daily.TotalTokens != 1 || snap.Monthly.TotalTokens != 1 {
		tb.Fatalf("witness10: snapshot after ABA stale cancel and B finish = daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	rapidProbeInflightClean(tb, hABA.lim, snap)
	hABA.hit("location_aba_guard")
}

func TestRapidLimiterAdmissionInflightReferenceModel(t *testing.T) {
	t.Parallel()
	hits := map[string]int{}
	rapidRunAdmissionWitnesses(t, hits)
	rapidRequireHits(t, hits, []string{
		"begin_normal_admitted", "begin_normal_blocked", "begin_p0_admitted", "begin_p0_blocked",
		"begin_blocked_by_policy", "check_allowed", "check_blocked",
		"finish_ran", "finish_release", "release_fresh_allowed", "release_fresh_blocked",
		"complete_ran_direct", "record_model_call",
		"agent_run_admitted", "agent_run_blocked", "agent_usage_nonzero", "agent_usage_zero",
		"policy_enabled", "policy_disabled", "policy_action_stop", "policy_action_ask_owner",
		"policy_action_warn_only", "policy_exempt_p0", "invalid_policy_rejected",
		"reset_daily", "reset_monthly", "reset_all", "hydrate_after_reset",
		"advance_clock", "rollover_daily", "rollover_monthly", "observe",
		"safety_blocked", "safety_p0_exempt_allowed", "safety_shadow_allowed", "safety_off_allowed",
		"notice_daily", "notice_monthly", "exempt_p0_bypass", "reset_stale_inflight_guard",
		"reset_daily_stale_guard", "asym_reset_daily_monthly_slot",
		"reset_monthly_stale_guard", "asym_reset_monthly_daily_slot",
		"location_change", "location_aba_guard",
	})
	zones := rapidZoneChoices(t)
	rapid.Check(t, func(t *rapid.T) {
		zone := zones[rapid.IntRange(0, len(zones)-1).Draw(t, "zone")]
		anchor := zone.anchors[rapid.IntRange(0, len(zone.anchors)-1).Draw(t, "anchor")]
		h := newRapidHarness(rapidHarnessConfig{
			now:    anchor,
			loc:    zone.loc,
			policy: rapidMustPolicy(rapidDrawPolicy(t)),
			safetyMode: rapid.SampledFrom([]assistantwire.BudgetMode{
				assistantwire.BudgetModeOff, assistantwire.BudgetModeShadow, assistantwire.BudgetModeEnforce,
			}).Draw(t, "safety_mode"),
			safetyUSD: rapid.SampledFrom([]float64{0, 0.05, 0.5, 5}).Draw(t, "safety_usd"),
		})
		sm := &rapidAdmissionSM{h: h}
		t.Repeat(rapid.StateMachineActions(sm))
	})
}

type rapidRolloverCase struct {
	name            string
	loc             *time.Location
	start           time.Time
	boundary        time.Time
	oldDailyStart   time.Time
	oldDailyEnd     time.Time
	newDailyStart   time.Time
	newDailyEnd     time.Time
	oldMonthlyStart time.Time
	oldMonthlyEnd   time.Time
	newMonthlyStart time.Time
	newMonthlyEnd   time.Time
	monthRolls      bool
	keys            []string
}

func rapidRunRolloverCase(tb rapid.TB, hits map[string]int, c rapidRolloverCase) {
	tb.Helper()
	h := newRapidHarness(rapidHarnessConfig{
		now:        c.start,
		loc:        c.loc,
		policy:     rapidPolicy(true, assistantwire.SpendingCapActionStop, false, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(10)}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	h.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{})
	h.recordAgentUsage(tb, "machine-1", rapidTestModelA, "claude", 100, 0, 0, 0, 0)
	snap := h.lim.Snapshot()
	if !snap.Daily.PeriodStart.Equal(c.oldDailyStart) || !snap.Daily.ResetsAt.Equal(c.oldDailyEnd) ||
		snap.Daily.Calls != 1 || snap.Daily.ModelCalls != 1 || snap.Daily.TotalTokens != 100 ||
		!snap.Daily.Breached || !snap.Daily.OwnerNotified {
		tb.Fatalf("%s: old daily window mismatch: got=%+v want [%v,%v) calls=1 tokens=100 breached/notified", c.name, snap.Daily, c.oldDailyStart, c.oldDailyEnd)
	}
	if !snap.Monthly.PeriodStart.Equal(c.oldMonthlyStart) || !snap.Monthly.ResetsAt.Equal(c.oldMonthlyEnd) ||
		snap.Monthly.Calls != 1 || snap.Monthly.ModelCalls != 1 || snap.Monthly.TotalTokens != 100 ||
		snap.Monthly.Breached || snap.Monthly.OwnerNotified {
		tb.Fatalf("%s: old monthly window mismatch: got=%+v want [%v,%v) calls=1 tokens=100 not-breached", c.name, snap.Monthly, c.oldMonthlyStart, c.oldMonthlyEnd)
	}
	if len(snap.BySource) == 0 {
		tb.Fatalf("%s: expected non-empty by_source before rollover", c.name)
	}
	notices := h.noticeList()
	if len(notices) != 1 || notices[0].Window != assistantwire.SpendingCapWindowDaily || !notices[0].PeriodStart.Equal(c.oldDailyStart) {
		tb.Fatalf("%s: old notices mismatch: %+v", c.name, notices)
	}
	if dur := c.oldDailyEnd.Sub(c.oldDailyStart); dur == 23*time.Hour {
		h.hit("observed_23h")
	} else if dur == 25*time.Hour {
		h.hit("observed_25h")
	}
	h.advance(tb, c.boundary.Sub(c.start))
	snap = h.lastSnap
	if !snap.Daily.PeriodStart.Equal(c.newDailyStart) || !snap.Daily.ResetsAt.Equal(c.newDailyEnd) ||
		snap.Daily.Calls != 0 || snap.Daily.ModelCalls != 0 || snap.Daily.AgentRuns != 0 ||
		snap.Daily.InputTokens != 0 || snap.Daily.OutputTokens != 0 || snap.Daily.TotalTokens != 0 ||
		snap.Daily.EstimatedCostUSD != 0 || snap.Daily.Breached || snap.Daily.BreachMetric != "" || snap.Daily.OwnerNotified ||
		snap.Daily.OwnerNotifiedAt != nil {
		tb.Fatalf("%s: new daily window carried prior usage or bad bounds: got=%+v want [%v,%v) zero", c.name, snap.Daily, c.newDailyStart, c.newDailyEnd)
	}
	if c.monthRolls {
		if !snap.Monthly.PeriodStart.Equal(c.newMonthlyStart) || !snap.Monthly.ResetsAt.Equal(c.newMonthlyEnd) ||
			snap.Monthly.Calls != 0 || snap.Monthly.ModelCalls != 0 || snap.Monthly.TotalTokens != 0 ||
			snap.Monthly.EstimatedCostUSD != 0 || snap.Monthly.Breached || snap.Monthly.OwnerNotified {
			tb.Fatalf("%s: new monthly window carried prior usage or bad bounds: got=%+v want [%v,%v) zero", c.name, snap.Monthly, c.newMonthlyStart, c.newMonthlyEnd)
		}
	} else {
		if !snap.Monthly.PeriodStart.Equal(c.oldMonthlyStart) || !snap.Monthly.ResetsAt.Equal(c.oldMonthlyEnd) ||
			snap.Monthly.Calls != 1 || snap.Monthly.ModelCalls != 1 || snap.Monthly.TotalTokens != 100 ||
			snap.Monthly.Breached || snap.Monthly.OwnerNotified {
			tb.Fatalf("%s: preserved monthly window changed across day rollover: got=%+v want [%v,%v) calls=1 tokens=100", c.name, snap.Monthly, c.oldMonthlyStart, c.oldMonthlyEnd)
		}
	}
	if len(snap.BySource) != 0 {
		tb.Fatalf("%s: by_source survived daily rollover: %+v", c.name, snap.BySource)
	}
	if got := h.noticeList(); len(got) != 1 {
		tb.Fatalf("%s: rollover itself emitted notices: %+v", c.name, got)
	}
	// New window must be able to admit and breach again, with a fresh notice keyed to the new period.
	h.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{})
	notices = h.noticeList()
	if len(notices) != 2 || !notices[1].PeriodStart.Equal(c.newDailyStart) ||
		notices[1].Window != assistantwire.SpendingCapWindowDaily || notices[1].UsedCalls != 1 {
		tb.Fatalf("%s: new-window notice mismatch: %+v", c.name, notices)
	}
	snap = h.lastSnap
	if !snap.Daily.Breached || !snap.Daily.OwnerNotified || snap.Daily.Calls != 1 {
		tb.Fatalf("%s: new window did not re-arm breach: %+v", c.name, snap.Daily)
	}
	h.hit("notice_rearmed")
	h.hit("no_prior_carry")
	for _, k := range c.keys {
		h.hit(k)
	}
}

func TestRapidLimiterTimezoneDSTRollover(t *testing.T) {
	t.Parallel()
	hits := map[string]int{}
	ny := rapidLoadLocation(t, "America/New_York")
	shanghai := rapidLoadLocation(t, "Asia/Shanghai")
	cases := []rapidRolloverCase{
		{
			name: "utc_midnight", loc: time.UTC,
			start:         time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC),
			boundary:      time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
			oldDailyStart: time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC), oldDailyEnd: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
			newDailyStart: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC), newDailyEnd: time.Date(2026, 6, 17, 0, 0, 0, 0, time.UTC),
			oldMonthlyStart: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), oldMonthlyEnd: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
			newMonthlyStart: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), newMonthlyEnd: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
			keys: []string{"zone_utc", "midnight_rollover", "month_preserved"},
		},
		{
			name: "utc_month_end", loc: time.UTC,
			start:         time.Date(2026, 1, 31, 23, 0, 0, 0, time.UTC),
			boundary:      time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
			oldDailyStart: time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC), oldDailyEnd: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
			newDailyStart: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), newDailyEnd: time.Date(2026, 2, 2, 0, 0, 0, 0, time.UTC),
			oldMonthlyStart: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), oldMonthlyEnd: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
			newMonthlyStart: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), newMonthlyEnd: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
			monthRolls: true, keys: []string{"zone_utc", "month_end", "month_boundary_rollover"},
		},
		{
			name: "utc_year_end", loc: time.UTC,
			start:         time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC),
			boundary:      time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
			oldDailyStart: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), oldDailyEnd: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
			newDailyStart: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), newDailyEnd: time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC),
			oldMonthlyStart: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), oldMonthlyEnd: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
			newMonthlyStart: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), newMonthlyEnd: time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC),
			monthRolls: true, keys: []string{"zone_utc", "year_end_rollover", "month_boundary_rollover"},
		},
		{
			name: "utc_leap_feb28_to_feb29", loc: time.UTC,
			start:         time.Date(2028, 2, 28, 12, 0, 0, 0, time.UTC),
			boundary:      time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC),
			oldDailyStart: time.Date(2028, 2, 28, 0, 0, 0, 0, time.UTC), oldDailyEnd: time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC),
			newDailyStart: time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC), newDailyEnd: time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC),
			oldMonthlyStart: time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC), oldMonthlyEnd: time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC),
			newMonthlyStart: time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC), newMonthlyEnd: time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC),
			keys: []string{"zone_utc", "leap_day", "month_preserved", "midnight_rollover"},
		},
		{
			name: "utc_leap_feb29_to_mar1", loc: time.UTC,
			start:         time.Date(2028, 2, 29, 23, 0, 0, 0, time.UTC),
			boundary:      time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC),
			oldDailyStart: time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC), oldDailyEnd: time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC),
			newDailyStart: time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC), newDailyEnd: time.Date(2028, 3, 2, 0, 0, 0, 0, time.UTC),
			oldMonthlyStart: time.Date(2028, 2, 1, 0, 0, 0, 0, time.UTC), oldMonthlyEnd: time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC),
			newMonthlyStart: time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC), newMonthlyEnd: time.Date(2028, 4, 1, 0, 0, 0, 0, time.UTC),
			monthRolls: true, keys: []string{"zone_utc", "leap_day", "month_boundary_rollover"},
		},
		{
			name: "ny_dst_spring_forward", loc: ny,
			start:         time.Date(2026, 3, 8, 1, 30, 0, 0, ny),
			boundary:      time.Date(2026, 3, 9, 0, 0, 0, 0, ny),
			oldDailyStart: time.Date(2026, 3, 8, 0, 0, 0, 0, ny), oldDailyEnd: time.Date(2026, 3, 9, 0, 0, 0, 0, ny),
			newDailyStart: time.Date(2026, 3, 9, 0, 0, 0, 0, ny), newDailyEnd: time.Date(2026, 3, 10, 0, 0, 0, 0, ny),
			oldMonthlyStart: time.Date(2026, 3, 1, 0, 0, 0, 0, ny), oldMonthlyEnd: time.Date(2026, 4, 1, 0, 0, 0, 0, ny),
			newMonthlyStart: time.Date(2026, 3, 1, 0, 0, 0, 0, ny), newMonthlyEnd: time.Date(2026, 4, 1, 0, 0, 0, 0, ny),
			keys: []string{"zone_ny", "dst_spring_23h", "month_preserved", "midnight_rollover"},
		},
		{
			name: "ny_dst_fall_back", loc: ny,
			start:         time.Date(2026, 11, 1, 0, 30, 0, 0, ny),
			boundary:      time.Date(2026, 11, 2, 0, 0, 0, 0, ny),
			oldDailyStart: time.Date(2026, 11, 1, 0, 0, 0, 0, ny), oldDailyEnd: time.Date(2026, 11, 2, 0, 0, 0, 0, ny),
			newDailyStart: time.Date(2026, 11, 2, 0, 0, 0, 0, ny), newDailyEnd: time.Date(2026, 11, 3, 0, 0, 0, 0, ny),
			oldMonthlyStart: time.Date(2026, 11, 1, 0, 0, 0, 0, ny), oldMonthlyEnd: time.Date(2026, 12, 1, 0, 0, 0, 0, ny),
			newMonthlyStart: time.Date(2026, 11, 1, 0, 0, 0, 0, ny), newMonthlyEnd: time.Date(2026, 12, 1, 0, 0, 0, 0, ny),
			keys: []string{"zone_ny", "dst_fall_25h", "month_preserved", "midnight_rollover"},
		},
		{
			name: "shanghai_day_boundary", loc: shanghai,
			start:         time.Date(2026, 6, 15, 23, 0, 0, 0, shanghai),
			boundary:      time.Date(2026, 6, 16, 0, 0, 0, 0, shanghai),
			oldDailyStart: time.Date(2026, 6, 15, 0, 0, 0, 0, shanghai), oldDailyEnd: time.Date(2026, 6, 16, 0, 0, 0, 0, shanghai),
			newDailyStart: time.Date(2026, 6, 16, 0, 0, 0, 0, shanghai), newDailyEnd: time.Date(2026, 6, 17, 0, 0, 0, 0, shanghai),
			oldMonthlyStart: time.Date(2026, 6, 1, 0, 0, 0, 0, shanghai), oldMonthlyEnd: time.Date(2026, 7, 1, 0, 0, 0, 0, shanghai),
			newMonthlyStart: time.Date(2026, 6, 1, 0, 0, 0, 0, shanghai), newMonthlyEnd: time.Date(2026, 7, 1, 0, 0, 0, 0, shanghai),
			keys: []string{"zone_shanghai", "midnight_rollover", "month_preserved"},
		},
		{
			name: "shanghai_month_boundary", loc: shanghai,
			start:         time.Date(2026, 2, 28, 23, 0, 0, 0, shanghai),
			boundary:      time.Date(2026, 3, 1, 0, 0, 0, 0, shanghai),
			oldDailyStart: time.Date(2026, 2, 28, 0, 0, 0, 0, shanghai), oldDailyEnd: time.Date(2026, 3, 1, 0, 0, 0, 0, shanghai),
			newDailyStart: time.Date(2026, 3, 1, 0, 0, 0, 0, shanghai), newDailyEnd: time.Date(2026, 3, 2, 0, 0, 0, 0, shanghai),
			oldMonthlyStart: time.Date(2026, 2, 1, 0, 0, 0, 0, shanghai), oldMonthlyEnd: time.Date(2026, 3, 1, 0, 0, 0, 0, shanghai),
			newMonthlyStart: time.Date(2026, 3, 1, 0, 0, 0, 0, shanghai), newMonthlyEnd: time.Date(2026, 4, 1, 0, 0, 0, 0, shanghai),
			monthRolls: true, keys: []string{"zone_shanghai", "month_end", "month_boundary_rollover"},
		},
	}
	// Pin the exact DST day lengths independently of the helper used for bounds.
	if got := time.Date(2026, 3, 9, 0, 0, 0, 0, ny).Sub(time.Date(2026, 3, 8, 0, 0, 0, 0, ny)); got != 23*time.Hour {
		t.Fatalf("New York spring-forward day duration = %v, want 23h", got)
	}
	if got := time.Date(2026, 11, 2, 0, 0, 0, 0, ny).Sub(time.Date(2026, 11, 1, 0, 0, 0, 0, ny)); got != 25*time.Hour {
		t.Fatalf("New York fall-back day duration = %v, want 25h", got)
	}
	for _, c := range cases {
		rapidRunRolloverCase(t, hits, c)
	}
	// The repeated fall-back hour stays inside the same daily window at both passes.
	hRepeated := newRapidHarness(rapidHarnessConfig{
		now:        time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC),
		loc:        ny,
		policy:     rapidPolicy(true, assistantwire.SpendingCapActionStop, false, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(5)}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	hRepeated.recordModelCall(t, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 5})
	snap := hRepeated.lim.Snapshot()
	if !snap.Daily.PeriodStart.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, ny)) || !snap.Daily.ResetsAt.Equal(time.Date(2026, 11, 2, 0, 0, 0, 0, ny)) {
		t.Fatalf("fall-back first pass bounds = [%v,%v)", snap.Daily.PeriodStart, snap.Daily.ResetsAt)
	}
	hRepeated.advance(t, time.Hour) // 01:30 EST, the repeated local hour
	if got := hRepeated.lim.Snapshot(); !got.Daily.PeriodStart.Equal(snap.Daily.PeriodStart) || got.Daily.Calls != 1 {
		t.Fatalf("fall-back repeated hour changed daily window: %+v vs %+v", got.Daily, snap.Daily)
	}
	hRepeated.hit("dst_fall_repeated_hour")
	// The skipped spring-forward hour belongs to the same local day.
	hSkipped := newRapidHarness(rapidHarnessConfig{
		now:        time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC), // 03:30 EDT, 02:30 does not exist
		loc:        ny,
		policy:     rapidPolicy(true, assistantwire.SpendingCapActionStop, false, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(5)}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	hSkipped.recordModelCall(t, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 5})
	if got := hSkipped.lim.Snapshot(); !got.Daily.PeriodStart.Equal(time.Date(2026, 3, 8, 0, 0, 0, 0, ny)) || !got.Daily.ResetsAt.Equal(time.Date(2026, 3, 9, 0, 0, 0, 0, ny)) {
		t.Fatalf("spring-forward skipped hour bounds = [%v,%v)", got.Daily.PeriodStart, got.Daily.ResetsAt)
	}
	hSkipped.advance(t, time.Date(2026, 3, 9, 0, 0, 0, 0, ny).Sub(time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC)))
	if got := hSkipped.lim.Snapshot(); got.Daily.Calls != 0 || got.Daily.Breached {
		t.Fatalf("spring-forward rollover carried usage: %+v", got.Daily)
	}
	hSkipped.hit("dst_spring_skipped_hour")
	// The same UTC instant is already March in Shanghai and still February in UTC.
	utcInstant := time.Date(2026, 2, 28, 16, 0, 0, 0, time.UTC)
	hUTC := newRapidHarness(rapidHarnessConfig{
		now:        utcInstant,
		loc:        time.UTC,
		policy:     rapidPolicy(true, assistantwire.SpendingCapActionStop, false, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(5)}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	hUTC.recordModelCall(t, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 5})
	if got := hUTC.lim.Snapshot(); !got.Monthly.PeriodStart.Equal(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("UTC monthly window at 2026-02-28T16:00Z = %v, want February", got.Monthly.PeriodStart)
	}
	hShanghai := newRapidHarness(rapidHarnessConfig{
		now:        utcInstant,
		loc:        shanghai,
		policy:     rapidPolicy(true, assistantwire.SpendingCapActionStop, false, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(5)}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	hShanghai.recordModelCall(t, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 5})
	if got := hShanghai.lim.Snapshot(); !got.Monthly.PeriodStart.Equal(time.Date(2026, 3, 1, 0, 0, 0, 0, shanghai)) {
		t.Fatalf("Shanghai monthly window at 2026-02-28T16:00Z = %v, want March", got.Monthly.PeriodStart)
	}
	hUTC.hit("cross_timezone_month_difference")

	rapidRequireHits(t, hits, []string{
		"zone_utc", "zone_ny", "zone_shanghai", "midnight_rollover", "month_preserved",
		"month_end", "month_boundary_rollover", "year_end_rollover", "leap_day",
		"dst_spring_23h", "dst_fall_25h", "observed_23h", "observed_25h",
		"dst_fall_repeated_hour", "dst_spring_skipped_hour", "cross_timezone_month_difference",
		"notice_rearmed", "no_prior_carry",
	})
	zones := rapidZoneChoices(t)
	rapid.Check(t, func(t *rapid.T) {
		zone := zones[rapid.IntRange(0, len(zones)-1).Draw(t, "zone")]
		year := rapid.IntRange(2024, 2029).Draw(t, "year")
		month := rapid.IntRange(1, 12).Draw(t, "month")
		day := rapid.IntRange(1, 31).Draw(t, "day")
		hour := rapid.IntRange(0, 23).Draw(t, "hour")
		minute := rapid.IntRange(0, 59).Draw(t, "minute")
		start := time.Date(year, time.Month(month), day, hour, minute, 0, 0, zone.loc)
		h := newRapidHarness(rapidHarnessConfig{
			now:        start,
			loc:        zone.loc,
			policy:     rapidPolicy(true, assistantwire.SpendingCapActionStop, false, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}, assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(10)}),
			safetyMode: assistantwire.BudgetModeOff,
		})
		h.recordModelCall(t, "", "model_api", rapidTestModelA, aiwire.Usage{})
		h.recordAgentUsage(t, "machine-1", rapidTestModelA, "claude", 17, 0, 0, 0, 0)
		old := h.lastSnap
		oldDailyStart, oldDailyEnd := rapidDailyBounds(start, zone.loc)
		oldMonthlyStart, oldMonthlyEnd := rapidMonthlyBounds(start, zone.loc)
		if !old.Daily.PeriodStart.Equal(oldDailyStart) || !old.Daily.ResetsAt.Equal(oldDailyEnd) ||
			!old.Monthly.PeriodStart.Equal(oldMonthlyStart) || !old.Monthly.ResetsAt.Equal(oldMonthlyEnd) {
			t.Fatalf("%s %v: initial bounds mismatch daily=[%v,%v) monthly=[%v,%v)",
				zone.name, start, old.Daily.PeriodStart, old.Daily.ResetsAt, old.Monthly.PeriodStart, old.Monthly.ResetsAt)
		}
		if old.Daily.Calls != 1 || old.Daily.TotalTokens != 17 || !old.Daily.Breached || !old.Daily.OwnerNotified {
			t.Fatalf("%s %v: old daily mismatch: %+v", zone.name, start, old.Daily)
		}
		oldLocal := start.In(zone.loc)
		oldPeriodKey := fmt.Sprintf("%d-%02d", oldLocal.Year(), int(oldLocal.Month()))
		boundary := oldDailyEnd
		h.advance(t, boundary.Sub(start))
		after := h.lastSnap
		newDailyStart, newDailyEnd := rapidDailyBounds(boundary, zone.loc)
		newMonthlyStart, newMonthlyEnd := rapidMonthlyBounds(boundary, zone.loc)
		if !after.Daily.PeriodStart.Equal(newDailyStart) || !after.Daily.ResetsAt.Equal(newDailyEnd) ||
			after.Daily.Calls != 0 || after.Daily.ModelCalls != 0 || after.Daily.AgentRuns != 0 ||
			after.Daily.InputTokens != 0 || after.Daily.OutputTokens != 0 || after.Daily.TotalTokens != 0 ||
			after.Daily.EstimatedCostUSD != 0 || after.Daily.Breached || after.Daily.OwnerNotified {
			t.Fatalf("%s old=%s boundary=%v: new daily window carried prior usage: %+v", zone.name, oldPeriodKey, boundary, after.Daily)
		}
		if len(after.BySource) != 0 {
			t.Fatalf("%s boundary=%v: by_source not cleared: %+v", zone.name, boundary, after.BySource)
		}
		if got := len(h.noticeList()); got != 1 {
			t.Fatalf("%s boundary=%v: rollover emitted notices: %d", zone.name, boundary, got)
		}
		newLocal := boundary.In(zone.loc)
		newPeriodKey := fmt.Sprintf("%d-%02d", newLocal.Year(), int(newLocal.Month()))
		if newPeriodKey != oldPeriodKey {
			if !after.Monthly.PeriodStart.Equal(newMonthlyStart) || !after.Monthly.ResetsAt.Equal(newMonthlyEnd) ||
				after.Monthly.Calls != 0 || after.Monthly.ModelCalls != 0 || after.Monthly.TotalTokens != 0 ||
				after.Monthly.EstimatedCostUSD != 0 || after.Monthly.Breached || after.Monthly.OwnerNotified {
				t.Fatalf("%s %s -> %s: new monthly window carried prior usage: %+v", zone.name, oldPeriodKey, newPeriodKey, after.Monthly)
			}
		} else if !after.Monthly.PeriodStart.Equal(oldMonthlyStart) || !after.Monthly.ResetsAt.Equal(oldMonthlyEnd) ||
			after.Monthly.Calls != 1 || after.Monthly.ModelCalls != 1 || after.Monthly.TotalTokens != 17 ||
			after.Monthly.Breached || after.Monthly.OwnerNotified {
			t.Fatalf("%s %s: monthly window changed across day rollover: %+v", zone.name, oldPeriodKey, after.Monthly)
		}
		h.recordModelCall(t, "", "model_api", rapidTestModelA, aiwire.Usage{})
		notices := h.noticeList()
		if len(notices) != 2 || !notices[1].PeriodStart.Equal(newDailyStart) || notices[1].UsedCalls != 1 {
			t.Fatalf("%s boundary=%v: new window notice mismatch: %+v", zone.name, boundary, notices)
		}
	})
}

type rapidPersistenceSM struct {
	h *rapidLimiterHarness
}

func (s *rapidPersistenceSM) Check(t *rapid.T) {
	s.h.verify(t, "persistence check")
	rapidCheckUpsertMonotonicity(t, "persistence check", s.h.store)
}

func (s *rapidPersistenceSM) RecordModel(t *rapid.T) {
	s.h.recordModelCall(t, rapidDrawSource(t), rapidDrawRoute(t), rapidDrawModel(t), rapidDrawUsage(t))
}

func (s *rapidPersistenceSM) AgentUsage(t *rapid.T) {
	input, output, cacheRead, cacheWrite, cacheWrite1h := rapidDrawAgentUsage(t)
	s.h.recordAgentUsage(t, "machine-1", rapidDrawModel(t),
		rapid.SampledFrom([]string{"", "claude", "codex"}).Draw(t, "agent"), input, output, cacheRead, cacheWrite, cacheWrite1h)
}

func (s *rapidPersistenceSM) AgentRun(t *rapid.T) {
	s.h.admitAgentRun(t, rapidDrawPriority(t), rapidDrawSource(t), "machine-1",
		rapid.SampledFrom([]string{"", "agent_turn", "purpose:agent"}).Draw(t, "agent_source"))
}

func (s *rapidPersistenceSM) CheckCall(t *rapid.T) {
	s.h.checkCall(t, rapidDrawPriority(t), rapidDrawSource(t), rapidDrawRoute(t), rapidDrawModel(t))
}

func (s *rapidPersistenceSM) SetPolicy(t *rapid.T) {
	s.h.setPolicy(t, rapidDrawPolicy(t))
}

func (s *rapidPersistenceSM) ResetWindow(t *rapid.T) {
	window := rapid.SampledFrom([]string{
		assistantwire.SpendingCapWindowDaily,
		assistantwire.SpendingCapWindowMonthly,
		assistantwire.SpendingCapWindowAll,
		"",
	}).Draw(t, "window")
	s.h.reset(t, window)
}

func (s *rapidPersistenceSM) Flush(t *rapid.T) {
	s.h.flush(t)
}

func (s *rapidPersistenceSM) Hydrate(t *rapid.T) {
	s.h.hydrate(t)
}

func (s *rapidPersistenceSM) Restart(t *rapid.T) {
	s.h.restart(t)
}

func (s *rapidPersistenceSM) AdvanceClock(t *rapid.T) {
	seconds := rapid.SampledFrom([]int{1, 60, 600, 3600, 12 * 3600, 24 * 3600, 25 * 3600, 31 * 24 * 3600}).Draw(t, "seconds")
	s.h.advance(t, time.Duration(seconds)*time.Second)
}

func (s *rapidPersistenceSM) Observe(t *rapid.T) {
	s.h.observe(t)
}

func rapidSeededStore(now time.Time, loc *time.Location, daily, monthly assistantwire.SpendingCapWindowUsage) *rapidWindowStore {
	daily.Window = assistantwire.SpendingCapWindowDaily
	daily.PeriodStart, daily.ResetsAt = rapidDailyBounds(now, loc)
	monthly.Window = assistantwire.SpendingCapWindowMonthly
	monthly.PeriodStart, monthly.ResetsAt = rapidMonthlyBounds(now, loc)
	st := &rapidWindowStore{
		rows:    map[string]assistantwire.SpendingCapWindowUsage{},
		updated: map[string]time.Time{},
	}
	st.rows[rapidStoreKey(daily.Window, daily.PeriodStart)] = daily
	st.updated[rapidStoreKey(daily.Window, daily.PeriodStart)] = now.UTC()
	st.rows[rapidStoreKey(monthly.Window, monthly.PeriodStart)] = monthly
	st.updated[rapidStoreKey(monthly.Window, monthly.PeriodStart)] = now.UTC()
	return st
}

func rapidStoreClock(st *rapidWindowStore, clk *fakeClock) {
	st.mu.Lock()
	st.clock = clk.Now
	st.mu.Unlock()
}

func rapidNewStoreLimiter(clk *fakeClock, loc *time.Location, policy assistantwire.SpendingCapPolicy, st *rapidWindowStore) *spendcap.Limiter {
	rapidStoreClock(st, clk)
	return spendcap.New(
		spendcap.WithClock(clk.Now),
		spendcap.WithLocation(func() *time.Location { return loc }),
		spendcap.WithPricer(rapidTestPricer),
		spendcap.WithPolicy(policy),
		spendcap.WithSafetyDailyCap(assistantwire.BudgetModeOff, 0),
		spendcap.WithWindowStore(st),
		spendcap.WithPersistInterval(rapidPersistGap),
	)
}

func rapidRunPersistenceWitnesses(tb rapid.TB, hits map[string]int) {
	tb.Helper()
	stop := assistantwire.SpendingCapActionStop
	askOwner := assistantwire.SpendingCapActionAskOwner
	warnOnly := assistantwire.SpendingCapActionWarnOnly
	normal := assistantwire.SpendingCapPriorityNormal

	// Witness A: model-checked mutating persistence sequence.
	h := newRapidHarness(rapidHarnessConfig{
		now: time.Date(2026, 6, 30, 23, 30, 0, 0, time.UTC),
		loc: time.UTC,
		policy: rapidPolicy(true, stop, false,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(3)},
			assistantwire.SpendingCapWindowConfig{MaxTokens: rapidInt64(50)}),
		safetyMode: assistantwire.BudgetModeOff,
		store:      &rapidWindowStore{},
		hydrate:    true,
		hits:       hits,
	})
	h.observe(tb)
	h.hydrate(tb)
	h.flush(tb)
	h.recordModelCall(tb, "purpose:triage", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 10})
	h.recordModelCall(tb, "purpose:triage", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 20})
	h.flush(tb)
	if h.admitAgentRun(tb, normal, "", "machine-1", "agent_turn") {
		tb.Fatal("witnessA: agent run should be admitted below daily call cap")
	}
	h.recordAgentUsage(tb, "machine-1", rapidTestModelA, "claude", 50, 25, 0, 0, 0)
	h.recordAgentUsage(tb, "machine-1", rapidTestModelA, "", 0, 0, 0, 0, 0)
	if !h.admitAgentRun(tb, normal, "", "machine-1", "agent_turn") {
		tb.Fatal("witnessA: agent run should be blocked after daily cap")
	}
	if !h.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witnessA: check should be blocked after daily cap")
	}
	h.flush(tb)
	h.setPolicy(tb, rapidPolicy(true, warnOnly, false,
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(3)},
		assistantwire.SpendingCapWindowConfig{MaxTokens: rapidInt64(50)}))
	if h.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witnessA: warn_only check should allow")
	}
	h.setPolicy(tb, rapidPolicy(true, askOwner, false,
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(3)},
		assistantwire.SpendingCapWindowConfig{MaxTokens: rapidInt64(50)}))
	h.setPolicy(tb, rapidPolicy(true, stop, true,
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(100)},
		assistantwire.SpendingCapWindowConfig{MaxTokens: rapidInt64(1000)}))
	h.reset(tb, assistantwire.SpendingCapWindowDaily)
	h.reset(tb, assistantwire.SpendingCapWindowMonthly)
	h.recordModelCall(tb, "", "model_api", rapidTestModelB, aiwire.Usage{OutputTokens: 10})
	h.flush(tb)
	h.restart(tb)
	h.advance(tb, 2*time.Hour) // 2026-06-30 23:30 UTC -> 2026-07-01 01:30 UTC
	h.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 5})
	h.flush(tb)
	h.restart(tb)
	h.reset(tb, assistantwire.SpendingCapWindowAll)
	h.flush(tb)
	h.hydrate(tb)
	rapidCheckUpsertMonotonicity(tb, "witnessA", h.store)

	// Witness B1: hydrate, reset daily, hydrate again, flush, restart: prior daily spend never resurrects.
	ctx := context.Background()
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	dStart, _ := rapidDailyBounds(now, time.UTC)
	policy := rapidPolicy(true, stop, false,
		assistantwire.SpendingCapWindowConfig{MaxCostUSD: rapidFloat(100)},
		assistantwire.SpendingCapWindowConfig{MaxCostUSD: rapidFloat(100)})
	seedDaily := assistantwire.SpendingCapWindowUsage{
		Calls: 5, ModelCalls: 5, InputTokens: 500_000, TotalTokens: 500_000, EstimatedCostUSD: 5.0,
	}
	seedMonthly := assistantwire.SpendingCapWindowUsage{
		Calls: 20, ModelCalls: 20, InputTokens: 2_000_000, TotalTokens: 2_000_000, EstimatedCostUSD: 20.0,
	}
	st1 := rapidSeededStore(now, time.UTC, seedDaily, seedMonthly)
	clk1 := &fakeClock{now: now}
	lim1 := rapidNewStoreLimiter(clk1, time.UTC, policy, st1)
	if err := lim1.HydrateWindows(ctx); err != nil {
		tb.Fatalf("witnessB1 HydrateWindows: %v", err)
	}
	snap := lim1.Snapshot()
	if snap.Daily.Calls != 5 || !rapidApproxEqual(snap.Daily.EstimatedCostUSD, 5.0) ||
		snap.Monthly.Calls != 20 || !rapidApproxEqual(snap.Monthly.EstimatedCostUSD, 20.0) {
		tb.Fatalf("witnessB1 hydrated seed mismatch: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	lim1.Reset(assistantwire.SpendingCapWindowDaily)
	snap = lim1.Snapshot()
	if snap.Daily.Calls != 0 || snap.Daily.EstimatedCostUSD != 0 || snap.Daily.Breached || snap.Daily.OwnerNotified ||
		snap.Monthly.Calls != 20 || !rapidApproxEqual(snap.Monthly.EstimatedCostUSD, 20.0) {
		tb.Fatalf("witnessB1 daily reset mismatch: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	if err := lim1.HydrateWindows(ctx); err != nil {
		tb.Fatalf("witnessB1 post-reset HydrateWindows: %v", err)
	}
	snap = lim1.Snapshot()
	if snap.Daily.Calls != 0 || snap.Daily.EstimatedCostUSD != 0 || snap.Monthly.Calls != 20 {
		tb.Fatalf("witnessB1 hydrate revived reset daily: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	if err := lim1.Flush(ctx); err != nil {
		tb.Fatalf("witnessB1 Flush: %v", err)
	}
	rowD, ok := st1.row(assistantwire.SpendingCapWindowDaily, dStart)
	if !ok || rowD.Calls != 0 || rowD.EstimatedCostUSD != 0 {
		tb.Fatalf("witnessB1 persisted daily row after reset: ok=%v row=%+v", ok, rowD)
	}
	clk2 := &fakeClock{now: now}
	lim2 := rapidNewStoreLimiter(clk2, time.UTC, policy, st1)
	if err := lim2.HydrateWindows(ctx); err != nil {
		tb.Fatalf("witnessB1 restart HydrateWindows: %v", err)
	}
	snap = lim2.Snapshot()
	if snap.Daily.Calls != 0 || snap.Daily.EstimatedCostUSD != 0 ||
		snap.Monthly.Calls != 20 || !rapidApproxEqual(snap.Monthly.EstimatedCostUSD, 20.0) {
		tb.Fatalf("witnessB1 restart resurrected pre-reset daily spend: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	hits["reset_non_resurrection"]++

	// Witness B2: Reset daily before hydration suppresses the stale store row on later hydrate and restart.
	st2 := rapidSeededStore(now, time.UTC, seedDaily, seedMonthly)
	clk3 := &fakeClock{now: now}
	lim3 := rapidNewStoreLimiter(clk3, time.UTC, policy, st2)
	lim3.Reset(assistantwire.SpendingCapWindowDaily)
	if err := lim3.HydrateWindows(ctx); err != nil {
		tb.Fatalf("witnessB2 HydrateWindows: %v", err)
	}
	snap = lim3.Snapshot()
	if snap.Daily.Calls != 0 || snap.Daily.EstimatedCostUSD != 0 ||
		snap.Monthly.Calls != 20 || !rapidApproxEqual(snap.Monthly.EstimatedCostUSD, 20.0) {
		tb.Fatalf("witnessB2 reset before hydrate mismatch: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	if err := lim3.Flush(ctx); err != nil {
		tb.Fatalf("witnessB2 Flush: %v", err)
	}
	clk4 := &fakeClock{now: now}
	lim4 := rapidNewStoreLimiter(clk4, time.UTC, policy, st2)
	if err := lim4.HydrateWindows(ctx); err != nil {
		tb.Fatalf("witnessB2 restart HydrateWindows: %v", err)
	}
	snap = lim4.Snapshot()
	if snap.Daily.Calls != 0 || snap.Daily.EstimatedCostUSD != 0 || snap.Monthly.Calls != 20 {
		tb.Fatalf("witnessB2 restart resurrected pre-reset daily spend: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	hits["reset_before_hydrate_no_resurrection"]++

	// Witness B3: Reset all before hydration zeroes both windows in memory, store and restart.
	st3 := rapidSeededStore(now, time.UTC, seedDaily, seedMonthly)
	clk5 := &fakeClock{now: now}
	lim5 := rapidNewStoreLimiter(clk5, time.UTC, policy, st3)
	lim5.Reset(assistantwire.SpendingCapWindowAll)
	if err := lim5.HydrateWindows(ctx); err != nil {
		tb.Fatalf("witnessB3 HydrateWindows: %v", err)
	}
	snap = lim5.Snapshot()
	if snap.Daily.Calls != 0 || snap.Monthly.Calls != 0 || snap.Daily.EstimatedCostUSD != 0 || snap.Monthly.EstimatedCostUSD != 0 {
		tb.Fatalf("witnessB3 reset all before hydrate mismatch: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	clk6 := &fakeClock{now: now}
	lim6 := rapidNewStoreLimiter(clk6, time.UTC, policy, st3)
	if err := lim6.HydrateWindows(ctx); err != nil {
		tb.Fatalf("witnessB3 restart HydrateWindows: %v", err)
	}
	snap = lim6.Snapshot()
	if snap.Daily.Calls != 0 || snap.Monthly.Calls != 0 || snap.Daily.EstimatedCostUSD != 0 || snap.Monthly.EstimatedCostUSD != 0 {
		tb.Fatalf("witnessB3 restart resurrected reset windows: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	hits["reset_all_before_hydrate_no_resurrection"]++

	// Witness B4: reset while a hydrate load is in flight cannot merge the stale store row.
	st4 := rapidSeededStore(now, time.UTC, seedDaily, seedMonthly)
	clk7 := &fakeClock{now: now}
	lim7 := spendcap.New(
		spendcap.WithClock(clk7.Now),
		spendcap.WithLocation(func() *time.Location { return time.UTC }),
		spendcap.WithPricer(rapidTestPricer),
		spendcap.WithPolicy(policy),
		spendcap.WithSafetyDailyCap(assistantwire.BudgetModeOff, 0),
	)
	lim7.RecordModelCall(ctx, rapidTestModelA, "model_api", aiwire.Usage{InputTokens: 100_000}, false)
	inLoad := make(chan struct{})
	releaseLoad := make(chan struct{})
	st4.mu.Lock()
	st4.onLoad = func(window string, _ time.Time) {
		if window == assistantwire.SpendingCapWindowDaily {
			close(inLoad)
			<-releaseLoad
		}
	}
	st4.mu.Unlock()
	rapidStoreClock(st4, clk7)
	lim7.Configure(spendcap.WithWindowStore(st4), spendcap.WithPersistInterval(rapidPersistGap))
	hydDone := make(chan error, 1)
	go func() { hydDone <- lim7.HydrateWindows(ctx) }()
	<-inLoad
	resetDone := make(chan struct{})
	go func() {
		lim7.Reset(assistantwire.SpendingCapWindowDaily)
		close(resetDone)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for lim7.Snapshot().Daily.Calls != 0 {
		if time.Now().After(deadline) {
			close(releaseLoad)
			tb.Fatal("witnessB4 timed out waiting for Reset to clear daily while hydrate is blocked")
		}
		runtime.Gosched()
	}
	close(releaseLoad)
	if err := <-hydDone; err != nil {
		tb.Fatalf("witnessB4 HydrateWindows: %v", err)
	}
	<-resetDone
	if err := lim7.Flush(ctx); err != nil {
		tb.Fatalf("witnessB4 Flush: %v", err)
	}
	snap = lim7.Snapshot()
	if snap.Daily.Calls != 0 || snap.Daily.EstimatedCostUSD != 0 ||
		snap.Monthly.Calls != 21 || !rapidApproxEqual(snap.Monthly.EstimatedCostUSD, 20.0+rapidModelCost(rapidTestModelPrice(), 100_000, 0, 0, 0, 0)) {
		tb.Fatalf("witnessB4 stale hydrate revived daily or lost monthly: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	rowD, ok = st4.row(assistantwire.SpendingCapWindowDaily, dStart)
	if !ok || rowD.Calls != 0 || rowD.EstimatedCostUSD != 0 {
		tb.Fatalf("witnessB4 persisted daily after concurrent reset: ok=%v row=%+v", ok, rowD)
	}
	hits["stale_hydrate_skipped_by_reset"]++

	// Witness B5: a flush holding a pre-reset snapshot cannot win over a newer reset flush.
	st5 := &rapidWindowStore{rows: map[string]assistantwire.SpendingCapWindowUsage{}, updated: map[string]time.Time{}}
	clk8 := &fakeClock{now: now}
	lim8 := rapidNewStoreLimiter(clk8, time.UTC, policy, st5)
	if err := lim8.HydrateWindows(ctx); err != nil {
		tb.Fatalf("witnessB5 HydrateWindows: %v", err)
	}
	lim8.RecordModelCall(ctx, rapidTestModelA, "model_api", aiwire.Usage{InputTokens: 100_000}, false)
	lim8.RecordModelCall(ctx, rapidTestModelA, "model_api", aiwire.Usage{InputTokens: 100_000}, false)
	inUpsert := make(chan struct{})
	releaseUpsert := make(chan struct{})
	var blockedOnce atomic.Bool
	st5.mu.Lock()
	st5.onUpsert = func(u assistantwire.SpendingCapWindowUsage) {
		if u.Window == assistantwire.SpendingCapWindowDaily && blockedOnce.CompareAndSwap(false, true) {
			close(inUpsert)
			<-releaseUpsert
		}
	}
	st5.mu.Unlock()
	flushDone := make(chan error, 1)
	go func() { flushDone <- lim8.Flush(ctx) }()
	<-inUpsert
	resetDone5 := make(chan struct{})
	go func() {
		lim8.Reset(assistantwire.SpendingCapWindowDaily)
		close(resetDone5)
	}()
	deadline = time.Now().Add(10 * time.Second)
	for lim8.Snapshot().Daily.Calls != 0 {
		if time.Now().After(deadline) {
			close(releaseUpsert)
			tb.Fatal("witnessB5 timed out waiting for Reset to clear daily during blocked flush")
		}
		runtime.Gosched()
	}
	close(releaseUpsert)
	if err := <-flushDone; err != nil {
		tb.Fatalf("witnessB5 Flush: %v", err)
	}
	<-resetDone5
	if err := lim8.Flush(ctx); err != nil {
		tb.Fatalf("witnessB5 final Flush: %v", err)
	}
	snap = lim8.Snapshot()
	if snap.Daily.Calls != 0 || snap.Daily.EstimatedCostUSD != 0 ||
		snap.Monthly.Calls != 2 || !rapidApproxEqual(snap.Monthly.EstimatedCostUSD, 2*rapidModelCost(rapidTestModelPrice(), 100_000, 0, 0, 0, 0)) {
		tb.Fatalf("witnessB5 stale flush won over reset: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	rowD, ok = st5.row(assistantwire.SpendingCapWindowDaily, dStart)
	if !ok || rowD.Calls != 0 || rowD.EstimatedCostUSD != 0 {
		tb.Fatalf("witnessB5 persisted daily row after stale flush: ok=%v row=%+v", ok, rowD)
	}
	hits["stale_flush_overwritten_by_reset"]++

	// Witness B6: failed pre-upsert hydration aborts Flush without wiping the store, then recovers additively.
	st6 := rapidSeededStore(now, time.UTC, seedDaily, seedMonthly)
	clk9 := &fakeClock{now: now}
	lim9 := spendcap.New(
		spendcap.WithClock(clk9.Now),
		spendcap.WithLocation(func() *time.Location { return time.UTC }),
		spendcap.WithPricer(rapidTestPricer),
		spendcap.WithPolicy(policy),
		spendcap.WithSafetyDailyCap(assistantwire.BudgetModeOff, 0),
	)
	lim9.RecordModelCall(ctx, rapidTestModelA, "model_api", aiwire.Usage{InputTokens: 100_000}, false)
	st6.setErrors(errors.New("load failed"), nil)
	rapidStoreClock(st6, clk9)
	lim9.Configure(spendcap.WithWindowStore(st6), spendcap.WithPersistInterval(rapidPersistGap))
	if err := lim9.Flush(ctx); err == nil {
		tb.Fatal("witnessB6 Flush should fail when pre-upsert hydration fails")
	}
	if got := st6.upsertCountLocked(); got != 0 {
		tb.Fatalf("witnessB6 failed hydrate Flush wrote %d rows", got)
	}
	st6.setErrors(nil, nil)
	if err := lim9.Flush(ctx); err != nil {
		tb.Fatalf("witnessB6 Flush after recovery: %v", err)
	}
	snap = lim9.Snapshot()
	if snap.Daily.Calls != 6 || !rapidApproxEqual(snap.Daily.EstimatedCostUSD, 5.0+rapidModelCost(rapidTestModelPrice(), 100_000, 0, 0, 0, 0)) ||
		snap.Monthly.Calls != 21 || !rapidApproxEqual(snap.Monthly.EstimatedCostUSD, 20.0+rapidModelCost(rapidTestModelPrice(), 100_000, 0, 0, 0, 0)) {
		tb.Fatalf("witnessB6 additive recovery mismatch: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	rowD, ok = st6.row(assistantwire.SpendingCapWindowDaily, dStart)
	if !ok || rowD.Calls != 6 {
		tb.Fatalf("witnessB6 persisted daily after recovery: ok=%v row=%+v", ok, rowD)
	}
	hits["unhydrated_flush_failure_no_wipe"]++
}

func TestRapidLimiterResetRestartNonResurrection(t *testing.T) {
	t.Parallel()
	hits := map[string]int{}
	rapidRunPersistenceWitnesses(t, hits)
	rapidRequireHits(t, hits, []string{
		"hydrate", "hydrate_after_reset", "flush", "flush_wrote", "flush_noop", "restart",
		"reset_daily", "reset_monthly", "reset_all",
		"record_model_call", "agent_run_admitted", "agent_run_blocked",
		"agent_usage_nonzero", "agent_usage_zero",
		"check_allowed", "check_blocked",
		"policy_enabled", "policy_action_stop", "policy_action_ask_owner", "policy_action_warn_only",
		"notice_daily", "notice_monthly",
		"advance_clock", "rollover_daily", "rollover_monthly", "observe",
		"reset_non_resurrection", "reset_before_hydrate_no_resurrection",
		"reset_all_before_hydrate_no_resurrection", "stale_hydrate_skipped_by_reset",
		"stale_flush_overwritten_by_reset", "unhydrated_flush_failure_no_wipe",
	})
	zones := rapidZoneChoices(t)
	rapid.Check(t, func(t *rapid.T) {
		zone := zones[rapid.IntRange(0, len(zones)-1).Draw(t, "zone")]
		anchor := zone.anchors[rapid.IntRange(0, len(zone.anchors)-1).Draw(t, "anchor")]
		h := newRapidHarness(rapidHarnessConfig{
			now:        anchor,
			loc:        zone.loc,
			policy:     rapidMustPolicy(rapidDrawPolicy(t)),
			safetyMode: assistantwire.BudgetModeOff,
			store:      &rapidWindowStore{},
			hydrate:    true,
		})
		sm := &rapidPersistenceSM{h: h}
		t.Repeat(rapid.StateMachineActions(sm))
		rapidCheckUpsertMonotonicity(t, "persistence final", h.store)
	})
}

type rapidFlushNoticeSM struct {
	h *rapidLimiterHarness
}

func (s *rapidFlushNoticeSM) Check(t *rapid.T) {
	s.h.verify(t, "flush notice check")
	rapidCheckUpsertMonotonicity(t, "flush notice check", s.h.store)
}

func (s *rapidFlushNoticeSM) RecordModel(t *rapid.T) {
	s.h.recordModelCall(t, rapidDrawSource(t), rapidDrawRoute(t), rapidDrawModel(t), rapidDrawUsage(t))
}

func (s *rapidFlushNoticeSM) AgentUsage(t *rapid.T) {
	input, output, cacheRead, cacheWrite, cacheWrite1h := rapidDrawAgentUsage(t)
	s.h.recordAgentUsage(t, "machine-1", rapidDrawModel(t),
		rapid.SampledFrom([]string{"", "claude", "codex"}).Draw(t, "agent"), input, output, cacheRead, cacheWrite, cacheWrite1h)
}

func (s *rapidFlushNoticeSM) AgentRun(t *rapid.T) {
	s.h.admitAgentRun(t, rapidDrawPriority(t), rapidDrawSource(t), "machine-1",
		rapid.SampledFrom([]string{"", "agent_turn", "purpose:agent"}).Draw(t, "agent_source"))
}

func (s *rapidFlushNoticeSM) CheckCall(t *rapid.T) {
	s.h.checkCall(t, rapidDrawPriority(t), rapidDrawSource(t), rapidDrawRoute(t), rapidDrawModel(t))
}

func (s *rapidFlushNoticeSM) SetPolicy(t *rapid.T) {
	s.h.setPolicy(t, rapidDrawPolicy(t))
}

func (s *rapidFlushNoticeSM) ResetWindow(t *rapid.T) {
	window := rapid.SampledFrom([]string{
		assistantwire.SpendingCapWindowDaily,
		assistantwire.SpendingCapWindowMonthly,
		assistantwire.SpendingCapWindowAll,
		"",
	}).Draw(t, "window")
	s.h.reset(t, window)
}

func (s *rapidFlushNoticeSM) Flush(t *rapid.T) {
	s.h.flush(t)
}

func (s *rapidFlushNoticeSM) AdvanceClock(t *rapid.T) {
	seconds := rapid.SampledFrom([]int{1, 60, 3600, 12 * 3600, 24 * 3600, 25 * 3600, 31 * 24 * 3600}).Draw(t, "seconds")
	s.h.advance(t, time.Duration(seconds)*time.Second)
}

func (s *rapidFlushNoticeSM) Observe(t *rapid.T) {
	s.h.observe(t)
}

func rapidRunFlushNoticeWitnesses(tb rapid.TB, hits map[string]int) {
	tb.Helper()
	stop := assistantwire.SpendingCapActionStop
	warnOnly := assistantwire.SpendingCapActionWarnOnly
	normal := assistantwire.SpendingCapPriorityNormal
	now := time.Date(2026, 7, 2, 9, 0, 0, 0, time.UTC)

	// Witness A: repeated flushes are idempotent, persisted counters are monotone, notices dedup.
	h := newRapidHarness(rapidHarnessConfig{
		now: now, loc: time.UTC,
		policy: rapidPolicy(true, stop, false,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(4)},
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(6)}),
		safetyMode: assistantwire.BudgetModeOff,
		store:      &rapidWindowStore{},
		hydrate:    true,
		hits:       hits,
	})
	h.flush(tb)
	if got := h.upsertCount(); got != 0 {
		tb.Fatalf("witnessA: clean flush wrote %d rows", got)
	}
	if h.admitAgentRun(tb, normal, "", "machine-1", "agent_turn") {
		tb.Fatal("witnessA: agent run below cap should be admitted")
	}
	h.recordModelCall(tb, "purpose:triage", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 10})
	h.recordModelCall(tb, "purpose:triage", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 20})
	h.flush(tb)
	beforeIdle := h.upsertCount()
	h.flush(tb)
	if got := h.upsertCount(); got != beforeIdle {
		tb.Fatalf("witnessA: repeated flush while clean wrote %d rows", got-beforeIdle)
	}
	if got := len(h.noticeList()); got != 0 {
		tb.Fatalf("witnessA: notices below cap = %+v", h.noticeList())
	}
	h.setPolicy(tb, rapidPolicy(true, stop, false,
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(2)},
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(3)}))
	if got := len(h.noticeList()); got != 0 {
		tb.Fatalf("witnessA: SetPolicy emitted notices before admission: %+v", h.noticeList())
	}
	if !h.checkCall(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witnessA: check should be blocked after lowering daily cap below spend")
	}
	notices := h.noticeList()
	if len(notices) != 2 || notices[0].Window != assistantwire.SpendingCapWindowDaily || notices[0].UsedCalls != 3 ||
		notices[1].Window != assistantwire.SpendingCapWindowMonthly || notices[1].UsedCalls != 3 {
		tb.Fatalf("witnessA: admission-time breach notices = %+v", notices)
	}
	h.recordModelCall(tb, "purpose:triage", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 30})
	if got := len(h.noticeList()); got != 2 {
		tb.Fatalf("witnessA: notice duplicated after both windows notified: %+v", h.noticeList())
	}
	for i := 0; i < 3; i++ {
		h.recordModelCall(tb, "purpose:triage", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 1})
	}
	if !h.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
		tb.Fatal("witnessA: check should be blocked after cap")
	}
	if !h.admitAgentRun(tb, normal, "", "machine-1", "agent_turn") {
		tb.Fatal("witnessA: agent run should be blocked after cap")
	}
	if got := len(h.noticeList()); got != 2 {
		tb.Fatalf("witnessA: blocked attempts duplicated notices: %+v", h.noticeList())
	}
	// Policy changes must not re-notify the same window tier.
	h.setPolicy(tb, rapidPolicy(true, warnOnly, false,
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(2)},
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(3)}))
	h.setPolicy(tb, rapidPolicy(true, stop, false,
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(100)},
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(100)}))
	h.setPolicy(tb, rapidPolicy(true, stop, false,
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(2)},
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(3)}))
	if got := len(h.noticeList()); got != 2 {
		tb.Fatalf("witnessA: policy switches duplicated notices: %+v", h.noticeList())
	}
	h.observe(tb)
	h.flush(tb)
	// Reset re-arms the daily tier for a new epoch; monthly stays notified.
	h.reset(tb, assistantwire.SpendingCapWindowDaily)
	h.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 1})
	h.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 1})
	notices = h.noticeList()
	var dailyNotices, monthlyNotices int
	for _, n := range notices {
		switch n.Window {
		case assistantwire.SpendingCapWindowDaily:
			dailyNotices++
		case assistantwire.SpendingCapWindowMonthly:
			monthlyNotices++
		}
	}
	if dailyNotices != 2 || monthlyNotices != 1 {
		tb.Fatalf("witnessA: after daily reset notices daily=%d monthly=%d, want 2/1: %+v", dailyNotices, monthlyNotices, notices)
	}
	// Day rollover re-arms daily for the new period.
	h.advance(tb, 24*time.Hour)
	h.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 1})
	h.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 1})
	notices = h.noticeList()
	if len(notices) != 4 || !notices[3].PeriodStart.After(notices[2].PeriodStart) {
		tb.Fatalf("witnessA: new day notice missing or duplicated: %+v", notices)
	}
	h.flush(tb)
	rapidCheckUpsertMonotonicity(tb, "witnessA", h.store)

	// Witness B: a breach noticed at admission fires once with the pre-existing used counts.
	hAdmit := newRapidHarness(rapidHarnessConfig{
		now:        now,
		loc:        time.UTC,
		policy:     rapidPolicy(false, "", false, assistantwire.SpendingCapWindowConfig{}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	hAdmit.recordModelCall(tb, "purpose:triage", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 5})
	hAdmit.recordModelCall(tb, "purpose:triage", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 5})
	if got := len(hAdmit.noticeList()); got != 0 {
		tb.Fatalf("witnessB: disabled policy emitted %d notices", got)
	}
	hAdmit.setPolicy(tb, rapidPolicy(true, stop, false,
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}, assistantwire.SpendingCapWindowConfig{}))
	if got := len(hAdmit.noticeList()); got != 0 {
		tb.Fatalf("witnessB: SetPolicy emitted %d notices, want 0 before admission", got)
	}
	if !hAdmit.checkCall(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witnessB: check should be blocked after enforcing lower cap")
	}
	notices = hAdmit.noticeList()
	if len(notices) != 1 || notices[0].UsedCalls != 2 || notices[0].LimitCalls != 1 || notices[0].Source != "purpose:triage" {
		tb.Fatalf("witnessB: admission-time notice mismatch: %+v", notices)
	}
	if !hAdmit.checkCall(tb, normal, "purpose:triage", "model_api", rapidTestModelA) {
		tb.Fatal("witnessB: second check should stay blocked")
	}
	if got := len(hAdmit.noticeList()); got != 1 {
		tb.Fatalf("witnessB: second blocked check duplicated notice: %+v", hAdmit.noticeList())
	}

	// Witness C: warn_only fires at most once per window tier.
	hWarn := newRapidHarness(rapidHarnessConfig{
		now: now, loc: time.UTC,
		policy: rapidPolicy(true, warnOnly, false,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}, assistantwire.SpendingCapWindowConfig{}),
		safetyMode: assistantwire.BudgetModeOff,
		hits:       hits,
	})
	for i := 0; i < 4; i++ {
		hWarn.recordModelCall(tb, "", "model_api", rapidTestModelA, aiwire.Usage{InputTokens: 1})
		if hWarn.checkCall(tb, normal, "", "model_api", rapidTestModelA) {
			tb.Fatalf("witnessC: warn_only check %d blocked", i)
		}
	}
	if got := len(hWarn.noticeList()); got != 1 {
		tb.Fatalf("witnessC: warn_only notices = %d, want 1", got)
	}

	// Witness D: concurrent updates during a blocked flush stay monotone and the final flush is idempotent.
	ctx := context.Background()
	st := &rapidWindowStore{rows: map[string]assistantwire.SpendingCapWindowUsage{}, updated: map[string]time.Time{}}
	clk := &fakeClock{now: now}
	lim := rapidNewStoreLimiter(clk, time.UTC, rapidPolicy(true, stop, false,
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(10)}, assistantwire.SpendingCapWindowConfig{}), st)
	if err := lim.HydrateWindows(ctx); err != nil {
		tb.Fatalf("witnessD HydrateWindows: %v", err)
	}
	lim.RecordModelCall(ctx, rapidTestModelA, "model_api", aiwire.Usage{InputTokens: 100_000}, false)
	lim.RecordModelCall(ctx, rapidTestModelA, "model_api", aiwire.Usage{InputTokens: 100_000}, false)
	inUpsert := make(chan struct{})
	releaseUpsert := make(chan struct{})
	var blockedOnce atomic.Bool
	st.mu.Lock()
	st.onUpsert = func(u assistantwire.SpendingCapWindowUsage) {
		if u.Window == assistantwire.SpendingCapWindowDaily && blockedOnce.CompareAndSwap(false, true) {
			close(inUpsert)
			<-releaseUpsert
		}
	}
	st.mu.Unlock()
	flushDone := make(chan error, 1)
	go func() { flushDone <- lim.Flush(ctx) }()
	<-inUpsert
	recordDone := make(chan struct{})
	go func() {
		lim.RecordModelCall(ctx, rapidTestModelA, "model_api", aiwire.Usage{InputTokens: 100_000}, false)
		close(recordDone)
	}()
	select {
	case <-recordDone:
	case <-time.After(10 * time.Second):
		close(releaseUpsert)
		tb.Fatal("witnessD: concurrent record blocked on a flush in progress")
	}
	close(releaseUpsert)
	if err := <-flushDone; err != nil {
		tb.Fatalf("witnessD Flush: %v", err)
	}
	if err := lim.Flush(ctx); err != nil {
		tb.Fatalf("witnessD final Flush: %v", err)
	}
	beforeIdle = st.upsertCountLocked()
	if err := lim.Flush(ctx); err != nil {
		tb.Fatalf("witnessD idle Flush: %v", err)
	}
	if got := st.upsertCountLocked(); got != beforeIdle {
		tb.Fatalf("witnessD idle Flush wrote %d rows", got-beforeIdle)
	}
	snap := lim.Snapshot()
	if snap.Daily.Calls != 3 || snap.Monthly.Calls != 3 {
		tb.Fatalf("witnessD concurrent record lost: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	dStart, _ := rapidDailyBounds(now, time.UTC)
	rowD, ok := st.row(assistantwire.SpendingCapWindowDaily, dStart)
	if !ok || rowD.Calls != 3 || !rapidApproxEqual(rowD.EstimatedCostUSD, snap.Daily.EstimatedCostUSD) {
		tb.Fatalf("witnessD persisted daily row mismatch: ok=%v row=%+v snap=%+v", ok, rowD, snap.Daily)
	}
	rapidCheckUpsertMonotonicity(tb, "witnessD", st)
	rapidCheckStoreRows(tb, "witnessD", st)
}

func TestRapidLimiterFlushMonotonicityAndNoticeDedup(t *testing.T) {
	t.Parallel()
	hits := map[string]int{}
	rapidRunFlushNoticeWitnesses(t, hits)
	rapidRequireHits(t, hits, []string{
		"flush", "flush_wrote", "flush_noop", "record_model_call",
		"notice_daily", "notice_monthly", "reset_daily", "hydrate_after_reset",
		"advance_clock", "rollover_daily", "policy_action_stop", "policy_action_warn_only",
		"check_allowed", "check_blocked", "agent_run_admitted", "agent_run_blocked", "observe",
	})
	zones := rapidZoneChoices(t)
	rapid.Check(t, func(t *rapid.T) {
		zone := zones[rapid.IntRange(0, len(zones)-1).Draw(t, "zone")]
		anchor := zone.anchors[rapid.IntRange(0, len(zone.anchors)-1).Draw(t, "anchor")]
		h := newRapidHarness(rapidHarnessConfig{
			now:        anchor,
			loc:        zone.loc,
			policy:     rapidMustPolicy(rapidDrawPolicy(t)),
			safetyMode: assistantwire.BudgetModeOff,
			store:      &rapidWindowStore{},
			hydrate:    true,
		})
		sm := &rapidFlushNoticeSM{h: h}
		t.Repeat(rapid.StateMachineActions(sm))
		rapidCheckUpsertMonotonicity(t, "flush notice final", h.store)
	})
}

type rapidConcurrentAdmissionParams struct {
	capCalls     int64
	monthlySlack int64
	workers      int
	attempts     int
	action       string
	exemptP0     bool
}

func rapidRunConcurrentAdmissionCheck(tb rapid.TB, p rapidConcurrentAdmissionParams) {
	tb.Helper()
	if p.capCalls <= 0 || p.workers <= 0 || p.attempts <= 0 {
		tb.Fatalf("invalid concurrent admission params: %+v", p)
	}
	clk := &fakeClock{now: time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)}
	var noticeMu sync.Mutex
	noticesByWindow := map[string]int{}
	lim := spendcap.New(
		spendcap.WithClock(clk.Now),
		spendcap.WithNotify(func(_ context.Context, n assistantwire.SpendingCapNotice) {
			noticeMu.Lock()
			noticesByWindow[n.Window]++
			noticeMu.Unlock()
		}),
		spendcap.WithPolicy(rapidPolicy(true, p.action, p.exemptP0,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(p.capCalls)},
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(p.capCalls + p.monthlySlack)})),
	)
	var completed atomic.Int64
	var live atomic.Int64
	var ranModel atomic.Int64
	var admittedAgent atomic.Int64
	var errMu sync.Mutex
	var errs []string
	report := func(format string, args ...any) {
		errMu.Lock()
		errs = append(errs, fmt.Sprintf(format, args...))
		errMu.Unlock()
	}
	ctx := context.Background()
	ctxP0 := spendcap.WithPriority(ctx, assistantwire.SpendingCapPriorityP0)
	var wg sync.WaitGroup
	for g := 0; g < p.workers; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < p.attempts; i++ {
				switch (id + i) % 3 {
				case 0, 1:
					beginCtx := ctx
					if !p.exemptP0 && (id+i)%2 == 0 {
						beginCtx = ctxP0
					}
					finish, err := lim.BeginModelCall(beginCtx, rapidTestModelA, "model_api")
					if err != nil {
						if !spendcap.IsExceeded(err) {
							report("worker %d attempt %d: unexpected BeginModelCall error: %v", id, i, err)
						}
						continue
					}
					live.Add(1)
					if (id+i)%2 == 0 {
						finish(rapidTestModelA, aiwire.Usage{InputTokens: 5, OutputTokens: 3}, true, false)
						ranModel.Add(1)
						completed.Add(1)
					} else {
						finish("", aiwire.Usage{}, false, false)
					}
					live.Add(-1)
				default:
					if err := lim.AdmitAgentRun(ctx, "machine-1", "agent_turn"); err != nil {
						if !spendcap.IsExceeded(err) {
							report("worker %d attempt %d: unexpected AdmitAgentRun error: %v", id, i, err)
						}
						continue
					}
					admittedAgent.Add(1)
					completed.Add(1)
					lim.RecordAgentUsage(ctx, "machine-1", rapidTestModelA, "claude", 7, 3, 0, 0, 0)
				}
				if i%2 == 0 {
					_ = lim.Snapshot()
				}
			}
		}(g)
	}
	wg.Wait()
	errMu.Lock()
	joined := strings.Join(errs, "; ")
	errMu.Unlock()
	if joined != "" {
		tb.Fatalf("concurrent admission errors: %s", joined)
	}
	if got := live.Load(); got != 0 {
		tb.Fatalf("test-side live handle tracking ended at %d", got)
	}
	snap := lim.Snapshot()
	if snap.Daily.Calls != completed.Load() || snap.Monthly.Calls != completed.Load() {
		tb.Fatalf("snapshot calls diverge from completed count: daily=%d monthly=%d completed=%d",
			snap.Daily.Calls, snap.Monthly.Calls, completed.Load())
	}
	if snap.Daily.Calls > p.capCalls {
		tb.Fatalf("concurrent admission overshot daily cap: calls=%d cap=%d", snap.Daily.Calls, p.capCalls)
	}
	// Top-up sequentially to the exact cap. Any leaked positive in-flight reservation blocks
	// early; any negative in-flight accounting admits more than the cap.
	for {
		finish, err := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
		if err != nil {
			if !spendcap.IsExceeded(err) {
				tb.Fatalf("top-up BeginModelCall unexpected error: %v", err)
			}
			break
		}
		finish(rapidTestModelA, aiwire.Usage{InputTokens: 5, OutputTokens: 3}, true, false)
		completed.Add(1)
		ranModel.Add(1)
		if completed.Load() > p.capCalls {
			tb.Fatalf("top-up admitted past cap: completed=%d cap=%d (negative in-flight leak)", completed.Load(), p.capCalls)
		}
	}
	if completed.Load() != p.capCalls {
		tb.Fatalf("top-up stopped at completed=%d cap=%d (in-flight leak: %d slots never returned)",
			completed.Load(), p.capCalls, p.capCalls-completed.Load())
	}
	if err := lim.CheckModelCall(ctx, rapidTestModelA, "model_api"); !spendcap.IsExceeded(err) {
		tb.Fatalf("CheckModelCall at cap = %v, want ExceededError", err)
	}
	snap = lim.Snapshot()
	if snap.Daily.Calls != p.capCalls || snap.Monthly.Calls != p.capCalls ||
		snap.Daily.ModelCalls != ranModel.Load() || snap.Daily.AgentRuns != admittedAgent.Load() ||
		snap.Monthly.ModelCalls != ranModel.Load() || snap.Monthly.AgentRuns != admittedAgent.Load() {
		tb.Fatalf("final snapshot counters mismatch: daily=%+v monthly=%+v ranModel=%d agentRuns=%d",
			snap.Daily, snap.Monthly, ranModel.Load(), admittedAgent.Load())
	}
	expectedTokens := ranModel.Load()*8 + admittedAgent.Load()*10
	if snap.Daily.TotalTokens != expectedTokens || snap.Monthly.TotalTokens != expectedTokens ||
		snap.Daily.TotalTokens != snap.Daily.InputTokens+snap.Daily.OutputTokens {
		tb.Fatalf("token accounting mismatch: daily=%+v monthly=%+v wantTokens=%d", snap.Daily, snap.Monthly, expectedTokens)
	}
	wantDailyNotices := 1
	wantMonthlyNotices := 0
	if p.monthlySlack == 0 {
		wantMonthlyNotices = 1
	}
	noticeMu.Lock()
	gotDaily := noticesByWindow[assistantwire.SpendingCapWindowDaily]
	gotMonthly := noticesByWindow[assistantwire.SpendingCapWindowMonthly]
	noticeMu.Unlock()
	if gotDaily != wantDailyNotices || gotMonthly != wantMonthlyNotices {
		tb.Fatalf("concurrent notices daily=%d monthly=%d, want %d/%d",
			gotDaily, gotMonthly, wantDailyNotices, wantMonthlyNotices)
	}
	if !snap.Daily.Breached || !snap.Daily.OwnerNotified ||
		snap.Monthly.Breached != (p.monthlySlack == 0) ||
		snap.Monthly.OwnerNotified != (p.monthlySlack == 0) {
		tb.Fatalf("final breach state mismatch: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	if p.exemptP0 {
		// Exercise the drawn ExemptP0 policy: a P0 caller bypasses the reached cap while staying accounted.
		finishP0, err := lim.BeginModelCall(ctxP0, rapidTestModelA, "model_api")
		if err != nil {
			tb.Fatalf("ExemptP0 policy: P0 BeginModelCall at cap = %v, want admitted", err)
		}
		finishP0(rapidTestModelA, aiwire.Usage{InputTokens: 5, OutputTokens: 3}, true, false)
		snapP0 := lim.Snapshot()
		if snapP0.Daily.Calls != p.capCalls+1 {
			tb.Fatalf("ExemptP0 policy: P0 call not accounted: daily calls=%d, want %d", snapP0.Daily.Calls, p.capCalls+1)
		}
		if err := lim.CheckModelCall(ctx, rapidTestModelA, "model_api"); !spendcap.IsExceeded(err) {
			tb.Fatalf("ExemptP0 policy: normal CheckModelCall after P0 = %v, want ExceededError", err)
		}
	}
}

func TestRapidLimiterConcurrentAdmissionRace(t *testing.T) {
	t.Parallel()
	rapidRunConcurrentAdmissionCheck(t, rapidConcurrentAdmissionParams{
		capCalls: 5, monthlySlack: 1, workers: 4, attempts: 8,
		action: assistantwire.SpendingCapActionStop,
	})
	rapidRunConcurrentAdmissionCheck(t, rapidConcurrentAdmissionParams{
		capCalls: 3, monthlySlack: 0, workers: 3, attempts: 6,
		action: assistantwire.SpendingCapActionAskOwner,
	})
	rapidRunConcurrentAdmissionCheck(t, rapidConcurrentAdmissionParams{
		capCalls: 4, monthlySlack: 1, workers: 3, attempts: 6,
		action: assistantwire.SpendingCapActionStop, exemptP0: true,
	})
	rapid.Check(t, func(t *rapid.T) {
		p := rapidConcurrentAdmissionParams{
			capCalls:     int64(rapid.IntRange(1, 8).Draw(t, "cap_calls")),
			monthlySlack: int64(rapid.IntRange(0, 3).Draw(t, "monthly_slack")),
			workers:      rapid.IntRange(2, 5).Draw(t, "workers"),
			attempts:     rapid.IntRange(2, 5).Draw(t, "attempts"),
			action: rapid.SampledFrom([]string{
				assistantwire.SpendingCapActionStop, assistantwire.SpendingCapActionAskOwner,
			}).Draw(t, "action"),
			exemptP0: rapid.Bool().Draw(t, "exempt_p0"),
		}
		rapidRunConcurrentAdmissionCheck(t, p)
	})
}

type rapidConcurrentChaosParams struct {
	workers       int
	ops           int
	resets        int
	flushes       int
	advanceSteps  []time.Duration
	dailyCalls    int64
	dailyTokens   int64
	monthlyTokens int64
	action        string
	safetyMode    assistantwire.BudgetMode
	safetyUSD     float64
}

type rapidChaosOutcome struct {
	initialDaily   time.Time
	finalDaily     time.Time
	initialMonthly time.Time
	finalMonthly   time.Time
	noticeTotal    int
}

func rapidRunConcurrentChaosCheck(tb rapid.TB, zone rapidZoneChoice, anchor time.Time, p rapidConcurrentChaosParams) rapidChaosOutcome {
	tb.Helper()
	if p.workers <= 0 || p.ops <= 0 || p.dailyCalls <= 0 || p.dailyTokens <= 0 || p.monthlyTokens <= 0 {
		tb.Fatalf("invalid chaos params: %+v", p)
	}
	st := &rapidWindowStore{rows: map[string]assistantwire.SpendingCapWindowUsage{}, updated: map[string]time.Time{}}
	clk := &fakeClock{now: anchor}
	rapidStoreClock(st, clk)
	var noticesMu sync.Mutex
	var notices []assistantwire.SpendingCapNotice
	policy := rapidPolicy(true, p.action, false,
		assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(p.dailyCalls), MaxTokens: rapidInt64(p.dailyTokens)},
		assistantwire.SpendingCapWindowConfig{MaxTokens: rapidInt64(p.monthlyTokens)})
	opts := []spendcap.Option{
		spendcap.WithClock(clk.Now),
		spendcap.WithLocation(func() *time.Location { return zone.loc }),
		spendcap.WithPricer(rapidTestPricer),
		spendcap.WithPolicy(policy),
		spendcap.WithSafetyDailyCap(p.safetyMode, p.safetyUSD),
		spendcap.WithNotify(func(_ context.Context, n assistantwire.SpendingCapNotice) {
			noticesMu.Lock()
			notices = append(notices, n)
			noticesMu.Unlock()
		}),
		spendcap.WithWindowStore(st),
		spendcap.WithPersistInterval(rapidPersistGap),
	}
	lim := spendcap.New(opts...)
	ctx := context.Background()
	if err := lim.HydrateWindows(ctx); err != nil {
		tb.Fatalf("chaos initial HydrateWindows: %v", err)
	}
	initial := lim.Snapshot()
	outcome := rapidChaosOutcome{
		initialDaily:   initial.Daily.PeriodStart,
		initialMonthly: initial.Monthly.PeriodStart,
	}
	var errMu sync.Mutex
	var errs []string
	report := func(format string, args ...any) {
		errMu.Lock()
		errs = append(errs, fmt.Sprintf(format, args...))
		errMu.Unlock()
	}
	var resetsDaily, resetsMonthly atomic.Int64
	var wg sync.WaitGroup

	for g := 0; g < p.workers; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < p.ops; i++ {
				switch (id + i) % 4 {
				case 0, 1:
					finish, err := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
					if err != nil {
						if !spendcap.IsExceeded(err) {
							report("worker %d op %d: BeginModelCall error: %v", id, i, err)
						}
					} else if (id+i)%2 == 0 {
						finish(rapidTestModelA, aiwire.Usage{InputTokens: 5, OutputTokens: 3}, true, false)
					} else {
						finish("", aiwire.Usage{}, false, false)
					}
				case 2:
					if err := lim.AdmitAgentRun(ctx, "machine-1", "agent_turn"); err != nil {
						if !spendcap.IsExceeded(err) {
							report("worker %d op %d: AdmitAgentRun error: %v", id, i, err)
						}
					} else {
						lim.RecordAgentUsage(ctx, "machine-1", rapidTestModelA, "claude", 7, 3, 0, 0, 0)
					}
				default:
					if (id+i)%2 == 0 {
						lim.RecordModelCall(ctx, rapidTestModelA, "model_api", aiwire.Usage{InputTokens: 5, OutputTokens: 3}, false)
					} else {
						lim.RecordAgentUsage(ctx, "machine-1", rapidTestModelB, "codex", 7, 3, 0, 0, 0)
					}
				}
				if i%2 == 0 {
					_ = lim.Snapshot()
				}
			}
		}(g)
	}
	if p.resets > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < p.resets; i++ {
				window := assistantwire.SpendingCapWindowDaily
				switch i % 3 {
				case 1:
					window = assistantwire.SpendingCapWindowMonthly
				case 2:
					window = assistantwire.SpendingCapWindowAll
				}
				if window == assistantwire.SpendingCapWindowDaily || window == assistantwire.SpendingCapWindowAll {
					resetsDaily.Add(1)
				}
				if window == assistantwire.SpendingCapWindowMonthly || window == assistantwire.SpendingCapWindowAll {
					resetsMonthly.Add(1)
				}
				lim.Reset(window)
				_ = lim.Snapshot()
				runtime.Gosched()
			}
		}()
	}
	if len(p.advanceSteps) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, step := range p.advanceSteps {
				clk.Advance(step)
				_ = lim.Snapshot()
				runtime.Gosched()
			}
		}()
	}
	if p.flushes > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < p.flushes; i++ {
				if err := lim.HydrateWindows(ctx); err != nil {
					report("persister hydrate: %v", err)
				}
				if err := lim.Flush(ctx); err != nil {
					// flushLocked returns this retryable sentinel when repeated clock rollovers outpace
					// its two hydration attempts; without clock churn it is a hard failure.
					if len(p.advanceSteps) == 0 || !strings.Contains(err.Error(), "window hydration did not stabilize before flush") {
						report("persister flush: %v", err)
					}
				}
				runtime.Gosched()
			}
		}()
	}
	wg.Wait()
	errMu.Lock()
	joined := strings.Join(errs, "; ")
	errMu.Unlock()
	if joined != "" {
		tb.Fatalf("chaos errors: %s", joined)
	}
	if err := lim.Flush(ctx); err != nil {
		tb.Fatalf("chaos final Flush: %v", err)
	}
	snap := lim.Snapshot()
	outcome.finalDaily = snap.Daily.PeriodStart
	outcome.finalMonthly = snap.Monthly.PeriodStart
	now := clk.Now()
	rapidCompareSnapshot(tb, "chaos snapshot", snap, lim.Snapshot())
	rapidCheckSnapshotInvariants(tb, "chaos", snap, now, zone.loc)
	if snap.UpdatedAt.IsZero() {
		tb.Fatalf("chaos snapshot updated_at zero")
	}
	// Idle flushes must be idempotent after quiescence.
	before := st.upsertCountLocked()
	if err := lim.Flush(ctx); err != nil {
		tb.Fatalf("chaos idle Flush 1: %v", err)
	}
	if err := lim.Flush(ctx); err != nil {
		tb.Fatalf("chaos idle Flush 2: %v", err)
	}
	if got := st.upsertCountLocked(); got != before {
		tb.Fatalf("chaos idle Flush wrote %d rows", got-before)
	}
	rapidCheckStoreRows(tb, "chaos", st)
	// Fresh-process restart must reproduce the final counters, breach flags and notification latches.
	fresh := spendcap.New(opts...)
	if err := fresh.HydrateWindows(ctx); err != nil {
		tb.Fatalf("chaos restart HydrateWindows: %v", err)
	}
	freshSnap := fresh.Snapshot()
	rapidComparePolicy(tb, "chaos restart policy", freshSnap.Policy, snap.Policy)
	rapidCompareWindow(tb, "chaos restart daily", freshSnap.Daily, snap.Daily)
	rapidCompareWindow(tb, "chaos restart monthly", freshSnap.Monthly, snap.Monthly)
	// Notice dedup: at most one notice per window/period/epoch, bounded by reset count.
	noticesMu.Lock()
	captured := append([]assistantwire.SpendingCapNotice(nil), notices...)
	noticesMu.Unlock()
	outcome.noticeTotal = len(captured)
	noticeCounts := map[string]int{}
	for _, n := range captured {
		if n.Window != assistantwire.SpendingCapWindowDaily && n.Window != assistantwire.SpendingCapWindowMonthly {
			tb.Fatalf("chaos notice invalid window: %+v", n)
		}
		if n.ResetsAt.IsZero() || n.PeriodStart.IsZero() || !n.ResetsAt.After(n.PeriodStart) {
			tb.Fatalf("chaos notice invalid period: %+v", n)
		}
		if n.Action != assistantwire.SpendingCapActionStop && n.Action != assistantwire.SpendingCapActionAskOwner {
			tb.Fatalf("chaos notice unexpected action: %+v", n)
		}
		if n.Summary == "" || !strings.Contains(n.Summary, "resets_at=") {
			tb.Fatalf("chaos notice malformed summary: %+v", n)
		}
		key := n.Window + "|" + n.PeriodStart.UTC().Format(time.RFC3339Nano)
		noticeCounts[key]++
		allowed := 1
		if n.Window == assistantwire.SpendingCapWindowDaily {
			allowed += int(resetsDaily.Load())
		} else {
			allowed += int(resetsMonthly.Load())
		}
		if noticeCounts[key] > allowed {
			tb.Fatalf("chaos notices for %s = %d, allowed %d (resets daily=%d monthly=%d)",
				key, noticeCounts[key], allowed, resetsDaily.Load(), resetsMonthly.Load())
		}
	}
	// In-flight accounting probe after chaos: no positive leak and no negative leak.
	rapidProbeInflightClean(tb, lim, snap)
	return outcome
}

func rapidProbeInflightClean(tb rapid.TB, lim *spendcap.Limiter, snap assistantwire.SpendingCapSnapshot) {
	tb.Helper()
	ctx := context.Background()
	stop := assistantwire.SpendingCapActionStop
	dailyCap := snap.Daily.Calls + 1
	if err := lim.SetPolicy(rapidPolicy(true, stop, false,
		assistantwire.SpendingCapWindowConfig{MaxCalls: &dailyCap}, assistantwire.SpendingCapWindowConfig{})); err != nil {
		tb.Fatalf("in-flight probe daily SetPolicy: %v", err)
	}
	finishA, err := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
	if err != nil {
		tb.Fatalf("in-flight probe daily first Begin blocked (positive leak): %v", err)
	}
	finishB, errB := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
	if errB == nil {
		finishB("", aiwire.Usage{}, false, false)
		tb.Fatal("in-flight probe daily second Begin admitted at calls+1 (negative leak)")
	}
	if !spendcap.IsExceeded(errB) {
		tb.Fatalf("in-flight probe daily second Begin unexpected error: %v", errB)
	}
	finishA("", aiwire.Usage{}, false, false)
	monthlyCap := snap.Monthly.Calls + 1
	if err := lim.SetPolicy(rapidPolicy(true, stop, false,
		assistantwire.SpendingCapWindowConfig{}, assistantwire.SpendingCapWindowConfig{MaxCalls: &monthlyCap})); err != nil {
		tb.Fatalf("in-flight probe monthly SetPolicy: %v", err)
	}
	finishC, err := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
	if err != nil {
		tb.Fatalf("in-flight probe monthly first Begin blocked (positive leak): %v", err)
	}
	finishD, errD := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
	if errD == nil {
		finishD("", aiwire.Usage{}, false, false)
		tb.Fatal("in-flight probe monthly second Begin admitted at calls+1 (negative leak)")
	}
	if !spendcap.IsExceeded(errD) {
		tb.Fatalf("in-flight probe monthly second Begin unexpected error: %v", errD)
	}
	finishC("", aiwire.Usage{}, false, false)
}

func TestRapidLimiterConcurrentResetRolloverHydrateFlush(t *testing.T) {
	t.Parallel()
	zones := rapidZoneChoices(t)
	utc := zones[0]
	// Deterministic witness: concurrent admissions, resets, a midnight/month rollover and flushes.
	outcome := rapidRunConcurrentChaosCheck(t, utc, time.Date(2026, 6, 30, 23, 55, 0, 0, time.UTC), rapidConcurrentChaosParams{
		workers: 5, ops: 6, resets: 1, flushes: 3,
		advanceSteps:  []time.Duration{10 * time.Minute},
		dailyCalls:    1,
		dailyTokens:   20,
		monthlyTokens: 50,
		action:        assistantwire.SpendingCapActionStop,
		safetyMode:    assistantwire.BudgetModeOff,
	})
	if outcome.finalDaily.Equal(outcome.initialDaily) || outcome.finalMonthly.Equal(outcome.initialMonthly) {
		t.Fatalf("deterministic chaos did not cross the month boundary: initial=%v/%v final=%v/%v",
			outcome.initialDaily, outcome.initialMonthly, outcome.finalDaily, outcome.finalMonthly)
	}
	wantDaily, _ := rapidDailyBounds(time.Date(2026, 7, 1, 0, 5, 0, 0, time.UTC), time.UTC)
	wantMonthly, _ := rapidMonthlyBounds(time.Date(2026, 7, 1, 0, 5, 0, 0, time.UTC), time.UTC)
	if !outcome.finalDaily.Equal(wantDaily) || !outcome.finalMonthly.Equal(wantMonthly) {
		t.Fatalf("deterministic chaos final periods = %v/%v, want %v/%v",
			outcome.finalDaily, outcome.finalMonthly, wantDaily, wantMonthly)
	}
	advancePool := []time.Duration{10 * time.Minute, 2 * time.Hour, 26 * time.Hour, 3 * 24 * time.Hour, 31 * 24 * time.Hour}
	rapid.Check(t, func(t *rapid.T) {
		zone := zones[rapid.IntRange(0, len(zones)-1).Draw(t, "zone")]
		anchor := zone.anchors[rapid.IntRange(0, len(zone.anchors)-1).Draw(t, "anchor")]
		var steps []time.Duration
		for i := 0; i < rapid.IntRange(0, 2).Draw(t, "advance_count"); i++ {
			steps = append(steps, advancePool[rapid.IntRange(0, len(advancePool)-1).Draw(t, "advance_step")])
		}
		p := rapidConcurrentChaosParams{
			workers:       rapid.IntRange(2, 5).Draw(t, "workers"),
			ops:           rapid.IntRange(3, 7).Draw(t, "ops"),
			resets:        rapid.IntRange(0, 3).Draw(t, "resets"),
			flushes:       rapid.IntRange(1, 4).Draw(t, "flushes"),
			advanceSteps:  steps,
			dailyCalls:    int64(rapid.IntRange(1, 6).Draw(t, "daily_calls")),
			dailyTokens:   int64(rapid.SampledFrom([]int{20, 100, 10_000}).Draw(t, "daily_tokens")),
			monthlyTokens: int64(rapid.SampledFrom([]int{100, 1000, 100_000}).Draw(t, "monthly_tokens")),
			action: rapid.SampledFrom([]string{
				assistantwire.SpendingCapActionStop, assistantwire.SpendingCapActionAskOwner,
			}).Draw(t, "action"),
			safetyMode: rapid.SampledFrom([]assistantwire.BudgetMode{
				assistantwire.BudgetModeOff, assistantwire.BudgetModeShadow, assistantwire.BudgetModeEnforce,
			}).Draw(t, "safety_mode"),
			safetyUSD: rapid.SampledFrom([]float64{0, 0.05, 5}).Draw(t, "safety_usd"),
		}
		rapidRunConcurrentChaosCheck(t, zone, anchor, p)
	})
}

func rapidAssertResetInflightGuard(t *testing.T, name, window string, daily, monthly assistantwire.SpendingCapWindowConfig, wantWindow string) {
	t.Helper()
	clk := &fakeClock{now: time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)}
	lim := spendcap.New(
		spendcap.WithClock(clk.Now),
		spendcap.WithPricer(rapidTestPricer),
		spendcap.WithPolicy(rapidPolicy(true, assistantwire.SpendingCapActionStop, false, daily, monthly)),
	)
	ctx := context.Background()
	finA, err := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
	if err != nil {
		t.Fatalf("%s: A BeginModelCall: %v", name, err)
	}
	lim.Reset(window)
	finB, err := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
	if err != nil {
		finA("", aiwire.Usage{}, false, false)
		t.Fatalf("%s: B BeginModelCall after Reset(%s): %v", name, window, err)
	}
	finA("", aiwire.Usage{}, false, false) // stale pre-reset cancel must not release B's slot
	finC, err := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
	if err == nil {
		finC("", aiwire.Usage{}, false, false)
		finB("", aiwire.Usage{}, false, false)
		t.Fatalf("%s: C admitted while B still held the post-reset reservation", name)
	}
	if !spendcap.IsExceeded(err) {
		finB("", aiwire.Usage{}, false, false)
		t.Fatalf("%s: C BeginModelCall error = %v, want ExceededError", name, err)
	}
	se, ok := spendcap.AsExceeded(err)
	if !ok || se.Window() != wantWindow || se.Metric() != assistantwire.SpendingCapMetricCalls {
		finB("", aiwire.Usage{}, false, false)
		t.Fatalf("%s: C exceeded detail ok=%v window=%v metric=%v, want %s/calls",
			name, ok, se, se, wantWindow)
	}
	finB(rapidTestModelA, aiwire.Usage{InputTokens: 1}, true, false)
	snap := lim.Snapshot()
	if snap.Daily.Calls != 1 || snap.Monthly.Calls != 1 ||
		snap.Daily.TotalTokens != 1 || snap.Monthly.TotalTokens != 1 {
		t.Fatalf("%s: snapshot after B ran = daily=%+v monthly=%+v", name, snap.Daily, snap.Monthly)
	}
	// The probe sets each window's cap to Calls+1; a leaked slot blocks the first probe
	// admission and a negative leak admits the second.
	rapidProbeInflightClean(t, lim, snap)
}

func TestRapidLimiterResetInflightGenerationRegression(t *testing.T) {
	t.Parallel()
	t.Run("reset_monthly_minimized_counterexample", func(t *testing.T) {
		t.Parallel()
		rapidAssertResetInflightGuard(t, "monthly", assistantwire.SpendingCapWindowMonthly,
			assistantwire.SpendingCapWindowConfig{},
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)},
			assistantwire.SpendingCapWindowMonthly)
		rapidAssertResetInflightGuard(t, "monthly_asymmetric", assistantwire.SpendingCapWindowMonthly,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(2)},
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)},
			assistantwire.SpendingCapWindowMonthly)
	})
	t.Run("reset_daily_and_all", func(t *testing.T) {
		t.Parallel()
		rapidAssertResetInflightGuard(t, "daily", assistantwire.SpendingCapWindowDaily,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)},
			assistantwire.SpendingCapWindowConfig{},
			assistantwire.SpendingCapWindowDaily)
		rapidAssertResetInflightGuard(t, "daily_asymmetric", assistantwire.SpendingCapWindowDaily,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)},
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(2)},
			assistantwire.SpendingCapWindowDaily)
		rapidAssertResetInflightGuard(t, "all", assistantwire.SpendingCapWindowAll,
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)},
			assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)},
			assistantwire.SpendingCapWindowDaily)
	})
	t.Run("timezone_flipflop_aba", func(t *testing.T) {
		t.Parallel()
		ny := rapidLoadLocation(t, "America/New_York")
		loc := time.UTC
		clk := &fakeClock{now: time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)}
		lim := spendcap.New(
			spendcap.WithClock(clk.Now),
			spendcap.WithLocation(func() *time.Location { return loc }),
			spendcap.WithPolicy(rapidPolicy(true, assistantwire.SpendingCapActionStop, false,
				assistantwire.SpendingCapWindowConfig{MaxCalls: rapidInt64(1)}, assistantwire.SpendingCapWindowConfig{})),
		)
		ctx := context.Background()
		base := lim.Snapshot()
		finA, err := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
		if err != nil {
			t.Fatalf("ABA: A BeginModelCall: %v", err)
		}
		loc = ny
		inNY := lim.Snapshot()
		if inNY.Daily.PeriodStart.Equal(base.Daily.PeriodStart) {
			finA("", aiwire.Usage{}, false, false)
			t.Fatalf("ABA setup: New York daily window did not change: base=%v ny=%v", base.Daily.PeriodStart, inNY.Daily.PeriodStart)
		}
		loc = time.UTC
		back := lim.Snapshot()
		if !back.Daily.PeriodStart.Equal(base.Daily.PeriodStart) {
			finA("", aiwire.Usage{}, false, false)
			t.Fatalf("ABA setup: UTC did not restore prior daily window: base=%v back=%v", base.Daily.PeriodStart, back.Daily.PeriodStart)
		}
		finB, err := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
		if err != nil {
			finA("", aiwire.Usage{}, false, false)
			t.Fatalf("ABA: B BeginModelCall: %v", err)
		}
		finA("", aiwire.Usage{}, false, false) // stale A predates both rollovers; periodStart is ABA-equal
		finC, err := lim.BeginModelCall(ctx, rapidTestModelA, "model_api")
		if err == nil {
			finC("", aiwire.Usage{}, false, false)
			finB("", aiwire.Usage{}, false, false)
			t.Fatal("ABA: C admitted while B still held the post-ABA reservation")
		}
		if !spendcap.IsExceeded(err) {
			finB("", aiwire.Usage{}, false, false)
			t.Fatalf("ABA: C BeginModelCall error = %v, want ExceededError", err)
		}
		se, ok := spendcap.AsExceeded(err)
		if !ok || se.Window() != assistantwire.SpendingCapWindowDaily || se.Metric() != assistantwire.SpendingCapMetricCalls {
			finB("", aiwire.Usage{}, false, false)
			t.Fatalf("ABA: C exceeded detail ok=%v window=%v metric=%v, want daily/calls", ok, se, se)
		}
		finB(rapidTestModelA, aiwire.Usage{InputTokens: 1}, true, false)
		snap := lim.Snapshot()
		if snap.Daily.Calls != 1 || snap.Monthly.Calls != 1 ||
			snap.Daily.TotalTokens != 1 || snap.Monthly.TotalTokens != 1 {
			t.Fatalf("ABA: snapshot after B ran = daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
		}
		rapidProbeInflightClean(t, lim, snap)
	})
}

func TestRapidCalendarBoundsAcrossMidnightDST(t *testing.T) {
	t.Parallel()

	type zoneAnchor struct {
		zone   string
		anchor time.Time
	}
	cases := []zoneAnchor{
		{"America/Havana", time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC)},
		{"America/Havana", time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)},
		{"America/Asuncion", time.Date(2023, 10, 1, 4, 0, 0, 0, time.UTC)},
		{"America/Asuncion", time.Date(2023, 11, 1, 3, 0, 0, 0, time.UTC)},
		{"America/Santiago", time.Date(2026, 4, 5, 3, 0, 0, 0, time.UTC)},
		{"America/Santiago", time.Date(2026, 9, 6, 4, 0, 0, 0, time.UTC)},
		{"America/Sao_Paulo", time.Date(2018, 11, 4, 3, 0, 0, 0, time.UTC)},
		{"Asia/Beirut", time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC)},
		{"Pacific/Apia", time.Date(2011, 12, 30, 10, 0, 0, 0, time.UTC)},
		{"America/New_York", time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)},
		{"UTC", time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)},
	}
	locs := make([]*time.Location, len(cases))
	for i, c := range cases {
		locs[i] = rapidLoadLocation(t, c.zone)
	}

	rapid.Check(t, func(t *rapid.T) {
		idx := rapid.IntRange(0, len(cases)-1).Draw(t, "case_idx")
		loc := locs[idx]
		offsetMin := rapid.IntRange(-48*60, 48*60).Draw(t, "offset_min")
		offsetSec := rapid.IntRange(0, 59).Draw(t, "offset_sec")
		now := cases[idx].anchor.Add(time.Duration(offsetMin)*time.Minute + time.Duration(offsetSec)*time.Second).In(loc)

		clock := now
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return clock }),
			spendcap.WithLocation(func() *time.Location { return loc }),
		)
		snap := lim.Snapshot()
		dStart, dEnd := snap.Daily.PeriodStart, snap.Daily.ResetsAt
		mStart, mEnd := snap.Monthly.PeriodStart, snap.Monthly.ResetsAt

		if now.Before(dStart) || !now.Before(dEnd) {
			t.Fatalf("%s now=%s outside daily [%s, %s)", cases[idx].zone, now, dStart, dEnd)
		}
		ny, nm, nd := now.In(loc).Date()
		dy, dm, dd := dStart.In(loc).Date()
		if dy != ny || dm != nm || dd != nd {
			t.Fatalf("%s daily start %s has date %04d-%02d-%02d, want %04d-%02d-%02d",
				cases[idx].zone, dStart.In(loc), dy, dm, dd, ny, nm, nd)
		}
		py, pm, pd := dStart.Add(-time.Nanosecond).In(loc).Date()
		if py == dy && pm == dm && pd == dd {
			t.Fatalf("%s daily start %s is not earliest instant of %04d-%02d-%02d",
				cases[idx].zone, dStart.In(loc), dy, dm, dd)
		}

		if now.Before(mStart) || !now.Before(mEnd) {
			t.Fatalf("%s now=%s outside monthly [%s, %s)", cases[idx].zone, now, mStart, mEnd)
		}
		my, mm, _ := mStart.In(loc).Date()
		if my != ny || mm != nm {
			t.Fatalf("%s monthly start %s has month %04d-%02d, want %04d-%02d",
				cases[idx].zone, mStart.In(loc), my, mm, ny, nm)
		}
		pmy, pmm, _ := mStart.Add(-time.Nanosecond).In(loc).Date()
		if pmy == my && pmm == mm {
			t.Fatalf("%s monthly start %s is not earliest instant of %04d-%02d",
				cases[idx].zone, mStart.In(loc), my, mm)
		}

		// Contiguous partitioning: next period starts exactly where this period resets.
		clock = dEnd
		nextDay := lim.Snapshot().Daily
		if !nextDay.PeriodStart.Equal(dEnd) {
			t.Fatalf("%s daily partition gap/overlap: end=%s next.start=%s", cases[idx].zone, dEnd, nextDay.PeriodStart)
		}
		clock = mEnd
		nextMonth := lim.Snapshot().Monthly
		if !nextMonth.PeriodStart.Equal(mEnd) {
			t.Fatalf("%s monthly partition gap/overlap: end=%s next.start=%s", cases[idx].zone, mEnd, nextMonth.PeriodStart)
		}

		// Calls at start and 1s before reset stay in the same daily window without resetting.
		clock = dStart
		sameDayLim := spendcap.New(
			spendcap.WithClock(func() time.Time { return clock }),
			spendcap.WithLocation(func() *time.Location { return loc }),
		)
		_ = sameDayLim.AdmitAgentRun(context.Background(), "m1", "test")
		clock = dEnd.Add(-time.Second)
		_ = sameDayLim.AdmitAgentRun(context.Background(), "m1", "test")
		if got := sameDayLim.Snapshot().Daily.Calls; got != 2 {
			t.Fatalf("%s same-day calls across [%s, %s) = %d, want 2", cases[idx].zone, dStart, dEnd, got)
		}
	})
}
