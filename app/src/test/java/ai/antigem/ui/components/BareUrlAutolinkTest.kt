package ai.antigem.ui.components

import org.junit.Assert.assertEquals
import org.junit.Test

class BareUrlAutolinkTest {

    private fun bareUrlsIn(input: String): List<Pair<String, String>> {
        val matcher = INLINE_MARKDOWN_PATTERN.matcher(input)
        val urls = mutableListOf<Pair<String, String>>()
        while (matcher.find()) {
            val full = matcher.group()
            if (full.startsWith("http://", ignoreCase = true) || full.startsWith("https://", ignoreCase = true)) {
                urls.add(splitBareUrlTrailing(full))
            }
        }
        return urls
    }

    @Test
    fun stopsBeforeCjkTextAndFullwidthPunctuation() {
        val urls = bareUrlsIn("- **新 PR**：https://github.com/antigem/antigem_languages/pull/113（*更新*）")
        assertEquals(listOf("https://github.com/antigem/antigem_languages/pull/113" to ""), urls)
    }

    @Test
    fun stopsBeforeMarkdownEmphasisAndTrailingPunctuation() {
        assertEquals(
            listOf("https://example.com/page" to ""),
            bareUrlsIn("see https://example.com/page*italic* and https://example.com/x, done")
                .filter { it.first == "https://example.com/page" }
        )
        assertEquals(
            listOf("https://example.com/x" to ","),
            bareUrlsIn("see https://example.com/x, done")
        )
    }

    @Test
    fun keepsBalancedBracketsInsideUrl() {
        assertEquals(
            listOf("https://en.wikipedia.org/wiki/A_(b)" to "."),
            bareUrlsIn("see https://en.wikipedia.org/wiki/A_(b).")
        )
    }
}
