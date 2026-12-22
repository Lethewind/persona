import { isNumericCell, sortTableRowIndices } from './TableFile.ts';
import { resolveBindableColor, resolveBindableString, resolveBindableTone } from './ViewExpr.ts';
import type { ExprEvalOptions, ViewVisibility } from './ViewExpr.ts';

interface TableColumn {
  readonly title: string;
  readonly align?: 'start' | 'end';
}

interface TableCellBadge {
  readonly text: Object;
  readonly tone?: Object;
  readonly color?: Object;
}

export interface TableCellStyle {
  readonly row: number;
  readonly col: number;
  readonly tone?: Object;
  readonly badge?: TableCellBadge;
}

export interface TableComponent extends ViewVisibility {
  readonly type: 'table';
  readonly columns: TableColumn[];
  readonly rows: string[][];
  readonly caption?: string;
  readonly sortable?: boolean;
  readonly cell_styles?: TableCellStyle[];
}

export interface ViewTableBadge {
  readonly text: string;
  readonly tone: string;
  readonly color: string;
}

export interface ViewTableCellStyle {
  readonly tone: string;
  readonly badge?: ViewTableBadge;
}

export interface ViewTablePresentation {
  readonly table: TableComponent;
  readonly stylesByRow: Map<number, Map<number, ViewTableCellStyle>>;
  readonly columnIdentity: string;
}

export type ViewTableSortDirection = 'none' | 'asc' | 'desc';

export interface ViewTableSort {
  readonly column: number;
  readonly direction: ViewTableSortDirection;
  readonly columnIdentity: string;
}

export const UNSORTED_VIEW_TABLE: ViewTableSort = { column: -1, direction: 'none', columnIdentity: '' };

const MAX_COLUMNS: number = 8;
const MAX_ROWS: number = 100;
const MAX_CELL_STYLES: number = 200;

function record(value: Object | undefined): Record<string, Object> {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function array(value: Object | undefined): Object[] {
  return Array.isArray(value) ? value as Object[] : [];
}

function text(value: Object | undefined): string {
  return typeof value === 'string' ? value as string : '';
}

function boundedIndex(value: Object | undefined, length: number): number {
  if (typeof value !== 'number' || !Number.isInteger(value as number)) return -1;
  const index = value as number;
  return index >= 0 && index < length ? index : -1;
}

function decodeViewTable(source: Record<string, Object>): TableComponent {
  const columns: TableColumn[] = array(source['columns']).slice(0, MAX_COLUMNS).map((raw: Object): TableColumn => {
    const column = record(raw);
    return { title: text(column['title']), align: column['align'] === 'end' ? 'end' : 'start' };
  });
  const rows: string[][] = array(source['rows']).slice(0, MAX_ROWS).map((raw: Object): string[] => {
    return array(raw).slice(0, columns.length).map((cell: Object): string => text(cell));
  });
  const styles: TableCellStyle[] = [];
  for (const raw of array(source['cell_styles']).slice(0, MAX_CELL_STYLES)) {
    const style = record(raw);
    const row = boundedIndex(style['row'], rows.length);
    if (row < 0) continue;
    const col = boundedIndex(style['col'], rows[row].length);
    if (col < 0) continue;
    const badge = record(style['badge']);
    styles.push({ row: row, col: col, tone: style['tone'],
      badge: { text: badge['text'], tone: badge['tone'], color: badge['color'] } });
  }
  return { type: 'table', columns: columns, rows: rows, caption: text(source['caption']),
    sortable: source['sortable'] === true, cell_styles: styles };
}

export function resolveViewTable(
  source: Record<string, Object>, model: Record<string, Object>, options?: ExprEvalOptions
): ViewTablePresentation {
  const table = decodeViewTable(source);
  const stylesByRow = new Map<number, Map<number, ViewTableCellStyle>>();
  for (const style of table.cell_styles || []) {
    let styles = stylesByRow.get(style.row);
    if (!styles) {
      styles = new Map<number, ViewTableCellStyle>();
      stylesByRow.set(style.row, styles);
    }
    if (styles.has(style.col)) continue;
    const tone = resolveBindableTone(style.tone, model, '', options);
    const badge = style.badge;
    const label = resolveBindableString(badge?.text, model, '', options);
    styles.set(style.col, { tone: tone, badge: label ? { text: label,
      tone: resolveBindableTone(badge?.tone, model, '', options),
      color: resolveBindableColor(badge?.color, model, '', options) } : undefined });
  }
  return { table: table, stylesByRow: stylesByRow, columnIdentity: JSON.stringify(table.columns) };
}

export function activeViewTableSort(table: ViewTablePresentation, sort: ViewTableSort): ViewTableSort {
  if (!table.table.sortable || sort.columnIdentity !== table.columnIdentity || sort.column < 0 ||
    sort.column >= table.table.columns.length) return UNSORTED_VIEW_TABLE;
  return sort;
}

export function cycleViewTableSort(table: ViewTablePresentation, sort: ViewTableSort, column: number): ViewTableSort {
  if (!table.table.sortable || column < 0 || column >= table.table.columns.length) return UNSORTED_VIEW_TABLE;
  const active = activeViewTableSort(table, sort);
  if (active.column !== column) return { column: column, direction: 'asc', columnIdentity: table.columnIdentity };
  if (active.direction === 'asc') return { column: column, direction: 'desc', columnIdentity: table.columnIdentity };
  return UNSORTED_VIEW_TABLE;
}

/** Keeps the original row indices so the renderer can use the same key for data and cell styles. */
export function viewTableRowOrder(table: ViewTablePresentation, sort: ViewTableSort): number[] {
  const rows = table.table.rows;
  const active = activeViewTableSort(table, sort);
  const original = rows.map((_row: string[], index: number): number => index);
  if (active.direction === 'none') return original;

  const numeric: number[] = [];
  const textual: number[] = [];
  const blank: number[] = [];
  for (const index of original) {
    const value = rows[index][active.column] || '';
    if (!value.trim()) blank.push(index);
    else if (isNumericCell(value)) numeric.push(index);
    else textual.push(index);
  }
  // Sort numbers and text separately to keep comparisons transitive on mixed columns.
  const numbers = sortTableRowIndices(rows, numeric, active.column, active.direction);
  const words = sortTableRowIndices(rows, textual, active.column, active.direction);
  return active.direction === 'asc' ? numbers.concat(words, blank) : words.concat(numbers, blank);
}
