// The status line under a list a typed query also searched the hub for (hub-agent-search.ts): searching, asking again
// after a failure, or why it cannot search. Nothing once the hub has answered: the rows say the rest.
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";
import type { HubAgentSearch } from "./hub-agent-search";

/** The status line's words ("" once the hub has answered). */
export const hubSearchLine = (search: HubAgentSearch) =>
  search.stuck || (search.retrying ? t("runtime-search.retrying") : search.searching ? t("runtime-search.searching") : "");

export function HubSearchStatus({ search, className }: { search: HubAgentSearch; className?: string }) {
  const line = hubSearchLine(search);
  if (!line) return null;
  return <p role="status" data-hub-search={search.stuck ? "stuck" : search.retrying ? "retrying" : "searching"} className={cx("px-2.5 py-2 text-label text-ink-3", className)}>{line}</p>;
}

/** Whether a list may say it has no match: the hub has answered (or cannot be asked). */
export const hubSettled = (search: HubAgentSearch) => !search.searching && !search.retrying && !search.stuck;
