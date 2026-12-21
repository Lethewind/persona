/**
 * Deterministic, pure TypeScript/ArkTS UI v14 `$expr` evaluator, bounded `View.model` store,
 * `Bindable*` resolvers, and `Action.set` / `Action.reply` value evaluators.
 *
 * Strictly mirrors `sdk/go/wire/expr.go` & `schema/extension/view.schema.json` (ADR-5 / ADR-7):
 * - Exact 28 allowlisted pure operators
 * - Zero loops, zero recursion calls, zero eval/reflection
 * - Prototype-chain keys (`__proto__`, `constructor`, `prototype`) rejected everywhere
 * - Hard bounds: DataModel 32 KB / 128 keys / depth 4 / array 256 / string 2000;
 *   `$expr` AST depth <= 8, AST nodes <= 200, call args <= 16, single-level `map`, `< 1 ms` budget
 * - Zero ArkUI imports so HarmonyOS host tests can import directly.
 */

export const DATA_MODEL_BYTES_MOST: number = 32 * 1024;
export const DATA_MODEL_KEYS_MOST: number = 128;
export const DATA_MODEL_DEPTH_MOST: number = 4;
export const DATA_MODEL_ARRAY_MOST: number = 256;
export const DATA_MODEL_STRING_MOST: number = 2000;

export const EXPR_DEPTH_MOST: number = 8;
export const EXPR_NODES_MOST: number = 200;
export const EXPR_ARGS_MOST: number = 16;
export const SET_ACTION_KEYS_MOST: number = 16;
export const EXPR_TIME_BUDGET_MS: number = 1;

export type ExprOp =
  | 'add' | 'sub' | 'mul' | 'div' | 'mod' | 'round' | 'clamp' | 'min' | 'max'
  | 'eq' | 'ne' | 'lt' | 'lte' | 'gt' | 'gte' | 'and' | 'or' | 'not' | 'if'
  | 'fmt' | 'concat' | 'fixed' | 'percent'
  | 'get' | 'len' | 'map' | 'index' | 'lookup';

export const EXPR_ALLOWLIST_OPS: readonly ExprOp[] = [
  'add', 'sub', 'mul', 'div', 'mod', 'round', 'clamp', 'min', 'max',
  'eq', 'ne', 'lt', 'lte', 'gt', 'gte', 'and', 'or', 'not', 'if',
  'fmt', 'concat', 'fixed', 'percent',
  'get', 'len', 'map', 'index', 'lookup'
];

const ALLOWLIST_SET: Set<string> = new Set<string>(EXPR_ALLOWLIST_OPS);
const FORBIDDEN_PROTO_KEYS: Set<string> = new Set<string>(['__proto__', 'constructor', 'prototype']);
const VALID_TONES: Set<string> = new Set<string>(['neutral', 'accent', 'positive', 'caution', 'danger']);
const VALID_COLORS: Set<string> = new Set<string>(['blue', 'green', 'amber', 'red', 'purple', 'teal', 'gray', 'pink', 'orange', 'indigo', 'cyan']);

export type ExprScalar = string | number | boolean | null;
export type ExprValue = ExprScalar | Object | undefined;

export interface ExprCall {
  $expr: Object[];
}

export type BindableBoolean = boolean | ExprCall;

export interface ViewVisibility {
  visible?: BindableBoolean;
}

export interface ExprEvalOptions {
  readonly budgetMs?: number;
  readonly nowMs?: () => number;
}

export interface ExprCheckResult {
  readonly ok: boolean;
  readonly error: string;
}

export interface ExprEvalResult {
  readonly ok: boolean;
  readonly value: ExprValue;
  readonly error: string;
  readonly timedOut: boolean;
}

interface CounterBox {
  count: number;
}

interface EvalContext {
  readonly model: Record<string, Object>;
  readonly deadlineMs: number;
  readonly nowMs: () => number;
  budget: number;
  timedOut: boolean;
}

function defaultNowMs(): number {
  return Date.now();
}

function utf8ByteLength(text: string): number {
  let bytes = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code < 0x80) {
      bytes += 1;
    } else if (code < 0x800) {
      bytes += 2;
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < text.length) {
      const low = text.charCodeAt(i + 1);
      if (low >= 0xdc00 && low <= 0xdfff) {
        bytes += 4;
        i++;
      } else {
        bytes += 3;
      }
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

function runeLength(text: string): number {
  return Array.from(text).length;
}

function isPlainRecord(value: Object | null | undefined): boolean {
  return value !== null && value !== undefined && typeof value === 'object' && !Array.isArray(value);
}

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (!isPlainRecord(value)) return undefined;
  return value as Record<string, Object>;
}

function hasOwn(record: Record<string, Object>, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(record, key);
}

export function isForbiddenProtoKey(key: string): boolean {
  if (FORBIDDEN_PROTO_KEYS.has(key)) return true;
  if (key.includes('.')) {
    const segments = key.split('.');
    for (let i = 0; i < segments.length; i++) {
      if (FORBIDDEN_PROTO_KEYS.has(segments[i])) return true;
    }
  }
  return false;
}

export function isAllowlistedExprOp(op: string): boolean {
  return ALLOWLIST_SET.has(op);
}

export function isExprWrapper(value: Object | null | undefined): boolean {
  const rec = asRecord(value);
  if (!rec) return false;
  const keys = Object.keys(rec);
  return keys.length === 1 && keys[0] === '$expr' && Array.isArray(rec['$expr']);
}

