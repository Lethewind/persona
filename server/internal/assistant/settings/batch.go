package settings

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settingcard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// BatchAction is the optional explicit action name for a multi-change persona_settings request.
	BatchAction = "batch"
	// MaxBatchChanges caps the number of changes in a single persona_settings approval card.
	MaxBatchChanges = 32
	trustSettingKey = "tasks.trust"
)

// BatchChange is one validated item inside a persona_settings batch request.
type BatchChange struct {
	index          int
	action         string
	key            string
	value          json.RawMessage
	canonicalValue string
}

func (c BatchChange) Index() int             { return c.index }
func (c BatchChange) Action() string         { return c.action }
func (c BatchChange) Key() string            { return c.key }
func (c BatchChange) Value() json.RawMessage { return c.value }
func (c BatchChange) CanonicalValue() string { return c.canonicalValue }

// BatchRequest holds a parsed multi-change persona_settings tool call.
type BatchRequest struct {
	changes   []BatchChange
	reason    string
	userQuote string
	raw       json.RawMessage
}

func (r BatchRequest) Changes() []BatchChange { return r.changes }
func (r BatchRequest) Reason() string         { return r.reason }
func (r BatchRequest) UserQuote() string      { return r.userQuote }
func (r BatchRequest) Raw() json.RawMessage   { return r.raw }

// PrepareBatchProfile rereads the profile for a menu proposal without expiring
// the published profile or its pairing. Other batches keep their lazy reload.
func (b *ProfileCache[P]) PrepareBatchProfile(ctx context.Context, req BatchRequest, store func() platform.Store, withDigest func(P, *int) P, logf func(string, ...any), unread error) error {
	if !slices.ContainsFunc(req.changes, func(c BatchChange) bool { return c.key == "labs."+mainContextMenu.id }) {
		b.Expire()
		return nil
	}
	if _, ok := b.load(ctx, store, withDigest, logf, true); !ok {
		return unread
	}
	return nil
}

// BatchCardEntry describes one effective change rendered onto a batch approval card.
type BatchCardEntry struct {
	title     string
	key       string
	action    string
	summary   string
	value     json.RawMessage
	preview   *Preview
	sensitive bool
	digest    string
}

// NewBatchCardEntry creates one entry for batch card rendering and digest calculation.
func NewBatchCardEntry(title, key, action, summary string, value json.RawMessage, preview *Preview, sensitive bool, digest string) BatchCardEntry {
	return BatchCardEntry{
		title:     title,
		key:       key,
		action:    action,
		summary:   summary,
		value:     value,
		preview:   preview,
		sensitive: sensitive,
		digest:    digest,
	}
}

func (e BatchCardEntry) Title() string     { return e.title }
func (e BatchCardEntry) Key() string       { return e.key }
func (e BatchCardEntry) Action() string    { return e.action }
func (e BatchCardEntry) Summary() string   { return e.summary }
func (e BatchCardEntry) Sensitive() bool   { return e.sensitive }
func (e BatchCardEntry) Digest() string    { return e.digest }
func (e BatchCardEntry) Preview() *Preview { return e.preview }

// PreparedSetting is the opaque dry-run result of preparing one non-tasks.trust managed setting.
type PreparedSetting struct {
	layoutRestore       json.RawMessage
	changed             bool
	noopSummary         string
	entry               BatchCardEntry
	decisionClass       proto.DecisionClass
	applyChecksProposal bool
	apply               func(context.Context) (string, error)
}

// NewPreparedSettingNoop builds a no-op prepared setting result.
func NewPreparedSettingNoop(summary string) PreparedSetting {
	return PreparedSetting{noopSummary: summary}
}

// NewPreparedSetting builds an effective prepared setting result.
func NewPreparedSetting(entry BatchCardEntry, class proto.DecisionClass, applyChecksProposal bool, apply func(context.Context) (string, error)) PreparedSetting {
	if !class.Valid() {
		class = proto.SettingDecisionClass(entry.key, entry.action, false)
	}
	return PreparedSetting{
		changed:             true,
		entry:               entry,
		decisionClass:       class,
		applyChecksProposal: applyChecksProposal,
		apply:               apply,
	}
}

