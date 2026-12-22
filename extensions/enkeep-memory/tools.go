package main

// The connector "enkeep"'s tools. Reads (tools.list, capability tools): how far the reruns got, the seeds, what a
// resettle or a seed import would do. Writes (actions.list, capability actions, run by actions.do once the hub's gate let
// them through): queue days to be digested again with the current daily prompt, apply a resettle, import seeds, mark
// entries wrong. A rerun is a one-off operation, not a setting: it reads the user's own sources again inside the
// extension, sends nothing anywhere and deletes nothing; what it finds goes through the same thresholds and review as
// any day's, and each day runs once per prompt, so asking twice does nothing more. rerun_range (the setting) works as
// before. enkeep_resettle settles every entry's status again on the real active days (curate/resettle.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	exits "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

// toolWait is how long a tool that changes the state waits for the store's lock before it says a pass is running
// (or, enkeep_mark_wrong, queues its marks): the hub gives up on a tool call after a while, a daily pass holds the
// lock for tens of minutes.
var toolWait = 5 * time.Second // a variable for tests

// busy turns curate.ErrBusy into what the caller is told: which pass runs, and to call again when it is over.
func (a *app) busy(err error) error {
	if !errors.Is(err, curate.ErrBusy) {
		return err
	}
	what := "a curation pass"
	if r := a.runningNow(); r != "" {
		what = r
	}
	return fmt.Errorf("busy: %s is running and holds the state; call again when it is over (enkeep_rerun_status shows it)", what)
}

// runningNow is the pass this process runs, "" when none.
func (a *app) runningNow() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running
}

// connectorID is the manifest's connector id. The hub keeps only the tools whose names start with it and "_"
// (connector.owned), so the tools are enkeep_*.
const connectorID = "enkeep"

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

// The connector's tools, split as the hub reads them (Persona #13532/#13586, docs/extensions/extensions.md "Memory
// sources"): readTools are tools.list's, read-only, answered by tools.call; writeTools are actions.list's, run by
// actions.do only once the hub's gate let them through (a card on the user's phone unless a connector_gate rule
// allows it). Since the extension declares memory_sources, the hub does not offer the read tools in the assistant's
// conversations (it reads memory.entries itself and recalls with decisions_query); coding Agents get them through
// agent_tools. There is no recall tool: the entries reach every scene through memory.entries only.
var readTools = []tool{
	{Name: "enkeep_rerun_status", Description: "Show how far enkeep memory's reruns got: the days queued (by enkeep_rerun " +
		"or the rerun_range setting), which are done with the current prompt, which are waiting, what is running now, " +
		"and whether the passes wait for the model or the assistant's computer; also the model route (calls per model, " +
		"fallbacks and why) and what memory.entries answers the hub (entries, active, standing, tagged, time). Read-only.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "enkeep_resettle_preview", Description: "Report what settling every enkeep memory entry's status (candidate, " +
		"stable, shifting, dormant, retired) again as of today would change, counting only the days the extraction really " +
		"read with the model: the counts before and after and the stable entries per facet. Read-only: enkeep_resettle " +
		"(a write, confirmed on the phone) applies it.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "enkeep_seed_status", Description: "Show enkeep memory's seeds: whether seeds are on as a source, the seed " +
		"entries by source and status (a candidate waits for the user's own records to bear it out), by facet, how many " +
		"reach the exits now, the curator's own entries a seed confirmed, and every import written. Read-only.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "enkeep_seed_preview", Description: "Preview importing the user's own profile and rules confirmed elsewhere " +
		"(another memory, a notes file, a profile platform) as enkeep memory seeds: how many items would be new, merged " +
		"with an entry the curator has, updated, the same as before, or skipped and why. Writes nothing; enkeep_seed_import " +
		"(a write, confirmed on the phone) imports the same arguments. " + seedFormat,
		InputSchema: seedSchema()},
	{Name: "enkeep_overview_status", Description: "Show enkeep memory's periodic cross-event overview: its patterns per " +
		"facet by lifecycle (core_stable, scoped, candidate, drifting, era_closed, retired), the last weekly and monthly " +
		"passes (model calls, what they made or moved), the forward checks (the patterns predicting a week's real choices " +
		"against the scattered entries and no memory), the last blind spot check, the weekly report's push, and how many " +
		"overview entries memory.entries answers. Optional from/to (YYYY-MM-DD) also report per-contract violation " +
		"recurrences (including unabsorbed Fast-Path hot-slot entries) and rate per 100 ask/decision cards in that window; " +
		"optional query filters contracts by substring or ID. Read-only.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"from":  map[string]any{"type": "string", "pattern": `^\d{4}-\d{2}-\d{2}$`, "description": "optional window start YYYY-MM-DD for per-contract violation readings"},
			"to":    map[string]any{"type": "string", "pattern": `^\d{4}-\d{2}-\d{2}$`, "description": "optional window end YYYY-MM-DD for per-contract violation readings"},
			"query": map[string]any{"type": "string", "description": "optional substring or contract ID filter for violation readings"},
		}}},
	{Name: "enkeep_rule_list", Description: "List managed rulebooks configured on the hub, or list active/archived/review-due " +
		"rules and budget status for one rulebook directly from the hub assistant_entries ledger. Read-only.",
		InputSchema: ruleListSchema()},
	{Name: "enkeep_rulebook_render", Description: "Deterministically group, sort, and render a managed rulebook's active " +
		"rules (and optional archived history) into Markdown along with exact line/byte budget counts and SHA-256 digest. Read-only.",
		InputSchema: rulebookRenderSchema()},
	{Name: "enkeep_tension_brief", Description: "Assemble an unresolved decision tension brief (<=1536 bytes, zero summary " +
		"fields) with active contested conflict pairs, Contract 1 evidence gaps, and at most two difference-first gated " +
		"historical analogies with mismatch_risk and paired derived rulers. Read-only; returns disabled when stance_v2_mode is off.",
		InputSchema: tensionBriefToolSchema()},
}

