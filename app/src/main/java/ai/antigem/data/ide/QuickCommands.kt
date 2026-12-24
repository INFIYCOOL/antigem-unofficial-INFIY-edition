package ai.antigem.data.ide

import java.security.MessageDigest
import java.util.UUID
import kotlinx.serialization.Serializable

@Serializable
internal enum class QuickIcon { Git, Server, Key, Android, Terminal, Folder, Code, Build, Cloud, Star }

@Serializable
internal data class QuickCategory(
    val id: String = UUID.randomUUID().toString(),
    val name: String,
    val icon: QuickIcon,
    val shortcut: String = QuickAliases.defaultFor(id)
) {
    companion object {
        // An empty name on a built-in category follows the current app language.
        val additions = listOf(
            QuickCategory("files", "", QuickIcon.Folder), QuickCategory("qnap", "", QuickIcon.Server),
            QuickCategory("docker", "", QuickIcon.Cloud)
        )
        val codex = listOf(
            QuickCategory("codex", "", QuickIcon.Code), QuickCategory("codex-chat", "", QuickIcon.Star)
        )
        val openhands = listOf(QuickCategory("openhands", "OpenHands", QuickIcon.Star))
        val defaults = listOf(
            QuickCategory("git", "", QuickIcon.Git), QuickCategory("gitea", "", QuickIcon.Server),
            QuickCategory("ssh", "", QuickIcon.Key), QuickCategory("android", "", QuickIcon.Android),
            QuickCategory("linux", "", QuickIcon.Terminal), QuickCategory("personal", "", QuickIcon.Folder)
        ) + additions + codex + openhands
        fun forId(id: String) = when (id) {
            "status", "log", "diff", "staged", "branches", "switch", "add", "commit", "fetch",
            "pull", "push", "upstream", "merge", "remote-fetch" -> "git"
            "gradle" -> "android"
            "pwd", "ls" -> "linux"
            "agent", "login" -> "ssh"
            "mirror-refs" -> "gitea"
            else -> if (id.startsWith("openhands")) "openhands" else "personal"
        }
    }
}

/** Never load templates from a repository. Only an explicit import can replace the menu. */
@Serializable
internal data class QuickCommand(
    val id: String = UUID.randomUUID().toString(),
    val name: String,
    val body: String,
    val project: String = "",
    val pinned: Boolean = false,
    val category: String = QuickCategory.forId(id),
    val description: String? = null,
    val icon: QuickIcon? = null,
    val alias: String = "",
    val direct: Boolean = false
) {
    val chatOnly get() = category == "codex-chat" || id.startsWith("codex-chat-") && body.startsWith("/")
}

@Serializable
internal data class QuickVariable(
    val name: String,
    val description: String = "",
    val value: String = "",
    val project: String = ""
) {
    val token get() = "@[\$$name]"
    val valid get() = QuickTemplate.name.matches(name) && description.length <= 512 &&
        value.length <= 4096 && (description + value).none { it.isISOControl() }
}

