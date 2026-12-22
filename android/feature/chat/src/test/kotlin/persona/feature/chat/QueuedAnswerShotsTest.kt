package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextReplacement
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.Instant
import java.time.OffsetDateTime
import java.time.ZoneOffset
import java.time.format.DateTimeFormatter
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.Resolution
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi", application = QuestionTestApplication::class)
class QueuedAnswerShotsTest {
    @get:Rule val rule = createComposeRule()

    private val question = Interaction("question", "computer", "session", kind = "question", agent = "codex",
        canQueueAnswer = true, canCancel = true,
        questions = listOf(Question("Which checks should I run?", options = listOf(
            QuestionOption("Unit tests"), QuestionOption("Full suite"),
        ))))
    private val queued = "The answer is queued. It will be delivered when the Agent is idle."
    private val refusal = "The Persona server didn't take this answer. You can answer again."
    private val unknown = "Check the request first, or look at the terminal"

    @Test fun theQueuedCardShowsItsReceiptAndKeepsItsControlsLockedInBothAppearances() {
        val request = question.copy(answerDelivery = "queued")
        var dark by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = dark, reduceMotion = true) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).testTag("queued-answer-shot")) {
                    InteractionPanel(listOf(request), null, 600.dp, null, setOf(request.id),
                        onResolve = { _, _ -> error("A queued card cannot send") }, onTerminal = null, onOverlay = {},
                        terminalHelp = false, commandInputErrors = mapOf(request.id to refusal))
                }
            }
        }
        val output = File(System.getProperty("persona.shots") ?: "build/queued-answer-shots").also { it.mkdirs() }
        for (night in listOf(false, true)) {
            rule.runOnIdle { dark = night }
            rule.onNodeWithText(queued).assertIsDisplayed()
            rule.onNodeWithText("1. Unit tests").assertIsNotEnabled()
            rule.onNodeWithText("Other answer…").assertIsNotEnabled()
            rule.onNodeWithContentDescription("Close question without answering").assertIsNotEnabled()
            rule.onNodeWithText("Retry").assertDoesNotExist()
            rule.onNodeWithText(refusal).assertDoesNotExist()
            rule.onNodeWithText(unknown).assertDoesNotExist()
            val bitmap = rule.onNodeWithTag("queued-answer-shot").captureToImage().asAndroidBitmap()
            val theme = if (night) "dark" else "light"
            File(output, "queued-answer-$theme.png").outputStream().use {
                assertTrue(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
        }
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w400dp-h2400dp-xhdpi", application = QuestionTestApplication::class)
    fun theQueuedCardShowsItsReceiptAndKeepsItsControlsLockedAtTheLargestTextSizeInBothAppearances() {
        val request = question.copy(answerDelivery = "queued")
        var dark by mutableStateOf(false)
        rule.setContent {
            CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, 2f)) {
                PersonaTheme(style = AppStyle.Glass, darkTheme = dark, reduceMotion = true) {
                    Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).testTag("queued-answer-shot")) {
                        InteractionPanel(listOf(request), null, 600.dp, null, setOf(request.id),
                            onResolve = { _, _ -> error("A queued card cannot send") }, onTerminal = null, onOverlay = {},
                            terminalHelp = false, commandInputErrors = mapOf(request.id to refusal))
                    }
                }
            }
        }
        val output = File(System.getProperty("persona.shots") ?: "build/queued-answer-shots").also { it.mkdirs() }
        for (night in listOf(false, true)) {
            rule.runOnIdle { dark = night }
            rule.onNodeWithText(queued).assertIsDisplayed()
            rule.onNodeWithText("1. Unit tests").assertIsNotEnabled()
            rule.onNodeWithText("Retry").assertDoesNotExist()
            val bitmap = rule.onNodeWithTag("queued-answer-shot").captureToImage().asAndroidBitmap()
            val theme = if (night) "dark" else "light"
            File(output, "queued-answer-$theme-font2.0.png").outputStream().use {
                assertTrue(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
        }
    }

    @Test fun deliveryUpdatesLockAndReopenTheSameFormAndRetainItsDraft() {
        var request by mutableStateOf(question)
        val state = ToDecideState(current = question.id)
        val sent = mutableListOf<Resolution>()
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                ToDecidePanel(ToDecideCard(request, false), listOf(question.id), 0, state, 600.dp,
                    null, busy = false, uncertain = false, linkVisible = false, blocked = null,
                    onViewSource = null, onAnswer = { sent += it })
            }
        }
        val draft = "Run the targeted checks"
        rule.onNodeWithText("Other answer…").performClick()
        rule.onNode(hasSetTextAction()).performTextReplacement(draft)
        rule.onNodeWithText("Submit").performClick()
        assertEquals(listOf(Resolution(answers = mapOf("Which checks should I run?" to draft))), sent)

        val answerField = rule.onNode(
            SemanticsMatcher.expectValue(SemanticsProperties.EditableText, AnnotatedString(draft)),
            useUnmergedTree = true,
        )
        rule.runOnIdle { request = question.copy(answerDelivery = "unconfirmed") }
        rule.onNodeWithText("Codex did not confirm the answer. Check the conversation or terminal before trying again.").assertIsDisplayed()
        answerField.assertIsNotEnabled()
        rule.onNodeWithText("Skip").assertIsNotEnabled()
        rule.onNodeWithText("Retry").assertDoesNotExist()

        for ((delivery, line) in listOf(
            "input_draft" to "The terminal has a draft. Send or clear it there, then submit your answer again.",
            "dialog_open" to "The terminal is waiting for a choice. Resolve it there, then submit your answer again.",
        )) {
            rule.runOnIdle { request = question.copy(answerDelivery = delivery) }
            rule.onNodeWithText(line).assertIsDisplayed()
            answerField.assertIsEnabled()
            rule.onNodeWithText("1. Unit tests").assertIsEnabled()
        }
    }

    @Test fun queuedCardWithWaitReasonShowsReasonElapsedAndInterruptAndDeliverAction() {
        var request by mutableStateOf(
            question.copy(
                agent = "claude",
                answerDelivery = "queued",
                answerQueuedAt = Instant.now().minusSeconds(12).toString(),
                answerWaitReason = "claude_hook_unavailable",
                canInterruptAnswer = true,
            ),
        )
        var blocked by mutableStateOf<String?>(null)
        val sent = mutableListOf<Resolution>()
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                InteractionPanel(
                    listOf(request),
                    null,
                    600.dp,
                    null,
                    emptySet(),
                    onResolve = { _, resolution -> sent += resolution },
                    onTerminal = null,
                    onOverlay = {},
                    blockedReason = blocked,
                    terminalHelp = false,
                )
            }
        }
        rule.onNodeWithText(
            "This question has no confirmed in-turn reply channel. Sending through the available channel would interrupt the turn.",
            substring = true,
        ).assertIsDisplayed()
        rule.onNodeWithText("Waiting ", substring = true).assertIsDisplayed()
        rule.onNodeWithText("1. Unit tests").assertIsNotEnabled()
        rule.onNodeWithTag("interrupt-deliver-button").assertIsDisplayed().assertIsEnabled().performClick()
        assertEquals(listOf(Resolution(action = "interrupt_and_deliver")), sent)

        rule.runOnIdle { blocked = "Answer on the computer" }
        rule.onNodeWithTag("interrupt-deliver-button").assertDoesNotExist()

        rule.runOnIdle {
            blocked = null
            request = request.copy(canInterruptAnswer = false)
        }
        rule.onNodeWithTag("interrupt-deliver-button").assertDoesNotExist()
    }

    @Test fun queuedCardParsesUtcOffsetAnswerQueuedAtWithoutDroppingElapsedWait() {
        val offsetQueuedAt = OffsetDateTime.now(ZoneOffset.ofHours(8))
            .minusSeconds(12)
            .format(DateTimeFormatter.ISO_OFFSET_DATE_TIME)
        val request = question.copy(
            agent = "claude",
            answerDelivery = "queued",
            answerQueuedAt = offsetQueuedAt,
            answerWaitReason = "claude_hook_unavailable",
            canInterruptAnswer = true,
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                AnswerDeliveryLine(request)
            }
        }
        rule.onNodeWithText("Waiting ", substring = true).assertIsDisplayed()
    }
}
