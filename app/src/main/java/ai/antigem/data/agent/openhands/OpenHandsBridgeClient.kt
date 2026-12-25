package ai.antigem.data.agent.openhands

import ai.antigem.data.agent.opencode.bool
import ai.antigem.data.agent.opencode.long
import ai.antigem.data.agent.opencode.obj
import ai.antigem.data.agent.opencode.str
import ai.antigem.data.preferences.AuthPreferences
import ai.antigem.data.remote.AgyBridgeService
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.buffer
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import java.net.URLEncoder
import java.util.concurrent.TimeUnit

/** The bridge has no OpenHands support (an older bridge), or it was started with `--no-openhands`. */
class OpenHandsUnavailableException(message: String, val outdated: Boolean = false, val disabled: Boolean = false) :
    Exception(message)

/** `GET /api/openhands/status`: the CLI's install, the turn running, and the settings runs use. */
data class OpenHandsStatus(
    val installed: Boolean = false,
    val version: String = "",
    val binary: String = "",
    val python: String = "",
    val tool: String = "",
    val running: Boolean = false,
    val runId: String = "",
    val model: String = "",
    val baseUrl: String = "",
    val hasKey: Boolean = false
)

/** One frame of `/api/openhands/events`: a printed line (a JSON object or text), a bridge state, or the socket opening. */
sealed interface OpenHandsSocketEvent {
    data object Opened : OpenHandsSocketEvent
    data class Frame(val json: JsonObject) : OpenHandsSocketEvent
    data class Closed(val error: String?, val outdated: Boolean = false, val disabled: Boolean = false) :
        OpenHandsSocketEvent
}

/**
 * `/api/openhands/`: the OpenHands CLI the bridge installs, and the turns it runs with the SDK. Every event of a turn
 * comes over [events] as the bridge prints it, and the bridge keeps the lines under the run's id.
 */