var writeTools = []tool{
	{Name: "enkeep_rerun", Description: "Queue past days to be read again with enkeep memory's current extraction prompt " +
		"(for example after the model was down or the prompt changed). A write: the hub confirms it on the user's phone " +
		"unless its rules allow it. Days run one at a time in the background, each at most once per prompt version; days " +
		"already read with the current prompt are skipped. At most 31 days per call, only days before today. force: true " +
		"reads the days again even if already read with the current prompt (for a day that lost a unit or split leaf to " +
		"a model refusal/error, or after a switch changed what is kept); units and split sub-batches read before reuse " +
		"their stored answers (including stored answers from earlier prompt versions, keeping their original prompt " +
		"marker), which are checked again without a model call, and only never-answered leaves call the model (omit " +
		"force to re-extract an older-prompt day with the newer prompt). Clear rerun_range first for any target day " +
		"covered by it: forced replays of earlier-prompt answers do not stamp the current prompt marker, so a leftover " +
		"rerun_range would re-extract those days in full after restart. Returns what was queued; enkeep_rerun_status " +
		"(coding Agents) shows progress.",
		InputSchema: map[string]any{"type": "object", "required": []string{"from", "to"}, "properties": map[string]any{
			"from":  map[string]any{"type": "string", "pattern": `^\d{4}-\d{2}-\d{2}$`, "description": "first day, YYYY-MM-DD"},
			"to":    map[string]any{"type": "string", "pattern": `^\d{4}-\d{2}-\d{2}$`, "description": "last day, YYYY-MM-DD, before today"},
			"force": map[string]any{"type": "boolean", "default": false, "description": "replay stored answers (including earlier prompt versions) and only call the model for missing/refused parts; omit to re-extract with a newer prompt"},
		}}},
	{Name: "enkeep_resettle", Description: "Settle every enkeep memory entry's status (candidate, stable, shifting, dormant, " +
		"retired) again as of today, counting only the days the extraction really read with the model, and apply it. A " +
		"write: the hub confirms it on the user's phone unless its rules allow it. Use it to repair statuses after reruns " +
		"(enkeep_resettle_preview says what it would change). Idempotent: a second call moves nothing. Deletes nothing.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "enkeep_seed_import", Description: "Import the user's own profile, rules, guardrails, and person notes " +
		"into enkeep memory using the v0.5 two-tier trust protocol (user_confirmed vs hypothesis). A write: the hub " +
		"confirms it on the user's phone unless its rules allow it; enkeep_seed_preview previews the same arguments. " +
		"user_confirmed rules/guardrails enter the rule ledger directly as Active/Hard and non-sensitive facts enter " +
		"Stable; hypothesis items stay proposed (0 standing injection) until the user confirms them or user evidence " +
		"bears them out. Sensitive items are tagged and scene-gated; items containing credentials are always rejected. " + seedFormat,
		InputSchema: seedSchema()},
	{Name: "enkeep_mark_wrong", Description: "Mark enkeep memory entries wrong, for example an entry in the context that " +
		"is not the user's rule (a task prompt, a relay or a test prompt taken for the user's words). A write: the hub " +
		"confirms it on the user's phone unless its rules allow it. The entries leave every exit and memory.entries at once " +
		"and stay as counter-examples, recorded as marked by the assistant with the reason; the user can mark them right " +
		"on the enkeep memory page to bring them back. Give entry ids as the context or decisions_query shows them " +
		"(memory-extension:<id>, or the bare id). Deletes nothing.",
		InputSchema: map[string]any{"type": "object", "required": []string{"ids", "reason"}, "properties": map[string]any{
			"ids":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "1 to 20 entry ids (memory-extension:<id> or <id>)"},
			"reason": map[string]any{"type": "string", "description": "why the entries are wrong (at most 300 characters)"},
		}}},
	{Name: "enkeep_overview_run", Description: "Run a pass of enkeep memory's periodic cross-event overview now, in the " +
		"background: weekly (the week's cross-event synthesis, period YYYY-Www), monthly (consolidation and drift, period " +
		"YYYY-MM), backtest (patterns built only from what came before the week YYYY-Www, checked against its real choices; " +
		"the kept patterns are not changed), audit (a model's blind spot check of up to 30 used patterns, kept for the user " +
		"to go over), or report (send the weekly report of week YYYY-Www again, its short summary to the user's phone, when " +
		"its push failed). A write: the hub confirms it on the user's phone unless its rules allow it. Uses Claude models " +
		"only, within the extension's shared limit of calls. enkeep_overview_status (coding Agents) shows the result.",
		InputSchema: map[string]any{"type": "object", "required": []string{"kind"}, "properties": map[string]any{
			"kind":   map[string]any{"type": "string", "enum": []string{"weekly", "monthly", "backtest", "audit", "report"}},
			"period": map[string]any{"type": "string", "pattern": `^\d{4}-(W\d{2}|\d{2})$`, "description": "YYYY-Www for weekly, backtest and report; YYYY-MM for monthly; not used by audit"},
		}}},
	{Name: "enkeep_people_manage", Description: "Manage enkeep memory's Focus Roster, person aliases, plugin-local " +
		"contacts, and Knowledge Base person-page writeback: list (show Focus Roster and KB delivery status), focus " +
		"(promote a contact into Focus), unfocus (exclude a contact from Focus), alias (bind or remove an alias/nickname), " +
		"create_local (create a plugin-local Focus contact for someone not yet in the KB), sync (refresh Focus tiers and " +
		"write/propose Focus person_card profiles to KB person pages with WAL/readback), or undo (undo a person_card " +
		"writeback). A write: the hub confirms it on the user's phone unless its rules allow it.",
		InputSchema: peopleManageSchema()},
	{Name: "enkeep_rule_upsert", Description: "Add, update, or consolidate a rule inside a hub-managed rulebook with " +
		"credential interception, three-tier deduplication and conflict detection, automatic supersede chaining, hard " +
		"section/global line and byte budget validation, and optimistic-lock hub writes. A write: the hub confirms it " +
		"through its connector gate unless allowed for the caller.",
		InputSchema: ruleUpsertSchema()},
	{Name: "enkeep_rule_retire", Description: "Retire (status=superseded) or withdraw (status=wrong) one or more active " +
		"rules inside a hub-managed rulebook, moving them out of the active view into archived history without deleting " +
		"ledger records. A write: the hub confirms it through its connector gate unless allowed for the caller.",
		InputSchema: ruleRetireSchema()},
	{Name: "enkeep_rule_import", Description: "Batch-import up to 200 rules idempotently into a hub-managed rulebook in " +
		"one call, running credential interception, three-tier deduplication, hard section/global line and byte budget " +
		"validation, and optimistic-lock hub writes (unchanged rules skip as noop). A write: the hub confirms it once " +
		"through its connector gate unless allowed for the caller.",
		InputSchema: ruleImportSchema()},
}

// overviewArgs checks enkeep_overview_run's arguments: the pass's kind and its period.
func overviewArgs(raw json.RawMessage) (kind, period string, err error) {
	var in struct {
		Kind   string `json:"kind"`
		Period string `json:"period"`
	}
	if err := strictDecode(raw, &in); err != nil {
		return "", "", err
	}
	period = strings.TrimSpace(in.Period)
	week := func() error {
		if _, err := curate.WeekDays(period); err != nil || !strings.Contains(period, "-W") {
			return errors.New("period is a week, YYYY-Www")
		}
		return nil
	}
	switch in.Kind {
	case "weekly":
		return kindOverview, period, week()
	case "backtest":
		return kindBacktest, period, week()
	case "report":
		return "report", period, week()
	case "monthly":
		if _, err := time.Parse("2006-01", period); err != nil {
			return "", "", errors.New("period is a month, YYYY-MM")
		}
		return kindOverviewMonth, period, nil
	case "audit":
		return kindAudit, time.Now().UTC().Format("2006-01-02T15:04"), nil
	}
	return "", "", errors.New("kind is weekly, monthly, backtest, audit or report")
}

// seedFormat is the seeds' general format, in both seed tools' descriptions.
const seedFormat = "Arguments: a source name and items {id, kind (rule | guardrail | preference | fact | person_note), " +
	"text, trust_level (user_confirmed | hypothesis, default user_confirmed), confirmed (YYYY-MM-DD; required for " +
	"user_confirmed), and optionally facet, hard, category, scope (global | project:<name> | runtime:<name>), " +
	"domain (work | life), effective, expiring (recent | role), sensitive, portrait_dim, target_person, provenance}, at most 500."

