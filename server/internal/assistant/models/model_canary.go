package models

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
)

const (
	EnvModelCanaryMode             = "PERSONA_MODEL_CANARY_MODE"
	EnvModelCanaryInterval         = "PERSONA_MODEL_CANARY_INTERVAL"
	canaryBreakerName              = "models.canary"
	DefaultCanaryInterval          = 6 * time.Hour
	MinCanaryInterval              = 30 * time.Minute
	CanaryMaxTokens                = 48
	CanaryProbeTimeout             = 30 * time.Second
	CanaryLatencyFloor             = 15 * time.Second
	CanaryLatencyMultiplier        = 4
	CanaryFormatDriftThreshold     = 2
	CanaryLatencyCollapseThreshold = 2

	canaryMaxEntries    = 256
	canaryStartupDelay  = 2 * time.Minute
	canarySystemPrompt  = `Return only a JSON object matching {"canary":"<token>","ok":true}. No markdown or extra text.`
	canaryUserPrefix    = `Echo {"canary":"`
	canaryUserSuffix    = `","ok":true}`
	canaryResponsesBody = 2 << 20
)

type (
	CanaryMode    struct{ code string }
	CanaryFailure struct{ code string }
)

var (
	CanaryModeOff, CanaryModeObserve, CanaryModeEnforce = CanaryMode{"off"}, CanaryMode{"observe"}, CanaryMode{"enforce"}
	CanaryFailNone, CanaryFailEmptyResponse             = CanaryFailure{""}, CanaryFailure{"empty_response"}
	CanaryFailMalformedJSON, CanaryFailFormatDrift      = CanaryFailure{"malformed_json"}, CanaryFailure{"format_drift"}
	CanaryFailLatencyCollapse, CanaryFailHardError      = CanaryFailure{"latency_collapse"}, CanaryFailure{"hard_error"}
	canaryModesMap                                      = map[string]CanaryMode{"off": CanaryModeOff, "observe": CanaryModeObserve, "enforce": CanaryModeEnforce}
)

// ParseCanaryMode parses PERSONA_MODEL_CANARY_MODE, defaulting safely to CanaryModeOff.
func ParseCanaryMode(raw string) CanaryMode {
	return cmp.Or(canaryModesMap[strings.ToLower(strings.TrimSpace(raw))], CanaryModeOff)
}
func CanaryModeFromEnv() CanaryMode    { return ParseCanaryMode(os.Getenv(EnvModelCanaryMode)) }
func (m CanaryMode) String() string    { return cmp.Or(m.code, CanaryModeOff.code) }
func (m CanaryMode) IsOff() bool       { return m == CanaryModeOff || m.code == "" }
func (m CanaryMode) IsObserve() bool   { return m == CanaryModeObserve }
func (m CanaryMode) IsEnforce() bool   { return m == CanaryModeEnforce }
func (f CanaryFailure) String() string { return f.code }
func (f CanaryFailure) IsZero() bool   { return f.code == "" }

// ParseCanaryInterval parses PERSONA_MODEL_CANARY_INTERVAL, falling back to DefaultCanaryInterval (6h)
// on empty, invalid, zero, or negative durations, and clamping positive durations to MinCanaryInterval (30m).
func ParseCanaryInterval(raw string) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d <= 0 {
		return DefaultCanaryInterval
	}
	return max(d, MinCanaryInterval)
}

func CanaryIntervalFromEnv() time.Duration {
	return ParseCanaryInterval(os.Getenv(EnvModelCanaryInterval))
}

type canaryKey struct {
	provider string
	model    string
}

type canaryEntry struct {
	ewma          time.Duration
	formatStreak  int
	latencyStreak int
	unhealthy     bool
	enforcedTrip  bool
	since         time.Time
	lastProbe     time.Time
	reason        string
}

type canaryProbeOutcome struct {
	text       string
	errText    string
	httpCode   int
	latency    time.Duration
	ok         bool
	emptyReply bool
	skipped    bool
}

