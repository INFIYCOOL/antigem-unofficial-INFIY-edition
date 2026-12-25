package ai.antigem.data.adb

import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.ServiceConnection
import android.content.pm.PackageManager
import android.net.Uri
import android.os.IBinder
import android.os.Parcel
import android.os.ParcelFileDescriptor
import android.util.Log
import ai.antigem.BuildConfig
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import moe.shizuku.server.IShizukuService
import rikka.shizuku.Shizuku
import java.io.ByteArrayInputStream
import java.io.InputStream
import java.io.OutputStream
import java.io.SequenceInputStream
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import kotlin.coroutines.resume

/**
 * Shizuku mode: commands run as the shell user (or root, when Shizuku was started with root) through Shizuku, with no
 * adb pairing. AntiGem asks Shizuku for permission once; then Shizuku starts [DeviceShellService] (from this APK) in a
 * process of its own, which runs the commands.
 *
 * Shizuku itself has to be running: without root it stops at every reboot and is started again in the Shizuku app.
 */
object ShizukuShell {
    private const val TAG = "ShizukuShell"
    const val PACKAGE = "moe.shizuku.privileged.api"
    private const val PERMISSION_REQUEST = 4320
    private const val USER_SERVICE_TIMEOUT_MS = 20_000L
    private const val USER_SERVICE_FALLBACK_TIMEOUT_MS = 8_000L
    const val DOWNLOAD_URL = "https://shizuku.rikka.app/download/"

    data class Status(
        /** The Shizuku app is installed. Not needed when another app (e.g. FolkPatch) runs a Shizuku service. */
        val installed: Boolean = false,
        /**
         * The Shizuku app is installed but frozen, disabled, suspended or hidden: Shizuku counts as off then, even when
         * a Shizuku server process still answers (a leftover one keeps running when the app is frozen).
         */
        val appOff: Boolean = false,
        /** Shizuku's service is running (its binder answers). */
        val running: Boolean = false,
        /** Shizuku older than v11: its API is not supported. */
        val tooOld: Boolean = false,
        val granted: Boolean = false,
        /** The user tapped Deny in Shizuku's permission dialog (cleared by the next request). */
        val denied: Boolean = false,
        /** 0 when Shizuku runs as root, 2000 as the shell user, -1 unknown. */
        val uid: Int = -1,
        val version: Int = 0
    ) {
        val ready: Boolean get() = running && !tooOld && granted
        val userLabel: String get() = when (uid) { 0 -> "root"; 2000 -> "shell"; -1 -> "unknown"; else -> "uid $uid" }
    }

    private val _status = MutableStateFlow(Status())
    val status: StateFlow<Status> = _status.asStateFlow()

    private lateinit var appContext: Context
    private val bindLock = Mutex()
    @Volatile private var service: IBinder? = null
    private var connection: ServiceConnection? = null
    /**
     * True once Shizuku's UserService starter failed for this Shizuku session and [IShizukuService.newProcess] worked
     * instead (e.g. Transsion OS + Shizuku 13.6.0 / Shizako, where ServiceStarter crashes in LoadedApk.makeApplication).
     * Reset when Shizuku disconnects or stops.
     */
    @Volatile private var useRemoteProcess = false
    val usingRemoteProcess: Boolean get() = useRemoteProcess

    fun init(context: Context) {
        if (::appContext.isInitialized) return
        appContext = context.applicationContext
        runCatching {
            // Shizuku hands its binder to the app's ShizukuProvider when either of them starts
            Shizuku.addBinderReceivedListenerSticky { refresh() }
            Shizuku.addBinderDeadListener {
                service = null
                vscreenService = null
                useRemoteProcess = false
                refresh()
            }
            Shizuku.addRequestPermissionResultListener { requestCode, result ->
                if (requestCode == PERMISSION_REQUEST) refresh(denied = result != PackageManager.PERMISSION_GRANTED)
            }
        }.onFailure { Log.w(TAG, "Shizuku listeners: ${it.message}") }
        refresh()
    }

    fun isInstalled(context: Context = appContext): Boolean =
        runCatching { Shizuku.pingBinder() }.getOrDefault(false) || appState(context) != AppState.MISSING

    fun getPackageName(context: Context = appContext): String? =
        shizukuPermission(context)?.packageName

    private fun shizukuPermission(context: Context) =
        sequenceOf("rikka.shizuku.permission.API_V23", "com.krishna.omnishizuku.permission.API_V23")
            .mapNotNull { permission -> runCatching { context.packageManager.getPermissionInfo(permission, 0) }.getOrNull() }
            .firstOrNull()

    private enum class AppState { MISSING, OFF, ON }