class OpenHandsBridgeClient(
    private val bridgeUrl: () -> String = { AuthPreferences.currentBridgeHttpUrl },
    http: OkHttpClient? = null,
    ws: OkHttpClient? = null
) {
    private val jsonType = "application/json".toMediaType()

    private fun base() = bridgeUrl().trimEnd('/')
    private fun url(path: String) = base() + "/api/openhands" + path

    private val client by lazy {
        (http ?: AgyBridgeService.instance.client).newBuilder().readTimeout(120, TimeUnit.SECONDS).build()
    }
    private val wsClient by lazy { ws ?: AgyBridgeService.instance.wsClient }

    private suspend fun execute(request: Request): String = withContext(Dispatchers.IO) {
        client.newCall(request).execute().use { resp ->
            val text = resp.body?.string().orEmpty()
            val isJson = text.trimStart().let { it.startsWith("{") || it.startsWith("[") }
            if (resp.code == 404 && !isJson) {
                throw OpenHandsUnavailableException(
                    "This server has no OpenHands support yet. Update and restart the server.", outdated = true
                )
            }
            if (resp.code == 503 && text.contains("\"disabled\":true")) {
                throw OpenHandsUnavailableException(
                    "The server was started with OpenHands turned off. Restart it to use it.", disabled = true
                )
            }
            if (!resp.isSuccessful && !isJson) error(text.trim().take(200).ifBlank { "HTTP ${resp.code}" })
            text
        }
    }

    private fun get(path: String) = Request.Builder().url(url(path)).get().build()

    private fun post(path: String, body: JsonElement = JsonObject(emptyMap())) =
        Request.Builder().url(url(path))
            .post(Json.encodeToString(JsonElement.serializer(), body).toRequestBody(jsonType)).build()

    private fun enc(s: String) = URLEncoder.encode(s, "UTF-8")

    private fun answer(text: String): JsonObject =
        Json.parseToJsonElement(text).obj() ?: error("The server sent an answer this app cannot read")

    private fun checked(text: String, what: String): JsonObject {
        val o = answer(text)
        if (o.bool("success") != true) error(o.str("error")?.take(400) ?: what)
        return o
    }

    private fun configOf(o: JsonObject?): OpenHandsConfig = OpenHandsConfig(
        model = o?.str("model").orEmpty(),
        baseUrl = o?.str("base_url").orEmpty(),
        hasKey = o?.bool("has_key") == true
    )

    suspend fun status(): Result<OpenHandsStatus> = runCatching {
        val o = checked(execute(get("/status")), "The server did not say how OpenHands is doing")
        val config = configOf(o["config"]?.obj())
        OpenHandsStatus(
            installed = o.bool("installed") == true,
            version = o.str("version").orEmpty(),
            binary = o.str("binary").orEmpty(),
            python = o.str("python").orEmpty(),
            tool = o.str("tool").orEmpty(),
            running = o.bool("running") == true,
            runId = o.str("run_id").orEmpty(),
            model = config.model,
            baseUrl = config.baseUrl,
            hasKey = config.hasKey
        )
    }

    /** The settings runs use: the key itself never comes back, only whether one is saved. */
    suspend fun config(): Result<OpenHandsConfig> = runCatching {
        val o = checked(execute(get("/config")), "The server did not send the OpenHands settings")
        configOf(o["config"]?.obj())
    }

    /** Saves the settings runs use; a null field keeps its value, an empty [apiKey] clears the key. */
    suspend fun saveConfig(
        model: String? = null,
        baseUrl: String? = null,
        apiKey: String? = null
    ): Result<OpenHandsConfig> = runCatching {
        val body = buildJsonObject {
            model?.let { put("model", it) }
            baseUrl?.let { put("base_url", it) }
            apiKey?.let { put("api_key", it) }
        }
        val o = checked(execute(post("/config", body)), "The server did not save the OpenHands settings")
        configOf(o["config"]?.obj())
    }

    suspend fun install(): Result<Unit> = runCatching {
        checked(execute(post("/install")), "The server did not start installing OpenHands")
        Unit
    }

    /** The install's log so far: [running], [ok], [tool] (uv, pipx or pip) and its [lines]. */
    suspend fun job(): Result<OpenHandsJob> = runCatching {
        val o = checked(execute(get("/job")), "The server did not report the install")
        val j = o["job"]?.obj()
        OpenHandsJob(
            running = j?.bool("running") == true,
            ok = j?.bool("ok") == true,
            tool = j?.str("tool").orEmpty(),
            lines = (j?.get("log") as? JsonArray).orEmpty().mapNotNull { (it as? JsonPrimitive)?.contentOrNull },
            error = j?.str("error").orEmpty()
        )
    }

    /** Starts a turn; its lines come over [events] and the bridge keeps them under the returned id. */
    suspend fun run(prompt: String, cwd: String): Result<String> = runCatching {
        val body = buildJsonObject {
            put("prompt", prompt)
            put("cwd", cwd)
        }
        checked(execute(post("/run", body)), "OpenHands did not start").str("run_id").orEmpty()
    }

    suspend fun stop(): Result<Unit> = runCatching {
        checked(execute(post("/stop")), "OpenHands did not stop")
        Unit
    }

    /** The turns kept on the bridge's disk, newest first. */
    suspend fun sessions(): Result<List<OpenHandsSession>> = runCatching {
        val o = checked(execute(get("/sessions")), "The server did not list the OpenHands turns")
        (o["sessions"] as? JsonArray).orEmpty().mapNotNull { it.obj() }.map {
            OpenHandsSession(it.str("id").orEmpty(), it.long("bytes") ?: 0L, it.str("modified").orEmpty())
        }.filter { it.id.isNotBlank() }
    }

    /** Every line the turn [id] printed, as the bridge kept it. */
    suspend fun log(id: String): Result<String> = runCatching {
        val o = checked(execute(get("/log?id=${enc(id)}")), "The server did not read that turn")
        o.str("log").orEmpty()
    }

    /** The lines of every turn as they print, from now on; the flow ends when the socket closes. */
    fun events(): Flow<OpenHandsSocketEvent> = callbackFlow {
        val wsUrl = url("/events").replaceFirst("http", "ws")
        val listener = object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                trySend(OpenHandsSocketEvent.Opened)
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                runCatching { Json.parseToJsonElement(text).obj() }.getOrNull()
                    ?.let { trySend(OpenHandsSocketEvent.Frame(it)) }
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                trySend(OpenHandsSocketEvent.Closed(null))
                close()
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                val body = runCatching { response?.peekBody(4096)?.string() }.getOrNull().orEmpty()
                trySend(
                    OpenHandsSocketEvent.Closed(
                        t.message ?: "The connection to the server failed",
                        outdated = response?.code == 404,
                        disabled = response?.code == 503 && body.contains("\"disabled\":true")
                    )
                )
                close()
            }
        }
        val ws = wsClient.newWebSocket(Request.Builder().url(wsUrl).build(), listener)
        awaitClose { ws.close(1000, null) }
        // a whole turn must arrive: a dropped line would leave a card spinning forever
    }.buffer(Channel.UNLIMITED)
}

data class OpenHandsConfig(val model: String = "", val baseUrl: String = "", val hasKey: Boolean = false)

data class OpenHandsJob(
    val running: Boolean = false,
    val ok: Boolean = false,
    val tool: String = "",
    val lines: List<String> = emptyList(),
    val error: String = ""
)

data class OpenHandsSession(val id: String, val bytes: Long, val modified: String)
