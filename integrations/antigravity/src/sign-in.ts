import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";

const KEYCHAIN_DATE = /^\s*"(cdat|mdat)"<timedate>=.*?"([0-9]{14}Z)/;
const KEYRING_PREFIX = "go-keyring-base64:";
const FORCE_FILE_TOKEN_STORAGE = "AGY_CLI_FORCE_FILE_TOKEN_STORAGE";
const LEGACY_TOKEN_FILE = "antigravity-oauth-token";
const UNIFIED_TOKEN_FILE = "antigravity-oauth-token-unified";
const UNIFIED_SESSION_FILE = "antigravity-oauth-token-unified-session";

// agy 1.5.31+ switches file-backed storage to antigravity-oauth-token-unified when its
// antigravity-oauth-token-unified-session marker exists, and reads antigravity-oauth-token otherwise.
export function activeTokenFile(agyDir: string): string {
  return existsSync(join(agyDir, UNIFIED_SESSION_FILE))
    ? join(agyDir, UNIFIED_TOKEN_FILE)
    : join(agyDir, LEGACY_TOKEN_FILE);
}

export interface KeychainCommandOptions {
  program?: string;
  timeoutMs?: number;
  unifiedSessionPath?: string;
}

export interface CredentialStampReaderOptions {
  agyDir?: string;
  keychain?: boolean;
  platform?: string;
  security?: KeychainCommandOptions;
  env?: NodeJS.ProcessEnv | Record<string, string | undefined>;
  retryDelayMs?: number;
  now?: () => number;
}

// A sign-in stamp has to change when the account changes, and only then. agy rewrites its stored token at every
// hourly access-token refresh, so the keychain item's dates and the token file's size and mtime change for the same
// account too; replacing every agy acp process each hour drops live streams for nothing. The stamp is therefore who
// the token belongs to: the signed-in email and the refresh token, both hashed, never kept or logged in the clear.
// A token that does not parse falls back to a hash of its whole content, which still changes with any new sign-in.
const digest = (value: string): string => createHash("sha256").update(String(value)).digest("hex").slice(0, 16);

function fileStorageMode(env: NodeJS.ProcessEnv | Record<string, string | undefined> = process.env): "auto" | "force" | "off" {
  const raw = env?.[FORCE_FILE_TOKEN_STORAGE];
  if (raw === undefined) return "auto";
  return /^(?:1|true)$/i.test(String(raw).trim()) ? "force" : "off";
}

function parseToken(text: unknown): { identity: string; valid: boolean } {
  const raw = String(text ?? "").trim();
  if (!raw) return { identity: `content:${digest("")}`, valid: false };
  let json = raw;
  if (raw.startsWith(KEYRING_PREFIX)) {
    try {
      json = Buffer.from(raw.slice(KEYRING_PREFIX.length), "base64").toString("utf8").trim();
    } catch {
      return { identity: `content:${digest(raw)}`, valid: false };
    }
    if (!json) return { identity: `content:${digest(raw)}`, valid: false };
  }
  try {
    const value: unknown = JSON.parse(json);
    const root = value !== null && typeof value === "object" ? (value as Record<string, unknown>) : undefined;
    const token =
      root?.token !== null && typeof root?.token === "object" ? (root.token as Record<string, unknown>) : root;
    const email = typeof root?.id_token_email === "string" ? root.id_token_email : "";
    const refresh = typeof token?.refresh_token === "string" ? token.refresh_token : "";
    const access = typeof token?.access_token === "string" ? token.access_token : "";
    if (email.trim() || refresh.trim()) {
      return { identity: `account:${digest(email)}:${digest(refresh)}`, valid: true };
    }
    return { identity: `content:${digest(raw)}`, valid: Boolean(access.trim()) };
  } catch {
    return { identity: `content:${digest(raw)}`, valid: false };
  }
}

export function signInIdentity(text: unknown): string {
  return parseToken(text).identity;
}

async function readTokenFileState(
  agyDir: string,
): Promise<{ identity: string | null; stamp: string; valid: boolean } | null> {
  try {
    const { identity, valid } = parseToken(await readFile(activeTokenFile(agyDir), "utf8"));
    return { identity, stamp: `file:${identity}`, valid };
  } catch (error) {
    return (error as NodeJS.ErrnoException | null)?.code === "ENOENT"
      ? { identity: null, stamp: "file:none", valid: false }
      : null;
  }
}

export async function tokenFileStamp(agyDir: string): Promise<string | null> {
  const state = await readTokenFileState(agyDir);
  return state ? state.stamp : null;
}

// agy 1.6.4+ stores macOS Keychain credentials under account "antigravity-unified" alongside
// ~/.gemini/antigravity-unified-session, while older releases use "antigravity". When both exist,
// the marker chooses the active item; when only one exists, falling back on exit 44 avoids false sign-outs.
function kcRun(
  acct: string,
  secret: boolean,
  { program = "/usr/bin/security", timeoutMs = 5e3 }: KeychainCommandOptions = {},
): Promise<string | false | null> {
  const args = ["find-generic-password", "-s", "gemini", "-a", acct];
  if (secret) args.push("-w");
  return new Promise((resolve) => {
    execFile(
      program,
      args,
      { timeout: timeoutMs, maxBuffer: 65536, encoding: "utf8", windowsHide: true },
      (error, stdout) => {
        resolve(error ? ((error as { code?: unknown }).code === 44 ? false : null) : String(stdout));
      },
    );
  });
}

