/**
 * Rewrites inline and display math formulas in Markdown into canonical fence and
 * `persona-math:` image destinations before block/inline Markdown parsing,
 * matching `apple/Packages/PersonaKit/Sources/PersonaKit/MathMarkdown.swift`.
 */

export const MATH_SCHEME: string = 'persona-math';
export const MATH_FENCE: string = 'math';

interface FenceInfo {
  readonly char: string;
  readonly length: number;
}

export interface MathSpan {
  readonly start: number;
  readonly end: number;
  readonly tex: string;
}

function openingFence(trimmed: string): FenceInfo | undefined {
  const m = /^(`{3,}|~{3,})(.*)$/.exec(trimmed);
  if (!m) return undefined;
  const char = m[1][0];
  const info = m[2].trim();
  if (char === '`' && info.includes('`')) return undefined;
  return { char, length: m[1].length };
}

function closesFence(trimmed: string, fence: FenceInfo): boolean {
  let count = 0;
  while (count < trimmed.length && trimmed[count] === fence.char) count++;
  return count >= fence.length && trimmed.slice(count).trim().length === 0;
}

function isWhitespaceChar(ch: string): boolean {
  return ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r';
}

function isDigitChar(ch: string): boolean {
  return ch >= '0' && ch <= '9';
}

function findCharPair(value: string, first: string, second: string, from: number): number {
  for (let i = from; i + 1 < value.length; i++) {
    if (first === '\\' && value[i] === '\\' && value[i + 1] === '\\') {
      i++;
      continue;
    }
    if (value[i] === first && value[i + 1] === second) return i;
  }
  return -1;
}

function plausibleMathTex(tex: string): boolean {
  if (!tex || tex.length > 400) return false;
  let hasWide = false;
  for (let i = 0; i < tex.length; i++) {
    const cp = tex.charCodeAt(i);
    if ((cp >= 0x3000 && cp <= 0x9fff) || (cp >= 0xff00 && cp <= 0xffef)) {
      hasWide = true;
      break;
    }
  }
  return !hasWide || tex.includes('\\text');
}

export function inlineMathSpans(line: string): MathSpan[] {
  const spans: MathSpan[] = [];
  let i = 0;
  let tick = 0;
  while (i < line.length) {
    if (line[i] === '`') {
      let n = 0;
      while (i + n < line.length && line[i + n] === '`') n++;
      tick = tick === 0 ? n : (tick === n ? 0 : tick);
      i += n;
      continue;
    }
    if (tick > 0) {
      i++;
      continue;
    }
    if (line[i] === '\\' && i + 1 < line.length) {
      if (line[i + 1] === '(') {
        const end = findCharPair(line, '\\', ')', i + 2);
        if (end >= 0) {
          const tex = line.slice(i + 2, end);
          if (tex.trim().length > 0) {
            spans.push({ start: i, end: end + 2, tex });
          }
          i = end + 2;
          continue;
        }
      }
      i += 2;
      continue;
    }
    if (line[i] === '$' && i + 1 < line.length && line[i + 1] !== '$' && !isWhitespaceChar(line[i + 1])) {
      let j = i + 1;
      let close = -1;
      while (j < line.length) {
        if (line[j] === '\\') {
          j += 2;
          continue;
        }
        if (line[j] === '$') {
          const afterDigit = j + 1 < line.length && isDigitChar(line[j + 1]);
          if (!isWhitespaceChar(line[j - 1]) && !afterDigit && (j + 1 >= line.length || line[j + 1] !== '$')) {
            close = j;
          }
          break;
        }
        j++;
      }
      if (close > i + 1) {
        const tex = line.slice(i + 1, close);
        if (plausibleMathTex(tex)) {
          spans.push({ start: i, end: close + 1, tex });
          i = close + 1;
          continue;
        }
      }
    }
    i++;
  }
  return spans;
}

