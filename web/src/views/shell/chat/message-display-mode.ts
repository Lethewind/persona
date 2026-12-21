import { useMemo } from "react";
import type { ShellContribution } from "../../../core/ui-contracts";
import { foldsBackgroundRounds } from "../../../lib/background-fold";
import type { AssistantInfo } from "../../../lib/types";
import { usePublicUIPlacements } from "../../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../../lib/viewport";
import type { ResolvedMessageFooterPlacements } from "../../chat/message-footer-placements";
import { projectBackgroundActivityFolded, projectMessageProcessBlocks } from "../../chat/message-process-blocks-placements";

type Display = Extract<ShellContribution, { role: "display-mode" }>;

interface ConversationDisplay {
  assistantInfo: AssistantInfo | null;
  sid: string;
  isMain: boolean;
}

export function projectMessageDisplayMode(
  { assistantInfo: rawAssistantInfo, sid, isMain: rawIsMain }: ConversationDisplay,
  fullLog: boolean,
  placementFolded?: boolean,
) {
  const assistantInfo =
    rawAssistantInfo && placementFolded !== undefined
      ? { ...rawAssistantInfo, main_background_folded: placementFolded }
      : rawAssistantInfo;
  const isMain = rawIsMain && placementFolded !== false;
  // Before the hub replies, the cached main conversation already folds background rounds. Main and direction
  // conversations share one default-fold model; `core/message.background-activity` (falling back to
  // `main_background_folded` on older hubs) is the single master switch. The session-temporary full-log override
  // disables folding for this troubleshooting view only.
  const foldBackground = !fullLog && (assistantInfo ? foldsBackgroundRounds(sid, assistantInfo) : isMain);
  return { foldBackground };
}

export function useBackgroundActivityFolded(): boolean | undefined {
  const placements = usePublicUIPlacements();
  const phone = useMedia(PHONE);
  return useMemo(
    () => projectBackgroundActivityFolded(placements, phone ? "compact" : "regular"),
    [placements, phone],
  );
}

export function useMessageDisplayMode(conversation: ConversationDisplay, fullLog: boolean) {
  const placementFolded = useBackgroundActivityFolded();
  return projectMessageDisplayMode(conversation, fullLog, placementFolded);
}

// Rows also render outside the writer chat. Project just their own region in every host.
export function useMessageProcessBlocks() {
  const placements = usePublicUIPlacements();
  const phone = useMedia(PHONE);
  return useMemo(() => projectMessageProcessBlocks(placements, phone ? "compact" : "regular"), [placements, phone]);
}

export function showsTurnUsage(placements?: ResolvedMessageFooterPlacements) {
  const id = "core/message.turn-usage" satisfies Extract<Display, { region: "core/message.footer" }>["id"];
  return !placements?.live || placements.visibility[id] === "pinned";
}
