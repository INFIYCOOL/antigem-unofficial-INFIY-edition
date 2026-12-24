package ai.antigem.data.edition

import android.content.Context
import ai.antigem.data.daemon.IdeApiClient
import ai.antigem.domain.model.AgentKind
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.withContext

/**
 * The agent skills the Aura NextGen edition bundled, installed into each agent's own skills folder
 * (the same folders [ai.antigem.data.jarvis.JarvisSkill] writes to) so any harness can use them.
 */
object EditionSkills {
    data class Skill(val name: String, val assetDir: String, val description: String, val origin: String)

    val ALL = listOf(
        Skill(
            name = "gravitas",
            assetDir = "edition-skills/gravitas",
            description = "Engineering reliability runtime: scoped recon, evidence-backed verification",
            origin = "Aura NextGen"
        ),
        Skill(
            name = "last30days",
            assetDir = "edition-skills/last30days",
            description = "Research the last 30 days across public sources",
            origin = "Aura NextGen"
        ),
    )

    /** Agents that read a skills folder; the on-device chat and OpenHands (plugins only) have none. */
    val AGENTS = AgentKind.entries.filter { it != AgentKind.LOCAL && it != AgentKind.OPENHANDS }

    fun skillDir(agent: AgentKind, name: String): String = when (agent) {
        AgentKind.CLAUDE -> "~/.claude/skills/$name"
        AgentKind.AGY -> "~/.gemini/antigravity/skills/$name"
        AgentKind.OPENCODE -> "~/.config/opencode/skills/$name"
        AgentKind.CODEX -> "~/.codex/skills/$name"
        AgentKind.DSH -> "~/.dsh/skills/$name"
        AgentKind.OPENHANDS, AgentKind.LOCAL -> ""
    }

    /** Installs every bundled skill for [agent] through the IDE bridge. Returns the file count. */
    suspend fun install(context: Context, agent: AgentKind): Result<Int> = withContext(Dispatchers.IO) {
        if (agent == AgentKind.LOCAL) {
            return@withContext Result.failure(IllegalArgumentException("The on-device chat has no skills folder"))
        }
        runCatching {
            var written = 0
            for (skill in ALL) {
                val target = skillDir(agent, skill.name)
                written += copyAssetDir(context, skill.assetDir, target)
            }
            check(written > 0) { "No skill files were written. Is the server running?" }
            written
        }
    }

    /** Installs every bundled skill for every agent that has a skills folder, one agent per coroutine. */
    suspend fun installAll(context: Context): Result<String> = withContext(Dispatchers.IO) {
        val results = coroutineScope {
            AGENTS.map { agent -> async { agent to install(context, agent) } }.awaitAll()
        }
        val done = results.filter { it.second.isSuccess }.map { it.first.name }
        val failed = results.filter { it.second.isFailure }.map { it.first.name }
        when {
            done.isEmpty() -> Result.failure(IllegalStateException("No agent received the skills. Is the server running?"))
            failed.isEmpty() -> Result.success("Installed for ${done.joinToString(", ")}")
            else -> Result.success("Installed for ${done.joinToString(", ")}; failed: ${failed.joinToString(", ")}")
        }
    }

    private suspend fun copyAssetDir(context: Context, assetPath: String, targetDir: String): Int {
        val children = context.assets.list(assetPath).orEmpty()
        var written = 0
        for (child in children) {
            val childAsset = "$assetPath/$child"
            val childTarget = "$targetDir/$child"
            if (context.assets.list(childAsset).orEmpty().isNotEmpty()) {
                written += copyAssetDir(context, childAsset, childTarget)
                continue
            }
            val text = context.assets.open(childAsset).bufferedReader().use { it.readText() }
            IdeApiClient.createDirectory(targetDir)
            check(IdeApiClient.saveFile(childTarget, text, force = true)) { "The IDE bridge could not write $childTarget" }
            written++
        }
        return written
    }
}
