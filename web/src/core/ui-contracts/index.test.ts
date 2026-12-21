import { expect, expectTypeOf, it } from "vitest";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementBucket,
} from "../../lib/ui-placements-wire";
import { shellProjection, type ShellContribution, type ShellHost } from "./index";

const banner = {
  role: "banner", region: "core/conversation.chrome", id: "core/conversation.queue-strip",
} as const satisfies ShellContribution;

it("pairs contributions with the host role and the region's bound IDs", () => {
  expectTypeOf({ ...banner, role: "message-action" } as const).not.toExtend<ShellContribution>();
  expectTypeOf({ ...banner, id: "core/message.copy" } as const).not.toExtend<ShellContribution>();
  expectTypeOf({
    role: "row-decoration", region: "core/navigation.sidebar-conversations", id: "core/navigation.conversation-create",
  } as const).not.toExtend<ShellContribution>();
  expectTypeOf({ role: "composer", region: "core/composer.actions", id: "core/composer.model" } as const).toExtend<ShellContribution>();
  expectTypeOf({ role: "composer", region: "core/composer.attachments-menu", id: "core/composer.reference-role" } as const).toExtend<ShellContribution>();
  expectTypeOf({ role: "status-bar", region: "core/composer.status-bar", id: "core/composer.model" } as const).not.toExtend<ShellContribution>();
  const optional = { role: "module-slot", region: "core/tasks.board-toolbar" } as const satisfies ShellHost;
  expectTypeOf({ ...optional, id: "module/task-workspace/board-mode" } as const).toExtend<ShellContribution>();
  expectTypeOf({ ...optional, id: "module/task-workspace/select-branch" } as const).not.toExtend<ShellContribution>();
  expectTypeOf({ ...optional, id: "module/voice/call" } as const).not.toExtend<ShellContribution>();
  const live = { role: "module-live", region: "core/media.live-call-and-recording" } as const satisfies ShellHost;
  expectTypeOf({ ...live, id: "module/voice/call" } as const).not.toExtend<ShellContribution>();
  const activity = { role: "status-bar", region: "core/conversation.activity-status" } as const satisfies ShellHost;
  expectTypeOf({ ...activity, id: "core/conversation.running-status-bar" } as const).not.toExtend<ShellContribution>();
  const delivery = { role: "composer", region: "core/composer.input-and-delivery" } as const satisfies ShellHost;
  expectTypeOf({ ...delivery, id: "core/composer.model" } as const).not.toExtend<ShellContribution>();
});

it("reads a scoped projection as supplied and only projects locally for older hubs", () => {
  const global: UIPlacementBucket = {
    scope: uIPlacementScope("global"), region_id: uIPlacementRegionID(banner.region),
    entries: [{ id: uIPlacementID(banner.id), visibility: "hidden", binding: { hosts: ["web"] } }],
  };
  const snapshot = {
    layout: {
      owner: { kind: "hub_public" as const, hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("one"), baseline: [global], overrides: [],
    },
    recommendation: { digest: "test", baseline: [global] },
  };
  const effective: UIPlacementBucket = {
    ...global, scope: uIPlacementScope("web:compact"), entries: [{ ...global.entries![0]!, visibility: "pinned" }],
  };
  const current = { ...snapshot, effective: [effective] };
  const projection = shellProjection(current, "compact", banner.region);
  expect(projection).toBe(effective);
  expectTypeOf(projection?.entries?.[0]?.binding?.hosts).toEqualTypeOf<readonly string[] | undefined>();
  expect(shellProjection(current, "regular", banner.region)).toBeUndefined();
  expect(shellProjection(current, "compact", "core/message.footer")).toBeUndefined();
  expect(shellProjection(snapshot, "regular", banner.region)?.entries).toEqual(global.entries);
});
