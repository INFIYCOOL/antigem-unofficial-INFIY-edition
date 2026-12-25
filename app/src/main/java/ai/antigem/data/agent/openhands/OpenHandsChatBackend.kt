package ai.antigem.data.agent.openhands

import ai.antigem.data.agent.AgentChatBackend
import ai.antigem.data.agent.ChatSessionStore
import ai.antigem.data.agent.opencode.long
import ai.antigem.data.agent.opencode.obj
import ai.antigem.data.agent.opencode.str
import ai.antigem.domain.model.AgentKind
import ai.antigem.domain.model.AiModel
import ai.antigem.domain.model.ChatMessage
import ai.antigem.domain.model.Conversation
import ai.antigem.domain.model.MessageRole
import ai.antigem.domain.model.ModelFamily
import ai.antigem.domain.model.QueuedMessage
import ai.antigem.domain.model.ToolCall
import ai.antigem.domain.model.ToolType
import android.app.Application
import android.util.Log
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonObject
import java.util.UUID

/** Where OpenHands stands on the server. */
enum class OpenHandsState(val label: String) {
    CHECKING("Checking OpenHands…"),
    READY("Ready"),
    NOT_INSTALLED("OpenHands is not installed"),
    OFFLINE("The server is not answering"),
    REFUSED("The server has OpenHands support turned off");

    /** Nothing can run until it is fixed (checked before a team member or a turn is started). */
    val isBlocking: Boolean get() = this == NOT_INSTALLED || this == OFFLINE || this == REFUSED

    /** What the chat tells the user to do when a message cannot be sent in this state. */
    val advice: String
        get() = when (this) {
            NOT_INSTALLED -> "install it in Settings → OpenHands."
            REFUSED -> "turn OpenHands on in the server's settings, then restart it."
            OFFLINE -> "wait for the bridge to reconnect, then send the message again."
            else -> "try again in a moment."
        }
}

/**
 * OpenHands as the bridge runs it: one turn per message, through the SDK driver the bridge installs, with the turn's
 * events streamed over `/api/openhands/events`.
 *
 * Headless approves its own actions (the CLI documents that it cannot be changed), so a turn works inside the chat's
 * folder: that folder, and nothing wider, is what it may change. Each message is its own turn; the chat's earlier
 * messages go in front of it, so a turn still knows what the chat is about.
 */
