// Health's starter (#36574): what a new health chat opens on, in both layouts. It is the main chat's new-conversation
// screen (views/chat/ChatEmptyState.tsx: its head, prompt row and note) with Health's own icon, words and prompts. A
// prompt fills the box and is not sent, so an example such as a weight can be changed first.
import { t } from "../../i18n";
import { STARTER_CHIP } from "../../views/chat/ChatEmptyState";

/** Health's color, as the sidebar's entry and the iPhone's Health page have it. */
export const HEALTH_PINK = "var(--hue-pink)";

/** A Health prompt or the report upload: the main chat's prompt, wrapping when a language makes it long. */
export const HEALTH_CHIP = `${STARTER_CHIP} max-w-full text-balance disabled:cursor-default disabled:opacity-60`;

export const healthPrompts = () => [t("health.suggestion_sleep"), t("health.suggestion_steps"), t("health.suggestion_log")];