function checkDataModelObject(obj: Record<string, Object>, depth: number, totalKeys: CounterBox): ExprCheckResult {
  if (depth > DATA_MODEL_DEPTH_MOST) {
    return { ok: false, error: 'model: nesting depth exceeds ' + String(DATA_MODEL_DEPTH_MOST) };
  }
  const keys = Object.keys(obj);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    if (!key || runeLength(key) > 128) {
      return { ok: false, error: 'model: key must be 1..128 characters' };
    }
    if (isForbiddenProtoKey(key)) {
      return { ok: false, error: 'model: forbidden prototype-chain key ' + key };
    }
    totalKeys.count++;
    if (totalKeys.count > DATA_MODEL_KEYS_MOST) {
      return { ok: false, error: 'model: total keys exceed ' + String(DATA_MODEL_KEYS_MOST) };
    }
    const res = checkDataModelValue(obj[key], depth, totalKeys);
    if (!res.ok) return res;
  }
  return { ok: true, error: '' };
}

function checkDataModelValue(value: Object | null | undefined, parentDepth: number, totalKeys: CounterBox): ExprCheckResult {
  if (value === null || value === undefined || typeof value === 'boolean') {
    return { ok: true, error: '' };
  }
  if (typeof value === 'string') {
    if (runeLength(value as string) > DATA_MODEL_STRING_MOST) {
      return { ok: false, error: 'model: leaf string exceeds ' + String(DATA_MODEL_STRING_MOST) + ' characters' };
    }
    return { ok: true, error: '' };
  }
  if (typeof value === 'number') {
    if (!Number.isFinite(value as number)) {
      return { ok: false, error: 'model: non-finite number' };
    }
    return { ok: true, error: '' };
  }
  if (Array.isArray(value)) {
    if (parentDepth + 1 > DATA_MODEL_DEPTH_MOST) {
      return { ok: false, error: 'model: array nesting depth exceeds ' + String(DATA_MODEL_DEPTH_MOST) };
    }
    const arr = value as Object[];
    if (arr.length > DATA_MODEL_ARRAY_MOST) {
      return { ok: false, error: 'model: array length exceeds ' + String(DATA_MODEL_ARRAY_MOST) };
    }
    for (let i = 0; i < arr.length; i++) {
      const res = checkDataModelValue(arr[i], parentDepth + 1, totalKeys);
      if (!res.ok) return res;
    }
    return { ok: true, error: '' };
  }
  const rec = asRecord(value);
  if (rec) {
    return checkDataModelObject(rec, parentDepth + 1, totalKeys);
  }
  return { ok: false, error: 'model: unsupported value type' };
}

export function validateDataModel(model: Object | null | undefined): ExprCheckResult {
  if (model === null || model === undefined) return { ok: true, error: '' };
  const rec = asRecord(model);
  if (!rec) return { ok: false, error: 'model: must be an object' };
  let serialized = '';
  try {
    serialized = JSON.stringify(rec);
  } catch (_) {
    return { ok: false, error: 'model: cannot serialize' };
  }
  if (utf8ByteLength(serialized) > DATA_MODEL_BYTES_MOST) {
    return { ok: false, error: 'model: serialized size exceeds ' + String(DATA_MODEL_BYTES_MOST) + ' bytes' };
  }
  const totalKeys: CounterBox = { count: 0 };
  return checkDataModelObject(rec, 1, totalKeys);
}

function checkExprValue(
  value: Object | null | undefined,
  depth: number,
  nodes: CounterBox,
  inMap: boolean,
  allowLookupObj: boolean
): ExprCheckResult {
  if (depth > EXPR_DEPTH_MOST) {
    return { ok: false, error: 'expr: AST depth exceeds ' + String(EXPR_DEPTH_MOST) };
  }
  nodes.count++;
  if (nodes.count > EXPR_NODES_MOST) {
    return { ok: false, error: 'expr: AST node count exceeds ' + String(EXPR_NODES_MOST) };
  }
  if (value === null || value === undefined || typeof value === 'boolean') {
    return { ok: true, error: '' };
  }
  if (typeof value === 'string') {
    if (runeLength(value as string) > DATA_MODEL_STRING_MOST) {
      return { ok: false, error: 'expr: string literal exceeds ' + String(DATA_MODEL_STRING_MOST) + ' characters' };
    }
    return { ok: true, error: '' };
  }
  if (typeof value === 'number') {
    if (!Number.isFinite(value as number)) {
      return { ok: false, error: 'expr: non-finite number' };
    }
    return { ok: true, error: '' };
  }
  if (Array.isArray(value)) {
    return checkExprArray(value as Object[], depth + 1, nodes, inMap);
  }
  const rec = asRecord(value);
  if (rec) {
    const keys = Object.keys(rec);
    if (keys.length === 1 && keys[0] === '$expr' && Array.isArray(rec['$expr'])) {
      return checkExprArray(rec['$expr'] as Object[], depth + 1, nodes, inMap);
    }
    if (allowLookupObj) {
      if (keys.length > DATA_MODEL_KEYS_MOST) {
        return { ok: false, error: 'expr: lookup table exceeds ' + String(DATA_MODEL_KEYS_MOST) + ' entries' };
      }
      for (let i = 0; i < keys.length; i++) {
        const key = keys[i];
        if (isForbiddenProtoKey(key)) {
          return { ok: false, error: 'expr: forbidden prototype-chain key ' + key };
        }
        const res = checkExprValue(rec[key], depth + 1, nodes, inMap, false);
        if (!res.ok) return res;
      }
      return { ok: true, error: '' };
    }
    return { ok: false, error: 'expr: unexpected object in expression AST' };
  }
  return { ok: false, error: 'expr: unsupported AST value' };
}