export function displayMathLine(trimmed: string): string | undefined {
  const pairs: [string, string][] = [['$$', '$$'], ['\\[', '\\]']];
  for (let p = 0; p < pairs.length; p++) {
    const open = pairs[p][0];
    const close = pairs[p][1];
    if (trimmed.length > open.length + close.length && trimmed.startsWith(open) && trimmed.endsWith(close)) {
      const inner = trimmed.slice(open.length, trimmed.length - close.length);
      if (!inner.includes(close) && inner.trim().length > 0) {
        return inner.trim();
      }
    }
  }
  const spans = inlineMathSpans(trimmed);
  if (spans.length === 1 && spans[0].start === 0 && spans[0].end === trimmed.length) {
    return spans[0].tex;
  }
  return undefined;
}

function escapeMathLabel(tex: string): string {
  return tex.replace(/\[/g, '(').replace(/\]/g, ')').replace(/\n/g, ' ');
}

function replaceLoneSurrogates(value: string): string {
  let out = '';
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code >= 0xd800 && code <= 0xdbff) {
      if (i + 1 < value.length) {
        const next = value.charCodeAt(i + 1);
        if (next >= 0xdc00 && next <= 0xdfff) {
          out += value[i] + value[i + 1];
          i++;
          continue;
        }
      }
      out += '\uFFFD';
    } else if (code >= 0xdc00 && code <= 0xdfff) {
      out += '\uFFFD';
    } else {
      out += value[i];
    }
  }
  return out;
}

export function mathUriForTex(tex: string): string {
  const encoded = encodeURIComponent(replaceLoneSurrogates(tex))
    .replace(/\(/g, '%28')
    .replace(/\)/g, '%29');
  return MATH_SCHEME + ':' + encoded;
}

export function texFromMathUri(uri: string): string | undefined {
  const prefix = MATH_SCHEME + ':';
  if (!uri || !uri.startsWith(prefix)) return undefined;
  try {
    return decodeURIComponent(uri.slice(prefix.length));
  } catch (_) {
    return undefined;
  }
}

function rewriteInlineLine(line: string): string {
  const spans = inlineMathSpans(line);
  if (spans.length === 0) return line;
  let out = '';
  let at = 0;
  for (let i = 0; i < spans.length; i++) {
    const span = spans[i];
    out += line.slice(at, span.start);
    out += '![' + escapeMathLabel(span.tex) + '](' + mathUriForTex(span.tex) + ')';
    at = span.end;
  }
  return out + line.slice(at);
}

export function rewriteMathMarkdown(md: string): string {
  if (!md || (!md.includes('$') && !md.includes('\\(') && !md.includes('\\['))) {
    return md;
  }
  const normalized = md.replace(/\r\n?/g, '\n');
  const lines = normalized.split('\n');
  const out: string[] = [];
  let fence: FenceInfo | undefined = undefined;
  let blockEnd = '';
  let blockLines: string[] = [];

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const trimmed = line.trim();
    if (blockEnd) {
      if (trimmed === blockEnd) {
        out.push('```' + MATH_FENCE);
        for (let k = 0; k < blockLines.length; k++) out.push(blockLines[k]);
        out.push('```');
        blockEnd = '';
        blockLines = [];
      } else {
        blockLines.push(line);
      }
      continue;
    }
    if (fence) {
      if (closesFence(trimmed, fence)) fence = undefined;
      out.push(line);
      continue;
    }
    const opened = openingFence(trimmed);
    if (opened) {
      fence = opened;
      out.push(line);
      continue;
    }
    if (line.startsWith('    ') || line.startsWith('\t')) {
      out.push(line);
      continue;
    }
    if (trimmed === '$$' || trimmed === '\\[') {
      blockEnd = trimmed === '$$' ? '$$' : '\\]';
      blockLines = [];
      continue;
    }
    const single = displayMathLine(trimmed);
    if (single !== undefined) {
      out.push('```' + MATH_FENCE);
      out.push(single);
      out.push('```');
      continue;
    }
    out.push(rewriteInlineLine(line));
  }

  if (blockEnd) {
    out.push(blockEnd === '$$' ? '$$' : '\\[');
    for (let k = 0; k < blockLines.length; k++) out.push(blockLines[k]);
  }
  return out.join('\n');
}
