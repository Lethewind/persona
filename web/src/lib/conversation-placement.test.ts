import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  canMoveConversationToAgents,
  endPlacementDrag,
  getActivePlacementDrag,
  isLarkOriginatedConversation,
  isMovedToAgents,
  readPlacementDrag,
  startPlacementDrag,
} from "./conversation-placement";
import { moveConversationPlacement } from "./conversation-placement-save";
import { heldChatCount, unlistedConversations } from "./conversation-origin-reads";
import { sidebarConversations } from "./direction-conversations";
import { listedAgents } from "./sessions";
import { getState, refresh, reset } from "./store";
import type { AssistantInfo, Session } from "./types";

function chat(id: string, extra: Partial<Session> = {}): Session {
  return {
    machine_id: "box",
    session_id: id,
    title: `Chat ${id}`,
    cwd: "/home/user/.persona/assistant",
    status: "idle",
    state: "idle",
    assistant: true,
    ...extra,
  };
}

const baseAssistant: AssistantInfo = {
  main: "main-1",
  background_supervisor: "bg-1",
  leaders: ["lead-1"],
  machine_id: "box",
  conversations: [],
};

const jsonResp = (body: unknown, status = 200) =>
  Promise.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));

describe("conversation-placement eligibility and list projections", () => {
  it("recognizes lark_agent and larkx/feishu channel conversations only", () => {
    expect(isLarkOriginatedConversation({ origin: "lark_agent" })).toBe(true);
    expect(isLarkOriginatedConversation({ origin: "channel", origin_ref: "larkx" })).toBe(true);
    expect(isLarkOriginatedConversation({ origin: "channel", origin_ref: "feishu" })).toBe(true);
    expect(isLarkOriginatedConversation({ origin: "channel", origin_ref: "wechat" })).toBe(false);
    expect(isLarkOriginatedConversation({ origin: "user" })).toBe(false);
    expect(isLarkOriginatedConversation({ origin: "task" })).toBe(false);
    expect(isLarkOriginatedConversation({ origin: "extension", origin_ref: "other" })).toBe(false);
    expect(isLarkOriginatedConversation({})).toBe(false);
  });

  it("enforces role, state, and origin guards in canMoveConversationToAgents", () => {
    expect(canMoveConversationToAgents(chat("c1", { origin: "lark_agent" }), baseAssistant)).toBe(true);
    expect(canMoveConversationToAgents(chat("c2", { origin: "channel", origin_ref: "larkx" }), baseAssistant)).toBe(true);
    expect(canMoveConversationToAgents(chat("c3", { origin: "channel", origin_ref: "feishu" }), baseAssistant)).toBe(true);

    expect(canMoveConversationToAgents(chat("main-1", { origin: "lark_agent" }), baseAssistant)).toBe(false);
    expect(canMoveConversationToAgents(chat("bg-1", { origin: "lark_agent" }), baseAssistant)).toBe(false);
    expect(canMoveConversationToAgents(chat("lead-1", { origin: "lark_agent" }), baseAssistant)).toBe(false);
    expect(canMoveConversationToAgents(chat("c1", { origin: "lark_agent", listed_in_agents: true }), baseAssistant)).toBe(false);
    expect(canMoveConversationToAgents(chat("c1", { origin: "lark_agent", archived: true }), baseAssistant)).toBe(false);
    expect(canMoveConversationToAgents(chat("c1", { origin: "lark_agent", space: "health" }), baseAssistant)).toBe(false);
    expect(canMoveConversationToAgents(chat("c1", { origin: "lark_agent", guest: true }), baseAssistant)).toBe(false);
    expect(canMoveConversationToAgents(chat("c1", { origin: "user" }), baseAssistant)).toBe(false);
    expect(canMoveConversationToAgents(chat("c1", { origin: "lark_agent" }), baseAssistant, true)).toBe(false);
  });

  it("excludes listed_in_agents chats from Persona chats and includes them in Agents lists", () => {
    const plain = chat("plain", { origin: "user" });
    const larkMoved = chat("lark-1", { origin: "lark_agent", listed_in_agents: true });
    const agent = chat("agent-1", { assistant: false });

    expect(isMovedToAgents(larkMoved)).toBe(true);
    expect(isMovedToAgents(plain)).toBe(false);
    expect(isMovedToAgents(agent)).toBe(false);

    expect(sidebarConversations([plain, larkMoved], [plain, larkMoved, agent]).map((s) => s.session_id)).toEqual(["plain"]);
    expect(heldChatCount({ conversations: [plain, larkMoved] })).toBe(1);
    expect(unlistedConversations({ main: "main-1", conversations: [plain] }, [plain, larkMoved])).toEqual([]);
    expect(listedAgents([plain, larkMoved, agent], [], undefined).map((s) => s.session_id)).toEqual(["agent-1", "lark-1"]);
  });

  it("tracks drag payloads through the lightweight placement drag bus", () => {
    endPlacementDrag();
    expect(getActivePlacementDrag()).toBeNull();
    startPlacementDrag({ sid: "lark-1", mid: "box", from: "chats", title: "Lark thread" });
    expect(readPlacementDrag(null)).toEqual({ sid: "lark-1", mid: "box", from: "chats", title: "Lark thread" });
    endPlacementDrag();
    expect(getActivePlacementDrag()).toBeNull();
  });
});