function checkExprArray(arr: Object[], depth: number, nodes: CounterBox, inMap: boolean): ExprCheckResult {
  if (depth > EXPR_DEPTH_MOST) {
    return { ok: false, error: 'expr: AST depth exceeds ' + String(EXPR_DEPTH_MOST) };
  }
  if (arr.length < 1 || arr.length > EXPR_ARGS_MOST) {
    return { ok: false, error: 'expr: call array length must be 1..' + String(EXPR_ARGS_MOST) };
  }
  nodes.count++;
  if (nodes.count > EXPR_NODES_MOST) {
    return { ok: false, error: 'expr: AST node count exceeds ' + String(EXPR_NODES_MOST) };
  }
  const opVal = arr[0];
  if (typeof opVal !== 'string' || !isAllowlistedExprOp(opVal as string)) {
    return { ok: false, error: 'expr: operator is not in allowlist' };
  }
  const op = opVal as string;
  let nextInMap = inMap;
  if (op === 'map') {
    if (inMap) {
      return { ok: false, error: 'expr: nested map is not allowed' };
    }
    nextInMap = true;
  }
  if (op === 'get') {
    if (arr.length < 2) {
      return { ok: false, error: 'expr: get requires at least one path segment' };
    }
    for (let i = 1; i < arr.length; i++) {
      const seg = arr[i];
      if (typeof seg === 'string' && isForbiddenProtoKey(seg as string)) {
        return { ok: false, error: 'expr: forbidden prototype-chain key in get' };
      }
    }
  }
  for (let i = 1; i < arr.length; i++) {
    const argIndex = i - 1;
    const allowLookup = op === 'lookup' && argIndex === 1;
    if (op === 'lookup' && argIndex === 0) {
      const arg = arr[i];
      if (typeof arg === 'string' && isForbiddenProtoKey(arg as string)) {
        return { ok: false, error: 'expr: forbidden prototype-chain key in lookup' };
      }
    }
    const res = checkExprValue(arr[i], depth, nodes, nextInMap, allowLookup);
    if (!res.ok) return res;
  }
  return { ok: true, error: '' };
}

export function validateExprNode(node: Object | null | undefined): ExprCheckResult {
  const nodes: CounterBox = { count: 0 };
  return checkExprValue(node, 0, nodes, false, false);
}

function truthy(value: ExprValue): boolean {
  if (value === null || value === undefined) return false;
  if (typeof value === 'boolean') return value;
  if (typeof value === 'number') return value !== 0 && !Number.isNaN(value);
  if (typeof value === 'string') return value.length > 0;
  if (Array.isArray(value)) return (value as Object[]).length > 0;
  if (typeof value === 'object') return Object.keys(value as Record<string, Object>).length > 0;
  return false;
}

function toFiniteNumber(value: ExprValue): number | undefined {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  return undefined;
}

function finiteOrNull(value: number): number | null {
  return Number.isFinite(value) ? value : null;
}

interface FmtPlaceholderMatch {
  readonly index: number;
  readonly end: number;
}

function exprEqual(left: ExprValue, right: ExprValue, depth: number = 0): boolean {
  if (depth > DATA_MODEL_DEPTH_MOST + 4) return false;
  if (left === null || left === undefined) return right === null || right === undefined;
  if (right === null || right === undefined) return false;
  const nl = toFiniteNumber(left);
  const nr = toFiniteNumber(right);
  if (nl !== undefined || nr !== undefined) return nl !== undefined && nr !== undefined && nl === nr;
  if (typeof left === 'string' || typeof left === 'boolean') return left === right;
  if (Array.isArray(left)) {
    if (!Array.isArray(right)) return false;
    const a = left as Object[];
    const b = right as Object[];
    if (a.length !== b.length) return false;
    for (let i = 0; i < a.length; i++) {
      if (!exprEqual(a[i], b[i], depth + 1)) return false;
    }
    return true;
  }
  const recL = asRecord(left as Object | null | undefined);
  if (recL) {
    const recR = asRecord(right as Object | null | undefined);
    if (!recR) return false;
    const keysL = Object.keys(recL);
    const keysR = Object.keys(recR);
    if (keysL.length !== keysR.length) return false;
    for (let i = 0; i < keysL.length; i++) {
      const k = keysL[i];
      if (!hasOwn(recR, k) || !exprEqual(recL[k], recR[k], depth + 1)) return false;
    }
    return true;
  }
  return left === right;
}

function matchFmtPlaceholder(tpl: string, start: number, argCount: number): FmtPlaceholderMatch | undefined {
  let j = start + 1;
  if (j >= tpl.length) return undefined;
  const firstCode = tpl.charCodeAt(j);
  if (firstCode < 0x30 || firstCode > 0x39) return undefined;
  if (firstCode === 0x30 && j + 1 < tpl.length) {
    const nextCode = tpl.charCodeAt(j + 1);
    if (nextCode >= 0x30 && nextCode <= 0x39) return undefined;
  }
  let n = 0;
  while (j < tpl.length) {
    const code = tpl.charCodeAt(j);
    if (code < 0x30 || code > 0x39) break;
    n = n * 10 + (code - 0x30);
    if (n >= argCount) return undefined;
    j++;
  }
  if (j >= tpl.length || tpl.charCodeAt(j) !== 0x7d) return undefined;
  return { index: n, end: j + 1 };
}

