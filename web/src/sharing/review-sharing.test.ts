// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { clientCompatRefusal, resetClientCompatRefusal, setToken } from "../lib/api";
import { defaultReviewTitle, extractLocalReviewAssets, resolveLocalReviewAssets } from "./review-assets";
import { parse, routePath } from "../lib/router";
import { connectModuleHub, MODULES_FEATURE, registerModule, resetModulesForTest } from "../core/module-host";
import { weeklyReview } from "../modules/weekly-review/module";
import { getState, reset as resetStore, subscribe } from "../lib/store";
import {
  buildSignedInviteURL,
  createReviewInvite,
  createReviewShare,
  listReviewInvites,
  revokeReviewInvite,
  triggerReviewDigest,
  type ReviewInviteSummary,
} from "./review-client";
import { matchReviewSnapshotForFile } from "./review-file-match";
import {
  refreshReviewsUnread,
  resetReviewsUnreadForTest,
  sumUnreadReviewComments,
  useReviewSnapshots,
  useReviewsUnread,
} from "./review-unread";
import ReviewShareDialog from "./ReviewShareDialog";

function jsonResp(data: unknown, status = 200) {
  return new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
}

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  setToken("owner-token-1");
});
afterEach(async () => {
  vi.unstubAllGlobals();
  resetClientCompatRefusal();
  setToken("");
  resetReviewsUnreadForTest();
  await initI18n("zh-Hans");
});

