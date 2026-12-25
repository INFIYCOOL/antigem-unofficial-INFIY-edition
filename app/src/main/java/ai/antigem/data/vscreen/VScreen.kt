package ai.antigem.data.vscreen

import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.ColorSpace
import android.graphics.Matrix
import android.graphics.PixelFormat
import android.hardware.HardwareBuffer
import android.hardware.display.DisplayManager
import android.media.Image
import android.media.ImageReader
import android.os.Binder
import android.os.Build
import android.os.Handler
import android.os.HandlerThread
import android.os.IBinder
import android.os.Looper
import android.os.Parcel
import android.os.Process
import android.util.DisplayMetrics
import android.util.Log
import androidx.annotation.RequiresApi
import ai.antigem.data.adb.DeviceAccess
import ai.antigem.data.adb.ShizukuShell
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import java.util.UUID
import java.util.concurrent.CopyOnWriteArraySet
import java.util.concurrent.Executors
import kotlin.math.roundToInt

/**
 * The virtual screen (docs/vscreen): a second, invisible Android display where the AI opens and drives apps while
 * the user keeps using their own screen. This is the app side: settings, start/stop, the binder client of the helper
 * ([VScreenService], which runs as shell or root through the access mode picked in Settings → ADB Connect), the
 * ImageReader that receives the display's frames, the idle stop and the ongoing notification.
 *
 * Nothing runs while it is off: no helper process, no ImageReader, no thread.
 */
object VScreen {
    private const val TAG = "VScreen"
    private const val PREFS = "vscreen"
    const val MIN_SDK = Build.VERSION_CODES.R

    enum class Size(val key: String, val factor: Float) {
        LIGHT("light", 0.5f), BALANCED("balanced", 0.75f), SHARP("sharp", 1f);
        companion object { fun of(key: String?) = entries.firstOrNull { it.key == key } }
    }

    enum class Phase { OFF, STARTING, RUNNING }

    data class State(
        val phase: Phase = Phase.OFF,
        val displayId: Int = -1,
        val width: Int = 0,
        val height: Int = 0,
        val dpi: Int = 0,
        /** Display rotation (Surface.ROTATION_*): a landscape app turns the display. */
        val rotation: Int = 0,
        val trusted: Boolean = false,
        val imeHidden: Boolean = false,
        val mode: DeviceAccess.Mode? = null,
        /** The helper's user: 0 root, 2000 shell. */
        val helperUid: Int = -1,
        /** Why the last start failed or why it stopped by itself. */
        val message: String? = null
    ) {
        val running get() = phase == Phase.RUNNING
        /** Size as the apps on it see it (width and height swap while rotated). */
        val logicalWidth get() = if (rotation % 2 == 1) height else width
        val logicalHeight get() = if (rotation % 2 == 1) width else height
    }

    class Task(val taskId: Int, val displayId: Int, val pkg: String, val activity: String, val visible: Boolean)

    private val _state = MutableStateFlow(State())
    val state: StateFlow<State> = _state.asStateFlow()

    /** At least one preview is on screen (pauses the idle timeout). */
    private val visiblePreviews = mutableSetOf<Any>()
    private val _previewVisible = MutableStateFlow(false)
    val previewVisible: StateFlow<Boolean> = _previewVisible.asStateFlow()

    /** Last time a tool (or the preview) used the virtual screen. */
    @Volatile var lastUsedAt = 0L
        private set
    /** Last time the AI used it (the preview's "AI active" dot). */
    @Volatile var aiUsedAt = 0L
        private set

    private lateinit var appContext: Context
    private val prefs get() = appContext.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
    private val startLock = Mutex()

    @Volatile private var helper: IBinder? = null
    @Volatile private var helperViaShizukuUserService = false
    /** Linked to death by the helper: when AntiGem dies, the helper releases the display and exits. */
    private val appToken = Binder()
    @Volatile private var pending: Pair<String, CompletableDeferred<IBinder>>? = null
    private var idleJob: Job? = null
    private var displayListener: DisplayManager.DisplayListener? = null