function evalFmt(tpl: string, rawArgs: ExprValue[], maxBytes: number): ExprEvalResult {
  if (rawArgs.length === 0) {
    if (utf8ByteLength(tpl) > maxBytes) {
      return { ok: false, value: null, error: 'expr: formatted string exceeds ' + String(maxBytes) + ' bytes', timedOut: false };
    }
    return { ok: true, value: tpl, error: '', timedOut: false };
  }
  const args: string[] = [];
  const argBytes: number[] = [];
  for (let i = 0; i < rawArgs.length; i++) {
    const s = exprString(rawArgs[i]);
    args.push(s);
    argBytes.push(utf8ByteLength(s));
  }
  let out = '';
  let outBytes = 0;
  let i = 0;
  while (i < tpl.length) {
    if (tpl.charCodeAt(i) === 0x7b) {
      const matched = matchFmtPlaceholder(tpl, i, args.length);
      if (matched !== undefined) {
        const sb = argBytes[matched.index];
        if (sb > maxBytes - outBytes) {
          return { ok: false, value: null, error: 'expr: formatted string exceeds ' + String(maxBytes) + ' bytes', timedOut: false };
        }
        out += args[matched.index];
        outBytes += sb;
        i = matched.end;
        continue;
      }
    }
    const code = tpl.charCodeAt(i);
    let charLen = 1;
    let charBytes = 1;
    if (code < 0x80) {
      charBytes = 1;
    } else if (code < 0x800) {
      charBytes = 2;
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < tpl.length) {
      const low = tpl.charCodeAt(i + 1);
      if (low >= 0xdc00 && low <= 0xdfff) {
        charLen = 2;
        charBytes = 4;
      } else {
        charBytes = 3;
      }
    } else {
      charBytes = 3;
    }
    if (charBytes > maxBytes - outBytes) {
      return { ok: false, value: null, error: 'expr: formatted string exceeds ' + String(maxBytes) + ' bytes', timedOut: false };
    }
    out += charLen === 2 ? tpl.slice(i, i + 2) : tpl.charAt(i);
    outBytes += charBytes;
    i += charLen;
  }
  return { ok: true, value: out, error: '', timedOut: false };
}

function exprString(value: ExprValue): string {
  if (value === null || value === undefined) return '';
  if (typeof value === 'string') return value;
  if (typeof value === 'boolean') return value ? 'true' : 'false';
  if (typeof value === 'number') {
    if (!Number.isFinite(value)) return '';
    return Object.is(value, -0) ? '0' : String(value);
  }
  return String(value);
}

function formatFixedNumber(value: number, digits: number): string {
  const clampedDigits = Math.max(0, Math.min(10, Math.trunc(digits)));
  const fixed = value.toFixed(clampedDigits);
  if (fixed === '-0' || /^-0\.0+$/.test(fixed)) {
    return fixed.slice(1);
  }
  return fixed;
}

function evalAST(node: Object | null | undefined, ctx: EvalContext, item: ExprValue, depth: number): ExprEvalResult {
  if (depth > EXPR_DEPTH_MOST + 2) {
    return { ok: false, value: null, error: 'expr: evaluation depth exceeded', timedOut: false };
  }
  ctx.budget--;
  if (ctx.budget < 0) {
    return { ok: false, value: null, error: 'expr: evaluation budget exceeded', timedOut: false };
  }
  if (ctx.nowMs() > ctx.deadlineMs) {
    ctx.timedOut = true;
    return { ok: false, value: null, error: 'expr: evaluation time budget exceeded', timedOut: true };
  }
  if (node === null || node === undefined) {
    return { ok: true, value: null, error: '', timedOut: false };
  }
  if (typeof node === 'boolean' || typeof node === 'string') {
    return { ok: true, value: node, error: '', timedOut: false };
  }
  if (typeof node === 'number') {
    return { ok: true, value: finiteOrNull(node as number), error: '', timedOut: false };
  }
  if (Array.isArray(node)) {
    return evalCall(node as Object[], ctx, item, depth + 1);
  }
  const rec = asRecord(node);
  if (rec) {
    const keys = Object.keys(rec);
    if (keys.length === 1 && keys[0] === '$expr' && Array.isArray(rec['$expr'])) {
      return evalCall(rec['$expr'] as Object[], ctx, item, depth + 1);
    }
    return { ok: true, value: rec, error: '', timedOut: false };
  }
  return { ok: true, value: null, error: '', timedOut: false };
}

