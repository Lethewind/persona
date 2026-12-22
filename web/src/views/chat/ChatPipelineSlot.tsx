// The outer command plane beside a chat: the direction leader's concurrent pipeline strip, or the full role rail on a
// standalone Agent page. Main and direction Assistant conversations now surface their live collapsible pipeline capsule
// and dock sheet through MainPipelineDock in Tasks.tsx; this slot stays for standalone Agent pages and optional strips.
import { lazy, Suspense } from "react";
import { useStore } from "../../lib/store";

const DirectionPipelineStrip = lazy(() => import("../assistant/DirectionPipelineStrip"));
const RolePipelineRail = lazy(() => import("../assistant/RolePipelineRail"));

export default function ChatPipelineSlot({ mid, sid, assistant, main, chrome, direction, manager }: {
  mid: string;
  sid: string;
  assistant: boolean;
  main: boolean;
  chrome: boolean;
  direction?: string;
  manager?: string;
}) {
  const on = useStore((s) => s.assistant?.collaboration_roles === true);
  if (!on) return null;
  if (assistant) {
    if (main || !direction) return null;
    return <Suspense fallback={null}><DirectionPipelineStrip sid={sid} name={direction} manager={manager} /></Suspense>;
  }
  if (chrome) return null;
  return <Suspense fallback={null}><RolePipelineRail mid={mid} sid={sid} /></Suspense>;
}
