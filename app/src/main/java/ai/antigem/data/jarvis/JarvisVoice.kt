package ai.antigem.data.jarvis

import android.content.Context
import android.media.AudioAttributes
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.media.MediaPlayer
import android.media.PlaybackParams
import android.os.Build
import android.speech.tts.TextToSpeech
import android.speech.tts.UtteranceProgressListener
import android.util.Base64
import android.util.Log
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.util.Locale
import java.util.concurrent.TimeUnit
import kotlin.coroutines.resume
import kotlin.math.abs
import kotlin.math.sin
import ai.antigem.i18n.L

/**
 * Jarvis' voice: queues what is to be said and plays it with the device's text-to-speech or an online voice
 * (Google Cloud Text-to-Speech, or any OpenAI-compatible speech API). A failing online voice falls back to the device.
 */
object JarvisVoice {
    private const val TAG = "JarvisVoice"
    /** Longest piece handed to a voice engine at once (the device engine refuses more than about 4000). */
    private const val CHUNK = 2500

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
    private lateinit var app: Context
    private var inited = false

    private val _speaking = MutableStateFlow(false)
    val speaking: StateFlow<Boolean> = _speaking.asStateFlow()

    private val _level = MutableStateFlow(0f)
    /** 0..1, a lively pulse while speaking (the speech engines do not expose the real signal). */
    val level: StateFlow<Float> = _level.asStateFlow()

    private val _lastSpoken = MutableStateFlow("")
    val lastSpoken: StateFlow<String> = _lastSpoken.asStateFlow()

    private val _lastError = MutableStateFlow<String?>(null)
    val lastError: StateFlow<String?> = _lastError.asStateFlow()

    private class Utterance(val text: String, val done: CompletableDeferred<Unit>)

    private val queue = Channel<Utterance>(Channel.UNLIMITED)
    private var consumer: Job? = null
    private val pending = java.util.concurrent.atomic.AtomicInteger(0)
    private var pulse: Job? = null
    @Volatile private var current: Job? = null

    private val http = OkHttpClient.Builder()
        .callTimeout(15, TimeUnit.SECONDS)
        .readTimeout(15, TimeUnit.SECONDS)
        .build()

    // ---- Android TTS
    private var tts: TextToSpeech? = null
    private var ttsReady: CompletableDeferred<Boolean>? = null
    private val ttsWaiters = HashMap<String, CompletableDeferred<Unit>>()

    private var player: MediaPlayer? = null
    private var focusRequest: AudioFocusRequest? = null

    fun init(context: Context) {
        if (inited) return
        inited = true
        app = context.applicationContext
        consumer = scope.launch {
            for (u in queue) {
                try {
                    _speaking.value = true
                    startPulse()
                    val job = launch { playOne(u.text) }
                    current = job
                    job.join()
                } catch (e: Exception) {
                    Log.w(TAG, "speak failed: ${e.message}")
                } finally {
                    current = null
                    u.done.complete(Unit)
                    if (pending.decrementAndGet() <= 0) {
                        pending.set(0)
                        _speaking.value = false
                        stopPulse()
                        abandonFocus()
                    }
                }
            }
        }
    }

    /** Queues [text]; with [wait] the call returns when it has been said. */
    suspend fun speak(text: String, wait: Boolean = true) {
        val clean = clean(text)
        if (clean.isBlank()) return
        _lastSpoken.value = clean
        val done = CompletableDeferred<Unit>()
        pending.incrementAndGet()
        queue.trySend(Utterance(clean, done))
        if (wait) done.await()
    }

    /** Stops speaking at once and drops what is queued (the user spoke over Jarvis, or said stop). */
    fun stop() {
        while (true) {
            val u = queue.tryReceive().getOrNull() ?: break
            pending.decrementAndGet()
            u.done.complete(Unit)
        }
        current?.cancel()
        runCatching { tts?.stop() }
        runCatching { player?.stop() }
        _speaking.value = false
        stopPulse()
    }

    private fun clean(text: String): String = text
        .replace(Regex("```[\\s\\S]*?```"), " code omitted ")
        .replace(Regex("[*_`#>]+"), "")
        .replace(Regex("https?://\\S+"), " link ")
        .replace(Regex("\\s+"), " ")
        .trim()

    private fun startPulse() {
        if (pulse?.isActive == true) return
        pulse = scope.launch {
            var t = 0.0
            while (isActive) {
                t += 0.35
                _level.value = (0.35 + 0.45 * abs(sin(t)) + 0.2 * abs(sin(t * 2.7))).toFloat().coerceIn(0f, 1f)
                delay(60)
            }
        }
    }

