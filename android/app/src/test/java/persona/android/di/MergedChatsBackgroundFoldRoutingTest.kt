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
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.ItemsResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.SessionsRepository
import persona.core.data.ChatDataRepositories
import persona.core.data.ChatItemsCache
import persona.core.data.HubChatRepository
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
            val transport = proxy<ChatTransport> { proxyInstance, method, args ->
                when (method.name) {
                    "items" -> {
                        val callArgs = args!!
                        transportCalls += (callArgs[0] as SessionKey) to (callArgs[1] as ItemsQuery)
                        ItemsResponse()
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
                cache = proxy<ChatItemsCache> { _, method, _ -> defaultFor(method.returnType) },
                sessions = proxy<SessionsRepository> { _, method, _ -> defaultFor(method.returnType) },
                scope = scope,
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
            val policy = fieldValue<ConcurrentHashMap<SessionKey, Boolean>>(repository, "backgroundFoldEnabled")
            assertEquals(true, policy[rawKey])
            assertNull("The merged suffixed key must not be stored downstream", policy[mergedKey])

            // The dedicated fold page forwards with fold_work and the raw key, and returns instead of throwing UOE.
            val response = merged.loadBackgroundFoldPage(mergedKey, fromSeq = 2, throughSeq = 9)
            assertEquals(1, transportCalls.size)
            val (downstreamKey, query) = transportCalls.single()
            assertEquals(rawKey, downstreamKey)
            assertEquals(2, query.fromSeq)
            assertEquals(9, query.throughSeq)
            assertTrue("Background fold page must request fold_work=1, got $query", query.foldWork)
            assertEquals(ItemsResponse().items, response.items)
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
