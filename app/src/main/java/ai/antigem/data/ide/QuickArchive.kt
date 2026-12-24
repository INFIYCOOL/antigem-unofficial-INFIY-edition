package ai.antigem.data.ide

import java.io.ByteArrayOutputStream
import java.io.InputStream
import java.io.StringReader
import javax.xml.parsers.SAXParserFactory
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.*
import org.xml.sax.Attributes
import org.xml.sax.InputSource
import org.xml.sax.helpers.DefaultHandler

internal enum class QuickFormat(val suffix: String, val mime: String) {
    JSON("json", "application/json"), XML("xml", "application/xml")
}

/** One validated, versioned snapshot for storage and user-selected files. No command is evaluated here. */
internal object QuickArchive {
    const val LIMIT = 2 * 1024 * 1024
    private const val FORMAT = "antigem-quick-menu"
    private const val EXPORT_LIMIT = LIMIT * 6
    private val json = Json { encodeDefaults = true }
    private val id = Regex("[A-Za-z0-9_-]{1,128}")
    private val scope = Regex("[a-f0-9]{64}")
    private fun String.label(limit: Int) = length <= limit && none { it.isISOControl() || it == '\uFFFE' || it == '\uFFFF' }
    private fun String.validScope() = isEmpty() || scope.matches(this)

    private fun checkBook(book: QuickLibrary) {
        require(book.version == 1)
        QuickAliases.check(book)
        val categories = book.categories.map { it.id }.toSet()
        require(categories.size == book.categories.size && QuickCategory.defaults.all { it.id in categories })
        val names = mutableSetOf<String>()
        for (c in book.categories) {
            require(id.matches(c.id) && c.name.label(64))
            if (c.name.isEmpty()) require(QuickCategory.defaults.any { it.id == c.id })
            else require(c.name.isNotBlank() && names.add(c.name.trim().lowercase()))
        }
        val commands = mutableSetOf<String>()
        for (c in book.commands) {
            require(id.matches(c.id) && commands.add(c.id) && c.category in categories && c.project.validScope())
            require(c.name.isNotBlank() && c.name.label(128) && c.description.orEmpty().label(512))
            require(QuickTemplate.parse(c.body) != null)
        }
        require(book.variables.all { it.valid && it.project.validScope() })
        require(book.variables.distinctBy { it.project to it.name }.size == book.variables.size)
        require(book.recent.size <= 15 && book.recent.distinct() == book.recent && book.recent.all { it in commands })
    }

    fun localBytes(book: QuickLibrary): ByteArray {
        checkBook(book)
        return json.encodeToString(book).encodeToByteArray(throwOnInvalidSequence = true).also { require(it.size <= LIMIT) }
    }

    fun localBook(bytes: ByteArray): QuickLibrary {
        require(bytes.size <= LIMIT)
        val obj = json.parseToJsonElement(bytes.decodeToString(throwOnInvalidSequence = true)).jsonObject
        require(obj.keys.containsAll(listOf("version", "commands", "variables")))
        val book = json.decodeFromJsonElement<QuickLibrary>(obj)
        return upgrade(book, legacy = "categories" !in obj).also(::checkBook)
    }

    // Each release group is migrated independently. Never revive deleted commands from older groups.
    private fun upgrade(book: QuickLibrary, legacy: Boolean = false): QuickLibrary {
        var result = book
        fun add(group: List<QuickCategory>, items: List<QuickCommand>) {
            val missing = group.filter { c -> result.categories.none { it.id == c.id } }
            if (!legacy && missing.isEmpty()) return
            require(legacy || missing.size == group.size)
            val present = result.commands.mapTo(mutableSetOf()) { it.id }
            val categories = missing.map { c ->
                if (QuickAliases.available(result, c.shortcut)) c else c.copy(shortcut = "")
            }
            result = result.copy(categories = result.categories + categories,
                commands = result.commands + items.filter { it.id !in present })
        }
        add(QuickCategory.additions, if (legacy) QuickLibrary.extraDefaults + additionalQuickExamples else additionalQuickExamples)
        add(QuickCategory.codex, codexExamples)
        add(QuickCategory.openhands, openHandsExamples)
        return result
    }

    fun export(book: QuickLibrary, format: QuickFormat, includeValues: Boolean): ByteArray {
        val safe = QuickAliases.previews(if (includeValues) book else book.copy(variables = book.variables.map { it.copy(value = "") }))
        checkBook(safe)
        val text = when (format) {
            QuickFormat.JSON -> buildJsonObject {
                put("format", FORMAT)
                put("menu", json.encodeToJsonElement(safe))
            }.toString()
            QuickFormat.XML -> writeXml(safe)
        }
        return text.encodeToByteArray(throwOnInvalidSequence = true).also { require(it.size <= EXPORT_LIMIT) }
    }