    // frames
    private var reader: ImageReader? = null
    private var frameThread: HandlerThread? = null
    private val frameLock = Any()
    private var latest: Image? = null
    /** The frame before [latest]: the preview may still be drawing it. */
    private var previous: Image? = null
    @Volatile var frameCount = 0L
        private set
    private val frameListeners = CopyOnWriteArraySet<() -> Unit>()
    /** Preview touches and keys, in order, off the main thread. */
    private val inputExecutor = Executors.newSingleThreadExecutor { r -> Thread(r, "vscreen-input").apply { isDaemon = true } }

    fun init(context: Context) {
        if (::appContext.isInitialized) return
        appContext = context.applicationContext
    }

    // ---------------- settings ----------------

    fun isSupported(): Boolean = Build.VERSION.SDK_INT >= MIN_SDK

    /** The user turned it on (Settings → Android Automation) on Android 11+. */
    fun isEnabled(context: Context): Boolean {
        init(context)
        return isSupported() && prefs.getBoolean("enabled", false)
    }

    fun setEnabled(context: Context, on: Boolean) {
        init(context)
        prefs.edit().putBoolean("enabled", on).apply()
        if (!on) scope.launch { stop() }
    }

    fun size(context: Context): Size {
        init(context)
        return Size.of(prefs.getString("size", null)) ?: Size.BALANCED
    }

    fun setSize(context: Context, size: Size) {
        init(context)
        prefs.edit().putString("size", size.key).apply()
    }

    /** Minutes without use before it stops by itself; 0 = never. */
    fun idleMinutes(context: Context): Int {
        init(context)
        return prefs.getInt("idle_minutes", 10)
    }

    fun setIdleMinutes(context: Context, minutes: Int) {
        init(context)
        prefs.edit().putInt("idle_minutes", minutes).apply()
    }

    /** The display size for [size]: the phone's pixels and density times the factor, so apps lay out the same in dp. */
    fun pixelsFor(context: Context, size: Size): Triple<Int, Int, Int> {
        val metrics = DisplayMetrics()
        val display = context.getSystemService(DisplayManager::class.java).getDisplay(android.view.Display.DEFAULT_DISPLAY)
        @Suppress("DEPRECATION")
        display.getRealMetrics(metrics)
        // the phone's natural (portrait) size, also when it is held sideways now
        val w = minOf(metrics.widthPixels, metrics.heightPixels)
        val h = maxOf(metrics.widthPixels, metrics.heightPixels)
        fun even(v: Float) = (v.roundToInt() / 2 * 2).coerceAtLeast(2)
        return Triple(even(w * size.factor), even(h * size.factor), (metrics.densityDpi * size.factor).roundToInt().coerceAtLeast(72))
    }

    @Synchronized
    fun setPreviewVisible(owner: Any, visible: Boolean) {
        val changed = if (visible) visiblePreviews.add(owner) else visiblePreviews.remove(owner)
        if (changed) {
            markUsed(ai = false)
            _previewVisible.value = visiblePreviews.isNotEmpty()
        }
    }

    /** A tool call used it ([ai] = the AI, not the user's preview). */
    fun markUsed(ai: Boolean = true) {
        val now = System.currentTimeMillis()
        lastUsedAt = now
        if (ai) aiUsedAt = now
    }

    // ---------------- start / stop ----------------

    /** Starts the virtual screen when it is off ([size] or the one picked in Settings); the running state, or why it can't run. */
    suspend fun ensureRunning(context: Context, size: Size? = null): Result<State> {
        init(context)
        _state.value.takeIf { it.running && helper?.pingBinder() == true }?.let { return Result.success(it) }
        if (!isSupported()) return Result.failure(IllegalStateException("The virtual screen needs Android 11+."))
        return startLock.withLock {
            _state.value.takeIf { it.running && helper?.pingBinder() == true }?.let { return@withLock Result.success(it) }
            if (_state.value.running) cleanUp(null)
            runCatching { start(context, size ?: size(context)) }.onFailure { e ->
                Log.w(TAG, "start failed", e)
                cleanUp(e.message ?: e.javaClass.simpleName)
            }
        }
    }

