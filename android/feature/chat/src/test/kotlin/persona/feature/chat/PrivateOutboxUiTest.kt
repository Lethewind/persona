package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.unit.Density
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import java.io.File
import org.robolectric.annotation.GraphicsMode
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import androidx.compose.foundation.layout.width
import androidx.compose.ui.unit.dp
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.contracts.api.*

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "zh-w360dp-h780dp-xhdpi")
class PrivateOutboxUiTest {
    @get:Rule val rule = createComposeRule()
    private val calls = mutableListOf<String>()
    private val fake = object : ChatActions {
        var state = "held"
        var bound = true
        var full = false
        var target = "s"
        var enabled = true
        var reply: String? = null
        var rejected: String? = null
        var messageId = "m"
        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
        override suspend fun verify(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
        override suspend fun privateOutbox(session: Session, command: OutboxCommand): OutboxView {
            calls.add(command.action)
            when (command.action) {
                "release-once" -> {
                    state = "unknown"
                    error("lost receipt")
                }
                "cancel" -> state = "cancelled"
                "enable" -> enabled = true
                "disable" -> enabled = false
                "hold" -> {
                    if (command.text == "wrong") {
                        rejected = requireNotNull(command.id)
                        error("hold rejected")
                    }
                    rejected?.let { assertEquals(it, command.id) }
                    assertEquals("private", command.text)
                    messageId = requireNotNull(command.id)
                    state = "held"
                }
            }
            return OutboxView(target, calls.size.toString(), enabled, listOf(OutboxRow(messageId, state, reply)), bound, full)
        }
    }
    private fun open() {
        rule.setContent { if (!PrivateOutbox(Session("pc", "s"), fake)) Text("ordinary") }
        rule.onNodeWithText("ordinary").assertDoesNotExist()
        rule.onNodeWithText("隐私待发箱").assertIsNotEnabled()
    }

    @Test fun toggleHoldAndReturnToOrdinaryComposer() {
        fake.enabled = false
        fake.state = "cancelled"
        rule.setContent { if (!PrivateOutbox(Session("pc", "s"), fake)) Text("ordinary") }
        rule.onNodeWithText("ordinary").assertExists()
        rule.onNodeWithText("隐私待发箱").performClick()
        rule.onNodeWithText("ordinary").assertDoesNotExist()
        rule.onNode(hasSetTextAction()).performScrollTo().performTextInput("private")
        rule.onNodeWithText("存为待发").performScrollTo().performClick()
        rule.onNodeWithText("待发 · 已存电脑", substring = true).assertExists()
        rule.onNodeWithText("隐私待发箱").assertIsNotEnabled()
        rule.onNodeWithText("取消待发").performScrollTo().performClick()
        confirmCancellation()
        rule.onNodeWithText("隐私待发箱").performScrollTo().performClick()
        rule.onNodeWithText("普通发送可能", substring = true).assertExists()
        rule.onNodeWithText("关闭隐私模式").performClick()
        rule.onNodeWithText("ordinary").assertExists()
        assertEquals(listOf("status", "enable", "hold", "cancel", "disable"), calls)
    }

    @Test fun pollsOnlyStatusAndShowsFinalReplyAfterConsumption() {
        fake.state = "queued"
        fake.reply = "TEST-REPLY"
        open()
        rule.onNodeWithText("TEST-REPLY").assertDoesNotExist()
        fake.state = "consumed"
        rule.mainClock.advanceTimeBy(5500)
        rule.onNodeWithText("TEST-REPLY").assertExists()
        rule.mainClock.advanceTimeBy(12000)
        assertEquals(listOf("status", "status"), calls)
    }

    @Test fun editRejectedHoldAfterRefreshWithoutChangingId() {
        open()
        rule.onNode(hasSetTextAction()).performScrollTo().performTextInput("wrong")
        rule.onNodeWithText("存为待发").performScrollTo().performClick()
        rule.onNodeWithText("隐私待发箱 · 刷新").performScrollTo().performClick()
        rule.onNode(hasSetTextAction()).performScrollTo().performTextReplacement("private")
        rule.onNodeWithText("存为待发").performScrollTo().performClick()
        assertEquals(listOf("status", "hold", "status", "hold"), calls)
        assertEquals(fake.rejected, fake.messageId)
    }

    @Test fun transcriptShowsOnlyConsumedPairs() {
        rule.setContent {
            PrivateTranscript(OutboxView("s", "1", true, listOf(
                OutboxRow("a", "consumed", "answer", "question"),
                OutboxRow("b", "held", "hidden", "secret"),
                OutboxRow("c", "unknown", "wrong", "unverified"),
            )))
        }
        rule.onNodeWithText("question").assertExists()
        rule.onNodeWithText("answer").assertExists()
        rule.onNodeWithText("secret").assertDoesNotExist()
        rule.onNodeWithText("wrong").assertDoesNotExist()
    }

    @Test fun cancelDoesNotRelease() {
        open()
        rule.onNodeWithText("取消待发").performScrollTo().performClick()
        assertEquals(listOf("status"), calls)
        confirmCancellation()
        rule.onNodeWithText("已取消", substring = true).assertExists()
        rule.onNodeWithText("隐私待发箱").assertIsEnabled()
        assertEquals(listOf("status", "cancel"), calls)
    }

    @Test fun explicitConfirmationAndRecovery() {
        open()
        rule.onNodeWithText("继续一次").performScrollTo().performClick()
        rule.onNodeWithText("入队后", substring = true).assertExists()
        assertEquals(listOf("status"), calls)
        rule.onNode(hasText("继续一次") and hasAnyAncestor(isDialog())).performClick()
        rule.onNodeWithText("状态未确认", substring = true).assertExists()
        rule.onNodeWithText("继续一次").assertIsNotEnabled()
        rule.onNodeWithText("隐私待发箱 · 刷新").performScrollTo().performClick()
        rule.onNodeWithText("结果未知", substring = true).assertExists()
        rule.onNodeWithText("继续一次").assertDoesNotExist()
        rule.onNodeWithText("取消待发").assertDoesNotExist()
        rule.onNodeWithText("ordinary").assertDoesNotExist()
        assertEquals(listOf("status", "release-once", "status"), calls)
    }

    @Test fun unboundSessionHasNoModePreference() {
        fake.bound = false
        fake.enabled = false
        rule.setContent { if (!PrivateOutbox(Session("pc", "s"), fake)) Text("ordinary") }
        rule.onNodeWithText("ordinary").assertExists()
        rule.onNodeWithText("隐私待发箱").assertDoesNotExist()
        rule.onNode(hasSetTextAction()).assertDoesNotExist()
    }

    @Test fun mismatchedSessionFailsClosed() {
        fake.target = "other"
        fake.state = "consumed"
        fake.reply = "NOT-OURS"
        rule.setContent { if (!PrivateOutbox(Session("pc", "s"), fake)) Text("ordinary") }
        rule.onNodeWithText("状态未确认", substring = true).assertExists()
        rule.onNodeWithText("NOT-OURS").assertDoesNotExist()
        rule.onNodeWithText("ordinary").assertDoesNotExist()
        assertEquals(listOf("status"), calls)
    }

    @Test fun fullOutboxStillAllowsCancellation() {
        fake.full = true
        open()
        rule.onNode(hasSetTextAction()).performScrollTo().performTextInput("private")
        rule.onNodeWithText("存为待发").performScrollTo().assertIsNotEnabled()
        rule.onNodeWithText("取消待发").performScrollTo().assertIsEnabled()
        assertEquals(listOf("status"), calls)
    }

    @Test fun narrowScreenKeepsActionsReachable() {
        rule.setContent {
            androidx.compose.foundation.layout.Box(androidx.compose.ui.Modifier.width(280.dp)) {
                PrivateOutbox(Session("pc", "s"), fake)
            }
        }
        for (label in listOf("隐私待发箱 · 刷新", "继续一次", "取消待发", "存为待发")) {
            val bounds = rule.onNodeWithText(label).performScrollTo().assertIsDisplayed()
                .fetchSemanticsNode().touchBoundsInRoot
            with(rule.density) {
                org.junit.Assert.assertTrue(label, bounds.width.toDp() >= 48.dp && bounds.height.toDp() >= 48.dp)
            }
        }
    }

    private fun confirmCancellation() {
        rule.onNode(hasText("取消待发") and hasAnyAncestor(isDialog())).performClick()
    }

    @Test @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun lightOutbox() = render(false)

    @Test @GraphicsMode(GraphicsMode.Mode.NATIVE)
    fun darkOutbox() = render(true)

    @Test @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    fun lightLargeText() = render(false, 2f)

    @Test @GraphicsMode(GraphicsMode.Mode.NATIVE)
    fun darkLargeText() = render(true, 2f)

    private fun render(dark: Boolean, scale: Float = 1f) {
        val sample = OutboxView("s", "1", true, listOf(OutboxRow("example", "consumed", "Four.", "What is two plus two?")))
        fake.messageId = "example2"
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Brief) {
                CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, scale)) {
                    Surface(Modifier.fillMaxSize().testTag("outbox")) {
                        Column {
                            PrivateTranscript(sample, Modifier.weight(1f))
                            PrivateOutbox(Session("pc", "s"), fake)
                        }
                    }
                }
            }
        }
        rule.onNodeWithText("Four.").assertIsDisplayed()
        val image = rule.onNodeWithTag("outbox").captureToImage().asAndroidBitmap()
        val dir = File("build/private-outbox-shots").apply { mkdirs() }
        val name = if (dark) "dark" else "light"
        File(dir, "$name-${scale}x.png").outputStream().use {
            check(image.compress(Bitmap.CompressFormat.PNG, 100, it))
        }
    }
}
