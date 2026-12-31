package persona.core.designsystem

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

/**
 * Verifies Scheme A sidebar status marks (#51729):
 * - [JBackgroundRunningMark] breathes softly when motion is enabled and holds still when [PersonaTheme.reduceMotion] is true.
 * - [JSidebarStatusMark] and [JSidebarHistoryRow] expose distinct accessibility descriptions for foreground working,
 *   background running, and background waiting marks.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
class SidebarStatusMarkUiTest {
    @get:Rule val rule = createComposeRule()

    @Test fun backgroundRunningMarkBreathesAndHonorsReduceMotion() {
        var reduceMotion by mutableStateOf(false)
        rule.mainClock.autoAdvance = false
        rule.setContent {
            key(reduceMotion) {
                PersonaTheme(darkTheme = false, reduceMotion = reduceMotion, style = AppStyle.Glass) {
                    Box(Modifier.testTag("mark").background(PersonaTheme.palette.background).padding(12.dp)) {
                        JBackgroundRunningMark()
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.mainClock.advanceTimeBy(100)
        val movingStart = shot("mark")
        rule.mainClock.advanceTimeBy(500)
        val movingLater = shot("mark")
        assertFalse("JBackgroundRunningMark must animate alpha when reduceMotion=false", movingStart.sameAs(movingLater))

        reduceMotion = true
        rule.waitForIdle()
        rule.mainClock.advanceTimeBy(100)
        val stillStart = shot("mark")
        rule.mainClock.advanceTimeBy(500)
        val stillLater = shot("mark")
        assertTrue("JBackgroundRunningMark must stay still when reduceMotion=true", stillStart.sameAs(stillLater))
    }

    @Test fun sidebarHistoryRowExposesDistinctMarksAndAccessibilityLabels() {
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Column(Modifier.width(340.dp).background(PersonaTheme.palette.background)) {
                    JSidebarHistoryRow("Foreground", Status.Working, selected = false, onClick = {}, onMenu = {}, menuLabel = "More")
                    JSidebarHistoryRow("Bg run", Status.Working, selected = false, onClick = {}, onMenu = {}, menuLabel = "More", backgroundOnly = true)
                    JSidebarHistoryRow("Lead run", Status.Idle, selected = false, onClick = {}, onMenu = {}, menuLabel = "More", working = true)
                    JSidebarHistoryRow(
                        "Bg wait",
                        Status.Working,
                        selected = false,
                        onClick = {},
                        onMenu = {},
                        menuLabel = "More",
                        backgroundOnly = true,
                        backgroundWaiting = true,
                    )
                    JSidebarHistoryRow("Needs you", Status.NeedsYou, selected = false, onClick = {}, onMenu = {}, menuLabel = "More", working = true)
                }
            }
        }

        rule.onAllNodesWithContentDescription("Loading", useUnmergedTree = true).assertCountEquals(1)
        rule.onAllNodesWithContentDescription("Working (Background)", useUnmergedTree = true).assertCountEquals(2)
        rule.onAllNodesWithContentDescription("Waiting in the background", useUnmergedTree = true).assertCountEquals(1)
    }

    private fun shot(tag: String): Bitmap = rule.onNodeWithTag(tag).captureToImage().asAndroidBitmap()
}