type canaryBreakerCache struct {
	active []breakerreg.Snapshot
}

type modelCanaryBook struct {
	mu         sync.Mutex
	seq        uint64
	entries    map[canaryKey]*canaryEntry
	snap       atomic.Pointer[canaryBreakerCache]
	modeFn     func() CanaryMode
	intervalFn func() time.Duration
	nowFn      func() time.Time
	spendCap   *spendcap.Limiter
	probeFn    func(ctx context.Context, l StoredLauncher, model, token string) canaryProbeOutcome
	logger     *slog.Logger
}

func (c *Component) canaryConfig() (CanaryMode, time.Duration, time.Time, *spendcap.Limiter, func(context.Context, StoredLauncher, string, string) canaryProbeOutcome) {
	c.canary.mu.Lock()
	modeFn, intervalFn, nowFn, lim, probeFn := c.canary.modeFn, c.canary.intervalFn, c.canary.nowFn, c.canary.spendCap, c.canary.probeFn
	c.canary.mu.Unlock()
	mode := CanaryModeFromEnv()
	if modeFn != nil {
		mode = modeFn()
	}
	interval := CanaryIntervalFromEnv()
	if intervalFn != nil {
		interval = max(intervalFn(), MinCanaryInterval)
	}
	now := time.Now().UTC()
	if nowFn != nil {
		now = nowFn().UTC()
	}
	if lim == nil {
		lim = spendcap.Default()
	}
	return mode, interval, now, lim, probeFn
}

func canarySpendCapBreached(lim *spendcap.Limiter, now time.Time) bool {
	if lim == nil {
		return false
	}
	for _, s := range lim.BreakerSnapshots(now) {
		if !s.State().IsClosed() {
			return true
		}
	}
	return false
}

// ModelCanaryLoop runs periodic low-frequency synthetic probes for eligible direct-API models until ctx ends.
// When PERSONA_MODEL_CANARY_MODE is "off" (the default), it returns immediately with zero timers or requests.
func (c *Component) ModelCanaryLoop(ctx context.Context) {
	if c == nil {
		return
	}
	mode, interval, _, _, _ := c.canaryConfig()
	if mode.IsOff() {
		return
	}
	wait := min(canaryStartupDelay, interval)
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		c.RunCanaryRound(ctx)
		_, wait, _, _, _ = c.canaryConfig()
	}
}

// RunCanaryRound executes one bounded synthetic canary pass across eligible direct-API models.
func (c *Component) RunCanaryRound(ctx context.Context) int {
	if c == nil {
		return 0
	}
	mode, interval, now, lim, probeFn := c.canaryConfig()
	if mode.IsOff() {
		c.canary.mu.Lock()
		c.canary.publishBreakerLocked(mode)
		c.canary.mu.Unlock()
		return 0
	}
	if c.host == nil || c.host.Hello(ctx).Assistant.Standby || canarySpendCapBreached(lim, now) {
		return 0
	}
	launchers, known := c.StoredLaunchersKnown(ctx)
	hidden := c.HiddenLaunchers(ctx)
	type candidate struct {
		launcher StoredLauncher
		model    string
		key      canaryKey
	}
	liveKeys := make(map[canaryKey]bool, len(launchers))
	candidates := make([]candidate, 0, len(launchers))
	for _, l := range launchers {
		// Strictly direct-API providers only; CLI subscription launchers, hidden providers, and fallback chains are excluded.
		if l.Kind != "api" || l.ChannelAlias != "" || strings.TrimSpace(l.Name) == "" || strings.TrimSpace(l.BaseURL) == "" || slices.Contains(hidden, l.Name) {
			continue
		}
		model := canaryTargetModel(l)
		if model == "" {
			continue
		}
		key := canaryKey{provider: l.Name, model: model}
		if liveKeys[key] {
			continue
		}
		liveKeys[key] = true
		candidates = append(candidates, candidate{launcher: l, model: model, key: key})
	}
	if known {
		c.pruneRemovedCanaryEntries(mode, liveKeys)
	}
	probed := 0
	for _, cand := range candidates {
		if ctx.Err() != nil {
			break
		}
		l, model, key := cand.launcher, cand.model, cand.key
		if l.ViaMachine != "" && c.viaMachineUnavailable(ctx, l.ViaMachine) {
			continue
		}
		lastProbe := c.canaryLastProbe(key)
		if (!lastProbe.IsZero() && now.Sub(lastProbe) < interval) || c.canaryTargetCooling(l, model, now) {
			continue
		}
		token := c.nextCanaryToken()
		var outcome canaryProbeOutcome
		if probeFn != nil {
			outcome = probeFn(ctx, l, model, token)
		} else {
			outcome = c.probeCanaryTarget(ctx, l, model, token)
		}
		if ctx.Err() != nil {
			break
		}
		if outcome.skipped {
			continue
		}
		probed++
		c.recordCanaryOutcome(mode, key, token, outcome, now)
	}
	return probed
}