function evalCall(arr: Object[], ctx: EvalContext, item: ExprValue, depth: number): ExprEvalResult {
  if (arr.length === 0) {
    return { ok: false, value: null, error: 'expr: empty call', timedOut: false };
  }
  const op = typeof arr[0] === 'string' ? arr[0] as string : '';
  const args = arr.slice(1);

  const evalArg = (index: number): ExprEvalResult => {
    if (index >= args.length) return { ok: true, value: null, error: '', timedOut: false };
    return evalAST(args[index], ctx, item, depth);
  };

  if (op === 'if') {
    if (args.length < 2) return { ok: true, value: null, error: '', timedOut: false };
    const cond = evalArg(0);
    if (!cond.ok) return cond;
    if (truthy(cond.value)) return evalArg(1);
    if (args.length >= 3) return evalArg(2);
    return { ok: true, value: null, error: '', timedOut: false };
  }

  if (op === 'and') {
    for (let i = 0; i < args.length; i++) {
      const res = evalArg(i);
      if (!res.ok) return res;
      if (!truthy(res.value)) return { ok: true, value: false, error: '', timedOut: false };
    }
    return { ok: true, value: true, error: '', timedOut: false };
  }

  if (op === 'or') {
    for (let i = 0; i < args.length; i++) {
      const res = evalArg(i);
      if (!res.ok) return res;
      if (truthy(res.value)) return { ok: true, value: true, error: '', timedOut: false };
    }
    return { ok: true, value: false, error: '', timedOut: false };
  }

  if (op === 'not') {
    const res = evalArg(0);
    if (!res.ok) return res;
    return { ok: true, value: !truthy(res.value), error: '', timedOut: false };
  }

  if (op === 'map') {
    if (args.length < 2) return { ok: true, value: [], error: '', timedOut: false };
    const listRes = evalArg(0);
    if (!listRes.ok) return listRes;
    if (!Array.isArray(listRes.value)) return { ok: true, value: [], error: '', timedOut: false };
    const list = listRes.value as Object[];
    if (list.length > DATA_MODEL_ARRAY_MOST) {
      return { ok: false, value: null, error: 'expr: map input length exceeds ' + String(DATA_MODEL_ARRAY_MOST), timedOut: false };
    }
    const out: ExprValue[] = [];
    for (let i = 0; i < list.length; i++) {
      const mapped = evalAST(args[1], ctx, list[i], depth);
      if (!mapped.ok) return mapped;
      out.push(mapped.value);
    }
    return { ok: true, value: out as Object, error: '', timedOut: false };
  }

  const vals: ExprValue[] = [];
  for (let i = 0; i < args.length; i++) {
    const res = evalArg(i);
    if (!res.ok) return res;
    vals.push(res.value);
  }

  if (op === 'add') {
    let sum = 0;
    for (let i = 0; i < vals.length; i++) {
      const n = toFiniteNumber(vals[i]);
      if (n === undefined) return { ok: true, value: null, error: '', timedOut: false };
      sum += n;
    }
    return { ok: true, value: finiteOrNull(sum), error: '', timedOut: false };
  }

  if (op === 'sub') {
    if (vals.length === 0) return { ok: true, value: null, error: '', timedOut: false };
    const first = toFiniteNumber(vals[0]);
    if (first === undefined) return { ok: true, value: null, error: '', timedOut: false };
    if (vals.length === 1) return { ok: true, value: finiteOrNull(-first), error: '', timedOut: false };
    let acc = first;
    for (let i = 1; i < vals.length; i++) {
      const b = toFiniteNumber(vals[i]);
      if (b === undefined) return { ok: true, value: null, error: '', timedOut: false };
      acc -= b;
    }
    return { ok: true, value: finiteOrNull(acc), error: '', timedOut: false };
  }

  if (op === 'mul') {
    let prod = 1;
    for (let i = 0; i < vals.length; i++) {
      const n = toFiniteNumber(vals[i]);
      if (n === undefined) return { ok: true, value: null, error: '', timedOut: false };
      prod *= n;
    }
    return { ok: true, value: finiteOrNull(prod), error: '', timedOut: false };
  }

  if (op === 'div') {
    if (vals.length < 2) return { ok: true, value: null, error: '', timedOut: false };
    const a = toFiniteNumber(vals[0]);
    const b = toFiniteNumber(vals[1]);
    if (a === undefined || b === undefined || b === 0) return { ok: true, value: null, error: '', timedOut: false };
    return { ok: true, value: finiteOrNull(a / b), error: '', timedOut: false };
  }

  if (op === 'mod') {
    if (vals.length < 2) return { ok: true, value: null, error: '', timedOut: false };
    const a = toFiniteNumber(vals[0]);
    const b = toFiniteNumber(vals[1]);
    if (a === undefined || b === undefined || b === 0) return { ok: true, value: null, error: '', timedOut: false };
    return { ok: true, value: finiteOrNull(a % b), error: '', timedOut: false };
  }

  if (op === 'round') {
    if (vals.length < 1) return { ok: true, value: null, error: '', timedOut: false };
    const a = toFiniteNumber(vals[0]);
    if (a === undefined) return { ok: true, value: null, error: '', timedOut: false };
    let digits = 0;
    if (vals.length >= 2) {
      const d = toFiniteNumber(vals[1]);
      if (d !== undefined) digits = Math.max(0, Math.min(10, Math.trunc(d)));
    }
    const pow = Math.pow(10, digits);
    return { ok: true, value: finiteOrNull(Math.round(a * pow) / pow), error: '', timedOut: false };
  }

  if (op === 'clamp') {
    if (vals.length < 3) return { ok: true, value: null, error: '', timedOut: false };
    const v = toFiniteNumber(vals[0]);
    const lo = toFiniteNumber(vals[1]);
    const hi = toFiniteNumber(vals[2]);
    if (v === undefined || lo === undefined || hi === undefined) {
      return { ok: true, value: null, error: '', timedOut: false };
    }
    return { ok: true, value: finiteOrNull(Math.max(lo, Math.min(hi, v))), error: '', timedOut: false };
  }

  if (op === 'min') {
    if (vals.length === 0) return { ok: true, value: null, error: '', timedOut: false };
    let best = toFiniteNumber(vals[0]);
    if (best === undefined) return { ok: true, value: null, error: '', timedOut: false };
    for (let i = 1; i < vals.length; i++) {
      const n = toFiniteNumber(vals[i]);
      if (n === undefined) return { ok: true, value: null, error: '', timedOut: false };
      if (n < best) best = n;
    }
    return { ok: true, value: finiteOrNull(best), error: '', timedOut: false };
  }

  if (op === 'max') {
    if (vals.length === 0) return { ok: true, value: null, error: '', timedOut: false };
    let best = toFiniteNumber(vals[0]);
    if (best === undefined) return { ok: true, value: null, error: '', timedOut: false };
    for (let i = 1; i < vals.length; i++) {
      const n = toFiniteNumber(vals[i]);
      if (n === undefined) return { ok: true, value: null, error: '', timedOut: false };
      if (n > best) best = n;
    }
    return { ok: true, value: finiteOrNull(best), error: '', timedOut: false };
  }

  if (op === 'eq') {
    if (vals.length < 2) return { ok: true, value: false, error: '', timedOut: false };
    return { ok: true, value: exprEqual(vals[0], vals[1]), error: '', timedOut: false };
  }

  if (op === 'ne') {
    if (vals.length < 2) return { ok: true, value: false, error: '', timedOut: false };
    return { ok: true, value: !exprEqual(vals[0], vals[1]), error: '', timedOut: false };
  }

  if (op === 'lt' || op === 'lte' || op === 'gt' || op === 'gte') {
    if (vals.length < 2) return { ok: true, value: false, error: '', timedOut: false };
    const a = toFiniteNumber(vals[0]);
    const b = toFiniteNumber(vals[1]);
    if (a === undefined || b === undefined) return { ok: true, value: false, error: '', timedOut: false };
    if (op === 'lt') return { ok: true, value: a < b, error: '', timedOut: false };
    if (op === 'lte') return { ok: true, value: a <= b, error: '', timedOut: false };
    if (op === 'gt') return { ok: true, value: a > b, error: '', timedOut: false };
    return { ok: true, value: a >= b, error: '', timedOut: false };
  }

  if (op === 'fmt') {
    if (vals.length === 0) return { ok: true, value: '', error: '', timedOut: false };
    return evalFmt(exprString(vals[0]), vals.slice(1), DATA_MODEL_BYTES_MOST);
  }

  if (op === 'concat') {
    let out = '';
    let outBytes = 0;
    for (let i = 0; i < vals.length; i++) {
      const s = exprString(vals[i]);
      const sb = utf8ByteLength(s);
      if (sb > DATA_MODEL_BYTES_MOST - outBytes) {
        return { ok: false, value: null, error: 'expr: concatenated string exceeds ' + String(DATA_MODEL_BYTES_MOST) + ' bytes', timedOut: false };
      }
      out += s;
      outBytes += sb;
    }
    return { ok: true, value: out, error: '', timedOut: false };
  }

  if (op === 'fixed') {
    if (vals.length < 1) return { ok: true, value: '', error: '', timedOut: false };
    const n = toFiniteNumber(vals[0]);
    if (n === undefined) return { ok: true, value: '', error: '', timedOut: false };
    let digits = 0;
    if (vals.length >= 2) {
      const d = toFiniteNumber(vals[1]);
      if (d !== undefined) digits = d;
    }
    return { ok: true, value: formatFixedNumber(n, digits), error: '', timedOut: false };
  }

  if (op === 'percent') {
    if (vals.length < 1) return { ok: true, value: '', error: '', timedOut: false };
    const n = toFiniteNumber(vals[0]);
    if (n === undefined) return { ok: true, value: '', error: '', timedOut: false };
    let digits = 0;
    if (vals.length >= 2) {
      const d = toFiniteNumber(vals[1]);
      if (d !== undefined) digits = d;
    }
    const scaled = n * 100;
    if (!Number.isFinite(scaled)) return { ok: true, value: '', error: '', timedOut: false };
    return { ok: true, value: formatFixedNumber(scaled, digits) + '%', error: '', timedOut: false };
  }

  if (op === 'get') {
    let cur: ExprValue = ctx.model;
    if (vals.length === 1 && vals[0] === '$item') {
      return { ok: true, value: item === undefined ? null : item, error: '', timedOut: false };
    }
    let start = 0;
    if (vals.length > 0 && vals[0] === '$item') {
      cur = item;
      start = 1;
    }
    for (let i = start; i < vals.length; i++) {
      const seg = vals[i];
      if (typeof seg === 'string') {
        if (isForbiddenProtoKey(seg)) return { ok: true, value: null, error: '', timedOut: false };
        const parts = seg.split('.');
        for (let p = 0; p < parts.length; p++) {
          const part = parts[p];
          if (isForbiddenProtoKey(part)) return { ok: true, value: null, error: '', timedOut: false };
          const rec = asRecord(cur as Object | null | undefined);
          if (!rec || !hasOwn(rec, part)) return { ok: true, value: null, error: '', timedOut: false };
          cur = rec[part];
        }
      } else if (typeof seg === 'number' && Number.isFinite(seg)) {
        const idx = Math.trunc(seg);
        if (!Array.isArray(cur) || idx < 0 || idx >= (cur as Object[]).length) {
          return { ok: true, value: null, error: '', timedOut: false };
        }
        cur = (cur as Object[])[idx];
      } else {
        return { ok: true, value: null, error: '', timedOut: false };
      }
    }
    return { ok: true, value: cur === undefined ? null : cur, error: '', timedOut: false };
  }

  if (op === 'len') {
    if (vals.length < 1) return { ok: true, value: 0, error: '', timedOut: false };
    const target = vals[0];
    if (typeof target === 'string') return { ok: true, value: runeLength(target), error: '', timedOut: false };
    if (Array.isArray(target)) return { ok: true, value: (target as Object[]).length, error: '', timedOut: false };
    const rec = asRecord(target as Object | null | undefined);
    if (rec) return { ok: true, value: Object.keys(rec).length, error: '', timedOut: false };
    return { ok: true, value: 0, error: '', timedOut: false };
  }

  if (op === 'index') {
    if (vals.length < 2) return { ok: true, value: null, error: '', timedOut: false };
    const idxNum = toFiniteNumber(vals[1]);
    if (idxNum === undefined || !Array.isArray(vals[0])) {
      return { ok: true, value: null, error: '', timedOut: false };
    }
    const idx = Math.trunc(idxNum);
    const list = vals[0] as Object[];
    if (idx < 0 || idx >= list.length) return { ok: true, value: null, error: '', timedOut: false };
    return { ok: true, value: list[idx], error: '', timedOut: false };
  }

  if (op === 'lookup') {
    if (vals.length < 2) return { ok: true, value: null, error: '', timedOut: false };
    const key = exprString(vals[0]);
    if (isForbiddenProtoKey(key)) return { ok: true, value: null, error: '', timedOut: false };
    const tbl = asRecord(vals[1] as Object | null | undefined);
    if (!tbl) return { ok: true, value: null, error: '', timedOut: false };
    if (hasOwn(tbl, key)) return { ok: true, value: tbl[key], error: '', timedOut: false };
    if (vals.length >= 3) return { ok: true, value: vals[2], error: '', timedOut: false };
    return { ok: true, value: null, error: '', timedOut: false };
  }

  return { ok: false, value: null, error: 'expr: unknown op ' + op, timedOut: false };
}

