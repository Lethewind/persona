/**
 * Pure domain logic for remote file text editing (Quick Edit + Machine CAS Save),
 * copy/duplicate, mkdir, zip packaging, and operation progress polling.
 *
 * Aligns with `server/internal/hub/fileedit.go`, `server/internal/hub/machine_files.go`,
 * `apple/Persona/Views/Chat/FileEditModel.swift`, and `web/src/lib/file-ops.ts`.
 * Zero ArkUI or platform dependencies so host `node --test` suites can import directly.
 */

export const FILE_WRITE_FEATURE = 'file_write';
export const FILE_ZIP_FEATURE = 'file_zip';
export const FILE_COPY_FEATURE = 'file_copy';
export const FILE_MKDIR_FEATURE = 'file_mkdir';
export const FILE_EDIT_MAX_BYTES = 1 << 20; // 1 MiB
export const MACHINE_FILE_SENSITIVE_CONFIRM_CODE = 'machine_file_sensitive_confirm';

export type FileEditEligibilityStatus = 'editable' | 'too_large' | 'not_text' | 'partial';

export interface FileEditEligibility {
  readonly status: FileEditEligibilityStatus;
  readonly editable: boolean;
  readonly reasonKey: string;
}

export interface NormalizedEditText {
  readonly body: string;
  readonly crlf: boolean;
  readonly bom: boolean;
}

export interface QuickWriteOptions {
  readonly path: string;
  readonly cwd?: string;
  readonly text: string;
  readonly create?: boolean;
  readonly revision?: string;
  readonly sha256?: string;
  readonly force?: boolean;
}

export interface QuickWriteResult {
  readonly path: string;
  readonly size: number;
  readonly revision: string;
  readonly mtime: string;
}

export interface MachineFileContentOptions {
  readonly path: string;
  readonly root?: string;
  readonly text: string;
  readonly expected_mtime: string;
  readonly expected_sha256: string;
  readonly expected_revision?: string;
  readonly confirm_sensitive?: boolean;
}

export interface MachineFileWriteResult {
  readonly path: string;
  readonly canonical_path: string;
  readonly name: string;
  readonly size: number;
  readonly mode: string;
  readonly perm: number;
  readonly mtime: string;
  readonly revision: string;
  readonly sha256: string;
  readonly sensitive: boolean;
  readonly sensitive_reason: string;
}

export interface MachineFilePreviewResult {
  readonly path: string;
  readonly canonical_path: string;
  readonly name: string;
  readonly size: number;
  readonly mode: string;
  readonly perm: number;
  readonly mtime: string;
  readonly mime: string;
  readonly revision: string;
  readonly sha256: string;
  readonly editable: boolean;
  readonly edit_max_bytes: number;
  readonly sensitive: boolean;
  readonly sensitive_reason: string;
  readonly binary: boolean;
  readonly text: string;
  readonly bytes_read: number;
  readonly truncated: boolean;
  readonly max_bytes: number;
}

export interface ResolvedMachineFilePath {
  readonly path: string;
  readonly root: string;
}

export interface MkdirTarget {
  readonly dir: string;
  readonly name: string;
}

export interface FileConflictDetail {
  readonly kind: 'file_changed' | 'machine_file_sensitive_confirm' | 'exists' | 'other';
  readonly code: string;
  readonly error: string;
  readonly mtime: string;
  readonly sha256: string;
  readonly revision: string;
  readonly size: number;
  readonly sensitive_reason: string;
  readonly existing_name: string;
}

export interface FileZipRequestOptions {
  readonly paths: readonly string[];
  readonly cwd?: string;
  readonly dir?: string;
  readonly name?: string;
  readonly operation_id?: string;
}

export interface FileZipResult {
  readonly path: string;
  readonly name: string;
  readonly size: number;
  readonly files: number;
}

export type FileOperationState = 'running' | 'done' | 'failed' | 'cancelled' | string;

export interface FileOperationStatus {
  readonly id: string;
  readonly kind: string;
  readonly state: FileOperationState;
  readonly files_done: number;
  readonly files_total: number;
  readonly bytes_done: number;
  readonly bytes_total: number;
}

