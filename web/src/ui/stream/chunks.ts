// Streaming Markdown in chunks (ported from cindy's streamingMarkdownChunks): the text is cut at top-level blank lines,
// so the chunks before the last are sealed and keep their parse and DOM (React.memo); only the growing last one is
// parsed again at each update.

export interface Chunk {
  /** Where it starts in the text: its React key and its fade state's key. */
  start: number;
  content: string;
}

export interface Fence {
  marker: string;
  length: number;
}

// A line that continues the block above it: indented, a list item (also one with no text yet, a "2." or "-" alone on
// its line, which is still the list's next item) or a quote.
const continues = (line: string) => /^[\t ]/.test(line) || /^(?:[-+*]|\d{1,9}[.)])(?:[\t ]|$)/.test(line) || line.startsWith(">");

// The growing last line may still become a list item (a "2" before its "."): no cut before it until it says (#1966).
const mayContinue = (line: string) => /^(?:[-+*]|\d{1,9}[.)]?)$/.test(line);

/** A code fence line (``` or ~~~, up to 3 spaces in): its character, length and what follows it. */
export function fenceRun(line: string): { marker: string; length: number; rest: string } | null {
  const m = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
  return m ? { marker: m[1][0], length: m[1].length, rest: m[2] } : null;
}

/** Whether a fence line closes the open fence `f`. */
export const closes = (f: Fence, run: { marker: string; length: number; rest: string }) => run.marker === f.marker && run.length >= f.length && !run.rest.trim();

