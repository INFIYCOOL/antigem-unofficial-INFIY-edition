package ai.antigem.data.ide

/** A single namespace keeps a command from silently replacing a category or the global search. */
internal object QuickAliases {
    val builtins = listOf("git", "gitea", "ssh", "android", "linux", "personal", "files", "qnap", "docker",
        "codex", "codex-chat", "openhands")
    fun defaultFor(id: String) = if (id in builtins) id else ""

    private val syntax = Regex("[a-z][a-z0-9_-]{0,31}")
    private val reserved = setOf("bin", "boot", "dev", "etc", "home", "lib", "lib64", "media", "mnt",
        "opt", "proc", "root", "run", "sbin", "srv", "sys", "tmp", "usr", "var", "sdcard", "data",
        "system", "storage", "vendor", "apex", "product", "odm", "cache", "config", "init")
    fun valid(name: String) = syntax.matches(name) && name !in reserved

    fun available(book: QuickLibrary, name: String, categoryId: String? = null, commandId: String? = null,
                  search: Boolean = false): Boolean {
        if (name.isEmpty()) return !search
        return valid(name) && (search || name != book.searchAlias) &&
            book.categories.none { it.id != categoryId && it.shortcut == name } &&
            book.commands.none { it.id != commandId && it.alias == name }
    }

    fun suggest(title: String): String = title.lowercase().replace("ä", "ae").replace("ö", "oe")
        .replace("ü", "ue").replace("ß", "ss").replace(Regex("[^a-z0-9]+"), "_")
        .trim('_').take(32).takeIf(::valid).orEmpty()

    fun canRun(item: QuickCommand): Boolean = !item.chatOnly && valid(item.alias) && item.project.isEmpty() &&
        item.body.isNotBlank() && item.body.length <= 4095 && item.body.none(Char::isISOControl) &&
        "@[\$" !in item.body && "\${" !in item.body && !item.body.trimStart().startsWith("/" + item.alias + " ") &&
        item.body.trim() != "/" + item.alias

    fun check(book: QuickLibrary) {
        val taken = mutableSetOf<String>()
        fun add(name: String) = require(valid(name) && taken.add(name))
        add(book.searchAlias)
        book.categories.forEach { if (it.shortcut.isNotEmpty()) add(it.shortcut) }
        book.commands.forEach {
            if (it.alias.isNotEmpty()) add(it.alias)
            require(!it.direct || canRun(it))
        }
    }

    // Only explicit global, fixed commands may become real Bash aliases. Neither
    // resolved variables nor preview-only command text belong in the shell table.
    fun table(book: QuickLibrary): String {
        check(book)
        return buildString {
            appendLine(book.searchAlias)
            book.categories.forEach { if (it.shortcut.isNotEmpty()) appendLine(it.shortcut) }
            for (item in book.commands) {
                if (item.alias.isEmpty()) continue
                append(item.alias)
                if (item.direct) append('\t').append(item.body)
                append('\n')
            }
        }
    }

    fun previews(book: QuickLibrary) =
        book.copy(commands = book.commands.map { if (it.direct) it.copy(direct = false) else it })
}