    private fun stopPulse() {
        pulse?.cancel()
        pulse = null
        _level.value = 0f
    }

    // ------------------------------------------------------------------ playback

    private suspend fun playOne(text: String) {
        requestFocus()
        val engine = effectiveEngine()
        val pieces = chunks(text)
        if (pieces.isEmpty()) return

        if (engine == "android") {
            for (piece in pieces) speakAndroid(piece)
            return
        }

        // Pipeline chunks: download chunk i+1 while chunk i plays. Playback stays sequential.
        val playbackJobs = mutableListOf<Job>()
        var currentAudio: SpeechAudio? = null

        for (i in pieces.indices) {
            // Prefetch next chunk while the current one plays
            val nextFetch = if (i + 1 < pieces.size) scope.async { fetchOnline(engine, pieces[i + 1]) } else null

            // Download current chunk if it wasn't prefetched on the previous iteration
            if (currentAudio == null) {
                currentAudio = fetchOnline(engine, pieces[i])
            }

            // Wait for the previous chunk to finish before starting this one
            if (playbackJobs.isNotEmpty()) {
                playbackJobs.last().join()
            }

            // Play current chunk (non-blocking; launched in scope)
            if (currentAudio != null && currentAudio!!.bytes.isNotEmpty()) {
                _lastError.value = null
                playbackJobs += playSpeech(currentAudio!!)
            }

            // Advance to the next chunk's prefetch result
            currentAudio = nextFetch?.await()
        }

        // Wait for the final chunk to finish playing
        playbackJobs.lastOrNull()?.join()
    }

    /**
     * The engine to speak with: the user's choice, except that a configured API voice (key + base URL) is used
     * instead of the phone's own voice until the user picks one themselves. The device voice stays the fallback.
     */
    fun effectiveEngine(): String {
        val chosen = JarvisPreferences.ttsEngine.value
        if (chosen != "android" || JarvisPreferences.ttsEngineChosen.value) return chosen
        val apiReady = JarvisPreferences.ttsApiKey.value.isNotBlank() && JarvisPreferences.ttsBaseUrl.value.isNotBlank()
        return if (apiReady) "openai" else chosen
    }

    /**
     * Pieces of at most [CHUNK] characters, cut at sentence ends (a "sentence" longer than that is cut at spaces): the
     * device engine refuses anything longer than its limit (about 4000) without any callback.
     */
    private fun chunks(text: String): List<String> {
        if (text.length <= CHUNK) return listOf(text)
        val pieces = text.split(Regex("(?<=[.!?])\\s+")).flatMap { s ->
            if (s.length <= CHUNK) listOf(s) else s.split(' ').fold(mutableListOf(StringBuilder())) { acc, w ->
                if (acc.last().length + w.length + 1 > CHUNK && acc.last().isNotEmpty()) acc += StringBuilder()
                acc.last().append(w.take(CHUNK)).append(' ')
                acc
            }.map { it.toString() }
        }
        val out = ArrayList<String>()
        val sb = StringBuilder()
        for (s in pieces) {
            if (sb.length + s.length > CHUNK && sb.isNotEmpty()) { out += sb.toString().trim(); sb.clear() }
            sb.append(s).append(' ')
        }
        if (sb.isNotBlank()) out += sb.toString().trim()
        return out.filter { it.isNotBlank() }
    }

    // ---- device voice

    private suspend fun ensureTts(): TextToSpeech? {
        tts?.let { if (ttsReady?.isCompleted == true) return it }
        val ready = ttsReady ?: CompletableDeferred<Boolean>().also { d ->
            ttsReady = d
            withContext(Dispatchers.Main) {
                tts = TextToSpeech(app) { status -> d.complete(status == TextToSpeech.SUCCESS) }
            }
        }
        val ok = ready.await()
        val engine = tts
        if (!ok || engine == null) {
            _lastError.value = L.jarvis.voice.theDevicesTextToSpeechIs
            ttsReady = null
            tts = null
            return null
        }
        engine.setOnUtteranceProgressListener(object : UtteranceProgressListener() {
            override fun onStart(utteranceId: String?) {}
            override fun onDone(utteranceId: String?) { finishUtterance(utteranceId) }
            @Deprecated("Deprecated in Java") override fun onError(utteranceId: String?) { finishUtterance(utteranceId) }
            override fun onError(utteranceId: String?, errorCode: Int) { finishUtterance(utteranceId) }
            override fun onStop(utteranceId: String?, interrupted: Boolean) { finishUtterance(utteranceId) }
        })
        return engine
    }

