package persona.spacepro

import androidx.compose.ui.graphics.Color
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.state.SpatialAppearance
import persona.spacepro.ui.SpatialPalette
import persona.spacepro.ui.SpatialPalettes
import persona.spacepro.ui.SpatialTerminalAnsiTokens
import kotlin.math.max
import kotlin.math.min
import kotlin.math.pow

/**
 * Pure JVM WCAG 2.1 contrast and semantic token invariants for PICO Space Pro's
 * Light and Dark Cloud Crystal palettes (`SpatialPalettes` & `SpatialTerminalAnsiTokens`).
 */
class SpaceProCloudCrystalTokensTest {

    private val lightSpatialBackdrop = Color(0xFFDCE4EC)
    private val darkSpatialBackdrop = Color(0xFF0E1014)

    @Test
    fun resolveHonorsManualLightAndDarkOverridesIndependentlyOfSystemTheme() {
        assertEquals(SpatialPalettes.Light, SpatialPalettes.resolve(SpatialAppearance.Light, systemDark = false))
        assertEquals(SpatialPalettes.Light, SpatialPalettes.resolve(SpatialAppearance.Light, systemDark = true))
        assertEquals(SpatialPalettes.Dark, SpatialPalettes.resolve(SpatialAppearance.Dark, systemDark = false))
        assertEquals(SpatialPalettes.Dark, SpatialPalettes.resolve(SpatialAppearance.Dark, systemDark = true))
        assertEquals(SpatialPalettes.Light, SpatialPalettes.resolve(SpatialAppearance.System, systemDark = false))
        assertEquals(SpatialPalettes.Dark, SpatialPalettes.resolve(SpatialAppearance.System, systemDark = true))
    }

    @Test
    fun systemChromeInkTracksOsThemeForFloatingSystemTabBar() {
        val lightChromeInk = SpatialPalettes.systemChromeInk(systemDark = false)
        val darkChromeInk = SpatialPalettes.systemChromeInk(systemDark = true)
        assertNotEquals(lightChromeInk, darkChromeInk)
        assertContrastAtLeast(
            label = "Light OS TabBar glass chrome ink",
            fg = lightChromeInk,
            bg = Color(0xFFEAF0F4),
            minRatio = 10.0,
        )
        assertContrastAtLeast(
            label = "Dark OS TabBar glass chrome ink",
            fg = darkChromeInk,
            bg = Color(0xFF1F2124),
            minRatio = 10.0,
        )
    }

    @Test
    fun lightCloudCrystalSatisfiesWcagContrastInvariants() {
        verifyPaletteContrast("Light", SpatialPalettes.Light, lightSpatialBackdrop)
    }

    @Test
    fun darkCloudCrystalSatisfiesWcagContrastInvariants() {
        verifyPaletteContrast("Dark", SpatialPalettes.Dark, darkSpatialBackdrop)
    }

    @Test
    fun semanticAccentAndDangerOnInkMeetHighContrastAcrossBothThemes() {
        listOf("Light" to SpatialPalettes.Light, "Dark" to SpatialPalettes.Dark).forEach { (name, palette) ->
            assertContrastAtLeast(
                label = "$name onAccent over accentFill",
                fg = palette.onAccent,
                bg = palette.accentFill,
                minRatio = 6.5,
            )
            assertContrastAtLeast(
                label = "$name onDangerAccent over dangerAccent",
                fg = palette.onDangerAccent,
                bg = palette.dangerAccent,
                minRatio = 6.5,
            )
            assertContrastAtLeast(
                label = "$name white over accentFill",
                fg = Color.White,
                bg = palette.accentFill,
                minRatio = 6.5,
            )
        }
    }

    @Test
    fun terminalAnsi16PalettesAreCompleteDistinctAndReadable() {
        val lightBg = compositeOver(SpatialPalettes.Light.terminalSurface, lightSpatialBackdrop)
        val darkBg = compositeOver(SpatialPalettes.Dark.terminalSurface, darkSpatialBackdrop)

        val lightAnsi = SpatialTerminalAnsiTokens.forTheme(isDark = false)
        val darkAnsi = SpatialTerminalAnsiTokens.forTheme(isDark = true)
        assertEquals(16, lightAnsi.size)
        assertEquals(16, darkAnsi.size)
        assertEquals(16, lightAnsi.toSet().size)
        assertEquals(16, darkAnsi.toSet().size)

        // Standard Light ANSI foreground colors (0..7, 12, 13, 15) and all Dark non-black ANSI colors (1..15)
        // must meet strict WCAG AA (>= 4.5:1) against terminalSurface. Bright Light accents (8..11, 14) serve
        // dual duty as both ANSI foreground and bright SGR 10x backgrounds, so verify >= 3.8:1 over terminalSurface
        // AND >= 4.5:1 for pure-black ANSI-256 index 16 foreground over bright green/yellow/cyan (10, 11, 14).
        val lightDualUseBright = setOf(8, 9, 10, 11, 14)
        lightAnsi.forEachIndexed { idx, argb ->
            assertContrastAtLeast(
                label = "Light ANSI[$idx] over terminalSurface",
                fg = Color(argb),
                bg = lightBg,
                minRatio = if (idx in lightDualUseBright) 3.8 else 4.5,
            )
        }
        listOf(10, 11, 14).forEach { idx ->
            assertContrastAtLeast(
                label = "Black ANSI-256[16] over Light ANSI[$idx] background",
                fg = Color.Black,
                bg = Color(lightAnsi[idx]),
                minRatio = 4.5,
            )
        }
        darkAnsi.forEachIndexed { idx, argb ->
            if (idx != 0) {
                assertContrastAtLeast(
                    label = "Dark ANSI[$idx] over terminalSurface",
                    fg = Color(argb),
                    bg = darkBg,
                    minRatio = 4.5,
                )
            }
        }
    }

