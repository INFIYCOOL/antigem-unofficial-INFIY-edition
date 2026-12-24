package ai.antigem.data.agent.openhands

import android.content.Context
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/** OpenHands choices the app remembers: the model new chats run with. */
class OpenHandsPreferences(context: Context) {
    private val prefs = context.applicationContext.getSharedPreferences("openhands_prefs", Context.MODE_PRIVATE)

    private val _model = MutableStateFlow(prefs.getString(KEY_MODEL, "").orEmpty())
    /** The model id (as the provider names it, "anthropic/claude-sonnet-4-5"), blank = the settings' model. */
    val model: StateFlow<String> = _model.asStateFlow()

    fun setModel(id: String) {
        prefs.edit().putString(KEY_MODEL, id).apply()
        _model.value = id
    }

    companion object {
        private const val KEY_MODEL = "model"

        @Volatile private var instance: OpenHandsPreferences? = null

        fun get(context: Context): OpenHandsPreferences =
            instance ?: synchronized(this) {
                instance ?: OpenHandsPreferences(context.applicationContext).also { instance = it }
            }
    }
}