/**
 * Evaluates a UI v14 `$expr` node (`{"$expr": [...]}` or scalar) against `model`.
 * Enforces static AST validation (depth 8, nodes 200, single-level map, prototype-key rejection)
 * and runtime `< 1 ms` budget guard with safe fallback.
 */
export function evalExprNode(
  node: Object | null | undefined,
  model: Record<string, Object>,
  options?: ExprEvalOptions
): ExprEvalResult {
  const checked = validateExprNode(node);
  if (!checked.ok) {
    return { ok: false, value: null, error: checked.error, timedOut: false };
  }
  const nowFn = options?.nowMs || defaultNowMs;
  const budgetMs = options?.budgetMs !== undefined && Number.isFinite(options.budgetMs) && options.budgetMs >= 0
    ? options.budgetMs
    : EXPR_TIME_BUDGET_MS;
  const ctx: EvalContext = {
    model: model,
    deadlineMs: nowFn() + budgetMs,
    nowMs: nowFn,
    budget: EXPR_NODES_MOST * 4,
    timedOut: false
  };
  return evalAST(node, ctx, undefined, 0);
}

export function resolveBindableString(
  raw: Object | null | undefined,
  model: Record<string, Object>,
  fallback: string = '',
  options?: ExprEvalOptions
): string {
  if (typeof raw === 'string') return raw as string;
  if (!isExprWrapper(raw)) return fallback;
  const res = evalExprNode(raw, model, options);
  if (!res.ok || res.value === null || res.value === undefined) return fallback;
  const out = exprString(res.value);
  return runeLength(out) <= DATA_MODEL_STRING_MOST ? out : fallback;
}