func (c *Component) pruneRemovedCanaryEntries(mode CanaryMode, live map[canaryKey]bool) {
	var clearKeys []terminalCooldownKey
	c.canary.mu.Lock()
	changed := false
	for k, e := range c.canary.entries {
		if live[k] {
			continue
		}
		if e.enforcedTrip {
			clearKeys = append(clearKeys, terminalCooldownKey{Provider: "launcher." + k.provider, Model: k.model})
		}
		delete(c.canary.entries, k)
		changed = true
	}
	if changed {
		c.canary.publishBreakerLocked(mode)
	}
	c.canary.mu.Unlock()
	for _, tk := range clearKeys {
		c.terminalCooldown.ClearCanary(tk)
	}
}

func canaryTargetModel(l StoredLauncher) string {
	raw := strings.TrimSpace(l.Model)
	if raw == "" {
		for _, pm := range l.Models {
			if m := strings.TrimSpace(pm.ID); m != "" {
				raw = m
				break
			}
		}
	}
	if raw == "" {
		return ""
	}
	resolved, err := resolveAPITierAlias(l, raw)
	if err != nil {
		return ""
	}
	return resolved
}

func (c *Component) canaryLastProbe(key canaryKey) time.Time {
	c.canary.mu.Lock()
	defer c.canary.mu.Unlock()
	if e := c.canary.entries[key]; e != nil {
		return e.lastProbe
	}
	return time.Time{}
}

func (c *Component) canaryTargetCooling(l StoredLauncher, model string, now time.Time) bool {
	providerKey := "launcher." + l.Name
	if c.purposeHealth.hasProviderModelCooling(providerKey, model) ||
		c.terminalCooldown.CoolingDownNonCanary(terminalCooldownKey{Provider: providerKey, Model: model}) {
		return true
	}
	normModel := strings.ToLower(strings.TrimSpace(model))
	channelScope, endpointScope := "", ""
	if ch := strings.ToLower(strings.TrimSpace(l.Channel)); ch != "" {
		channelScope = "channel:" + ch
	}
	if ep := NormalGatewayEndpoint(l.BaseURL); ep != "" {
		endpointScope = "endpoint:" + ep
	}
	for _, st := range c.ChannelPaceSnapshot(now) {
		if st.State != assistantwire.ChannelPaceCooling || (!st.CoolingUntil.IsZero() && !now.Before(st.CoolingUntil)) {
			continue
		}
		if st.Key.Model != "" && normModel != "" && st.Key.Model != normModel {
			continue
		}
		if (channelScope != "" && st.Key.Channel == channelScope) || (endpointScope != "" && st.Key.Channel == endpointScope) {
			return true
		}
	}
	return false
}

func (c *Component) nextCanaryToken() string {
	c.canary.mu.Lock()
	c.canary.seq++
	seq := c.canary.seq
	c.canary.mu.Unlock()
	return fmt.Sprintf("c%d", seq)
}

func isCanarySkipProbeErr(err error) bool {
	var msg *i18n.Message
	if !errors.As(err, &msg) {
		return false
	}
	return msg.Key == "assistant-models_probe.err_no_provider" || msg.Key == "assistant-models_launchers.err_api"
}

