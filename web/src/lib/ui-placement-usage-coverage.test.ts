// @vitest-environment jsdom
import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { installPlacementCounter, type UIPlacementUsageSurface } from "./ui-placement-activation";
import { WEB_UI_PLACEMENT_REGISTRY } from "./ui-placements-registry";
import type { Session } from "./types";
import { agentRowMenuItems } from "../views/AgentRowMenu";
import { AGENT_ROW_MENU_KEY_TO_ID } from "../views/agents/agent-row-menu-placements";
import { headerOverflowPlacementBinding, headerOverflowPlacementIDForKey } from "../views/chat/fixed-chat-placements";
import { placementIDForConversationMenuKey } from "../views/sidebar-conversation-menu-placements";

const REPO_ROOT = resolve(process.cwd(), "..");

function registryEntriesFor(regionId: string): string[] {
  for (const regions of Object.values(WEB_UI_PLACEMENT_REGISTRY)) {
    for (const region of regions) {
      if (region.id === regionId && "entries" in region && region.entries) {
        return region.entries.map((entry) => (typeof entry === "string" ? entry : entry.id));
      }
    }
  }
  throw new Error(`Region not found in WEB_UI_PLACEMENT_REGISTRY: ${regionId}`);
}

function walkFiles(dir: string): string[] {
  const out: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) out.push(...walkFiles(full));
    else if (/\.(ts|tsx)$/.test(entry.name) && !entry.name.endsWith(".test.ts") && !entry.name.endsWith(".test.tsx")) {
      out.push(full);
    }
  }
  return out;
}

/**
 * Explicit coverage classification for every entry in the core controlled regions covered by Slice B (#40301 PR 2).
 * Every registry entry must be listed as bound, displayOnly, or deferred so new controls never silently skip usage
 * accounting when added to the placement registry.
 */
const CORE_REGION_CLASSIFICATION: Record<
  string,
  { bound: readonly string[]; displayOnly: readonly string[]; deferred: readonly string[] }
