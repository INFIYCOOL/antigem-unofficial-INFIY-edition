package ai.antigem.data.websync.sync

import android.app.Application
import ai.antigem.data.checkpoint.CheckpointDeleteResult
import ai.antigem.data.checkpoint.CheckpointPreview
import ai.antigem.data.checkpoint.CheckpointProjectInfo
import ai.antigem.data.checkpoint.CheckpointSettings
import ai.antigem.data.checkpoint.CheckpointSummary
import ai.antigem.data.checkpoint.ProjectCheckpoints
import ai.antigem.data.context.GlobalContext
import ai.antigem.data.memory.AgentMemory
import ai.antigem.data.memory.MemoryBridgeClient
import ai.antigem.data.remote.CustomSlashCommand
import ai.antigem.data.remote.CustomSlashCommands
import ai.antigem.domain.model.AgentKind
import ai.antigem.ui.browser.BrowserExtension
import ai.antigem.ui.browser.BrowserExtensionManager
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import java.net.URLDecoder
import java.net.URLEncoder
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * Phase 2 Web Sync Settings handler covering:
 * - `GLOBAL_CONTEXT`
 * - `AGENT_MEMORY`
 * - `AGENT_HISTORY`
 * - `SLASH_COMMANDS`
 * - `PROJECT_CHECKPOINTS` and `PROJECT_CHECKPOINTS:<encodedPath>`
 */
