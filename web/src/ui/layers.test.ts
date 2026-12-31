// The web's modal layers (docs/design/DESIGN_SYSTEM.md 2.6, "Web layers", #51485): the full-screen layout workbench sits
// under the dialogs and sheets it opens, which sit under menus.
import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const read = (rel: string) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), "utf8");
const cssZ = (css: string, selector: string) => {
  const at = css.indexOf(selector);
  expect(at, selector).toBeGreaterThanOrEqual(0);
  return Number(css.slice(at).match(/z-index:\s*(\d+)/)![1]);
};

describe("web layers", () => {
  const dialog = Number(read("./atoms.tsx").match(/className="fixed inset-0 z-(\d+) flex items-start justify-center/)![1]);
  const workbench = cssZ(read("../views/settings-v2/layout-workbench/styles/shell.css"), '.uil-root[data-uil-fullscreen="true"]');
  const sheetCss = read("../views/extensions/ExtensionSheet.css");
  const sheet = cssZ(sheetCss, ".ext-sheet-backdrop");

  it("keeps the full-screen workbench above the sidebar drawer and under a Dialog and an extension sheet", () => {
    expect(dialog).toBe(40);
    expect(workbench).toBeGreaterThan(30);
    expect(workbench).toBeLessThan(dialog);
    expect(workbench).toBeLessThan(sheet);
  });

  it("puts an extension sheet on the Dialog's layer, isolated, with 13 px body copy", () => {
    expect(sheet).toBe(dialog);
    const backdrop = sheetCss.slice(sheetCss.indexOf(".ext-sheet-backdrop {"), sheetCss.indexOf("}", sheetCss.indexOf(".ext-sheet-backdrop {")));
    expect(backdrop).toContain("isolation: isolate");
    const panel = sheetCss.slice(sheetCss.indexOf(".ext-sheet-panel {"), sheetCss.indexOf("}", sheetCss.indexOf(".ext-sheet-panel {")));
    expect(panel).toContain("font-size: var(--text-meta)");
  });
});