// WithLayoutRestore binds the inverse to the exact proposal ApplyBatch will execute.
func (p PreparedSetting) WithLayoutRestore(restore json.RawMessage) PreparedSetting {
	p.layoutRestore = restore
	return p
}

// BatchCommit persists all effective changes together and returns receipts by setting key.
type BatchCommit func(context.Context) (map[string]string, error)

// BatchHooks bridges pure batch orchestration to the assistant service without widening Host.
type BatchHooks struct {
	prepareCommit     func(context.Context, map[string]bool) (BatchCommit, error)
	withPlanCtx       func(context.Context, BatchRequest) (context.Context, error)
	checkLocation     func(context.Context, string, string, json.RawMessage) error
	loadTrust         func(context.Context) (map[string]bool, map[string]TrustHome, error)
	lookupTrustDevice func(context.Context, string) TrustDevice
	knownMachines     func(context.Context) string
	applyTrust        func(context.Context, map[string]bool, map[string]bool) error
	prepareSetting    func(context.Context, string, string, json.RawMessage, i18n.Lang) (PreparedSetting, error)
}

// NewBatchHooks constructs a BatchHooks value.
func NewBatchHooks(
	withPlanCtx func(context.Context, BatchRequest) (context.Context, error),
	checkLocation func(context.Context, string, string, json.RawMessage) error,
	loadTrust func(context.Context) (map[string]bool, map[string]TrustHome, error),
	lookupTrustDevice func(context.Context, string) TrustDevice,
	knownMachines func(context.Context) string,
	applyTrust func(context.Context, map[string]bool, map[string]bool) error,
	prepareSetting func(context.Context, string, string, json.RawMessage, i18n.Lang) (PreparedSetting, error),
) BatchHooks {
	return BatchHooks{
		withPlanCtx:       withPlanCtx,
		checkLocation:     checkLocation,
		loadTrust:         loadTrust,
		lookupTrustDevice: lookupTrustDevice,
		knownMachines:     knownMachines,
		applyTrust:        applyTrust,
		prepareSetting:    prepareSetting,
	}
}

// WithAtomicCommit binds the host's transaction to the same dry run that built the card.
func (h BatchHooks) WithAtomicCommit(prepare func(context.Context, map[string]bool) (BatchCommit, error)) BatchHooks {
	h.prepareCommit = prepare
	return h
}

type batchPlanItem struct {
	order               int
	entry               BatchCardEntry
	applyChecksProposal bool
	apply               func(context.Context) (string, error)
	trustStep           *TrustStep
}

// BatchPlan holds a completely validated batch ready for confirmation or execution.
type BatchPlan struct {
	commit        BatchCommit
	layoutRestore json.RawMessage
	items         []batchPlanItem
	entries       []BatchCardEntry
	skipped       []string
	summary       string
	digest        string
	decisionClass proto.DecisionClass
	sensitive     bool
	initialTrust  map[string]bool
	workingTrust  map[string]bool
	trustChanged  bool
}

func (p *BatchPlan) Empty() bool                        { return len(p.entries) == 0 }
func (p *BatchPlan) NoopResult() string                 { return FormatBatchNoopResult(p.skipped) }
func (p *BatchPlan) Summary() string                    { return p.summary }
func (p *BatchPlan) Digest() string                     { return p.digest }
func (p *BatchPlan) DecisionClass() proto.DecisionClass { return p.decisionClass }
func (p *BatchPlan) Sensitive() bool                    { return p.sensitive }
func (p *BatchPlan) ToolInput() json.RawMessage         { return BatchCardToolInput(p.entries) }

func (p *BatchPlan) FooterTitle(l i18n.Lang) string {
	if len(p.entries) == 1 {
		return p.entries[0].title
	}
	return BatchTitle(l, len(p.entries))
}

func (p *BatchPlan) FooterKeys() string {
	if len(p.entries) == 1 {
		return p.entries[0].key
	}
	return BatchKeysSummary(p.entries)
}

func (p *BatchPlan) ReplacementKey() string {
	if len(p.entries) == 1 {
		return p.entries[0].key
	}
	return "batch\x00" + BatchReplacementSuffix(p.entries)
}

