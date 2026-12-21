// @vitest-environment jsdom
// Settings v2 dedicated RepositoriesPage & multi-CLI SkillsPage (#24153):
// - RepositoriesPage: preserves lazyPage boundary, renders @repository intro and expanded catalog.
// - SkillsPage: 3-card IA with 1:1 right-rail TOC, dynamic per-CLI launcher switcher calling
//   GET /api/v1/assistant/skills?machine_id=...&launcher=..., source grouping + inline detail preview,
//   error recovery, Persona shared skills (SkillsGroup), and Saved Prompts.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../ui/atoms", async (original) => ({
  ...await original<typeof import("../../ui/atoms")>(),
  toast: vi.fn(),
}));

import { initI18n } from "../../i18n";
import { EXTENSIONS_CHANGED } from "../../lib/extension-prompts";
import { loadPages } from "../../lib/lazy-page";
import { MANAGER_HEADER, setRosterDefault } from "../../lib/manager-choice";
import { resetSavedPrompts } from "../../lib/saved-prompts";
import { writeSettingsFocusMode } from "../../lib/settings/focus-mode";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { getState, reset } from "../../lib/store";
import { toast } from "../../ui/atoms";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 12) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function installMockObservers(scrollerWidth = 1052) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb([{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry], {} as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function installHubFetch(opts?: {
  failCodex?: boolean;
  legacy404?: boolean;
  enumVisibility?: boolean;
  onAssistant?: (count: number, manager: string | null) => Promise<Response> | Response | undefined;
  onLaunchers?: (count: number, machineId: string) => Promise<Response> | Response | undefined;
  onSkills?: (launcher: string | null, machineId: string | null) => Promise<Response> | Response | undefined;
  onUsage?: (window: string | null, scene: string | null) => Promise<Response> | Response | undefined;
  onToolSurface?: (body?: Record<string, unknown>) => Response;
  onPinningPut?: (body: Record<string, unknown>) => Promise<Response> | Response | undefined;
  onVisibilityPut?: (body: Record<string, unknown>) => Promise<Response> | Response | undefined;
  onMcpPut?: (body: Record<string, unknown>) => Promise<Response> | Response | undefined;
  onCliCapabilities?: (launcher: string | null, machineId: string | null) => Promise<Response> | Response | undefined;
  onInspect?: (params: URLSearchParams) => Promise<Response> | Response | undefined;
  onExtensions?: (manager: string | null) => Promise<Response> | Response | undefined;
  extPinOverride?: string;
  extMcpEnabled?: boolean;
}) {
  const requests: { method: string; path: string; manager: string | null; body?: Record<string, unknown> }[] = [];
  let assistantCalls = 0;
  let launcherCalls = 0;

  let mcpServers = [
    {
      name: "figma-mcp",
      source: "custom",
      transport: "stdio",
      command: "npx",
      enabled: true,
      pin_mode: "default",
      env_keys: ["FIGMA_TOKEN", "LEGACY_KEY"],
      has_secrets: true,
    },
    {
      name: "ext-search",
      source: "extension",
      extension_id: "search-pack",
      transport: "stdio",
      command: "search-mcp",
      enabled: opts?.extMcpEnabled ?? true,
      pin_mode: "default",
      ...(opts?.extPinOverride ? { pin_override: opts.extPinOverride } : {}),
      env_keys: [],
      has_secrets: false,
    },
  ];

  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const method = (init?.method ?? "GET").toUpperCase();
      const manager = new Headers(init?.headers).get(MANAGER_HEADER);
      const parsedBody =
        typeof init?.body === "string" && init.body.trim().startsWith("{")
          ? (JSON.parse(init.body) as Record<string, unknown>)
          : undefined;
      requests.push({ method, path: url.pathname + url.search, manager, body: parsedBody });

      if (url.pathname.endsWith("/extensions") || url.pathname.endsWith("/plugins")) {
        const custom = await opts?.onExtensions?.(manager);
        if (custom) return custom;
        return json({ extensions: [] });
      }
      if (url.pathname.endsWith("/assistant/capabilities/inspect")) {
        if (opts?.legacy404) return json({ error: "not found" }, 404);
        const custom = await opts?.onInspect?.(url.searchParams);
        if (custom) return custom;
        const kind = url.searchParams.get("kind");
        const name = url.searchParams.get("name") || "";
        if (kind === "tool") {
          return json({
            kind: "tool",
            name,
            source: "persona",
            loading_scene: url.searchParams.get("scene") || "main",
            default_state: name === "mail_delete_all" ? "folded" : "eager",
            effective_state: name === "mail_delete_all" ? "folded" : "eager",
            pin_override: "default",
            sensitive_locked: name === "mail_delete_all",
            description: `Full untruncated description for ${name}.`,
            input_schema: JSON.stringify(
              {
                type: "object",
                required: ["thread_id"],
                properties: {
                  thread_id: { type: "string", description: "Target conversation identifier." },
                  limit: { type: "integer", description: "Max items to return." },
                },
              },
              null,
              2,
            ),
            breakdown: {
              total_bytes: 2048,
              description_bytes: 600,
              schema_bytes: 1430,
              schema_description_bytes: 820,
              schema_structure_bytes: 610,
            },
            properties: [
              { name: "limit", type: "integer", required: false, description: "Max items to return.", bytes: 180 },
              { name: "thread_id", type: "string", required: true, description: "Target conversation identifier.", bytes: 640 },
            ],
          });
        }
        const scope = url.searchParams.get("scope") || "shared";
        const file = url.searchParams.get("file") || "SKILL.md";
        return json({
          kind: "skill",
          name,
          scope,
          source: scope === "cli" ? "cli" : "builtin",
          status: "ready",
          total_bytes: 4096,
          files: [
            { path: "SKILL.md", size_bytes: 2560 },
            { path: "references/guide.md", size_bytes: 1536 },
          ],
          active_file: file,
          content: file === "references/guide.md" ? "## Reference Guide\n\nDetailed reference notes." : "# Skill Title\n\nPrimary instructions.",
          content_bytes: file === "references/guide.md" ? 1536 : 2560,
          truncated: false,
        });
      }
      if (url.pathname.endsWith("/assistant/capabilities/tool-surface")) {
        return opts?.onToolSurface?.(parsedBody) ?? json({ error: "not found" }, 404);
      }
      if (url.pathname.endsWith("/assistant/capabilities/usage")) {
        if (opts?.legacy404) return json({ error: "not found" }, 404);
        const custom = await opts?.onUsage?.(url.searchParams.get("window"), url.searchParams.get("scene"));
        if (custom) return custom;
        const sc = url.searchParams.get("scene") || "all";
        return json({
          window: url.searchParams.get("window") || "7d",
          start_day: "2026-12-04",
          end_day: "2026-12-10",
          scene: sc,
          loading_scene: sc,
          eager_context_bytes: 12288,
          recommended_budget_bytes: 16384,
          totals: {
            calls_total: 42,
            calls_direct: 30,
            calls_folded: 12,
            calls_error: 2,
            fold_rate: 12 / 42,
            error_rate: 2 / 42,
            avg_duration_ms: 185,
          },
          items: [
            {
              name: "inbox_list",
              kind: "tool",
              source: "persona",
              calls_total: 20,
              calls_direct: 20,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 110,
              last_used_at: "2026-12-10T10:00:00Z",
              schema_bytes: 2048,
              effective_state: "eager",
              default_state: "eager",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "none",
              description: "List inbox threads for the assistant.",
              ...(opts?.enumVisibility ? { visibility: "allowed" } : { visibility_disabled: false }),
            },
            {
              name: "calendar_search",
              kind: "tool",
              source: "extension",
              calls_total: 14,
              calls_direct: 2,
              calls_folded: 12,
              calls_error: 1,
              fold_rate: 12 / 14,
              error_rate: 1 / 14,
              avg_duration_ms: 260,
              last_used_at: "2026-12-10T09:30:00Z",
              schema_bytes: 1536,
              effective_state: "folded",
              default_state: "folded",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "pin",
              description: "Search upcoming calendar events.",
              ...(opts?.enumVisibility ? { visibility: "allowed" } : { visibility_disabled: false }),
            },
            {
              name: "mail_delete_all",
              kind: "tool",
              source: "persona",
              calls_total: 1,
              calls_direct: 0,
              calls_folded: 1,
              calls_error: 0,
              fold_rate: 1,
              error_rate: 0,
              avg_duration_ms: 90,
              schema_bytes: 1024,
              effective_state: "folded",
              default_state: "folded",
              pin_override: "default",
              sensitive_locked: true,
              recommendation: "none",
              description: "High-sensitivity destructive mail action.",
              ...(opts?.enumVisibility ? { visibility: "allowed" } : { visibility_disabled: false }),
            },
            {
              name: "space_only_tool",
              kind: "tool",
              source: "persona",
              calls_total: 0,
              calls_direct: 0,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 0,
              schema_bytes: 512,
              effective_state: "excluded",
              default_state: "excluded",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "none",
              ...(opts?.enumVisibility ? { visibility: "allowed" } : { visibility_disabled: false }),
            },
            {
              name: "manual_pinned_tool",
              kind: "tool",
              source: "persona",
              calls_total: 7,
              calls_direct: 7,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 80,
              schema_bytes: 768,
              effective_state: "eager",
              default_state: "folded",
              pin_override: "pinned",
              sensitive_locked: false,
              recommendation: "none",
              description: "Manually pinned tool that defaults to on demand.",
              ...(opts?.enumVisibility ? { visibility: "allowed" } : { visibility_disabled: false }),
            },
            {
              name: "figma-mcp",
              kind: "mcp_server",
              source: "external_mcp",
              calls_total: 9,
              calls_direct: 9,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 320,
              schema_bytes: 0,
              effective_state: "excluded",
              default_state: "excluded",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "none",
            },
            {
              name: "persona-builtin",
              kind: "skill",
              source: "skill",
              calls_total: 6,
              calls_direct: 6,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 0,
              schema_bytes: 0,
              effective_state: "excluded",
              default_state: "excluded",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "none",
            },
            {
              name: "Bash",
              kind: "cli_tool",
              source: "cli",
              calls_total: 18,
              calls_direct: 18,
              calls_folded: 0,
              calls_error: 0,
              fold_rate: 0,
              error_rate: 0,
              avg_duration_ms: 0,
              schema_bytes: 0,
              effective_state: "excluded",
              default_state: "excluded",
              pin_override: "default",
              sensitive_locked: false,
              recommendation: "none",
            },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/capabilities/pinning")) {
        if (opts?.legacy404) return json({ error: "not found" }, 404);
        if (method === "PUT") {
          const custom = await opts?.onPinningPut?.(parsedBody ?? {});
          if (custom) return custom;
          if (parsedBody?.reset_all) return json({ overrides: [] });
          return json({
            overrides: [{ kind: "tool", name: "manual_pinned_tool", scene: "*", mode: "pinned" }],
          });
        }
        return json({
          overrides: [{ kind: "tool", name: "manual_pinned_tool", scene: "*", mode: "pinned" }],
        });
      }
      if (url.pathname.endsWith("/assistant/tool-visibility")) {
        if (method === "PUT") {
          const custom = await opts?.onVisibilityPut?.(parsedBody ?? {});
          if (custom) return custom;
          return json(parsedBody ?? { tool_visibility: {} });
        }
        return json({ tool_visibility: { roles: {} } });
      }
      if (url.pathname.endsWith("/assistant/capabilities/mcp-servers")) {
        if (opts?.legacy404) return json({ error: "not found" }, 404);
        if (method === "PUT") {
          const custom = await opts?.onMcpPut?.(parsedBody ?? {});
          if (custom) return custom;
          if (parsedBody?.delete) {
            mcpServers = mcpServers.filter((s) => s.name !== parsedBody.name);
          } else {
            mcpServers = mcpServers.map((s) =>
              s.name === parsedBody?.name
                ? {
                    ...s,
                    enabled:
                      parsedBody.enabled === "enabled"
                        ? true
                        : parsedBody.enabled === "disabled"
                          ? false
                          : s.enabled,
                    pin_mode: (parsedBody.pin_mode as string | undefined) || s.pin_mode,
                  }
                : s,
            );
          }
          return json({ mcp_servers: mcpServers, extensions_available: true });
        }
        return json({ mcp_servers: mcpServers, extensions_available: true });
      }
      if (url.pathname.endsWith("/assistant/cli-capabilities")) {
        if (opts?.legacy404) return json({ error: "not found" }, 404);
        const launcher = url.searchParams.get("launcher");
        const machineId = url.searchParams.get("machine_id");
        const custom = await opts?.onCliCapabilities?.(launcher, machineId);
        if (custom) return custom;
        return json({
          launcher: launcher || "agy",
          engine: launcher || "agy",
          status: launcher === "codex" ? "partial" : "ready",
          status_text: launcher === "codex" ? "Some local config files could not be parsed." : undefined,
          tools: [
            { name: "Bash", category: "execution", description: "Run shell commands." },
            { name: "Read", category: "files", description: "Read local files." },
          ],
          mcp_servers: [
            {
              name: "local-postgres",
              transport: "stdio",
              command: "postgres-mcp",
              source_path: "~/.claude.json",
              env_keys: ["PG_URL"],
              enabled: true,
            },
          ],
          config_files: [
            { path: "~/.claude.json", status: "read" },
            { path: ".mcp.json", status: "missing" },
          ],
          pinned_skill_summaries: {
            bytes: 3072,
            limit_bytes: 8192,
            item_limit_bytes: 2048,
            items: [{ name: "persona-builtin", bytes: 2048, status: "truncated" }],
          },
        });
      }

      if (url.pathname.endsWith("/assistant")) {
        assistantCalls++;
        const custom = await opts?.onAssistant?.(assistantCalls, manager);
        if (custom) return custom;
        return json({
          manager: manager ?? "assistant",
          machine_id: "mac-studio",
          launcher: "agy",
          cwd: "/workspace/persona",
        });
      }
      const launcherMatch = url.pathname.match(/\/machines\/([^/]+)\/launchers/);
      if (launcherMatch) {
        launcherCalls++;
        const custom = await opts?.onLaunchers?.(launcherCalls, decodeURIComponent(launcherMatch[1]));
        if (custom) return custom;
        return json({
          default: { provider: "launcher.agy" },
          launchers: [
            { name: "agy", agent: "agy", assistant: true, display_name: "Antigravity" },
            { name: "claude", agent: "claude", source: "builtin" },
            { name: "codex", agent: "codex", source: "builtin" },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/skills")) {
        const launcher = url.searchParams.get("launcher");
        const machineId = url.searchParams.get("machine_id");
        const custom = await opts?.onSkills?.(launcher, machineId);
        if (custom) return custom;
        if (launcher === "agy") {
          return json({
            catalog_version: 1,
            complete: false,
            skills: [
              { id: "s1", name: "frontend-motion", description: "UI and motion polish on web/iOS/Android.", source: "project · ." },
              { id: "s2", name: "daily-brief", description: "Prepare daily briefing notes.", source: "user" },
              { id: "s3", name: "antigravity-guide", description: "Built-in Antigravity CLI reference.", source: "builtin" },
            ],
          });
        }
        if (launcher === "claude") {
          return json({
            catalog_version: 1,
            complete: false,
            skills: [
              { id: "c1", name: "review-pr", description: "Review pull requests thoroughly.", source: "user" },
            ],
          });
        }
        if (launcher === "codex") {
          if (opts?.failCodex) {
            return json({ error: "codex runtime offline" }, 503);
          }
          return json({
            catalog_version: 1,
            complete: true,
            skills: [
              { id: "x1", name: "codex-refactor", description: "Structured refactor workflow.", source: "user · ~/.codex/skills" },
            ],
          });
        }
        return json({ catalog_version: 1, complete: true, skills: [] });
      }
      if (url.pathname.endsWith("/skills")) {
        return json({
          machine: "Mac Studio",
          skills: [
            { name: "persona-builtin", description: "Persona shared builtin skill", source: "builtin" },
          ],
        });
      }
      if (url.pathname.endsWith("/saved-prompts") || url.pathname.endsWith("/assistant/saved-prompts")) {
        return json({
          prompts: [
            { id: "p1", name: "review", text: "Review this change for edge cases." },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/repositories")) {
        return json({
          manager: manager ?? "assistant",
          catalog_revision: 1,
          supports_repository_references: true,
          repositories: [
            {
              id: "repo_1",
              provider: "github",
              instance_url: "https://github.com",
              path: "nwverse/persona",
              canonical_url: "https://github.com/nwverse/persona",
              name: "Persona",
              aliases: ["core"],
              verification_status: "verified",
              verified_at: "2026-12-01T09:00:00Z",
            },
          ],
        });
      }
      if (url.pathname.endsWith("/assistant/repositories/providers")) {
        return json({
          manager: manager ?? "assistant",
          providers: [{ id: "github", name: "GitHub", builtin: true, hosts: ["github.com"], state: "available" }],
        });
      }
      if (url.pathname.endsWith("/assistant/repositories/mirrors/defaults")) {
        return json({
          manager: manager ?? "assistant",
          policy: { mode: "auto_sync", sync_interval_minutes: 30 },
        });
      }
      if (url.pathname.endsWith("/assistant/repositories/mirrors")) {
        return json({
          manager: manager ?? "assistant",
          mirrors: [],
        });
      }
      return json({});
    }),
  );

  return { requests };
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  resetSavedPrompts();
  reset();
  setRosterDefault("assistant");
  Object.assign(getState(), {
    loaded: true,
    machines: [{ id: "mac-studio", name: "Mac Studio", online: true }],
    assistant: { manager: "assistant", machine_id: "mac-studio", settings_v2: true },
  });
  await initI18n("en");
  vi.mocked(toast).mockClear();
  installMockObservers(1052);

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  reset();
  resetSavedPrompts();
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("Settings v2 RepositoriesPage", () => {
  it("keeps Repositories behind a lazyPage boundary", () => {
    const source = readFileSync(join(__dirname, "RepositoriesPage.tsx"), "utf8");
    expect(source).toContain('lazyPage(() => import("../settings/Repositories").then((m) => m.Repositories))');
    expect(source).not.toMatch(/^import\s+(?!type\b)[^;]*from\s+["']\.\.\/settings\/Repositories["']/m);
  });

  it("renders intro guidance and expanded repository catalog under Capabilities › Repositories", async () => {
    installHubFetch();
    history.replaceState(null, "", "/settings?tab=repositories");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Repositories");
    expect(host.querySelector("[data-sv2-repositories-page]")).not.toBeNull();
    expect(host.querySelector('[data-settings-group="repositories-intro"]')?.textContent).toContain("@repository");
    expect(host.querySelector('[data-settings-group="repository-mirror-defaults"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="repositories"]')).not.toBeNull();
    expect(host.querySelector('[data-repository="repo_1"]')).not.toBeNull();
    expect(host.querySelector('[data-repo-mirrors-toggle="repo_1"]')).not.toBeNull();
  });
});

describe("Settings v2 SkillsPage", () => {
  it("renders 5 attention-ordered cards with 1:1 TOC, switches CLI engines against /assistant/skills, and expands skill details", async () => {
    const { requests } = installHubFetch();
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Skills & Tools");
    expect(host.querySelector("[data-sv2-skills-page]")).not.toBeNull();

    // 5 attention-ordered cards with 1:1 right-rail TOC
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems).toEqual([
      "Context Budget",
      "Tools & MCP",
      "Persona Shared Skills",
      "Saved Prompts",
      "Active CLI Capabilities",
    ]);

    // DOM section order matches attention priority (budget -> tools/mcp -> shared skills -> saved prompts -> cli)
    const anchors = [...host.querySelectorAll<HTMLElement>("[data-settings-group]")].map(
      (el) => el.dataset.settingsGroup,
    );
    expect(anchors).toEqual(["context-budget", "tools-mcp", "skills", "saved-prompts", "cli-skills"]);

    // Default launcher (agy) selected and fetched via /assistant/skills?machine_id=mac-studio&launcher=agy
    const tabs = [...host.querySelectorAll<HTMLButtonElement>("[data-testid^=\"skills-cli-tab-\"]")];
    expect(tabs.map((b) => b.dataset.tab)).toEqual(["agy", "claude", "codex"]);
    expect(tabs[0].getAttribute("aria-selected")).toBe("true");
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/skills?machine_id=mac-studio&launcher=agy",
        manager: "assistant",
      }),
    );

    // Grouped by source: workspace, user, builtin
    expect(host.querySelector('[data-skills-source-group="workspace"]')).not.toBeNull();
    expect(host.querySelector('[data-skills-source-group="user"]')).not.toBeNull();
    expect(host.querySelector('[data-skills-source-group="builtin"]')).not.toBeNull();

    // Clicking a skill toggles read-only detail panel with description, source, engine, and path/location
    const skillBtn = host.querySelector<HTMLButtonElement>('[data-cli-skill="frontend-motion"]')!;
    expect(skillBtn.getAttribute("aria-expanded")).toBe("false");
    await act(async () => skillBtn.click());
    await flush();

    expect(skillBtn.getAttribute("aria-expanded")).toBe("true");
    const detail = host.querySelector('[data-cli-skill-detail="frontend-motion"]');
    expect(detail).not.toBeNull();
    expect(detail?.textContent).toContain("UI and motion polish on web/iOS/Android.");
    expect(detail?.textContent).toContain("project · .");
    expect(detail?.textContent).toContain("/workspace/persona");
    expect(detail?.textContent).toContain("@frontend-motion");

    // Switching to Codex queries /assistant/skills?machine_id=mac-studio&launcher=codex
    const codexTab = host.querySelector<HTMLButtonElement>('[data-testid="skills-cli-tab-codex"]')!;
    await act(async () => codexTab.click());
    await flush();

    expect(codexTab.getAttribute("aria-selected")).toBe("true");
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/skills?machine_id=mac-studio&launcher=codex",
        manager: "assistant",
      }),
    );
    expect(host.querySelector('[data-cli-skill="codex-refactor"]')).not.toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-cli-skill="codex-refactor"]')!.click());
    await flush();
    expect(host.querySelector('[data-cli-skill-detail="codex-refactor"]')?.textContent).toContain("~/.codex/skills");

    // ArrowLeft keyboard navigation switches Codex -> Claude Code
    await act(async () => {
      codexTab.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true }));
    });
    await flush();
    expect(host.querySelector('[data-testid="skills-cli-tab-claude"]')?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-cli-skill="review-pr"]')).not.toBeNull();

    // Card 2 (Persona Shared Skills) & Card 3 (Saved Prompts) render cleanly
    expect(host.querySelector('[data-settings-group="skills"]')?.textContent).toContain("persona-builtin");
    expect(host.querySelector('[data-settings-group="saved-prompts"]')?.textContent).toContain("/review");
  });

  it("shows recoverable retry state when a CLI engine fails to return its skill catalog", async () => {
    installHubFetch({ failCodex: true });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="skills-cli-tab-codex"]')!.click());
    await flush();

    const panel = host.querySelector('[data-skills-cli-panel="codex"]')!;
    expect(panel.textContent).toContain("codex runtime offline");
    expect(panel.querySelector('[data-cli-subpanel="skills"] button')?.textContent).toContain("Try again");
  });

  it("clears stale skill count and partial footer from the previous engine while switching tabs", async () => {
    const codexFetch = deferred<Response>();
    installHubFetch({
      onSkills: (launcher) => (launcher === "codex" ? codexFetch.promise : undefined),
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector('[data-settings-group="cli-skills"]')!;
    expect(group.textContent).toContain("3");
    expect(group.textContent).toContain("Showing local skill directories discovered by this CLI");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="skills-cli-tab-codex"]')!.click());
    await flush();

    expect(group.querySelector('[role="status"]')).not.toBeNull();
    expect(group.textContent).not.toContain("Showing local skill directories discovered by this CLI");
    const heading = group.querySelector("h2, [data-settings-group-title]") ?? group;
    expect(heading.textContent).not.toMatch(/\b3\b/);

    codexFetch.resolve(
      json({
        catalog_version: 1,
        complete: true,
        skills: [{ id: "x1", name: "codex-refactor", description: "Structured refactor workflow.", source: "user" }],
      }),
    );
    await flush();

    expect(host.querySelector('[data-cli-skill="codex-refactor"]')).not.toBeNull();
  });

  it("shows loading instead of an empty-skills flash while machine launchers are still loading", async () => {
    const launchersFetch = deferred<Response>();
    installHubFetch({
      onLaunchers: () => launchersFetch.promise,
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector('[data-settings-group="cli-skills"]')!;
    expect(group.querySelector('[role="status"]')).not.toBeNull();
    expect(group.textContent).not.toContain("No local skills discovered");

    launchersFetch.resolve(
      json({
        default: { provider: "launcher.agy" },
        launchers: [{ name: "agy", agent: "agy", assistant: true, display_name: "Antigravity" }],
      }),
    );
    await flush();

    expect(host.querySelector('[data-cli-skill="frontend-motion"]')).not.toBeNull();
  });

  it("does not show a fallback Claude tab bar on /assistant error and renders loading while retrying", async () => {
    const retryFetch = deferred<Response>();
    installHubFetch({
      onAssistant: (count) => {
        if (count === 1) return json({ error: "assistant unavailable" }, 503);
        return retryFetch.promise;
      },
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector('[data-settings-group="cli-skills"]')!;
    expect(group.textContent).toContain("assistant unavailable");
    expect(group.querySelectorAll('[data-testid^="skills-cli-tab-"]')).toHaveLength(0);

    const retryBtn = [...group.querySelectorAll("button")].find((b) => b.textContent?.includes("Try again"))!;
    await act(async () => retryBtn.click());
    await flush();

    expect(group.querySelector('[role="status"]')).not.toBeNull();
    expect(group.textContent).not.toContain("No computer is assigned");

    retryFetch.resolve(
      json({
        manager: "assistant",
        machine_id: "mac-studio",
        launcher: "agy",
        cwd: "/workspace/persona",
      }),
    );
    await flush();

    expect(host.querySelector('[data-cli-skill="frontend-motion"]')).not.toBeNull();
  });

  it("reloads assistant info when retrying an offline machine", async () => {
    Object.assign(getState(), {
      loaded: true,
      machines: [
        { id: "mac-studio", name: "Mac Studio", online: false },
        { id: "mac-mini", name: "Mac Mini", online: true },
      ],
    });
    const { requests } = installHubFetch({
      onAssistant: (count, manager) =>
        json({
          manager: manager ?? "assistant",
          machine_id: count === 1 ? "mac-studio" : "mac-mini",
          launcher: "agy",
          cwd: "/workspace/persona",
        }),
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector('[data-settings-group="cli-skills"]')!;
    expect(group.textContent).toContain("Mac Studio is offline");

    const retryBtn = [...group.querySelectorAll("button")].find((b) => b.textContent?.includes("Try again"))!;
    await act(async () => retryBtn.click());
    await flush();

    expect(requests.filter((r) => r.path.endsWith("/assistant"))).toHaveLength(2);
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/skills?machine_id=mac-mini&launcher=agy",
      }),
    );
    expect(host.querySelector('[data-cli-skill="frontend-motion"]')).not.toBeNull();
  });

  it("rediscovers launchers when clicking Refresh after a transient launcher-list failure", async () => {
    installHubFetch({
      onLaunchers: (count) => {
        if (count === 1) return json({ error: "launcher discovery timed out" }, 503);
        return undefined;
      },
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const group = host.querySelector('[data-settings-group="cli-skills"]')!;
    expect([...group.querySelectorAll<HTMLButtonElement>('[data-testid^="skills-cli-tab-"]')].map((b) => b.dataset.tab)).toEqual(["agy"]);

    const refreshBtn = [...group.querySelectorAll("button")].find((b) => b.textContent?.includes("Refresh"))!;
    await act(async () => refreshBtn.click());
    await flush();

    expect([...group.querySelectorAll<HTMLButtonElement>('[data-testid^="skills-cli-tab-"]')].map((b) => b.dataset.tab)).toEqual([
      "agy",
      "claude",
      "codex",
    ]);
  });

  it.each([false, true])("distinguishes loading policy and preserves visibility controls (enum=%s)", async (enumVisibility) => {
    const { requests } = installHubFetch({ enumVisibility });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Default states are clearly distinguished
    expect(host.querySelector('[data-cap-state-badge="inbox_list"]')?.textContent).toBe("Default · Always loaded");
    expect(host.querySelector('[data-cap-state-badge="calendar_search"]')?.textContent).toBe("Default · On demand");
    expect(host.querySelector('[data-cap-state-badge="space_only_tool"]')?.textContent).toBe("Default · Scene excluded");

    // Manual override keeps system default reference visible
    expect(host.querySelector('[data-cap-state-badge="manual_pinned_tool"]')?.textContent).toBe("Manual · Always loaded");
    expect(host.querySelector('[data-cap-default-ref="manual_pinned_tool"]')?.textContent).toContain("On demand");

    // S2 sensitive_locked tool disables the Always button and displays lock explanation
    const sensitivePinBtn = host.querySelector<HTMLButtonElement>('[data-cap-pin-opt="mail_delete_all:pinned"]')!;
    expect(sensitivePinBtn.disabled).toBe(true);
    expect(host.querySelector('[data-cap-sensitive-note="mail_delete_all"]')?.textContent).toContain(
      "High-sensitivity tool",
    );

    // Expanding a tool shows description & last used metadata
    const expandBtn = host.querySelector<HTMLButtonElement>('[data-cap-tool-expand="calendar_search"]')!;
    await act(async () => expandBtn.click());
    await flush();
    expect(host.querySelector('[data-cap-tool-detail="calendar_search"]')?.textContent).toContain(
      "Search upcoming calendar events.",
    );

    // Clicking Always on calendar_search sends PUT /assistant/capabilities/pinning
    const pinCalendarBtn = host.querySelector<HTMLButtonElement>('[data-cap-pin-opt="calendar_search:pinned"]')!;
    await act(async () => pinCalendarBtn.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/pinning",
        body: { kind: "tool", name: "calendar_search", scene: "main", mode: "pinned" },
      }),
    );

    // Switching scene to "space" and toggling inbox_list updates role "ordinary" via /assistant/tool-visibility
    const sceneSelect = host.querySelector<HTMLSelectElement>("[data-cap-scene-select]")!;
    await act(async () => {
      sceneSelect.value = "space";
      sceneSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/capabilities/usage?window=7d&scene=space",
      }),
    );

    const inboxRow = host.querySelector('[data-cap-tool-row="inbox_list"]')!;
    const visSwitch = inboxRow.querySelector<HTMLButtonElement>('button[role="switch"]')!;
    await act(async () => visSwitch.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/tool-visibility",
        body: { tool_visibility: { roles: { ordinary: { denylist: ["inbox_list"] } } } },
      }),
    );

    // Reset defaults requires inline confirmation and sends { reset_all: true }
    const resetTrigger = host.querySelector<HTMLButtonElement>('[data-testid="cap-reset-defaults"]')!;
    await act(async () => resetTrigger.click());
    await flush();
    const confirmBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === "Reset all",
    )!;
    await act(async () => confirmBtn.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/pinning",
        body: { reset_all: true },
      }),
    );
  });

  it("defaults to the editable main scene and renders all scenes as a read-only aggregate", async () => {
    const { requests } = installHubFetch({
      onUsage: (_window, scene) => {
        const aggregate = scene === "all";
        return json({
          window: "7d", scene: scene || "main", loading_scene: scene || "main",
          eager_context_bytes: aggregate ? 0 : 12_288,
          recommended_budget_bytes: aggregate ? 0 : 16_384,
          totals: {
            calls_total: 42, calls_direct: 30, calls_folded: 12, calls_error: 2,
            fold_rate: 12 / 42, error_rate: 2 / 42, avg_duration_ms: 185,
          },
          items: [{
            name: "inbox_list", kind: "tool", source: "persona", calls_total: 20, calls_direct: 20,
            calls_folded: 0, calls_error: 0, fold_rate: 0, error_rate: 0, avg_duration_ms: 110, schema_bytes: 2048,
            effective_state: aggregate ? "aggregate" : "eager",
            default_state: aggregate ? "aggregate" : "eager",
            pin_override: "default", sensitive_locked: false, recommendation: "none",
            visibility: "allowed",
          }],
        });
      },
    });
    history.replaceState(null, "", "/settings?tab=skills");
    await act(async () => {
      root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>);
    });
    await flush();

    expect(requests).toContainEqual(expect.objectContaining({
      path: "/api/v1/assistant/capabilities/usage?window=7d&scene=main",
    }));
    expect(host.querySelector("[data-cap-budget-used]")).not.toBeNull();
    expect(host.querySelector('[data-cap-pin-control="inbox_list"]')).not.toBeNull();

    const sceneSelect = host.querySelector<HTMLSelectElement>("[data-cap-scene-select]")!;
    await act(async () => {
      sceneSelect.value = "all";
      sceneSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    expect(requests).toContainEqual(expect.objectContaining({
      path: "/api/v1/assistant/capabilities/usage?window=7d&scene=all",
    }));
    expect(host.querySelector("[data-cap-aggregate-summary]")).not.toBeNull();
    expect(host.querySelector("[data-cap-budget-used]")).toBeNull();
    expect(host.querySelector('[data-testid="cap-reset-defaults"]')).toBeNull();
    expect(host.querySelector('[data-cap-pin-control="inbox_list"]')).toBeNull();
    expect(host.querySelector('[data-cap-tool-row="inbox_list"] [role="switch"]')).toBeNull();
    expect(host.querySelector("[data-cap-aggregate-note]")?.textContent).toContain("read-only");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="cap-aggregate-edit-main"]')!.click());
    await flush();
    expect(requests).toContainEqual(expect.objectContaining({
      path: "/api/v1/assistant/capabilities/usage?window=7d&scene=main",
    }));
    expect(host.querySelector("[data-cap-budget-used]")).not.toBeNull();
  });

  it.each([
    { visibility: "disabled", visibility_disabled: false },
    { visibility_disabled: true },
  ])("filters and renders disabled tools across hub versions: %j", async (visibility) => {
    installHubFetch({ onUsage: () => json({
      window: "7d", scene: "main", loading_scene: "main", totals: {},
      items: [
        { name: "blocked_tool", kind: "tool", source: "builtin", default_state: "folded",
          effective_state: "excluded", pin_override: "default", recommendation: "none", ...visibility },
        { name: "allowed_tool", kind: "tool", source: "builtin", default_state: "eager",
          effective_state: "eager", pin_override: "default", recommendation: "none", visibility: "allowed" },
      ],
    }) });
    history.replaceState(null, "", "/settings?tab=skills");
    await act(async () => {
      root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>);
    });
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-cap-filter="disabled"]')!.click());
    await flush();
    expect(host.textContent).toContain("blocked_tool");
    expect(host.textContent).not.toContain("allowed_tool");
    const row = host.querySelector<HTMLElement>('[data-cap-tool-row="blocked_tool"]')!;
    expect(row.getAttribute("data-disabled")).toBe("true");
    await act(async () => row.querySelector<HTMLButtonElement>('[data-cap-tool-expand="blocked_tool"]')!.click());
    await flush();
    expect(row.querySelector('[role="switch"]')?.getAttribute("aria-checked")).toBe("false");
  });

  it("manages external MCP with closed enabled/disabled enum, null secret deletion, and extension pin-only updates", async () => {
    const { requests } = installHubFetch();
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Switch to External MCP tab
    const mcpTab = host.querySelector<HTMLButtonElement>('[data-testid="cap-tab-mcp"]')!;
    await act(async () => mcpTab.click());
    await flush();

    expect(host.querySelector('[data-cap-mcp-row="figma-mcp"]')).not.toBeNull();
    expect(host.querySelector('[data-mcp-has-secrets="figma-mcp"]')?.textContent).toContain("Secrets saved");
    expect(host.querySelector('[data-cap-mcp-row="ext-search"]')).not.toBeNull();

    // Custom MCP enable/disable switch sends closed string enum "disabled" (never boolean)
    const figmaRow = host.querySelector('[data-cap-mcp-row="figma-mcp"]')!;
    const figmaSwitch = figmaRow.querySelector<HTMLButtonElement>('button[role="switch"]')!;
    await act(async () => figmaSwitch.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/mcp-servers",
        body: { name: "figma-mcp", source: "custom", enabled: "disabled" },
      }),
    );

    // Extension MCP only exposes pin mode (no switch/edit/delete) and carries extension_id
    const extRow = host.querySelector('[data-cap-mcp-row="ext-search"]')!;
    expect(extRow.querySelector('button[role="switch"]')).toBeNull();
    const extPinBtn = extRow.querySelector<HTMLButtonElement>('[data-cap-pin-opt="ext-search:folded"]')!;
    await act(async () => extPinBtn.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/mcp-servers",
        body: { name: "ext-search", source: "extension", extension_id: "search-pack", pin_mode: "folded" },
      }),
    );

    // Edit custom MCP: delete one existing env key -> sends null for that key without echoing other secret
    const editBtn = host.querySelector<HTMLButtonElement>('[data-testid="cap-mcp-edit-figma-mcp"]')!;
    await act(async () => editBtn.click());
    await flush();
    const removeKeyBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="cap-mcp-env-remove-LEGACY_KEY"]')!;
    await act(async () => removeKeyBtn.click());
    const saveBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="cap-mcp-dialog-save"]')!;
    await act(async () => saveBtn.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/mcp-servers",
        body: expect.objectContaining({
          name: "figma-mcp",
          source: "custom",
          env: { LEGACY_KEY: null },
        }),
      }),
    );
  });

  it("reports a failed MCP pin-clear PUT and skips the success-only usage refresh", async () => {
    const unhandled: Event[] = [];
    const onUnhandled = (event: Event) => {
      unhandled.push(event);
      event.preventDefault();
    };
    window.addEventListener("unhandledrejection", onUnhandled);
    try {
      const { requests } = installHubFetch({
        extPinOverride: "pinned",
        onPinningPut: (body) => body.kind === "mcp_server" ? json({ error: "pin clear failed" }, 500) : undefined,
      });
      history.replaceState(null, "", "/settings?tab=skills");
      await act(async () => {
        root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>);
      });
      await flush();
      await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="cap-tab-mcp"]')!.click());
      await flush();
      const usageCalls = () => requests.filter((r) => r.path.startsWith("/api/v1/assistant/capabilities/usage?")).length;
      const before = usageCalls();
      await act(async () => host.querySelector<HTMLButtonElement>('[data-cap-pin-opt="ext-search:folded"]')!.click());
      await flush();

      expect(toast).toHaveBeenCalledWith(expect.stringContaining("pin clear failed"), "error");
      expect(requests).toContainEqual(expect.objectContaining({
        method: "PUT",
        path: "/api/v1/assistant/capabilities/pinning",
        body: { kind: "mcp_server", name: "ext-search", mode: "default" },
      }));
      expect(usageCalls()).toBe(before);
      expect(unhandled).toEqual([]);
    } finally {
      window.removeEventListener("unhandledrejection", onUnhandled);
    }
  });

  it("renders shared skill pinned summaries and CLI 3 sub-views (Skills / Built-in Tools / Local MCP) with search", async () => {
    installHubFetch();
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Persona Shared Skills shows pinned skill summaries budget + truncated badge
    expect(host.querySelector("[data-pinned-skill-bytes]")?.textContent).toContain("3.0 KB");
    expect(host.querySelector("[data-pinned-skill-bytes]")?.textContent).toContain("8.0 KB");
    expect(host.querySelector('[data-shared-skill-summary-status="persona-builtin"]')?.textContent).toBe("Truncated");
    expect(host.querySelector('[data-shared-skill-state="persona-builtin"]')?.textContent).toBe("Default · On demand");

    // CLI Built-in Tools sub-view shows tool description and cli_tool call count
    const cliToolsTab = host.querySelector<HTMLButtonElement>('[data-testid="cli-subtab-tools"]')!;
    await act(async () => cliToolsTab.click());
    await flush();
    expect(host.querySelector('[data-cli-builtin-tool="Bash"]')?.textContent).toContain("Run shell commands.");
    expect(host.querySelector('[data-cli-tool-calls="Bash"]')?.textContent).toContain("18");

    // CLI Local MCP sub-view shows read-only local MCP server and redacted config files
    const cliMcpTab = host.querySelector<HTMLButtonElement>('[data-testid="cli-subtab-mcp"]')!;
    await act(async () => cliMcpTab.click());
    await flush();
    expect(host.querySelector('[data-cli-local-mcp="local-postgres"]')?.textContent).toContain("postgres-mcp");
    expect(host.querySelector('[data-cli-config-file="~/.claude.json"]')?.textContent).toContain("Read");
    expect(host.querySelector('[data-cli-config-file=".mcp.json"]')?.textContent).toContain("Missing");
  });

  it("confirms tool loading changes before saving and reloads after a stale setting", async () => {
    let mode = "legacy";
    let conflict = false;
    const path = "/api/v1/assistant/capabilities/tool-surface";
    const { requests } = installHubFetch({
      onToolSurface: (body) => {
        if (body && conflict) {
          mode = "compact";
          return json({ error: "changed" }, 409);
        }
        if (body) mode = String(body.mode);
        return json({ configured_mode: mode, effective_mode: mode, source: "settings", includes_directions: true });
      },
    });
    history.replaceState(null, "", "/settings?tab=skills");
    await act(async () => {
      root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>);
    });
    await flush();
    const toggle = () => host.querySelector<HTMLButtonElement>('[data-settings-row="main-tool-surface"] [role="switch"]')!;
    const puts = () => requests.filter((r) => r.path === path && r.method === "PUT");
    const confirm = () => document.querySelector<HTMLButtonElement>('[data-testid="cap-surface-confirm"]')!;

    expect(toggle().getAttribute("aria-checked")).toBe("false");
    expect(toggle().getAttribute("aria-label")).toBe("Compact Assistant tools");
    expect(host.querySelector('[data-settings-row="main-tool-surface"]')?.textContent).toContain("Applies to the main chat and direction chats.");
    await act(async () => toggle().click());
    const dialog = document.querySelector('[role="dialog"]');
    expect(dialog?.textContent).toContain("Change Assistant tool loading?");
    expect(dialog?.textContent).toContain("Applies to the main chat and direction chats.");
    expect(puts()).toHaveLength(0);
    const cancel = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((button) => button.textContent === "Cancel")!;
    await act(async () => cancel.click());
    expect(puts()).toHaveLength(0);

    await act(async () => toggle().click());
    await act(async () => confirm().click());
    await flush();
    expect(puts()[0]).toMatchObject({ manager: "assistant", body: { mode: "compact", expected_mode: "legacy" } });
    expect(toggle().getAttribute("aria-checked")).toBe("true");

    conflict = true;
    await act(async () => toggle().click());
    await act(async () => confirm().click());
    await flush();
    expect(puts()[1].body).toEqual({ mode: "legacy", expected_mode: "compact" });
    expect(toggle().getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("changed elsewhere");
    expect(requests.filter((r) => r.path === path && r.method === "GET")).toHaveLength(2);
  });

  it("shows source and exact client budgets separately from shared skills and retains inspect drawer state", async () => {
    installHubFetch({
      onToolSurface: () => json({
        configured_mode: "legacy", effective_mode: "compact", file_mode: "compact", source: "manager_file",
      }),
      onUsage: (window) => json({
        eager_context_bytes: 19_500, recommended_budget_bytes: 20_000, loading_scene: "main",
        totals: { calls_total: 0, calls_direct: 0, calls_folded: 0 },
        budget_projection: {
          source: window === "30d" ? "session" : "reference",
          unit: "weighted_bytes",
          profiles: window === "30d"
            ? [{ client: "codex", eager_context_bytes: 19_500, startup_budget_bytes: 20_000, discovery_budget_bytes: 32_000, discovery_spare_bytes: 12_500,
                last_advertised: { revision: "list-2", used_bytes: 24_500, remaining_bytes: 7_500, promoted_count: 2 } }]
            : [{ client: "antigravity", eager_context_bytes: 19_500, startup_budget_bytes: 20_000, discovery_budget_bytes: 26_000, discovery_spare_bytes: 6_500 }],
        },
        items: [{
          name: "task_plan", kind: "tool", source: "persona", schema_bytes: 1_024, effective_state: "folded",
          default_state: "folded", pin_override: "pinned", loading_reason: "budget", recommendation: "none",
          calls_total: 2, calls_direct: 0, calls_folded: 0, calls_discovered: 2, calls_error: 0, fold_rate: 0, error_rate: 0, avg_duration_ms: 0,
        }],
      }),
      onInspect: () => json({
        kind: "tool", name: "task_plan", source: "persona", loading_scene: "main",
        default_state: "folded", effective_state: "folded", pin_override: "pinned", loading_reason: "budget",
        description: "Full compact tool description.", input_schema: '{"type":"object","properties":{}}',
        breakdown: { total_bytes: 1_024, declaration_overhead_bytes: 256, description_bytes: 30,
          schema_bytes: 33, schema_description_bytes: 0, schema_structure_bytes: 33 },
        properties: [],
      }),
    });
    history.replaceState(null, "", "/settings?tab=skills");
    await act(async () => {
      root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>);
    });
    await flush();
    const surface = host.querySelector('[data-settings-row="main-tool-surface"]')!;
    expect(surface.querySelector<HTMLButtonElement>('[role="switch"]')?.disabled).toBe(true);
    expect(surface.querySelector('[role="switch"]')?.getAttribute("aria-checked")).toBe("true");
    expect(surface.textContent).toContain("Applies to the main chat.");
    expect(surface.textContent).not.toContain("direction chats");
    expect(surface.textContent).toContain("Compact tool loading is active.");
    expect(surface.textContent).toContain("manager.json");
    const projection = host.querySelector('[data-testid="cap-budget-projection"]')!;
    expect(projection.textContent).not.toContain("26000");
    await act(async () => projection.querySelector("button")!.click());
    expect(projection.textContent).toContain("Reference budgets");
    expect(projection.textContent).toContain("26000 B search limit");
    expect(projection.textContent).toContain("6500 B available");
    expect(projection.textContent).not.toContain("Last advertised list");
    expect(projection.textContent).toContain("256 B");
    expect(host.querySelector("[data-pinned-skill-bytes]")?.textContent).toContain("3.0 KB / 8.0 KB");

    expect(host.querySelector('[data-cap-state-badge="task_plan"]')?.textContent).toBe("On demand");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-cap-tool-expand="task_plan"]')!.click());
    expect(host.querySelector('[data-cap-tool-detail="task_plan"]')?.textContent).toContain("stay within the startup budget");
    expect(host.querySelector('[data-cap-tool-detail="task_plan"]')?.textContent).toContain("Calls after tool search2");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-cap-window="30d"]')!.click());
    await flush();
    expect(projection.textContent).toContain("Budget declared by the active client.");
    expect(projection.textContent).toContain("Codex · 19500 B at startup");
    expect(projection.textContent).toContain("Last advertised list · 24500 B used · 7500 B remaining · 2 promoted");
    expect(projection.textContent).not.toContain("12500 B available");

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="cap-tool-inspect-task_plan"]')!.click());
    await flush();
    const drawer = document.body.querySelector('[data-cap-inspect-drawer="tool"]')!;
    expect(drawer.querySelector('[data-inspect-effective-state="folded"]')?.textContent).toBe("On demand");
    expect(drawer.querySelector("[data-inspect-loading-policy]")?.textContent).toContain("stay within the startup budget");
    expect(drawer.querySelector("[data-inspect-total-bytes]")?.textContent).toContain("1024 weighted B");
    expect(drawer.querySelector('[data-inspect-legend="declaration_overhead"]')?.textContent).toContain("256 B");
  });

  it("shows the configured CLI write boundary and links to read-only Permissions help", async () => {
    const { requests } = installHubFetch({
      onCliCapabilities: () => json({
        launcher: "agy", engine: "agy", status: "ready", tools: [], mcp_servers: [], config_files: [],
        write_boundary: { mode: "enforce", os_sandbox: true },
      }),
    });
    history.replaceState(null, "", "/settings?tab=skills");
    await act(async () => {
      root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>);
    });
    await flush();
    expect(host.querySelector('[data-settings-row="cli-write-boundary"]')).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="cli-subtab-tools"]')!.click());
    await flush();
    const link = host.querySelector<HTMLButtonElement>('[data-settings-row="cli-write-boundary"]')!;
    expect(link.textContent).toContain("Configured to block restricted writes");
    expect(link.textContent).toContain("operating system write sandbox");
    expect(link.querySelector('[role="switch"]')).toBeNull();
    await act(async () => link.click());
    await flush();
    expect(location.search).toContain("tab=safety");
    expect(location.hash).toBe("#assistant-write-boundary");
    const policy = host.querySelector('[data-settings-row="assistant-write-boundary"]')!;
    expect(policy.textContent).toContain("manager.json");
    expect(policy.querySelector('input, button, select')).toBeNull();
    expect(requests.every((request) => request.method !== "PUT")).toBe(true);
  });

  it("gracefully degrades on older hubs returning 404 for new capability endpoints without blocking shared skills or CLI skills", async () => {
    installHubFetch({ legacy404: true });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector('[data-settings-group="context-budget"]')?.textContent).toContain(
      "does not support capability usage analytics",
    );
    // Shared skills, Saved prompts, and CLI skills still work seamlessly
    expect(host.querySelector('[data-settings-group="skills"]')?.textContent).toContain("persona-builtin");
    expect(host.querySelector('[data-settings-group="saved-prompts"]')?.textContent).toContain("/review");
    expect(host.querySelector('[data-cli-skill="frontend-motion"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="main-tool-surface"]')).toBeNull();
  });

  it("opens on-demand Tool inspection drawer with byte breakdown, sorted parameters, S2 lock badge, and collapsible raw JSON", async () => {
    const { requests } = installHubFetch();
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // No inspect request fires on initial load (strictly on-demand)
    expect(requests.some((r) => r.path.includes("/assistant/capabilities/inspect"))).toBe(false);

    // Click inline inspect icon on mail_delete_all (S2 sensitive_locked)
    const inspectBtn = host.querySelector<HTMLButtonElement>('[data-testid="cap-tool-inspect-mail_delete_all"]')!;
    expect(inspectBtn).not.toBeNull();
    await act(async () => inspectBtn.click());
    await flush();

    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/capabilities/inspect?kind=tool&name=mail_delete_all&scene=main",
        manager: "assistant",
      }),
    );

    const dialog = document.body.querySelector('[data-cap-inspect-drawer="tool"]')!;
    expect(dialog).not.toBeNull();
    expect(dialog.querySelector("[data-inspect-sensitive-locked]")?.textContent).toContain("High-sensitivity lock");
    expect(dialog.querySelector("[data-inspect-breakdown]")).not.toBeNull();
    expect(dialog.querySelector('[data-inspect-legend="description"]')?.textContent).toContain("600 B");
    expect(dialog.querySelector('[data-inspect-legend="schema_description"]')?.textContent).toContain("820 B");
    expect(dialog.querySelector('[data-inspect-legend="schema_structure"]')?.textContent).toContain("610 B");
    expect(dialog.querySelector("[data-inspect-tool-description]")?.textContent).toContain(
      "Full untruncated description for mail_delete_all.",
    );

    // Properties sorted descending by bytes (thread_id 640 B before limit 180 B)
    const propNames = [...dialog.querySelectorAll<HTMLElement>("[data-inspect-prop]")].map(
      (el) => el.dataset.inspectProp,
    );
    expect(propNames).toEqual(["thread_id", "limit"]);
    expect(dialog.querySelector('[data-inspect-prop="thread_id"]')?.textContent).toContain("Required");

    // Raw inputSchema JSON is collapsed by default and expands on click
    const schemaToggle = dialog.querySelector<HTMLButtonElement>('[data-testid="cap-inspect-schema-toggle"]')!;
    expect(schemaToggle.getAttribute("aria-expanded")).toBe("false");
    expect(dialog.querySelector("[data-inspect-schema-code]")).toBeNull();
    await act(async () => schemaToggle.click());
    await flush();
    expect(schemaToggle.getAttribute("aria-expanded")).toBe("true");
    expect(dialog.querySelector("[data-inspect-schema-code]")?.textContent).toContain('"thread_id"');
  });

  it("opens Skill inspection drawer for shared and CLI skills, switches files, toggles view mode, shows truncation & offline notices, and avoids stale races", async () => {
    const slowRef = deferred<Response>();
    let refReqCount = 0;
    const { requests } = installHubFetch({
      onInspect: (params) => {
        if (params.get("scope") === "shared" && params.get("file") === "references/slow.md") {
          refReqCount++;
          return slowRef.promise;
        }
        if (params.get("scope") === "shared" && params.get("file") === "references/big.md") {
          return json({
            kind: "skill",
            name: "persona-builtin",
            scope: "shared",
            source: "builtin",
            status: "ready",
            total_bytes: 400000,
            files: [
              { path: "SKILL.md", size_bytes: 2048 },
              { path: "references/slow.md", size_bytes: 1024 },
              { path: "references/big.md", size_bytes: 396928 },
            ],
            active_file: "references/big.md",
            content: "# Truncated reference\n\nPartial body...",
            content_bytes: 396928,
            truncated: true,
          });
        }
        if (params.get("scope") === "shared") {
          return json({
            kind: "skill",
            name: "persona-builtin",
            scope: "shared",
            source: "builtin",
            status: "ready",
            total_bytes: 400000,
            files: [
              { path: "SKILL.md", size_bytes: 2048 },
              { path: "references/slow.md", size_bytes: 1024 },
              { path: "references/big.md", size_bytes: 396928 },
            ],
            active_file: "SKILL.md",
            content: "# Builtin Skill\n\nMain body.",
            content_bytes: 2048,
            truncated: false,
          });
        }
        if (params.get("scope") === "cli") {
          return json({
            kind: "skill",
            name: params.get("name") || "",
            scope: "cli",
            source: "cli",
            status: "offline",
            status_text: "Mac Studio is offline.",
            total_bytes: 0,
            files: [],
            active_file: "SKILL.md",
            content: "",
            content_bytes: 0,
            truncated: false,
          });
        }
        return undefined;
      },
    });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Open Shared Skill inspect drawer
    const sharedInspectBtn = host.querySelector<HTMLButtonElement>('[data-testid="shared-skill-inspect-persona-builtin"]')!;
    await act(async () => sharedInspectBtn.click());
    await flush();

    const drawer = document.body.querySelector('[data-cap-inspect-drawer="skill"]')!;
    expect(drawer).not.toBeNull();
    expect(drawer.querySelector("[data-inspect-active-file]")?.textContent).toBe("SKILL.md");

    // Trigger slow file load, then immediately switch to references/big.md before slow resolves
    await act(async () => drawer.querySelector<HTMLButtonElement>('[data-inspect-file="references/slow.md"]')!.click());
    await flush(3);
    expect(refReqCount).toBe(1);

    await act(async () => drawer.querySelector<HTMLButtonElement>('[data-inspect-file="references/big.md"]')!.click());
    await flush();
    expect(drawer.querySelector("[data-inspect-active-file]")?.textContent).toBe("references/big.md");
    expect(drawer.querySelector("[data-inspect-truncated-notice]")?.textContent).toContain("256 KiB");

    // Stale slow response resolving afterward must NOT overwrite references/big.md
    slowRef.resolve(
      json({
        kind: "skill",
        name: "persona-builtin",
        scope: "shared",
        source: "builtin",
        status: "ready",
        total_bytes: 400000,
        files: [{ path: "SKILL.md", size_bytes: 2048 }, { path: "references/slow.md", size_bytes: 1024 }],
        active_file: "references/slow.md",
        content: "STALE CONTENT",
        content_bytes: 1024,
        truncated: false,
      }),
    );
    await flush();
    expect(drawer.querySelector("[data-inspect-active-file]")?.textContent).toBe("references/big.md");
    expect(drawer.textContent).not.toContain("STALE CONTENT");

    // Toggle to Source view
    await act(async () => drawer.querySelector<HTMLButtonElement>('[data-inspect-view="source"]')!.click());
    await flush();
    expect(drawer.querySelector("[data-inspect-source]")?.textContent).toContain("# Truncated reference");

    // Close drawer, then inspect a CLI skill (passing machine_id & launcher) and verify offline status_text
    await act(async () => document.body.querySelector<HTMLButtonElement>('[data-testid="cap-inspect-close"]')!.click());
    await flush();

    const cliInspectBtn = host.querySelector<HTMLButtonElement>('[data-testid="cli-skill-inspect-frontend-motion"]')!;
    await act(async () => cliInspectBtn.click());
    await flush();
    expect(requests).toContainEqual(
      expect.objectContaining({
        method: "GET",
        path: "/api/v1/assistant/capabilities/inspect?kind=skill&name=frontend-motion&scope=cli&machine_id=mac-studio&launcher=agy",
        manager: "assistant",
      }),
    );
    const cliDrawer = document.body.querySelector('[data-cap-inspect-drawer="skill"]')!;
    expect(cliDrawer.querySelector('[data-inspect-skill-status="offline"]')?.textContent).toContain("Mac Studio is offline.");
  });

  it("shows a calm upgrade notice in the inspect drawer when an older hub returns 404/501", async () => {
    installHubFetch({ legacy404: true });
    history.replaceState(null, "", "/settings?tab=skills");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const sharedInspectBtn = host.querySelector<HTMLButtonElement>('[data-testid="shared-skill-inspect-persona-builtin"]')!;
    await act(async () => sharedInspectBtn.click());
    await flush();

    const unsupported = document.body.querySelector("[data-inspect-unsupported]");
    expect(unsupported).not.toBeNull();
    expect(unsupported?.textContent).toContain("does not support viewing full content yet");
  });

  it("jumps from extension MCP rows to each manager's own five-section detail page without cross-manager leakage", async () => {
    const extByManager: Record<string, Array<{ id: string; manager: string; enabled: boolean; status: string }>> = {
      assistant: [{ id: "search-pack", manager: "assistant", enabled: true, status: "running" }],
      work: [{ id: "search-pack", manager: "work", enabled: true, status: "running" }],
    };
    const { requests } = installHubFetch({
      onExtensions: (mgr) => json({ extensions: extByManager[mgr ?? "assistant"] ?? [] }),
    });

    for (const mgr of ["assistant", "work"] as const) {
      history.replaceState(null, "", `/settings?tab=skills&manager=${mgr}`);
      await act(async () => {
        root.render(
          <Suspense fallback={null}>
            <SettingsV2Shell key={mgr} onToggleSidebar={() => {}} />
          </Suspense>,
        );
      });
      await flush();

      await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="cap-tab-mcp"]')!.click());
      await flush();

      const jumpBtn = host.querySelector<HTMLButtonElement>('[data-testid="cap-mcp-open-ext-ext-search"]');
      expect(jumpBtn).not.toBeNull();
      expect(jumpBtn?.getAttribute("data-extension-jump-manager")).toBe(mgr);
      expect(jumpBtn?.getAttribute("data-extension-jump-id")).toBe("search-pack");
      expect(jumpBtn?.textContent).toContain("Manage in extension");

      await act(async () => jumpBtn!.click());
      await flush();

      const q = new URLSearchParams(location.search);
      expect(q.get("tab")).toBe("integrations");
      expect(q.get("manager")).toBe(mgr);
      expect(q.get("integration")).toBe(`ext:search-pack@${mgr}`);
    }

    expect(requests).toContainEqual(expect.objectContaining({ method: "GET", manager: "assistant", path: expect.stringMatching(/\/(extensions|plugins)$/) }));
    expect(requests).toContainEqual(expect.objectContaining({ method: "GET", manager: "work", path: expect.stringMatching(/\/(extensions|plugins)$/) }));
  });

  it("retracts extension MCP jump entries on disable, uninstall, srv.enabled=false, or unavailable catalog while preserving row state", async () => {
    let extRows: Array<{ id: string; manager: string; enabled: boolean; status: string }> = [
      { id: "search-pack", manager: "assistant", enabled: true, status: "running" },
    ];
    let extStatus = 200;
    installHubFetch({
      onExtensions: () => (extStatus === 200 ? json({ extensions: extRows }) : json({ error: "not found" }, extStatus)),
    });

    history.replaceState(null, "", "/settings?tab=skills");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="cap-tab-mcp"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="cap-mcp-open-ext-ext-search"]')).not.toBeNull();

    // Disable extension -> jump entry auto-retracts while MCP row & pin controls stay intact
    extRows = [{ id: "search-pack", manager: "assistant", enabled: false, status: "disabled" }];
    await act(async () => {
      window.dispatchEvent(new Event(EXTENSIONS_CHANGED));
    });
    await flush();
    expect(host.querySelector('[data-testid="cap-mcp-open-ext-ext-search"]')).toBeNull();
    expect(host.querySelector('[data-cap-mcp-row="ext-search"]')).not.toBeNull();
    expect(host.querySelector('[data-cap-pin-control="ext-search"]')).not.toBeNull();

    // Uninstall extension -> still retracted, row stays readable
    extRows = [];
    await act(async () => {
      window.dispatchEvent(new Event(EXTENSIONS_CHANGED));
    });
    await flush();
    expect(host.querySelector('[data-testid="cap-mcp-open-ext-ext-search"]')).toBeNull();
    expect(host.querySelector('[data-cap-mcp-row="ext-search"]')).not.toBeNull();

    // Older hub returning 404 on extensions catalog -> degrades cleanly without dead button
    extStatus = 404;
    await act(async () => {
      window.dispatchEvent(new Event(EXTENSIONS_CHANGED));
    });
    await flush();
    expect(host.querySelector('[data-testid="cap-mcp-open-ext-ext-search"]')).toBeNull();
    expect(host.querySelector('[data-cap-mcp-row="ext-search"]')).not.toBeNull();

    // srv.enabled === false hides jump entry even when extension catalog still reports enabled
    extStatus = 200;
    extRows = [{ id: "search-pack", manager: "assistant", enabled: true, status: "running" }];
    installHubFetch({
      extMcpEnabled: false,
      onExtensions: () => json({ extensions: extRows }),
    });
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell key="disabled-srv" onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="cap-tab-mcp"]')!.click());
    await flush();
    expect(host.querySelector('[data-cap-mcp-row="ext-search"]')?.getAttribute("data-disabled")).toBe("true");
    expect(host.querySelector('[data-testid="cap-mcp-open-ext-ext-search"]')).toBeNull();
  });
});
