package ai.antigem.data.remote.core

import okhttp3.ConnectionPool
import okhttp3.Dispatcher
import okhttp3.OkHttpClient
import java.util.concurrent.TimeUnit

/**
 * The one connection pool, dispatcher and route database the app's plain http(s) clients share.
 *
 * Every feature that built its own `OkHttpClient()` got its own pool, its own executor and its own route history: two
 * features talking to the same host repeated the TCP/TLS handshake each, and every client kept its own idle threads and
 * its own learned routes (a host that failed over to IPv4 had to discover that again per client). Clients built with
 * [newBuilder] share all of that and differ only in what they set: timeouts, interceptors.
 *
 * Not for the AGY hub client (`AgyOkHttpClient`: HTTP/2 prior knowledge on a loopback socket, its own timeouts).
 */
object NetworkClients {
    /** Idle connections kept per host for reuse: a chat screen opens several pictures and calls in a row. */
    private val pool = ConnectionPool(maxIdleConnections = 8, keepAliveDuration = 5, timeUnit = TimeUnit.MINUTES)

    /**
     * Shared so concurrent calls across features count against one limit, not one limit each. The per-host limit is
     * raised because a chat screen opens many pictures from one host at once (Coil enqueues them) and the share would
     * otherwise throttle them.
     */
    private val dispatcher = Dispatcher().apply { maxRequestsPerHost = 16 }

    /** Shared routes: a host that turned out unreachable on one address is skipped for every client. */
    private val base: OkHttpClient by lazy {
        OkHttpClient.Builder()
            .proxySelector(LocalDirectProxySelector)
            .connectionPool(pool)
            .dispatcher(dispatcher)
            .connectTimeout(15, TimeUnit.SECONDS)
            .readTimeout(30, TimeUnit.SECONDS)
            .writeTimeout(30, TimeUnit.SECONDS)
            .retryOnConnectionFailure(true)
            .followRedirects(true)
            .followSslRedirects(true)
            .build()
    }

    /** A builder on the shared pool and dispatcher: set what this client needs and `build()`. */
    fun newBuilder(): OkHttpClient.Builder = base.newBuilder()

    /** For tests: the client the builders start from. */
    internal fun shared(): OkHttpClient = base
}