func (c *Component) probeCanaryTarget(ctx context.Context, l StoredLauncher, model, token string) canaryProbeOutcome {
	t, err := c.ProbeTarget(ctx, ProbeInput{Name: l.Name, API: l.API, Model: model})
	if err != nil {
		if ctx.Err() != nil || isCanarySkipProbeErr(err) {
			return canaryProbeOutcome{skipped: true}
		}
		return canaryProbeOutcome{errText: err.Error()}
	}
	t.Api = cmp.Or(t.Api, "messages")
	aliasSrc := l
	if t.chatAlias != nil {
		aliasSrc = *t.chatAlias
	}
	resolved, aliasErr := resolveAPITierAlias(aliasSrc, t.model)
	if aliasErr != nil {
		return canaryProbeOutcome{skipped: true}
	}
	t.model = resolved
	if t.Via != "" && c.viaMachineUnavailable(ctx, t.Via) {
		return canaryProbeOutcome{skipped: true}
	}
	base := t.base
	if MessagesAPI(t.Api) {
		base = proto.MessagesBaseURL(base)
	}
	if ai.HeldActive(ai.Config{API: t.Api, BaseURL: base, APIKey: t.Key, Model: t.model, ViaMachine: t.Via}) != nil {
		return canaryProbeOutcome{skipped: true}
	}
	// Keep canary probes minimal without reasoning overhead or compatibility cache mutations.
	t.effort = ""
	userPrompt := canaryUserPrefix + token + canaryUserSuffix
	if t.Api == "responses" {
		out := t.runCanaryResponsesProbe(ctx, userPrompt, CanaryMaxTokens, CanaryProbeTimeout)
		if ctx.Err() != nil {
			return canaryProbeOutcome{skipped: true}
		}
		return out
	}
	if t.Api != "messages" && t.Api != "chat" {
		return canaryProbeOutcome{skipped: true}
	}
	started := time.Now()
	res := t.runModelProbeSample(ctx, modelProbeSample{ID: token, Label: "canary", System: canarySystemPrompt, User: userPrompt}, 0, CanaryMaxTokens, CanaryProbeTimeout)
	if ctx.Err() != nil {
		return canaryProbeOutcome{skipped: true}
	}
	latency := time.Since(started)
	if res.MS > 0 {
		latency = time.Duration(res.MS) * time.Millisecond
	}
	return canaryProbeOutcome{
		text: res.Text, errText: res.Error, httpCode: res.HTTPStatus, latency: latency,
		ok: res.OK, emptyReply: !res.OK && strings.Contains(res.Error, "ended without a reply"),
	}
}

