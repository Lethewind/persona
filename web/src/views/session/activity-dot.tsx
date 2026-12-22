// Shared Filetree-style activity marker for the session file surfaces: the Changes tree and the Files panel tree.
// The color is a semantic read/write/commit tint on the global hue tokens (readable in light and dark), never a
// hardcoded hex. The dot is presentation only; the activity projection itself lives in lib/file-activity.ts.
import { t } from "../../i18n";
import { activityTint, type ActivityKind, type FileActivity } from "../../lib/file-activity";

export function activityColor(kind: ActivityKind): string {
  return kind === "read" ? "var(--hue-purple)" : kind === "write" ? "var(--hue-orange)" : "var(--hue-green)";
}

export function ActivityDot({ activity, className = "h-2 w-2" }: { activity?: FileActivity; className?: string }) {
  if (!activity) return <span aria-hidden className={`${className} shrink-0`} />;
  const kind = activityTint(activity);
  return (
    <span
      data-activity={kind}
      title={t(`session-changes.activity_${kind}`)}
      aria-label={t(`session-changes.activity_${kind}`)}
      className={`${className} shrink-0 rounded-full`}
      style={{ background: activityColor(kind) }}
    />
  );
}