export function resolveBindableNumber(
  raw: Object | null | undefined,
  model: Record<string, Object>,
  fallback: number = 0,
  options?: ExprEvalOptions
): number {
  if (typeof raw === 'number' && Number.isFinite(raw as number)) return raw as number;
  if (!isExprWrapper(raw)) return fallback;
  const res = evalExprNode(raw, model, options);
  if (!res.ok) return fallback;
  const n = toFiniteNumber(res.value);
  return n !== undefined ? n : fallback;
}

export function resolveBindableBoolean(
  raw: Object | null | undefined,
  model: Record<string, Object>,
  fallback: boolean = false,
  options?: ExprEvalOptions
): boolean {
  if (typeof raw === 'boolean') return raw as boolean;
  if (!isExprWrapper(raw)) return fallback;
  const res = evalExprNode(raw, model, options);
  if (!res.ok || res.value === null || res.value === undefined) return fallback;
  return truthy(res.value);
}

/** A View section or component is shown by default, including when its binding cannot be resolved. */
export function resolveViewVisibility(raw: Object | null | undefined, model: Record<string, Object>): boolean {
  return resolveBindableBoolean(raw, model, true);
}

export function resolveBindableTone(
  raw: Object | null | undefined,
  model: Record<string, Object>,
  fallback: string = '',
  options?: ExprEvalOptions
): string {
  const value = resolveBindableString(raw, model, fallback, options);
  return VALID_TONES.has(value) ? value : fallback;
}