    private suspend fun start(context: Context, size: Size): State {
        val mode = DeviceAccess.mode.value
        DeviceAccess.notReadyMessage(mode)?.let {
            throw IllegalStateException("$it The virtual screen needs shell access (ADB, Shizuku or root).")
        }
        _state.value = State(Phase.STARTING, mode = mode)
        val binder = startHelper(mode)
        helper = binder
        binder.linkToDeath({ onHelperDied() }, 0)
        val (uid, _) = call(binder, VScreenService.TRANSACTION_INIT, { it.writeStrongBinder(appToken) }) { it.readInt() to it.readInt() }

        val (w, h, dpi) = pixelsFor(context, size)
        val surface = openReader(w, h)
        val (displayId, trusted, imeHidden) = call(binder, VScreenService.TRANSACTION_CREATE, {
            it.writeInt(w); it.writeInt(h); it.writeInt(dpi)
            surface.writeToParcel(it, 0)
        }) { p ->
            val id = p.readInt()
            p.readInt() // flags
            val trusted = p.readInt() != 0
            Triple(id, trusted, p.readInt() != 0)
        }
        val running = State(Phase.RUNNING, displayId, w, h, dpi, rotationOf(displayId), trusted, imeHidden, mode, uid)
        _state.value = running
        markUsed(ai = false)
        watchDisplay(displayId)
        startIdleWatch()
        VScreenNotice.update(appContext)
        Log.i(TAG, "running: display $displayId ${w}x$h/$dpi trusted=$trusted ime_hidden=$imeHidden via ${mode.label} (uid $uid)")
        return running
    }

    /** Stops the virtual screen: apps on it are closed with it. */
    suspend fun stop(message: String? = null) {
        startLock.withLock { cleanUp(message) }
    }

    private suspend fun cleanUp(message: String?) = withContext(Dispatchers.IO) {
        val b = helper
        val viaShizukuUserService = helperViaShizukuUserService
        helper = null
        helperViaShizukuUserService = false
        idleJob?.cancel(); idleJob = null
        unwatchDisplay()
        if (b != null) {
            runCatching { call(b, VScreenService.TRANSACTION_RELEASE) {} }
            if (viaShizukuUserService) ShizukuShell.stopVScreenHelper()
            else runCatching { call(b, VScreenService.TRANSACTION_EXIT) {} }
        }
        closeReader()
        _state.value = State(message = message)
        if (::appContext.isInitialized) VScreenNotice.update(appContext)
    }

    private fun onHelperDied() {
        if (helper == null) return
        Log.w(TAG, "helper died")
        scope.launch {
            stop("The virtual screen stopped (its helper ended: Shizuku, ADB or root access stopped). Apps that were on it are closed.")
        }
    }

    private suspend fun startHelper(mode: DeviceAccess.Mode): IBinder = when (mode) {
        DeviceAccess.Mode.SHIZUKU -> {
            if (ShizukuShell.usingRemoteProcess) {
                helperViaShizukuUserService = false
                startByCommand(mode)
            } else {
                try {
                    ShizukuShell.bindVScreenHelper().also { helperViaShizukuUserService = true }
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    // On ROMs where Shizuku's UserService starter crashes (e.g. Transsion OS + Shizuku 13.6.0),
                    // launch VScreenMain via app_process through Shizuku's remote process fallback instead.
                    if (!ShizukuShell.enableRemoteProcessIfSupported()) throw e
                    Log.w(TAG, "Shizuku user service failed (${e.message}); starting virtual screen via app_process")
                    helperViaShizukuUserService = false
                    startByCommand(mode)
                }
            }
        }
        DeviceAccess.Mode.ADB, DeviceAccess.Mode.ROOT -> {
            helperViaShizukuUserService = false
            startByCommand(mode)
        }
    }

