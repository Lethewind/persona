export const TABLE_MAX_ROWS: number = 200000;

export type TableSortDirection = 'asc' | 'desc';

export interface TableSheetModel {
  name: string;
  rows: string[][];
  columns: number;
  capped: boolean;
}

export function createTableSheet(name: string): TableSheetModel {
  return { name: name, rows: [], columns: 0, capped: false };
}

export function appendTableRows(sheet: TableSheetModel, more: string[][]): void {
  const room = Math.max(0, TABLE_MAX_ROWS - sheet.rows.length);
  if (more.length > room) {
    sheet.capped = true;
  }
  const limit = Math.min(more.length, room);
  for (let i = 0; i < limit; i++) {
    const row = more[i];
    sheet.rows.push(row);
    if (row.length > sheet.columns) {
      sheet.columns = row.length;
    }
  }
}

export function spreadsheetColumnName(index: number): string {
  if (!Number.isFinite(index) || index < 0) return '';
  let n = Math.floor(index) + 1;
  let name = '';
  while (n > 0) {
    const rem = (n - 1) % 26;
    name = String.fromCharCode(65 + rem) + name;
    n = Math.floor((n - 1) / 26);
  }
  return name;
}

export function detectTableDelimiter(name: string, firstLine: string): string {
  const clean = name.trim();
  const dot = clean.lastIndexOf('.');
  const ext = dot >= 0 ? clean.slice(dot + 1).toLowerCase() : '';
  if (ext === 'tsv' || ext === 'tab') return '\t';
  let semicolons = 0;
  let commas = 0;
  let tabs = 0;
  let inQuotes = false;
  for (let i = 0; i < firstLine.length; i++) {
    const ch = firstLine[i];
    if (ch === '"') {
      if (inQuotes && i + 1 < firstLine.length && firstLine[i + 1] === '"') {
        i++;
      } else {
        inQuotes = !inQuotes;
      }
      continue;
    }
    if (inQuotes) continue;
    if (ch === ';') semicolons++;
    else if (ch === ',') commas++;
    else if (ch === '\t') tabs++;
  }
  if (tabs > commas && tabs >= semicolons && tabs > 0) return '\t';
  return semicolons > commas ? ';' : ',';
}

/** RFC 4180 streaming CSV/TSV/semicolon-delimited parser. */
export class DelimitedTableParser {
  readonly delimiter: string;
  private field: string = '';
  private row: string[] = [];
  private inQuotes: boolean = false;
  private quotePending: boolean = false;
  private quoted: boolean = false;
  private started: boolean = false;
  private pendingCr: boolean = false;

  constructor(delimiter: string = ',') {
    this.delimiter = delimiter === ';' || delimiter === '\t' ? delimiter : ',';
  }

  feed(text: string, isFinal: boolean): string[][] {
    const out: string[][] = [];
    let input = text;
    if (!this.started && input.length > 0) {
      if (input.charCodeAt(0) === 0xfeff) {
        input = input.slice(1);
      }
      this.started = true;
    }

    for (let i = 0; i < input.length; i++) {
      const ch = input[i];
      if (this.pendingCr) {
        this.pendingCr = false;
        if (ch === '\n') continue;
      }
      if (this.inQuotes) {
        if (this.quotePending) {
          this.quotePending = false;
          if (ch === '"') {
            this.field += '"';
            continue;
          }
          this.inQuotes = false;
        } else if (ch === '"') {
          this.quotePending = true;
          continue;
        } else {
          this.field += ch;
          continue;
        }
      }

      if (ch === '"' && this.field.length === 0 && !this.quoted) {
        this.inQuotes = true;
        this.quoted = true;
      } else if (ch === this.delimiter) {
        this.endField();
      } else if (ch === '\n') {
        this.endField();
        this.endRow(out);
      } else if (ch === '\r') {
        this.endField();
        this.endRow(out);
        this.pendingCr = true;
      } else {
        this.field += ch;
      }
    }

    if (isFinal) {
      this.quotePending = false;
      this.inQuotes = false;
      this.pendingCr = false;
      if (this.field.length > 0 || this.row.length > 0 || this.quoted) {
        this.endField();
        this.endRow(out);
      }
    }
    return out;
  }

  private endField(): void {
    this.row.push(this.field);
    this.field = '';
    this.quoted = false;
  }

  private endRow(out: string[][]): void {
    if (!(this.row.length === 1 && this.row[0] === '')) {
      out.push(this.row);
    }
    this.row = [];
  }
}