class OpenHandsChatBackend(
    private val application: Application,
    private val backendScope: CoroutineScope,
    private val store: ChatSessionStore,
    val prefs: OpenHandsPreferences = OpenHandsPreferences.get(application),
    val client: OpenHandsBridgeClient = OpenHandsBridgeClient()
) : AgentChatBackend {

    override val kind = AgentKind.OPENHANDS

    override val jevToolSchemas: org.json.JSONArray = org.json.JSONArray()

    private val chats = OpenHandsChatStore(application)

    private val _conversations = MutableStateFlow<List<Conversation>>(emptyList())
    override val conversations: StateFlow<List<Conversation>> = _conversations.asStateFlow()
    override val currentConversation: StateFlow<Conversation?> = store.currentConversation.asStateFlow()

    private val _messages = MutableStateFlow<List<ChatMessage>>(emptyList())
    override val messages: StateFlow<List<ChatMessage>> = _messages.asStateFlow()

    private val _isStreaming = MutableStateFlow(false)
    override val isStreaming: StateFlow<Boolean> = _isStreaming.asStateFlow()
    /** A turn of the chat on screen runs (the screen shows its stop button). */
    val isCurrentChatActivelyRunning: StateFlow<Boolean> = _isStreaming.asStateFlow()

    private val _isLoadingConversation = MutableStateFlow(false)
    override val isLoadingConversation: StateFlow<Boolean> = _isLoadingConversation.asStateFlow()
    private val _conversationError = MutableStateFlow<String?>(null)
    override val conversationError: StateFlow<String?> = _conversationError.asStateFlow()

    private val _state = MutableStateFlow(OpenHandsState.CHECKING)
    val state: StateFlow<OpenHandsState> = _state.asStateFlow()
    private val _status = MutableStateFlow<OpenHandsStatus?>(null)
    /** The server's last answer about the install, the settings and the running turn. */
    val status: StateFlow<OpenHandsStatus?> = _status.asStateFlow()
    private val _installJob = MutableStateFlow<OpenHandsJob?>(null)
    /** The install started from the app: its lines, and how it ended. */
    val installJob: StateFlow<OpenHandsJob?> = _installJob.asStateFlow()

    private val _availableModels = MutableStateFlow<List<AiModel>>(emptyList())
    val availableModels: StateFlow<List<AiModel>> = _availableModels.asStateFlow()
    val enabledModels: StateFlow<List<AiModel>> = _availableModels.asStateFlow()
    private val _isRefreshingModels = MutableStateFlow(false)
    val isRefreshingModels: StateFlow<Boolean> = _isRefreshingModels.asStateFlow()
    private val _selectedModelId = MutableStateFlow("")
    /** The model the chat runs with (blank: the settings' model, then OpenHands' own default). */
    val selectedModelId: StateFlow<String> = _selectedModelId.asStateFlow()

    /** A turn runs one message at a time: nothing waits in a queue. */
    val queuedMessages: StateFlow<List<QueuedMessage>> = MutableStateFlow(emptyList())

    private val _toasts = MutableSharedFlow<String>(extraBufferCapacity = 8)
    val toasts: SharedFlow<String> = _toasts

    /** Called after each finished turn of the chat on screen. */
    var onTurnFinished: () -> Unit = {}

    @Volatile private var openId: String? = null
    @Volatile private var openChat: OpenHandsChat? = null
    @Volatile private var runId: String? = null
    private var socket: Job? = null
    private var statusJob: Job? = null

    // ------------------------------------------------------------------ lifecycle

    /** Runs OpenHands chats: keeps the events socket open and reads the install's state. */
    fun start() {
        if (socket?.isActive == true) {
            refreshStatus()
            return
        }
        socket = backendScope.launch { listen() }
        refreshStatus()
    }

    /** Closes the socket (a running turn keeps going on the server; its end is read when this starts again). */
    fun stop() {
        socket?.cancel()
        socket = null
    }

    override fun retryConnections() = start()

    override fun onAppForegrounded() = start()

    private suspend fun listen() {
        while (currentCoroutineContext().isActive) {
            var failure: String? = null
            client.events().collect { event ->
                when (event) {
                    is OpenHandsSocketEvent.Frame -> handleFrame(event.json)
                    is OpenHandsSocketEvent.Closed -> {
                        failure = event.error
                        if (event.outdated) _state.value = OpenHandsState.CHECKING
                        if (event.disabled) _state.value = OpenHandsState.REFUSED
                    }
                    OpenHandsSocketEvent.Opened -> Unit
                }
            }
            if (failure != null) Log.w(TAG, "the events socket closed: $failure")
            delay(SOCKET_RETRY_MS)
        }
    }

    /** `GET /status`: whether the CLI is installed, its version and whether a turn runs now. */
    fun refreshStatus() {
        if (statusJob?.isActive == true) return
        statusJob = backendScope.launch {
            _isRefreshingModels.value = true
            client.status().onSuccess { s ->
                _status.value = s
                _state.value = if (s.installed) OpenHandsState.READY else OpenHandsState.NOT_INSTALLED
                val model = prefs.model.value.ifBlank { s.model }
                _selectedModelId.value = model
                _availableModels.value = if (model.isBlank()) emptyList() else listOf(modelOf(model))
                if (s.running && runId == null) runId = s.runId
            }.onFailure { error ->
                _state.value = if (error is OpenHandsUnavailableException && error.disabled) OpenHandsState.REFUSED
                else OpenHandsState.OFFLINE
                Log.w(TAG, "status failed: ${error.message}")
            }
            _isRefreshingModels.value = false
        }
    }

    /** Saves the settings runs use, then reads the state again. */
    suspend fun saveConfig(
        model: String? = null,
        baseUrl: String? = null,
        apiKey: String? = null
    ): Result<OpenHandsConfig> = client.saveConfig(model, baseUrl, apiKey).onSuccess { config ->
        if (model != null) {
            prefs.setModel(config.model)
            _selectedModelId.value = config.model
            _availableModels.value = if (config.model.isBlank()) emptyList() else listOf(modelOf(config.model))
        }
        refreshStatus()
    }

    /** Starts installing (or updating) the CLI; [installJob] follows it line by line. */
    suspend fun install(): Result<Unit> = client.install().onSuccess {
        _installJob.value = OpenHandsJob(running = true)
        backendScope.launch {
            while (currentCoroutineContext().isActive) {
                val job = client.job().getOrNull() ?: break
                _installJob.value = job
                if (!job.running) {
                    refreshStatus()
                    break
                }
                delay(INSTALL_POLL_MS)
            }
        }
    }

    // ------------------------------------------------------------------ chats

    override fun startNewChat() {
        val id = OpenHandsChatStore.ID_PREFIX + UUID.randomUUID()
        openId = id
        openChat = null
        runId = null
        _messages.value = emptyList()
        _isStreaming.value = false
        _conversationError.value = null
        _isLoadingConversation.value = false
        store.attachments.value = emptyList()
        store.currentConversation.value = Conversation(
            id = id,
            title = "New Chat",
            modelId = _selectedModelId.value,
            sessionId = id,
            agent = AgentKind.OPENHANDS,
            workspaceUri = defaultWorkspaceUri()
        )
    }

    override fun selectConversation(id: String) {
        openId = id
        openChat = null
        runId = null
        _messages.value = emptyList()
        _conversationError.value = null
        _isLoadingConversation.value = true
        _conversations.value.find { it.id == id }?.let { store.currentConversation.value = it }
        backendScope.launch {
            val chat = withContext(Dispatchers.IO) { chats.load(id) }
            if (openId != id) return@launch
            if (chat == null) {
                startNewChat()
                return@launch
            }
            openChat = chat
            store.currentConversation.value = chat.toConversation()
            _messages.value = chat.messages
            if (chat.modelId.isNotBlank()) _selectedModelId.value = chat.modelId
            _isLoadingConversation.value = false
        }
    }

    override fun deleteConversation(id: String) {
        backendScope.launch(Dispatchers.IO) {
            chats.delete(id)
            reloadList()
        }
        if (openId == id) startNewChat()
    }

    override fun forkConversation(id: String) {
        backendScope.launch {
            val src = withContext(Dispatchers.IO) { chats.load(id) } ?: return@launch
            val copy = withContext(Dispatchers.IO) { chats.copy(src, src.title + " (fork)") }
            reloadList()
            selectConversation(copy.id)
        }
    }

    fun renameConversation(id: String, title: String) = edit(id) { it.copy(title = title, updatedAt = now()) }

    fun setArchived(id: String, archived: Boolean) = edit(id) { it.copy(archived = archived, updatedAt = now()) }

    fun selectModel(modelId: String) {
        _selectedModelId.value = modelId
        prefs.setModel(modelId)
        openChat?.let { chat -> edit(chat.id) { it.copy(modelId = modelId) } }
    }

    /** Messages of a chat that is not open (sidebar export, share, search). */
    suspend fun loadMessages(id: String): List<ChatMessage> =
        withContext(Dispatchers.IO) { chats.load(id)?.messages.orEmpty() }

    private fun edit(id: String, change: (OpenHandsChat) -> OpenHandsChat) {
        backendScope.launch {
            val current = openChat?.takeIf { it.id == id } ?: withContext(Dispatchers.IO) { chats.load(id) }
                ?: return@launch
            val changed = change(current)
            withContext(Dispatchers.IO) { chats.save(changed) }
            if (openChat?.id == id) {
                openChat = changed
                store.currentConversation.value = changed.toConversation()
            }
            reloadList()
        }
    }

    private fun reloadList() {
        _conversations.value = chats.list().map { it.toConversation() }
    }

    // ------------------------------------------------------------------ a turn

    override fun sendMessage(content: String) {
        val text = content.trim()
        if (text.isEmpty()) return
        if (_isStreaming.value) {
            _toasts.tryEmit("OpenHands is still working on the last message")
            return
        }
        if (_state.value.isBlocking) {
            _conversationError.value = _state.value.label + ": " + _state.value.advice
            return
        }
        val chatId = openId ?: return
        val files = store.attachments.value.map { it.path.ifBlank { it.name } }
        val chat = openChat?.takeIf { it.id == chatId }
            ?: OpenHandsChat(id = chatId, title = "New Chat", modelId = _selectedModelId.value)
        val user = ChatMessage(
            conversationId = chatId,
            role = MessageRole.USER,
            content = text,
            attachments = store.attachments.value
        )
        val first = chat.messages.none { it.role == MessageRole.USER }
        val updated = chat.copy(
            title = if (first) titleOf(text) else chat.title,
            messages = chat.messages + user,
            updatedAt = now()
        )
        openChat = updated
        _messages.value = updated.messages
        store.attachments.value = emptyList()
        _conversationError.value = null
        _isStreaming.value = true
        store.currentConversation.value = updated.toConversation()
        backendScope.launch {
            withContext(Dispatchers.IO) { chats.save(updated) }
            reloadList()
            client.run(promptFor(updated, text, files), workspacePath(updated.toConversation()))
                .onSuccess { id -> runId = id }
                .onFailure { error ->
                    _conversationError.value = error.message ?: "OpenHands did not start"
                    finishTurn(failed = true)
                }
        }
    }

    /** Runs the chat's last message again: the answers it already got are dropped first. */
    fun regenerateLastTurn() {
        val chat = openChat ?: return
        val lastUser = chat.messages.indexOfLast { it.role == MessageRole.USER }
        if (lastUser < 0) return
        if (_isStreaming.value) return
        val text = chat.messages[lastUser].content
        val trimmed = chat.copy(messages = chat.messages.take(lastUser), updatedAt = now())
        openChat = trimmed
        _messages.value = trimmed.messages
        backendScope.launch { withContext(Dispatchers.IO) { chats.save(trimmed) } }
        sendMessage(text)
    }

    override fun stopStreaming() {
        backendScope.launch {
            client.stop()
            finishTurn(failed = false)
        }
    }

    private fun handleFrame(frame: JsonObject) {
        val type = frame.str("type").orEmpty()
        val id = frame.str("run_id").orEmpty()
        when (type) {
            "bridge_state" -> {
                if (id.isNotBlank() && runId != null && id != runId) return
                when (frame.str("state")) {
                    "running" -> {
                        _isStreaming.value = true
                        if (id.isNotBlank()) runId = id
                    }
                    "done" -> if (_isStreaming.value) finishTurn(failed = false)
                    "failed" -> {
                        val error = frame.str("error").orEmpty()
                        if (error.isNotBlank()) _conversationError.value = error
                        finishTurn(failed = error.isNotBlank())
                    }
                }
            }
            "line" -> frame["data"]?.obj()?.let { onEvent(it) }
            "text" -> onLine(frame.str("text").orEmpty())
        }
    }

    /** One event of the CLI: an action (a card), its observation (the card's result), or a message. */
    private fun onEvent(event: JsonObject) {
        val action = event.str("action").orEmpty()
        val observation = event.str("observation").orEmpty()
        val message = event.str("message").orEmpty()
        val args = event["args"]?.obj()
        when {
            action.isNotBlank() -> {
                val command = args?.str("command").orEmpty()
                    .ifBlank { args?.str("path").orEmpty() }
                    .ifBlank { args?.str("url").orEmpty() }
                    .ifBlank { message }
                appendToolCall(
                    ToolCall(
                        name = action,
                        toolType = toolTypeOf(action),
                        command = command,
                        status = "RUNNING",
                        filePath = args?.str("path")?.ifBlank { null },
                        createdFile = action.contains("create", ignoreCase = true)
                    ),
                    args?.str("thought")?.ifBlank { null }
                )
            }
            observation.isNotBlank() -> {
                val content = event.str("content").orEmpty().ifBlank { message }
                completeToolCall(observation, content, event["extras"]?.obj()?.long("exit_code")?.toInt())
            }
            message.isNotBlank() -> appendAssistantText(message)
        }
    }

    /** A printed line that is not a JSON event: a warning, a traceback, a library's log. */
    private fun onLine(line: String) {
        val text = line.trim()
        if (text.isEmpty()) return
        val failed = text.startsWith("Traceback") || text.contains("Error:") || text.contains("error:")
        if (failed) {
            appendToolCall(
                ToolCall(
                    name = "log",
                    toolType = ToolType.SYSTEM_NOTIFICATION,
                    command = text.lines().last().take(400),
                    output = text,
                    status = "FAILED"
                ),
                null
            )
        } else {
            appendThought(text)
        }
    }

    private fun appendAssistantText(text: String) {
        val chatId = openId ?: return
        val list = _messages.value
        val last = list.lastOrNull()
        if (last != null && last.role == MessageRole.ASSISTANT && last.isStreaming) {
            val content = if (last.content.isEmpty()) text else last.content + "\n" + text
            _messages.value = list.dropLast(1) + last.copy(content = content)
        } else {
            _messages.value = list + ChatMessage(
                conversationId = chatId,
                role = MessageRole.ASSISTANT,
                content = text,
                isStreaming = true,
                modelId = _selectedModelId.value.ifBlank { null }
            )
        }
    }

    private fun appendThought(text: String) {
        val chatId = openId ?: return
        val list = _messages.value
        val last = list.lastOrNull()
        if (last != null && last.role == MessageRole.ASSISTANT && last.isStreaming) {
            val thought = last.thoughtText?.let { if (it.isEmpty()) text else it + "\n" + text } ?: text
            _messages.value = list.dropLast(1) + last.copy(thoughtText = thought)
        } else {
            _messages.value = list + ChatMessage(
                conversationId = chatId,
                role = MessageRole.ASSISTANT,
                content = "",
                thoughtText = text,
                isStreaming = true,
                modelId = _selectedModelId.value.ifBlank { null }
            )
        }
    }

    private fun appendToolCall(call: ToolCall, thought: String?) {
        val chatId = openId ?: return
        val list = _messages.value
        val last = list.lastOrNull()
        if (last != null && last.role == MessageRole.ASSISTANT && last.isStreaming) {
            val thoughtText = thought?.let { t -> last.thoughtText?.let { it + "\n" + t } ?: t } ?: last.thoughtText
            _messages.value = list.dropLast(1) +
                last.copy(toolCalls = last.toolCalls + call, thoughtText = thoughtText)
        } else {
            _messages.value = list + ChatMessage(
                conversationId = chatId,
                role = MessageRole.ASSISTANT,
                content = "",
                toolCalls = listOf(call),
                thoughtText = thought,
                isStreaming = true,
                modelId = _selectedModelId.value.ifBlank { null }
            )
        }
    }

    private fun completeToolCall(kind: String, output: String, exitCode: Int?) {
        val list = _messages.value
        val message = list.lastOrNull()?.takeIf { it.role == MessageRole.ASSISTANT } ?: return
        val index = message.toolCalls.indexOfLast { it.status == "RUNNING" }
        if (index < 0) {
            if (output.isNotBlank()) appendAssistantText(output)
            return
        }
        val call = message.toolCalls[index]
        val updated = call.copy(
            name = call.name.ifBlank { kind },
            output = output,
            exitCode = exitCode,
            status = if (exitCode != null && exitCode != 0) "FAILED" else "SUCCESS"
        )
        _messages.value = list.dropLast(1) +
            message.copy(toolCalls = message.toolCalls.toMutableList().also { it[index] = updated })
    }

    /** Ends the turn: the streamed message stops, the chat is saved, the screen hears about it. */
    private fun finishTurn(failed: Boolean) {
        val chatId = openId
        _isStreaming.value = false
        runId = null
        val list = _messages.value.map { m ->
            if (m.role == MessageRole.ASSISTANT && m.isStreaming) m.copy(isStreaming = false) else m
        }
        _messages.value = list
        val chat = openChat
        if (chat != null && chatId != null) {
            val updated = chat.copy(messages = list, updatedAt = now())
            openChat = updated
            store.currentConversation.value = updated.toConversation()
            backendScope.launch {
                withContext(Dispatchers.IO) { chats.save(updated) }
                reloadList()
            }
        }
        if (chatId != null) store.onTurnEnded(kind, chatId, true, false)
        onTurnFinished()
        if (failed) refreshStatus()
    }

    // ------------------------------------------------------------------ prompt

    /**
     * What the CLI is asked: the message, the files attached to it, and — from the second message on — the chat so far,
     * which a turn of its own would not otherwise know.
     */
    private fun promptFor(chat: OpenHandsChat, text: String, files: List<String>): String {
        val builder = StringBuilder()
        val earlier = chat.messages.dropLast(1).filter {
            (it.role == MessageRole.USER || it.role == MessageRole.ASSISTANT) && !it.isStreaming
        }
        if (earlier.isNotEmpty()) {
            builder.append("Earlier in this chat:\n")
            var budget = HISTORY_BUDGET
            for (m in earlier.takeLast(HISTORY_MESSAGES)) {
                val body = m.content.trim().ifBlank { continue }
                val line = (if (m.role == MessageRole.USER) "User: " else "You: ") +
                    body.take(MAX_TURN_CHARS.coerceAtMost(budget))
                if (budget - line.length < 0) break
                builder.append(line).append('\n')
                budget -= line.length
            }
            builder.append('\n')
        }
        builder.append(text)
        if (files.isNotEmpty()) builder.append("\n\nThe user attached: ").append(files.joinToString(", "))
        return builder.toString()
    }

    private fun titleOf(text: String): String =
        text.lineSequence().first().trim().take(60).ifBlank { "New Chat" }

    private fun workspacePath(conversation: Conversation): String {
        val path = conversation.workspaceUri.removePrefix("file://")
        if (path.startsWith("/")) return path
        val active = ai.antigem.data.daemon.IdeDaemonManager.activeProject.value?.path.orEmpty()
        return if (active.startsWith("/")) active else ""
    }

    private fun defaultWorkspaceUri(): String {
        val path = ai.antigem.data.daemon.IdeDaemonManager.activeProject.value?.path.orEmpty()
        return if (path.isBlank()) "" else if (path.startsWith("file://")) path else "file://$path"
    }

    private fun modelOf(id: String): AiModel = AiModel(
        id = id,
        displayName = id.substringAfterLast('/'),
        family = if (id.contains("claude", ignoreCase = true) || id.contains("anthropic", ignoreCase = true)) {
            ModelFamily.CLAUDE
        } else {
            ModelFamily.GEMINI
        }
    )

    /** The card a tool's name gets: the SDK's own names first, then the aliases other builds print. */
    private fun toolTypeOf(action: String): ToolType = when (action.lowercase()) {
        "terminal", "bash", "run", "execute_bash", "shell", "cmd" -> ToolType.BASH
        "file_editor", "read", "view", "read_file" -> ToolType.VIEW_FILE
        "list_dir", "ls" -> ToolType.LIST_DIR
        "grep", "grep_search" -> ToolType.GREP_SEARCH
        "glob", "find" -> ToolType.FIND
        "write", "edit", "str_replace", "str_replace_editor", "apply_patch", "edit_file", "create_file" ->
            ToolType.EDIT_FILE
        "browser", "browser_tool_set", "browse", "read_url", "fetch" -> ToolType.READ_URL
        "web_search", "search" -> ToolType.SEARCH_WEB
        "think", "task_tracker", "finish", "delegate", "todo_write" -> ToolType.SYSTEM_NOTIFICATION
        else -> ToolType.UNKNOWN
    }

    private fun now() = System.currentTimeMillis()

    private fun OpenHandsChat.toConversation(): Conversation = Conversation(
        id = id,
        title = title,
        modelId = modelId,
        sessionId = id,
        createdAt = createdAt,
        updatedAt = updatedAt,
        archived = archived,
        agent = AgentKind.OPENHANDS,
        workspaceUri = defaultWorkspaceUri()
    )

    companion object {
        private const val TAG = "OpenHandsChat"
        private const val SOCKET_RETRY_MS = 5_000L
        private const val INSTALL_POLL_MS = 1_500L
        private const val HISTORY_MESSAGES = 12
        private const val HISTORY_BUDGET = 6_000
        private const val MAX_TURN_CHARS = 1_500
    }
}
