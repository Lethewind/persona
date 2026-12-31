// Registered UI placement host for `core/tasks.direction-okr` (`module/task-workspace/direction-okr`, #39544).
// Renders the direction OKR board by default while the opt-in task-workspace module is enabled,
// and hides it immediately when the user overrides the placement to hidden in Settings › Interface Layout.
import { usePublicUIPlacements } from "../../../lib/ui-placements-client";
import { TASKS_DIRECTION_OKR, projectTasksDirectionOkr } from "../../../views/tasks/tasks-direction-okr-placements";
import { DirectionOkrSection } from "./DirectionOkrSection";

export interface DirectionOkrSlotProps {
  directionId: string;
  directionLabel?: string;
  manager?: string;
  owner: string;
  canWrite: boolean;
  refreshTick: number;
  compact?: boolean;
}

export function DirectionOkrSlot({
  directionId,
  directionLabel,
  manager,
  owner,
  canWrite,
  refreshTick,
  compact = false,
}: DirectionOkrSlotProps) {
  const placements = usePublicUIPlacements();
  const okrPlacement = projectTasksDirectionOkr(placements, compact ? "compact" : "regular");

  return (
    <>
      {okrPlacement.shown && (
        <DirectionOkrSection
          data-ui-placement={TASKS_DIRECTION_OKR}
          directionId={directionId}
          directionLabel={directionLabel}
          manager={manager}
          owner={owner}
          canWrite={canWrite}
          refreshTick={refreshTick}
        />
      )}
    </>
  );
}