// seedSchema is both seed tools' input schema.
func seedSchema() map[string]any {
	return map[string]any{"type": "object", "required": []string{"source", "items"}, "properties": map[string]any{
		"source": map[string]any{"type": "string", "description": "a short name of the source, without spaces or slashes (e.g. enkeep)"},
		"items": map[string]any{"type": "array", "description": "at most 500 items", "items": map[string]any{"type": "object",
			"required": []string{"id", "kind", "text"}, "properties": map[string]any{
				"id":            map[string]any{"type": "string"},
				"kind":          map[string]any{"type": "string", "enum": []string{"rule", "guardrail", "preference", "fact", "person_note"}},
				"text":          map[string]any{"type": "string"},
				"confirmed":     map[string]any{"type": "string", "description": "YYYY-MM-DD; required when trust_level is user_confirmed"},
				"trust_level":   map[string]any{"type": "string", "enum": []string{entry.SeedTrustUserConfirmed, entry.SeedTrustHypothesis}, "default": entry.SeedTrustUserConfirmed},
				"facet":         map[string]any{"type": "string", "enum": []string{"interaction", "tools", "judgement", "workflow", "world", "persona", "people"}},
				"hard":          map[string]any{"type": "boolean"},
				"category":      map[string]any{"type": "string"},
				"scope":         map[string]any{"type": "string"},
				"domain":        map[string]any{"type": "string", "enum": []string{"work", "life"}},
				"effective":     map[string]any{"type": "string"},
				"expiring":      map[string]any{"type": "string", "enum": []string{"recent", "role"}},
				"sensitive":     map[string]any{"type": "string"},
				"portrait_dim":  map[string]any{"type": "string", "enum": slices.Clone(entry.PortraitDimensions)},
				"target_person": map[string]any{"type": "string", "description": "target person id or alias when kind is person_note"},
				"provenance":    map[string]any{"type": "string", "description": "optional provenance label (e.g. notes/rules.md#L12)"},
			}}},
	}}
}

// peopleManageSchema is enkeep_people_manage's JSON schema.
func peopleManageSchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []string{"action"},
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"list", "focus", "unfocus", "alias", "create_local", "sync", "undo"},
				"description": "operation to perform",
			},
			"person":     map[string]any{"type": "string", "description": "person id (person:<id>), name, or bound alias (for focus, unfocus, alias, or optional undo target)"},
			"name":       map[string]any{"type": "string", "description": "display name (required for create_local; optional for focus/unfocus)"},
			"alias":      map[string]any{"type": "string", "description": "single alias to add or remove when action=alias"},
			"aliases":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "aliases to add/remove (alias) or attach to a new local person (create_local)"},
			"remove":     map[string]any{"type": "boolean", "default": false, "description": "when action=alias, remove alias(es) instead of adding"},
			"applied_id": map[string]any{"type": "string", "description": "specific Applied ID (A-…) to undo when action=undo; defaults to latest person_card writeback"},
			"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "max contacts to display when action=list (default 50)"},
		},
	}
}

// allTools are the read tools, then the writes.
func allTools() []tool { return append(slices.Clone(readTools), writeTools...) }

func listed(list []tool, name string) bool {
	return slices.ContainsFunc(list, func(t tool) bool { return t.Name == name })
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var in struct {
		Contribution   string          `json:"contribution"`
		Name           string          `json:"name"`
		Args           json.RawMessage `json:"args"`
		RequestID      string          `json:"request_id"`
		ConversationID string          `json:"conversation_id"`
		CallerSession  string          `json:"caller_session"`
	}
	if len(raw) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		if err := dec.Decode(&in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
		}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	switch method {
	case "status":
		return map[string]any{"state": "ok", "account": "enkeep 记忆"}, nil
	case "tools.list":
		return map[string]any{"tools": readTools}, nil
	case "actions.list":
		return map[string]any{"tools": writeTools}, nil
	case "tools.call":
		if !listed(readTools, in.Name) {
			if listed(writeTools, in.Name) {
				return nil, &ext.Error{Code: "invalid", Message: in.Name + " is a write: the hub runs it through its gate (actions.do)"}
			}
			return nil, &ext.Error{Code: "invalid", Message: "unknown tool " + in.Name}
		}
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		return map[string]any{"text": text}, nil
	case "actions.describe":
		if !listed(writeTools, in.Name) {
			return nil, &ext.Error{Code: "invalid", Message: "unknown action " + in.Name}
		}
		summary, err := a.describe(in.Name, in.Args)
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		return map[string]any{"action": map[string]any{"name": in.Name, "visible": cardVisible}, "summary": summary}, nil
	case "actions.do":
		doneWrite := a.beginWrite()
		defer doneWrite()
		if !listed(writeTools, in.Name) {
			return nil, &ext.Error{Code: "invalid", Message: "unknown action " + in.Name}
		}
		callerSession := strings.TrimSpace(in.ConversationID)
		if callerSession == "" {
			callerSession = strings.TrimSpace(in.CallerSession)
		}
		text, err := a.doOnce(in.RequestID, func() (string, error) {
			return a.callToolWithMeta(ctx, in.Name, in.Args, in.RequestID, callerSession)
		})
		if err != nil {
			return nil, &ext.Error{Code: "invalid", Message: err.Error()}
		}
		return map[string]any{"text": text}, nil
	}
	return nil, ext.UnknownMethod("connector." + method)
}

// cardVisible is who sees what a write does (the card's "谁会看到"): it stays in the user's own memory.
const cardVisible = "只有你：只改你的 enkeep 记忆，不发给任何人"

// doneMost is how many actions.do answers are kept by request id: the hub never sends one again after a timeout, but
// the protocol says a repeated id answers the first result.
const doneMost = 64

type doneWrite struct {
	id, text string
	err      error
}

// doOnce runs a write once per request id (an empty id always runs) and answers a repeated id with its first result.
func (a *app) doOnce(id string, run func() (string, error)) (string, error) {
	if id != "" {
		a.mu.Lock()
		for _, d := range a.done {
			if d.id == id {
				a.mu.Unlock()
				return d.text, d.err
			}
		}
		a.mu.Unlock()
	}
	text, err := run()
	if id != "" {
		a.mu.Lock()
		a.done = append(a.done, doneWrite{id, text, err})
		if len(a.done) > doneMost {
			a.done = a.done[len(a.done)-doneMost:]
		}
		a.mu.Unlock()
	}
	return text, err
}