    private fun finishUtterance(id: String?) {
        val d = synchronized(ttsWaiters) { ttsWaiters.remove(id) }
        d?.complete(Unit)
    }

    /** Applies the user's Jarvis TTS voice, language, pitch, and (optionally) speech rate to [engine]. */
    fun applyTtsPreferences(engine: TextToSpeech, applyRate: Boolean = true) {
        if (applyRate) {
            engine.setSpeechRate(JarvisPreferences.ttsRate.value.coerceIn(0.4f, 2.5f))
        }
        engine.setPitch(JarvisPreferences.ttsPitch.value.coerceIn(0.4f, 2f))
        val voiceName = JarvisPreferences.ttsVoice.value
        val lang = JarvisPreferences.ttsLanguage.value
        val chosen = if (voiceName.isNotBlank()) engine.voices?.firstOrNull { it.name == voiceName } else null
        if (chosen != null) engine.voice = chosen
        else if (lang.isNotBlank()) engine.language = Locale.forLanguageTag(lang)
    }

    private suspend fun speakAndroid(text: String) {
        val engine = ensureTts() ?: return
        withContext(Dispatchers.Main) {
            applyTtsPreferences(engine)
        }
        val id = "jarvis-" + System.nanoTime()
        val done = CompletableDeferred<Unit>()
        synchronized(ttsWaiters) { ttsWaiters[id] = done }
        try {
            val queued = withContext(Dispatchers.Main) { engine.speak(text, TextToSpeech.QUEUE_FLUSH, null, id) }
            // refused (too long, engine gone): no callback ever comes, so do not wait for one
            if (queued != TextToSpeech.SUCCESS) {
                Log.w(TAG, "device voice refused ${text.length} chars ($queued)")
                // most likely the engine died: the next piece starts a fresh one
                withContext(Dispatchers.Main) { runCatching { engine.shutdown() } }
                tts = null; ttsReady = null
                return
            }
            // the "done" callback can also go missing (the engine restarted, another app took it): also watch whether
            // it is still talking, and give up after far longer than the text could take
            val started = System.currentTimeMillis()
            val cap = 20_000L + (text.length * 140L / JarvisPreferences.ttsRate.value.coerceIn(0.4f, 2.5f)).toLong()
            var silentFor = 0
            while (true) {
                if (withTimeoutOrNull(1000) { done.await() } != null) break
                val talking = runCatching { engine.isSpeaking }.getOrDefault(false)
                silentFor = if (talking) 0 else silentFor + 1
                val elapsed = System.currentTimeMillis() - started
                if (silentFor >= 3 && elapsed > 4000) { Log.w(TAG, "device voice ended without telling"); break }
                if (elapsed > cap) { Log.w(TAG, "device voice timed out"); runCatching { engine.stop() }; break }
            }
        } finally {
            synchronized(ttsWaiters) { ttsWaiters.remove(id) }
        }
    }

    /** Information about an installed voice. */
    data class DeviceVoiceInfo(
        val name: String,
        val localeTag: String,
        val localeDisplayName: String,
        val voiceVariant: String
    )

    /** Voices installed on the device with structured locale info, for the settings screen. */
    suspend fun deviceVoiceInfos(): List<DeviceVoiceInfo> {
        val engine = ensureTts() ?: return emptyList()
        return withContext(Dispatchers.Default) {
            runCatching {
                engine.voices.orEmpty().map { v ->
                    val disp = v.locale.displayName.ifBlank { v.locale.toLanguageTag() }
                    val variant = v.name.substringAfter(v.locale.toLanguageTag().lowercase() + "-", v.name)
                        .removePrefix(v.locale.language + "-")
                    DeviceVoiceInfo(
                        name = v.name,
                        localeTag = v.locale.toLanguageTag(),
                        localeDisplayName = disp,
                        voiceVariant = variant
                    )
                }.sortedBy { it.localeDisplayName }
            }.getOrDefault(emptyList())
        }
    }

    /** Voices installed on the device, for the settings screen. */
    suspend fun deviceVoices(): List<Pair<String, String>> {
        val engine = ensureTts() ?: return emptyList()
        // off the main thread: asking the engine for its voices is a slow call into the TTS service (Google's engine
        // has hundreds), and on the main thread it froze whatever was on screen (the Jarvis settings page) meanwhile
        return withContext(Dispatchers.Default) {
            runCatching { engine.voices.orEmpty().map { it.name to "${it.locale.displayName} · ${it.name}" } }
                .getOrDefault(emptyList())
                .sortedBy { it.second }
        }
    }

    // ---- online voices

