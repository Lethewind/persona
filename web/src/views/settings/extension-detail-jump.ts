// Named `(managerId, extensionId)` jump resolver for host-owned five-section extension detail pages
// (docs/extensions/extension-settings.md, Refs #36438 / #28869).
// Lives inside the lazy Settings domain so FIRST_SCREEN_BUDGET and EARLY_CATALOG_BUDGET stay untouched.
import { useEffect, useState, useSyncExternalStore } from "react";
import { api, credentialOwner, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { extRoot, listOf } from "../../lib/extension-api";
import { EXTENSIONS_CHANGED } from "../../lib/extension-prompts";
import type { HubExtension } from "../../lib/extensions";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { integrationHref, integrationScope, type IntegrationsRoute } from "../../lib/settings-href";
import { useStore } from "../../lib/store";

export type OpenIntegrationHandler = (next: IntegrationsRoute, action?: "push" | "replace" | "root") => void;

/** Minimal installed-extension state needed to decide whether a jump target is currently available. */
export interface InstalledExtensionState {
  id: string;
  manager?: string;
  enabled?: boolean;
  status?: string;
}

/** Manager-scoped snapshot of installed extensions, tagged with the manager that produced it. */
export interface ManagerExtensionCatalog {
  managerId: string;
  extensions: readonly InstalledExtensionState[];
}

/** Resolved host five-section extension detail route strictly bound to one `(managerId, extensionId)`. */
export interface ExtensionDetailJumpTarget {
  managerId: string;
  extensionId: string;
  route: IntegrationsRoute;
  href: string;
}

export interface ResolveExtensionDetailJumpOptions {
  /** Owning manager of the supplied extension list; entries omitting `manager` belong only to this manager. */
  catalogManagerId?: string | null;
}

type ExtensionsListPayload = {
  extensions?: HubExtension[];
  plugins?: HubExtension[];
};

function normalizeToken(value: string | null | undefined): string | null {
  const trimmed = value?.trim();
  if (!trimmed || trimmed.includes("/") || trimmed.includes("@")) return null;
  return trimmed;
}

/** Whether an installed extension record is currently enabled (not disabled by flag or lifecycle status). */
export function isInstalledExtensionEnabled(ext: InstalledExtensionState): boolean {
  return ext.enabled !== false && ext.status !== "disabled";
}

/**
 * Resolves a host five-section extension installation detail route for `(managerId, extensionId)`.
 *
 * Returns `null` (causing callers to automatically hide/retract the jump entry) when:
 * - `managerId` or `extensionId` is missing or invalid;
 * - the extension catalog is unavailable or belongs to a different manager;
 * - the extension is not installed under `managerId`; or
 * - the extension is disabled under `managerId`.
 */
export function resolveExtensionDetailJump(
  managerId: string | null | undefined,
  extensionId: string | null | undefined,
  extensions: readonly InstalledExtensionState[] | null | undefined,
  options?: ResolveExtensionDetailJumpOptions,
): ExtensionDetailJumpTarget | null {
  const owner = normalizeToken(managerId);
  const id = normalizeToken(extensionId);
  if (!owner || !id || !extensions || extensions.length === 0) return null;

  const catalogOwner = options?.catalogManagerId !== undefined
    ? normalizeToken(options.catalogManagerId)
    : owner;

  const matched = extensions.find((ext) => {
    if (ext.id?.trim() !== id) return false;
    const explicitOwner = ext.manager?.trim();
    const effectiveOwner = explicitOwner || catalogOwner;
    return effectiveOwner === owner;
  });

  if (!matched || !isInstalledExtensionEnabled(matched)) return null;

  const route: IntegrationsRoute = {
    scope: integrationScope(owner),
    view: { kind: "extension", id },
    filter: "all",
  };
  return {
    managerId: owner,
    extensionId: id,
    route,
    href: integrationHref(route.view, owner, route.filter),
  };
}

/** Reads the installed extension list strictly scoped to `managerId` via existing hub routes. */
export async function listManagerInstalledExtensions(
  managerId: string,
  signal?: AbortSignal,
  path?: string,
): Promise<ManagerExtensionCatalog> {
  const owner = normalizeToken(managerId);
  if (!owner) return { managerId: "", extensions: [] };
  const payload = await api<ExtensionsListPayload>(path ?? extRoot(), {
    signal,
    headers: { [MANAGER_HEADER]: owner },
  });
  return {
    managerId: owner,
    extensions: listOf(payload),
  };
}

/**
 * Loads and refreshes the installed extension catalog for `managerId` only while `active` is true.
 * Fails closed (`null`) on older hubs, offline managers, or manager switches so dead jump entries never appear.
 */
export function useInstalledExtensionsForManager(
  managerId: string | null | undefined,
  active: boolean,
  reloadKey = 0,
): ManagerExtensionCatalog | null {
  const owner = normalizeToken(managerId);
  const authOwner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const extensionsPath = useStore((s) => extRoot(s.features));
  const [catalog, setCatalog] = useState<ManagerExtensionCatalog | null>(null);
  const [eventTick, setEventTick] = useState(0);

  useEffect(() => {
    if (!active || !owner || typeof window === "undefined") return;
    const onChanged = () => setEventTick((n) => n + 1);
    window.addEventListener(EXTENSIONS_CHANGED, onChanged);
    return () => window.removeEventListener(EXTENSIONS_CHANGED, onChanged);
  }, [active, owner]);

  useEffect(() => {
    if (!active || !owner) {
      setCatalog(null);
      return;
    }
    const controller = new AbortController();
    setCatalog((prev) => (prev?.managerId === owner ? prev : null));
    void listManagerInstalledExtensions(owner, controller.signal, extensionsPath).then(
      (next) => {
        if (!controller.signal.aborted) setCatalog(next);
      },
      (err) => {
        if (!controller.signal.aborted && !isAbort(err)) setCatalog(null);
      },
    );
    return () => controller.abort();
  }, [active, owner, authOwner, extensionsPath, reloadKey, eventTick]);

  return active && owner && catalog?.managerId === owner ? catalog : null;
}
