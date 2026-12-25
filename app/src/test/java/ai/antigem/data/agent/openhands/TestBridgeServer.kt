package ai.antigem.data.agent.openhands

import java.io.BufferedInputStream
import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.security.MessageDigest
import java.util.Base64
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject

/**
 * A stand-in for the Go bridge's `/api/openhands/` endpoint, on a real socket: HTTP answers and one WebSocket that
 * pushes frames as a turn prints them. The client under test speaks to it over TCP, so the requests it sends and the
 * frames it reads are exercised as they are in the app.
 */
class TestBridgeServer {

    /** A request the server received, as the app sent it. */
    data class Seen(val method: String, val path: String, val body: String)

    data class Answer(val code: Int, val body: String, val contentType: String = "application/json")

    private val server = ServerSocket(0, 8, InetAddress.getByName("127.0.0.1"))
    private val open = AtomicBoolean(false)

    /** One answer per path; anything else is a 404 with a plain-text body, like a bridge without OpenHands. */
    val answers = java.util.concurrent.ConcurrentHashMap<String, Answer>()

    /** The frames the WebSocket sends once the app connects. */
    val frames = CopyOnWriteArrayList<String>()

    /** The sockets the app has open right now: frames go to all of them. */
    private val live = CopyOnWriteArrayList<OutputStream>()

    /** Every request the server received, in order. */
    val seen = CopyOnWriteArrayList<Seen>()

    val url: String get() = "http://127.0.0.1:${server.localPort}"

    init {
        Thread { acceptLoop() }.apply {
            isDaemon = true
            name = "test-bridge-accept"
        }.start()
    }

    private fun acceptLoop() {
        while (!server.isClosed) {
            val socket = try {
                server.accept()
            } catch (_: Throwable) {
                return
            }
            Thread { serve(socket) }.apply { isDaemon = true }.start()
        }
    }

    private fun serve(socket: Socket) {
        try {
            val input = BufferedInputStream(socket.getInputStream())
            val output = socket.getOutputStream()
            val request = readRequest(input) ?: return
            seen += Seen(request.method, request.path, request.body)
            // an answer for the route wins, so a bridge that refuses the socket answers 404 or 503 to it
            val route = request.path.substringBefore('?')
            val answer = answers[route]
            if (answer != null) {
                respond(output, answer)
                return
            }
            if (request.headers["upgrade"]?.equals("websocket", ignoreCase = true) == true) {
                open.set(true)
                upgrade(socket, input, output, request.headers)
                return
            }
            respond(output, Answer(404, "no OpenHands here", "text/plain"))
        } catch (_: Throwable) {
        } finally {
            try {
                socket.close()
            } catch (_: Throwable) {
            }
        }
    }

    private data class Request(
        val method: String,
        val path: String,
        val headers: Map<String, String>,
        val body: String
    )

    private fun readRequest(input: InputStream): Request? {
        val head = readHead(input) ?: return null
        val lines = head.split("\r\n")
        val requestLine = lines.firstOrNull()?.split(" ") ?: return null
        if (requestLine.size < 2) return null
        val headers = lines.drop(1).mapNotNull { line ->
            val i = line.indexOf(':')
            if (i <= 0) null else line.substring(0, i).trim().lowercase() to line.substring(i + 1).trim()
        }.toMap()
        val body = readExactly(input, headers["content-length"]?.toIntOrNull() ?: 0)
        return Request(requestLine[0], requestLine[1], headers, body.toString(Charsets.UTF_8))
    }

    private fun readHead(input: InputStream): String? {
        val out = ByteArrayOutputStream()
        var last = 0
        while (true) {
            val b = input.read()
            if (b < 0) return if (out.size() == 0) null else out.toString("UTF-8")
            out.write(b)
            last = (last shl 8) or (b and 0xFF)
            if (last == 0x0D0A0D0A) return out.toString("UTF-8")
        }
    }

    private fun readExactly(input: InputStream, length: Int): ByteArray {
        val out = ByteArrayOutputStream()
        var left = length
        val buffer = ByteArray(8192)
        while (left > 0) {
            val n = input.read(buffer, 0, minOf(left, buffer.size))
            if (n < 0) break
            out.write(buffer, 0, n)
            left -= n
        }
        return out.toByteArray()
    }

    private fun respond(output: OutputStream, answer: Answer) {
        val bytes = answer.body.toByteArray(Charsets.UTF_8)
        val head = "HTTP/1.1 ${answer.code} ${reason(answer.code)}\r\n" +
            "Content-Type: ${answer.contentType}\r\n" +
            "Content-Length: ${bytes.size}\r\n" +
            "Connection: close\r\n\r\n"
        output.write(head.toByteArray(Charsets.UTF_8))
        output.write(bytes)
        output.flush()
    }

    private fun reason(code: Int) = when (code) {
        101 -> "Switching Protocols"
        404 -> "Not Found"
        503 -> "Service Unavailable"
        else -> "OK"
    }

    private fun upgrade(socket: Socket, input: InputStream, output: OutputStream, headers: Map<String, String>) {
        val key = headers["sec-websocket-key"] ?: return
        val accept = Base64.getEncoder().encodeToString(
            MessageDigest.getInstance("SHA-1").digest((key + WS_GUID).toByteArray(Charsets.US_ASCII))
        )
        val head = "HTTP/1.1 101 Switching Protocols\r\n" +
            "Upgrade: websocket\r\nConnection: Upgrade\r\n" +
            "Sec-WebSocket-Accept: $accept\r\n\r\n"
        output.write(head.toByteArray(Charsets.US_ASCII))
        output.flush()
        // the client's frames (a ping, a close) are read and dropped: this server only pushes
        Thread {
            val buffer = ByteArray(1024)
            while (input.read(buffer) >= 0) Unit
        }.apply { isDaemon = true }.start()
        live += output
        for (frame in frames) writeText(output, frame)
        frames.clear()
        output.flush()
        while (open.get() && !socket.isClosed) Thread.sleep(20)
    }

    private fun writeText(output: OutputStream, text: String) {
        val payload = text.toByteArray(Charsets.UTF_8)
        output.write(0x81)
        when {
            payload.size < 126 -> output.write(payload.size)
            payload.size < 65536 -> {
                output.write(126)
                output.write((payload.size shr 8) and 0xFF)
                output.write(payload.size and 0xFF)
            }
            else -> {
                output.write(127)
                for (shift in 56 downTo 0 step 8) output.write((payload.size.toLong() shr shift).toInt() and 0xFF)
            }
        }
        output.write(payload)
        output.flush()
    }

    /** Sends frames now, as a turn prints them; before a socket is open they wait for one. */
    fun push(vararg texts: String) {
        for (text in texts) {
            require(Json.parseToJsonElement(text) is JsonObject) { "a pushed frame must be a JSON object: $text" }
        }
        val sockets = live.toList()
        if (sockets.isEmpty()) {
            frames += texts
            return
        }
        for (out in sockets) {
            synchronized(out) {
                for (text in texts) writeText(out, text)
                out.flush()
            }
        }
    }

    /** Waits until the app's socket is open, so a test never pushes frames into nothing. */
    fun awaitSocket(timeoutMs: Long = 10_000) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (live.isNotEmpty()) return
            Thread.sleep(10)
        }
        throw AssertionError("the app never opened its events socket")
    }

    fun close() {
        open.set(false)
        try {
            server.close()
        } catch (_: Throwable) {
        }
    }

    private companion object {
        const val WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
    }
}
