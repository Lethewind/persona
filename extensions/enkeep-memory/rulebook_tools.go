package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

func ruleListSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"rulebook":      map[string]any{"type": "string", "description": "optional rulebook slug; omit to list configured rulebooks"},
			"status":        map[string]any{"type": "string", "enum": []string{"active", "history", "superseded", "expired", "wrong", "all"}, "description": "entry status filter (default active)"},
			"group":         map[string]any{"type": "string", "description": "optional section/group filter"},
			"query":         map[string]any{"type": "string", "description": "optional case-insensitive substring filter"},
			"review_due":    map[string]any{"type": "boolean", "default": false, "description": "only return active rules whose review_by date has arrived"},
			"expiring_days": map[string]any{"type": "integer", "minimum": 1, "maximum": 365, "description": "only return rules expiring within this many days"},
		},
	}
}

func rulebookRenderSchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []string{"rulebook"},
		"properties": map[string]any{
			"rulebook":        map[string]any{"type": "string", "description": "target managed rulebook slug"},
			"include_history": map[string]any{"type": "boolean", "default": false, "description": "also render archived (superseded/expired/wrong) history Markdown"},
			"format":          map[string]any{"type": "string", "enum": []string{"markdown", "json"}, "description": "output format (default markdown)"},
		},
	}
}

func ruleUpsertSchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []string{"rulebook", "text"},
		"properties": map[string]any{
			"rulebook":        map[string]any{"type": "string", "description": "target managed rulebook slug"},
			"key":             map[string]any{"type": "string", "description": "optional stable rule key (^[a-z0-9][a-z0-9._-]{1,79}$)"},
			"group":           map[string]any{"type": "string", "description": "target section/group name in the rulebook"},
			"text":            map[string]any{"type": "string", "description": "full rule text"},
			"compact_text":    map[string]any{"type": "string", "description": "optional concise 1-3 line wording used in rendered views"},
			"priority":        map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": "priority 1..100 (default 50; 90+ marks a hard redline)"},
			"quote":           map[string]any{"type": "string", "description": "optional verbatim user quote backing the rule"},
			"provenance_note": map[string]any{"type": "string", "description": "optional short date and origin note rendered in parentheses"},
			"expires_at":      map[string]any{"type": "string", "description": "optional expiry timestamp (RFC 3339 or YYYY-MM-DD)"},
			"review_by":       map[string]any{"type": "string", "description": "optional review reminder date (YYYY-MM-DD)"},
			"until_condition": map[string]any{"type": "string", "description": "optional human-readable end condition (at most 120 characters)"},
			"supersedes":      map[string]any{"type": "string", "description": "optional explicit active entry id to supersede"},
			"replace_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "optional active entry ids consolidated by this rule"},
			"supersede_note":  map[string]any{"type": "string", "description": "optional explanation for superseding previous wording"},
			"ext_id":          map[string]any{"type": "string", "description": "optional external idempotency identifier"},
			"dry_run":         map[string]any{"type": "boolean", "default": false, "description": "preview dedup and budget checks without writing to the hub"},
			"skip_llm":        map[string]any{"type": "boolean", "default": false, "description": "skip optional Tier 3 semantic adjudication and use deterministic matching only"},
		},
	}
}

func ruleRetireSchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []string{"rulebook", "reason"},
		"properties": map[string]any{
			"rulebook":   map[string]any{"type": "string", "description": "target managed rulebook slug"},
			"ids":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "active entry ids to retire"},
			"keys":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "active rule keys to retire"},
			"reason":     map[string]any{"type": "string", "description": "why the rule(s) are being retired or marked wrong (1 to 300 characters)"},
			"mark_wrong": map[string]any{"type": "boolean", "default": false, "description": "withdraw as status=wrong instead of status=superseded"},
			"dry_run":    map[string]any{"type": "boolean", "default": false, "description": "preview targets without writing to the hub"},
		},
	}
}

const rulebookImportMaxItems = 200

func ruleImportSchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []string{"rulebook", "items"},
		"properties": map[string]any{
			"rulebook": map[string]any{"type": "string", "description": "target managed rulebook slug"},
			"items": map[string]any{
				"type":        "array",
				"description": "1 to 200 rules to import idempotently into the target rulebook",
				"items": map[string]any{
					"type":     "object",
					"required": []string{"text"},
					"properties": map[string]any{
						"key":             map[string]any{"type": "string", "description": "optional stable rule key (^[a-z0-9][a-z0-9._-]{1,79}$)"},
						"group":           map[string]any{"type": "string", "description": "target section/group name in the rulebook"},
						"text":            map[string]any{"type": "string", "description": "full rule text (1 to 4000 characters)"},
						"compact_text":    map[string]any{"type": "string", "description": "optional concise 1-3 line wording used in rendered views"},
						"priority":        map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": "priority 1..100 (default 50; 90+ marks a hard redline)"},
						"quote":           map[string]any{"type": "string", "description": "optional verbatim user quote backing the rule"},
						"provenance_note": map[string]any{"type": "string", "description": "optional short date and origin note rendered in parentheses"},
						"expires_at":      map[string]any{"type": "string", "description": "optional expiry timestamp (RFC 3339 or YYYY-MM-DD)"},
						"review_by":       map[string]any{"type": "string", "description": "optional review reminder date (YYYY-MM-DD)"},
						"until_condition": map[string]any{"type": "string", "description": "optional human-readable end condition (at most 120 characters)"},
						"ext_id":          map[string]any{"type": "string", "description": "optional external idempotency identifier"},
						"supersede_note":  map[string]any{"type": "string", "description": "optional explanation for superseding previous wording"},
					},
				},
			},
			"dry_run":  map[string]any{"type": "boolean", "default": false, "description": "preview dedup, hard budgets, and rendered Markdown without writing to the hub"},
			"skip_llm": map[string]any{"type": "boolean", "default": true, "description": "skip Tier 3 model adjudication during bulk import (deterministic Tier 1+2 by default)"},
		},
	}
}

type ruleListIn struct {
	Rulebook     string `json:"rulebook"`
	Status       string `json:"status"`
	Group        string `json:"group"`
	Query        string `json:"query"`
	ReviewDue    bool   `json:"review_due"`
	ExpiringDays int    `json:"expiring_days"`
}

type ruleRenderIn struct {
	Rulebook       string `json:"rulebook"`
	IncludeHistory bool   `json:"include_history"`
	Format         string `json:"format"`
}

type ruleUpsertIn struct {
	Rulebook       string   `json:"rulebook"`
	Key            string   `json:"key"`
	Group          string   `json:"group"`
	Text           string   `json:"text"`
	CompactText    string   `json:"compact_text"`
	Priority       int      `json:"priority"`
	Quote          string   `json:"quote"`
	ProvenanceNote string   `json:"provenance_note"`
	ExpiresAt      string   `json:"expires_at"`
	ReviewBy       string   `json:"review_by"`
	UntilCondition string   `json:"until_condition"`
	Supersedes     string   `json:"supersedes"`
	ReplaceIDs     []string `json:"replace_ids"`
	SupersedeNote  string   `json:"supersede_note"`
	ExtID          string   `json:"ext_id"`
	DryRun         bool     `json:"dry_run"`
	SkipLLM        bool     `json:"skip_llm"`
}

type ruleRetireIn struct {
	Rulebook  string   `json:"rulebook"`
	IDs       []string `json:"ids"`
	Keys      []string `json:"keys"`
	Reason    string   `json:"reason"`
	MarkWrong bool     `json:"mark_wrong"`
	DryRun    bool     `json:"dry_run"`
}

type ruleImportIn struct {
	Rulebook string                `json:"rulebook"`
	Items    []rulebook.ImportItem `json:"items"`
	DryRun   bool                  `json:"dry_run"`
	SkipLLM  *bool                 `json:"skip_llm"`
}