> = {
  "core/conversation.header": {
    bound: [
      "core/conversation.tasks",
      "core/conversation.locate-in-sidebar",
      "core/conversation.session-overview",
      "core/conversation.files",
      "core/conversation.new-chat",
      "core/conversation.share",
      "core/conversation.find",
      "core/conversation.knowledge",
      "core/conversation.ask-on-side",
      "core/conversation.rename",
      "core/conversation.auto-rename",
      "core/conversation.export",
      "core/conversation.archive",
      "core/conversation.terminal",
      "core/conversation.compact",
      "core/conversation.new-segment",
      "core/conversation.clear",
      "core/conversation.new-main",
      "core/conversation.pin",
      "core/conversation.group",
      "core/conversation.mute",
      "core/conversation.git",
      "core/conversation.review-changes",
      "core/conversation.copy-session-id",
      "core/conversation.delete",
      "core/conversation.move-direction",
      "core/conversation.background-activity",
      "core/conversation.direction-handoff",
      "core/conversation.chat-width",
      "core/conversation.bot-chats",
      "core/conversation.rewind-list",
      "core/conversation.extension-panels",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/conversation.header-actions": {
    bound: [
      "core/conversation.team",
      "core/conversation.screen",
      "core/conversation.open-spatial",
      "core/conversation.terminal-switch",
    ],
    displayOnly: [],
    deferred: [
      "core/conversation.takeover-button",
      "core/conversation.space-actions",
      "core/conversation.module-actions",
      "core/conversation.panel-open-page",
      "core/conversation.panel-beside",
      "core/conversation.panel-lead",
    ],
  },
  "core/conversation.header-overflow": {
    bound: Object.keys(headerOverflowPlacementBinding.entries),
    displayOnly: [],
    deferred: [],
  },
  "core/message.footer": {
    bound: [
      "core/message.copy",
      "core/message.fork",
      "core/message.quote",
      "core/message.translate",
      "core/message.turn-usage",
      "core/message.pin",
      "core/message.forward",
      "core/message.share-image",
      "core/message.star",
      "core/message.save-as-prompt",
      "core/message.edit",
      "core/message.select-text",
      "core/message.scroll-to-top",
      "core/message.use-as-context",
      "core/message.rewind-conversation",
      "core/message.rewind-code",
      "core/message.rewind-fork",
      "core/message.add-to-outline",
      "core/message.react",
      "core/message.delete",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/message.more": {
    bound: [
      "core/message.read-side-threads",
      "core/message.send-to-parent",
      "core/message.promote-side-question",
      "core/message.publish-review",
      "core/message.pick-for-forward",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/message.selection-toolbar": {
    bound: [
      "core/message.selection-copy",
      "core/message.selection-share",
      "core/message.selection-translate",
      "core/message.selection-ask-on-side",
      "core/message.selection-add-image",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/composer.actions": {
    bound: [
      "core/composer.open-attachments",
      "core/composer.model",
      "module/voice/dictation",
      "core/composer.context-meter",
      "core/composer.attach-local",
      "core/composer.attach-plan",
      "core/composer.reference-file",
      "core/composer.reference-session",
      "core/composer.reference-skill",
      "core/composer.permission-mode",
      "core/composer.follow-up-mode",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/composer.status-bar": {
    bound: [
      "core/composer.status-workspace",
      "core/composer.status-quota",
    ],
    displayOnly: [
      "core/composer.status-source",
    ],
    deferred: [],
  },
  "core/composer.draft-tools": {
    bound: ["core/composer.draft-preview"],
    displayOnly: [],
    deferred: [],
  },
  "core/composer.trailing-actions": {
    bound: ["module/voice/call", "core/composer.quota-ring"],
    displayOnly: [],
    deferred: [],
  },
  "core/composer.attachments-menu": {
    bound: [
      "core/composer.reference-workspace",
      "core/composer.reference-repository",
      "core/composer.reference-role",
      "core/composer.reference-direction",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/navigation.sidebar-header": {
    bound: [
      "core/navigation.search-chats",
      "core/navigation.open-split",
      "core/navigation.theme",
      "core/navigation.fullscreen",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/navigation.sidebar-conversations": {
    bound: [
      "core/navigation.conversation-display",
      "core/navigation.conversation-create",
      "core/navigation.conversation-view-all",
      "core/navigation.conversation-create-direction",
    ],
    displayOnly: [
      "core/navigation.conversation-status-counts",
      "core/navigation.conversation-hover-card",
      "core/navigation.conversation-pinned-section",
      "core/navigation.conversation-tag-groups",
      "core/navigation.conversation-waiting-section",
      "core/navigation.conversation-recent-section",
      "core/navigation.conversation-direction-todos",
      "core/navigation.conversation-direction-details",
      "core/navigation.conversation-direction-todo-tree",
      "core/navigation.conversation-row-todo-tag",
      "core/navigation.conversation-row-machine",
      "core/navigation.conversation-row-origin",
      "core/navigation.conversation-row-timestamp",
      "core/navigation.conversation-row-secondary-hints",
      "core/navigation.conversation-row-direction-badge",
    ],
    deferred: [],
  },
  "core/navigation.sidebar-conversation-menu": {
    bound: [
      "core/navigation.conversation-group",
      "core/navigation.conversation-mark-read",
      "core/navigation.conversation-compact",
      "core/navigation.conversation-clear",
      "core/navigation.conversation-new-main",
      "core/navigation.conversation-move-direction",
      "core/navigation.conversation-rename",
      "core/navigation.conversation-archive",
      "core/navigation.conversation-copy-id",
      "core/navigation.conversation-delete",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/navigation.sidebar-agents": {
    bound: [
      "core/navigation.sidebar-agents-pinned-chip",
      "core/navigation.sidebar-agents-display",
      "core/navigation.sidebar-agents-add",
      "core/navigation.sidebar-history",
      "core/navigation.sidebar-terminal",
      "core/navigation.sidebar-agents-archives",
      "core/navigation.sidebar-agents-mark-all-seen",
      "core/navigation.sidebar-agents-hidden",
    ],
    displayOnly: [
      "core/navigation.sidebar-agents-section",
      "core/navigation.sidebar-agents-counts",
      "core/navigation.sidebar-agents-snoozed",
    ],
    deferred: [],
  },
  "core/navigation.sidebar-footer": {
    bound: [
      "core/navigation.sidebar-spaces",
      "core/navigation.sidebar-usage",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/navigation.mobile-tab-bar": {
    bound: [
      "core/navigation.phone-messages",
      "core/navigation.phone-external-chats",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/agents.row-menu": {
    bound: [
      "core/agents.row-seen",
      "core/agents.row-promote-unread",
      "core/agents.row-attach",
      "core/agents.row-open-spatial",
      "core/agents.row-open-split",
      "core/agents.row-pin",
      "core/agents.row-select",
      "core/agents.row-rename",
      "core/agents.row-mute",
      "core/agents.row-snooze",
      "core/agents.row-hand-off",
      "core/agents.row-link-todo",
      "core/agents.row-unlink-todo",
      "core/agents.row-move-direction",
      "core/agents.row-copy-folder",
      "core/agents.row-copy-resume",
      "core/agents.row-archive",
      "core/agents.row-close",
      "core/agents.row-delete",
    ],
    displayOnly: [],
    deferred: [],
  },
  "core/schedules.automation-toolbar": {
    bound: [
      "core/schedules.new-routine",
      "core/schedules.run-routine",
      "core/schedules.skip-next",
      "core/schedules.edit-routine",
      "core/schedules.delete-routine",
      "core/schedules.remove-watch",
      "core/schedules.refresh-subscriptions",
      "core/schedules.filter-sources",
      "core/schedules.usage-task-outcomes",
    ],
    displayOnly: [],
    deferred: [],
  },
};

afterEach(() => {
  installPlacementCounter(undefined);
});

describe("UI placement usage coverage derived from WEB_UI_PLACEMENT_REGISTRY", () => {
  it("explicitly classifies every entry in all covered core regions without gaps or stale IDs", () => {
    for (const [regionId, spec] of Object.entries(CORE_REGION_CLASSIFICATION)) {
      const registered = registryEntriesFor(regionId);
      const classified = [...spec.bound, ...spec.displayOnly, ...spec.deferred];
      expect(new Set(classified).size, `duplicate entries in ${regionId}`).toBe(classified.length);
      expect([...classified].sort(), `coverage drift in ${regionId}`).toEqual([...registered].sort());
    }
  });

  it("never records placement usage inside layout workbench preview components", () => {
    const workbenchFiles = walkFiles(join(REPO_ROOT, "web/src/views/settings-v2/layout-workbench"));
    expect(workbenchFiles.length).toBeGreaterThan(0);
    for (const file of workbenchFiles) {
      const content = readFileSync(file, "utf8");
      expect(content, `${file} must not record usage`).not.toMatch(/\b(recordPlacementUse|placementAction|placementMenuItem|countUse|withUse)\b/);
    }
  });

  it("has globally unique entry IDs across WEB_UI_PLACEMENT_REGISTRY so lazy region resolution is unambiguous", () => {
    const seen = new Map<string, string>();
    for (const regions of Object.values(WEB_UI_PLACEMENT_REGISTRY)) {
      for (const region of regions) {
        if (!("entries" in region) || !region.entries) continue;
        for (const entry of region.entries) {
          const id = typeof entry === "string" ? entry : entry.id;
          expect(seen.has(id), `duplicate entry ID ${id} in ${region.id} and ${seen.get(id)}`).toBe(false);
          seen.set(id, region.id);
        }
      }
    }
    expect(seen.size).toBeGreaterThan(100);
  });

  it("maps every header overflow key and sidebar conversation menu key back to its placement ID", () => {
    for (const [id, entry] of Object.entries(headerOverflowPlacementBinding.entries)) {
      const key = typeof entry === "string" ? id.slice("core/conversation.".length) : entry.key;
      expect(headerOverflowPlacementIDForKey(key)).toBe(id);
    }

    const menuKeyExpectations: Record<string, string> = {
      "group-new": "core/navigation.conversation-group",
      "group-move": "core/navigation.conversation-group",
      "group-out": "core/navigation.conversation-group",
      "mark-read": "core/navigation.conversation-mark-read",
      compact: "core/navigation.conversation-compact",
      clear: "core/navigation.conversation-clear",
      newmain: "core/navigation.conversation-new-main",
      "move-to-direction": "core/navigation.conversation-move-direction",
      rename: "core/navigation.conversation-rename",
      archive: "core/navigation.conversation-archive",
      copy: "core/navigation.conversation-copy-id",
      delete: "core/navigation.conversation-delete",
    };
    for (const [key, id] of Object.entries(menuKeyExpectations)) {
      expect(placementIDForConversationMenuKey(key)).toBe(id);
    }
  });

  it("counts accepted AgentRowMenu placements once with exact entry ID and skips host-protected items", () => {
    const seen: Array<{ form: string | undefined; region: string; id: string; surface: UIPlacementUsageSurface }> = [];
    installPlacementCounter((form, region, id, surface) => {
      seen.push({ form, region, id, surface });
    });

    const session = {
      session_id: "sess-1",
      machine_id: "mach-1",
      title: "Agent 1",
      status: "working",
      cwd: "/workspace/demo",
      engine: "claude",
      unread: 1,
      todo_id: "todo-1",
    } as unknown as Session;

    const items = agentRowMenuItems(session, {
      pinned: false,
      muted: false,
      onRename: vi.fn(),
      onDelete: vi.fn(),
      onLinkTodo: vi.fn(),
      onCopy: vi.fn(),
      onInterrupt: vi.fn(),
      onMarkSeen: vi.fn(),
      formFactor: "compact",
    });

    // Host-protected interrupt/stop must NOT count as a placement usage event.
    const stopItem = items.find((item) => item.key === "stop");
    expect(stopItem).toBeDefined();
    stopItem!.onSelect();
    expect(seen).toHaveLength(0);

    // Every rendered item whose key maps into AGENT_ROW_MENU_KEY_TO_ID must count once on overflow.
    const mappedRendered = items.filter((item) => item.key in AGENT_ROW_MENU_KEY_TO_ID);
    expect(mappedRendered.length).toBeGreaterThanOrEqual(5);

    for (const key of ["pin", "rename", "mute", "cwd"] as const) {
      const item = items.find((entry) => entry.key === key);
      expect(item, `expected rendered AgentRowMenu item ${key}`).toBeDefined();
      seen.length = 0;
      item!.onSelect();
      expect(seen).toEqual([
        {
          form: "compact",
          region: "core/agents.row-menu",
          id: AGENT_ROW_MENU_KEY_TO_ID[key],
          surface: "direct",
        },
      ]);
    }
  });
});