function isWideCodePoint(cp: number): boolean {
  return (
    (cp >= 0x1100 && cp <= 0x115f) ||
    (cp >= 0x2e80 && cp <= 0xa4cf) ||
    (cp >= 0xac00 && cp <= 0xd7a3) ||
    (cp >= 0xf900 && cp <= 0xfaff) ||
    (cp >= 0xfe30 && cp <= 0xfe4f) ||
    (cp >= 0xff00 && cp <= 0xff60) ||
    (cp >= 0xffe0 && cp <= 0xffe6) ||
    (cp >= 0x1f300 && cp <= 0x1faff) ||
    (cp >= 0x20000 && cp <= 0x323af)
  );
}

export function measureDisplayCells(text: string): number {
  let count = 0;
  let chars = 0;
  for (const ch of text) {
    if (chars >= 80) break;
    chars++;
    const cp = ch.codePointAt(0) ?? 32;
    count += isWideCodePoint(cp) ? 2 : 1;
  }
  return count;
}

export function estimateColumnWidths(sheet: TableSheetModel, sampleRows: number = 300): number[] {
  const widths: number[] = [];
  for (let c = 0; c < sheet.columns; c++) {
    const headerText = sheet.rows.length > 0 && c < sheet.rows[0].length ? sheet.rows[0][c] : spreadsheetColumnName(c);
    let maxCells = Math.max(measureDisplayCells(headerText), 4);
    const limit = Math.min(sheet.rows.length, sampleRows + 1);
    for (let r = 1; r < limit; r++) {
      const row = sheet.rows[r];
      if (c < row.length) {
        const cellWidth = measureDisplayCells(row[c]);
        if (cellWidth > maxCells) maxCells = cellWidth;
      }
    }
    const widthVp = Math.min(280, Math.max(76, maxCells * 9 + 28));
    widths.push(widthVp);
  }
  return widths;
}

function parseNumericValue(value: string): number | undefined {
  const trimmed = value.trim();
  if (!trimmed) return undefined;
  const withoutPercent = trimmed.endsWith('%') ? trimmed.slice(0, -1).trim() : trimmed;
  if (!withoutPercent) return undefined;
  const hasComma = withoutPercent.includes(',');
  if (hasComma && !/^[+-]?\d{1,3}(?:,\d{3})+(?:\.\d*)?$/.test(withoutPercent)) {
    return undefined;
  }
  const cleaned = hasComma ? withoutPercent.replace(/,/g, '') : withoutPercent;
  if (!/^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/.test(cleaned)) return undefined;
  const num = Number(cleaned);
  return Number.isFinite(num) ? num : undefined;
}

export function isNumericCell(value: string): boolean {
  return parseNumericValue(value) !== undefined;
}

export function filterTableRows(rows: string[][], query: string): number[] {
  if (rows.length <= 1) return [];
  const needle = query.trim().toLowerCase();
  const indices: number[] = [];
  for (let r = 1; r < rows.length; r++) {
    if (!needle) {
      indices.push(r);
      continue;
    }
    const row = rows[r];
    let matched = false;
    for (let c = 0; c < row.length; c++) {
      if (row[c].toLowerCase().includes(needle)) {
        matched = true;
        break;
      }
    }
    if (matched) indices.push(r);
  }
  return indices;
}

export function sortTableRowIndices(
  rows: string[][],
  indices: number[],
  column: number,
  direction: TableSortDirection
): number[] {
  const copy = indices.slice();
  if (column < 0) return copy;
  const factor = direction === 'desc' ? -1 : 1;
  copy.sort((ia: number, ib: number): number => {
    const aVal = ia < rows.length && column < rows[ia].length ? rows[ia][column] : '';
    const bVal = ib < rows.length && column < rows[ib].length ? rows[ib][column] : '';
    const aEmpty = aVal.trim().length === 0;
    const bEmpty = bVal.trim().length === 0;
    if (aEmpty && bEmpty) return ia - ib;
    if (aEmpty) return 1;
    if (bEmpty) return -1;

    const aNum = parseNumericValue(aVal);
    const bNum = parseNumericValue(bVal);
    if (aNum !== undefined && bNum !== undefined) {
      if (aNum !== bNum) return (aNum - bNum) * factor;
      return ia - ib;
    }
    if (aNum !== undefined) return -1;
    if (bNum !== undefined) return 1;

    const cmp = aVal.localeCompare(bVal);
    if (cmp !== 0) return cmp * factor;
    return ia - ib;
  });
  return copy;
}