// PrepareBatch validates every item in req against live state without writing anything.
func PrepareBatch(ctx context.Context, req BatchRequest, l i18n.Lang, hooks BatchHooks) (*BatchPlan, error) {
	planCtx := ctx
	if hooks.withPlanCtx != nil {
		var err error
		planCtx, err = hooks.withPlanCtx(ctx, req)
		if err != nil {
			return nil, err
		}
	}
	seenNonTrust := map[string]struct{ key, action, value string }{}
	type pendingTrust struct {
		order int
		step  TrustStep
	}
	var trustLoaded bool
	var initialTrust, workingTrust map[string]bool
	var trustHomes map[string]TrustHome
	var trustSteps []pendingTrust
	var items []batchPlanItem
	var layoutRestore json.RawMessage
	var skipped []string
	var batchClass proto.DecisionClass
	anySensitive := false

	changes := req.Changes()
	tierSetCount := 0
	for _, c := range changes {
		if c.key == modelTiersSettingKey && c.action == "set" {
			tierSetCount++
		}
	}
	tiersMerged := false

	for idx, c := range changes {
		if tiersMerged && c.key == modelTiersSettingKey && c.action == "set" {
			continue
		}
		if hooks.checkLocation != nil {
			if err := hooks.checkLocation(planCtx, c.action, c.key, c.value); err != nil {
				return nil, fmt.Errorf("change #%d (%s): %w", c.index, c.key, err)
			}
		}
		if c.key == trustSettingKey {
			if !trustLoaded {
				have, homes, err := hooks.loadTrust(planCtx)
				if err != nil {
					return nil, fmt.Errorf("change #%d (%s): %w", c.index, c.key, err)
				}
				initialTrust = maps.Clone(have)
				if initialTrust == nil {
					initialTrust = map[string]bool{}
				}
				workingTrust = maps.Clone(initialTrust)
				trustHomes = homes
				trustLoaded = true
			}
			step, err := EvaluateTrustChange(initialTrust, workingTrust, trustHomes, c.action, c.value,
				func(q string) TrustDevice { return hooks.lookupTrustDevice(planCtx, q) },
				func() string { return hooks.knownMachines(planCtx) })
			if err != nil {
				return nil, fmt.Errorf("change #%d (%s): %w", c.index, c.key, err)
			}
			if !step.Changed() {
				skipped = append(skipped, step.NoopSummary())
				continue
			}
			trustSteps = append(trustSteps, pendingTrust{order: c.index, step: step})
			continue
		}
		group := BatchConflictGroup(c.key)
		if prev, ok := seenNonTrust[group]; ok {
			if prev.key == c.key && prev.action == c.action && prev.value == c.canonicalValue {
				skipped = append(skipped, fmt.Sprintf("%s: duplicate change skipped", c.key))
				continue
			}
			return nil, fmt.Errorf("change #%d (%s): conflicts with an earlier change to %s in the same batch", c.index, c.key, prev.key)
		}
		seenNonTrust[group] = struct{ key, action, value string }{c.key, c.action, c.canonicalValue}

		prepCtx := planCtx
		prepVal := c.value
		var tierState *batchTierState
		if c.key == modelTiersSettingKey && c.action == "set" && tierSetCount > 1 {
			tiersMerged = true
			seenCanon := map[string]bool{c.canonicalValue: true}
			uniqueTiers := []batchTierItem{{index: c.index, raw: c.value}}
			for _, later := range changes[idx+1:] {
				if later.key != modelTiersSettingKey || later.action != "set" {
					continue
				}
				if hooks.checkLocation != nil {
					if err := hooks.checkLocation(planCtx, later.action, later.key, later.value); err != nil {
						return nil, fmt.Errorf("change #%d (%s): %w", later.index, later.key, err)
					}
				}
				if seenCanon[later.canonicalValue] {
					skipped = append(skipped, fmt.Sprintf("%s: duplicate change skipped", later.key))
					continue
				}
				seenCanon[later.canonicalValue] = true
				uniqueTiers = append(uniqueTiers, batchTierItem{index: later.index, raw: later.value})
			}
			if len(uniqueTiers) > 1 {
				if err := checkStaticBatchTierEdits(uniqueTiers); err != nil {
					var itemErr batchItemError
					if errors.As(err, &itemErr) {
						return nil, fmt.Errorf("change #%d (%s): %w", itemErr.index, itemErr.key, itemErr.err)
					}
					return nil, fmt.Errorf("change #%d (%s): %w", c.index, c.key, err)
				}
				tierState = &batchTierState{items: uniqueTiers}
				prepCtx = withBatchTierState(planCtx, tierState)
				prepVal = marshalBatchTierValues(uniqueTiers)
			}
		}

		prep, err := hooks.prepareSetting(prepCtx, c.action, c.key, prepVal, l)
		if err != nil {
			var itemErr batchItemError
			if errors.As(err, &itemErr) {
				return nil, fmt.Errorf("change #%d (%s): %w", itemErr.index, itemErr.key, itemErr.err)
			}
			return nil, fmt.Errorf("change #%d (%s): %w", c.index, c.key, err)
		}
		if tierState != nil && len(tierState.skipped) > 0 {
			skipped = append(skipped, tierState.skipped...)
		}
		if !prep.changed {
			msg := strings.TrimSpace(prep.noopSummary)
			if msg == "" {
				msg = c.key + " is unchanged"
			}
			skipped = append(skipped, msg)
			continue
		}
		if c.key == UIPlacementsKey {
			layoutRestore = prep.layoutRestore
		}
		batchClass = proto.HigherDecisionClass(batchClass, prep.decisionClass)
		anySensitive = anySensitive || prep.entry.sensitive
		items = append(items, batchPlanItem{
			order:               c.index,
			entry:               prep.entry,
			applyChecksProposal: prep.applyChecksProposal,
			apply:               prep.apply,
		})
	}

	var trustChanged bool
	if trustLoaded {
		trustTitle := i18n.T(l, "assistant-settings_tool.title_task_trust")
		for _, ts := range trustSteps {
			if !ts.step.EffectiveIn(initialTrust, workingTrust) {
				continue
			}
			step := ts.step
			entry := NewBatchCardEntry(trustTitle, trustSettingKey, step.Action(), step.CardText(l), step.Value(), nil, false, step.Digest())
			batchClass = proto.HigherDecisionClass(batchClass, proto.SettingDecisionClass(trustSettingKey, step.Action(), false))
			items = append(items, batchPlanItem{order: ts.order, entry: entry, trustStep: &step})
		}
		trustChanged = !maps.Equal(initialTrust, workingTrust)
		if len(trustSteps) > 0 && !trustChanged {
			skipped = append(skipped, "tasks.trust: changes cancelled out (no net change)")
		}
	}
	slices.SortFunc(items, func(a, b batchPlanItem) int { return cmp.Compare(a.order, b.order) })
	entries := make([]BatchCardEntry, len(items))
	for i, it := range items {
		entries[i] = it.entry
	}
	extraDigest := ""
	if trustChanged {
		extraDigest = TrustDigest(initialTrust, workingTrust)
	}
	// A trust-only batch already has a single writer, as does a merged tier edit.
	var commit BatchCommit
	if layoutRestore != nil || len(items) > 1 && slices.ContainsFunc(items, func(it batchPlanItem) bool { return it.trustStep == nil }) {
		if hooks.prepareCommit == nil {
			return nil, errors.New("this store cannot commit these settings together")
		}
		var trust map[string]bool
		if trustChanged {
			trust = workingTrust
		}
		var err error
		commit, err = hooks.prepareCommit(planCtx, trust)
		if err != nil {
			return nil, err
		}
		if commit == nil {
			return nil, approval.ErrNotApplied
		}
	}
	return &BatchPlan{
		commit:        commit,
		layoutRestore: layoutRestore,
		items:         items,
		entries:       entries,
		skipped:       skipped,
		summary:       FormatBatchSummary(l, entries),
		digest:        BatchDigest(entries, extraDigest),
		decisionClass: batchClass,
		sensitive:     anySensitive,
		initialTrust:  initialTrust,
		workingTrust:  workingTrust,
		trustChanged:  trustChanged,
	}, nil
}