    /** Whether the Shizuku app is installed for this user, and turned on (not frozen, disabled, suspended or hidden). */
    @Suppress("DEPRECATION")
    private fun appState(context: Context): AppState {
        val pm = context.packageManager
        val pkg = getPackageName(context) ?: PACKAGE
        // hidden (frozen by "hide") apps are only found with MATCH_UNINSTALLED_PACKAGES
        val info = runCatching { pm.getApplicationInfo(pkg, PackageManager.MATCH_UNINSTALLED_PACKAGES) }.getOrNull() ?: return AppState.MISSING
        if (info.flags and android.content.pm.ApplicationInfo.FLAG_INSTALLED == 0) return AppState.MISSING
        val hidden = runCatching { pm.getApplicationInfo(pkg, 0) }.isFailure
        val setting = runCatching { pm.getApplicationEnabledSetting(pkg) }.getOrDefault(PackageManager.COMPONENT_ENABLED_STATE_DEFAULT)
        val disabled = !info.enabled || setting == PackageManager.COMPONENT_ENABLED_STATE_DISABLED ||
            setting == PackageManager.COMPONENT_ENABLED_STATE_DISABLED_USER || setting == PackageManager.COMPONENT_ENABLED_STATE_DISABLED_UNTIL_USED
        val suspended = info.flags and android.content.pm.ApplicationInfo.FLAG_SUSPENDED != 0
        return if (hidden || disabled || suspended) AppState.OFF else AppState.ON
    }

    fun refresh(denied: Boolean? = null) {
        if (!::appContext.isInitialized) return
        val app = appState(appContext)
        val appOff = app == AppState.OFF
        if (appOff && !_status.value.appOff) {
            // turned off while our helpers run: stop them too
            stopHelper()
            stopVScreenHelper()
            useRemoteProcess = false
        }
        val running = !appOff && runCatching { Shizuku.pingBinder() }.getOrDefault(false)
        if (!running) useRemoteProcess = false
        val tooOld = running && runCatching { Shizuku.isPreV11() }.getOrDefault(false)
        val usable = running && !tooOld
        val granted = usable && runCatching { Shizuku.checkSelfPermission() == PackageManager.PERMISSION_GRANTED }.getOrDefault(false)
        _status.value = Status(
            installed = running || app != AppState.MISSING,
            appOff = appOff,
            running = running,
            tooOld = tooOld,
            granted = granted,
            denied = !granted && (denied ?: _status.value.denied),
            uid = if (usable) runCatching { Shizuku.getUid() }.getOrDefault(-1) else -1,
            version = if (usable) runCatching { Shizuku.getVersion() }.getOrDefault(0) else 0
        )
    }

    /** Shows Shizuku's permission dialog. False when Shizuku isn't running (nothing to ask). */
    fun requestPermission(): Boolean {
        refresh(denied = false)
        val s = _status.value
        if (!s.running || s.tooOld) return false
        if (s.granted) return true
        return runCatching { Shizuku.requestPermission(PERMISSION_REQUEST); true }
            .onFailure { Log.w(TAG, "requestPermission: ${it.message}") }.getOrDefault(false)
    }