// describe is a write's card: what it will do, in the user's words, from its checked arguments and the pages'
// snapshot (no network, never the store's lock: a run holds it for tens of minutes). An error refuses the call before
// the user is asked.
func (a *app) describe(name string, raw json.RawMessage) (string, error) {
	switch name {
	case "enkeep_rerun":
		var in struct {
			From, To string
			Force    bool
		}
		if err := strictDecode(raw, &in); err != nil {
			return "", err
		}
		from, to := strings.TrimSpace(in.From), strings.TrimSpace(in.To)
		f, err1 := time.Parse(time.DateOnly, from)
		t, err2 := time.Parse(time.DateOnly, to)
		if err1 != nil || err2 != nil || t.Before(f) {
			return "", errors.New("from and to are days, YYYY-MM-DD, from not after to")
		}
		n := int(t.Sub(f).Hours()/24) + 1
		if n > 31 {
			return "", errors.New("at most 31 days per call")
		}
		s := fmt.Sprintf("enkeep 记忆：用当前提示词重读 %s 到 %s 共 %d 天", from, to, n)
		if in.Force {
			s += "（包括已经用当前提示词读过的天）"
		} else {
			s += "（已经用当前提示词读过的天跳过）"
		}
		return s + "。在扩展里重读你自己的来源，一天一天在后台跑；不发给任何人，不删数据。", nil
	case "enkeep_resettle":
		if err := strictDecode(raw, &struct{}{}); err != nil {
			return "", err
		}
		return "enkeep 记忆：按今天重算所有条目的状态（候选、稳定、在变、较早、退役）并保存，只数模型真正读过的日子。" +
			"不删数据；再算一次不会再动。", nil
	case "enkeep_seed_import":
		in, err := seedArgs(raw)
		if err != nil {
			return "", err
		}
		var confirmedN, hypN int
		for _, it := range in.Items {
			if entry.NormalizeSeedTrustLevel(it.TrustLevel) == entry.SeedTrustHypothesis {
				hypN++
			} else {
				confirmedN++
			}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "enkeep 记忆：从「%s」导入 %d 条种子（已确认 %d 条、历史假设 %d 条）。已确认的规则/边界直接入账生效，历史假设仅进待确认不常驻；带凭据的永不导入。",
			in.Source, len(in.Items), confirmedN, hypN)
		for i, it := range in.Items {
			if i == 5 {
				fmt.Fprintf(&b, "\n…另外 %d 条", len(in.Items)-5)
				break
			}
			tl := entry.NormalizeSeedTrustLevel(it.TrustLevel)
			fmt.Fprintf(&b, "\n- [%s/%s] %s", it.Kind, tl, cut(it.Text, 72))
		}
		return b.String(), nil
	case "enkeep_people_manage":
		in, err := peopleManageArgs(raw)
		if err != nil {
			return "", err
		}
		switch in.Action {
		case "list":
			return "enkeep 记忆：查看重点人物画像名单（Focus Roster）、别名与知识库人物页写回状态。不改数据。", nil
		case "focus":
			return fmt.Sprintf("enkeep 记忆：将「%s」加入重点人物画像名单（Focus Roster）。", in.Person), nil
		case "unfocus":
			return fmt.Sprintf("enkeep 记忆：将「%s」移出重点人物画像名单（Focus Roster），不再自动为其写回人物页。", in.Person), nil
		case "alias":
			op := "绑定"
			if in.Remove {
				op = "移除"
			}
			return fmt.Sprintf("enkeep 记忆：为「%s」%s别名：%s。", in.Person, op, strings.Join(in.allAliases(), "、")), nil
		case "create_local":
			s := fmt.Sprintf("enkeep 记忆：新建插件内重点联系人「%s」（不写知识库，仅在插件与私密画像召回中使用）", in.Name)
			if as := in.allAliases(); len(as) > 0 {
				s += "，别名：" + strings.Join(as, "、")
			}
			return s + "。", nil
		case "sync":
			return "enkeep 记忆：刷新重点人物名单并同步人物画像到知识库人物页（四分区写回，带 WAL、回读校验与 1 键撤销）。", nil
		case "undo":
			if in.AppliedID != "" {
				return fmt.Sprintf("enkeep 记忆：撤销人物页写回记录 %s。", in.AppliedID), nil
			}
			if in.Person != "" {
				return fmt.Sprintf("enkeep 记忆：撤销「%s」最近一次人物页写回。", in.Person), nil
			}
			return "enkeep 记忆：撤销最近一次人物页写回。", nil
		}
	case "enkeep_overview_run":
		kind, period, err := overviewArgs(raw)
		if err != nil {
			return "", err
		}
		switch kind {
		case kindOverview:
			return "enkeep 记忆：现在跑 " + period + " 的周级跨事总览（从你自己的记录里找跨项目、跨来源反复出现的取舍，只用 Claude 模型，大约 20 次调用）。不发给任何人，不删数据。", nil
		case kindOverviewMonth:
			return "enkeep 记忆：现在跑 " + period + " 的月度巩固（合并重复的模式、重新核对反例、标出在变和已结束的）。不发给任何人，不删数据。", nil
		case kindBacktest:
			return "enkeep 记忆：用 " + period + " 之前的记录建一份临时模式，检验它能不能预测这一周你的真实取舍（和散点条目、不带记忆对比）。不改现有模式，不发给任何人。", nil
		case kindAudit:
			return "enkeep 记忆：让模型盲判抽查最多 30 条在用的跨事模式，结果留给你在插件页上核对。不改模式，不发给任何人。", nil
		}
		return "enkeep 记忆：把 " + period + " 的周报重新推送到你的手机（短摘要，全文在插件页「定期总览」）。", nil
	case "enkeep_mark_wrong":
		ids, reason, err := markArgs(raw)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "enkeep 记忆：把这 %d 条标成错的（理由：%s）。它们马上不再出现在任何地方，作为反例留着，记成助手标的；你可以在 enkeep 记忆页上改回。不删数据。", len(ids), reason)
		var st *store.State
		if s := a.c.Live.Snapshot(); s != nil {
			st = s.State
		}
		for _, id := range ids {
			if st != nil && st.Entries[id] != nil {
				fmt.Fprintf(&b, "\n- %s：%s", id, cut(recall.Line(st.Entries[id]), 80))
				continue
			}
			fmt.Fprintf(&b, "\n- %s", id)
		}
		return b.String(), nil
	case "enkeep_rule_upsert":
		return describeRuleUpsert(raw)
	case "enkeep_rule_retire":
		return describeRuleRetire(raw)
	case "enkeep_rule_import":
		return describeRuleImport(raw)
	}
	return "", errors.New("unknown action " + name)
}

type seedIn struct {
	Source string            `json:"source"`
	Items  []curate.SeedItem `json:"items"`
}

// seedArgs are both seed tools' arguments, checked.
func seedArgs(raw json.RawMessage) (seedIn, error) {
	var in seedIn
	if err := strictDecode(raw, &in); err != nil {
		return in, err
	}
	f := curate.SeedFormat{Source: in.Source, Items: in.Items}
	if err := curate.CheckSeeds(&f); err != nil {
		return in, err
	}
	in.Source, in.Items = f.Source, f.Items
	return in, nil
}

