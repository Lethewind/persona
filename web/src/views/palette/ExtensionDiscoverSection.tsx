// Extensions & capabilities section of ⌘K global search (docs/extensions/extensions.md "Task discovery", #31301):
// displays TaskOffer results from GET /api/v1/extensions/-/discover with verified provenance, zero-config readiness,
// client tier cues, and one-click routing to open, configure, or review installation consent.
import { forwardRef, useEffect, useRef } from "react";
import { t } from "../../i18n";
import {
  discoverExtensions,
  offerActionBadge,
  offerClientTierBadge,
  offerKey,
  offerProvenanceBadge,
  offerTarget,
  type OfferBadgeTone,
  type OfferNavigationTarget,
  type TaskOffer,
} from "../../lib/extension-discover";
import { navigate, type Route } from "../../lib/router";
import { cx, Pill } from "../../ui/atoms";
import { ExtensionLogo } from "../../ui/ExtensionLogo";
import { Icon } from "../../ui/icons";

export interface ExtensionOfferRow {
  kind: "extension";
  key: string;
  offer: TaskOffer;
}

const PILL_TONE: Record<OfferBadgeTone, "accent" | "green" | "orange" | undefined> = {
  accent: "accent",
  green: "green",
  orange: "orange",
  gray: undefined,
};

const EMPTY_EXTENSION_ROWS: ExtensionOfferRow[] = [];

/** Debounced extension discovery driver loaded on demand when the user types in ⌘K. */
export function ExtensionDiscoverDriver({
  active,
  scope,
  currentScope,
  query,
  manager,
  discover,
  onChange,
}: {
  active: boolean;
  scope: string;
  currentScope: () => boolean;
  query: string;
  manager?: string;
  discover?: (query: string, signal: AbortSignal) => Promise<TaskOffer[]>;
  onChange: (rows: ExtensionOfferRow[]) => void;
}) {
  const discoverRef = useRef(discover);
  discoverRef.current = discover;
  const onChangeRef = useRef(onChange);
  onChangeRef.current = onChange;
  const hasDiscover = Boolean(discover);
  const seqRef = useRef(0);
  const asked = active ? query.trim() : "";

  useEffect(() => {
    const token = ++seqRef.current;
    onChangeRef.current(EMPTY_EXTENSION_ROWS);
    if (!asked) return;
    const ctrl = new AbortController();
    const id = window.setTimeout(() => {
      const req = discoverRef.current
        ? Promise.resolve().then(() => discoverRef.current!(asked, ctrl.signal))
        : discoverExtensions({ q: asked, limit: 6, manager: manager || undefined, signal: ctrl.signal });
      void req
        .then((offers) => {
          if (ctrl.signal.aborted || seqRef.current !== token || !currentScope()) return;
          const rows = Array.isArray(offers)
            ? offers.slice(0, 6).map((offer) => ({
                kind: "extension" as const,
                key: `ext:${offerKey(offer)}`,
                offer,
              }))
            : EMPTY_EXTENSION_ROWS;
          onChangeRef.current(rows);
        })
        .catch(() => {});
    }, 200);
    return () => {
      seqRef.current += 1;
      clearTimeout(id);
      ctrl.abort();
    };
  }, [asked, scope, currentScope, hasDiscover, manager]);

  return null;
}

/** Heading above the Extensions group inside ⌘K global search. */
export function ExtensionOfferHeading() {
  return (
    <div className="px-2.5 pt-2 pb-1 text-submeta font-medium tracking-[0.06em] text-ink-3 uppercase">
      {t("extension-discover.palette_heading")}
    </div>
  );
}

/** Route the chosen TaskOffer to its extension page, settings page, or market install consent preview. */
export function openOfferTarget(
  offer: TaskOffer,
  manager: string | undefined,
  onNavigate?: (route: Route) => void,
  onOpenExtension?: (offer: TaskOffer, target: OfferNavigationTarget) => void,
) {
  const target = offerTarget(offer, manager || undefined);
  if (onOpenExtension) {
    onOpenExtension(offer, target);
    return;
  }
  if (target.kind === "route") {
    if (onNavigate) onNavigate(target.route);
    else navigate(target.route);
    return;
  }
  navigate(target.path);
}

/** One extension discovery result row inside ⌘K global search, supporting keyboard arrow/Enter selection. */
export const ExtensionOfferResultRow = forwardRef<
  HTMLButtonElement,
  {
    row: ExtensionOfferRow;
    manager?: string;
    className: string;
    onMouseMove: () => void;
    onClick: () => void;
    option?: { id: string; role: "option"; "aria-selected": boolean };
  }
>(function ExtensionOfferResultRow({ row, manager, className, onMouseMove, onClick, option }, ref) {
  const { offer } = row;
  const provenance = offerProvenanceBadge(offer.provenance);
  const tier = offerClientTierBadge(offer.client_tier);
  const action = offerActionBadge(offer);
  const ready = offer.next_action === "open" || offer.next_action === "use";
  const subtitle = offer.problem || offer.description || offer.market_name || offer.publisher || "";

  return (
    <button
      ref={ref}
      type="button"
      {...option}
      data-extension-offer={offer.id}
      data-offer-action={offer.next_action ?? offer.install_state}
      onMouseMove={onMouseMove}
      onClick={onClick}
      className={className}
    >
      <ExtensionLogo
        url={offer.icon_url}
        manager={manager ?? ""}
        iconSize={14}
        className={cx(
          "flex size-7 shrink-0 items-center justify-center rounded-tile",
          ready ? "bg-accent-tint text-accent-ink" : "bg-inset text-ink-3 shadow-hairline",
        )}
      />
      <span className="min-w-0 flex-1">
        <span className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1">
          <span className="max-w-full truncate text-meta font-medium text-ink">{offer.name}</span>
          {provenance && (
            <Pill size="sm" tone={PILL_TONE[provenance.tone]} className="gap-1" data-offer-provenance={provenance.tier}>
              <Icon name={provenance.tier === "unsigned" ? "shieldAlert" : "shield"} size={10} className="shrink-0" />
              {t(provenance.shortKey)}
            </Pill>
          )}
          {offer.zero_config && (
            <Pill size="sm" tone="green" className="gap-1" data-offer-zero-config="true">
              <Icon name="spark" size={10} className="shrink-0" />
              {t("extension-discover.zero_config")}
            </Pill>
          )}
          <Pill size="sm" tone={PILL_TONE[tier.tone]} className="gap-1" data-offer-tier={tier.tier}>
            {t(tier.shortKey)}
          </Pill>
        </span>
        {subtitle && (
          <span className={cx("mt-0.5 block truncate text-label", offer.problem ? "text-orange" : "text-ink-3")}>
            {subtitle}
          </span>
        )}
      </span>
      <Pill size="sm" tone={PILL_TONE[action.tone]} className="shrink-0 gap-1" data-offer-cta="">
        {offer.next_action === "install" && <Icon name="download" size={10} className="shrink-0" />}
        {offer.next_action === "open" && <Icon name="arrowUpRight" size={10} className="shrink-0" />}
        {t(action.labelKey)}
      </Pill>
    </button>
  );
});