function asObj(raw: Object | undefined | null): Record<string, Object> {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {};
  return raw as Record<string, Object>;
}

function asStr(obj: Record<string, Object>, key: string, fallback: string = ''): string {
  const value = obj[key];
  return typeof value === 'string' ? value : fallback;
}

function asNum(obj: Record<string, Object>, key: string, fallback: number = 0): number {
  const value = obj[key];
  return typeof value === 'number' && Number.isFinite(value) ? value : fallback;
}

function asBool(obj: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const value = obj[key];
  return typeof value === 'boolean' ? value : fallback;
}

export function utf8ByteLength(text: string): number {
  let total = 0;
  for (let i = 0; i < text.length; i++) {
    let cp = text.charCodeAt(i);
    if (cp >= 0xd800 && cp <= 0xdbff) {
      if (i + 1 < text.length) {
        const next = text.charCodeAt(i + 1);
        if (next >= 0xdc00 && next <= 0xdfff) {
          cp = 0x10000 + ((cp - 0xd800) << 10) + (next - 0xdc00);
          i++;
        } else {
          cp = 0xfffd;
        }
      } else {
        cp = 0xfffd;
      }
    } else if (cp >= 0xdc00 && cp <= 0xdfff) {
      cp = 0xfffd;
    }
    if (cp < 0x80) total += 1;
    else if (cp < 0x800) total += 2;
    else if (cp < 0x10000) total += 3;
    else total += 4;
  }
  return total;
}

