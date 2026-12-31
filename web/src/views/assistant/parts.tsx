// Small controls the assistant pages share ("Scheduled tasks", "All chats", Settings › Assistant). Tokens only (src/styles.css).
import { cx, Switch as AtomSwitch } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { onSegmentKey, SEGMENT, SEGMENT_THUMB, SEGMENT_TRACK, SegmentedTrack } from "../../ui/Segmented";

export const fieldClass =
  "h-9 rounded-control bg-field px-3 text-[13px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";
export const inputClass = `w-full ${fieldClass}`;

export const textareaClass =
  "w-full resize-y rounded-control bg-field px-3 py-2 text-[13px] leading-relaxed text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

/** The shared switch (ui/atoms.tsx); a click or key on it doesn't reach the row under it. */
export function Switch({ checked, onChange, label, disabled }: { checked: boolean; onChange: (on: boolean) => void; label: string; disabled?: boolean }) {
  return (
    <span className="inline-flex shrink-0" onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
      <AtomSwitch on={checked} onChange={onChange} label={label} title={label} disabled={disabled} />
    </span>
  );
}

/** A row of mutually exclusive choices ("Once" / "Every day" / "Interval"). `compact`: tighter segments for a crowded bar; `dot` on an option: something there wants a look.
 *  `testId` (the row's) and an option's `testId`: `data-testid` hooks for tests and screenshot scripts. */
export function Segmented<T extends string>({ value, options, onChange, label, compact, wrap, disabled, testId }: { value: T; options: { v: T; label: string; dot?: boolean; swatch?: string; testId?: string }[]; onChange: (v: T) => void; label: string; compact?: boolean; wrap?: boolean; disabled?: boolean; testId?: string }) {
  return (
    <SegmentedTrack role="radiogroup" label={label} data-testid={testId} className={cx("flex gap-0.5", SEGMENT_TRACK, wrap && "flex-wrap", disabled && "opacity-60")} thumbClassName={SEGMENT_THUMB}>
      {options.map((o, i) => (
        <button
          key={o.v}
          type="button"
          role="radio"
          disabled={disabled}
          tabIndex={value === o.v ? 0 : -1}
          aria-checked={value === o.v}
          data-selected={value === o.v}
          data-testid={o.testId}
          onClick={() => { if (!disabled) onChange(o.v); }}
          onKeyDown={(e) => onSegmentKey(e, i, options.length, (j) => onChange(options[j]!.v))}
          className={cx(
            SEGMENT, "disabled:cursor-default",
            o.swatch ? "inline-flex min-h-11 min-w-11 flex-auto items-center justify-center gap-1.5" : "min-h-7 flex-1 py-1",
            compact ? "px-2.5" : "px-3",
            value === o.v ? "font-medium text-ink" : "text-ink-3 hover:text-ink-2",
          )}
        >
          {o.swatch && <span aria-hidden className="size-2 shrink-0 rounded-full ring-1 ring-ink-3/60" style={{ background: o.swatch }} />}
          {o.label}
          {o.dot && <span aria-hidden className="absolute top-0.5 right-0.5 size-1.5 rounded-full bg-status-needs" />}
        </button>
      ))}
    </SegmentedTrack>
  );
}

/** A labelled field with an optional note under it. */
export function Field({ label, note, children, error }: { label: React.ReactNode; note?: React.ReactNode; children: React.ReactNode; error?: boolean }) {
  return (
    <label className="block">
      <span className="mb-1 block text-[12px] font-medium text-ink-2">{label}</span>
      {children}
      {note && <span className={cx("mt-1 block text-[11.5px] leading-relaxed", error ? "text-red" : "text-ink-3")}>{note}</span>}
    </label>
  );
}

/** A section heading inside a dialog or a page column. */
/** `center`: the right side is a control (a small button), centred on the title's line rather than sitting on its
 *  baseline like a count. */
export function SectionTitle({ children, right, center }: { children: React.ReactNode; right?: React.ReactNode; center?: boolean }) {
  return (
    <div className={`mb-1.5 flex ${center ? "items-center" : "items-end"} gap-2 px-1`}>
      <h2 className="flex-1 text-[12px] font-medium text-ink-3">{children}</h2>
      {right}
    </div>
  );
}

/** A rounded square holding a row's icon. */
export function IconTile({ icon, tone = "accent" }: { icon: IconName; tone?: "accent" | "red" | "muted" | "green" | "orange" }) {
  const tones = {
    accent: "bg-accent-tint text-accent-ink",
    red: "bg-red-tint text-red",
    muted: "bg-field text-ink-3",
    green: "bg-green-tint text-green",
    orange: "bg-orange-tint text-orange",
  };
  return (
    <span className={cx("flex size-8 shrink-0 items-center justify-center rounded-[9px]", tones[tone])}>
      <Icon name={icon} size={15} />
    </span>
  );
}

/** A tag in one of the tones (a memory's kind). `className`: placement and width only (a cap for a long label), the look is the tone's. */
export function Tag({ children, tone = "neutral", className }: { children: React.ReactNode; tone?: "accent" | "attention" | "orange" | "green" | "red" | "neutral"; className?: string }) {
  const tones = {
    accent: "bg-accent-tint text-accent-ink",
    attention: "bg-field text-status-needs-ink",
    orange: "bg-orange-tint text-orange",
    green: "bg-green-tint text-green",
    red: "bg-red-tint text-red",
    neutral: "bg-field text-ink-2",
  };
  return <span className={cx("inline-flex h-5 shrink-0 items-center whitespace-nowrap rounded-full px-2 text-[11px] font-medium", tones[tone], className)}>{children}</span>;
}
