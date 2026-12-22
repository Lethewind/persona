#!/usr/bin/env node
// Persona MCP proxy for Antigravity. See docs/integrations/runtimes.md.
import { spawn } from "node:child_process";
import { constants, fstatSync, openSync, watch, writeFileSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import { createInterface } from "node:readline";

// Keep in sync with toolschema.Portable.
const SCHEMA_MAPS = ["properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies"];
const SINGLE_SCHEMAS = ["additionalProperties", "additionalItems", "contains", "propertyNames", "not", "if", "then", "else", "unevaluatedProperties", "unevaluatedItems", "contentSchema"];
const SCHEMA_ARRAYS = ["allOf", "anyOf", "oneOf", "prefixItems", "items"];
const isObject = (v) => v !== null && typeof v === "object" && !Array.isArray(v);

function agyInputSchema(s) {
  if (!isObject(s)) return s;
  const p = { ...s };
  if (Object.hasOwn(s, "enum") && !(Array.isArray(s.enum) && s.enum.length > 0 && s.enum.every((v) => typeof v === "string" && v.length > 0))) {
    delete p.enum;
  }
  for (const k of SCHEMA_MAPS) {
    if (isObject(s[k])) p[k] = Object.fromEntries(Object.entries(s[k]).map(([n, c]) => [n, agyInputSchema(c)]));
  }
  for (const k of SINGLE_SCHEMAS) {
    if (Object.hasOwn(s, k)) p[k] = agyInputSchema(s[k]);
  }
  for (const k of SCHEMA_ARRAYS) {
    if (Object.hasOwn(s, k)) p[k] = Array.isArray(s[k]) ? s[k].map(agyInputSchema) : agyInputSchema(s[k]);
  }
  return p;
}

const DISPATCH = "persona_call";
const FOLD_CALL = "persona_tool_call";
const FOLD_SEARCH = "persona_tools_search";
const WORK_SEARCH = "work_tools_search";
const SEARCH_MAX_BYTES = 24 * 1024;
const COMPACT_SEARCH_MAX_BYTES = 8 * 1024;
const INDEX_MAX_BYTES = 6 * 1024;
const COMPACT_DESC_MAX = 160;
const COMPACT_PROP_DESC_MAX = 80;
const DEFAULT_TOOL_RESULT_MAX_BYTES = 9600;
const RESULT_GUARD_SKIP = new Set([FOLD_SEARCH, WORK_SEARCH]);
// Tools whose max_bytes is the budget of their own text result: Persona fits the result in it and starts a cut one with
// what it left out and how to page on. A budget above this proxy's result cap would be cut a second time by the guard
// below, which keeps head + tail with its marker in the middle, so the caller sees a fraction of what it asked for
// and the notice no longer describes it (#31561). lowerResultBudget lowers such a budget before the call goes out.
const RESULT_BUDGET_TOOLS = new Set(["conversation_read", "agent_read", "a2a_read", "agents_list", "kb_get"]);

function configuredResultMaxBytes() {
  const raw = Number.parseInt(process.env.PERSONA_MCP_RESULT_MAX_BYTES || "", 10);
  if (Number.isFinite(raw) && raw >= 512) return Math.min(raw, 256 * 1024);
  return DEFAULT_TOOL_RESULT_MAX_BYTES;
}

// Lowers, in place, a max_bytes on a RESULT_BUDGET_TOOLS call (direct or through persona_call / persona_tool_call)
// that the guard would cut again, leaving 600 bytes for lines the MCP server may append. Returns the note the result
// then starts with, or "".
function lowerResultBudget(params) {
  const folded = params?.name === FOLD_CALL || params?.name === DISPATCH;
  const name = folded ? params.arguments?.name : params?.name;
  const args = folded ? params.arguments?.arguments : params?.arguments;
  const max = configuredResultMaxBytes();
  const lowered = Math.max(256, max - 600);
  if (!RESULT_BUDGET_TOOLS.has(typeof name === "string" ? name.trim() : name) || !isObject(args) || !(args.max_bytes > lowered)) return "";
  const note = `[max_bytes ${args.max_bytes} lowered to ${lowered}: this runtime keeps at most ${max} bytes of a tool result.]\n`;
  args.max_bytes = lowered;
  return note;
}

function countTextLines(text) {
  if (!text) return 0;
  let n = 1;
  for (let i = 0; i < text.length; i++) if (text.charCodeAt(i) === 10) n++;
  if (text.endsWith("\n")) n--;
  return Math.max(n, 1);
}

function sliceTextBytes(text, maxBytes, tail = false) {
  if (maxBytes <= 0 || !text) return "";
  if (Buffer.byteLength(text) <= maxBytes) return text;
  const slice = (length) => tail ? text.slice(text.length - length) : text.slice(0, length);
  let lo = 0;
  let hi = text.length;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (Buffer.byteLength(slice(mid)) <= maxBytes) lo = mid;
    else hi = mid - 1;
  }
  if (lo > 0 && lo < text.length) {
    const code = text.charCodeAt(tail ? text.length - lo : lo - 1);
    if (code >= (tail ? 0xdc00 : 0xd800) && code <= (tail ? 0xdfff : 0xdbff)) lo--;
  }
  const edge = slice(lo);
  const nl = tail ? edge.indexOf("\n") : edge.lastIndexOf("\n");
  if (nl < 0) return edge;
  const partial = tail ? edge.slice(0, nl) : edge.slice(nl + 1);
  if (Buffer.byteLength(partial) > Math.min(Math.floor(maxBytes / 3), 512)) return edge;
  return tail ? edge.slice(nl + 1) : edge.slice(0, nl + 1);
}