    internal suspend fun playOnline(engine: String, text: String): Boolean {
        val audio = fetchOnline(engine, text)
        if (audio == null || audio.bytes.isEmpty()) return false
        _lastError.value = null
        playSpeech(audio).join()
        return true
    }

    /** Download only: returns SpeechAudio without playing. Safe to call concurrently for pipelining. */
    private suspend fun fetchOnline(engine: String, text: String): SpeechAudio? {
        val key = JarvisPreferences.ttsApiKey.value.trim()
        if (key.isBlank()) {
            _lastError.value = L.jarvis.voice.noApiKeySetForThe
            return null
        }
        return try {
            withContext(Dispatchers.IO) {
                if (engine == "google_cloud") googleCloud(text, key)?.let { SpeechAudio(it, "audio/mpeg") } else openAiSpeech(text, key)
            }
        } catch (e: kotlinx.coroutines.CancellationException) {
            throw e
        } catch (e: Exception) {
            Log.w(TAG, "online voice fetch failed: ${e.message}")
            _lastError.value = "Online voice failed (${e.message}); used the device voice."
            null
        }
    }

    private fun googleCloud(text: String, key: String): ByteArray? {
        val lang = JarvisPreferences.ttsLanguage.value.ifBlank { "en-US" }
        val voice = JarvisPreferences.ttsVoice.value
        val body = JSONObject().apply {
            put("input", JSONObject().put("text", text))
            put("voice", JSONObject().apply {
                put("languageCode", lang)
                if (voice.isNotBlank()) put("name", voice)
            })
            put("audioConfig", JSONObject().apply {
                put("audioEncoding", "MP3")
                put("speakingRate", JarvisPreferences.ttsRate.value.toDouble().coerceIn(0.25, 4.0))
                put("pitch", ((JarvisPreferences.ttsPitch.value - 1f) * 10.0).coerceIn(-20.0, 20.0))
            })
        }.toString()
        val req = Request.Builder()
            .url("https://texttospeech.googleapis.com/v1/text:synthesize?key=$key")
            .post(body.toRequestBody("application/json".toMediaType()))
            .build()
        http.newCall(req).execute().use { resp ->
            val s = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) error("HTTP ${resp.code} ${JSONObject(s.ifBlank { "{}" }).optJSONObject("error")?.optString("message").orEmpty()}")
            val audio = JSONObject(s).optString("audioContent")
            return if (audio.isBlank()) null else Base64.decode(audio, Base64.DEFAULT)
        }
    }

    private fun openAiSpeech(
        text: String,
        key: String,
        base: String = JarvisPreferences.ttsBaseUrl.value.trim().trimEnd('/').removeSuffix("/audio/speech").ifBlank { "https://api.openai.com/v1" },
        model: String = JarvisPreferences.ttsModel.value.ifBlank { "tts-1" },
        voice: String = JarvisPreferences.ttsVoice.value.ifBlank { "alloy" }
    ): SpeechAudio? {
        val body = JSONObject().apply {
            put("model", model)
            put("input", text)
            put("voice", voice)
            val rate = JarvisPreferences.ttsRate.value
            if (rate != 1.0f) put("speed", rate.toDouble().coerceIn(0.25, 4.0))
        }.toString()
        val req = Request.Builder()
            .url("$base/audio/speech")
            .header("Authorization", "Bearer $key")
            .post(body.toRequestBody("application/json".toMediaType()))
            .build()
        http.newCall(req).execute().use { resp ->
            if (!resp.isSuccessful) error("HTTP ${resp.code} ${resp.body?.string().orEmpty().take(160)}")
            val bytes = resp.body?.bytes() ?: return null
            return SpeechAudio(bytes, resp.header("Content-Type").orEmpty())
        }
    }

    // ---- TTS answers: an API may send MP3, WAV, OGG, FLAC or raw PCM, whatever format it has

    /** One TTS answer: its bytes and the Content-Type the API gave (empty when none). */
    data class SpeechAudio(val bytes: ByteArray, val contentType: String = "") {
        /** "mp3", "wav", "ogg", "flac" or "pcm": read from the bytes' header, else from the content type. */
        val format: String get() = speechFormat(bytes, contentType)
        /** Raw PCM's sample rate: the content type's rate, else 24 kHz (what OpenAI-style TTS returns). */
        val pcmRate: Int get() = Regex("rate=(\\d+)", RegexOption.IGNORE_CASE).find(contentType)?.groupValues?.get(1)?.toIntOrNull() ?: 24_000
    }

    private fun speechFormat(bytes: ByteArray, contentType: String): String {
        if (bytes.size >= 4) {
            val b0 = bytes[0].toInt() and 0xff
            val b1 = bytes[1].toInt() and 0xff
            val b2 = bytes[2].toInt() and 0xff
            val b3 = bytes[3].toInt() and 0xff
            when {
                b0 == 'R'.code && b1 == 'I'.code && b2 == 'F'.code && b3 == 'F'.code -> return "wav"
                b0 == 'O'.code && b1 == 'g'.code && b2 == 'g'.code && b3 == 'S'.code -> return "ogg"
                b0 == 'f'.code && b1 == 'L'.code && b2 == 'a'.code && b3 == 'C'.code -> return "flac"
                b0 == 'I'.code && b1 == 'D'.code && b2 == '3'.code -> return "mp3"
                // MP3 frame sync: 11 set bits
                b0 == 0xff && (b1 and 0xe0) == 0xe0 -> return "mp3"
            }
        }
        val ct = contentType.lowercase()
        return when {
            "mpeg" in ct || "mp3" in ct -> "mp3"
            "wav" in ct -> "wav"
            "ogg" in ct -> "ogg"
            "flac" in ct -> "flac"
            "pcm" in ct || "l16" in ct -> "pcm"
            // OpenAI's speech API answers mp3 unless a response_format was asked for: treat an unknown answer as mp3
            else -> "mp3"
        }
    }

    /** Start playback and return a Job immediately (non-blocking). Caller joins when it needs to wait. */
    private fun playSpeech(audio: SpeechAudio): Job = scope.launch {
        val bytes = if (audio.format == "pcm") {
            // Wrap PCM in a WAV header so MediaPlayer (with setPlaybackParams speed control) can play it.
            pcmToWav(audio.bytes, audio.pcmRate)
        } else {
            audio.bytes
        }
        val ext = if (audio.format == "pcm") "wav" else audio.format
        val file = File(app.cacheDir, "jarvis_tts_${System.nanoTime()}.$ext")
        withContext(Dispatchers.IO) { file.writeBytes(bytes) }
        try {
            playFile(file, JarvisPreferences.ttsRate.value.coerceIn(0.4f, 2.5f))
        } finally {
            file.delete()
        }
    }

    /** 16-bit mono PCM → WAV in memory, so MediaPlayer can play it with native setPlaybackParams speed control. */
    private fun pcmToWav(pcm: ByteArray, sampleRate: Int): ByteArray {
        val channels = 1
        val bitsPerSample = 16
        val byteRate = sampleRate * channels * bitsPerSample / 8
        val blockAlign = channels * bitsPerSample / 8
        val dataSize = pcm.size
        val header = ByteArray(44)
        var off = 0
        fun put(b: Byte) { header[off++] = b }
        fun putInt(v: Int) {
            put((v and 0xff).toByte()); put((v shr 8 and 0xff).toByte()); put((v shr 16 and 0xff).toByte()); put((v shr 24 and 0xff).toByte())
        }
        fun putShort(v: Int) { put((v and 0xff).toByte()); put((v shr 8 and 0xff).toByte()) }
        // RIFF header
        put('R'.code.toByte()); put('I'.code.toByte()); put('F'.code.toByte()); put('F'.code.toByte())
        putInt(36 + dataSize)
        put('W'.code.toByte()); put('A'.code.toByte()); put('V'.code.toByte()); put('E'.code.toByte())
        // fmt subchunk
        put('f'.code.toByte()); put('m'.code.toByte()); put('t'.code.toByte()); put(' '.code.toByte())
        putInt(16)        // subchunk size
        putShort(1)       // audio format = PCM
        putShort(channels)
        putInt(sampleRate)
        putInt(byteRate)
        putShort(blockAlign)
        putShort(bitsPerSample)
        // data subchunk
        put('d'.code.toByte()); put('a'.code.toByte()); put('t'.code.toByte()); put('a'.code.toByte())
        putInt(dataSize)
        return header + pcm
    }

    /** Play an audio file via MediaPlayer with the given playback speed (API 23+). */
    private suspend fun playFile(file: File, speed: Float) {
        suspendCancellableCoroutine<Unit> { cont ->
            val mp = MediaPlayer()
            player = mp
            mp.setAudioAttributes(
                AudioAttributes.Builder()
                    .setUsage(AudioAttributes.USAGE_ASSISTANT)
                    .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                    .build()
            )
            mp.setOnCompletionListener { runCatching { mp.release() }; if (player === mp) player = null; if (cont.isActive) cont.resume(Unit) }
            // a player that stops without "completed" (audio route changed, decoder hiccup) must not leave Jarvis
            // "speaking" forever: once it played and then stays silent for 3 s it counts as finished
            scope.launch {
                var played = false
                var silentFor = 0
                var waited = 0
                while (cont.isActive) {
                    delay(1000)
                    val playing = runCatching { player === mp && mp.isPlaying }.getOrDefault(false)
                    if (playing) { played = true; silentFor = 0 } else if (played) silentFor++ else waited++
                    if ((played && silentFor >= 3) || (!played && (player !== mp || waited >= 20))) {
                        runCatching { mp.release() }; if (player === mp) player = null
                        if (cont.isActive) cont.resume(Unit)
                    }
                }
            }
            mp.setOnErrorListener { _, _, _ -> runCatching { mp.release() }; if (player === mp) player = null; if (cont.isActive) cont.resume(Unit); true }
            cont.invokeOnCancellation { runCatching { mp.stop() }; runCatching { mp.release() }; if (player === mp) player = null }
            try {
                mp.setDataSource(file.absolutePath)
                mp.setOnPreparedListener {
                    if (Build.VERSION.SDK_INT >= 23 && speed != 1.0f) {
                        runCatching { it.setPlaybackParams(PlaybackParams().setSpeed(speed.coerceIn(0.5f, 2.0f))) }
                    }
                    it.start()
                }
                mp.prepareAsync()
            } catch (e: Exception) {
                runCatching { mp.release() }
                if (cont.isActive) cont.resume(Unit)
            }
        }
    }

    /** Adjust playback speed of the currently playing MediaPlayer, if any (API 23+). No-op if no player is active. */
    fun setPlaybackSpeed(speed: Float) {
        val p = player ?: return
        if (Build.VERSION.SDK_INT >= 23) {
            runCatching { p.setPlaybackParams(PlaybackParams().setSpeed(speed.coerceIn(0.5f, 2.0f))) }
        }
    }

    /** Pause the currently playing MediaPlayer if any (native MediaPlayer.pause). */
    fun pausePlayback() {
        val p = player ?: return
        runCatching { if (p.isPlaying) p.pause() }
    }

    /** Resume the paused MediaPlayer if any (native MediaPlayer.start). */
    fun resumePlayback() {
        val p = player ?: return
        runCatching { if (!p.isPlaying) p.start() }
    }

    // ---- voice picker: the speech models an API offers, with friendly labels, and a sample per choice

    /** One voice option for a speech model ([id] is sent to the API; [label] is shown in the picker). */
    data class VoiceOption(val id: String, val label: String = id)

    /** One speech model of an OpenAI-compatible API, with a readable label and its known voices. */
    data class VoiceModel(val id: String, val label: String, val free: Boolean, val voices: List<VoiceOption> = emptyList())

    /** A model row while reading {base}/models or {base}/audio/speech/models. */
    private data class ModelRow(val id: String, val speaks: Boolean, val free: Boolean, val voices: List<VoiceOption> = emptyList())

    /** Voices OpenAI-compatible speech APIs commonly accept; a model may know others (the field is free text too). */
    private val COMMON_VOICES = listOf(
        "alloy", "ash", "ballad", "coral", "echo", "fable", "nova", "onyx", "sage", "shimmer", "verse"
    )

    /** Known public Fish Audio voice IDs for fish-audio models on OpenRouter. */
    private val FISH_AUDIO_VOICES = listOf(
        VoiceOption("933563129e564b19a115bedd57b7406a", "Sarah"),
        VoiceOption("711cf3ed00ab441a8f54a45058047b7a", "Verity"),
        VoiceOption("8ec9973300874562962bbcb300f82213", "Guyzo")
    )

    /** The voices offered for [model] in the picker (the model's own, Fish Audio presets, or common OpenAI ones). */
    fun voicesFor(model: VoiceModel): List<VoiceOption> = model.voices.ifEmpty {
        if (model.id.startsWith("fish-audio/", ignoreCase = true)) FISH_AUDIO_VOICES
        else COMMON_VOICES.map { VoiceOption(it) }
    }

    /**
     * The speech models listed at {base}/models (or {base}/audio/speech/models for OpenRouter), with friendly labels.
     * Speech models (audio output, or a tts/speech/voice name) come first; when the API marks none, every model is
     * returned so the user can still choose.
     */
    suspend fun fetchSpeechModels(baseUrl: String, key: String): Result<List<VoiceModel>> = withContext(Dispatchers.IO) {
        runCatching {
            val base = baseUrl.trim().trimEnd('/').removeSuffix("/audio/speech").ifBlank { "https://api.openai.com/v1" }
            val isOpenRouter = base.contains("openrouter.ai", ignoreCase = true)
            val url = if (isOpenRouter) "$base/audio/speech/models" else "$base/models"
            val req = Request.Builder().url(url)
                .apply { if (key.isNotBlank()) header("Authorization", "Bearer $key") }
                .get().build()
            val text = http.newCall(req).execute().use { r ->
                if (!r.isSuccessful) error("HTTP ${r.code}")
                r.body?.string().orEmpty()
            }
            val data = JSONObject(text).optJSONArray("data") ?: JSONArray()
            val rows = (0 until data.length()).mapNotNull { i ->
                val o = data.optJSONObject(i) ?: return@mapNotNull null
                val id = o.optString("id").takeIf { it.isNotBlank() } ?: return@mapNotNull null
                val speaks = isOpenRouter || (o.optJSONObject("architecture")?.optJSONArray("output_modalities")?.let { arr ->
                    (0 until arr.length()).any { arr.optString(it).equals("audio", true) }
                } ?: false)
                val pricing = o.optJSONObject("pricing")
                val free = id.contains("free", true) ||
                    (pricing != null && pricing.keys().asSequence().all { pricing.opt(it).toString().toDoubleOrNull() == 0.0 })
                val voices = if (isOpenRouter) parseOpenRouterSpeechVoices(o, id) else emptyList()
                ModelRow(id, speaks, free, voices)
            }
            fun speechLike(id: String) = listOf("tts", "speech", "audio", "voice").any { id.contains(it, true) }
            val chosen = rows.filter { it.speaks }.ifEmpty { rows.filter { speechLike(it.id) } }.ifEmpty { rows }
            chosen.map { VoiceModel(it.id, voiceModelLabel(it.id, it.free), it.free, it.voices) }
                .sortedWith(compareByDescending<VoiceModel> { it.free }.thenBy { it.label })
        }
    }

    private fun parseOpenRouterSpeechVoices(o: JSONObject, id: String): List<VoiceOption> {
        val outMods = o.optJSONArray("output_modalities")
        val voiceParam = outMods?.optJSONObject(0)?.optJSONObject("supported_parameters")?.optJSONObject("voice")
        val values = voiceParam?.optJSONArray("values")
        val list = if (values != null && values.length() > 0) {
            (0 until values.length()).mapNotNull { idx ->
                values.optString(idx).takeIf { it.isNotBlank() }?.let { VoiceOption(it) }
            }
        } else emptyList()
        return list.ifEmpty {
            if (id.startsWith("fish-audio/", ignoreCase = true)) FISH_AUDIO_VOICES else emptyList()
        }
    }

    /** "fishttsfreepro1" → "Fish Pro 1 (free)": a readable label, never the raw technical id. */
    fun voiceModelLabel(id: String, free: Boolean = id.contains("free", true)): String {
        var s = id.substringAfterLast('/')
        var isFree = free
        if (s.contains("free", true)) { isFree = true; s = s.replace("free", "", ignoreCase = true) }
        s = s.replace("tts", "", ignoreCase = true)
        s = s.replace(Regex("([a-z0-9])([A-Z])"), "$1 $2")   // camelCase
        s = peelSuffixWords(s)                              // fishpro → fish pro (before the digits split off)
        s = s.replace(Regex("([a-zA-Z])(\\d)"), "$1 $2")     // pro1 → pro 1 (not 4o → 4 o)
        val label = s.split(Regex("[^A-Za-z0-9]+")).filter { it.isNotBlank() }
            .joinToString(" ") { prettyWord(it) }.trim()
        return (label.ifBlank { id }) + if (isFree) " (free)" else ""
    }

    /** Words often glued to a name in lowercase ids ("fishpro" → "fish pro"), peeled from the end. */
    private val SUFFIX_WORDS = listOf(
        "multilingual", "realtime", "speech", "voice", "audio", "turbo", "flash", "mini", "nano", "lite", "plus", "max", "pro", "hd"
    )

    private fun peelSuffixWords(input: String): String {
        var out = input
        var changed = true
        while (changed) {
            changed = false
            for (w in SUFFIX_WORDS) {
                val m = Regex("^(.*?[a-z])(" + Regex.escape(w) + ")(\\d*)$", RegexOption.IGNORE_CASE).find(out) ?: continue
                if (m.groupValues[1].length >= 2 && !m.groupValues[1].lowercase().endsWith(w)) {
                    out = m.groupValues[1] + " " + m.groupValues[2] + m.groupValues[3]
                    changed = true
                }
            }
        }
        return out
    }

    private val PRETTY_WORDS = mapOf("gpt" to "GPT", "hd" to "HD", "ai" to "AI", "api" to "API", "tts" to "TTS", "4o" to "4o", "v2" to "V2", "v3" to "V3")

    private fun prettyWord(w: String): String = PRETTY_WORDS[w.lowercase()] ?: w.replaceFirstChar { it.uppercase() }

    /** Speaks [text] with a chosen model/voice (the picker's ▶) without changing the saved settings; samples are cached. */
    suspend fun preview(text: String, baseUrl: String, key: String, model: String, voice: String): Result<Unit> = runCatching {
        if (key.isBlank()) { _lastError.value = L.jarvis.voice.noApiKeySetForThe; error("no API key") }
        val base = baseUrl.trim().trimEnd('/').ifBlank { "https://api.openai.com/v1" }
        val hash = Integer.toHexString("$base|$model|$voice|$text".hashCode())
        // the sample is cached under its format (".mp3", ".wav", ".pcm24000"…), so a replay uses the right player
        val hit = app.cacheDir.listFiles { f -> f.name.startsWith("jarvis_tts_preview_$hash.") }?.firstOrNull()
        val file = if (hit != null && hit.length() >= 512) hit else {
            val audio = withContext(Dispatchers.IO) { openAiSpeech(text, key, base, model, voice) } ?: error("empty answer")
            val ext = if (audio.format == "pcm") "pcm${audio.pcmRate}" else audio.format
            File(app.cacheDir, "jarvis_tts_preview_$hash.$ext").also { f ->
                withContext(Dispatchers.IO) { f.writeBytes(audio.bytes) }
            }
        }
        _lastError.value = null
        val speed = JarvisPreferences.ttsRate.value.coerceIn(0.4f, 2.5f)
        val ext = file.extension
        if (ext.startsWith("pcm")) {
            val rate = ext.removePrefix("pcm").toIntOrNull() ?: 24_000
            playSpeech(SpeechAudio(withContext(Dispatchers.IO) { file.readBytes() }, "audio/pcm;rate=$rate")).join()
        } else {
            playFile(file, speed)
        }
    }.onFailure { e ->
        if (e !is kotlinx.coroutines.CancellationException) {
            Log.w(TAG, "preview failed: ${e.message}")
            _lastError.value = "Preview failed (${e.message})"
        }
    }

    // ---- audio focus (other audio ducks while Jarvis talks)

    private fun requestFocus() {
        val am = app.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return
        if (Build.VERSION.SDK_INT >= 26) {
            val req = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK)
                .setAudioAttributes(
                    AudioAttributes.Builder()
                        .setUsage(AudioAttributes.USAGE_ASSISTANT)
                        .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                        .build()
                )
                .build()
            focusRequest = req
            am.requestAudioFocus(req)
        } else {
            @Suppress("DEPRECATION")
            am.requestAudioFocus(null, AudioManager.STREAM_MUSIC, AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK)
        }
    }

    private var holdRequest: AudioFocusRequest? = null

    /**
     * While the user answers an approval question, other audio (music, videos, the browser) pauses instead of only
     * getting quieter, so it can't answer for them. [on] = false gives the focus back.
     */
    fun holdMedia(on: Boolean) {
        if (!inited) return
        val am = app.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return
        runCatching {
            if (Build.VERSION.SDK_INT >= 26) {
                if (on) {
                    if (holdRequest != null) return
                    val req = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT)
                        .setAudioAttributes(
                            AudioAttributes.Builder()
                                .setUsage(AudioAttributes.USAGE_ASSISTANT)
                                .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                                .build()
                        )
                        .build()
                    holdRequest = req
                    am.requestAudioFocus(req)
                } else {
                    holdRequest?.let { am.abandonAudioFocusRequest(it) }
                    holdRequest = null
                }
            } else {
                @Suppress("DEPRECATION")
                if (on) am.requestAudioFocus(holdListener, AudioManager.STREAM_MUSIC, AudioManager.AUDIOFOCUS_GAIN_TRANSIENT)
                else am.abandonAudioFocus(holdListener)
            }
        }
    }

    private val holdListener = AudioManager.OnAudioFocusChangeListener { }

    private fun abandonFocus() {
        val am = app.getSystemService(Context.AUDIO_SERVICE) as? AudioManager ?: return
        if (Build.VERSION.SDK_INT >= 26) {
            focusRequest?.let { am.abandonAudioFocusRequest(it) }
            focusRequest = null
        } else {
            @Suppress("DEPRECATION")
            am.abandonAudioFocus(null)
        }
    }
}