    /** Opens the Shizuku app; its App info when it is turned off (to turn it on), its download page when it isn't installed. */
    fun openShizuku(context: Context) {
        val targetPackage = getPackageName(context) ?: PACKAGE
        val intent = when (appState(context)) {
            AppState.ON -> context.packageManager.getLaunchIntentForPackage(targetPackage)
            AppState.OFF -> Intent(android.provider.Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", targetPackage, null))
            AppState.MISSING -> null
        } ?: Intent(Intent.ACTION_VIEW, Uri.parse(DOWNLOAD_URL))
        runCatching { context.startActivity(intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) }
    }

    /** Why commands can't run through Shizuku now, or null when they can. */
    fun notReadyMessage(): String? {
        refresh()
        val s = _status.value
        // the service counts, not the app: root managers like FolkPatch run their own Shizuku service without the
        // Shizuku app, so a missing app only matters when no service answers either
        return when {
            s.appOff -> "The Shizuku app is frozen or turned off. Ask the user to turn it back on (unfreeze it) and start Shizuku, or to pick ADB or Root in AntiGem → Settings → ADB Connect."
            !s.running && !s.installed -> "No Shizuku service found. Install Shizuku (${DOWNLOAD_URL}) and start it, or turn on the Shizuku service of the root manager (e.g. FolkPatch); then allow AntiGem in AntiGem → Settings → ADB Connect → Shizuku."
            !s.running -> "Shizuku is not running. Open the Shizuku app and start it (after every reboot unless the phone is rooted)."
            s.tooOld -> "This Shizuku is too old (before v11). Update Shizuku."
            !s.granted && !s.installed -> "AntiGem has no Shizuku permission yet. Open AntiGem → Settings → ADB Connect → Shizuku and tap Allow AntiGem; if no dialog appears, allow AntiGem in the authorized apps list of the app that runs the Shizuku service (e.g. FolkPatch)."
            !s.granted -> "AntiGem has no Shizuku permission yet. Open AntiGem → Settings → ADB Connect → Shizuku and tap Grant."
            else -> null
        }
    }

    // ---------------- the helper service ----------------

    private fun serviceArgs(): Shizuku.UserServiceArgs = userServiceArgs(DeviceShellService::class.java.name, "device_shell")

    private fun userServiceArgs(className: String, tag: String): Shizuku.UserServiceArgs {
        // a new APK (update or debug install) must replace a helper still running the old code
        val updated = runCatching { appContext.packageManager.getPackageInfo(appContext.packageName, 0).lastUpdateTime }.getOrDefault(0L)
        return Shizuku.UserServiceArgs(ComponentName(appContext.packageName, className))
            .tag(tag)
            .processNameSuffix(tag)
            .daemon(false)
            .debuggable(BuildConfig.DEBUG)
            .version(((updated / 1000) % Int.MAX_VALUE).toInt())
    }

    /** The running helper, started (and waited for) when needed. */
    private suspend fun helper(): IBinder = bindLock.withLock {
        notReadyMessage()?.let { throw IllegalStateException(it) }
        service?.takeIf { it.pingBinder() }?.let { return it }
        bindUserService(serviceArgs(), "AntiGem's helper", { connection = it }, { service = it }, onTimeout = { stopHelper() })
    }

    /**
     * Binds a user service of this APK through Shizuku and waits ([timeoutMs]) for its binder. [onConnection] gets the
     * connection (for unbinding), [onService] the binder and null when it disconnects.
     */
    private suspend fun bindUserService(
        args: Shizuku.UserServiceArgs,
        what: String,
        onConnection: (ServiceConnection) -> Unit,
        onService: (IBinder?) -> Unit,
        timeoutMs: Long = USER_SERVICE_TIMEOUT_MS,
        onTimeout: () -> Unit = {}
    ): IBinder {
        notReadyMessage()?.let { throw IllegalStateException(it) }
        val abandoned = AtomicBoolean(false)
        val binder = try {
            withTimeoutOrNull(timeoutMs) {
                suspendCancellableCoroutine<IBinder> { cont ->
                    val conn = object : ServiceConnection {
                        override fun onServiceConnected(name: ComponentName?, binder: IBinder?) {
                            if (abandoned.get() || binder == null || !binder.pingBinder()) return
                            onService(binder)
                            if (cont.isActive) cont.resume(binder)
                        }
                        override fun onServiceDisconnected(name: ComponentName?) {
                            if (!abandoned.get()) onService(null)
                        }
                    }
                    onConnection(conn)
                    // Shizuku delivers the connection on the main thread; binding from it too keeps the order simple
                    android.os.Handler(android.os.Looper.getMainLooper()).post {
                        if (abandoned.get()) return@post
                        runCatching { Shizuku.bindUserService(args, conn) }
                            .onFailure { e ->
                                abandoned.set(true)
                                if (cont.isActive) cont.resumeWith(Result.failure(IllegalStateException("Shizuku: ${e.message}")))
                            }
                    }
                }
            }
        } catch (e: CancellationException) {
            abandoned.set(true)
            onTimeout()
            throw e
        }
        if (binder == null) {
            abandoned.set(true)
            onTimeout()
            throw IllegalStateException("Shizuku didn't start $what within ${timeoutMs / 1000} seconds. Restart Shizuku and try again.")
        }
        return binder
    }

    // ---------------- the virtual screen helper (docs/vscreen) ----------------

    private val vscreenLock = Mutex()
    @Volatile private var vscreenService: IBinder? = null
    private var vscreenConnection: ServiceConnection? = null

    private fun vscreenArgs() = userServiceArgs(ai.antigem.data.vscreen.VScreenService::class.java.name, "vscreen")

    /** Starts the virtual screen helper ([ai.antigem.data.vscreen.VScreenService]) through Shizuku. */
    suspend fun bindVScreenHelper(): IBinder = vscreenLock.withLock {
        notReadyMessage()?.let { throw IllegalStateException(it) }
        vscreenService?.takeIf { it.pingBinder() }?.let { return it }
        val timeoutMs = if (remoteService() != null) USER_SERVICE_FALLBACK_TIMEOUT_MS else USER_SERVICE_TIMEOUT_MS
        bindUserService(
            vscreenArgs(),
            "the virtual screen helper",
            { vscreenConnection = it },
            { vscreenService = it },
            timeoutMs,
            onTimeout = { stopVScreenHelper() }
        )
    }

    /** Stops the virtual screen helper's process (Shizuku asks it to destroy itself). */
    fun stopVScreenHelper() {
        val conn = vscreenConnection ?: return
        vscreenConnection = null
        vscreenService = null
        runCatching { Shizuku.unbindUserService(vscreenArgs(), conn, true) }
    }

    /** Stops the helper process (it is started again by the next command). */
    fun stopHelper() {
        val conn = connection ?: return
        connection = null
        service = null
        runCatching { Shizuku.unbindUserService(serviceArgs(), conn, true) }
    }

    // ---------------- direct remote process fallback (IShizukuService.newProcess) ----------------

    private fun remoteService(): IShizukuService? =
        Shizuku.getBinder()?.takeIf { it.pingBinder() }?.let { IShizukuService.Stub.asInterface(it) }

    /**
     * Checks whether this Shizuku service supports [IShizukuService.newProcess] and switches the current session to it.
     * Used by [ai.antigem.data.vscreen.VScreen] when Shizuku's UserService starter fails, so launching `VScreenMain`
     * over shell doesn't wait for a second UserService timeout.
     */
    internal suspend fun enableRemoteProcessIfSupported(): Boolean = withContext(Dispatchers.IO) {
        if (useRemoteProcess) return@withContext true
        val ok = runCatching {
            val srv = remoteService() ?: return@runCatching false
            val remote = srv.newProcess(arrayOf("/system/bin/sh", "-c", ":"), null, null) ?: return@runCatching false
            try {
                remote.waitForTimeout(5_000L, "MILLISECONDS") && remote.exitValue() == 0
            } finally {
                runCatching { remote.destroy() }
            }
        }.getOrDefault(false)
        if (ok) {
            Log.w(TAG, "UserService failed; falling back to Shizuku remote process")
            useRemoteProcess = true
        }
        ok
    }

    /**
     * Runs `sh -c [script]` directly through Shizuku's [IShizukuService.newProcess], bypassing `UserService`.
     */
    private fun startRemoteProcess(script: String): DeviceAccess.RunningCommand {
        val srv = remoteService() ?: throw IllegalStateException("Shizuku is not running.")
        // Outer sh prints its pid and merges stderr into stdout before exec'ing the inner sh with the script:
        // that keeps the same pid (for kill), routes syntax errors in [script] to stdout, and leaves $1/$@ clean.
        val remote = srv.newProcess(
            arrayOf("/system/bin/sh", "-c", "echo \$\$; exec 2>&1; exec /system/bin/sh -c -- \"\$1\"", "_", script),
            null,
            null
        ) ?: throw IllegalStateException("Shizuku remote process is not available.")
        val inPfd = try {
            remote.getOutputStream() ?: throw IllegalStateException("Shizuku remote process returned no stdin pipe")
        } catch (e: Exception) {
            runCatching { remote.destroy() }
            throw e
        }
        val outPfd = try {
            remote.getInputStream() ?: throw IllegalStateException("Shizuku remote process returned no stdout pipe")
        } catch (e: Exception) {
            runCatching { inPfd.close() }
            runCatching { remote.destroy() }
            throw e
        }
        val stdin: OutputStream = ParcelFileDescriptor.AutoCloseOutputStream(inPfd)
        val raw: InputStream = ParcelFileDescriptor.AutoCloseInputStream(outPfd)
        val pid = AtomicInteger(-1)
        val out = object : InputStream() {
            private var stream: InputStream? = null
            private fun s(): InputStream = stream ?: run {
                val first = DeviceShellService.readFirstLine(raw)
                val n = first.trim().toIntOrNull()
                if (n != null) pid.set(n)
                val head = if (n == null && first.isNotEmpty()) (first + "\n").toByteArray() else ByteArray(0)
                SequenceInputStream(ByteArrayInputStream(head), raw).also { stream = it }
            }
            override fun read(): Int = s().read()
            override fun read(b: ByteArray, off: Int, len: Int): Int = s().read(b, off, len)
            override fun close() = raw.close()
        }
        return object : DeviceAccess.RunningCommand {
            override val input: OutputStream = stdin
            override val output: InputStream = out
            override fun waitFor(): Int = runCatching { remote.waitFor() }.getOrDefault(-1)
            override fun kill() {
                val p = pid.get()
                if (p > 0) runCatching {
                    remoteService()?.newProcess(
                        arrayOf("/system/bin/sh", "-c", "pkill -9 -P $p; kill -9 $p"),
                        null,
                        null
                    )?.let { killer ->
                        runCatching { killer.waitForTimeout(5_000L, "MILLISECONDS") }
                        runCatching { killer.destroy() }
                    }
                }
                runCatching { remote.destroy() }
            }
        }
    }

    /** The user the helper runs as (2000 shell, 0 root), asked from the helper itself. */
    suspend fun helperUid(): Int = withContext(Dispatchers.IO) {
        if (useRemoteProcess) {
            notReadyMessage()?.let { throw IllegalStateException(it) }
            return@withContext runCatching { Shizuku.getUid() }.getOrDefault(-1)
        }
        val b = helper()
        val data = Parcel.obtain()
        val reply = Parcel.obtain()
        try {
            data.writeInterfaceToken(DeviceShellService.DESCRIPTOR)
            b.transact(DeviceShellService.TRANSACTION_PING, data, reply, 0)
            reply.readException()
            reply.readInt()
        } finally {
            data.recycle(); reply.recycle()
        }
    }

    /** Starts `sh -c [script]` in the helper, or via Shizuku's remote process API if the UserService starter fails. */
    suspend fun start(script: String): DeviceAccess.RunningCommand = withContext(Dispatchers.IO) {
        if (useRemoteProcess) {
            notReadyMessage()?.let { throw IllegalStateException(it) }
            return@withContext startRemoteProcess(script)
        }
        var fallbackCommand: DeviceAccess.RunningCommand? = null
        val b = bindLock.withLock {
            if (useRemoteProcess) return@withLock null
            notReadyMessage()?.let { throw IllegalStateException(it) }
            service?.takeIf { it.pingBinder() }?.let { return@withLock it }
            val hasRemote = remoteService() != null
            val timeoutMs = if (hasRemote) USER_SERVICE_FALLBACK_TIMEOUT_MS else USER_SERVICE_TIMEOUT_MS
            try {
                bindUserService(
                    serviceArgs(),
                    "AntiGem's helper",
                    { connection = it },
                    { service = it },
                    timeoutMs,
                    onTimeout = { stopHelper() }
                )
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                stopHelper()
                if (!hasRemote) throw e
                // Transsion OS + Shizuku 13.6.0 / Shizako crashes inside Shizuku's ServiceStarter
                // (LoadedApk.makeApplication NPE, RikkaApps/Shizuku#2048) before DeviceShellService loads.
                // Fall back to IShizukuService.newProcess when the server supports it.
                fallbackCommand = runCatching { startRemoteProcess(script) }.getOrNull()
                if (fallbackCommand != null) {
                    Log.w(TAG, "UserService failed (${e.message}); falling back to Shizuku remote process")
                    useRemoteProcess = true
                    null
                } else {
                    throw e
                }
            }
        }
        fallbackCommand?.let { return@withContext it }
        if (b == null) {
            notReadyMessage()?.let { throw IllegalStateException(it) }
            return@withContext startRemoteProcess(script)
        }
        startViaHelper(b, script)
    }

    private fun startViaHelper(b: IBinder, script: String): DeviceAccess.RunningCommand {
        val data = Parcel.obtain()
        val reply = Parcel.obtain()
        val (id, fds) = try {
            data.writeInterfaceToken(DeviceShellService.DESCRIPTOR)
            data.writeString(script)
            b.transact(DeviceShellService.TRANSACTION_RUN, data, reply, 0)
            reply.readException()
            val id = reply.readInt()
            id to (reply.createTypedArray(ParcelFileDescriptor.CREATOR) ?: throw IllegalStateException("The Shizuku helper returned no pipes"))
        } finally {
            data.recycle(); reply.recycle()
        }
        val status = ParcelFileDescriptor.AutoCloseInputStream(fds[2])
        return object : DeviceAccess.RunningCommand {
            override val input: OutputStream = ParcelFileDescriptor.AutoCloseOutputStream(fds[0])
            override val output: InputStream = ParcelFileDescriptor.AutoCloseInputStream(fds[1])
            override fun waitFor(): Int = status.use { it.bufferedReader().readLine()?.trim()?.toIntOrNull() ?: -1 }
            override fun kill() {
                val d = Parcel.obtain()
                val r = Parcel.obtain()
                try {
                    d.writeInterfaceToken(DeviceShellService.DESCRIPTOR)
                    d.writeInt(id)
                    b.transact(DeviceShellService.TRANSACTION_KILL, d, r, 0)
                } catch (_: Exception) {
                } finally {
                    d.recycle(); r.recycle()
                }
            }
        }
    }
}
