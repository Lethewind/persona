import { lazy, Suspense, type ReactNode } from "react";
import { useSidebarDerivedNav } from "../../../lib/labs";
import type { AssistantInfo, Session } from "../../../lib/types";
import type { ProjectedConversationChrome } from "../../chat/conversation-chrome-placements";
import { ConversationTopicsSlot, type ConversationTopicsSlotProps } from "../../chat/ConversationTopicsSlot";

const SessionRelationBar = lazy(() => import("../../chat/SessionRelationBar").then((m) => ({ default: m.SessionRelationBar })));

/** The header and the embedded chat share the same projected chrome. Background folding is the default in the stream. */
export function ConversationFrame({
  chromePlacements, session, assistantInfo, embedded, isMain, notFound, topics, children,
}: {
  chromePlacements: ProjectedConversationChrome;
  session?: Session;
  assistantInfo: AssistantInfo | null;
  embedded?: boolean;
  isMain: boolean;
  notFound: boolean;
  topics: ConversationTopicsSlotProps | false;
  children: ReactNode;
}) {
  const derivedNav = useSidebarDerivedNav();
  const relation = chromePlacements.showRelationBar && derivedNav && !embedded && !isMain && !notFound && session && (
    <Suspense fallback={null}>
      <SessionRelationBar session={session} assistant={assistantInfo} />
    </Suspense>
  );
  return (
    <>
      {relation}
      {children}
      {topics && (!topics.layout || chromePlacements.showTopicsBar) && (
        <ConversationTopicsSlot key={`${topics.mid}/${topics.sid}`} {...topics} />
      )}
    </>
  );
}