func ruleUpsertArgs(raw json.RawMessage) (ruleUpsertIn, error) {
	var in ruleUpsertIn
	if err := strictDecode(raw, &in); err != nil {
		return in, err
	}
	in.Rulebook = strings.TrimSpace(in.Rulebook)
	in.Key = strings.TrimSpace(in.Key)
	in.Group = strings.TrimSpace(in.Group)
	in.Text = strings.TrimSpace(in.Text)
	in.CompactText = strings.TrimSpace(in.CompactText)
	in.Quote = strings.TrimSpace(in.Quote)
	in.ProvenanceNote = strings.TrimSpace(in.ProvenanceNote)
	in.ExpiresAt = strings.TrimSpace(in.ExpiresAt)
	in.ReviewBy = strings.TrimSpace(in.ReviewBy)
	in.UntilCondition = strings.TrimSpace(in.UntilCondition)
	in.Supersedes = strings.TrimSpace(in.Supersedes)
	in.SupersedeNote = strings.TrimSpace(in.SupersedeNote)
	in.ExtID = strings.TrimSpace(in.ExtID)

	if !rulebook.ValidSlug(in.Rulebook) {
		return in, fmt.Errorf("invalid rulebook slug %q", in.Rulebook)
	}
	if in.Text == "" || len([]rune(in.Text)) > 4000 {
		return in, errors.New("text: 1 to 4000 characters required")
	}
	if in.Key != "" && !rulebook.ValidKey(in.Key) {
		return in, fmt.Errorf("key %q must match ^[a-z0-9][a-z0-9._-]{1,79}$", in.Key)
	}
	if in.Priority != 0 && (in.Priority < 1 || in.Priority > 100) {
		return in, errors.New("priority must be between 1 and 100")
	}
	if len([]rune(in.UntilCondition)) > 120 {
		return in, errors.New("until_condition must be at most 120 characters")
	}
	if _, err := rulebook.ParseExpiry(in.ExpiresAt, nil); err != nil {
		return in, err
	}
	if _, err := rulebook.ValidateReviewBy(in.ReviewBy); err != nil {
		return in, err
	}
	for _, field := range []string{in.Text, in.CompactText, in.Quote, in.ProvenanceNote, in.UntilCondition, in.SupersedeNote} {
		if field != "" && verify.Secret(field) {
			return in, rulebook.ErrSecretDetected
		}
	}
	return in, nil
}