const ERROR_LINE_RE = /(?:✗|\berror:|\berror\s|\bfatal:|\bpanic:|\bexception:|\btraceback\b|\bexit\s+(?:code|status)\b|\bexited\s+with\b|\bfailed:|^---\s*fail:|permission\s+denied|\brefused\b|\btimed\s+out\b|\btimeout\b)/i;

function extractMiddleErrors(middle, budget) {
  if (budget < 64 || !middle) return "";
  const header = "[omitted middle errors/exits]\n";
  const seen = new Set();
  const lines = [];
  let used = Buffer.byteLength(header);
  for (const raw of middle.split("\n")) {
    const clean = raw.trim().replace(/\s+/g, " ");
    if (!clean || !ERROR_LINE_RE.test(clean)) continue;
    const clipped = trimSummary(clean, 180);
    if (seen.has(clipped)) continue;
    seen.add(clipped);
    const entry = `  ${clipped}\n`;
    const w = Buffer.byteLength(entry);
    if (used + w > budget) break;
    lines.push(entry);
    used += w;
    if (lines.length >= 6) break;
  }
  return lines.length ? header + lines.join("") : "";
}

function shapeOversizedToolResult(text, maxBytes, toolName) {
  const totalBytes = Buffer.byteLength(text);
  if (maxBytes <= 0 || totalBytes <= maxBytes) return text;
  const totalLines = countTextLines(text);
  const label = toolName || "tool";
  const markerText = (bytes, lines) => `… [${label} truncated by persona mcp-proxy: kept head+tail of ${totalBytes} bytes (${totalLines} lines); omitted ${bytes} bytes (${lines} lines)] …\n`;
  const probeBytes = 1 + Buffer.byteLength(markerText(totalBytes, totalLines));
  if (maxBytes <= probeBytes + 32) return sliceTextBytes(text, maxBytes);

  const avail = maxBytes - probeBytes;
  const headBudget = Math.floor((avail * 45) / 100);
  const errBudget = Math.min(Math.floor((avail * 15) / 100), 1024);
  const tailBudget = avail - headBudget - errBudget;

  let head = sliceTextBytes(text, headBudget);
  let tail = sliceTextBytes(text, tailBudget, true);
  if (head.length + tail.length >= text.length) return text;

  let middle = text.slice(head.length, text.length - tail.length);
  const errBlock = extractMiddleErrors(middle, errBudget);
  if (!errBlock) {
    const extraTail = Math.floor((errBudget * 60) / 100);
    const extraHead = errBudget - extraTail;
    head = sliceTextBytes(text, headBudget + extraHead);
    tail = sliceTextBytes(text, tailBudget + extraTail, true);
    if (head.length + tail.length >= text.length) return text;
    middle = text.slice(head.length, text.length - tail.length);
  }

  const omittedBytes = Buffer.byteLength(middle);
  const omittedLines = countTextLines(middle);
  let marker = markerText(omittedBytes, omittedLines);
  if (head && !head.endsWith("\n")) marker = "\n" + marker;

  let out = head + marker + errBlock + tail;
  if (Buffer.byteLength(out) <= maxBytes) return out;
  const prefixBytes = Buffer.byteLength(head + marker + errBlock);
  const remain = maxBytes - prefixBytes;
  if (remain > 0) {
    out = head + marker + errBlock + sliceTextBytes(tail, remain, true);
  }
  return Buffer.byteLength(out) <= maxBytes ? out : sliceTextBytes(out, maxBytes);
}
const DISPATCH_TOOL = {
  name: DISPATCH,
  description: "Call a Persona tool by name. Omit name to list tools or use query to look up a deferred tool and its arguments.",
  inputSchema: {
    type: "object",
    properties: {
      name: { type: "string", description: "e.g. todo_create" },
      arguments: { type: "object", description: "That tool's own arguments", additionalProperties: true },
      query: { type: "string" },
    },
  },
};
const size = (tool) => Buffer.byteLength(JSON.stringify({ name: tool.name, description: tool.description, inputSchema: tool.inputSchema }));
const DISPATCH_SIZE = size(DISPATCH_TOOL);
const AGENT_CORE = /^(?:task_|report_to_supervisor$|todo_|dispatch_|resource_|file_transfer$|a2a_)/;
const AGENT_BUDGET = 26e3;
const ASST_GATE = /_api$/;
const ASST_CORE = /^(?:ask_user|notify_user|agents_list)$/;
const ASST_HOT = /^(?:agent_read|todo_list|todo_get|kb_search|kb_get|conversations_list|conversation_read|interaction_answer)$/;
const ASST_BUDGET = 16e3;
const LEADER_PRIORITY = [
  "supervision_finish", "agent_read", "todo_create", "agent_send",
  "task_plan", "task_review", "leader_progress", "todo_update",
];
// The agy version comes from agy's ACP initialize reply (agentInfo.version): the companion passes it to this proxy as
// PERSONA_AGY_VERSION on the persona server's ACP mcpServers entry. agy 1.5.26 and later load ACP servers' tools
// lazily through call_mcp_tool and refuse any name missing from this server's tools/list, so a folded list passes
// through whole there instead of being trimmed to AGENT_BUDGET. An unknown or unparsable version keeps the trim.
const [agyMajor, agyMinor, agyPatch] = (process.env.PERSONA_AGY_VERSION || "").split(".").map((n) => parseInt(n, 10) || 0);
const AGY_LAZY_TOOLS = agyMajor * 1e6 + agyMinor * 1e3 + agyPatch >= 1005026;

