import { useId, type ReactNode } from "react";
import { t } from "../../i18n";
import { useTopicsBarSetting } from "../display-placement-edits";
import { stateName } from "../../lib/state-labels";
import { hue } from "../../lib/extension-ui-colors";
import { useNavRailSide } from "../../lib/nav-rail-side";
import { PHONE_NAV_MODES, type PhoneNavMode } from "../../lib/phone-nav";
import { BUILTIN_PAGE_COLORS, SIDEBAR_ICON_MODES, type SidebarIconMode } from "../../lib/sidebar-icons";
import { Collapse, cx } from "../../ui/atoms";
import { CodingAgentAvatar } from "../../ui/CodingAgentAvatar";
import { Icon, type IconName } from "../../ui/icons";
import { TRAY_HEIGHTS, type ChatComposerWidth, type ChatWidth, type SurfaceStyle, type TrayHeight } from "../../ui/look";
import { onSegmentKey } from "../../ui/Segmented";
import { PersonaProgressOrbit, StatusMark } from "../../ui/StatusMark";
import { PersonaAvatar } from "../assistant/Persona";

const previewPanel = "mx-4 mb-3.5 rounded-card border border-line bg-inset/70 px-3.5 py-3";

export function ReplyHighlightPreview({ selected }: { selected: boolean }) {
  return (
    <div className="mx-4 mt-1 mb-3 grid grid-cols-1 gap-2 sm:grid-cols-2" aria-hidden="true">
      {(["before", "after"] as const).map((state) => (
        <div
          key={state}
          data-reply-highlight-preview={state}
          data-selected={(state === "after") === selected}
          className={cx("min-w-0 rounded-control border bg-inset p-2.5", (state === "after") === selected ? "border-accent" : "border-line")}
        >
          <p className="mb-2 text-label font-medium text-ink-2">{t("ui-look.reply_highlight_" + state)}</p>
          <div data-reply-preview-prose className="prose-j prose-sm">
            <h3>{t("ui-look.reply_highlight_heading")}</h3>
            <p><strong>{t("ui-look.reply_highlight_bold")}</strong> <code>logs/</code></p>
            <p><a>{t("ui-look.reply_highlight_link")}</a></p>
          </div>
        </div>
      ))}
    </div>
  );
}

const agentExamples = [
  { name: "Claude", session: { agent: "claude", host: "orca" } },
  { name: "Codex", session: { agent: "codex", host: "herdr" } },
  { name: "Antigravity", session: { agent: "agy", host: "paseo" } },
];

export function AgentIconPreview() {
  return (
    <div className={previewPanel} data-appearance-preview="agent-icons" aria-hidden="true">
      <p className="text-submeta font-medium text-ink-3">{t("ui-look.appearance_preview")}</p>
      <div className="mx-auto mt-2 grid max-w-sm grid-cols-3 gap-2 text-center">
        {agentExamples.map(({ name, session }) => (
          <div key={name} className="flex min-w-0 flex-col items-center gap-1.5">
            <CodingAgentAvatar session={session} size={20} ring="surface" decorative />
            <span className="text-submeta text-ink-2">{name}</span>
          </div>
        ))}
      </div>
    </div>
  );
}

type ChoiceProps<T> = { value: T; onChange: (value: T) => void };

function PreviewChoices<T extends string>({
  anchor, label, hint, value, onChange, options,
}: ChoiceProps<T> & {
  anchor: string;
  label: string;
  hint: string;
  options: readonly { value: T; label: string; sketch: ReactNode }[];
}) {
  const hintId = useId();
  return (
    <div className="px-4 py-3" data-settings-row={anchor}>
      <div className="text-meta text-ink">{label}</div>
      <p id={hintId} data-row-hint="" className="mt-0.5 text-submeta leading-snug text-ink-3">{hint}</p>
      <div
        role="radiogroup"
        aria-label={label}
        aria-describedby={hintId}
        data-appearance-preview={anchor}
        className="mt-3 grid grid-cols-2 gap-2"
      >
        {options.map((option, index) => {
          const selected = value === option.value;
          return (
            <button
              key={option.value}
              type="button"
              role="radio"
              aria-checked={selected}
              aria-label={option.label}
              tabIndex={selected ? 0 : -1}
              onClick={() => onChange(option.value)}
              onKeyDown={(event) => onSegmentKey(event, index, options.length, (next) => onChange(options[next].value))}
              className={cx(
                "flex min-w-0 flex-col gap-2 rounded-card border p-2.5 text-left focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent",
                selected ? "border-accent bg-accent-tint ring-1 ring-accent" : "border-line bg-inset/70 hover:bg-hover",
              )}
            >
              <span className="flex items-center justify-between gap-1">
                <span className="text-label font-medium text-ink">{option.label}</span>
                <Icon name="check" size={14} stroke={2.4} className={cx("shrink-0 text-accent", !selected && "invisible")} />
              </span>
              <span aria-hidden="true" className="block w-full">{option.sketch}</span>
            </button>
          );
        })}
      </div>
    </div>
  );
}

