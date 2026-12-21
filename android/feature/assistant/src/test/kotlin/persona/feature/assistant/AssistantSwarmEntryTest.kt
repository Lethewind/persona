package persona.feature.assistant

import androidx.activity.ComponentActivity
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SwarmBoardResponse
import persona.core.contracts.SwarmMember
import persona.core.contracts.SwarmMessage
import persona.core.contracts.SwarmMeta
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.DraftSnapshot
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.MainConversationSender
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SwarmBoardApi
import persona.core.contracts.api.SwarmBoardReadResult
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalManagerRoster
import persona.core.designsystem.PersonaTheme
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class AssistantSwarmEntryTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val mainKey = SessionKey("dev", "conv-main")
    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) = Unit
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }

    @Before fun setup() = AssistantManagerChoice.choose("hub", null, "assistant")
    @After fun cleanup() = AssistantManagerChoice.reset()

    private inner class FakeHub : AssistantRepository, MessageSender, MainConversationSender {
        override val assistant = MutableStateFlow(
            AssistantSnapshot(
                mainSession = mainKey,
                conversations = listOf(
                    Session(machineId = "dev", sessionId = "conv-main", title = "Main", assistant = true),
                ),
            ),
        )
        override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
        override suspend fun refresh() = Unit
        override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
        override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
        suspend fun start() = SessionKey("dev", "conv-new")
    }

    private fun showAssistant(hub: FakeHub, api: SwarmBoardApi, requested: () -> SessionKey = { mainKey }) {
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, reduceMotion = true) {
                CompositionLocalProvider(
                    LocalManagerRoster provides ManagerRoster(
                        listOf(HubManager("assistant", "Helper", online = true, isDefault = true)),
                        "assistant",
                    ),
                ) {
                    AssistantScreen(
                        navigator = navigator,
                        repository = hub,
                        messageSender = hub,
                        startConversation = hub::start,
                        mainConversationSender = hub,
                        requestedSession = requested(),
                        machines = listOf(Machine("dev", name = "Dev", online = true)),
                        chatContent = { Text("chat:${it.sessionId}") },
                        swarmBoard = api,
                    )
                }
            }
        }
    }

    // Keep every subsequent request pending so an unintended Hidden frame cannot be
    // masked by an immediately successful response.
    private class FirstProbeOnly : SwarmBoardApi {
        val calls = mutableListOf<Pair<String, String?>>()

        override suspend fun sessionSwarm(session: SessionKey, sinceSeq: Long, limit: Int?, summary: Boolean) =
            SwarmBoardReadResult.Unsupported

        override suspend fun assistantSwarm(
            conversationId: String,
            machineId: String?,
            manager: String?,
            sinceSeq: Long,
            limit: Int?,
            summary: Boolean,
        ): SwarmBoardReadResult {
            calls += conversationId to manager
            if (calls.size > 1) awaitCancellation()
            return SwarmBoardReadResult.Loaded(
                SwarmBoardResponse(present = true, active = false, swarm = SwarmMeta(swarmId = "s1")),
            )
        }
    }

    @Test fun sameConversationKeepsSwarmAcrossStampedAndUnstampedRows() {
        val hub = FakeHub()
        val api = FirstProbeOnly()
        val snapshot = hub.assistant.value
        fun publish(manager: String?) {
            hub.assistant.value = snapshot.copy(conversations = listOf(snapshot.conversations.single().copy(manager = manager)))
        }
        publish("assistant")
        showAssistant(hub, api)
        rule.onNodeWithTag("swarm-topbar-button").assertIsDisplayed()
        for (stamp in listOf(null, "assistant", "", "assistant", " ", "assistant")) {
            rule.runOnIdle { publish(stamp) }
            rule.onNodeWithTag("swarm-topbar-button").assertIsDisplayed()
        }
        assertEquals(listOf("conv-main" to "assistant"), api.calls)
    }

    @Test fun switchingConversationHidesPreviousSwarmWhileLoading() {
        val hub = FakeHub()
        val api = FirstProbeOnly()
        val requested = mutableStateOf(mainKey)
        showAssistant(hub, api) { requested.value }
        rule.onNodeWithTag("swarm-topbar-button").assertIsDisplayed()
        rule.runOnIdle { requested.value = SessionKey("dev", "conv-new") }
        rule.onNodeWithTag("swarm-topbar-button").assertDoesNotExist()
        assertEquals(listOf("conv-main", "conv-new"), api.calls.map { it.first })
    }

    @Test fun switchingHubsRetiresProbeEvenWhenReturningToSameConversation() {
        val api = FirstProbeOnly()
        showAssistant(FakeHub(), api)
        rule.onNodeWithTag("swarm-topbar-button").assertIsDisplayed()
        rule.runOnIdle {
            AssistantManagerChoice.atHub("other")
            AssistantManagerChoice.atHub("hub")
        }
        rule.onNodeWithTag("swarm-topbar-button").assertDoesNotExist()
        assertEquals(2, api.calls.size)
    }

    @Test fun switchingConversationClosesPreviousBoard() {
        val requested = mutableStateOf(mainKey)
        showAssistant(FakeHub(), FirstProbeOnly()) { requested.value }
        rule.onNodeWithTag("swarm-topbar-button").performClick()
        rule.onNodeWithTag("swarm-board-sheet").assertIsDisplayed()
        rule.runOnIdle { requested.value = SessionKey("dev", "conv-new") }
        rule.onNodeWithTag("swarm-board-sheet").assertDoesNotExist()
    }

    @Test fun assistantTopBarHidesSwarmButtonWhenAbsent() {
        val hub = FakeHub()
        val absentApi = object : SwarmBoardApi {
            override suspend fun sessionSwarm(session: SessionKey, sinceSeq: Long, limit: Int?, summary: Boolean) =
                SwarmBoardReadResult.Unsupported

            override suspend fun assistantSwarm(
                conversationId: String,
                machineId: String?,
                manager: String?,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ) = SwarmBoardReadResult.Loaded(SwarmBoardResponse(present = false))
        }

        showAssistant(hub, absentApi)
        rule.waitForIdle()
        rule.onNodeWithTag("swarm-topbar-button").assertDoesNotExist()
        rule.onNodeWithTag("swarm-entry-bar").assertDoesNotExist()
    }

    @Test fun assistantTopBarShowsSwarmButtonWhenPresentAndOpensLiveBoardSheet() {
        val hub = FakeHub()
        val presentApi = object : SwarmBoardApi {
            override suspend fun sessionSwarm(session: SessionKey, sinceSeq: Long, limit: Int?, summary: Boolean) =
                SwarmBoardReadResult.Unsupported

            override suspend fun assistantSwarm(
                conversationId: String,
                machineId: String?,
                manager: String?,
                sinceSeq: Long,
                limit: Int?,
                summary: Boolean,
            ): SwarmBoardReadResult = SwarmBoardReadResult.Loaded(
                SwarmBoardResponse(
                    present = true,
                    active = false,
                    machineId = "dev",
                    sessionId = conversationId,
                    latestSeq = 1L,
                    swarm = SwarmMeta(swarmId = "s1", title = "Assistant Swarm"),
                    members = listOf(
                        SwarmMember(name = "coordinator", role = "coordinator", state = "waiting"),
                        SwarmMember(name = "worker-a", role = "worker", state = "stopped"),
                    ),
                    messages = if (summary) emptyList() else listOf(
                        SwarmMessage(seq = 1L, agent = "worker-a", text = "All checks passed", time = "2026-12-17 02:15:00"),
                    ),
                ),
            )
        }

        showAssistant(hub, presentApi)
        rule.waitUntil(timeoutMillis = 5_000L) {
            runCatching { rule.onNodeWithTag("swarm-topbar-button").assertIsDisplayed(); true }.getOrDefault(false)
        }
        rule.onNodeWithTag("swarm-entry-bar").assertDoesNotExist()
        rule.onNodeWithTag("swarm-topbar-dot:ended").assertExists()

        // Tapping the top-bar icon button opens LiveSwarmBoardSheet with board content.
        rule.onNodeWithTag("swarm-topbar-button").performClick()
        rule.waitUntil(timeoutMillis = 5_000L) {
            runCatching { rule.onNodeWithTag("swarm-board-sheet").assertIsDisplayed(); true }.getOrDefault(false)
        }
        rule.onNodeWithTag("swarm-message:1").assertIsDisplayed()
    }
}