const receipt = process.argv[2] === "--receipt" ? process.argv[3] : undefined;
// Pin this launch's inode before discovery. A later resume can unlink and reuse the
// name without receiving this proxy's late list replies or exit notification.
let receiptFd, receiptPoll;
if (receipt) {
  // A missing receipt means the companion already gave up on this load. Fail before starting the server so agy
  // cannot cache a proxy that will never confirm discovery (#34063).
  const path = isAbsolute(receipt) ? receipt : join(process.env.PERSONA_AGY_RECEIPT_DIR, receipt);
  receiptFd = openSync(path, constants.O_WRONLY | constants.O_APPEND | constants.O_NOFOLLOW);
  // agy reuses live proxies with identical configurations. Retire this one on
  // invalidation so the next preload performs discovery again.
  const retireIfUnlinked = () => {
    if (!fstatSync(receiptFd).nlink) shutdown();
  };
  try {
    watch(path, retireIfUnlinked).on("error", () => shutdown());
  } catch (err) {
    if (!["EMFILE", "ENFILE", "ENOSPC"].includes(err.code)) throw err;
    if (!fstatSync(receiptFd).nlink) throw err;
    // Watch capacity is shared across processes. The open inode can still confirm discovery and detect retirement.
    process.stderr.write(`persona mcp proxy: receipt watch capacity exhausted (${err.code})\n`);
    receiptPoll = setInterval(retireIfUnlinked, 250).unref();
  }
}
const offset = receipt ? 4 : 2;
const AGENT_MODE = process.argv[offset] === "--agent";
const [command, ...args] = process.argv.slice(offset + Number(AGENT_MODE));
const child = spawn(command, args, { stdio: ["pipe", "pipe", "inherit"], windowsHide: true });

let lastStatus;
function reportDiscovery(status) {
  if (receiptFd === undefined || status === lastStatus) return;
  // The companion owns the receipt's lifetime.
  try {
    writeFileSync(receiptFd, status + "\n");
    lastStatus = status;
  } catch {}
}
process.on("exit", () => reportDiscovery("proxy_exited"));

let closing = false;
let exitCode = 0;
let killTimer;
function shutdown(signal = "SIGTERM", code = 0) {
  if (closing) return;
  closing = true;
  clearInterval(receiptPoll);
  exitCode = code;
  process.stdin.pause();
  child.stdin.end();
  child.kill(signal);
  killTimer = setTimeout(() => child.kill("SIGKILL"), 3e3);
  killTimer.unref();
}
child.on("error", (err) => {
  process.stderr.write(`persona mcp proxy: ${err.message}\n`);
  if (!child.pid) process.exit(1);
  shutdown("SIGTERM", 1);
});
child.on("exit", (code, signal) => {
  clearTimeout(killTimer);
  process.exit(closing ? exitCode : (code ?? (signal ? 1 : 0)));
});
for (const signal of ["SIGTERM", "SIGINT"]) process.on(signal, () => shutdown(signal));
for (const e of ["end", "close"]) process.stdin.on(e, () => shutdown());
for (const s of [process.stdin, child.stdin, process.stdout]) s.on("error", () => shutdown("SIGTERM", 1));

