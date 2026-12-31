// A model id the way people read it (#26534, docs/web/web.md "Model names"): "seed-ultrafast[1m]" is "Seed Ultrafast",
// "claude-opus-5-5" is "Opus 5.5", "passthrough/<route>/gpt-6.2-sol" is "GPT-6.2 Sol". Where a model runs (a gateway's
// route, Bedrock's region and vendor, Vertex's "@date", a snapshot's date stamp) and its context window ("[1m]") are not
// part of its name; a name with capitals of its own ("GLM-4.6") is kept as written. The hub's twin is
// server/internal/modelname; both are pinned by spec/fixtures/model-names/names.json. Display only: requests always
// carry the raw id. First-screen code (the composer's pill): keep it small.

/** `id` as people read it; "" for an empty id or a placeholder such as "<synthetic>". A name a confirmation or a list
 *  gave instead of an id ("`Opus 5.5`", "seed Lite") is read the same way, without its wrapping (cleanModelRef). */
export function modelDisplayName(id: string | undefined): string {
  const s = cleanModelRef(id);
  if (!s || placeholder(s)) return "";
  const base = core(s);
  if (!base) {
    const t = s.replace(/^\/+|\/+$/g, "");
    return t && t !== s ? modelDisplayName(t) : "";
  }
  const named = claude(base) ?? gpt(base);
  if (named) return named;
  // a name, not an id (ids have no spaces): its lower-case words as a name's ("seed Lite" → "Seed Lite")
  if (/\s/.test(base)) return base.split(/\s+/).map((w) => (/^[a-z0-9.]+$/.test(w) ? word(w) : w)).join(" ");
  if (base.toLowerCase() !== base) return base;
  return base.split(/[-_:]+/).filter(Boolean).map(word).join(" ");
}

/** The context window a trailing size marker names, in capitals ("[1m]" → "1M", a name's "(1M context)" → "1M"); ""
 *  when the id has none. */
export function modelContextSize(id: string | undefined): string {
  return cutWindow(cleanModelRef(id))[1];
}

/** A model as a confirmation or a list wrote it, without what wraps it: terminal styling, Markdown code or bold marks
 *  and quotes around it, and what Claude Code says after it ("`Opus 5.5` and saved as your default for new sessions").
 *  A plain id comes back trimmed. */
