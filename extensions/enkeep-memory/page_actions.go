package main

// What the v4 pages change. Every entry change goes through the curator's entry API (curate.UserAct, Observe); the
// page itself owns State.Onboarding, the user's switches and the verdicts. A change that can only take things out of
// the exits ("wrong", delete, a switch turned off) is compiled into them at once (withdraw); additions wait for the
// next daily pass, which also rewrites them for the exits.

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	exits "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// typeEditor is the open type table's editing (P3, curate.(*Curator).RenameType / MergeTypes). Until the curator has
// them the page says so instead of changing entries itself.
type typeEditor interface {
	RenameType(f entry.Facet, from, to string) error
	MergeTypes(f entry.Facet, into string, from ...string) error
}

// personMerger is P9's merging and splitting of cards (State.PersonMerges). Until the curator has it, the page keeps
// the merge record itself: it is the plugin's own note that several person entries are one person, never written to
// the hub, and undoable.
type personMerger interface {
	MergePersons(persons []string, name string) (string, error)
	SplitPersons(id string) error
}

// v4Action handles the v4 pages' actions; handled false leaves the action to the older pages. Call it without the
// store's lock; it takes it for changes.
func (a *app) v4Action(ctx context.Context, s *page, act string, values map[string]string, t tr) (toast string, handled bool, err error) {
	if isRulebookAction(act) {
		return a.rulebookAction(ctx, s, act, values, t)
	}
	if toast, handled, err := a.overviewAction(ctx, s, act, values, t); handled {
		return toast, true, err
	}
	c := a.c
	switch {
	case act == "facet":
		s.Facet, s.Sub, s.Open, s.FB = values["facet"], "", "", ""
		return "", true, nil
	case act == "facet:chart":
		// The topics overview chart's count/share switch stays on the overview.
		if values["chart_mode"] == chartModeShare {
			s.Class = chartModeShare
		} else {
			s.Class = chartModeCount
		}
		s.Facet, s.Sub, s.Open = "", "", ""
		return "", true, nil
	case act == "check":
		s.Check, s.Sub, s.Open, s.FB = values["check"], "", "", ""
		return "", true, nil
	case act == "people:search":
		s.Query = strings.TrimSpace(values["q"])
		s.FB = ""
		return "", true, nil
	}
	write := func(f func(st *store.State) (bool, error)) error {
		c.St.Lock()
		defer c.St.Unlock()
		withdraw, err := f(c.St.S)
		if err != nil {
			return err
		}
		if withdraw {
			a.withdraw(ctx)
		}
		if err := c.St.SaveReleasingLock(); err != nil {
			return err
		}
		c.Publish()
		return nil
	}
	switch {
	case act == "ob:save":
		use := values["use"]
		if use != entry.Work && use != entry.Life {
			use = "both"
		}
		err = write(func(st *store.State) (bool, error) {
			return true, a.saveOnboarding(ctx, use, lines(values["musts"], 0), lines(values["focus"], 3))
		})
		if err == nil {
			toast = t.s("记下了；随时可以回来改", "Saved; change it here any time")
			s.Open = ""
		}
	case act == "ob:skip":
		err = write(func(st *store.State) (bool, error) {
			now := time.Now().UTC().Format(time.RFC3339)
			if st.Onboarding == nil {
				st.Onboarding = &entry.Onboarding{Shown: now}
			}
			st.Onboarding.Skipped = true
			return false, nil
		})
		toast, s.Open = t.s("已跳过。以后可在「管理记忆 → 初始偏好」中回答。", "Skipped. You can answer later in Manage memory → Initial preferences."), ""
	case act == "profile:refresh":
		c.St.Lock()
		lang := c.Config().Language
		if lang == "" {
			lang = c.Lang
		}
		_, err = profile.Refresh(ctx, c.St.S, c.St.Dir, profile.Options{Provider: c.ProfileInput, Lang: lang, SkipModel: true, Force: true})
		c.St.Unlock()
		if err == nil {
			a.invalidateMemoryCaches("profile")
			toast = t.s("已按当前稳定条目刷新六面概览", "Six-facet overview refreshed from settled entries")
		}
	case act == "portrait:refresh":
		c.St.Lock()
		var pt *portrait.Portrait
		var fp store.FileFingerprint
		var saved bool
		pt, fp, saved, err = portrait.RefreshWithFingerprint(ctx, c.St.S, c.St.Dir, portrait.RefreshOptions{
			Lang:               a.prefLang(),
			DataThrough:        latestActiveDay(c.St.S),
			LedgerItems:        a.ledgerResidentItems(c.St.S),
			RejectedLineages:   a.sharedRejectedLineages(),
			SkipModel:          true,
			Force:              true,
			ApplicabilityMerge: a.applicabilityMergeMode(),
		})
		c.St.Unlock()
		if err == nil {
			a.commitRefreshedPortrait(c.St.Dir, pt, fp, saved, true)
			a.warmMemoryPoolAsync()
			toast = t.s("已按最新已确认线索刷新我的画像", "Portrait refreshed from confirmed clues")
		}
	case act == "portrait:confirm_all_high":
		var n int
		err = a.mutatePortrait(func(st *store.State, pt *portrait.Portrait, now string) (bool, error) {
			n = pt.ConfirmAllHighConfidenceSelfStatements(now)
			return n > 0, nil
		})
		if err == nil {
			if n > 0 {
				toast = t.f("已确认 %d 条高置信自述线索", "Confirmed %d high-confidence self-statements", n)
			} else {
				toast = t.s("没有待确认的高置信自述线索", "No pending high-confidence self-statements")
			}
		}
	case strings.HasPrefix(act, "portrait:confirm:"):
		id := strings.TrimPrefix(act, "portrait:confirm:")
		var restoredRef string
		var restoredEvIDs []string
		var wasRejected bool
		err = a.mutatePortrait(func(st *store.State, pt *portrait.Portrait, now string) (bool, error) {
			if cl, ok := pt.FindClaim(id); ok && cl.Status == entry.PortraitStatusRejected {
				wasRejected = true
				restoredRef = portrait.ClaimLedgerRef(cl)
				restoredEvIDs = portrait.ClaimBaseEvidenceIDs(cl)
			}
			if !pt.ConfirmClaim(id, now) {
				return false, fmt.Errorf("%s", t.s("找不到这条画像线索", "portrait claim not found"))
			}
			return true, nil
		})
		if err == nil {
			if wasRejected {
				if h := a.ensureLedger(); h != nil {
					_ = h.Update(func(ls *ledger.State) (bool, error) {
						return ls.RemoveLineageTombstone(restoredRef, restoredEvIDs) > 0, nil
					})
				}
				a.invalidateMemoryCaches("restore")
			}
			toast = t.s("已确认并生效", "Confirmed")
		}
	case strings.HasPrefix(act, "portrait:reject:"):
		id := strings.TrimPrefix(act, "portrait:reject:")
		var rejRef, rejText string
		var rejEvIDs []string
		err = a.mutatePortrait(func(st *store.State, pt *portrait.Portrait, now string) (bool, error) {
			if cl, ok := pt.FindClaim(id); ok {
				rejRef = portrait.ClaimLedgerRef(cl)
				rejEvIDs = portrait.ClaimBaseEvidenceIDs(cl)
				rejText = cl.Shown()
				if rejRef == "" && st != nil {
					for _, eid := range rejEvIDs {
						if e := st.Entries[eid]; e != nil && strings.TrimSpace(e.LedgerRef) != "" {
							rejRef = strings.TrimSpace(e.LedgerRef)
							break
						}
					}
				}
			}
			if !pt.RejectClaim(id, now) {
				return false, fmt.Errorf("%s", t.s("找不到这条画像线索", "portrait claim not found"))
			}
			// Enrich portrait tombstone with any resolved L0->LedgerRef link so both stores share exact lineage.
			if rejRef != "" {
				pt.AddLineageTombstone(entry.LineageTombstone{
					LedgerRef:       rejRef,
					EvidenceIDs:     rejEvIDs,
					TextFingerprint: rejText,
					MarkedBy:        "portrait_reject",
					MarkedAt:        now,
					Reason:          "portrait_rejected",
				})
			}
			return true, nil
		})
		if err == nil {
			// Path A: synchronously write shared tombstone, retire & counter-mark matching ledger rules,
			// and invalidate memory caches so rejected claims never resurrect from ledger sync.
			// A confirmed-hard rule is deliberately isolated: rejecting its derived portrait claim must
			// never retire or counter-mark the rule itself.
			today := a.localDay()
			isolatedHard := rejRef != "" && a.ledgerRuleIsConfirmedHard(rejRef)
			if isolatedHard {
				log.Print(entry.FormatHardAuditLog(entry.HardAuditEvent{
					Layer:      "page_actions",
					ID:         rejRef,
					Op:         "tombstone_isolated",
					HardBefore: true,
					HardAfter:  true,
					Reason:     "portrait_reject",
				}))
			} else {
				a.syncLedgerRejection(rejRef, rejEvIDs, rejText, "portrait_reject", today, "portrait_rejected", "portrait_reject:"+id+"@"+today)
			}
			a.invalidateMemoryCaches("mark_wrong")
			a.warmMemoryPoolAsync()
			if isolatedHard {
				toast = t.s("这条内容关联一条已确认的必须遵守规则，所以只从画像移除；如需取消规则请到助手规则页", "This claim is linked to a confirmed required rule and was removed from the portrait only. To change the rule, use the rules page.")
			} else {
				toast = t.s("已移出画像", "Removed from portrait")
			}
			if s.Open == "pt:"+id {
				s.Open = "portrait"
			}
		}
	case strings.HasPrefix(act, "portrait:edit:"):
		id := strings.TrimPrefix(act, "portrait:edit:")
		val := strings.TrimSpace(values["text"])
		if val == "" {
			return t.s("正文不能是空的；要移出这条请点「不对」", "Text cannot be empty; use Wrong to remove"), true, nil
		}
		var restoredRef string
		var restoredEvIDs []string
		var wasRejected bool
		err = a.mutatePortrait(func(st *store.State, pt *portrait.Portrait, now string) (bool, error) {
			if cl, ok := pt.FindClaim(id); ok && cl.Status == entry.PortraitStatusRejected {
				wasRejected = true
				restoredRef = portrait.ClaimLedgerRef(cl)
				restoredEvIDs = portrait.ClaimBaseEvidenceIDs(cl)
			}
			if !pt.EditClaim(id, val, now) {
				return false, fmt.Errorf("%s", t.s("找不到这条画像线索", "portrait claim not found"))
			}
			return true, nil
		})
		if err == nil {
			if wasRejected {
				if h := a.ensureLedger(); h != nil {
					_ = h.Update(func(ls *ledger.State) (bool, error) {
						return ls.RemoveLineageTombstone(restoredRef, restoredEvIDs) > 0, nil
					})
				}
				a.invalidateMemoryCaches("restore")
			}
			toast = t.s("改好了：已确认并锁定你的表述", "Saved: confirmed and locked your wording")
		}
	case act == "ledger:map":
		var res *ledger.MapResult
		res, err = a.runLedgerMap(ctx, a.localDay(), true, true)
		if err == nil {
			a.warmMemoryPoolAsync()
			if res != nil {
				toast = t.f("账本映射完成：新建 %d · 归并 %d · 精简 %d", "Ledger mapped: created %d · attached %d · compacted %d", res.Created, res.Attached, res.Compacted)
			} else {
				toast = t.s("账本已是最新", "Ledger is up to date")
			}
		}
	case strings.HasPrefix(act, "ledger:confirm:") || strings.HasPrefix(act, "ledger:promote:") ||
		strings.HasPrefix(act, "ledger:demote:") || strings.HasPrefix(act, "ledger:retire:") ||
		strings.HasPrefix(act, "ledger:edit:") || strings.HasPrefix(act, "ledger:unhard:"):
		verb, id, _ := strings.Cut(strings.TrimPrefix(act, "ledger:"), ":")
		if verb == "edit" && strings.TrimSpace(values["text"]) == "" {
			return t.s("规则正文不能是空的", "Rule text cannot be empty"), true, nil
		}
		h := a.ensureLedger()
		if h == nil {
			return "", true, fmt.Errorf("%s", t.s("账本未就绪", "ledger unavailable"))
		}
		_ = h.Reload()
		today := a.localDay()
		var retiredRef, retiredText string
		var retiredEvIDs []string
		var restoredRetired bool
		var wasViolationEscalated bool
		err = h.Update(func(ls *ledger.State) (bool, error) {
			ok := false
			switch verb {
			case "confirm":
				if r := ls.Resolve(id); r != nil && r.Status == ledger.StatusRetired {
					restoredRetired = true
					retiredRef = r.ID
					retiredEvIDs = r.BaseEvidenceIDs()
					retiredText = r.Text
				}
				ok = ls.ConfirmRule(id, "user", today, false)
				if ok && restoredRetired {
					ls.RemoveLineageTombstone(retiredRef, retiredEvIDs)
				}
			case "promote":
				if r := ls.Resolve(id); r != nil && r.Status == ledger.StatusRetired {
					restoredRetired = true
					retiredRef = r.ID
					retiredEvIDs = r.BaseEvidenceIDs()
					retiredText = r.Text
				}
				ok = ls.PromoteHard(id, ledger.HardUserConfirmed, today)
				if ok && restoredRetired {
					ls.RemoveLineageTombstone(retiredRef, retiredEvIDs)
				}
			case "demote":
				ok = ls.DemoteRule(id, today)
			case "unhard":
				wasViolationEscalated = isViolationPromotedHard(ls.Resolve(id))
				ok = ls.StepDownHard(id, today)
			case "retire":
				if r := ls.Resolve(id); r != nil {
					retiredRef = r.ID
					retiredEvIDs = r.BaseEvidenceIDs()
					retiredText = r.Text
				}
				ok = ls.RetireRule(id, today)
				if ok && (retiredRef != "" || len(retiredEvIDs) > 0) {
					ls.RetireByLineage(retiredRef, retiredEvIDs, retiredText, "ledger_retire", today, "retired")
				}
			case "edit":
				ok = ls.EditRuleText(id, strings.TrimSpace(values["text"]), today)
			}
			if !ok {
				return false, fmt.Errorf("%s", t.s("找不到这条账本规则", "ledger rule not found"))
			}
			return true, nil
		})
		if err == nil {
			if verb == "retire" {
				// Path B: synchronously write shared tombstone into portrait and reject matching claims.
				a.syncPortraitRejection(retiredRef, retiredEvIDs, retiredText, "ledger_retire", time.Now().UTC().Format(time.RFC3339), "ledger_retired")
			} else if restoredRetired {
				_ = a.mutatePortrait(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
					return pt.RemoveLineageTombstone(retiredRef, retiredEvIDs, retiredText) > 0, nil
				})
			}
			a.invalidateMemoryCaches("rule_update")
			a.warmMemoryPoolAsync()
			switch verb {
			case "confirm":
				toast = t.s("规则已确认生效", "Rule confirmed active")
			case "promote":
				toast = t.s("已设为必须遵守，回答时会优先考虑", "Marked required; it takes priority in answers")
			case "demote":
				toast = t.s("已暂停，不再优先使用", "Paused; it no longer takes priority")
			case "unhard":
				if wasViolationEscalated {
					toast = t.s("已改回日常要求", "Back to an everyday requirement")
				} else {
					toast = t.s("已取消必须遵守，回到日常要求", "Removed required status; back to everyday")
				}
			case "retire":
				toast = t.s("已标错并移出账本", "Rule retired from ledger")
				if s.Open == "lr:"+id {
					s.Open = "ledger"
				}
			case "edit":
				toast = t.s("已保存并锁定你的规则表述", "Saved and locked your rule wording")
			}
		}
	case strings.HasPrefix(act, "people:focus:") || strings.HasPrefix(act, "people:unfocus:"):
		wantFocus := strings.HasPrefix(act, "people:focus:")
		who := strings.TrimPrefix(act, "people:focus:")
		if !wantFocus {
			who = strings.TrimPrefix(act, "people:unfocus:")
		}
		err = write(func(st *store.State) (bool, error) {
			if err := c.SetPersonFocus(who, personName(st, who, t), wantFocus); err != nil {
				return false, err
			}
			people.RefreshFocusTiers(c.St.MutateContacts(), c.Config().FocusLimit(), a.localDay())
			return false, nil
		})
		if err == nil {
			if wantFocus {
				toast = t.s("已加入重点人物画像（Focus）", "Promoted to Focus roster")
			} else {
				toast = t.s("已移出重点人物画像", "Removed from Focus roster")
			}
		}
	case act == "people:alias_form" || strings.HasPrefix(act, "people:alias:"):
		who := strings.TrimPrefix(act, "people:alias:")
		if act == "people:alias_form" {
			who = strings.TrimSpace(values["alias_person"])
		}
		alias := strings.TrimSpace(values["alias_text"])
		if who == "" || alias == "" {
			return t.s("请填写要绑定的别名", "Enter an alias to bind"), true, nil
		}
		var dispName string
		err = write(func(st *store.State) (bool, error) {
			dispName = personName(st, who, t)
			return false, c.BindPersonAlias(who, alias)
		})
		if err == nil {
			toast = t.f("已为 %s 绑定别名「%s」", "Bound to %s: alias \"%s\"", dispName, alias)
		}
	case act == "people:create_local":
		name := strings.TrimSpace(values["local_name"])
		if name == "" {
			return t.s("请填写人物姓名或称呼", "Enter a person name"), true, nil
		}
		aliases := splitMulti(values["local_aliases"])
		var createdID string
		err = write(func(st *store.State) (bool, error) {
			id, cerr := c.CreateLocalPerson(name, aliases)
			createdID = id
			return false, cerr
		})
		if err == nil && createdID != "" {
			s.Open = "card:" + createdID
			toast = t.f("已新建插件内重点人物「%s」", "Created plugin-local Focus contact \"%s\"", name)
		}
	case act == "people:sync" || strings.HasPrefix(act, "people:sync:"):
		proposed, applied, serr := c.SyncPeopleProfiles(ctx, a.localDay(), "")
		err = serr
		if err == nil {
			toast = t.f("人物页同步完成：提议 %d 份，自动写入 %d 份", "People sync done: %d proposed, %d auto-written", proposed, applied)
			if c.AutoApplyTripped("person_card") {
				toast += " · " + c.AutoApplyBreakerWarning("person_card")
			}
		}
	case strings.HasPrefix(act, "people:undo:"):
		appliedID := strings.TrimPrefix(act, "people:undo:")
		err = c.Undo(ctx, appliedID)
		if err == nil {
			toast = t.s("已撤销该人物页写回", "Undone person page writeback")
			if c.AutoApplyTripped("person_card") {
				toast += " · " + c.AutoApplyBreakerWarning("person_card")
			}
		}
	case act == "review:batch_high_leverage":
		applied, errs := c.BatchAcceptHighLeverage(ctx, nil)
		a.reloadLedger()
		if applied > 0 {
			a.invalidateMemoryCaches("rule_update")
		}
		if len(errs) > 0 && applied == 0 {
			err = fmt.Errorf("%s", strings.Join(errs, "；"))
		} else if applied > 0 {
			toast = t.f("已按建议放行 %d 条高杠杆提议", "Confirmed %d high-leverage proposals", applied)
		} else {
			toast = t.s("当前没有可批量放行的高杠杆提议", "No high-leverage proposals waiting")
		}
	case strings.HasPrefix(act, "act:"):
		verb, id, _ := strings.Cut(strings.TrimPrefix(act, "act:"), ":")
		value := ""
		if verb == curate.ActCatAdd || verb == curate.ActCatRemove {
			id, value, _ = strings.Cut(id, ":") // act:cat_add:<id>:<category>
		}
		if verb == curate.ActEdit {
			value = strings.TrimSpace(values["text"])
			if value == "" {
				return t.s("正文不能是空的；要去掉这条请用「删掉」", "The text cannot be empty; use Delete to remove the entry"), true, nil
			}
		}
		if verb == curate.ActRestore {
			a.ensureLiveDeltaHooks()
			deltaEvs, _ := a.buildLiveDeltaTombstoneEvents(store.LiveDeltaRestore, []string{id}, "user", "", "")
			appended, _, aerr := c.St.LiveDelta().AppendBatch(deltaEvs)
			if aerr != nil {
				return "", true, aerr
			}
			a.invalidateMemoryCaches("delta")
			if unlock, ok := c.TryLockPrimary(); ok {
				err = c.UserAct(id, curate.ActRestore, "")
				if err == nil {
					for _, ev := range appended {
						a.onLiveDeltaRestoreLocked(ev)
						if c.St.S.AppliedLiveDelta == nil {
							c.St.S.AppliedLiveDelta = map[string]string{}
						}
						c.St.S.AppliedLiveDelta[ev.EventID] = ev.At
					}
					var maxSeq uint64
					for _, ev := range appended {
						if ev.Seq > maxSeq {
							maxSeq = ev.Seq
						}
					}
					if drainSeq, _, _ := c.DrainLiveDeltaLocked(); drainSeq > maxSeq {
						maxSeq = drainSeq
					}
					err = c.St.SaveReleasingLock()
					if err == nil {
						c.Publish()
						_ = c.TruncateLiveDeltaAfterPublish(maxSeq)
					}
				}
				unlock()
				if err == nil {
					a.invalidateMemoryCaches("restore")
					a.warmMemoryPoolAsync()
					toast = t.s("恢复了；已立即回到本地出口", "Restored; immediately active on local exits")
				}
			} else {
				a.warmMemoryPoolAsync()
				a.scheduleLiveDeltaDrain()
				toast = t.s("已立即恢复；后台整理结束后同步写入主库", "Restored immediately via LiveDelta; primary state will persist after the active pass")
			}
			break
		}
		err = write(func(st *store.State) (bool, error) {
			return verb == curate.ActDelete || verb == curate.ActCatAdd || verb == curate.ActCatRemove, c.UserAct(id, verb, value)
		})
		if err == nil {
			toast = map[string]string{curate.ActEdit: t.s("改好了：以后整理不会覆盖你的版本", "Saved: curation never overwrites your wording"),
				curate.ActPin: t.s("钉住了", "Pinned"), curate.ActUnpin: t.s("取消钉住了", "Unpinned"),
				curate.ActDelete:    t.s("删掉了，也撤出了出口；可以恢复", "Deleted and withdrawn from the exits; it can be restored"),
				curate.ActRestore:   t.s("恢复了；下一次整理后回到出口", "Restored; back in the exits after the next run"),
				curate.ActCatAdd:    t.s("加上分类了：按分类和场景用", "Category added: used by category and scene"),
				curate.ActCatRemove: t.s("去掉分类了：以后整理不会再自动加回来", "Category removed: curation will not add it back")}[verb]
		}
	case strings.HasPrefix(act, "pick:"):
		keep, drop, _ := strings.Cut(strings.TrimPrefix(act, "pick:"), ":")
		err = write(func(st *store.State) (bool, error) {
			if err := c.UserAct(keep, curate.ActPin, ""); err != nil {
				return false, err
			}
			return true, c.UserAct(drop, curate.ActWrong, "picked the other in a conflict")
		})
		toast = t.s("按你选的那条：另一条撤出出口，还留着", "Kept the one you picked; the other is withdrawn from the exits and kept")
	case act == "mark":
		// When marking entries wrong/right while Daily/Weekly holds runMu/St.Lock(), write lock-free
		// to live-delta.jsonl so local exits update in < 1s without blocking UI actions.
		hasSpeakerCheck := false
		var wrongIDs, wrongUnsupIDs, rightIDs []string
		for k, v := range values {
			if v == "" || v == "none" {
				continue
			}
			switch {
			case strings.HasPrefix(k, "s:"):
				hasSpeakerCheck = true
			case strings.HasPrefix(k, "m:"):
				id := strings.TrimPrefix(k, "m:")
				switch v {
				case curate.ActWrong:
					wrongIDs = append(wrongIDs, id)
				case "unsupported":
					wrongUnsupIDs = append(wrongUnsupIDs, id)
				case curate.ActRight:
					rightIDs = append(rightIDs, id)
				}
			}
		}
		if !hasSpeakerCheck && (len(wrongIDs)+len(wrongUnsupIDs)+len(rightIDs) > 0) {
			a.ensureLiveDeltaHooks()
			var batch []store.LiveDeltaEvent
			if len(wrongIDs) > 0 {
				evs, _ := a.buildLiveDeltaTombstoneEvents(store.LiveDeltaMarkWrong, wrongIDs, "user", "", "")
				batch = append(batch, evs...)
			}
			if len(wrongUnsupIDs) > 0 {
				evs, _ := a.buildLiveDeltaTombstoneEvents(store.LiveDeltaMarkWrong, wrongUnsupIDs, "user", "unsupported", "")
				batch = append(batch, evs...)
			}
			if len(rightIDs) > 0 {
				evs, _ := a.buildLiveDeltaTombstoneEvents(store.LiveDeltaRestore, rightIDs, "user", "", "")
				batch = append(batch, evs...)
			}
			if unlock, ok := c.TryLockPrimary(); !ok {
				if _, _, aerr := c.St.LiveDelta().AppendBatch(batch); aerr != nil {
					return "", true, aerr
				}
				a.warmMemoryPoolAsync()
				a.scheduleLiveDeltaDrain()
				// The verdict is durably queued via LiveDelta; mirror the
				// double-key correction events from the current entries (slot,
				// value and evidence coordinates are unchanged by the verdict).
				// Finish the correction-log writes before announcing the change so a hub reread sees them.
				a.syncCorrectionVerdictIDs(wrongIDs, curate.ActWrong)
				a.syncCorrectionVerdictIDs(wrongUnsupIDs, curate.ActWrong)
				a.syncCorrectionVerdictIDs(rightIDs, curate.ActRight)
				a.invalidateMemoryCaches("delta")
				if len(wrongIDs)+len(wrongUnsupIDs) > 0 {
					toast = t.s("记成不对：已立即撤出本地出口，后台整理结束后同步主库", "Marked wrong: suppressed immediately via LiveDelta; primary state will persist after the active pass")
				} else {
					toast = t.s("记下了：已立即生效，后台整理结束后同步主库", "Noted immediately via LiveDelta; primary state will persist after the active pass")
				}
				break
			} else {
				unlock()
			}
		}
		n := 0
		// IDs whose verdict actually changed in this commit, used to append the
		// matching corrections.jsonl tombstone/untombstone events.
		var changedWrongIDs, changedRightIDs []string
		err = write(func(st *store.State) (bool, error) {
			withdraw := false
			for k, v := range values {
				if v == "" || v == "none" {
					continue
				}
				switch {
				case strings.HasPrefix(k, "m:"):
					id := strings.TrimPrefix(k, "m:")
					if st.Entries[id] == nil {
						_, _ = c.St.FaultIn(id) // marked from a page that listed it before it went cold
					}
					e := st.Entries[id]
					if e == nil || lastMark(e.Verdicts) == v {
						continue
					}
					verb, note := v, ""
					if v == "unsupported" {
						verb, note = curate.ActWrong, "unsupported"
					}
					if err := c.UserAct(id, verb, note); err != nil {
						return false, err
					}
					n++
					withdraw = withdraw || verb == curate.ActWrong
					if verb == curate.ActWrong {
						changedWrongIDs = append(changedWrongIDs, id)
					} else if verb == curate.ActRight {
						changedRightIDs = append(changedRightIDs, id)
					}
				case strings.HasPrefix(k, "s:"):
					if a.c != nil && a.c.St != nil && a.c.St.LazyLedgersActive() {
						if rel, err := a.c.St.AcquireLedger(store.LedgerDomainTelemetry); err == nil {
							defer rel()
						}
					}
					for _, chk := range st.SpeakerChecks {
						if speakerKey(chk) == k {
							if err := c.MarkSpeakerCheck(chk.Ref, chk.Day, chk.N, v); err != nil {
								return false, err
							}
							n++
							break
						}
					}
				}
			}
			return withdraw, nil
		})
		if err == nil && n > 0 {
			toast = t.s("记下了", "Noted")
			if values != nil && slices.ContainsFunc(mapValues(values), func(v string) bool { return v == "wrong" || v == "unsupported" }) {
				toast = t.s("记成不对：已撤出出口，留作反例", "Marked wrong: withdrawn from the exits and kept as a counter-example")
			}
			// Sync double-key correction events for the verdict transitions
			// just committed (wrong -> tombstone, right -> untombstone).
			a.syncCorrectionVerdictIDs(changedWrongIDs, curate.ActWrong)
			a.syncCorrectionVerdictIDs(changedRightIDs, curate.ActRight)
			if len(changedWrongIDs) > 0 {
				a.invalidateMemoryCaches("mark_wrong")
			} else if len(changedRightIDs) > 0 {
				a.invalidateMemoryCaches("restore")
			}
		}
	case act == "switch":
		for k, v := range values {
			key, ok := strings.CutPrefix(k, "sw:")
			if !ok {
				continue
			}
			value := map[string]string{"true": "on", "false": "off"}[v]
			if err = switchKeyOK(key, value); err != nil {
				return "", true, err
			}
			err = write(func(st *store.State) (bool, error) {
				setSwitch(st, key, value, time.Now())
				return value == "off" || strings.HasPrefix(key, entry.K22Resident), nil
			})
			toast = t.f("%s 改成%s", "%s set %s", key, onOff(t, value))
		}
	case act == "k2" || act == "k17":
		for k, v := range values {
			key := ""
			switch {
			case act == "k17" && k == "k17":
				key = entry.K17DigScope
			case act == "k2" && strings.HasPrefix(k, "k2:"):
				key = entry.K2Judgement + "." + strings.TrimPrefix(k, "k2:")
			default:
				continue
			}
			if err = switchKeyOK(key, v); err != nil {
				return "", true, err
			}
			err = write(func(st *store.State) (bool, error) {
				setSwitch(st, key, v, time.Now())
				return v == "off", nil
			})
			toast = t.f("%s 改成%s", "%s set %s", key, onOff(t, v))
		}
	case act == "people:merge":
		persons := splitMulti(values["merge_people"])
		if len(persons) < 2 {
			return t.s("至少选两张卡", "Pick at least two cards"), true, nil
		}
		err = write(func(st *store.State) (bool, error) {
			if m, ok := any(c).(personMerger); ok {
				_, err := m.MergePersons(persons, strings.TrimSpace(values["merge_name"]))
				return false, err
			}
			mergePersons(st, persons, strings.TrimSpace(values["merge_name"]), time.Now())
			return false, nil
		})
		toast = t.s("合成一个人了：只记在插件里，可以拆开", "Merged: kept in the curator only, and can be split again")
	case strings.HasPrefix(act, "people:split:"):
		id := strings.TrimPrefix(act, "people:split:")
		err = write(func(st *store.State) (bool, error) {
			if m, ok := any(c).(personMerger); ok {
				return false, m.SplitPersons(id)
			}
			st.PersonMerges = slices.DeleteFunc(st.PersonMerges, func(m entry.PersonMerge) bool { return m.ID == id })
			return false, nil
		})
		toast, s.Open = t.s("拆开了", "Split"), ""
	case act == "people:add" || strings.HasPrefix(act, "people:addone:") || strings.HasPrefix(act, "people:remove:"):
		who, choice := values["add_person"], people.Added
		switch {
		case strings.HasPrefix(act, "people:addone:"):
			who = strings.TrimPrefix(act, "people:addone:")
		case strings.HasPrefix(act, "people:remove:"):
			who, choice = strings.TrimPrefix(act, "people:remove:"), people.Removed
		}
		if !strings.HasPrefix(who, "person:") {
			return t.s("选一个人", "Pick someone"), true, nil
		}
		err = write(func(st *store.State) (bool, error) {
			people.Set(c.St.MutateContacts(), who, personName(st, who, t), choice, time.Now().In(c.Loc).Format("2006-01-02"))
			return choice == people.Removed, nil
		})
		toast = map[string]string{people.Added: t.s("加到名单了", "Added to the list"), people.Removed: t.s("移出名单了", "Removed from the list")}[choice]
	case strings.HasPrefix(act, "type:"):
		op, f, _ := strings.Cut(strings.TrimPrefix(act, "type:"), ":")
		te, ok := any(c).(typeEditor)
		if !ok {
			return t.s("改类型要等整理包（P3）合入后才能用：现在不改条目", "Renaming and merging types needs the consolidation package (P3); nothing was changed"), true, nil
		}
		err = write(func(st *store.State) (bool, error) {
			if op == "rename" {
				to := strings.TrimSpace(values["type_to"])
				if to == "" {
					return false, fmt.Errorf("%s", t.s("新名字不能是空的", "the new name is empty"))
				}
				return false, te.RenameType(entry.Facet(f), values["type_from"], to)
			}
			from := slices.DeleteFunc(splitMulti(values["type_merge"]), func(x string) bool { return x == values["type_into"] })
			if len(from) == 0 {
				return false, fmt.Errorf("%s", t.s("选要合进去的类型", "pick the types to merge"))
			}
			return false, te.MergeTypes(entry.Facet(f), values["type_into"], from...)
		})
		toast = t.s("改好了", "Done")
	default:
		return "", false, nil
	}
	return toast, true, err
}

func mapValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// splitMulti reads a multichoice field's value: the apps send the chosen values joined by commas (or newlines).
func splitMulti(v string) []string {
	var out []string
	for _, x := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '\n' }) {
		if x = strings.TrimSpace(x); x != "" && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// mergePersons records that several person entries are one person (5.7): a person already in a merge brings it
// along. Kept in the curator only.
func mergePersons(st *store.State, persons []string, name string, now time.Time) {
	var all []string
	keep := st.PersonMerges[:0]
	for _, m := range st.PersonMerges {
		if slices.ContainsFunc(m.Persons, func(p string) bool { return slices.Contains(persons, p) }) {
			all = append(all, m.Persons...)
			if name == "" {
				name = m.Name
			}
			continue
		}
		keep = append(keep, m)
	}
	all = uniq(append(all, persons...))
	st.PersonMerges = append(keep, entry.PersonMerge{ID: "pm-" + hashKey(all...), Persons: all, Name: name, At: now.UTC().Format(time.RFC3339)})
}

func uniq(xs []string) []string {
	var out []string
	for _, x := range xs {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// withdraw compiles the exits at once after a change that can only take things out ("wrong", delete, a switch
// off), so they are gone from the exits now rather than after the next daily pass. Only what is in the exits now is
// compiled (nothing new comes in here: new entries wait for the daily pass, which also rewrites them), and without a
// model (a line already rewritten is reused; nothing waits for the model, the hub gives a page 20 seconds). Call it
// with the store's lock held.
func (a *app) withdraw(ctx context.Context) {
	c := a.c
	s := c.St.S
	// Keep profile-summary.json immediately consistent whenever an entry is withdrawn or marked wrong.
	profLang := c.Config().Language
	if profLang == "" {
		profLang = c.Lang
	}
	if prev, err := profile.Load(c.St.Dir); err == nil && prev != nil {
		_, _ = profile.Refresh(ctx, s, c.St.Dir, profile.Options{Provider: c.ProfileInput, Lang: profLang, SkipModel: true, Force: true})
	}
	in := exitIndex(c.St.Dir)
	if len(in) == 0 {
		return // nothing in any exit yet
	}
	// Ensure Graph is materialized while exits.Compile rebuilds project pages with graph relations.
	if relGraph, lerr := c.St.AcquireLedger(store.LedgerDomainGraph); lerr == nil {
		defer relGraph()
	}
	// Build a lightweight shallow projection containing only currently exported entries and People cards
	// (eliminates full State.Clone() on user withdrawal actions).
	sub := *s
	sub.Entries = make(map[string]*entry.Entry, len(in)+64)
	for id, e := range s.Entries {
		// Cards stay: their evaluations and inferences make never_quote.txt, and their tips exit E.
		if len(in[id]) > 0 || e.Facet == entry.People {
			sub.Entries[id] = e
		}
	}
	sub.Exits = store.CloneExits(s.Exits)
	localMut := func(id string) *entry.Entry {
		e := sub.Entries[id]
		if e == nil {
			return nil
		}
		cp := e.Clone()
		sub.Entries[id] = cp
		return cp
	}
	lang := c.Config().Language
	if lang == "" {
		lang = c.Lang
	}
	var projects []entry.KBProject
	if sub.Exits != nil {
		projects = sub.Exits.Projects
	}
	claimsIn := a.claimsInputForWithdrawal(&sub, s)
	defer attachScopedClaimsCaches(&sub, &claimsIn)()
	rep, err := exits.Compile(ctx, &sub, exits.Options{Dir: c.St.Dir, Lang: lang, Loc: c.Loc, Hub: c.Hub, Run: "page", Projects: projects,
		ClaimsSource: claimsIn.Source, ClaimsBase: claimsIn.Base,
		Event: func(ev entry.Event) { _ = c.St.AppendEvents(ev) }, MutateEntry: localMut, Logf: a.logf})
	if err != nil {
		a.logf("enkeep-memory: withdraw: %v", err)
		return
	}
	s.Exits = sub.Exits
	if rep.Deferred {
		a.logf("enkeep-memory: withdraw: exit A held back (it would add entries)")
	}
}

// ledgerRuleIsConfirmedHard resolves ref against a freshly reloaded ledger snapshot so portrait rejection
// never applies the lineage retirement path to a confirmed-hard rule.
func (a *app) ledgerRuleIsConfirmedHard(ref string) bool {
	if a == nil || strings.TrimSpace(ref) == "" {
		return false
	}
	h := a.ensureLedger()
	if h == nil {
		return false
	}
	_ = h.Reload()
	s := h.Snapshot()
	return s != nil && ledger.IsConfirmedHardRule(s.Resolve(ref))
}

// mutatePortrait loads (or deterministically initializes) portrait.json, applies fn under the store lock,
// atomically persists portrait.json, updates the in-memory snapshot, and warms the memory pool. The hub
// notification is sent only after the portrait save succeeds and the store lock is released.
func (a *app) mutatePortrait(fn func(st *store.State, pt *portrait.Portrait, now string) (bool, error)) error {
	if a.c == nil || a.c.St == nil {
		return fmt.Errorf("curator not ready")
	}
	changed := false
	a.c.St.Lock()
	err := a.mutatePortraitLocked(func(st *store.State, pt *portrait.Portrait, now string) (bool, error) {
		ok, fnErr := fn(st, pt, now)
		if fnErr == nil && ok {
			changed = true
		}
		return ok, fnErr
	})
	a.c.St.Unlock()
	if err == nil && changed {
		a.invalidateMemoryCaches("portrait")
	}
	return err
}

// mutatePortraitLocked executes fn against portrait.json assuming the caller already holds a.c.St.Lock().
func (a *app) mutatePortraitLocked(fn func(st *store.State, pt *portrait.Portrait, now string) (bool, error)) error {
	if a.c == nil || a.c.St == nil {
		return fmt.Errorf("curator not ready")
	}
	dir := a.c.St.Dir
	a.portraitIOMu.Lock()
	pt, err := portrait.LoadExisting(dir)
	if err != nil {
		a.portraitIOMu.Unlock()
		return err
	}
	if pt == nil {
		pt = portrait.Build(a.c.St.S, portrait.BuildOptions{
			Now:                time.Now(),
			Lang:               a.prefLang(),
			DataThrough:        latestActiveDay(a.c.St.S),
			LedgerItems:        a.ledgerResidentItems(a.c.St.S),
			RejectedLineages:   a.sharedRejectedLineages(),
			ApplicabilityMerge: a.applicabilityMergeMode(),
		})
	}
	now := time.Now().UTC().Format(time.RFC3339)
	changed, err := fn(a.c.St.S, pt, now)
	if err != nil {
		a.portraitIOMu.Unlock()
		return err
	}
	if !changed {
		a.portraitIOMu.Unlock()
		return nil
	}
	raw, dev, ino, err := portrait.SaveBytes(dir, pt)
	if err != nil {
		a.portraitIOMu.Unlock()
		return err
	}
	fp := store.StatFingerprintWithHashAndIdentity(filepath.Join(dir, portrait.FileName), raw, dev, ino)
	if err := portrait.RecordShadowSnapshot(dir, pt, time.Now()); err != nil {
		a.logf("portrait shadow snapshot not written: %v", err)
	}
	a.swapPortraitLocked(pt, dir, fp, fp.Exists)
	a.portraitIOMu.Unlock()
	a.invalidateLocalMemoryCaches()
	a.warmMemoryPoolAsync()
	return nil
}