const send = (msg) => process.stdout.write(JSON.stringify(msg) + "\n");

const CATALOG_MAX_BYTES = 8000;
let names = [];
const hidden = new Map();
let upstreamFolded = false;
const pendingLists = new Map();
let listing = 0, listed = 0, latestList;
const pendingDispatch = new Map();
const pendingSearch = new Map();
const pendingCallNames = new Map();
const pendingNotes = new Map();

function parameterHint(schema) {
  const required = Array.isArray(schema?.required) ? schema.required.filter((name) => typeof name === "string") : [];
  const requiredNames = new Set(required);
  const optional = Object.keys(schema?.properties ?? {}).sort().filter((name) => !requiredNames.has(name));
  const params = [...Array.from(requiredNames, (name) => name + "*"), ...optional];
  if (!params.length) return "";
  let hint = "params: ";
  for (const [i, param] of params.entries()) {
    const next = (i ? ", " : "") + param;
    if (Buffer.byteLength(hint + next) > 240) return hint + (i ? ", ..." : "...");
    hint += next;
  }
  return hint;
}

function dispatchCatalog(query) {
  const filter = typeof query === "string" ? query.trim().toLowerCase() : "";
  const exact = hidden.get(filter);
  const matches = exact ? [exact] : [...hidden.values()].filter((tool) =>
    tool.name.toLowerCase().includes(filter) || (tool.description || "").toLowerCase().includes(filter));
  if (filter && !matches.length) return "No deferred tools match that query.";
  const intro = filter ? "Matching deferred Persona tools:" : `The Persona tools: ${names.join(", ")}.`;
  const details = matches.map((t) => `- ${t.name}: ${t.description || ""} Arguments: ${JSON.stringify(t.inputSchema ?? {})}`);
  const full = details.length ? `${intro}\n\nNot in your tool list (call them through ${DISPATCH}):\n${details.join("\n")}` : intro;
  if (Buffer.byteLength(JSON.stringify(full)) <= CATALOG_MAX_BYTES) return full;

  let text = 'Deferred Persona tools. Use query with a tool name or keyword to narrow the list and see arguments. * marks required parameters.';
  const groups = Map.groupBy(matches, (tool) => tool.name.split("_", 1)[0]);
  const more = "\nMore tools match. Narrow the query to see them.";
  for (const [group, tools] of groups) {
    let separator = `\n${group}: `;
    for (const tool of tools) {
      const name = tool.name + (exact ? ` (${parameterHint(tool.inputSchema) || "no named parameters"})` : "");
      if (Buffer.byteLength(JSON.stringify(text + separator + name + more)) > CATALOG_MAX_BYTES) return text + more;
      text += separator + name;
      separator = ", ";
    }
  }
  return text;
}

const FOLD_GROUPS = [
  [/^task_/, "tasks"],
  [/^(?:todo_|personal_todo_)/, "todo"],
  [/^agent/, "agents"],
  [/^kb_/, "knowledge"],
  [/^conversation/, "conversations"],
  [/^(?:schedule_|list_followups$|cancel_followup$)|_followup$/, "schedule"],
  [/^space_/, "spaces"],
  [/^a2a_/, "a2a"],
  [/^resource_/, "resources"],
  [/^dispatch_/, "dispatch"],
  [/^file_transfer$/, "files"],
  [/^(?:report_to_supervisor|supervision_finish|interaction_answer|ask_user|ask_user_withdraw|notify_user|ask_escalate)$/, "assistant"],
];
const foldGroup = (name) => FOLD_GROUPS.find(([re]) => re.test(name))?.[1] ?? "other";

