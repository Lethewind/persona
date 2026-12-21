/**
 * Pure TypeScript 4-Morph visual calibration matrix and WCAG 2.1 contrast engine
 * (Mate 90 Pro straight slab, Mate X7 unfolded dual-fold, Mate X7 Hover-Flex tabletop,
 * and Mate XT tri-fold across Light/Dark themes and 0.85x–3.2x font scales).
 *
 * Zero ArkUI / `@kit.*` imports; ArkTS-strict compatible.
 */

import type { FoldPostureKind } from './FoldPosture';

export type VisualMorphKind = 'slab' | 'dual_unfolded' | 'hover_flex' | 'tri_fold';

export type FontScaleBand = 'compact' | 'standard' | 'large' | 'elder';

export type MorphChromeDensity = 'compact' | 'regular' | 'comfortable';

export interface MorphVisualMetrics {
  readonly morph: VisualMorphKind;
  readonly fontBand: FontScaleBand;
  readonly density: MorphChromeDensity;
  readonly pagePaddingVp: number;
  readonly cardPaddingVp: number;
  readonly sectionGapVp: number;
  readonly itemGapVp: number;
  readonly cardRadiusVp: number;
  readonly panelRadiusVp: number;
  readonly controlRadiusVp: number;
  readonly readingMaxWidthVp: number;
  readonly modalWidthPercent: string;
  readonly modalMaxWidthVp: number;
  readonly minTouchTargetVp: number;
  readonly allowMultiColumnCards: boolean;
  readonly dark: boolean;
  readonly hairlineOpacity: number;
}

export interface RgbaColor {
  readonly a: number;
  readonly r: number;
  readonly g: number;
  readonly b: number;
}

export const MIN_FONT_SCALE: number = 0.85;
export const MAX_FONT_SCALE: number = 3.2;

export function clampFontScale(fontScale: number): number {
  if (!Number.isFinite(fontScale) || fontScale <= 0) {
    return 1.0;
  }
  return Math.max(MIN_FONT_SCALE, Math.min(MAX_FONT_SCALE, fontScale));
}

export function classifyFontScaleBand(fontScale: number): FontScaleBand {
  const s = clampFontScale(fontScale);
  if (s < 1.0) return 'compact';
  if (s < 1.25) return 'standard';
  if (s < 1.75) return 'large';
  return 'elder';
}

export function classifyVisualMorph(
  posture: FoldPostureKind,
  isTriFold: boolean,
  windowWidthVp: number
): VisualMorphKind {
  if (posture === 'hover_tabletop') return 'hover_flex';
  if (posture === 'trifold_unfolded' || posture === 'trifold_angled') return 'tri_fold';
  if (posture === 'dual_unfolded' || posture === 'book_half_open') return 'dual_unfolded';
  if (posture === 'cover') return 'slab';
  // Straight posture fallback for wide desktop/tablet or split windows.
  const w = Number.isFinite(windowWidthVp) && windowWidthVp > 0 ? windowWidthVp : 0;
  if (w >= 980 && isTriFold) return 'tri_fold';
  if (w >= 680) return 'dual_unfolded';
  return 'slab';
}

export function resolveMorphVisualMetricsFromBand(
  morph: VisualMorphKind,
  fontBand: FontScaleBand,
  isCompactSlabWidth: boolean,
  dark: boolean
): MorphVisualMetrics {
  const isElder = fontBand === 'elder';

  let density: MorphChromeDensity = 'regular';
  if (morph === 'slab' && (isCompactSlabWidth || fontBand === 'compact')) {
    density = 'compact';
  } else if (morph === 'tri_fold' && !isElder) {
    density = 'comfortable';
  } else if (morph === 'dual_unfolded' && fontBand === 'standard') {
    density = 'comfortable';
  }

  let pagePaddingVp: number = 16;
  let cardPaddingVp: number = 12;
  let sectionGapVp: number = 12;
  let itemGapVp: number = 8;
  let readingMaxWidthVp: number = 640;
  let modalWidthPercent: string = '94%';
  let modalMaxWidthVp: number = 560;

  if (morph === 'slab') {
    pagePaddingVp = isCompactSlabWidth || isElder ? 12 : 16;
    cardPaddingVp = 12;
    sectionGapVp = 12;
    itemGapVp = 8;
    readingMaxWidthVp = 640;
    modalWidthPercent = '94%';
    modalMaxWidthVp = 560;
  } else if (morph === 'hover_flex') {
    pagePaddingVp = 16;
    cardPaddingVp = 12;
    sectionGapVp = 12;
    itemGapVp = 8;
    readingMaxWidthVp = 640;
    modalWidthPercent = isElder ? '94%' : '90%';
    modalMaxWidthVp = 680;
  } else if (morph === 'dual_unfolded') {
    pagePaddingVp = 20;
    cardPaddingVp = 16;
    sectionGapVp = 16;
    itemGapVp = 8;
    readingMaxWidthVp = 680;
    modalWidthPercent = isElder ? '94%' : '88%';
    modalMaxWidthVp = 720;
  } else {
    // tri_fold (Mate XT 3-pane cockpit)
    pagePaddingVp = 24;
    cardPaddingVp = 16;
    sectionGapVp = 16;
    itemGapVp = fontBand === 'standard' || fontBand === 'large' ? 12 : 8;
    readingMaxWidthVp = 720;
    modalWidthPercent = isElder ? '88%' : '82%';
    modalMaxWidthVp = 840;
  }

  return {
    morph,
    fontBand,
    density,
    pagePaddingVp,
    cardPaddingVp,
    sectionGapVp,
    itemGapVp,
    cardRadiusVp: 14,
    panelRadiusVp: 22,
    controlRadiusVp: 10,
    readingMaxWidthVp,
    modalWidthPercent,
    modalMaxWidthVp,
    minTouchTargetVp: isElder ? 48 : 44,
    allowMultiColumnCards: morph !== 'slab' && !isElder,
    dark,
    hairlineOpacity: dark ? 0.16 : 0.10
  };
}