describe("moveConversationPlacement optimistic save and rollback", () => {
  beforeEach(() => {
    reset();
    vi.restoreAllMocks();
  });

  it("optimistically moves a Lark conversation to Agents and reconciles with server response", async () => {
    let lark = chat("lark-1", { origin: "lark_agent" });
    let pinned = [{ conversation_id: "lark-1", machine_id: "box" }];
    const fetchMock = vi.fn((input: string | URL | Request, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/assistant/conversations/lark-1/placement") && init?.method === "PUT") {
        expect(JSON.parse(String(init.body))).toEqual({ placement: "agents" });
        lark = { ...lark, listed_in_agents: true };
        pinned = [];
        return jsonResp({ conversation_id: "lark-1", placement: "agents", listed_in_agents: true, changed: true });
      }
      if (url.includes("/api/v1/assistant")) {
        return jsonResp({ ...baseAssistant, conversations: [lark], pinned_conversations: pinned });
      }
      if (url.includes("/api/v1/sessions")) return jsonResp({ sessions: [lark] });
      if (url.includes("/api/v1/machines")) return jsonResp({ machines: [{ id: "box", name: "Box", online: true }] });
      return jsonResp({});
    });
    vi.stubGlobal("fetch", fetchMock);
    await refresh();

    const notices: Array<{ msg: string; tone: string }> = [];
    const ok = await moveConversationPlacement(lark, "agents", (msg, tone) => notices.push({ msg, tone }));
    expect(ok).toBe(true);
    expect(getState().assistant?.conversations[0]?.listed_in_agents).toBe(true);
    expect(getState().assistant?.pinned_conversations).toEqual([]);
    expect(getState().sessions.box?.[0]?.listed_in_agents).toBe(true);
    expect(notices[0]?.tone).toBe("ok");
  });

  it("rolls back optimistic placement and restores an ordinary pin when the server rejects", async () => {
    const lark = chat("lark-1", { origin: "lark_agent" });
    const otherPin = { conversation_id: "other-1", machine_id: "box" };
    const larkPin = { conversation_id: "lark-1", machine_id: "box" };
    const thirdPin = { conversation_id: "third-1", machine_id: "box" };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string | URL | Request, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
        if (url.endsWith("/assistant/conversations/lark-1/placement") && init?.method === "PUT") {
          return jsonResp({ error: "Only Lark-initiated chats can be moved to Agents." }, 409);
        }
        if (url.includes("/api/v1/assistant")) {
          return jsonResp({
            ...baseAssistant,
            conversations: [lark],
            pinned_conversations: [otherPin, larkPin, thirdPin],
          });
        }
        if (url.includes("/api/v1/sessions")) return jsonResp({ sessions: [lark] });
        if (url.includes("/api/v1/machines")) return jsonResp({ machines: [{ id: "box", name: "Box", online: true }] });
        return jsonResp({});
      }),
    );
    await refresh();

    const notices: Array<{ msg: string; tone: string }> = [];
    const ok = await moveConversationPlacement(lark, "agents", (msg, tone) => notices.push({ msg, tone }));
    expect(ok).toBe(false);
    expect(getState().assistant?.conversations[0]?.listed_in_agents).toBeUndefined();
    expect(getState().assistant?.pinned_conversations).toEqual([otherPin, larkPin, thirdPin]);
    expect(getState().sessions.box?.[0]?.listed_in_agents).toBeUndefined();
    expect(notices[0]?.tone).toBe("error");
  });
});