// markArgs are enkeep_mark_wrong's arguments, checked: the ids without their "memory-extension:" or "id:" prefix.
func markArgs(raw json.RawMessage) ([]string, string, error) {
	var in struct {
		IDs    []string `json:"ids"`
		Reason string   `json:"reason"`
	}
	if err := strictDecode(raw, &in); err != nil {
		return nil, "", err
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if len(in.IDs) == 0 || len(in.IDs) > 20 {
		return nil, "", errors.New("ids: 1 to 20 entry ids")
	}
	if in.Reason == "" || len([]rune(in.Reason)) > 300 {
		return nil, "", errors.New("reason: 1 to 300 characters")
	}
	for i, id := range in.IDs {
		id = strings.TrimSpace(id)
		id = strings.TrimPrefix(id, "memory-extension:")
		in.IDs[i] = strings.TrimPrefix(id, "id:")
	}
	return in.IDs, in.Reason, nil
}

func strictDecode(raw json.RawMessage, out any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func (a *app) callTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	return a.callToolWithMeta(ctx, name, raw, "", "")
}

func (a *app) callToolWithMeta(ctx context.Context, name string, raw json.RawMessage, requestID, callerSession string) (string, error) {
	switch name {
	case "enkeep_rule_list":
		return a.ruleListTool(ctx, raw)
	case "enkeep_rulebook_render":
		return a.rulebookRenderTool(ctx, raw)
	case "enkeep_tension_brief":
		return a.tensionBriefTool(ctx, raw)
	case "enkeep_rule_upsert":
		return a.ruleUpsertTool(ctx, raw, requestID, callerSession)
	case "enkeep_rule_retire":
		return a.ruleRetireTool(ctx, raw, requestID, callerSession)
	case "enkeep_rule_import":
		return a.ruleImportTool(ctx, raw, requestID, callerSession)
	case "enkeep_mark_wrong":
		return a.markWrongTool(ctx, raw)
	case "enkeep_people_manage":
		return a.peopleManageTool(ctx, raw)
	case "enkeep_seed_import", "enkeep_seed_preview":
		in, err := seedArgs(raw)
		if err != nil {
			return "", err
		}
		apply := name == "enkeep_seed_import"
		if apply && !entry.On(a.seedSwitches(), entry.K21Seeds) {
			return "", errors.New("seeds are switched off as a source (K21 on the enkeep memory page): nothing imported")
		}
		r, err := a.c.ImportSeeds(ctx, curate.SeedFormat{Source: in.Source, Items: in.Items}, apply, toolWait)
		if err != nil {
			return "", a.busy(err)
		}
		return r.Text(), nil
	case "enkeep_seed_status":
		if err := strictDecode(raw, &struct{}{}); err != nil {
			return "", err
		}
		return a.c.Seeds(exits.Usable).Text(), nil
	case "enkeep_overview_status":
		var in struct {
			From  string `json:"from"`
			To    string `json:"to"`
			Query string `json:"query"`
		}
		if err := strictDecode(raw, &in); err != nil {
			return "", err
		}
		return a.overviewStatusRange(strings.TrimSpace(in.From), strings.TrimSpace(in.To), strings.TrimSpace(in.Query)), nil
	case "enkeep_overview_run":
		kind, period, err := overviewArgs(raw)
		if err != nil {
			return "", err
		}
		if kind == "report" {
			body, err := a.weeklySend(ctx, period, time.Now(), true)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("The weekly report of %s was sent (%d characters): %s", period, len([]rune(body)), body), nil
		}
		if a.ov == nil {
			return "", errors.New("the overview is off: its state could not be read (see the hub's log)")
		}
		if !a.start(context.WithoutCancel(ctx), kind, period) {
			return "", a.busy(curate.ErrBusy)
		}
		return fmt.Sprintf("Started %s %s in the background; enkeep_overview_status shows the result when it is done.", kind, period), nil
	case "enkeep_rerun":
		var in struct {
			From, To string
			Force    bool
		}
		if err := strictDecode(raw, &in); err != nil {
			return "", err
		}
		from, to, today := strings.TrimSpace(in.From), strings.TrimSpace(in.To), a.localDay()
		r, err := a.c.QueueRerunWithin(from, to, today, in.Force, toolWait)
		if errors.Is(err, curate.ErrBusy) {
			return a.queueRerun(from, to, today, in.Force)
		}
		if err != nil {
			return "", err
		}
		var b strings.Builder
		if r.Force {
			fmt.Fprintf(&b, "Queued %d day(s) with force to read again with the current prompt, even if already read with it", len(r.Queued))
		} else {
			fmt.Fprintf(&b, "Queued %d day(s) to read again with the current prompt", len(r.Queued))
		}
		if len(r.Queued) > 0 {
			fmt.Fprintf(&b, ": %s", span(r.Queued))
		}
		b.WriteString(".")
		if len(r.Already) > 0 {
			if r.Force {
				fmt.Fprintf(&b, " Already queued with force, skipped: %s.", span(r.Already))
			} else {
				fmt.Fprintf(&b, " Already done or queued, skipped: %s.", span(r.Already))
			}
		}
		b.WriteString(" They run one at a time in the background; enkeep_rerun_status shows progress.")
		return b.String(), nil
	case "enkeep_rerun_status":
		if err := strictDecode(raw, &struct{}{}); err != nil {
			return "", err
		}
		p := a.c.RerunStatus() // the pages' snapshot: never waits for a run's lock
		var b strings.Builder
		fmt.Fprintf(&b, "Prompt %s: %d day(s) done, %d waiting.", p.Prompt, len(p.Done), len(p.Waiting))
		fmt.Fprintf(&b, " Rerun progress: %d day(s) done, %d left, %d new usable entr(ies) resting on the days read since the batch was queued.",
			len(p.Done), len(p.Waiting)+len(p.Forced), p.Gain)
		if len(p.Waiting) > 0 {
			fmt.Fprintf(&b, " Waiting: %s.", span(p.Waiting))
		}
		if len(p.Forced) > 0 {
			fmt.Fprintf(&b, " Queued with force (read again although already read with this prompt), waiting: %s.", span(p.Forced))
		}
		if pendN, pendF := a.pendingRerunDays(); len(pendN) > 0 || len(pendF) > 0 {
			if len(pendN) > 0 {
				fmt.Fprintf(&b, " Pending queue (joins after current run): %s.", span(pendN))
			}
			if len(pendF) > 0 {
				fmt.Fprintf(&b, " Pending force queue (joins at front after current run): %s.", span(pendF))
			}
		}
		if pr := p.Running; pr != nil {
			fmt.Fprintf(&b, " Running now: %s %s", pr.Kind, pr.Period)
			if pr.Stage != "" {
				fmt.Fprintf(&b, ", %s %d/%d", pr.Stage, pr.Done, pr.Total)
			}
			fmt.Fprintf(&b, ", since %s.", pr.Started.UTC().Format(time.RFC3339))
		} else if running := a.runningNow(); running != "" {
			fmt.Fprintf(&b, " Running now: %s.", running)
		}
		if !p.At.IsZero() {
			fmt.Fprintf(&b, " (State as of %s.)", p.At.UTC().Format(time.RFC3339))
		}
		if p.Paused != "" {
			fmt.Fprintf(&b, " Paused: %s.", p.Paused)
		}
		if a.backgroundPaused() {
			b.WriteString("\nBackground schedule: paused (pause_background=true; online reads, UI, and explicit tools remain available).")
		}
		nowFn := a.c.Now
		if nowFn == nil {
			nowFn = time.Now
		}
		if bo := a.dailyBackoffStatus(nowFn()); bo != "" {
			b.WriteString("\n" + bo)
		}
		if rr := a.readRefusedStatus(); rr != "" {
			b.WriteString("\n" + rr)
		}
		if a.c != nil && a.c.St != nil && a.c.St.Dir != "" {
			probe := curate.ReadDailyProbe(a.c.St.Dir)
			for _, d := range probe.Days {
				fmt.Fprintf(&b, "\nDaily checkpoint: %s stage=%s completed=%d/%d units=%d/%d running=%t graceful_stop=%t replayed=%d resumes=%d updated=%s.",
					d.Day, d.Stage, len(d.CompletedStages), len(curate.DailyStages), d.Done, d.Total, d.RunningKind != "", d.GracefulStop, d.Replayed, d.Resumes, d.LastCheckpointAt)
			}
			fmt.Fprintf(&b, "\nCutover probe: safe_to_cutover=%t estimated_drain_ms=%d.", probe.SafeToCutover, probe.EstimatedDrainMS)
		}
		if cp := a.weeklyCheckpoint(); cp != nil {
			fmt.Fprintf(&b, "\nWeekly checkpoint: %s stage=%s completed=%d/%d model_calls=%d paused=%t updated=%s.",
				cp.Week, cp.Stage, cp.CompletedTopStages(), curate.WeeklyTotalStages, cp.ModelCalls, cp.Paused, cp.UpdatedAt)
		}
		rh := a.runtimeHealth()
		fmt.Fprintf(&b, "\nRuntime health: rss=%dMiB hwm=%dMiB swap=%dMiB heap_alloc=%.1fMiB heap_inuse=%.1fMiB limit=%dMiB gogc=%d state=%.1fMiB events=%.1fMiB archives=%d(%.1fMiB).",
			rh.Sample.VmRSSBytes/memguard.MiB, rh.Sample.VmHWMBytes/memguard.MiB, rh.Sample.VmSwapBytes/memguard.MiB,
			float64(rh.Sample.HeapAllocBytes)/float64(memguard.MiB), float64(rh.Sample.HeapInuseBytes)/float64(memguard.MiB),
			rh.Sample.LimitBytes/memguard.MiB, rh.Sample.GOGC,
			float64(rh.StateBytes)/float64(memguard.MiB), float64(rh.EventsActiveBytes)/float64(memguard.MiB),
			rh.EventsArchiveCount, float64(rh.EventsArchiveBytes)/float64(memguard.MiB))
		if len(rh.Alerts) > 0 {
			msgs := make([]string, len(rh.Alerts))
			for i, al := range rh.Alerts {
				msgs[i] = fmt.Sprintf("[%s] %s", al.Level, al.Message)
			}
			b.WriteString("\nHealth alerts: " + strings.Join(msgs, "; ") + ".")
		}
		for _, l := range p.History {
			b.WriteString("\nSession history: " + l + ".")
		}
		if l := a.recallCounts(); l != "" {
			b.WriteString("\n" + l)
		}
		b.WriteString("\n" + a.modelText())
		b.WriteString("\nMemory source (" + a.memoryReading() + ").")
		if wa := a.wireApplicabilityStatusLine(); wa != "" {
			b.WriteString("\n" + wa)
		}
		if cl := a.claimsCorrectionLogStatusLine(); cl != "" {
			b.WriteString("\n" + cl)
		}
		if diag := a.s3AndRecordingDiag(); diag != "" {
			b.WriteString("\n" + diag)
		}
		return b.String(), nil
	case "enkeep_resettle", "enkeep_resettle_preview":
		if err := strictDecode(raw, &struct{}{}); err != nil {
			return "", err
		}
		r, err := a.c.ResettleWithin(a.localDay(), name == "enkeep_resettle", toolWait)
		if err != nil {
			return "", a.busy(err)
		}
		return resettleText(r), nil
	}
	return "", errors.New("unknown tool " + name)
}

// seedSwitches are the switches as the pages' snapshot has them.
func (a *app) seedSwitches() map[string]entry.SwitchSetting {
	st, _, done := a.c.Read()
	defer done()
	return st.Switches
}

// modelText says the model route and what it counted (docs/model-routes.md).
func (a *app) modelText() string {
	rt := a.currentRoute()
	if rt == nil {
		return "Model route: off (model_route purpose): every call on the model of the extension's purpose in the hub's model settings."
	}
	var b strings.Builder
	primary := strings.Join(rt.Primary, " → ")
	if primary == "" {
		primary = "no primary model"
	}
	fmt.Fprintf(&b, "Model route: %s; fallback above %d estimated tokens %s, else %s", primary, rt.LongAbove, rt.Long, rt.Short)
	if len(rt.Fallback) > 0 {
		fmt.Fprintf(&b, "; then %s", strings.Join(rt.Fallback, " → "))
	}
	b.WriteByte('.')
	if rt.Stats != nil {
		snap := rt.Stats.Snapshot()
		b.WriteString("\n" + snap.Summary())
		today := a.localDay()
		yesterday := today
		if t, err := time.Parse("2006-01-02", today); err == nil {
			yesterday = t.AddDate(0, 0, -1).Format("2006-01-02")
		}
		lines := snap.CostLines(today)
		b.WriteString("\n" + strings.Join(lines, "\n"))
		b.WriteString("\n" + snap.CostLines(yesterday)[0])
	}
	out, waiting, minute := model.Shared().Stats()
	fmt.Fprintf(&b, "\nCall limit: at most %d at once and %d a minute (reruns wait behind the daily and weekly passes); now %d out, %d waiting, %d in the last minute.",
		model.LimitConcurrent, model.LimitPerMinute, out, waiting, minute)
	if l := a.c.LedgerState(); l != "" {
		b.WriteString("\nLedger (assistant.entries.list): " + l + ".")
	}
	return b.String()
}

// localDay is the local day in the curator's time zone.
func (a *app) localDay() string {
	now := time.Now
	loc := time.Local
	if a != nil && a.c != nil {
		if a.c.Now != nil {
			now = a.c.Now
		}
		if a.c.Loc != nil {
			loc = a.c.Loc
		}
	}
	return now().In(loc).Format("2006-01-02")
}

// span says a list of days briefly: "2026-10-29..2026-11-13 (16)" when they follow each other, else the list.
func span(days []string) string {
	if len(days) == 0 {
		return ""
	}
	consecutive := true
	for i := 1; i < len(days); i++ {
		a, _ := time.Parse("2006-01-02", days[i-1])
		if a.AddDate(0, 0, 1).Format("2006-01-02") != days[i] {
			consecutive = false
			break
		}
	}
	if consecutive && len(days) > 2 {
		return fmt.Sprintf("%s..%s (%d)", days[0], days[len(days)-1], len(days))
	}
	return strings.Join(days, ", ")
}

// resettleText says a resettle's result: the five statuses before and after, the stable entries per facet, and what
// moved.
func resettleText(r curate.ResettleReport) string {
	var b strings.Builder
	if r.Applied {
		fmt.Fprintf(&b, "Applied as of %s: %d entr(ies) changed status.", r.AsOf, r.Changed())
	} else {
		fmt.Fprintf(&b, "Dry run as of %s (nothing changed): %d entr(ies) would change status.", r.AsOf, r.Changed())
	}
	fmt.Fprintf(&b, " Active days: %d", r.ActiveDays)
	if len(r.DroppedDays) > 0 {
		fmt.Fprintf(&b, ", not counted (no model output): %s", span(r.DroppedDays))
	}
	b.WriteString(".\nStatus (before → after):")
	for _, s := range []entry.Status{entry.Stable, entry.Candidate, entry.Dormant, entry.Retired, entry.Shifting} {
		fmt.Fprintf(&b, " %s %d → %d;", s, r.Before[s], r.After[s])
	}
	b.WriteString("\nStable per facet (before → after):")
	for _, f := range entry.Facets {
		fmt.Fprintf(&b, " %s %d → %d;", f, r.StableBefore[f], r.StableAfter[f])
	}
	if len(r.Moves) > 0 {
		moves := make([]string, 0, len(r.Moves))
		for m, n := range r.Moves {
			moves = append(moves, fmt.Sprintf("%s %d", m, n))
		}
		sort.Strings(moves)
		b.WriteString("\nMoves: " + strings.Join(moves, ", ") + ".")
	}
	if !r.Applied && r.Changed()+len(r.DroppedDays) > 0 {
		b.WriteString("\nCall again with dry_run false to apply.")
	}
	return b.String()
}

// recallLog is the counts' file beside the state (store.RecallLog), opened on first use when init did not.
func (a *app) recallLog() *store.RecallLog {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.recalls == nil {
		a.recalls = store.OpenRecall(a.c.St.Dir, nil)
	}
	return a.recalls
}

// recallCounts says enkeep_recall's counts of the last 7 days, for enkeep_rerun_status: "" when it was never called.
func (a *app) recallCounts() string {
	keys, days := a.recallLog().Days(7)
	if len(keys) == 0 {
		return ""
	}
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d call(s), %d empty", k, days[i].Calls, days[i].Empty)
	}
	return "enkeep_recall: " + strings.Join(parts, "; ") + "."
}