function PreviewSample({ label, selected, disabled, onSelect, children }: {
  label: string;
  selected: boolean;
  disabled?: boolean;
  onSelect?: () => void;
  children: ReactNode;
}) {
  return (
    <button
      type="button"
      aria-pressed={selected}
      disabled={disabled}
      data-selected={selected}
      onClick={onSelect}
      className={cx(
        "relative flex min-w-0 flex-1 flex-col items-center gap-1.5 rounded-card border p-1.5 transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-60",
        selected ? "border-accent bg-accent-tint" : "border-line bg-inset/70 hover:bg-hover",
        !disabled && "cursor-pointer",
      )}
    >
      <span aria-hidden="true" className="flex w-full justify-center">{children}</span>
      <span className="max-w-full text-center text-submeta font-medium leading-snug text-ink">{label}</span>
      {selected && (
        <span aria-hidden="true" className="absolute top-2.5 right-2.5 flex size-5 items-center justify-center rounded-full bg-surface text-accent">
          <Icon name="check" size={14} stroke={2.4} />
        </span>
      )}
    </button>
  );
}

function WindowMaterialSketch({ translucency }: { translucency: number }) {
  // Both samples cover the same backdrop. Scale the blur down for the small window.
  const opacity = 100 - translucency * 0.62;
  return (
    <span className="relative block h-20 w-full max-w-48 overflow-hidden rounded-control border border-line bg-inset">
      <span className="absolute top-2.5 left-2.5 h-8 w-2/3 rounded-card bg-accent/40" />
      <span className="absolute right-2.5 bottom-2.5 h-8 w-1/2 rounded-card bg-ink-3/40" />
      <span
        data-material-translucency={translucency}
        className="absolute inset-x-3 inset-y-3 flex flex-col justify-center gap-1.5 rounded-control border border-line-strong px-3"
        style={{
          backgroundColor: `color-mix(in srgb, var(--tone-canvas, var(--surface)) ${opacity}%, transparent)`,
          backdropFilter: translucency ? `blur(${translucency / 25}px)` : undefined,
        }}
      >
        <span className="h-1 w-2/3 rounded-full bg-ink-2" />
        <span className="h-0.5 w-1/3 rounded-full bg-ink-3" />
      </span>
    </span>
  );
}

export function WindowMaterialPreview({ value, translucency, options, onChange, disabled }: {
  value: SurfaceStyle;
  translucency: number;
  options: readonly { v: SurfaceStyle; label: string }[];
  onChange?: (value: SurfaceStyle) => void;
  disabled?: boolean;
}) {
  return (
    <div className="mx-4 mb-3.5 flex gap-2" data-appearance-preview="surface-style">
      {options.map(({ v, label }) => (
        <PreviewSample
          key={v}
          label={label}
          selected={v === value}
          disabled={disabled}
          onSelect={onChange ? () => onChange(v) : undefined}
        >
          <WindowMaterialSketch translucency={v === "liquid-glass" ? translucency : 0} />
        </PreviewSample>
      ))}
    </div>
  );
}

/** The widths each preset sets in styles.css (--chat-stream-max, and --chat-composer-max when wider); look.test.ts
 *  keeps them in step. Both bars scale against Wide's wider message box (1224 px), so the overhang always reads. */
