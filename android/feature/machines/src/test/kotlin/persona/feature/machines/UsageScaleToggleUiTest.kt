package persona.feature.machines

import android.content.Context
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.UsageAccount
import persona.core.contracts.api.UsageWindow
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import java.time.Instant

/**
 * The Used/Remaining toggle in "Subscription limits" (#36013): the historical Used numbers are the default, tapping Remaining
 * flips every value to 100 - used and persists, and the pace words and reset countdown keep rendering in both scales.
 */
@RunWith(AndroidJUnit4::class)
class UsageScaleToggleUiTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val now = Instant.ofEpochSecond(1_793_600_000L)
    private fun inSeconds(offset: Long) = now.plusSeconds(offset).toString()

    private val prefs get() = rule.activity.applicationContext
        .getSharedPreferences("usage_view", Context.MODE_PRIVATE)

    @Before fun clearScale() {
        prefs.edit().remove("percent_scale").apply()
    }

    @After fun clearScaleAfter() {
        prefs.edit().remove("percent_scale").apply()
    }

    private fun account(id: String, provider: String, name: String, vararg windows: UsageWindow) =
        UsageAccount(id, provider, name, sampledAt = now.minusSeconds(30).toString(), windows = windows.toList())

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test fun preferenceDefaultsToUsedAndRoundTrips() {
        val context = rule.activity.applicationContext
        assertEquals(UsagePercentScale.Used, readUsagePercentScale(context))
        writeUsagePercentScale(context, UsagePercentScale.Remaining)
        assertEquals(UsagePercentScale.Remaining, readUsagePercentScale(context))
        writeUsagePercentScale(context, UsagePercentScale.Used)
        assertEquals(UsagePercentScale.Used, readUsagePercentScale(context))
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test fun defaultShowsUsedPercentAndTappingRemainingFlipsIt() {
        val accounts = listOf(account("a", "claude", "Claude", UsageWindow("5h", 300, 42.0)))
        val remainingLabel = rule.activity.getString(R.string.machines_usage_scale_remaining)
        val modeLabel = rule.activity.getString(R.string.machines_usage_scale_label)

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(360.dp).height(2400.dp).background(PersonaTheme.palette.background)) {
                    val (scale, setScale) = rememberUsagePercentScale()
                    LazyColumn { usageWindows(accounts, now, scale = scale, onScale = setScale) }
                }
            }
        }

        // The switcher is labelled for accessibility and the historical used value is shown first.
        assertTrue(rule.onAllNodesWithContentDescription(modeLabel, substring = true).fetchSemanticsNodes().isNotEmpty())
        rule.onNodeWithText("42%").assertExists()
        rule.onNodeWithText("58%").assertDoesNotExist()

        rule.onNodeWithText(remainingLabel).performClick()
        rule.waitForIdle()

        rule.onNodeWithText("58%").assertExists()
        rule.onNodeWithText("42%").assertDoesNotExist()
        // The choice survives a recomposition / app restart through the same preference.
        assertEquals(UsagePercentScale.Remaining, readUsagePercentScale(rule.activity.applicationContext))
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test fun paceWordsAndResetCountdownRenderInBothScales() {
        // 5h window with 20 minutes left: 93.3% elapsed. 99% used is ahead of pace; 85% is behind.
        val accounts = listOf(
            account("over", "claude", "Claude", UsageWindow("5h", 300, 99.0, inSeconds(20 * 60L))),
            account("under", "codex", "Codex", UsageWindow("5h", 300, 85.0, inSeconds(20 * 60L))),
        )
        val remainingLabel = rule.activity.getString(R.string.machines_usage_scale_remaining)
        val ahead = rule.activity.getString(R.string.machines_usage_pace_over)
        val behind = rule.activity.getString(R.string.machines_usage_pace_under)
        val resetIn = rule.activity.getString(
            R.string.machines_usage_reset_in,
            rule.activity.getString(R.string.machines_usage_minutes, 20),
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(360.dp).height(2400.dp).background(PersonaTheme.palette.background)) {
                    val (scale, setScale) = rememberUsagePercentScale()
                    LazyColumn { usageWindows(accounts, now, scale = scale, onScale = setScale) }
                }
            }
        }

        assertTrue(rule.onAllNodesWithText(ahead).fetchSemanticsNodes().isNotEmpty())
        assertTrue(rule.onAllNodesWithText(behind).fetchSemanticsNodes().isNotEmpty())
        assertTrue(rule.onAllNodesWithText(resetIn).fetchSemanticsNodes().size >= 2)

        rule.onNodeWithText(remainingLabel).performClick()
        rule.waitForIdle()

        // Pace and reset are derived from the used reading and stay meaningful in the remaining view.
        assertTrue(rule.onAllNodesWithText(ahead).fetchSemanticsNodes().isNotEmpty())
        assertTrue(rule.onAllNodesWithText(behind).fetchSemanticsNodes().isNotEmpty())
        assertTrue(rule.onAllNodesWithText(resetIn).fetchSemanticsNodes().size >= 2)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test fun protectionFlagFlipsFromProtect98ToProtect2InRemaining() {
        val accounts = listOf(account("a", "claude", "Claude", UsageWindow("5h", 300, 42.0, protectPercent = 98.0)))
        val remainingLabel = rule.activity.getString(R.string.machines_usage_scale_remaining)

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.width(360.dp).height(2400.dp).background(PersonaTheme.palette.background)) {
                    val (scale, setScale) = rememberUsagePercentScale()
                    LazyColumn { usageWindows(accounts, now, scale = scale, onScale = setScale) }
                }
            }
        }

        // The flag's own text is cleared from the merged tree so the bar is announced once via its content description;
        // check the merged label and the real rendered text in the unmerged tree.
        rule.onNodeWithContentDescription("Protect 98%").assertExists()
        rule.onNodeWithText("Protect 98%", useUnmergedTree = true).assertExists()

        rule.onNodeWithText(remainingLabel).performClick()
        rule.waitForIdle()

        rule.onNodeWithContentDescription("Protect 2%").assertExists()
        rule.onNodeWithText("Protect 2%", useUnmergedTree = true).assertExists()
        rule.onNodeWithContentDescription("Protect 98%").assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test fun bogusStoredScaleValueFallsBackToUsed() {
        prefs.edit().putString("percent_scale", "bogus").apply()
        assertEquals(UsagePercentScale.Used, readUsagePercentScale(rule.activity.applicationContext))
    }
}
