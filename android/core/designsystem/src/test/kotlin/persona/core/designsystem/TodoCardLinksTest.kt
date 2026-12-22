package persona.core.designsystem

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.UriHandler
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.generated.TodoCardLink
import persona.core.contracts.generated.TodoCardLinkKind

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class TodoCardLinksTest {
    @get:Rule val rule = createComposeRule()

    @Test fun eachLabelOpensItsOwnUrl() {
        val opened = mutableListOf<String>()
        val links = listOf(TodoCardLink("Search", "https://example.com/search"), TodoCardLink("API", "https://example.com/api"))
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalUriHandler provides object : UriHandler {
                    override fun openUri(uri: String) { opened += uri }
                }) { TodoCardLinks(links) }
            }
        }
        rule.onNodeWithText("Search").performClick()
        rule.onNodeWithText("API").performClick()
        assertEquals(links.map { it.url }, opened)
    }

    @Test fun reportKindUsesTheSharedNativeLinkHandler() {
        val opened = mutableListOf<String>()
        val report = TodoCardLink(
            "Full report",
            "https://hub.example.com/report/t1/r1?manager=work",
            TodoCardLinkKind.Report,
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalUriHandler provides object : UriHandler {
                    override fun openUri(uri: String) { opened += uri }
                }) { TodoCardLinks(listOf(report)) }
            }
        }
        rule.onNodeWithText("Full report").performClick()
        assertEquals(listOf(report.url), opened)
    }
}