describe("review snapshot assets & owner dialog", () => {
  it("extracts explicit local images/SVGs outside code blocks and derives title", () => {
    const md = [
      "# Architecture Spec",
      "",
      "![diagram](./docs/arch.svg)",
      "[chart](assets/chart.png)",
      "![external](https://example.com/pixel.png)",
      "```md",
      "![ignored](./inside-code.png)",
      "```",
    ].join("\n");

    expect(defaultReviewTitle(md)).toBe("Architecture Spec");
    // The title is words: inline Markdown is taken off, identifiers keep their underscores.
    expect(defaultReviewTitle("Today: **3 things** need you\n\n1. x")).toBe("Today: 3 things need you");
    expect(defaultReviewTitle("# Architecture `v2` [spec](https://example.com)")).toBe("Architecture v2 spec");
    expect(defaultReviewTitle("- *first* item")).toBe("first item");
    expect(defaultReviewTitle("> snake_case_name stays")).toBe("snake_case_name stays");
    expect(extractLocalReviewAssets(md, "/repo")).toEqual([
      { originalRef: "./docs/arch.svg", resolvedPath: "/repo/docs/arch.svg", filename: "arch.svg", mimeType: "image/svg+xml" },
      { originalRef: "assets/chart.png", resolvedPath: "/repo/assets/chart.png", filename: "chart.png", mimeType: "image/png" },
    ]);
  });

  it("resolves local assets via machine download endpoint and rejects unconfirmed publish", async () => {
    const svgBytes = new TextEncoder().encode('<svg xmlns="http://www.w3.org/2000/svg"><circle r="5"/></svg>');
    const fetchMock = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(new Response(svgBytes, { status: 200, headers: { "Content-Type": "image/svg+xml" } }));
    vi.stubGlobal("fetch", fetchMock);

    const resolved = await resolveLocalReviewAssets("![d](./arch.svg)", "mac1", "/repo");
    expect(resolved).toHaveLength(1);
    expect(resolved[0].status).toBe("ready");
    expect(atob(resolved[0].dataBase64)).toContain("<svg");

    vi.stubGlobal("fetch", vi.fn<typeof fetch>().mockResolvedValueOnce(jsonResp({ code: "confirmation_required" }, 400)));
    await expect(
      createReviewShare({ title: "T", markdown: "M", confirmed: false, assets: [] }),
    ).rejects.toMatchObject({ code: "confirmation_required" });
  });

  it("publishes with Publish as the go-ahead (no checkbox) and renders untrusted framing for comments", async () => {
    const fetchMock = vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      if (u.includes("/file/download")) {
        return new Response(new TextEncoder().encode('<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>'), {
          status: 200,
          headers: { "Content-Type": "image/svg+xml" },
        });
      }
      if (u.endsWith("/api/v1/review-shares") && init?.method === "POST") {
        const body = JSON.parse(String(init.body));
        expect(body.confirmed).toBe(true);
        expect(body.assets).toHaveLength(1);
        return jsonResp({
          review: {
            id: "rev-1",
            token_preview: "abcd…wxyz",
            title: body.title,
            has_passcode: false,
            locked: false,
            status: "active",
            expires_at: null,
            revoked_at: null,
            created_at: "2026-12-04T09:00:00Z",
            updated_at: "2026-12-04T09:00:00Z",
            comment_count: 0,
            asset_count: 1,
          },
          public_url: "/r/tok12345678901234567890123",
        }, 201);
      }
      if (u.includes("/api/v1/review-shares?")) {
        return jsonResp({
          reviews: [
            {
              id: "rev-1",
              token_preview: "abcd…wxyz",
              title: "My Proposal",
              has_passcode: false,
              locked: false,
              status: "active",
              expires_at: null,
              revoked_at: null,
              created_at: "2026-12-04T09:00:00Z",
              updated_at: "2026-12-04T09:00:00Z",
              comment_count: 1,
              asset_count: 1,
            },
          ],
        });
      }
      if (u.endsWith("/api/v1/review-shares/rev-1")) {
        return jsonResp({
          review: {
            id: "rev-1",
            token_preview: "abcd…wxyz",
            title: "My Proposal",
            markdown: "# My Proposal",
            has_passcode: false,
            locked: false,
            status: "active",
            expires_at: null,
            revoked_at: null,
            created_at: "2026-12-04T09:00:00Z",
            updated_at: "2026-12-04T09:00:00Z",
            comment_count: 1,
            asset_count: 1,
          },
          assets: [],
          comments: [
            {
              id: "c1",
              parent_id: null,
              section_key: "sec-1",
              author_name: "Visitor",
              body: "Check section 2",
              created_at: "2026-12-04T09:10:00Z",
            },
          ],
        });
      }
      return jsonResp({});
    });
    vi.stubGlobal("fetch", fetchMock);

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    await act(async () => {
      root.render(
        createElement(ReviewShareDialog, {
          draft: { markdown: "# My Proposal\n\n![d](./diagram.svg)", mid: "mac1", sid: "s1", cwd: "/repo" },
          onClose: () => {},
        }),
      );
    });
    for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });

    const allButtons = () => Array.from(document.body.querySelectorAll("button"));
    const submitBtn = () => document.body.querySelector('[data-testid="review-publish"]') as HTMLButtonElement;
    expect(submitBtn()).toBeTruthy();
    expect(submitBtn().textContent).toBe("Publish");
    expect(document.body.querySelector('input[type="checkbox"]')).toBeNull();
    expect(submitBtn().disabled).toBe(false);

    await act(async () => {
      submitBtn().click();
    });
    for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });

    expect(document.body.querySelector("[data-review-share-link]")?.textContent).toContain("/r/tok12345678901234567890123");

    // From the new link to the snapshot's details -> verify untrusted warning note
    const manageBtn = allButtons().find((b) => b.textContent === "Manage invites & comments")!;
    await act(async () => {
      manageBtn.click();
    });
    for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
    expect(document.body.querySelector('[role="note"]')?.textContent).toContain("Untrusted external review input");
    expect(document.body.textContent).toContain("Check section 2");

    await act(async () => root.unmount());
    container.remove();
  });

  it("builds signed invite URLs safely and serializes invite & digest API calls", async () => {
    expect(buildSignedInviteURL("https://hub.example.test/r/tok123", "sig.abc")).toBe(
      "https://hub.example.test/r/tok123?inv=sig.abc",
    );
    expect(buildSignedInviteURL("/r/tok123", "sig.abc")).toBe("/r/tok123?inv=sig.abc");
    expect(buildSignedInviteURL("/r/tok123?inv=old&view=1#sec-2", "a+b/c=")).toBe(
      "/r/tok123?inv=a%2Bb%2Fc%3D&view=1#sec-2",
    );
    expect(buildSignedInviteURL("", "sig.abc")).toBe("");
    expect(buildSignedInviteURL("/r/tok123", "")).toBe("/r/tok123");

    const sampleInvite: ReviewInviteSummary = {
      id: "inv-1",
      snapshot_id: "rev/1",
      reviewer_label: "Alice",
      bypass_passcode: true,
      signed_token: "signed.tok.1",
      status: "active",
      expires_at: null,
      revoked_at: null,
      last_used_at: null,
      created_at: "2026-12-04T10:00:00Z",
    };

    const fetchMock = vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      if (u.endsWith("/api/v1/review-shares/rev%2F1/invites") && init?.method === "POST") {
        expect(JSON.parse(String(init.body))).toEqual({
          reviewer_label: "Alice",
          bypass_passcode: true,
          expires_in_hours: 72,
        });
        return jsonResp({ invite: sampleInvite }, 201);
      }
      if (u.endsWith("/api/v1/review-shares/rev%2F1/invites") && (!init?.method || init.method === "GET")) {
        return jsonResp({ invites: [sampleInvite] });
      }
      if (u.endsWith("/api/v1/review-shares/rev%2F1/invites/inv-1") && init?.method === "DELETE") {
        return jsonResp({
          invite: { ...sampleInvite, status: "revoked", revoked_at: "2026-12-04T10:05:00Z" },
        });
      }
      if (u.endsWith("/api/v1/review-shares/rev%2F1/digest") && init?.method === "POST") {
        return jsonResp({
          digested_count: 2,
          total_comments: 3,
          summary: "- Alice: clarify auth boundary\n- Bob: add rollback note",
          notified: true,
        });
      }
      return jsonResp({}, 404);
    });
    vi.stubGlobal("fetch", fetchMock);

    const created = await createReviewInvite("rev/1", {
      reviewer_label: "Alice",
      bypass_passcode: true,
      expires_in_hours: 72,
    });
    expect(created.invite.id).toBe("inv-1");

    const listed = await listReviewInvites("rev/1");
    expect(listed.invites).toHaveLength(1);

    const revoked = await revokeReviewInvite("rev/1", "inv-1");
    expect(revoked.invite.status).toBe("revoked");

    const digest = await triggerReviewDigest("rev/1");
    expect(digest).toEqual({
      digested_count: 2,
      total_comments: 3,
      summary: "- Alice: clarify auth boundary\n- Bob: add rollback note",
      notified: true,
    });
  });

  it("remembers created URL into detail invites, assembles pasted base URLs, shows quotes/invite badges, and triggers digest", async () => {
    const invitesStore: ReviewInviteSummary[] = [
      {
        id: "inv-existing",
        snapshot_id: "rev-old",
        reviewer_label: "Bob",
        bypass_passcode: false,
        signed_token: "tok.bob",
        status: "active",
        expires_at: null,
        revoked_at: null,
        last_used_at: null,
        created_at: "2026-12-04T09:05:00Z",
      },
    ];

    const fetchMock = vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      if (u.endsWith("/api/v1/review-shares") && init?.method === "POST") {
        return jsonResp({
          review: {
            id: "rev-new",
            token_preview: "new1…9999",
            title: "Fresh Doc",
            has_passcode: true,
            locked: false,
            status: "active",
            expires_at: null,
            revoked_at: null,
            created_at: "2026-12-04T09:00:00Z",
            updated_at: "2026-12-04T09:00:00Z",
            comment_count: 0,
            asset_count: 0,
          },
          public_url: "/r/fresh1234567890",
        }, 201);
      }
      if (u.endsWith("/api/v1/review-shares") && (!init?.method || init.method === "GET")) {
        return jsonResp({
          reviews: [
            {
              id: "rev-old",
              token_preview: "old1…8888",
              title: "Older Proposal",
              has_passcode: true,
              locked: false,
              status: "active",
              expires_at: null,
              revoked_at: null,
              created_at: "2026-12-04T08:00:00Z",
              updated_at: "2026-12-04T08:00:00Z",
              comment_count: 1,
              asset_count: 0,
            },
          ],
        });
      }
      if (u.endsWith("/api/v1/review-shares/rev-new") && (!init?.method || init.method === "GET")) {
        return jsonResp({
          review: {
            id: "rev-new",
            token_preview: "new1…9999",
            title: "Fresh Doc",
            markdown: "# Fresh Doc",
            has_passcode: true,
            locked: false,
            status: "active",
            expires_at: null,
            revoked_at: null,
            created_at: "2026-12-04T09:00:00Z",
            updated_at: "2026-12-04T09:00:00Z",
            comment_count: 0,
            asset_count: 0,
          },
          assets: [],
          comments: [],
          invites: [],
        });
      }
      if (u.endsWith("/api/v1/review-shares/rev-old") && (!init?.method || init.method === "GET")) {
        return jsonResp({
          review: {
            id: "rev-old",
            token_preview: "old1…8888",
            title: "Older Proposal",
            markdown: "# Older Proposal",
            has_passcode: true,
            locked: false,
            status: "active",
            expires_at: null,
            revoked_at: null,
            created_at: "2026-12-04T08:00:00Z",
            updated_at: "2026-12-04T08:00:00Z",
            comment_count: 1,
            asset_count: 0,
          },
          assets: [],
          comments: [
            {
              id: "c-quoted",
              parent_id: null,
              section_key: "sec-auth",
              author_name: "Bob",
              body: "Needs explicit TTL check.",
              quote_text: "tokens expire after 7 days",
              invite_id: "inv-existing",
              invite_label: "Bob",
              created_at: "2026-12-04T09:12:00Z",
            },
          ],
          invites: invitesStore,
        });
      }
      if (u.endsWith("/api/v1/review-shares/rev-old/invites") && init?.method === "POST") {
        const body = JSON.parse(String(init.body));
        const created: ReviewInviteSummary = {
          id: "inv-created",
          snapshot_id: "rev-old",
          reviewer_label: body.reviewer_label,
          bypass_passcode: Boolean(body.bypass_passcode),
          signed_token: "tok.carol",
          status: "active",
          expires_at: null,
          revoked_at: null,
          last_used_at: null,
          created_at: "2026-12-04T10:00:00Z",
        };
        invitesStore.unshift(created);
        return jsonResp({ invite: created }, 201);
      }
      if (u.endsWith("/api/v1/review-shares/rev-old/invites/inv-existing") && init?.method === "DELETE") {
        return jsonResp({
          invite: { ...invitesStore[1], status: "revoked", revoked_at: "2026-12-04T10:01:00Z" },
        });
      }
      if (u.endsWith("/api/v1/review-shares/rev-old/digest") && init?.method === "POST") {
        return jsonResp({
          digested_count: 1,
          total_comments: 1,
          summary: "1 new comment from Bob on sec-auth",
          notified: true,
        });
      }
      return jsonResp({});
    });
    vi.stubGlobal("fetch", fetchMock);

    // 1. Publish flow: created -> manage_invites remembers created URL in detail stage
    const c1 = document.createElement("div");
    document.body.appendChild(c1);
    const r1 = createRoot(c1);
    await act(async () => {
      r1.render(createElement(ReviewShareDialog, { draft: { markdown: "# Fresh Doc" }, onClose: () => {} }));
    });
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
    expect(document.body.querySelector('input[type="checkbox"]')).toBeNull();
    await act(async () => {
      (document.body.querySelector('[data-testid="review-publish"]') as HTMLButtonElement).click();
    });
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
    const manageInvitesBtn = Array.from(document.body.querySelectorAll("button")).find(
      (b) => b.textContent === "Manage invites & comments",
    )!;
    expect(manageInvitesBtn).toBeTruthy();
    await act(async () => {
      manageInvitesBtn.click();
    });
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
    expect(document.body.querySelector("[data-review-known-base-url]")?.textContent).toContain("/r/fresh1234567890");
    await act(async () => r1.unmount());
    c1.remove();

    // 2. Older snapshot manage flow: paste base URL, create/revoke invite, verify quote + invite badge, trigger digest
    const c2 = document.createElement("div");
    document.body.appendChild(c2);
    const r2 = createRoot(c2);
    await act(async () => {
      r2.render(createElement(ReviewShareDialog, { onClose: () => {} }));
    });
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });

    await act(async () => {
      (document.body.querySelector("[data-review-snapshot]") as HTMLButtonElement).click();
    });
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });

    // Without pasted base URL, shows ?inv= param
    expect(document.body.querySelector("[data-review-invite-url]")?.textContent).toBe("?inv=tok.bob");

    // Quote preview, invite badge, and untrusted warning framing
    expect(document.body.querySelector('[role="note"]')?.textContent).toContain("Untrusted external review input");
    expect(document.body.querySelector("[data-review-comment-quote]")?.textContent).toContain("tokens expire after 7 days");
    expect(document.body.querySelector("[data-review-invite-badge]")?.textContent).toContain("Bob");

    // Paste base review link -> full URL assembled
    const baseInput = document.body.querySelector('input[placeholder*="Paste /r/"]') as HTMLInputElement;
    const setInputValue = (el: HTMLInputElement, val: string) => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(el, val);
      el.dispatchEvent(new Event("input", { bubbles: true }));
    };
    await act(async () => {
      setInputValue(baseInput, "https://hub.example.test/r/older999");
    });
    expect(document.body.querySelector("[data-review-invite-url]")?.textContent).toBe(
      "https://hub.example.test/r/older999?inv=tok.bob",
    );

    // Create new invite with passcode bypass toggled on
    const labelInput = document.body.querySelector('input[placeholder*="Alice"]') as HTMLInputElement;
    await act(async () => {
      setInputValue(labelInput, "Carol (Security)");
    });
    const bypassSwitch = document.body.querySelector('button[role="switch"][aria-label="Bypass snapshot passcode"]') as HTMLButtonElement;
    await act(async () => {
      bypassSwitch.click();
    });
    await act(async () => {
      Array.from(document.body.querySelectorAll("button")).find((b) => b.textContent === "Create invite")!.click();
    });
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
    expect(document.body.querySelector('[data-review-invite-id="inv-created"] [data-review-invite-url]')?.textContent).toBe(
      "https://hub.example.test/r/older999?inv=tok.carol",
    );

    // Revoke existing invite
    const revokeBtns = Array.from(
      document.body.querySelectorAll<HTMLButtonElement>('[data-review-invite-id="inv-existing"] button'),
    );
    const revokeInviteBtn = revokeBtns.find((b) => b.textContent === "Revoke invite");
    expect(revokeInviteBtn).toBeTruthy();
    await act(async () => {
      revokeInviteBtn!.click();
    });
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
    expect(document.body.querySelector('[data-review-invite-id="inv-existing"]')?.textContent).toContain("Revoked");

    // Trigger digest
    await act(async () => {
      Array.from(document.body.querySelectorAll("button")).find((b) => b.textContent === "Send digest now")!.click();
    });
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
    const digestBox = document.body.querySelector("[data-review-digest-result]")!;
    expect(digestBox.textContent).toContain("1 new comment(s)");
    expect(digestBox.textContent).toContain("1 new comment from Bob on sec-auth");

    await act(async () => r2.unmount());
    c2.remove();
  });

  it("maps section titles, renders unread comment badge, marks seen on open, and supports /reviews routes even when weekly-review is enabled", async () => {
    connectModuleHub(getState, subscribe);
    resetModulesForTest();
    registerModule(weeklyReview);
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.weekly-review"] });
    try {
      expect(parse("/review-center")).toEqual({ name: "review-center" });
      expect(parse("/review-center/rev-70")).toEqual({ name: "review-center", id: "rev-70" });
      expect(parse("/reviews")).toEqual({ name: "review-center" });
      expect(parse("/reviews/rev-70")).toEqual({ name: "review-center", id: "rev-70" });
      expect(parse("/reviews/f835f68147ed149955bd4b18c776d269")).toEqual({
        name: "review-center",
        id: "f835f68147ed149955bd4b18c776d269",
      });
      expect(parse("/reviews/2026-W49")).toEqual({
        name: "module",
        module: "weekly-review",
        base: "reviews",
        path: ["2026-W49"],
      });
      expect(parse("/reviews/2026-W49/call/call_9")).toEqual({
        name: "module",
        module: "weekly-review",
        base: "reviews",
        path: ["2026-W49", "call", "call_9"],
      });
      expect(routePath({ name: "review-center" })).toBe("/review-center");
      expect(routePath({ name: "review-center", id: "rev-70" })).toBe("/review-center/rev-70");
    } finally {
      resetModulesForTest();
      resetStore();
    }

    expect(
      sumUnreadReviewComments([
        {
          id: "rev-1",
          token_preview: "a",
          title: "Active",
          has_passcode: false,
          locked: false,
          status: "active",
          expires_at: null,
          revoked_at: null,
          created_at: "",
          updated_at: "",
          comment_count: 3,
          unread_comment_count: 2,
          asset_count: 0,
        },
        {
          id: "rev-2",
          token_preview: "b",
          title: "Revoked",
          has_passcode: false,
          locked: false,
          status: "revoked",
          expires_at: null,
          revoked_at: "2026-12-05T00:00:00Z",
          created_at: "",
          updated_at: "",
          comment_count: 5,
          unread_comment_count: 5,
          asset_count: 0,
        },
      ]),
    ).toBe(2);

    let seenCalls = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn<typeof fetch>(async (url, init) => {
        const u = String(url);
        if (u.endsWith("/api/v1/review-shares") && (!init?.method || init.method === "GET")) {
          return jsonResp({
            reviews: [
              {
                id: "rev-70",
                token_preview: "70…xy",
                title: "Platform Blueprint",
                has_passcode: false,
                locked: false,
                status: "active",
                expires_at: null,
                revoked_at: null,
                created_at: "2026-12-05T00:00:00Z",
                updated_at: "2026-12-05T00:00:00Z",
                comment_count: 1,
                unread_comment_count: 1,
                asset_count: 0,
              },
            ],
          });
        }
        if (u.endsWith("/api/v1/review-shares/rev-70") && (!init?.method || init.method === "GET")) {
          return jsonResp({
            review: {
              id: "rev-70",
              token_preview: "70…xy",
              title: "Platform Blueprint",
              markdown: "# Title",
              has_passcode: false,
              locked: false,
              status: "active",
              expires_at: null,
              revoked_at: null,
              created_at: "2026-12-05T00:00:00Z",
              updated_at: "2026-12-05T00:00:00Z",
              comment_count: 1,
              unread_comment_count: 1,
              asset_count: 0,
            },
            assets: [],
            invites: [],
            section_titles: {
              "sec-70": "Only Approved Core ETF",
            },
            comments: [
              {
                id: "c-70",
                parent_id: null,
                section_key: "sec-70",
                author_name: "zyc",
                body: "Hard to read",
                created_at: "2026-12-05T10:25:00Z",
              },
            ],
          });
        }
        if (u.endsWith("/api/v1/review-shares/rev-70/seen") && init?.method === "POST") {
          seenCalls++;
          return jsonResp({
            review: {
              id: "rev-70",
              unread_comment_count: 0,
            },
          });
        }
        return jsonResp({});
      }),
    );

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    await act(async () => {
      root.render(createElement(ReviewShareDialog, { onClose: () => {} }));
    });
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });

    expect(document.body.querySelector("[data-review-unread-badge]")?.textContent).toContain("1 unread");

    await act(async () => {
      (document.body.querySelector("[data-review-snapshot]") as HTMLButtonElement).click();
    });
    for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });

    expect(seenCalls).toBe(1);
    expect(document.body.textContent).toContain("Section: Only Approved Core ETF");
    expect(document.body.textContent).not.toContain("sec-70");

    await act(async () => root.unmount());
    container.remove();
  });

  it("never matches reviews across different machines or different file paths by title fallback", () => {
    const base = {
      token_preview: "abc…xyz",
      source_session: "s1",
      has_passcode: false,
      locked: false,
      status: "active" as const,
      expires_at: null,
      revoked_at: null,
      created_at: "2026-12-05T00:00:00Z",
      updated_at: "2026-12-05T00:00:00Z",
      comment_count: 1,
      unread_comment_count: 1,
      asset_count: 0,
    };
    const reviews = [
      { ...base, id: "rev-other-machine", title: "README", source_machine: "m2", source_item_id: "/repo/README.md" },
      { ...base, id: "rev-other-path", title: "README", source_machine: "m1", source_item_id: "/other/README.md" },
      { ...base, id: "rev-legacy-same-machine", title: "Legacy Doc", source_machine: "m1", source_item_id: "" },
    ];

    // Cross-machine and cross-path title collisions must NOT match.
    expect(matchReviewSnapshotForFile(reviews, { mid: "m1", path: "/repo/README.md", markdownTitle: "README" })).toBeNull();
    // Same-machine exact path match still works.
    expect(matchReviewSnapshotForFile(reviews, { mid: "m1", path: "/other/README.md", markdownTitle: "README" })?.id).toBe(
      "rev-other-path",
    );
    // Same-machine legacy snapshot without source_item_id still matches by title.
    expect(matchReviewSnapshotForFile(reviews, { mid: "m1", path: "/docs/legacy.md", markdownTitle: "Legacy Doc" })?.id).toBe(
      "rev-legacy-same-machine",
    );
  });

  it("latches HTTP 409 app_too_old in review-list and stops subsequent unread badge refreshes", async () => {
    const fetchMock = vi.fn<typeof fetch>()
      .mockResolvedValueOnce(jsonResp({ code: "app_too_old", error: "Hub updated." }, 409))
      .mockResolvedValue(jsonResp({ reviews: [] }, 200));
    vi.stubGlobal("fetch", fetchMock);

    await refreshReviewsUnread();
    expect(clientCompatRefusal()).toMatchObject({ code: "app_too_old", message: "Hub updated." });
    expect(fetchMock).toHaveBeenCalledTimes(1);

    await refreshReviewsUnread();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("drops stale in-flight unread refreshes on sign-out and credential switch without leaking snapshots", async () => {
    const sample = (id: string, unread: number) => ({
      id,
      token_preview: "ab…yz",
      title: id,
      has_passcode: false,
      locked: false,
      status: "active" as const,
      expires_at: null,
      revoked_at: null,
      created_at: "2026-12-05T00:00:00Z",
      updated_at: "2026-12-05T00:00:00Z",
      comment_count: unread,
      unread_comment_count: unread,
      asset_count: 0,
    });

    const deferred = () => {
      let resolve!: (res: Response) => void;
      const promise = new Promise<Response>((r) => { resolve = r; });
      return { promise, resolve };
    };

    const req1 = deferred();
    const req2 = deferred();
    const req3 = deferred();
    const authHeaders: string[] = [];
    const fetchMock = vi.fn<typeof fetch>((_url, init) => {
      authHeaders.push(new Headers(init?.headers).get("Authorization") ?? "");
      if (authHeaders.length === 1) return req1.promise;
      if (authHeaders.length === 2) return req2.promise;
      return req3.promise;
    });
    vi.stubGlobal("fetch", fetchMock);

    function Probe() {
      const count = useReviewsUnread();
      const list = useReviewSnapshots();
      return createElement("div", { "data-probe": "" }, `${count}|${list.map((r) => r.id).join(",")}`);
    }

    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    try {
      // Initial mount triggers fetch #1 for owner-token-1.
      await act(async () => {
        root.render(createElement(Probe));
      });
      expect(authHeaders).toEqual(["Bearer owner-token-1"]);

      // Sign out while fetch #1 is still in flight; stale response must not repopulate cache.
      await act(async () => {
        setToken("");
      });
      await act(async () => {
        req1.resolve(jsonResp({ reviews: [sample("rev-old", 3)] }));
        await Promise.resolve();
      });
      expect(host.textContent).toBe("0|");

      // Sign in as owner-token-1 and start fetch #2, then switch to owner-token-2 while #2 is in flight.
      await act(async () => {
        setToken("owner-token-1");
        void refreshReviewsUnread();
      });
      expect(authHeaders).toEqual(["Bearer owner-token-1", "Bearer owner-token-1"]);

      await act(async () => {
        setToken("owner-token-2");
        void refreshReviewsUnread();
      });
      // New credential must issue its own request instead of joining owner-token-1's in-flight promise.
      expect(authHeaders).toEqual(["Bearer owner-token-1", "Bearer owner-token-1", "Bearer owner-token-2"]);

      await act(async () => {
        req3.resolve(jsonResp({ reviews: [sample("rev-new", 1)] }));
        await Promise.resolve();
      });
      expect(host.textContent).toBe("1|rev-new");

      // Stale fetch #2 from owner-token-1 resolves later and must be ignored.
      await act(async () => {
        req2.resolve(jsonResp({ reviews: [sample("rev-stale", 9)] }));
        await Promise.resolve();
      });
      expect(host.textContent).toBe("1|rev-new");

      // Signing out immediately clears cached snapshots and unread count.
      await act(async () => {
        setToken("");
      });
      expect(host.textContent).toBe("0|");
    } finally {
      await act(async () => root.unmount());
      host.remove();
    }
  });
});
