package ai.antigem.data.websync.server

import android.content.Context
import ai.antigem.data.preferences.AuthPreferences
import ai.antigem.data.remote.AndroidLocalBridgeServer
import ai.antigem.data.remote.LocalServerAuth
import okhttp3.MediaType.Companion.toMediaTypeOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okio.ByteString
import java.io.InputStream
import java.io.OutputStream
import java.net.Socket
import java.util.concurrent.TimeUnit

/**
 * Loopback reverse proxy for Web Sync.
 * Keeps `agy_ide_bridge`, `agy` hub, and `AndroidLocalBridgeServer` bound strictly to 127.0.0.1
 * while injecting the phone's internal auth headers server-side so raw tokens never reach the browser.
 */
class WebSyncProxy(private val context: Context) {

    private val httpClient = ai.antigem.data.remote.core.NetworkClients.newBuilder()
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(0, TimeUnit.SECONDS) // allow SSE / streaming responses
        .writeTimeout(120, TimeUnit.SECONDS)
        .build()

    private val authPrefs = AuthPreferences(context.applicationContext)

    sealed class Target(val prefix: String) {
        object Bridge : Target("/proxy/bridge")
        object Hub : Target("/proxy/hub")
        object LocalBridge : Target("/proxy/local-bridge")
    }

    /**
     * Scoped allowlist for `/proxy/local-bridge/` so browser clients can access Notes/Run/Jev/Browser
     * helpers without exposing raw administrative endpoints.
     */
    private val localBridgeAllowedPrefixes = listOf(
        "/notes",
        "/api/notes",
        "/browser",
        "/run"
    )

    fun resolveTarget(rawPath: String): Target? = when {
        rawPath.startsWith(Target.Bridge.prefix) -> Target.Bridge
        rawPath.startsWith(Target.Hub.prefix) -> Target.Hub
        rawPath.startsWith(Target.LocalBridge.prefix) -> Target.LocalBridge
        else -> null
    }

    fun proxyHttp(
        target: Target,
        method: String,
        rawPath: String,
        headers: Map<String, String>,
        bodyBytes: ByteArray,
        out: OutputStream
    ) {
        val subPath = rawPath.removePrefix(target.prefix).ifEmpty { "/" }
        if (target == Target.LocalBridge && localBridgeAllowedPrefixes.none { subPath.startsWith(it) }) {
            writeSimpleError(out, 403, "Forbidden local-bridge route")
            return
        }

        val baseUrl = targetBaseUrl(target).trimEnd('/')
        val url = "$baseUrl$subPath"

        val reqBuilder = Request.Builder().url(url)
        for ((k, v) in headers) {
            val lower = k.lowercase()
            if (lower in HOP_BY_HOP_HEADERS || lower == "cookie" || lower == "host" || lower == "x-websync-csrf" || lower == "x-device-id") {
                continue
            }
            reqBuilder.addHeader(k, v)
        }
        injectAuthHeaders(target, reqBuilder)

        val contentType = headers["content-type"]?.toMediaTypeOrNull()
        val reqBody = if (method == "GET" || method == "HEAD" || method == "DELETE" && bodyBytes.isEmpty()) {
            null
        } else {
            bodyBytes.toRequestBody(contentType)
        }
        reqBuilder.method(method, reqBody)

        try {
            httpClient.newCall(reqBuilder.build()).execute().use { resp ->
                streamHttpResponse(resp, out)
            }
        } catch (e: Exception) {
            writeSimpleError(out, 502, "Upstream unavailable: ${e.message ?: "connection failed"}")
        }
    }

    fun proxyWebSocket(
        target: Target,
        rawPath: String,
        clientSocket: Socket,
        clientIn: InputStream,
        clientOut: OutputStream,
        secWebSocketKey: String
    ) {
        val subPath = rawPath.removePrefix(target.prefix).ifEmpty { "/" }
        if (target == Target.LocalBridge) {
            writeSimpleError(clientOut, 403, "WebSocket not supported for local-bridge")
            return
        }
        val baseHttp = targetBaseUrl(target).trimEnd('/')
        val wsBase = when {
            baseHttp.startsWith("https://", ignoreCase = true) -> "wss://" + baseHttp.substring(8)
            baseHttp.startsWith("http://", ignoreCase = true) -> "ws://" + baseHttp.substring(7)
            else -> "ws://$baseHttp"
        }
        val reqBuilder = Request.Builder().url("$wsBase$subPath")
        injectAuthHeaders(target, reqBuilder)

        val writeLock = Any()
        val accept = WebSyncWsCodec.acceptKey(secWebSocketKey)
        val upgradeResp = "HTTP/1.1 101 Switching Protocols\r\n" +
            "Upgrade: websocket\r\n" +
            "Connection: Upgrade\r\n" +
            "Sec-WebSocket-Accept: $accept\r\n\r\n"
        synchronized(writeLock) {
            clientOut.write(upgradeResp.toByteArray(Charsets.US_ASCII))
            clientOut.flush()
        }

        val upstreamWs = httpClient.newWebSocket(reqBuilder.build(), object : WebSocketListener() {
            override fun onMessage(webSocket: WebSocket, text: String) {
                runCatching { WebSyncWsCodec.writeText(clientOut, writeLock, text) }
            }

            override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                runCatching { WebSyncWsCodec.writeFrame(clientOut, writeLock, WebSyncWsCodec.OPCODE_BINARY, bytes.toByteArray()) }
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                runCatching { WebSyncWsCodec.writeFrame(clientOut, writeLock, WebSyncWsCodec.OPCODE_CLOSE, ByteArray(0)) }
                runCatching { clientSocket.close() }
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                runCatching { clientSocket.close() }
            }
        })

