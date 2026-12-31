// Seasonal re-entry card for Persona Annual Review on the Token Usage page (views/machines/TokenSection.tsx).
// Shown whenever in_window === true and total_tokens > 0 (even after seen === true); clicking stashes the current
// return path and navigates to the standalone /annual-review route without importing any review page assets here.
import { useEffect, useState } from "react";
import { formatNumber, t } from "../../i18n";
import { fetchAnnualReview, type AnnualReview } from "../../lib/annual-review";
import { openAnnualReview } from "../../lib/annual-review-handoff";
import { useShownManager } from "../../lib/manager-choice";
import { formatTokens } from "../../lib/tokens";
import { Icon } from "../../ui/icons";

export function AnnualReviewBanner() {
  const manager = useShownManager();
  const [review, setReview] = useState<AnnualReview | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    let live = true;
    setReview(null);
    void fetchAnnualReview(undefined, controller.signal).then((data) => {
      if (!live || controller.signal.aborted) return;
      if (data && data.in_window && data.total_tokens > 0) {
        setReview(data);
      } else {
        setReview(null);
      }
    });
    return () => {
      live = false;
      controller.abort();
    };
  }, [manager]);

  if (!review) return null;

  return (
    <section
      data-annual-review-banner
      data-testid="annual-review-banner"
      className="mb-4 flex flex-wrap items-center justify-between gap-3 rounded-card border border-line bg-surface px-4 py-3.5 shadow-card"
    >
      <div className="flex min-w-0 flex-col gap-0.5">
        <span className="inline-flex items-center gap-1.5 text-submeta font-semibold tracking-wider text-orange uppercase">
          <Icon name="sparkles" size={13} />
          {t("annual-review.banner_kicker", { year: review.year })}
        </span>
        <h2 className="text-card-title font-semibold text-ink">
          {t("annual-review.banner_title", { year: review.year })}
        </h2>
        <p className="text-label text-ink-2 tabular-nums">
          {t("annual-review.banner_meta", {
            tokens: formatTokens(review.total_tokens),
            days: formatNumber(review.active_days),
          })}
        </p>
      </div>

      <button
        type="button"
        onClick={() => openAnnualReview(review)}
        data-testid="annual-review-reopen"
        className="button-press inline-flex shrink-0 items-center gap-2 rounded-control border border-line-strong bg-inset px-3.5 py-2 text-label font-semibold text-ink transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
      >
        <Icon name="mail" size={15} />
        {t("annual-review.banner_action", { year: review.year })}
        <Icon name="arrow-right" size={14} />
      </button>
    </section>
  );
}
