// Localized shortcut names and validation messages for the lazy help and settings surfaces; the palette's command names
// and scope headings are lib/shortcut-labels.ts, re-exported here. The eager dispatcher in shortcuts.ts keeps only ids,
// chords and flags, so these words load when one of those surfaces opens.
import { t } from "../i18n";
import { commandLabel, SHORTCUTS } from "./shortcut-labels";
import {
  chordText,
  currentPlatform,
  DIGITS,
  formatChord,
  modName,
  reservedWhy,
  type Bindings,
  type Check,
  type Chord,
  type LabeledLocalShortcut,
  type Platform,
} from "./shortcuts";
import { conflictOf, LOCAL_SHORTCUTS as STRUCTURAL_LOCAL_SHORTCUTS } from "./shortcuts-edit";

export { SCOPE_LABEL, SHORTCUTS } from "./shortcut-labels";
export const shortcutDef = (id: string) => SHORTCUTS.find((s) => s.id === id);

export const LOCAL_SHORTCUTS: readonly LabeledLocalShortcut[] = STRUCTURAL_LOCAL_SHORTCUTS.map((shortcut) => ({
  ...shortcut,
  label: t(`lib-shortcuts.local_${shortcut.id.replaceAll("-", "_")}`),
  ...(shortcut.id === "terminal-find" ? { note: t("lib-shortcuts.local_terminal_find_note") } : {}),
}));

/**
 * Whether `pressed` can be the chord of command `id`. `pressed` is what the user pressed (a Chord with `mod`); the
 * answer is the canonical chord, or why not: no Mod ("needs Ctrl"), a key chords do not use, a reserved chord, or
 * another command's ("already used by "X""). `bindings` are the chords as set (getConfigured): a command turned off keeps its chord.
 */
export function checkBinding(id: string, pressed: (Chord & { mod: boolean }) | null, bindings: Bindings, platform: Platform = currentPlatform()): Check {
  if (!pressed) return { ok: false, reason: "key", message: t("lib-shortcuts.check_key") };
  if (!pressed.mod) return { ok: false, reason: "mod", message: t("lib-shortcuts.check_mod", { mod: modName(platform) }) };
  const def = shortcutDef(id);
  let chord = chordText(pressed);
  // by the command, not its default chord: in a browser tab the computers' command has none (shortcuts.ts machineChord)
  if (def?.digits) {
    if (!/^[1-9]$/.test(pressed.key)) return { ok: false, reason: "digits", message: t("lib-shortcuts.check_digits") };
    chord = chordText({ ...pressed, key: DIGITS });
  }
  const why = reservedWhy(chord, platform);
  if (why) return { ok: false, reason: "reserved", message: t("lib-shortcuts.check_reserved", { chord: formatChord(chord, platform), why: t(`lib-shortcuts.reserved_${why}`) }) };
  const other = conflictOf(id, chord, bindings);
  if (other) return { ok: false, reason: "conflict", message: t("lib-shortcuts.check_conflict", { label: commandLabel(other.id) }), with: other.id, chord };
  return { ok: true, chord };
}