function pickIndices(all, minSize, eligible, cap, budget, kept, agentBackfill, priority = []) {
  let order;
  if (AGENT_MODE) {
    const core = [];
    const overflow = [];
    all.forEach((t, i) => {
      if (!kept.has(i) && size(t) > minSize && eligible(t)) (AGENT_CORE.test(t.name) ? core : overflow).push(i);
    });
    order = agentBackfill ? [...core, ...overflow] : (core.length ? core : overflow);
  } else {
    const gate = [];
    const preferred = [];
    const pinned = [];
    const core = [];
    const hot = [];
    const rest = [];
    all.forEach((t, i) => {
      if (!kept.has(i) && size(t) > minSize && eligible(t)) {
        if (ASST_GATE.test(t.name)) gate.push(i);
        else if (priority.includes(t.name)) preferred.push(i);
        else if (t._meta?.["persona/pinned"] === true) pinned.push(i);
        else if (ASST_CORE.test(t.name)) core.push(i);
        else if (ASST_HOT.test(t.name)) hot.push(i);
        else rest.push(i);
      }
    });
    preferred.sort((x, y) => priority.indexOf(all[x].name) - priority.indexOf(all[y].name));
    hot.sort((x, y) => size(all[x]) - size(all[y]));
    order = [...gate, ...preferred, ...pinned, ...core, ...hot, ...rest];
  }
  for (const i of order) {
    const w = size(all[i]) + 256;
    if (budget + w <= cap) {
      kept.add(i);
      budget += w;
    }
  }
}

function rankQuery(tool, q, words) {
  const name = tool.name.toLowerCase();
  if (name === q) return 0;
  if (name.startsWith(q)) return 1;
  if (words.length && words.every((w) => name.includes(w))) return 2;
  const desc = (tool.description || "").toLowerCase();
  if (words.some((w) => desc.includes(w))) return 3;
  return -1;
}

function trimSummary(s, max) {
  const clean = String(s || "").trim().replace(/\s+/g, " ");
  if (Buffer.byteLength(clean) <= max) return clean;
  const head = clean.slice(0, max);
  const dot = head.indexOf(". ");
  if (dot >= 40 && Buffer.byteLength(head.slice(0, dot + 1)) <= max) return head.slice(0, dot + 1);
  let cut = clean.slice(0, Math.max(1, max - 3));
  while (cut.length > 1 && Buffer.byteLength(cut) > max - 3) cut = cut.slice(0, -1);
  const sp = cut.lastIndexOf(" ");
  if (sp >= cut.length / 2) cut = cut.slice(0, sp);
  return cut.replace(/[ ,;:]+$/, "") + "...";
}

function compactSchema(s) {
  if (!isObject(s)) return s ?? {};
  const out = {};
  if (typeof s.type === "string" && s.type) out.type = s.type;
  const req = Array.isArray(s.required) ? s.required.filter((x) => typeof x === "string" && x) : [];
  if (req.length) out.required = req;
  if (s.additionalProperties === false) out.additionalProperties = false;
  if (isObject(s.properties)) {
    const props = {};
    for (const [k, v] of Object.entries(s.properties)) {
      if (!isObject(v)) {
        props[k] = {};
        continue;
      }
      const p = {};
      if (typeof v.type === "string" && v.type) p.type = v.type;
      if (Array.isArray(v.enum) && v.enum.length && v.enum.length <= 8 &&
          v.enum.every((x) => typeof x === "string" && x) && Buffer.byteLength(JSON.stringify(v.enum)) <= 120) {
        p.enum = v.enum;
      }
      const nreq = Array.isArray(v.required) ? v.required.filter((x) => typeof x === "string" && x) : [];
      if (nreq.length) p.required = nreq;
      if (isObject(v.items)) {
        const ci = {};
        if (typeof v.items.type === "string" && v.items.type) ci.type = v.items.type;
        const ireq = Array.isArray(v.items.required) ? v.items.required.filter((x) => typeof x === "string" && x) : [];
        if (ireq.length) ci.required = ireq;
        if (Object.keys(ci).length) p.items = ci;
      }
      if (typeof v.description === "string" && v.description.trim()) p.description = trimSummary(v.description, COMPACT_PROP_DESC_MAX);
      props[k] = p;
    }
    if (Object.keys(props).length) out.properties = props;
  }
  return Buffer.byteLength(JSON.stringify(out)) < Buffer.byteLength(JSON.stringify(s)) ? out : s;
}

const searchEntry = (t) => ({ name: t.name, description: t.description || "", inputSchema: t.inputSchema ?? {} });
const compactSearchEntry = (t) => ({ name: t.name, description: trimSummary(t.description, COMPACT_DESC_MAX), inputSchema: compactSchema(t.inputSchema) });
const unexpectedEnvelopeKeys = (raw, allowQuery) =>
  Object.keys(raw).filter((k) => k !== "name" && k !== "arguments" && !(allowQuery && k === "query")).sort();

