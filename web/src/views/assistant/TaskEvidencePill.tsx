// Requested-vs-served evidence badge for task outcomes (#33451). The three states are text plus color plus an icon,
// never color alone. Unknown is neutral: a missing served receipt must never read as verified or as a downgrade.
import { t } from "../../i18n";
import { Pill } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import type { EvidenceState } from "../../lib/dispatch-usage-view";

const TONE: Record<EvidenceState, "green" | "orange" | "accent" | undefined> = {
  verified: "green",
  upgraded: "accent",
  downgraded: "orange",
  unknown: undefined, // the neutral inset pill: unknown evidence must not look like a state color
};

const ICON: Record<EvidenceState, IconName> = {
  verified: "check",
  upgraded: "chevronRight",
  downgraded: "warning",
  unknown: "info",
};

const LABEL_KEY: Record<EvidenceState, string> = {
  verified: "dispatch.evidence_verified",
  upgraded: "dispatch.evidence_upgraded",
  downgraded: "dispatch.evidence_downgraded",
  unknown: "dispatch.evidence_unknown",
};

export function EvidencePill({ state, title }: { state: EvidenceState; title?: string }) {
  return (
    <Pill tone={TONE[state]} size="sm" title={title} data-evidence={state}>
      <Icon name={ICON[state]} size={11} />
      {t(LABEL_KEY[state])}
    </Pill>
  );
}