    /** ADB / root: starts [VScreenMain] with app_process from this APK; it hands its binder to [VScreenBinderProvider]. */
    private suspend fun startByCommand(mode: DeviceAccess.Mode): IBinder {
        val token = UUID.randomUUID().toString().replace("-", "")
        val deferred = CompletableDeferred<IBinder>()
        pending = token to deferred
        try {
            val apk = appContext.applicationInfo.sourceDir
            val uid = Process.myUid()
            val command = "CLASSPATH=${DeviceAccess.quote(apk)} setsid app_process /system/bin --nice-name=antigem_vscreen " +
                "${VScreenMain::class.java.name} ${VScreenBinderProvider.authority(appContext.packageName)} $token ${uid / 100_000} $uid " +
                "</dev/null >/dev/null 2>&1 &"
            val result = DeviceAccess.shell(command, 30, mode)
            if (result.exitCode != 0) throw IllegalStateException("Couldn't start the virtual screen helper through ${mode.label}: ${result.output.trim().take(300)}")
            return withTimeoutOrNull(15_000) { deferred.await() }
                ?: throw IllegalStateException("The virtual screen helper didn't start within 15 seconds (through ${mode.label}).")
        } finally {
            pending = null
        }
    }

    /** From [VScreenBinderProvider]: the helper started by [startByCommand] hands over its binder. */
    fun onHelperBinder(token: String, binder: IBinder): Boolean {
        val p = pending ?: return false
        if (token.isEmpty() || p.first != token) return false
        pending = null
        return p.second.complete(binder)
    }

    private fun startIdleWatch() {
        idleJob?.cancel()
        idleJob = scope.launch {
            while (isActive) {
                delay(30_000)
                val minutes = idleMinutes(appContext)
                if (minutes <= 0 || _previewVisible.value) continue
                if (System.currentTimeMillis() - lastUsedAt > minutes * 60_000L) {
                    Log.i(TAG, "idle for $minutes min: stopping")
                    stop("Stopped after $minutes minutes without use.")
                    break
                }
            }
        }
    }

    // ---------------- display changes (rotation, removal) ----------------

    private fun rotationOf(displayId: Int): Int =
        appContext.getSystemService(DisplayManager::class.java).getDisplay(displayId)?.rotation ?: 0

    private fun watchDisplay(displayId: Int) {
        val dm = appContext.getSystemService(DisplayManager::class.java)
        val listener = object : DisplayManager.DisplayListener {
            override fun onDisplayAdded(id: Int) {}
            override fun onDisplayRemoved(id: Int) {
                if (id == displayId && _state.value.displayId == id) scope.launch { stop("The virtual screen was removed by Android.") }
            }
            override fun onDisplayChanged(id: Int) {
                if (id != displayId) return
                val r = rotationOf(id)
                _state.value.takeIf { it.displayId == id && it.rotation != r }?.let {
                    _state.value = it.copy(rotation = r)
                    frameListeners.forEach { l -> l() }
                }
            }
        }
        displayListener = listener
        dm.registerDisplayListener(listener, Handler(Looper.getMainLooper()))
    }

    private fun unwatchDisplay() {
        displayListener?.let { runCatching { appContext.getSystemService(DisplayManager::class.java).unregisterDisplayListener(it) } }
        displayListener = null
    }

    // ---------------- frames ----------------

