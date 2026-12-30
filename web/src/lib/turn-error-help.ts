// The words of a model error's fix (lib/readiness.ts turnErrorFix): the title of its error card, the line under it and,
// where "Fix it" would say too little, its button. Few cold starts show such a card, so they are a chunk of their own,
// asked for once the first screen is drawn (views/after-paint.tsx turnErrorHelp).
import { t } from "../i18n";
import type { TurnFix } from "./readiness";

/** The words for `code`, with the launcher's `name` where the card is about it; null for an error that has no fix. */
export function turnErrorWords(code: string | undefined, name?: string): Pick<TurnFix, "title" | "detail" | "label"> | null {
  const title = (key: string) => name ? `${name} · ${t(key)}` : t(key);
  switch (code) {
    case "not_logged_in":
      // The built-in Claude launcher has its own sign-in path. Another launcher gets guidance naming it, and without
      // launcher metadata the card must not assume Claude Code (#10918; keeps #9366's words for `claude`).
      if (name && name.toLowerCase() !== "claude") {
        return { title: title("lib-readiness.turn_not_logged_in_other"), detail: t("lib-readiness.turn_not_logged_in_other_detail", { launcher: name }) };
      }
      if (!name) return { title: t("lib-readiness.turn_not_logged_in_other"), detail: t("lib-readiness.turn_not_logged_in_generic_detail") };
      return { title: title("lib-readiness.turn_not_logged_in"), detail: t("lib-readiness.turn_not_logged_in_detail") };
    case "auth_failed":
      return { title: title("lib-readiness.turn_auth_failed"), detail: t("lib-readiness.turn_auth_failed_detail") };
    case "model_route":
      return { title: title("lib-readiness.turn_model_route"), detail: t("lib-readiness.turn_model_route_detail") };
    case "tool_search_unsupported":
      // words that promise nothing more than a retry: a current node sends that gateway every tool from then on, an older
      // one does not, and the card can't tell which runs the chat
      return { title: t("lib-readiness.turn_tool_search_unsupported"), detail: t("lib-readiness.turn_tool_search_unsupported_detail") };
    case "safeguards":
    case "upstream_invalid_argument": {
      // No model is named.
      const refused = code === "safeguards";
      return {
        title: title(refused ? "lib-api-errors.safeguards" : "lib-readiness.turn_upstream_invalid_argument"),
        detail: t(refused ? "lib-readiness.turn_safeguards_detail" : "lib-readiness.turn_upstream_invalid_argument_detail"),
        label: t("lib-readiness.turn_upstream_invalid_argument_switch"),
      };
    }
  }
  return null;
}