function mergeFoldSearch(text, req) {
  const parsed = parse(text);
  if (!isObject(parsed)) return null;
  const reqNames = Array.isArray(req.names) ? req.names.filter((n) => typeof n === "string") : [];
  const q = typeof req.query === "string" ? req.query.trim().toLowerCase() : "";
  const lim = Number.isInteger(req.limit) && req.limit > 0 ? Math.min(req.limit, 10) : 5;
  const compact = Boolean(req.compact);
  const maxBytes = compact ? COMPACT_SEARCH_MAX_BYTES : SEARCH_MAX_BYTES;
  const toEntry = (t) => (compact ? compactSearchEntry(t) : searchEntry(t));
  const encodeReply = (tools, more) => JSON.stringify(compact ? { tools, more, compact: true } : { tools, more });
  if (!reqNames.length && !q) {
    if (!Object.values(parsed).every((v) => Array.isArray(v) && v.every((x) => typeof x === "string"))) return null;
    const groups = new Map(Object.entries(parsed).map(([g, list]) => [g, new Set(list)]));
    const hiddenGroups = new Set();
    for (const t of hidden.values()) {
      const g = foldGroup(t.name);
      hiddenGroups.add(g);
      if (!groups.has(g)) groups.set(g, new Set());
      groups.get(g).add(t.name);
    }
    const keys = [...groups.keys()].sort();
    const out = {};
    for (const g of keys) out[g] = [...groups.get(g)].sort();
    let raw = JSON.stringify(out);
    while (Buffer.byteLength(raw) > INDEX_MAX_BYTES && keys.length) {
      const drop = keys.findLastIndex((g) => !hiddenGroups.has(g));
      delete out[keys.splice(drop >= 0 ? drop : keys.length - 1, 1)[0]];
      raw = JSON.stringify(out);
    }
    return raw;
  }
  if (!Array.isArray(parsed.tools)) return null;
  const upTools = parsed.tools.filter((t) => isObject(t) && typeof t.name === "string");
  if (reqNames.length) {
    const upByName = new Map(upTools.map((t) => [t.name, compact ? compactSearchEntry(t) : t]));
    const seen = new Set();
    const tools = [];
    for (const name of reqNames) {
      if (tools.length >= lim || seen.has(name)) continue;
      const h = hidden.get(name);
      const item = h ? toEntry(h) : upByName.get(name);
      if (item) {
        seen.add(name);
        tools.push(item);
      }
    }
    const more = Number.isInteger(parsed.more) ? parsed.more : 0;
    let dropped = 0;
    let raw = encodeReply(tools, more);
    while (tools.length > 0 && Buffer.byteLength(raw) > maxBytes) {
      tools.pop();
      dropped++;
      raw = encodeReply(tools, more + dropped);
    }
    return raw;
  }
  const words = q.split(/\s+/).filter(Boolean);
  const upNames = new Set(upTools.map((t) => t.name));
  const hits = [];
  for (const t of hidden.values()) {
    if (upNames.has(t.name)) continue;
    const r = rankQuery(t, q, words);
    if (r >= 0) hits.push({ r, tool: toEntry(t) });
  }
  if (!hits.length && (!compact || Buffer.byteLength(text) <= maxBytes)) return null;
  const total = upTools.length + (Number.isInteger(parsed.more) && parsed.more > 0 ? parsed.more : 0) + hits.length;
  for (const t of upTools) {
    const r = rankQuery(t, q, words);
    hits.push({ r: r >= 0 ? r : 4, tool: compact ? compactSearchEntry(t) : t });
  }
  hits.sort((a, b) => a.r - b.r || (a.tool.name < b.tool.name ? -1 : a.tool.name > b.tool.name ? 1 : 0));
  const tools = hits.slice(0, lim).map((x) => x.tool);
  let raw = encodeReply(tools, Math.max(0, total - tools.length));
  while (tools.length > 0 && Buffer.byteLength(raw) > maxBytes) {
    tools.pop();
    raw = encodeReply(tools, Math.max(0, total - tools.length));
  }
  return raw;
}

function parse(line) {
  try {
    return JSON.parse(line);
  } catch {
    return null;
  }
}

