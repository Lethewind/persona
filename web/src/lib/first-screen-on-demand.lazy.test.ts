/// <reference types="node" />
// What the first screen draws without until a view needs it (#18057): the approval rules of a "Needs you" row, the
// vendor and engine tables of an Agent's avatar, the layout of a single Agent's menu (lib/on-demand.ts), and the Agent
// and connector marks, which are files of their own. A static import from a first-screen file puts any of them back on
// every first screen (FIRST_SCREEN_BUDGET), so these files read them only through their loaders.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const read = (file: string) => readFileSync(new URL(file, import.meta.url), "utf8");
const valueImport = (module: string) => new RegExp(`^import\\s+(?!type\\b)[^;]*from\\s+["'][./]*(?:lib/|views/|ui/)?${module}["']`, "m");

describe("first-screen code loaded on demand", () => {
  it("keeps palette commands behind the overlay while the shell can open it immediately", () => {
    for (const file of ["../App.tsx", "../views/AgentsPage.tsx", "./use-shortcuts.ts"]) {
      expect(read(file), file).toMatch(valueImport("palette-state"));
      expect(read(file), file).not.toMatch(valueImport("palette"));
    }
    expect(read("./palette-state.ts")).not.toMatch(valueImport("palette"));
    expect(read("../views/shell/overlays/Palette.tsx")).toMatch(valueImport("palette"));
  });

  it("keeps selection tools and side questions behind their loaders", () => {
    for (const file of ["../views/chat/CommentMarks.tsx", "../views/chat/CommentBarOverlay.tsx"]) {
      expect(read(file), file).not.toMatch(valueImport("CommentBar"));
      expect(read(file), file).not.toMatch(valueImport("selection-snapshot"));
    }
    expect(read("../views/chat/CommentBarOverlay.tsx")).toContain('lazyPage(() => import("./CommentBar")');
    expect(read("../views/shell/overlays/side-panel-chunks.ts")).toContain('lazyPage(() => import("../../chat/SideQuestionPanel")');
    expect(read("./side-chat.ts")).not.toMatch(valueImport("side-question-tabs"));
  });

  it("keeps the approval rules out of the Overview's and the chat's imports", () => {
    for (const file of ["../views/Home.tsx", "./quick-answers.ts", "../views/chat/Interactions.tsx", "./approval-impact-load.ts"]) {
      expect(read(file), file).not.toMatch(valueImport("approval-impact"));
    }
  });

  it("keeps the avatar's tables out of the rows' and the chat header's imports", () => {
    for (const file of ["../ui/CodingAgentAvatar.tsx", "../views/shell/chat/ChatView.tsx", "../views/shell/navigation/SidebarRows.tsx", "./coding-agent-letter.ts"]) {
      expect(read(file), file).not.toMatch(valueImport("coding-agent-avatar"));
      expect(read(file), file).not.toMatch(valueImport("coding-agent-avatar-parts"));
    }
  });

  it("keeps the rare lines of a chat and the words of a model error's fix in the after-paint chunks", () => {
    expect(read("../views/chat/SegmentView.tsx")).not.toMatch(valueImport("EngineSwitchDivider"));
    expect(read("../views/chat/SegmentView.tsx")).not.toMatch(valueImport("CardReplyNote"));
    for (const file of ["../views/chat/Lines.tsx", "../views/chat/ModelPill.tsx", "../views/after-paint.tsx", "./readiness.ts"]) {
      expect(read(file), file).not.toMatch(valueImport("turn-error-help"));
    }
    expect(read("../views/shell/chat/Composer.tsx")).not.toMatch(valueImport("loop-hint"));
  });

  it("keeps the whole table of page colors out of the look code's imports, which read its backgrounds alone", () => {
    for (const file of ["../ui/extension-theme.ts", "../ui/tone.ts", "../ui/look.ts"]) {
      expect(read(file), file).not.toMatch(valueImport("page-token"));
      expect(read(file), file).not.toContain(".css?page-tokens");
    }
  });

  it("keeps the single Agent menu's layout out of the row's and the chat header's imports", () => {
    for (const file of ["../views/AgentMenus.tsx", "../views/shell/chat/ChatView.tsx"]) {
      expect(read(file), file).not.toMatch(valueImport("agent-menu-layout"));
    }
  });

  it("keeps conversation-row actions behind the existing menu-intent chunk", () => {
    for (const file of ["../views/ConversationMenu.tsx", "../views/shell/navigation/Sidebar.tsx", "../views/assistant/AssistantChat.tsx", "../views/shell/chat/ChatView.tsx"]) {
      expect(read(file), file).not.toMatch(valueImport("ConversationMenuItems"));
    }
    // its own chunk, fetched when the pointer reaches the rows (#23823)
    expect(read("../views/shell/navigation/Sidebar.tsx")).toContain('lazyPage(() => import("../../ConversationRowMenu")');
    expect(read("../views/ConversationRowMenu.tsx")).toMatch(valueImport("ConversationMenuItems"));
  });

  it("loads every Agent, connector, and model-provider mark as a file of its own", () => {
    for (const file of ["../ui/AgentMark.tsx", "../ui/BrandMark.tsx", "../ui/ProviderBrandMark.tsx"]) {
      const marks = [...read(file).matchAll(/from\s+"\.\/brands\/[\w-]+\.svg(\?[\w-]+)?"/g)];
      expect(marks.length, file).toBeGreaterThan(0);
      expect(marks.filter((m) => m[1] !== "?no-inline").map((m) => m[0]), file).toEqual([]);
    }
  });

  it("keeps external-review unread polling off the first screen", () => {
    for (const file of ["../views/SidebarParts.tsx", "../views/assistant/Profile.tsx", "../sharing/review-unread-lazy.ts"]) {
      expect(read(file), file).not.toMatch(valueImport("(?:sharing/)?review-unread"));
      expect(read(file), file).not.toMatch(valueImport("(?:sharing/)?review-list"));
    }
    expect(read("../sharing/review-unread-lazy.ts")).toContain('import("./review-unread")');
  });

  it("keeps to-do write helpers and task-write-ack out of lib/todos.ts", () => {
    const todos = read("./todos.ts");
    for (const mod of ["task-write-ack", "task-twin", "todo-domain-wire", "domain-detail-cache", "task-conversation-memberships"]) {
      expect(todos, mod).not.toMatch(valueImport(mod));
    }
  });

  it("keeps opened work rows, path links, disconnect host, and split gate body off the first screen (#34740)", () => {
    const workGroup = read("../views/chat/WorkGroup.tsx");
    for (const mod of ["ActionRow", "WorkflowCard", "TaskCard"]) {
      expect(workGroup, mod).not.toMatch(valueImport(mod));
    }
    expect(read("../views/chat/CardReplyNote.tsx")).not.toMatch(valueImport("PathLinks"));
    expect(read("../views/chat/CardReplyNote.tsx")).toMatch(valueImport("PathTextOnDemand"));
    expect(read("../views/AssistantSwitcher.tsx")).not.toMatch(valueImport("DisconnectBrowser"));
    expect(read("../views/AssistantSwitcher.tsx")).toContain('import("./DisconnectBrowser")');
    const todosGate = read("../views/TodosSplitGate.tsx");
    expect(todosGate).not.toMatch(valueImport("TodosSplitGateBody"));
    expect(todosGate).not.toMatch(/from\s+["']\.\.\/features\/tasks\/target-capability["']/);
    expect(todosGate).toContain('import("./TodosSplitGateBody")');
  });

  it("keeps nav-history overlays, connection pill details, full supervision digest parser and snoozed sidebar section off the first screen", () => {
    expect(read("../views/shell/navigation/NavHistoryArrows.tsx")).not.toMatch(valueImport("NavHistoryMenu"));
    expect(read("../views/after-paint.tsx")).toContain('import("./NavHistoryMenu")');
    expect(read("../views/ConnectionPill.tsx")).not.toMatch(valueImport("ConnectionDetailsPopover"));
    expect(read("../views/ConnectionPill.tsx")).toContain('import("./ConnectionDetailsPopover")');
    expect(read("./connection.ts")).not.toMatch(valueImport("connection-details"));
    expect(read("../views/chat/background-round-summary.ts")).not.toMatch(valueImport("supervision-prompt"));
    expect(read("../views/shell/navigation/Sidebar.tsx")).not.toMatch(valueImport("SnoozedAgentsSection"));
    expect(read("../views/shell/navigation/Sidebar.tsx")).toContain('import("../../agents/SnoozedAgentsSection")');
    expect(read("./mac-chrome.ts")).not.toMatch(valueImport("mac-contour"));
    expect(read("../views/shell/overlays/MacChrome.tsx")).toMatch(valueImport("mac-contour"));
  });

  it("keeps rare chat rows, forward bubble body, and collapsed model summary off the first screen", () => {
    const segment = read("../views/chat/SegmentView.tsx");
    for (const mod of ["ModelChangeDivider", "SideRequestLabel", "ForwardCard"]) {
      expect(segment, mod).not.toMatch(valueImport(mod));
    }
    expect(read("../views/shell/chat/Composer.tsx")).not.toMatch(valueImport("ForwardCard"));
    expect(read("../views/shell/chat/Messages.tsx")).not.toMatch(valueImport("FoldedReport"));
    expect(read("../views/shell/chat/ChatView.tsx")).not.toMatch(valueImport("CollapsedComposerModel"));
    expect(read("../views/shell/chat/ChatView.tsx")).not.toMatch(valueImport("forward"));
    expect(read("../views/shell/chat/ForwardHost.tsx")).not.toMatch(valueImport("forward"));
    const afterPaint = read("../views/after-paint.tsx");
    for (const spec of ['import("./chat/ModelChangeDivider")', 'import("./chat/SideRequestLabel")', 'import("./chat/CollapsedComposerModel")', 'import("./chat/PeerMessages")', 'import("./chat/ForwardCard")']) {
      expect(afterPaint, spec).toContain(spec);
    }
  });
});