// markWrongTool answers enkeep_mark_wrong (lock-free LiveDelta fast path + shared lineage writeback):
//  1. Durably appends LiveDeltaMarkWrong event(s) to live-delta.jsonl WITHOUT acquiring c.runMu or c.St.Lock(),
//     invalidating memory caches immediately so extension local exits suppress the targets in < 1s even while
//     Daily/Weekly holds runMu.
//  2. Non-blockingly attempts TryLockPrimary(): if idle, commits to L0 + ledger + portrait + withdraw + Save +
//     Publish + Truncate immediately; if busy, schedules background drain and returns promptly with "Queued".
func (a *app) markWrongTool(ctx context.Context, raw json.RawMessage) (string, error) {
	ids, reason, err := markArgs(raw)
	if err != nil {
		return "", err
	}
	a.ensureLiveDeltaHooks()

	// Step 1: Resolve lineage strictly lock-free and durably append to live-delta.jsonl (0 wait on runMu/St.Lock).
	deltaEvs, unknown := a.buildLiveDeltaTombstoneEvents(store.LiveDeltaMarkWrong, ids, "assistant", reason, "")
	appended, _, err := a.c.St.LiveDelta().AppendBatch(deltaEvs)
	if err != nil {
		return "", err
	}
	// The live-delta append is durable, so exits can suppress these entries even while the primary
	// state lock is held. Invalidating here notifies the hub without waiting for the primary commit.
	a.invalidateMemoryCaches("delta")

	// Step 2: Non-blocking primary commit when idle; otherwise leave LiveDelta active (<1s exit suppression)
	// and schedule background drain once the active Daily/Weekly pass releases runMu/St.Lock().
	unlock, ok := a.c.TryLockPrimary()
	if !ok {
		a.warmMemoryPoolAsync()
		a.scheduleLiveDeltaDrain()
		return a.queuedLiveDeltaMarkText(ids, unknown), nil
	}

	marked, missing, l0Changed := a.markWrongAndSyncLineageLocked(ids, "assistant", reason)
	var maxSeq uint64
	if len(appended) > 0 {
		if a.c.St.S.AppliedLiveDelta == nil {
			a.c.St.S.AppliedLiveDelta = map[string]string{}
		}
		for _, ev := range appended {
			a.c.St.S.AppliedLiveDelta[ev.EventID] = ev.At
			if ev.Seq > maxSeq {
				maxSeq = ev.Seq
			}
		}
	}
	drainSeq, _, _ := a.c.DrainLiveDeltaLocked()
	if drainSeq > maxSeq {
		maxSeq = drainSeq
	}
	if l0Changed {
		a.withdraw(ctx)
	}
	if l0Changed || maxSeq > 0 {
		if err := a.c.St.SaveReleasingLock(); err != nil {
			unlock()
			return "", err
		}
		a.c.Publish()
		if err := a.c.TruncateLiveDeltaAfterPublish(maxSeq); err != nil {
			a.logf("enkeep-memory: mark_wrong live-delta truncate: %v", err)
		}
	}
	unlock()

	if len(marked) > 0 {
		a.invalidateMemoryCaches("mark_wrong")
		a.warmMemoryPoolAsync()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Marked wrong: %d entr(ies)", len(marked))
	if len(marked) > 0 {
		b.WriteString(": " + strings.Join(marked, "; "))
	}
	b.WriteString(".")
	if len(missing) > 0 {
		fmt.Fprintf(&b, " Not found: %s.", strings.Join(missing, ", "))
	}
	if len(marked) > 0 {
		b.WriteString(" They are out of the exits now (the assistant's block follows the hub's own schedule); the user can mark them right on the enkeep memory page.")
	}
	return b.String(), nil
}

func cut(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

type peopleManageIn struct {
	Action    string   `json:"action"`
	Person    string   `json:"person"`
	Name      string   `json:"name"`
	Alias     string   `json:"alias"`
	Aliases   []string `json:"aliases"`
	Remove    bool     `json:"remove"`
	AppliedID string   `json:"applied_id"`
	Limit     int      `json:"limit"`
}

func (in peopleManageIn) allAliases() []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	add(in.Alias)
	for _, a := range in.Aliases {
		add(a)
	}
	return out
}

func peopleManageArgs(raw json.RawMessage) (peopleManageIn, error) {
	var in peopleManageIn
	if err := strictDecode(raw, &in); err != nil {
		return in, err
	}
	in.Action = strings.ToLower(strings.TrimSpace(in.Action))
	in.Person = strings.TrimSpace(in.Person)
	in.Name = strings.TrimSpace(in.Name)
	in.Alias = strings.TrimSpace(in.Alias)
	in.AppliedID = strings.TrimSpace(in.AppliedID)
	switch in.Action {
	case "list":
		if in.Limit < 0 || in.Limit > 200 {
			return in, errors.New("limit must be between 1 and 200")
		}
		if in.Limit == 0 {
			in.Limit = 50
		}
		return in, nil
	case "focus", "unfocus":
		if in.Person == "" {
			return in, fmt.Errorf("action %q requires person", in.Action)
		}
		if len([]rune(in.Person)) > 120 || len([]rune(in.Name)) > 120 {
			return in, errors.New("person and name must be at most 120 characters")
		}
		return in, nil
	case "alias":
		if in.Person == "" {
			return in, errors.New("action \"alias\" requires person")
		}
		as := in.allAliases()
		if len(as) == 0 || len(as) > 20 {
			return in, errors.New("action \"alias\" requires 1 to 20 non-empty alias values")
		}
		for _, a := range as {
			if len([]rune(a)) > 80 {
				return in, errors.New("alias must be at most 80 characters")
			}
		}
		return in, nil
	case "create_local":
		if in.Name == "" || len([]rune(in.Name)) > 120 {
			return in, errors.New("action \"create_local\" requires name (1 to 120 characters)")
		}
		as := in.allAliases()
		if len(as) > 20 {
			return in, errors.New("at most 20 aliases")
		}
		for _, a := range as {
			if len([]rune(a)) > 80 {
				return in, errors.New("alias must be at most 80 characters")
			}
		}
		return in, nil
	case "sync":
		return in, nil
	case "undo":
		if len([]rune(in.AppliedID)) > 80 || len([]rune(in.Person)) > 120 {
			return in, errors.New("applied_id/person too long")
		}
		return in, nil
	default:
		return in, errors.New("action must be one of list, focus, unfocus, alias, create_local, sync, undo")
	}
}

func resolvePersonTarget(st *store.State, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "person:") {
		return raw
	}
	if st != nil && st.Contacts != nil {
		if _, ok := st.Contacts["person:"+raw]; ok {
			return "person:" + raw
		}
		if matched, ok := people.ResolveMention(st.Contacts, st.PersonMerges, raw); ok {
			return matched
		}
	}
	if id := speaker.PersonID(raw); id != "" {
		return speaker.PersonRef(id)
	}
	return ""
}

