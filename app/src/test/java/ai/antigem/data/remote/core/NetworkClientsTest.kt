package ai.antigem.data.remote.core

import okhttp3.OkHttpClient
import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Test
import java.util.concurrent.TimeUnit

/**
 * The plain http(s) clients of the app share one connection pool, one dispatcher and one route database, and differ only
 * in what each needs (timeouts): two features talking to the same host reuse the connection instead of repeating the
 * handshake, and the app keeps one set of idle threads.
 */
class NetworkClientsTest {

    @Test
    fun clientsShareThePoolAndTheDispatcher() {
        val download = DownloadHttpClient.client
        val other = NetworkClients.newBuilder().readTimeout(1, TimeUnit.SECONDS).build()

        assertSame(download.connectionPool, other.connectionPool)
        assertSame(download.dispatcher, other.dispatcher)
        assertSame(download.proxySelector, other.proxySelector)
    }

    @Test
    fun aClientKeepsItsOwnTimeouts() {
        val download: OkHttpClient = DownloadHttpClient.client
        val short: OkHttpClient = NetworkClients.newBuilder().readTimeout(2, TimeUnit.SECONDS).build()

        assertEquals(TimeUnit.MINUTES.toMillis(5), download.readTimeoutMillis.toLong())
        assertEquals(TimeUnit.SECONDS.toMillis(2), short.readTimeoutMillis.toLong())
        assertEquals(NetworkClients.shared().connectTimeoutMillis.toLong(), short.connectTimeoutMillis.toLong())
    }

}