const CHAT_WIDTH_PIXELS: Record<ChatWidth, { stream: number; wider: number }> = {
  focus: { stream: 760, wider: 824 },
  comfort: { stream: 880, wider: 944 },
  wide: { stream: 1160, wider: 1224 },
};

/** Both choices as one live sketch: the transcript column above, the message box below, equal in "match" and overhanging
 *  by 64 px in "wide". */
export function ChatWidthPreview({ width, composer }: { width: ChatWidth; composer: ChatComposerWidth }) {
  const percent = (pixels: number) => `${((pixels / CHAT_WIDTH_PIXELS.wide.wider) * 100).toFixed(2)}%`;
  const { stream, wider } = CHAT_WIDTH_PIXELS[width];
  return (
    <div className="mx-4 mb-3.5 rounded-card bg-inset px-3.5 py-3" data-appearance-preview="chat-width" aria-hidden="true">
      <div className="mx-auto flex h-24 w-full max-w-sm flex-col items-center justify-center gap-2">
        <span
          data-preview-chat-stream
          className="flex h-10 flex-col justify-center gap-1.5 rounded-control bg-surface px-2"
          style={{ width: percent(stream) }}
        >
          <span className="h-0.5 w-2/3 rounded-full bg-ink-3/40" />
          <span className="h-0.5 w-1/2 rounded-full bg-ink-3/40" />
        </span>
        <span
          data-preview-chat-composer
          className="flex h-8 items-center gap-1.5 rounded-full bg-surface px-2"
          style={{ width: percent(composer === "wide" ? wider : stream) }}
        >
          <span className="h-1 flex-1 rounded-full bg-field" />
          <span className="size-3 rounded-full bg-ink-3/40" />
        </span>
      </div>
    </div>
  );
}

export function TrayHeightPreview({ value, onChange, disabled }: {
  value: TrayHeight;
  onChange?: (value: TrayHeight) => void;
  disabled?: boolean;
}) {
  return (
    <div className="mx-4 mb-3.5 flex gap-2" data-appearance-preview="tray-height">
      {TRAY_HEIGHTS.map((height) => (
        <PreviewSample
          key={height}
          label={`${height}%`}
          selected={height === value}
          disabled={disabled}
          onSelect={onChange ? () => onChange(height) : undefined}
        >
          <span className="relative block h-16 w-full overflow-hidden rounded-control border border-line bg-surface">
            <span className="flex flex-col gap-1 p-1.5">
              <span className="h-0.5 w-2/3 rounded-full bg-ink-3/40" />
              <span className="h-0.5 w-1/2 rounded-full bg-ink-3/40" />
            </span>
            <span
              data-preview-tray-height={height}
              className={cx(
                "absolute inset-x-0 bottom-0 flex flex-col items-center gap-1.5 rounded-control border-t p-1",
                height === value ? "border-accent bg-accent-tint" : "border-line-strong bg-inset",
              )}
              style={{ height: `${height}%` }}
            >
              <span className="h-0.5 w-1/3 rounded-full bg-ink-3" />
              <span className="h-1 w-2/3 rounded-full bg-ink-3/40" />
              <span className="h-1 w-2/3 rounded-full bg-ink-3/40" />
            </span>
          </span>
        </PreviewSample>
      ))}
    </div>
  );
}

const sidebarRows = [
  { icon: "home", label: "sidebar.main_chat", color: undefined },
  { icon: "inbox", label: "sidebar.nav_inbox", color: BUILTIN_PAGE_COLORS.inbox },
  { icon: "todo", label: "sidebar.nav_todos", color: BUILTIN_PAGE_COLORS.todos },
  { icon: "book", label: "sidebar.nav_kb", color: BUILTIN_PAGE_COLORS.kb },
] as const;

function SidebarSketch({ colored }: { colored: boolean }) {
  return (
    <span className="mx-auto flex max-w-36 flex-col gap-1 rounded-control border border-line bg-surface p-2">
      {sidebarRows.map(({ icon, label, color }) => (
        <span key={icon} className="flex min-w-0 items-center gap-1.5 text-submeta leading-snug text-ink-2">
          <Icon name={icon} size={14} className="shrink-0 text-ink-3" style={colored && color ? { color: hue(color) } : undefined} />
          {t(label)}
        </span>
      ))}
    </span>
  );
}

