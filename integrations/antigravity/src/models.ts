import { execFile, type ExecFileException } from "node:child_process";
import { promisify, stripVTControlCharacters } from "node:util";
import { fileSignInEnv } from "./sign-in.js";

const run = promisify(execFile);
const EFFORTS = ["low", "medium", "high", "xhigh", "max"] as const;
export const EFFORT_SUFFIX = new RegExp(`-(${EFFORTS.join("|")})$`);
const ORCHESTRATOR_MODEL_RE = /^gemini-(?:pro-)?orchestrator(?:-([a-z0-9-]+))?$/i;
const SIGNIN_CORE_PATTERN =
  String.raw`\b(?:signed out|logged out|not signed in|not logged in|(?:log|sign)[ -]?in required|please (?:sign|log)[ -]?in|auth(?:entication)?[ _-]required|unauthenticated|401\s+unauthorized|invalid_grant|re-?authenticat\w*|refresh[ _-]?token\b.*\b(?:expired|revoked|invalid)|(?:expired|revoked|invalid) refresh[ _-]?token|revoked\b.*\b(?:log[ -]?in|credentials?))\b`;
const SIGNIN_STDERR_RE = new RegExp(
  `${SIGNIN_CORE_PATTERN}|flowName=GlifWebSignIn|/auth_success_gemini\\b`,
  "i",
);
const SIGNIN_DETAIL_RE = new RegExp(SIGNIN_CORE_PATTERN, "i");
export const SIGNIN_TIMEOUT = "agy_signin_timeout";

export interface RawModelEntry {
  modelId?: unknown;
  id?: unknown;
  name?: string;
  context_window?: number;
}

export interface OrchestratorSpec {
  default_planner?: string;
  default_executor?: string;
}

export interface MappedModel {
  id: string;
  name: string;
  default: boolean;
  efforts: string[];
  orchestrator?: OrchestratorSpec;
  default_effort?: string;
  context_window?: number;
}

export interface DiscoveryProxy {
  check(): Promise<void> | never;
  command(
    bin: string,
    args: string[],
    env: Record<string, string | undefined>,
  ): { bin: string; args: string[]; env: Record<string, string | undefined> };
}

export interface DiscoverModelsOptions {
  env?: NodeJS.ProcessEnv | Record<string, string | undefined>;
  timeout?: number;
  signal?: AbortSignal;
  args?: readonly string[];
  keep?: (id: string) => boolean;
  proxy?: DiscoveryProxy;
}

export function isOrchestratorModel(id: unknown): boolean {
  return typeof id === "string" && ORCHESTRATOR_MODEL_RE.test(id.trim());
}

function pickOrchestratorDefaultVariant(prefix: string, seen: ReadonlySet<string>): string {
  if (!prefix) return "";
  if (seen.has(`${prefix}-high`)) return `${prefix}-high`;
  for (const level of ["max", "xhigh", "high", "medium", "low"] as const) {
    if (seen.has(`${prefix}-${level}`)) return `${prefix}-${level}`;
  }
  return seen.has(prefix) ? prefix : "";
}

function inferOrchestratorSpec(id: string, seen: ReadonlySet<string>): OrchestratorSpec | undefined {
  const match = ORCHESTRATOR_MODEL_RE.exec(String(id || "").trim());
  if (!match) return undefined;
  const variant = (match[1] || "carbon").toLowerCase();
  const defaultPlanner = pickOrchestratorDefaultVariant(`gemini-4-${variant}`, seen);
  const defaultExecutor = pickOrchestratorDefaultVariant("gemini-4-hydrogen", seen);
  const spec: OrchestratorSpec = {};
  if (defaultPlanner) spec.default_planner = defaultPlanner;
  if (defaultExecutor) spec.default_executor = defaultExecutor;
  return spec;
}

/** A model label's words as a lower-case slug: "Gemini 4 Neon (XHigh)" is "gemini-4-neon-xhigh". */
function labelSlug(label: string): string {
  return label.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "");
}

/**
 * The catalog entry a settings.json `model` value names: an exact ID, else an exact display name, else the one ID the
 * label's words spell. agy keeps accepting an older label after its catalog renames a model ("Gemini 4 Neon (XHigh)"
 * for "Gemini Neon (XHigh)", ID gemini-4-neon-xhigh), and settings.json can still hold that label. No match, or a
 * display name or spelling shared by two entries, is undefined: the value names no model agy accepts by ID.
 */
export function findConfiguredModel<T extends { id: string; name?: string }>(
  entries: readonly T[],
  value: unknown,
): T | undefined {
  if (typeof value !== "string" || !value.trim()) return undefined;
  const configured = value.trim();
  const byId = entries.find((entry) => entry.id === configured);
  if (byId) return byId;
  const named = entries.filter((entry) => entry.name === configured);
  if (named.length) return named.length === 1 ? named[0] : undefined;
  const slug = labelSlug(configured);
  const spelled = slug ? entries.filter((entry) => entry.id.toLowerCase() === slug) : [];
  return spelled.length === 1 ? spelled[0] : undefined;
}

