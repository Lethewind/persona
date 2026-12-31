package persona.feature.assistant

import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalHomeDrawer
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SidebarRowMarkKind
import persona.core.designsystem.Status

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class SidebarBackgroundStatusMarkTest {
    @get:Rule val rule = createComposeRule()

    private fun session(
        id: String,
        title: String = id,
        status: String = "idle",
        state: String? = null,
        backgroundWorking: Boolean? = null,
        backgroundWaiting: Boolean = false,
    ) = Session(
        machineId = "hub",
        sessionId = id,
        title = title,
        status = status,
        state = state,
        assistant = true,
        backgroundWorking = backgroundWorking,
        backgroundWaiting = backgroundWaiting,
    )

    @Test fun compactConversationMarkDistinguishesForegroundBackgroundRunningAndWaiting() {
        val foreground = session("fg", status = "working", state = "working")
        val bgRunning = session("bg-run", status = "idle", state = "working", backgroundWorking = true, backgroundWaiting = false)
        val bgWaiting = session("bg-wait", status = "idle", state = "working", backgroundWorking = true, backgroundWaiting = true)
        val idle = session("idle", status = "idle", state = "idle")
        val needsYou = session("ny", status = "idle", state = "needs_you", backgroundWorking = true, backgroundWaiting = true)
        val unread = session("ur", status = "idle", state = "unread", backgroundWorking = true, backgroundWaiting = true)

        assertEquals(
            CompactConversationMark(Status.Working, SidebarRowMarkKind.ForegroundWorking),
            compactConversationMark(foreground, foreground.conversationStatus(), working = false, showState = true),
        )
        assertEquals(
            CompactConversationMark(Status.Working, SidebarRowMarkKind.ForegroundWorking),
            compactConversationMark(foreground, foreground.conversationStatus(), working = true, showState = true),
        )
        assertEquals(
            CompactConversationMark(Status.Working, SidebarRowMarkKind.BackgroundRunning),
            compactConversationMark(bgRunning, bgRunning.conversationStatus(), working = false, showState = true),
        )
        assertEquals(
            CompactConversationMark(Status.Working, SidebarRowMarkKind.BackgroundRunning),
            compactConversationMark(idle, idle.conversationStatus(), working = true, showState = true),
        )
        // Active child work (working = true) takes priority over own backgroundWaiting.
        assertEquals(
            CompactConversationMark(Status.Working, SidebarRowMarkKind.BackgroundRunning),
            compactConversationMark(bgWaiting, bgWaiting.conversationStatus(), working = true, showState = true),
        )
        assertEquals(
            CompactConversationMark(Status.Working, SidebarRowMarkKind.BackgroundWaiting),
            compactConversationMark(bgWaiting, bgWaiting.conversationStatus(), working = false, showState = true),
        )
        // Priority: NeedsYou > Unread > Foreground Working > Background Running > Background Waiting > Error > Idle.
        assertEquals(
            CompactConversationMark(Status.NeedsYou, SidebarRowMarkKind.StatusDot),
            compactConversationMark(needsYou, needsYou.conversationStatus(), working = true, showState = true),
        )
        assertEquals(
            CompactConversationMark(Status.Unread, SidebarRowMarkKind.StatusDot),
            compactConversationMark(unread, unread.conversationStatus(), working = true, showState = true),
        )
        assertEquals(
            CompactConversationMark(Status.Error, SidebarRowMarkKind.StatusDot),
            compactConversationMark(Status.Error, working = false, showState = true),
        )
        assertEquals(
            CompactConversationMark(Status.Idle, SidebarRowMarkKind.StatusDot),
            compactConversationMark(idle, idle.conversationStatus(), working = false, showState = true),
        )
        // External direction (showState = false): child running shows BackgroundRunning, otherwise Idle dot.
        assertEquals(
            CompactConversationMark(Status.Working, SidebarRowMarkKind.BackgroundRunning),
            compactConversationMark(foreground, foreground.conversationStatus(), working = true, showState = false),
        )
        assertEquals(
            CompactConversationMark(Status.Idle, SidebarRowMarkKind.StatusDot),
            compactConversationMark(foreground, foreground.conversationStatus(), working = false, showState = false),
        )
    }

    @Test fun compactConversationRowRendersSchemeAMarksAndPreservesTagsAndClicks() {
        var opened: String? = null
        val fg = session("fg", title = "Foreground reply", status = "working", state = "working")
        val bgRun = session("bg-run", title = "Background task", status = "idle", state = "working", backgroundWorking = true)
        val leadActive = session("lead", title = "Active child task", status = "idle", state = "idle")
        val bgWait = session("bg-wait", title = "Background timer", status = "idle", state = "working", backgroundWorking = true, backgroundWaiting = true)
        val needsYou = session("ny", title = "Needs approval", status = "idle", state = "needs_you")

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                Column {
                    ConversationRow(fg, selected = false, onOpen = { opened = fg.sessionId }, onEnd = null, compact = true)
                    ConversationRow(bgRun, selected = false, onOpen = { opened = bgRun.sessionId }, onEnd = null, compact = true)
                    ConversationRow(leadActive, selected = false, onOpen = { opened = leadActive.sessionId }, onEnd = null, working = true, compact = true)
                    ConversationRow(bgWait, selected = false, onOpen = { opened = bgWait.sessionId }, onEnd = null, compact = true)
                    ConversationRow(needsYou, selected = false, onOpen = { opened = needsYou.sessionId }, onEnd = null, working = true, compact = true)
                }
            }
        }

        rule.onNodeWithTag("sidebar-compact-row-hub/fg").assertIsDisplayed()
        rule.onNodeWithTag("sidebar-compact-row-hub/bg-run").assertIsDisplayed()
        rule.onNodeWithTag("sidebar-compact-row-hub/lead").assertIsDisplayed()
        rule.onNodeWithTag("sidebar-compact-row-hub/bg-wait").assertIsDisplayed()
        rule.onNodeWithTag("sidebar-compact-row-hub/ny").assertIsDisplayed()

        // Only foreground working draws the spinning Loading indicator; bgRun + leadActive draw Working (Background);
        // bgWait draws Waiting in the background; needsYou keeps its static dot even with working = true.
        rule.onAllNodesWithContentDescription("Loading", useUnmergedTree = true).assertCountEquals(1)
        rule.onAllNodesWithContentDescription("Working (Background)", useUnmergedTree = true).assertCountEquals(2)
        rule.onAllNodesWithContentDescription("Waiting in the background", useUnmergedTree = true).assertCountEquals(1)

        rule.onNodeWithText("Background task").performClick()
        assertEquals("bg-run", opened)
    }

    @Test fun homeDrawerAndWideListBranchesDistinguishForegroundBackgroundRunningAndWaiting() {
        val fg = session("fg", title = "Foreground", status = "working", state = "working")
        val bgRun = session("bg-run", title = "Bg running", status = "idle", state = "working", backgroundWorking = true)
        val leadActive = session("lead", title = "Lead active", status = "idle", state = "idle")
        val bgWait = session("bg-wait", title = "Bg waiting", status = "idle", state = "working", backgroundWorking = true, backgroundWaiting = true)

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                Column {
                    // LocalHomeDrawer branch (JSidebarHistoryRow)
                    CompositionLocalProvider(LocalHomeDrawer provides true) {
                        ConversationRow(fg, selected = false, onOpen = {}, onEnd = null)
                        ConversationRow(bgRun, selected = false, onOpen = {}, onEnd = null)
                        ConversationRow(leadActive, selected = false, onOpen = {}, onEnd = null, working = true)
                        ConversationRow(bgWait, selected = false, onOpen = {}, onEnd = null)
                    }
                    // Wide list branch
                    CompositionLocalProvider(LocalHomeDrawer provides false) {
                        ConversationRow(bgRun.copy(sessionId = "w-bg-run", title = "Wide bg running"), selected = false, onOpen = {}, onEnd = null)
                        ConversationRow(bgWait.copy(sessionId = "w-bg-wait", title = "Wide bg waiting"), selected = false, onOpen = {}, onEnd = null)
                    }
                }
            }
        }

        // LocalHomeDrawer: 1 Loading (fg), 2 Working (Background) (bgRun + leadActive), 1 Waiting in the background (bgWait).
        // Wide list: +1 Working (Background) icon/text, +1 Waiting in the background icon/text.
        rule.onAllNodesWithContentDescription("Loading", useUnmergedTree = true).assertCountEquals(1)
        rule.onAllNodesWithContentDescription("Working (Background)", useUnmergedTree = true).assertCountEquals(3)
        rule.onAllNodesWithContentDescription("Waiting in the background", useUnmergedTree = true).assertCountEquals(2)
        rule.onNodeWithText("Working (Background)").assertIsDisplayed()
        rule.onNodeWithText("Waiting in the background").assertIsDisplayed()
    }

    @Test fun mainConversationAndHeaderHonorSchemeAWithoutClockStall() {
        val fgMain = session("main-fg", title = "Main", status = "working", state = "working")
        val bgRunningMain = session("main-bg", title = "Main", status = "idle", state = "working", backgroundWorking = true)
        val bgWaitingMain = session("main-wait", title = "Main", status = "idle", state = "working", backgroundWorking = true, backgroundWaiting = true)

        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = false) {
                Column {
                    NarrowSidebarHead(
                        assistantName = "Persona",
                        switcher = null,
                        main = bgRunningMain,
                        mainSelected = false,
                        searchActive = false,
                        onToggleSearch = {},
                        onMain = {},
                        onEndMain = null,
                        onCopyMain = {},
                        onEditMainTags = null,
                        onDiagnosticsMain = null,
                    )
                    NarrowSidebarHead(
                        assistantName = "Persona",
                        switcher = null,
                        main = bgWaitingMain,
                        mainSelected = false,
                        searchActive = false,
                        onToggleSearch = {},
                        onMain = {},
                        onEndMain = null,
                        onCopyMain = {},
                        onEditMainTags = null,
                        onDiagnosticsMain = null,
                    )
                    MainConversationRow(
                        main = fgMain,
                        selected = false,
                        hasMain = true,
                        onMain = {},
                        onEnd = null,
                        onCopy = {},
                    )
                    MainConversationRow(
                        main = bgRunningMain,
                        selected = false,
                        hasMain = true,
                        onMain = {},
                        onEnd = null,
                        onCopy = {},
                    )
                    MainConversationRow(
                        main = bgWaitingMain,
                        selected = false,
                        hasMain = true,
                        onMain = {},
                        onEnd = null,
                        onCopy = {},
                    )
                }
            }
        }

        // Foreground main row spins (1 Loading); bgRunning header + main row draw 2 Working (Background);
        // bgWaiting header + main row draw 2 Waiting in the background.
        rule.onAllNodesWithContentDescription("Loading", useUnmergedTree = true).assertCountEquals(1)
        rule.onAllNodesWithContentDescription("Working (Background)", useUnmergedTree = true).assertCountEquals(2)
        rule.onAllNodesWithContentDescription("Waiting in the background", useUnmergedTree = true).assertCountEquals(2)
        rule.onNodeWithText("Working").assertIsDisplayed()
        rule.onNodeWithText("Working (Background)").assertIsDisplayed()
        rule.onNodeWithText("Waiting in the background").assertIsDisplayed()
    }
}
