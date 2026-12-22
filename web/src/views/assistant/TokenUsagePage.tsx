// Token usage (#10042, the iPhone's TokenUsagePage; docs/web/web.md): the Resources page's token section (#21789,
// machines/TokenSection.tsx; the token calendar's line opens it). Each day: the calendar with the last 7 and 30 days'
// tokens over it and the picked day in depth beside it (today's total is the summary card's above). Then one breakdown
// card with one range picker (TokenProjects.tsx UsageBreakdown, #29410): by project, model, computer and agent, with the
// range's tokens by kind and its days by the hour beside them; a picked project opens in a dialog over the page. Read
// when it opens and when the tab comes back to the front, never on a timer. Its own styles are token-usage.css; its
// strings are the calendar's namespace.
import { useCallback, useEffect, useState } from "react";
import { t } from "../../i18n";
import { dayTotal, fetchUsageDays, fetchUsageHours, type UsageDays, type UsageHours } from "../../lib/usage-history";
import { fetchUsageProjects, type UsageProject, type UsageProjects } from "../../lib/usage-projects";
import { Icon } from "../../ui/icons";
import { TokenSkeleton } from "../machines/TokenSkeleton";
import { UsageFailed } from "./TokenFailed";
import TokenCalendar from "./TokenCalendar";
import { Legend } from "./TokenHours";
import { ProjectDialog, UsageBreakdown } from "./TokenProjects";
import { TaskOutcomesSection } from "./TaskOutcomesSection";
import "./token-usage.css";

/** What the page reads: a year of days (as many weeks as the page shows), and the last 7 days by the hour. */
const YEAR = 53 * 7;
/** The days, the hours and the projects (null from a hub without them), read when the page opens and when the tab
 *  comes back to the front. */
function useUsage(): { days: UsageDays | null; hours: UsageHours | null; projects: UsageProjects | null; failed: boolean; retry: () => void } {
  const [days, setDays] = useState<UsageDays | null>(null);
  const [hours, setHours] = useState<UsageHours | null>(null);
  const [projects, setProjects] = useState<UsageProjects | null>(null);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let live = true;
    const read = () => {
      fetchUsageDays(YEAR).then(
        (d) => {
          if (!live) return;
          setDays(d);
          setFailed(false);
        },
        () => live && setFailed(true), // keeps what was there
      );
      fetchUsageHours(7).then((h) => live && setHours(h), () => {});
      fetchUsageProjects().then((p) => live && setProjects(p), () => {});
    };
    read();
    const onVisible = () => document.visibilityState === "visible" && read();
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      live = false;
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [attempt]);
  const retry = useCallback(() => {
    setFailed(false);
    setAttempt((n) => n + 1);
  }, []);
  return { days, hours, projects, failed, retry };
}

/** Each day before anything was used: said inside its card, where the squares go. */
function NoDays() {
  return (
    <div className="flex flex-col items-center gap-2 py-6 text-ink-3" data-token-days-none>
      <Icon name="calendar" size={20} />
      <span className="text-meta text-ink">{t("tokencalendar.days_none")}</span>
    </div>
  );
}

/** area: where the section goes on the page (`data-tu`); its title row is as tall as the breakdown's (its range picker). */
function Section({ title, area, children }: { title: string; area: string; children: React.ReactNode }) {
  return (
    <section className="mt-5" data-tu={area}>
      <div className="tu-head">
        <h2 className="text-label font-medium text-ink-3">{title}</h2>
      </div>
      <div className="rounded-card bg-surface px-4 py-3 shadow-card">{children}</div>
    </section>
  );
}

/** project: the project open in its dialog over the page (By project's breakdown, TokenProjects.tsx ProjectDialog),
 *  picked with onProject (null closes it; without onProject there is no By project). Its range (today, 3 or 7 days) is
 *  the page's: the one picked stays. */
export default function TokenUsage({ project, onProject }: { project?: UsageProject | null; onProject?: (p: UsageProject | null) => void } = {}) {
  const { days, hours, projects, failed, retry } = useUsage();
  const [range, setRange] = useState(2); // the last 7 days, as the page's other sections
  return (
    <div data-token-usage-page>
      {days && (
        <Section title={t("tokencalendar.each_day")} area="days">
          {days.days.some((d) => dayTotal(d) > 0) ? <TokenCalendar days={days} hours={hours} page footer={<Legend />} /> : <NoDays />}
        </Section>
      )}
      {(projects || hours) && <UsageBreakdown data={projects} hours={hours} range={range} onRange={setRange} onOpen={onProject} />}
      {/* Task outcomes (#33451): self-gated by assistant.usage_task_outcomes; off/unknown renders nothing and queries nothing. */}
      <TaskOutcomesSection range={range} />
      {!days && !hours && (failed ? <UsageFailed onRetry={retry} /> : <TokenSkeleton />)}
      {projects && onProject && <ProjectDialog data={projects} project={project ?? null} range={range} onRange={setRange} onPick={onProject} />}
    </div>
  );
}
