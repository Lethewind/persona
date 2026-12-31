// @vitest-environment node
// One set of state names on the web (#3415): the words live in lib-state-labels.json, and no other namespace defines a
// state name again or brings back one of the old variants (Waiting for you / In progress / To review / Mark all as read…).
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { markAllSeenLabel, STATE_LABEL, stateCount, stateName, waitName, type StateName, type WaitReason, type LegacyWaitReason } from "./state-labels";
import { waitSummary } from "./state-label-more";

const ZH = join(__dirname, "../i18n/locales/zh-Hans");

/** The names only an agent's or a task's state has (lib-state-labels.json). Done, Unknown, Interrupted… also name other
 *  things (a tool call, a project, a CI check), so they are not checked. */
const NAMES = ["需要你", "完成未看", "已看", "未运行", "待唤醒", "待你回复", "刚做完待看", "待跟进", "全部标为已看",
  "等前置任务", "等合入 / 部署", "等外部", "等后台任务", "等自动重试", "暂停中（不需要你）"];

/** Names a page used before #3415 for one of those states. */
const OLD = ["等你", "在等你", "在做", "工作中", "待查看", "做完", "做完了", "做完了，还没看", "停着", "等你处理", "需要你处理", "正在工作", "待回答", "全部标为已读"];

/** The same word meaning something else: an inbox item's tier, or a task waiting for its owner (#5732).
 *  (A file marked viewed in a code review says 已查看, #6072.) */
const OTHER_MEANING = new Set([
  "lib-inbox.tier_action", "todos.section_waiting", "chat-navrail.mark_needs_you",
  "chat-navrail.filter_needs_you", "chat-sessionoverview.status_needs_you", "conversation-topics.todo_needs_you",
  "sidebar.subagents_need_you", "spatial.agents_state_needs_you", "tasks-core.filter_needs_you", "tasks-core.phase_needs_you",
  "tasks-core.section_ask",
]);

function others(): [string, string][] {
  const out: [string, string][] = [];
  for (const f of readdirSync(ZH).filter((f) => f.endsWith(".json") && f !== "lib-state-labels.json")) {
    const ns = f.replace(/\.json$/, "");
    for (const [k, v] of Object.entries(JSON.parse(readFileSync(join(ZH, f), "utf8")) as Record<string, string>)) out.push([`${ns}.${k}`, v]);
  }
  return out;
}

describe("state names", () => {
  beforeAll(() => initI18n("zh-Hans"));

  it("are the docs/protocol/i18n.md glossary's", () => {
    expect(STATE_LABEL).toEqual({ error: "出错", done: "已完成", needs_you: "需要你", working: "进行中", unread: "完成未看", idle: "已看", offline: "未运行", unknown: "未知" });
    const names: Record<StateName, string> = {
      error: "出错", needs_you: "需要你", working: "进行中", unread: "完成未看", idle: "已看", offline: "未运行", unknown: "未知",
      waiting: "待唤醒", bg_waiting: "后台等待中", background: "正在后台工作", awaits_reply: "待你回复", just_finished: "刚做完待看", paused: "已暂停", done: "已完成", interrupted: "已中断", follow_up: "待跟进", not_started: "未开始", queued: "排队中", failed: "启动失败",
    };
    for (const [s, name] of Object.entries(names)) expect(stateName(s as StateName)).toBe(name);
    const waits: Record<LegacyWaitReason, string> = {
      owner: "需要你", prerequisite: "等前置任务", delivery: "等合入 / 部署", external: "等外部", background: "等后台任务", retry: "等自动重试", unknown: "暂停中（不需要你）",
    };
    for (const [r, name] of Object.entries(waits)) expect(waitName(r as WaitReason)).toBe(name);
    expect(stateCount("needs_you", 2)).toBe("2 个需要你");
    expect(stateCount("unread", 1)).toBe("1 个完成未看");
    expect(stateCount("bg_waiting", 2)).toBe("2 个后台等待中");
    expect(markAllSeenLabel()).toBe("全部标为已看");
    expect(markAllSeenLabel(3)).toBe("全部标为已看（3）");
  });

  it("are defined once: no other text is just a state name, old or new", () => {
    const words = new Set([...NAMES, ...OLD]);
    // the counts too: "3 need you"
    for (const n of NAMES) words.add(`{count} 个${n}`);
    const again = others().filter(([key, v]) => words.has(v) && !OTHER_MEANING.has(key)).map(([key, v]) => `${key}: ${v}`);
    expect(again, "take these from lib/state-labels.ts").toEqual([]);
  });

  it("say 已看 in a sentence about marking seen, never 已读", () => {
    const read = others().filter(([, v]) => /标为已读/.test(v)).map(([key]) => key);
    expect(read).toEqual([]);
  });
});