export function resolveMorphVisualMetrics(
  posture: FoldPostureKind,
  isTriFold: boolean,
  windowWidthVp: number,
  fontScale: number,
  dark: boolean
): MorphVisualMetrics {
  const morph = classifyVisualMorph(posture, isTriFold, windowWidthVp);
  const scale = clampFontScale(fontScale);
  const fontBand = classifyFontScaleBand(scale);
  const w = Number.isFinite(windowWidthVp) && windowWidthVp > 0 ? windowWidthVp : 0;
  const isCompactSlabWidth = morph === 'slab' && w > 0 && w <= 380;
  return resolveMorphVisualMetricsFromBand(morph, fontBand, isCompactSlabWidth, dark);
}

/**
 * Parses a hex color literal in `#RGB`, `#RRGGBB`, or HarmonyOS `#AARRGGBB` (ARGB) format.
 * Returns `null` on malformed input.
 */
export function parseHexColor(hex: string): RgbaColor | null {
  if (typeof hex !== 'string') return null;
  const trimmed = hex.trim();
  if (!trimmed.startsWith('#')) return null;
  const body = trimmed.slice(1);
  if (!/^[0-9a-fA-F]+$/.test(body)) return null;
  if (body.length === 3) {
    const r = parseInt(body[0] + body[0], 16) / 255;
    const g = parseInt(body[1] + body[1], 16) / 255;
    const b = parseInt(body[2] + body[2], 16) / 255;
    return { a: 1.0, r, g, b };
  }
  if (body.length === 6) {
    const r = parseInt(body.slice(0, 2), 16) / 255;
    const g = parseInt(body.slice(2, 4), 16) / 255;
    const b = parseInt(body.slice(4, 6), 16) / 255;
    return { a: 1.0, r, g, b };
  }
  if (body.length === 8) {
    // HarmonyOS resources use #AARRGGBB (alpha first).
    const a = parseInt(body.slice(0, 2), 16) / 255;
    const r = parseInt(body.slice(2, 4), 16) / 255;
    const g = parseInt(body.slice(4, 6), 16) / 255;
    const b = parseInt(body.slice(6, 8), 16) / 255;
    return { a, r, g, b };
  }
  return null;
}

export function compositeForegroundOverOpaque(fg: RgbaColor, bg: RgbaColor): RgbaColor {
  const alpha = Math.max(0, Math.min(1, fg.a));
  return {
    a: 1.0,
    r: fg.r * alpha + bg.r * (1 - alpha),
    g: fg.g * alpha + bg.g * (1 - alpha),
    b: fg.b * alpha + bg.b * (1 - alpha)
  };
}

function linearizeChannel(channel: number): number {
  const c = Math.max(0, Math.min(1, channel));
  return c <= 0.04045 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
}

export function relativeLuminance(color: RgbaColor): number {
  return (
    0.2126 * linearizeChannel(color.r) +
    0.7152 * linearizeChannel(color.g) +
    0.0722 * linearizeChannel(color.b)
  );
}

/**
 * Computes W3C WCAG 2.1 contrast ratio between a foreground hex and an opaque background hex.
 * Fails closed (returns `0`) if either string is invalid or the background is translucent (`a < 0.999`).
 */
export function contrastRatioHex(fgHex: string, bgHex: string): number {
  const fg = parseHexColor(fgHex);
  const bg = parseHexColor(bgHex);
  if (!fg || !bg || bg.a < 0.999) return 0;
  const blended = compositeForegroundOverOpaque(fg, bg);
  const l1 = relativeLuminance(blended);
  const l2 = relativeLuminance(bg);
  const lighter = Math.max(l1, l2);
  const darker = Math.min(l1, l2);
  return (lighter + 0.05) / (darker + 0.05);
}

export function meetsWcagAA(fgHex: string, bgHex: string, largeText: boolean = false): boolean {
  const threshold = largeText ? 3.0 : 4.5;
  return contrastRatioHex(fgHex, bgHex) >= threshold;
}