async function kcDates(
  opts: KeychainCommandOptions = {},
  env?: NodeJS.ProcessEnv | Record<string, string | undefined>,
): Promise<[string | null, string?, string?]> {
  const unified = existsSync(
    opts.unifiedSessionPath || join(env?.HOME || homedir(), ".gemini", "antigravity-unified-session"),
  );
  const pair: [string, string] = unified
    ? ["antigravity-unified", "antigravity"]
    : ["antigravity", "antigravity-unified"];
  for (let i = 0; i < 2; i++) {
    const out = await kcRun(pair[i]!, false, opts);
    if (out === null) return [null];
    if (out !== false) {
      const dates: { cdat?: string; mdat?: string } = {};
      for (const line of out.split("\n")) {
        const m = KEYCHAIN_DATE.exec(line);
        if (m?.[1] && m[2]) dates[m[1] as "cdat" | "mdat"] = m[2];
      }
      return dates.mdat ? [`keychain:${dates.cdat || ""}:${dates.mdat}`, pair[i]!, pair[1 - i]!] : [null];
    }
  }
  return ["keychain:none"];
}

// The item's dates, read without its secret: a cheap check of whether the item was written at all.
export async function keychainStamp(options?: KeychainCommandOptions): Promise<string | null> {
  return (await kcDates(options))[0];
}

const hasResolvedIdentity = (stamp: string | undefined): stamp is string =>
  Boolean(stamp && (stamp.startsWith("keychain:account:") || stamp.startsWith("keychain:content:")));

function keychainCdat(stamp: string | undefined): string {
  return stamp?.split(":")[1] || "";
}

function canonicalKeychainStamp(item: string): string {
  return item === "keychain:none" ? "none" : hasResolvedIdentity(item) ? item.slice(9) : item;
}

export function credentialStampReader({
  agyDir = "",
  keychain = false,
  platform = process.platform,
  security,
  env = {},
  retryDelayMs = 60_000,
  now = () => Date.now(),
}: CredentialStampReaderOptions = {}): () => Promise<string | null> {
  const useKeychain = keychain && platform === "darwin";
  let seenAcct: string | undefined;
  let seenDates: string | undefined;
  let seenIdentity: string | undefined;
  let failedKey: string | undefined;
  let failedAt = 0;
  const reset = (): void => {
    seenAcct = seenDates = seenIdentity = failedKey = undefined;
    failedAt = 0;
  };

  const keychainItem = async (): Promise<string | null> => {
    const [dates, acct, other] = await kcDates(security, env);
    if (!dates || dates === "keychain:none" || !acct) {
      reset();
      return dates;
    }
    if (acct === seenAcct && dates === seenDates && seenIdentity) return seenIdentity;
    const ts = now();
    const key = `${acct}:${dates}`;
    if (acct === seenAcct && key === failedKey && hasResolvedIdentity(seenIdentity) && ts - failedAt < retryDelayMs) {
      return seenIdentity;
    }
    const secret = await kcRun(acct, true, security);
    if (secret === false) {
      if ((await kcRun(other!, false, security)) === false) {
        reset();
        return "keychain:none";
      }
      return null;
    }
    let identity: string;
    // Unreadable secret (e.g. non-interactive launchd or locked Keychain): preserve an already-resolved identity
    // while account and cdat are unchanged without advancing seenDates, retrying after retryDelayMs.
    if (secret === null) {
      const cdat = keychainCdat(dates);
      if (cdat && acct === seenAcct && cdat === keychainCdat(seenDates) && hasResolvedIdentity(seenIdentity)) {
        failedKey = key;
        failedAt = ts;
        return seenIdentity;
      }
      identity = cdat ? `keychain:cdat:${cdat}` : dates;
    } else {
      identity = `keychain:${signInIdentity(secret)}`;
    }
    failedKey = undefined;
    failedAt = 0;
    seenAcct = acct;
    seenDates = dates;
    seenIdentity = identity;
    return identity;
  };

  return async (): Promise<string | null> => {
    const mode = fileStorageMode(env);
    if (mode === "off" && useKeychain) {
      const item = await keychainItem();
      return item === null ? null : canonicalKeychainStamp(item);
    }
    const file = await readTokenFileState(agyDir);
    if (file === null) return null;
    if (mode === "force" || (mode === "auto" && file.valid)) {
      reset();
      return file.identity ?? "none";
    }
    if (!useKeychain) {
      return file.identity ?? "none";
    }
    const item = await keychainItem();
    if (item === null) return null;
    const canonical = canonicalKeychainStamp(item);
    if (file.identity === null) return canonical;
    return canonical === "none" ? file.identity : `${file.identity} ${canonical}`;
  };
}

// agy keeps its sign-in in the OS keyring, or in its data directory's token file (antigravity-oauth-token, or
// antigravity-oauth-token-unified paired with antigravity-oauth-token-unified-session on agy 1.5.31+) where it can't
// use the keyring (an SSH session, say). After saving a token to the keyring, agy deletes that file as a leftover
// copy, and without AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1 agy 1.5.31 outside SSH falls back only to the legacy name
// (#19904, #32446). While the active token file exists, keep this agy on it too; a value the environment already sets
// wins.
export function fileSignInEnv(env: NodeJS.ProcessEnv | Record<string, string | undefined> = process.env): Record<string, string> {
  if (env[FORCE_FILE_TOKEN_STORAGE] !== undefined) return {};
  const agyDir = env.ANTIGRAVITY_CLI_CONFIG_DIR || join(env.HOME || homedir(), ".gemini", "antigravity-cli");
  return existsSync(activeTokenFile(agyDir)) ? { [FORCE_FILE_TOKEN_STORAGE]: "1" } : {};
}