describe("waitSummary natural copy across locales", () => {
  const NOW = new Date("2026-11-17T12:00:00Z").getTime();

  // Dates format in the system's locale when it is in the interface language (formatLocale), and in the node
  // environment Node's navigator reports the process locale: an en-AU or en-GB machine wrote "8 Dec", not "Dec 8".
  // Pin a US English system so the expected words don't depend on the machine running the test. The local wall-clock
  // inputs ("2026-12-08 00:06") print the same in every time zone.
  beforeEach(() => {
    vi.stubGlobal("navigator", { language: "en-US", languages: ["en-US"] });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("renders natural, non-mechanical summaries across zh-Hans, en, and ja", async () => {
    try {
      await initI18n("zh-Hans");
      expect(waitSummary({ kind: "date", waiting_on: "2026-12-08 00:06" }, NOW)).toBe("12月8日 00:06 自动复查");
      expect(waitSummary({ kind: "date", waiting_on: "2027-01-05 09:00" }, NOW)).toBe("2027年1月5日 09:00 自动复查");
      expect(waitSummary({ kind: "date", waiting_on: "2026-12-08" }, NOW)).toBe("12月8日 自动复查");
      expect(waitSummary({ kind: "date", waiting_on: "下周二发布窗口" }, NOW)).toBe("下周二发布窗口 自动复查");
      expect(waitSummary({ kind: "date" }, NOW)).toBe("定时复查");
      expect(waitSummary({ kind: "external_event", waiting_on: "上游 noderunner 进展" }, NOW)).toBe("等 上游 noderunner 进展");
      expect(waitSummary({ kind: "external_event", waiting_on: "等待上游构建完成" }, NOW)).toBe("等待上游构建完成");
      expect(waitSummary({ kind: "external_event" }, NOW)).toBe("等外部进展");
      expect(waitSummary({ kind: "pr_merge", waiting_on: "PR #123" }, NOW)).toBe("等 PR #123 合并");
      expect(waitSummary({ kind: "merge_review", waiting_on: "Sam" }, NOW)).toBe("等 Sam 评审合并");
      expect(waitSummary({ kind: "person_reply", waiting_on: "Alex" }, NOW)).toBe("等 Alex 回复");
      expect(waitSummary({ kind: "todo_handoff", waiting_on: "迁移数据库结构" }, NOW)).toBe("等 迁移数据库结构 完成");
      expect(waitSummary({ kind: "agent", waiting_on: "Verification" }, NOW)).toBe("等 Agent Verification");
      expect(waitSummary({ kind: "usage_limit", waiting_on: "Feedback Worker" }, NOW)).toBe("用量上限 · Feedback Worker");
      for (const text of [
        waitSummary({ kind: "date", waiting_on: "2026-12-08 00:06" }, NOW),
        waitSummary({ kind: "external_event", waiting_on: "上游进展" }, NOW),
        waitSummary({ kind: "merge_review", waiting_on: "Sam" }, NOW),
        waitSummary({ kind: "pr_merge", waiting_on: "PR #123" }, NOW),
      ]) {
        expect(text).not.toMatch(/等待指定日期：|等待外部变化：|等待评审或合并：|PR 合并：/);
      }

      await initI18n("en");
      expect(waitSummary({ kind: "date", waiting_on: "2026-12-08 00:06" }, NOW)).toBe("Auto-recheck Dec 8, 00:06");
      expect(waitSummary({ kind: "date", waiting_on: "2026-12-08" }, NOW)).toBe("Auto-recheck Dec 8");
      expect(waitSummary({ kind: "date", waiting_on: "Launch day" }, NOW)).toBe("Scheduled for Launch day");
      expect(waitSummary({ kind: "date" }, NOW)).toBe("Scheduled recheck");
      expect(waitSummary({ kind: "external_event", waiting_on: "App Store Review" }, NOW)).toBe("Waiting on App Store Review");
      expect(waitSummary({ kind: "external_event", waiting_on: "Waiting for CI checks" }, NOW)).toBe("Waiting for CI checks");
      expect(waitSummary({ kind: "external_event" }, NOW)).toBe("Waiting on external update");
      expect(waitSummary({ kind: "pr_merge", waiting_on: "PR #123" }, NOW)).toBe("Waiting for PR #123 to merge");
      expect(waitSummary({ kind: "merge_review", waiting_on: "Sam" }, NOW)).toBe("Waiting on Sam for review");
      expect(waitSummary({ kind: "person_reply", waiting_on: "Alex" }, NOW)).toBe("Waiting on Alex to reply");
      expect(waitSummary({ kind: "todo_handoff", waiting_on: "API migration" }, NOW)).toBe("Waiting on API migration");
      expect(waitSummary({ kind: "agent", waiting_on: "Verification" }, NOW)).toBe("Waiting on Verification");
      expect(waitSummary({ kind: "usage_limit", waiting_on: "Feedback Worker" }, NOW)).toBe("Usage limit · Feedback Worker");
      expect(waitSummary({ kind: "person_reply" }, NOW)).toBe("Waiting for a reply");
      for (const text of [
        waitSummary({ kind: "date", waiting_on: "2026-12-08 00:06" }, NOW),
        waitSummary({ kind: "external_event", waiting_on: "CI checks" }, NOW),
        waitSummary({ kind: "merge_review", waiting_on: "Sam" }, NOW),
        waitSummary({ kind: "pr_merge", waiting_on: "PR #123" }, NOW),
        waitSummary({ kind: "person_reply", waiting_on: "Alex" }, NOW),
      ]) {
        expect(text).not.toMatch(/^(?:Date|External change|Review or merge|PR merge|Reply):/);
      }

      await initI18n("ja");
      expect(waitSummary({ kind: "date", waiting_on: "2026-12-08 00:06" }, NOW)).toBe("12月8日 00:06 に自動確認");
      expect(waitSummary({ kind: "date", waiting_on: "リリース枠" }, NOW)).toBe("リリース枠 に自動確認");
      expect(waitSummary({ kind: "date" }, NOW)).toBe("予定日時に自動確認");
      expect(waitSummary({ kind: "external_event", waiting_on: "App Store Review" }, NOW)).toBe("App Store Review 待ち");
      expect(waitSummary({ kind: "external_event", waiting_on: "外部レビュー待ち" }, NOW)).toBe("外部レビュー待ち");
      expect(waitSummary({ kind: "external_event" }, NOW)).toBe("外部の進展待ち");
      expect(waitSummary({ kind: "pr_merge", waiting_on: "PR #123" }, NOW)).toBe("PR #123 のマージ待ち");
      expect(waitSummary({ kind: "merge_review", waiting_on: "Sam" }, NOW)).toBe("Sam のレビュー・マージ待ち");
      expect(waitSummary({ kind: "person_reply", waiting_on: "Alex" }, NOW)).toBe("Alex の返信待ち");
      expect(waitSummary({ kind: "todo_handoff", waiting_on: "API移行" }, NOW)).toBe("API移行 の完了待ち");
      expect(waitSummary({ kind: "agent", waiting_on: "Verification" }, NOW)).toBe("エージェント Verification 待ち");
      expect(waitSummary({ kind: "usage_limit", waiting_on: "Feedback Worker" }, NOW)).toBe("利用上限 · Feedback Worker");
      for (const text of [
        waitSummary({ kind: "date", waiting_on: "2026-12-08 00:06" }, NOW),
        waitSummary({ kind: "external_event", waiting_on: "App Store Review" }, NOW),
        waitSummary({ kind: "merge_review", waiting_on: "Sam" }, NOW),
        waitSummary({ kind: "pr_merge", waiting_on: "PR #123" }, NOW),
      ]) {
        expect(text).not.toMatch(/日付待ち：|外部の変更待ち：|レビュー・マージ待ち：|PR のマージ：/);
      }
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it("formats wake_at/until for targetless date waits and falls back cleanly on blank targets", async () => {
    try {
      await initI18n("en");
      const wake = "2026-11-25T09:00:00Z";
      const fromWake = waitSummary({ kind: "date", waiting_on: "   ", wake_at: wake }, NOW);
      expect(fromWake).toMatch(/^Auto-recheck /);
      expect(fromWake).not.toContain("2026-11-25T09:00:00Z");

      const fromReason = waitSummary({ kind: "date", waiting_on: "  ", reason: "After quarterly planning" }, NOW);
      expect(fromReason).toBe("After quarterly planning");

      const watchStub = {
        park_at: "2026-11-17T10:00:00Z", machine: "computer", command: "check-build",
        interval_s: 60, timeout_s: 10, trigger: "exit_code" as const, exit_code: 0, risk: "low" as const,
      };
      expect(waitSummary({ kind: "external_event", watch: watchStub }, NOW)).toBe("Watching for a change");
      expect(waitSummary({ kind: "external_event", waiting_on: "Build", watch: watchStub }, NOW)).toBe("Waiting on Build");
      await initI18n("zh-Hans");
      expect(waitSummary({ kind: "external_event", watch: watchStub }, NOW)).toBe("等待检查条件");
      expect(waitSummary({ kind: "external_event", waiting_on: "构建完成", watch: watchStub }, NOW)).toBe("等 构建完成");
      await initI18n("ja");
      expect(waitSummary({ kind: "external_event", watch: watchStub }, NOW)).toBe("変化を待っています");
      await initI18n("en");

      const fromBlankExternal = waitSummary({ kind: "external_event", waiting_on: "  ", reason: "Upstream release window" }, NOW);
      expect(fromBlankExternal).toBe("Upstream release window");
    } finally {
      await initI18n("zh-Hans");
    }
  });
});