createInterface({ input: process.stdin, crlfDelay: 1 / 0 }).on("line", (line) => {
  if (closing) return;
  const msg = parse(line);
  if (msg?.method === "initialize" && msg.params) {
    const capabilities = msg.params.capabilities ??= {};
    const experimental = capabilities.experimental ??= {};
    experimental["persona/toolBudgetBytes"] = AGENT_BUDGET;
    line = JSON.stringify(msg);
  }
  if (msg?.method && Object.hasOwn(msg, "id")) {
    if (msg.method === "tools/list") pendingLists.set(msg.id, ++listing);
    else pendingLists.delete(msg.id);
    pendingDispatch.delete(msg.id);
    pendingSearch.delete(msg.id);
    pendingCallNames.delete(msg.id);
    pendingNotes.delete(msg.id);
  }
  if (msg?.method === "tools/call") {
    const callName = msg.params?.name;
    const note = lowerResultBudget(msg.params);
    if (note) {
      line = JSON.stringify(msg);
      if (Object.hasOwn(msg, "id")) pendingNotes.set(msg.id, note);
    }
    if (Object.hasOwn(msg, "id") && typeof callName === "string") {
      let effectiveName = callName;
      if ((callName === FOLD_CALL || callName === DISPATCH) && typeof msg.params?.arguments?.name === "string" && msg.params.arguments.name.trim()) {
        effectiveName = msg.params.arguments.name.trim();
      }
      pendingCallNames.set(msg.id, effectiveName);
    }
    if (!upstreamFolded && callName === DISPATCH) {
      const { name, arguments: input, query } = msg.params.arguments || {};
      if (!name) {
        const text = dispatchCatalog(query);
        send({ jsonrpc: "2.0", id: msg.id, result: { content: [{ type: "text", text }] } });
        return;
      }
      if (Object.hasOwn(msg, "id") && hidden.has(name)) {
        pendingDispatch.set(msg.id, hidden.get(name).inputSchema);
      }
      line = JSON.stringify({ ...msg, params: { ...msg.params, name, arguments: input ?? {} } });
    } else if (upstreamFolded) {
      if (callName === FOLD_CALL || callName === DISPATCH) {
        const raw = isObject(msg.params?.arguments) ? msg.params.arguments : null;
        const inner = typeof raw?.name === "string" ? raw.name.trim() : "";
        const extra = raw ? unexpectedEnvelopeKeys(raw, callName === DISPATCH) : [];
        const tool = hidden.get(inner);
        if (inner && (tool || AGY_LAZY_TOOLS && names.includes(inner)) &&
            ![FOLD_CALL, FOLD_SEARCH, DISPATCH, WORK_SEARCH].includes(inner)) {
          if (extra.length) {
            if (Object.hasOwn(msg, "id")) {
              const shown = extra.length > 8 ? JSON.stringify(extra.slice(0, 8)).slice(0, -1) + ", ...]" : JSON.stringify(extra);
              const hint = parameterHint(tool?.inputSchema);
              const message = `${callName}: unexpected top-level keys ${shown}; nest tool parameters inside "arguments", expected {"name": ${JSON.stringify(inner)}, "arguments": {...}}.` + (hint ? `\n${hint}` : "");
              send({ jsonrpc: "2.0", id: msg.id, error: { code: -32602, message } });
            }
            return;
          }
          if (tool && Object.hasOwn(msg, "id")) pendingDispatch.set(msg.id, tool.inputSchema);
          line = JSON.stringify({ ...msg, params: { ...msg.params, name: inner, arguments: raw.arguments ?? {} } });
        } else if (callName === DISPATCH && !inner && !extra.length && hidden.size && Object.hasOwn(msg, "id")) {
          const query = typeof raw?.query === "string" ? raw.query : "";
          pendingSearch.set(msg.id, { query, names: null, limit: 0, compact: true });
        }
      } else if ((callName === FOLD_SEARCH || callName === WORK_SEARCH) && hidden.size && Object.hasOwn(msg, "id")) {
        const raw = isObject(msg.params?.arguments) ? msg.params.arguments : {};
        const hasNames = Array.isArray(raw.names) && raw.names.some((n) => typeof n === "string");
        const compact = typeof raw.full === "boolean" ? !raw.full : typeof raw.compact === "boolean" ? raw.compact : !hasNames;
        pendingSearch.set(msg.id, { query: raw.query, names: raw.names, limit: raw.limit, compact });
      }
    }
  }
  child.stdin.write(line + "\n");
});

