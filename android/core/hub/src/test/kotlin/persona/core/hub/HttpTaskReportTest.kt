package persona.core.hub

import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.mockwebserver.MockResponse
import okio.Buffer
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.RequestManager
import persona.core.contracts.api.TodoReportTooLargeException
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

class HttpTaskReportTest {
    private fun apiFor(server: MockWebServer, hubId: String = "hub-test"): HttpTasksApi {
        val hubHttp = HubHttpClient(
            fingerprint = null,
            version = "test",
            localAddressPolicy = LocalAddressPolicy { true },
            hubId = hubId,
        )
        return HttpTasksApi({ path, method, body, options ->
            val url = server.url(path).withRequestManager()
            val requestBody = body?.toString()?.toRequestBody("application/json".toMediaType())
            val request = Request.Builder().url(url).method(method, requestBody).apply {
                options.headers.forEach { (key, value) -> header(key, value) }
            }.build()
            hubHttp.client.newCall(request).execute()
        })
    }

    @Test fun readsUtf8MarkdownWithExplicitManagerAndEncodedIds() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            val markdown = "# Café checklist\n"
            server.enqueue(MockResponse().addHeader("Content-Type", "text/markdown; charset=utf-8").setBody(markdown))

            val report = api.todoReport("todo 1", "rpt+abc", manager = "mgr-team")

            assertArrayEquals(markdown.toByteArray(Charsets.UTF_8), report.bytes)
            assertEquals("text/markdown; charset=utf-8", report.mime)
            val request = server.takeRequest()
            assertEquals("GET", request.method)
            assertEquals("/api/v1/tasks/todo%201/reports/rpt%2Babc", request.path)
            assertEquals("mgr-team", request.getHeader(ManagerHeader))
            assertNull(request.requestUrl?.queryParameter(ManagerQuery))
        }
    }

    @Test fun managerLessReadDoesNotInheritAmbientOrStampedManager() = runBlocking {
        AssistantManagerChoice.choose("hub-test", "mgr-secondary", "assistant")
        AssistantManagerChoice.noteItem(listOf("tasks", "t-managerless-report"), "mgr-stamped", hubId = "hub-test")
        try {
            MockWebServer().use { server ->
                val api = apiFor(server)
                server.enqueue(MockResponse().addHeader("Content-Type", "text/plain").setBody("plain"))

                withContext(RequestManager("mgr-outer")) {
                    api.todoReport("t-managerless-report", "r1", manager = null)
                }

                val request = server.takeRequest()
                assertEquals("/api/v1/tasks/t-managerless-report/reports/r1", request.path)
                assertNull(request.getHeader(ManagerHeader))
                assertNull(request.requestUrl?.queryParameter(ManagerQuery))
            }
        } finally {
            AssistantManagerChoice.noteItem(listOf("tasks", "t-managerless-report"), null, hubId = "hub-test")
            AssistantManagerChoice.choose("hub-test", null, "assistant")
        }
    }

    @Test fun fallsBackToTodosOnceOnRouterMissAndKeepsManagerHeader() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            server.enqueue(MockResponse().setResponseCode(404).setBody("Not Found"))
            server.enqueue(MockResponse().addHeader("Content-Type", "text/plain").setBody("legacy"))

            val report = api.todoReport("t1", "r1", manager = "mgr-team")

            assertEquals("legacy", String(report.bytes, Charsets.UTF_8))
            val primary = server.takeRequest()
            assertEquals("/api/v1/tasks/t1/reports/r1", primary.path)
            assertEquals("mgr-team", primary.getHeader(ManagerHeader))
            val legacy = server.takeRequest()
            assertEquals("/api/v1/todos/t1/reports/r1", legacy.path)
            assertEquals("mgr-team", legacy.getHeader(ManagerHeader))
            assertEquals(2, server.requestCount)
        }
    }

    @Test fun handlerMissingReportIsNeverReplayed() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            server.enqueue(MockResponse().setResponseCode(404)
                .setBody("""{"code":"todo_report_not_found","error":"report not found"}"""))

            try {
                api.todoReport("t1", "missing")
                fail("Expected HubFailure for a handler-level missing report")
            } catch (failure: HubFailure) {
                assertEquals(404, failure.status)
                assertEquals("todo_report_not_found", failure.code)
            }
            assertEquals(1, server.requestCount)
        }
    }

    @Test fun forbiddenReportIsNeverReplayed() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            server.enqueue(MockResponse().setResponseCode(403)
                .setBody("""{"code":"forbidden","error":"not allowed"}"""))

            try {
                api.todoReport("t1", "private")
                fail("Expected HubFailure for a forbidden report")
            } catch (failure: HubFailure) {
                assertEquals(403, failure.status)
            }
            assertEquals(1, server.requestCount)
        }
    }

    @Test fun serverFailureIsNotReplayedAtTheLegacyPath() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"unavailable"}"""))

            try {
                api.todoReport("t1", "r1")
                fail("Expected HubFailure for a server failure")
            } catch (failure: HubFailure) {
                assertEquals(500, failure.status)
            }
            assertEquals(1, server.requestCount)
        }
    }

    @Test fun oversizedReportFailsBeforeReadingTheWholeBody() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            val bytes = ByteArray(4 * 1024 * 1024 + 1) { 'a'.code.toByte() }
            server.enqueue(MockResponse().addHeader("Content-Type", "text/plain").setBody(Buffer().write(bytes)))

            try {
                api.todoReport("t1", "huge")
                fail("Expected TodoReportTooLargeException")
            } catch (_: TodoReportTooLargeException) {
                // Expected: the content-length guard runs before body decoding.
            }
            assertEquals(1, server.requestCount)
        }
    }

    @Test fun chunkedOversizedReportUsesTheStreamingCap() = runBlocking {
        MockWebServer().use { server ->
            val api = apiFor(server)
            val bytes = ByteArray(4 * 1024 * 1024 + 1) { 'a'.code.toByte() }
            server.enqueue(MockResponse().addHeader("Content-Type", "text/plain")
                .setChunkedBody(Buffer().write(bytes), 32 * 1024))

            try {
                api.todoReport("t1", "huge-chunked")
                fail("Expected TodoReportTooLargeException")
            } catch (_: TodoReportTooLargeException) {
                // Expected: the streaming guard covers an unknown content length.
            }
            assertEquals(1, server.requestCount)
        }
    }
}
