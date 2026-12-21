// Lazy Markdown document helpers used only by the file & archive viewers (kept off the first-screen bundle).

/** A fence line's run of backticks or tildes (three or more): ```` opens a block only ```` or longer ends. */
function openingFence(t: string): string {
  return /^(`{3,}|~{3,})/.exec(t)![1];
}

/** Whether `t` ends the block `fence` opened (CommonMark): the same character, at least as many, nothing after. */
function closesFence(t: string, fence: string): boolean {
  const run = /^(`+|~+)/.exec(t)?.[1];
  return !!run && run[0] === fence[0] && run.length >= fence.length && !t.slice(run.length).trim();
}

/**
 * The HTML READMEs use (centered <p>, <img width=…>, image grids in <table>) as Markdown; other tags dropped, their
 * text kept. react-markdown shows raw HTML as text. Code fences are left alone. (iOS MarkdownHTML.simplify)
 */
export function simplifyHTML(md: string): string {
  if (!md.includes("<")) return md;
  const result: string[] = [];
  let fence: string | null = null;
  let table: string[] | null = null;
  for (const line of md.split("\n")) {
    const t = line.trim();
    if (fence) {
      if (closesFence(t, fence)) fence = null;
      result.push(line);
      continue;
    }
    if (t.startsWith("```") || t.startsWith("~~~")) {
      fence = openingFence(t);
      result.push(line);
      continue;
    }
    if (table) {
      table.push(line);
      if (/<\/table>/i.test(t)) {
        result.push(...htmlTable(table.join("\n")));
        table = null;
      }
      continue;
    }
    if (/^<table\b/i.test(t)) {
      if (/<\/table>/i.test(t)) result.push(...htmlTable(t));
      else table = [line];
      continue;
    }
    if (t.startsWith("<") && !t.startsWith("<http")) {
      const s = inlineHTML(t);
      if (s) result.push(s);
      continue;
    }
    result.push(line);
  }
  if (table) result.push(...table);
  return result.join("\n");
}

function htmlTable(html: string): string[] {
  const rows = captures(/<tr\b[^>]*>([\s\S]*?)<\/tr>/gi, html)
    .map((row) => captures(/<t[dh]\b[^>]*>([\s\S]*?)<\/t[dh]>/gi, row).map((c) => inlineHTML(c).replace(/\|/g, "\\|")))
    .filter((r) => r.length);
  if (!rows.length) return [];
  const width = Math.max(...rows.map((r) => r.length));
  const line = (cells: string[]) => "| " + [...cells, ...Array(width - cells.length).fill("")].join(" | ") + " |";
  return ["", line(rows[0]), line(Array(width).fill("---")), ...rows.slice(1).map(line), ""];
}

/** Images and links into Markdown, line breaks into spaces, other tags dropped, entities decoded. */
export function inlineHTML(html: string): string {
  let s = html.replace(/<img\b[^>]*>/gi, (tag) => {
    const src = attr("src", tag);
    return src ? `![${attr("alt", tag) ?? ""}](${src})` : "";
  });
  s = s.replace(/<a\b[^>]*>([\s\S]*?)<\/a>/gi, (tag, inner: string) => {
    const text = inner.replace(/<[^>]+>/g, "");
    const href = attr("href", tag);
    return href ? `[${text}](${href})` : text;
  });
  s = s.replace(/<br\s*\/?>/gi, " ").replace(/<[^>]+>/g, "");
  for (const [k, v] of [
    ["&nbsp;", " "],
    ["&lt;", "<"],
    ["&gt;", ">"],
    ["&quot;", '"'],
    ["&amp;", "&"],
  ])
    s = s.split(k).join(v);
  return s.split(/\s+/).filter(Boolean).join(" ");
}

function attr(name: string, tag: string): string | null {
  return new RegExp(`\\b${name}\\s*=\\s*["']([^"']*)["']`, "i").exec(tag)?.[1] ?? null;
}

function captures(re: RegExp, s: string): string[] {
  return [...s.matchAll(re)].map((m) => m[1]);
}

/**
 * A long Markdown file cut between top-level blocks into pieces of about `target` lines, so the page lays out only
 * what is on screen. Never inside a code fence or display math, before an indented line (a list item's continuation,
 * indented code) or a table's rows; link definitions go with every piece so references still resolve. (iOS MarkdownChunks)
 */
export function markdownChunks(text: string, target = 40): string[] {
  const lines = text.split("\n");
  if (lines.length <= target) return [text];
  const defs = lines.filter((l) => /^ {0,3}\[[^\]]+\]:\s*\S/.test(l));
  const chunks: string[] = [];
  let cur: string[] = [];
  let fence: string | null = null;
  // The delimiter that ends an open display formula ($$ … $$ or \[ … \]), which may hold blank lines.
  let math: string | null = null;
  lines.forEach((line, i) => {
    const t = line.trim();
    if (fence) {
      if (closesFence(t, fence)) fence = null;
    } else if (math) {
      if (t.includes(math)) math = null;
    } else if (t.startsWith("```") || t.startsWith("~~~")) fence = openingFence(t);
    else if ((t.match(/(?<!\\)\$\$/g) ?? []).length % 2) math = "$$";
    else if (/(?<!\\)\\\[/.test(t) && !t.slice(t.lastIndexOf("\\[")).includes("\\]")) math = "\\]";
    cur.push(line);
    if (fence || math || cur.length < target || t || i + 1 >= lines.length) return;
    const next = lines[i + 1];
    if (next.startsWith(" ") || next.startsWith("\t") || !next.trim()) return;
    chunks.push(cur.join("\n"));
    cur = [];
  });
  if (cur.length) chunks.push(cur.join("\n"));
  if (!defs.length || chunks.length < 2) return chunks;
  const tail = "\n\n" + defs.join("\n");
  return chunks.map((c) => c + tail);
}