    private fun verifyPaletteContrast(name: String, palette: SpatialPalette, backdrop: Color) {
        val canvas = compositeOver(palette.canvasSurface, backdrop)
        val card = compositeOver(palette.cardSurface, canvas)
        val reading = compositeOver(palette.readingInset, canvas)
        val selected = compositeOver(palette.selectedSurface, canvas)
        val floating = compositeOver(palette.floatingGlass, backdrop)
        val control = compositeOver(palette.controlFill, card)
        val cautionBg = compositeOver(palette.cautionContainer, card)
        val dangerBg = compositeOver(palette.dangerContainer, card)
        val codeBg = compositeOver(palette.codeCardBg, card)
        val inlineBg = compositeOver(palette.inlineCodeBg, card)
        val terminalBg = compositeOver(palette.terminalSurface, card)

        // Primary ink: WCAG AAA (>= 7.0:1) across every main surface
        listOf(
            "canvasSurface" to canvas,
            "cardSurface" to card,
            "readingInset" to reading,
            "selectedSurface" to selected,
            "floatingGlass" to floating,
            "controlFill" to control,
        ).forEach { (surfaceName, bg) ->
            assertContrastAtLeast("$name primaryInk on $surfaceName", palette.primaryInk, bg, 7.0)
        }

        // Secondary ink: WCAG AA (>= 4.5:1) across reading and chrome surfaces
        listOf(
            "canvasSurface" to canvas,
            "cardSurface" to card,
            "readingInset" to reading,
            "floatingGlass" to floating,
        ).forEach { (surfaceName, bg) ->
            assertContrastAtLeast("$name secondaryInk on $surfaceName", palette.secondaryInk, bg, 4.5)
        }

        // Semantic status, link/accent text & focus/selection non-text indicator: WCAG AA (>= 4.5:1 >= 3.0:1 non-text)
        assertContrastAtLeast("$name strongAccentInk on cardSurface", palette.strongAccentInk, card, 4.5)
        assertContrastAtLeast("$name strongAccentInk on readingInset", palette.strongAccentInk, reading, 4.5)
        assertContrastAtLeast("$name needsYouText on cardSurface", palette.needsYouText, card, 4.5)
        assertContrastAtLeast("$name workingText on cardSurface", palette.workingText, card, 4.5)
        assertContrastAtLeast("$name unreadText on cardSurface", palette.unreadText, card, 4.5)
        assertContrastAtLeast("$name positiveText on cardSurface", palette.positiveText, card, 4.5)
        assertContrastAtLeast("$name cautionText on cautionContainer", palette.cautionText, cautionBg, 4.5)
        assertContrastAtLeast("$name dangerAccent on dangerContainer", palette.dangerAccent, dangerBg, 4.5)

        // Code & terminal readability
        assertContrastAtLeast("$name codeInk on codeCardBg", palette.codeInk, codeBg, 7.0)
        assertContrastAtLeast("$name inlineCodeInk on inlineCodeBg", palette.inlineCodeInk, inlineBg, 4.5)
        assertContrastAtLeast("$name terminalText on terminalSurface", palette.terminalText, terminalBg, 7.0)
        assertContrastAtLeast("$name terminalPrompt on terminalSurface", palette.terminalPrompt, terminalBg, 4.5)

        // Pico ColorScheme parity with primary/secondary ink
        assertEquals(palette.primaryInk, palette.picoColorScheme.labelPrimary)
        assertEquals(palette.secondaryInk, palette.picoColorScheme.labelSecondary)
    }

    private fun assertContrastAtLeast(label: String, fg: Color, bg: Color, minRatio: Double) {
        val ratio = wcagContrastRatio(fg, bg)
        assertTrue(
            "$label contrast ratio %.2f is below required %.2f".format(ratio, minRatio),
            ratio >= minRatio,
        )
    }

    private fun compositeOver(fg: Color, bg: Color): Color {
        val a = fg.alpha
        val inv = 1f - a
        return Color(
            red = fg.red * a + bg.red * inv,
            green = fg.green * a + bg.green * inv,
            blue = fg.blue * a + bg.blue * inv,
            alpha = 1f,
        )
    }

    private fun wcagContrastRatio(fg: Color, bg: Color): Double {
        val fgOpaque = if (fg.alpha < 1f) compositeOver(fg, bg) else fg
        val l1 = relativeLuminance(fgOpaque)
        val l2 = relativeLuminance(bg)
        val lighter = max(l1, l2)
        val darker = min(l1, l2)
        return (lighter + 0.05) / (darker + 0.05)
    }

    private fun relativeLuminance(c: Color): Double {
        fun channel(v: Float): Double =
            if (v <= 0.04045f) v / 12.92 else ((v + 0.055) / 1.055).pow(2.4)
        return 0.2126 * channel(c.red) + 0.7152 * channel(c.green) + 0.0722 * channel(c.blue)
    }
}