@Serializable
internal data class QuickLibrary(
    val version: Int = 1,
    val commands: List<QuickCommand> = defaults,
    val variables: List<QuickVariable> = emptyList(),
    val categories: List<QuickCategory> = QuickCategory.defaults,
    val recent: List<String> = emptyList(),
    val largeTargets: Boolean = false,
    val customOrder: Boolean = false,
    val searchAlias: String = "q"
) {
    companion object {
        val extraDefaults = listOf(
            QuickCommand("remote-fetch", "git fetch …", "git fetch -- @[\$REMOTE]"),
            QuickCommand("merge", "git merge", "git merge -- @[\$REMOTE_BRANCH]"),
            QuickCommand("mirror-refs", "git ls-remote", "git ls-remote --heads -- @[\$REMOTE]"),
            QuickCommand("agent", "ssh-add", "ssh-add -l"),
            QuickCommand("login", "ssh", "ssh -- @[\$HOST]")
        )
        val defaults = listOf(
            QuickCommand("status", "git status", "git status -sb"),
            QuickCommand("log", "git log", "git log --oneline --decorate -12"),
            QuickCommand("diff", "git diff", "git diff"),
            QuickCommand("staged", "git diff --staged", "git diff --staged"),
            QuickCommand("branches", "git branch", "git branch -vv"),
            QuickCommand("switch", "git switch", "git switch -- @[\$BRANCH]"),
            QuickCommand("add", "git add", "git add -- @[\$PATHSPEC]"),
            QuickCommand("commit", "git commit", "git commit -m @[\$MESSAGE]"),
            QuickCommand("fetch", "git fetch", "git fetch"),
            QuickCommand("pull", "git pull", "git pull --ff-only"),
            QuickCommand("push", "git push", "git push"),
            QuickCommand("upstream", "git push -u", "git push -u origin HEAD"),
            QuickCommand("gradle", "Gradle", "./gradlew tasks"),
            QuickCommand("pwd", "pwd", "pwd"),
            QuickCommand("ls", "ls", "ls -la")
        ) + extraDefaults + additionalQuickExamples + codexExamples + openHandsExamples
        val examplesById = defaults.associateBy { it.id }

        fun scope(target: String, path: String): String {
            if (path.isBlank()) return ""
            val input = target + "\u0000" + path.trimEnd('/').ifEmpty { "/" }
            return MessageDigest.getInstance("SHA-256").digest(input.toByteArray()).joinToString("") {
                (it.toInt() and 255).toString(16).padStart(2, '0')
            }
        }
    }

    private fun orderedCommands() = if (customOrder) commands else commands.sortedByDescending { it.pinned }

    fun visible(project: String) = orderedCommands().filter { it.project.isEmpty() || it.project == project }

    // Replace only the slots in the current selection. Hidden folders, other categories
    // and recent IDs retain their positions. The first sort freezes the old pin order.
    fun orderCommands(ordered: List<QuickCommand>) =
        copy(commands = orderedCommands().reorderVisible(ordered), customOrder = true)

    fun recentFor(project: String): List<QuickCommand> {
        val available = visible(project).associateBy { it.id }
        return recent.mapNotNull(available::get)
    }

    fun used(item: QuickCommand) = if (item !in commands) this else
        copy(recent = (listOf(item.id) + (recent - item.id)).take(15))

    fun remove(item: QuickCommand) = copy(commands = commands - item, recent = recent - item.id)

    fun put(category: QuickCategory): QuickLibrary {
        require(QuickAliases.available(this, category.shortcut, categoryId = category.id))
        if (category.name.isEmpty()) require(QuickCategory.defaults.any { it.id == category.id })
        else {
            require(category.name.isNotBlank() && category.name.length <= 64 && category.name.none(Char::isISOControl))
            require(categories.none { it.id != category.id && it.name.equals(category.name, ignoreCase = true) })
        }
        return copy(categories = if (categories.any { it.id == category.id })
            categories.map { if (it.id == category.id) category else it } else categories + category)
    }

    /** Keep every template, including templates from other folders, when a category is removed. */
    fun remove(category: QuickCategory): QuickLibrary {
        require(QuickCategory.defaults.none { it.id == category.id })
        return copy(categories = categories - category, commands = commands.map {
            if (it.category == category.id) it.copy(category = "personal") else it
        })
    }

    fun variablesFor(project: String) = variables.filter { it.project.isEmpty() || it.project == project }
        .sortedBy { it.project.isNotEmpty() }.associateBy { it.name }

    fun put(item: QuickCommand): QuickLibrary {
        require(QuickAliases.available(this, item.alias, commandId = item.id))
        require(!item.direct || QuickAliases.canRun(item))
        require(categories.any { it.id == item.category })
        require(item.description.orEmpty().let { it.length <= 512 && it.none(Char::isISOControl) })
        require(item.name.isNotBlank() && item.name.length <= 128 && item.name.none { it.isISOControl() })
        require(QuickTemplate.parse(item.body) != null)
        val old = commands.find { it.id == item.id }
        return copy(commands = when {
            old == null -> listOf(item) + commands
            customOrder && item.pinned && !old.pinned -> listOf(item) + (commands - old)
            else -> commands.map { if (it.id == item.id) item else it }
        })
    }

    fun put(item: QuickVariable): QuickLibrary {
        require(item.valid)
        val index = variables.indexOfFirst { it.project == item.project && it.name == item.name }
        return copy(variables = if (index < 0) variables + item else variables.toMutableList().apply { set(index, item) })
    }

    fun rememberValues(project: String, values: Map<String, String>, scopes: Map<String, String>): QuickLibrary {
        val known = variablesFor(project)
        return scopes.entries.fold(this) { current, (name, scope) ->
            require(scope.isEmpty() || scope == project)
            val source = known[name] ?: QuickVariable(name)
            require(scope.isNotEmpty() || source.project.isEmpty())
            current.put(source.copy(value = values.getValue(name).also { require(it.isNotEmpty()) }, project = scope))
        }
    }

    /** A project override must never rewrite a shared command for every other project. */
    fun editVariable(original: QuickVariable, replacement: QuickVariable): QuickLibrary? {
        if (!replacement.valid || original !in variables || original.project != replacement.project) return null
        if (replacement.name == original.name) return put(replacement)
        if (variables.any { it.project == original.project && it.name == replacement.name }) return null
        val overrides = variables.filter { it.project.isNotEmpty() && it.name == original.name }
            .mapTo(mutableSetOf()) { it.project }
        val updated = commands.map { cmd ->
            val usesOriginal = if (original.project.isEmpty()) cmd.project !in overrides
                else cmd.project == original.project
            if (!usesOriginal || original.token !in cmd.body) cmd else {
                val body = cmd.body.replace(original.token, replacement.token)
                if (QuickTemplate.parse(body) == null) return null
                cmd.copy(body = body)
            }
        }
        return copy(commands = updated, variables = variables.map { if (it == original) replacement else it })
    }

    /** Restore deleted examples only. An edited or pinned example stays as the user left it. */
    fun addMissing() = copy(commands = commands + defaults.filter { d -> commands.none { it.id == d.id } })

    fun references(item: QuickVariable, project: String) = visible(project).filter { cmd ->
        item.token in cmd.body && (item.project.isEmpty() || cmd.project.isEmpty() || cmd.project == item.project)
    }
}

