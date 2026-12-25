package ai.antigem.data.remote.core

import okhttp3.OkHttpClient
import java.util.concurrent.TimeUnit

/**
 * Shared client for media and artifacts fetched from ordinary http(s) servers.
 *
 * The hub client ([AgyOkHttpClient]) is not usable for these: it speaks HTTP/2 prior-knowledge on a loopback hub and
 * has no read timeout, so one stalled external server would hold a download forever. The connection pool, dispatcher
 * and proxy choice come from [NetworkClients]; this only widens the read timeout for large bodies.
 */
object DownloadHttpClient {
    val client: OkHttpClient by lazy {
        // the pool, dispatcher and proxy choice come from NetworkClients: a picture downloaded here reuses the
        // connection an earlier one opened, and nothing here goes through a carrier proxy
        NetworkClients.newBuilder()
            .readTimeout(5, TimeUnit.MINUTES)
            .build()
    }
}
