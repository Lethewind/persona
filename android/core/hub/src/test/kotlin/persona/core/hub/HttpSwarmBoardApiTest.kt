package persona.core.hub

import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import okhttp3.Request
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.GroupKeys
import persona.core.contracts.SessionKey
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.SwarmBoardReadResult
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

class HttpSwarmBoardApiTest {
    private fun apiFor(server: MockWebServer): HttpSwarmBoardApi {
        val hubHttp = HubHttpClient(
            fingerprint = null,
            version = "test",
            localAddressPolicy = LocalAddressPolicy { true },
            hubId = "hub-test",
        )
        return HttpSwarmBoardApi(
            execute = { path, headers, readTimeoutSeconds ->
                val url = server.url(path).withRequestManager()
                val req = Request.Builder()
                    .url(url)
                    .get()
                    .apply { headers.forEach { (k, v) -> header(k, v) } }
                    .build()
                val client = if (readTimeoutSeconds != null) {
                    hubHttp.client.newBuilder()
                        .readTimeout(readTimeoutSeconds, java.util.concurrent.TimeUnit.SECONDS)
                        .build()
                } else {
                    hubHttp.client
                }
                client.newCall(req).execute()
            },
        )
    }

    @Test fun sessionSwarmEncodesPathStripsGroupPrefixAndSendsQueryParams() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            server.enqueue(
                MockResponse().setBody(
                    """{"present":true,"active":true,"machine_id":"dev/1","session_id":"agy2/abc","latest_seq":7,"members":[{"name":"w1","role":"worker","state":"working"}],"messages":[{"seq":7,"agent":"w1","text":"hi","time":"2026-12-17 02:00:00"}]}""",
                ),
            )

            val key = SessionKey(GroupKeys.machine("dev/1", "g12345678"), "agy2/abc")
            val result = api.sessionSwarm(key, sinceSeq = 5L, limit = 100, summary = false)

            assertTrue(result is SwarmBoardReadResult.Loaded)
            val board = (result as SwarmBoardReadResult.Loaded).board
            assertTrue(board.present)
            assertTrue(board.active)
            assertEquals(7L, board.latestSeq)
            assertEquals("2026-12-17 02:00:00", board.messages.single().time)

            val recorded = server.takeRequest()
            assertEquals("GET", recorded.method)
            assertEquals("/api/v1/sessions/dev%2F1/agy2%2Fabc/swarm", recorded.requestUrl?.encodedPath)
            assertEquals("5", recorded.requestUrl?.queryParameter("since_seq"))
            assertEquals("100", recorded.requestUrl?.queryParameter("limit"))
            assertNull(recorded.requestUrl?.queryParameter("summary"))
        }
    }

    @Test fun assistantSwarmUsesConversationRouteSummaryAndOptionalManagerHeader() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            server.enqueue(
                MockResponse().setBody(
                    """{"present":true,"active":false,"machine_id":"dev","session_id":"conv-1","latest_seq":0,"members":[{"name":"w1","role":"worker","state":"stopped"}],"messages":[]}""",
                ),
            )
            server.enqueue(
                MockResponse().setBody(
                    """{"present":false,"active":false,"latest_seq":0,"members":[],"messages":[]}""",
                ),
            )

            // Default manager (null) does NOT leak ambient RequestManager so hub routes via byConversation.
            val first = withContext(RequestManager("mgr-ambient")) {
                api.assistantSwarm(
                    conversationId = "conv/1",
                    machineId = GroupKeys.machine("dev", "g12345678"),
                    manager = null,
                    summary = true,
                )
            }
            assertTrue(first is SwarmBoardReadResult.Loaded)
            assertTrue((first as SwarmBoardReadResult.Loaded).board.present)
            val req1 = server.takeRequest()
            assertEquals("/api/v1/assistant/conversations/conv%2F1/swarm", req1.requestUrl?.encodedPath)
            assertEquals("dev", req1.requestUrl?.queryParameter("machine_id"))
            assertEquals("1", req1.requestUrl?.queryParameter("summary"))
            assertNull(req1.requestUrl?.queryParameter("since_seq"))
            assertNull(req1.requestUrl?.queryParameter(ManagerQuery))
            assertNull(req1.getHeader(ManagerHeader))

            // Explicit manager sends X-Persona-Manager without leaking ambient query.
            val second = withContext(RequestManager("mgr-ambient")) {
                api.assistantSwarm(
                    conversationId = "conv-2",
                    machineId = null,
                    manager = "mgr-work",
                    sinceSeq = 0L,
                    limit = 50,
                    summary = false,
                )
            }
            assertTrue(second is SwarmBoardReadResult.Loaded)
            assertFalse((second as SwarmBoardReadResult.Loaded).board.present)
            val req2 = server.takeRequest()
            assertEquals("/api/v1/assistant/conversations/conv-2/swarm", req2.requestUrl?.encodedPath)
            assertNull(req2.requestUrl?.queryParameter("machine_id"))
            assertEquals("50", req2.requestUrl?.queryParameter("limit"))
            assertEquals("mgr-work", req2.getHeader(ManagerHeader))
            assertNull(req2.requestUrl?.queryParameter(ManagerQuery))
        }
    }

    @Test fun mapsStatusCodesToUnsupportedForbiddenAndRetryableFailed() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            val key = SessionKey("dev", "agy2-1")
            for (code in listOf(404, 405, 410, 501)) {
                server.enqueue(MockResponse().setResponseCode(code).setBody("""{"error":"unsupported"}"""))
                assertEquals("HTTP $code should map to Unsupported", SwarmBoardReadResult.Unsupported, api.sessionSwarm(key))
            }

            server.enqueue(MockResponse().setResponseCode(403).setBody("""{"error":"forbidden"}"""))
            assertTrue(api.sessionSwarm(key) is SwarmBoardReadResult.Forbidden)

            server.enqueue(MockResponse().setResponseCode(503).setBody("""{"error":"machine offline"}"""))
            assertTrue(api.sessionSwarm(key) is SwarmBoardReadResult.Failed)
        }
    }
}