createInterface({ input: child.stdout, crlfDelay: 1 / 0 }).on("line", (line) => {
  if (closing) return;
  const msg = parse(line);
  const response = msg && !Object.hasOwn(msg, "method") && Object.hasOwn(msg, "id") &&
    (Object.hasOwn(msg, "result") || Object.hasOwn(msg, "error"));
  if (response && pendingDispatch.has(msg.id)) {
    const schema = pendingDispatch.get(msg.id);
    pendingDispatch.delete(msg.id);
    if (msg.error?.code === -32602 || msg.result?.isError) {
      const hint = parameterHint(schema);
      if (hint && msg.error?.code === -32602) {
        msg.error.message += "\n" + hint;
        line = JSON.stringify(msg);
      } else if (hint && Array.isArray(msg.result?.content)) {
        const block = msg.result.content.findLast((item) => item?.type === "text" && typeof item.text === "string");
        if (block) {
          block.text += "\n" + hint;
          line = JSON.stringify(msg);
        }
      }
    }
  }
  if (response && pendingSearch.has(msg.id)) {
    const req = pendingSearch.get(msg.id);
    pendingSearch.delete(msg.id);
    if (!msg.error && !msg.result?.isError && hidden.size && Array.isArray(msg.result?.content)) {
      const block = msg.result.content.find((item) => item?.type === "text" && typeof item.text === "string");
      const merged = block && mergeFoldSearch(block.text, req);
      if (merged) {
        block.text = merged;
        line = JSON.stringify(msg);
      }
    }
  }
  if (response && pendingNotes.has(msg.id)) {
    const note = pendingNotes.get(msg.id);
    pendingNotes.delete(msg.id);
    const block = !msg.error && !msg.result?.isError && Array.isArray(msg.result?.content) &&
      msg.result.content.find((item) => item?.type === "text" && typeof item.text === "string");
    if (block) {
      block.text = note + block.text;
      line = JSON.stringify(msg);
    }
  }
  if (response && pendingCallNames.has(msg.id)) {
    const toolName = pendingCallNames.get(msg.id);
    pendingCallNames.delete(msg.id);
    if (!msg.error && !RESULT_GUARD_SKIP.has(toolName) && Array.isArray(msg.result?.content)) {
      const maxBytes = configuredResultMaxBytes();
      let changed = false;
      for (const item of msg.result.content) {
        if (item?.type === "text" && typeof item.text === "string" && Buffer.byteLength(item.text) > maxBytes) {
          item.text = shapeOversizedToolResult(item.text, maxBytes, toolName);
          changed = true;
        }
      }
      if (changed) line = JSON.stringify(msg);
    }
  }
  const list = response && pendingLists.get(msg.id);
  if (list && pendingLists.delete(msg.id)) {
    const tools = msg.result?.tools;
    if (list < listed) {
      send(msg.error ? msg : { ...latestList, id: msg.id });
      return;
    }
    listed = list;
    latestList = msg;
    if (msg.error || !Array.isArray(tools)) {
      reportDiscovery("discovery_failed");
    } else if (!tools.length) {
      hidden.clear();
      names = [];
      upstreamFolded = false;
      reportDiscovery("empty_catalog");
    } else {
      const all = tools.map((tool) => ({ ...tool, inputSchema: agyInputSchema(tool.inputSchema) }));
      hidden.clear();
      names = tools.map((t) => t.name);
      let advertised;
      if (msg.result._meta?.["persona/toolBudgetApplied"] === true) {
        upstreamFolded = true;
        advertised = all;
        for (const tool of all) (tool._meta ??= {})["antigravity/alwaysLoad"] = true;
      } else if (tools.some((t) => t && t.name === FOLD_CALL)) {
        upstreamFolded = true;
        advertised = all;
        const totalW = all.reduce((sum, t) => sum + size(t) + 256, 0);
        if (!AGY_LAZY_TOOLS && totalW > AGENT_BUDGET) {
          const kept = new Set();
          let budget = 0;
          let metaMax = 0;
          all.forEach((t, i) => {
            if (t.name === FOLD_CALL || t.name === FOLD_SEARCH) {
              kept.add(i);
              budget += size(t) + 256;
              metaMax = Math.max(metaMax, size(t));
            }
          });
          const priority = all.some((t) => t.name === "leader_progress") ? LEADER_PRIORITY : ["task_plan", "task_review"];
          pickIndices(all, metaMax, () => true, AGENT_BUDGET, budget, kept, true, priority);
          advertised = all.filter((t, i) => {
            if (kept.has(i)) return true;
            hidden.set(t.name, t);
            return false;
          });
        }
      } else {
        upstreamFolded = false;
        const kept = new Set();
        const alwaysLoaded = (t) => t._meta?.["anthropic/alwaysLoad"] === true;
        const hasAlways = !AGENT_MODE && tools.some(alwaysLoaded);
        const cap = hasAlways && !tools.every(alwaysLoaded) ? ASST_BUDGET : AGENT_BUDGET;
        pickIndices(all, DISPATCH_SIZE, (t) => !hasAlways || alwaysLoaded(t), cap, DISPATCH_SIZE + 256, kept, false);
        advertised = all.filter((_, i) => kept.has(i));
        advertised.push(DISPATCH_TOOL);
        tools.forEach((tool, i) => { if (!kept.has(i)) hidden.set(tool.name, tool); });
      }
      msg.result.tools = advertised;
      line = JSON.stringify(msg);
      reportDiscovery(process.pid);
    }
  }
  process.stdout.write(line + "\n");
});
