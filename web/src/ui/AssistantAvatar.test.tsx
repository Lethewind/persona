import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { AssistantAvatar } from "./AssistantAvatar";

const draw = (props: Partial<Parameters<typeof AssistantAvatar>[0]>) =>
  renderToStaticMarkup(<AssistantAvatar id="m-1" name="Work" isDefault={false} size={28} {...props} />);

// #51485: one mark on a small face; the waiting mark sits just outside the rim, cut out of the surface
describe("assistant avatar marks", () => {
  it("draws the waiting mark outside the rim, ringed in the surface's color", () => {
    const html = draw({ waiting: true, ring: "ring-surface" });
    expect(html).toMatch(/data-avatar-waiting="true" class="absolute -top-0\.5 -right-0\.5 rounded-full bg-status-needs ring-2 ring-surface"/);
  });

  it("lets the waiting mark take the green online dot's place", () => {
    const html = draw({ status: "green", waiting: true });
    expect(html).toContain("data-avatar-waiting");
    expect(html).not.toContain("data-avatar-status");
  });

  it("keeps an offline or installing dot beside the waiting mark, and the green dot alone", () => {
    expect(draw({ status: "grey", waiting: true })).toContain('data-avatar-status="grey"');
    expect(draw({ status: "accent", waiting: true })).toContain('data-avatar-status="accent"');
    expect(draw({ status: "green" })).toContain('data-avatar-status="green"');
  });
});