func (a *app) peopleManageTool(ctx context.Context, raw json.RawMessage) (string, error) {
	in, err := peopleManageArgs(raw)
	if err != nil {
		return "", err
	}
	today := a.localDay()
	switch in.Action {
	case "list":
		st, _, done := a.c.Read()
		defer done()
		cfg := a.cfg()
		limit := cfg.FocusLimit()
		focus := people.FocusRoster(st.Contacts, limit, today)
		all := people.Ranked(st.Contacts)
		written, pending := 0, 0
		for _, ct := range focus {
			if ct == nil || ct.LocalOnly {
				continue
			}
			switch curate.ProfileDeliveryIn(st, people.PersonID(ct.Person)).Status {
			case "written":
				written++
			case "pending", "shadow":
				pending++
			}
		}
		autoOn := slices.Contains(cfg.AutoApplyKinds, "person_card")
		var b strings.Builder
		fmt.Fprintf(&b, "People roster: %d focus (limit=%d), %d total contacts, written_to_kb=%d, pending_kb=%d, auto_writeback=%t, dual_channel=%t.",
			len(focus), limit, len(all), written, pending, autoOn, cfg.PeoplePortraitDualChannel)
		if a.c.AutoApplyTripped("person_card") {
			fmt.Fprintf(&b, "\nWarning: %s", a.c.AutoApplyBreakerWarning("person_card"))
		}
		shown := 0
		for _, ct := range focus {
			if ct == nil || shown >= in.Limit {
				break
			}
			shown++
			status := "local_only"
			if !ct.LocalOnly {
				status = curate.ProfileDeliveryIn(st, people.PersonID(ct.Person)).Status
			}
			aliasPart := ""
			if len(ct.Aliases) > 0 {
				aliasPart = " aliases=[" + strings.Join(ct.Aliases, ", ") + "]"
			}
			fmt.Fprintf(&b, "\n- %s (%s, score=%d, kb=%s%s)", ct.Name, ct.Person, ct.Score, status, aliasPart)
		}
		if len(focus) > shown {
			fmt.Fprintf(&b, "\n…and %d more focus contact(s).", len(focus)-shown)
		}
		return b.String(), nil

	case "focus", "unfocus":
		if !a.c.St.LockWithin(toolWait) {
			return "", a.busy(curate.ErrBusy)
		}
		defer a.c.St.Unlock()
		if a.c.DailyInFlight() {
			// The daily pass's transaction keeps the state off the disk until its commit: a change now could be lost.
			return "", a.busy(curate.ErrBusy)
		}
		target := resolvePersonTarget(a.c.St.S, in.Person)
		if target == "" {
			return "", fmt.Errorf("cannot resolve person %q", in.Person)
		}
		name := in.Name
		if name == "" {
			if ct := a.c.St.S.Contacts[target]; ct != nil && ct.Name != "" {
				name = ct.Name
			} else if !strings.HasPrefix(in.Person, "person:") {
				name = in.Person
			}
		}
		wantFocus := in.Action == "focus"
		if err := a.c.SetPersonFocus(target, name, wantFocus); err != nil {
			return "", err
		}
		people.RefreshFocusTiers(a.c.St.MutateContacts(), a.cfg().FocusLimit(), today)
		if err := a.c.St.SaveReleasingLock(); err != nil {
			return "", err
		}
		a.c.Publish()
		if wantFocus {
			return fmt.Sprintf("Promoted %s (%s) to Focus Roster.", name, target), nil
		}
		return fmt.Sprintf("Excluded %s (%s) from Focus Roster.", name, target), nil

	case "alias":
		if !a.c.St.LockWithin(toolWait) {
			return "", a.busy(curate.ErrBusy)
		}
		defer a.c.St.Unlock()
		if a.c.DailyInFlight() {
			// The daily pass's transaction keeps the state off the disk until its commit: a change now could be lost.
			return "", a.busy(curate.ErrBusy)
		}
		target := resolvePersonTarget(a.c.St.S, in.Person)
		if target == "" || a.c.St.S.Contacts[target] == nil {
			return "", fmt.Errorf("unknown contact %q", in.Person)
		}
		aliases := in.allAliases()
		for _, al := range aliases {
			if in.Remove {
				if err := a.c.RemovePersonAlias(target, al); err != nil {
					return "", err
				}
			} else {
				if err := a.c.BindPersonAlias(target, al); err != nil {
					return "", err
				}
			}
		}
		// The reply reports the contact as these changes left it: copy it before the save releases the lock.
		var ctName string
		var ctAliases []string
		if ct := a.c.St.S.Contacts[target]; ct != nil {
			ctName, ctAliases = ct.Name, slices.Clone(ct.Aliases)
		}
		if err := a.c.St.SaveReleasingLock(); err != nil {
			return "", err
		}
		a.c.Publish()
		if in.Remove {
			return fmt.Sprintf("Removed alias(es) %s from %s (%s). Current aliases: %v.", strings.Join(aliases, ", "), ctName, target, ctAliases), nil
		}
		return fmt.Sprintf("Bound alias(es) %s to %s (%s). Current aliases: %v.", strings.Join(aliases, ", "), ctName, target, ctAliases), nil

	case "create_local":
		if !a.c.St.LockWithin(toolWait) {
			return "", a.busy(curate.ErrBusy)
		}
		defer a.c.St.Unlock()
		if a.c.DailyInFlight() {
			// The daily pass's transaction keeps the state off the disk until its commit: a change now could be lost.
			return "", a.busy(curate.ErrBusy)
		}
		aliases := in.allAliases()
		id, err := a.c.CreateLocalPerson(in.Name, aliases)
		if err != nil {
			return "", err
		}
		if err := a.c.St.SaveReleasingLock(); err != nil {
			return "", err
		}
		a.c.Publish()
		return fmt.Sprintf("Created plugin-local Focus contact %q (%s) with aliases %v.", in.Name, id, aliases), nil

	case "sync":
		proposed, applied, err := a.c.SyncPeopleProfiles(ctx, today, "")
		if err != nil {
			return "", a.busy(err)
		}
		msg := fmt.Sprintf("Synced Focus people profiles: proposed=%d, auto_applied=%d.", proposed, applied)
		if a.c.AutoApplyTripped("person_card") {
			msg += " Warning: " + a.c.AutoApplyBreakerWarning("person_card")
		}
		return msg, nil

	case "undo":
		appliedID := in.AppliedID
		if appliedID == "" {
			st, done, busy := a.readWithLedgersChecked(store.LedgerDomainApplied)
			if busy && a.c.DailyInFlight() {
				done()
				return "", a.busy(curate.ErrDailyInFlight)
			}
			targetEntity := ""
			if in.Person != "" {
				if resolved := resolvePersonTarget(st, in.Person); resolved != "" {
					targetEntity = "people/" + people.PersonID(resolved)
				}
			}
			for i := len(st.Applied) - 1; i >= 0; i-- {
				ap := st.Applied[i]
				if ap == nil || ap.Kind != "person_card" || ap.Undone != "" {
					continue
				}
				if targetEntity != "" && ap.Entity != targetEntity {
					continue
				}
				appliedID = ap.ID
				break
			}
			done()
		}
		if appliedID == "" {
			return "", errors.New("no undoable person_card writeback found")
		}
		if err := a.c.Undo(ctx, appliedID); err != nil {
			return "", a.busy(err)
		}
		if !a.publish() {
			a.invalidateMemoryCaches("curate")
		}
		msg := fmt.Sprintf("Undone person_card writeback %s.", appliedID)
		if a.c.AutoApplyTripped("person_card") {
			msg += " Circuit breaker tripped: " + a.c.AutoApplyBreakerWarning("person_card")
		}
		return msg, nil
	}
	return "", errors.New("unknown action " + in.Action)
}

func (a *app) s3AndRecordingDiag() string {
	st, err := a.snapshotState()
	if err != nil || st == nil {
		return ""
	}
	var lines []string
	if len(st.DirtyRecordings) > 0 {
		ids := make([]string, 0, len(st.DirtyRecordings))
		for id := range st.DirtyRecordings {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		lines = append(lines, fmt.Sprintf("Dirty recordings queued for re-read: %d (%s).", len(ids), strings.Join(ids[:min(len(ids), 10)], ", ")))
	}
	issues := st.S3ReadIssues()
	if len(issues) > 0 {
		var parts []string
		for _, iss := range issues[:min(len(issues), 10)] {
			why := iss.ReadErr
			if why == "" && iss.Truncated {
				why = "truncated"
			}
			if why == "" && iss.EmptyReason != "" {
				why = iss.EmptyReason
			}
			parts = append(parts, fmt.Sprintf("%s(%s)", iss.ID, cut(why, 40)))
		}
		lines = append(lines, fmt.Sprintf("S3 session read issues: %d (%s).", len(issues), strings.Join(parts, "; ")))
	}
	return strings.Join(lines, "\n")
}