    private fun openReader(w: Int, h: Int): android.view.Surface {
        closeReader()
        val thread = HandlerThread("vscreen-frames").apply { start() }
        frameThread = thread
        val r = try {
            ImageReader.newInstance(w, h, PixelFormat.RGBA_8888, 4, HardwareBuffer.USAGE_CPU_READ_OFTEN or HardwareBuffer.USAGE_GPU_SAMPLED_IMAGE)
        } catch (e: Exception) {
            Log.w(TAG, "ImageReader with GPU usage failed, plain one: ${e.message}")
            ImageReader.newInstance(w, h, PixelFormat.RGBA_8888, 4)
        }
        r.setOnImageAvailableListener({ ir ->
            val img = runCatching { ir.acquireLatestImage() }.getOrNull() ?: return@setOnImageAvailableListener
            synchronized(frameLock) {
                previous?.close()
                previous = latest
                latest = img
                frameCount++
            }
            frameListeners.forEach { it() }
        }, Handler(thread.looper))
        reader = r
        return r.surface
    }

    private fun closeReader() {
        synchronized(frameLock) {
            runCatching { previous?.close() }
            runCatching { latest?.close() }
            previous = null
            latest = null
        }
        runCatching { reader?.close() }
        reader = null
        frameThread?.quitSafely()
        frameThread = null
    }

    fun addFrameListener(listener: () -> Unit) { frameListeners += listener }
    fun removeFrameListener(listener: () -> Unit) { frameListeners -= listener }

    /** Turns a frame (the display's buffer) upright: a rotated display draws its content turned in the buffer. */
    fun bufferToLogical(rotation: Int, w: Int, h: Int): Matrix = Matrix().apply {
        postRotate(-90f * rotation)
        when (rotation) {
            1 -> postTranslate(0f, w.toFloat())
            2 -> postTranslate(w.toFloat(), h.toFloat())
            3 -> postTranslate(h.toFloat(), 0f)
        }
    }

    /** The newest frame as a hardware bitmap, for drawing (no pixel copy), or null. */
    fun hardwareFrame(): Bitmap? = synchronized(frameLock) {
        val img = latest ?: return null
        runCatching {
            img.hardwareBuffer?.use { hb -> Bitmap.wrapHardwareBuffer(hb, ColorSpace.get(ColorSpace.Named.SRGB)) }
        }.getOrNull()
    }

    /** The newest frame upright in the display's (logical) pixels, as a normal bitmap; waits up to [waitMs] for a first frame. */
    suspend fun screenshot(waitMs: Long = 1_500): Bitmap? {
        val end = System.currentTimeMillis() + waitMs
        while (synchronized(frameLock) { latest == null } && System.currentTimeMillis() < end) delay(50)
        val raw = synchronized(frameLock) {
            val img = latest ?: return null
            runCatching {
                val plane = img.planes[0]
                val padded = plane.rowStride / plane.pixelStride
                val full = Bitmap.createBitmap(padded, img.height, Bitmap.Config.ARGB_8888)
                full.copyPixelsFromBuffer(plane.buffer.rewind())
                if (padded == img.width) full else Bitmap.createBitmap(full, 0, 0, img.width, img.height).also { full.recycle() }
            }.getOrElse {
                // no CPU access to this buffer: through the GPU
                img.hardwareBuffer?.use { hb -> Bitmap.wrapHardwareBuffer(hb, ColorSpace.get(ColorSpace.Named.SRGB)) }?.copy(Bitmap.Config.ARGB_8888, false)
            }
        } ?: return null
        val r = _state.value.rotation
        if (r == 0) return raw
        return Bitmap.createBitmap(raw, 0, 0, raw.width, raw.height, Matrix().apply { postRotate(-90f * r) }, false)
    }

    // ---------------- helper calls ----------------

    private inline fun <T> call(binder: IBinder, code: Int, write: (Parcel) -> Unit = {}, read: (Parcel) -> T): T {
        val data = Parcel.obtain()
        val reply = Parcel.obtain()
        try {
            data.writeInterfaceToken(VScreenService.DESCRIPTOR)
            write(data)
            binder.transact(code, data, reply, 0)
            reply.readException()
            return read(reply)
        } finally {
            data.recycle(); reply.recycle()
        }
    }