// ApplyBatch revalidates the entire approval before invoking exactly one writer.
func ApplyBatch(ctx context.Context, req BatchRequest, l i18n.Lang, hooks BatchHooks, prepared *BatchPlan, wantSummary, wantDigest string) (string, error) {
	fresh, err := PrepareBatch(ctx, req, l, hooks)
	if err != nil {
		return "", fmt.Errorf("%w: validate the approved batch against current state: %v", approval.ErrNotApplied, err)
	}
	if len(fresh.entries) == 0 || fresh.summary != wantSummary || fresh.digest != wantDigest || (prepared != nil && len(fresh.items) != len(prepared.items)) {
		return "", approval.ErrStale
	}
	var receipts map[string]string
	switch {
	case fresh.commit != nil:
		// A layout inverse is tied to the original proposal's generated revision.
		commit := fresh.commit
		if prepared != nil && prepared.layoutRestore != nil {
			commit = prepared.commit
		}
		receipts, err = commit(ctx)
	case fresh.trustChanged:
		err = hooks.applyTrust(ctx, fresh.initialTrust, fresh.workingTrust)
	case len(fresh.items) == 1:
		item := fresh.items[0]
		if prepared != nil && prepared.items[0].applyChecksProposal {
			item = prepared.items[0]
		}
		var text string
		text, err = item.apply(ctx)
		receipts = map[string]string{item.entry.key: text}
	default:
		return "", approval.ErrNotApplied
	}
	if err != nil {
		return "", err
	}
	results := make([]string, 0, len(fresh.items))
	for _, it := range fresh.items {
		if it.trustStep != nil {
			results = append(results, it.trustStep.AppliedText())
		} else {
			results = append(results, receipts[it.entry.key])
		}
	}
	return FormatBatchAppliedResult(results, fresh.skipped), nil
}