export function SidebarIconPreviews(props: ChoiceProps<SidebarIconMode>) {
  return (
    <PreviewChoices
      {...props}
      anchor="sidebar-icons"
      label={t("ui-look.sidebar_icons")}
      hint={t("ui-look.sidebar_icons_hint")}
      options={SIDEBAR_ICON_MODES.map((value) => ({
        value,
        label: t(`ui-look.sidebar_icons_${value}`),
        sketch: <SidebarSketch colored={value === "colored"} />,
      }))}
    />
  );
}

const messageTicks = ["w-1.5", "w-2.5", "w-2", "w-1.5"];

export function ConversationPreview() {
  const { shown: topicsShown } = useTopicsBarSetting();
  const side = useNavRailSide();

  return (
    <div className={previewPanel} data-appearance-preview="conversation" aria-hidden="true">
      <p className="text-submeta font-medium text-ink-3">{t("ui-look.appearance_preview")}</p>
      <div className="mx-auto mt-2.5 flex aspect-video max-w-xs flex-col overflow-hidden rounded-control border border-line bg-surface">
        <div data-topics-shown={topicsShown}>
          <Collapse open={topicsShown} className="motion-reduce:transition-none">
            <div className="flex items-center justify-between gap-2 border-b border-line bg-inset px-2.5 py-1.5 text-submeta text-ink-2">
              {t("ui-look.appearance_preview_topic")}
              <Icon name="chevron" size={10} className="shrink-0" />
            </div>
          </Collapse>
        </div>
        <div className="relative flex min-h-0 flex-1 flex-col justify-center gap-2 px-6 py-2">
          <div className="mr-auto flex w-2/3 flex-col gap-1 rounded-control bg-hover px-2.5 py-2">
            <span className="h-1 w-full rounded-full bg-line-strong" />
            <span className="h-1 w-2/3 rounded-full bg-line-strong" />
          </div>
          <div className="ml-auto flex w-1/2 flex-col gap-1 rounded-control bg-user-bubble px-2.5 py-2">
            <span className="h-1 w-full rounded-full bg-accent/20" />
            <span className="h-1 w-2/3 rounded-full bg-accent/20" />
          </div>
          <div
            data-message-rail={side}
            className={cx(
              "absolute inset-y-0 flex flex-col justify-center gap-1.5",
              side === "left" ? "left-1.5 items-start" : "right-1.5 items-end",
            )}
          >
            {messageTicks.map((width, index) => (
              <span key={index} className={cx("h-0.5 rounded-full", width, index === 1 ? "bg-accent" : "bg-ink-3/40")} />
            ))}
          </div>
        </div>
      </div>
    </div>
  );
}

const phoneTabs = ["home", "agent", "at", "gear"] satisfies IconName[];

function PhoneSketch({ mode }: { mode: PhoneNavMode }) {
  return (
    <span className="mx-auto flex h-24 w-16 flex-col overflow-hidden rounded-card border border-line-strong bg-surface">
      {mode === "switch" && (
        <span className="mx-2 mt-2 flex gap-0.5 rounded-full bg-hover p-0.5">
          <span className="h-1.5 flex-1 rounded-full bg-accent" />
          <span className="h-1.5 flex-1 rounded-full bg-line-strong" />
        </span>
      )}
      <span className="flex flex-1 flex-col gap-1.5 px-2 py-2">
        <span className="h-2 w-2/3 rounded-full bg-inset" />
        <span className="ml-auto h-2 w-1/2 rounded-full bg-accent-tint" />
        <span className="h-2 w-2/3 rounded-full bg-inset" />
        <span className="mt-auto h-2 rounded-full border border-line bg-inset/70" />
      </span>
      {mode === "tabs" && (
        <span className="grid grid-cols-4 border-t border-line-strong bg-hover py-1">
          {phoneTabs.map((icon, index) => (
            <Icon key={icon} name={icon} size={10} className={cx("mx-auto", index === 0 ? "text-accent" : "text-ink-2")} />
          ))}
        </span>
      )}
    </span>
  );
}

