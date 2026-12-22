package mcp

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const (
	// maxDescribeRunes matches mcp_tools.schema.json MCPToolDescribeResult.summary maxLength.
	maxDescribeRunes = 2000
	// maxDescribeItems caps listed items so key details stay comfortably within the mobile card preview window.
	maxDescribeItems = 6
)

// clipSummary ensures the approval card summary is non-empty and at most maxDescribeRunes runes.
func clipSummary(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxDescribeRunes {
		return s
	}
	return string(runes[:maxDescribeRunes-1]) + "…"
}

func formatNum(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func cloneBase(b *kernel.Base) (*kernel.Base, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	var cp kernel.Base
	if err := json.Unmarshal(raw, &cp); err != nil {
		return nil, err
	}
	return &cp, nil
}

// describeTool validates arguments and current state without mutating storage, returning a plain Chinese summary for
// the owner's approval card. Invalid parameters or missing targets return a coded error before any card is shown.
func (h *ExtHandler) describeTool(tool Tool, raw json.RawMessage) (string, error) {
	var summary string
	err := h.st.View(func(b *kernel.Base) error {
		now := time.Now()
		today := model.DayOf(now, h.loc)
		var derr error
		switch tool.Name {
		case "household_save":
			summary, derr = describeSave(b, raw, now, h.loc)
		case "household_use":
			summary, derr = describeUse(b, raw, today, h.loc)
		case "household_restock":
			summary, derr = describeRestock(b, raw, today, h.loc)
		case "household_purchase":
			summary, derr = describePurchase(b, raw, today, h.loc)
		case "household_chore_done":
			summary, derr = describeChoreDone(b, raw, today, h.loc)
		case "household_remove":
			summary, derr = describeRemove(b, raw)
		case "household_import_apply":
			summary, derr = describeImportApply(b, h.imp, raw, today, h.loc)
		case "household_import_undo":
			summary, derr = describeImportUndo(b, h.imp, raw)
		case "household_import_discard":
			summary, derr = describeImportDiscard(h.imp, raw)
		default:
			return fmt.Errorf("未实现的写工具摘要：%s", tool.Name)
		}
		return derr
	})
	if err != nil {
		return "", err
	}
	return clipSummary(summary), nil
}

func describeSave(b *kernel.Base, raw json.RawMessage, now time.Time, loc *time.Location) (string, error) {
	var in kernel.EntityInput
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	old := entityIn(space(b), in.ID)
	cp, err := cloneBase(b)
	if err != nil {
		return "", err
	}
	ent, err := ops.Save(cp, in, now, loc)
	if err != nil {
		return "", err
	}
	kind := typeNames[ent.Type]
	if kind == "" {
		kind = ent.Type
	}
	var details []string
	if in.Status != nil && ent.Status != "" {
		details = append(details, fmt.Sprintf("状态「%s」", ent.Status))
	}
	if len(in.Values) > 0 {
		keys := make([]string, 0, len(in.Values))
		for k := range in.Values {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var vals []string
		for _, k := range keys {
			v := in.Values[k]
			if v == nil {
				vals = append(vals, "清空 "+k)
				continue
			}
			vals = append(vals, fmt.Sprintf("%s=%s", k, compactValue(v)))
		}
		details = append(details, "属性："+strings.Join(vals, "，"))
	}
	if in.ID == "" {
		if len(details) > 0 {
			return fmt.Sprintf("新建%s「%s」（%s）。", kind, ent.Title, strings.Join(details, "；")), nil
		}
		return fmt.Sprintf("新建%s「%s」。", kind, ent.Title), nil
	}
	head := fmt.Sprintf("修改%s「%s」", kind, ent.Title)
	if old != nil && old.Title != ent.Title {
		head = fmt.Sprintf("修改%s「%s」（改名为「%s」）", kind, old.Title, ent.Title)
	}
	if len(details) > 0 {
		return fmt.Sprintf("%s：%s。", head, strings.Join(details, "；")), nil
	}
	return head + "。", nil
}

func compactValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return formatNum(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}

func describeUse(b *kernel.Base, raw json.RawMessage, today model.Day, loc *time.Location) (string, error) {
	var a struct {
		ID     string  `json:"id"`
		Amount float64 `json:"amount"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if a.ID == "" {
		return "", invalidParams("需要物品的编号")
	}
	if !(a.Amount > 0) {
		return "", invalidParams("用掉的数量需要大于 0")
	}
	ent := entityIn(space(b), a.ID)
	if ent == nil {
		return "", model.NotFoundf("没有记录「%s」", a.ID)
	}
	if ent.Type != model.TItem {
		return "", invalidParams(fmt.Sprintf("「%s」不是物品", ent.Title))
	}
	h := model.Load(space(b), loc)
	it, ok := h.Item(a.ID)
	if !ok {
		return "", model.NotFoundf("没有记录「%s」", a.ID)
	}
	if !it.HasQty {
		return "", model.Conflictf("「%s」没有数量，不能用掉", it.Title)
	}
	est := rules.Estimate(it, today)
	left := max(0, est-a.Amount)
	unit := it.Unit
	return fmt.Sprintf("记用量：物品「%s」用掉 %s%s，估算余量从约 %s%s 变为 %s%s。",
		it.Title, formatNum(a.Amount), unit, formatNum(est), unit, formatNum(left), unit), nil
}

func describeRestock(b *kernel.Base, raw json.RawMessage, today model.Day, loc *time.Location) (string, error) {
	if err := noArgs(raw); err != nil {
		return "", err
	}
	h := model.Load(space(b), loc)
	findings := rules.Restock(h, today)
	if len(findings) == 0 {
		return "一键补货：当前没有需要补货的物品，执行后不会新建采购记录。", nil
	}
	var parts []string
	for i, f := range findings {
		if i >= maxDescribeItems {
			break
		}
		amt := f.Item.Refill
		if amt <= 0 {
			amt = 1
		}
		parts = append(parts, fmt.Sprintf("「%s」%s%s（%s）", f.Item.Title, formatNum(amt), f.Item.Unit, f.Kind.Reason()))
	}
	list := strings.Join(parts, "、")
	if len(findings) > maxDescribeItems {
		list += fmt.Sprintf(" 等共 %d 件", len(findings))
	}
	return fmt.Sprintf("一键补货：为 %d 件物品新建待买采购：%s。", len(findings), list), nil
}

func describePurchase(b *kernel.Base, raw json.RawMessage, today model.Day, loc *time.Location) (string, error) {
	var a struct {
		IDs    []string `json:"ids"`
		Bought *bool    `json:"bought"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if len(a.IDs) == 0 {
		return "", invalidParams("需要至少一条采购的编号")
	}
	bought := a.Bought == nil || *a.Bought
	ids := make([]string, 0, len(a.IDs))
	for _, id := range a.IDs {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	sp := space(b)
	h := model.Load(sp, loc)
	buysByID := make(map[string]model.Buy, len(h.Buys))
	for _, bu := range h.Buys {
		buysByID[bu.ID] = bu
	}
	var parts []string
	expiredLinked := false
	for i, id := range ids {
		ent := entityIn(sp, id)
		if ent == nil {
			return "", model.NotFoundf("没有记录「%s」", id)
		}
		if ent.Type != model.TBuy {
			return "", invalidParams(fmt.Sprintf("「%s」不是采购", ent.Title))
		}
		if ent.Status != model.BuyTodo {
			return "", model.Conflictf("「%s」已经是「%s」，只能关闭待买的采购", ent.Title, ent.Status)
		}
		bu := buysByID[id]
		if bought && bu.ItemID != "" {
			if it, ok := h.Item(bu.ItemID); ok && it.Expires != "" && it.Expires < today {
				expiredLinked = true
			}
		}
		if i < maxDescribeItems {
			if bu.Amount > 0 {
				parts = append(parts, fmt.Sprintf("「%s」（%s%s）", ent.Title, formatNum(bu.Amount), bu.Unit))
			} else {
				parts = append(parts, fmt.Sprintf("「%s」", ent.Title))
			}
		}
	}
	list := strings.Join(parts, "、")
	if len(ids) > maxDescribeItems {
		list += fmt.Sprintf(" 等共 %d 条", len(ids))
	}
	if bought {
		msg := fmt.Sprintf("关闭 %d 条采购并标为已买（关联物品同步补入库存）：%s。", len(ids), list)
		if expiredLinked {
			msg += "已过期物品将清掉旧过期日并按本次购买数量重记。"
		}
		return msg, nil
	}
	return fmt.Sprintf("关闭 %d 条采购并标为不买（库存不变）：%s。", len(ids), list), nil
}

func describeChoreDone(b *kernel.Base, raw json.RawMessage, today model.Day, loc *time.Location) (string, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if a.ID == "" {
		return "", invalidParams("需要家务的编号")
	}
	sp := space(b)
	ent := entityIn(sp, a.ID)
	if ent == nil {
		return "", model.NotFoundf("没有记录「%s」", a.ID)
	}
	if ent.Type != model.TChore {
		return "", invalidParams(fmt.Sprintf("「%s」不是家务", ent.Title))
	}
	h := model.Load(sp, loc)
	i := slices.IndexFunc(h.Chores, func(c model.Chore) bool { return c.ID == a.ID })
	if i < 0 {
		return "", model.NotFoundf("没有记录「%s」", a.ID)
	}
	c := h.Chores[i]
	if c.Every > 0 {
		next := today.Add(int(math.Ceil(c.Every)))
		return fmt.Sprintf("完成家务「%s」：记录今天（%s）已完成，下次安排在 %s（周期 %s 天）。",
			c.Title, today, next, formatNum(c.Every)), nil
	}
	return fmt.Sprintf("完成一次性家务「%s」：记录今天（%s）已完成，不再安排下次。", c.Title, today), nil
}

func describeRemove(b *kernel.Base, raw json.RawMessage) (string, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if a.ID == "" {
		return "", invalidParams("需要记录的编号")
	}
	ent := entityIn(space(b), a.ID)
	if ent == nil {
		return "", model.NotFoundf("没有记录「%s」", a.ID)
	}
	kind := typeNames[ent.Type]
	if kind == "" {
		kind = ent.Type
	}
	return fmt.Sprintf("删除%s「%s」（编号 %s）。指向它的关联会被去掉，此操作不可撤销。", kind, ent.Title, ent.ID), nil
}

func describeImportApply(b *kernel.Base, imp *imports.Store, raw json.RawMessage, today model.Day, loc *time.Location) (string, error) {
	var a struct {
		DraftID  string `json:"draft_id"`
		Revision int    `json:"revision"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if a.DraftID == "" {
		return "", invalidParams("需要草稿编号 draft_id")
	}
	if a.Revision <= 0 {
		return "", invalidParams("需要 revision：用户同意的那一版预览的编号（预览结果里有）")
	}
	var summary string
	err := imp.View(func(st *imports.State) error {
		st.Settle(b)
		d, ok := st.Draft(a.DraftID)
		if !ok {
			return model.NotFoundf("没有草稿「%s」：它可能已经写入、放弃，或者过了 24 小时作废了", a.DraftID)
		}
		if d.ByUser {
			return model.Conflictf("这份是用户在家庭管家页面上粘贴的清单，只能由用户在页面上回答、修改、确认或放弃；请让用户去页面上处理")
		}
		if st.Blocked(a.DraftID) {
			return model.Conflictf("这份导入上次写入时被打断，说不清写进去没有，不能再写一次；请在家庭管家页面上核对库存后放弃这份，需要的话重新导入")
		}
		if a.Revision != d.Rev {
			return imports.ErrChanged
		}
		h := model.Load(space(b), loc)
		plan, err := imports.Prepare(h, d, today)
		if err != nil {
			return err
		}
		var steps []string
		for _, s := range plan.Steps {
			if !s.Writes() {
				continue
			}
			if len(steps) >= maxDescribeItems {
				break
			}
			steps = append(steps, s.Says)
		}
		summary = fmt.Sprintf("写入导入草稿「%s」（第 %d 版，来源：%s），共改动 %d 样：%s",
			d.ID, d.Rev, imports.DraftLabel(d), plan.Totals.Changes, imports.TotalsText(plan.Totals))
		if len(steps) > 0 {
			summary += "明细：" + strings.Join(steps, "；")
			if plan.Totals.Changes > len(steps) {
				summary += " 等"
			}
			summary += "。"
		}
		summary += "写入后可以撤销。"
		return nil
	})
	return summary, err
}

func describeImportUndo(b *kernel.Base, imp *imports.Store, raw json.RawMessage) (string, error) {
	var a struct {
		DraftID string `json:"draft_id"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	var summary string
	err := imp.View(func(st *imports.State) error {
		st.Settle(b)
		last, ok := st.Last()
		if !ok {
			return model.NotFoundf("还没有导入过东西，没有可以撤销的")
		}
		if a.DraftID != "" && last.Draft != a.DraftID {
			return model.Conflictf("最近一次导入是「%s」，不是「%s」；只能撤销最近一次", last.Draft, a.DraftID)
		}
		if err := imports.CheckUndo(b, last); err != nil {
			return err
		}
		var removed, restored int
		var titles []string
		for _, t := range last.Touched {
			if t.Before == nil {
				removed++
			} else {
				restored++
			}
			if len(titles) < maxDescribeItems {
				titles = append(titles, "「"+t.Title+"」")
			}
		}
		list := strings.Join(titles, "、")
		if len(last.Touched) > maxDescribeItems {
			list += fmt.Sprintf(" 等 %d 条", len(last.Touched))
		}
		summary = fmt.Sprintf("撤销最近一次导入（草稿「%s」）：将删除新建的 %d 条记录，并将 %d 条记录恢复为导入前状态（涉及：%s）。",
			last.Draft, removed, restored, list)
		return nil
	})
	return summary, err
}

func describeImportDiscard(imp *imports.Store, raw json.RawMessage) (string, error) {
	var a struct {
		DraftID string `json:"draft_id"`
	}
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	if a.DraftID == "" {
		return "", invalidParams("需要草稿编号 draft_id")
	}
	var summary string
	err := imp.View(func(st *imports.State) error {
		d, ok := st.Draft(a.DraftID)
		if !ok {
			return model.NotFoundf("没有草稿「%s」：它可能已经写入、放弃，或者过了 24 小时作废了", a.DraftID)
		}
		if d.ByUser {
			return model.Conflictf("这份是用户在家庭管家页面上粘贴的清单，只能由用户在页面上回答、修改、确认或放弃；请让用户去页面上处理")
		}
		summary = fmt.Sprintf("放弃导入草稿「%s」（%s，共 %d 行）：删除该草稿，不会改动任何正式记录。",
			d.ID, imports.DraftLabel(d), len(d.Plan.Steps))
		return nil
	})
	return summary, err
}
