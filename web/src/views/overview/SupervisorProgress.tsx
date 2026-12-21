// Audience: people checking work across their directions and spaces in Overview.
import { formatDate, t } from "../../i18n";
import { directionStateName, directionTitle, leaderDirections, useDirectionTree, type Direction, type DirectionAgent, type DirectionCounts, type DirectionTree, type SpaceSupervisor } from "../../lib/direction-tree";
import { href, onLinkClick, type Route } from "../../lib/router";
import { clickLink, linkHref } from "../../lib/link-more";
import { Rule } from "./MorningParts";
import { stateName } from "../../lib/state-labels";

export default function SupervisorProgress() {
  return <SupervisorProgressView tree={useDirectionTree()} />;
}

export function SupervisorProgressView({ tree }: { tree: DirectionTree | null | undefined }) {
  const spaces = tree?.space_supervisors ?? [];
  // Older hubs and people with no assigned space supervisors keep their existing overview.
  if (!spaces.length) return null;
  const directions = leaderDirections(tree);
  return (
    <section className="mt-10 flex flex-col gap-6" aria-label={t("supervisor-progress.title")} data-supervisor-progress>
      {directions.length > 0 && <section data-supervisor-group="directions"><Rule title={t("supervisor-progress.directions")} />{directions.map((row) => <ProgressRow key={row.id} row={row} />)}</section>}
      <section data-supervisor-group="spaces"><Rule title={t("supervisor-progress.spaces")} />{spaces.map((row) => <ProgressRow key={`${row.space_slug}:${row.id}`} row={row} space={row} />)}</section>
    </section>
  );
}

function Counts({ counts }: { counts: DirectionCounts }) {
  return <span className="flex flex-wrap gap-x-3 gap-y-1 text-label text-ink-2">{(["needs_you", "stuck", "working", "review", "waiting", "planned"] as const).map((state) => {
    const count = counts[state] ?? 0;
    return count > 0 ? <span key={state} data-progress-count={state}>{directionStateName(state)} · {count}</span> : null;
  })}</span>;
}

function ProgressRow({ row, space }: { row: Direction; space?: SpaceSupervisor }) {
  const privateSpace = space?.private === true;
  const title = privateSpace ? t("supervisor-progress.private_space") : directionTitle(row);
  const to: Route = space ? { name: "track", slug: space.space_slug, fresh: true } : row.external && row.machine_id && row.session_id ? { name: "session", mid: row.machine_id, sid: row.session_id } : { name: "persona", sid: row.id };
  const progress = privateSpace ? undefined : space?.progress;
  return (
    <article className="border-b border-line py-3" data-space-progress={privateSpace ? undefined : space?.space_slug}>
      <div className="flex flex-wrap items-center gap-2">
        {privateSpace ? <span className="min-w-0 truncate text-meta font-medium text-ink">{title}</span> : <a href={href(to)} onClick={(e) => onLinkClick(e, to)} className="min-w-0 truncate text-meta font-medium text-ink hover:text-accent-ink">{title}</a>}
        {space && !privateSpace && <span className="text-submeta text-ink-3">{space.space_slug}</span>}
        <span className="text-label text-ink-3">{row.running ? stateName("working") : t("supervisor-progress.idle")}</span>
      </div>
      <Counts counts={row.counts} />
      {!privateSpace && (row.tasks ?? []).length > 0 && <ul className="mt-2 flex flex-col gap-2 border-l border-line pl-3">{row.tasks?.map((task) => {
        const to = { name: "todos" as const, id: task.id };
        return <li key={task.id}>
          <a href={href(to)} onClick={(e) => onLinkClick(e, to)} className="text-meta text-ink hover:text-accent-ink">{task.title}</a>
          <span className="ml-2 text-label text-ink-3">{directionStateName(task.state, task.wait_kind)}</span>
          <Agents agents={task.agents} />
        </li>;
      })}</ul>}
      {progress && <dl className="mt-2 text-label text-ink-2">{(["reached", "doing", "needs_you"] as const).map((key) => progress[key] ? <div key={key}><dt className="inline font-medium">{key === "needs_you" ? stateName("needs_you") : t(`supervisor-progress.${key}`)}: </dt><dd className="inline whitespace-pre-wrap">{progress[key]}</dd></div> : null)}
        <div className="mt-1 text-submeta text-ink-3"><dt className="inline">{t("supervisor-progress.updated")}: </dt><dd className="inline"><time dateTime={progress.at}>{formatDate(progress.at, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })}</time></dd></div>
        {progress.links?.map((url, index) => linkHref(url) ? <div key={url}><a className="text-accent-ink hover:underline" href={linkHref(url)} onClick={(e) => clickLink(e, url)}>{t("supervisor-progress.link", { count: index + 1 })}</a></div> : null)}
      </dl>}
    </article>
  );
}

function Agents({ agents }: { agents?: DirectionAgent[] }) {
  if (!agents?.length) return null;
  return <ul className="mt-1 border-l border-line pl-3">{agents.map((agent) => {
    const to = { name: "session" as const, mid: agent.machine_id, sid: agent.session_id };
    return <li key={`${agent.machine_id}:${agent.session_id}`}><a className="text-label text-ink-2 hover:text-accent-ink" href={href(to)} onClick={(e) => onLinkClick(e, to)}>{agent.title}</a><Agents agents={agent.children} /></li>;
  })}</ul>;
}