func ruleRetireArgs(raw json.RawMessage) (ruleRetireIn, error) {
	var in ruleRetireIn
	if err := strictDecode(raw, &in); err != nil {
		return in, err
	}
	in.Rulebook = strings.TrimSpace(in.Rulebook)
	in.Reason = strings.TrimSpace(in.Reason)
	if !rulebook.ValidSlug(in.Rulebook) {
		return in, fmt.Errorf("invalid rulebook slug %q", in.Rulebook)
	}
	if in.Reason == "" || len([]rune(in.Reason)) > 300 {
		return in, errors.New("reason: 1 to 300 characters required")
	}
	if verify.Secret(in.Reason) {
		return in, rulebook.ErrSecretDetected
	}
	var ids, keys []string
	for _, id := range in.IDs {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	for _, k := range in.Keys {
		if k = strings.TrimSpace(k); k != "" {
			keys = append(keys, k)
		}
	}
	if len(ids) == 0 && len(keys) == 0 {
		return in, errors.New("ids or keys: at least one target is required")
	}
	if len(ids)+len(keys) > 20 {
		return in, errors.New("at most 20 targets per call")
	}
	in.IDs, in.Keys = ids, keys
	return in, nil
}

func describeRuleUpsert(raw json.RawMessage) (string, error) {
	in, err := ruleUpsertArgs(raw)
	if err != nil {
		return "", err
	}
	mode := "新增或更新规矩（upsert rule）"
	if in.DryRun {
		mode = "预演校验（dry-run, no hub write）"
	} else if len(in.ReplaceIDs) > 0 {
		mode = fmt.Sprintf("合并替代 %d 条旧规矩（consolidate rules）", len(in.ReplaceIDs))
	} else if in.Supersedes != "" {
		mode = fmt.Sprintf("修订替代 %s（supersede rule）", in.Supersedes)
	}
	var meta []string
	if in.Group != "" {
		meta = append(meta, "分组="+in.Group)
	}
	if in.Key != "" {
		meta = append(meta, "key="+in.Key)
	}
	if in.Priority > 0 {
		meta = append(meta, fmt.Sprintf("优先级=%d", in.Priority))
	}
	if in.ExpiresAt != "" {
		meta = append(meta, "到期="+in.ExpiresAt)
	}
	preview := in.CompactText
	if preview == "" {
		preview = in.Text
	}
	var b strings.Builder
	fmt.Fprintf(&b, "enkeep 记忆：在托管规矩集「%s」执行%s", in.Rulebook, mode)
	if len(meta) > 0 {
		fmt.Fprintf(&b, "（%s）", strings.Join(meta, "，"))
	}
	fmt.Fprintf(&b, "。\n内容：%s\n将经过凭据拦截、去重冲突检测与硬预算校验后直写 Hub 权威账本。", cut(preview, 96))
	return b.String(), nil
}

func describeRuleRetire(raw json.RawMessage) (string, error) {
	in, err := ruleRetireArgs(raw)
	if err != nil {
		return "", err
	}
	mode := "停用并移入历史（retire/superseded）"
	if in.MarkWrong {
		mode = "标错撤回（withdraw/wrong）"
	}
	if in.DryRun {
		mode = "预演" + mode + "（dry-run）"
	}
	var targets []string
	for _, id := range in.IDs {
		targets = append(targets, "id:"+id)
	}
	for _, k := range in.Keys {
		targets = append(targets, "key:"+k)
	}
	return fmt.Sprintf("enkeep 记忆：在托管规矩集「%s」对 %d 条规矩执行%s（原因：%s）。\n目标：%s",
		in.Rulebook, len(targets), mode, cut(in.Reason, 100), strings.Join(targets, ", ")), nil
}

func ruleImportArgs(raw json.RawMessage) (ruleImportIn, error) {
	var in ruleImportIn
	if err := strictDecode(raw, &in); err != nil {
		return in, err
	}
	in.Rulebook = strings.TrimSpace(in.Rulebook)
	if !rulebook.ValidSlug(in.Rulebook) {
		return in, fmt.Errorf("invalid rulebook slug %q", in.Rulebook)
	}
	if len(in.Items) == 0 {
		return in, errors.New("items: at least 1 rule is required")
	}
	if len(in.Items) > rulebookImportMaxItems {
		return in, fmt.Errorf("items: at most %d rules per call (got %d)", rulebookImportMaxItems, len(in.Items))
	}
	for i := range in.Items {
		it := &in.Items[i]
		it.Key = strings.TrimSpace(it.Key)
		it.Group = strings.TrimSpace(it.Group)
		it.Text = strings.TrimSpace(it.Text)
		it.CompactText = strings.TrimSpace(it.CompactText)
		it.Quote = strings.TrimSpace(it.Quote)
		it.ProvenanceNote = strings.TrimSpace(it.ProvenanceNote)
		it.ExpiresAt = strings.TrimSpace(it.ExpiresAt)
		it.ReviewBy = strings.TrimSpace(it.ReviewBy)
		it.UntilCondition = strings.TrimSpace(it.UntilCondition)
		it.ExtID = strings.TrimSpace(it.ExtID)
		it.SupersedeNote = strings.TrimSpace(it.SupersedeNote)

		if it.Text == "" || len([]rune(it.Text)) > 4000 {
			return in, fmt.Errorf("items[%d].text: 1 to 4000 characters required", i)
		}
		if it.Key != "" && !rulebook.ValidKey(it.Key) {
			return in, fmt.Errorf("items[%d].key %q must match ^[a-z0-9][a-z0-9._-]{1,79}$", i, it.Key)
		}
		if it.Priority != 0 && (it.Priority < 1 || it.Priority > 100) {
			return in, fmt.Errorf("items[%d].priority must be between 1 and 100", i)
		}
		if len([]rune(it.UntilCondition)) > 120 {
			return in, fmt.Errorf("items[%d].until_condition must be at most 120 characters", i)
		}
		if _, err := rulebook.ParseExpiry(it.ExpiresAt, nil); err != nil {
			return in, fmt.Errorf("items[%d]: %w", i, err)
		}
		if _, err := rulebook.ValidateReviewBy(it.ReviewBy); err != nil {
			return in, fmt.Errorf("items[%d]: %w", i, err)
		}
		for _, field := range []string{it.Text, it.CompactText, it.Quote, it.ProvenanceNote, it.UntilCondition, it.SupersedeNote} {
			if field != "" && verify.Secret(field) {
				return in, fmt.Errorf("items[%d]: %w", i, rulebook.ErrSecretDetected)
			}
		}
	}
	return in, nil
}

func describeRuleImport(raw json.RawMessage) (string, error) {
	in, err := ruleImportArgs(raw)
	if err != nil {
		return "", err
	}
	mode := "一次性幂等批量导入（batch import）"
	if in.DryRun {
		mode = "批量预演校验（dry-run, no hub write）"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "enkeep 记忆：向托管规矩集「%s」执行%s，共 %d 条规矩。\n将逐条经过凭据拦截、去重与硬预算校验后直写 Hub 权威账本（已存在且内容一致的自动跳过 noop）。",
		in.Rulebook, mode, len(in.Items))
	for i, it := range in.Items {
		if i == 5 {
			fmt.Fprintf(&b, "\n…另外 %d 条", len(in.Items)-5)
			break
		}
		preview := it.CompactText
		if preview == "" {
			preview = it.Text
		}
		label := it.Group
		if it.Key != "" {
			if label != "" {
				label += "/" + it.Key
			} else {
				label = it.Key
			}
		}
		if label != "" {
			fmt.Fprintf(&b, "\n- [%s] %s", label, cut(preview, 72))
		} else {
			fmt.Fprintf(&b, "\n- %s", cut(preview, 72))
		}
	}
	return b.String(), nil
}

func formatRulebookErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, hubapi.ErrWaitingHub) {
		return fmt.Errorf("hub upgrade required for managed rulebooks (%w)", err)
	}
	if errors.Is(err, hubapi.ErrNoScope) {
		return fmt.Errorf("hub permission not granted for managed rulebooks (%w)", err)
	}
	return err
}

