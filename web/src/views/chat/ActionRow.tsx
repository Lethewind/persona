// One tool call in a work group (cindy's AgentActionRow): [status][verb][what it worked on][+N -N][›]. A command and
// the like open in place (what went in, what came out, in full); an edit folds its diff under it, closed at first, and
// a button on the row opens its whole change in the changes side panel (#32362); a read opens the file in the side panel.
import { lazy, PartBoundary } from "../LazyPart";
import { lazyPage } from "../../lib/lazy-page";
import { Fragment, memo, Suspense, useContext, useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { useExpanded } from "./expanded";
import { diffLines, type Op } from "../../lib/diff-lines";
import { fileName, toolFile } from "../../lib/files";
import { bytes } from "../../lib/format";
import { openPanel, useReadOnlyFile, type Panel } from "../../lib/panel";
import { useReadableWorkRows } from "../../lib/readable-work-rows";
import { getSession, useStore } from "../../lib/store";
import { interactionAwaitsCall } from "../../lib/approval-wait";
import { resultIsApprovalDenied } from "../../lib/approval-denied";
import { AwaitingMapContext } from "../../lib/awaiting-context";
import { readPersonaToolCall } from "../../lib/persona-tool-call";
import type { TaskIndex } from "../../lib/tasks";
import { taskBadge } from "../../lib/task-badge";
import { ownEntry, toolDisplayName, toolLabel } from "../../lib/turns";
import { personaToolVerb, SUBJECT_KEYS, toolChip } from "../../lib/tool-chips";
import type { Item } from "../../lib/types";
import { tsMs, workDuration, type ToolStep } from "../../lib/work-groups";
import { Button, cx, Spinner } from "../../ui/atoms";
import { DisclosureChevron } from "../../ui/Disclosure";
import { DisclosureBody } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import { SlotBoundary } from "../../core/SlotBoundary";
import { hasAnsi, plainAnsi } from "../../lib/ansi-escape";
import { NARROW, useMedia } from "../../ui/media-query";
import { patchDiffs, withoutCutMark } from "../../lib/tool-detail-reads";
import { changePath, editLines } from "../../lib/turn-changes";
import { useChatContext } from "./chat-context";
import { useFullText } from "./FullText";
import { hasStepDetail, showsResult } from "./step-detail-kind";
import { parseEphemeralBorrow, readsBorrow } from "../../lib/ephemeral-borrow";
import { useReveal } from "./search-reveal";
import { Thumb } from "./Steps";
import { turnCapsule } from "./TurnStatusCapsule";
import { t } from "../../i18n";

/** A tool call's own elapsed time, from its call timestamp to its result's (#8163). Both are transcript timestamps
 *  rather than provider-recorded timing; null when either is missing or unparseable, or the result predates the call. */
export function toolDurationMs(s: ToolStep): number | null {
  const start = tsMs(s.use.ts);
  const end = tsMs(s.result?.ts);
  return start !== null && end !== null && end >= start ? end - start : null;
}

/** Only reliable spans of at least 30 seconds warrant an action-row duration; unfinished calls do not guess. */
export function toolDurationLabel(s: ToolStep): string | null {
  const ms = toolDurationMs(s);
  return ms !== null && ms >= 30_000 ? workDuration(ms) : null;
}

// A plan or questions are drawn only once their step is opened (step-detail-kind.ts says which steps have one), so the
// detail's chunk loads then, or as the pointer or focus reaches such a row: not on every first screen.
const StepDetail = lazyPage(() => import("./StepDetail").then((m) => m.StepDetail));
// Likewise an edit's diff, and the colours of an output that has some.
const DiffBlocks = lazyPage(() => import("./DiffBlocks").then((m) => m.DiffBlocks));
const AnsiOutput = lazyPage(() => import("./AnsiOutput").then((m) => m.AnsiOutput));
// L3 per-step attribution badges load lazily only when a step with telemetry is expanded (#13054).
const StepTelemetry = lazy(() => import("./StepTelemetry").then((m) => m.StepTelemetry));

/** The row's chrome, shared with the thought rows (ThinkingRow.tsx) so a mixed list reads as one (cindy's
 *  activityRowChrome): radius, padding, the hover lift. On a touch screen a row is a finger tall (40). */
export const ROW_CHROME = "flex w-full min-w-0 gap-1.5 rounded-[8px] px-2 py-[3px] [@media(pointer:coarse)]:min-h-10 text-left";
export const ROW_HOVER = "group select-none transition-colors duration-150 hover:bg-tool-hover motion-reduce:transition-none";
const ROW = `${ROW_CHROME} items-center ${ROW_HOVER}`;
/** What an opened row holds: its input and output, or an edit's failure (#32362). */
const DETAIL_BOX = "mx-2 mt-1 mb-1 cursor-text rounded-[6px] border border-line bg-neutral-bubble px-[10px] py-2 font-mono text-ink select-text";
export const CHEVRON_SLOT = "ml-auto flex size-[18px] shrink-0 items-center justify-center rounded-[8px] text-ink-3 transition-colors duration-150 group-hover:bg-hover-2 motion-reduce:transition-none";
export const STATUS_SLOT = "inline-flex h-[18px] w-4 shrink-0 items-center justify-center text-ink-3";
/** An edit row's Open in side panel button (#32362): left of the chevron, the size of its slot, a finger's target on a
 *  touch screen. The row keeps an empty slot of the same size where it sits over the row (ActionRowView). */
const SIDE_SLOT = "size-4.5 shrink-0 pointer-coarse:size-7";

const COMMAND_TOOLS = new Set(["Bash", "exec_command", "Shell", "shell", "PowerShell", "run_command"]);
const FILE_TOOLS = new Set(["Read", "Edit", "Write", "MultiEdit", "NotebookEdit"]);
export const DIFF_TOOLS = new Set(["Edit", "Write", "MultiEdit", "NotebookEdit"]);

/** cindy's verbAggregator (its Chinese wording is the zh-Hans text). */
const VERB: Record<string, string> = {
  Edit: t("chat-actionrow.verb_edit"),
  MultiEdit: t("chat-actionrow.verb_edit"),
  NotebookEdit: t("chat-actionrow.verb_edit"),
  Write: t("chat-actionrow.verb_create"),
  Bash: t("chat-actionrow.verb_run"),
  exec_command: t("chat-actionrow.verb_run"),
  shell: t("chat-actionrow.verb_run"),
  Read: t("chat-actionrow.verb_read"),
  TodoWrite: t("chat-actionrow.verb_update"),
  Glob: t("chat-actionrow.verb_search"),
  Grep: t("chat-actionrow.verb_search"),
  LS: t("chat-actionrow.verb_list"),
  WebFetch: t("chat-actionrow.verb_visit"),
  WebSearch: t("chat-actionrow.verb_visit"),
};

/** Claude Code's newer tools (iOS ToolPresentation.knownVerb, #2986): what each did, then what it was about. */
const DONE: Record<string, string> = {
  TaskCreate: t("chat-actionrow.verb_task_create"),
  TaskUpdate: t("chat-actionrow.verb_task_update"),
  TaskList: t("chat-actionrow.verb_task_list"),
  TaskGet: t("chat-actionrow.verb_task_get"),
  TaskStop: t("chat-actionrow.verb_task_stop"),
  KillShell: t("chat-actionrow.verb_task_stop"),
  KillBash: t("chat-actionrow.verb_task_stop"),
  TaskOutput: t("chat-actionrow.verb_task_output"),
  BashOutput: t("chat-actionrow.verb_task_output"),
  SendMessage: t("chat-actionrow.verb_send_message"),
  ListAgents: t("chat-actionrow.verb_list_agents"),
  ScheduleWakeup: t("chat-actionrow.verb_schedule_wakeup"),
  CronCreate: t("chat-actionrow.verb_cron_create"),
  CronList: t("chat-actionrow.verb_cron_list"),
  CronDelete: t("chat-actionrow.verb_cron_delete"),
  RemoteTrigger: t("chat-actionrow.verb_remote_trigger"),
  Monitor: t("chat-actionrow.verb_monitor"),
  LSP: t("chat-actionrow.verb_lsp"),
  EnterWorktree: t("chat-actionrow.verb_enter_worktree"),
  ExitWorktree: t("chat-actionrow.verb_exit_worktree"),
  SendUserFile: t("chat-actionrow.verb_send_file"),
  Artifact: t("chat-actionrow.verb_artifact"),
  PushNotification: t("chat-actionrow.verb_push_notification"),
  ReportFindings: t("chat-actionrow.verb_report_findings"),
  ToolSearch: t("chat-actionrow.verb_load_tools"),
  WaitForMcpServers: t("chat-actionrow.verb_wait_mcp"),
  ListMcpResourcesTool: t("chat-actionrow.verb_list_mcp_resources"),
  ReadMcpResourceTool: t("chat-actionrow.verb_read_mcp_resource"),
  Skill: t("chat-actionrow.verb_skill"),
};

const PARAM_MAX = 60;

export function truncateParam(text: string, max = PARAM_MAX): string {
  const t = text.trim();
  return t.length <= max ? t : `${t.slice(0, Math.max(0, max - 3)).trimEnd()}...`;
}

const str = (v: unknown) => (typeof v === "string" ? v.trim() : "");
/** A command call's command (Codex sends it as an argv array). */
const commandOf = (inp: Record<string, unknown>) => (Array.isArray(inp.command) ? (inp.command as unknown[]).join(" ") : str(inp.command) || str(inp.cmd));

export interface ActionPresentation {
  /** Localized action verb. */
  verb?: string;
  param?: { text: string; title?: string };
  /** The path of the file the call worked on. */
  file?: string;
}

/** How a call reads in its row (cindy's describeToolUse + extractDisplayParam). */
export function presentAction(use: Item): ActionPresentation {
  const { name = "", input: inp = {} } = readPersonaToolCall(use);
  if (COMMAND_TOOLS.has(name)) {
    const cmd = commandOf(inp);
    return cmd
      ? { verb: VERB[name] ?? t("chat-actionrow.verb_run"), param: { text: cmd, title: cmd } }
      : { verb: t("chat-actionrow.verb_run_command") };
  }
  if (FILE_TOOLS.has(name)) {
    const path = toolFile(name, inp)?.path ?? "";
    return { verb: VERB[name], ...(path ? { file: path, param: { text: truncateParam(fileName(path)), title: path } } : {}) };
  }
  if (name === "Grep" || name === "Glob") {
    const subject = [str(inp.pattern), str(inp.path) || str(inp.glob)].filter(Boolean).join(" · ");
    return { verb: VERB[name], param: { text: truncateParam(subject), title: subject } };
  }
  if (name === "WebFetch") return { verb: VERB[name], param: { text: truncateParam(str(inp.url)), title: str(inp.url) } };
  if (name === "WebSearch") return { verb: VERB[name], param: { text: truncateParam(str(inp.query)) } };
  if (name === "LS") return { verb: VERB[name], param: { text: truncateParam(str(inp.path)) } };
  if (name.startsWith("mcp__")) {
    // Persona's own tools read as what they do ("Read Agent chat"), then what they were given
    const own = personaToolVerb(name);
    if (own) {
      const what = [own.what, toolChip(use)].filter(Boolean).join(" · ");
      return { verb: own.verb, ...(what ? { param: { text: truncateParam(what), title: name } } : {}) };
    }
    // another server's tool in words ("GitHub · Create issue"), then what it was given
    const what = [toolDisplayName(name), toolChip(use)].filter(Boolean).join(" · ");
    return { verb: t("chat-actionrow.verb_call"), param: { text: truncateParam(what), title: name } };
  }
  const chip = toolChip(use);
  const done = ownEntry(DONE, name);
  if (done) return { verb: done, ...(chip ? { param: { text: truncateParam(chip), title: chip } } : {}) };
  return { verb: ownEntry(VERB, name) ?? t("chat-actionrow.verb_call"), param: { text: truncateParam(chip ? `${toolLabel(name)} · ${chip}` : toolLabel(name)), title: chip || undefined } };
}

// ── diffs ──

/** A line diff of an edit's old and new text (lib/compare.ts's Myers diff); empty side or too big: all out, all in. Its
 *  lines are lib/turn-changes.ts editLines' (a final newline ends the last line where both sides allow it), which the
 *  changed-files card and the hub's folds count the same way. */
export function lineDiff(oldText: string, newText: string): Op[] {
  const [a, b] = editLines(oldText, newText);
  return (a.length && b.length && diffLines(a, b)) || [...a.map((text) => ({ kind: "del" as const, text })), ...b.map((text) => ({ kind: "add" as const, text }))];
}

/** An edit's changes, one diff per change (MultiEdit has several; Write is all new). */
export function editDiffs(use: Item): Op[][] | null {
  const inp = (use.tool_input ?? {}) as Record<string, unknown>;
  switch (use.tool_name) {
    case "Edit":
      // Codex: the patch as a unified diff (the hub maps a file change to an Edit with `diff`); Claude: old / new
      if (typeof inp.diff === "string") {
        // the hub sends an empty diff for a change with no text (an empty new file, a pure move): open the file instead
        const d = patchDiffs(inp.diff, str(inp.change));
        return d.length ? d : null;
      }
      return typeof inp.old_string === "string" || typeof inp.new_string === "string" ? [lineDiff(String(inp.old_string ?? ""), String(inp.new_string ?? ""))] : null;
    case "Write":
      return typeof inp.content === "string" ? [lineDiff("", inp.content)] : null;
    case "MultiEdit":
      return Array.isArray(inp.edits) ? (inp.edits as Record<string, unknown>[]).map((e) => lineDiff(String(e.old_string ?? ""), String(e.new_string ?? ""))) : null;
    case "NotebookEdit":
      return typeof inp.new_source === "string" ? [lineDiff("", inp.new_source)] : null;
  }
  return null;
}

/** Format diff blocks as unified diff text (`+`/`-`/` ` prefixed). */
export function formatUnifiedDiff(diffs: Op[][]): string {
  return diffs
    .map((block) =>
      block
        .map((l) => `${l.kind === "add" ? "+" : l.kind === "del" ? "-" : " "}${l.text}`)
        .join("\n"),
    )
    .join("\n@@\n");
}

export function diffStats(diffs: Op[][]): { add: number; del: number } {
  let add = 0;
  let del = 0;
  for (const d of diffs) for (const l of d) l.kind === "add" ? add++ : l.kind === "del" && del++;
  return { add, del };
}

/** What a call opens to in place: its input as text. */
export function inlineInput(use: Item): string {
  const name = use.tool_name ?? "";
  const inp = (use.tool_input ?? {}) as Record<string, unknown>;
  if (COMMAND_TOOLS.has(name)) {
    const { command, cmd, toolSummary, description, ...args } = inp;
    if (Array.isArray(command)) args.command = command;
    if (command && cmd) args.cmd = cmd;
    if (toolSummary && description !== toolSummary) args.description = description;
    return [commandOf(inp), argumentLines(args)].filter(Boolean).join("\n");
  }
  if (name === "Grep") return [`pattern: ${str(inp.pattern)}`, ...["path", "glob", "type", "output_mode"].filter((k) => str(inp[k])).map((k) => `${k}: ${str(inp[k])}`)].join("\n");
  if (name === "Glob") return str(inp.path) ? `${str(inp.pattern)}\nin: ${str(inp.path)}` : str(inp.pattern);
  if (name === "WebFetch") return [str(inp.url), str(inp.prompt)].filter(Boolean).join("\n");
  if (name === "WebSearch") return str(inp.query);
  if (name === "Monitor") return str(inp.command) || str((inp.ws as Record<string, unknown> | undefined)?.url);
  return argumentLines(inp);
}

/** Any other call's input as `key: value` lines, not a JSON dump (iOS ToolArgumentsDetail, #2986): the telling fields
 *  first, then the rest by name; text as written, lists of words joined, anything nested as one line of JSON. */
export function argumentLines(inp: Record<string, unknown>): string {
  const keys = [...SUBJECT_KEYS.filter((k) => Object.hasOwn(inp, k)), ...Object.keys(inp).filter((k) => !SUBJECT_KEYS.includes(k)).sort()];
  const shown = (v: unknown): string => {
    if (typeof v === "string") return v.trim();
    if (v === null) return "null";
    if (Array.isArray(v) && v.every((x) => x === null || typeof x !== "object")) return v.map(String).join(", ");
    if (typeof v === "object") return Object.keys(v as object).length ? JSON.stringify(v) : "";
    return v === undefined ? "" : String(v);
  };
  return keys.flatMap((k) => (shown(inp[k]) ? [`${k}: ${shown(inp[k])}`] : [])).join("\n");
}

export type ActionRowPanel = Extract<Panel, { kind: "changes" | "file" }>;

export interface ActionRowBadge {
  text: string;
  failed?: boolean;
}

export interface ActionRowProps {
  step: ToolStep;
  running?: boolean;
  /** Parent-resolved awaiting state. `true` forces the waiting state; `false` is only a non-force hint and does not
   *  disable a shared {@link AwaitingMapContext} membership or the row's own store matcher (legacy direct use). When the
   *  row is inside a shared map that map is authoritative; outside one, the row resolves the card itself. */
  awaitingApproval?: boolean;
  mid?: string;
  sid?: string;
  trace?: boolean;
  /** Explicit working directory (`null` for none) skips default `getSession` lookup. */
  cwd?: string | null;
  /** Explicit background task index skips `ChatContext` lookup for the row's task badge. */
  tasks?: TaskIndex;
  /** Explicit background task badge (`null` for none) skips `ChatContext` and `taskBadge` lookup. */
  taskBadge?: ActionRowBadge | null;
  /** Explicit expansion scope skips `ChatContext` lookup for `expanded.ts` and `search-reveal.ts`. */
  scope?: string;
  /** Controlled expanded state skips default-panel expansion memory (`expanded.ts`) and search reveal (`search-reveal.ts`). */
  expanded?: boolean;
  /** Called with the next expanded state when an in-place or trace row is toggled. */
  onExpandedChange?: (expanded: boolean) => void;
  /** Controlled panel handler for edit (`changes`) and file (`file`) rows, replacing default `openPanel`. */
  onOpenPanel?: (panel: ActionRowPanel) => void;
  /** Controlled full-text loader for clipped results (`result.full_size`), replacing default `useFullText` / `fullItem`. */
  loadFullText?: (item: Item) => Promise<string>;
  /** Controlled renderer for attached tool images, replacing default `Thumb`. */
  renderImage?: (item: Item, index: number) => ReactNode;
}

function useControlledFullText(
  item: Item | undefined,
  loadFullText: (item: Item) => Promise<string>,
): { text: string; more: ReactNode } {
  const key = item?.full_size ? JSON.stringify([item.id, item.text, item.full_size, item.source_fingerprint]) : "";
  const current = useRef(key);
  current.current = key;
  const loadRef = useRef(loadFullText);
  loadRef.current = loadFullText;
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const pending = useRef<{ key: string; promise: Promise<void> } | null>(null);
  const [whole, setWhole] = useState<{ key: string; text: string } | null>(null);
  const [status, setStatus] = useState<{ key: string; state: "idle" | "loading" | "failed" }>();
  const state = status?.key === key ? status.state : "idle";
  const raw = item?.text ?? "";
  const size = item?.full_size;

  const load = () => {
    if (!item || !size || whole?.key === key || pending.current?.key === key) return;
    setStatus({ key, state: "loading" });
    const promise: Promise<void> = Promise.resolve()
      .then(() => loadRef.current(item))
      .then((text) => {
        if (!mounted.current || pending.current?.promise !== promise) return;
        if (current.current === key) {
          setWhole({ key, text });
          setStatus({ key, state: "idle" });
        } else {
          setStatus((prev) => (prev?.key === key ? undefined : prev));
        }
      })
      .catch(() => {
        if (!mounted.current || pending.current?.promise !== promise) return;
        if (current.current === key) setStatus({ key, state: "failed" });
        else setStatus((prev) => (prev?.key === key ? undefined : prev));
      })
      .finally(() => {
        if (pending.current?.promise === promise) pending.current = null;
      });
    pending.current = { key, promise };
  };

  if (whole?.key === key) return { text: whole.text, more: null };
  if (!size) return { text: raw, more: null };
  const loading = state === "loading";
  return {
    text: withoutCutMark(raw),
    more: (
      <button
        type="button"
        onClick={(e) => {
          e.stopPropagation();
          if (!loading) load();
        }}
        disabled={loading}
        aria-busy={loading || undefined}
        className={cx(
          "mt-1.5 flex h-7 w-fit items-center gap-1.5 rounded-control px-1 font-sans text-meta font-medium whitespace-nowrap transition-colors hover:bg-hover disabled:opacity-60",
          state === "failed" ? "text-red" : "text-accent-ink",
        )}
        data-full-text={state}
      >
        {loading ? <Spinner size={12} /> : <Icon name={state === "failed" ? "retry" : "external"} size={12} />}
        {loading ? t("chat-fulltext.loading") : state === "failed" ? t("chat-fulltext.failed") : t("chat-fulltext.show_all", { size: bytes(size) })}
      </button>
    ),
  };
}

export const ActionRow = memo(function ActionRow(props: ActionRowProps) {
  const needsTasks = props.taskBadge === undefined && props.tasks === undefined;
  const needsScope = props.expanded === undefined && props.scope === undefined;
  if (needsTasks || needsScope) return <ContextActionRow {...props} />;
  return <ActionRowExpansion {...props} tasks={props.tasks} scope={props.scope ?? ""} />;
});

function ContextActionRow(props: ActionRowProps) {
  const ctx = useChatContext();
  return <ActionRowExpansion {...props} tasks={props.tasks ?? ctx.tasks} scope={props.scope ?? ctx.scope} />;
}

interface ActionRowResolvedContextProps extends ActionRowProps {
  scope: string;
}

function ActionRowExpansion(props: ActionRowResolvedContextProps) {
  if (props.expanded !== undefined) {
    return (
      <ActionRowFullText
        {...props}
        open={props.expanded}
        onToggle={() => props.onExpandedChange?.(!props.expanded)}
      />
    );
  }
  return <DefaultExpandedActionRow {...props} />;
}

function DefaultExpandedActionRow(props: ActionRowResolvedContextProps) {
  const { step, scope, trace, onExpandedChange } = props;
  const { use, result } = step;
  const name = use.tool_name ?? "";
  // kept by the chat, not the row (expanded.ts): a row drawn again (a group regrouped, a line rebuilt) stays as the reader left it
  const [open, setOpen] = useExpanded(`${scope}act:${use.id}`);
  // an edit with text folds its diff in place too (ActionRowView): a hit in it opens it
  const inPlace = () => Boolean(trace || !FILE_TOOLS.has(name) || (DIFF_TOOLS.has(name) && editDiffs(use)));
  const ids = useMemo(() => [use.id, ...(result ? [result.id] : [])], [use.id, result]);
  const changeRef = useRef(onExpandedChange);
  changeRef.current = onExpandedChange;
  // a search hit in its input or output (search-reveal.ts): its detail opens in place
  useReveal(scope, ids, () => {
    if (open || !inPlace()) return;
    setOpen(true);
    changeRef.current?.(true);
    return () => {
      setOpen(false);
      changeRef.current?.(false);
    };
  });
  const onToggle = () => {
    if (onExpandedChange) {
      let next = !open;
      setOpen((o) => {
        next = !o;
        return next;
      });
      onExpandedChange(next);
    } else {
      setOpen((o) => !o);
    }
  };
  return <ActionRowFullText {...props} open={open} onToggle={onToggle} />;
}

interface ActionRowExpansionProps extends ActionRowResolvedContextProps {
  open: boolean;
  onToggle: () => void;
}

function ActionRowFullText(props: ActionRowExpansionProps) {
  if (props.loadFullText) return <ControlledFullTextActionRow {...props} loadFullText={props.loadFullText} />;
  return <DefaultFullTextActionRow {...props} />;
}

function DefaultFullTextActionRow(props: ActionRowExpansionProps) {
  const full = useFullText(props.step.result, props.mid ?? "", props.sid ?? "");
  return <ActionRowView {...props} fullText={full.text} fullMore={full.more} />;
}

function ControlledFullTextActionRow(props: ActionRowExpansionProps & { loadFullText: (item: Item) => Promise<string> }) {
  const full = useControlledFullText(props.step.result, props.loadFullText);
  return <ActionRowView {...props} fullText={full.text} fullMore={full.more} />;
}

interface ActionRowViewProps extends ActionRowExpansionProps {
  fullText: string;
  fullMore: ReactNode;
}

function ActionRowView({
  step,
  running,
  mid = "",
  sid = "",
  trace,
  cwd,
  tasks,
  taskBadge: controlledBadge,
  open,
  onToggle,
  onOpenPanel,
  renderImage,
  fullText,
  fullMore,
  awaitingApproval: awaitingOverride,
}: ActionRowViewProps) {
  const { use, result, images } = step;
  const readable = useReadableWorkRows();
  const readOnly = useReadOnlyFile();
  const name = use.tool_name ?? "";
  const narrow = useMedia(NARROW);
  const p = useMemo(() => presentAction(use), [use]);
  const args = (use.tool_input ?? {}) as Record<string, unknown>;
  const command = COMMAND_TOOLS.has(name);
  const rawSummary = str(args.toolSummary);
  const summary = rawSummary || (command ? str(args.description) : "");
  const fileDetails = FILE_TOOLS.has(name) && Boolean(rawSummary) && !trace;
  const summarized = Boolean(running && (rawSummary || str(args.description)));
  const liveTools = turnCapsule.useModule(summarized);
  const liveLabel = summarized ? liveTools?.liveToolLabel(use) ?? t("chat-actionrow.status_running") : undefined;
  const diffs = useMemo(() => (DIFF_TOOLS.has(name) ? editDiffs(use) : null), [name, use]);
  const stats = diffs ? diffStats(diffs) : null;
  // an edit with text (#32362): the row names the file and counts its lines; pressing it folds the diff open under it
  const diffRow = Boolean(diffs) && !trace;
  const inPlace = trace || fileDetails || diffRow || !FILE_TOOLS.has(name);
  // a read-only view has no side panel to send the rest to: its diff opens whole
  const folded = useMemo(() => (diffs && !readOnly ? foldDiffs(diffs) : { shown: diffs ?? [], hidden: 0 }), [diffs, readOnly]);
  const bodyId = useId();
  const call = use.tool_use_id;
  const bg =
    controlledBadge !== undefined
      ? controlledBadge
      : call && tasks && (tasks.started.has(call) || tasks.notes.has(call))
        ? taskBadge(tasks.notes.get(call) ?? [])
        : null;
  const error = Boolean(result?.is_error);
  // the whole change, its path and its call, in the changes side panel: once it landed, as the panel lists only those
  const sidePanel = diffRow && !readOnly && Boolean(result) && !error;
  const sharedAwaiting = useContext(AwaitingMapContext);
  // A pending approval card for this call means it has not run yet: show waiting instead of the completed "Ran" check
  // (N13). A denial is an error result that names the refusing user, not an ordinary command failure.
  const storeAwaiting = useStore((s) => s.interactions.some((ix) =>
    interactionAwaitsCall(ix, { machineId: mid, sessionId: sid, toolUseId: call, command: p.param?.text, hasResult: Boolean(result) })));
  // Precedence: an explicit positive force wins; a session/segment-shared one-to-one map is authoritative; otherwise
  // resolve the row itself. An explicit `false` must not suppress the standalone fallback (legacy direct ActionRow use).
  const awaitingApproval = awaitingOverride === true ? true : sharedAwaiting ? sharedAwaiting.has(step.id) : storeAwaiting;
  const denied = !awaitingApproval && resultIsApprovalDenied(result);
  const stateVerb = awaitingApproval
    ? t("chat-actionrow.status_awaiting_approval")
    : denied
      ? t("chat-actionrow.verb_denied")
      : undefined;
  // the call's own elapsed time (#8163): a quiet suffix on wide rows, the row's hover title on compact layouts
  const duration = toolDurationLabel(step);
  const rawDurationMs = toolDurationMs(step);
  const hasTelemetry =
    (rawDurationMs !== null && rawDurationMs > 0) ||
    Boolean(use.usage?.length || result?.usage?.length || (typeof use.ttft_ms === "number" && use.ttft_ms >= 0));
  const stepItems = useMemo(() => [use, result], [use, result]);

  const resolveCwd = () => (cwd !== undefined ? (cwd ?? undefined) : getSession(mid, sid)?.cwd);
  const openActionPanel = (panel: ActionRowPanel) => {
    if (onOpenPanel) onOpenPanel(panel);
    else openPanel(panel);
  };
  const openFile = () => {
    if (diffs && !readOnly) {
      const path = p.file ?? "";
      const resolvedCwd = resolveCwd();
      return openActionPanel({ kind: "changes", mid, sid, at: { path: path ? changePath(path, resolvedCwd) : "", call } });
    }
    const f = toolFile(name, use.tool_input);
    if (f) openActionPanel({ kind: "file", mid, path: f.path, cwd: resolveCwd(), line: f.line, ...(readOnly ? { readOnly: true } : {}) });
  };
  const ids = useMemo(() => [use.id, ...(result ? [result.id] : [])], [use.id, result]);
  const shownLiveLabel = awaitingApproval ? undefined : liveLabel;
  const normalLabel = [p.verb, p.param?.text].filter(Boolean).join(" ");
  // The state verb replaces the visible action verb; the accessible name still carries the command itself.
  const label = shownLiveLabel ?? (stateVerb ? [stateVerb, normalLabel].filter(Boolean).join(" ") : normalLabel);
  // on a compact layout the duration stays in the hover title, not in the crowded row
  const rowTitle = [shownLiveLabel ?? p.param?.title, narrow && duration].filter(Boolean).join(" · ") || undefined;
  // A supervision trace is historical: show the original parameters/result, never today's file in the side panel.
  const structured = !trace && hasStepDetail(use);
  // what the row draws once it is open, on its way as the pointer or focus reaches the row
  const preload = () => {
    if (structured) void StepDetail.preload().catch(() => {});
    if (diffs && (diffRow || readOnly)) void DiffBlocks.preload().catch(() => {});
    if (result?.text && hasAnsi(result.text)) void AnsiOutput.preload().catch(() => {});
  };
  const detail = open && structured;
  const input = open && (!detail || rawSummary)
    ? trace || (rawSummary && !command) ? JSON.stringify(use.tool_input ?? {}, null, 2) : inlineInput(use)
    : "";
  const output = result && (trace || showsResult(readPersonaToolCall(use).name ?? "", result)) ? fullText : "";
  // a one-time borrow of a private space (#29609): a quiet note on the row, and the transcript without its envelope
  const borrowable = !error && readsBorrow(use, result);
  const clipped = Boolean(result?.full_size);
  const borrow = useMemo(() => (borrowable ? parseEphemeralBorrow(result?.text, { clipped }) : null), [borrowable, result?.text, clipped]);
  const borrowShown = useMemo(() => (borrow && output ? parseEphemeralBorrow(output, { clipped }) : null), [borrow, output, clipped]);
  const borrowNote = borrow ? t("chat-actionrow.borrow_note", { space: borrowSpaceName(borrow.space) }) : "";
  return (
    // with Open in side panel the row is a one-column grid: the button sits over the row's empty slot, in its first cell
    <div className={cx("min-w-0", sidePanel ? "grid grid-cols-1" : "flex flex-col")} data-action-row={name} data-tool-use={call} data-items={ids.join(" ")} data-readable-work-rows={readable ? "true" : undefined}>
      <button type="button" onClick={inPlace ? onToggle : openFile} onPointerEnter={preload} onFocus={preload} aria-expanded={inPlace ? open : undefined} aria-controls={diffRow ? bodyId : undefined} aria-label={[label || name, borrowNote].filter(Boolean).join(" · ")} title={rowTitle} className={cx(ROW, sidePanel && "col-start-1 row-start-1")}>
        <span role="img" aria-label={awaitingApproval ? t("chat-actionrow.status_awaiting_approval") : running ? t("chat-actionrow.status_running") : denied ? t("chat-actionrow.verb_denied") : error ? t("chat-actionrow.status_error") : t("chat-actionrow.status_done")} className={cx(STATUS_SLOT, awaitingApproval ? "text-orange" : error ? "text-red" : readable && "text-ink-2")}>
          {awaitingApproval ? <Icon name="clock" size={13} /> : running ? <Spinner size={13} /> : <Icon name={error ? "x" : "check"} size={13} />}
        </span>
        {stateVerb ? (
          <span className={cx("shrink-0 whitespace-nowrap text-[length:var(--chat-secondary)] font-medium", awaitingApproval ? "text-orange" : "text-red")}>{stateVerb}</span>
        ) : !shownLiveLabel && p.verb ? (
          <span className={cx("shrink-0 text-[length:var(--chat-secondary)] whitespace-nowrap", readable ? "font-medium text-work-step-ink" : "text-ink-3")}>{p.verb}</span>
        ) : null}
        {shownLiveLabel ? <span className={cx("min-w-0 truncate text-[length:var(--chat-secondary)] font-medium", readable ? "text-work-step-ink" : "text-tool-ink")}>{shownLiveLabel}</span> : p.param && (
          <span className={cx("min-w-0 truncate font-mono text-meta font-normal", readable ? "text-ink" : "text-ink-2")} data-file-chip={p.file ? "" : undefined}>
            {p.param.text}
          </span>
        )}
        <span className="flex-1" />
        {stats && (stats.add > 0 || stats.del > 0) && (
          <span className="flex shrink-0 gap-1 font-mono text-meta font-medium tabular-nums">
            <span className="text-diff-add-fg">+{stats.add}</span>
            <span className="text-diff-del-fg">-{stats.del}</span>
          </span>
        )}
        {duration && (
          <span data-tool-duration className={cx("max-lg:hidden shrink-0 font-mono text-label", readable ? "text-ink-2" : "text-tool-ink", "tabular-nums")}>
            {duration}
          </span>
        )}
        {borrow && (
          <span data-ephemeral-borrow={borrow.space} title={borrowNote} className="flex max-w-[11rem] min-w-0 shrink-0 items-center gap-0.5 rounded-chip bg-field px-1 text-submeta font-medium whitespace-nowrap text-ink-2">
            <Icon name="lock" size={10} className="shrink-0" />
            <span className="min-w-0 truncate">{t("chat-actionrow.borrow_chip", { space: borrowSpaceName(borrow.space) })}</span>
          </span>
        )}
        {bg && <span className={cx("shrink-0 rounded-[4px] px-1 text-submeta font-medium whitespace-nowrap", bg.failed ? "bg-red-tint text-red" : "bg-field text-ink-2")}>{bg.text}</span>}
        {sidePanel && <span aria-hidden className={SIDE_SLOT} />}
        <span aria-hidden className={cx(CHEVRON_SLOT, readable && "text-ink-2")}>
          <DisclosureChevron open={inPlace && open} size={13} />
        </span>
      </button>
      {sidePanel && (
        // over the row's empty slot, a chevron's slot and a gap from its end (px-2 + 18 px + gap-1.5 = 2rem); in a span
        // of its own, so `[data-action-row] > button` is still the row
        <span className="z-10 col-start-1 row-start-1 mr-8 flex self-center justify-self-end">
          <button type="button" onClick={openFile} title={t("chat-actionrow.open_side")} aria-label={[t("chat-actionrow.open_side"), p.param?.text].filter(Boolean).join(" · ")} data-open-changes
            className={cx(SIDE_SLOT, "touch-hit flex items-center justify-center rounded-chip transition-colors duration-150 hover:bg-hover-2 hover:text-ink motion-reduce:transition-none", readable ? "text-ink-2" : "text-ink-3")}>
            <Icon name="workspace" size={13} />
          </button>
        </span>
      )}
      {images.length > 0 && (
        <div className="flex min-w-0 flex-wrap gap-1.5 py-2 pl-8">
          {images.map((im, i) =>
            renderImage ? (
              <Fragment key={im.id}>{renderImage(im, i)}</Fragment>
            ) : (
              <Thumb key={im.id} item={im} mid={mid} sid={sid} />
            ),
          )}
        </div>
      )}
      {diffRow && (
        // the edit's diff, folded at first (#32362): what went wrong, if it did, then its first lines and how many more
        <DisclosureBody open={open} lazy id={bodyId} className="flex min-w-0 flex-col">
          {summary && <div className={cx("mx-2 mt-1 text-[length:var(--chat-secondary)] whitespace-pre-wrap [overflow-wrap:anywhere]", readable ? "text-ink-2" : "text-tool-ink")}>{summary}</div>}
          {error && output && (
            <div className={cx(DETAIL_BOX, readable ? "text-meta leading-relaxed" : "text-label leading-[17px]")} data-inline-detail>
              <pre className="m-0 whitespace-pre-wrap text-red [overflow-wrap:anywhere]"><RowOutput text={output} /></pre>
              {fullMore}
            </div>
          )}
          <div className="mx-2 mt-0.5 mb-1 overflow-x-auto" data-edit-diff><RowDiff diffs={folded.shown} omitted={folded.hidden} /></div>
          {folded.hidden > 0 && sidePanel && (
            <Button tone="quiet" size="sm" icon="workspace" onClick={openFile} className="touch-hit mx-1 mb-1 self-start">{t("chat-actionrow.open_side")}</Button>
          )}
        </DisclosureBody>
      )}
      {open && !diffRow && (
        <div className={cx(DETAIL_BOX, readable ? "text-meta leading-relaxed" : "text-label leading-[17px]")} data-inline-detail>
          {hasTelemetry && (
            <Suspense fallback={null}>
              <StepTelemetry items={stepItems} durationMs={rawDurationMs} className="mb-2 border-b border-line pb-1.5" />
            </Suspense>
          )}
          {detail && (
            <div className="font-sans">
              <Suspense fallback={null}>
                <PartBoundary requested><StepDetail use={use} result={result} /></PartBoundary>
              </Suspense>
            </div>
          )}
          {summary && !trace && <div className="mb-2 font-sans whitespace-pre-wrap [overflow-wrap:anywhere]">{summary}</div>}
          {fileDetails && p.file && <button type="button" onClick={openFile} className="touch-hit mb-2 text-accent-ink hover:underline">{p.param?.text}</button>}
          {input && (!(readOnly && diffs) || rawSummary) && <pre className="m-0 whitespace-pre-wrap [overflow-wrap:anywhere]">{input}</pre>}
          {readOnly && diffs && <RowDiff diffs={diffs} />}
          {output && (
            <>
              {(input || detail || (readOnly && diffs)) && <div className="my-2 h-px bg-tool-ink/20" />}
              {borrowShown ? (
                <>
                  <div data-ephemeral-borrow-note className="mb-1.5 flex items-start gap-1 font-sans text-ink-2">
                    <Icon name="lock" size={12} className="mt-[2px] shrink-0" />
                    <span className="min-w-0 [overflow-wrap:anywhere]">{t("chat-actionrow.borrow_note", { space: borrowSpaceName(borrowShown.space) })}</span>
                  </div>
                  <pre className={cx("m-0 whitespace-pre-wrap [overflow-wrap:anywhere]", readable ? "text-ink-2" : "text-tool-ink")}><RowOutput text={borrowShown.body} /></pre>
                </>
              ) : (
                <pre className={cx("m-0 whitespace-pre-wrap [overflow-wrap:anywhere]", error ? "text-red" : readable ? "text-ink-2" : "text-tool-ink")}><RowOutput text={output} /></pre>
              )}
              {fullMore}
            </>
          )}
          {!input && !detail && !output && !(readOnly && diffs) && <span className={readable ? "text-ink-2" : "text-tool-ink"}>{t("chat-actionrow.no_content")}</span>}
        </div>
      )}
    </div>
  );
}

function PlainDiff({ diffs, omitted }: { diffs: Op[][]; omitted?: number }) {
  return <pre className="m-0 py-1 font-mono text-xs leading-[1.6] text-ink">{formatUnifiedDiff(diffs)}{omitted ? `\n${t("chat-actionrow.diff_skipped", { count: omitted })}` : ""}</pre>;
}

/** An edit's lines: plain ones until the file that draws them is in, and when it cannot be had (offline). */
function RowDiff(props: { diffs: Op[][]; omitted?: number }) {
  const plain = <PlainDiff {...props} />;
  return (
    <SlotBoundary id="edit-diff" fallback={plain}>
      <Suspense fallback={plain}>
        <PartBoundary fallback={plain}><DiffBlocks {...props} /></PartBoundary>
      </Suspense>
    </SlotBoundary>
  );
}

function PlainOutput({ text }: { text: string }) {
  return <>{plainAnsi(text)}</>;
}

/** A command's output: one without terminal codes as it is, one with them without its colours until they can be drawn. */
function RowOutput({ text }: { text: string }) {
  if (!hasAnsi(text)) return <>{text}</>;
  const plain = <PlainOutput text={text} />;
  return (
    <SlotBoundary id="command-output" fallback={plain}>
      <Suspense fallback={plain}>
        <PartBoundary fallback={plain}><AnsiOutput text={text} /></PartBoundary>
      </Suspense>
    </SlotBoundary>
  );
}

/** A borrowed space as the reader knows it: the Health space by its page's name, any other by the name it was given. */
function borrowSpaceName(space: string): string {
  return space === "health" ? t("sidebar.nav_health") : space;
}

/** How many lines of an edit's diff open under its row (#32362): the rest is "N lines omitted" and the side panel. */
export const DIFF_FOLD_LINES = 40;

/** The first `max` lines of an edit's changes (cut inside the change they end in), and how many lines that leaves out. */
export function foldDiffs(diffs: Op[][], max = DIFF_FOLD_LINES): { shown: Op[][]; hidden: number } {
  const total = diffs.reduce((n, d) => n + d.length, 0);
  if (total <= max) return { shown: diffs, hidden: 0 };
  const shown: Op[][] = [];
  let left = max;
  for (const d of diffs) {
    if (left <= 0) break;
    shown.push(d.slice(0, left));
    left -= d.length;
  }
  return { shown, hidden: total - max };
}
