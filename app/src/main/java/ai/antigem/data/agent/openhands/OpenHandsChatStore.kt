package ai.antigem.data.agent.openhands

import ai.antigem.domain.model.ChatMessage
import android.content.Context
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import java.io.File

/** One OpenHands chat as saved on the phone: its title, model and messages (nothing leaves the phone). */
@Serializable
data class OpenHandsChat(
    val id: String,
    val title: String = "New Chat",
    val modelId: String = "",
    val createdAt: Long = System.currentTimeMillis(),
    val updatedAt: Long = System.currentTimeMillis(),
    val archived: Boolean = false,
    val messages: List<ChatMessage> = emptyList()
)

/** OpenHands chats, one JSON file each in the app's private files. */
class OpenHandsChatStore(context: Context) {
    private val dir = File(context.applicationContext.filesDir, "openhands_chats").apply { mkdirs() }
    private val json = Json { ignoreUnknownKeys = true; encodeDefaults = true }

    private fun file(id: String) = File(dir, id.replace(Regex("[^A-Za-z0-9_.-]"), "_") + ".json")

    fun list(): List<OpenHandsChat> = dir.listFiles { f -> f.name.endsWith(".json") }.orEmpty()
        .mapNotNull { f -> runCatching { json.decodeFromString(OpenHandsChat.serializer(), f.readText()) }.getOrNull() }
        .sortedByDescending { it.updatedAt }

    fun load(id: String): OpenHandsChat? = file(id).takeIf { it.isFile }?.let { f ->
        runCatching { json.decodeFromString(OpenHandsChat.serializer(), f.readText()) }.getOrNull()
    }

    fun save(chat: OpenHandsChat) {
        val f = file(chat.id)
        val tmp = File(f.path + ".tmp")
        tmp.writeText(json.encodeToString(OpenHandsChat.serializer(), chat))
        tmp.renameTo(f)
    }

    fun delete(id: String) {
        file(id).delete()
    }

    /** A copy of [chat] under a new id (a fork), with its own messages. */
    fun copy(chat: OpenHandsChat, title: String): OpenHandsChat {
        val copy = chat.copy(
            id = ID_PREFIX + java.util.UUID.randomUUID(),
            title = title,
            createdAt = System.currentTimeMillis(),
            updatedAt = System.currentTimeMillis(),
            archived = false,
            messages = chat.messages.map { it.copy(id = java.util.UUID.randomUUID().toString()) }
        )
        save(copy)
        return copy
    }

    companion object {
        /** Chats made in the app before their first turn (a chat exists on the bridge only once a turn runs). */
        const val ID_PREFIX = "oh-"
    }
}
