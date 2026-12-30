package persona.feature.assistant

import androidx.activity.ComponentActivity
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.hasClickAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.ConversationSwitchState
import persona.core.contracts.api.DirectionClearAnswer
import persona.core.contracts.api.DirectionClearPhase
import persona.core.contracts.api.DirectionClearReceipt
import persona.core.contracts.api.DirectionClearRefusal
import persona.core.contracts.api.DirectionClearRefusalCode
import persona.core.contracts.api.DirectionClearRequest
import persona.core.contracts.api.DirectionClearTurn
import persona.core.contracts.api.DirectionClearTurnStatus
import persona.core.contracts.api.DraftSnapshot
import persona.core.contracts.api.MainConversationSender
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.LocalHubFeatures
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator
import persona.feature.chat.DirectionChatClear
import persona.feature.chat.DirectionClearFeature
import persona.feature.chat.LocalDirectionChatClear
import persona.feature.chat.LocalMainChatClear
import java.time.Instant

/**
 * Direction chat clear wiring in [AssistantScreen] (#48782):
 * - Eligible direction leaders on a hub with `assistant_direction_clear` expose `Clear context` in the title menu and
 *   provide [LocalDirectionChatClear] to the embedded chat composer.
 * - Active-turn `409 segment_confirmation_required` opens the confirmation dialog and resubmits with the token.
 * - Ordinary side chats, hubs without `assistant_direction_clear`, ineligible directions, and demo mode hide it.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class DirectionClearAssistantTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val main = Session(machineId = "mac", sessionId = "main", title = "Main", assistant = true)
    private val leader = Session(machineId = "mac", sessionId = "dir-1", title = "Growth", assistant = true)
    private val side = Session(machineId = "mac", sessionId = "side-1", title = "Trip plan", assistant = true)
    private val notices = mutableListOf<Pair<String, FeedbackStyle?>>()
    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) = Unit
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }

    private fun show(
        hub: Hub,
        features: Set<String> = setOf(DirectionClearFeature, ClearMainFeature),
        open: Session = leader,
        demo: Boolean = false,
    ) {
        rule.setContent {
            CompositionLocalProvider(
                LocalHubFeatures provides features,
                LocalAppFeedback provides object : AppFeedback {
                    override fun failure(error: Throwable, operation: Boolean) = false
                    override fun notice(message: String): Boolean { notices += message to null; return true }
                    override fun notice(message: String, style: FeedbackStyle): Boolean { notices += message to style; return true }
                },
            ) {
                AssistantScreen(
                    navigator, hub, hub,
                    startConversation = { error("Unexpected creation") },
                    demo = demo,
                    requestedSession = open.key,
                    management = hub,
                    mainConversationSender = hub,
                    composerService = null,
                    chatContent = { key ->
                        Text("chat:${key.sessionId}")
                        hub.directionClear = LocalDirectionChatClear.current
                        hub.mainClear = LocalMainChatClear.current
                    },
                )
            }
        }
        rule.onNodeWithText("chat:${open.sessionId}").assertExists()
        rule.waitForIdle()
    }

    private fun openTitleMenu(title: String) {
        rule.onNode(hasText(title) and hasClickAction()).performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Details").assertExists()
    }

    @Test fun eligibleDirectionOffersTitleMenuAndComposerBridgeAndClears() {
        val hub = Hub()
        hub.clearAnswers += DirectionClearAnswer.Receipt(
            200,
            DirectionClearReceipt(
                operationId = "op-any",
                epoch = 5,
                phase = DirectionClearPhase.Accepted,
                history = "hist-5",
                clearFloorAt = "2026-12-30T10:00:00Z",
                clearFloorSeq = 0,
            ),
        )
        show(hub)
        rule.runOnIdle {
            assertNotNull(hub.directionClear)
            assertTrue(hub.directionClear!!.offered)
            assertNull(hub.mainClear)
        }
        val refreshesBefore = hub.refreshes
        openTitleMenu("Growth")
        rule.onNodeWithText("Clear context").assertExists().performClick()
        rule.waitForIdle()
        rule.runOnIdle {
            assertEquals(1, hub.clearRequests.size)
            assertEquals(4L, hub.clearRequests.single().expectedEpoch)
            assertEquals(refreshesBefore + 1, hub.refreshes)
            assertEquals(listOf("Direction chat cleared" to null), notices)
        }
    }

    @Test fun activeTurnConfirmationDialogAppearsAndResubmitsWithToken() {
        val hub = Hub()
        val futureExpiry = Instant.now().plusSeconds(300).toString()
        hub.clearAnswers += DirectionClearAnswer.Refused(
            DirectionClearRefusal(
                epoch = 4,
                code = DirectionClearRefusalCode.ConfirmationRequired,
                message = "Active turn running",
                confirmationToken = "tok-live",
                state = DirectionClearTurn(
                    status = DirectionClearTurnStatus.Working,
                    turnId = "turn-1234567890ab",
                    expiresAt = futureExpiry,
                ),
            ),
        )
        hub.clearAnswers += DirectionClearAnswer.Receipt(
            200,
            DirectionClearReceipt(
                epoch = 5,
                phase = DirectionClearPhase.Accepted,
                history = "hist-5",
                clearFloorAt = "2026-12-30T10:00:00Z",
                clearFloorSeq = 0,
            ),
        )
        show(hub)
        rule.runOnIdle { hub.directionClear!!.request() }
        rule.waitForIdle()
        rule.onNodeWithText("Stop the current turn and clear context?").assertExists()
        rule.onNodeWithText("Stop and clear").performClick()
        rule.waitForIdle()
        rule.runOnIdle {
            assertEquals(2, hub.clearRequests.size)
            assertEquals(hub.clearRequests[0].operationId, hub.clearRequests[1].operationId)
            assertEquals("tok-live", hub.clearRequests[1].confirmationToken)
            assertTrue(notices.any { it.first == "Direction chat cleared" })
        }
    }

    @Test fun ordinaryChatHidesDirectionClear() {
        val sideHub = Hub()
        show(sideHub, open = side)
        rule.runOnIdle { assertNull(sideHub.directionClear) }
        openTitleMenu("Persona")
        rule.onAllNodesWithText("Clear context").assertCountEquals(0)
    }

    @Test fun hubWithoutFeatureHidesDirectionClear() {
        val oldHub = Hub()
        show(oldHub, features = setOf(ClearMainFeature), open = leader)
        rule.runOnIdle { assertNull(oldHub.directionClear) }
        openTitleMenu("Growth")
        rule.onAllNodesWithText("Clear context").assertCountEquals(0)
    }

    @Test fun demoModeHidesDirectionClear() {
        val demoHub = Hub()
        show(demoHub, open = leader, demo = true)
        rule.runOnIdle { assertNull(demoHub.directionClear) }
        openTitleMenu("Persona")
        rule.onAllNodesWithText("Clear context").assertCountEquals(0)
    }

    inner class Hub : AssistantRepository, MessageSender, MainConversationSender, AssistantManagement {
        override val assistant = MutableStateFlow(
            AssistantSnapshot(
                mainSession = main.key,
                conversations = listOf(main, leader, side),
                leaders = listOf(leader.sessionId),
                directionNames = mapOf(leader.sessionId to "Growth"),
            ),
        )
        override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
        var switchState: ConversationSwitchState = ConversationSwitchState(enabled = true, epoch = 4, directionClear = true)
        val clearAnswers = ArrayDeque<DirectionClearAnswer>()
        val clearRequests = mutableListOf<DirectionClearRequest>()
        var refreshes = 0
        var directionClear: DirectionChatClear? = null
        var mainClear: persona.feature.chat.MainChatClear? = null

        override suspend fun conversationSwitchState(session: SessionKey): ConversationSwitchState = switchState

        override suspend fun clearDirection(session: SessionKey, request: DirectionClearRequest): DirectionClearAnswer {
            clearRequests += request
            return when (val next = clearAnswers.removeFirst()) {
                is DirectionClearAnswer.Receipt -> next.copy(receipt = next.receipt.copy(operationId = request.operationId))
                is DirectionClearAnswer.Refused -> next.copy(refusal = next.refusal.copy(operationId = request.operationId))
            }
        }

        override suspend fun refresh() { refreshes++ }
        override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
        override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
        override suspend fun warm() = Unit
        override suspend fun endConversation(session: SessionKey) = error("Unexpected end")
        override suspend fun tasks(): List<ScheduledTask> = emptyList()
        override suspend fun saveTask(task: ScheduledTask) = error("Unexpected save")
        override suspend fun deleteTask(id: String) = error("Unexpected delete")
        override suspend fun runTask(id: String): SessionKey = error("Unexpected run")
        override suspend fun freshTask(id: String): ScheduledTask = error("Unexpected fresh")
        override suspend fun runs(): List<Run> = emptyList()
        override suspend fun notes() = AssistantNotes()
        override suspend fun setNotes(text: String) = error("Unexpected notes")
        override suspend fun memory(): List<MemoryFile> = emptyList()
        override suspend fun saveMemory(name: String, content: String) = error("Unexpected memory")
        override suspend fun deleteMemory(name: String) = error("Unexpected delete")
    }
}
