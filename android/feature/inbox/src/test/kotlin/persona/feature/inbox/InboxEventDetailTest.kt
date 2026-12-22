package persona.feature.inbox

import androidx.compose.foundation.layout.Box
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.*
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.InboxChainEntry
import persona.core.contracts.InboxChainLink
import persona.core.contracts.InboxEventFields
import persona.core.contracts.InboxHandling
import persona.core.contracts.InboxSuggestion
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.InboxEntry
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.domain.inbox.InboxItem
import persona.core.domain.sort.AgentSession
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.navigation.AppTab
import persona.core.navigation.ChatRoute
import persona.core.navigation.Navigator
import persona.core.navigation.RouteSource
import persona.core.inbox.*

/** The detail's header, current-state fallbacks and the timeline interaction, separate from the showcase captures. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w500dp-h1200dp-xhdpi")
class InboxEventDetailTest {
    @get:Rule val rule = createComposeRule()
    private val repository = FakeInboxRepository()
    private val opened = mutableListOf<NavKey>()
    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) { opened += key }
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }

    private fun record(now: String? = "confirm_reply", where: String? = "Launch group"): InboxRecord {
        val event = InboxEventFields(
            status = "action", where = where, now = now, handling = InboxHandling(state = "done"),
            suggestion = InboxSuggestion(version = 1, kind = "reply", text = "Friday works"), recap = "Processed it",
            chain = listOf(
                InboxChainEntry("c1", at = "2026-01-01T11:02:00Z", kind = "received", text = "Received", via = "chat"),
                InboxChainEntry("c2", at = "2026-01-01T11:03:00Z", kind = "handling", text = "Handling", via = "assistant",
                    link = InboxChainLink(type = "session", machineId = "m1", sessionId = "s-handling")),
                InboxChainEntry("c3", at = "2026-01-01T11:04:00Z", kind = "agent", text = "Agent", via = "agent",
                    link = InboxChainLink(type = "session", machineId = "m1", sessionId = "s-agent")),
                InboxChainEntry("c4", at = "2026-01-01T11:05:00Z", kind = "reported", text = "Reported", via = "agent"),
            ),
        )
        return InboxRecord(
            InboxItem("event", kind = "group", title = "Event title", sender = "Alex", preview = "Can we?", summary = "Summary",
                status = event.status, where = where),
            source = "chat", sourceLabel = "Team chat", event = event,
        )
    }

    private fun show(record: InboxRecord, sessions: List<AgentSession> = emptyList()) {
        repository.snapshot.value = InboxSnapshot(records = listOf(record), sessions = sessions)
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box { InboxEventScreen(repository, InboxEventRoute(record.item.id), navigator) }
            }
        }
    }

    @Test fun headerStateAndTimelineFollowTheSharedOrderAndSources() {
        val working = AgentSession(Session(machineId = "m1", sessionId = "s-agent", status = "working", state = "working"))
        val withoutSuggestion = record(now = "waiting").let { it.copy(event = it.event.copy(suggestion = null)) }
        show(withoutSuggestion, listOf(working))
        val meta = rule.onNodeWithText("Launch group · Alex: Can we?", useUnmergedTree = true).fetchSemanticsNode().boundsInRoot
        val now = rule.onNodeWithText("Waiting for a reply", useUnmergedTree = true).fetchSemanticsNode().boundsInRoot
        val summary = rule.onNodeWithText("Summary", useUnmergedTree = true).fetchSemanticsNode().boundsInRoot
        val recap = rule.onNodeWithText("Processed it", useUnmergedTree = true).fetchSemanticsNode().boundsInRoot
        val chain = rule.onNodeWithText("Timeline", useUnmergedTree = true).fetchSemanticsNode().boundsInRoot
        assertTrue(meta.top < now.top && now.top < summary.top && summary.top < recap.top && recap.top < chain.top)
        rule.onNodeWithText("AI summary", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithText("Conversation ›").performClick()
        assertEquals(ChatRoute("m1", "s-handling", source = RouteSource.InboxItem("event")), opened.last())
        rule.onNodeWithText("Received", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithText("Reported", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Assistant says", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Received", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Handling", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Agent", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Working", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Timeline").performClick()
        rule.onNodeWithText("Received", useUnmergedTree = true).assertDoesNotExist()
    }

    @Test fun stateAndConversationCoverSuggestionsTiersAndDone() {
        val suggested = record(now = null, where = null)
        show(suggested)
        rule.onNodeWithText("Alex: Can we?", useUnmergedTree = true).assertExists()
        // An older hub still gets its tier state and conversation; the suggestion is not repeated in the state row.
        rule.onNodeWithText("Needs you", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Friday works", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Suggested reply: Friday works", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithText("Conversation ›").assertExists()

        repository.snapshot.value = InboxSnapshot(records = listOf(record()))
        rule.onNodeWithText("Waiting for you to confirm a reply", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Conversation ›").assertExists()
        rule.onNodeWithText("Friday works", useUnmergedTree = true).assertExists()

        val tierOnly = suggested.copy(event = suggested.event.copy(suggestion = null, handling = null, status = "fyi"),
            item = suggested.item.copy(status = "fyi", tier = "fyi"))
        repository.snapshot.value = InboxSnapshot(records = listOf(tierOnly))
        rule.onAllNodesWithText("FYI", useUnmergedTree = true).assertCountEquals(1)

        val done = tierOnly.copy(item = tierOnly.item.copy(doneAt = "2026-01-01T12:00:00Z", status = null),
            event = tierOnly.event.copy(status = null, doneBy = "user"))
        repository.snapshot.value = InboxSnapshot(records = listOf(done))
        rule.onAllNodesWithText("Done", useUnmergedTree = true).assertCountEquals(1)
        rule.onNodeWithText("Conversation ›").assertExists()
        val doneWithoutConversation = done.copy(event = done.event.copy(chain = emptyList()))
        repository.snapshot.value = InboxSnapshot(records = listOf(doneWithoutConversation))
        rule.onNodeWithText("Conversation ›", useUnmergedTree = true).assertDoesNotExist()
    }

    @Test fun replyCardShowsExtensionAttributionOnlyWhenPresent() {
        val original = record()
        val suggestion = requireNotNull(original.event.suggestion)
        fun update(updated: InboxSuggestion) {
            repository.snapshot.value = InboxSnapshot(records = listOf(
                original.copy(event = original.event.copy(suggestion = updated))))
        }

        show(original)
        rule.onAllNodesWithText("Suggested by", substring = true, useUnmergedTree = true).assertCountEquals(0)

        update(suggestion.copy(publishedByExtension = "calendar-tools", publishedByExtensionName = "Calendar Tools"))
        rule.onNodeWithText("Suggested by Calendar Tools", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Suggested by calendar-tools", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithText("Friday works", useUnmergedTree = true).assertExists()

        update(suggestion.copy(publishedByExtension = "calendar-tools", publishedByExtensionName = " "))
        rule.onNodeWithText("Suggested by calendar-tools", useUnmergedTree = true).assertExists()

        update(suggestion.copy(publishedByExtension = " ", publishedByExtensionName = null))
        rule.onAllNodesWithText("Suggested by", substring = true, useUnmergedTree = true).assertCountEquals(0)
    }

    private class SuggestionRepo(initial: InboxRecord) : InboxRepository {
        override val entries = MutableStateFlow(emptyList<InboxEntry>())
        override val snapshot = MutableStateFlow(InboxSnapshot(records = listOf(initial)))
        val requests = mutableListOf<SuggestionRequest>()
        val handOffRequests = mutableListOf<InboxHandOffRequest>()
        var onSuggestion: suspend (SuggestionRequest) -> SuggestionOutcome = { SuggestionOutcome.Done }
        override suspend fun actOnSuggestion(request: SuggestionRequest): SuggestionOutcome {
            requests += request
            return onSuggestion(request)
        }
        override suspend fun item(itemId: String): InboxRecord? = snapshot.value.records.inboxRecord(itemId)
        override suspend fun handOff(request: InboxHandOffRequest): SessionKey? {
            handOffRequests += request
            return SessionKey("hub", "main")
        }
        override suspend fun refresh() = Unit
        override fun conversation(feedId: String, startPosition: Long?) = flowOf(LarkConversation())
        override suspend fun loadOlder(feedId: String) = Unit
        override suspend fun refreshConversation(feedId: String) = Unit
        override suspend fun setDone(itemId: String, done: Boolean) = Unit
        override suspend fun readDraft(target: ReplyTarget): ReplyDraft? = null
        override suspend fun saveDraft(target: ReplyTarget, draft: ReplyDraft) = Unit
        override suspend fun reply(target: ReplyTarget, request: ReplyRequest) = Unit
        override suspend fun downloadFile(file: LarkPart.File): String = error("unused")
    }

    private fun handoffRecord(version: Long = 2L): InboxRecord {
        val event = InboxEventFields(
            status = "action", now = "confirm_handoff", handling = InboxHandling(state = "done"),
            suggestion = InboxSuggestion(version = version, kind = "handoff", text = "Hand off to build agent"),
            recap = "Needs handoff",
        )
        return InboxRecord(
            InboxItem("handoff-1", kind = "group", title = "Handoff event", sender = "Alex", preview = "Please check",
                summary = "Summary", status = "action"),
            source = "chat", sourceLabel = "Team chat", event = event,
        )
    }

    @Test fun retryableSuggestionRefusalClearsBusyAndAllowsInPlaceRetry() {
        val repo = SuggestionRepo(handoffRecord())
        val failures = mutableListOf<Throwable>()
        val feedback = object : AppFeedback {
            override fun failure(error: Throwable, operation: Boolean): Boolean { failures += error; return true }
            override fun notice(message: String): Boolean = true
        }
        var attempt = 0
        repo.onSuggestion = {
            attempt++
            if (attempt == 1) {
                // Simulate 409 busy backfilling the item while keeping the same suggestion version.
                val updated = handoffRecord(version = 2L).let {
                    it.copy(event = it.event.copy(recap = "Updated while busy"))
                }
                repo.snapshot.value = InboxSnapshot(records = listOf(updated))
                throw HubFailure(HubError.Server, "Target conversation is busy.", status = 409, code = "busy", retryable = true, delivered = "none")
            }
            val completed = handoffRecord(version = 2L).let {
                it.copy(item = it.item.copy(status = "working"), event = it.event.copy(status = "working", suggestion = null))
            }
            repo.snapshot.value = InboxSnapshot(records = listOf(completed))
            SuggestionOutcome.Done
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalAppFeedback provides feedback) {
                    Box { InboxEventScreen(repo, InboxEventRoute("handoff-1"), navigator) }
                }
            }
        }
        rule.onNodeWithText("Confirm").performClick()
        rule.waitForIdle()
        assertEquals(1, failures.size)
        assertTrue((failures.single() as HubFailure).code == "busy")
        // Card stays mounted and re-enabled for immediate in-place retry with the same clientId.
        rule.onNodeWithText("Hand off to build agent", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Confirm").assertIsEnabled()
        rule.onNodeWithText("Confirm").performClick()
        rule.waitForIdle()
        assertEquals(2, repo.requests.size)
        assertEquals(repo.requests[0].clientId, repo.requests[1].clientId)
        rule.onNodeWithText("Hand off to build agent", useUnmergedTree = true).assertDoesNotExist()
    }

    @Test fun terminalSuggestionErrorRemovingCardOrFilingItemStillSurfacesErrorFeedback() {
        val repo = SuggestionRepo(handoffRecord())
        val failures = mutableListOf<Throwable>()
        val feedback = object : AppFeedback {
            override fun failure(error: Throwable, operation: Boolean): Boolean { failures += error; return true }
            override fun notice(message: String): Boolean = true
        }
        repo.onSuggestion = {
            // Simulate 502 assistant_in_doubt backfilling a cleared card and filing the item before throwing.
            val cleared = handoffRecord(version = 2L).let {
                it.copy(
                    item = it.item.copy(doneAt = "2026-12-06T04:10:00Z", status = null),
                    event = it.event.copy(status = null, suggestion = null, doneBy = "manager"),
                )
            }
            repo.snapshot.value = InboxSnapshot(records = listOf(cleared))
            throw HubFailure(HubError.Server, "rpc: in doubt", status = 502, code = "assistant_in_doubt", retryable = false, delivered = "unknown")
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalAppFeedback provides feedback) {
                    Box { InboxEventScreen(repo, InboxEventRoute("handoff-1"), navigator) }
                }
            }
        }
        // Open Edit sheet first so we also prove the editor dismisses cleanly when the card clears.
        rule.onNodeWithText("Edit").performClick()
        rule.waitForIdle()
        rule.onNode(hasText("Confirm") and hasClickAction() and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        assertEquals(1, failures.size)
        assertEquals("assistant_in_doubt", (failures.single() as HubFailure).code)
        rule.onNodeWithText("Hand off to build agent", useUnmergedTree = true).assertDoesNotExist()
        rule.onNode(isDialog()).assertDoesNotExist()
        // Error remains clearly visible on the filed page even though SuggestionCard unmounted.
        rule.onNodeWithText("The result is unconfirmed. Check in the session.", useUnmergedTree = true).assertExists()
    }

    @Test fun switchingItemsWithSameSuggestionVersionOnTabletIsolatesRequestsEditorAndToasts() {
        val itemA = handoffRecord(version = 2L).let {
            it.copy(
                item = it.item.copy(id = "item-a", title = "Item A"),
                event = it.event.copy(suggestion = InboxSuggestion(version = 2L, kind = "handoff", text = "Action for A")),
            )
        }
        val itemB = handoffRecord(version = 2L).let {
            it.copy(
                item = it.item.copy(id = "item-b", title = "Item B"),
                event = it.event.copy(suggestion = InboxSuggestion(version = 2L, kind = "handoff", text = "Action for B")),
            )
        }
        val repo = SuggestionRepo(itemA).apply {
            snapshot.value = InboxSnapshot(records = listOf(itemA, itemB))
        }
        val failures = mutableListOf<Throwable>()
        val feedback = object : AppFeedback {
            override fun failure(error: Throwable, operation: Boolean): Boolean { failures += error; return true }
            override fun notice(message: String): Boolean = true
        }
        val itemAGate = CompletableDeferred<Unit>()
        var itemACalls = 0
        repo.onSuggestion = { req ->
            if (req.itemId == "item-a") {
                itemACalls++
                if (itemACalls == 1) {
                    throw HubFailure(HubError.Server, "Item A busy", status = 409, code = "busy", retryable = true, delivered = "none")
                }
                itemAGate.await()
                val clearedA = itemA.copy(event = itemA.event.copy(suggestion = null))
                repo.snapshot.value = InboxSnapshot(records = listOf(clearedA, itemB))
                throw HubFailure(HubError.Server, "rpc: in doubt", status = 502, code = "assistant_in_doubt", retryable = false, delivered = "unknown")
            }
            SuggestionOutcome.Done
        }
        var shownId by mutableStateOf("item-a")
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalAppFeedback provides feedback) {
                    Box { InboxEventScreen(repo, InboxEventRoute(shownId), navigator) }
                }
            }
        }
        // 1. Trigger 409 busy on itemA so itemA caches `last`, then switch in place to itemB (same version = 2L).
        rule.onNodeWithText("Confirm").performClick()
        rule.waitForIdle()
        assertEquals(1, failures.size)
        val firstClientId = repo.requests.single().clientId

        rule.runOnIdle { shownId = "item-b" }
        rule.waitForIdle()
        rule.onNodeWithText("Action for B", useUnmergedTree = true).assertExists()

        // Confirm on itemB MUST target item-b with a fresh clientId, never reusing itemA's cached `last`.
        rule.onNodeWithText("Confirm").performClick()
        rule.waitForIdle()
        assertEquals(2, repo.requests.size)
        assertEquals("item-b", repo.requests[1].itemId)
        assertNotEquals(firstClientId, repo.requests[1].clientId)

        // Switch back to itemA, start an in-flight confirm, switch to itemB before it fails -> no toast or error leaks to itemB!
        rule.runOnIdle { shownId = "item-a" }
        rule.waitForIdle()
        rule.onNodeWithText("Confirm").performClick()
        rule.waitForIdle()
        rule.runOnIdle { shownId = "item-b" }
        rule.waitForIdle()

        val failuresBeforeSwitchFinish = failures.size
        itemAGate.complete(Unit)
        rule.waitForIdle()
        assertEquals(failuresBeforeSwitchFinish, failures.size)
        rule.onNodeWithText("The result is unconfirmed. Check in the session.", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithText("Confirm").assertIsEnabled()

        // Editor opened on itemB must carry itemB's text, not itemA's.
        rule.onNodeWithText("Edit").performClick()
        rule.waitForIdle()
        rule.onNode(hasSetTextAction() and hasText("Action for B")).assertExists()
    }

    @Test fun editingTextAfterBusyGeneratesFreshClientIdAndNewSuggestionClearsStaleError() {
        val repo = SuggestionRepo(handoffRecord())
        var attempt = 0
        repo.onSuggestion = {
            attempt++
            when (attempt) {
                1 -> throw HubFailure(HubError.Server, "Target conversation is busy.", status = 409, code = "busy", retryable = true, delivered = "none")
                2 -> {
                    val cleared = handoffRecord(version = 2L).let {
                        it.copy(event = it.event.copy(suggestion = null))
                    }
                    repo.snapshot.value = InboxSnapshot(records = listOf(cleared))
                    throw HubFailure(HubError.Server, "rpc: in doubt", status = 502, code = "assistant_in_doubt", retryable = false, delivered = "unknown")
                }
                else -> SuggestionOutcome.Done
            }
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box { InboxEventScreen(repo, InboxEventRoute("handoff-1"), navigator) }
            }
        }
        // First confirm fails with 409 busy (no LocalAppFeedback -> inline card notice shows exact server message).
        rule.onNodeWithText("Confirm").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Target conversation is busy.", useUnmergedTree = true).assertExists()

        // Open Edit sheet (clears stale card notice), change text, confirm -> MUST generate new clientId.
        rule.onNodeWithText("Edit").performClick()
        rule.waitForIdle()
        rule.onNode(hasSetTextAction() and hasText("Hand off to build agent")).performTextReplacement("Hand off with extra context")
        rule.onNode(hasText("Confirm") and hasClickAction() and hasAnyAncestor(isDialog())).performClick()
        rule.waitForIdle()
        assertEquals(2, repo.requests.size)
        assertEquals("Hand off with extra context", repo.requests[1].text)
        assertNotEquals(repo.requests[0].clientId, repo.requests[1].clientId)
        // 502 assistant_in_doubt cleared card -> inline page error remains visible.
        rule.onNodeWithText("The result is unconfirmed. Check in the session.", useUnmergedTree = true).assertExists()

        // External push arrives with a new suggestion version (v3) -> clears stale page-level error banner.
        val pushed = handoffRecord(version = 3L).let {
            it.copy(event = it.event.copy(suggestion = InboxSuggestion(version = 3L, kind = "handoff", text = "Updated handoff v3")))
        }
        repo.snapshot.value = InboxSnapshot(records = listOf(pushed))
        rule.waitForIdle()
        rule.onNodeWithText("Updated handoff v3", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("The result is unconfirmed. Check in the session.", useUnmergedTree = true).assertDoesNotExist()
    }

    @Test fun sayActionRetryFailureFilingItemStillSurfacesErrorOnEventScreen() {
        val failedItem = handoffRecord().let {
            it.copy(event = it.event.copy(now = "failed", handling = InboxHandling(state = "failed", error = "timeout"), suggestion = null))
        }
        val repo = SuggestionRepo(failedItem)
        val failures = mutableListOf<Throwable>()
        val feedback = object : AppFeedback {
            override fun failure(error: Throwable, operation: Boolean): Boolean { failures += error; return true }
            override fun notice(message: String): Boolean = true
        }
        repo.onSuggestion = {
            val done = failedItem.copy(
                item = failedItem.item.copy(doneAt = "2026-12-06T04:15:00Z", status = null),
                event = failedItem.event.copy(status = null, doneBy = "manager"),
            )
            repo.snapshot.value = InboxSnapshot(records = listOf(done))
            throw HubFailure(HubError.Server, "rpc: in doubt", status = 502, code = "assistant_in_doubt", retryable = false, delivered = "unknown")
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalAppFeedback provides feedback) {
                    Box { InboxEventScreen(repo, InboxEventRoute("handoff-1"), navigator) }
                }
            }
        }
        rule.onNodeWithText("Try again").performClick()
        rule.waitForIdle()
        assertEquals(1, failures.size)
        assertEquals("assistant_in_doubt", (failures.single() as HubFailure).code)
        rule.onNodeWithText("Try again").assertDoesNotExist()
        rule.onNodeWithText("The result is unconfirmed. Check in the session.", useUnmergedTree = true).assertExists()
    }

    @Test fun priorHandOffSentDoesNotSwallowClearedSuggestionErrorUntilNextHandOff() {
        val repo = SuggestionRepo(handoffRecord())
        repo.onSuggestion = {
            val cleared = handoffRecord(version = 2L).let {
                it.copy(event = it.event.copy(suggestion = null))
            }
            repo.snapshot.value = InboxSnapshot(records = listOf(cleared))
            throw HubFailure(HubError.Server, "rpc: in doubt", status = 502, code = "assistant_in_doubt", retryable = false, delivered = "unknown")
        }
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box { InboxEventScreen(repo, InboxEventRoute("handoff-1"), navigator) }
            }
        }

        // Complete an earlier bottom-bar hand-off so the bar persistently stays in HandOffBarPhase.Sent.
        rule.onNodeWithTag("inbox-handoff-chip-summary").performClick()
        rule.onNodeWithText("View").performClick()
        rule.waitForIdle()
        assertEquals(1, repo.handOffRequests.size)
        rule.onNodeWithText("Handed to", substring = true, useUnmergedTree = true).assertExists()

        // Confirming the suggestion card fails with 502 and clears the card: residual Sent phase must NOT swallow event-error.
        rule.onNodeWithText("Confirm").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Hand off to build agent", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithText("The result is unconfirmed. Check in the session.", useUnmergedTree = true).assertExists()

        // Starting a fresh hand-off transitions phase away from errorHandOffPhase and clears the stale banner.
        rule.onNodeWithTag("inbox-handoff-field").performTextReplacement("Follow up")
        rule.onNodeWithTag("inbox-handoff-send").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("The result is unconfirmed. Check in the session.", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithText("Undo").performClick()
        rule.waitForIdle()
    }
}
