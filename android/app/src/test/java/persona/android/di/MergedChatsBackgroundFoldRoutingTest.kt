package persona.android.di

import java.lang.reflect.InvocationHandler
import java.lang.reflect.Method
import java.lang.reflect.Proxy
import java.util.concurrent.ConcurrentHashMap
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.SessionsRepository
import persona.core.data.CachedChat
import persona.core.data.ChatDataRepositories
import persona.core.data.ChatItemsCache
import persona.core.data.HubChatRepository
import persona.core.data.KotlinContinuityAdapter
import persona.core.data.ScopedHubData
import persona.core.hub.OkHttpHubConnection
import persona.feature.chat.ChatAppBindings
import persona.feature.chat.ChatLocalStorage

/**
 * #35946 follow-up P1: the production merged chat repository must forward the new background-fold policy and page
 * calls to the owning hub stack with the raw (suffix-stripped) session key. Before the fix [mergedChats] kept the
 * interface defaults, so production never sent fold_background=1 and expanding a server fold threw
 * UnsupportedOperationException from the default [persona.core.contracts.api.ChatRepository.loadBackgroundFoldPage].
 */
class MergedChatsBackgroundFoldRoutingTest {
    private val namespace = "g0a1b2c3d"
    private val mergedKey = SessionKey("work-machine~$namespace", "shared-session")
    private val rawKey = SessionKey("work-machine", "shared-session")