export function cleanModelRef(id: string | undefined): string {
  // eslint-disable-next-line no-control-regex
  let s = (id ?? "").replace(/\x1b\[[\d;]*[@-~]/g, "");
  const saved = s.toLowerCase().indexOf(" and saved as ");
  if (saved > 0) s = s.slice(0, saved);
  for (;;) {
    const t = s.trim().replace(/^[`*"']+|[`*"']+$/g, "").trim();
    if (t === s) return s;
    s = t;
  }
}

/** Whether `answered` (what the transcript or gateway reports wrote a reply) is the model `picked`: the same model once
 *  where it runs, its window and its snapshot date are left out, in any case and with any separators ("seed Lite" for
 *  "seed-lite"), by id or by the name an id reads as ("Opus 5.5" for "claude-opus-5-5"), a Claude tier alias and that
 *  tier's model, or a gateway's longer spelling of the same model. Each side is read without its wrapping first
 *  (cleanModelRef). false when either names no model. */
export function sameModelId(picked: string | undefined, answered: string | undefined): boolean {
  const p = key(picked);
  const a = key(answered);
  if (!p || !a) return false;
  const n = named(picked);
  return p === a || tierOf(p, a) || tierOf(a, p) || (Boolean(n) && n === named(answered)) || longer(p, a) || longer(a, p);
}

/** Only for reply attribution. `aliases`: the IDs of the catalog row the request names (replyAliases), absent when
 *  the catalog does not list it. Catalog aliases are exact IDs, not tier wildcards. Without a mapping, accept a
 *  multi-word gateway route after a complete, versioned tier ID on the request side only, and only for a listed
 *  row: a longer spelling the catalog does not list (typed, passed through, not read yet) may be a model of its own.
 *  Never trim an arbitrary model to a common prefix: variants and shorter versions must still warn. */
export function matchesReplyAlias(picked: string, answered: string, aliases?: readonly string[]): boolean {
  const base = key(answered);
  if (!base || !aliases) return false;
  const request = key(picked);
  const ids = aliases.map(key);
  if (ids.includes(base)) return true;
  // A folded tier shorthand is not a different target. A different concrete mapping is stronger than spelling.
  if (ids.some((id) => id !== request && !TIERS.has(id))) return false;
  if (!request.startsWith(`${base}-`) || !/\d$/.test(base) || !claude(base)) return false;
  const route = request.slice(base.length + 1).split("-");
  return route.length >= 2 && route.every((part) => /^[a-z]+$/.test(part) && !TIERS.has(part) &&
    !/^(?:thinking|minimal|low|medium|high|xhigh|max|mini|pro|lite|preview)$/.test(part));
}

function key(id: string | undefined): string {
  const s = cleanModelRef(id);
  return !s || placeholder(s) ? "" : joined(core(s).toLowerCase(), /[\s_]+/);
}

const named = (id: string | undefined) => joined(modelDisplayName(id).toLowerCase(), /[\s_-]+/);

const joined = (s: string, seps: RegExp) => s.split(seps).filter(Boolean).join("-");

const SNAPSHOT_DATE = /-(?:\d{8}|\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01]))(?:-\d{1,2})?$/;

function core(id: string): string {
  let s = cutWindow(id)[0];
  s = s.slice(s.lastIndexOf("/") + 1);
  if (s.startsWith("~")) s = s.slice(1);
  const at = s.toLowerCase().indexOf("anthropic.");
  if (at === 0 || (at > 1 && at <= 9 && s[at - 1] === "." && /^[a-z]+$/i.test(s.slice(0, at - 1)))) s = s.slice(at + "anthropic.".length);
  const vertex = s.lastIndexOf("@");
  if (vertex > 0) s = s.slice(0, vertex);
  s = s.replace(/-v\d+:\d+$/, "");
  return s.replace(SNAPSHOT_DATE, (m, offset: number) => (offset > 0 ? "" : m));
}

function cutWindow(s: string): [string, string] {
  const m = /^(.+?)\s*(?:\[(\d+(?:\.\d+)?)([km])\]|\(\s*(\d+(?:\.\d+)?)([km])\s+context\s*\))$/i.exec(s);
  return m ? [m[1].trim(), (m[2] ?? m[4]) + (m[3] ?? m[5]).toUpperCase()] : [s, ""];
}

const TIERS = new Set(["opus", "sonnet", "haiku", "fable"]);
const cap = (s: string) => (s ? s[0].toUpperCase() + s.slice(1) : s);

function claude(s: string): string | undefined {
  const l = s.toLowerCase();
  if (TIERS.has(l)) return cap(l);
  if (!l.startsWith("claude-")) return undefined;
  const parts = l.slice("claude-".length).split("-");
  const versions = (xs: string[]) => xs.every((p) => /^\d{1,2}$/.test(p));
  if (TIERS.has(parts[0]) && versions(parts.slice(1))) return [cap(parts[0]), parts.slice(1).join(".")].filter(Boolean).join(" ");
  const last = parts[parts.length - 1];
  if (parts.length > 1 && TIERS.has(last) && versions(parts.slice(0, -1))) return `${cap(last)} ${parts.slice(0, -1).join(".")}`;
  return undefined;
}

function gpt(s: string): string | undefined {
  const l = s.toLowerCase();
  if (!l.startsWith("gpt-")) return undefined;
  const parts = l.slice(4).split("-");
  if (!parts.length || parts.some((p) => !p)) return undefined;
  return `GPT-${parts.map((p, i) => (i ? cap(p) : p)).join(" ")}`;
}

const BRANDS: Record<string, string> = { deepseek: "DeepSeek", minimax: "MiniMax", openai: "OpenAI" };

function word(w: string): string {
  if (BRANDS[w]) return BRANDS[w];
  if (/^\d[\d.]*$/.test(w) || /^o\d+$/.test(w)) return w;
  if (w.length <= 4 && /^[a-z]+$/.test(w) && !/[aeiouy]/.test(w)) return w.toUpperCase();
  if (/^\d+[bkm]$/.test(w)) return w.toUpperCase();
  return cap(w);
}

function tierOf(tier: string, model: string): boolean {
  return TIERS.has(tier) && Boolean(claude(model)?.toLowerCase().startsWith(tier));
}

const longer = (long: string, short: string) => short.includes("-") && long.endsWith(`-${short}`);

const placeholder = (s: string) => s.startsWith("<") && s.endsWith(">");

const QUALIFIER = /^(.*?)\s*[(（[]([^()（）[\]]*)[)）\]]\s*$/u;
const SIZE = /^(\d+(?:\.\d+)?)\s*([km])(?:\s*(?:context|ctx|tokens?|上下文|コンテキスト))?$/iu;

/** A name a list gives, without a trailing context-window qualifier ("Opus 5.5 (1M context)", "Opus [1m]" → "Opus 5.5",
 *  "Opus"), and the size it named ("1M"; "" when it named none). Another qualifier ("Default (recommended)") stays. */
export function withoutContextQualifier(name: string): [string, string] {
  const m = QUALIFIER.exec(name);
  const size = m && m[1].trim() ? SIZE.exec(m[2].trim()) : null;
  return size ? [m![1].trim(), `${size[1]}${size[2].toUpperCase()}`] : [name, ""];
}

const GEMINI_TIERS = new Set(["flash", "pro", "ultra", "nano", "lite", "thinking", "exp", "preview", "experimental"]);
const isVer = (s: string) => /^\d[\d.]*$/.test(s);
const isAlphaWord = (s: string) => /^[a-z]+$/i.test(s);

/** Deterministic, display-only shortened model name for narrow mobile pills when the full name overflows
 *  ("Gemini 4 Neon" → "Neon", "Gemini 3.8 Flash" → "3.8 Flash", "GPT-6.2 Sol" → "6.2 Sol", "DeepSeek V4" → "DS V4",
 *  "Opus 5.5 (1M context)" → "Opus 5.5 1M"). Unmatched names fall back to their full display name. Display only. */
export function modelCompactDisplayName(id: string | undefined): string {
  const s = cleanModelRef(id);
  if (!s || placeholder(s)) return "";
  let [base, size] = cutWindow(s);
  let name = /\s/.test(base)
    ? base.split(/\s+/).map((w) => (/^[a-z0-9.]+$/.test(w) ? word(w) : w)).join(" ")
    : modelDisplayName(base);
  if (!name) return "";
  const q = QUALIFIER.exec(name);
  if (q && q[1].trim()) {
    const qSize = SIZE.exec(q[2].trim());
    if (!size && qSize) size = `${qSize[1]}${qSize[2].toUpperCase()}`;
    name = q[1].trim();
  }
  const words = name.split(/\s+/).filter(Boolean);
  if (!size && words.length > 1 && /^\d+(?:\.\d+)?[km]$/i.test(words[words.length - 1])) {
    size = words.pop()!.toUpperCase();
  }
  const short = compactCore(words);
  return size && short ? `${short} ${size}` : short;
}

function compactCore(words: string[]): string {
  if (!words.length) return "";
  if (words.length === 1) {
    return words[0].toLowerCase().startsWith("minimax-") && words[0].length > 8 ? words[0].slice(8) : words[0];
  }
  const first = words[0].toLowerCase();
  const rest = words.slice(1);
  if (first === "claude" && TIERS.has(rest[0].toLowerCase())) return rest.join(" ");
  if (first === "gemini") {
    if (rest.length >= 2 && rest[0].toLowerCase() === "pro" && rest[1].toLowerCase() === "orchestrator") return rest.slice(1).join(" ");
    if (rest[0].toLowerCase() === "orchestrator") return rest.join(" ");
    if (rest.length >= 2 && isVer(rest[0])) {
      if (rest.length === 2 && isAlphaWord(rest[1]) && !GEMINI_TIERS.has(rest[1].toLowerCase())) return rest[1];
      return rest.join(" ");
    }
  }
  if (first === "doubao" && rest[0].toLowerCase() === "seed") {
    return (rest.length >= 3 && rest[rest.length - 1].toLowerCase() === "thinking" ? rest.slice(0, -1) : rest).join(" ");
  }
  if (first === "deepseek") return `DS ${rest.join(" ")}`;
  if (first === "kimi") {
    return (rest.length >= 2 && rest[rest.length - 1].toLowerCase() === "thinking" ? rest.slice(0, -1) : rest).join(" ");
  }
  if (first === "minimax") {
    return (rest.length >= 2 && rest[rest.length - 1].toLowerCase() === "highspeed" ? rest.slice(0, -1) : rest).join(" ");
  }
  if (first === "qwen" && rest.length >= 2 && rest.some(isAlphaWord)) return rest.join(" ");
  if (first.startsWith("gpt-") && words[0].length > 4 && rest.some(isAlphaWord)) {
    return `${words[0].slice(4)} ${rest.join(" ")}`;
  }
  return words.join(" ");
}
