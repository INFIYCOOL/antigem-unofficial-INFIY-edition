package ai.antigem.data.agent.openhands

import kotlinx.coroutines.flow.take
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.util.concurrent.TimeUnit

/**
 * The client the app uses, against a socket server that answers the way the Go bridge does: the requests it sends and
 * the frames it reads are checked on the wire, not against a fake of the client itself.
 */
class OpenHandsBridgeClientRuntimeTest {

    private val server = TestBridgeServer()
    private val http = OkHttpClient.Builder()
        .connectTimeout(2, TimeUnit.SECONDS)
        .readTimeout(5, TimeUnit.SECONDS)
        .build()
    private val ws = OkHttpClient.Builder()
        .connectTimeout(2, TimeUnit.SECONDS)
        .readTimeout(0, TimeUnit.MILLISECONDS)
        .pingInterval(0, TimeUnit.MILLISECONDS)
        .build()
    private val client by lazy { OpenHandsBridgeClient(bridgeUrl = { server.url }, http = http, ws = ws) }

    @Before
    fun setUp() {
        server.answers["/api/openhands/status"] = TestBridgeServer.Answer(
            200,
            """{"success":true,"installed":true,"version":"openhands 1.2.1","binary":"/home/u/.local/bin/openhands",
               "python":"/usr/local/bin/python3","tool":"uv","running":false,"run_id":"",
               "config":{"model":"claude-sonnet-4-5","base_url":"http://10.0.2.2:8080/v1","has_key":true}}"""
        )
    }

    @After
    fun tearDown() = server.close()

    @Test
    fun `status reads what the bridge reports`() = runBlocking {
        val status = client.status().getOrThrow()
        assertEquals(true, status.installed)
        assertEquals("openhands 1.2.1", status.version)
        assertEquals("uv", status.tool)
        assertEquals("/usr/local/bin/python3", status.python)
        assertEquals("claude-sonnet-4-5", status.model)
        assertEquals(true, status.hasKey)
        assertEquals("/api/openhands/status", server.seen.single().path)
        assertEquals("GET", server.seen.single().method)
    }

    @Test
    fun `run posts the prompt and the folder and returns the run id`() = runBlocking {
        server.answers["/api/openhands/run"] =
            TestBridgeServer.Answer(200, """{"success":true,"run_id":"run-7"}""")

        val id = client.run("list the files", "/sdcard/projects/demo").getOrThrow()

        assertEquals("run-7", id)
        val body = server.seen.single().body
        assertTrue(body, body.contains("\"prompt\":\"list the files\""))
        assertTrue(body, body.contains("\"cwd\":\"/sdcard/projects/demo\""))
        assertEquals("POST", server.seen.single().method)
    }

    @Test
    fun `a refusal from the server is the turn's error message`() = runBlocking {
        server.answers["/api/openhands/run"] =
            TestBridgeServer.Answer(400, """{"success":false,"error":"an OpenHands turn runs already"}""")

        val error = client.run("again", "/tmp").exceptionOrNull()

        assertNotNull(error)
        assertEquals("an OpenHands turn runs already", error!!.message)
    }

    @Test
    fun `events streams the frames the bridge sends, in order`() = runBlocking {
        server.frames += """{"seq":1,"type":"bridge_state","state":"running","run_id":"run-1"}"""
        server.frames += """{"seq":2,"type":"line","event":"action","action":"terminal",""" +
            """"data":{"type":"action","action":"terminal","args":{"command":"ls -a"},"message":"ls -a"}}"""
        server.frames += """{"seq":3,"type":"line","event":"observation",""" +
            """"data":{"type":"observation","observation":"terminal","content":"a.txt\nb.txt","extras":{"exit_code":0}}}"""
        server.frames += """{"seq":4,"type":"line","event":"message",""" +
            """"data":{"type":"message","role":"assistant","message":"Two files."}}"""
        server.frames += """{"seq":5,"type":"text","text":"WARNING: litellm cost map is stale"}"""
        server.frames += """{"seq":6,"type":"bridge_state","state":"done","run_id":"run-1"}"""

        val events = withTimeout(10_000) { client.events().take(7).toList() }

        assertTrue("the socket reports opening first", events.first() is OpenHandsSocketEvent.Opened)
        val frames = events.drop(1).map { (it as OpenHandsSocketEvent.Frame).json }
        assertEquals(6, frames.size)
        assertEquals("running", frames[0]["state"]?.toString()?.trim('"'))
        assertEquals("terminal", frames[1]["action"]?.toString()?.trim('"'))
        assertEquals("line", frames[2]["type"]?.toString()?.trim('"'))
        assertEquals("WARNING: litellm cost map is stale", frames[4]["text"]?.toString()?.trim('"'))
        assertEquals("done", frames[5]["state"]?.toString()?.trim('"'))
    }

    @Test
    fun `an old bridge that has no OpenHands is called outdated`() = runBlocking {
        server.answers.remove("/api/openhands/status")

        val error = client.status().exceptionOrNull()

        assertTrue(error is OpenHandsUnavailableException)
        assertEquals(true, (error as OpenHandsUnavailableException).outdated)
    }

    @Test
    fun `a bridge started with OpenHands turned off is called disabled`() = runBlocking {
        server.answers["/api/openhands/status"] =
            TestBridgeServer.Answer(503, """{"success":false,"disabled":true}""")

        val error = client.status().exceptionOrNull()

        assertTrue(error is OpenHandsUnavailableException)
        assertEquals(true, (error as OpenHandsUnavailableException).disabled)
    }

    @Test
    fun `the socket says why it closed when the bridge refuses it`() = runBlocking {
        server.answers["/api/openhands/events"] = TestBridgeServer.Answer(404, "no OpenHands here", "text/plain")

        val events = withTimeout(10_000) { client.events().take(1).toList() }

        val closed = events.filterIsInstance<OpenHandsSocketEvent.Closed>().single()
        assertNotNull(closed.error)
        assertEquals(true, closed.outdated)
    }

    @Test
    fun `install, its log and a turn's log read what the bridge wrote`() = runBlocking {
        server.answers["/api/openhands/install"] = TestBridgeServer.Answer(200, """{"success":true}""")
        server.answers["/api/openhands/job"] = TestBridgeServer.Answer(
            200,
            """{"success":true,"job":{"running":false,"ok":true,"tool":"uv","log":["uv tool install openhands","Installed"]}}"""
        )
        server.answers["/api/openhands/log"] = TestBridgeServer.Answer(
            200,
            """{"success":true,"log":"{\"type\":\"message\",\"message\":\"done\"}\n"}"""
        )

        client.install().getOrThrow()
        val job = client.job().getOrThrow()
        val log = client.log("run 1").getOrThrow()

        assertEquals("uv", job.tool)
        assertEquals(true, job.ok)
        assertEquals(listOf("uv tool install openhands", "Installed"), job.lines)
        assertTrue(log, log.contains("\"done\""))
        assertTrue(server.seen.any { it.path == "/api/openhands/log?id=run+1" })
    }

    @Test
    fun `a server that is not there is an answer the app can show`() = runBlocking {
        server.close()

        val error = client.status().exceptionOrNull()

        assertNotNull("a closed server must not look like a working one", error)
        assertEquals(false, (error as? OpenHandsUnavailableException)?.disabled ?: false)
    }
}
