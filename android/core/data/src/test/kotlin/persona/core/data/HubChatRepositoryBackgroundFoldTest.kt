package persona.core.data

import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Fold
import persona.core.contracts.FoldCategoryCount
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.ItemsQuery

/** #35466: the session background-fold policy reaches latest reads and the dedicated range expansion sends fold_work. */
class HubChatRepositoryBackgroundFoldTest {
    private val key = SessionKey("computer-a", "session-bg-fold")

    private suspend fun awaitUntil(predicate: () -> Boolean) = withTimeout(5_000) {
        while (!predicate()) delay(5)
    }

    @Test
    fun policyFlagsLatestReadAndBackgroundPageUsesFoldWork() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Default)
        val queries = CopyOnWriteArrayList<ItemsQuery>()
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                if (query.fromSeq != null) {
                    ItemsResponse(items = listOf(Item("r1", 11, role = "assistant", kind = "text", text = "inner")),
                        more = false, toSeq = query.throughSeq)
                } else {
                    ItemsResponse(items = listOf(Item("u1", 1, role = "user", kind = "text", text = "hi")),
                        hasMore = false, toSeq = 1)
                }
            }
        }
        val connection = FakeConnection()
        val cache = FakeItemsCache(CachedChat())
        val repo = HubChatRepository(
            transport = transport,
            connection = connection,
            cache = cache,
            sessions = FakeSessions(),
            scope = scope,
        )
        // Policy set before the cold open: the first latest read must already carry fold_background.
        repo.setBackgroundFoldRequest(key, true)

        val observer: Job = scope.launch { repo.observe(key).collect { } }
        try {
            awaitUntil { queries.any { it.fromSeq == null && it.afterSeq == null && it.beforeSeq == null } }
            assertTrue(
                "latest query should carry foldBackground, got $queries",
                queries.any { it.foldBackground && it.fromSeq == null && it.afterSeq == null },
            )

            val page = repo.loadBackgroundFoldPage(key, fromSeq = 2, throughSeq = 9)
            assertTrue(page.items.isNotEmpty())
            assertTrue(
                "background range query should carry foldWork, got $queries",
                queries.any { it.fromSeq == 2 && it.throughSeq == 9 && it.foldWork && !it.foldBackground },
            )
        } finally {
            observer.cancelAndJoin()
            job.cancel()
        }
    }

    @Test
    fun withoutPolicyLatestReadOmitsFoldBackground() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Default)
        val queries = CopyOnWriteArrayList<ItemsQuery>()
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                ItemsResponse(items = listOf(Item("u1", 1, role = "user", kind = "text", text = "hi")),
                    hasMore = false, toSeq = 1)
            }
        }
        val connection = FakeConnection()
        val repo = HubChatRepository(
            transport = transport,
            connection = connection,
            cache = FakeItemsCache(CachedChat()),
            sessions = FakeSessions(),
            scope = scope,
        )
        val observer: Job = scope.launch { repo.observe(key).collect { } }
        try {
            awaitUntil { queries.any { it.fromSeq == null && it.afterSeq == null && it.beforeSeq == null } }
            assertTrue(queries.none { it.foldBackground })
        } finally {
            observer.cancelAndJoin()
            job.cancel()
        }
    }

    // #35946 follow-up P2: turning the hint off must refetch with fold_background=0 and rebuild the snapshot,
    // otherwise the still-projected server fold placeholder rows stay stuck after the switch (web reloadForFoldMode
    // reloads in both directions).
    @Test
    fun turningPolicyOffRefetchesAndReplacesFoldPlaceholderSnapshot() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Default)
        val queries = CopyOnWriteArrayList<ItemsQuery>()
        // Both policy answers describe the same tail (seq 10); only the on answer replaces the folded range with a
        // placeholder, while the off answer carries the unfolded rounds. Keeping toSeq aligned avoids gap fills.
        val tailSeq = 10
        val foldItem = Item(
            "bgfold1#0", tailSeq, role = "assistant", kind = "fold",
            fold = Fold(
                throughSeq = tailSeq, scope = "background", rounds = 2,
                categories = listOf(FoldCategoryCount("patrol", 2)),
            ),
        )
        val unfolded = listOf(
            Item("u1", 1, role = "user", kind = "text", text = "hi"),
            Item("a2", 2, role = "assistant", kind = "text", text = "done"),
            Item("bg-3", 3, role = "user", kind = "text", text = "background run one"),
            Item("bg-4", 4, role = "assistant", kind = "text", text = "quiet one"),
            Item("bg-5", 5, role = "user", kind = "text", text = "background run two"),
            Item("bg-6", 6, role = "assistant", kind = "text", text = "quiet two"),
            Item("bg-7", 7, role = "user", kind = "text", text = "background run three"),
            Item("bg-8", 8, role = "assistant", kind = "text", text = "quiet three"),
            Item("bg-9", 9, role = "tool_result", kind = "tool_result", text = "ok"),
            Item("bg-10", 10, role = "assistant", kind = "text", text = "all background work done"),
        )
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                when {
                    query.fromSeq != null -> ItemsResponse(
                        items = listOf(Item("inner", 11, role = "assistant", kind = "text", text = "inner")),
                        more = false, toSeq = query.throughSeq,
                    )
                    query.foldBackground -> ItemsResponse(
                        items = listOf(foldItem), hasMore = false, toSeq = tailSeq,
                    )
                    else -> ItemsResponse(items = unfolded, hasMore = false, toSeq = tailSeq)
                }
            }
        }
        val repo = HubChatRepository(
            transport = transport,
            connection = FakeConnection(),
            cache = FakeItemsCache(CachedChat()),
            sessions = FakeSessions(),
            scope = scope,
        )
        repo.setBackgroundFoldRequest(key, true)
        val snapshots = CopyOnWriteArrayList<ChatSnapshot>()
        val observer: Job = scope.launch { repo.observe(key).collect { snapshots += it } }
        try {
            // Cold open with the hint on lands the server placeholder.
            awaitUntil { queries.any { it.fromSeq == null && it.foldBackground } }
            awaitUntil { snapshots.any { it.items.any { item -> item.id == foldItem.id } } }

            // on -> off must refetch with fold_background=0 and replace the placeholder window.
            repo.setBackgroundFoldRequest(key, false)
            awaitUntil { queries.any { it.fromSeq == null && !it.foldBackground } }
            awaitUntil {
                snapshots.lastOrNull()?.let { snap ->
                    snap.items.any { it.id == "bg-6" } && snap.items.none { it.id == foldItem.id }
                } == true
            }
            val offLatest = queries.filter { it.fromSeq == null && !it.foldBackground }
            assertEquals(1, offLatest.size)
            assertFalse(offLatest.single().foldBackground)

            // Re-asserting the same value is a no-op and must not trigger another reload.
            repo.setBackgroundFoldRequest(key, false)
            delay(150)
            assertEquals(1, queries.count { it.fromSeq == null && !it.foldBackground })
        } finally {
            observer.cancelAndJoin()
            job.cancel()
        }
    }
}