function encodeUtf8Bytes(text: string): Uint8Array {
  const bytes: number[] = [];
  for (let i = 0; i < text.length; i++) {
    let cp = text.charCodeAt(i);
    if (cp >= 0xd800 && cp <= 0xdbff) {
      if (i + 1 < text.length) {
        const next = text.charCodeAt(i + 1);
        if (next >= 0xdc00 && next <= 0xdfff) {
          cp = 0x10000 + ((cp - 0xd800) << 10) + (next - 0xdc00);
          i++;
        } else {
          cp = 0xfffd;
        }
      } else {
        cp = 0xfffd;
      }
    } else if (cp >= 0xdc00 && cp <= 0xdfff) {
      cp = 0xfffd;
    }
    if (cp < 0x80) {
      bytes.push(cp);
    } else if (cp < 0x800) {
      bytes.push(0xc0 | (cp >> 6), 0x80 | (cp & 0x3f));
    } else if (cp < 0x10000) {
      bytes.push(0xe0 | (cp >> 12), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
    } else {
      bytes.push(0xf0 | (cp >> 18), 0x80 | ((cp >> 12) & 0x3f), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
    }
  }
  return new Uint8Array(bytes);
}

const SHA256_K: readonly number[] = [
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2
];

function rotr(value: number, bits: number): number {
  return ((value >>> bits) | (value << (32 - bits))) >>> 0;
}

/** Pure TypeScript FIPS 180-4 SHA-256 hex digest over UTF-8 bytes of `text`. */
export function sha256HexUtf8(text: string): string {
  const input = encodeUtf8Bytes(text);
  const bitLenHi = Math.floor((input.length * 8) / 0x100000000) >>> 0;
  const bitLenLo = (input.length * 8) >>> 0;
  const paddedLen = Math.ceil((input.length + 9) / 64) * 64;
  const msg = new Uint8Array(paddedLen);
  msg.set(input, 0);
  msg[input.length] = 0x80;
  const dv = new DataView(msg.buffer);
  dv.setUint32(paddedLen - 8, bitLenHi, false);
  dv.setUint32(paddedLen - 4, bitLenLo, false);

  let h0 = 0x6a09e667;
  let h1 = 0xbb67ae85;
  let h2 = 0x3c6ef372;
  let h3 = 0xa54ff53a;
  let h4 = 0x510e527f;
  let h5 = 0x9b05688c;
  let h6 = 0x1f83d9ab;
  let h7 = 0x5be0cd19;
  const w = new Uint32Array(64);

  for (let offset = 0; offset < paddedLen; offset += 64) {
    for (let i = 0; i < 16; i++) {
      w[i] = dv.getUint32(offset + i * 4, false);
    }
    for (let i = 16; i < 64; i++) {
      const s0 = (rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >>> 3)) >>> 0;
      const s1 = (rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >>> 10)) >>> 0;
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
    }
    let a = h0;
    let b = h1;
    let c = h2;
    let d = h3;
    let e = h4;
    let f = h5;
    let g = h6;
    let h = h7;
    for (let i = 0; i < 64; i++) {
      const s1 = (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) >>> 0;
      const ch = ((e & f) ^ (~e & g)) >>> 0;
      const temp1 = (h + s1 + ch + SHA256_K[i] + w[i]) >>> 0;
      const s0 = (rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) >>> 0;
      const maj = ((a & b) ^ (a & c) ^ (b & c)) >>> 0;
      const temp2 = (s0 + maj) >>> 0;
      h = g;
      g = f;
      f = e;
      e = (d + temp1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (temp1 + temp2) >>> 0;
    }
    h0 = (h0 + a) >>> 0;
    h1 = (h1 + b) >>> 0;
    h2 = (h2 + c) >>> 0;
    h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0;
    h5 = (h5 + f) >>> 0;
    h6 = (h6 + g) >>> 0;
    h7 = (h7 + h) >>> 0;
  }

  const words: number[] = [h0, h1, h2, h3, h4, h5, h6, h7];
  return words.map((word: number): string => word.toString(16).padStart(8, '0')).join('');
}

export function checkFileEditEligibility(
  text: string | undefined | null,
  size: number,
  truncated: boolean,
  next: number
): FileEditEligibility {
  if (typeof text !== 'string') {
    return { status: 'not_text', editable: false, reasonKey: 'file_edit_not_text' };
  }
  if (size > FILE_EDIT_MAX_BYTES) {
    return { status: 'too_large', editable: false, reasonKey: 'file_edit_too_large' };
  }
  if (truncated || next > 0) {
    return { status: 'partial', editable: false, reasonKey: 'file_edit_partial' };
  }
  return { status: 'editable', editable: true, reasonKey: '' };
}

export function normalizeEditText(raw: string): NormalizedEditText {
  const bom = raw.startsWith('\uFEFF');
  const withoutBom = bom ? raw.slice(1) : raw;
  const crlfCount = withoutBom.split('\r\n').length - 1;
  const lfCount = withoutBom.split('\n').length - 1;
  const crlf = crlfCount > 0 && crlfCount === lfCount;
  const body = crlf ? withoutBom.split('\r\n').join('\n') : withoutBom;
  return { body, crlf, bom };
}

export function restoreEditText(editedBody: string, meta: NormalizedEditText): string {
  const ended = meta.crlf ? editedBody.replace(/\r?\n/g, '\r\n') : editedBody;
  return (meta.bom ? '\uFEFF' : '') + ended;
}

export function copyFileName(name: string, index: number): string {
  const trimmed = name.trim() || 'file';
  const dot = trimmed.lastIndexOf('.');
  if (dot > 0) {
    return `${trimmed.slice(0, dot)} ${index}${trimmed.slice(dot)}`;
  }
  return `${trimmed} ${index}`;
}

export function validEntryFileName(name: string): boolean {
  const trimmed = name.trim();
  return !!trimmed && trimmed !== '.' && trimmed !== '..' && !/[\/\\\u0000]/.test(trimmed);
}

function isAbsoluteOrHomePath(p: string): boolean {
  return p.startsWith('/') || p === '~' || p.startsWith('~/') || p.startsWith('~\\') || /^[A-Za-z]:[\\/]/.test(p);
}

function joinDirChild(baseDir: string, child: string): string {
  const rawBase = baseDir.trim();
  const cleanChild = child.trim().replace(/^[\\/]+/, '');
  if (!rawBase) return cleanChild;
  if (/^\/+$/.test(rawBase)) return cleanChild ? '/' + cleanChild : '/';
  const driveRoot = /^([A-Za-z]:)([\\/])+$/.exec(rawBase);
  if (driveRoot) {
    const rootPrefix = driveRoot[1] + driveRoot[2];
    return cleanChild ? rootPrefix + cleanChild : rootPrefix;
  }
  const cleanBase = rawBase.replace(/[\\/]+$/, '');
  if (!cleanBase) return cleanChild;
  if (!cleanChild) return cleanBase;
  const sep = cleanBase.includes('\\') && !cleanBase.includes('/') ? '\\' : '/';
  return cleanBase + sep + cleanChild;
}

/**
 * Resolves a file path for `GET /files/preview` and `PUT /files/content` without artificially
 * binding an absolute path to `cwd` as `root` (which would cause symlinks or parent folders
 * to fail with 403 `machine_file_boundary`).
 */
export function resolveMachineFilePath(path: string, cwd: string = ''): ResolvedMachineFilePath {
  const cleanPath = path.trim();
  const cleanCwd = cwd.trim();
  if (!cleanPath) return { path: '', root: '' };
  if (isAbsoluteOrHomePath(cleanPath)) return { path: cleanPath, root: '' };
  if (cleanCwd && isAbsoluteOrHomePath(cleanCwd)) {
    return { path: joinDirChild(cleanCwd, cleanPath), root: '' };
  }
  return { path: cleanPath, root: cleanCwd };
}

/**
 * Splits a folder name or path into `{ dir, name }` required by `POST /files/mkdir`
 * (`server/internal/hub/fileedit.go:79-85`).
 */
export function splitMkdirTarget(nameOrPath: string, baseDir: string = ''): MkdirTarget | null {
  const clean = nameOrPath.trim().replace(/[\\/]+$/, '');
  if (!clean || clean === '.' || clean === '..' || /[\u0000]/.test(clean)) return null;
  const sep = Math.max(clean.lastIndexOf('/'), clean.lastIndexOf('\\'));
  let dir = '';
  let name = '';
  if (sep >= 0) {
    name = clean.slice(sep + 1).trim();
    const rawParent = clean.slice(0, sep).trim();
    let parentRaw: string;
    if (sep === 0 || /^\/+$/.test(rawParent)) {
      parentRaw = '/';
    } else if (/^[A-Za-z]:$/.test(rawParent)) {
      parentRaw = rawParent + clean[sep];
    } else {
      parentRaw = rawParent;
    }
    if (!parentRaw) return null;
    dir = isAbsoluteOrHomePath(parentRaw) || !baseDir.trim()
      ? parentRaw
      : joinDirChild(baseDir, parentRaw);
  } else {
    name = clean;
    dir = baseDir.trim();
  }
  if (!dir || !validEntryFileName(name)) return null;
  return { dir, name };
}

export function buildFileMkdirPayload(dir: string, name: string, cwd: string = ''): Record<string, Object> {
  const payload: Record<string, Object> = { dir, name };
  if (cwd) payload['cwd'] = cwd;
  return payload;
}

export function quickWritePath(machineId: string): string {
  return '/api/v1/machines/' + encodeURIComponent(machineId) + '/files/write';
}

export function machineFilePreviewPath(
  machineId: string,
  path: string,
  root: string = '',
  maxBytes: number = FILE_EDIT_MAX_BYTES
): string {
  const params: string[] = ['path=' + encodeURIComponent(path)];
  if (root) params.push('root=' + encodeURIComponent(root));
  if (maxBytes > 0) params.push('max_bytes=' + String(Math.trunc(maxBytes)));
  return '/api/v1/machines/' + encodeURIComponent(machineId) + '/files/preview?' + params.join('&');
}

export function machineFileContentPath(machineId: string): string {
  return '/api/v1/machines/' + encodeURIComponent(machineId) + '/files/content';
}

export function fileZipPath(machineId: string): string {
  return '/api/v1/machines/' + encodeURIComponent(machineId) + '/files/zip';
}

export function fileCopyPath(machineId: string): string {
  return '/api/v1/machines/' + encodeURIComponent(machineId) + '/files/copy';
}

export function fileMkdirPath(machineId: string): string {
  return '/api/v1/machines/' + encodeURIComponent(machineId) + '/files/mkdir';
}

export function fileOperationStatusPath(machineId: string, operationId: string): string {
  return '/api/v1/machines/' + encodeURIComponent(machineId) + '/files/operations/' + encodeURIComponent(operationId);
}

export function buildQuickWritePayload(options: QuickWriteOptions): Record<string, Object> {
  const payload: Record<string, Object> = {
    path: options.path,
    text: options.text
  };
  if (options.cwd !== undefined) payload['cwd'] = options.cwd;
  if (options.create === true) payload['create'] = true;
  if (options.revision) payload['revision'] = options.revision;
  if (options.sha256) payload['sha256'] = options.sha256;
  if (options.force === true) payload['force'] = true;
  return payload;
}

export function parseQuickWriteResponse(raw: Record<string, Object>): QuickWriteResult {
  const obj = asObj(raw);
  return {
    path: asStr(obj, 'path'),
    size: asNum(obj, 'size', 0),
    revision: asStr(obj, 'revision'),
    mtime: asStr(obj, 'mtime')
  };
}

export function buildMachineFileContentPayload(options: MachineFileContentOptions): Record<string, Object> {
  const payload: Record<string, Object> = {
    path: options.path,
    text: options.text,
    expected_mtime: options.expected_mtime,
    expected_sha256: options.expected_sha256
  };
  if (options.root) payload['root'] = options.root;
  if (options.expected_revision) payload['expected_revision'] = options.expected_revision;
  if (options.confirm_sensitive === true) payload['confirm_sensitive'] = true;
  return payload;
}

export function parseMachineFileWriteResponse(raw: Record<string, Object>): MachineFileWriteResult {
  const obj = asObj(raw);
  return {
    path: asStr(obj, 'path'),
    canonical_path: asStr(obj, 'canonical_path'),
    name: asStr(obj, 'name'),
    size: asNum(obj, 'size', 0),
    mode: asStr(obj, 'mode'),
    perm: asNum(obj, 'perm', 0),
    mtime: asStr(obj, 'mtime'),
    revision: asStr(obj, 'revision'),
    sha256: asStr(obj, 'sha256'),
    sensitive: asBool(obj, 'sensitive', false),
    sensitive_reason: asStr(obj, 'sensitive_reason')
  };
}

export function parseMachineFilePreviewResponse(raw: Record<string, Object>): MachineFilePreviewResult {
  const obj = asObj(raw);
  return {
    path: asStr(obj, 'path'),
    canonical_path: asStr(obj, 'canonical_path'),
    name: asStr(obj, 'name'),
    size: asNum(obj, 'size', 0),
    mode: asStr(obj, 'mode'),
    perm: asNum(obj, 'perm', 0),
    mtime: asStr(obj, 'mtime'),
    mime: asStr(obj, 'mime'),
    revision: asStr(obj, 'revision'),
    sha256: asStr(obj, 'sha256'),
    editable: asBool(obj, 'editable', false),
    edit_max_bytes: asNum(obj, 'edit_max_bytes', FILE_EDIT_MAX_BYTES),
    sensitive: asBool(obj, 'sensitive', false),
    sensitive_reason: asStr(obj, 'sensitive_reason'),
    binary: asBool(obj, 'binary', false),
    text: asStr(obj, 'text'),
    bytes_read: asNum(obj, 'bytes_read', 0),
    truncated: asBool(obj, 'truncated', false),
    max_bytes: asNum(obj, 'max_bytes', FILE_EDIT_MAX_BYTES)
  };
}

export function parseFileConflictDetail(status: number, code: string, body: Record<string, Object>): FileConflictDetail {
  const obj = asObj(body);
  const resolvedCode = code || asStr(obj, 'code');
  const resolvedErr = asStr(obj, 'error', resolvedCode);
  if (status === 412 || resolvedCode === MACHINE_FILE_SENSITIVE_CONFIRM_CODE) {
    return {
      kind: 'machine_file_sensitive_confirm',
      code: MACHINE_FILE_SENSITIVE_CONFIRM_CODE,
      error: resolvedErr,
      mtime: asStr(obj, 'mtime'),
      sha256: asStr(obj, 'sha256'),
      revision: asStr(obj, 'revision'),
      size: asNum(obj, 'size', 0),
      sensitive_reason: asStr(obj, 'sensitive_reason'),
      existing_name: ''
    };
  }
  if (status === 409 && resolvedCode === 'file_changed') {
    return {
      kind: 'file_changed',
      code: 'file_changed',
      error: resolvedErr,
      mtime: asStr(obj, 'mtime'),
      sha256: asStr(obj, 'sha256'),
      revision: asStr(obj, 'revision'),
      size: asNum(obj, 'size', 0),
      sensitive_reason: '',
      existing_name: ''
    };
  }
  if (status === 409 && resolvedCode === 'exists') {
    return {
      kind: 'exists',
      code: 'exists',
      error: resolvedErr,
      mtime: '',
      sha256: '',
      revision: '',
      size: 0,
      sensitive_reason: '',
      existing_name: asStr(obj, 'name')
    };
  }
  return {
    kind: 'other',
    code: resolvedCode,
    error: resolvedErr,
    mtime: asStr(obj, 'mtime'),
    sha256: asStr(obj, 'sha256'),
    revision: asStr(obj, 'revision'),
    size: asNum(obj, 'size', 0),
    sensitive_reason: asStr(obj, 'sensitive_reason'),
    existing_name: asStr(obj, 'name')
  };
}

export function defaultZipFileName(paths: readonly string[]): string {
  if (paths.length !== 1) return 'Archive.zip';
  const raw = paths[0].trim().replace(/[\\/]+$/, '');
  const leaf = raw.slice(Math.max(raw.lastIndexOf('/'), raw.lastIndexOf('\\')) + 1) || 'Archive';
  const dot = leaf.lastIndexOf('.');
  const stem = dot > 0 ? leaf.slice(0, dot) : leaf;
  return (stem || 'Archive') + '.zip';
}

export function buildFileZipPayload(options: FileZipRequestOptions): Record<string, Object> {
  const payload: Record<string, Object> = {
    paths: options.paths.slice() as Object
  };
  if (options.cwd) payload['cwd'] = options.cwd;
  if (options.dir) payload['dir'] = options.dir;
  if (options.name) payload['name'] = options.name;
  if (options.operation_id) payload['operation_id'] = options.operation_id;
  return payload;
}

export function parseFileZipResponse(raw: Record<string, Object>): FileZipResult {
  const obj = asObj(raw);
  return {
    path: asStr(obj, 'path'),
    name: asStr(obj, 'name'),
    size: asNum(obj, 'size', 0),
    files: asNum(obj, 'files', 0)
  };
}

export function parseFileOperationStatus(raw: Record<string, Object>): FileOperationStatus {
  const obj = asObj(raw);
  return {
    id: asStr(obj, 'id'),
    kind: asStr(obj, 'kind'),
    state: asStr(obj, 'state', 'running'),
    files_done: Math.max(0, Math.trunc(asNum(obj, 'files_done', 0))),
    files_total: Math.max(0, Math.trunc(asNum(obj, 'files_total', 0))),
    bytes_done: Math.max(0, asNum(obj, 'bytes_done', 0)),
    bytes_total: Math.max(0, asNum(obj, 'bytes_total', 0))
  };
}

export function isFileOperationTerminal(state: string): boolean {
  return state === 'done' || state === 'failed' || state === 'cancelled';
}

export function fileOperationProgressRatio(op: FileOperationStatus): number {
  if (op.bytes_total > 0) return Math.max(0, Math.min(1, op.bytes_done / op.bytes_total));
  if (op.files_total > 0) return Math.max(0, Math.min(1, op.files_done / op.files_total));
  return op.state === 'done' ? 1 : 0;
}
