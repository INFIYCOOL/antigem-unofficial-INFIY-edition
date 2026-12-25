package ai.antigem.data.agent.openhands

import ai.antigem.data.agent.ChatSessionStore
import ai.antigem.domain.model.MessageRole
import ai.antigem.domain.model.ToolType
import android.app.Application
import androidx.test.core.app.ApplicationProvider
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.util.concurrent.TimeUnit

/**
 * The app's OpenHands chat, end to end: the real backend, the real client, and a socket server that answers and pushes
 * frames the way the Go bridge does. The chat screen reads exactly these flows, so a turn's cards, its reply, the saved
 * chat and the state the setup card shows are all checked here instead of only on a device.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = Application::class)
class OpenHandsChatBackendRuntimeTest {

    private val server = TestBridgeServer()
    private val app: Application = ApplicationProvider.getApplicationContext()
    private val scope = CoroutineScope(Dispatchers.IO + SupervisorJob())
    private val client by lazy {
        OpenHandsBridgeClient(
            bridgeUrl = { server.url },
            http = OkHttpClient.Builder().connectTimeout(2, TimeUnit.SECONDS).readTimeout(5, TimeUnit.SECONDS).build(),
            ws = OkHttpClient.Builder()
                .connectTimeout(2, TimeUnit.SECONDS)
                .readTimeout(0, TimeUnit.MILLISECONDS)
                .pingInterval(0, TimeUnit.MILLISECONDS)
                .build()
        )
    }
    private val store = ChatSessionStore()
    private val backend by lazy {
        OpenHandsChatBackend(app, scope, store, OpenHandsPreferences.get(app), client)
    }

    @Before
    fun setUp() {
        server.answers["/api/openhands/status"] = TestBridgeServer.Answer(200, INSTALLED)
        server.answers["/api/openhands/run"] = TestBridgeServer.Answer(200, """{"success":true,"run_id":"run-1"}""")
    }

    @After
    fun tearDown() {
        backend.stop()
        scope.cancel()
        server.close()
    }

    @Test
    fun `a turn streams its cards and its reply, then ends and is saved`() {
        backend.start()
        await("the client is ready") { backend.state.value == OpenHandsState.READY }

        backend.startNewChat()
        backend.sendMessage("list the files")

        val sent = awaitValue("the turn was asked for") { server.seen.firstOrNull { it.path == "/api/openhands/run" } }
        assertTrue(sent.body, sent.body.contains("\"prompt\":\"list the files\""))

        server.awaitSocket()
        server.push(
            """{"seq":1,"type":"bridge_state","state":"running","run_id":"run-1"}""",
            """{"seq":2,"type":"line","event":"action","action":"terminal",""" +
                """"data":{"type":"action","action":"terminal","args":{"command":"ls -a"},"message":"ls -a"}}""",
            """{"seq":3,"type":"line","event":"observation",""" +
                """"data":{"type":"observation","observation":"terminal","content":"a.txt\nb.txt","extras":{"exit_code":0}}}""",
            """{"seq":4,"type":"text","text":"WARNING: litellm cost map is stale"}""",
            """{"seq":5,"type":"line","event":"message",""" +
                """"data":{"type":"message","role":"assistant","message":"Two files."}}"""
        )

        val card = awaitValue("the tool card") {
            backend.messages.value.lastOrNull()?.toolCalls?.firstOrNull()
        }
        assertEquals("terminal", card.name)
        assertEquals("ls -a", card.command)

        val done = awaitValue("the card's result") {
            backend.messages.value.lastOrNull()?.toolCalls?.firstOrNull()?.takeIf { it.status == "SUCCESS" }
        }
        assertEquals("a.txt\nb.txt", done.output)
        assertEquals(0, done.exitCode)

        val reply = awaitValue("the assistant's text") {
            backend.messages.value.lastOrNull()?.takeIf { it.content == "Two files." }
        }
        assertEquals(MessageRole.ASSISTANT, reply.role)

        server.awaitSocket()
        server.push("""{"seq":6,"type":"bridge_state","state":"done","run_id":"run-1"}""")
        await("the turn ends") { !backend.isStreaming.value }

        // the save runs off the main thread: the finished card is what tells the saved copy is the finished turn
        val chat = awaitValue("the finished turn is saved") {
            OpenHandsChatStore(app).list().singleOrNull()
                ?.takeIf { c -> c.messages.any { m -> m.toolCalls.any { it.status == "SUCCESS" } } }
        }
        assertEquals("list the files", chat.title)
        assertTrue(chat.messages.none { it.isStreaming })
        assertTrue(chat.messages.any { it.content == "Two files." })
        assertEquals(1, backend.conversations.value.size)
    }

    @Test
    fun `a log line from the CLI becomes the turn's thought, not a card`() {
        backend.start()
        await("the client is ready") { backend.state.value == OpenHandsState.READY }
        backend.startNewChat()
        backend.sendMessage("say hello")
        awaitValue("the turn was asked for") { server.seen.firstOrNull { it.path == "/api/openhands/run" } }

        server.awaitSocket()
        server.push(
            """{"seq":1,"type":"bridge_state","state":"running","run_id":"run-1"}""",
            """{"seq":2,"type":"text","text":"WARNING: litellm cost map is stale"}""",
            """{"seq":3,"type":"line","event":"message",""" +
                """"data":{"type":"message","role":"assistant","message":"Hello."}}"""
        )

        val message = awaitValue("the assistant message") {
            backend.messages.value.lastOrNull()?.takeIf { it.content == "Hello." }
        }
        assertEquals("WARNING: litellm cost map is stale", message.thoughtText)
        assertTrue(message.toolCalls.isEmpty())
    }

    @Test
    fun `a command that fails paints its card failed`() {
        backend.start()
        await("the client is ready") { backend.state.value == OpenHandsState.READY }
        backend.startNewChat()
        backend.sendMessage("run make")
        awaitValue("the turn was asked for") { server.seen.firstOrNull { it.path == "/api/openhands/run" } }

        server.awaitSocket()
        server.push(
            """{"seq":1,"type":"bridge_state","state":"running","run_id":"run-1"}""",
            """{"seq":2,"type":"line","event":"action","action":"terminal",""" +
                """"data":{"type":"action","action":"terminal","args":{"command":"make"},"message":"make"}}""",
            """{"seq":3,"type":"line","event":"observation",""" +
                """"data":{"type":"observation","observation":"terminal","content":"make: *** [all] Error 1","extras":{"exit_code":2}}}"""
        )

        val failed = awaitValue("the failed card") {
            backend.messages.value.lastOrNull()?.toolCalls?.firstOrNull()?.takeIf { it.status == "FAILED" }
        }
        assertEquals(2, failed.exitCode)
    }

    @Test
    fun `each SDK tool name gets its own card kind`() {
        backend.start()
        await("the client is ready") { backend.state.value == OpenHandsState.READY }
        backend.startNewChat()
        backend.sendMessage("read and plan")
        awaitValue("the turn was asked for") { server.seen.firstOrNull { it.path == "/api/openhands/run" } }

        server.awaitSocket()
        server.push(
            """{"seq":1,"type":"bridge_state","state":"running","run_id":"run-1"}""",
            """{"seq":2,"type":"line","event":"action","action":"file_editor",""" +
                """"data":{"type":"action","action":"file_editor","args":{"command":"view"},"message":"view"}}""",
            """{"seq":3,"type":"line","event":"observation",""" +
                """"data":{"type":"observation","observation":"file_editor","content":"ok","extras":{"exit_code":0}}}""",
            """{"seq":4,"type":"line","event":"action","action":"task_tracker",""" +
                """"data":{"type":"action","action":"task_tracker","args":{},"message":"plan"}}"""
        )

        val cards = awaitValue("both cards") { backend.messages.value.flatMap { it.toolCalls }.takeIf { it.size == 2 } }
        assertEquals(ToolType.VIEW_FILE, cards[0].toolType)
        assertEquals("file_editor", cards[0].name)
        assertEquals("SUCCESS", cards[0].status)
        assertEquals(ToolType.SYSTEM_NOTIFICATION, cards[1].toolType)
    }

    @Test
    fun `a turn the bridge fails shows its error and stops the stream`() {
        backend.start()
        await("the client is ready") { backend.state.value == OpenHandsState.READY }
        backend.startNewChat()
        backend.sendMessage("do something")
        awaitValue("the turn was asked for") { server.seen.firstOrNull { it.path == "/api/openhands/run" } }

        server.awaitSocket()
        server.push(
            """{"seq":1,"type":"bridge_state","state":"running","run_id":"run-1"}""",
            """{"seq":2,"type":"bridge_state","state":"failed","run_id":"run-1","error":"the model refused the key"}"""
        )

        awaitValue("the error is shown") { backend.conversationError.value?.takeIf { it.contains("refused the key") } }
        await("the stream stopped") { !backend.isStreaming.value }
    }

    @Test
    fun `before the server answers, the screen says checking rather than not installed`() {
        assertEquals(OpenHandsState.CHECKING, backend.state.value)
    }

    @Test
    fun `a server without OpenHands leaves the chat saying so, and no turn is started`() {
        server.answers.remove("/api/openhands/status")

        backend.start()
        await("the state is set") { backend.state.value == OpenHandsState.OFFLINE }

        backend.startNewChat()
        backend.sendMessage("hello")

        val error = awaitValue("the chat says the server is not answering") { backend.conversationError.value }
        assertTrue(error, error.contains("not answering", ignoreCase = true))
        assertTrue(server.seen.none { it.path == "/api/openhands/run" })
    }

    @Test
    fun `an install that is not there is what the setup card shows, and a message asks for it`() {
        server.answers["/api/openhands/status"] =
            TestBridgeServer.Answer(200, """{"success":true,"installed":false,"version":""}""")

        backend.start()
        await("not installed") { backend.state.value == OpenHandsState.NOT_INSTALLED }

        backend.startNewChat()
        backend.sendMessage("hello")

        val error = awaitValue("the chat asks for the install") { backend.conversationError.value }
        assertTrue("state=${backend.state.value} error=$error", error.contains("install", ignoreCase = true))
        assertTrue(server.seen.none { it.path == "/api/openhands/run" })
    }

    @Test
    fun `installing from the card follows the job's lines and reads the new state`() {
        server.answers["/api/openhands/status"] =
            TestBridgeServer.Answer(200, """{"success":true,"installed":false,"version":""}""")
        server.answers["/api/openhands/install"] = TestBridgeServer.Answer(200, """{"success":true}""")
        server.answers["/api/openhands/job"] = TestBridgeServer.Answer(
            200,
            """{"success":true,"job":{"running":false,"ok":true,"tool":"uv",""" +
                """"log":["uv tool install openhands-ai","Installed openhands 1.2.1"]}}"""
        )

        backend.start()
        await("not installed") { backend.state.value == OpenHandsState.NOT_INSTALLED }

        runBlocking { backend.install() }.getOrThrow()

        val job = awaitValue("the install's log") { backend.installJob.value?.takeIf { !it.running } }
        assertEquals(true, job.ok)
        assertEquals("uv", job.tool)
        assertTrue(job.lines.toString(), job.lines.any { it.contains("Installed") })
    }

    private fun await(what: String, timeoutMs: Long = 10_000, condition: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (condition()) return
            Thread.sleep(25)
        }
        throw AssertionError("timed out waiting for $what")
    }

    private fun <T : Any> awaitValue(what: String, timeoutMs: Long = 10_000, block: () -> T?): T {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            block()?.let { return it }
            Thread.sleep(25)
        }
        throw AssertionError("timed out waiting for $what")
    }

    private companion object {
        const val INSTALLED = """{"success":true,"installed":true,"version":"openhands 1.2.1",
            "binary":"/home/u/.local/bin/openhands","python":"/usr/local/bin/python3","tool":"uv",
            "running":false,"run_id":"","config":{"model":"claude-sonnet-4-5","base_url":"","has_key":true}}"""
    }
}