export function resolveBindableColor(
  raw: Object | null | undefined,
  model: Record<string, Object>,
  fallback: string = '',
  options?: ExprEvalOptions
): string {
  const value = resolveBindableString(raw, model, fallback, options);
  return VALID_COLORS.has(value) ? value : fallback;
}

/** Evaluates UI v14 `Action.values` (where each entry is a `BindableString`) into plain string wire values. */
export function resolveBindableActionValues(
  rawValues: Record<string, Object> | undefined,
  model: Record<string, Object>,
  options?: ExprEvalOptions
): Record<string, string> {
  const out: Record<string, string> = {};
  if (!rawValues) return out;
  const keys = Object.keys(rawValues);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    if (isForbiddenProtoKey(key)) continue;
    const raw = rawValues[key];
    if (typeof raw === 'string') {
      out[key] = raw as string;
    } else if (isExprWrapper(raw)) {
      out[key] = resolveBindableString(raw, model, '', options);
    }
  }
  return out;
}

function deepCloneJson(value: Object | null | undefined): Object {
  if (value === null || value === undefined) return {} as Object;
  return JSON.parse(JSON.stringify(value)) as Object;
}

function deepCloneJsonValue(value: Object | null | undefined): Object {
  if (value === null || value === undefined) return null as Object;
  return JSON.parse(JSON.stringify(value)) as Object;
}

/** RFC 7396 JSON Merge Patch subset for `patch_model`. */
export function mergeDataModelPatch(
  base: Record<string, Object>,
  patch: Record<string, Object>
): Record<string, Object> {
  const out: Record<string, Object> = {};
  const baseKeys = Object.keys(base);
  for (let i = 0; i < baseKeys.length; i++) {
    const key = baseKeys[i];
    if (isForbiddenProtoKey(key)) continue;
    const bv = base[key];
    if (bv === undefined) continue;
    out[key] = deepCloneJsonValue(bv);
  }
  const patchKeys = Object.keys(patch);
  for (let i = 0; i < patchKeys.length; i++) {
    const key = patchKeys[i];
    if (isForbiddenProtoKey(key)) continue;
    const pv = patch[key];
    if (pv === undefined) continue;
    if (pv === null) {
      delete out[key];
      continue;
    }
    const pRec = asRecord(pv);
    if (pRec) {
      const curRec = asRecord(out[key]) || {};
      out[key] = mergeDataModelPatch(curRec, pRec);
      continue;
    }
    out[key] = deepCloneJsonValue(pv);
  }
  return out;
}

/**
 * Bounded, client-local reactive data store for `View.model` (UI v14).
 * Supports zero-roundtrip `Action.set`, `control_bar` mutations, and RFC 7396 `patch_model`.
 */
export class ViewDataModelStore {
  private data: Record<string, Object> = {};
  revision: number = 0;

  constructor(initial?: Record<string, Object>) {
    if (initial) {
      this.reset(initial);
    }
  }

  snapshot(): Record<string, Object> {
    return this.data;
  }

  hasKeys(): boolean {
    return Object.keys(this.data).length > 0;
  }

  get(key: string): ExprValue {
    if (!key || isForbiddenProtoKey(key)) return undefined;
    if (!hasOwn(this.data, key)) return undefined;
    return this.data[key];
  }

  reset(initial: Object | null | undefined): boolean {
    if (initial === null || initial === undefined) {
      this.data = {};
      this.revision++;
      return true;
    }
    const checked = validateDataModel(initial);
    if (!checked.ok) return false;
    this.data = deepCloneJson(initial) as Record<string, Object>;
    this.revision++;
    return true;
  }

  setKey(key: string, value: Object | null): boolean {
    if (!key || runeLength(key) > 128 || isForbiddenProtoKey(key)) return false;
    const next: Record<string, Object> = deepCloneJson(this.data) as Record<string, Object>;
    if (value === null) {
      next[key] = null as Object;
    } else {
      next[key] = deepCloneJson(value);
    }
    const checked = validateDataModel(next);
    if (!checked.ok) return false;
    this.data = next;
    this.revision++;
    return true;
  }

  /**
   * Applies UI v14 `Action.set` map (`{ key: ExprNode }`) atomically against the current model.
   * Zero Hub roundtrip; rejects prototype keys, oversized maps (>16 keys), or invalid resulting DataModel.
   */
  applySetAction(setTarget: Record<string, Object>, options?: ExprEvalOptions): boolean {
    const keys = Object.keys(setTarget);
    if (keys.length < 1 || keys.length > SET_ACTION_KEYS_MOST) return false;
    const next: Record<string, Object> = deepCloneJson(this.data) as Record<string, Object>;
    for (let i = 0; i < keys.length; i++) {
      const key = keys[i];
      if (!key || runeLength(key) > 128 || isForbiddenProtoKey(key)) return false;
      const evaluated = evalExprNode(setTarget[key], this.data, options);
      if (!evaluated.ok) return false;
      next[key] = deepCloneJsonValue(evaluated.value as Object | null | undefined);
    }
    const checked = validateDataModel(next);
    if (!checked.ok) return false;
    this.data = next;
    this.revision++;
    return true;
  }

  applyMergePatch(patch: Record<string, Object>): boolean {
    const patchCheck = validateDataModel(patch);
    if (!patchCheck.ok) return false;
    const merged = mergeDataModelPatch(this.data, patch);
    const mergedCheck = validateDataModel(merged);
    if (!mergedCheck.ok) return false;
    this.data = merged;
    this.revision++;
    return true;
  }
}
