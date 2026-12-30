package persona.core.data

import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.ItemsQuery
import persona.core.rustcore.RustCore

/**
 * Verifies direction-clear boundary handling and explicit `include_before_clear=1` upward paging (#48782):
 * - Default `/items` reads and pre-opt-in `loadOlder` never send `include_before_clear=1`.
 * - Explicit `loadBeforeClearHistory` starts at `before_seq = clear_floor_seq + 1` with `include_before_clear=1`.
 * - Subsequent `loadOlder` calls preserve `include_before_clear=1` until pre-clear history is exhausted.
 * - Pre-clear items stay memory-only and are never persisted into the default disk cache.
 * - `applyDirectionClear` resets pre-clear paging state and ignores stale events from the retired history.
 */
class DirectionClearBeforeClearPagingTest {
    private val key = SessionKey("computer-a", "dir-clear-1")

    private enum class Adapter { Kotlin, Rust }

    private class Frames : ContinuityFrameScheduler {
        private val frames = ConcurrentLinkedQueue<() -> Unit>()
        override fun afterFirstFrame(start: () -> Unit) = start()
        override fun schedule(frame: () -> Unit) { frames.add(frame) }
        override suspend fun submitted(core: RustCore) { check(core.flush(5_000)) }
        fun run() {
            val count = frames.size
            repeat(count) { frames.poll()?.invoke() }
        }
    }

    private inner class Fixture(
        val repository: HubChatRepository,
        val connection: FakeConnection,
        val cache: FakeItemsCache,
        val scope: CoroutineScope,
        val frames: Frames?,
        val queries: ConcurrentLinkedQueue<ItemsQuery>,
        val snapshot: AtomicReference<ChatSnapshot>,
    ) {
        suspend fun pump(done: () -> Boolean) = withTimeout(5_000) {
            while (!done()) {
                frames?.run()
                delay(1)
            }
        }

        suspend fun loadBeforeClear() {
            val job = scope.async { repository.loadBeforeClearHistory(key) }
            pump { job.isCompleted }
            job.await()
        }

        suspend fun loadOlder() {
            val job = scope.async { repository.loadOlder(key) }
            pump { job.isCompleted }
            job.await()
        }

        suspend fun applyClear(history: String, floor: Int) {
            val job = scope.async { repository.applyDirectionClear(key, history, floor) }
            pump { job.isCompleted }
            job.await()
        }
    }

