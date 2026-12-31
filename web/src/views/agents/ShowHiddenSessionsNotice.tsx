import { t } from "../../i18n";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { withUse } from "../../lib/ui-placement-activation";
import { PHONE, useMedia } from "../../lib/viewport";
import { Icon } from "../../ui/icons";
import { NAV_SIDEBAR_AGENTS_HIDDEN, projectSidebarAgents } from "../sidebar-placements";

export interface ShowHiddenSessionsNoticeProps {
  onHide: () => void;
  "data-ui-placement"?: string;
}

/** Compact dismissible banner shown at the top of the Agents list while hidden sessions are temporarily revealed. */
export function ShowHiddenSessionsNotice({ onHide }: ShowHiddenSessionsNoticeProps) {
  const placements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const sidebarAgentsPlacement = projectSidebarAgents(placements, formFactor);
  const handleHide = withUse(NAV_SIDEBAR_AGENTS_HIDDEN, onHide);
  if (!sidebarAgentsPlacement.showHiddenSessions) return null;
  return (
    <>
      {sidebarAgentsPlacement.showHiddenSessions && (
        <div
          data-testid="show-hidden-sessions-notice"
          className="mt-1 flex items-center gap-1.5 rounded-control bg-inset/70 px-2 py-1 text-xs text-ink-2"
        >
          <Icon name="eye" size={11} stroke={2} className="shrink-0 text-ink-3" />
          <span className="min-w-0 flex-1 truncate">{t("sidebar.showing_hidden_sessions")}</span>
          <button
            type="button"
            data-testid="hide-hidden-sessions-btn"
            data-ui-placement={NAV_SIDEBAR_AGENTS_HIDDEN}
            onClick={handleHide}
            className="touch-hit relative z-10 shrink-0 whitespace-nowrap rounded-control px-1.5 py-0.5 text-xs font-medium text-accent-ink hover:bg-hover"
          >
            {t("sidebar.hide_hidden_sessions")}
          </button>
        </div>
      )}
    </>
  );
}
