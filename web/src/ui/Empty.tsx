// The empty state shared by the app shell, module pages, panels and lists (docs/design/DESIGN_SYSTEM.md 3.9): a subtle
// icon disc over a title, an optional hint and an optional action, centered in the space it is given.
import { Icon, type IconName } from "./icons";

/** The box's default sizing: it fills a flex column and keeps some room around itself. */
const FILL = "flex-1 px-6 py-12";

export function Empty({ icon, title, detail, action, className, role, ...rest }: {
  icon: IconName;
  title: React.ReactNode;
  detail?: React.ReactNode;
  action?: React.ReactNode;
  /** The box's sizing and padding in place of the default (`flex-1 px-6 py-12`), as `h-full p-6` in a panel. */
  className?: string;
  role?: "status" | "alert";
  /** The caller's own data-* attributes (a test's or a style's hook). */
  [key: `data-${string}`]: string | boolean | undefined;
}) {
  return (
    <div {...rest} role={role} data-empty="" className={`flex flex-col items-center justify-center gap-2 text-center ${className ?? FILL}`} style={{ animation: "fade-in 200ms ease-out both" }}>
      <span aria-hidden className="mb-1 flex size-10 items-center justify-center rounded-full bg-field text-ink-3">
        <Icon name={icon} size={18} />
      </span>
      <div className="text-body font-medium text-ink">{title}</div>
      {/* words wrap between words; only a string too long for a line on its own (a path, an id) breaks inside it */}
      {detail && <div className="max-w-80 text-label leading-relaxed [overflow-wrap:anywhere] text-ink-3">{detail}</div>}
      {action && <div className="mt-2">{action}</div>}
    </div>
  );
}