    private fun running(): Pair<IBinder, State> {
        val s = _state.value
        val b = helper
        if (!s.running || b == null) throw IllegalStateException("The virtual screen isn't running.")
        return b to s
    }

    /** Starts [intent] on the virtual screen; Android's start result (0 started, 2 brought to front, < 0 error). */
    suspend fun launch(intent: Intent): Int = withContext(Dispatchers.IO) {
        val (b, _) = running()
        call(b, VScreenService.TRANSACTION_LAUNCH, { it.writeInt(1); intent.writeToParcel(it, 0) }) { it.readInt() }
    }

    suspend fun swipe(x1: Float, y1: Float, x2: Float, y2: Float, durationMs: Long): Boolean = withContext(Dispatchers.IO) {
        val (b, _) = running()
        call(b, VScreenService.TRANSACTION_SWIPE, {
            it.writeFloat(x1); it.writeFloat(y1); it.writeFloat(x2); it.writeFloat(y2); it.writeLong(durationMs)
        }) { it.readInt() != 0 }
    }

    suspend fun tap(x: Float, y: Float, long: Boolean): Boolean = swipe(x, y, x, y, if (long) 700 else 50)

    suspend fun key(keyCode: Int, long: Boolean = false): Boolean = withContext(Dispatchers.IO) {
        val (b, _) = running()
        call(b, VScreenService.TRANSACTION_KEY, { it.writeInt(keyCode); it.writeInt(if (long) 1 else 0) }) { it.readInt() != 0 }
    }

    /** One touch event from the preview, in display pixels; queued so the order stays. */
    fun motionAsync(action: Int, x: Float, y: Float, downTime: Long) {
        inputExecutor.execute {
            runCatching {
                val (b, _) = running()
                call(b, VScreenService.TRANSACTION_MOTION, { it.writeInt(action); it.writeFloat(x); it.writeFloat(y); it.writeLong(downTime) }) { it.readInt() }
            }
        }
        markUsed(ai = false)
    }

    /** Running tasks of every screen, top first. */
    suspend fun tasks(): List<Task> = withContext(Dispatchers.IO) {
        val (b, _) = running()
        call(b, VScreenService.TRANSACTION_TASKS) { p ->
            List(p.readInt()) { Task(p.readInt(), p.readInt(), p.readString().orEmpty(), p.readString().orEmpty(), p.readInt() != 0) }
        }
    }

    suspend fun moveTask(taskId: Int, toDisplayId: Int): Boolean = withContext(Dispatchers.IO) {
        val (b, _) = running()
        call(b, VScreenService.TRANSACTION_MOVE, { it.writeInt(taskId); it.writeInt(toDisplayId) }) { it.readInt() != 0 }
    }

    /**
     * Before starting [pkg] on the virtual screen: when its task runs on another screen (the user's), move it over,
     * so nothing flashes up in front of the user. True when it was moved.
     */
    suspend fun pullOver(pkg: String): Boolean {
        val id = _state.value.displayId
        val task = runCatching { tasks() }.getOrDefault(emptyList()).firstOrNull { it.pkg == pkg && it.displayId != id && it.displayId >= 0 } ?: return false
        return moveTask(task.taskId, id)
    }

    /** After a start: [pkg]'s task is on the virtual screen (moved there if Android put it elsewhere). False = it refuses. */
    suspend fun keepOnVirtual(pkg: String): Boolean {
        val id = _state.value.displayId
        val task = runCatching { tasks() }.getOrDefault(emptyList()).firstOrNull { it.pkg == pkg } ?: return true
        if (task.displayId == id || task.displayId < 0) return true
        return moveTask(task.taskId, id)
    }

    /** Apps of AntiGem itself never go onto the virtual screen. */
    fun isOwnPackage(pkg: String?): Boolean = pkg != null && (pkg.startsWith("ai.antigem") || pkg.startsWith("ai.antidev") ||
        (::appContext.isInitialized && pkg.startsWith(appContext.packageName)))
}