class Phase2ContextPageHandler(
    private val application: Application,
    private val adapter: Adapter = DefaultAdapter(application)
) : SettingsPageHandler {

    interface Adapter {
        // Global Context
        fun initGlobalContext()
        fun getBuiltInEnabled(): Boolean
        fun setBuiltInEnabled(enabled: Boolean)
        fun getRunPlace(): GlobalContext.RunPlace
        fun getBuiltInText(): String
        fun getGlobalContextEntries(): List<GlobalContext.Entry>
        fun upsertGlobalContextEntry(entry: GlobalContext.Entry)
        fun deleteGlobalContextEntry(id: String)

        // Agent Memory & History
        fun initAgentMemory()
        fun isMemoryEnabled(): Boolean
        fun setMemoryEnabled(enabled: Boolean)
        fun getMemoryAgents(): Set<AgentKind>
        fun setMemoryAgent(agent: AgentKind, enabled: Boolean)
        fun getMemoryListLimit(): Int
        fun setMemoryListLimit(limit: Int)
        fun getSaveHistory(): Boolean
        fun setSaveHistory(enabled: Boolean)
        fun notifyMemoryChanged()
        suspend fun listMemories(): Result<Pair<String, List<MemoryBridgeClient.Memory>>>
        suspend fun saveMemory(
            id: String?,
            file: String,
            scope: String,
            project: String?,
            mode: String,
            description: String,
            text: String
        ): Result<MemoryBridgeClient.Memory>
        suspend fun deleteMemory(id: String): Result<Unit>
        suspend fun listHistory(): Result<List<MemoryBridgeClient.HistoryChat>>
        suspend fun getHistoryChat(chatId: String): Result<Pair<MemoryBridgeClient.HistoryChat, String>>
        suspend fun saveHistoryChat(chatId: String, text: String): Result<MemoryBridgeClient.HistoryChat>
        suspend fun deleteHistoryChat(chatId: String): Result<Unit>
        suspend fun clearHistory(): Result<Int>

        // Slash Commands
        fun initSlashCommands()
        fun getSlashCommands(): List<CustomSlashCommand>
        fun isDefaultSlashCommand(name: String): Boolean
        fun restoreDefaultSlashCommands()
        fun saveSlashCommand(command: CustomSlashCommand, previousName: String? = null)
        fun deleteSlashCommand(name: String)
        fun getBrowserExtensions(): List<BrowserExtension>

        // Project Checkpoints
        fun getCheckpointSettings(): CheckpointSettings?
        suspend fun refreshCheckpointSettings(): Result<CheckpointSettings>
        suspend fun updateCheckpointSettings(
            mode: String? = null,
            retentionDays: Int? = null,
            maxPerChat: Int? = null,
            maxProjectMb: Int? = null,
            maxFileMb: Int? = null
        ): Result<CheckpointSettings>
        suspend fun getCheckpointProjects(): Result<List<CheckpointProjectInfo>>
        suspend fun setCheckpointDecision(path: String, decision: String): Result<Unit>
        suspend fun getCheckpointHistory(path: String): Result<List<CheckpointSummary>>
        suspend fun restoreCheckpoint(path: String, id: String): Result<CheckpointPreview>
        suspend fun deleteCheckpoints(
            path: String,
            ids: List<String>? = null,
            olderThanDays: Int? = null,
            all: Boolean = false,
            forget: Boolean = false
        ): Result<CheckpointDeleteResult>
    }

    class DefaultAdapter(private val application: Application) : Adapter {
        override fun initGlobalContext() = GlobalContext.init(application)
        override fun getBuiltInEnabled(): Boolean = GlobalContext.builtInEnabled.value
        override fun setBuiltInEnabled(enabled: Boolean) = GlobalContext.setBuiltInEnabled(enabled)
        override fun getRunPlace(): GlobalContext.RunPlace = GlobalContext.runPlace
        override fun getBuiltInText(): String = GlobalContext.builtInText()
        override fun getGlobalContextEntries(): List<GlobalContext.Entry> = GlobalContext.entries.value
        override fun upsertGlobalContextEntry(entry: GlobalContext.Entry) = GlobalContext.upsert(entry)
        override fun deleteGlobalContextEntry(id: String) = GlobalContext.delete(id)

        override fun initAgentMemory() = AgentMemory.init(application)
        override fun isMemoryEnabled(): Boolean = AgentMemory.enabled.value
        override fun setMemoryEnabled(enabled: Boolean) = AgentMemory.setEnabled(enabled)
        override fun getMemoryAgents(): Set<AgentKind> = AgentMemory.agents.value
        override fun setMemoryAgent(agent: AgentKind, enabled: Boolean) = AgentMemory.setAgent(agent, enabled)
        override fun getMemoryListLimit(): Int = AgentMemory.listLimit.value
        override fun setMemoryListLimit(limit: Int) = AgentMemory.setListLimit(limit)
        override fun getSaveHistory(): Boolean = AgentMemory.saveHistory.value
        override fun setSaveHistory(enabled: Boolean) = AgentMemory.setSaveHistory(enabled)
        override fun notifyMemoryChanged() = AgentMemory.changed()
        override suspend fun listMemories(): Result<Pair<String, List<MemoryBridgeClient.Memory>>> =
            MemoryBridgeClient.list()

        override suspend fun saveMemory(
            id: String?,
            file: String,
            scope: String,
            project: String?,
            mode: String,
            description: String,
            text: String
        ): Result<MemoryBridgeClient.Memory> =
            MemoryBridgeClient.save(id, file, scope, project, mode, description, text)

        override suspend fun deleteMemory(id: String): Result<Unit> = MemoryBridgeClient.delete(id)
        override suspend fun listHistory(): Result<List<MemoryBridgeClient.HistoryChat>> =
            MemoryBridgeClient.historyList()

        override suspend fun getHistoryChat(chatId: String): Result<Pair<MemoryBridgeClient.HistoryChat, String>> =
            MemoryBridgeClient.historyGet(chatId)

        override suspend fun saveHistoryChat(chatId: String, text: String): Result<MemoryBridgeClient.HistoryChat> =
            MemoryBridgeClient.historySave(chatId, text)

        override suspend fun deleteHistoryChat(chatId: String): Result<Unit> =
            MemoryBridgeClient.deleteHistory(chatId)

        override suspend fun clearHistory(): Result<Int> = MemoryBridgeClient.historyClear()

        override fun initSlashCommands() = CustomSlashCommands.init(application)
        override fun getSlashCommands(): List<CustomSlashCommand> = CustomSlashCommands.commands.toList()
        override fun isDefaultSlashCommand(name: String): Boolean = CustomSlashCommands.isDefault(name)
        override fun restoreDefaultSlashCommands() = CustomSlashCommands.restoreDefaults()
        override fun saveSlashCommand(command: CustomSlashCommand, previousName: String?) =
            CustomSlashCommands.save(command, previousName)

        override fun deleteSlashCommand(name: String) = CustomSlashCommands.delete(name)
        override fun getBrowserExtensions(): List<BrowserExtension> =
            BrowserExtensionManager.instance.extensions.toList()

        override fun getCheckpointSettings(): CheckpointSettings? = ProjectCheckpoints.settings.value
        override suspend fun refreshCheckpointSettings(): Result<CheckpointSettings> =
            ProjectCheckpoints.refreshSettings()

        override suspend fun updateCheckpointSettings(
            mode: String?,
            retentionDays: Int?,
            maxPerChat: Int?,
            maxProjectMb: Int?,
            maxFileMb: Int?
        ): Result<CheckpointSettings> = ProjectCheckpoints.updateSettings(
            mode = mode,
            retentionDays = retentionDays,
            maxPerChat = maxPerChat,
            maxProjectMb = maxProjectMb,
            maxFileMb = maxFileMb
        )

        override suspend fun getCheckpointProjects(): Result<List<CheckpointProjectInfo>> =
            ProjectCheckpoints.projects()

        override suspend fun setCheckpointDecision(path: String, decision: String): Result<Unit> =
            ProjectCheckpoints.setDecision(path, decision).map { }

        override suspend fun getCheckpointHistory(path: String): Result<List<CheckpointSummary>> =
            ProjectCheckpoints.history(path)

        override suspend fun restoreCheckpoint(path: String, id: String): Result<CheckpointPreview> =
            ProjectCheckpoints.restore(path, id)

        override suspend fun deleteCheckpoints(
            path: String,
            ids: List<String>?,
            olderThanDays: Int?,
            all: Boolean,
            forget: Boolean
        ): Result<CheckpointDeleteResult> =
            ProjectCheckpoints.delete(path, ids = ids, olderThanDays = olderThanDays, all = all, forget = forget)
    }

    override val supportedPages: Set<String> = setOf(
        PAGE_GLOBAL_CONTEXT,
        PAGE_AGENT_MEMORY,
        PAGE_AGENT_HISTORY,
        PAGE_SLASH_COMMANDS,
        PAGE_PROJECT_CHECKPOINTS,
        "$PAGE_PROJECT_CHECKPOINTS:*"
    )

    @Volatile
    private var historyFilter: String = ""

    @Volatile
    private var openedChatId: String? = null

    @Volatile
    private var openedChatMeta: MemoryBridgeClient.HistoryChat? = null

    @Volatile
    private var openedChatText: String? = null

    @Volatile
    private var openedChatError: String? = null

    @Volatile
    private var selectedCheckpointProject: String? = null

    override suspend fun buildPage(pageId: String): JsonObject? = when {
        pageId == PAGE_GLOBAL_CONTEXT -> buildGlobalContextPage()
        pageId == PAGE_AGENT_MEMORY -> buildAgentMemoryPage()
        pageId == PAGE_AGENT_HISTORY -> buildAgentHistoryPage()
        pageId == PAGE_SLASH_COMMANDS -> buildSlashCommandsPage()
        pageId == PAGE_PROJECT_CHECKPOINTS -> buildProjectCheckpointsPage()
        pageId.startsWith("$PAGE_PROJECT_CHECKPOINTS:") -> buildProjectCheckpointHistorySubpage(pageId)
        else -> null
    }

    override suspend fun handleAction(
        pageId: String,
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult = when {
        pageId == PAGE_GLOBAL_CONTEXT -> handleGlobalContextAction(itemId, rowId, actionId, values)
        pageId == PAGE_AGENT_MEMORY -> handleAgentMemoryAction(itemId, rowId, actionId, values)
        pageId == PAGE_AGENT_HISTORY -> handleAgentHistoryAction(itemId, rowId, actionId)
        pageId == PAGE_SLASH_COMMANDS -> handleSlashCommandsAction(itemId, rowId, actionId, values)
        pageId == PAGE_PROJECT_CHECKPOINTS || pageId.startsWith("$PAGE_PROJECT_CHECKPOINTS:") ->
            handleCheckpointsAction(pageId, itemId, rowId, actionId, values)
        else -> WebSyncActionResult(
            ok = false,
            message = "Unknown settings page: $pageId",
            level = "error",
            refreshPage = false
        )
    }

    override suspend fun handleChange(
        pageId: String,
        itemId: String,
        rowId: String?,
        value: JsonElement?
    ): WebSyncActionResult = when (pageId) {
        PAGE_GLOBAL_CONTEXT -> handleGlobalContextChange(itemId, rowId, value)
        PAGE_AGENT_MEMORY -> handleAgentMemoryChange(itemId, value)
        PAGE_AGENT_HISTORY -> handleAgentHistoryChange(itemId, value)
        PAGE_PROJECT_CHECKPOINTS -> handleCheckpointsChange(itemId, rowId, value)
        else -> WebSyncActionResult(
            ok = false,
            message = "Setting change not supported on $pageId",
            level = "warning",
            refreshPage = false
        )
    }

    // ------------------------------------------------------------------ GLOBAL_CONTEXT

    private fun buildGlobalContextPage(): JsonObject {
        adapter.initGlobalContext()
        val builtInOn = adapter.getBuiltInEnabled()
        val runPlace = adapter.getRunPlace()
        val builtInText = adapter.getBuiltInText()
        val entries = adapter.getGlobalContextEntries()

        val rows = entries.map { e ->
            val preview = e.text.trim().replace('\n', ' ').take(80)
            val whenLabel = if (e.everyMessage) "Every message" else "First message"
            val jarvisPart = if (e.forJarvis) " · Jarvis too" else ""
            val subtitle = if (preview.isNotBlank()) "$whenLabel$jarvisPart — $preview" else "$whenLabel$jarvisPart"
            WebSyncPageSchema.listRow(
                id = e.id,
                title = e.title.ifBlank { "Untitled" },
                subtitle = subtitle,
                status = if (e.enabled) "Active" else "Off",
                statusTone = if (e.enabled) "ok" else "muted",
                toggle = e.enabled,
                actions = listOf(
                    WebSyncPageSchema.rowAction(
                        id = "edit",
                        label = "Edit",
                        form = globalContextForm(
                            title = e.title,
                            text = e.text,
                            everyMessage = e.everyMessage,
                            forJarvis = e.forJarvis
                        )
                    ),
                    WebSyncPageSchema.rowAction(
                        id = "delete",
                        label = "Delete",
                        danger = true,
                        confirm = "Delete this context entry?"
                    )
                )
            )
        }

        return WebSyncPageSchema.page(
            id = PAGE_GLOBAL_CONTEXT,
            title = "Global Context",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "gc_builtin",
                    title = "Built-in Context",
                    description = "Hidden instructions sent automatically in front of chats",
                    items = listOf(
                        WebSyncPageSchema.toggleItem(
                            id = "gc_builtin_enabled",
                            label = "Built-in Context",
                            value = builtInOn,
                            description = "Read-only environment and display guide sent on the first message"
                        ),
                        WebSyncPageSchema.infoItem(
                            id = "gc_run_place",
                            label = "Active Environment",
                            value = runPlace.name,
                            description = runPlaceDescription(runPlace)
                        ),
                        WebSyncPageSchema.textItem(
                            id = "gc_builtin_preview",
                            label = "Built-in Prompt Preview",
                            value = builtInText,
                            description = "Exact text included when built-in context is enabled",
                            multiline = true,
                            rows = 10,
                            code = true,
                            disabled = true
                        )
                    )
                ),
                WebSyncPageSchema.section(
                    id = "gc_entries",
                    title = "Your Context",
                    description = "Custom instructions shared across every agent",
                    items = listOf(
                        WebSyncPageSchema.listItem(
                            id = "gc_list",
                            label = "Custom Context Entries",
                            rows = rows,
                            emptyText = "No custom context entries yet",
                            addLabel = "Add Context",
                            addForm = globalContextForm()
                        )
                    )
                )
            )
        )
    }

    private fun globalContextForm(
        title: String = "",
        text: String = "",
        everyMessage: Boolean = false,
        forJarvis: Boolean = false
    ): List<JsonObject> = listOf(
        WebSyncPageSchema.formField(
            id = "title",
            label = "Title",
            kind = "text",
            value = title,
            placeholder = "e.g. Language"
        ),
        WebSyncPageSchema.formField(
            id = "text",
            label = "Instructions",
            kind = "multiline",
            value = text,
            placeholder = "What the agent should know or do",
            required = true
        ),
        WebSyncPageSchema.formField(
            id = "when",
            label = "When to Send",
            kind = "select",
            value = if (everyMessage) "every" else "first",
            options = listOf(
                SettingOptionData("first", "First message", "Sent once at the start of each chat"),
                SettingOptionData("every", "Every message", "Sent with every message")
            )
        ),
        WebSyncPageSchema.formField(
            id = "forJarvis",
            label = "Also for Jarvis",
            kind = "toggle",
            value = if (forJarvis) "true" else "false"
        )
    )

    private fun runPlaceDescription(runPlace: GlobalContext.RunPlace): String = when (runPlace) {
        GlobalContext.RunPlace.ANTIGEM -> "AntiGem's built-in environment on this phone"
        GlobalContext.RunPlace.CHROOT -> "Ubuntu chroot on this phone"
        GlobalContext.RunPlace.SERVER -> "Remote server"
        GlobalContext.RunPlace.PC -> "Computer through Connect to PC"
    }

    private fun handleGlobalContextChange(
        itemId: String,
        rowId: String?,
        value: JsonElement?
    ): WebSyncActionResult {
        adapter.initGlobalContext()
        return when (itemId) {
            "gc_builtin_enabled" -> {
                val on = value.asBool()
                    ?: return WebSyncActionResult(ok = false, message = "Expected boolean value", refreshPage = false)
                adapter.setBuiltInEnabled(on)
                WebSyncActionResult(ok = true, message = if (on) "Built-in context enabled" else "Built-in context disabled")
            }
            "gc_list" -> {
                val id = rowId?.takeIf { it.isNotBlank() }
                    ?: return WebSyncActionResult(ok = false, message = "Missing entry id", refreshPage = false)
                val on = value.asBool()
                    ?: return WebSyncActionResult(ok = false, message = "Expected boolean value", refreshPage = false)
                val entry = adapter.getGlobalContextEntries().firstOrNull { it.id == id }
                    ?: return WebSyncActionResult(ok = false, message = "Context entry not found", refreshPage = false)
                adapter.upsertGlobalContextEntry(entry.copy(enabled = on))
                WebSyncActionResult(ok = true)
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
        }
    }

    private fun handleGlobalContextAction(
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult {
        adapter.initGlobalContext()
        if (itemId != "gc_list") {
            return WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
        }
        return when (actionId) {
            "add" -> {
                val title = values.str("title").trim()
                val text = values.str("text").trim()
                if (text.isBlank()) {
                    return WebSyncActionResult(ok = false, message = "Instructions cannot be blank", refreshPage = false)
                }
                val every = values.str("when", "first") == "every"
                val forJarvis = values.bool("forJarvis")
                adapter.upsertGlobalContextEntry(
                    GlobalContext.Entry(
                        title = title,
                        text = text,
                        enabled = true,
                        everyMessage = every,
                        forJarvis = forJarvis
                    )
                )
                WebSyncActionResult(ok = true, message = "Added context entry")
            }
            "edit" -> {
                val id = rowId?.takeIf { it.isNotBlank() }
                    ?: return WebSyncActionResult(ok = false, message = "Missing entry id", refreshPage = false)
                val existing = adapter.getGlobalContextEntries().firstOrNull { it.id == id }
                    ?: return WebSyncActionResult(ok = false, message = "Context entry not found", refreshPage = false)
                val title = values.str("title").trim()
                val text = values.str("text").trim()
                if (text.isBlank()) {
                    return WebSyncActionResult(ok = false, message = "Instructions cannot be blank", refreshPage = false)
                }
                val every = values.str("when", if (existing.everyMessage) "every" else "first") == "every"
                val forJarvis = values.bool("forJarvis", existing.forJarvis)
                adapter.upsertGlobalContextEntry(
                    existing.copy(
                        title = title,
                        text = text,
                        everyMessage = every,
                        forJarvis = forJarvis
                    )
                )
                WebSyncActionResult(ok = true, message = "Updated context entry")
            }
            "delete" -> {
                val id = rowId?.takeIf { it.isNotBlank() }
                    ?: return WebSyncActionResult(ok = false, message = "Missing entry id", refreshPage = false)
                adapter.deleteGlobalContextEntry(id)
                WebSyncActionResult(ok = true, message = "Deleted context entry")
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown action: $actionId", refreshPage = false)
        }
    }

    // ------------------------------------------------------------------ AGENT_MEMORY

    private suspend fun buildAgentMemoryPage(): JsonObject {
        adapter.initAgentMemory()
        val enabled = adapter.isMemoryEnabled()
        val selectedAgents = adapter.getMemoryAgents().map { it.name }
        val limit = adapter.getMemoryListLimit()
        val saveHistory = adapter.getSaveHistory()

        val settingsItems = buildList {
            add(
                WebSyncPageSchema.toggleItem(
                    id = "mem_enabled",
                    label = "Agent Memory",
                    value = enabled,
                    description = "Memories every agent keeps across chats"
                )
            )
            if (enabled) {
                add(
                    WebSyncPageSchema.checklistItem(
                        id = "mem_agents",
                        label = "Use With",
                        values = selectedAgents,
                        options = AgentKind.entries.map { SettingOptionData(it.name, agentLabel(it)) },
                        description = "Choose which agents receive and save memories"
                    )
                )
                val limitPresets = (listOf(0, 3, 5, 10, 15, 20, 30) + limit).distinct().sorted()
                add(
                    WebSyncPageSchema.selectItem(
                        id = "mem_list_limit",
                        label = "Memories Listed Per Chat",
                        value = limit.toString(),
                        options = limitPresets.map { n ->
                            SettingOptionData(n.toString(), if (n == 0) "0 (Always only)" else n.toString())
                        },
                        description = "How many passive memories are listed on a chat's first message"
                    )
                )
                add(
                    WebSyncPageSchema.toggleItem(
                        id = "mem_save_history",
                        label = "Save Chat History",
                        value = saveHistory,
                        description = "Keep a cleaned copy of every chat that agents can search"
                    )
                )
                add(
                    WebSyncPageSchema.pageItem(
                        id = PAGE_AGENT_HISTORY,
                        label = "Saved Chats",
                        description = "Read, edit, or remove saved chat history",
                        icon = "history"
                    )
                )
            }
        }

        val listResult = adapter.listMemories()
        val entriesItems = if (listResult.isFailure) {
            val errMsg = listResult.exceptionOrNull()?.message ?: "Could not reach the bridge"
            listOf(
                WebSyncPageSchema.infoItem(
                    id = "mem_error",
                    label = "Bridge",
                    value = errMsg,
                    tone = "error",
                    description = "Saved memories live on the bridge. Start or reconnect the bridge and refresh."
                ),
                WebSyncPageSchema.buttonItem(
                    id = "refresh_memory",
                    label = "Refresh",
                    description = "Retry loading saved memories from the bridge"
                )
            )
        } else {
            val (root, memories) = listResult.getOrThrow()
            val sorted = memories.sortedWith(
                compareByDescending<MemoryBridgeClient.Memory> { it.isAlways }
                    .thenByDescending { it.updated }
            )
            val rows = sorted.map { m ->
                val modeText = if (m.isAlways) "Always" else "Passive"
                val scopeText = if (m.isProject) {
                    m.projectName.ifBlank { m.project.ifBlank { "One project" } }
                } else {
                    "All projects"
                }
                val descPart = if (m.description.isNotBlank()) " — ${m.description.trim()}" else ""
                WebSyncPageSchema.listRow(
                    id = m.id,
                    title = m.name.ifBlank { "Untitled" },
                    subtitle = "$modeText · $scopeText$descPart",
                    status = modeText,
                    statusTone = if (m.isAlways) "ok" else "muted",
                    actions = listOf(
                        WebSyncPageSchema.rowAction(
                            id = "edit",
                            label = "Edit",
                            form = memoryForm(
                                name = m.name,
                                description = m.description,
                                text = m.text,
                                mode = if (m.isAlways) "always" else "passive",
                                scope = if (m.isProject) "project" else "global",
                                project = m.project
                            )
                        ),
                        WebSyncPageSchema.rowAction(
                            id = "delete",
                            label = "Delete",
                            danger = true,
                            confirm = "Delete memory \"${m.name.ifBlank { "Untitled" }}\"?"
                        )
                    )
                )
            }
            buildList {
                if (root.isNotBlank()) {
                    add(
                        WebSyncPageSchema.infoItem(
                            id = "mem_root",
                            label = "Storage Folder",
                            value = root,
                            tone = "muted"
                        )
                    )
                }
                add(
                    WebSyncPageSchema.listItem(
                        id = "mem_list",
                        label = "Saved Memories",
                        rows = rows,
                        emptyText = "No memories yet",
                        addLabel = "New Memory",
                        addForm = memoryForm()
                    )
                )
                add(
                    WebSyncPageSchema.buttonItem(
                        id = "refresh_memory",
                        label = "Refresh"
                    )
                )
            }
        }

        return WebSyncPageSchema.page(
            id = PAGE_AGENT_MEMORY,
            title = "Agent Memory",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "mem_settings",
                    title = "Memory Settings",
                    items = settingsItems
                ),
                WebSyncPageSchema.section(
                    id = "mem_entries",
                    title = "Saved Memories",
                    items = entriesItems
                )
            )
        )
    }

    private fun memoryForm(
        name: String = "",
        description: String = "",
        text: String = "",
        mode: String = "passive",
        scope: String = "global",
        project: String = ""
    ): List<JsonObject> = listOf(
        WebSyncPageSchema.formField(
            id = "name",
            label = "Name",
            kind = "text",
            value = name,
            placeholder = "Short name",
            required = true
        ),
        WebSyncPageSchema.formField(
            id = "description",
            label = "Description",
            kind = "text",
            value = description,
            placeholder = "One line: what it is about"
        ),
        WebSyncPageSchema.formField(
            id = "text",
            label = "Memory Content",
            kind = "multiline",
            value = text,
            placeholder = "What the agents should remember",
            required = true
        ),
        WebSyncPageSchema.formField(
            id = "mode",
            label = "Mode",
            kind = "select",
            value = mode,
            options = listOf(
                SettingOptionData("passive", "Passive", "Listed when relevant; the agent reads it if needed"),
                SettingOptionData("always", "Always", "Every chat gets it in full")
            )
        ),
        WebSyncPageSchema.formField(
            id = "scope",
            label = "Scope",
            kind = "select",
            value = scope,
            options = listOf(
                SettingOptionData("global", "All projects", "Any chat can get it"),
                SettingOptionData("project", "One project", "Only chats in that project folder")
            )
        ),
        WebSyncPageSchema.formField(
            id = "project",
            label = "Project Folder",
            kind = "text",
            value = project,
            placeholder = "/path/to/project",
            showWhenField = "scope",
            showWhenValues = listOf("project")
        )
    )

    private fun handleAgentMemoryChange(itemId: String, value: JsonElement?): WebSyncActionResult {
        adapter.initAgentMemory()
        return when (itemId) {
            "mem_enabled" -> {
                val on = value.asBool()
                    ?: return WebSyncActionResult(ok = false, message = "Expected boolean value", refreshPage = false)
                adapter.setMemoryEnabled(on)
                WebSyncActionResult(ok = true, message = if (on) "Agent memory enabled" else "Agent memory disabled")
            }
            "mem_agents" -> {
                val selected = value.asStrList()?.toSet()
                    ?: return WebSyncActionResult(ok = false, message = "Expected agent list", refreshPage = false)
                AgentKind.entries.forEach { kind ->
                    adapter.setMemoryAgent(kind, kind.name in selected)
                }
                WebSyncActionResult(ok = true)
            }
            "mem_list_limit" -> {
                val limit = value.asInt()
                    ?: return WebSyncActionResult(ok = false, message = "Expected integer limit", refreshPage = false)
                if (limit !in 0..AgentMemory.MAX_LIST_LIMIT) {
                    return WebSyncActionResult(
                        ok = false,
                        message = "Limit must be between 0 and ${AgentMemory.MAX_LIST_LIMIT}",
                        refreshPage = false
                    )
                }
                adapter.setMemoryListLimit(limit)
                WebSyncActionResult(ok = true)
            }
            "mem_save_history" -> {
                val on = value.asBool()
                    ?: return WebSyncActionResult(ok = false, message = "Expected boolean value", refreshPage = false)
                adapter.setSaveHistory(on)
                WebSyncActionResult(ok = true, message = if (on) "Chat history enabled" else "Chat history disabled")
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
        }
    }

    private suspend fun handleAgentMemoryAction(
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult {
        adapter.initAgentMemory()
        if (itemId == "refresh_memory") {
            return WebSyncActionResult(ok = true, message = "Refreshed memories")
        }
        if (itemId != "mem_list") {
            return WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
        }
        return when (actionId) {
            "add", "edit" -> {
                val name = values.str("name").trim()
                val description = values.str("description").trim()
                val text = values.str("text").trim()
                val mode = values.str("mode", "passive").let { if (it == "always") "always" else "passive" }
                val scope = values.str("scope", "global").let { if (it == "project") "project" else "global" }
                val project = values.str("project").trim()

                if (name.isBlank()) {
                    return WebSyncActionResult(ok = false, message = "Memory name cannot be blank", refreshPage = false)
                }
                if (text.isBlank()) {
                    return WebSyncActionResult(ok = false, message = "Memory content cannot be blank", refreshPage = false)
                }
                if (scope == "project" && project.isBlank()) {
                    return WebSyncActionResult(ok = false, message = "Project folder is required for project-scoped memory", refreshPage = false)
                }
                val id = if (actionId == "edit") {
                    rowId?.takeIf { it.isNotBlank() }
                        ?: return WebSyncActionResult(ok = false, message = "Missing memory id", refreshPage = false)
                } else null

                adapter.saveMemory(
                    id = id,
                    file = name,
                    scope = scope,
                    project = if (scope == "project") project else null,
                    mode = mode,
                    description = description,
                    text = text
                ).fold(
                    onSuccess = {
                        adapter.notifyMemoryChanged()
                        WebSyncActionResult(
                            ok = true,
                            message = if (actionId == "edit") "Saved memory" else "Created memory"
                        )
                    },
                    onFailure = { e ->
                        WebSyncActionResult(
                            ok = false,
                            message = e.message ?: "Could not save memory",
                            level = "error",
                            refreshPage = false
                        )
                    }
                )
            }
            "delete" -> {
                val id = rowId?.takeIf { it.isNotBlank() }
                    ?: return WebSyncActionResult(ok = false, message = "Missing memory id", refreshPage = false)
                adapter.deleteMemory(id).fold(
                    onSuccess = {
                        adapter.notifyMemoryChanged()
                        WebSyncActionResult(ok = true, message = "Deleted memory")
                    },
                    onFailure = { e ->
                        WebSyncActionResult(
                            ok = false,
                            message = e.message ?: "Could not delete memory",
                            level = "error",
                            refreshPage = false
                        )
                    }
                )
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown action: $actionId", refreshPage = false)
        }
    }

    // ------------------------------------------------------------------ AGENT_HISTORY

    private suspend fun buildAgentHistoryPage(): JsonObject {
        adapter.initAgentMemory()
        val saveHistory = adapter.getSaveHistory()
        val filter = historyFilter

        val statusItems = buildList {
            if (!saveHistory) {
                add(
                    WebSyncPageSchema.infoItem(
                        id = "hist_off_warn",
                        label = "Chat History",
                        value = "Off",
                        tone = "warn",
                        description = "Chat history is off. New messages are not saved until Save Chat History is turned on."
                    )
                )
            }
            add(
                WebSyncPageSchema.textItem(
                    id = "hist_filter",
                    label = "Filter Saved Chats",
                    value = filter,
                    placeholder = "Filter by title, project, or agent"
                )
            )
            add(
                WebSyncPageSchema.buttonItem(
                    id = "refresh_history",
                    label = "Refresh"
                )
            )
        }

        val sections = mutableListOf(
            WebSyncPageSchema.section(
                id = "hist_status",
                title = "Chat History",
                items = statusItems
            )
        )

        val currentOpenedId = openedChatId
        if (currentOpenedId != null) {
            val viewerItems = buildList {
                val err = openedChatError
                val text = openedChatText
                if (err != null) {
                    add(
                        WebSyncPageSchema.infoItem(
                            id = "hist_open_error",
                            label = "Failed to Load Chat",
                            value = err,
                            tone = "error"
                        )
                    )
                } else if (text != null) {
                    val meta = openedChatMeta
                    val metaSummary = listOfNotNull(
                        meta?.agent?.takeIf { it.isNotBlank() },
                        meta?.project?.trim()?.ifBlank { "No project folder" }
                    ).joinToString(" · ")
                    add(
                        WebSyncPageSchema.infoItem(
                            id = "hist_loaded_meta",
                            label = meta?.title?.ifBlank { "Untitled chat" } ?: currentOpenedId,
                            value = metaSummary.ifBlank { currentOpenedId },
                            tone = "ok"
                        )
                    )
                    val tooLarge = text.length > HISTORY_EDIT_LIMIT
                    if (tooLarge) {
                        add(
                            WebSyncPageSchema.infoItem(
                                id = "hist_too_large",
                                label = "Read-Only",
                                value = "Chat exceeds 300 KB and is shown read-only",
                                tone = "warn"
                            )
                        )
                    }
                    add(
                        WebSyncPageSchema.textItem(
                            id = "hist_loaded_text",
                            label = "Saved Chat Transcript",
                            value = text,
                            description = if (tooLarge) "Too large to edit in browser" else "Edit transcript and click Save",
                            multiline = true,
                            rows = 14,
                            code = true,
                            disabled = tooLarge
                        )
                    )
                    add(
                        WebSyncPageSchema.buttonItem(
                            id = "delete_loaded_history",
                            label = "Remove Saved Chat",
                            style = "danger",
                            confirm = "Remove this saved chat? Agents will no longer be able to look it up."
                        )
                    )
                }
                add(
                    WebSyncPageSchema.buttonItem(
                        id = "close_history_chat",
                        label = "Close Chat"
                    )
                )
            }
            sections += WebSyncPageSchema.section(
                id = "hist_viewer",
                title = "Loaded Chat",
                items = viewerItems
            )
        }

        val listResult = adapter.listHistory()
        val listItems = if (listResult.isFailure) {
            val errMsg = listResult.exceptionOrNull()?.message ?: "Could not reach the bridge"
            listOf(
                WebSyncPageSchema.infoItem(
                    id = "hist_error",
                    label = "Bridge",
                    value = errMsg,
                    tone = "error",
                    description = "Could not load saved chats from the bridge"
                ),
                WebSyncPageSchema.buttonItem(
                    id = "refresh_history_retry",
                    label = "Try Again"
                )
            )
        } else {
            val allChats = listResult.getOrThrow().sortedByDescending { it.updated }
            val q = filter.trim()
            val shown = if (q.isEmpty()) {
                allChats
            } else {
                allChats.filter { c ->
                    c.title.contains(q, ignoreCase = true) ||
                        c.projectName.contains(q, ignoreCase = true) ||
                        c.project.contains(q, ignoreCase = true) ||
                        c.agent.contains(q, ignoreCase = true)
                }
            }
            val rows = shown.map { c ->
                val projLabel = c.projectName.ifBlank { "No project" }
                val agentStr = c.agent.ifBlank { "agent" }
                WebSyncPageSchema.listRow(
                    id = c.chatId,
                    title = c.title.ifBlank { "Untitled chat" },
                    subtitle = "$agentStr · $projLabel",
                    status = if (c.edited) "Edited" else null,
                    statusTone = if (c.edited) "warn" else null,
                    actions = listOf(
                        WebSyncPageSchema.rowAction(id = "open", label = "Open"),
                        WebSyncPageSchema.rowAction(
                            id = "delete",
                            label = "Delete",
                            danger = true,
                            confirm = "Remove this saved chat?"
                        )
                    )
                )
            }
            buildList {
                add(
                    WebSyncPageSchema.listItem(
                        id = "history_chats",
                        label = "Saved Chats",
                        rows = rows,
                        description = if (q.isEmpty()) "${allChats.size} saved chat(s)" else "Showing ${shown.size} of ${allChats.size}",
                        emptyText = if (q.isEmpty()) "No saved chats yet" else "No saved chats match \"$q\""
                    )
                )
                if (allChats.isNotEmpty()) {
                    add(
                        WebSyncPageSchema.buttonItem(
                            id = "clear_all_history",
                            label = "Remove All Saved Chats",
                            style = "danger",
                            confirm = "Remove all ${allChats.size} saved chats?"
                        )
                    )
                }
            }
        }

        sections += WebSyncPageSchema.section(
            id = "hist_list",
            title = "Saved Chats",
            items = listItems
        )

        return WebSyncPageSchema.page(
            id = PAGE_AGENT_HISTORY,
            title = "Saved Chats",
            sections = sections
        )
    }

    private suspend fun handleAgentHistoryChange(itemId: String, value: JsonElement?): WebSyncActionResult {
        return when (itemId) {
            "hist_filter" -> {
                historyFilter = value.asStr().orEmpty()
                WebSyncActionResult(ok = true)
            }
            "hist_loaded_text" -> {
                val chatId = openedChatId
                    ?: return WebSyncActionResult(ok = false, message = "No chat loaded", refreshPage = false)
                val newText = value.asStr()
                    ?: return WebSyncActionResult(ok = false, message = "Invalid chat text", refreshPage = false)
                if (newText.length > HISTORY_EDIT_LIMIT) {
                    return WebSyncActionResult(
                        ok = false,
                        message = "Saved chat exceeds 300 KB edit limit",
                        refreshPage = false
                    )
                }
                adapter.saveHistoryChat(chatId, newText).fold(
                    onSuccess = { saved ->
                        openedChatMeta = saved
                        openedChatText = newText
                        openedChatError = null
                        adapter.notifyMemoryChanged()
                        WebSyncActionResult(ok = true, message = "Saved chat")
                    },
                    onFailure = { e ->
                        WebSyncActionResult(
                            ok = false,
                            message = e.message ?: "Could not save chat",
                            level = "error",
                            refreshPage = false
                        )
                    }
                )
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
        }
    }

    private suspend fun handleAgentHistoryAction(
        itemId: String,
        rowId: String?,
        actionId: String?
    ): WebSyncActionResult {
        return when (itemId) {
            "refresh_history", "refresh_history_retry" ->
                WebSyncActionResult(ok = true, message = "Refreshed saved chats")
            "close_history_chat" -> {
                clearOpenedChat()
                WebSyncActionResult(ok = true)
            }
            "delete_loaded_history" -> {
                val chatId = openedChatId
                    ?: return WebSyncActionResult(ok = false, message = "No chat loaded", refreshPage = false)
                adapter.deleteHistoryChat(chatId).fold(
                    onSuccess = {
                        clearOpenedChat()
                        adapter.notifyMemoryChanged()
                        WebSyncActionResult(ok = true, message = "Removed saved chat")
                    },
                    onFailure = { e ->
                        WebSyncActionResult(
                            ok = false,
                            message = e.message ?: "Could not remove saved chat",
                            level = "error",
                            refreshPage = false
                        )
                    }
                )
            }
            "clear_all_history" -> {
                adapter.clearHistory().fold(
                    onSuccess = { removed ->
                        clearOpenedChat()
                        adapter.notifyMemoryChanged()
                        WebSyncActionResult(ok = true, message = "Removed $removed saved chat(s)")
                    },
                    onFailure = { e ->
                        WebSyncActionResult(
                            ok = false,
                            message = e.message ?: "Could not clear saved chats",
                            level = "error",
                            refreshPage = false
                        )
                    }
                )
            }
            "history_chats" -> {
                val chatId = rowId?.takeIf { it.isNotBlank() }
                    ?: return WebSyncActionResult(ok = false, message = "Missing chat id", refreshPage = false)
                when (actionId) {
                    "open" -> {
                        adapter.getHistoryChat(chatId).fold(
                            onSuccess = { (chat, text) ->
                                openedChatId = chatId
                                openedChatMeta = chat
                                openedChatText = text
                                openedChatError = null
                                WebSyncActionResult(ok = true, message = "Loaded saved chat")
                            },
                            onFailure = { e ->
                                val msg = e.message ?: "Could not load saved chat"
                                openedChatId = chatId
                                openedChatMeta = null
                                openedChatText = null
                                openedChatError = msg
                                WebSyncActionResult(ok = false, message = msg, level = "error")
                            }
                        )
                    }
                    "delete" -> {
                        adapter.deleteHistoryChat(chatId).fold(
                            onSuccess = {
                                if (openedChatId == chatId) clearOpenedChat()
                                adapter.notifyMemoryChanged()
                                WebSyncActionResult(ok = true, message = "Removed saved chat")
                            },
                            onFailure = { e ->
                                WebSyncActionResult(
                                    ok = false,
                                    message = e.message ?: "Could not remove saved chat",
                                    level = "error",
                                    refreshPage = false
                                )
                            }
                        )
                    }
                    else -> WebSyncActionResult(ok = false, message = "Unknown action: $actionId", refreshPage = false)
                }
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
        }
    }

    private fun clearOpenedChat() {
        openedChatId = null
        openedChatMeta = null
        openedChatText = null
        openedChatError = null
    }

    // ------------------------------------------------------------------ SLASH_COMMANDS

    private fun buildSlashCommandsPage(): JsonObject {
        adapter.initSlashCommands()
        val commands = adapter.getSlashCommands()
        val extensions = adapter.getBrowserExtensions()

        val rows = commands.map { c ->
            val subtitle = c.description.ifBlank {
                c.expansion.lineSequence().firstOrNull().orEmpty().take(80)
            }
            val builtIn = adapter.isDefaultSlashCommand(c.name)
            WebSyncPageSchema.listRow(
                id = c.name,
                title = "/${c.name}",
                subtitle = subtitle,
                status = if (builtIn) "Built-in" else null,
                statusTone = if (builtIn) "muted" else null,
                actions = listOf(
                    WebSyncPageSchema.rowAction(
                        id = "edit",
                        label = "Edit",
                        form = slashCommandForm(
                            extensions = extensions,
                            name = c.name,
                            description = c.description,
                            expansion = c.expansion,
                            pluginId = c.pluginId,
                            skill = c.skill
                        )
                    ),
                    WebSyncPageSchema.rowAction(
                        id = "delete",
                        label = "Delete",
                        danger = true,
                        confirm = "Delete /${c.name}?"
                    )
                )
            )
        }

        return WebSyncPageSchema.page(
            id = PAGE_SLASH_COMMANDS,
            title = "Slash Commands",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "slash_actions",
                    title = "Defaults",
                    items = listOf(
                        WebSyncPageSchema.buttonItem(
                            id = "restore_defaults",
                            label = "Restore Defaults",
                            description = "Brings back deleted built-in commands and resets edited ones; your own commands are kept.",
                            confirm = "Restore built-in slash commands? Your own commands are kept."
                        )
                    )
                ),
                WebSyncPageSchema.section(
                    id = "slash_list",
                    title = "Custom Slash Commands",
                    description = "Use \$ARGUMENTS in the expansion to insert text typed after the command",
                    items = listOf(
                        WebSyncPageSchema.listItem(
                            id = "commands_list",
                            label = "Custom Slash Commands",
                            rows = rows,
                            emptyText = "No custom commands yet",
                            addLabel = "Add Command",
                            addForm = slashCommandForm(extensions = extensions)
                        )
                    )
                )
            )
        )
    }

    private fun slashCommandForm(
        extensions: List<BrowserExtension>,
        name: String = "",
        description: String = "",
        expansion: String = "",
        pluginId: String = "",
        skill: String = ""
    ): List<JsonObject> {
        val pluginOptions = listOf(SettingOptionData("", "None")) +
            extensions.filter { it.isEnabled || it.id == pluginId }
                .map { ext ->
                    val labelPrefix = ext.folderName.ifBlank { ext.id }
                    SettingOptionData(ext.id, "$labelPrefix (${ext.name})")
                }
        return listOf(
            WebSyncPageSchema.formField(
                id = "name",
                label = "Name",
                kind = "text",
                value = name,
                placeholder = "e.g. review (without /)",
                required = true
            ),
            WebSyncPageSchema.formField(
                id = "description",
                label = "Description",
                kind = "text",
                value = description,
                placeholder = "Shown in the slash command list"
            ),
            WebSyncPageSchema.formField(
                id = "expansion",
                label = "Expands To",
                kind = "multiline",
                value = expansion,
                placeholder = "e.g. Review \$ARGUMENTS for bugs"
            ),
            WebSyncPageSchema.formField(
                id = "pluginId",
                label = "Plugin",
                kind = "select",
                value = pluginId,
                options = pluginOptions
            ),
            WebSyncPageSchema.formField(
                id = "skill",
                label = "Skill (optional)",
                kind = "text",
                value = skill,
                placeholder = "Leave blank for whole plugin"
            )
        )
    }

    private fun handleSlashCommandsAction(
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult {
        adapter.initSlashCommands()
        return when (itemId) {
            "restore_defaults" -> {
                adapter.restoreDefaultSlashCommands()
                WebSyncActionResult(ok = true, message = "Restored built-in slash commands")
            }
            "commands_list" -> when (actionId) {
                "add", "edit" -> {
                    val name = values.str("name").trim().removePrefix("/").trim()
                    if (name.isBlank()) {
                        return WebSyncActionResult(ok = false, message = "Command name is required", refreshPage = false)
                    }
                    val description = values.str("description").trim()
                    val expansion = values.str("expansion").trim()
                    val pluginId = values.str("pluginId").trim()
                    val skill = values.str("skill").trim()
                    val previousName = if (actionId == "edit") {
                        rowId?.takeIf { it.isNotBlank() }
                            ?: return WebSyncActionResult(ok = false, message = "Missing command name", refreshPage = false)
                    } else null
                    try {
                        adapter.saveSlashCommand(
                            CustomSlashCommand(
                                name = name,
                                description = description,
                                expansion = expansion,
                                pluginId = pluginId,
                                skill = skill
                            ),
                            previousName = previousName
                        )
                        WebSyncActionResult(
                            ok = true,
                            message = if (actionId == "edit") "Updated /$name" else "Added /$name"
                        )
                    } catch (e: IllegalArgumentException) {
                        WebSyncActionResult(
                            ok = false,
                            message = e.message ?: "Invalid slash command",
                            level = "error",
                            refreshPage = false
                        )
                    }
                }
                "delete" -> {
                    val target = rowId?.takeIf { it.isNotBlank() }
                        ?: return WebSyncActionResult(ok = false, message = "Missing command name", refreshPage = false)
                    adapter.deleteSlashCommand(target)
                    WebSyncActionResult(ok = true, message = "Deleted /$target")
                }
                else -> WebSyncActionResult(ok = false, message = "Unknown action: $actionId", refreshPage = false)
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
        }
    }

    // ------------------------------------------------------------------ PROJECT_CHECKPOINTS

    private suspend fun buildProjectCheckpointsPage(): JsonObject {
        val projectsRes = adapter.getCheckpointProjects()
        val settings = adapter.getCheckpointSettings()
            ?: if (projectsRes.isSuccess) adapter.refreshCheckpointSettings().getOrNull() else null
        val mode = settings?.mode ?: CheckpointSettings.MODE_OFF

        val sections = mutableListOf<JsonObject>()

        if (projectsRes.isFailure) {
            val err = projectsRes.exceptionOrNull()?.message ?: "Could not reach the bridge"
            sections += WebSyncPageSchema.section(
                id = "cp_status",
                title = "Bridge Status",
                items = listOf(
                    WebSyncPageSchema.infoItem(
                        id = "cp_error",
                        label = "Bridge",
                        value = err,
                        tone = "error",
                        description = "Checkpoints are managed by the bridge. Start or reconnect it and try again."
                    ),
                    WebSyncPageSchema.buttonItem(
                        id = "refresh_checkpoints",
                        label = "Try Again"
                    )
                )
            )
        }

        sections += WebSyncPageSchema.section(
            id = "cp_mode",
            title = "Checkpoints Mode",
            description = "Checkpoints work in Git projects only",
            items = listOf(
                WebSyncPageSchema.selectItem(
                    id = "cp_mode",
                    label = "Checkpoints",
                    value = mode,
                    options = listOf(
                        SettingOptionData(CheckpointSettings.MODE_OFF, "Off", "No checkpoints are made (default)"),
                        SettingOptionData(CheckpointSettings.MODE_SELECTED, "Projects I choose", "A new chat in a project asks once"),
                        SettingOptionData(CheckpointSettings.MODE_ALL, "All Git projects", "Every Git project gets checkpoints")
                    ),
                    disabled = settings == null
                )
            )
        )

        if (settings != null) {
            val retentionOpts = (listOf(7, 30, 90, 0) + settings.retentionDays).distinct()
            val maxPerChatOpts = (listOf(50, 100, 200, 0) + settings.maxPerChat).distinct()
            val maxProjectOpts = (listOf(200, 500, 1024, 2048, 0) + settings.maxProjectMb).distinct()
            val maxFileOpts = (listOf(5, 20, 50, 100) + settings.maxFileMb).distinct()

            sections += WebSyncPageSchema.section(
                id = "cp_retention",
                title = "Retention & Limits",
                items = listOf(
                    WebSyncPageSchema.selectItem(
                        id = "cp_retention_days",
                        label = "Delete Checkpoints Older Than",
                        value = settings.retentionDays.toString(),
                        options = retentionOpts.map { d ->
                            SettingOptionData(d.toString(), if (d == 0) "Never" else "$d days")
                        }
                    ),
                    WebSyncPageSchema.selectItem(
                        id = "cp_max_per_chat",
                        label = "At Most Per Chat",
                        value = settings.maxPerChat.toString(),
                        options = maxPerChatOpts.map { n ->
                            SettingOptionData(n.toString(), if (n == 0) "No limit" else n.toString())
                        }
                    ),
                    WebSyncPageSchema.selectItem(
                        id = "cp_max_project_mb",
                        label = "Space Per Project",
                        value = settings.maxProjectMb.toString(),
                        options = maxProjectOpts.map { mb ->
                            val label = when {
                                mb == 0 -> "No limit"
                                mb >= 1024 && mb % 1024 == 0 -> "${mb / 1024} GB"
                                else -> "$mb MB"
                            }
                            SettingOptionData(mb.toString(), label)
                        }
                    ),
                    WebSyncPageSchema.selectItem(
                        id = "cp_max_file_mb",
                        label = "Skip Files Larger Than",
                        value = settings.maxFileMb.toString(),
                        options = maxFileOpts.map { mb -> SettingOptionData(mb.toString(), "$mb MB") }
                    )
                )
            )
        }

        if (projectsRes.isSuccess) {
            val projects = projectsRes.getOrThrow()
            val rows = projects.map { p ->
                val (status, statusTone) = when {
                    p.tracked -> "Saving checkpoints" to "ok"
                    !p.exists -> "Folder not found" to "error"
                    mode == CheckpointSettings.MODE_OFF -> "Checkpoints are off" to "muted"
                    !p.isGit -> "Not a Git repository" to "warn"
                    else -> "Off for this project" to "muted"
                }
                val toggleValue: Boolean? = if (mode != CheckpointSettings.MODE_OFF && p.exists) {
                    when (mode) {
                        CheckpointSettings.MODE_ALL -> p.decision != "off"
                        else -> p.decision == "on"
                    }
                } else {
                    null
                }
                val actions = if (p.hasData || p.count > 0) {
                    listOf(
                        WebSyncPageSchema.rowAction(id = "history", label = "History"),
                        WebSyncPageSchema.rowAction(
                            id = "clean_old",
                            label = "Clean Old",
                            confirm = "Delete checkpoints older than selected days?",
                            form = listOf(
                                WebSyncPageSchema.formField(
                                    id = "days",
                                    label = "Delete checkpoints older than",
                                    kind = "select",
                                    value = "7",
                                    options = listOf(
                                        SettingOptionData("1", "1 day"),
                                        SettingOptionData("3", "3 days"),
                                        SettingOptionData("7", "7 days"),
                                        SettingOptionData("30", "30 days")
                                    )
                                )
                            )
                        ),
                        WebSyncPageSchema.rowAction(
                            id = "delete_all",
                            label = "Delete All",
                            danger = true,
                            confirm = "Delete all checkpoints for ${p.name}?",
                            form = listOf(
                                WebSyncPageSchema.formField(
                                    id = "forget",
                                    label = "Also forget my decision for this project",
                                    kind = "toggle",
                                    value = "false"
                                )
                            )
                        )
                    )
                } else {
                    emptyList()
                }
                val countWord = if (p.count == 1) "checkpoint" else "checkpoints"
                WebSyncPageSchema.listRow(
                    id = p.path,
                    title = p.name,
                    subtitle = "${p.path} · ${p.count} $countWord · ${formatBytes(p.sizeBytes)}",
                    status = status,
                    statusTone = statusTone,
                    toggle = toggleValue,
                    actions = actions
                )
            }

            sections += WebSyncPageSchema.section(
                id = "cp_projects",
                title = "Projects",
                items = listOf(
                    WebSyncPageSchema.listItem(
                        id = "cp_projects_list",
                        label = "Projects",
                        rows = rows,
                        emptyText = if (mode == CheckpointSettings.MODE_OFF) {
                            "Turn checkpoints on above, then start a chat in a Git project"
                        } else {
                            "No project has checkpoints yet"
                        }
                    ),
                    WebSyncPageSchema.buttonItem(
                        id = "refresh_checkpoints",
                        label = "Refresh"
                    )
                )
            )
        }

        val activeProject = selectedCheckpointProject
        if (!activeProject.isNullOrBlank()) {
            sections += buildCheckpointHistorySection(activeProject, includeCloseButton = true)
        }

        return WebSyncPageSchema.page(
            id = PAGE_PROJECT_CHECKPOINTS,
            title = "Project Checkpoints",
            sections = sections
        )
    }

    private suspend fun buildProjectCheckpointHistorySubpage(pageId: String): JsonObject {
        val projectPath = decodeCheckpointPath(pageId)
        val name = projectName(projectPath)
        return WebSyncPageSchema.page(
            id = pageId,
            title = "Checkpoints — $name",
            sections = listOf(
                buildCheckpointHistorySection(projectPath, includeCloseButton = false),
                WebSyncPageSchema.section(
                    id = "cp_history_nav",
                    title = "Navigation",
                    items = listOf(
                        WebSyncPageSchema.buttonItem(
                            id = "refresh_checkpoints",
                            label = "Refresh"
                        ),
                        WebSyncPageSchema.pageItem(
                            id = PAGE_PROJECT_CHECKPOINTS,
                            label = "Back to Project Checkpoints",
                            icon = "arrow_back"
                        )
                    )
                )
            )
        )
    }

    private suspend fun buildCheckpointHistorySection(
        projectPath: String,
        includeCloseButton: Boolean
    ): JsonObject {
        val historyRes = adapter.getCheckpointHistory(projectPath)
        val name = projectName(projectPath)
        val items = if (historyRes.isFailure) {
            val err = historyRes.exceptionOrNull()?.message ?: "Could not load checkpoint history"
            buildList {
                add(
                    WebSyncPageSchema.infoItem(
                        id = "cp_history_error",
                        label = "Error",
                        value = err,
                        tone = "error"
                    )
                )
                if (includeCloseButton) {
                    add(WebSyncPageSchema.buttonItem(id = "close_checkpoint_history", label = "Close History"))
                }
            }
        } else {
            val list = historyRes.getOrThrow()
            val rows = list.map { cp ->
                val title = cp.title?.takeIf { it.isNotBlank() }
                    ?: if (cp.isPreRestore) "Before a restore" else "Message"
                val meta = listOfNotNull(
                    if (cp.isPreRestore) "Undo point" else cp.agent?.takeIf { it.isNotBlank() },
                    formatTimestamp(cp.time).takeIf { it.isNotBlank() },
                    if (cp.midTurn) "mid-turn" else null,
                    if (cp.late) "late" else null,
                    if (cp.repos > 1) "${cp.repos} repos" else null
                ).joinToString(" · ")
                WebSyncPageSchema.listRow(
                    id = cp.id,
                    title = title,
                    subtitle = meta.ifBlank { cp.id },
                    status = if (cp.isPreRestore) "Undo" else cp.kind,
                    statusTone = if (cp.isPreRestore) "warn" else "muted",
                    actions = listOf(
                        WebSyncPageSchema.rowAction(
                            id = "restore",
                            label = "Restore",
                            confirm = "Restore project files to this checkpoint?"
                        ),
                        WebSyncPageSchema.rowAction(
                            id = "delete",
                            label = "Delete",
                            danger = true,
                            confirm = "Delete this checkpoint?"
                        )
                    )
                )
            }
            buildList {
                add(
                    WebSyncPageSchema.listItem(
                        id = "cp_history_list",
                        label = "Checkpoints — $name",
                        description = projectPath,
                        rows = rows,
                        emptyText = "No checkpoints left for this project"
                    )
                )
                if (includeCloseButton) {
                    add(
                        WebSyncPageSchema.buttonItem(
                            id = "close_checkpoint_history",
                            label = "Close History"
                        )
                    )
                }
            }
        }

        return WebSyncPageSchema.section(
            id = "cp_history",
            title = "History — $name",
            description = projectPath,
            items = items
        )
    }

    private suspend fun handleCheckpointsChange(
        itemId: String,
        rowId: String?,
        value: JsonElement?
    ): WebSyncActionResult {
        return when (itemId) {
            "cp_mode" -> {
                val mode = value.asStr()
                    ?: return WebSyncActionResult(ok = false, message = "Invalid mode", refreshPage = false)
                if (mode !in setOf(CheckpointSettings.MODE_OFF, CheckpointSettings.MODE_SELECTED, CheckpointSettings.MODE_ALL)) {
                    return WebSyncActionResult(ok = false, message = "Unsupported mode: $mode", refreshPage = false)
                }
                adapter.updateCheckpointSettings(mode = mode).fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Updated checkpoints mode") },
                    onFailure = { e ->
                        WebSyncActionResult(ok = false, message = e.message ?: "Failed to update mode", level = "error", refreshPage = false)
                    }
                )
            }
            "cp_retention_days" -> {
                val days = value.asInt()
                    ?: return WebSyncActionResult(ok = false, message = "Invalid retention days", refreshPage = false)
                adapter.updateCheckpointSettings(retentionDays = days).fold(
                    onSuccess = { WebSyncActionResult(ok = true) },
                    onFailure = { e ->
                        WebSyncActionResult(ok = false, message = e.message ?: "Failed to update retention", level = "error", refreshPage = false)
                    }
                )
            }
            "cp_max_per_chat" -> {
                val max = value.asInt()
                    ?: return WebSyncActionResult(ok = false, message = "Invalid per-chat limit", refreshPage = false)
                adapter.updateCheckpointSettings(maxPerChat = max).fold(
                    onSuccess = { WebSyncActionResult(ok = true) },
                    onFailure = { e ->
                        WebSyncActionResult(ok = false, message = e.message ?: "Failed to update per-chat limit", level = "error", refreshPage = false)
                    }
                )
            }
            "cp_max_project_mb" -> {
                val mb = value.asInt()
                    ?: return WebSyncActionResult(ok = false, message = "Invalid project space limit", refreshPage = false)
                adapter.updateCheckpointSettings(maxProjectMb = mb).fold(
                    onSuccess = { WebSyncActionResult(ok = true) },
                    onFailure = { e ->
                        WebSyncActionResult(ok = false, message = e.message ?: "Failed to update space limit", level = "error", refreshPage = false)
                    }
                )
            }
            "cp_max_file_mb" -> {
                val mb = value.asInt()
                    ?: return WebSyncActionResult(ok = false, message = "Invalid file size limit", refreshPage = false)
                adapter.updateCheckpointSettings(maxFileMb = mb).fold(
                    onSuccess = { WebSyncActionResult(ok = true) },
                    onFailure = { e ->
                        WebSyncActionResult(ok = false, message = e.message ?: "Failed to update file limit", level = "error", refreshPage = false)
                    }
                )
            }
            "cp_projects_list" -> {
                val path = rowId?.takeIf { it.isNotBlank() }
                    ?: return WebSyncActionResult(ok = false, message = "Missing project path", refreshPage = false)
                val on = value.asBool()
                    ?: return WebSyncActionResult(ok = false, message = "Expected boolean value", refreshPage = false)
                adapter.setCheckpointDecision(path, if (on) "on" else "off").fold(
                    onSuccess = { WebSyncActionResult(ok = true) },
                    onFailure = { e ->
                        WebSyncActionResult(ok = false, message = e.message ?: "Failed to update project decision", level = "error", refreshPage = false)
                    }
                )
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
        }
    }

    private suspend fun handleCheckpointsAction(
        pageId: String,
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult {
        return when (itemId) {
            "refresh_checkpoints" ->
                WebSyncActionResult(ok = true, message = "Refreshed checkpoints")
            "close_checkpoint_history" -> {
                selectedCheckpointProject = null
                WebSyncActionResult(ok = true)
            }
            "cp_projects_list" -> {
                val path = rowId?.takeIf { it.isNotBlank() }
                    ?: return WebSyncActionResult(ok = false, message = "Missing project path", refreshPage = false)
                when (actionId) {
                    "history" -> {
                        selectedCheckpointProject = path
                        WebSyncActionResult(ok = true, message = "Loaded history for ${projectName(path)}")
                    }
                    "clean_old" -> {
                        val days = values.str("days", "7").toIntOrNull()
                            ?: return WebSyncActionResult(ok = false, message = "Invalid days value", refreshPage = false)
                        adapter.deleteCheckpoints(path = path, olderThanDays = days).fold(
                            onSuccess = { res ->
                                val freed = formatBytes((res.sizeBefore - res.sizeAfter).coerceAtLeast(0))
                                WebSyncActionResult(ok = true, message = "Deleted ${res.deleted} checkpoint(s) ($freed freed)")
                            },
                            onFailure = { e ->
                                WebSyncActionResult(ok = false, message = e.message ?: "Failed to clean checkpoints", level = "error", refreshPage = false)
                            }
                        )
                    }
                    "delete_all" -> {
                        val forget = values.bool("forget")
                        adapter.deleteCheckpoints(path = path, all = true, forget = forget).fold(
                            onSuccess = {
                                if (selectedCheckpointProject == path) selectedCheckpointProject = null
                                WebSyncActionResult(ok = true, message = "Deleted all checkpoints for ${projectName(path)}")
                            },
                            onFailure = { e ->
                                WebSyncActionResult(ok = false, message = e.message ?: "Failed to delete checkpoints", level = "error", refreshPage = false)
                            }
                        )
                    }
                    else -> WebSyncActionResult(ok = false, message = "Unknown action: $actionId", refreshPage = false)
                }
            }
            "cp_history_list" -> {
                val projectPath = if (pageId.startsWith("$PAGE_PROJECT_CHECKPOINTS:")) {
                    decodeCheckpointPath(pageId)
                } else {
                    selectedCheckpointProject
                }
                if (projectPath.isNullOrBlank()) {
                    return WebSyncActionResult(ok = false, message = "No project selected", refreshPage = false)
                }
                val cpId = rowId?.takeIf { it.isNotBlank() }
                    ?: return WebSyncActionResult(ok = false, message = "Missing checkpoint id", refreshPage = false)
                when (actionId) {
                    "restore" -> {
                        adapter.restoreCheckpoint(projectPath, cpId).fold(
                            onSuccess = { preview ->
                                if (preview.errors.isEmpty()) {
                                    WebSyncActionResult(
                                        ok = true,
                                        message = "Restored checkpoint (${preview.modified} modified, ${preview.recreated} recreated, ${preview.deleted} deleted)"
                                    )
                                } else {
                                    WebSyncActionResult(
                                        ok = false,
                                        message = "Restored with errors: ${preview.errors.take(3).joinToString("; ")}",
                                        level = "warning"
                                    )
                                }
                            },
                            onFailure = { e ->
                                WebSyncActionResult(ok = false, message = e.message ?: "Failed to restore checkpoint", level = "error", refreshPage = false)
                            }
                        )
                    }
                    "delete" -> {
                        adapter.deleteCheckpoints(path = projectPath, ids = listOf(cpId)).fold(
                            onSuccess = { WebSyncActionResult(ok = true, message = "Deleted checkpoint") },
                            onFailure = { e ->
                                WebSyncActionResult(ok = false, message = e.message ?: "Failed to delete checkpoint", level = "error", refreshPage = false)
                            }
                        )
                    }
                    else -> WebSyncActionResult(ok = false, message = "Unknown action: $actionId", refreshPage = false)
                }
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
        }
    }

    // ------------------------------------------------------------------ Helpers

    private fun JsonObject?.str(key: String, default: String = ""): String =
        this?.get(key)?.let { (it as? JsonPrimitive)?.contentOrNull } ?: default

    private fun JsonObject?.bool(key: String, default: Boolean = false): Boolean {
        val prim = this?.get(key) as? JsonPrimitive ?: return default
        return prim.booleanOrNull ?: when (prim.contentOrNull?.lowercase()) {
            "true" -> true
            "false" -> false
            else -> default
        }
    }

    private fun JsonElement?.asBool(): Boolean? {
        val prim = this as? JsonPrimitive ?: return null
        return prim.booleanOrNull ?: when (prim.contentOrNull?.lowercase()) {
            "true" -> true
            "false" -> false
            else -> null
        }
    }

    private fun JsonElement?.asStr(): String? = (this as? JsonPrimitive)?.contentOrNull

    private fun JsonElement?.asInt(): Int? {
        val prim = this as? JsonPrimitive ?: return null
        return prim.intOrNull ?: prim.contentOrNull?.trim()?.toIntOrNull()
    }

    private fun JsonElement?.asStrList(): List<String>? {
        val arr = this as? JsonArray ?: return null
        return arr.mapNotNull { (it as? JsonPrimitive)?.contentOrNull }
    }

    private fun agentLabel(kind: AgentKind): String = when (kind) {
        AgentKind.AGY -> "Antigravity"
        AgentKind.CLAUDE -> "Claude Code"
        AgentKind.OPENCODE -> "OpenCode"
        AgentKind.CODEX -> "Codex"
        AgentKind.DSH -> "DeepSeek Harness"
        AgentKind.LOCAL -> "Local"
        AgentKind.OPENHANDS -> "OpenHands"
    }

    private fun decodeCheckpointPath(pageId: String): String {
        val suffix = pageId.substringAfter("$PAGE_PROJECT_CHECKPOINTS:", "").trim()
        if (suffix.startsWith("/")) return suffix
        return runCatching { URLDecoder.decode(suffix, "UTF-8") }.getOrElse { suffix }
    }

    private fun projectName(path: String): String =
        path.trimEnd('/').substringAfterLast('/').ifBlank { path }

    private fun formatBytes(bytes: Long): String = when {
        bytes >= 1L shl 30 -> String.format(Locale.US, "%.1f GB", bytes / (1L shl 30).toDouble())
        bytes >= 1L shl 20 -> String.format(Locale.US, "%.1f MB", bytes / (1L shl 20).toDouble())
        bytes >= 1L shl 10 -> String.format(Locale.US, "%d KB", bytes / (1L shl 10))
        else -> "$bytes B"
    }

    private fun formatTimestamp(ms: Long): String {
        if (ms <= 0) return ""
        return SimpleDateFormat("MMM d, HH:mm", Locale.US).format(Date(ms))
    }

    companion object {
        const val PAGE_GLOBAL_CONTEXT = "GLOBAL_CONTEXT"
        const val PAGE_AGENT_MEMORY = "AGENT_MEMORY"
        const val PAGE_AGENT_HISTORY = "AGENT_HISTORY"
        const val PAGE_SLASH_COMMANDS = "SLASH_COMMANDS"
        const val PAGE_PROJECT_CHECKPOINTS = "PROJECT_CHECKPOINTS"
        private const val HISTORY_EDIT_LIMIT = 300_000

        fun encodeCheckpointSubpage(path: String): String =
            "$PAGE_PROJECT_CHECKPOINTS:${URLEncoder.encode(path, "UTF-8")}"
    }
}
