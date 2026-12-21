// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../../../../lib/ui-placements-client";
import {
  uIPlacementEntryVariantID, uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision,
  uIPlacementScope, uIPlacementSlotID, type UIPlacementBucket,
} from "../../../../../lib/ui-placements-wire";
import { resolveComposerLayout } from "../../../../chat/composer-layout/resolve";
import { createWorkbenchProjection, selectFeedDomains, withNavigationPreferences } from "../../projection";
import { ChatScene } from "./ChatScene";

it.each(["regular", "compact"] as const)("uses the runtime's negotiated %s docks and remembers hidden slots", (factor) => {
  const scope = uIPlacementScope(`web:${factor}`);
  const region_id = uIPlacementRegionID("core/composer.actions");
  const inside = uIPlacementSlotID("in-composer");
  const bottom = uIPlacementSlotID("bottom-bar");
  const meter = uIPlacementID("core/composer.context-meter");
  const ring = uIPlacementEntryVariantID("ring");
  const binding = { hosts: ["web"] };
  const sheet: UIPlacementBucket[] = [{ scope, region_id, entries: [
    { id: uIPlacementID("core/composer.model"), binding, visibility: "pinned", slot: bottom, variant: uIPlacementEntryVariantID("compact") },
    { id: meter, binding, visibility: "pinned", slot: inside, variant: ring },
    { id: uIPlacementID("core/composer.status-source"), binding, visibility: "hidden", slot: inside },
    { id: uIPlacementID("core/composer.status-quota"), binding, visibility: "more", slot: bottom },
  ] }];
  const choice = { scope, region_id, id: meter, slots: [inside, bottom], variants: [ring] };
  const source: PublicPlacements = {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("revision"), baseline: sheet, overrides: [],
    },
    effective: sheet,
    recommendation: { digest: "catalog", baseline: sheet, entry_choices: [choice] },
  };
  const { regionsById, resolvedRegions } = withNavigationPreferences(createWorkbenchProjection(source)(scope, factor), [], false);
  const actions = regionsById.get(region_id)!;
  expect(actions.composerLayout).toEqual(resolveComposerLayout(source, factor));
  expect(actions.items.find(({ item }) => item.id === meter)?.entryChoices).toEqual(choice);
  expect(regionsById.get("core/composer.status-bar")!.items).toEqual([]);
  expect(selectFeedDomains(resolvedRegions, "all").flatMap(({ regions }) => regions.map(({ region }) => region.id)))
    .not.toContain("core/composer.status-bar");
  const scene = document.createElement("div");
  scene.innerHTML = renderToStaticMarkup(<ChatScene formFactor={factor} chatLogicalWidth={factor === "regular" ? 820 : 360}
    regionsById={regionsById} activeRegionId={region_id} focusedItemId={null} showHidden
    onSelectZone={vi.fn()} onSelectItem={vi.fn()} />);
  const bar = scene.querySelector('[data-testid="uil-preview-composer-status-bar"]')!;
  expect(bar.querySelector('[data-ui-placement="core/composer.model"]')).not.toBeNull();
  expect(bar.querySelector("[data-pill-effort]")).toBeNull();
  expect(scene.querySelector('[data-context-variant="ring"]')).not.toBeNull();
  expect(scene.querySelector('[data-ui-ghost="true"][data-ui-placement="core/composer.status-source"]')).not.toBeNull();
  expect(bar.querySelector('[data-context-variant], [data-ui-ghost="true"]')).toBeNull();
  expect(scene.querySelector('[data-ui-placement="core/composer.status-quota"]')).toBeNull();
});

it("renders core/message.background-activity 1:1 folded (hidden) and expanded (pinned) previews and wires direct click toggle (#36137)", async () => {
  const { act } = await import("react");
  const { createRoot } = await import("react-dom/client");
  const { initI18n, t } = await import("../../../../../i18n");
  const scope = uIPlacementScope("web:regular");
  const region_id = uIPlacementRegionID("core/message.process-blocks");
  const bgId = uIPlacementID("core/message.background-activity");
  const binding = { hosts: ["web"] };
  const buildRegions = (visibility: "hidden" | "pinned") => {
    const sheet: UIPlacementBucket[] = [{
      scope,
      region_id,
      entries: [
        { id: bgId, binding, visibility },
        { id: uIPlacementID("core/message.thinking-block"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.work-steps"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.answer-body"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.turn-sources"), binding, visibility: "pinned" },
        { id: uIPlacementID("core/message.turn-changes"), binding, visibility: "pinned" },
      ],
    }];
    const source: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("rev-bg"),
        baseline: sheet,
        overrides: [],
      },
      effective: sheet,
      recommendation: { digest: "catalog", baseline: sheet },
    };
    return withNavigationPreferences(createWorkbenchProjection(source)(scope, "regular"), [], false).regionsById;
  };

  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const onSelectItem = vi.fn();
  try {
    for (const lang of ["zh-Hans", "en", "ja"] as const) {
      await initI18n(lang);
      await act(async () => {
        root.render(
          <ChatScene
            formFactor="regular"
            chatLogicalWidth={820}
            regionsById={buildRegions("hidden")}
            activeRegionId={region_id}
            focusedItemId={null}
            showHidden={false}
            onSelectZone={vi.fn()}
            onSelectItem={onSelectItem}
          />,
        );
      });
      const foldedBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-preview-background-activity"]')!;
      expect(foldedBtn, lang).not.toBeNull();
      expect(foldedBtn.dataset.bgActivityState).toBe("folded");
      expect(foldedBtn.getAttribute("aria-pressed")).toBe("false");
      expect(foldedBtn.textContent).toContain(t("settings-ui-layout.sample_bg_folded_summary"));
      expect(foldedBtn.textContent).toContain(t("settings-ui-layout.vis_background_hidden"));
      expect(host.querySelector('[data-testid="uil-preview-background-activity-expanded"]')).toBeNull();

      await act(async () => { foldedBtn.click(); });
      expect(onSelectItem).toHaveBeenLastCalledWith("core/message.process-blocks", "core/message.background-activity", foldedBtn);

      await act(async () => {
        root.render(
          <ChatScene
            formFactor="regular"
            chatLogicalWidth={820}
            regionsById={buildRegions("pinned")}
            activeRegionId={region_id}
            focusedItemId={null}
            showHidden={false}
            onSelectZone={vi.fn()}
            onSelectItem={onSelectItem}
          />,
        );
      });
      const expandedBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-preview-background-activity"]')!;
      expect(expandedBtn.dataset.bgActivityState).toBe("expanded");
      expect(expandedBtn.getAttribute("aria-pressed")).toBe("true");
      expect(expandedBtn.textContent).toContain(t("settings-ui-layout.vis_background_pinned"));
      const expandedBody = host.querySelector('[data-testid="uil-preview-background-activity-expanded"]')!;
      expect(expandedBody).not.toBeNull();
      expect(expandedBody.textContent).toContain(t("settings-ui-layout.sample_bg_supervision_role"));
      expect(expandedBody.textContent).toContain(t("settings-ui-layout.sample_bg_dispatch_row"));
      expect(expandedBody.textContent).toContain(t("settings-ui-layout.sample_bg_settled_row"));

      await act(async () => { expandedBtn.click(); });
      expect(onSelectItem).toHaveBeenLastCalledWith("core/message.process-blocks", "core/message.background-activity", expandedBtn);
    }
  } finally {
    act(() => root.unmount());
    host.remove();
    await initI18n("zh-Hans");
  }
});
