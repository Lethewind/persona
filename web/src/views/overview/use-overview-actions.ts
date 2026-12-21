import { useMemo } from "react";
import { useScope, useScopedInteractions, useScopedTodos } from "../../lib/current-assistant";
import { useRoster } from "../../lib/managers";
import { useAgentListStatus, useAgentSessions } from "../../lib/sessions";
import { useStore } from "../../lib/store";
import { useTodoMinute } from "../../lib/todo-owner-needs";
import { pendingWork, usePendingWorkSessions } from "../sidebar-pending-sessions";

/** Home has the projection already. On other routes defer even its code until the first messages. */
export function useOverviewActions(projection?: typeof import("./overview-actions")) {
  const lazy = pendingWork.useModule(!projection);
  const model = projection ?? lazy?.projection;
  const scope = useScope("installed");
  const roster = useRoster();
  const count = useStore((s) => model?.agentCount(s, roster, scope.id));
  const page = useAgentSessions();
  const { whole } = useAgentListStatus();
  const source = useMemo(() => model?.overviewSource(scope, page, whole, count), [model, scope, page, whole, count]);
  const pending = usePendingWorkSessions(source?.manager, !!source?.missing);
  const todos = useScopedTodos();
  const interactions = useScopedInteractions();
  const [answers, mutes, cardRowVersion] = useStore((s) => [s.answered, s.mutes, s.cardRowVersion] as const);
  const now = useTodoMinute();
  return useMemo(() => source?.project(todos, interactions, answers, mutes, now, pending),
    [source, todos, interactions, answers, mutes, now, pending, cardRowVersion]);
}