internal fun <T> List<T>.reorderVisible(ordered: List<T>): List<T> {
    val slots = ordered.toHashSet()
    require(slots.size == ordered.size && count { it in slots } == ordered.size)
    val next = ordered.iterator()
    return map { if (it in slots) next.next() else it }
}

internal class QuickTemplate private constructor(val body: String, val names: List<String>) {
    companion object {
        val name = Regex("[A-Za-z_][A-Za-z0-9_]{0,63}")
        private val token = Regex("""@\[\$([A-Za-z_][A-Za-z0-9_]{0,63})]""")
        private val separators = " \n;|&"

        // Values are arguments, not shell fragments. Templates with no tokens stay ordinary shell scripts.
        // For token templates insist on unquoted, whole words in simple commands. No heredocs or nested parsers.
        fun parse(text: String): QuickTemplate? {
            if (text.isBlank() || text.length > 16384 || text.any { it.isISOControl() && it != '\n' }) return null
            if ("@[\$" !in text) return QuickTemplate(text, emptyList())
            var quote: Char? = null
            var i = 0
            val names = linkedSetOf<String>()
            while (i < text.length) {
                val c = text[i]
                if (text.startsWith("@[\$", i)) {
                    if (quote != null || i == 0 || text[i - 1] != ' ') return null
                    val m = token.matchAt(text, i) ?: return null
                    i = m.range.last + 1
                    if (i < text.length && text[i] !in separators) return null
                    names += m.groupValues[1]
                    continue
                }
                if (c == '\\' && quote != '\'') {
                    if (i + 1 >= text.length || text.startsWith("@[\$", i + 1)) return null
                    i += 2
                    continue
                }
                if (quote != '\'' && (c == '`' || text.startsWith("$(", i) || text.startsWith("\$'", i))) return null
                if (quote == null && (c == '(' || c == ')' || text.startsWith("<<", i))) return null
                if (quote == c) quote = null else if (quote == null && (c == '\'' || c == '"')) quote = c
                i++
            }
            return if (quote == null && names.size <= 32) QuickTemplate(text, names.toList()) else null
        }
    }

    private fun valid(values: Map<String, String>) = names.all { key ->
        values[key]?.let { it.isNotEmpty() && it.length <= 4096 && it.none(Char::isISOControl) } == true
    }

    /** Only one inert line can be pasted. Sending Enter remains a separate user action. */
    fun line(values: Map<String, String>): String? {
        if (!valid(values) || '\n' in body) return null
        val line = token.replace(body) { RunCommand.quote(values.getValue(it.groupValues[1])) }
        return line.takeIf { it.toByteArray().size <= 4095 }
    }

    /** Pass data separately from the display command and from IDE path substitutions. */
    fun resolve(values: Map<String, String>, folder: String, activeFile: String?): RunCommand? {
        if (!valid(values)) return null
        val keys = names.withIndex().associate { it.value to "__ANTIGEM_QUICK_${it.index}" }
        val script = token.replace(body) { "\"\$${keys.getValue(it.groupValues[1])}\"" }
        val vars = keys.entries.joinToString("") { (key, env) ->
            "$env=${RunCommand.quote(values.getValue(key))}\n"
        }
        return RunCommand.quick(body, script, vars, folder, activeFile)
    }
}
