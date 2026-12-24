package ai.antigem.data.websync.sync

import android.app.Application
import android.provider.Settings
import ai.antigem.BuildConfig
import ai.antigem.data.agent.AgentPreferences
import ai.antigem.data.agent.ChatCompletionMonitor
import ai.antigem.data.agent.agy.AgyCloud
import ai.antigem.data.agent.agy.AgyWebAccess
import ai.antigem.data.agent.claude.ClaudeMcpAddRequest
import ai.antigem.data.agent.codex.CodexPreferences
import ai.antigem.data.agent.codex.CodexProvider
import ai.antigem.data.agent.codex.CodexProviderModel
import ai.antigem.data.agent.codex.CodexProviderTestResult
import ai.antigem.data.agent.codex.CodexState
import ai.antigem.data.agent.dsh.DshMcpServer
import ai.antigem.data.agent.opencode.OpenCodeCustomModel
import ai.antigem.data.agent.opencode.OpenCodeCustomProvider
import ai.antigem.data.agent.opencode.OpenCodePreferences
import ai.antigem.data.agent.opencode.OpenCodeState
import ai.antigem.data.agent.opencode.a
import ai.antigem.data.agent.opencode.bool
import ai.antigem.data.agent.opencode.o
import ai.antigem.data.agent.opencode.str
import ai.antigem.data.attention.AgentNotifier
import ai.antigem.data.jarvis.JarvisController
import ai.antigem.data.jarvis.JarvisGuest
import ai.antigem.data.jarvis.JarvisPhrases
import ai.antigem.data.jarvis.JarvisPreferences
import ai.antigem.data.jarvis.JarvisSkill
import ai.antigem.data.jarvis.JarvisVoice
import ai.antigem.data.netcap.NetcapFeature
import ai.antigem.data.preferences.AuthPreferences
import ai.antigem.data.rea.ReaManager
import ai.antigem.data.remote.AgyAccounts
import ai.antigem.data.remote.AgyHubClient
import ai.antigem.data.remote.AndroidLocalBridgeServer
import ai.antigem.data.remote.BridgeInfo
import ai.antigem.data.remote.LocalServerAuth
import ai.antigem.data.remote.core.hubws.HubTransport
import ai.antigem.data.skills.AgentSkillsClient
import ai.antigem.data.voice.AgyVoicePreferences
import ai.antigem.domain.model.AgentKind
import ai.antigem.domain.model.McpServerSpec
import ai.antigem.ui.browser.BrowserExtensionManager
import ai.antigem.ui.chat.ChatViewModel
import exa.language_server_pb.RemoteResource
import kotlinx.coroutines.CancellableContinuation
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import kotlin.coroutines.resume

/**
 * Web Sync settings handler for Phase 3 pages:
 * - `AGENTS`
 * - `ANTIGRAVITY`, `AGY_CLI`, `AGY_CLOUD`, `AGY_VOICE`
 * - `OPENCODE`, `OPENCODE_PAGE:*` (`SERVER`, `DEFAULTS`, `PROVIDERS`, `MCP`, `SKILLS`)
 * - `CODEX`, `CODEX_PAGE:*` (`ACCOUNT`, `USAGE`, `PROVIDERS`, `PERMISSIONS`, `MCP`, `PLUGINS`, `SKILLS`)
 * - `JARVIS` + all 11 `JARVIS_*` sub-pages (`JARVIS_IN_CHAT` is "call Jarvis from any chat")
 */
