// The text size as a number, for text measured in script (SVG labels, axis room, canvas widths; #51472). Its own file,
// imported only by the views that measure, so the first screen does not carry it (look.ts loads at start).
import { createContext, createElement, useContext, useSyncExternalStore, type ReactNode } from "react";
import { subscribe, textSize, type TextSize } from "./look";

/** Each text size's factor, the value styles.css gives --text-scale (`calc(12 / 13)`, unset, `calc(14 / 13)`). Read
 *  from the saved choice, not the computed property: that reads back as the `calc()` string, which is not a number. */
export const TEXT_SCALES: Readonly<Record<TextSize, number>> = { small: 12 / 13, standard: 1, large: 14 / 13 };

const standard = (): TextSize => "standard";

/** A subtree's own factor, where it sets --text-scale itself (a shared picture draws at Standard whatever the page's
 *  text size); null where the page's text size applies. */
const TextScaleOverride = createContext<number | null>(null);

/** Measure the subtree at `scale` (1 by default), as it is drawn: wrap the children of an element whose style sets
 *  `--text-scale` to the same value (ExportImage.tsx's staging and export trees). */
export function FixedTextScale({ scale = 1, children }: { scale?: number; children: ReactNode }) {
  return createElement(TextScaleOverride.Provider, { value: scale }, children);
}

/** The factor text in this subtree is drawn at: the subtree's own (FixedTextScale) or the page's text size
 *  (TEXT_SCALES); re-renders when the user changes the text size. A server render draws at Standard, where
 *  --text-scale is 1. */
export function useTextScale(): number {
  const fixed = useContext(TextScaleOverride);
  const size = useSyncExternalStore(subscribe, textSize, standard);
  return fixed ?? TEXT_SCALES[size];
}