export function mapModels(entries: readonly RawModelEntry[], configured = ""): MappedModel[] {
  const seen = new Set<string>();
  const models = entries.flatMap((entry) => {
    const id = entry?.modelId || entry?.id;
    if (typeof id !== "string" || !id || seen.has(id)) return [];
    seen.add(id);
    return [{ id, name: entry.name || id, ...(entry.context_window ? { context_window: entry.context_window } : {}) }];
  });
  const selected = findConfiguredModel(models, configured)?.id;
  return models.map((model) => {
    if (isOrchestratorModel(model.id)) {
      const orchestrator = inferOrchestratorSpec(model.id, seen);
      return {
        ...model,
        default: model.id === selected,
        efforts: [],
        ...(orchestrator ? { orchestrator } : {}),
      };
    }
    const [base, effort] = model.id.split(EFFORT_SUFFIX);
    const efforts = EFFORTS.filter((level) => seen.has(`${base ?? ""}-${level}`));
    return {
      ...model,
      default: model.id === selected,
      efforts,
      ...(effort ? { default_effort: effort } : {}),
    };
  });
}

function catalogContextWindow(columns: string[]): number | undefined {
  for (const column of columns) {
    const normalized = column.trim().replace(/[,_](?=\d)/g, "");
    const match = /^(?:(?:context_window|context|window|ctx)\s*[:=]\s*)?(\d+)([km])?(?:\s*tokens)?$/i.exec(normalized);
    if (!match) continue;
    const unit = match[2]?.toLowerCase();
    const size = Number(match[1]) * (unit === "m" ? 1_000_000 : unit === "k" ? 1_000 : 1);
    if (Number.isSafeInteger(size) && size >= 1024) return size;
  }
  return undefined;
}

export async function discoverModels(
  bin: string,
  { env = process.env, timeout = 25e3, signal, args = [], keep, proxy }: DiscoverModelsOptions = {},
): Promise<MappedModel[]> {
  signal?.throwIfAborted();
  const childArgs = [...args, "models"];
  const childEnv: Record<string, string | undefined> = {
    ...env,
    ...fileSignInEnv(env),
    AGY_CLI_DISABLE_AUTO_UPDATE: "true",
  };
  if (proxy) {
    await proxy.check();
    signal?.throwIfAborted();
  }
  const launch = proxy ? proxy.command(bin, childArgs, childEnv) : { bin, args: childArgs, env: childEnv };

  const killSignal = "SIGKILL";
  const probe = run(launch.bin, launch.args, {
    env: launch.env,
    windowsHide: true,
    timeout,
    killSignal,
    maxBuffer: 1024 * 1024,
  });
  // execFile's timeout honors killSignal, but its AbortSignal path sends SIGTERM.
  const abort = (): void => {
    probe.child.stdout?.destroy();
    probe.child.stderr?.destroy();
    probe.child.kill(killSignal);
  };
  signal?.addEventListener("abort", abort, { once: true });
  let stdout: string;
  try {
    ({ stdout } = await probe);
  } catch (error) {
    signal?.throwIfAborted();
    const err = error as ExecFileException & { stderr?: string };
    // Windows reports an exit code for killed children. Buffer and abort errors carry string codes.
    const timedOut = Boolean(err.killed) && (err.code === null || typeof err.code === "number");
    const status = err.signal ? `signal ${err.signal}` : typeof err.code === "number" ? `exit code ${err.code}` : err.code;
    const duration = timeout < 1000 ? `${timeout} ms` : `${timeout / 1000} s`;
    let message = timedOut
      ? `agy models did not answer within ${duration}: the Antigravity CLI sign-in may have expired. Run agy once on this computer to sign in again.`
      : `agy models failed (${status ?? "unknown status"})`;

    const fullDetail = stripVTControlCharacters(err.stderr ?? "").replace(/[\s\x00-\x1f\x7f]+/g, " ").trim();
    const key = String(env.GEMINI_API_KEY ?? "").trim();
    const safeDetail = key ? fullDetail.replaceAll(key, "***") : fullDetail;
    const authRequired = !timedOut && SIGNIN_STDERR_RE.test(safeDetail);
    let detail = safeDetail;
    if (detail.length > 200) detail = `…${detail.slice(-199)}`;
    if (authRequired && !SIGNIN_DETAIL_RE.test(detail)) message += ": sign-in required";
    if (detail) message += `; stderr: ${detail}`;
    throw Object.assign(new Error(message), {
      code: timedOut ? SIGNIN_TIMEOUT : err.code,
      ...(authRequired ? { authRequired: true } : {}),
    });
  } finally {
    signal?.removeEventListener("abort", abort);
  }
  signal?.throwIfAborted();
  const entries = stdout.split(/\r?\n/).flatMap((line) => {
    const fields = line.trim().split(/\t+/);
    const id = fields[0];
    const name = fields[1];
    return id && name !== undefined && /^\S+$/.test(id) ? [{ id, name, context_window: catalogContextWindow(fields.slice(2)) }] : [];
  });
  const kept = typeof keep === "function" ? entries.filter((entry) => keep(entry.id)) : entries;
  if (!entries.length) throw new Error("agy models returned no models");
  if (!kept.length) throw new Error("agy models lists nothing the provider serves");
  return mapModels(kept);
}
