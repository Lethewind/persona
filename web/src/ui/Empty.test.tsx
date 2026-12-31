import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { Empty } from "./Empty";

const read = (rel: string) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), "utf8");

describe("the shared empty state", () => {
  it("draws an icon disc over a title, a hint and an action, on named sizes", () => {
    const html = renderToStaticMarkup(<Empty icon="inbox" title="Nothing here" detail="New items show up here." action={<button type="button">Refresh</button>} />);
    expect(html).toMatch(/<span aria-hidden="true" class="mb-1 flex size-10 [^"]*rounded-full bg-field/);
    expect(html).toMatch(/<div class="text-body font-medium text-ink">Nothing here<\/div>/);
    expect(html).toMatch(/class="max-w-80 text-label [^"]*">New items show up here\.<\/div>/);
    expect(html).toContain('<div class="mt-2"><button type="button">Refresh</button></div>');
    expect(html).toMatch(/class="flex flex-col items-center justify-center gap-2 text-center flex-1 px-6 py-12"/);
  });

  it("takes a panel's sizing in place of its own, a role and the caller's data hooks", () => {
    const html = renderToStaticMarkup(<Empty icon="chat" title="Pick one" className="h-full p-6" role="status" data-graph-empty="" />);
    expect(html).toMatch(/^<div data-graph-empty="" role="status" data-empty="" class="flex flex-col items-center justify-center gap-2 text-center h-full p-6"/);
    expect(html).not.toContain("py-12");
    expect(html).not.toContain("max-w-80");
  });

  // #51485: these views drew their own copy of it; they use the shared one now
  it.each([
    "../views/TodoRequestGraph.tsx",
    "../views/inbox/InboxDetail.tsx",
    "../views/inbox/LarkThread.tsx",
    "../views/messages/Messages.tsx",
    "../views/chat/BackgroundPanel.tsx",
    "../views/session/ChangesPanel.tsx",
  ])("%s draws the shared empty state", (rel) => {
    const src = read(rel);
    expect(src).toMatch(/import \{ Empty \} from "(?:\.\.\/)+ui\/Empty";/);
    expect(src).toMatch(/<Empty\s/);
    // no hand-rolled icon disc beside it
    expect(src).not.toMatch(/flex size-(?:9|10) items-center justify-center rounded-(?:full|control) bg-(?:field|canvas) text-ink-3/);
  });
});