func (a *app) ruleListTool(ctx context.Context, raw json.RawMessage) (string, error) {
	var in ruleListIn
	if err := strictDecode(raw, &in); err != nil {
		return "", err
	}
	svc := a.rulebookService()
	slug := strings.TrimSpace(in.Rulebook)
	if slug == "" {
		rbs, err := svc.ListRulebooks(ctx)
		if err != nil {
			return "", formatRulebookErr(err)
		}
		if len(rbs) == 0 {
			return "No managed rulebooks are configured on the hub.", nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Managed rulebooks (%d):", len(rbs))
		for _, rb := range rbs {
			maxL := rb.MaxLines
			if maxL <= 0 {
				maxL = rulebook.DefaultMaxLines
			}
			maxB := rb.MaxBytes
			if maxB <= 0 {
				maxB = rulebook.DefaultMaxBytes
			}
			fmt.Fprintf(&b, "\n- %s (%s): groups=[%s], budget=%d lines / %d bytes",
				rb.Slug, rb.Title, strings.Join(rb.Groups, ", "), maxL, maxB)
		}
		return b.String(), nil
	}

	res, err := svc.List(ctx, rulebook.ListOptions{
		Rulebook:      slug,
		Status:        strings.TrimSpace(in.Status),
		Group:         strings.TrimSpace(in.Group),
		Query:         strings.TrimSpace(in.Query),
		ReviewDueOnly: in.ReviewDue,
		ExpiringDays:  in.ExpiringDays,
	})
	if err != nil {
		return "", formatRulebookErr(err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Rulebook %s (%s): active=%d history=%d review_due=%d expiring_soon=%d lines=%d/%d bytes=%d/%d rev=%d sha256=%s",
		res.Rulebook.Slug, res.Rulebook.Title, res.ActiveCount, res.HistoryCount, res.ReviewDueCount, res.ExpiringSoonCount,
		res.Budget.Lines, res.Budget.MaxLines, res.Budget.Bytes, res.Budget.MaxBytes, res.Revision, res.RenderedSHA256[:min(12, len(res.RenderedSHA256))])
	for _, e := range res.Entries {
		var flags []string
		flags = append(flags, e.Status)
		if e.Priority >= rulebook.HardPriorityThreshold {
			flags = append(flags, fmt.Sprintf("P%d/hard", e.Priority))
		} else {
			flags = append(flags, fmt.Sprintf("P%d", e.Priority))
		}
		if e.Version > 1 {
			flags = append(flags, fmt.Sprintf("v%d", e.Version))
		}
		if e.ExpiresAt != nil && !e.ExpiresAt.IsZero() {
			flags = append(flags, "expires:"+e.ExpiresAt.Format("2006-01-02"))
		}
		if e.ReviewDue {
			flags = append(flags, "review_due")
		}
		fmt.Fprintf(&b, "\n- [%s] %s (%s | %s): %s", e.ID, e.Key, e.Group, strings.Join(flags, ", "), cut(e.EffectiveText, 120))
	}
	return b.String(), nil
}

func (a *app) rulebookRenderTool(ctx context.Context, raw json.RawMessage) (string, error) {
	var in ruleRenderIn
	if err := strictDecode(raw, &in); err != nil {
		return "", err
	}
	slug := strings.TrimSpace(in.Rulebook)
	if !rulebook.ValidSlug(slug) {
		return "", fmt.Errorf("invalid rulebook slug %q", in.Rulebook)
	}
	svc := a.rulebookService()
	res, err := svc.Render(ctx, slug, in.IncludeHistory)
	if err != nil {
		return "", formatRulebookErr(err)
	}
	if strings.EqualFold(strings.TrimSpace(in.Format), "json") {
		b, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	var b strings.Builder
	b.WriteString(res.Summary)
	b.WriteString("\n\n")
	b.WriteString(res.ActiveMarkdown)
	if in.IncludeHistory && res.HistoryMarkdown != "" {
		b.WriteString("\n")
		b.WriteString(res.HistoryMarkdown)
	}
	return b.String(), nil
}

func (a *app) ruleUpsertTool(ctx context.Context, raw json.RawMessage, requestID, callerSession string) (string, error) {
	in, err := ruleUpsertArgs(raw)
	if err != nil {
		return "", err
	}
	svc := a.rulebookService()
	res, err := svc.Upsert(ctx, rulebook.UpsertRequest{
		Rulebook:       in.Rulebook,
		Key:            in.Key,
		Group:          in.Group,
		Text:           in.Text,
		CompactText:    in.CompactText,
		Priority:       in.Priority,
		Quote:          in.Quote,
		ProvenanceNote: in.ProvenanceNote,
		ExpiresAt:      in.ExpiresAt,
		ReviewBy:       in.ReviewBy,
		UntilCondition: in.UntilCondition,
		Supersedes:     in.Supersedes,
		ReplaceIDs:     in.ReplaceIDs,
		SupersedeNote:  in.SupersedeNote,
		ExtID:          in.ExtID,
		DryRun:         in.DryRun,
		SkipLLM:        in.SkipLLM,
		CallerSession:  callerSession,
		IdempotencyKey: requestID,
	})
	if err != nil {
		// Return structured diagnostics for budget overflow and ambiguous conflicts.
		var berr *rulebook.BudgetExceededError
		if errors.As(err, &berr) {
			var b strings.Builder
			b.WriteString(berr.Error())
			for _, sg := range berr.Report.Suggestions {
				fmt.Fprintf(&b, "\n- suggest %s %s (key=%s, group=%s, P%d, %d lines): %s",
					sg.Action, sg.EntryID, sg.Key, sg.Group, sg.Priority, sg.Lines, sg.Reason)
			}
			return "", errors.New(b.String())
		}
		var cerr *rulebook.ConflictDetectedError
		if errors.As(err, &cerr) {
			var b strings.Builder
			b.WriteString(cerr.Error())
			for _, c := range cerr.Conflicts {
				fmt.Fprintf(&b, "\n- candidate %s (key=%s, group=%s, sim=%.2f): %s",
					c.EntryID, c.Key, c.Group, c.Similarity, cut(c.Text, 80))
			}
			return "", errors.New(b.String())
		}
		return "", formatRulebookErr(err)
	}
	if !in.DryRun {
		a.invalidateRulebookCache(in.Rulebook)
	}
	var b strings.Builder
	b.WriteString(res.Message)
	if res.Supersedes != "" {
		fmt.Fprintf(&b, " (supersedes=%s", res.Supersedes)
		if len(res.ReplacedIDs) > 0 {
			fmt.Fprintf(&b, ", replace_ids=%s", strings.Join(res.ReplacedIDs, ","))
		}
		b.WriteByte(')')
	}
	if res.RetriedConflict {
		b.WriteString(" [retried after 409 conflict]")
	}
	if res.LLMDegraded {
		fmt.Fprintf(&b, " [tier-3 llm degraded: %s]", res.LLMDegradeReason)
	}
	return b.String(), nil
}

func (a *app) ruleRetireTool(ctx context.Context, raw json.RawMessage, requestID, callerSession string) (string, error) {
	in, err := ruleRetireArgs(raw)
	if err != nil {
		return "", err
	}
	svc := a.rulebookService()
	res, err := svc.Retire(ctx, rulebook.RetireRequest{
		Rulebook:       in.Rulebook,
		IDs:            in.IDs,
		Keys:           in.Keys,
		Reason:         in.Reason,
		MarkWrong:      in.MarkWrong,
		DryRun:         in.DryRun,
		CallerSession:  callerSession,
		IdempotencyKey: requestID,
	})
	if err != nil {
		return "", formatRulebookErr(err)
	}
	if !in.DryRun {
		a.invalidateRulebookCache(in.Rulebook)
	}
	var b strings.Builder
	b.WriteString(res.Message)
	for _, r := range res.Retired {
		fmt.Fprintf(&b, "\n- %s (%s): %s", r.ID, r.Key, cut(r.EffectiveText, 80))
	}
	if len(res.NotFound) > 0 {
		fmt.Fprintf(&b, "\nNot found: %s.", strings.Join(res.NotFound, ", "))
	}
	if len(res.AlreadyInactive) > 0 {
		fmt.Fprintf(&b, "\nAlready inactive: %s.", strings.Join(res.AlreadyInactive, ", "))
	}
	return b.String(), nil
}

func (a *app) ruleImportTool(ctx context.Context, raw json.RawMessage, _, callerSession string) (string, error) {
	in, err := ruleImportArgs(raw)
	if err != nil {
		return "", err
	}
	skipLLM := true
	if in.SkipLLM != nil {
		skipLLM = *in.SkipLLM
	}
	svc := a.rulebookService()
	report, err := svc.Import(ctx, rulebook.ImportSpec{
		Rulebook: in.Rulebook,
		Items:    in.Items,
	}, rulebook.ImportOptions{
		Rulebook:      in.Rulebook,
		DryRun:        in.DryRun,
		SkipLLM:       skipLLM,
		CallerSession: callerSession,
	})
	if err != nil {
		return "", formatRulebookErr(err)
	}
	if !in.DryRun {
		a.invalidateRulebookCache(in.Rulebook)
	}
	var b strings.Builder
	prefix := "Imported"
	if in.DryRun {
		prefix = "Dry-run import"
	}
	shaShort := report.Render.ActiveSHA256
	if len(shaShort) > 12 {
		shaShort = shaShort[:12]
	}
	fmt.Fprintf(&b, "%s %s: total=%d created=%d superseded=%d skipped=%d failed=%d active=%d lines=%d/%d bytes=%d/%d sha256=%s",
		prefix, report.Rulebook, report.Total, report.Created, report.Superseded, report.Skipped, report.Failed,
		report.Render.ActiveCount, report.Budget.Lines, report.Budget.MaxLines, report.Budget.Bytes, report.Budget.MaxBytes, shaShort)
	if report.Failed > 0 {
		shown := 0
		for _, it := range report.Items {
			if it.Error == "" {
				continue
			}
			fmt.Fprintf(&b, "\n- failed[%d] %s (%s): %s", it.Index, it.Key, it.Action, it.Error)
			shown++
			if shown >= 10 {
				if rem := report.Failed - shown; rem > 0 {
					fmt.Fprintf(&b, "\n- ...and %d more failed item(s)", rem)
				}
				break
			}
		}
		return "", errors.New(b.String())
	}
	return b.String(), nil
}