    @Test
    fun backgroundFoldPolicyAndPageForwardToOwningStackWithRawKey() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        try {
            val transportCalls = mutableListOf<Pair<SessionKey, ItemsQuery>>()
            var itemsAnswer: (ItemsQuery) -> ItemsResponse = { ItemsResponse() }
            val transport = proxy<ChatTransport> { proxyInstance, method, args ->
                when (method.name) {
                    "items" -> {
                        val callArgs = args!!
                        val query = callArgs[1] as ItemsQuery
                        transportCalls += (callArgs[0] as SessionKey) to query
                        itemsAnswer(query)
                    }
                    "toString" -> "recordingChatTransport"
                    "hashCode" -> System.identityHashCode(proxyInstance)
                    "equals" -> proxyInstance === args?.firstOrNull()
                    else -> defaultFor(method.returnType)
                }
            }
            val connection = proxy<HubConnection> { proxyInstance, method, _ ->
                when (method.name) {
                    "getEvents" -> MutableSharedFlow<ServerEvent>()
                    "getState" -> MutableStateFlow(ConnectionState.Online)
                    "toString" -> "recordingConnection"
                    "hashCode" -> System.identityHashCode(proxyInstance)
                    "equals" -> true
                    else -> defaultFor(method.returnType)
                }
            }
            val repository = HubChatRepository(
                transport = transport,
                connection = connection,
                cache = object : ChatItemsCache {
                    override suspend fun load(session: SessionKey) = CachedChat()
                    override suspend fun save(session: SessionKey, snapshot: CachedChat) = Unit
                },
                sessions = object : SessionsRepository {
                    override val machines = MutableStateFlow(emptyList<Machine>())
                    override val sessions = MutableStateFlow(emptyList<Session>())
                    override suspend fun refresh() = Unit
                },
                scope = scope,
                continuityFactory = { chat, _ -> KotlinContinuityAdapter(chat) },
            )

            val data = allocateStub<ScopedHubData>()
            setField(data, "coroutineScope", scope)

            val group = allocateStub<GroupRuntime>()
            setField(group, "namespace", namespace)
            setField(group, "data", data)
            setField(group, "job", job)

            val repositories = allocateStub<ChatDataRepositories>()
            setField(repositories, "chats", repository)

            val stack = GroupStack(
                group,
                data,
                allocateStub<OkHttpHubConnection>(),
                repositories,
                allocateStub<ChatAppBindings>(),
                allocateStub<ChatAppBindings>(),
            )

            val runtime = allocateStub<ConnectionRuntime>()
            setField(runtime, "groups", MutableStateFlow(listOf(group)))

            val stacks = allocateStub<GroupStacks>()
            setField(stacks, "runtime", runtime)
            setField(stacks, "stacks", MutableStateFlow(listOf(stack)))

            val storage = proxy<ChatLocalStorage> { _, method, _ -> defaultFor(method.returnType) }
            val merged = mergedChats(stacks, storage)

            // Policy reaches the owning stack's repository under the decoded raw key (no suffix).
            merged.setBackgroundFoldRequest(mergedKey, true)
            val policy = fieldValue<ConcurrentHashMap<SessionKey, persona.core.contracts.api.BackgroundFoldRequest>>(
                repository,
                "backgroundFoldPolicy",
            )
            assertEquals(persona.core.contracts.api.BackgroundFoldRequest.Legacy(true), policy[rawKey])
            assertNull("The merged suffixed key must not be stored downstream", policy[mergedKey])

            val foldSet = setOf(
                persona.core.contracts.generated.TimelineEntryClass.PatrolFollowup,
                persona.core.contracts.generated.TimelineEntryClass.Supervision,
            )
            merged.setBackgroundFoldPolicy(
                mergedKey,
                persona.core.contracts.api.BackgroundFoldRequest.Timeline(foldSet),
            )
            assertEquals(
                persona.core.contracts.api.BackgroundFoldRequest.Timeline(foldSet),
                policy[rawKey],
            )

            // The dedicated fold page forwards with fold_work and the raw key, and returns instead of throwing UOE.
            val response = merged.loadBackgroundFoldPage(mergedKey, fromSeq = 2, throughSeq = 9)
            assertEquals(1, transportCalls.size)
            val (downstreamKey, query) = transportCalls.single()
            assertEquals(rawKey, downstreamKey)
            assertEquals(2, query.fromSeq)
            assertEquals(9, query.throughSeq)
            assertTrue("Background fold page must request fold_work=1, got $query", query.foldWork)
            assertEquals(ItemsResponse().items, response.items)

            // Direction-clear boundary and pre-clear history opt-in must also route to the owning stack with the raw key.
            itemsAnswer = { query ->
                if (query.includeBeforeClear) {
                    ItemsResponse(history = "hist-2", clearFloorSeq = 41, fromSeq = 0, toSeq = 41, hasMore = false)
                } else {
                    ItemsResponse(history = "hist-2", clearFloorSeq = 41, fromSeq = 41, toSeq = 41, hasMore = false)
                }
            }
            val collector = scope.launch(Dispatchers.Unconfined) {
                merged.observe(mergedKey).collect {}
            }
            try {
                merged.applyDirectionClear(mergedKey, history = "hist-2", clearFloorSeq = 41)
                merged.loadBeforeClearHistory(mergedKey)
                val beforeClearCalls = transportCalls.filter { (_, q) -> q.includeBeforeClear }
                assertEquals("Before-clear paging must reach transport once", 1, beforeClearCalls.size)
                assertEquals(rawKey, beforeClearCalls.single().first)
                assertEquals(42, beforeClearCalls.single().second.beforeSeq)
                assertTrue(beforeClearCalls.single().second.includeBeforeClear)
            } finally {
                collector.cancel()
            }
        } finally {
            job.cancel()
            scope.cancel()
        }
    }

    private inline fun <reified T : Any> proxy(
        crossinline handle: (Any, Method, Array<Any?>?) -> Any?,
    ): T {
        val invocation = InvocationHandler { proxyInstance, method, args ->
            handle(proxyInstance, method, args)
        }
        return Proxy.newProxyInstance(T::class.java.classLoader, arrayOf(T::class.java), invocation) as T
    }

    private fun defaultFor(type: Class<*>): Any? = when (type) {
        Void.TYPE -> Unit
        Boolean::class.javaPrimitiveType -> false
        Byte::class.javaPrimitiveType -> 0.toByte()
        Char::class.javaPrimitiveType -> 0.toChar()
        Short::class.javaPrimitiveType -> 0.toShort()
        Int::class.javaPrimitiveType -> 0
        Long::class.javaPrimitiveType -> 0L
        Float::class.javaPrimitiveType -> 0f
        Double::class.javaPrimitiveType -> 0.0
        else -> null
    }

    private fun setField(target: Any, name: String, value: Any?) {
        var cls: Class<*>? = target.javaClass
        while (cls != null) {
            try {
                val field = cls.getDeclaredField(name)
                field.isAccessible = true
                field.set(target, value)
                return
            } catch (_: NoSuchFieldException) {
                cls = cls.superclass
            }
        }
        throw NoSuchFieldException(name)
    }

    @Suppress("UNCHECKED_CAST")
    private fun <T> fieldValue(target: Any, name: String): T {
        var cls: Class<*>? = target.javaClass
        while (cls != null) {
            try {
                val field = cls.getDeclaredField(name)
                field.isAccessible = true
                return field.get(target) as T
            } catch (_: NoSuchFieldException) {
                cls = cls.superclass
            }
        }
        throw NoSuchFieldException(name)
    }

    private inline fun <reified T> allocateStub(): T {
        val unsafeClass = Class.forName("sun.misc.Unsafe")
        val field = unsafeClass.getDeclaredField("theUnsafe").apply { isAccessible = true }
        val unsafe = field.get(null)
        return unsafeClass.getMethod("allocateInstance", Class::class.java)
            .invoke(unsafe, T::class.java) as T
    }
}