        try {
            while (!clientSocket.isClosed) {
                val frame = WebSyncWsCodec.readMessage(clientIn) { pongPayload ->
                    runCatching { WebSyncWsCodec.writeFrame(clientOut, writeLock, WebSyncWsCodec.OPCODE_PONG, pongPayload) }
                } ?: break
                when (frame.opcode) {
                    WebSyncWsCodec.OPCODE_CLOSE -> break
                    WebSyncWsCodec.OPCODE_TEXT -> upstreamWs.send(String(frame.payload, Charsets.UTF_8))
                    WebSyncWsCodec.OPCODE_BINARY -> upstreamWs.send(ByteString.of(*frame.payload))
                }
            }
        } catch (_: Exception) {
        } finally {
            runCatching { upstreamWs.close(1000, "client disconnected") }
            runCatching { clientSocket.close() }
        }
    }

    private fun targetBaseUrl(target: Target): String = when (target) {
        Target.Bridge -> AuthPreferences.localBridgeHttpUrl
        Target.Hub -> AuthPreferences.localHubUrl
        Target.LocalBridge -> "http://127.0.0.1:${AndroidLocalBridgeServer.instance.boundPort}"
    }

    private fun injectAuthHeaders(target: Target, builder: Request.Builder) {
        when (target) {
            Target.Bridge -> {
                val token = authPrefs.getSecurityTokenSync().trim()
                if (token.isNotBlank()) {
                    val padded = if (token.length >= 12) token.substring(0, 12) else token.padEnd(12, ' ')
                    builder.header("x-ag${padded}_9qx", "1")
                }
            }
            Target.Hub -> {
                val token = authPrefs.getSecurityTokenSync().trim()
                if (token.isNotBlank()) {
                    val padded = if (token.length >= 12) token.substring(0, 12) else token.padEnd(12, ' ')
                    builder.header("x-ag${padded}_9qx", "1")
                    builder.header("x-codeium-csrf-token", token)
                }
            }
            Target.LocalBridge -> {
                builder.header("X-Device-Id", LocalServerAuth.key(context))
            }
        }
    }

    private fun streamHttpResponse(resp: Response, out: OutputStream) {
        val sb = StringBuilder()
        sb.append("HTTP/1.1 ").append(resp.code).append(' ').append(resp.message.ifBlank { "OK" }).append("\r\n")
        for (i in 0 until resp.headers.size) {
            val name = resp.headers.name(i)
            val lower = name.lowercase()
            if (lower in HOP_BY_HOP_HEADERS || lower == "set-cookie") continue
            sb.append(name).append(": ").append(resp.headers.value(i)).append("\r\n")
        }
        sb.append("Connection: close\r\n\r\n")
        out.write(sb.toString().toByteArray(Charsets.US_ASCII))
        resp.body?.byteStream()?.use { bodyStream ->
            val buf = ByteArray(16 * 1024)
            while (true) {
                val n = bodyStream.read(buf)
                if (n == -1) break
                out.write(buf, 0, n)
            }
        }
        out.flush()
    }

    private fun writeSimpleError(out: OutputStream, status: Int, msg: String) {
        val json = """{"error":"${msg.replace("\"", "\\\"")}"}"""
        val bytes = json.toByteArray(Charsets.UTF_8)
        val head = "HTTP/1.1 $status Error\r\nContent-Type: application/json\r\nContent-Length: ${bytes.size}\r\nConnection: close\r\n\r\n"
        out.write(head.toByteArray(Charsets.US_ASCII))
        out.write(bytes)
        out.flush()
    }

    companion object {
        private val HOP_BY_HOP_HEADERS = setOf(
            "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
            "te", "trailers", "transfer-encoding", "upgrade", "content-length"
        )
    }
}