func (t probeTarget) runCanaryResponsesProbe(ctx context.Context, userPrompt string, maxTokens int, timeout time.Duration) canaryProbeOutcome {
	started := time.Now()
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body, err := json.Marshal(map[string]any{
		"model": t.model, "max_output_tokens": maxTokens, "stream": true, "store": false,
		"input": []any{
			map[string]any{"role": "developer", "content": canarySystemPrompt},
			map[string]any{"role": "user", "content": userPrompt},
		},
	})
	if err != nil {
		return canaryProbeOutcome{errText: err.Error(), latency: time.Since(started)}
	}
	res, err := t.send(pctx, http.MethodPost, t.endpoint("responses"), body)
	if err != nil {
		return canaryProbeOutcome{errText: modelProbeError(t, pctx, err, timeout), latency: time.Since(started)}
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		msg, _ := t.failure(pctx, res, nil)
		return canaryProbeOutcome{errText: msg, httpCode: res.StatusCode, latency: time.Since(started)}
	}
	var text strings.Builder
	completed, streamErr := false, ""
	readErr := ai.SSEEvents(io.LimitReader(res.Body, canaryResponsesBody), func(data string) bool {
		var ev struct {
			Typ      string `json:"type"`
			Delta    string `json:"delta"`
			Response struct {
				Output []struct {
					Content []struct {
						Typ  string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"output"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return false
		}
		switch ev.Typ {
		case "response.output_text.delta":
			text.WriteString(ev.Delta)
		case "response.completed":
			if text.Len() == 0 {
				for _, out := range ev.Response.Output {
					for _, part := range out.Content {
						if part.Typ == "output_text" {
							text.WriteString(part.Text)
						}
					}
				}
			}
			completed = true
			return true
		case "response.failed", "response.incomplete", "error":
			streamErr = ev.Typ
			return true
		}
		return false
	})
	latency := time.Since(started)
	if readErr != nil {
		return canaryProbeOutcome{errText: modelProbeError(t, pctx, readErr, timeout), httpCode: res.StatusCode, latency: latency}
	}
	if streamErr != "" || !completed {
		return canaryProbeOutcome{errText: cmp.Or(streamErr, "response_unfinished"), httpCode: res.StatusCode, latency: latency}
	}
	return canaryProbeOutcome{text: t.redact(text.String()), httpCode: res.StatusCode, latency: latency, ok: true}
}

func stripOuterCodeFence(s string) string {
	if !strings.HasPrefix(s, "```") || !strings.HasSuffix(s, "```") || len(s) < 6 {
		return s
	}
	nl := strings.IndexByte(s, '\n')
	if nl < 0 {
		return s
	}
	lang := strings.TrimSpace(s[3:nl])
	if lang != "" && !strings.EqualFold(lang, "json") {
		return s
	}
	inner := s[nl+1 : len(s)-3]
	if strings.Contains(inner, "```") {
		return s
	}
	return strings.TrimSpace(inner)
}

func validateCanaryEcho(text, expectedToken string) CanaryFailure {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return CanaryFailEmptyResponse
	}
	candidate := stripOuterCodeFence(trimmed)
	dec := json.NewDecoder(bytes.NewReader([]byte(candidate)))
	var doc struct {
		Canary string `json:"canary"`
		OK     bool   `json:"ok"`
	}
	var extra any
	if err := dec.Decode(&doc); err != nil || dec.Decode(&extra) != io.EOF {
		return CanaryFailMalformedJSON
	}
	if !doc.OK || doc.Canary != expectedToken {
		return CanaryFailFormatDrift
	}
	return CanaryFailNone
}

func (c *Component) recordCanaryOutcome(mode CanaryMode, key canaryKey, token string, outcome canaryProbeOutcome, now time.Time) CanaryFailure {
	c.canary.mu.Lock()
	logger := c.canary.logger
	if logger == nil {
		logger = slog.Default()
	}
	e := c.canary.entryLocked(key, now)
	e.lastProbe = now
	var fail CanaryFailure
	recoveredEnforced := false
	markFail := func(f CanaryFailure) {
		fail, e.unhealthy, e.reason, e.since = f, true, f.String(), cmp.Or(e.since, now)
	}
	if !outcome.ok {
		e.latencyStreak = 0
		if outcome.emptyReply {
			markFail(CanaryFailEmptyResponse)
		} else {
			markFail(CanaryFailHardError)
		}
	} else {
		switch echoFail := validateCanaryEcho(outcome.text, token); echoFail {
		case CanaryFailEmptyResponse:
			e.latencyStreak = 0
			markFail(CanaryFailEmptyResponse)
		case CanaryFailMalformedJSON, CanaryFailFormatDrift:
			e.latencyStreak = 0
			e.formatStreak++
			if e.formatStreak >= CanaryFormatDriftThreshold {
				markFail(echoFail)
			}
		default:
			e.formatStreak = 0
			if outcome.latency > max(CanaryLatencyFloor, time.Duration(CanaryLatencyMultiplier)*e.ewma) {
				e.latencyStreak++
				if e.latencyStreak >= CanaryLatencyCollapseThreshold {
					markFail(CanaryFailLatencyCollapse)
				}
			} else {
				e.latencyStreak = 0
				if e.ewma == 0 {
					e.ewma = outcome.latency
				} else {
					e.ewma = (outcome.latency + 3*e.ewma) / 4
				}
				recoveredEnforced = e.enforcedTrip
				e.unhealthy, e.enforcedTrip, e.reason, e.since = false, false, "", time.Time{}
			}
		}
	}
	enforceTrip := !fail.IsZero() && mode.IsEnforce()
	if enforceTrip {
		e.enforcedTrip = true
	}
	ewmaMS := e.ewma.Milliseconds()
	c.canary.publishBreakerLocked(mode)
	c.canary.mu.Unlock()

	providerKey := "launcher." + key.provider
	if !fail.IsZero() {
		logger.Warn("model canary anomaly",
			"mode", mode.String(), "provider", key.provider, "model", key.model,
			"failure", fail.String(), "http_status", outcome.httpCode,
			"latency_ms", outcome.latency.Milliseconds(), "ewma_ms", ewmaMS)
		if enforceTrip {
			c.terminalCooldown.TripCanary(terminalCooldownKey{Provider: providerKey, Model: key.model}, fail.String())
		}
	} else if recoveredEnforced {
		c.terminalCooldown.ClearCanary(terminalCooldownKey{Provider: providerKey, Model: key.model})
	}
	return fail
}

func (b *modelCanaryBook) entryLocked(key canaryKey, now time.Time) *canaryEntry {
	if b.entries == nil {
		b.entries = map[canaryKey]*canaryEntry{}
	}
	if e := b.entries[key]; e != nil {
		return e
	}
	for len(b.entries) >= canaryMaxEntries {
		b.evictOldestLocked()
	}
	e := &canaryEntry{lastProbe: now}
	b.entries[key] = e
	return e
}

func (b *modelCanaryBook) evictOldestLocked() {
	var okKey, anyKey canaryKey
	var okAt, anyAt time.Time
	hasOK, hasAny := false, false
	earlier := func(k canaryKey, at time.Time, bestKey canaryKey, bestAt time.Time, has bool) bool {
		return !has || at.Before(bestAt) || (at.Equal(bestAt) && (k.provider < bestKey.provider || (k.provider == bestKey.provider && k.model < bestKey.model)))
	}
	for k, e := range b.entries {
		if !e.unhealthy && earlier(k, e.lastProbe, okKey, okAt, hasOK) {
			okKey, okAt, hasOK = k, e.lastProbe, true
		}
		if earlier(k, e.lastProbe, anyKey, anyAt, hasAny) {
			anyKey, anyAt, hasAny = k, e.lastProbe, true
		}
	}
	if hasOK {
		delete(b.entries, okKey)
	} else if hasAny {
		delete(b.entries, anyKey)
	}
}

func (b *modelCanaryBook) publishBreakerLocked(mode CanaryMode) {
	if mode.IsOff() {
		b.snap.Store(&canaryBreakerCache{})
		return
	}
	st := breakerreg.StateDegraded
	if mode.IsEnforce() {
		st = breakerreg.StateOpen
	}
	var active []breakerreg.Snapshot
	for k, e := range b.entries {
		if e.unhealthy {
			active = append(active, breakerreg.NewSnapshot(canaryBreakerName, k.provider+":"+k.model, st, e.since, e.reason))
		}
	}
	b.snap.Store(&canaryBreakerCache{active: active})
}

// CanaryBreakerSnapshots returns lock-free, zero-DB-I/O breaker snapshots under "models.canary".
func (c *Component) CanaryBreakerSnapshots(_ time.Time) []breakerreg.Snapshot {
	if c == nil {
		return breakerreg.SummarizeClosed(canaryBreakerName, nil, breakerreg.DefaultMaxActive)
	}
	if cache := c.canary.snap.Load(); cache != nil && len(cache.active) > 0 {
		return breakerreg.SummarizeClosed(canaryBreakerName, cache.active, breakerreg.DefaultMaxActive)
	}
	return breakerreg.SummarizeClosed(canaryBreakerName, nil, breakerreg.DefaultMaxActive)
}
