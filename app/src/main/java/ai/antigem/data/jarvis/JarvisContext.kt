package ai.antigem.data.jarvis

import ai.antigem.domain.model.AgentKind
import ai.antigem.domain.model.ChatAttachment
import ai.antigem.domain.model.ChatMessage
import ai.antigem.domain.model.MessageRole

/**
 * Builds the compact context a guest gets for the chat it was called into. Pure (no Android/agent classes) so it
 * can be unit-tested; [JarvisGuest] uses it in front of every Jarvis question.
 *
 * The window is chronological, keeps the newest messages that fit a character budget, and includes the files
 * attached to the current message. For cloud chats a file path means nothing, so only the name is sent.
 */
internal object JarvisContext {
    private val comment = Regex("<!--[\\s\\S]*?-->")
    private val expansion = Regex("<antigem-expansion command=\"([^\"]*)\">[\\s\\S]*?</antigem-expansion>")
    private const val PER_MESSAGE = 1200

    fun clean(text: String?): String {
        if (text.isNullOrBlank()) return ""
        var s = expansion.replace(text) { it.groupValues[1] }
        s = comment.replace(s, " ")
        return s.replace(Regex("[ \\t]+\\n"), "\n")
            .replace(Regex("\\n{3,}"), "\n\n")
            .replace(Regex("[ \\t]{2,}"), " ")
            .trim()
    }

    fun format(
        title: String,
        agent: AgentKind?,
        project: String?,
        history: List<ChatMessage>,
        attachments: List<ChatAttachment>,
        cloud: Boolean,
        budget: Int = 12_000
    ): String {
        val picked = ArrayDeque<String>()
        var used = 0
        for (m in history.asReversed()) {
            val who = when (m.role) {
                MessageRole.USER -> "User"
                MessageRole.ASSISTANT -> "Assistant"
                else -> m.role.name.lowercase()
            }
            val text = clean(m.content).ifBlank {
                if (m.toolCalls.isEmpty()) "" else "Used ${m.toolCalls.joinToString(", ") { it.name }}"
            }
            if (text.isBlank()) continue
            val line = "[$who] ${text.take(PER_MESSAGE)}"
            if (used + line.length + 1 > budget) break
            picked.addFirst(line)
            used += line.length + 1
        }
        return buildString {
            append("The chat you were called into, \"$title\", runs on ${agentName(agent)}")
            if (project != null) append(" in $project")
            append(". Its recent conversation (older parts cut):\n")
            append(picked.joinToString("\n"))
            if (attachments.isNotEmpty()) {
                val files = attachments.joinToString("; ") { a -> if (cloud) a.name else "${a.name} (${a.path})" }
                append("\n\nAttached to the current message: $files")
            }
            append("\n\nUse this only as background; the user's current message is what you answer.")
        }
    }

    private fun agentName(agent: AgentKind?): String = when (agent) {
        AgentKind.CLAUDE -> "Claude Code"
        AgentKind.AGY -> "Antigravity"
        AgentKind.OPENCODE -> "OpenCode"
        AgentKind.CODEX -> "Codex"
        AgentKind.DSH -> "DeepSeek Harness"
        AgentKind.LOCAL -> "the on-device chat"
        AgentKind.OPENHANDS -> "OpenHands"
        null -> "an agent"
    }
}