// RunBatch validates req, asks for one approval and commits the approved batch.
func RunBatch(
	ctx context.Context,
	h approvalHost,
	call assistantwire.ToolCall,
	req BatchRequest,
	l i18n.Lang,
	cardID string,
	wait time.Duration,
	hooks BatchHooks,
	buildDurable func(card proto.Interaction, replacement, denied, unanswered string, plan *BatchPlan) *approval.Durable,
) proto.ToolResult {
	ctx = settingcard.With(ctx, req.Reason(), req.UserQuote())
	plan, err := PrepareBatch(ctx, req, l, hooks)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	if plan.Empty() {
		return proto.TextResult(plan.NoopResult(), false)
	}
	now := time.Now().UTC()
	replacement := call.MachineID + "\x00" + call.SessionID + "\x00setting\x00" + plan.ReplacementKey()
	footer := settingcard.Text(ctx, l, plan.FooterTitle(l), plan.FooterKeys(), plan.DecisionClass(), plan.Sensitive())
	card := proto.Interaction{
		ID:            cardID,
		MachineID:     call.MachineID,
		SessionID:     call.SessionID,
		Kind:          proto.IxPermission,
		ToolName:      ToolName,
		Summary:       plan.Summary() + footer,
		ToolInput:     batchCardToolInput(plan.entries, footer),
		SessionTitle:  "Persona",
		DecisionClass: plan.DecisionClass(),
		CreatedAt:     now,
		ExpiresAt:     now.Add(wait),
	}
	deniedText := "The user declined the change: nothing changed."
	unansweredText := prompts.RenderSettingUnanswered()
	var durable *approval.Durable
	if buildDurable != nil {
		durable = buildDurable(card, replacement, deniedText, unansweredText, plan)
	}
	op := approval.Operation{
		LayoutRestore: plan.layoutRestore,
		Replacement:   replacement,
		Denied:        deniedText,
		Unanswered:    unansweredText,
		Durable:       durable,
		Apply: func(ctx context.Context, _ proto.Resolution) (string, error) {
			return ApplyBatch(ctx, req, l, hooks, plan, plan.Summary(), plan.Digest())
		},
	}
	text, err := Confirm(ctx, h, card, op)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(text, false)
}

type batchDurableWire struct {
	Changes   []batchDurableItemWire `json:"changes"`
	Reason    string                 `json:"reason,omitempty"`
	UserQuote string                 `json:"user_quote,omitempty"`
}