    private suspend fun fixture(
        adapter: Adapter,
        transport: FakeChatTransport,
        queries: ConcurrentLinkedQueue<ItemsQuery>,
        test: suspend Fixture.() -> Unit,
    ) {
        val frames = if (adapter == Adapter.Rust) Frames() else null
        val driver = frames?.let(::RustContinuityDriver)
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val connection = FakeConnection()
        val cache = FakeItemsCache(CachedChat())
        val repository = HubChatRepository(
            transport,
            connection,
            cache,
            FakeSessions(),
            scope,
            continuityFactory = { chat, applied ->
                if (driver == null) KotlinContinuityAdapter(chat) else RustContinuityAdapter(chat, driver, applied)
            },
        )
        val snapshot = AtomicReference(ChatSnapshot())
        val observer = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            Fixture(repository, connection, cache, scope, frames, queries, snapshot).test()
        } finally {
            observer.cancelAndJoin()
            job.cancelAndJoin()
            driver?.close()
        }
    }

    private fun item(seq: Int) = Item("$seq#0", seq, role = "assistant", kind = "text", text = "Message $seq")

    private suspend fun verifyBeforeClearPagingLifecycle(adapter: Adapter) {
        val queries = ConcurrentLinkedQueue<ItemsQuery>()
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                when {
                    !query.includeBeforeClear && query.beforeSeq == null -> ItemsResponse(
                        items = emptyList(),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 41,
                        toSeq = 41,
                        clearFloorSeq = 41,
                    )
                    query.includeBeforeClear && query.beforeSeq == 42 -> ItemsResponse(
                        items = listOf(item(20)),
                        hasMore = true,
                        history = "hist-2",
                        fromSeq = 19,
                        toSeq = 41,
                        clearFloorSeq = 41,
                    )
                    query.includeBeforeClear && query.beforeSeq == 20 -> ItemsResponse(
                        items = listOf(item(1)),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 0,
                        toSeq = 19,
                        clearFloorSeq = 41,
                    )
                    else -> error("Unexpected query: $query")
                }
            }
        }
        fixture(adapter, transport, queries) {
            pump { snapshot.get().verified && snapshot.get().clearFloorSeq == 41 }
            assertTrue("cleared conversation starts empty", snapshot.get().items.isEmpty())
            assertFalse("default boundary does not auto-page before clear", snapshot.get().hasOlder)
            assertFalse("before-clear mode is inactive by default", snapshot.get().showingBeforeClear)
            assertTrue("default reads never set include_before_clear", queries.none { it.includeBeforeClear })

            // Calling loadOlder before opting in must not cross the clear floor.
            loadOlder()
            assertTrue("pre-opt-in loadOlder must not request include_before_clear", queries.none { it.includeBeforeClear })

            // Explicit opt-in sends include_before_clear=1&before_seq=42.
            loadBeforeClear()
            pump { snapshot.get().showingBeforeClear && snapshot.get().items.map { it.seq } == listOf(20) }
            assertEquals(20, snapshot.get().beforeClearNextSeq)
            assertTrue("more pre-clear pages remain", snapshot.get().hasOlder)
            val firstBeforeClear = queries.last()
            assertTrue(firstBeforeClear.includeBeforeClear)
            assertEquals(42, firstBeforeClear.beforeSeq)
            assertTrue("pre-clear items must never be written to default disk cache", cache.saved.items.isEmpty())

            // Continuation via loadOlder preserves include_before_clear=1 with before_seq=20.
            loadOlder()
            pump { snapshot.get().items.map { it.seq } == listOf(1, 20) && !snapshot.get().hasOlder }
            assertNull(snapshot.get().beforeClearNextSeq)
            assertTrue(snapshot.get().showingBeforeClear)
            val secondBeforeClear = queries.last()
            assertTrue(secondBeforeClear.includeBeforeClear)
            assertEquals(20, secondBeforeClear.beforeSeq)
            assertTrue("default disk cache remains free of pre-clear items", cache.saved.items.isEmpty())
        }
    }

    private suspend fun verifyApplyDirectionClearResetsBeforeClearAndIgnoresRetiredHistory(adapter: Adapter) {
        val queries = ConcurrentLinkedQueue<ItemsQuery>()
        var currentHistory = "hist-2"
        var currentFloor = 41
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                when {
                    query.includeBeforeClear && query.beforeSeq == 42 -> ItemsResponse(
                        items = listOf(item(20)),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 0,
                        toSeq = 41,
                        clearFloorSeq = 41,
                    )
                    query.beforeSeq == null -> ItemsResponse(
                        items = emptyList(),
                        hasMore = false,
                        history = currentHistory,
                        fromSeq = currentFloor,
                        toSeq = currentFloor,
                        clearFloorSeq = currentFloor,
                    )
                    else -> error("Unexpected query: $query")
                }
            }
        }
        fixture(adapter, transport, queries) {
            pump { snapshot.get().verified && snapshot.get().clearFloorSeq == 41 }
            loadBeforeClear()
            pump { snapshot.get().showingBeforeClear && snapshot.get().items.map { it.seq } == listOf(20) }

            // A second direction clear commits hist-3 at floor 55.
            currentHistory = "hist-3"
            currentFloor = 55
            applyClear("hist-3", 55)
            pump {
                snapshot.get().history == "hist-3" &&
                    snapshot.get().clearFloorSeq == 55 &&
                    !snapshot.get().showingBeforeClear &&
                    snapshot.get().items.isEmpty()
            }

            // Late frame from retired hist-2 must be ignored.
            connection.events.emit(
                ItemsEvent(
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    items = listOf(item(30)),
                    history = "hist-2",
                    fromSeq = 29,
                    toSeq = 30,
                    backlog = false,
                    hasMore = false,
                    clearFloorSeq = 41,
                ),
            )
            // Follow with a fresh post-clear item on hist-3 to prove the socket pipeline is still live.
            connection.events.emit(
                ItemsEvent(
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    items = listOf(item(56)),
                    history = "hist-3",
                    fromSeq = 55,
                    toSeq = 56,
                    backlog = false,
                    hasMore = false,
                    clearFloorSeq = 55,
                ),
            )
            pump { snapshot.get().items.map { it.seq } == listOf(56) }
            assertEquals("hist-3", snapshot.get().history)
            assertEquals(55, snapshot.get().clearFloorSeq)
            assertFalse(snapshot.get().showingBeforeClear)
            assertEquals(listOf(56), snapshot.get().items.map { it.seq })
        }
    }

    @Test fun kotlinBeforeClearPagingLifecycle() = runBlocking {
        verifyBeforeClearPagingLifecycle(Adapter.Kotlin)
    }

    @Test fun rustBeforeClearPagingLifecycle() = runBlocking {
        verifyBeforeClearPagingLifecycle(Adapter.Rust)
    }

    @Test fun kotlinApplyDirectionClearResetsBeforeClearAndIgnoresRetiredHistory() = runBlocking {
        verifyApplyDirectionClearResetsBeforeClearAndIgnoresRetiredHistory(Adapter.Kotlin)
    }

    @Test fun rustApplyDirectionClearResetsBeforeClearAndIgnoresRetiredHistory() = runBlocking {
        verifyApplyDirectionClearResetsBeforeClearAndIgnoresRetiredHistory(Adapter.Rust)
    }
}
