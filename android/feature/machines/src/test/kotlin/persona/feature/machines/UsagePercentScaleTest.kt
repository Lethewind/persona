package persona.feature.machines

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * The Used/Remaining quota scale math (#36013): parsing/defaults and every flipped number, fraction and protection line.
 * Pure JVM tests; the preference read/write and the Compose interaction live in [UsageScaleToggleUiTest].
 */
class UsagePercentScaleTest {

    @Test fun fromKeyDefaultsToUsedForUnknownOrNull() {
        assertEquals(UsagePercentScale.Used, UsagePercentScale.fromKey(null))
        assertEquals(UsagePercentScale.Used, UsagePercentScale.fromKey(""))
        assertEquals(UsagePercentScale.Used, UsagePercentScale.fromKey("bogus"))
        // Keys are exact and lowercase; an unknown casing is not recognised.
        assertEquals(UsagePercentScale.Used, UsagePercentScale.fromKey("USED"))
        assertEquals(UsagePercentScale.Used, UsagePercentScale.fromKey("remaining "))
    }

    @Test fun fromKeyReadsStoredKeys() {
        assertEquals(UsagePercentScale.Used, UsagePercentScale.fromKey("used"))
        assertEquals(UsagePercentScale.Remaining, UsagePercentScale.fromKey("remaining"))
        assertEquals("used", UsagePercentScale.Used.key)
        assertEquals("remaining", UsagePercentScale.Remaining.key)
    }

    @Test fun displayedPercentUsedClampsAndTruncates() {
        assertEquals(0, displayedPercent(0.0, UsagePercentScale.Used))
        assertEquals(25, displayedPercent(25.0, UsagePercentScale.Used))
        assertEquals(100, displayedPercent(100.0, UsagePercentScale.Used))
        assertEquals(42, displayedPercent(42.9, UsagePercentScale.Used))
        assertEquals(0, displayedPercent(-10.0, UsagePercentScale.Used))
        assertEquals(100, displayedPercent(150.0, UsagePercentScale.Used))
        // NaN must not leak into the label; it reads as no usage.
        assertEquals(0, displayedPercent(Double.NaN, UsagePercentScale.Used))
    }

    @Test fun displayedPercentRemainingIsComplementAndClamped() {
        assertEquals(100, displayedPercent(0.0, UsagePercentScale.Remaining))
        assertEquals(75, displayedPercent(25.0, UsagePercentScale.Remaining))
        assertEquals(0, displayedPercent(100.0, UsagePercentScale.Remaining))
        assertEquals(58, displayedPercent(42.9, UsagePercentScale.Remaining))
        assertEquals(100, displayedPercent(-10.0, UsagePercentScale.Remaining))
        assertEquals(0, displayedPercent(150.0, UsagePercentScale.Remaining))
        assertEquals(100, displayedPercent(Double.NaN, UsagePercentScale.Remaining))
    }

    @Test fun infiniteValuesClampToTheSameBoundsAsExtremes() {
        // coerceIn maps +/-Infinity to the bounds (PositiveInfinity -> 100, NegativeInfinity -> 0), so the scales stay finite.
        assertEquals(100.0, Double.POSITIVE_INFINITY.coerceIn(0.0, 100.0), 0.0)
        assertEquals(0.0, Double.NEGATIVE_INFINITY.coerceIn(0.0, 100.0), 0.0)

        assertEquals(100, displayedPercent(Double.POSITIVE_INFINITY, UsagePercentScale.Used))
        assertEquals(0, displayedPercent(Double.POSITIVE_INFINITY, UsagePercentScale.Remaining))
        assertEquals(0, displayedPercent(Double.NEGATIVE_INFINITY, UsagePercentScale.Used))
        assertEquals(100, displayedPercent(Double.NEGATIVE_INFINITY, UsagePercentScale.Remaining))

        assertEquals(1.0f, barFillFraction(Double.POSITIVE_INFINITY, UsagePercentScale.Used), 1e-6f)
        assertEquals(0.0f, barFillFraction(Double.POSITIVE_INFINITY, UsagePercentScale.Remaining), 1e-6f)
        assertEquals(0.0f, barFillFraction(Double.NEGATIVE_INFINITY, UsagePercentScale.Used), 1e-6f)
        assertEquals(1.0f, barFillFraction(Double.NEGATIVE_INFINITY, UsagePercentScale.Remaining), 1e-6f)

        assertEquals(1.0f, barElapsedFraction(Double.POSITIVE_INFINITY, UsagePercentScale.Used)!!, 1e-6f)
        assertEquals(0.0f, barElapsedFraction(Double.POSITIVE_INFINITY, UsagePercentScale.Remaining)!!, 1e-6f)
        assertEquals(0.0f, barElapsedFraction(Double.NEGATIVE_INFINITY, UsagePercentScale.Used)!!, 1e-6f)
        assertEquals(1.0f, barElapsedFraction(Double.NEGATIVE_INFINITY, UsagePercentScale.Remaining)!!, 1e-6f)

        assertEquals(1.0f, protectBarFraction(Double.POSITIVE_INFINITY, UsagePercentScale.Used), 1e-6f)
        assertEquals(0.0f, protectBarFraction(Double.POSITIVE_INFINITY, UsagePercentScale.Remaining), 1e-6f)
        assertEquals(0.0f, protectBarFraction(Double.NEGATIVE_INFINITY, UsagePercentScale.Used), 1e-6f)
        assertEquals(1.0f, protectBarFraction(Double.NEGATIVE_INFINITY, UsagePercentScale.Remaining), 1e-6f)

        assertEquals(100, protectDisplayPercent(Double.POSITIVE_INFINITY, UsagePercentScale.Used))
        assertEquals(0, protectDisplayPercent(Double.POSITIVE_INFINITY, UsagePercentScale.Remaining))
        assertEquals(0, protectDisplayPercent(Double.NEGATIVE_INFINITY, UsagePercentScale.Used))
        assertEquals(100, protectDisplayPercent(Double.NEGATIVE_INFINITY, UsagePercentScale.Remaining))
    }

    @Test fun usedAndRemainingAlwaysAddTo100() {
        listOf(0.0, 1.0, 25.0, 42.9, 50.0, 74.4, 99.9, 100.0, -5.0, 120.0, Double.NaN).forEach { value ->
            val used = displayedPercent(value, UsagePercentScale.Used)
            val remaining = displayedPercent(value, UsagePercentScale.Remaining)
            assertEquals("value=$value", 100, used + remaining)
            assertTrue("used=$used in range", used in 0..100)
            assertTrue("remaining=$remaining in range", remaining in 0..100)
        }
    }

    @Test fun percentFormatterMatchesScale() {
        assertEquals("42%", usagePercent(42.0, UsagePercentScale.Used))
        assertEquals("58%", usagePercent(42.0, UsagePercentScale.Remaining))
        assertEquals("0%", usagePercent(Double.NaN, UsagePercentScale.Used))
        assertEquals("100%", usagePercent(Double.NaN, UsagePercentScale.Remaining))
    }

    @Test fun barFillFractionMapsScale() {
        assertEquals(0.0f, barFillFraction(0.0, UsagePercentScale.Used), 1e-6f)
        assertEquals(0.25f, barFillFraction(25.0, UsagePercentScale.Used), 1e-6f)
        assertEquals(1.0f, barFillFraction(100.0, UsagePercentScale.Used), 1e-6f)
        assertEquals(0.0f, barFillFraction(-10.0, UsagePercentScale.Used), 1e-6f)
        assertEquals(1.0f, barFillFraction(150.0, UsagePercentScale.Used), 1e-6f)
        assertEquals(0.0f, barFillFraction(Double.NaN, UsagePercentScale.Used), 1e-6f)

        assertEquals(1.0f, barFillFraction(0.0, UsagePercentScale.Remaining), 1e-6f)
        assertEquals(0.75f, barFillFraction(25.0, UsagePercentScale.Remaining), 1e-6f)
        assertEquals(0.0f, barFillFraction(100.0, UsagePercentScale.Remaining), 1e-6f)
        assertEquals(0.58f, barFillFraction(42.0, UsagePercentScale.Remaining), 1e-6f)
        assertEquals(0.0f, barFillFraction(150.0, UsagePercentScale.Remaining), 1e-6f)
        assertEquals(1.0f, barFillFraction(Double.NaN, UsagePercentScale.Remaining), 1e-6f)
    }

    @Test fun barElapsedFractionMirrorsOnlyInRemaining() {
        assertNull(barElapsedFraction(null, UsagePercentScale.Used))
        assertNull(barElapsedFraction(null, UsagePercentScale.Remaining))

        assertEquals(0.0f, barElapsedFraction(0.0, UsagePercentScale.Used)!!, 1e-6f)
        assertEquals(0.25f, barElapsedFraction(0.25, UsagePercentScale.Used)!!, 1e-6f)
        assertEquals(1.0f, barElapsedFraction(1.0, UsagePercentScale.Used)!!, 1e-6f)
        assertEquals(0.0f, barElapsedFraction(-0.5, UsagePercentScale.Used)!!, 1e-6f)
        assertEquals(1.0f, barElapsedFraction(1.5, UsagePercentScale.Used)!!, 1e-6f)
        assertEquals(0.0f, barElapsedFraction(Double.NaN, UsagePercentScale.Used)!!, 1e-6f)

        assertEquals(1.0f, barElapsedFraction(0.0, UsagePercentScale.Remaining)!!, 1e-6f)
        assertEquals(0.75f, barElapsedFraction(0.25, UsagePercentScale.Remaining)!!, 1e-6f)
        assertEquals(0.0f, barElapsedFraction(1.0, UsagePercentScale.Remaining)!!, 1e-6f)
        // Normalise first (NaN -> 0), then mirror: the NaN elapsed share reads as none elapsed, hence fully remaining.
        assertEquals(1.0f, barElapsedFraction(Double.NaN, UsagePercentScale.Remaining)!!, 1e-6f)
    }

    @Test fun protectFractionAndDisplayFlipToReserve() {
        assertEquals(0.98f, protectBarFraction(98.0, UsagePercentScale.Used), 1e-6f)
        assertEquals(0.02f, protectBarFraction(98.0, UsagePercentScale.Remaining), 1e-6f)
        assertEquals(0.0f, protectBarFraction(0.0, UsagePercentScale.Used), 1e-6f)
        assertEquals(1.0f, protectBarFraction(0.0, UsagePercentScale.Remaining), 1e-6f)
        assertEquals(1.0f, protectBarFraction(100.0, UsagePercentScale.Used), 1e-6f)
        assertEquals(0.0f, protectBarFraction(100.0, UsagePercentScale.Remaining), 1e-6f)
        // Normalise first (out-of-range -> 100, NaN -> 0), then take the reserve complement.
        assertEquals(0.0f, protectBarFraction(150.0, UsagePercentScale.Remaining), 1e-6f)
        assertEquals(1.0f, protectBarFraction(Double.NaN, UsagePercentScale.Remaining), 1e-6f)

        assertEquals(98, protectDisplayPercent(98.0, UsagePercentScale.Used))
        assertEquals(2, protectDisplayPercent(98.0, UsagePercentScale.Remaining))
        assertEquals(0, protectDisplayPercent(0.0, UsagePercentScale.Used))
        assertEquals(100, protectDisplayPercent(0.0, UsagePercentScale.Remaining))
        assertEquals(100, protectDisplayPercent(100.0, UsagePercentScale.Used))
        assertEquals(0, protectDisplayPercent(100.0, UsagePercentScale.Remaining))
        assertEquals(100, protectDisplayPercent(Double.NaN, UsagePercentScale.Remaining))
    }
}