type batchDurableItemWire struct {
	Action  string          `json:"action"`
	Setting string          `json:"setting"`
	Value   json.RawMessage `json:"value,omitempty"`
}

// MarshalBatchDurable encodes req for durable prepared-approval storage using "setting" instead of
// nested "key" so credential-key checks continue to inspect nested values strictly without rejecting
// setting names.
func MarshalBatchDurable(req BatchRequest) (json.RawMessage, error) {
	items := make([]batchDurableItemWire, 0, len(req.changes))
	for _, c := range req.changes {
		items = append(items, batchDurableItemWire{Action: c.action, Setting: c.key, Value: c.value})
	}
	return json.Marshal(batchDurableWire{Changes: items, Reason: req.reason, UserQuote: req.userQuote})
}

// ParseBatchDurable decodes a durable batch envelope back into a validated BatchRequest.
func ParseBatchDurable(raw json.RawMessage) (BatchRequest, error) {
	var w batchDurableWire
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return BatchRequest{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return BatchRequest{}, errors.New("expected a single JSON object")
	}
	items := make([]batchItemWire, 0, len(w.Changes))
	for _, c := range w.Changes {
		items = append(items, batchItemWire{Action: c.Action, Key: c.Setting, Value: c.Value})
	}
	rebuilt, err := json.Marshal(struct {
		Changes   []batchItemWire `json:"changes"`
		Reason    string          `json:"reason,omitempty"`
		UserQuote string          `json:"user_quote,omitempty"`
	}{Changes: items, Reason: w.Reason, UserQuote: w.UserQuote})
	if err != nil {
		return BatchRequest{}, err
	}
	req, isBatch, err := ParseBatchRequest(rebuilt)
	if err != nil || !isBatch {
		return BatchRequest{}, fmt.Errorf("invalid durable batch: %w", err)
	}
	return req, nil
}

type batchTopWire struct {
	Action    string          `json:"action"`
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	ID        string          `json:"id"`
	Scope     string          `json:"scope"`
	Target    string          `json:"target"`
	Category  string          `json:"category"`
	Query     string          `json:"query"`
	Changes   json.RawMessage `json:"changes"`
	Reason    string          `json:"reason"`
	UserQuote string          `json:"user_quote"`
}