    fun read(input: InputStream): QuickLibrary {
        val bytes = ByteArrayOutputStream()
        val block = ByteArray(8192)
        while (true) {
            val n = input.read(block)
            if (n < 0) break
            require(n > 0 && bytes.size() + n <= EXPORT_LIMIT)
            bytes.write(block, 0, n)
        }
        val text = bytes.toByteArray().decodeToString(throwOnInvalidSequence = true).removePrefix("\uFEFF").trim()
        val book = if (text.startsWith("<")) readXml(text) else {
            require(bytes.size() <= LIMIT + 1024)
            val root = json.parseToJsonElement(text).jsonObject
            require(root["format"]?.jsonPrimitive?.content == FORMAT)
            val menu = root.getValue("menu").jsonObject
            require(menu.keys.containsAll(listOf("version", "categories", "commands", "variables", "recent", "largeTargets")))
            require(menu.getValue("commands").jsonArray.all { "id" in it.jsonObject })
            require(menu.getValue("categories").jsonArray.all { "id" in it.jsonObject })
            json.decodeFromJsonElement<QuickLibrary>(menu)
        }
        // A file cannot grant permission to execute a command from a shell alias.
        val migrated = QuickAliases.previews(upgrade(book))
        localBytes(migrated) // apply the exact same size and integrity checks before offering import
        return migrated
    }

    private fun escape(s: String) = s.replace("&", "&amp;").replace("<", "&lt;")
        .replace(">", "&gt;").replace("\"", "&quot;")

    private fun writeXml(book: QuickLibrary) = buildString {
        fun attr(k: String, v: String?) { if (v != null) append(" $k=\"").append(escape(v)).append('"') }
        appendLine("<?xml version=\"1.0\" encoding=\"UTF-8\"?>")
        val order = if (book.customOrder) " customOrder=\"true\"" else ""
        appendLine("<$FORMAT version=\"1\" largeTargets=\"${book.largeTargets}\"$order searchAlias=\"${book.searchAlias}\">")
        for (c in book.categories) {
            append("  <category")
            attr("id", c.id); attr("name", c.name); attr("icon", c.icon.name)
            attr("shortcut", c.shortcut)
            appendLine("/>")
        }
        for (c in book.commands) {
            append("  <command")
            attr("id", c.id); attr("name", c.name); attr("category", c.category)
            attr("project", c.project); attr("pinned", c.pinned.toString())
            if (c.alias.isNotEmpty()) attr("alias", c.alias)
            attr("description", c.description); attr("icon", c.icon?.name)
            append('>').append(escape(c.body)).appendLine("</command>")
        }
        for (v in book.variables) {
            append("  <variable")
            attr("name", v.name); attr("project", v.project); attr("description", v.description)
            append('>').append(escape(v.value)).appendLine("</variable>")
        }
        for (key in book.recent) appendLine("  <recent id=\"$key\"/>")
        appendLine("</$FORMAT>")
    }

    private fun readXml(text: String): QuickLibrary {
        // This flat format contains no DTDs, entity definitions, comments, CDATA or nested elements.
        require("<!" !in text)
        val categories = mutableListOf<QuickCategory>()
        val commands = mutableListOf<QuickCommand>()
        val variables = mutableListOf<QuickVariable>()
        val recent = mutableListOf<String>()
        var large = false
        var ordered = false
        var searchAlias = "q"
        val handler = object : DefaultHandler() {
            var depth = 0
            var fields = emptyMap<String, String>()
            val body = StringBuilder()
            override fun resolveEntity(publicId: String?, systemId: String?) = error("No external references")
            override fun startElement(uri: String?, local: String?, tag: String, attributes: Attributes) {
                val keys = (0 until attributes.length).associate { attributes.getQName(it) to attributes.getValue(it) }
                if (depth == 0) {
                    require(tag == FORMAT && keys["version"] == "1" &&
                        keys.keys.all { it in setOf("version", "largeTargets", "customOrder", "searchAlias") })
                    searchAlias = keys["searchAlias"] ?: "q"
                    ordered = keys["customOrder"]?.toBooleanStrict() ?: false
                    large = keys.getValue("largeTargets").toBooleanStrict()
                } else {
                    require(depth == 1 && tag in setOf("command", "category", "variable", "recent"))
                    fields = keys
                    body.clear()
                }
                depth++
            }
            override fun characters(chars: CharArray, start: Int, length: Int) {
                if (depth == 2) {
                    require(body.length + length <= 16384)
                    body.append(chars, start, length)
                } else require(String(chars, start, length).isBlank())
            }
            override fun endElement(uri: String?, local: String?, tag: String) {
                if (--depth == 0) return
                fun field(key: String) = fields.getValue(key)
                when (tag) {
                    "category" -> {
                        require(body.isEmpty() && fields.keys.all { it in setOf("id", "name", "icon", "shortcut") })
                        categories += QuickCategory(field("id"), field("name"), QuickIcon.valueOf(field("icon")),
                            fields["shortcut"] ?: QuickAliases.defaultFor(field("id")))
                    }
                    "command" -> {
                        require(fields.keys.all { it in setOf("id", "name", "category", "project", "pinned", "description", "icon", "alias") })
                        commands += QuickCommand(field("id"), field("name"), body.toString(), field("project"),
                            field("pinned").toBooleanStrict(), field("category"), fields["description"], fields["icon"]?.let(QuickIcon::valueOf),
                            fields["alias"].orEmpty())
                    }
                    "variable" -> {
                        require(fields.size == 3)
                        variables += QuickVariable(field("name"), field("description"), body.toString(), field("project"))
                    }
                    "recent" -> {
                        require(body.isEmpty() && fields.size == 1)
                        recent += field("id")
                    }
                }
            }
        }
        SAXParserFactory.newInstance().newSAXParser().parse(InputSource(StringReader(text)), handler)
        return QuickLibrary(1, commands, variables, categories, recent, large, ordered, searchAlias)
    }
}
