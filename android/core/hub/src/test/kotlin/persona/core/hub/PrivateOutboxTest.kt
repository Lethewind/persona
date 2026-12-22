package persona.core.hub

import persona.core.contracts.*
import persona.core.contracts.api.*
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.*
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.ResponseBody.Companion.toResponseBody
import okhttp3.mockwebserver.MockResponse
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer
import org.junit.Assert.*
import org.junit.Test

class PrivateOutboxTest {
    @Test fun neverFallsBackToSend() = runBlocking {
        MockWebServer().use { server ->
            val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
            val actions = HttpChatActions { path, method, body ->
                http.newCall(Request.Builder().url(server.url(path)).method(method, body).build()).execute()
            }
            val session = Session("machine", "s")
            val snapshot = """{"session":"s","enabled":true,"revision":"1","rows":[{"id":"m","state":"held"}]}"""
            server.enqueue(MockResponse().setBody(snapshot))
            val view = actions.privateOutbox(session, OutboxCommand("hold", "0", "m", "hello"))
            assertEquals("held", view.pending.single().state)
            val request = server.takeRequest()
            assertEquals("/api/v1/sessions/machine/s/focus", request.path)
            assertEquals("POST", request.method)
            assertEquals("""{"action":"hold","revision":"0","id":"m","text":"hello"}""", request.body.readUtf8())
            server.enqueue(MockResponse().setResponseCode(502).setBody("{}"))
            assertTrue(runCatching { actions.privateOutbox(session, OutboxCommand("release-once", "1", "m")) }.isFailure)
            assertEquals("""{"action":"release-once","revision":"1","id":"m"}""", server.takeRequest().body.readUtf8())
            server.enqueue(MockResponse().setBody(snapshot.replace("\"s\"", "\"other\"")))
            assertTrue(runCatching { actions.privateOutbox(session, OutboxCommand("status")) }.isFailure)
            assertEquals("""{"action":"status"}""", server.takeRequest().body.readUtf8())
            for (code in listOf(401, 403, 404, 409)) {
                server.enqueue(MockResponse().setResponseCode(code).setBody("{}"))
                assertTrue(runCatching {
                    actions.privateOutbox(session, OutboxCommand("release-once", "1", "m"))
                }.isFailure)
                val refused = server.takeRequest()
                assertEquals("/api/v1/sessions/machine/s/focus", refused.path)
                assertEquals("""{"action":"release-once","revision":"1","id":"m"}""", refused.body.readUtf8())
            }
            assertEquals(7, server.requestCount)
        }
    }
}
