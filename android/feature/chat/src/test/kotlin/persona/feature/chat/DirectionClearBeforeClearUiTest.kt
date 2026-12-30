package persona.feature.chat

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.data.CachedChat
import persona.core.data.ChatItemsCache
import persona.core.data.HubChatRepository
import persona.core.data.KotlinContinuityAdapter
import persona.core.designsystem.PersonaTheme

/**
 * Verifies the "Show earlier history" entry in [ChatScreen] / [ChatPageReaderContent] (#48782):
 * - Freshly cleared empty direction chats show the button inside the empty state and tapping it requests
 *   `include_before_clear=1&before_seq=<clear_floor_seq + 1>` and renders the loaded pre-clear transcript.
 * - Cleared direction chats with post-clear messages show the button above the transcript and tapping it loads
 *   pre-clear history while keeping continuation paging active when `has_more` is true.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class DirectionClearBeforeClearUiTest {
    @get:Rule val rule = createComposeRule()

    private val key = SessionKey("computer-a", "dir-clear-ui")
    private val session = Session(key.machineId, key.sessionId, title = "Cleared direction", status = "done", agent = "claude")

    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class Cache : ChatItemsCache {
        override suspend fun load(session: SessionKey) = CachedChat()
        override suspend fun save(session: SessionKey, snapshot: CachedChat) = Unit
    }

    private inner class Transport(
        private val latestItems: List<Item>,
        private val beforeClearHasMore: Boolean,
    ) : ChatTransport {
        val queries = CopyOnWriteArrayList<ItemsQuery>()

        override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse {
            queries += query
            return when {
                query.includeBeforeClear && query.beforeSeq == 42 -> ItemsResponse(
                    items = listOf(Item("20#0", 20, role = "assistant", kind = "text", text = "Earlier message 20")),
                    hasMore = beforeClearHasMore,
                    history = "hist-2",
                    fromSeq = 19,
                    toSeq = 41,
                    clearFloorSeq = 41,
                )
                query.includeBeforeClear && query.beforeSeq == 20 -> ItemsResponse(
                    items = listOf(Item("1#0", 1, role = "user", kind = "text", text = "Earlier message 1")),
                    hasMore = false,
                    history = "hist-2",
                    fromSeq = 0,
                    toSeq = 19,
                    clearFloorSeq = 41,
                )
                else -> ItemsResponse(
                    items = latestItems,
                    hasMore = false,
                    history = "hist-2",
                    fromSeq = 41,
                    toSeq = latestItems.maxOfOrNull { it.seq } ?: 41,
                    clearFloorSeq = 41,
                )
            }
        }

        override suspend fun machines(): List<Machine> = listOf(Machine(key.machineId, "Computer A", online = true))
        override suspend fun sessions(): List<Session> = listOf(session)
        override suspend fun interactions(): List<Interaction> = emptyList()
        override suspend fun resolve(id: String, resolution: Resolution) = Unit
        override suspend fun image(session: SessionKey, itemId: String) = byteArrayOf()
        override suspend fun fullItem(session: SessionKey, itemId: String) = Item(itemId)
    }

    private fun mount(transport: Transport, block: () -> Unit) {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            val sessions = object : SessionsRepository {
                override val machines = MutableStateFlow(listOf(Machine(key.machineId, "Computer A", online = true)))
                override val sessions = MutableStateFlow(listOf(session))
                override suspend fun refresh() = Unit
            }
            val chats = HubChatRepository(
                transport,
                Connection(),
                Cache(),
                sessions,
                scope,
                continuityFactory = { chat, _ -> KotlinContinuityAdapter(chat) },
            )
            val sender = object : MessageSender {
                override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
                override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
            }
            val interactions = object : InteractionCenter {
                override val pending = MutableStateFlow(emptyList<Interaction>())
                override suspend fun refresh() = Unit
                override suspend fun resolve(id: String, resolution: Resolution) = Unit
            }
            rule.setContent {
                PersonaTheme(reduceMotion = true) {
                    Box(Modifier.fillMaxSize()) {
                        ChatScreen(key, chats, sender, interactions, sessions, onBack = {})
                    }
                }
            }
            block()
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun emptyClearedChatShowsEarlierHistoryButtonAndLoadsPreClearPage() {
        val transport = Transport(latestItems = emptyList(), beforeClearHasMore = false)
        mount(transport) {
            rule.waitUntil(10_000) {
                rule.onAllNodesWithTag("chat.direction.earlier-history").fetchSemanticsNodes().size == 1
            }
            assertTrue("initial load must not send include_before_clear", transport.queries.none { it.includeBeforeClear })

            rule.onNodeWithTag("chat.direction.earlier-history").performClick()

            rule.waitUntil(10_000) {
                transport.queries.any { it.includeBeforeClear && it.beforeSeq == 42 } &&
                    rule.onAllNodesWithTag("chat.direction.earlier-history").fetchSemanticsNodes().isEmpty() &&
                    rule.onAllNodesWithText("Earlier message 20").fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithText("Earlier message 20").assertExists()
            assertEquals(1, transport.queries.count { it.includeBeforeClear })
        }
    }

    @Test
    fun nonEmptyClearedChatShowsEarlierHistoryButtonAboveTranscript() {
        val transport = Transport(
            latestItems = listOf(Item("42#0", 42, role = "user", kind = "text", text = "Post-clear message 42")),
            beforeClearHasMore = true,
        )
        mount(transport) {
            rule.waitUntil(10_000) {
                rule.onAllNodesWithTag("chat.direction.earlier-history").fetchSemanticsNodes().size == 1
            }
            assertTrue("initial load must not send include_before_clear", transport.queries.none { it.includeBeforeClear })
            rule.onNodeWithText("Post-clear message 42", substring = true).assertExists()
            rule.onNodeWithTag("chat.direction.earlier-history").performClick()

            rule.waitUntil(10_000) {
                transport.queries.any { it.includeBeforeClear && it.beforeSeq == 42 } &&
                    rule.onAllNodesWithTag("chat.direction.earlier-history").fetchSemanticsNodes().isEmpty() &&
                    rule.onAllNodesWithText("Earlier message 20", substring = true).fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithText("Earlier message 20", substring = true).assertExists()
            rule.onNodeWithText("Post-clear message 42", substring = true).assertExists()
            assertTrue(rule.onAllNodesWithTag("chat.direction.earlier-history").fetchSemanticsNodes().isEmpty())
            // Either ChatListEffects auto-loaded page 2 or the manual "Load earlier messages" button stays available.
            if (transport.queries.none { it.includeBeforeClear && it.beforeSeq == 20 }) {
                rule.onNodeWithText("Load earlier messages").performClick()
            }
            rule.waitUntil(10_000) {
                transport.queries.any { it.includeBeforeClear && it.beforeSeq == 20 } &&
                    rule.onAllNodesWithText("Earlier message 1", substring = true).fetchSemanticsNodes().isNotEmpty()
            }
            rule.onNodeWithText("Earlier message 1", substring = true).assertExists()
        }
    }
}