class Phase3AgentsJarvisPageHandler(
    private val adapter: Adapter
) : SettingsPageHandler {

    constructor(
        application: Application,
        viewModelProvider: (() -> ChatViewModel)? = null
    ) : this(DefaultAdapter(application, viewModelProvider))

    override val supportedPages: Set<String> = setOf(
        "AGENTS",
        "ANTIGRAVITY",
        "AGY_CLI",
        "AGY_CLOUD",
        "AGY_VOICE",
        "OPENCODE",
        "OPENCODE_PAGE",
        "OPENCODE_PAGE:*",
        "CODEX",
        "CODEX_PAGE",
        "CODEX_PAGE:*",
        "JARVIS",
        "JARVIS_AGENT",
        "JARVIS_PERSONALITY",
        "JARVIS_SETUP",
        "JARVIS_WAKE",
        "JARVIS_LISTEN",
        "JARVIS_VOICE",
        "JARVIS_TASKS",
        "JARVIS_APPROVALS",
        "JARVIS_SCREEN",
        "JARVIS_CHAT",
        "JARVIS_IN_CHAT"
    )

    // ------------------------------------------------------------------ testable adapter & models

    data class CliJobSnapshot(
        val kind: String,
        val running: Boolean,
        val exitCode: Int? = null,
        val log: String = ""
    )

    data class CliSnapshot(
        val state: String, // "checking" | "installed" | "missing" | "error"
        val version: String? = null,
        val path: String? = null,
        val message: String? = null,
        val job: CliJobSnapshot? = null
    )

    data class AgentsState(
        val enabledAgents: Set<AgentKind>,
        val dshUnavailableReason: String?,
        val vibrateDone: Boolean,
        val vibrateNeedsYou: Boolean,
        val notificationsOn: Boolean,
        val notifyNeedsYou: Boolean,
        val notifyFinished: Boolean,
        val inAppBanner: Boolean
    )

    data class AntigravityOverview(
        val cliVersion: String?,
        val cliInstalled: Boolean,
        val cloudEnabled: Boolean,
        val voiceBubble: Boolean,
        val activeMcpCount: Int,
        val totalMcpCount: Int,
        val skillsCount: Int,
        val pluginsCount: Int,
        val commandPolicyLabel: String
    )

    data class AgySavedAccount(
        val name: String,
        val email: String,
        val authMethod: String,
        val savedAt: Long,
        val usedAt: Long,
        val active: Boolean
    )

    data class AgyCliState(
        val cli: CliSnapshot,
        val signedIn: Boolean,
        val email: String,
        val displayName: String,
        val authChecking: Boolean,
        val accountsSupported: Boolean,
        val currentAccountSaved: Boolean,
        val savedAccounts: List<AgySavedAccount>,
        val accountsError: String?,
        val hubWsMode: Boolean,
        val webAccessEnabled: Boolean?,
        val isRemoteMode: Boolean,
        val isX86: Boolean
    )

    data class CloudProjectView(
        val id: String,
        val name: String,
        val repoNames: List<String>
    )

    data class CloudRepoOption(
        val resourceId: String,
        val displayName: String
    )

    data class CloudPluginView(
        val id: String,
        val name: String,
        val description: String,
        val connected: Boolean,
        val expired: Boolean,
        val account: String
    )

    data class AgyCloudState(
        val enabled: Boolean,
        val projects: List<CloudProjectView>,
        val plugins: List<CloudPluginView>,
        val availableRepos: List<CloudRepoOption>,
        val error: String?
    )

    data class AgyVoiceState(
        val voice: String,
        val voices: List<Pair<String, String>>,
        val speed: Double,
        val speeds: List<Double>,
        val language: String,
        val languages: List<Triple<String, String, String>>,
        val speaker: Boolean,
        val captions: Boolean,
        val bubble: Boolean,
        val canDrawOverlays: Boolean
    )

    data class OpenCodeOverview(
        val stateLabel: String,
        val version: String?,
        val ready: Boolean,
        val permissionMode: String,
        val connectedCount: Int,
        val customEndpointsCount: Int,
        val mcpCount: Int
    )

    data class OpenCodeModelView(
        val id: String,
        val name: String,
        val providerId: String,
        val providerName: String,
        val detail: String?,
        val enabled: Boolean
    )

    data class OpenCodeIntegrationView(
        val id: String,
        val name: String,
        val connected: Boolean,
        val connectionLabels: List<Pair<String, String>>,
        val supportsKey: Boolean,
        val supportsOAuth: Boolean,
        val supportsExternal: Boolean,
        val externalMethodId: String?,
        val oauthMethodId: String?
    )

    data class OpenCodeCustomEndpointView(
        val id: String,
        val name: String,
        val kind: String,
        val baseUrl: String,
        val hasApiKey: Boolean,
        val apiKeyHint: String?,
        val modelsCsv: String,
        val modelCount: Int
    )

    data class McpServerView(
        val name: String,
        val saved: Boolean,
        val remote: Boolean,
        val url: String,
        val headersText: String,
        val commandText: String,
        val envText: String,
        val status: String?,
        val error: String?,
        val enabled: Boolean,
        val toolCount: Int = 0
    )

    data class McpPresetContext(
        val deviceHeadersText: String,
        val bridgePort: Int,
        val netcapOn: Boolean,
        val plugins: List<Pair<String, String>> // id to name
    )

    data class SkillView(
        val id: String,
        val name: String,
        val description: String,
        val enabled: Boolean,
        val hasSource: Boolean
    )

    data class CodexOverview(
        val stateLabel: String,
        val accountSummary: String?,
        val usagePercent: Int?,
        val providersCount: Int,
        val permissionMode: String,
        val mcpCount: Int
    )

    data class CodexAccountView(
        val cli: CliSnapshot,
        val stateLabel: String,
        val signedOut: Boolean,
        val email: String?,
        val plan: String?,
        val loginUrl: String?,
        val loginCode: String?
    )

    data class CodexUsageWindowView(
        val usedPercent: Double,
        val windowMinutes: Long?,
        val resetsAtEpochSec: Long?
    )

    data class CodexUsageView(
        val plan: String?,
        val ready: Boolean,
        val primary: CodexUsageWindowView?,
        val secondary: CodexUsageWindowView?
    )

    data class CodexCustomProviderView(
        val id: String,
        val name: String,
        val baseUrl: String,
        val hasApiKey: Boolean,
        val apiKeyHint: String?,
        val envKey: String,
        val modelsCsv: String,
        val modelCount: Int,
        val firstModelId: String
    )

    data class CodexPluginView(
        val id: String,
        val name: String,
        val title: String,
        val description: String,
        val version: String?,
        val installed: Boolean,
        val enabled: Boolean,
        val marketplace: String,
        val marketplacePath: String?
    )

    data class CodexPluginsList(
        val plugins: List<CodexPluginView>,
        val errors: List<String>,
        val loadError: String?
    )

    data class JarvisStateSnapshot(
        val attached: Boolean,
        val enabled: Boolean,
        val voiceAssistant: Boolean,
        val jarvisInAll: String,
        val agent: String,
        val modelId: String,
        val availableModels: List<Pair<String, String>>, // id to label
        val enabledAgents: Set<AgentKind>,
        val persona: String,
        val aboutUser: String,
        val mcpAdded: Boolean,
        val mcpStatus: String?,
        val claudeRuleAllowed: Boolean,
        val hasMic: Boolean,
        val skillInstalled: Boolean?,
        val hotword: String,
        val wakePhrase: String,
        val wakeMatch: String,
        val handsFree: Boolean,
        val headsetButton: Boolean,
        val autoSend: Boolean,
        val sendMode: String,
        val silenceMs: Int,
        val answerSend: String,
        val sendPhrasesOn: Boolean,
        val sendPhrases: String,
        val cancelPhrasesOn: Boolean,
        val cancelPhrases: String,
        val listenAfter: String,
        val followUpSeconds: Int,
        val maxListenSeconds: Int,
        val sideTalk: String,
        val busyBehavior: String,
        val earcons: Boolean,
        val sttEngine: String,
        val sttLanguage: String,
        val cmdStop: String,
        val cmdBye: String,
        val cmdRepeat: String,
        val cmdSlower: String,
        val cmdFaster: String,
        val cmdQuietOn: String,
        val cmdQuietOff: String,
        val cmdNewSession: String,
        val interruptPhrases: String,
        val quietMode: Boolean,
        val ttsEngine: String,
        val ttsLanguage: String,
        val ttsVoice: String,
        val hasTtsApiKey: Boolean,
        val ttsBaseUrl: String,
        val ttsModel: String,
        val ttsRate: Float,
        val ttsPitch: Float,
        val speakProgress: Boolean,
        val deviceVoices: List<DeviceVoiceOption>,
        val eventRouting: String,
        val taskApprovals: String,
        val stallMinutes: Int,
        val announceDone: Boolean,
        val announceOffscreenOnly: Boolean,
        val announceSummary: Boolean,
        val announceUsageLow: Boolean,
        val managerSpeakDefault: Boolean,
        val waitGuard: String,
        val eventBatchMs: Int,
        val autopilotMaxNudges: Int,
        val permissionPolicy: String,
        val allowSettingChanges: Boolean,
        val keepScreenOn: String,
        val allowAgentWhenLocked: Boolean,
        val orbSize: String,
        val orbStyle: String,
        val floating: Boolean,
        val canDrawOverlays: Boolean,
        val haptics: Boolean,
        val showActivity: Boolean,
        val showTranscript: Boolean,
        val avatarEnabled: Boolean,
        val avatarScale: Float,
        val contextInPrompt: Boolean,
        val rotateIdleMinutes: Int,
        val rotateMaxMessages: Int,
        val carryOver: Boolean,
        val currentChatMessages: Int,
        val memory: String,
        val inChatEnabled: Boolean,
        val inChatTrigger: String,
        val inChatAgent: String,
        val inChatSpeak: Boolean,
        val inChatBusy: String
    )

    data class DeviceVoiceOption(
        val name: String,
        val localeTag: String,
        val localeDisplayName: String,
        val voiceVariant: String
    )

    interface Adapter {
        // AGENTS
        suspend fun getAgentsState(): AgentsState
        suspend fun setEnabledAgents(agents: Set<AgentKind>)
        suspend fun setVibrateDone(on: Boolean)
        suspend fun setVibrateNeedsYou(on: Boolean)
        suspend fun setNotificationsOn(on: Boolean)
        suspend fun setNotifyNeedsYou(on: Boolean)
        suspend fun setNotifyFinished(on: Boolean)
        suspend fun setInAppBanner(on: Boolean)

        // ANTIGRAVITY / AGY_CLI / AGY_CLOUD / AGY_VOICE
        suspend fun getAntigravityOverview(): AntigravityOverview
        suspend fun getAgyCliState(): AgyCliState
        suspend fun refreshAgyCli()
        suspend fun installAgy()
        suspend fun updateAgy()
        suspend fun agySignIn(): String? // returns login URL if available
        suspend fun agySignOut(): Result<Unit>
        suspend fun agySaveCurrentAccount(): Result<Unit>
        suspend fun agySwitchAccount(email: String): Result<Unit>
        suspend fun agyDeleteAccount(email: String): Result<Unit>
        suspend fun setHubWsMode(ws: Boolean)
        suspend fun setAgyWebAccess(on: Boolean): Result<Boolean>

        suspend fun getAgyCloudState(): AgyCloudState
        suspend fun setAgyCloudEnabled(on: Boolean)
        suspend fun refreshAgyCloudProjects(): Result<Unit>
        suspend fun createAgyCloudProject(name: String, repoIds: List<String>): Result<String>
        suspend fun renameAgyCloudProject(id: String, name: String): Result<Unit>
        suspend fun deleteAgyCloudProject(id: String): Result<Unit>
        suspend fun getAgyCloudConnectUrl(pluginId: String): Result<String>
        suspend fun disconnectAgyCloudPlugin(pluginId: String): Result<Unit>

        suspend fun getAgyVoiceState(): AgyVoiceState
        suspend fun setAgyVoiceName(name: String)
        suspend fun setAgyVoiceSpeed(speed: Double)
        suspend fun setAgyVoiceLanguage(tag: String)
        suspend fun setAgyVoiceSpeaker(on: Boolean)
        suspend fun setAgyVoiceCaptions(on: Boolean)
        suspend fun setAgyVoiceBubble(on: Boolean)

        // OPENCODE
        suspend fun getOpenCodeOverview(): OpenCodeOverview
        suspend fun getOpenCodeServerCli(): CliSnapshot
        suspend fun refreshOpenCodeStatus()
        suspend fun startOpenCodeCliJob(action: String)
        suspend fun restartOpenCodeServer(): Result<Unit>
        suspend fun getOpenCodePermissionMode(): String
        suspend fun setOpenCodePermissionMode(mode: String)
        suspend fun getOpenCodeDefaultAgent(): String
        suspend fun setOpenCodeDefaultAgent(agent: String)
        suspend fun getOpenCodeAgents(): List<Pair<String, String>>
        suspend fun getOpenCodeIntegrations(): Result<List<OpenCodeIntegrationView>>
        suspend fun getOpenCodeCustomEndpoints(): Result<List<OpenCodeCustomEndpointView>>
        suspend fun getOpenCodeModels(): List<OpenCodeModelView>
        suspend fun getOpenCodeHiddenProviders(): Set<String>
        suspend fun setOpenCodeProviderEnabled(providerId: String, enabled: Boolean)
        suspend fun setOpenCodeModelEnabled(modelId: String, enabled: Boolean)
        suspend fun setOpenCodeProviderModelsEnabled(providerId: String, enabled: Boolean)
        suspend fun connectOpenCodeKey(integrationId: String, key: String): Result<Unit>
        suspend fun connectOpenCodeExternal(integrationId: String, methodId: String): Result<Unit>
        suspend fun startOpenCodeOAuth(integrationId: String, methodId: String): Result<Pair<String, String?>> // url to userCode
        suspend fun removeOpenCodeCredential(credentialId: String): Result<Unit>
        suspend fun activateOpenCodeCredential(credentialId: String): Result<Unit>
        suspend fun saveOpenCodeCustomEndpoint(id: String, name: String, kind: String, baseUrl: String, apiKey: String?, modelsCsv: String): Result<Unit>
        suspend fun deleteOpenCodeCustomEndpoint(id: String): Result<Unit>
        suspend fun getOpenCodeMcpServers(): Result<List<McpServerView>>
        suspend fun setOpenCodeMcpEnabled(name: String, enabled: Boolean): Result<Unit>
        suspend fun addOpenCodeRemoteMcp(name: String, url: String, headers: Map<String, String>): Result<Unit>
        suspend fun addOpenCodeLocalMcp(name: String, command: List<String>, env: Map<String, String>): Result<Unit>
        suspend fun removeOpenCodeMcp(name: String): Result<Unit>

        // CODEX
        suspend fun getCodexOverview(): CodexOverview
        suspend fun getCodexAccountView(): CodexAccountView
        suspend fun refreshCodexStatus()
        suspend fun startCodexCliJob(action: String)
        suspend fun restartCodexServer(): Result<Unit>
        suspend fun startCodexLogin(deviceCode: Boolean): String? // returns url if immediately available
        suspend fun cancelCodexLogin()
        suspend fun logoutCodex()
        suspend fun getCodexUsage(): CodexUsageView
        suspend fun refreshCodexRateLimits()
        suspend fun getCodexProviders(): List<CodexCustomProviderView>
        suspend fun saveCodexProvider(id: String, name: String, baseUrl: String, apiKey: String?, envKey: String, modelsCsv: String): Result<Unit>
        suspend fun testCodexProvider(id: String): Result<String>
        suspend fun deleteCodexProvider(id: String): Result<Unit>
        suspend fun getCodexPermissionMode(): String
        suspend fun setCodexPermissionMode(mode: String)
        suspend fun getCodexMcpServers(): Result<List<McpServerView>>
        suspend fun setCodexMcpEnabled(name: String, enabled: Boolean): Result<Unit>
        suspend fun addCodexRemoteMcp(name: String, url: String, headers: Map<String, String>): Result<Unit>
        suspend fun addCodexLocalMcp(name: String, command: List<String>, env: Map<String, String>): Result<Unit>
        suspend fun removeCodexMcp(name: String): Result<Unit>
        suspend fun listCodexPlugins(): CodexPluginsList
        suspend fun installCodexPlugin(name: String, marketplace: String, marketplacePath: String?): Result<String>
        suspend fun uninstallCodexPlugin(pluginId: String): Result<Unit>
        suspend fun setCodexPluginEnabled(pluginId: String, enabled: Boolean): Result<Unit>
        suspend fun addCodexMarketplace(source: String): Result<String>

        // Shared MCP & Skills
        suspend fun getMcpPresetContext(): McpPresetContext
        suspend fun listSkills(agent: AgentKind): Result<List<SkillView>>
        suspend fun installSkillsFromRepo(agent: AgentKind, repo: String): Result<String>
        suspend fun updateSkill(agent: AgentKind, id: String): Result<Unit>
        suspend fun removeSkill(agent: AgentKind, id: String): Result<Unit>
        suspend fun setSkillEnabled(agent: AgentKind, id: String, enabled: Boolean): Result<Unit>

        // JARVIS
        suspend fun getJarvisState(): JarvisStateSnapshot
        fun setJarvisEnabled(on: Boolean)
        fun setJarvisVoiceAssistant(on: Boolean)
        fun setJarvisInAll(mode: String)
        fun setJarvisAgent(agent: String)
        fun setJarvisModelId(modelId: String)
        fun setJarvisPersona(persona: String)
        fun setJarvisAboutUser(about: String)
        suspend fun addJarvisMcp(agent: AgentKind): Result<String>
        suspend fun allowJarvisClaudeTools(): Result<Unit>
        suspend fun installJarvisSkill(agent: AgentKind): Result<String>
        fun setJarvisHotword(hotword: String)
        fun setJarvisWakePhrase(phrase: String)
        fun setJarvisWakeMatch(match: String)
        fun setJarvisHandsFree(on: Boolean)
        fun setJarvisHeadsetButton(on: Boolean)
        fun setJarvisAutoSend(on: Boolean)
        fun setJarvisSendMode(mode: String)
        fun setJarvisSilenceMs(ms: Int)
        fun setJarvisAnswerSend(mode: String)
        fun setJarvisSendPhrasesOn(on: Boolean)
        fun setJarvisSendPhrases(raw: String)
        fun setJarvisCancelPhrasesOn(on: Boolean)
        fun setJarvisCancelPhrases(raw: String)
        fun setJarvisListenAfter(mode: String)
        fun setJarvisFollowUpSeconds(sec: Int)
        fun setJarvisMaxListenSeconds(sec: Int)
        fun setJarvisSideTalk(mode: String)
        fun setJarvisBusyBehavior(mode: String)
        fun setJarvisEarcons(on: Boolean)
        fun setJarvisSttEngine(engine: String)
        fun setJarvisSttLanguage(lang: String)
        fun setJarvisShortcut(prefId: String, raw: String)
        fun setJarvisQuietMode(on: Boolean)
        fun setJarvisTtsEngine(engine: String)
        fun setJarvisTtsLanguage(lang: String)
        fun setJarvisTtsVoice(voice: String)
        fun setJarvisTtsApiKey(key: String)
        fun setJarvisTtsBaseUrl(url: String)
        fun setJarvisTtsModel(model: String)
        fun setJarvisTtsRate(rate: Float)
        fun setJarvisTtsPitch(pitch: Float)
        suspend fun testJarvisVoice()
        fun setJarvisSpeakProgress(on: Boolean)
        fun setJarvisEventRouting(routing: String)
        fun setJarvisTaskApprovals(mode: String)
        fun setJarvisStallMinutes(minutes: Int)
        fun setJarvisAnnounceDone(on: Boolean)
        fun setJarvisAnnounceOffscreenOnly(on: Boolean)
        fun setJarvisAnnounceSummary(on: Boolean)
        fun setJarvisAnnounceUsageLow(on: Boolean)
        fun setJarvisManagerSpeakDefault(on: Boolean)
        fun setJarvisWaitGuard(mode: String)
        fun setJarvisEventBatchMs(ms: Int)
        fun setJarvisAutopilotMaxNudges(nudges: Int)
        fun setJarvisPermissionPolicy(policy: String)
        fun setJarvisAllowSettingChanges(on: Boolean)
        fun setJarvisKeepScreenOn(mode: String)
        fun setJarvisAllowAgentWhenLocked(on: Boolean)
        fun setJarvisOrbSize(size: String)
        fun setJarvisOrbStyle(style: String)
        fun setJarvisFloating(on: Boolean)
        fun setJarvisHaptics(on: Boolean)
        fun setJarvisShowActivity(on: Boolean)
        fun setJarvisShowTranscript(on: Boolean)
        fun setJarvisAvatarEnabled(on: Boolean)
        fun setJarvisAvatarScale(scale: Float)
        fun setJarvisContextInPrompt(on: Boolean)
        fun setJarvisRotateIdleMinutes(minutes: Int)
        fun setJarvisRotateMaxMessages(maxMsgs: Int)
        fun setJarvisCarryOver(on: Boolean)
        fun newJarvisSession()
        fun setJarvisMemory(memory: String)
        fun setJarvisInChatEnabled(on: Boolean)
        fun setJarvisInChatTrigger(trigger: String)
        fun setJarvisInChatAgent(agent: String)
        fun setJarvisInChatSpeak(on: Boolean)
        fun setJarvisInChatBusy(mode: String)
    }

    // ------------------------------------------------------------------ Page building

    override suspend fun buildPage(pageId: String): JsonObject? {
        return when (pageId) {
            "AGENTS" -> buildAgentsPage()
            "ANTIGRAVITY" -> buildAntigravityPage()
            "AGY_CLI" -> buildAgyCliPage()
            "AGY_CLOUD" -> buildAgyCloudPage()
            "AGY_VOICE" -> buildAgyVoicePage()
            "OPENCODE" -> buildOpenCodePage()
            "OPENCODE_PAGE", "OPENCODE_PAGE:SERVER" -> buildOpenCodeServerPage()
            "OPENCODE_PAGE:DEFAULTS" -> buildOpenCodeDefaultsPage()
            "OPENCODE_PAGE:PROVIDERS" -> buildOpenCodeProvidersPage()
            "OPENCODE_PAGE:MCP" -> buildOpenCodeMcpPage()
            "OPENCODE_PAGE:SKILLS" -> buildSkillsPage("OPENCODE_PAGE:SKILLS", "OpenCode Skills", "OPENCODE", "oc_skills", AgentKind.OPENCODE)
            "CODEX" -> buildCodexPage()
            "CODEX_PAGE", "CODEX_PAGE:ACCOUNT" -> buildCodexAccountPage()
            "CODEX_PAGE:USAGE" -> buildCodexUsagePage()
            "CODEX_PAGE:PROVIDERS" -> buildCodexProvidersPage()
            "CODEX_PAGE:PERMISSIONS" -> buildCodexPermissionsPage()
            "CODEX_PAGE:MCP" -> buildCodexMcpPage()
            "CODEX_PAGE:PLUGINS" -> buildCodexPluginsPage()
            "CODEX_PAGE:SKILLS" -> buildSkillsPage("CODEX_PAGE:SKILLS", "Codex Skills", "CODEX", "codex_skills", AgentKind.CODEX)
            "JARVIS" -> buildJarvisMainPage()
            "JARVIS_AGENT" -> buildJarvisAgentPage()
            "JARVIS_PERSONALITY" -> buildJarvisPersonalityPage()
            "JARVIS_SETUP" -> buildJarvisSetupPage()
            "JARVIS_WAKE" -> buildJarvisWakePage()
            "JARVIS_LISTEN" -> buildJarvisListenPage()
            "JARVIS_VOICE" -> buildJarvisVoicePage()
            "JARVIS_TASKS" -> buildJarvisTasksPage()
            "JARVIS_APPROVALS" -> buildJarvisApprovalsPage()
            "JARVIS_SCREEN" -> buildJarvisScreenPage()
            "JARVIS_CHAT" -> buildJarvisChatPage()
            "JARVIS_IN_CHAT" -> buildJarvisInChatPage()
            else -> null
        }
    }

    // ------------------------------------------------------------------ AGENTS & ANTIGRAVITY

    private suspend fun buildAgentsPage(): JsonObject {
        val st = adapter.getAgentsState()
        val agentOptions = listOf(
            SettingOptionData(AgentKind.AGY.name, "Antigravity", "Google's coding agent through the agy hub"),
            SettingOptionData(AgentKind.CLAUDE.name, "Claude Code", "Anthropic's Claude Code CLI on this device"),
            SettingOptionData(AgentKind.OPENCODE.name, "OpenCode", "Open-source coding agent with 200+ providers"),
            SettingOptionData(AgentKind.CODEX.name, "Codex", "OpenAI's Codex CLI on this device"),
            SettingOptionData(
                AgentKind.DSH.name,
                "DeepSeek Harness",
                st.dshUnavailableReason?.takeIf { AgentKind.DSH !in st.enabledAgents }
                    ?: "DeepSeek's coding agent with any provider"
            ),
            SettingOptionData(AgentKind.LOCAL.name, "On-Device", "Chat with a local model (no tools)")
        )
        val alertItems = buildList {
            add(WebSyncPageSchema.toggleItem("vibrate_done", "Vibrate when a chat finishes", st.vibrateDone, "One light buzz when a chat finishes"))
            add(WebSyncPageSchema.toggleItem("vibrate_needs_you", "Vibrate when a chat needs you", st.vibrateNeedsYou, "Two short buzzes for approvals or questions"))
            add(WebSyncPageSchema.toggleItem("notifications_on", "Chat notifications", st.notificationsOn, "System alerts and in-app banners when chats need you or finish"))
            if (st.notificationsOn) {
                add(WebSyncPageSchema.toggleItem("notify_needs_you", "Notify when a chat needs you", st.notifyNeedsYou))
                add(WebSyncPageSchema.toggleItem("notify_finished", "Notify when a chat finishes", st.notifyFinished))
                add(WebSyncPageSchema.toggleItem("in_app_banner", "In-app banner", st.inAppBanner, "Show a banner inside AntiGem for other chats"))
                add(WebSyncPageSchema.buttonItem("open_notification_settings", "Notification Sound & Channels", "Open Android system notification settings"))
            }
        }
        return WebSyncPageSchema.page(
            id = "AGENTS",
            title = "Agents",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "agents_enabled",
                    title = "Enabled Agents",
                    description = "At least one agent stays on. Changing enabled agents requires restarting the AntiGem app on your phone.",
                    items = listOf(
                        WebSyncPageSchema.checklistItem(
                            id = "agents_enabled",
                            label = "Enabled Agents",
                            values = st.enabledAgents.map { it.name },
                            options = agentOptions
                        ),
                        WebSyncPageSchema.buttonItem(
                            id = "apply_restart_agents",
                            label = "Apply & Restart Info",
                            description = "Restart the AntiGem app on your phone to apply new agent selections"
                        )
                    )
                ),
                WebSyncPageSchema.section(
                    id = "agents_links",
                    title = "Context, Memory & Agents",
                    items = listOf(
                        WebSyncPageSchema.pageItem("GLOBAL_CONTEXT", "Global Context", "Instructions shared with every chat", icon = "description"),
                        WebSyncPageSchema.pageItem("AGENT_MEMORY", "Agent Memory", "Memories kept across chats", icon = "memory"),
                        WebSyncPageSchema.pageItem("ANTIGRAVITY", "Antigravity", "Account, CLI, Cloud Agents & Voice Calls", icon = "hub"),
                        WebSyncPageSchema.pageItem("OPENCODE", "OpenCode", "CLI, providers, endpoints & MCP", icon = "code"),
                        WebSyncPageSchema.pageItem("CODEX", "Codex", "Account, usage, providers, MCP & plugins", icon = "terminal")
                    )
                ),
                WebSyncPageSchema.section(
                    id = "agents_alerts",
                    title = "Notifications & Haptics",
                    items = alertItems
                )
            )
        )
    }

    private suspend fun buildAntigravityPage(): JsonObject {
        val ov = adapter.getAntigravityOverview()
        val cliBadge = when {
            ov.cliInstalled -> ov.cliVersion?.takeIf { it.isNotBlank() } ?: "Installed"
            else -> "Not installed"
        }
        val mcpBadge = when {
            ov.totalMcpCount == 0 -> "None"
            ov.activeMcpCount > 0 -> "${ov.activeMcpCount} active"
            else -> "All off"
        }
        return WebSyncPageSchema.page(
            id = "ANTIGRAVITY",
            title = "Antigravity",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "agy_menu",
                    title = "Antigravity",
                    agent = "AGY",
                    items = listOf(
                        WebSyncPageSchema.pageItem("AGY_CLI", "Account & CLI", "Google sign-in, agy CLI, saved accounts", icon = "terminal", badge = cliBadge),
                        WebSyncPageSchema.pageItem("AGY_CLOUD", "Cloud Agents", "Antigravity chats on Google Cloud", icon = "cloud", badge = if (ov.cloudEnabled) "On" else "Off"),
                        WebSyncPageSchema.pageItem("AGY_VOICE", "Voice Calls", "Voice, speed, language & floating call window", icon = "voice", badge = if (ov.voiceBubble) "Floating on" else null),
                        WebSyncPageSchema.pageItem("MCP", "MCP Servers", "Manage Antigravity MCP servers", icon = "hub", badge = mcpBadge),
                        WebSyncPageSchema.pageItem("SKILLS_PLUGINS", "Skills & Plugins", "Skills and plugins for Antigravity", icon = "auto_awesome", badge = "${ov.skillsCount} skills · ${ov.pluginsCount} plugins"),
                        WebSyncPageSchema.pageItem("cat:Commands & Permissions", "Commands & Permissions", "Command auto-execution policy", icon = "security", badge = ov.commandPolicyLabel)
                    )
                )
            )
        )
    }

    private suspend fun buildAgyCliPage(): JsonObject {
        val st = adapter.getAgyCliState()
        val jobRunning = st.cli.job?.running == true
        val cliActions = when (st.cli.state) {
            "missing" -> listOf(WebSyncPageSchema.cliAction("install_agy", if (jobRunning) "Installing…" else "Install agy", style = "primary", disabled = jobRunning, busy = jobRunning))
            "installed" -> listOf(WebSyncPageSchema.cliAction("update_agy", if (jobRunning && st.cli.job?.kind == "update") "Checking…" else "Check for updates", style = "default", disabled = jobRunning, busy = jobRunning))
            else -> emptyList()
        }
        val cliNote = if (!st.isRemoteMode && st.isX86) {
            "x86_64 device: installs agy Linux build behind a launcher."
        } else {
            "Installed with Google's official installer on ${if (st.isRemoteMode) "the server" else "this device"}."
        }

        val authValue = when {
            st.authChecking -> "Checking…"
            st.signedIn -> st.displayName.ifBlank { st.email.ifBlank { "Signed in" } }
            else -> "Signed out"
        }
        val authTone = when {
            st.authChecking -> "muted"
            st.signedIn -> "ok"
            else -> "warn"
        }
        val accountItems = buildList {
            add(WebSyncPageSchema.infoItem("agy_auth_status", "Status", authValue, tone = authTone, description = st.email.takeIf { it.isNotBlank() && it != authValue }))
            if (st.signedIn) {
                add(WebSyncPageSchema.buttonItem("agy_sign_out", "Sign Out", style = "danger", confirm = "Sign out of Antigravity?"))
            } else {
                add(WebSyncPageSchema.buttonItem("agy_sign_in", "Sign in with Google", style = "primary"))
            }
        }

        val savedAccountItems = buildList {
            if (!st.accountsSupported) {
                add(WebSyncPageSchema.infoItem("agy_accounts_unsupported", "Saved Accounts", "Update the bridge to switch saved accounts.", tone = "muted"))
            } else {
                if (st.accountsError != null) {
                    add(WebSyncPageSchema.infoItem("agy_accounts_error", "Account Switcher", st.accountsError, tone = "error"))
                }
                if (st.signedIn && !st.currentAccountSaved) {
                    add(WebSyncPageSchema.buttonItem("agy_save_current", "Save Current Account (${st.email.ifBlank { "Active" }})", style = "primary"))
                }
                val rows = st.savedAccounts.map { acc ->
                    val actions = buildList {
                        if (!acc.active) add(WebSyncPageSchema.rowAction("switch", "Switch"))
                        add(WebSyncPageSchema.rowAction("delete", "Delete", danger = true, confirm = "Delete saved copy of ${acc.name}?"))
                    }
                    WebSyncPageSchema.listRow(
                        id = acc.email,
                        title = acc.name.ifBlank { acc.email },
                        subtitle = acc.email,
                        status = if (acc.active) "Active" else null,
                        statusTone = if (acc.active) "ok" else null,
                        actions = actions
                    )
                }
                add(
                    WebSyncPageSchema.listItem(
                        id = "agy_accounts_list",
                        label = "Saved Accounts",
                        rows = rows,
                        emptyText = "No saved accounts yet"
                    )
                )
            }
        }

        return WebSyncPageSchema.page(
            id = "AGY_CLI",
            title = "Account & CLI",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "agy_cli_card",
                    title = "Antigravity CLI",
                    agent = "AGY",
                    items = listOf(
                        WebSyncPageSchema.cliItem(
                            id = "agy_cli",
                            label = "Antigravity CLI (agy)",
                            state = st.cli.state,
                            version = st.cli.version,
                            path = st.cli.path,
                            message = st.cli.message,
                            job = st.cli.job?.let {
                                WebSyncPageSchema.cliJob(it.kind, it.running, it.exitCode?.let { c -> c == 0 }, it.exitCode, it.log)
                            },
                            actions = cliActions,
                            refreshId = "refresh_agy_cli",
                            note = cliNote
                        )
                    )
                ),
                WebSyncPageSchema.section(
                    id = "agy_account",
                    title = "Google Account",
                    agent = "AGY",
                    items = accountItems
                ),
                WebSyncPageSchema.section(
                    id = "agy_saved_accounts",
                    title = "Saved Accounts",
                    agent = "AGY",
                    items = savedAccountItems
                ),
                WebSyncPageSchema.section(
                    id = "agy_transport",
                    title = "Hub Transport & Browser Access",
                    agent = "AGY",
                    items = listOf(
                        WebSyncPageSchema.toggleItem(
                            id = "hub_ws_mode",
                            label = "WebSocket connection",
                            value = st.hubWsMode,
                            description = "Use hub /connect-websocket instead of gRPC HTTP/2 (requires restarting AntiGem on your phone)."
                        ),
                        WebSyncPageSchema.toggleItem(
                            id = "agy_browser_access",
                            label = "Browser access",
                            value = st.webAccessEnabled == true,
                            description = "Open Antigravity's own web UI through the bridge proxy.",
                            disabled = st.webAccessEnabled == null
                        )
                    )
                )
            )
        )
    }

    private suspend fun buildAgyCloudPage(): JsonObject {
        val st = adapter.getAgyCloudState()
        val items = buildList {
            add(
                WebSyncPageSchema.toggleItem(
                    id = "cloud_enabled",
                    label = "Cloud Agents",
                    value = st.enabled,
                    description = "Run Antigravity chats in Google's cloud VM with your GitHub repositories."
                )
            )
            if (st.enabled) {
                if (st.error != null) {
                    add(WebSyncPageSchema.infoItem("cloud_error", "Cloud Status", st.error, tone = "error"))
                }
                val repoOpts = st.availableRepos.map { SettingOptionData(it.resourceId, it.displayName.ifBlank { it.resourceId }) }
                val projectRows = st.projects.map { p ->
                    val sub = when (p.repoNames.size) {
                        0 -> "No repos"
                        1 -> p.repoNames[0]
                        else -> "${p.repoNames[0]} +${p.repoNames.size - 1}"
                    }
                    WebSyncPageSchema.listRow(
                        id = p.id,
                        title = p.name,
                        subtitle = sub,
                        actions = listOf(
                            WebSyncPageSchema.rowAction(
                                id = "rename",
                                label = "Rename",
                                form = listOf(WebSyncPageSchema.formField("name", "Project Name", "text", value = p.name, required = true))
                            ),
                            WebSyncPageSchema.rowAction(
                                id = "delete",
                                label = "Delete",
                                danger = true,
                                confirm = "Delete cloud project '${p.name}' and all its cloud chats?"
                            )
                        )
                    )
                }
                val addForm = buildList {
                    add(WebSyncPageSchema.formField("name", "Project Name", "text", required = true, placeholder = "My Cloud Project"))
                    if (repoOpts.isNotEmpty()) {
                        add(WebSyncPageSchema.formField("repos", "GitHub Repositories", "checklist", options = repoOpts))
                    }
                }
                add(
                    WebSyncPageSchema.listItem(
                        id = "cloud_projects",
                        label = "Cloud Projects",
                        rows = projectRows,
                        emptyText = "No cloud projects yet",
                        addLabel = "New Cloud Project",
                        addForm = addForm
                    )
                )
                add(WebSyncPageSchema.buttonItem("refresh_cloud_projects", "Refresh Cloud Projects"))

                val pluginRows = st.plugins.map { pl ->
                    val status = when {
                        pl.connected -> "Connected"
                        pl.expired -> "Expired"
                        else -> "Not connected"
                    }
                    val tone = when {
                        pl.connected -> "ok"
                        pl.expired -> "warn"
                        else -> "muted"
                    }
                    val actions = if (pl.connected) {
                        listOf(WebSyncPageSchema.rowAction("disconnect", "Disconnect", danger = true, confirm = "Disconnect ${pl.name}?"))
                    } else {
                        listOf(WebSyncPageSchema.rowAction("connect", "Connect"))
                    }
                    WebSyncPageSchema.listRow(
                        id = pl.id,
                        title = pl.name,
                        subtitle = pl.account.takeIf { it.isNotBlank() } ?: pl.description.takeIf { it.isNotBlank() },
                        status = status,
                        statusTone = tone,
                        actions = actions
                    )
                }
                add(
                    WebSyncPageSchema.listItem(
                        id = "cloud_connections",
                        label = "Connections",
                        rows = pluginRows,
                        emptyText = "No cloud connections reported"
                    )
                )
            }
        }
        return WebSyncPageSchema.page(
            id = "AGY_CLOUD",
            title = "Cloud Agents",
            sections = listOf(WebSyncPageSchema.section("agy_cloud_main", "Cloud Agents", items, agent = "AGY"))
        )
    }

    private suspend fun buildAgyVoicePage(): JsonObject {
        val st = adapter.getAgyVoiceState()
        val voiceOpts = st.voices.map { (name, tone) -> SettingOptionData(name, name, tone) }
        val speedOpts = st.speeds.map { s -> SettingOptionData(s.toString(), "${s}x") }
        val langOpts = listOf(SettingOptionData(AgyVoicePreferences.LANGUAGE_AUTO, "Phone language (Auto)")) +
            st.languages.map { (tag, native, eng) -> SettingOptionData(tag, "$native ($eng)") }

        val prefItems = buildList {
            add(WebSyncPageSchema.selectItem("agy_voice_name", "Voice", st.voice, voiceOpts))
            add(WebSyncPageSchema.selectItem("agy_voice_speed", "Speed", st.speed.toString(), speedOpts))
            add(WebSyncPageSchema.selectItem("agy_voice_language", "Language", st.language, langOpts))
            add(WebSyncPageSchema.toggleItem("agy_voice_speaker", "Start on loudspeaker", st.speaker))
            add(WebSyncPageSchema.toggleItem("agy_voice_captions", "Live captions", st.captions))
            add(WebSyncPageSchema.toggleItem("agy_voice_bubble", "Floating Call Window", st.bubble, "Float over other apps while a call is active"))
            if (st.bubble && !st.canDrawOverlays) {
                add(
                    WebSyncPageSchema.infoItem(
                        id = "agy_voice_overlay_warn",
                        label = "Permission",
                        value = "Needs 'Display over other apps'",
                        tone = "warn",
                        description = "Grant overlay permission in the AntiGem Android app."
                    )
                )
            }
        }

        return WebSyncPageSchema.page(
            id = "AGY_VOICE",
            title = "Voice Calls",
            sections = listOf(
                WebSyncPageSchema.section("agy_voice_prefs", "Voice Call Settings", prefItems, agent = "AGY"),
                WebSyncPageSchema.section(
                    id = "agy_voice_shortcuts",
                    title = "Call from Anywhere",
                    agent = "AGY",
                    items = listOf(
                        WebSyncPageSchema.buttonItem("add_voice_tile", "Add Quick Settings Tile", "Add the Voice Call tile to Android Quick Settings"),
                        WebSyncPageSchema.buttonItem("pin_voice_shortcut", "Add to Home Screen", "Pin a Voice Call shortcut to your Android launcher")
                    )
                )
            )
        )
    }

    // ------------------------------------------------------------------ OPENCODE

    private suspend fun buildOpenCodePage(): JsonObject {
        val ov = adapter.getOpenCodeOverview()
        val cliBadge = if (ov.ready) (ov.version ?: ov.stateLabel) else ov.stateLabel
        val modeLabel = when (ov.permissionMode) {
            OpenCodePreferences.MODE_AUTO -> "Auto"
            OpenCodePreferences.MODE_DEFAULT -> "Default"
            else -> "Ask"
        }
        val totalProviders = ov.connectedCount + ov.customEndpointsCount
        return WebSyncPageSchema.page(
            id = "OPENCODE",
            title = "OpenCode",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "opencode_menu",
                    title = "OpenCode",
                    agent = "OPENCODE",
                    items = listOf(
                        WebSyncPageSchema.pageItem("OPENCODE_PAGE:SERVER", "OpenCode CLI", "Install, update, and restart OpenCode", icon = "dns", badge = cliBadge),
                        WebSyncPageSchema.pageItem("OPENCODE_PAGE:DEFAULTS", "Permissions & Agent", "Default approval mode and agent", icon = "tune", badge = modeLabel),
                        WebSyncPageSchema.pageItem("OPENCODE_PAGE:PROVIDERS", "Custom Providers", "Built-in logins and custom endpoints", icon = "cloud", badge = if (totalProviders > 0) "$totalProviders connected" else null),
                        WebSyncPageSchema.pageItem("OPENCODE_PAGE:MCP", "MCP Servers", "Tools OpenCode can call", icon = "hub", badge = "${ov.mcpCount} servers"),
                        WebSyncPageSchema.pageItem("OPENCODE_PAGE:SKILLS", "Skills", "Manage OpenCode skills", icon = "psychology")
                    )
                )
            )
        )
    }

    private suspend fun buildOpenCodeServerPage(): JsonObject {
        val cli = adapter.getOpenCodeServerCli()
        val running = cli.job?.running == true
        val actions = buildList {
            if (cli.state == "missing") {
                add(WebSyncPageSchema.cliAction("oc_install", if (running) "Installing…" else "Install OpenCode", style = "primary", disabled = running, busy = running))
            } else if (cli.state == "installed") {
                add(WebSyncPageSchema.cliAction("oc_update", if (running && cli.job?.kind == "update") "Checking…" else "Check for updates", disabled = running, busy = running))
                add(WebSyncPageSchema.cliAction("oc_restart", "Restart OpenCode", confirm = "Restart OpenCode? Running replies will stop."))
            }
        }
        return WebSyncPageSchema.page(
            id = "OPENCODE_PAGE:SERVER",
            title = "OpenCode CLI",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "oc_server",
                    title = "OpenCode Server",
                    agent = "OPENCODE",
                    items = listOf(
                        WebSyncPageSchema.cliItem(
                            id = "oc_cli",
                            label = "OpenCode CLI",
                            state = cli.state,
                            version = cli.version,
                            path = cli.path,
                            message = cli.message,
                            job = cli.job?.let { WebSyncPageSchema.cliJob(it.kind, it.running, it.exitCode?.let { c -> c == 0 }, it.exitCode, it.log) },
                            actions = actions,
                            refreshId = "oc_refresh",
                            note = "Install command: curl -fsSL https://opencode.ai/v2/install | bash"
                        )
                    )
                )
            )
        )
    }

    private suspend fun buildOpenCodeDefaultsPage(): JsonObject {
        val mode = adapter.getOpenCodePermissionMode()
        val agent = adapter.getOpenCodeDefaultAgent()
        val agents = adapter.getOpenCodeAgents().ifEmpty { listOf("build" to "Build", "plan" to "Plan") }
        return WebSyncPageSchema.page(
            id = "OPENCODE_PAGE:DEFAULTS",
            title = "Permissions & Agent",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "oc_defaults",
                    title = "Defaults",
                    agent = "OPENCODE",
                    items = listOf(
                        WebSyncPageSchema.selectItem(
                            id = "oc_permission_mode",
                            label = "Approval Mode",
                            value = mode,
                            options = listOf(
                                SettingOptionData(OpenCodePreferences.MODE_ASK, "Ask", "Ask before commands, file edits, and web access"),
                                SettingOptionData(OpenCodePreferences.MODE_AUTO, "Auto", "Allow everything without asking"),
                                SettingOptionData(OpenCodePreferences.MODE_DEFAULT, "Default", "Use OpenCode's own config rules")
                            )
                        ),
                        WebSyncPageSchema.selectItem(
                            id = "oc_default_agent",
                            label = "Default Agent",
                            value = agent,
                            options = agents.map { (id, name) -> SettingOptionData(id, name.replaceFirstChar { it.uppercase() }) },
                            description = "Build makes changes; Plan only reads."
                        )
                    )
                )
            )
        )
    }

    private suspend fun buildOpenCodeProvidersPage(): JsonObject {
        val integrationsRes = adapter.getOpenCodeIntegrations()
        val customsRes = adapter.getOpenCodeCustomEndpoints()
        val models = adapter.getOpenCodeModels()
        val hiddenProviders = adapter.getOpenCodeHiddenProviders()

        val integrations = integrationsRes.getOrNull().orEmpty()
        val byId = integrations.associateBy { it.id }

        fun integrationActions(integ: OpenCodeIntegrationView): List<JsonObject> = buildList {
            if (integ.supportsKey) {
                add(
                    WebSyncPageSchema.rowAction(
                        id = "connect_key",
                        label = "API Key",
                        form = listOf(WebSyncPageSchema.formField("api_key", "API Key", "password", required = true))
                    )
                )
            }
            if (integ.supportsOAuth && integ.oauthMethodId != null) {
                add(WebSyncPageSchema.rowAction(id = "start_oauth", label = "Sign in"))
            }
            if (integ.supportsExternal && integ.externalMethodId != null) {
                add(WebSyncPageSchema.rowAction(id = "connect_external", label = "Use Server Login"))
            }
        }

        val quickMeta = listOf(
            Triple("openai", "ChatGPT / OpenAI", "ChatGPT Plus/Pro or API key"),
            Triple("github-copilot", "GitHub Copilot", "Your Copilot subscription"),
            Triple("claude-agent", "Claude Subscription", "Uses Claude Code's login"),
            Triple("xai", "SuperGrok / xAI", "Grok subscription or API key"),
            Triple("opencode", "OpenCode Zen", "OpenCode console account"),
            Triple("opencode-go", "OpenCode Go", "OpenCode plan key"),
            Triple("openrouter", "OpenRouter", "Hundreds of models via key"),
            Triple("anthropic", "Anthropic API", "Claude models via API key")
        )
        val quickRows = quickMeta.mapNotNull { (id, title, sub) ->
            val integ = byId[id] ?: return@mapNotNull null
            WebSyncPageSchema.listRow(
                id = id,
                title = title,
                subtitle = sub,
                status = if (integ.connected) "Connected" else null,
                statusTone = if (integ.connected) "ok" else null,
                actions = integrationActions(integ)
            )
        }

        val allRows = integrations.map { integ ->
            WebSyncPageSchema.listRow(
                id = integ.id,
                title = integ.name,
                subtitle = integ.connectionLabels.joinToString(", ") { it.second }.takeIf { it.isNotBlank() },
                status = if (integ.connected) "Connected" else null,
                statusTone = if (integ.connected) "ok" else null,
                actions = integrationActions(integ)
            )
        }

        val connectedRows = integrations.filter { it.connected }.flatMap { integ ->
            integ.connectionLabels.map { (credId, label) ->
                val acts = buildList {
                    if (credId.startsWith("cred")) {
                        add(WebSyncPageSchema.rowAction("activate", "Use This"))
                        add(WebSyncPageSchema.rowAction("disconnect", "Disconnect", danger = true, confirm = "Disconnect ${integ.name} ($label)?"))
                    }
                }
                WebSyncPageSchema.listRow(
                    id = credId,
                    title = "${integ.name} · $label",
                    status = "Connected",
                    statusTone = "ok",
                    actions = acts
                )
            }
        }

        val customRows = customsRes.getOrNull().orEmpty().map { p ->
            val keyLabel = p.apiKeyHint?.let { "Key ($it)" } ?: if (p.hasApiKey) "Key set" else "No key"
            val form = listOf(
                WebSyncPageSchema.formField("name", "Name", "text", value = p.name, required = true),
                WebSyncPageSchema.formField(
                    "kind",
                    "Protocol",
                    "select",
                    value = p.kind,
                    options = listOf(
                        SettingOptionData("openai", "OpenAI-compatible"),
                        SettingOptionData("openai-responses", "OpenAI Responses"),
                        SettingOptionData("anthropic", "Anthropic")
                    )
                ),
                WebSyncPageSchema.formField("base_url", "Base URL", "text", value = p.baseUrl, required = true),
                WebSyncPageSchema.formField("api_key", "API Key (leave blank to keep)", "password", value = ""),
                WebSyncPageSchema.formField("models", "Models (comma-separated)", "text", value = p.modelsCsv, required = true)
            )
            WebSyncPageSchema.listRow(
                id = p.id,
                title = p.name,
                subtitle = "${p.baseUrl} · ${p.modelCount} models · $keyLabel",
                actions = listOf(
                    WebSyncPageSchema.rowAction("edit", "Edit", form = form),
                    WebSyncPageSchema.rowAction("delete", "Delete", danger = true, confirm = "Delete endpoint '${p.name}'?")
                )
            )
        }

        val addCustomForm = listOf(
            WebSyncPageSchema.formField("name", "Name", "text", required = true, placeholder = "My Endpoint"),
            WebSyncPageSchema.formField(
                "kind",
                "Protocol",
                "select",
                value = "openai",
                options = listOf(
                    SettingOptionData("openai", "OpenAI-compatible"),
                    SettingOptionData("openai-responses", "OpenAI Responses"),
                    SettingOptionData("anthropic", "Anthropic")
                )
            ),
            WebSyncPageSchema.formField("base_url", "Base URL", "text", required = true, placeholder = "http://localhost:11434/v1"),
            WebSyncPageSchema.formField("api_key", "API Key (optional)", "password"),
            WebSyncPageSchema.formField("models", "Models (comma-separated)", "text", required = true, placeholder = "llama3.2, qwen2.5-coder")
        )

        val modelGroupItems = models.groupBy { it.providerId }
            .toList()
            .sortedBy { (_, ms) -> ms.first().providerName.lowercase() }
            .map { (providerId, ms) ->
                WebSyncPageSchema.modelGroup(
                    id = providerId,
                    name = ms.first().providerName,
                    on = providerId !in hiddenProviders,
                    models = ms.map { m -> WebSyncPageSchema.modelGroupModel(m.id, m.name, m.enabled, m.detail) }
                )
            }

        val sections = buildList {
            integrationsRes.exceptionOrNull()?.let { err ->
                add(
                    WebSyncPageSchema.section(
                        id = "oc_providers_error",
                        title = "OpenCode Bridge",
                        agent = "OPENCODE",
                        items = listOf(
                            WebSyncPageSchema.infoItem("oc_providers_err", "Status", err.message ?: "Bridge unreachable", tone = "error"),
                            WebSyncPageSchema.buttonItem("oc_refresh_providers", "Refresh")
                        )
                    )
                )
            }
            if (connectedRows.isNotEmpty()) {
                add(
                    WebSyncPageSchema.section(
                        id = "oc_connected_accounts",
                        title = "Connected Accounts",
                        agent = "OPENCODE",
                        items = listOf(
                            WebSyncPageSchema.listItem("oc_connected_list", "Your Connections", connectedRows, emptyText = "No connected accounts yet.")
                        )
                    )
                )
            }
            add(
                WebSyncPageSchema.section(
                    id = "oc_providers_connect",
                    title = "Connect Providers",
                    agent = "OPENCODE",
                    items = listOf(
                        WebSyncPageSchema.listItem(
                            id = "oc_quick_providers",
                            label = "Quick Providers",
                            rows = quickRows,
                            display = "tiles",
                            accent = "opencode",
                            emptyText = "Load providers from OpenCode to connect"
                        ),
                        WebSyncPageSchema.listItem(
                            id = "oc_all_providers",
                            label = "All Providers (${allRows.size})",
                            rows = allRows,
                            display = "search",
                            searchTitle = "All Providers",
                            accent = "opencode"
                        )
                    )
                )
            )
            if (modelGroupItems.isNotEmpty()) {
                add(
                    WebSyncPageSchema.section(
                        id = "oc_models_section",
                        title = "Models",
                        agent = "OPENCODE",
                        items = listOf(
                            WebSyncPageSchema.modelGroupsItem(
                                id = "oc_model_groups",
                                label = "Visible Models",
                                description = "Turn providers or individual models off in the picker.",
                                groups = modelGroupItems,
                                accent = "opencode"
                            )
                        )
                    )
                )
            }
            add(
                WebSyncPageSchema.section(
                    id = "oc_manual_endpoints",
                    title = "Manual Endpoints",
                    agent = "OPENCODE",
                    items = listOf(
                        WebSyncPageSchema.listItem(
                            id = "oc_custom_providers",
                            label = "Custom Endpoints",
                            rows = customRows,
                            emptyText = "No custom endpoints yet",
                            addLabel = "Add Endpoint",
                            addForm = addCustomForm
                        )
                    )
                )
            )
        }

        return WebSyncPageSchema.page("OPENCODE_PAGE:PROVIDERS", "Providers & Endpoints", sections)
    }

    private suspend fun buildOpenCodeMcpPage(): JsonObject {
        val serversRes = adapter.getOpenCodeMcpServers()
        val presetCtx = adapter.getMcpPresetContext()
        val servers = serversRes.getOrNull().orEmpty()
        return buildMcpPage(
            pageId = "OPENCODE_PAGE:MCP",
            title = "OpenCode MCP Servers",
            agent = "OPENCODE",
            presetsItemId = "oc_mcp_presets",
            serversItemId = "oc_mcp_servers",
            refreshButtonId = "oc_mcp_refresh",
            servers = servers,
            error = serversRes.exceptionOrNull()?.message,
            presetCtx = presetCtx,
            includeOnlySavedEditDelete = true
        )
    }

    // ------------------------------------------------------------------ CODEX

    private suspend fun buildCodexPage(): JsonObject {
        val ov = adapter.getCodexOverview()
        val modeLabel = when (ov.permissionMode) {
            CodexPreferences.MODE_READ_ONLY -> "Read-only"
            CodexPreferences.MODE_ASK -> "Ask"
            CodexPreferences.MODE_FULL -> "Full access"
            else -> "Auto"
        }
        return WebSyncPageSchema.page(
            id = "CODEX",
            title = "Codex",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "codex_menu",
                    title = "Codex",
                    agent = "CODEX",
                    items = listOf(
                        WebSyncPageSchema.pageItem("CODEX_PAGE:ACCOUNT", "Account & CLI", "ChatGPT login, Codex CLI & restart", icon = "account", badge = ov.accountSummary ?: ov.stateLabel),
                        WebSyncPageSchema.pageItem("CODEX_PAGE:USAGE", "Usage Limits", "Plan rate limits and reset timers", icon = "speed", badge = ov.usagePercent?.let { "$it% used" }),
                        WebSyncPageSchema.pageItem("CODEX_PAGE:PROVIDERS", "Custom Providers", "OpenAI Responses-compatible endpoints", icon = "cloud", badge = ov.providersCount.takeIf { it > 0 }?.let { "$it providers" }),
                        WebSyncPageSchema.pageItem("CODEX_PAGE:PERMISSIONS", "Permissions", "Approval policy and sandbox", icon = "tune", badge = modeLabel),
                        WebSyncPageSchema.pageItem("CODEX_PAGE:MCP", "MCP Servers", "Tools Codex can call", icon = "hub", badge = "${ov.mcpCount} servers"),
                        WebSyncPageSchema.pageItem("CODEX_PAGE:PLUGINS", "Plugins", "Install and toggle Codex plugins", icon = "extension"),
                        WebSyncPageSchema.pageItem("CODEX_PAGE:SKILLS", "Skills", "Manage Codex skills", icon = "psychology")
                    )
                )
            )
        )
    }

    private suspend fun buildCodexAccountPage(): JsonObject {
        val acc = adapter.getCodexAccountView()
        val running = acc.cli.job?.running == true
        val cliActions = buildList {
            if (acc.cli.state == "missing") {
                add(WebSyncPageSchema.cliAction("codex_install", if (running) "Installing…" else "Install Codex", style = "primary", disabled = running, busy = running))
            } else if (acc.cli.state == "installed") {
                add(WebSyncPageSchema.cliAction("codex_update", if (running && acc.cli.job?.kind == "update") "Checking…" else "Check for updates", disabled = running, busy = running))
                add(WebSyncPageSchema.cliAction("codex_restart", "Restart Codex", confirm = "Restart Codex? Running replies will stop."))
            }
        }
        val accountItems = buildList {
            val statusStr = when {
                acc.email != null -> listOfNotNull(acc.email, acc.plan?.replaceFirstChar { it.uppercase() }?.let { "$it plan" }).joinToString(" · ")
                else -> acc.stateLabel
            }
            add(WebSyncPageSchema.infoItem("codex_account_status", "Status", statusStr, tone = if (acc.email != null) "ok" else if (acc.signedOut) "warn" else "muted"))
            if (acc.loginUrl != null) {
                if (acc.loginCode != null) {
                    add(WebSyncPageSchema.infoItem("codex_login_code", "Device Code", acc.loginCode, tone = "ok"))
                }
                add(WebSyncPageSchema.infoItem("codex_login_url", "Sign-in Link", acc.loginUrl))
                add(WebSyncPageSchema.buttonItem("codex_open_login", "Open Sign-in Page", style = "primary"))
                add(WebSyncPageSchema.buttonItem("codex_cancel_login", "Cancel Sign-in"))
            } else if (acc.signedOut) {
                add(WebSyncPageSchema.buttonItem("codex_sign_in", "Sign in with ChatGPT (Device Code)", style = "primary"))
            } else if (acc.email != null) {
                add(WebSyncPageSchema.buttonItem("codex_sign_out", "Sign Out", style = "danger", confirm = "Sign out of Codex?"))
            }
        }
        return WebSyncPageSchema.page(
            id = "CODEX_PAGE:ACCOUNT",
            title = "Account & CLI",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "codex_cli_section",
                    title = "Codex CLI",
                    agent = "CODEX",
                    items = listOf(
                        WebSyncPageSchema.cliItem(
                            id = "codex_cli",
                            label = "Codex CLI",
                            state = acc.cli.state,
                            version = acc.cli.version,
                            path = acc.cli.path,
                            message = acc.cli.message,
                            job = acc.cli.job?.let { WebSyncPageSchema.cliJob(it.kind, it.running, it.exitCode?.let { c -> c == 0 }, it.exitCode, it.log) },
                            actions = cliActions,
                            refreshId = "codex_refresh"
                        )
                    )
                ),
                WebSyncPageSchema.section(
                    id = "codex_account",
                    title = "ChatGPT Account",
                    agent = "CODEX",
                    items = accountItems
                )
            )
        )
    }

    private suspend fun buildCodexUsagePage(): JsonObject {
        val usage = adapter.getCodexUsage()
        fun windowLabel(minutes: Long?): String = when {
            minutes == null -> "Limit"
            minutes >= 60 * 24 -> "${minutes / (60 * 24)}-day limit"
            minutes >= 60 -> "${minutes / 60}-hour limit"
            else -> "$minutes-minute limit"
        }
        fun resetText(resetsAt: Long?): String? {
            resetsAt ?: return null
            val leftMs = resetsAt * 1000L - System.currentTimeMillis()
            if (leftMs <= 0) return "now"
            val hours = leftMs / 3_600_000L
            return when {
                hours >= 48 -> "in ${hours / 24}d"
                hours >= 1 -> "in ${hours}h"
                else -> "in ${leftMs / 60_000L}m"
            }
        }
        fun toQuotaWindow(w: CodexUsageWindowView): JsonObject {
            val remaining = (1.0 - w.usedPercent / 100.0).coerceIn(0.0, 1.0)
            val pctLeft = (remaining * 100).toInt()
            return WebSyncPageSchema.quotaWindow(
                label = windowLabel(w.windowMinutes),
                remaining = remaining,
                resetText = resetText(w.resetsAtEpochSec),
                text = "$pctLeft%"
            )
        }
        val windows = listOfNotNull(usage.primary?.let(::toQuotaWindow), usage.secondary?.let(::toQuotaWindow))
        val items = buildList {
            usage.plan?.let { add(WebSyncPageSchema.infoItem("codex_usage_plan", "Plan", it.replaceFirstChar { c -> c.uppercase() })) }
            if (windows.isEmpty()) {
                add(
                    WebSyncPageSchema.infoItem(
                        id = "codex_usage_empty",
                        label = "Usage Limits",
                        value = if (usage.ready) "No limits reported yet" else "Sign in to Codex to view usage",
                        tone = "muted"
                    )
                )
            } else {
                add(
                    WebSyncPageSchema.quotaItem(
                        id = "codex_quota",
                        label = "Plan Usage",
                        groups = listOf(WebSyncPageSchema.quotaGroup("ChatGPT Limits", windows))
                    )
                )
            }
            add(WebSyncPageSchema.buttonItem("codex_refresh_usage", "Refresh Usage"))
        }
        return WebSyncPageSchema.page(
            id = "CODEX_PAGE:USAGE",
            title = "Usage Limits",
            sections = listOf(WebSyncPageSchema.section("codex_usage", "Usage Limits", items, agent = "CODEX"))
        )
    }

    private suspend fun buildCodexProvidersPage(): JsonObject {
        val providers = adapter.getCodexProviders()
        val rows = providers.map { p ->
            val keyDesc = p.apiKeyHint?.let { "Key ($it)" } ?: if (p.hasApiKey) "Key set" else if (p.envKey.isNotBlank()) "Env: ${p.envKey}" else "No key"
            val editForm = listOf(
                WebSyncPageSchema.formField("name", "Name", "text", value = p.name, required = true),
                WebSyncPageSchema.formField("base_url", "Base URL", "text", value = p.baseUrl, required = true),
                WebSyncPageSchema.formField("api_key", "API Key (leave blank to keep)", "password", value = ""),
                WebSyncPageSchema.formField("env_key", "Env Variable (optional)", "text", value = p.envKey),
                WebSyncPageSchema.formField("models", "Models (comma-separated)", "text", value = p.modelsCsv, required = true)
            )
            WebSyncPageSchema.listRow(
                id = p.id,
                title = p.name,
                subtitle = "${p.baseUrl} · ${p.modelCount} models · $keyDesc",
                actions = listOf(
                    WebSyncPageSchema.rowAction("edit", "Edit", form = editForm),
                    WebSyncPageSchema.rowAction("test", "Test"),
                    WebSyncPageSchema.rowAction("delete", "Delete", danger = true, confirm = "Delete provider '${p.name}'?")
                )
            )
        }
        val addForm = listOf(
            WebSyncPageSchema.formField("name", "Name", "text", required = true, placeholder = "OpenRouter"),
            WebSyncPageSchema.formField("base_url", "Base URL", "text", required = true, placeholder = "https://openrouter.ai/api/v1"),
            WebSyncPageSchema.formField("api_key", "API Key", "password"),
            WebSyncPageSchema.formField("env_key", "Env Variable (optional)", "text", placeholder = "OPENROUTER_API_KEY"),
            WebSyncPageSchema.formField("models", "Models (comma-separated)", "text", required = true, placeholder = "openai/gpt-5, anthropic/claude-sonnet-4")
        )
        return WebSyncPageSchema.page(
            id = "CODEX_PAGE:PROVIDERS",
            title = "Custom Providers",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "codex_providers_sec",
                    title = "OpenAI Responses Endpoints",
                    agent = "CODEX",
                    items = listOf(
                        WebSyncPageSchema.listItem(
                            id = "codex_custom_providers",
                            label = "Custom Providers",
                            rows = rows,
                            emptyText = "No custom providers yet",
                            addLabel = "Add Provider",
                            addForm = addForm
                        )
                    )
                )
            )
        )
    }

    private suspend fun buildCodexPermissionsPage(): JsonObject {
        val mode = adapter.getCodexPermissionMode()
        return WebSyncPageSchema.page(
            id = "CODEX_PAGE:PERMISSIONS",
            title = "Permissions",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "codex_perms_sec",
                    title = "Approvals for New Chats",
                    agent = "CODEX",
                    items = listOf(
                        WebSyncPageSchema.selectItem(
                            id = "codex_permission_mode",
                            label = "Approval Mode",
                            value = mode,
                            options = listOf(
                                SettingOptionData(CodexPreferences.MODE_READ_ONLY, "Read-only", "Reads project; asks before any change"),
                                SettingOptionData(CodexPreferences.MODE_ASK, "Ask", "Edits project; asks before commands"),
                                SettingOptionData(CodexPreferences.MODE_AUTO, "Auto", "Edits and runs commands inside the project"),
                                SettingOptionData(CodexPreferences.MODE_FULL, "Full access", "No sandbox and no approval prompts")
                            )
                        )
                    )
                )
            )
        )
    }

    private suspend fun buildCodexMcpPage(): JsonObject {
        val serversRes = adapter.getCodexMcpServers()
        val presetCtx = adapter.getMcpPresetContext()
        val servers = serversRes.getOrNull().orEmpty()
        return buildMcpPage(
            pageId = "CODEX_PAGE:MCP",
            title = "Codex MCP Servers",
            agent = "CODEX",
            presetsItemId = "codex_mcp_presets",
            serversItemId = "codex_mcp_servers",
            refreshButtonId = "codex_mcp_refresh",
            servers = servers,
            error = serversRes.exceptionOrNull()?.message,
            presetCtx = presetCtx,
            includeOnlySavedEditDelete = false
        )
    }

    private suspend fun buildCodexPluginsPage(): JsonObject {
        val list = adapter.listCodexPlugins()
        val rows = list.plugins.map { p ->
            val actions = if (p.installed) {
                listOf(
                    WebSyncPageSchema.rowAction(
                        id = "uninstall",
                        label = "Uninstall",
                        danger = true,
                        confirm = "Uninstall plugin '${p.title}'?"
                    )
                )
            } else {
                listOf(WebSyncPageSchema.rowAction("install", "Install"))
            }
            val sub = listOfNotNull(
                p.marketplace,
                p.version?.takeIf { it.isNotBlank() },
                p.description.takeIf { it.isNotBlank() }?.take(80)
            ).joinToString(" · ")
            WebSyncPageSchema.listRow(
                id = p.id,
                title = p.title,
                subtitle = sub,
                status = when {
                    p.installed && p.enabled -> "Installed"
                    p.installed -> "Disabled"
                    else -> "Available"
                },
                statusTone = when {
                    p.installed && p.enabled -> "ok"
                    p.installed -> "muted"
                    else -> null
                },
                toggle = if (p.installed) p.enabled else null,
                actions = actions
            )
        }
        val items = buildList {
            if (list.loadError != null) {
                add(WebSyncPageSchema.infoItem("codex_plugins_error", "Plugins", list.loadError, tone = "error"))
            }
            list.errors.forEachIndexed { idx, err ->
                add(WebSyncPageSchema.infoItem("codex_plugins_load_err_$idx", "Marketplace Warning", err, tone = "warn"))
            }
            add(
                WebSyncPageSchema.listItem(
                    id = "codex_plugins",
                    label = "Plugins",
                    rows = rows,
                    emptyText = "No plugins found. Add a marketplace below."
                )
            )
            add(
                WebSyncPageSchema.buttonItem(
                    id = "codex_add_marketplace",
                    label = "Add Marketplace",
                    description = "Add a GitHub owner/repo marketplace catalog",
                    form = listOf(WebSyncPageSchema.formField("source", "GitHub Repo (owner/repo)", "text", required = true, placeholder = "owner/repo"))
                )
            )
            add(WebSyncPageSchema.buttonItem("codex_refresh_plugins", "Refresh Plugins"))
        }
        return WebSyncPageSchema.page(
            id = "CODEX_PAGE:PLUGINS",
            title = "Codex Plugins",
            sections = listOf(WebSyncPageSchema.section("codex_plugins_sec", "Codex Plugins", items, agent = "CODEX"))
        )
    }

    // ------------------------------------------------------------------ Shared MCP & Skills

    private fun buildMcpPage(
        pageId: String,
        title: String,
        agent: String,
        presetsItemId: String,
        serversItemId: String,
        refreshButtonId: String,
        servers: List<McpServerView>,
        error: String?,
        presetCtx: McpPresetContext,
        includeOnlySavedEditDelete: Boolean
    ): JsonObject {
        val bridge = AndroidLocalBridgeServer
        val existingNames = servers.map { it.name }.toSet()
        fun isAdded(name: String): Boolean =
            name in existingNames || (bridge.isDeveloperMcpName(name) && existingNames.any { bridge.isDeveloperMcpName(it) })

        val tiles = buildList {
            if (presetCtx.netcapOn) {
                add(WebSyncPageSchema.presetTile(bridge.NETWORK_MCP_NAME, "Network Interceptor", "Inspect captured traffic", "public", "primary", added = isAdded(bridge.NETWORK_MCP_NAME)))
            }
            if (presetCtx.plugins.isNotEmpty()) {
                add(
                    WebSyncPageSchema.presetTile(
                        id = "custom_plugin",
                        name = "Custom Plugin MCP",
                        subtitle = "Pick an installed plugin",
                        icon = "extension",
                        accent = "warning",
                        form = listOf(
                            WebSyncPageSchema.formField(
                                "plugin_id",
                                "Plugin",
                                "select",
                                options = presetCtx.plugins.map { (id, name) -> SettingOptionData(id, name) },
                                required = true
                            )
                        )
                    )
                )
            }
            add(WebSyncPageSchema.presetTile("browser_mcp", "Browser", "Control the in-app browser", "language", "info", added = isAdded("browser_mcp")))
            add(WebSyncPageSchema.presetTile("terminal_mcp", "Terminal", "Run commands in the terminal", "terminal", "primary", added = isAdded("terminal_mcp")))
            add(WebSyncPageSchema.presetTile(bridge.ANDROID_AUTOMATION_MCP_NAME, "Android Automation", "Tap, type, read this phone", "phone_android", "info", added = isAdded(bridge.ANDROID_AUTOMATION_MCP_NAME)))
            add(WebSyncPageSchema.presetTile(bridge.NOTES_MCP_NAME, "Notes & To-dos", "Read & edit your notes", "edit_note", "warning", added = isAdded(bridge.NOTES_MCP_NAME)))
            add(WebSyncPageSchema.presetTile(bridge.JARVIS_MCP_NAME, "Jarvis", "Voice control of AntiGem", "record_voice_over", "info", added = isAdded(bridge.JARVIS_MCP_NAME)))
            add(WebSyncPageSchema.presetTile(bridge.THEME_MCP_NAME, "Theme", "Create & switch app themes", "palette", "primary", added = isAdded(bridge.THEME_MCP_NAME)))
            add(
                WebSyncPageSchema.presetTile(
                    id = "stitch",
                    name = "Stitch",
                    subtitle = "Google Stitch UI design",
                    icon = "palette",
                    accent = "primary",
                    added = isAdded("stitch"),
                    form = listOf(WebSyncPageSchema.formField("api_key", "Google Stitch API Key", "password", required = true))
                )
            )
            add(WebSyncPageSchema.presetTile("rea", "REA", "Reverse engineering APK/native", "build", "warning", added = servers.any { ReaManager.isReaCommand(it.commandText.split(' ').firstOrNull()) }))
            add(
                WebSyncPageSchema.presetTile(
                    id = "custom_server",
                    name = "Custom server",
                    subtitle = "Any remote HTTP or local command",
                    icon = "add",
                    accent = "primary",
                    form = mcpFormFields(isNew = true)
                )
            )
        }

        val rows = servers.map { srv ->
            val statusLabel = when (srv.status) {
                "connected" -> if (srv.toolCount > 0) "Connected (${srv.toolCount} tools)" else "Connected"
                "failed" -> "Failed"
                "disabled" -> "Disabled"
                "needs_auth", "needs_client_registration", "authenticationRequired" -> "Needs Sign-in"
                "pending", "starting", "notStarted" -> "Connecting"
                null -> "Ready for next chat"
                else -> srv.status
            }
            val statusTone = when (srv.status) {
                "connected" -> "ok"
                "failed" -> "error"
                "disabled" -> "muted"
                "needs_auth", "needs_client_registration", "authenticationRequired", "pending", "starting", "notStarted" -> "warn"
                else -> "muted"
            }
            val canModify = !includeOnlySavedEditDelete || srv.saved
            val actions = if (canModify) {
                listOf(
                    WebSyncPageSchema.rowAction(
                        id = "edit",
                        label = "Edit",
                        form = mcpFormFields(
                            isNew = false,
                            name = srv.name,
                            remote = srv.remote,
                            url = srv.url,
                            headers = srv.headersText,
                            command = srv.commandText,
                            env = srv.envText
                        )
                    ),
                    WebSyncPageSchema.rowAction("delete", "Remove", danger = true, confirm = "Remove MCP server '${srv.name}'?")
                )
            } else {
                emptyList()
            }
            val sub = listOfNotNull(
                if (srv.remote) srv.url.takeIf { it.isNotBlank() } else srv.commandText.takeIf { it.isNotBlank() },
                srv.error?.takeIf { it.isNotBlank() }
            ).joinToString(" · ").takeIf { it.isNotBlank() }
            WebSyncPageSchema.listRow(
                id = srv.name,
                title = srv.name,
                subtitle = sub,
                status = statusLabel,
                statusTone = statusTone,
                toggle = srv.enabled,
                actions = actions.takeIf { it.isNotEmpty() }
            )
        }

        val serverItems = buildList {
            if (error != null) add(WebSyncPageSchema.infoItem("${serversItemId}_err", "Bridge", error, tone = "error"))
            add(
                WebSyncPageSchema.listItem(
                    id = serversItemId,
                    label = "Configured Servers",
                    rows = rows,
                    emptyText = "No MCP servers configured yet",
                    addLabel = "Add MCP Server",
                    addForm = mcpFormFields(isNew = true)
                )
            )
            add(WebSyncPageSchema.buttonItem(refreshButtonId, "Refresh MCP Servers"))
        }

        return WebSyncPageSchema.page(
            id = pageId,
            title = title,
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "${serversItemId}_presets_sec",
                    title = "Quick Presets",
                    agent = agent,
                    items = listOf(WebSyncPageSchema.presetsItem(presetsItemId, "Quick Presets", tiles))
                ),
                WebSyncPageSchema.section(
                    id = "${serversItemId}_sec",
                    title = "Servers",
                    agent = agent,
                    items = serverItems
                )
            )
        )
    }

    private fun mcpFormFields(
        isNew: Boolean,
        name: String = "",
        remote: Boolean = true,
        url: String = "",
        headers: String = "",
        command: String = "",
        env: String = ""
    ): List<JsonObject> = listOfNotNull(
        if (isNew) WebSyncPageSchema.formField("name", "Name", "text", value = name, required = true, placeholder = "my_mcp") else null,
        WebSyncPageSchema.formField(
            id = "transport",
            label = "Transport",
            kind = "select",
            value = if (remote) "remote" else "local",
            options = listOf(SettingOptionData("remote", "Remote HTTP"), SettingOptionData("local", "Local Command"))
        ),
        WebSyncPageSchema.formField("url", "URL", "text", value = url, placeholder = "https://example.com/mcp", showWhenField = "transport", showWhenValues = listOf("remote")),
        WebSyncPageSchema.formField("headers", "Headers (Name: value per line)", "multiline", value = headers, showWhenField = "transport", showWhenValues = listOf("remote")),
        WebSyncPageSchema.formField("command", "Command", "text", value = command, placeholder = "npx -y @modelcontextprotocol/server-filesystem ~", showWhenField = "transport", showWhenValues = listOf("local")),
        WebSyncPageSchema.formField("env", "Environment (KEY=value per line)", "multiline", value = env, showWhenField = "transport", showWhenValues = listOf("local"))
    )

    private suspend fun buildSkillsPage(
        pageId: String,
        title: String,
        agentLabel: String,
        itemId: String,
        kind: AgentKind
    ): JsonObject {
        val res = adapter.listSkills(kind)
        val rows = res.getOrNull().orEmpty().map { sk ->
            val actions = buildList {
                if (sk.hasSource) add(WebSyncPageSchema.rowAction("update", "Update"))
                add(WebSyncPageSchema.rowAction("delete", "Delete", danger = true, confirm = "Delete skill '${sk.name.ifBlank { sk.id }}' ?"))
            }
            WebSyncPageSchema.listRow(
                id = sk.id,
                title = sk.name.ifBlank { sk.id },
                subtitle = sk.description.takeIf { it.isNotBlank() }?.take(100),
                status = if (sk.enabled) "On" else "Off",
                statusTone = if (sk.enabled) "ok" else "muted",
                toggle = sk.enabled,
                actions = actions
            )
        }
        val items = buildList {
            res.exceptionOrNull()?.let { err ->
                add(WebSyncPageSchema.infoItem("${itemId}_err", "Skills", err.message ?: "Could not load skills", tone = "error"))
            }
            add(
                WebSyncPageSchema.listItem(
                    id = itemId,
                    label = "Installed Skills",
                    rows = rows,
                    emptyText = "No skills installed",
                    addLabel = "Install from GitHub",
                    addForm = listOf(
                        WebSyncPageSchema.formField("repo", "GitHub Repository (owner/repo or URL)", "text", required = true, placeholder = "owner/repo")
                    )
                )
            )
        }
        return WebSyncPageSchema.page(
            id = pageId,
            title = title,
            sections = listOf(WebSyncPageSchema.section("${itemId}_sec", title, items, agent = agentLabel))
        )
    }

    // ------------------------------------------------------------------ JARVIS

    private suspend fun buildJarvisMainPage(): JsonObject {
        val st = adapter.getJarvisState()
        val mainItems = buildList {
            add(WebSyncPageSchema.toggleItem("jarvis_enabled", "Turn on Jarvis", st.enabled, "A hands-free assistant for the AntiGem app"))
            if (st.enabled) {
                add(WebSyncPageSchema.toggleItem("jarvis_voice_assistant", "Floating Button & Voice", st.voiceAssistant, "Off = chat-only (no floating orb or voice)"))
            }
            if (st.enabled && st.attached) {
                add(
                    WebSyncPageSchema.selectItem(
                        id = "jarvis_in_all",
                        label = "Jarvis Chats in the Chat List",
                        value = st.jarvisInAll,
                        options = listOf(
                            SettingOptionData("none", "Only under Jarvis"),
                            SettingOptionData("text", "My Jarvis chats in All too"),
                            SettingOptionData("all", "All Jarvis chats in All too")
                        )
                    )
                )
            }
        }
        val agentBadge = when (st.agent) {
            AgentKind.AGY.name -> "Antigravity"
            AgentKind.CLAUDE.name -> "Claude Code"
            AgentKind.OPENCODE.name -> "OpenCode"
            AgentKind.CODEX.name -> "Codex"
            AgentKind.DSH.name -> "DeepSeek Harness"
            else -> "Not set"
        }
        val policyBadge = when (st.permissionPolicy) {
            "auto_readonly" -> "Auto read-only"
            "auto_except_risky" -> "Auto except risky"
            "auto_all" -> "Auto all"
            else -> "Ask each time"
        }
        val voiceBadge = when {
            st.quietMode -> "Quiet"
            st.ttsEngine == "google_cloud" -> "Google Cloud"
            st.ttsEngine == "openai" -> "OpenAI"
            else -> "This device"
        }
        val pageItems = buildList {
            add(WebSyncPageSchema.pageItem("JARVIS_AGENT", "Jarvis Agent & Model", "Which agent and model Jarvis talks to", icon = "smart_toy", badge = agentBadge))
            add(WebSyncPageSchema.pageItem("JARVIS_PERSONALITY", "Personality & You", "How Jarvis speaks and what it knows", icon = "person"))
            if (st.enabled) {
                add(WebSyncPageSchema.pageItem("JARVIS_SETUP", "Setup & Permissions", "The Jarvis MCP server and permissions", icon = "build"))
            }
            if (st.voiceAssistant) {
                add(WebSyncPageSchema.pageItem("JARVIS_WAKE", "Waking Jarvis", "Button, wake phrase & hands-free mode", icon = "bolt", badge = if (st.hotword == "phrase") "Wake phrase" else "Button"))
                add(WebSyncPageSchema.pageItem("JARVIS_LISTEN", "Listening & Sending", "When your words are sent", icon = "tune", badge = if (st.autoSend) "Auto send" else "Manual send"))
                add(WebSyncPageSchema.pageItem("JARVIS_VOICE", "Voice Output", "Jarvis voice, speed, pitch & quiet mode", icon = "voice", badge = voiceBadge))
            }
            add(WebSyncPageSchema.pageItem("JARVIS_TASKS", "Manager Tasks", "What Jarvis tells you about tasks", icon = "workspaces"))
            add(WebSyncPageSchema.pageItem("JARVIS_APPROVALS", "Approvals", "Approvals by voice and app setting", icon = "security", badge = policyBadge))
            add(WebSyncPageSchema.pageItem("JARVIS_SCREEN", "Screen & Look", "Screen on, orb size & custom avatar", icon = "palette"))
            add(WebSyncPageSchema.pageItem("JARVIS_CHAT", "Jarvis Chat", "Live context, rotation & memory", icon = "chat"))
            add(
                WebSyncPageSchema.pageItem(
                    "JARVIS_IN_CHAT",
                    "In-Chat",
                    "Call Jarvis from any chat by typing the trigger",
                    icon = "forum",
                    badge = if (st.inChatEnabled) "On" else "Off"
                )
            )
        }
        return WebSyncPageSchema.page(
            id = "JARVIS",
            title = "Jarvis",
            sections = listOf(
                WebSyncPageSchema.section("jarvis_main", "Jarvis", mainItems),
                WebSyncPageSchema.section("jarvis_pages", "Sections", pageItems)
            )
        )
    }

    private suspend fun buildJarvisAgentPage(): JsonObject {
        val st = adapter.getJarvisState()
        val agentOpts = listOf(
            SettingOptionData(AgentKind.CLAUDE.name, "Claude Code"),
            SettingOptionData(AgentKind.AGY.name, "Antigravity"),
            SettingOptionData(AgentKind.OPENCODE.name, "OpenCode"),
            SettingOptionData(AgentKind.CODEX.name, "Codex"),
            SettingOptionData(AgentKind.DSH.name, "DeepSeek Harness")
        )
        val modelOpts = listOf(SettingOptionData("", "Default model")) +
            st.availableModels.map { (id, label) -> SettingOptionData(id, label) }
        val items = buildList {
            add(WebSyncPageSchema.selectItem("jarvis_agent", "Jarvis Agent", st.agent, agentOpts))
            val pickedKind = st.agent.takeIf { it.isNotBlank() }?.let { runCatching { AgentKind.valueOf(it) }.getOrNull() }
            if (pickedKind == null) {
                add(WebSyncPageSchema.infoItem("jarvis_agent_hint", "Agent Status", "Pick the agent Jarvis talks to.", tone = "warn"))
            } else if (pickedKind !in st.enabledAgents) {
                add(WebSyncPageSchema.infoItem("jarvis_agent_disabled", "Agent Status", "${pickedKind.name} is currently turned off in Settings -> Agents.", tone = "warn"))
            }
            add(WebSyncPageSchema.selectItem("jarvis_model", "Model", st.modelId, modelOpts))
        }
        return WebSyncPageSchema.page(
            id = "JARVIS_AGENT",
            title = "Jarvis — Agent & Model",
            sections = listOf(WebSyncPageSchema.section("jarvis_agent_sec", "Agent & Model", items))
        )
    }

    private suspend fun buildJarvisPersonalityPage(): JsonObject {
        val st = adapter.getJarvisState()
        return WebSyncPageSchema.page(
            id = "JARVIS_PERSONALITY",
            title = "Jarvis — Personality & You",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "jarvis_personality_sec",
                    title = "Personality & You",
                    items = listOf(
                        WebSyncPageSchema.selectItem(
                            id = "jarvis_persona",
                            label = "Jarvis speaks as",
                            value = st.persona,
                            options = listOf(
                                SettingOptionData("", "Not set"),
                                SettingOptionData("female", "Female"),
                                SettingOptionData("male", "Male"),
                                SettingOptionData("neutral", "Neutral")
                            ),
                            description = "Sets grammatical gender in languages like Hindi, Spanish, and French."
                        ),
                        WebSyncPageSchema.textItem(
                            id = "jarvis_about_user",
                            label = "About you and extra instructions",
                            value = st.aboutUser,
                            placeholder = "e.g. Call me Pranay, reply concisely",
                            description = "Sent with the first message of every Jarvis chat (max 2000 characters).",
                            multiline = true,
                            rows = 4
                        )
                    )
                )
            )
        )
    }

    private suspend fun buildJarvisSetupPage(): JsonObject {
        val st = adapter.getJarvisState()
        val pickedKind = st.agent.takeIf { it.isNotBlank() }?.let { runCatching { AgentKind.valueOf(it) }.getOrNull() }
        val items = when {
            !st.enabled -> listOf(WebSyncPageSchema.infoItem("jarvis_setup_off", "Setup", "Turn on Jarvis first in Settings -> Jarvis.", tone = "warn"))
            pickedKind == null -> listOf(WebSyncPageSchema.infoItem("jarvis_setup_no_agent", "Setup", "Pick the agent Jarvis talks to in Jarvis Agent & Model.", tone = "warn"))
            else -> buildList {
                add(
                    WebSyncPageSchema.infoItem(
                        id = "jarvis_mcp_status",
                        label = "1. Jarvis MCP Server",
                        value = if (st.mcpAdded) listOfNotNull("Added", st.mcpStatus).joinToString(" · ") else "Missing",
                        tone = if (st.mcpAdded) "ok" else "warn"
                    )
                )
                add(
                    WebSyncPageSchema.buttonItem(
                        id = "jarvis_add_mcp",
                        label = if (st.mcpAdded) "Refresh MCP Status" else "Add Jarvis MCP Server",
                        style = if (st.mcpAdded) "default" else "primary"
                    )
                )
                if (pickedKind == AgentKind.CLAUDE) {
                    add(
                        WebSyncPageSchema.infoItem(
                            id = "jarvis_claude_rule",
                            label = "2. Allow Jarvis Tools Automatically",
                            value = if (st.claudeRuleAllowed) "Allowed" else "Needs approval",
                            tone = if (st.claudeRuleAllowed) "ok" else "warn"
                        )
                    )
                    if (!st.claudeRuleAllowed) {
                        add(WebSyncPageSchema.buttonItem("jarvis_allow_claude_tools", "Allow mcp__jarvis_mcp"))
                    }
                }
                val micStep = if (pickedKind == AgentKind.CLAUDE) "3" else "2"
                add(
                    WebSyncPageSchema.infoItem(
                        id = "jarvis_mic_status",
                        label = "$micStep. Microphone Permission",
                        value = if (st.hasMic) "Allowed" else "Missing",
                        tone = if (st.hasMic) "ok" else "warn"
                    )
                )
                if (!st.hasMic) {
                    add(WebSyncPageSchema.buttonItem("jarvis_request_mic", "Allow Microphone"))
                }
                add(
                    WebSyncPageSchema.infoItem(
                        id = "jarvis_skill_status",
                        label = "Optional: Jarvis Skill",
                        value = when (st.skillInstalled) {
                            true -> "Installed"
                            false -> "Not installed"
                            null -> "Unknown"
                        },
                        tone = if (st.skillInstalled == true) "ok" else "muted"
                    )
                )
                add(
                    WebSyncPageSchema.buttonItem(
                        id = "jarvis_install_skill",
                        label = if (st.skillInstalled == true) "Reinstall Jarvis Skill" else "Install Jarvis Skill"
                    )
                )
            }
        }
        return WebSyncPageSchema.page(
            id = "JARVIS_SETUP",
            title = "Jarvis — Setup & Permissions",
            sections = listOf(WebSyncPageSchema.section("jarvis_setup_sec", "Setup Checklist", items))
        )
    }

    private suspend fun buildJarvisWakePage(): JsonObject {
        val st = adapter.getJarvisState()
        val items = buildList {
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_hotword",
                    label = "Trigger",
                    value = st.hotword,
                    options = listOf(
                        SettingOptionData("push", "Button, tile & headset"),
                        SettingOptionData("phrase", "Wake phrase too")
                    )
                )
            )
            if (st.hotword == "phrase") {
                add(WebSyncPageSchema.textItem("jarvis_wake_phrase", "Wake phrase(s), comma separated", st.wakePhrase, placeholder = "hey jarvis, ok jarvis"))
                add(
                    WebSyncPageSchema.selectItem(
                        id = "jarvis_wake_match",
                        label = "Wake match",
                        value = st.wakeMatch,
                        options = listOf(
                            SettingOptionData("phrase", "Whole phrase"),
                            SettingOptionData("name", "The name alone (Jarvis)")
                        )
                    )
                )
            }
            add(
                WebSyncPageSchema.toggleItem(
                    id = "jarvis_hands_free",
                    label = "Hands-free mode",
                    value = st.handsFree,
                    description = "Keeps the microphone service running so wake phrase and headset button work with the screen off.",
                    disabled = !st.enabled
                )
            )
            add(
                WebSyncPageSchema.toggleItem(
                    id = "jarvis_headset_button",
                    label = "Headset button",
                    value = st.headsetButton,
                    description = "One press talks and two presses stop while hands-free is on."
                )
            )
            add(WebSyncPageSchema.buttonItem("jarvis_pin_shortcut", "Add to Home Screen", "Pin a Jarvis shortcut to your Android launcher"))
        }
        return WebSyncPageSchema.page(
            id = "JARVIS_WAKE",
            title = "Jarvis — Waking Jarvis",
            sections = listOf(WebSyncPageSchema.section("jarvis_wake_sec", "Waking Jarvis", items))
        )
    }

    private suspend fun buildJarvisListenPage(): JsonObject {
        val st = adapter.getJarvisState()
        val mainItems = buildList {
            add(WebSyncPageSchema.toggleItem("jarvis_auto_send", "Send automatically when I pause", st.autoSend, "Off = send manually or with a send phrase"))
            if (st.autoSend) {
                add(
                    WebSyncPageSchema.selectItem(
                        id = "jarvis_send_mode",
                        label = "Auto-send mode",
                        value = if (st.sendMode == "pause") "pause" else "smart",
                        options = listOf(
                            SettingOptionData("smart", "Smart pause"),
                            SettingOptionData("pause", "Fixed pause")
                        )
                    )
                )
            }
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_silence_ms",
                    label = "Pause before sending",
                    value = st.silenceMs.toString(),
                    options = listOf(600, 1000, 1500, 2000, 2500, 3000, 4000).map { ms ->
                        SettingOptionData(ms.toString(), String.format(java.util.Locale.US, "%.1f s", ms / 1000.0))
                    }
                )
            )
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_answer_send",
                    label = "Answers to Jarvis' questions",
                    value = st.answerSend,
                    options = listOf(
                        SettingOptionData("same", "Like everything else"),
                        SettingOptionData("auto", "Send on pause")
                    )
                )
            )
            add(WebSyncPageSchema.toggleItem("jarvis_send_phrases_on", "Send with a phrase", st.sendPhrasesOn))
            if (st.sendPhrasesOn) {
                add(WebSyncPageSchema.textItem("jarvis_send_phrases", "Send phrases (one per line)", st.sendPhrases, multiline = true, rows = 3))
            }
            add(WebSyncPageSchema.toggleItem("jarvis_cancel_phrases_on", "Cancel with a phrase", st.cancelPhrasesOn))
            if (st.cancelPhrasesOn) {
                add(WebSyncPageSchema.textItem("jarvis_cancel_phrases", "Cancel phrases (one per line)", st.cancelPhrases, multiline = true, rows = 3))
            }
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_listen_after",
                    label = "After Jarvis speaks, listen for reply",
                    value = st.listenAfter,
                    options = listOf(
                        SettingOptionData("auto", "When it expects an answer"),
                        SettingOptionData("always", "Always"),
                        SettingOptionData("never", "Never")
                    )
                )
            )
            if (st.listenAfter != "never") {
                add(
                    WebSyncPageSchema.selectItem(
                        id = "jarvis_follow_up_seconds",
                        label = "Wait for a reply",
                        value = st.followUpSeconds.toString(),
                        options = listOf(3, 5, 8, 12, 15, 20).map { s -> SettingOptionData(s.toString(), "$s s") }
                    )
                )
            }
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_max_listen_seconds",
                    label = "Longest single capture",
                    value = st.maxListenSeconds.toString(),
                    options = listOf(30, 60, 90, 120, 180, 240).map { s -> SettingOptionData(s.toString(), "$s s") }
                )
            )
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_side_talk",
                    label = "Talking to other people nearby",
                    value = st.sideTalk,
                    options = listOf(
                        SettingOptionData("off", "Off"),
                        SettingOptionData("smart", "Smart"),
                        SettingOptionData("strict", "Strict")
                    )
                )
            )
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_busy_behavior",
                    label = "Speaking while Jarvis is still working",
                    value = st.busyBehavior,
                    options = listOf(
                        SettingOptionData("queue", "Wait for it"),
                        SettingOptionData("interrupt", "Always interrupt"),
                        SettingOptionData("smart", "My interrupt phrases")
                    )
                )
            )
            add(WebSyncPageSchema.toggleItem("jarvis_earcons", "Microphone tones (earcons)", st.earcons))
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_stt_engine",
                    label = "Speech recognition",
                    value = st.sttEngine,
                    options = listOf(
                        SettingOptionData("auto", "Same as agent"),
                        SettingOptionData("claude", "Claude"),
                        SettingOptionData("agy", "Antigravity"),
                        SettingOptionData("android", "This device")
                    )
                )
            )
            add(WebSyncPageSchema.textItem("jarvis_stt_language", "Speech language (e.g. en, hi, es)", st.sttLanguage))
        }

        val shortcutItems = listOf(
            WebSyncPageSchema.textItem("jarvis_cmd_stop", "Stop everything", st.cmdStop, multiline = true, rows = 2),
            WebSyncPageSchema.textItem("jarvis_cmd_bye", "End conversation", st.cmdBye, multiline = true, rows = 2),
            WebSyncPageSchema.textItem("jarvis_cmd_repeat", "Repeat last answer", st.cmdRepeat, multiline = true, rows = 2),
            WebSyncPageSchema.textItem("jarvis_cmd_slower", "Speak slower", st.cmdSlower, multiline = true, rows = 2),
            WebSyncPageSchema.textItem("jarvis_cmd_faster", "Speak faster", st.cmdFaster, multiline = true, rows = 2),
            WebSyncPageSchema.textItem("jarvis_cmd_quiet_on", "Quiet mode on", st.cmdQuietOn, multiline = true, rows = 2),
            WebSyncPageSchema.textItem("jarvis_cmd_quiet_off", "Quiet mode off", st.cmdQuietOff, multiline = true, rows = 2),
            WebSyncPageSchema.textItem("jarvis_cmd_new_session", "Start a new session", st.cmdNewSession, multiline = true, rows = 2),
            WebSyncPageSchema.textItem("jarvis_interrupt_phrases", "Interrupt phrases", st.interruptPhrases, multiline = true, rows = 2)
        )

        return WebSyncPageSchema.page(
            id = "JARVIS_LISTEN",
            title = "Jarvis — Listening & Sending",
            sections = listOf(
                WebSyncPageSchema.section("jarvis_listen_sec", "Listening & Sending", mainItems),
                WebSyncPageSchema.section("jarvis_shortcuts_sec", "Voice Shortcuts (one phrase per line)", shortcutItems)
            )
        )
    }

    private suspend fun buildJarvisVoicePage(): JsonObject {
        val st = adapter.getJarvisState()
        val items = buildList {
            add(WebSyncPageSchema.toggleItem("jarvis_quiet_mode", "Quiet mode", st.quietMode, "Show replies on screen instead of speaking them"))
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_tts_engine",
                    label = "Voice Engine",
                    value = st.ttsEngine,
                    options = listOf(
                        SettingOptionData("android", "This device"),
                        SettingOptionData("google_cloud", "Google Cloud"),
                        SettingOptionData("openai", "OpenAI-compatible")
                    )
                )
            )
            if (st.ttsEngine == "android") {
                val langGroups = st.deviceVoices.groupBy { it.localeDisplayName }
                val langOpts = listOf(SettingOptionData("", "System default")) +
                    langGroups.entries.sortedBy { it.key }.mapNotNull { (disp, list) ->
                        list.firstOrNull()?.let { SettingOptionData(it.localeTag, disp) }
                    }
                val selectedLangTag = st.deviceVoices.firstOrNull { it.name == st.ttsVoice }?.localeTag
                    ?: st.ttsLanguage
                add(WebSyncPageSchema.selectItem("jarvis_tts_language", "Device Voice Language", selectedLangTag, langOpts))

                val voicesInLang = if (selectedLangTag.isNotBlank()) {
                    st.deviceVoices.filter { it.localeTag.equals(selectedLangTag, ignoreCase = true) }
                } else emptyList()
                val voiceOpts = listOf(SettingOptionData("", "Default for language")) +
                    voicesInLang.map { v ->
                        val label = if (v.voiceVariant.isNotBlank()) "${v.voiceVariant} · ${v.name}" else v.name
                        SettingOptionData(v.name, label)
                    }
                add(WebSyncPageSchema.selectItem("jarvis_tts_voice", "Device Voice", st.ttsVoice, voiceOpts))
                add(WebSyncPageSchema.textItem("jarvis_tts_language_custom", "Language tag (optional, e.g. en-US)", st.ttsLanguage))
            } else {
                add(
                    WebSyncPageSchema.infoItem(
                        id = "jarvis_tts_api_key_status",
                        label = "TTS API Key",
                        value = if (st.hasTtsApiKey) "Configured" else "Not set",
                        tone = if (st.hasTtsApiKey) "ok" else "warn"
                    )
                )
                add(
                    WebSyncPageSchema.buttonItem(
                        id = "set_tts_api_key",
                        label = if (st.hasTtsApiKey) "Update API Key" else "Set API Key",
                        form = listOf(
                            WebSyncPageSchema.formField(
                                id = "api_key",
                                label = "TTS API Key",
                                kind = "password",
                                placeholder = "Enter API key (leave blank to clear)"
                            )
                        )
                    )
                )
                if (st.ttsEngine == "google_cloud") {
                    add(WebSyncPageSchema.textItem("jarvis_tts_voice", "Voice name (e.g. en-US-Neural2-J)", st.ttsVoice))
                    add(WebSyncPageSchema.textItem("jarvis_tts_language", "Language code (e.g. en-US)", st.ttsLanguage))
                } else {
                    add(WebSyncPageSchema.textItem("jarvis_tts_base_url", "Base URL", st.ttsBaseUrl, placeholder = "https://api.openai.com/v1"))
                    add(WebSyncPageSchema.textItem("jarvis_tts_model", "Model (default tts-1)", st.ttsModel))
                    add(WebSyncPageSchema.textItem("jarvis_tts_voice", "Voice (default alloy)", st.ttsVoice))
                }
            }
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_tts_rate",
                    label = "Speed",
                    value = formatFloatOption(st.ttsRate, listOf(0.5f, 0.8f, 1.0f, 1.2f, 1.5f, 1.8f, 2.0f)),
                    options = listOf("0.5", "0.8", "1.0", "1.2", "1.5", "1.8", "2.0").map { SettingOptionData(it, "${it}x") }
                )
            )
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_tts_pitch",
                    label = "Pitch",
                    value = formatFloatOption(st.ttsPitch, listOf(0.5f, 0.8f, 1.0f, 1.2f, 1.5f, 2.0f)),
                    options = listOf("0.5", "0.8", "1.0", "1.2", "1.5", "2.0").map { SettingOptionData(it, it) }
                )
            )
            add(WebSyncPageSchema.buttonItem("jarvis_test_voice", "Test Voice", "Plays a sample greeting on the phone speaker"))
            add(WebSyncPageSchema.toggleItem("jarvis_speak_progress", "Speak progress updates", st.speakProgress))
        }
        return WebSyncPageSchema.page(
            id = "JARVIS_VOICE",
            title = "Jarvis — Voice Output",
            sections = listOf(WebSyncPageSchema.section("jarvis_voice_sec", "Voice Output", items))
        )
    }

    private suspend fun buildJarvisTasksPage(): JsonObject {
        val st = adapter.getJarvisState()
        val taskItems = buildList {
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_event_routing",
                    label = "When a task finishes, fails, or needs you",
                    value = st.eventRouting,
                    options = listOf(
                        SettingOptionData("model", "Jarvis decides"),
                        SettingOptionData("speak", "Just tell me")
                    )
                )
            )
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_task_approvals",
                    label = "Approvals inside tasks",
                    value = st.taskApprovals,
                    options = listOf(
                        SettingOptionData("policy", "Use my approval rules"),
                        SettingOptionData("jarvis", "Jarvis decides")
                    )
                )
            )
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_stall_minutes",
                    label = "Report a stalled task after",
                    value = st.stallMinutes.toString(),
                    options = listOf(
                        SettingOptionData("0", "Never"),
                        SettingOptionData("5", "5 min"),
                        SettingOptionData("10", "10 min"),
                        SettingOptionData("20", "20 min"),
                        SettingOptionData("45", "45 min")
                    )
                )
            )
            add(WebSyncPageSchema.toggleItem("jarvis_announce_done", "Announce when any chat finishes", st.announceDone))
            if (st.announceDone) {
                add(WebSyncPageSchema.toggleItem("jarvis_announce_offscreen_only", "Skip chat currently on screen", st.announceOffscreenOnly))
            }
            add(WebSyncPageSchema.toggleItem("jarvis_announce_summary", "Read start of last reply", st.announceSummary))
            add(WebSyncPageSchema.toggleItem("jarvis_announce_usage_low", "Warn when 5-hour usage is low", st.announceUsageLow))
        }
        val cmdCenterItems = listOf(
            WebSyncPageSchema.toggleItem("jarvis_manager_speak_default", "Read replies out loud in new Jarvis chats", st.managerSpeakDefault),
            WebSyncPageSchema.selectItem(
                id = "jarvis_wait_guard",
                label = "Wait guard (when Jarvis sleeps/polls)",
                value = st.waitGuard,
                options = listOf(
                    SettingOptionData("interrupt", "Stop turn & hand news"),
                    SettingOptionData("remind", "Only remind"),
                    SettingOptionData("off", "Off")
                )
            ),
            WebSyncPageSchema.selectItem(
                id = "jarvis_event_batch_ms",
                label = "Collect news before sending",
                value = st.eventBatchMs.toString(),
                options = listOf(
                    SettingOptionData("0", "At once"),
                    SettingOptionData("2000", "2 s"),
                    SettingOptionData("5000", "5 s"),
                    SettingOptionData("15000", "15 s")
                )
            ),
            WebSyncPageSchema.selectItem(
                id = "jarvis_autopilot_max_nudges",
                label = "Autopilot gives up after",
                value = st.autopilotMaxNudges.toString(),
                options = listOf(2, 4, 8, 15).map { SettingOptionData(it.toString(), "$it nudges") }
            )
        )
        return WebSyncPageSchema.page(
            id = "JARVIS_TASKS",
            title = "Jarvis — Manager Tasks",
            sections = listOf(
                WebSyncPageSchema.section("jarvis_tasks_sec", "Tasks & Announcements", taskItems),
                WebSyncPageSchema.section("jarvis_cmd_center_sec", "Command Center", cmdCenterItems)
            )
        )
    }

    private suspend fun buildJarvisApprovalsPage(): JsonObject {
        val st = adapter.getJarvisState()
        val items = buildList {
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_permission_policy",
                    label = "Approval Policy",
                    value = st.permissionPolicy,
                    options = listOf(
                        SettingOptionData("ask_each", "Ask each time"),
                        SettingOptionData("auto_readonly", "Auto read-only"),
                        SettingOptionData("auto_except_risky", "Auto except risky"),
                        SettingOptionData("auto_all", "Auto everything")
                    )
                )
            )
            if (st.permissionPolicy == "auto_all") {
                add(
                    WebSyncPageSchema.infoItem(
                        id = "jarvis_auto_all_warning",
                        label = "Warning",
                        value = "Auto everything enabled",
                        tone = "warn",
                        description = "Agents will run commands and edit files without asking for approval."
                    )
                )
            }
            add(
                WebSyncPageSchema.toggleItem(
                    id = "jarvis_allow_setting_changes",
                    label = "Let Jarvis change app settings",
                    value = st.allowSettingChanges,
                    description = "Off keeps jarvis_set_setting read-only."
                )
            )
        }
        return WebSyncPageSchema.page(
            id = "JARVIS_APPROVALS",
            title = "Jarvis — Approvals",
            sections = listOf(WebSyncPageSchema.section("jarvis_approvals_sec", "Approvals", items))
        )
    }

    private suspend fun buildJarvisScreenPage(): JsonObject {
        val st = adapter.getJarvisState()
        val items = buildList {
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_keep_screen_on",
                    label = "Keep the screen on",
                    value = st.keepScreenOn,
                    options = listOf(
                        SettingOptionData("always", "While Jarvis is on"),
                        SettingOptionData("active", "While active"),
                        SettingOptionData("off", "Never")
                    )
                )
            )
            add(WebSyncPageSchema.toggleItem("jarvis_allow_agent_when_locked", "Allow agent when phone is locked", st.allowAgentWhenLocked))
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_orb_size",
                    label = "Orb while idle",
                    value = st.orbSize,
                    options = listOf(
                        SettingOptionData("tiny", "Tiny"),
                        SettingOptionData("small", "Small"),
                        SettingOptionData("normal", "Normal"),
                        SettingOptionData("hidden", "Hidden")
                    )
                )
            )
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_orb_style",
                    label = "Orb style",
                    value = st.orbStyle,
                    options = listOf(
                        SettingOptionData("floating", "Floating card"),
                        SettingOptionData("fullscreen", "Full screen")
                    )
                )
            )
            add(WebSyncPageSchema.toggleItem("jarvis_floating", "Float over other apps", st.floating))
            if (st.floating && !st.canDrawOverlays) {
                add(WebSyncPageSchema.infoItem("jarvis_overlay_warn", "Permission", "Needs 'Display over other apps' permission on phone", tone = "warn"))
            }
            add(WebSyncPageSchema.toggleItem("jarvis_haptics", "Vibrate when listening starts", st.haptics))
            add(WebSyncPageSchema.toggleItem("jarvis_show_activity", "Show what Jarvis is doing", st.showActivity))
            add(WebSyncPageSchema.toggleItem("jarvis_show_transcript", "Show what Jarvis heard and said", st.showTranscript))
            add(WebSyncPageSchema.toggleItem("jarvis_avatar_enabled", "Custom avatar", st.avatarEnabled))
            add(
                WebSyncPageSchema.selectItem(
                    id = "jarvis_avatar_scale",
                    label = "Avatar size in orb",
                    value = formatFloatOption(st.avatarScale, listOf(0.6f, 0.7f, 0.8f, 0.9f, 1.0f)),
                    options = listOf("0.6", "0.7", "0.8", "0.9", "1.0").map { SettingOptionData(it, "${(it.toFloat() * 100).toInt()}%") }
                )
            )
            add(WebSyncPageSchema.buttonItem("jarvis_avatar_pick", "Pick / Import Custom Avatar", "Choose, crop, or import avatar images"))
        }
        return WebSyncPageSchema.page(
            id = "JARVIS_SCREEN",
            title = "Jarvis — Screen & Look",
            sections = listOf(WebSyncPageSchema.section("jarvis_screen_sec", "Screen & Look", items))
        )
    }

    private suspend fun buildJarvisChatPage(): JsonObject {
        val st = adapter.getJarvisState()
        return WebSyncPageSchema.page(
            id = "JARVIS_CHAT",
            title = "Jarvis — Jarvis Chat",
            sections = listOf(
                WebSyncPageSchema.section(
                    id = "jarvis_chat_sec",
                    title = "Jarvis Chat",
                    items = listOf(
                        WebSyncPageSchema.toggleItem("jarvis_context_in_prompt", "Send live context with every message", st.contextInPrompt),
                        WebSyncPageSchema.selectItem(
                            id = "jarvis_rotate_idle_minutes",
                            label = "Start fresh chat after idle",
                            value = st.rotateIdleMinutes.toString(),
                            options = listOf(
                                SettingOptionData("0", "Never"),
                                SettingOptionData("5", "5 min"),
                                SettingOptionData("15", "15 min"),
                                SettingOptionData("30", "30 min"),
                                SettingOptionData("60", "1 h"),
                                SettingOptionData("180", "3 h")
                            )
                        ),
                        WebSyncPageSchema.selectItem(
                            id = "jarvis_rotate_max_messages",
                            label = "Start fresh chat after messages",
                            value = st.rotateMaxMessages.toString(),
                            options = listOf(
                                SettingOptionData("0", "Never"),
                                SettingOptionData("10", "10"),
                                SettingOptionData("20", "20"),
                                SettingOptionData("40", "40"),
                                SettingOptionData("80", "80")
                            )
                        ),
                        WebSyncPageSchema.toggleItem("jarvis_carry_over", "Carry conversation over", st.carryOver),
                        WebSyncPageSchema.infoItem("jarvis_msg_count", "Session", "Current chat messages: ${st.currentChatMessages}"),
                        WebSyncPageSchema.buttonItem("jarvis_new_session", "Start a Fresh Chat Now"),
                        WebSyncPageSchema.textItem(
                            id = "jarvis_memory",
                            label = "Jarvis memory",
                            value = st.memory,
                            description = "Notes Jarvis carries across chats (max 4000 characters).",
                            multiline = true,
                            rows = 5
                        )
                    )
                )
            )
        )
    }

    private suspend fun buildJarvisInChatPage(): JsonObject {
        val st = adapter.getJarvisState()
        val items = listOf(
            WebSyncPageSchema.toggleItem(
                id = "jarvis_in_chat_enabled",
                label = "Call Jarvis into any chat",
                value = st.inChatEnabled,
                description = "Type the trigger at the start of a message to bring Jarvis in, like /jarvis"
            ),
            WebSyncPageSchema.textItem(
                id = "jarvis_in_chat_trigger",
                label = "The word that calls Jarvis",
                value = st.inChatTrigger,
                description = "Works like a slash command. Blank uses ${JarvisGuest.DEFAULT_TRIGGER}.",
                placeholder = JarvisGuest.DEFAULT_TRIGGER
            ),
            WebSyncPageSchema.selectItem(
                id = "jarvis_in_chat_agent",
                label = "Which agent answers",
                value = st.inChatAgent,
                description = "The guest can borrow this chat's agent or use Jarvis' own",
                options = listOf(
                    SettingOptionData("chat", "This chat's own agent"),
                    SettingOptionData("jarvis", "Jarvis' own agent")
                )
            ),
            WebSyncPageSchema.toggleItem(
                id = "jarvis_in_chat_speak",
                label = "Read the answers out loud",
                value = st.inChatSpeak,
                description = "Off = the answer is only shown in the chat"
            ),
            WebSyncPageSchema.selectItem(
                id = "jarvis_in_chat_busy",
                label = "A question typed while Jarvis is answering",
                value = st.inChatBusy,
                options = listOf(
                    SettingOptionData("queue", "Wait and send it next"),
                    SettingOptionData("refuse", "Say it is still working")
                )
            ),
            WebSyncPageSchema.infoItem(
                id = "jarvis_in_chat_note",
                label = "How it behaves",
                value = "The chat stays a normal chat: Jarvis' answer appears in it and the chat's own agent keeps working as before."
            )
        )
        return WebSyncPageSchema.page(
            id = "JARVIS_IN_CHAT",
            title = "Jarvis — In-Chat",
            sections = listOf(WebSyncPageSchema.section("jarvis_in_chat_sec", "In-Chat", items))
        )
    }

    // ------------------------------------------------------------------ Actions

    override suspend fun handleAction(
        pageId: String,
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult {
        return when (pageId) {
            "AGENTS" -> handleAgentsAction(itemId)
            "AGY_CLI" -> handleAgyCliAction(itemId, rowId, actionId)
            "AGY_CLOUD" -> handleAgyCloudAction(itemId, rowId, actionId, values)
            "AGY_VOICE" -> handleAgyVoiceAction(itemId)
            "OPENCODE_PAGE", "OPENCODE_PAGE:SERVER" -> handleOpenCodeServerAction(itemId)
            "OPENCODE_PAGE:PROVIDERS" -> handleOpenCodeProvidersAction(itemId, rowId, actionId, values)
            "OPENCODE_PAGE:MCP" -> handleMcpAction(AgentKind.OPENCODE, itemId, rowId, actionId, values)
            "OPENCODE_PAGE:SKILLS" -> handleSkillsAction(AgentKind.OPENCODE, rowId, actionId, values)
            "CODEX_PAGE", "CODEX_PAGE:ACCOUNT" -> handleCodexAccountAction(itemId)
            "CODEX_PAGE:USAGE" -> handleCodexUsageAction(itemId)
            "CODEX_PAGE:PROVIDERS" -> handleCodexProvidersAction(itemId, rowId, actionId, values)
            "CODEX_PAGE:MCP" -> handleMcpAction(AgentKind.CODEX, itemId, rowId, actionId, values)
            "CODEX_PAGE:PLUGINS" -> handleCodexPluginsAction(itemId, rowId, actionId, values)
            "CODEX_PAGE:SKILLS" -> handleSkillsAction(AgentKind.CODEX, rowId, actionId, values)
            "JARVIS_SETUP" -> handleJarvisSetupAction(itemId)
            "JARVIS_WAKE" -> handleJarvisWakeAction(itemId)
            "JARVIS_VOICE" -> handleJarvisVoiceAction(itemId, values)
            "JARVIS_SCREEN" -> handleJarvisScreenAction(itemId)
            "JARVIS_CHAT" -> handleJarvisChatAction(itemId)
            else -> WebSyncActionResult(ok = false, message = "Unknown action '$itemId' on $pageId", refreshPage = false)
        }
    }

    private suspend fun handleAgentsAction(itemId: String): WebSyncActionResult = when (itemId) {
        "open_notification_settings" -> WebSyncPageSchema.androidOnly(
            "System Notification Settings",
            "Open Settings -> Agents -> Notification Sound & Channels on your Android device."
        )
        "apply_restart_agents" -> WebSyncPageSchema.androidOnly(
            "Apply & Restart App",
            "Restart the AntiGem app on your phone to apply your selected agents without dropping Web Sync."
        )
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private suspend fun handleAgyCliAction(itemId: String, rowId: String?, actionId: String?): WebSyncActionResult {
        return when (itemId) {
            "refresh_agy_cli" -> {
                adapter.refreshAgyCli()
                WebSyncActionResult(ok = true, message = "Started; tap Refresh to check progress")
            }
            "install_agy", "install" -> {
                adapter.installAgy()
                WebSyncActionResult(ok = true, message = "Started; tap Refresh to check progress")
            }
            "update_agy" -> {
                adapter.updateAgy()
                WebSyncActionResult(ok = true, message = "Started; tap Refresh to check progress")
            }
            "agy_sign_in", "agy.signin" -> {
                val url = adapter.agySignIn()
                if (url != null) {
                    WebSyncActionResult(ok = true, message = "Started; tap Refresh to check progress", openUrl = url)
                } else {
                    WebSyncActionResult(ok = true, message = "Started; tap Refresh to check progress")
                }
            }
            "agy_sign_out", "agy.signout" -> {
                adapter.agySignOut().fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Signed out of Antigravity") },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Sign out failed") }
                )
            }
            "agy_save_current" -> {
                adapter.agySaveCurrentAccount().fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Saved current account") },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not save account") }
                )
            }
            "agy_accounts_list" -> {
                val email = rowId ?: return WebSyncActionResult(ok = false, message = "Missing account email", refreshPage = false)
                when (actionId) {
                    "switch" -> adapter.agySwitchAccount(email).fold(
                        onSuccess = { WebSyncActionResult(ok = true, message = "Switched to $email") },
                        onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Switch failed") }
                    )
                    "delete" -> adapter.agyDeleteAccount(email).fold(
                        onSuccess = { WebSyncActionResult(ok = true, message = "Deleted saved account $email") },
                        onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Delete failed") }
                    )
                    else -> WebSyncActionResult(ok = false, message = "Unknown account action: $actionId", refreshPage = false)
                }
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
        }
    }

    private suspend fun handleAgyCloudAction(
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult = when (itemId) {
        "refresh_cloud_projects" -> adapter.refreshAgyCloudProjects().fold(
            onSuccess = { WebSyncActionResult(ok = true, message = "Cloud projects refreshed") },
            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not refresh cloud projects") }
        )
        "cloud_projects" -> when (actionId) {
            "add" -> {
                val name = values.strVal("name").trim()
                if (name.isBlank()) return WebSyncActionResult(ok = false, message = "Project name is required", refreshPage = false)
                val repos = values.strVal("repos").split(',').map { it.trim() }.filter { it.isNotEmpty() }
                adapter.createAgyCloudProject(name, repos).fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Created cloud project '$name'") },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not create project") }
                )
            }
            "rename" -> {
                val id = rowId ?: return WebSyncActionResult(ok = false, message = "Missing project id", refreshPage = false)
                val name = values.strVal("name").trim()
                if (name.isBlank()) return WebSyncActionResult(ok = false, message = "Project name is required", refreshPage = false)
                adapter.renameAgyCloudProject(id, name).fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Renamed project to '$name'") },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Rename failed") }
                )
            }
            "delete" -> {
                val id = rowId ?: return WebSyncActionResult(ok = false, message = "Missing project id", refreshPage = false)
                adapter.deleteAgyCloudProject(id).fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Deleted cloud project") },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Delete failed") }
                )
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown project action: $actionId", refreshPage = false)
        }
        "cloud_connections" -> {
            val pluginId = rowId ?: return WebSyncActionResult(ok = false, message = "Missing connection id", refreshPage = false)
            when (actionId) {
                "connect" -> adapter.getAgyCloudConnectUrl(pluginId).fold(
                    onSuccess = { url -> WebSyncActionResult(ok = true, message = "Opening connection page", openUrl = url) },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not get connect URL") }
                )
                "disconnect" -> adapter.disconnectAgyCloudPlugin(pluginId).fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Disconnected $pluginId") },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Disconnect failed") }
                )
                else -> WebSyncActionResult(ok = false, message = "Unknown connection action: $actionId", refreshPage = false)
            }
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private fun handleAgyVoiceAction(itemId: String): WebSyncActionResult = when (itemId) {
        "add_voice_tile" -> WebSyncPageSchema.androidOnly(
            "Voice Call Quick Settings Tile",
            "Pull down Quick Settings or tap 'Add tile' in the AntiGem Android app."
        )
        "pin_voice_shortcut" -> WebSyncPageSchema.androidOnly(
            "Voice Call Home Screen Shortcut",
            "Pin the launcher shortcut from Settings -> Antigravity -> Voice Calls in the AntiGem Android app."
        )
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private suspend fun handleOpenCodeServerAction(itemId: String): WebSyncActionResult = when (itemId) {
        "oc_refresh" -> {
            adapter.refreshOpenCodeStatus()
            WebSyncActionResult(ok = true, message = "OpenCode status refreshed")
        }
        "oc_install", "install" -> {
            adapter.startOpenCodeCliJob("install")
            WebSyncActionResult(ok = true, message = "Started; tap Refresh to check progress")
        }
        "oc_update" -> {
            adapter.startOpenCodeCliJob("update")
            WebSyncActionResult(ok = true, message = "Started; tap Refresh to check progress")
        }
        "oc_restart" -> adapter.restartOpenCodeServer().fold(
            onSuccess = { WebSyncActionResult(ok = true, message = "OpenCode restarted") },
            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Restart failed") }
        )
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private suspend fun handleOpenCodeProvidersAction(
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult {
        return when (itemId) {
            "oc_refresh_providers" -> WebSyncActionResult(ok = true, message = "Refreshed")
            "oc_model_groups" -> {
                val groupId = rowId ?: return WebSyncActionResult(ok = false, message = "Missing provider id", refreshPage = false)
                when (actionId) {
                    "allOn" -> {
                        adapter.setOpenCodeProviderModelsEnabled(groupId, true)
                        WebSyncActionResult(ok = true, message = "Enabled all models for $groupId")
                    }
                    "allOff" -> {
                        adapter.setOpenCodeProviderModelsEnabled(groupId, false)
                        WebSyncActionResult(ok = true, message = "Disabled all models for $groupId")
                    }
                    else -> WebSyncActionResult(ok = false, message = "Unknown model group action: $actionId", refreshPage = false)
                }
            }
            "oc_quick_providers", "oc_all_providers" -> {
                val integId = rowId ?: return WebSyncActionResult(ok = false, message = "Missing provider id", refreshPage = false)
                val integ = adapter.getOpenCodeIntegrations().getOrNull()?.firstOrNull { it.id == integId }
                when (actionId) {
                    "connect_key" -> {
                        val key = values.strVal("api_key").trim()
                        if (key.isBlank()) return WebSyncActionResult(ok = false, message = "API key is required", refreshPage = false)
                        adapter.connectOpenCodeKey(integId, key).fold(
                            onSuccess = { WebSyncActionResult(ok = true, message = "Connected $integId") },
                            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not connect") }
                        )
                    }
                    "connect_external" -> {
                        val methodId = integ?.externalMethodId ?: "external"
                        adapter.connectOpenCodeExternal(integId, methodId).fold(
                            onSuccess = { WebSyncActionResult(ok = true, message = "Connected $integId using server login") },
                            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not connect") }
                        )
                    }
                    "start_oauth" -> {
                        val methodId = integ?.oauthMethodId ?: "oauth"
                        adapter.startOpenCodeOAuth(integId, methodId).fold(
                            onSuccess = { (url, code) ->
                                val msg = if (code != null) "Enter code $code on the sign-in page" else "Finish sign-in in the opened browser tab"
                                WebSyncActionResult(ok = true, message = msg, openUrl = url.takeIf { it.isNotBlank() })
                            },
                            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not start sign-in") }
                        )
                    }
                    else -> WebSyncActionResult(ok = false, message = "Unknown provider action: $actionId", refreshPage = false)
                }
            }
            "oc_connected_list" -> {
                val credId = rowId ?: return WebSyncActionResult(ok = false, message = "Missing credential id", refreshPage = false)
                when (actionId) {
                    "activate" -> adapter.activateOpenCodeCredential(credId).fold(
                        onSuccess = { WebSyncActionResult(ok = true, message = "Switched active account") },
                        onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not switch account") }
                    )
                    "disconnect" -> adapter.removeOpenCodeCredential(credId).fold(
                        onSuccess = { WebSyncActionResult(ok = true, message = "Disconnected account") },
                        onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not disconnect") }
                    )
                    else -> WebSyncActionResult(ok = false, message = "Unknown credential action: $actionId", refreshPage = false)
                }
            }
            "oc_custom_providers" -> when (actionId) {
                "add", "edit" -> {
                    val id = if (actionId == "edit") rowId.orEmpty() else ""
                    val name = values.strVal("name").trim()
                    val kind = values.strVal("kind").ifBlank { "openai" }
                    val baseUrl = values.strVal("base_url").trim()
                    val apiKey = values.strVal("api_key").trim().ifBlank { null }
                    val models = values.strVal("models").trim()
                    if (name.isBlank() || baseUrl.isBlank() || models.isBlank()) {
                        return WebSyncActionResult(ok = false, message = "Name, Base URL, and at least one model are required", refreshPage = false)
                    }
                    adapter.saveOpenCodeCustomEndpoint(id, name, kind, baseUrl, apiKey, models).fold(
                        onSuccess = { WebSyncActionResult(ok = true, message = "Saved '$name'") },
                        onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not save endpoint") }
                    )
                }
                "delete" -> {
                    val id = rowId ?: return WebSyncActionResult(ok = false, message = "Missing endpoint id", refreshPage = false)
                    adapter.deleteOpenCodeCustomEndpoint(id).fold(
                        onSuccess = { WebSyncActionResult(ok = true, message = "Deleted endpoint") },
                        onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Delete failed") }
                    )
                }
                else -> WebSyncActionResult(ok = false, message = "Unknown endpoint action: $actionId", refreshPage = false)
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
        }
    }

    private suspend fun handleCodexAccountAction(itemId: String): WebSyncActionResult = when (itemId) {
        "codex_refresh" -> {
            adapter.refreshCodexStatus()
            WebSyncActionResult(ok = true, message = "Codex status refreshed")
        }
        "codex_install", "install" -> {
            adapter.startCodexCliJob("install")
            WebSyncActionResult(ok = true, message = "Started; tap Refresh to check progress")
        }
        "codex_update" -> {
            adapter.startCodexCliJob("update")
            WebSyncActionResult(ok = true, message = "Started; tap Refresh to check progress")
        }
        "codex_restart" -> adapter.restartCodexServer().fold(
            onSuccess = { WebSyncActionResult(ok = true, message = "Codex restarted") },
            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Restart failed") }
        )
        "codex_sign_in", "codex.signin" -> {
            val url = adapter.startCodexLogin(deviceCode = true)
            WebSyncActionResult(ok = true, message = "Started; tap Refresh to check progress", openUrl = url)
        }
        "codex_open_login" -> {
            val url = adapter.getCodexAccountView().loginUrl
            if (url != null) WebSyncActionResult(ok = true, message = "Opening Codex sign-in", openUrl = url, refreshPage = false)
            else WebSyncActionResult(ok = false, message = "No active sign-in link", refreshPage = false)
        }
        "codex_cancel_login" -> {
            adapter.cancelCodexLogin()
            WebSyncActionResult(ok = true, message = "Sign-in cancelled")
        }
        "codex_sign_out", "codex.signout" -> {
            adapter.logoutCodex()
            WebSyncActionResult(ok = true, message = "Signed out of Codex")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private suspend fun handleCodexUsageAction(itemId: String): WebSyncActionResult = when (itemId) {
        "codex_refresh_usage" -> {
            adapter.refreshCodexRateLimits()
            WebSyncActionResult(ok = true, message = "Usage refreshed")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private suspend fun handleCodexProvidersAction(
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult {
        if (itemId != "codex_custom_providers") {
            return WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
        }
        return when (actionId) {
            "add", "edit" -> {
                val id = if (actionId == "edit") rowId.orEmpty() else ""
                val name = values.strVal("name").trim()
                val baseUrl = values.strVal("base_url").trim()
                val apiKey = values.strVal("api_key").trim().ifBlank { null }
                val envKey = values.strVal("env_key").trim()
                val models = values.strVal("models").trim()
                if (name.isBlank() || baseUrl.isBlank() || models.isBlank()) {
                    return WebSyncActionResult(ok = false, message = "Name, Base URL, and at least one model are required", refreshPage = false)
                }
                adapter.saveCodexProvider(id, name, baseUrl, apiKey, envKey, models).fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Saved '$name'") },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not save provider") }
                )
            }
            "test" -> {
                val id = rowId ?: return WebSyncActionResult(ok = false, message = "Missing provider id", refreshPage = false)
                adapter.testCodexProvider(id).fold(
                    onSuccess = { msg -> WebSyncActionResult(ok = true, message = msg, refreshPage = false) },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Test failed", refreshPage = false) }
                )
            }
            "delete" -> {
                val id = rowId ?: return WebSyncActionResult(ok = false, message = "Missing provider id", refreshPage = false)
                adapter.deleteCodexProvider(id).fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Deleted provider") },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Delete failed") }
                )
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown provider action: $actionId", refreshPage = false)
        }
    }

    private suspend fun handleCodexPluginsAction(
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult = when (itemId) {
        "codex_refresh_plugins" -> WebSyncActionResult(ok = true, message = "Plugins refreshed")
        "codex_add_marketplace" -> {
            val source = values.strVal("source").trim()
            if (source.isBlank()) return WebSyncActionResult(ok = false, message = "Marketplace source is required", refreshPage = false)
            adapter.addCodexMarketplace(source).fold(
                onSuccess = { msg -> WebSyncActionResult(ok = true, message = msg) },
                onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not add marketplace") }
            )
        }
        "codex_plugins" -> {
            val pluginId = rowId ?: return WebSyncActionResult(ok = false, message = "Missing plugin id", refreshPage = false)
            when (actionId) {
                "install" -> {
                    val plugin = adapter.listCodexPlugins().plugins.firstOrNull { it.id == pluginId }
                        ?: return WebSyncActionResult(ok = false, message = "Plugin not found: $pluginId", refreshPage = false)
                    adapter.installCodexPlugin(plugin.name, plugin.marketplace, plugin.marketplacePath).fold(
                        onSuccess = { msg -> WebSyncActionResult(ok = true, message = msg) },
                        onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Install failed") }
                    )
                }
                "uninstall" -> adapter.uninstallCodexPlugin(pluginId).fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Uninstalled $pluginId") },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Uninstall failed") }
                )
                else -> WebSyncActionResult(ok = false, message = "Unknown plugin action: $actionId", refreshPage = false)
            }
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private suspend fun handleMcpAction(
        agent: AgentKind,
        itemId: String,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult {
        val bridge = AndroidLocalBridgeServer
        if (itemId.endsWith("_mcp_refresh")) {
            return WebSyncActionResult(ok = true, message = "MCP servers refreshed")
        }
        if (itemId.endsWith("_mcp_presets")) {
            val presetId = actionId ?: return WebSyncActionResult(ok = false, message = "Missing preset id", refreshPage = false)
            val ctx = adapter.getMcpPresetContext()
            val headersMap = parseKeyValuePairs(ctx.deviceHeadersText, ':')
            fun localUrl(path: String) = "http://127.0.0.1:${ctx.bridgePort}$path"
            return when (presetId) {
                bridge.NETWORK_MCP_NAME -> addRemoteMcp(agent, bridge.NETWORK_MCP_NAME, localUrl("/network"), headersMap)
                "browser_mcp" -> addRemoteMcp(agent, "browser_mcp", localUrl("/browser"), headersMap)
                "terminal_mcp" -> addRemoteMcp(agent, "terminal_mcp", localUrl("/terminal"), headersMap)
                bridge.ANDROID_AUTOMATION_MCP_NAME -> addRemoteMcp(agent, bridge.ANDROID_AUTOMATION_MCP_NAME, localUrl("/android"), headersMap)
                bridge.NOTES_MCP_NAME -> addRemoteMcp(agent, bridge.NOTES_MCP_NAME, localUrl("/notes"), headersMap)
                bridge.JARVIS_MCP_NAME -> addRemoteMcp(agent, bridge.JARVIS_MCP_NAME, localUrl("/jarvis"), headersMap)
                bridge.THEME_MCP_NAME -> addRemoteMcp(agent, bridge.THEME_MCP_NAME, localUrl("/theme"), headersMap)
                "stitch" -> {
                    val key = values.strVal("api_key").trim()
                    if (key.isBlank()) return WebSyncActionResult(ok = false, message = "API key is required", refreshPage = false)
                    addRemoteMcp(agent, "stitch", "https://stitch.googleapis.com/mcp", mapOf("X-Goog-Api-Key" to key))
                }
                "custom_plugin" -> {
                    val pluginId = values.strVal("plugin_id").trim()
                    if (pluginId.isBlank()) return WebSyncActionResult(ok = false, message = "Select a plugin", refreshPage = false)
                    val srvName = if (pluginId == "google-flow") "google_flow_mcp" else "extension_$pluginId"
                    val srvUrl = "http://127.0.0.1:${ctx.bridgePort}/mcp?extension=$pluginId"
                    addRemoteMcp(agent, srvName, srvUrl, headersMap)
                }
                "rea" -> addLocalMcp(agent, "rea_mcp", listOf(ReaManager.LAUNCHER), emptyMap())
                "custom_server" -> addOrEditMcpFromForm(agent, null, values)
                else -> WebSyncActionResult(ok = false, message = "Unknown preset: $presetId", refreshPage = false)
            }
        }
        return when (actionId) {
            "add" -> addOrEditMcpFromForm(agent, null, values)
            "edit" -> addOrEditMcpFromForm(agent, rowId, values)
            "delete" -> {
                val name = rowId ?: return WebSyncActionResult(ok = false, message = "Missing server name", refreshPage = false)
                val res = if (agent == AgentKind.OPENCODE) adapter.removeOpenCodeMcp(name) else adapter.removeCodexMcp(name)
                res.fold(
                    onSuccess = { WebSyncActionResult(ok = true, message = "Removed $name") },
                    onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Remove failed") }
                )
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown MCP action: $actionId", refreshPage = false)
        }
    }

    private suspend fun addOrEditMcpFromForm(agent: AgentKind, existingName: String?, values: JsonObject?): WebSyncActionResult {
        val name = (existingName ?: values.strVal("name")).trim()
        if (!Regex("^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$").matches(name)) {
            return WebSyncActionResult(ok = false, message = "Enter a valid MCP server name", refreshPage = false)
        }
        val transport = values.strVal("transport").ifBlank { "remote" }
        return if (transport == "local") {
            val cmd = splitCommand(values.strVal("command"))
            if (cmd.isEmpty()) return WebSyncActionResult(ok = false, message = "Command is required", refreshPage = false)
            val env = parseKeyValuePairs(values.strVal("env"), '=')
            addLocalMcp(agent, name, cmd, env)
        } else {
            val url = values.strVal("url").trim()
            if (!url.startsWith("http://") && !url.startsWith("https://")) {
                return WebSyncActionResult(ok = false, message = "URL must start with http:// or https://", refreshPage = false)
            }
            val headers = parseKeyValuePairs(values.strVal("headers"), ':')
            addRemoteMcp(agent, name, url, headers)
        }
    }

    private suspend fun addRemoteMcp(agent: AgentKind, name: String, url: String, headers: Map<String, String>): WebSyncActionResult {
        val res = if (agent == AgentKind.OPENCODE) adapter.addOpenCodeRemoteMcp(name, url, headers)
        else adapter.addCodexRemoteMcp(name, url, headers)
        return res.fold(
            onSuccess = { WebSyncActionResult(ok = true, message = "Saved $name") },
            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not save $name") }
        )
    }

    private suspend fun addLocalMcp(agent: AgentKind, name: String, command: List<String>, env: Map<String, String>): WebSyncActionResult {
        val res = if (agent == AgentKind.OPENCODE) adapter.addOpenCodeLocalMcp(name, command, env)
        else adapter.addCodexLocalMcp(name, command, env)
        return res.fold(
            onSuccess = { WebSyncActionResult(ok = true, message = "Saved $name") },
            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not save $name") }
        )
    }

    private suspend fun handleSkillsAction(
        agent: AgentKind,
        rowId: String?,
        actionId: String?,
        values: JsonObject?
    ): WebSyncActionResult = when (actionId) {
        "add" -> {
            val repo = values.strVal("repo").trim()
            if (repo.isBlank()) return WebSyncActionResult(ok = false, message = "Repository URL or owner/repo is required", refreshPage = false)
            adapter.installSkillsFromRepo(agent, repo).fold(
                onSuccess = { msg -> WebSyncActionResult(ok = true, message = msg) },
                onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Install failed") }
            )
        }
        "update" -> {
            val id = rowId ?: return WebSyncActionResult(ok = false, message = "Missing skill id", refreshPage = false)
            adapter.updateSkill(agent, id).fold(
                onSuccess = { WebSyncActionResult(ok = true, message = "Updated $id") },
                onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Update failed") }
            )
        }
        "delete" -> {
            val id = rowId ?: return WebSyncActionResult(ok = false, message = "Missing skill id", refreshPage = false)
            adapter.removeSkill(agent, id).fold(
                onSuccess = { WebSyncActionResult(ok = true, message = "Removed $id") },
                onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Remove failed") }
            )
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown skill action: $actionId", refreshPage = false)
    }

    private suspend fun handleJarvisSetupAction(itemId: String): WebSyncActionResult = when (itemId) {
        "jarvis_add_mcp" -> {
            val st = adapter.getJarvisState()
            val agent = st.agent.takeIf { it.isNotBlank() }?.let { runCatching { AgentKind.valueOf(it) }.getOrNull() }
                ?: return WebSyncActionResult(ok = false, message = "Pick a Jarvis agent first", refreshPage = false)
            adapter.addJarvisMcp(agent).fold(
                onSuccess = { msg -> WebSyncActionResult(ok = true, message = msg) },
                onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not add Jarvis MCP server") }
            )
        }
        "jarvis_allow_claude_tools" -> adapter.allowJarvisClaudeTools().fold(
            onSuccess = { WebSyncActionResult(ok = true, message = "Allowed Jarvis MCP tools for Claude Code") },
            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not update Claude rules") }
        )
        "jarvis_request_mic" -> WebSyncPageSchema.androidOnly(
            "Microphone Permission",
            "Grant RECORD_AUDIO permission in Settings -> Jarvis -> Setup on your Android phone."
        )
        "jarvis_install_skill" -> {
            val st = adapter.getJarvisState()
            val agent = st.agent.takeIf { it.isNotBlank() }?.let { runCatching { AgentKind.valueOf(it) }.getOrNull() }
                ?: return WebSyncActionResult(ok = false, message = "Pick a Jarvis agent first", refreshPage = false)
            adapter.installJarvisSkill(agent).fold(
                onSuccess = { path -> WebSyncActionResult(ok = true, message = "Installed Jarvis skill to $path") },
                onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Skill install failed") }
            )
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private fun handleJarvisWakeAction(itemId: String): WebSyncActionResult = when (itemId) {
        "jarvis_pin_shortcut" -> WebSyncPageSchema.androidOnly(
            "Jarvis Home Screen Shortcut",
            "Pin the Jarvis shortcut from Settings -> Jarvis -> Waking Jarvis in the AntiGem Android app."
        )
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private suspend fun handleJarvisVoiceAction(itemId: String, values: JsonObject?): WebSyncActionResult = when (itemId) {
        "set_tts_api_key" -> {
            val key = values.strVal("api_key").trim()
            adapter.setJarvisTtsApiKey(key)
            WebSyncActionResult(
                ok = true,
                message = if (key.isEmpty()) "TTS API key cleared" else "TTS API key saved"
            )
        }
        "jarvis_test_voice" -> {
            adapter.testJarvisVoice()
            WebSyncActionResult(ok = true, message = "Playing test voice on phone speaker", refreshPage = false)
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private fun handleJarvisScreenAction(itemId: String): WebSyncActionResult = when (itemId) {
        "jarvis_avatar_pick" -> WebSyncPageSchema.androidOnly(
            "Custom Jarvis Avatar",
            "Pick, crop, or import custom avatar images in Settings -> Jarvis -> Screen & Look on your Android device."
        )
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    private fun handleJarvisChatAction(itemId: String): WebSyncActionResult = when (itemId) {
        "jarvis_new_session" -> {
            adapter.newJarvisSession()
            WebSyncActionResult(ok = true, message = "Next message starts a fresh Jarvis chat")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown action: $itemId", refreshPage = false)
    }

    // ------------------------------------------------------------------ Changes

    override suspend fun handleChange(
        pageId: String,
        itemId: String,
        rowId: String?,
        value: JsonElement?
    ): WebSyncActionResult {
        return when (pageId) {
            "AGENTS" -> handleAgentsChange(itemId, value)
            "AGY_CLI" -> handleAgyCliChange(itemId, value)
            "AGY_CLOUD" -> handleAgyCloudChange(itemId, value)
            "AGY_VOICE" -> handleAgyVoiceChange(itemId, value)
            "OPENCODE_PAGE:DEFAULTS" -> handleOpenCodeDefaultsChange(itemId, value)
            "OPENCODE_PAGE:PROVIDERS" -> handleOpenCodeProvidersChange(itemId, rowId, value)
            "OPENCODE_PAGE:MCP" -> handleMcpToggleChange(AgentKind.OPENCODE, rowId, value)
            "OPENCODE_PAGE:SKILLS" -> handleSkillToggleChange(AgentKind.OPENCODE, rowId, value)
            "CODEX_PAGE:PERMISSIONS" -> handleCodexPermissionsChange(itemId, value)
            "CODEX_PAGE:MCP" -> handleMcpToggleChange(AgentKind.CODEX, rowId, value)
            "CODEX_PAGE:PLUGINS" -> handleCodexPluginToggleChange(rowId, value)
            "CODEX_PAGE:SKILLS" -> handleSkillToggleChange(AgentKind.CODEX, rowId, value)
            "JARVIS" -> handleJarvisMainChange(itemId, value)
            "JARVIS_AGENT" -> handleJarvisAgentChange(itemId, value)
            "JARVIS_PERSONALITY" -> handleJarvisPersonalityChange(itemId, value)
            "JARVIS_WAKE" -> handleJarvisWakeChange(itemId, value)
            "JARVIS_LISTEN" -> handleJarvisListenChange(itemId, value)
            "JARVIS_VOICE" -> handleJarvisVoiceChange(itemId, value)
            "JARVIS_TASKS" -> handleJarvisTasksChange(itemId, value)
            "JARVIS_APPROVALS" -> handleJarvisApprovalsChange(itemId, value)
            "JARVIS_SCREEN" -> handleJarvisScreenChange(itemId, value)
            "JARVIS_CHAT" -> handleJarvisChatChange(itemId, value)
            "JARVIS_IN_CHAT" -> handleJarvisInChatChange(itemId, value)
            else -> WebSyncActionResult(ok = false, message = "Unknown setting '$itemId' on $pageId", refreshPage = false)
        }
    }

    private suspend fun handleAgentsChange(itemId: String, value: JsonElement?): WebSyncActionResult {
        return when (itemId) {
            "agents_enabled", "agents.enabled" -> {
                val names = (value as? JsonArray)?.mapNotNull { (it as? JsonPrimitive)?.contentOrNull }.orEmpty()
                val picked = names.mapNotNull { runCatching { AgentKind.valueOf(it) }.getOrNull() }.toSet()
                if (picked.isEmpty()) {
                    return WebSyncActionResult(ok = false, message = "At least one agent must stay enabled", refreshPage = false)
                }
                val current = adapter.getAgentsState()
                if (AgentKind.DSH in picked && AgentKind.DSH !in current.enabledAgents && current.dshUnavailableReason != null) {
                    return WebSyncActionResult(ok = false, message = current.dshUnavailableReason, refreshPage = false)
                }
                adapter.setEnabledAgents(picked)
                WebSyncActionResult(
                    ok = true,
                    message = "Saved. Restart the AntiGem app on your phone to apply agent selection.",
                    level = "warning"
                )
            }
            "vibrate_done" -> {
                adapter.setVibrateDone(value.boolVal())
                WebSyncActionResult(ok = true, message = "Updated")
            }
            "vibrate_needs_you" -> {
                adapter.setVibrateNeedsYou(value.boolVal())
                WebSyncActionResult(ok = true, message = "Updated")
            }
            "notifications_on" -> {
                adapter.setNotificationsOn(value.boolVal())
                WebSyncActionResult(ok = true, message = "Updated")
            }
            "notify_needs_you" -> {
                adapter.setNotifyNeedsYou(value.boolVal())
                WebSyncActionResult(ok = true, message = "Updated")
            }
            "notify_finished" -> {
                adapter.setNotifyFinished(value.boolVal())
                WebSyncActionResult(ok = true, message = "Updated")
            }
            "in_app_banner" -> {
                adapter.setInAppBanner(value.boolVal())
                WebSyncActionResult(ok = true, message = "Updated")
            }
            else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
        }
    }

    private suspend fun handleAgyCliChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "hub_ws_mode" -> {
            adapter.setHubWsMode(value.boolVal())
            WebSyncActionResult(
                ok = true,
                message = "Saved. Restart the AntiGem app on your phone to apply hub transport change.",
                level = "warning"
            )
        }
        "agy_browser_access" -> adapter.setAgyWebAccess(value.boolVal()).fold(
            onSuccess = { on -> WebSyncActionResult(ok = true, message = if (on) "Browser access enabled" else "Browser access disabled") },
            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not update browser access") }
        )
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private suspend fun handleAgyCloudChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "cloud_enabled" -> {
            val on = value.boolVal()
            adapter.setAgyCloudEnabled(on)
            if (on) adapter.refreshAgyCloudProjects()
            WebSyncActionResult(ok = true, message = if (on) "Cloud Agents enabled" else "Cloud Agents disabled")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private suspend fun handleAgyVoiceChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "agy_voice_name" -> {
            adapter.setAgyVoiceName(value.strVal())
            WebSyncActionResult(ok = true, message = "Voice updated")
        }
        "agy_voice_speed" -> {
            val spd = value.strVal().toDoubleOrNull()
                ?: return WebSyncActionResult(ok = false, message = "Invalid speed", refreshPage = false)
            adapter.setAgyVoiceSpeed(spd)
            WebSyncActionResult(ok = true, message = "Speed updated")
        }
        "agy_voice_language" -> {
            adapter.setAgyVoiceLanguage(value.strVal())
            WebSyncActionResult(ok = true, message = "Language updated")
        }
        "agy_voice_speaker" -> {
            adapter.setAgyVoiceSpeaker(value.boolVal())
            WebSyncActionResult(ok = true, message = "Speaker setting updated")
        }
        "agy_voice_captions" -> {
            adapter.setAgyVoiceCaptions(value.boolVal())
            WebSyncActionResult(ok = true, message = "Captions setting updated")
        }
        "agy_voice_bubble" -> {
            val on = value.boolVal()
            adapter.setAgyVoiceBubble(on)
            val canDraw = adapter.getAgyVoiceState().canDrawOverlays
            if (on && !canDraw) {
                WebSyncActionResult(
                    ok = true,
                    message = "Enabled, but 'Display over other apps' permission must be granted on your phone.",
                    level = "warning"
                )
            } else {
                WebSyncActionResult(ok = true, message = "Floating call window updated")
            }
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private suspend fun handleOpenCodeDefaultsChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "oc_permission_mode" -> {
            val mode = value.strVal()
            if (mode !in setOf(OpenCodePreferences.MODE_ASK, OpenCodePreferences.MODE_AUTO, OpenCodePreferences.MODE_DEFAULT)) {
                return WebSyncActionResult(ok = false, message = "Invalid OpenCode permission mode: $mode", refreshPage = false)
            }
            adapter.setOpenCodePermissionMode(mode)
            WebSyncActionResult(ok = true, message = "Permission mode updated")
        }
        "oc_default_agent" -> {
            val agent = value.strVal().trim()
            if (agent.isBlank()) return WebSyncActionResult(ok = false, message = "Invalid agent", refreshPage = false)
            adapter.setOpenCodeDefaultAgent(agent)
            WebSyncActionResult(ok = true, message = "Default agent updated")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private suspend fun handleOpenCodeProvidersChange(itemId: String, rowId: String?, value: JsonElement?): WebSyncActionResult {
        if (itemId != "oc_model_groups" || rowId == null) {
            return WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
        }
        val on = value.boolVal()
        return when {
            rowId.startsWith("provider:") -> {
                adapter.setOpenCodeProviderEnabled(rowId.removePrefix("provider:"), on)
                WebSyncActionResult(ok = true, message = "Provider updated")
            }
            rowId.startsWith("model:") -> {
                adapter.setOpenCodeModelEnabled(rowId.removePrefix("model:"), on)
                WebSyncActionResult(ok = true, message = "Model updated")
            }
            else -> WebSyncActionResult(ok = false, message = "Invalid model row: $rowId", refreshPage = false)
        }
    }

    private suspend fun handleCodexPermissionsChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "codex_permission_mode" -> {
            val mode = value.strVal()
            if (mode !in CodexPreferences.MODES) {
                return WebSyncActionResult(ok = false, message = "Invalid Codex permission mode: $mode", refreshPage = false)
            }
            adapter.setCodexPermissionMode(mode)
            WebSyncActionResult(ok = true, message = "Permission mode updated")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private suspend fun handleMcpToggleChange(agent: AgentKind, rowId: String?, value: JsonElement?): WebSyncActionResult {
        val name = rowId ?: return WebSyncActionResult(ok = false, message = "Missing server name", refreshPage = false)
        val on = value.boolVal()
        val res = if (agent == AgentKind.OPENCODE) adapter.setOpenCodeMcpEnabled(name, on)
        else adapter.setCodexMcpEnabled(name, on)
        return res.fold(
            onSuccess = { WebSyncActionResult(ok = true, message = if (on) "$name enabled" else "$name disabled") },
            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not update $name") }
        )
    }

    private suspend fun handleCodexPluginToggleChange(rowId: String?, value: JsonElement?): WebSyncActionResult {
        val pluginId = rowId ?: return WebSyncActionResult(ok = false, message = "Missing plugin id", refreshPage = false)
        val on = value.boolVal()
        return adapter.setCodexPluginEnabled(pluginId, on).fold(
            onSuccess = { WebSyncActionResult(ok = true, message = if (on) "$pluginId enabled" else "$pluginId disabled") },
            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not update plugin") }
        )
    }

    private suspend fun handleSkillToggleChange(agent: AgentKind, rowId: String?, value: JsonElement?): WebSyncActionResult {
        val skillId = rowId ?: return WebSyncActionResult(ok = false, message = "Missing skill id", refreshPage = false)
        val on = value.boolVal()
        return adapter.setSkillEnabled(agent, skillId, on).fold(
            onSuccess = { WebSyncActionResult(ok = true, message = if (on) "$skillId enabled" else "$skillId disabled") },
            onFailure = { WebSyncActionResult(ok = false, message = it.message ?: "Could not update skill") }
        )
    }

    private fun handleJarvisMainChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_enabled" -> {
            adapter.setJarvisEnabled(value.boolVal())
            WebSyncActionResult(ok = true, message = "Jarvis updated")
        }
        "jarvis_voice_assistant" -> {
            adapter.setJarvisVoiceAssistant(value.boolVal())
            WebSyncActionResult(ok = true, message = "Floating button & voice updated")
        }
        "jarvis_in_all" -> {
            val mode = value.strVal()
            if (mode !in setOf("none", "text", "all")) return WebSyncActionResult(ok = false, message = "Invalid mode", refreshPage = false)
            adapter.setJarvisInAll(mode)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private fun handleJarvisAgentChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_agent" -> {
            val v = value.strVal()
            if (v !in setOf("CLAUDE", "AGY", "OPENCODE", "CODEX", "DSH")) {
                return WebSyncActionResult(ok = false, message = "Invalid agent: $v", refreshPage = false)
            }
            adapter.setJarvisAgent(v)
            adapter.setJarvisModelId("")
            WebSyncActionResult(ok = true, message = "Jarvis agent updated")
        }
        "jarvis_model" -> {
            adapter.setJarvisModelId(value.strVal())
            WebSyncActionResult(ok = true, message = "Jarvis model updated")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private fun handleJarvisPersonalityChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_persona" -> {
            val v = value.strVal()
            if (v !in setOf("", "female", "male", "neutral")) {
                return WebSyncActionResult(ok = false, message = "Invalid persona: $v", refreshPage = false)
            }
            adapter.setJarvisPersona(v)
            WebSyncActionResult(ok = true, message = "Persona updated")
        }
        "jarvis_about_user" -> {
            adapter.setJarvisAboutUser(value.strVal().take(2000))
            WebSyncActionResult(ok = true, message = "Instructions saved")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private fun handleJarvisWakeChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_hotword" -> {
            val v = value.strVal()
            if (v !in setOf("push", "phrase")) return WebSyncActionResult(ok = false, message = "Invalid trigger", refreshPage = false)
            adapter.setJarvisHotword(v)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_wake_phrase" -> {
            adapter.setJarvisWakePhrase(value.strVal().lowercase())
            WebSyncActionResult(ok = true, message = "Wake phrase updated")
        }
        "jarvis_wake_match" -> {
            val v = value.strVal()
            if (v !in setOf("phrase", "name")) return WebSyncActionResult(ok = false, message = "Invalid match mode", refreshPage = false)
            adapter.setJarvisWakeMatch(v)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_hands_free" -> {
            adapter.setJarvisHandsFree(value.boolVal())
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_headset_button" -> {
            adapter.setJarvisHeadsetButton(value.boolVal())
            WebSyncActionResult(ok = true, message = "Updated")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private fun handleJarvisListenChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_auto_send" -> { adapter.setJarvisAutoSend(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_send_mode" -> { adapter.setJarvisSendMode(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_silence_ms" -> {
            val ms = value.strVal().toIntOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid duration", refreshPage = false)
            adapter.setJarvisSilenceMs(ms)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_answer_send" -> { adapter.setJarvisAnswerSend(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_send_phrases_on" -> { adapter.setJarvisSendPhrasesOn(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_send_phrases" -> { adapter.setJarvisSendPhrases(JarvisPhrases.format(JarvisPhrases.parse(value.strVal()))); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_cancel_phrases_on" -> { adapter.setJarvisCancelPhrasesOn(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_cancel_phrases" -> { adapter.setJarvisCancelPhrases(JarvisPhrases.format(JarvisPhrases.parse(value.strVal()))); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_listen_after" -> { adapter.setJarvisListenAfter(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_follow_up_seconds" -> {
            val s = value.strVal().toIntOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid seconds", refreshPage = false)
            adapter.setJarvisFollowUpSeconds(s)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_max_listen_seconds" -> {
            val s = value.strVal().toIntOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid seconds", refreshPage = false)
            adapter.setJarvisMaxListenSeconds(s)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_side_talk" -> { adapter.setJarvisSideTalk(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_busy_behavior" -> { adapter.setJarvisBusyBehavior(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_earcons" -> { adapter.setJarvisEarcons(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_stt_engine" -> { adapter.setJarvisSttEngine(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_stt_language" -> { adapter.setJarvisSttLanguage(value.strVal().trim()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_cmd_stop", "jarvis_cmd_bye", "jarvis_cmd_repeat", "jarvis_cmd_slower", "jarvis_cmd_faster",
        "jarvis_cmd_quiet_on", "jarvis_cmd_quiet_off", "jarvis_cmd_new_session", "jarvis_interrupt_phrases" -> {
            adapter.setJarvisShortcut(itemId, JarvisPhrases.format(JarvisPhrases.parse(value.strVal())))
            WebSyncActionResult(ok = true, message = "Shortcut phrases saved")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private fun handleJarvisVoiceChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_quiet_mode" -> { adapter.setJarvisQuietMode(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_tts_engine" -> {
            val eng = value.strVal()
            if (eng !in setOf("android", "google_cloud", "openai")) {
                return WebSyncActionResult(ok = false, message = "Invalid TTS engine", refreshPage = false)
            }
            adapter.setJarvisTtsEngine(eng)
            WebSyncActionResult(ok = true, message = "Voice engine updated")
        }
        "jarvis_tts_language" -> {
            adapter.setJarvisTtsLanguage(value.strVal())
            adapter.setJarvisTtsVoice("")
            WebSyncActionResult(ok = true, message = "Voice language updated")
        }
        "jarvis_tts_language_custom" -> {
            adapter.setJarvisTtsLanguage(value.strVal().trim())
            WebSyncActionResult(ok = true, message = "Voice language updated")
        }
        "jarvis_tts_voice" -> {
            adapter.setJarvisTtsVoice(value.strVal())
            WebSyncActionResult(ok = true, message = "Voice updated")
        }
        "jarvis_tts_base_url" -> {
            adapter.setJarvisTtsBaseUrl(value.strVal().trim())
            WebSyncActionResult(ok = true, message = "Base URL updated")
        }
        "jarvis_tts_model" -> {
            adapter.setJarvisTtsModel(value.strVal().trim())
            WebSyncActionResult(ok = true, message = "TTS model updated")
        }
        "jarvis_tts_rate" -> {
            val r = value.strVal().toFloatOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid speed", refreshPage = false)
            adapter.setJarvisTtsRate(r)
            WebSyncActionResult(ok = true, message = "Speed updated")
        }
        "jarvis_tts_pitch" -> {
            val p = value.strVal().toFloatOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid pitch", refreshPage = false)
            adapter.setJarvisTtsPitch(p)
            WebSyncActionResult(ok = true, message = "Pitch updated")
        }
        "jarvis_speak_progress" -> { adapter.setJarvisSpeakProgress(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private fun handleJarvisTasksChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_event_routing" -> { adapter.setJarvisEventRouting(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_task_approvals" -> { adapter.setJarvisTaskApprovals(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_stall_minutes" -> {
            val m = value.strVal().toIntOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid minutes", refreshPage = false)
            adapter.setJarvisStallMinutes(m)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_announce_done" -> { adapter.setJarvisAnnounceDone(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_announce_offscreen_only" -> { adapter.setJarvisAnnounceOffscreenOnly(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_announce_summary" -> { adapter.setJarvisAnnounceSummary(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_announce_usage_low" -> { adapter.setJarvisAnnounceUsageLow(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_manager_speak_default" -> { adapter.setJarvisManagerSpeakDefault(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_wait_guard" -> { adapter.setJarvisWaitGuard(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_event_batch_ms" -> {
            val ms = value.strVal().toIntOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid batch delay", refreshPage = false)
            adapter.setJarvisEventBatchMs(ms)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_autopilot_max_nudges" -> {
            val n = value.strVal().toIntOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid nudge count", refreshPage = false)
            adapter.setJarvisAutopilotMaxNudges(n)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private fun handleJarvisApprovalsChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_permission_policy" -> {
            val policy = value.strVal()
            if (policy !in setOf("ask_each", "auto_readonly", "auto_except_risky", "auto_all")) {
                return WebSyncActionResult(ok = false, message = "Invalid approval policy: $policy", refreshPage = false)
            }
            adapter.setJarvisPermissionPolicy(policy)
            if (policy == "auto_all") {
                WebSyncActionResult(
                    ok = true,
                    message = "Warning: Jarvis will approve all agent actions automatically.",
                    level = "warning"
                )
            } else {
                WebSyncActionResult(ok = true, message = "Approval policy updated")
            }
        }
        "jarvis_allow_setting_changes" -> {
            adapter.setJarvisAllowSettingChanges(value.boolVal())
            WebSyncActionResult(ok = true, message = "Updated")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private suspend fun handleJarvisScreenChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_keep_screen_on" -> { adapter.setJarvisKeepScreenOn(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_allow_agent_when_locked" -> { adapter.setJarvisAllowAgentWhenLocked(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_orb_size" -> { adapter.setJarvisOrbSize(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_orb_style" -> { adapter.setJarvisOrbStyle(value.strVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_floating" -> {
            val on = value.boolVal()
            adapter.setJarvisFloating(on)
            val canDraw = adapter.getJarvisState().canDrawOverlays
            if (on && !canDraw) {
                WebSyncActionResult(
                    ok = true,
                    message = "Enabled, but 'Display over other apps' permission must be granted on your phone.",
                    level = "warning"
                )
            } else {
                WebSyncActionResult(ok = true, message = "Updated")
            }
        }
        "jarvis_haptics" -> { adapter.setJarvisHaptics(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_show_activity" -> { adapter.setJarvisShowActivity(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_show_transcript" -> { adapter.setJarvisShowTranscript(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_avatar_enabled" -> { adapter.setJarvisAvatarEnabled(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_avatar_scale" -> {
            val s = value.strVal().toFloatOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid scale", refreshPage = false)
            adapter.setJarvisAvatarScale(s.coerceIn(0.6f, 1.0f))
            WebSyncActionResult(ok = true, message = "Updated")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private fun handleJarvisChatChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_context_in_prompt" -> { adapter.setJarvisContextInPrompt(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_rotate_idle_minutes" -> {
            val m = value.strVal().toIntOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid minutes", refreshPage = false)
            adapter.setJarvisRotateIdleMinutes(m)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_rotate_max_messages" -> {
            val m = value.strVal().toIntOrNull() ?: return WebSyncActionResult(ok = false, message = "Invalid message count", refreshPage = false)
            adapter.setJarvisRotateMaxMessages(m)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_carry_over" -> { adapter.setJarvisCarryOver(value.boolVal()); WebSyncActionResult(ok = true, message = "Updated") }
        "jarvis_memory" -> { adapter.setJarvisMemory(value.strVal().take(4000)); WebSyncActionResult(ok = true, message = "Jarvis memory saved") }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    private fun handleJarvisInChatChange(itemId: String, value: JsonElement?): WebSyncActionResult = when (itemId) {
        "jarvis_in_chat_enabled" -> {
            adapter.setJarvisInChatEnabled(value.boolVal())
            WebSyncActionResult(ok = true, message = if (value.boolVal()) "Jarvis can be called into chats" else "Jarvis stays out of chats")
        }
        "jarvis_in_chat_trigger" -> {
            val trigger = value.strVal().trim().take(30)
            adapter.setJarvisInChatTrigger(trigger)
            WebSyncActionResult(
                ok = true,
                message = if (trigger.isBlank()) "Blank trigger — ${JarvisGuest.DEFAULT_TRIGGER} is used" else "Trigger set to $trigger"
            )
        }
        "jarvis_in_chat_agent" -> {
            val mode = value.strVal().lowercase()
            if (mode !in setOf("chat", "jarvis")) {
                return WebSyncActionResult(ok = false, message = "Pick 'chat' or 'jarvis'", refreshPage = false)
            }
            adapter.setJarvisInChatAgent(mode)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_in_chat_speak" -> {
            adapter.setJarvisInChatSpeak(value.boolVal())
            WebSyncActionResult(ok = true, message = "Updated")
        }
        "jarvis_in_chat_busy" -> {
            val mode = value.strVal().lowercase()
            if (mode !in setOf("queue", "refuse")) {
                return WebSyncActionResult(ok = false, message = "Pick 'queue' or 'refuse'", refreshPage = false)
            }
            adapter.setJarvisInChatBusy(mode)
            WebSyncActionResult(ok = true, message = "Updated")
        }
        else -> WebSyncActionResult(ok = false, message = "Unknown setting: $itemId", refreshPage = false)
    }

    // ------------------------------------------------------------------ Helpers

    private fun JsonElement?.strVal(): String = (this as? JsonPrimitive)?.contentOrNull.orEmpty()
    private fun JsonElement?.boolVal(): Boolean =
        (this as? JsonPrimitive)?.booleanOrNull ?: strVal().equals("true", ignoreCase = true)

    private fun JsonObject?.strVal(key: String): String =
        (this?.get(key) as? JsonPrimitive)?.contentOrNull.orEmpty()

    private fun formatFloatOption(value: Float, choices: List<Float>): String {
        val closest = choices.minByOrNull { kotlin.math.abs(it - value) } ?: value
        return String.format(java.util.Locale.US, "%.1f", closest)
    }

    private fun parseKeyValuePairs(text: String, sep: Char): Map<String, String> =
        text.lines().map { it.trim() }.filter { it.isNotEmpty() && it.contains(sep) }
            .associate { it.substringBefore(sep).trim() to it.substringAfter(sep).trim() }

    private fun splitCommand(text: String): List<String> {
        val out = mutableListOf<String>()
        val cur = StringBuilder()
        var quote: Char? = null
        for (c in text.trim()) {
            when {
                quote != null && c == quote -> quote = null
                quote == null && (c == '"' || c == '\'') -> quote = c
                quote == null && c.isWhitespace() -> if (cur.isNotEmpty()) {
                    out.add(cur.toString())
                    cur.setLength(0)
                }
                else -> cur.append(c)
            }
        }
        if (cur.isNotEmpty()) out.add(cur.toString())
        return out
    }

    // ------------------------------------------------------------------ Production Android Adapter

    class DefaultAdapter(
        private val application: Application,
        private val viewModelProvider: (() -> ChatViewModel)? = null
    ) : Adapter {

        private fun vmOrNull(): ChatViewModel? = runCatching { viewModelProvider?.invoke() }.getOrNull()
        private fun vm(): ChatViewModel = vmOrNull() ?: error("ChatViewModel is not initialized yet")

        private val agentPrefs by lazy { AgentPreferences(application) }

        private fun dshUnavailableReason(): String? {
            val chroot = BuildConfig.HAS_CHROOT && AuthPreferences(application).isChrootModeSync()
            return when {
                BuildConfig.TARGET_ABI == "x86_64" -> "DeepSeek Harness is not available on x86_64 devices yet."
                chroot -> "DeepSeek Harness is not available in Ubuntu Chroot mode yet."
                else -> null
            }
        }

        override suspend fun getAgentsState(): AgentsState {
            val enabled = vmOrNull()?.enabledAgents?.value ?: AgentPreferences.enabledSync(application)
            return AgentsState(
                enabledAgents = enabled,
                dshUnavailableReason = dshUnavailableReason(),
                vibrateDone = ChatCompletionMonitor.vibrate.value,
                vibrateNeedsYou = AgentNotifier.vibrateNeedsYou.value,
                notificationsOn = AgentNotifier.notificationsOn.value,
                notifyNeedsYou = AgentNotifier.notifyNeedsYou.value,
                notifyFinished = AgentNotifier.notifyFinished.value,
                inAppBanner = AgentNotifier.inAppBanner.value
            )
        }

        override suspend fun setEnabledAgents(agents: Set<AgentKind>) = agentPrefs.setEnabled(agents)
        override suspend fun setVibrateDone(on: Boolean) = ChatCompletionMonitor.setVibrate(on)
        override suspend fun setVibrateNeedsYou(on: Boolean) = AgentNotifier.setVibrateNeedsYou(on)
        override suspend fun setNotificationsOn(on: Boolean) = AgentNotifier.setNotificationsOn(on)
        override suspend fun setNotifyNeedsYou(on: Boolean) = AgentNotifier.setNotifyNeedsYou(on)
        override suspend fun setNotifyFinished(on: Boolean) = AgentNotifier.setNotifyFinished(on)
        override suspend fun setInAppBanner(on: Boolean) = AgentNotifier.setInAppBanner(on)

        override suspend fun getAntigravityOverview(): AntigravityOverview {
            AgyCloud.init(application)
            AgyVoicePreferences.init(application)
            val cli = BridgeInfo.agyCli.value
            val vm = vmOrNull()
            val mcps = vm?.mcpServers?.value.orEmpty()
            val policy = vm?.commandAutoExecutionPolicy?.first() ?: "ASK_FIRST"
            val policyLabel = when {
                policy.contains("EAGER", ignoreCase = true) -> "Auto run"
                policy.contains("AUTO", ignoreCase = true) -> "Smart safety"
                else -> "Ask first"
            }
            return AntigravityOverview(
                cliVersion = cli?.version,
                cliInstalled = cli?.installed == true,
                cloudEnabled = AgyCloud.enabled.value,
                voiceBubble = AgyVoicePreferences.bubble.value,
                activeMcpCount = mcps.count { it.isEnabled },
                totalMcpCount = mcps.size,
                skillsCount = vm?.allSkills?.value?.size ?: 0,
                pluginsCount = vm?.installedPlugins?.value?.size ?: 0,
                commandPolicyLabel = policyLabel
            )
        }

        override suspend fun getAgyCliState(): AgyCliState {
            if (AgyAccounts.state.value == null) AgyAccounts.refresh()
            if (AgyWebAccess.enabled.value == null) AgyWebAccess.refresh()
            val cli = BridgeInfo.agyCli.value
            val err = BridgeInfo.agyError.value
            val job = BridgeInfo.job.value
            val checking = BridgeInfo.checking.value
            val cliSnap = CliSnapshot(
                state = when {
                    checking && cli == null -> "checking"
                    err != null && cli == null -> "error"
                    cli == null -> "checking"
                    cli.installed -> "installed"
                    else -> "missing"
                },
                version = cli?.version?.takeIf { it.isNotBlank() },
                path = cli?.path?.takeIf { it.isNotBlank() },
                message = err,
                job = job?.let { CliJobSnapshot(it.kind, it.running, it.exitCode, it.log) }
            )
            val vm = vmOrNull()
            val auth = vm?.agyAuthInfo?.value ?: AgyHubClient.AgyAuthInfo()
            val accState = AgyAccounts.state.value
            return AgyCliState(
                cli = cliSnap,
                signedIn = auth.isLoggedIn,
                email = auth.email,
                displayName = auth.displayName,
                authChecking = auth.status == AgyHubClient.AgyAuthStatus.CHECKING,
                accountsSupported = accState?.supported ?: true,
                currentAccountSaved = accState?.current?.saved ?: false,
                savedAccounts = accState?.accounts?.map {
                    AgySavedAccount(it.name, it.email, it.authMethod, it.savedAt, it.usedAt, it.active)
                }.orEmpty(),
                accountsError = AgyAccounts.error.value,
                hubWsMode = HubTransport.mode.value == HubTransport.Mode.WEBSOCKET,
                webAccessEnabled = AgyWebAccess.enabled.value,
                isRemoteMode = AuthPreferences.currentRemoteMode,
                isX86 = BuildConfig.TARGET_ABI == "x86_64"
            )
        }

        override suspend fun refreshAgyCli() = BridgeInfo.refreshAgyCli()
        override suspend fun installAgy() = BridgeInfo.installAgy()
        override suspend fun updateAgy() = BridgeInfo.updateAgy(application)

        override suspend fun agySignIn(): String? {
            val vm = vm()
            vm.loginToAgyHub(force = false)
            return vm.pendingLoginUrl.value
        }

        override suspend fun agySignOut(): Result<Unit> = runCatching {
            val v = vmOrNull() ?: error("ChatViewModel unavailable")
            v.logoutFromAgyHub()
            withTimeoutOrNull(10_000L) {
                while (v.isAuthBusy.value) kotlinx.coroutines.delay(100)
            }
            Unit
        }

        override suspend fun agySaveCurrentAccount(): Result<Unit> = awaitAgyAccountOp { cb ->
            AgyAccounts.saveCurrent(cb)
        }

        override suspend fun agySwitchAccount(email: String): Result<Unit> = awaitAgyAccountOp { cb ->
            AgyAccounts.switchTo(email, saveCurrent = false, force = true, onDone = cb)
        }

        override suspend fun agyDeleteAccount(email: String): Result<Unit> = awaitAgyAccountOp { cb ->
            AgyAccounts.delete(email, cb)
        }

        private suspend fun awaitAgyAccountOp(block: ((Throwable?) -> Unit) -> Unit): Result<Unit> {
            val res = withTimeoutOrNull(30_000L) {
                suspendCancellableCoroutine<Result<Unit>> { cont ->
                    block { err ->
                        cont.resumeIfActive(if (err == null) Result.success(Unit) else Result.failure(err))
                    }
                }
            }
            return res ?: Result.failure(Exception("Account operation timed out"))
        }

        override suspend fun setHubWsMode(ws: Boolean) {
            HubTransport.setMode(if (ws) HubTransport.Mode.WEBSOCKET else HubTransport.Mode.HTTP2)
        }

        override suspend fun setAgyWebAccess(on: Boolean): Result<Boolean> = AgyWebAccess.setEnabled(on)

        override suspend fun getAgyCloudState(): AgyCloudState {
            AgyCloud.init(application)
            val enabled = AgyCloud.enabled.value
            val plugins = if (enabled) AgyCloud.plugins().getOrNull().orEmpty() else emptyList()
            val repos = if (enabled) AgyCloud.githubRepos().getOrNull().orEmpty() else emptyList()
            if (enabled && AgyCloud.projects.value.isEmpty()) AgyCloud.refreshProjects()
            return AgyCloudState(
                enabled = enabled,
                projects = AgyCloud.projects.value.map { p ->
                    CloudProjectView(p.id, p.name, p.repos.map { it.display_name.ifBlank { it.resource_id } })
                },
                plugins = plugins.map { pl ->
                    CloudPluginView(pl.id, pl.name, pl.description, pl.connected, pl.expired, pl.account)
                },
                availableRepos = repos.map { CloudRepoOption(it.resource_id, it.display_name) },
                error = AgyCloud.error.value
            )
        }

        override suspend fun setAgyCloudEnabled(on: Boolean) {
            AgyCloud.init(application)
            AgyCloud.setEnabled(on)
        }

        override suspend fun refreshAgyCloudProjects(): Result<Unit> = AgyCloud.refreshProjects().map { }

        override suspend fun createAgyCloudProject(name: String, repoIds: List<String>): Result<String> {
            val available = if (repoIds.isNotEmpty()) AgyCloud.githubRepos().getOrNull().orEmpty() else emptyList()
            val selected: List<RemoteResource> = available.filter { it.resource_id in repoIds }
            return AgyCloud.createProject(name, selected)
        }

        override suspend fun renameAgyCloudProject(id: String, name: String): Result<Unit> = AgyCloud.rename(id, name)
        override suspend fun deleteAgyCloudProject(id: String): Result<Unit> = AgyCloud.deleteProject(id)
        override suspend fun getAgyCloudConnectUrl(pluginId: String): Result<String> = AgyCloud.connectUrl(pluginId)
        override suspend fun disconnectAgyCloudPlugin(pluginId: String): Result<Unit> {
            val plugin = AgyCloud.plugins().getOrNull()?.firstOrNull { it.id == pluginId }
                ?: return Result.failure(Exception("Plugin not found: $pluginId"))
            return AgyCloud.disconnectPlugin(plugin)
        }

        override suspend fun getAgyVoiceState(): AgyVoiceState {
            AgyVoicePreferences.init(application)
            val canDraw = runCatching { Settings.canDrawOverlays(application) }.getOrDefault(false)
            return AgyVoiceState(
                voice = AgyVoicePreferences.voice.value,
                voices = AgyVoicePreferences.voices.map { it.name to it.tone },
                speed = AgyVoicePreferences.speed.value,
                speeds = AgyVoicePreferences.speeds,
                language = AgyVoicePreferences.language.value,
                languages = AgyVoicePreferences.languages,
                speaker = AgyVoicePreferences.speaker.value,
                captions = AgyVoicePreferences.captions.value,
                bubble = AgyVoicePreferences.bubble.value,
                canDrawOverlays = canDraw
            )
        }

        override suspend fun setAgyVoiceName(name: String) = AgyVoicePreferences.setVoice(name)
        override suspend fun setAgyVoiceSpeed(speed: Double) = AgyVoicePreferences.setSpeed(speed)
        override suspend fun setAgyVoiceLanguage(tag: String) = AgyVoicePreferences.setLanguage(tag)
        override suspend fun setAgyVoiceSpeaker(on: Boolean) = AgyVoicePreferences.setSpeaker(on)
        override suspend fun setAgyVoiceCaptions(on: Boolean) = AgyVoicePreferences.setCaptions(on)
        override suspend fun setAgyVoiceBubble(on: Boolean) = AgyVoicePreferences.setBubble(on)

        // ---- OPENCODE

        override suspend fun getOpenCodeOverview(): OpenCodeOverview {
            val b = vm().openCodeBackend
            val st = b.state.value
            val customCount = b.client.customProviders().getOrNull()?.size ?: 0
            val mcpCount = b.client.mcpList().getOrNull()?.size ?: 0
            return OpenCodeOverview(
                stateLabel = st.label,
                version = b.status.value?.version,
                ready = st == OpenCodeState.READY,
                permissionMode = b.prefs.permissionMode.value,
                connectedCount = b.connectedProviders.value.size,
                customEndpointsCount = customCount,
                mcpCount = mcpCount
            )
        }

        override suspend fun getOpenCodeServerCli(): CliSnapshot {
            val b = vm().openCodeBackend
            val st = b.state.value
            val status = b.status.value
            val job = b.cliJob.value
            val cliState = when (st) {
                OpenCodeState.CHECKING -> "checking"
                OpenCodeState.READY -> "installed"
                OpenCodeState.NOT_INSTALLED -> "missing"
                else -> "error"
            }
            return CliSnapshot(
                state = cliState,
                version = status?.version,
                path = status?.binary,
                message = status?.error ?: st.label.takeIf { cliState != "installed" },
                job = job?.let { CliJobSnapshot(it.kind, it.running, it.exit_code, it.log) }
            )
        }

        override suspend fun refreshOpenCodeStatus() {
            val b = vm().openCodeBackend
            b.refreshCliJob()
            b.refreshStatus(showProgress = false)
        }

        override suspend fun startOpenCodeCliJob(action: String) = vm().openCodeBackend.startCliJob(action)

        override suspend fun restartOpenCodeServer(): Result<Unit> {
            val b = vm().openCodeBackend
            val res = withTimeoutOrNull(45_000L) {
                suspendCancellableCoroutine<Result<Unit>> { cont ->
                    b.restartServer { err ->
                        cont.resumeIfActive(if (err == null) Result.success(Unit) else Result.failure(Exception(err)))
                    }
                }
            }
            return res ?: Result.failure(Exception("OpenCode restart timed out"))
        }

        override suspend fun getOpenCodePermissionMode(): String = vm().openCodeBackend.prefs.permissionMode.value
        override suspend fun setOpenCodePermissionMode(mode: String) = vm().openCodeBackend.setPermissionMode(mode)
        override suspend fun getOpenCodeDefaultAgent(): String = vm().openCodeBackend.prefs.agent.value
        override suspend fun setOpenCodeDefaultAgent(agent: String) = vm().openCodeBackend.prefs.setAgent(agent)
        override suspend fun getOpenCodeAgents(): List<Pair<String, String>> = vm().openCodeBackend.agents.value.map { it.id to it.name }

        override suspend fun getOpenCodeIntegrations(): Result<List<OpenCodeIntegrationView>> =
            vm().openCodeBackend.client.integrations().map { list ->
                list.map { integ ->
                    OpenCodeIntegrationView(
                        id = integ.id,
                        name = integ.name,
                        connected = integ.connected,
                        connectionLabels = integ.connections.map { it.id to it.label },
                        supportsKey = integ.methods.any { it.isKey },
                        supportsOAuth = integ.methods.any { it.isOAuth },
                        supportsExternal = integ.methods.any { it.isExternal },
                        externalMethodId = integ.methods.firstOrNull { it.isExternal }?.id,
                        oauthMethodId = integ.methods.firstOrNull { it.isOAuth }?.id
                    )
                }
            }

        override suspend fun getOpenCodeCustomEndpoints(): Result<List<OpenCodeCustomEndpointView>> =
            vm().openCodeBackend.client.customProviders().map { list ->
                list.map { p ->
                    OpenCodeCustomEndpointView(
                        id = p.id,
                        name = p.name,
                        kind = p.kind,
                        baseUrl = p.base_url,
                        hasApiKey = p.has_api_key,
                        apiKeyHint = p.api_key_hint,
                        modelsCsv = p.models.joinToString(", ") { it.id },
                        modelCount = p.models.size
                    )
                }
            }

        override suspend fun getOpenCodeModels(): List<OpenCodeModelView> {
            val b = vm().openCodeBackend
            val hiddenModels = b.hiddenModels.value
            return b.allModels.value.map { m ->
                OpenCodeModelView(
                    id = m.id,
                    name = m.displayName,
                    providerId = b.providerOf(m.id),
                    providerName = m.baseName.ifBlank { b.providerOf(m.id) },
                    detail = m.description.takeIf { it.isNotBlank() },
                    enabled = m.id !in hiddenModels
                )
            }
        }

        override suspend fun getOpenCodeHiddenProviders(): Set<String> = vm().openCodeBackend.hiddenProviders.value
        override suspend fun setOpenCodeProviderEnabled(providerId: String, enabled: Boolean) = vm().openCodeBackend.setProviderEnabled(providerId, enabled)
        override suspend fun setOpenCodeModelEnabled(modelId: String, enabled: Boolean) = vm().openCodeBackend.setModelEnabled(modelId, enabled)
        override suspend fun setOpenCodeProviderModelsEnabled(providerId: String, enabled: Boolean) = vm().openCodeBackend.setProviderModelsEnabled(providerId, enabled)

        override suspend fun connectOpenCodeKey(integrationId: String, key: String): Result<Unit> =
            vm().openCodeBackend.client.connectKey(integrationId, key).also { if (it.isSuccess) vm().openCodeBackend.refreshModels() }

        override suspend fun connectOpenCodeExternal(integrationId: String, methodId: String): Result<Unit> =
            vm().openCodeBackend.client.connectExternal(integrationId, methodId, emptyMap()).also { if (it.isSuccess) vm().openCodeBackend.refreshModels() }

        override suspend fun startOpenCodeOAuth(integrationId: String, methodId: String): Result<Pair<String, String?>> =
            vm().openCodeBackend.client.startOAuth(integrationId, methodId, emptyMap()).map { it.url to it.userCode }

        override suspend fun removeOpenCodeCredential(credentialId: String): Result<Unit> =
            vm().openCodeBackend.client.removeCredential(credentialId).also { if (it.isSuccess) vm().openCodeBackend.refreshModels() }

        override suspend fun activateOpenCodeCredential(credentialId: String): Result<Unit> =
            vm().openCodeBackend.client.activateCredential(credentialId).also { if (it.isSuccess) vm().openCodeBackend.refreshModels() }

        override suspend fun saveOpenCodeCustomEndpoint(
            id: String,
            name: String,
            kind: String,
            baseUrl: String,
            apiKey: String?,
            modelsCsv: String
        ): Result<Unit> {
            val models = modelsCsv.split(',').map { it.trim() }.filter { it.isNotEmpty() }.distinct().map { OpenCodeCustomModel(id = it) }
            val provider = OpenCodeCustomProvider(
                id = id,
                name = name,
                kind = kind,
                base_url = baseUrl,
                api_key = apiKey,
                models = models
            )
            return vm().openCodeBackend.client.saveCustomProvider(provider).map {
                vm().openCodeBackend.refreshModels()
            }
        }

        override suspend fun deleteOpenCodeCustomEndpoint(id: String): Result<Unit> =
            vm().openCodeBackend.client.deleteCustomProvider(id).also { if (it.isSuccess) vm().openCodeBackend.refreshModels() }

        override suspend fun getOpenCodeMcpServers(): Result<List<McpServerView>> =
            vm().openCodeBackend.client.mcpList().map { list ->
                list.map { srv ->
                    val cfg = srv.config
                    val remote = cfg?.str("type") != "local"
                    val url = cfg?.str("url").orEmpty()
                    val headers = cfg?.o("headers")?.entries?.joinToString("\n") { "${it.key}: ${(it.value as? JsonPrimitive)?.content.orEmpty()}" }.orEmpty()
                    val cmd = cfg?.a("command")?.joinToString(" ") { (it as? JsonPrimitive)?.content.orEmpty() }.orEmpty()
                    val env = cfg?.o("environment")?.entries?.joinToString("\n") { "${it.key}=${(it.value as? JsonPrimitive)?.content.orEmpty()}" }.orEmpty()
                    McpServerView(
                        name = srv.name,
                        saved = srv.saved,
                        remote = remote,
                        url = url,
                        headersText = headers,
                        commandText = cmd,
                        envText = env,
                        status = srv.status,
                        error = srv.error,
                        enabled = srv.status != "disabled"
                    )
                }
            }

        override suspend fun setOpenCodeMcpEnabled(name: String, enabled: Boolean): Result<Unit> =
            vm().openCodeBackend.client.setMcpEnabled(name, enabled)

        override suspend fun addOpenCodeRemoteMcp(name: String, url: String, headers: Map<String, String>): Result<Unit> =
            vm().openCodeBackend.client.addRemoteMcp(name, url, headers)

        override suspend fun addOpenCodeLocalMcp(name: String, command: List<String>, env: Map<String, String>): Result<Unit> =
            vm().openCodeBackend.client.addLocalMcp(name, command, env)

        override suspend fun removeOpenCodeMcp(name: String): Result<Unit> =
            vm().openCodeBackend.client.removeMcp(name)

        // ---- CODEX

        override suspend fun getCodexOverview(): CodexOverview {
            val b = vm().codexBackend
            val acc = b.account.value
            val accountSummary = acc?.plan?.replaceFirstChar { it.uppercase() }?.let { "$it plan" } ?: if (acc != null) "Signed in" else null
            val mcpCount = b.mcpServerNames().getOrNull()?.size ?: 0
            return CodexOverview(
                stateLabel = b.state.value.label,
                accountSummary = accountSummary,
                usagePercent = b.rateLimits.value?.primary?.usedPercent?.toInt(),
                providersCount = b.providers.value.size,
                permissionMode = b.prefs.permissionMode.value,
                mcpCount = mcpCount
            )
        }

        override suspend fun getCodexAccountView(): CodexAccountView {
            val b = vm().codexBackend
            val st = b.state.value
            val status = b.status.value
            val job = b.cliJob.value
            val acc = b.account.value
            val login = b.login.value
            val cliState = when (st) {
                CodexState.CHECKING -> "checking"
                CodexState.NOT_INSTALLED -> "missing"
                CodexState.READY, CodexState.SIGNED_OUT -> "installed"
                else -> "error"
            }
            return CodexAccountView(
                cli = CliSnapshot(
                    state = cliState,
                    version = status?.version,
                    path = status?.binary,
                    message = status?.error ?: st.label.takeIf { cliState != "installed" },
                    job = job?.let { CliJobSnapshot(it.kind, it.running, it.exit_code, it.log) }
                ),
                stateLabel = st.label,
                signedOut = st == CodexState.SIGNED_OUT,
                email = acc?.email,
                plan = acc?.plan,
                loginUrl = login?.url,
                loginCode = login?.code
            )
        }

        override suspend fun refreshCodexStatus() {
            val b = vm().codexBackend
            b.refreshCliJob()
            b.refreshStatus(showProgress = false)
        }

        override suspend fun startCodexCliJob(action: String) = vm().codexBackend.startCliJob(action)

        override suspend fun restartCodexServer(): Result<Unit> {
            val b = vm().codexBackend
            val res = withTimeoutOrNull(45_000L) {
                suspendCancellableCoroutine<Result<Unit>> { cont ->
                    b.restartServer { err ->
                        cont.resumeIfActive(if (err == null) Result.success(Unit) else Result.failure(Exception(err)))
                    }
                }
            }
            return res ?: Result.failure(Exception("Codex restart timed out"))
        }

        override suspend fun startCodexLogin(deviceCode: Boolean): String? {
            val b = vm().codexBackend
            b.startLogin(deviceCode)
            return b.login.value?.url
        }

        override suspend fun cancelCodexLogin() = vm().codexBackend.cancelLogin()
        override suspend fun logoutCodex() {
            val b = vm().codexBackend
            b.client.rpc("account/logout").onSuccess { b.refreshAccount() }
        }

        override suspend fun getCodexUsage(): CodexUsageView {
            val b = vm().codexBackend
            val lim = b.rateLimits.value
            return CodexUsageView(
                plan = lim?.plan ?: b.account.value?.plan,
                ready = b.state.value == CodexState.READY,
                primary = lim?.primary?.let { CodexUsageWindowView(it.usedPercent, it.windowMinutes, it.resetsAt) },
                secondary = lim?.secondary?.let { CodexUsageWindowView(it.usedPercent, it.windowMinutes, it.resetsAt) }
            )
        }

        override suspend fun refreshCodexRateLimits() = vm().codexBackend.refreshRateLimits()

        override suspend fun getCodexProviders(): List<CodexCustomProviderView> {
            val b = vm().codexBackend
            b.refreshProviders()
            return b.providers.value.map { p ->
                CodexCustomProviderView(
                    id = p.id,
                    name = p.name,
                    baseUrl = p.base_url,
                    hasApiKey = !p.api_key_hint.isNullOrBlank(),
                    apiKeyHint = p.api_key_hint,
                    envKey = p.env_key,
                    modelsCsv = p.models.joinToString(", ") { it.id },
                    modelCount = p.models.size,
                    firstModelId = p.models.firstOrNull()?.id.orEmpty()
                )
            }
        }

        override suspend fun saveCodexProvider(
            id: String,
            name: String,
            baseUrl: String,
            apiKey: String?,
            envKey: String,
            modelsCsv: String
        ): Result<Unit> {
            val b = vm().codexBackend
            val existing = b.providers.value.firstOrNull { it.id == id }
            val models = modelsCsv.split(',').map { it.trim() }.filter { it.isNotEmpty() }.distinct().map { mid ->
                existing?.models?.firstOrNull { it.id == mid } ?: CodexProviderModel(id = mid)
            }
            val provider = (existing ?: CodexProvider()).copy(
                id = id,
                name = name,
                base_url = baseUrl,
                api_key = apiKey,
                env_key = envKey,
                models = models
            )
            val res = withTimeoutOrNull(30_000L) {
                suspendCancellableCoroutine<Result<Unit>> { cont ->
                    b.saveProvider(provider) { err ->
                        cont.resumeIfActive(if (err == null) Result.success(Unit) else Result.failure(Exception(err)))
                    }
                }
            }
            return res ?: Result.failure(Exception("Saving Codex provider timed out"))
        }

        override suspend fun testCodexProvider(id: String): Result<String> {
            val b = vm().codexBackend
            val provider = b.providers.value.firstOrNull { it.id == id }
                ?: return Result.failure(Exception("Provider not found"))
            val model = provider.models.firstOrNull()?.id.orEmpty()
            val res = withTimeoutOrNull(30_000L) {
                suspendCancellableCoroutine<CodexProviderTestResult> { cont ->
                    b.testProvider(provider, model) { r -> cont.resumeIfActive(r) }
                }
            } ?: return Result.failure(Exception("Provider test timed out"))
            return if (res.ok) Result.success("OK (${res.latency_ms} ms) — ${res.reply.take(80)}")
            else Result.failure(Exception(res.error.ifBlank { "Test failed (HTTP ${res.status})" }))
        }

        override suspend fun deleteCodexProvider(id: String): Result<Unit> {
            val b = vm().codexBackend
            val res = withTimeoutOrNull(30_000L) {
                suspendCancellableCoroutine<Result<Unit>> { cont ->
                    b.deleteProvider(id) { err ->
                        cont.resumeIfActive(if (err == null) Result.success(Unit) else Result.failure(Exception(err)))
                    }
                }
            }
            return res ?: Result.failure(Exception("Deleting Codex provider timed out"))
        }

        override suspend fun getCodexPermissionMode(): String = vm().codexBackend.prefs.permissionMode.value
        override suspend fun setCodexPermissionMode(mode: String) = vm().codexBackend.setPermissionMode(mode)

        override suspend fun getCodexMcpServers(): Result<List<McpServerView>> =
            vm().codexBackend.mcpList().map { list ->
                list.map { srv ->
                    val c = srv.config
                    val remote = c.str("url") != null
                    val url = c.str("url").orEmpty()
                    val headers = c.o("http_headers")?.entries?.joinToString("\n") { "${it.key}: ${(it.value as? JsonPrimitive)?.content.orEmpty()}" }.orEmpty()
                    val cmd = (listOfNotNull(c.str("command")) + c.a("args").orEmpty().map { (it as? JsonPrimitive)?.content.orEmpty() }).joinToString(" ")
                    val env = c.o("env")?.entries?.joinToString("\n") { "${it.key}=${(it.value as? JsonPrimitive)?.content.orEmpty()}" }.orEmpty()
                    McpServerView(
                        name = srv.name,
                        saved = true,
                        remote = remote,
                        url = url,
                        headersText = headers,
                        commandText = cmd,
                        envText = env,
                        status = srv.status,
                        error = srv.error,
                        enabled = srv.status != "disabled",
                        toolCount = srv.toolCount
                    )
                }
            }

        override suspend fun setCodexMcpEnabled(name: String, enabled: Boolean): Result<Unit> =
            vm().codexBackend.setMcpEnabled(name, enabled)

        override suspend fun addCodexRemoteMcp(name: String, url: String, headers: Map<String, String>): Result<Unit> =
            vm().codexBackend.addRemoteMcp(name, url, headers)

        override suspend fun addCodexLocalMcp(name: String, command: List<String>, env: Map<String, String>): Result<Unit> =
            vm().codexBackend.addLocalMcp(name, command, env)

        override suspend fun removeCodexMcp(name: String): Result<Unit> =
            vm().codexBackend.removeMcp(name)

        override suspend fun listCodexPlugins(): CodexPluginsList {
            val res = vm().codexBackend.client.rpc("plugin/list", buildJsonObject { }, timeoutMs = 90_000)
            return res.fold(
                onSuccess = { el ->
                    val o = el as? JsonObject ?: return CodexPluginsList(emptyList(), emptyList(), null)
                    val plugins = o.a("marketplaces").orEmpty().flatMap { m ->
                        val mo = m as? JsonObject ?: return@flatMap emptyList()
                        val mName = mo.str("name") ?: return@flatMap emptyList()
                        val mPath = mo.str("path")
                        mo.a("plugins").orEmpty().mapNotNull { p ->
                            val po = p as? JsonObject ?: return@mapNotNull null
                            val pName = po.str("name") ?: return@mapNotNull null
                            val ui = po.o("interface")
                            CodexPluginView(
                                id = po.str("id") ?: "$pName@$mName",
                                name = pName,
                                title = ui.str("displayName") ?: pName,
                                description = ui.str("shortDescription") ?: ui.str("longDescription") ?: "",
                                version = po.str("localVersion") ?: po.str("version"),
                                installed = po.bool("installed") == true,
                                enabled = po.bool("enabled") != false,
                                marketplace = mName,
                                marketplacePath = mPath
                            )
                        }
                    }.distinctBy { it.id }
                    val errs = o.a("marketplaceLoadErrors").orEmpty().mapNotNull { (it as? JsonObject)?.str("message") }
                    CodexPluginsList(plugins, errs, null)
                },
                onFailure = { e -> CodexPluginsList(emptyList(), emptyList(), e.message ?: "Could not load plugins") }
            )
        }

        override suspend fun installCodexPlugin(name: String, marketplace: String, marketplacePath: String?): Result<String> {
            val b = vm().codexBackend
            return b.client.rpc(
                "plugin/install",
                buildJsonObject {
                    put("pluginName", name)
                    if (marketplacePath != null) put("marketplacePath", marketplacePath)
                    else put("remoteMarketplaceName", marketplace)
                },
                timeoutMs = 300_000
            ).map {
                b.refreshSkills()
                "Installed $name"
            }
        }

        override suspend fun uninstallCodexPlugin(pluginId: String): Result<Unit> {
            val b = vm().codexBackend
            return b.client.rpc("plugin/uninstall", buildJsonObject { put("pluginId", pluginId) }, timeoutMs = 300_000)
                .map { b.refreshSkills() }
        }

        override suspend fun setCodexPluginEnabled(pluginId: String, enabled: Boolean): Result<Unit> =
            vm().codexBackend.setPluginEnabled(pluginId, enabled).also { if (it.isSuccess) vm().codexBackend.refreshSkills() }

        override suspend fun addCodexMarketplace(source: String): Result<String> =
            vm().codexBackend.client.rpc("marketplace/add", buildJsonObject { put("source", source) }, timeoutMs = 300_000)
                .map { res ->
                    val o = res as? JsonObject
                    val name = o.str("marketplaceName") ?: source
                    if (o.bool("alreadyAdded") == true) "$name was already added" else "Added marketplace $name"
                }

        // ---- Shared MCP & Skills

        override suspend fun getMcpPresetContext(): McpPresetContext {
            val key = runCatching { LocalServerAuth.key(application) }.getOrDefault("")
            val headersText = if (key.isNotBlank()) "X-Device-Id: $key" else ""
            val plugins = runCatching {
                BrowserExtensionManager.instance.extensions.filter { it.isEnabled }.map { it.id to it.name }
            }.getOrDefault(emptyList())
            return McpPresetContext(
                deviceHeadersText = headersText,
                bridgePort = AndroidLocalBridgeServer.DEFAULT_PORT,
                netcapOn = NetcapFeature.active.value,
                plugins = plugins
            )
        }

        override suspend fun listSkills(agent: AgentKind): Result<List<SkillView>> =
            AgentSkillsClient.list(agent).map { resp ->
                resp.skills.map { SkillView(it.id, it.name, it.description, it.enabled, it.source != null) }
            }

        override suspend fun installSkillsFromRepo(agent: AgentKind, repo: String): Result<String> =
            AgentSkillsClient.install(agent, repo, emptyList(), replace = false).map { r ->
                "Installed ${r.installed.size} skill(s)"
            }

        override suspend fun updateSkill(agent: AgentKind, id: String): Result<Unit> = AgentSkillsClient.update(agent, id)
        override suspend fun removeSkill(agent: AgentKind, id: String): Result<Unit> = AgentSkillsClient.remove(agent, id)
        override suspend fun setSkillEnabled(agent: AgentKind, id: String, enabled: Boolean): Result<Unit> =
            AgentSkillsClient.setEnabled(agent, id, enabled)

        // ---- JARVIS

        override suspend fun getJarvisState(): JarvisStateSnapshot {
            JarvisPreferences.init(application)
            val P = JarvisPreferences
            val vm = vmOrNull()
            val agentKind = P.agentKind
            val models = when (agentKind) {
                AgentKind.CLAUDE -> vm?.claudeBackend?.availableModels?.value
                AgentKind.OPENCODE -> vm?.openCodeBackend?.availableModels?.value
                AgentKind.CODEX -> vm?.codexBackend?.availableModels?.value
                AgentKind.DSH -> vm?.dshBackend?.availableModels?.value
                AgentKind.AGY -> vm?.agyBackend?.enabledModels?.value
                else -> emptyList()
            }.orEmpty().map { it.id to it.displayName.ifBlank { it.id } }

            val mcpName = AndroidLocalBridgeServer.JARVIS_MCP_NAME
            var mcpAdded = false
            var mcpStatus: String? = null
            var claudeRuleAllowed = false
            var skillInstalled: Boolean? = null

            if (P.enabled.value && agentKind != null && vm != null) {
                when (agentKind) {
                    AgentKind.CLAUDE -> {
                        val srv = vm.claudeConfig.mcpServers.value.firstOrNull { it.name == mcpName }
                        mcpAdded = srv != null
                        mcpStatus = srv?.status
                        claudeRuleAllowed = vm.claudeConfig.rules("allow").contains("mcp__$mcpName")
                    }
                    AgentKind.OPENCODE -> {
                        val names = vm.openCodeBackend.client.mcpServers().getOrNull().orEmpty()
                        mcpAdded = mcpName in names
                    }
                    AgentKind.CODEX -> {
                        val names = vm.codexBackend.mcpServerNames().getOrNull().orEmpty()
                        mcpAdded = mcpName in names
                    }
                    AgentKind.DSH -> {
                        val cfg = vm.dshBackend.settings.config.value
                        mcpAdded = cfg?.mcp?.any { it.name == mcpName && !it.disabled } == true
                    }
                    AgentKind.AGY -> {
                        val srv = vm.mcpServers.value.firstOrNull { it.name == mcpName }
                        mcpAdded = srv != null
                        mcpStatus = srv?.status
                    }
                    AgentKind.LOCAL -> Unit
                    AgentKind.OPENHANDS -> Unit
                }
                skillInstalled = runCatching { JarvisSkill.isInstalled(agentKind) }.getOrNull()
            }

            val deviceVoices = if (P.ttsEngine.value == "android") {
                runCatching {
                    JarvisVoice.deviceVoiceInfos().map {
                        DeviceVoiceOption(it.name, it.localeTag, it.localeDisplayName, it.voiceVariant)
                    }
                }.getOrDefault(emptyList())
            } else emptyList()

            val hasMic = runCatching { JarvisController.hasMic() }.getOrDefault(false)
            val canDraw = runCatching { Settings.canDrawOverlays(application) }.getOrDefault(false)

            return JarvisStateSnapshot(
                attached = JarvisController.isAttached,
                enabled = P.enabled.value,
                voiceAssistant = P.voiceAssistant.value,
                jarvisInAll = P.jarvisInAll.value,
                agent = P.agent.value,
                modelId = P.modelId.value,
                availableModels = models,
                enabledAgents = vm?.enabledAgents?.value ?: AgentPreferences.enabledSync(application),
                persona = P.persona.value,
                aboutUser = P.aboutUser.value,
                mcpAdded = mcpAdded,
                mcpStatus = mcpStatus,
                claudeRuleAllowed = claudeRuleAllowed,
                hasMic = hasMic,
                skillInstalled = skillInstalled,
                hotword = P.hotword.value,
                wakePhrase = P.wakePhrase.value,
                wakeMatch = P.wakeMatch.value,
                handsFree = P.handsFree.value,
                headsetButton = P.headsetButton.value,
                autoSend = P.autoSend.value,
                sendMode = P.sendMode.value,
                silenceMs = P.silenceMs.value,
                answerSend = P.answerSend.value,
                sendPhrasesOn = P.sendPhrasesOn.value,
                sendPhrases = P.sendPhrases.value,
                cancelPhrasesOn = P.cancelPhrasesOn.value,
                cancelPhrases = P.cancelPhrases.value,
                listenAfter = P.listenAfter.value,
                followUpSeconds = P.followUpSeconds.value,
                maxListenSeconds = P.maxListenSeconds.value,
                sideTalk = P.sideTalk.value,
                busyBehavior = P.busyBehavior.value,
                earcons = P.earcons.value,
                sttEngine = P.sttEngine.value,
                sttLanguage = P.sttLanguage.value,
                cmdStop = P.cmdStop.value,
                cmdBye = P.cmdBye.value,
                cmdRepeat = P.cmdRepeat.value,
                cmdSlower = P.cmdSlower.value,
                cmdFaster = P.cmdFaster.value,
                cmdQuietOn = P.cmdQuietOn.value,
                cmdQuietOff = P.cmdQuietOff.value,
                cmdNewSession = P.cmdNewSession.value,
                interruptPhrases = P.interruptPhrases.value,
                quietMode = P.quietMode.value,
                ttsEngine = P.ttsEngine.value,
                ttsLanguage = P.ttsLanguage.value,
                ttsVoice = P.ttsVoice.value,
                hasTtsApiKey = P.ttsApiKey.value.isNotBlank(),
                ttsBaseUrl = P.ttsBaseUrl.value,
                ttsModel = P.ttsModel.value,
                ttsRate = P.ttsRate.value,
                ttsPitch = P.ttsPitch.value,
                speakProgress = P.speakProgress.value,
                deviceVoices = deviceVoices,
                eventRouting = P.eventRouting.value,
                taskApprovals = P.taskApprovals.value,
                stallMinutes = P.stallMinutes.value,
                announceDone = P.announceDone.value,
                announceOffscreenOnly = P.announceOffscreenOnly.value,
                announceSummary = P.announceSummary.value,
                announceUsageLow = P.announceUsageLow.value,
                managerSpeakDefault = P.managerSpeakDefault.value,
                waitGuard = P.waitGuard.value,
                eventBatchMs = P.eventBatchMs.value,
                autopilotMaxNudges = P.autopilotMaxNudges.value,
                permissionPolicy = P.permissionPolicy.value,
                allowSettingChanges = P.allowSettingChanges.value,
                keepScreenOn = P.keepScreenOn.value,
                allowAgentWhenLocked = P.allowAgentWhenLocked.value,
                orbSize = P.orbSize.value,
                orbStyle = P.orbStyle.value,
                floating = P.floating.value,
                canDrawOverlays = canDraw,
                haptics = P.haptics.value,
                showActivity = P.showActivity.value,
                showTranscript = P.showTranscript.value,
                avatarEnabled = P.avatarEnabled.value,
                avatarScale = P.avatarScale.value,
                contextInPrompt = P.contextInPrompt.value,
                rotateIdleMinutes = P.rotateIdleMinutes.value,
                rotateMaxMessages = P.rotateMaxMessages.value,
                carryOver = P.carryOver.value,
                currentChatMessages = P.currentChatMessages.value,
                memory = P.memory.value,
                inChatEnabled = P.inChatEnabled.value,
                inChatTrigger = P.inChatTrigger.value,
                inChatAgent = P.inChatAgent.value,
                inChatSpeak = P.inChatSpeak.value,
                inChatBusy = P.inChatBusy.value
            )
        }

        override fun setJarvisEnabled(on: Boolean) {
            JarvisPreferences.init(application)
            if (JarvisController.isAttached) JarvisController.setEnabled(on) else JarvisPreferences.enabled.set(on)
        }

        override fun setJarvisVoiceAssistant(on: Boolean) {
            JarvisPreferences.init(application)
            if (JarvisController.isAttached) JarvisController.setVoiceAssistant(on) else JarvisPreferences.voiceAssistant.set(on)
        }

        override fun setJarvisInAll(mode: String) = JarvisPreferences.jarvisInAll.set(mode)
        override fun setJarvisAgent(agent: String) = JarvisPreferences.agent.set(agent)
        override fun setJarvisModelId(modelId: String) = JarvisPreferences.modelId.set(modelId)
        override fun setJarvisPersona(persona: String) = JarvisPreferences.persona.set(persona)
        override fun setJarvisAboutUser(about: String) = JarvisPreferences.aboutUser.set(about)

        override suspend fun addJarvisMcp(agent: AgentKind): Result<String> {
            val vm = vm()
            val key = LocalServerAuth.key(application)
            val headers = if (key.isNotBlank()) mapOf("X-Device-Id" to key) else emptyMap()
            val url = "http://127.0.0.1:${AndroidLocalBridgeServer.DEFAULT_PORT}/jarvis"
            val name = AndroidLocalBridgeServer.JARVIS_MCP_NAME
            return when (agent) {
                AgentKind.CLAUDE -> {
                    vm.claudeConfig.addMcp(ClaudeMcpAddRequest(name = name, transport = "http", url = url, headers = headers), null)
                    Result.success("Added Jarvis MCP to Claude Code")
                }
                AgentKind.OPENCODE -> vm.openCodeBackend.client.addRemoteMcp(name, url, headers).map { "Added Jarvis MCP to OpenCode" }
                AgentKind.CODEX -> vm.codexBackend.addRemoteMcp(name, url, headers).map { "Added Jarvis MCP to Codex" }
                AgentKind.DSH -> {
                    val cfg = vm.dshBackend.settings.config.value ?: vm.dshBackend.settings.load()
                        ?: return Result.failure(Exception("Could not load DeepSeek Harness config"))
                    val server = DshMcpServer(name = name, transport = "streamable-http", url = url, headers = headers)
                    val res = withTimeoutOrNull(30_000L) {
                        suspendCancellableCoroutine<Result<String>> { cont ->
                            vm.dshBackend.settings.saveMcp(cfg.mcp.filter { it.name != name } + server) { err ->
                                cont.resumeIfActive(if (err == null) Result.success("Added Jarvis MCP to DeepSeek Harness") else Result.failure(Exception(err)))
                            }
                        }
                    }
                    res ?: Result.failure(Exception("Saving DSH MCP timed out"))
                }
                AgentKind.AGY -> {
                    vm.saveMcpServer(McpServerSpec(serverName = name, serverUrl = url, headers = headers))
                    Result.success("Added Jarvis MCP to Antigravity")
                }
                AgentKind.LOCAL -> Result.failure(Exception("On-device chat does not support MCP"))
                AgentKind.OPENHANDS -> Result.failure(Exception("OpenHands takes MCP servers from its own config file"))
            }
        }

        override suspend fun allowJarvisClaudeTools(): Result<Unit> = runCatching {
            vm().claudeConfig.addRule("allow", "mcp__${AndroidLocalBridgeServer.JARVIS_MCP_NAME}")
        }

        override suspend fun installJarvisSkill(agent: AgentKind): Result<String> = JarvisSkill.install(agent)

        override fun setJarvisHotword(hotword: String) = JarvisPreferences.hotword.set(hotword)
        override fun setJarvisWakePhrase(phrase: String) = JarvisPreferences.wakePhrase.set(phrase)
        override fun setJarvisWakeMatch(match: String) = JarvisPreferences.wakeMatch.set(match)
        override fun setJarvisHandsFree(on: Boolean) {
            if (JarvisController.isAttached) JarvisController.setHandsFree(on) else JarvisPreferences.handsFree.set(on)
        }
        override fun setJarvisHeadsetButton(on: Boolean) = JarvisPreferences.headsetButton.set(on)
        override fun setJarvisAutoSend(on: Boolean) = JarvisPreferences.autoSend.set(on)
        override fun setJarvisSendMode(mode: String) = JarvisPreferences.sendMode.set(mode)
        override fun setJarvisSilenceMs(ms: Int) = JarvisPreferences.silenceMs.set(ms)
        override fun setJarvisAnswerSend(mode: String) = JarvisPreferences.answerSend.set(mode)
        override fun setJarvisSendPhrasesOn(on: Boolean) = JarvisPreferences.sendPhrasesOn.set(on)
        override fun setJarvisSendPhrases(raw: String) = JarvisPreferences.sendPhrases.set(raw)
        override fun setJarvisCancelPhrasesOn(on: Boolean) = JarvisPreferences.cancelPhrasesOn.set(on)
        override fun setJarvisCancelPhrases(raw: String) = JarvisPreferences.cancelPhrases.set(raw)
        override fun setJarvisListenAfter(mode: String) = JarvisPreferences.listenAfter.set(mode)
        override fun setJarvisFollowUpSeconds(sec: Int) = JarvisPreferences.followUpSeconds.set(sec)
        override fun setJarvisMaxListenSeconds(sec: Int) = JarvisPreferences.maxListenSeconds.set(sec)
        override fun setJarvisSideTalk(mode: String) = JarvisPreferences.sideTalk.set(mode)
        override fun setJarvisBusyBehavior(mode: String) = JarvisPreferences.busyBehavior.set(mode)
        override fun setJarvisEarcons(on: Boolean) = JarvisPreferences.earcons.set(on)
        override fun setJarvisSttEngine(engine: String) = JarvisPreferences.sttEngine.set(engine)
        override fun setJarvisSttLanguage(lang: String) = JarvisPreferences.sttLanguage.set(lang)

        override fun setJarvisShortcut(prefId: String, raw: String) {
            when (prefId) {
                "jarvis_cmd_stop" -> JarvisPreferences.cmdStop.set(raw)
                "jarvis_cmd_bye" -> JarvisPreferences.cmdBye.set(raw)
                "jarvis_cmd_repeat" -> JarvisPreferences.cmdRepeat.set(raw)
                "jarvis_cmd_slower" -> JarvisPreferences.cmdSlower.set(raw)
                "jarvis_cmd_faster" -> JarvisPreferences.cmdFaster.set(raw)
                "jarvis_cmd_quiet_on" -> JarvisPreferences.cmdQuietOn.set(raw)
                "jarvis_cmd_quiet_off" -> JarvisPreferences.cmdQuietOff.set(raw)
                "jarvis_cmd_new_session" -> JarvisPreferences.cmdNewSession.set(raw)
                "jarvis_interrupt_phrases" -> JarvisPreferences.interruptPhrases.set(raw)
            }
        }

        override fun setJarvisQuietMode(on: Boolean) = JarvisPreferences.quietMode.set(on)
        override fun setJarvisTtsEngine(engine: String) = JarvisPreferences.ttsEngine.set(engine)
        override fun setJarvisTtsLanguage(lang: String) = JarvisPreferences.ttsLanguage.set(lang)
        override fun setJarvisTtsVoice(voice: String) = JarvisPreferences.ttsVoice.set(voice)
        override fun setJarvisTtsApiKey(key: String) = JarvisPreferences.ttsApiKey.set(key)
        override fun setJarvisTtsBaseUrl(url: String) = JarvisPreferences.ttsBaseUrl.set(url)
        override fun setJarvisTtsModel(model: String) = JarvisPreferences.ttsModel.set(model)
        override fun setJarvisTtsRate(rate: Float) = JarvisPreferences.ttsRate.set(rate)
        override fun setJarvisTtsPitch(pitch: Float) = JarvisPreferences.ttsPitch.set(pitch)
        override suspend fun testJarvisVoice() {
            JarvisVoice.init(application)
            JarvisVoice.speak("Hello, I'm Jarvis. This is how I sound.", wait = false)
        }
        override fun setJarvisSpeakProgress(on: Boolean) = JarvisPreferences.speakProgress.set(on)
        override fun setJarvisEventRouting(routing: String) = JarvisPreferences.eventRouting.set(routing)
        override fun setJarvisTaskApprovals(mode: String) = JarvisPreferences.taskApprovals.set(mode)
        override fun setJarvisStallMinutes(minutes: Int) = JarvisPreferences.stallMinutes.set(minutes)
        override fun setJarvisAnnounceDone(on: Boolean) = JarvisPreferences.announceDone.set(on)
        override fun setJarvisAnnounceOffscreenOnly(on: Boolean) = JarvisPreferences.announceOffscreenOnly.set(on)
        override fun setJarvisAnnounceSummary(on: Boolean) = JarvisPreferences.announceSummary.set(on)
        override fun setJarvisAnnounceUsageLow(on: Boolean) = JarvisPreferences.announceUsageLow.set(on)
        override fun setJarvisManagerSpeakDefault(on: Boolean) = JarvisPreferences.managerSpeakDefault.set(on)
        override fun setJarvisWaitGuard(mode: String) = JarvisPreferences.waitGuard.set(mode)
        override fun setJarvisEventBatchMs(ms: Int) = JarvisPreferences.eventBatchMs.set(ms)
        override fun setJarvisAutopilotMaxNudges(nudges: Int) = JarvisPreferences.autopilotMaxNudges.set(nudges)
        override fun setJarvisPermissionPolicy(policy: String) = JarvisPreferences.permissionPolicy.set(policy)
        override fun setJarvisAllowSettingChanges(on: Boolean) = JarvisPreferences.allowSettingChanges.set(on)
        override fun setJarvisKeepScreenOn(mode: String) = JarvisPreferences.keepScreenOn.set(mode)
        override fun setJarvisAllowAgentWhenLocked(on: Boolean) = JarvisPreferences.allowAgentWhenLocked.set(on)
        override fun setJarvisOrbSize(size: String) = JarvisPreferences.orbSize.set(size)
        override fun setJarvisOrbStyle(style: String) = JarvisPreferences.orbStyle.set(style)
        override fun setJarvisFloating(on: Boolean) {
            JarvisPreferences.floating.set(on)
            if (on) JarvisPreferences.floatingHidden.set(false)
        }
        override fun setJarvisHaptics(on: Boolean) = JarvisPreferences.haptics.set(on)
        override fun setJarvisShowActivity(on: Boolean) = JarvisPreferences.showActivity.set(on)
        override fun setJarvisShowTranscript(on: Boolean) = JarvisPreferences.showTranscript.set(on)
        override fun setJarvisAvatarEnabled(on: Boolean) = JarvisPreferences.avatarEnabled.set(on)
        override fun setJarvisAvatarScale(scale: Float) = JarvisPreferences.avatarScale.set(scale)
        override fun setJarvisContextInPrompt(on: Boolean) = JarvisPreferences.contextInPrompt.set(on)
        override fun setJarvisRotateIdleMinutes(minutes: Int) = JarvisPreferences.rotateIdleMinutes.set(minutes)
        override fun setJarvisRotateMaxMessages(maxMsgs: Int) = JarvisPreferences.rotateMaxMessages.set(maxMsgs)
        override fun setJarvisCarryOver(on: Boolean) = JarvisPreferences.carryOver.set(on)
        override fun newJarvisSession() {
            val carry = JarvisPreferences.carryOver.value
            if (JarvisController.isAttached) JarvisController.newSession(carry = carry)
            else {
                JarvisPreferences.currentChatId.set("")
                JarvisPreferences.currentChatMessages.set(0)
                JarvisPreferences.bootSentFor.set("")
            }
        }
        override fun setJarvisMemory(memory: String) = JarvisPreferences.memory.set(memory)

        override fun setJarvisInChatEnabled(on: Boolean) = JarvisPreferences.inChatEnabled.set(on)
        override fun setJarvisInChatTrigger(trigger: String) = JarvisPreferences.inChatTrigger.set(trigger)
        override fun setJarvisInChatAgent(agent: String) = JarvisPreferences.inChatAgent.set(agent)
        override fun setJarvisInChatSpeak(on: Boolean) = JarvisPreferences.inChatSpeak.set(on)
        override fun setJarvisInChatBusy(mode: String) = JarvisPreferences.inChatBusy.set(mode)

        private fun <T> CancellableContinuation<T>.resumeIfActive(value: T) {
            if (isActive) resume(value)
        }
    }
}