type batchItemWire struct {
	Action string          `json:"action"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
	ID     string          `json:"id"`
}

// ParseBatchRequest detects and validates a batch persona_settings request.
// When neither changes nor action="batch" is present, it returns isBatch=false so single-item calls
// keep their exact existing decoding path.
func ParseBatchRequest(args json.RawMessage) (BatchRequest, bool, error) {
	if len(bytes.TrimSpace(args)) == 0 {
		return BatchRequest{}, false, nil
	}
	var probe batchTopWire
	if err := json.Unmarshal(args, &probe); err != nil {
		return BatchRequest{}, false, err
	}
	action := strings.TrimSpace(probe.Action)
	hasChanges := probe.Changes != nil
	if !hasChanges && action != BatchAction {
		return BatchRequest{}, false, nil
	}
	var strict batchTopWire
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&strict); err != nil {
		return BatchRequest{}, true, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return BatchRequest{}, true, errors.New("expected a single JSON object")
	}
	if action != "" && action != BatchAction {
		return BatchRequest{}, true, fmt.Errorf("changes cannot be combined with action %q", action)
	}
	if strings.TrimSpace(strict.Key) != "" || len(bytes.TrimSpace(strict.Value)) > 0 || strings.TrimSpace(strict.ID) != "" ||
		strings.TrimSpace(strict.Scope) != "" || strings.TrimSpace(strict.Target) != "" ||
		strings.TrimSpace(strict.Category) != "" || strings.TrimSpace(strict.Query) != "" {
		return BatchRequest{}, true, errors.New("batch changes cannot be combined with single-item fields (key, value, id, scope, target, category, query)")
	}
	trimmedChanges := bytes.TrimSpace(strict.Changes)
	if len(trimmedChanges) == 0 || bytes.Equal(trimmedChanges, []byte("null")) {
		return BatchRequest{}, true, errors.New("changes must be a non-empty array")
	}
	var rawItems []json.RawMessage
	if err := json.Unmarshal(trimmedChanges, &rawItems); err != nil {
		return BatchRequest{}, true, fmt.Errorf("changes must be an array: %w", err)
	}
	if len(rawItems) == 0 {
		return BatchRequest{}, true, errors.New("changes must contain at least one change")
	}
	if len(rawItems) > MaxBatchChanges {
		return BatchRequest{}, true, fmt.Errorf("changes may contain at most %d items", MaxBatchChanges)
	}
	parsed := make([]BatchChange, 0, len(rawItems))
	for i, rawItem := range rawItems {
		var item batchItemWire
		itemDec := json.NewDecoder(bytes.NewReader(rawItem))
		itemDec.DisallowUnknownFields()
		if err := itemDec.Decode(&item); err != nil {
			return BatchRequest{}, true, fmt.Errorf("change #%d: %w", i+1, err)
		}
		if _, err := itemDec.Token(); !errors.Is(err, io.EOF) {
			return BatchRequest{}, true, fmt.Errorf("change #%d: expected a single JSON object", i+1)
		}
		itemAction := strings.TrimSpace(item.Action)
		if itemAction != "set" && itemAction != "add" && itemAction != "remove" {
			return BatchRequest{}, true, fmt.Errorf("change #%d: action must be set, add, or remove (got %q)", i+1, item.Action)
		}
		itemKey := strings.TrimSpace(item.Key)
		if itemKey == "" {
			return BatchRequest{}, true, fmt.Errorf("change #%d: key must be non-empty", i+1)
		}
		val := json.RawMessage(bytes.TrimSpace(item.Value))
		if itemAction == "remove" && len(val) == 0 && item.ID != "" {
			val, _ = json.Marshal(item.ID)
		}
		canonical, err := canonicalJSONValue(val)
		if err != nil {
			return BatchRequest{}, true, fmt.Errorf("change #%d (%s): invalid value JSON: %w", i+1, itemKey, err)
		}
		parsed = append(parsed, BatchChange{
			index:          i + 1,
			action:         itemAction,
			key:            itemKey,
			value:          val,
			canonicalValue: canonical,
		})
	}
	return BatchRequest{
		changes:   parsed,
		reason:    strict.Reason,
		userQuote: strict.UserQuote,
		raw:       slices.Clone(args),
	}, true, nil
}

func canonicalJSONValue(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", nil
	}
	var decoded any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&decoded); err != nil {
		return "", err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("trailing JSON data")
	}
	out, err := json.Marshal(decoded)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// BatchConflictGroup maps alias or coupled setting keys onto a shared conflict group so a single
// batch cannot silently clobber itself with contradictory updates to the same underlying setting.
func BatchConflictGroup(key string) string {
	switch key {
	case "assistant.recording_days", "assistant.recording_audio_days":
		return "assistant.recording_audio_days"
	case "assistant.auto_supervision_messages", "assistant.auto_supervision_mode":
		return "assistant.auto_supervision_mode"
	case "assistant.agent_cards_to_owner", "assistant.agent_card_supervision":
		return "assistant.agent_card_supervision"
	case DeliveryGateKey, DoneNeedsDeliveryKey:
		return DeliveryGateKey
	default:
		return key
	}
}

// BatchTitle renders the localized short title for a batch approval card footer.
func BatchTitle(l i18n.Lang, count int) string {
	return i18n.T(l, "assistant-settings_tool.batch_title", i18n.Args{"count": count})
}

// FormatBatchSummary renders the numbered multi-item diff summary for the approval card.
func FormatBatchSummary(l i18n.Lang, entries []BatchCardEntry) string {
	if len(entries) == 1 {
		return entries[0].summary
	}
	var b strings.Builder
	b.WriteString(i18n.T(l, "assistant-settings_tool.batch_header", i18n.Args{"count": len(entries)}))
	for i, e := range entries {
		b.WriteByte('\n')
		line := strings.ReplaceAll(strings.TrimSpace(e.summary), "\n", "\n   ")
		fmt.Fprintf(&b, "%d. %s", i+1, line)
	}
	return b.String()
}

// BatchKeysSummary returns unique setting keys in first-seen order joined by ", ".
func BatchKeysSummary(entries []BatchCardEntry) string {
	seen := make(map[string]bool, len(entries))
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		if !seen[e.key] {
			seen[e.key] = true
			keys = append(keys, e.key)
		}
	}
	return strings.Join(keys, ", ")
}

// BatchReplacementSuffix returns unique sorted setting keys joined by "," for card replacement grouping.
func BatchReplacementSuffix(entries []BatchCardEntry) string {
	seen := make(map[string]bool, len(entries))
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		if !seen[e.key] {
			seen[e.key] = true
			keys = append(keys, e.key)
		}
	}
	slices.Sort(keys)
	return strings.Join(keys, ",")
}

// BatchDigest returns an exact SHA-256 fingerprint covering every effective entry in order and any extra state digest.
func BatchDigest(entries []BatchCardEntry, extraDigest string) string {
	h := sha256.New()
	write := func(s string) {
		fmt.Fprintf(h, "%d:%s\n", len(s), s)
	}
	write(fmt.Sprintf("%d", len(entries)))
	for _, e := range entries {
		write(e.key)
		write(e.action)
		write(e.digest)
	}
	if extraDigest != "" {
		write(extraDigest)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// BatchCardToolInput builds the structured, redacted ToolInput payload for a batch persona_settings card.
func BatchCardToolInput(entries []BatchCardEntry) json.RawMessage {
	return batchCardToolInput(entries, "")
}

func batchCardToolInput(entries []BatchCardEntry, footer string) json.RawMessage {
	if len(entries) == 1 {
		e := entries[0]
		p := e.preview
		if p != nil && p.diff != nil && !e.sensitive {
			p = WithCardDiff(p, p.diff, footer)
		}
		return CardToolInput(ToolName, e.key, e.title, e.action, e.value, p, e.sensitive)
	}
	var diff CardDiff
	var sensitive bool
	items := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		sensitive = sensitive || e.sensitive
		item := cardToolInputPayload(e.key, e.title, e.action, e.value, e.preview, e.sensitive)
		delete(item, "settings_diff") // The preview covers the complete batch at the top level.
		items = append(items, item)
		if e.preview != nil && e.preview.diff != nil && !e.sensitive {
			diff.Version, diff.Labels = e.preview.diff.Version, e.preview.diff.Labels
			diff.Groups = append(diff.Groups, e.preview.diff.Groups...)
		} else {
			diff.Groups = append(diff.Groups, CardDiffGroup{Title: e.title, Note: e.summary})
		}
	}
	payload := map[string]any{
		"action":  BatchAction,
		"count":   len(items),
		"changes": items,
	}
	if !sensitive && diff.Version != 0 {
		diff.Context = strings.TrimSpace(footer)
		if data := cardDiffJSON(&diff); data != nil {
			payload["settings_diff"] = data
		}
	}
	shown, _ := json.Marshal(payload)
	return shown
}

// FormatBatchAppliedResult renders the post-approval tool output for an applied batch.
func FormatBatchAppliedResult(results, skipped []string) string {
	var b strings.Builder
	if len(results) == 1 {
		b.WriteString(results[0])
	} else {
		fmt.Fprintf(&b, "Applied %d setting changes:", len(results))
		for i, r := range results {
			fmt.Fprintf(&b, "\n%d. %s", i+1, strings.TrimSpace(r))
		}
	}
	if len(skipped) > 0 {
		b.WriteString("\nUnchanged (skipped):")
		for _, s := range skipped {
			fmt.Fprintf(&b, "\n- %s", strings.TrimSpace(s))
		}
	}
	return b.String()
}

// FormatBatchNoopResult renders the tool output when every change in a validated batch was already unchanged.
func FormatBatchNoopResult(skipped []string) string {
	if len(skipped) == 0 {
		return "All requested settings are already unchanged; no approval card was needed."
	}
	var b strings.Builder
	b.WriteString("No settings changed (all requested items are already unchanged or cancelled out):")
	for _, s := range skipped {
		fmt.Fprintf(&b, "\n- %s", strings.TrimSpace(s))
	}
	return b.String()
}