export function PhoneNavPreviews(props: ChoiceProps<PhoneNavMode>) {
  return (
    <PreviewChoices
      {...props}
      anchor="phone-nav"
      label={t("ui-look.phone_nav")}
      hint={t("ui-look.phone_nav_hint")}
      options={PHONE_NAV_MODES.map((value) => ({
        value,
        label: t(`ui-look.phone_nav_${value}`),
        sketch: <PhoneSketch mode={value} />,
      }))}
    />
  );
}

function PreviewRow({ title, mark, disclosure, selected }: {
  title: string;
  mark: ReactNode;
  disclosure?: "collapsed" | "expanded" | "spacer";
  selected?: boolean;
}) {
  return (
    <div className={cx("sidebar-row flex items-center gap-1.5 rounded-control ps-1.5 pe-2 text-submeta", selected && "bg-hover-2 font-medium")}>
      {disclosure && <span className="sidebar-conversation-disclosure flex shrink-0 items-center justify-center text-ink-3" data-conversation-preview-slot={disclosure}>
        {disclosure !== "spacer" && <Icon name={disclosure === "expanded" ? "chevron" : "chevronRight"} size={10} />}
      </span>}
      <span className="relative inline-flex shrink-0 items-center justify-center">{mark}</span>
      <span className="min-w-0 truncate">{title}</span>
    </div>
  );
}

/** One illustrative sidebar follows the setting as it is toggled. */
export function SidebarConversationTreePreview({ enabled }: { enabled: boolean }) {
  return (
    <figure data-sidebar-conversation-tree-preview={enabled ? "on" : "off"} className="mx-4 mb-3.5 max-w-sm rounded-card border border-line bg-inset/70 px-3 py-2.5">
      <figcaption className="mb-1.5 text-submeta font-medium text-ink-3">{t("ui-look.sidebar_conversation_tree_preview")}</figcaption>
      <div aria-hidden="true" className="text-ink">
        <PreviewRow title={t("sidebar.main_chat")} selected disclosure={enabled ? "expanded" : undefined} mark={<>
          <PersonaAvatar size={18} />
          {enabled && <PersonaProgressOrbit />}
        </>} />
        {enabled && <div className="sidebar-conversation-children" data-conversation-preview-children="main">
          <div className="sidebar-row flex items-center gap-1.5 px-2 text-submeta">
            <Icon name="todo" size={13} className="shrink-0 text-ink-3" />
            <span className="min-w-0 flex-1 truncate">{t("ui-look.sidebar_conversation_tree_preview_task")}</span>
            <span className="shrink-0 text-orange">{stateName("working")}</span>
          </div>
        </div>}

        <div className="mt-1 px-1.5 text-submeta font-medium text-ink-3">{t("sidebar.directions")}</div>
        <PreviewRow title={t("ui-look.sidebar_conversation_tree_preview_pinned")} disclosure="collapsed" mark={<StatusMark state="idle" size="sm" label={false} />} />

        <div className="mt-1 px-1.5 text-submeta font-medium text-ink-3">{t("sidebar.recent_chats")}</div>
        <PreviewRow title={t("ui-look.sidebar_conversation_tree_preview_recent")} disclosure={enabled ? "expanded" : undefined} mark={<StatusMark state={enabled ? "working" : "idle"} size="sm" label={false} />} />
        {enabled && <div className="sidebar-conversation-children" data-conversation-preview-children="recent">
          <div data-conversation-preview-agent className="sidebar-row flex items-center gap-1.5 px-2 text-submeta">
            <StatusMark state="working" size="sm" label={false} />
            <CodingAgentAvatar session={{ agent: "codex" }} size={16} markSize={15} ring="surface" decorative />
            <span className="min-w-0 flex-1 truncate">{t("ui-look.sidebar_conversation_tree_preview_agent")}</span>
            <span className="shrink-0 text-orange">{stateName("working")}</span>
          </div>
        </div>}
        <PreviewRow title={t("ui-look.sidebar_conversation_tree_preview_plain")} disclosure={enabled ? "spacer" : undefined} mark={<StatusMark state="idle" size="sm" label={false} />} />
      </div>
    </figure>
  );
}