/** Reference definitions ([x]: url) and HTML block starts, wherever they are written, code included. */
export const hasCrossBlockSyntax = (md: string) =>
  // A definition can be in a list or quote and its label can span lines.
  (md.includes("]:") && /\[(?:\\[^\r\n]|[^[\]\\]){1,999}\]:/.test(md)) ||
  (md.includes("<") && /^ {0,3}<(?:!--|\?|!\[CDATA\[|![A-Za-z]|\/?[A-Za-z][A-Za-z0-9-]*(?:[\t />]|$))/m.test(md));

// The only lines allowed outside fences by onlyPlainOutsideFences, all unindented.
// Paragraph text: it starts with a letter, a digit, an opening bracket or quote, emphasis or a code span.
const PLAIN_TEXT = /^(?:[\p{L}\p{N}("“（「《【]|\*{1,2}[\p{L}\p{N}]|`(?!``))/u;
const ORDERED_MARK = /^\d{1,9}[.)](?:[\t ]|$)/;
// One space after the marker, maybe a task box; what follows has to be plain text itself.
const LIST_MARK = /^(?:[-+*]|\d{1,9}[.)]) (?:\[[ xX]\] )?/;
const HEADING_OR_TABLE = /^(?:#{1,6}(?: |$)|\|)/;

function plainLine(line: string): boolean {
  if (/^[\t ]*$/.test(line) || HEADING_OR_TABLE.test(line)) return true;
  const item = LIST_MARK.exec(line);
  const text = item ? line.slice(item[0].length) : line;
  // (a marker left here is a nested or an empty list)
  return PLAIN_TEXT.test(text) && !ORDERED_MARK.test(text);
}

/**
 * Whether every line is either inside an unindented code fence or of a plainly safe shape: blank, paragraph text, an
 * ATX heading, a flat list item, a pipe table row. An allowlist: indented lines, quotes, HTML, math, definitions,
 * pictures and anything else not listed say no, as splitChunks may not see where their blocks end.
 */
function onlyPlainOutsideFences(md: string): boolean {
  // Markdown ends a line at these; splitting at \n does not.
  if (/\r(?!\n)|[\u2028\u2029]/.test(md)) return false;
  let fence: Fence | null = null;
  for (const raw of md.split("\n")) {
    const line = raw.replace(/\r$/, "");
    const run = fenceRun(line);
    if (fence) {
      if (run && closes(fence, run)) {
        // Markdown lets only spaces and tabs follow a closing fence; closes() takes any white space.
        if (!/^[\t ]*$/.test(run.rest)) return false;
        fence = null;
      }
    } else if (run) {
      if (line.startsWith(" ") || (run.marker === "`" && run.rest.includes("`"))) return false;
      fence = run;
    } else if (!plainLine(line) || line.includes("![")) return false;
  }
  return true;
}

/**
 * Text whose parts depend on each other across blocks stays one chunk: reference definitions (used above them), HTML
 * blocks. Inside a code fence they are only code, but that is taken as known only when the rest of the text is plain.
 * (cindy also keeps several headings together for their ids; headings here have none.)
 */
const needsWholeDocument = (md: string) => hasCrossBlockSyntax(md) && !onlyPlainOutsideFences(md);

/**
 * The sealed top-level blocks and the growing tail. A cut is a blank line outside code fences and $$ blocks whose next
 * non-blank line starts a new top-level block (not an indented, list or quote continuation).
 */
export function splitChunks(md: string): Chunk[] {
  if ((!md.includes("\n\n") && !md.includes("\r\n\r\n")) || needsWholeDocument(md)) return [{ start: 0, content: md }];
  const cuts: number[] = [];
  let pending: number | null = null;
  let fence: Fence | null = null;
  let math = false;
  for (let start = 0; start <= md.length; ) {
    const nl = md.indexOf("\n", start);
    const end = nl < 0 ? md.length : nl;
    const line = md.slice(start, end).replace(/\r$/, "");
    if (pending !== null && line.trim()) {
      if (!continues(line) && !(nl < 0 && mayContinue(line))) cuts.push(pending);
      pending = null;
    }
    const run = fenceRun(line);
    if (run) fence = !fence ? run : closes(fence, run) ? null : fence;
    // (one still open is \$\$ here: normalizeMath escapes a $$ until its closing one is written)
    else if (!fence && /^ {0,3}(?:\$\$|\\\$\\\$)[\t ]*$/.test(line)) math = !math;
    // a \[ … \] block still being written: normalizeMath makes it $$ … $$ only once its \] is there
    else if (!fence && /^ {0,3}\\\[[\t ]*$/.test(line)) math = true;
    else if (!fence && /^ {0,3}\\\][\t ]*$/.test(line)) math = false;
    if (!fence && !math && !line.trim() && nl >= 0) pending = nl + 1;
    if (nl < 0) break;
    start = nl + 1;
  }
  if (!cuts.length) return [{ start: 0, content: md }];
  const out: Chunk[] = [];
  const hasPictures = md.includes("![");
  let start = 0;
  let previousEnd = 0;
  let previousHasPicture = false;
  for (const end of [...cuts, md.length]) {
    // The picture plugin can combine runs in neighboring paragraphs, so parse them together.
    const hasPicture = hasPictures && md.slice(previousEnd, end).includes("![");
    if (previousEnd > start && !(previousHasPicture && hasPicture)) {
      out.push({ start, content: md.slice(start, previousEnd) });
      start = previousEnd;
    }
    previousEnd = end;
    previousHasPicture = hasPicture;
  }
  out.push({ start, content: md.slice(start) });
  return out;
}

export type LongMarkdownBlock = {
  start: number;
  end: number;
  code?: { lang: string; content: string };
};

const ATX_HEADING = /^ {0,3}#{1,6}(?:[ \t]|$)/;
// Labels can span lines or appear in containers. A definition the top-level scanner
// cannot copy safely (including a footnote) keeps the document in one parse.
const DOCUMENT_DEFINITION = /^(?:[ \t>]|(?:[-+*]|\d{1,9}[.)])[ \t])*\[(?:\\[^\r\n]|[^[\]\\]){1,999}\]:/;
const REFERENCE_DEFINITION = /^ {0,3}\[(?!\^)(?:\\[^\r\n]|[^\][\\\r\n]){1,999}\]:[ \t]*(?:\n[ \t]*)?(?:<[^<>\n]*>|[^ \t\n]+)(?:[ \t]+(?=["'(])|\n[ \t]*(?=["'(]))?(?:(?:"[^"]*"|'[^']*'|\([^)]*\)))?[ \t]*(?=\n|$)/;

// HTML block contents are literal in chat. A blank line or heading inside one is not a Markdown boundary.
function htmlBlockEnd(line: string, afterBlank: boolean): RegExp | null {
  if (/^ {0,3}<(?:script|pre|style|textarea)(?:[\t >]|$)/i.test(line)) return /<\/(?:script|pre|style|textarea)>/i;
  if (/^ {0,3}<!--/.test(line)) return /-->/;
  if (/^ {0,3}<\?/.test(line)) return /\?>/;
  if (/^ {0,3}<!\[CDATA\[/.test(line)) return /\]\]>/;
  if (/^ {0,3}<![A-Z]/i.test(line)) return />/;
  if (/^ {0,3}<\/?(?:address|article|aside|blockquote|body|details|div|footer|form|h[1-6]|head|header|html|li|main|nav|ol|p|section|table|tbody|td|th|tr|ul)(?:[\t />]|$)/i.test(line) ||
      (afterBlank && /^ {0,3}<\/?[A-Z][A-Z0-9-]*(?:[\t ][^<>]*)?\/?>[ \t]*$/i.test(line))) return /^$/;
  return null;
}

/** Find safe cuts in settled prose, and copy link definitions in document order for references across those cuts.
 * Streaming keeps its original blank-line policy so a growing chunk can settle without moving earlier content. */
export function longMarkdownBlocks(md: string, maxChars: number): { blocks: LongMarkdownBlock[]; definitions: string[]; needsDocument: boolean } {
  const blocks: LongMarkdownBlock[] = [];
  const definitions: string[] = [];
  let at = 0;
  let afterBlank = true;
  let container: "list" | "quote" | "code" | null = null;
  let definitionEnd = 0;
  const mayDefine = md.includes("]:");
  let needsDocument = false;
  let math = false;
  let html: RegExp | null = null;
  let open: { fence: Fence; content: number; indent: number; lang: string } | null = null;
  const cut = (end: number, code?: LongMarkdownBlock["code"]) => {
    if (end > at) blocks.push({ start: at, end, code });
    at = end;
  };
  const closeCode = (contentEnd: number, end: number) => {
    const { content, indent, lang } = open!;
    // Only read the source of an oversized code block. Smaller fences go through the normal Markdown components.
    if (end - at > maxChars) {
      const raw = md.slice(content, contentEnd);
      const code = indent ? raw.replace(new RegExp("^ {1," + indent + "}", "gm"), "") : raw;
      cut(end, { lang, content: code && !code.endsWith("\n") ? code + "\n" : code });
    } else {
      cut(end);
    }
    open = null;
  };
  for (let start = 0; start < md.length; ) {
    const nl = md.indexOf("\n", start);
    const end = nl < 0 ? md.length : nl + 1;
    const line = md.slice(start, nl < 0 ? end : nl);
    const blank = !line.trim();
    const run = fenceRun(line);
    if (start < definitionEnd) {
      start = end;
      continue;
    }
    if (open) {
      if (run && closes(open.fence, run)) closeCode(start, end);
    } else if (html) {
      if (html.test(line.trim())) html = null;
    } else if (math) {
      if (/^ {0,3}(?:\$\$|\\\$\\\$|\\\])[\t ]*$/.test(line)) math = false;
    } else if (!blank) {
      const indented = /^[ \t]/.test(line);
      const quoted = /^ {0,3}>/.test(line);
      const indentedCode = /^(?: {4}| {0,3}\t)/.test(line);
      const heading = (container !== "list" || !indented) && ATX_HEADING.test(line);
      const listItem = /^ {0,3}(?:[-+*]|\d{1,9}[.)])(?:[\t ]|$)/.test(line);
      const startsList = container !== "list" && /^ {0,3}(?:[-+*]|1[.)])[\t ]+\S/.test(line);
      const startsQuote = container === null && quoted;
      // A blank without a quote marker ends a block quote, even before another quoted line.
      const continuing = container === "list" ? (listItem || indented) : container === "code" && indentedCode;
      if (heading || startsList || startsQuote || (afterBlank && !continuing)) {
        cut(start);
        container = null;
      }
      // Fences indented under a list stay in the list. A standalone fence can interrupt a paragraph.
      if (run && (container !== "list" || !indented) && !(run.marker === "\u0060" && run.rest.includes("\u0060"))) {
        cut(start);
        open = {
          fence: run,
          content: end,
          indent: line.length - line.trimStart().length,
          lang: /^[\w#+-]+/.exec(run.rest.trimStart())?.[0].toLowerCase() ?? "",
        };
        container = null;
      } else {
        html = htmlBlockEnd(line, afterBlank);
        if (html?.test(line.trim())) html = null;
        math = /^ {0,3}(?:\$\$|\\\$\\\$|\\\[)[\t ]*$/.test(line);
        if ((afterBlank || start === at || start === definitionEnd) && !(container === "list" && indented) && !html && !math && /^ {0,3}\[/.test(line)) {
          const definition = REFERENCE_DEFINITION.exec(md.slice(start))?.[0];
          if (definition) {
            definitions.push(definition);
            definitionEnd = start + definition.length + 1;
          }
        }
        if (mayDefine && !needsDocument && definitionEnd <= start && !html && !math &&
            (!indentedCode || container === "list") && line.includes("[") && DOCUMENT_DEFINITION.test(md.slice(start))) {
          needsDocument = true;
        }
        if (heading) cut(end);
        if (listItem) container = "list";
        else if (!container && quoted) container = "quote";
        else if (!container && afterBlank && indentedCode) container = "code";
      }
    }
    afterBlank = blank;
    start = end;
  }
  if (open) closeCode(md.length, md.length);
  cut(md.length);
  return { blocks, definitions, needsDocument };
}
